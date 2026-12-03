//go:build linux

package cli

import (
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// confine runs the engine again as a namespace's first process, and project run runs confine
// through it; under test the engine is this binary, which then acts as `keroack-provision`.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "confine" {
		os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// The confined commands are this binary too, as the helper KEROACK_CONFINE_HELPER names.
func TestConfineHelper(t *testing.T) {
	switch os.Getenv("KEROACK_CONFINE_HELPER") {
	case "":
		t.Skip("helper process")
	case "network":
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(2)
		}
		connection, err := net.DialTimeout("tcp", listener.Addr().String(), 5*time.Second)
		if err != nil {
			os.Exit(3)
		}
		connection.Close()
		if _, err := net.DialTimeout("tcp", "192.0.2.1:9", 5*time.Second); err == nil {
			os.Exit(4)
		}
		os.Exit(0)
	case "write":
		// The scratch takes a file, /dev/null takes output, and anywhere else refuses one.
		if os.WriteFile(filepath.Join(os.Getenv("KEROACK_CONFINE_SCRATCH"), "kept"), nil, 0o644) != nil {
			os.Exit(2)
		}
		if os.WriteFile(filepath.Join(os.Getenv("KEROACK_CONFINE_ELSEWHERE"), "kept"), nil, 0o644) == nil {
			os.Exit(3)
		}
		if os.WriteFile(os.DevNull, []byte("output"), 0o644) != nil {
			os.Exit(4)
		}
		os.Exit(0)
	case "temporary":
		// The fresh temporary directory takes a file; its path says where it lives.
		if err := os.WriteFile(filepath.Join(os.Getenv("TMPDIR"), "kept"), nil, 0o644); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("KEROACK_CONFINE_SCRATCH"), []byte(os.Getenv("TMPDIR")), 0o644); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	case "docker":
		connection, err := net.DialTimeout("unix", strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://"), 5*time.Second)
		if err == nil {
			connection.Close()
			os.Exit(5)
		}
		os.Exit(0)
	case "orphan":
		if err := os.WriteFile(os.Getenv("KEROACK_CONFINE_PID"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("KEROACK_CONFINE_READY"), []byte("ready\n"), 0o644); err != nil {
			os.Exit(3)
		}
		time.Sleep(time.Hour)
	case "check-report-env":
		if _, present := os.LookupEnv("KEROACK_CONFINE_REPORT"); present {
			os.Exit(7)
		}
		os.Exit(0)
	}
}

func helper(t *testing.T, mode string) []string {
	t.Helper()
	t.Setenv("KEROACK_CONFINE_HELPER", mode)
	return []string{os.Args[0], "-test.run=^TestConfineHelper$"}
}

func TestConfineTakesTheNetworkAndKeepsLoopback(t *testing.T) {
	request := confineRequest{networkOff: true, command: helper(t, "network")}
	outcome, err := confined(request, io.Discard)
	if err != nil && strings.Contains(err.Error(), "the network cannot go off here") {
		t.Skip(err)
	}
	if err != nil || outcome.status != 0 {
		t.Fatalf("status %d, %v: 2 no listener, 3 no loopback, 4 reached the internet", outcome.status, err)
	}
}

// A read-only command writes its scratch alone, which confine creates when it is missing, and
// output it discards.
func TestConfineReadOnlyLeavesTheCommandItsScratchAlone(t *testing.T) {
	for _, networkOff := range []bool{false, true} {
		dir := t.TempDir()
		scratch, elsewhere := filepath.Join(dir, "scratch"), filepath.Join(dir, "elsewhere")
		if err := os.Mkdir(elsewhere, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KEROACK_CONFINE_SCRATCH", scratch)
		t.Setenv("KEROACK_CONFINE_ELSEWHERE", elsewhere)
		request := confineRequest{networkOff: networkOff, readOnly: true, writable: []string{scratch}, command: helper(t, "write")}
		outcome, err := confined(request, io.Discard)
		if err != nil && strings.Contains(err.Error(), "cannot go off here") {
			t.Skip(err)
		}
		if err != nil || outcome.status != 0 {
			t.Fatalf("network off %v: status %d, %v: 2 the scratch refused, 3 elsewhere took a file, 4 /dev/null refused",
				networkOff, outcome.status, err)
		}
	}
}

// A read-only command's runner keeps a fresh temporary directory of its own, which the variable
// names and which confine removes after the run.
func TestConfineGivesAReadOnlyCommandAFreshTemporaryDirectory(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("KEROACK_CONFINE_SCRATCH", filepath.Join(scratch, "where"))
	request := confineRequest{readOnly: true, writable: []string{scratch}, temporary: []string{"TMPDIR"},
		command: helper(t, "temporary")}
	outcome, err := confined(request, io.Discard)
	if err != nil || outcome.status != 0 {
		t.Fatalf("status %d, %v: 2 the temporary directory refused, 3 the scratch refused", outcome.status, err)
	}
	where, err := os.ReadFile(filepath.Join(scratch, "where"))
	if err != nil || string(where) == os.Getenv("TMPDIR") || string(where) == "" {
		t.Fatalf("the command's TMPDIR was %q: %v", where, err)
	}
	if _, err := os.Stat(string(where)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the temporary directory outlives the run: %v", err)
	}
}

// A confinement that cannot be set up is the engine's error, not the command's status: a
// writable path that is a link to itself is one no user, root included, can leave writable.
func TestConfineThatCannotBeSetUpIsTheEnginesError(t *testing.T) {
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	outcome, err := confined(confineRequest{readOnly: true, writable: []string{loop}, command: []string{"true"}}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), loop) || outcome.status != 0 {
		t.Fatalf("status %d, %v: want the setup's error and no status", outcome.status, err)
	}
}

// A refused setup step says what refused it: a security profile, a missing capability, or
// nothing more where the error is neither.
func TestConfineSaysWhatWithheldItsSetup(t *testing.T) {
	for errno, want := range map[unix.Errno]string{
		unix.EACCES: "--security-opt apparmor=unconfined",
		unix.EPERM:  "kernel.apparmor_restrict_unprivileged_userns",
		unix.ELOOP:  "",
	} {
		err := withheld(errno)
		if !errors.Is(err, errno) || (want == "") != (err.Error() == errno.Error()) || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", errno, err)
		}
	}
}

// A command that is not found is a shell's 127 with exec's words, confined or not.
func TestConfineCommandNotFoundIs127(t *testing.T) {
	for _, args := range [][]string{{"--", "keroack-no-such-command"}, {"--read-only", "--", "keroack-no-such-command"}} {
		if status, err := runConfine(args, io.Discard); status != 127 || !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("%q: status %d, %v", args, status, err)
		}
	}
}

// An older kernel's Landlock withholds the write rights it knows: truncating came with its ABI 3,
// and linking or renaming across directories with ABI 2.
func TestConfineWithholdsTheWriteRightsTheKernelKnows(t *testing.T) {
	for abi, missing := range map[int]uint64{
		1: unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_REFER,
		2: unix.LANDLOCK_ACCESS_FS_TRUNCATE,
		3: 0,
		7: 0,
	} {
		if got := handledRights(abi); got != writeRights&^missing {
			t.Errorf("ABI %d: %#x", abi, got)
		}
	}
}

// With the network goes the local Docker daemon: its socket, wherever DOCKER_HOST names it,
// refuses the command.
func TestConfineTakesTheDockerSocketWithTheNetwork(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connection.Close()
		}
	}()
	t.Setenv("DOCKER_HOST", "unix://"+socket)
	outcome, err := confined(confineRequest{command: helper(t, "docker")}, io.Discard)
	if err != nil || outcome.status != 5 {
		t.Fatalf("unconfined, the socket is unreachable: status %d, %v", outcome.status, err)
	}
	outcome, err = confined(confineRequest{networkOff: true, command: helper(t, "docker")}, io.Discard)
	if err != nil && strings.Contains(err.Error(), "the network cannot go off here") {
		t.Skip(err)
	}
	if err != nil || outcome.status != 0 {
		t.Fatalf("status %d, %v: 5 the command reached the daemon", outcome.status, err)
	}
}

// A command's leftovers end with it, read-only too, where none may keep the engine reading.
func TestConfineEndsWhatTheCommandLeaves(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		directory := t.TempDir()
		pidFile, ready := filepath.Join(directory, "orphan pid"), filepath.Join(directory, "ready fifo")
		if err := unix.Mkfifo(ready, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KEROACK_CONFINE_PID", pidFile)
		t.Setenv("KEROACK_CONFINE_READY", ready)
		orphan := helper(t, "orphan")
		// The orphan signals readiness before sleeping for an hour.
		wait := `"$0" "$1" & read -r ready < "$2" && [ "$ready" = ready ]`
		request := confineRequest{readOnly: readOnly, writable: []string{directory}, command: []string{"sh", "-c", wait, orphan[0], orphan[1], ready}}
		started := time.Now()
		outcome, err := confined(request, io.Discard)
		if err != nil || outcome.status != 0 {
			t.Fatalf("read-only %v: %+v, %v", readOnly, outcome, err)
		}
		if elapsed := time.Since(started); elapsed > 10*time.Second {
			t.Errorf("the run waited %s for its leftover", elapsed)
		}
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil || pid <= 0 {
			t.Fatalf("invalid orphan PID %q: %v", data, err)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("the leftover %d outlives the run: %v", pid, err)
		}
	}
}

// A confined lane's tests write their report alone: the rest of its checkout refuses them.
func TestProjectRunConfinesALanesTests(t *testing.T) {
	for _, phase := range []string{"tests", "mode proof"} {
		t.Run(phase, func(t *testing.T) {
			project, infra := runProjectFixture(t)
			registry := filepath.Join(infra, "scaffold", "templates", "registry.toml")
			text, err := os.ReadFile(registry)
			if err != nil {
				t.Fatal(err)
			}
			confinedRegistry := strings.Replace(string(text), "blocking = true\n", "blocking = true\nread-only = true\n", 1)
			tests := `tests = ["echo a::b >> \"$KEROACK_REPORT.raw\"; if touch escaped; then exit 5; fi"]`
			if phase == "mode proof" {
				tests = `tests = ["echo a::b >> \"$KEROACK_REPORT.raw\""]`
				confinedRegistry = strings.Replace(confinedRegistry, `mode-check = "true"`, `mode-check = '''[[ ${KEROACK_READ_ONLY:-} == 1 ]]; if touch escaped; then exit 5; fi; echo proof-confined >&2'''`, 1)
				marker := filepath.Join(project, ".keroack/project.toml")
				data, err := os.ReadFile(marker)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte(strings.Replace(string(data), "modes = [\"billable\"]\n", "", 1)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			confinedRegistry = regexp.MustCompile(`(?m)^tests = \[.*\]$`).ReplaceAllLiteralString(confinedRegistry, tests)
			if err := os.WriteFile(registry, []byte(confinedRegistry), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"-C", infra, "commit", "-qam", "confined"}, {"-C", project, "commit", "-qam", "confined"}} {
				if output, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, output)
				}
			}
			status, out, stderr := runFixtureLane(t, project, infra, "quality-demo")
			report, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "quality-demo.json"))
			if _, err := os.Stat(filepath.Join(project, "escaped")); status != 0 || err == nil || !strings.Contains(string(report), `"a::b"`) || phase == "mode proof" && !strings.Contains(stderr, "proof-confined") {
				t.Fatalf("status %d (5: the checkout took a file), report %s: %s %s", status, report, out, stderr)
			}
		})
	}
}

func TestConfineRecordsAppliedConfinement(t *testing.T) {
	scratch := t.TempDir()
	for _, tc := range []struct {
		name, want string
		flags      []string
	}{
		{"estate", `{"read_only":true}`, []string{"--read-only", "--writable", scratch}},
		{"hosted", `{"offline":true,"read_only":true}`, []string{"--network", "off", "--read-only", "--writable", scratch}},
		{"offline_only", `{"offline":true}`, []string{"--network", "off"}},
		{"unconfined", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "confine.json")
			t.Setenv("KEROACK_CONFINE_REPORT", report)
			args := append(append([]string{"confine"}, tc.flags...), append([]string{"--"}, helper(t, "check-report-env")...)...)
			var stdout, stderr strings.Builder
			if status := Run(args, &stdout, &stderr); status != 0 {
				if strings.Contains(stderr.String(), "the network cannot go off here") {
					t.Skip(stderr.String())
				}
				t.Fatalf("confine %v -> %d: %s %s", args, status, stdout.String(), stderr.String())
			}
			data, err := os.ReadFile(report)
			if tc.want == "" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("unconfined wrote report: %s (%v)", data, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("reading KEROACK_CONFINE_REPORT: %v", err)
			}
			if string(data) != tc.want {
				t.Errorf("confine report = %s, want %s", data, tc.want)
			}
		})
	}
}

//go:build linux || darwin

package sccache

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestMain supplies an exec target without installing a binary or touching a live sccache.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "managed-run" {
		var request processRequest
		if err := json.Unmarshal([]byte(os.Args[2]), &request); err != nil {
			panic(err)
		}
		for _, entry := range request.Env {
			if address, ok := strings.CutPrefix(entry, "INFRA_TEST_SCCACHE_OWNER_BARRIER="); ok {
				conn, err := net.Dial("unix", address)
				if err != nil {
					os.Exit(86)
				}
				fmt.Fprintln(conn, "owner ready")
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
			}
		}
		var err error
		code := 0
		switch os.Args[3] {
		case "ensure":
			err = request.Launcher.Ensure(context.Background(), request.Guest, request.Env)
		case "restart":
			err = request.Launcher.Restart(context.Background(), request.Env)
		default:
			code, err = request.Launcher.Run(context.Background(), request.Guest, Invocation{Args: os.Args[4:], Env: request.Env, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
		os.Exit(code)
	}
	if len(os.Args) > 1 && os.Args[1] == "lease-helper" {
		if address := os.Getenv("INFRA_TEST_SCCACHE_HELPER"); address != "" {
			conn, err := net.Dial("unix", address)
			if err != nil {
				os.Exit(88)
			}
			fmt.Fprintln(conn, os.Getpid())
			_, _ = io.Copy(io.Discard, conn)
			_ = conn.Close()
		}
		// Exercise the helper's explicit close-on-exec clearing, even though os/exec supplies inheritable fd 0.
		if _, err := unix.FcntlInt(0, unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			os.Exit(85)
		}
		if err := ExecServer(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(98)
		}
	}
	if os.Getenv("INFRA_TEST_SCCACHE_RAW") == "1" {
		os.Exit(rawSccache())
	}
	os.Exit(m.Run())
}

func rawSccache() int {
	socket := os.Getenv("SCCACHE_SERVER_UDS")
	if os.Getenv("SCCACHE_START_SERVER") == "1" {
		if len(os.Args) != 1 || os.Getenv("SCCACHE_NO_DAEMON") != "1" || os.Getenv("SCCACHE_IDLE_TIMEOUT") != "0" || os.Getenv("SCCACHE_ERROR_LOG") != "" || os.Getenv("KEROACK_SCCACHE_ACTIVE") != "" {
			return 91
		}
		if address := os.Getenv("INFRA_TEST_SCCACHE_START"); address != "" {
			conn, err := net.Dial("unix", address)
			if err != nil {
				return 90
			}
			fmt.Fprintln(conn, os.Getpid())
			_, _ = io.Copy(io.Discard, conn)
			_ = conn.Close()
		}
		if os.Getenv("INFRA_TEST_SCCACHE_FAIL") == "1" {
			return 92
		}
		_ = os.Remove(socket)
		listener, err := net.Listen("unix", socket)
		if err != nil {
			return 93
		}
		defer listener.Close()
		if address := os.Getenv("INFRA_TEST_SCCACHE_EVENTS"); address != "" {
			conn, err := net.Dial("unix", address)
			if err != nil {
				return 94
			}
			fmt.Fprintf(conn, "%d\n", os.Getpid())
			_ = conn.Close()
		}
		// As sccache 0.19.0 reads its base directories, skipping empty entries (src/config.rs).
		roots := []string{}
		for _, root := range strings.Split(os.Getenv("SCCACHE_BASEDIRS"), ":") {
			if root != "" {
				roots = append(roots, strings.TrimRight(root, "/")+"/")
			}
		}
		budget, _ := strconv.ParseUint(os.Getenv("SCCACHE_CACHE_SIZE"), 10, 64)
		if budget == 0 {
			budget = 10 << 30
		}
		for {
			conn, err := listener.Accept()
			if err != nil {
				return 0
			}
			var args []string
			if json.NewDecoder(conn).Decode(&args) != nil {
				_ = conn.Close()
				continue
			}
			switch args[0] {
			case "--show-stats":
				stats := map[string]any{"version": "0.19.0", "cache_location": "Local disk: " + strconv.Quote(os.Getenv("SCCACHE_DIR")), "max_cache_size": budget, "basedirs": roots, "effective_cache_mode": "ReadWrite"}
				if field := os.Getenv("INFRA_TEST_SCCACHE_NULL_STAT"); field != "" {
					stats[field] = nil
				}
				_ = json.NewEncoder(conn).Encode(stats)
			case "--stop-server":
				fmt.Fprint(conn, "stopped")
				_ = conn.Close()
				_ = listener.Close()
				if address := os.Getenv("INFRA_TEST_SCCACHE_EXIT"); address != "" {
					barrier, err := net.Dial("unix", address)
					if err != nil {
						return 95
					}
					fmt.Fprintln(barrier, "stopping")
					_, _ = io.Copy(io.Discard, barrier)
					_ = barrier.Close()
				}
				return 0
			default:
				fmt.Fprint(conn, "connected")
			}
			_ = conn.Close()
		}
	}
	if len(os.Args) < 2 {
		return 96
	}
	if os.Args[1] != "--show-stats" && os.Args[1] != "--stop-server" {
		if address := os.Getenv("INFRA_TEST_SCCACHE_CONNECT"); address != "" {
			barrier, err := net.Dial("unix", address)
			if err != nil {
				return 89
			}
			fmt.Fprintln(barrier, "connecting")
			_, _ = io.Copy(io.Discard, barrier)
			_ = barrier.Close()
		}
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		// Reproduce native bootstrap: opening below a regular-file parent must fail.
		log, logErr := os.OpenFile(os.Getenv("SCCACHE_ERROR_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if logErr == nil {
			_ = log.Close()
			fmt.Fprintln(os.Stdout, "UNMANAGED AUTOSTART")
			return 97
		}
		return 2
	}
	defer conn.Close()
	_ = json.NewEncoder(conn).Encode(os.Args[1:])
	if os.Args[1] == "--show-stats" || os.Args[1] == "--stop-server" {
		_, _ = io.Copy(os.Stdout, conn)
		if os.Args[1] == "--show-stats" {
			if address := os.Getenv("INFRA_TEST_SCCACHE_STATS_EXIT"); address != "" {
				barrier, err := net.Dial("unix", address)
				if err != nil {
					return 87
				}
				fmt.Fprintln(barrier, "stats returned")
				_, _ = io.Copy(io.Discard, barrier)
				_ = barrier.Close()
			}
		}
		return 0
	}
	_, _ = io.Copy(io.Discard, conn)
	fmt.Fprintln(os.Stdout, "entered")
	fmt.Fprint(os.Stderr, "compiler diagnostic")
	if os.Args[1] == "signal" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {}
	}
	input, _ := io.ReadAll(os.Stdin)
	_ = json.NewEncoder(os.Stdout).Encode(struct {
		Args  []string
		Input string
		Guard string
	}{os.Args[1:], string(input), os.Getenv("SCCACHE_ERROR_LOG")})
	return 23
}

func heavyLauncher(t *testing.T) (Launcher, []string) {
	t.Helper()
	// Short socket paths are part of the protocol; testing.TempDir includes long test names.
	dir, err := os.MkdirTemp("", "sc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := cacheContext()
	if runtime.GOOS == "darwin" {
		c.Realm = NativeMacOS
	}
	c.PhysicalCache = filepath.Join(dir, "cache")
	c.Executable.Path = binary
	c.Roots = []string{dir}
	c.CollectionTargets = nil
	l := Launcher{Context: c, Helper: HelperCommand{Path: binary, Args: []string{"lease-helper"}}, Timeout: 3 * time.Second}
	env := []string{"INFRA_TEST_SCCACHE_RAW=1", "GORACE=atexit_sleep_ms=0", "GOCOVERDIR=" + dir}
	t.Cleanup(func() { stopFixture(l, env) })
	return l, env
}

func TestHeavyGuestNeverCreatesAndStartupFailureNeverCompiles(t *testing.T) {
	l, env := heavyLauncher(t)
	_, err := l.Run(context.Background(), true, Invocation{Args: []string{"compiler"}, Env: env})
	if err == nil {
		t.Fatal("unprepared guest succeeded")
	}
	layout, _ := l.Context.Plan()
	if _, err := os.Stat(layout.Coordination); !os.IsNotExist(err) {
		t.Fatalf("guest created coordination: %v", err)
	}
	var out strings.Builder
	_, err = l.Run(context.Background(), false, Invocation{Args: []string{"compiler"}, Env: append(env, "INFRA_TEST_SCCACHE_FAIL=1"), Stdout: &out})
	if err == nil || out.Len() != 0 {
		t.Fatalf("startup failure ran compile: %v %q", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(layout.VersionState, "ready.json")); !os.IsNotExist(err) {
		t.Fatalf("failed start published ready: %v", err)
	}
}

func TestHeavyConcurrentColdOwnersForwardAndKeepOneServer(t *testing.T) {
	l, env := heavyLauncher(t)
	layout, _ := l.Context.Plan()
	events, err := net.Listen("unix", filepath.Join(filepath.Dir(l.Context.PhysicalCache), "events"))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	owners := barrier(t, l, "owners")
	env = append(env, "INFRA_TEST_SCCACHE_EVENTS="+events.Addr().String(), "INFRA_TEST_SCCACHE_OWNER_BARRIER="+owners.Addr().String())
	var wg sync.WaitGroup
	errors := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			cmd := managedProcess(l, env, false, "run", "compiler", "arg with space", "", "--flag")
			cmd.Stdin = strings.NewReader("stdin\x00bytes")
			output, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 23 || !strings.Contains(string(output), `"Input":"stdin\u0000bytes"`) || !strings.Contains(string(output), `"Args":["compiler","arg with space","","--flag"]`) {
				errors <- fmt.Errorf("forwarding: %v %s", err, output)
			}
		})
	}

	var waiting []net.Conn
	for range 8 {
		conn, _ := acceptBarrier(t, owners)
		waiting = append(waiting, conn)
		t.Cleanup(func() { _ = conn.Close() })
	}
	for _, conn := range waiting {
		_ = conn.Close()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
	_ = events.(*net.UnixListener).SetDeadline(time.Now().Add(time.Second))
	conn, err := events.Accept()
	if err != nil {
		t.Fatal("no authorized server", err)
	}
	scanner := bufio.NewScanner(conn)
	if !scanner.Scan() {
		t.Fatal("missing server pid")
	}
	pid, _ := strconv.Atoi(scanner.Text())
	if actual := lifetimePID(t, l); actual != pid {
		t.Fatalf("execed server lease owner %d != %d after all launchers exited", actual, pid)
	}
	_ = conn.Close()
	_ = events.(*net.UnixListener).SetDeadline(time.Now())
	if conn, err := events.Accept(); err == nil {
		_ = conn.Close()
		t.Fatal("more than one server started")
	}
	guard, err := os.Lstat(filepath.Join(layout.VersionState, "guard"))
	if err != nil || !guard.Mode().IsRegular() {
		t.Fatalf("guard is not a regular-file parent: %v %v", guard, err)
	}
	if _, err := os.OpenFile(filepath.Join(layout.VersionState, "guard", "no-daemon.log"), os.O_CREATE|os.O_WRONLY, 0600); err == nil {
		t.Fatal("guard permits native autostart log")
	}
}

func TestHeavyRootsRefreshOnlyOnRestart(t *testing.T) {
	l, env := heavyLauncher(t)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		layout, _ := l.Context.Plan()
		body, _ := os.ReadFile(filepath.Join(layout.VersionState, "server.log"))
		t.Fatalf("%v; server log %s", err, body)
	}
	layout, _ := l.Context.Plan()
	before, err := os.ReadFile(filepath.Join(layout.VersionState, "ready.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(filepath.Dir(l.Context.PhysicalCache), "repo")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	l.Context.Roots = []string{root}
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(layout.VersionState, "ready.json"))
	if string(before) != string(after) {
		t.Fatal("new root restarted healthy server")
	}
	if err := l.Restart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	after, _ = os.ReadFile(filepath.Join(layout.VersionState, "ready.json"))
	var ready Readiness
	_ = json.Unmarshal(after, &ready)
	if len(ready.Roots) != 2 || ready.Generation == "" || string(before) == string(after) {
		t.Fatalf("restart did not refresh registered roots: %s", after)
	}
}

// A compiler invocation from a directory in no checkout, such as a registry dependency's source
// under a Cargo home outside any checkout, registers no root and still compiles, the version
// probe Cargo runs first included.
func TestHeavyAnInvocationOutsideACheckoutRegistersNothingAndCompiles(t *testing.T) {
	l, env := heavyLauncher(t)
	outside := filepath.Join(filepath.Dir(l.Context.PhysicalCache), "cargo", "registry", "src", "crate-1.0.0")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	l.Context.Roots = CheckoutRoots(outside, nil)
	var stdout, stderr bytes.Buffer
	code, err := l.Run(context.Background(), false, Invocation{Args: []string{"rustc", "-vV"}, Env: env, Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr})
	if err != nil || code != 23 || !strings.Contains(stdout.String(), `"Args":["rustc","-vV"]`) {
		t.Fatalf("the version probe from outside a checkout: %d, %v\n%s%s", code, err, stdout.String(), stderr.String())
	}
	layout, err := l.Context.Plan()
	if err != nil {
		t.Fatal(err)
	}
	var roots []string
	body, err := os.ReadFile(filepath.Join(layout.VersionState, "roots.json"))
	if err != nil || json.Unmarshal(body, &roots) != nil || slices.Contains(roots, outside) {
		t.Fatalf("an invocation outside a checkout registered %s: %v", body, err)
	}
}

type processRequest struct {
	Launcher Launcher
	Env      []string
	Guest    bool
}

func managedProcess(l Launcher, env []string, guest bool, action string, args ...string) *exec.Cmd {
	body, _ := json.Marshal(processRequest{l, env, guest})
	cmd := exec.Command(l.Helper.Path, append([]string{"managed-run", string(body), action}, args...)...)
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0"}
	for _, entry := range env {
		if strings.HasPrefix(entry, "GOCOVERDIR=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	return cmd
}

func barrier(t *testing.T, l Launcher, name string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(filepath.Dir(l.Context.PhysicalCache), name), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func acceptBarrier(t *testing.T, listener *net.UnixListener) (net.Conn, string) {
	t.Helper()
	_ = listener.SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	return conn, strings.TrimSpace(line)
}

func waitFor(t *testing.T, probe func() (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := until(ctx, probe); err != nil {
		t.Fatal(err)
	}
}

func lifetimePID(t *testing.T, l Launcher) int {
	t.Helper()
	layout, _ := l.Context.Plan()
	file, err := regular(filepath.Join(layout.VersionState, "lifetime"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Len: 0}
	if err := unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock); err != nil {
		t.Fatal(err)
	}
	if lock.Type != unix.F_WRLCK || lock.Pid <= 0 {
		t.Fatal("actual execed server does not hold POSIX lifetime lease")
	}
	return int(lock.Pid)
}

func killServer(t *testing.T, l Launcher) {
	t.Helper()
	pid := lifetimePID(t, l)
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	waitFor(t, func() (bool, error) {
		_, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime"))
		return !held, err
	})
}

func TestHeavyDrainGateBlocksLateReadersAndWaitsForActualLifetime(t *testing.T) {
	l, env := heavyLauncher(t)
	exit := barrier(t, l, "exit")
	env = append(env, "INFRA_TEST_SCCACHE_EXIT="+exit.Addr().String())
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	first := managedProcess(l, env, false, "run", "compiler")
	input, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer inputWriter.Close()
	first.Stdin = input
	output, err := first.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(output)
	line, err := reader.ReadString('\n')
	if err != nil || line != "entered\n" {
		t.Fatalf("first client barrier: %q %v", line, err)
	}
	restart := managedProcess(l, env, false, "restart")
	if err := restart.Start(); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	waitFor(t, func() (bool, error) {
		gate, err := regular(filepath.Join(layout.VersionState, "entry"), false)
		if err != nil {
			return false, err
		}
		defer gate.Close()
		err = unix.Flock(int(gate.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		return errors.Is(err, unix.EWOULDBLOCK), nil
	})
	// The gate probe must itself be bounded while the writer drains the existing client.
	late := l
	late.Timeout = 100 * time.Millisecond
	if err := late.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("late reader bypassed exclusive entry gate")
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	// Its execed client still owns the inherited in-use lease after the launcher dies.
	blocked, err := regular(filepath.Join(layout.VersionState, "in-use"), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(blocked.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("client lease lost with launcher: %v", err)
	}
	_ = blocked.Close()
	_ = inputWriter.Close()
	_, _ = io.Copy(io.Discard, reader)
	stopping, _ := acceptBarrier(t, exit)
	if _, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime")); err != nil || !held {
		t.Fatalf("stop reply released actual server lease early: %v %v", held, err)
	}
	if _, err := os.Stat(filepath.Join(layout.VersionState, "ready.json")); !os.IsNotExist(err) {
		t.Fatal("ready remained published while stopping")
	}
	if err := late.Ensure(context.Background(), false, env); err == nil {
		t.Fatal("replacement overlapped stopping server")
	}
	_ = stopping.Close()
	if err := restart.Wait(); err != nil {
		t.Fatalf("restart after actual lifetime release: %v", err)
	}
	if err := l.Ensure(context.Background(), true, env); err != nil {
		t.Fatal(err)
	}
	// Avoid holding the replacement at its cleanup stop barrier.
	_ = exit.Close()
}

func TestHeavyServerOwnsLeaseAfterOwnerExitAndBeforeReadiness(t *testing.T) {
	l, env := heavyLauncher(t)
	start := barrier(t, l, "start")
	blockedEnv := append(env, "INFRA_TEST_SCCACHE_START="+start.Addr().String())
	owner := managedProcess(l, blockedEnv, false, "ensure")
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	startup, pidText := acceptBarrier(t, start)
	defer startup.Close()
	pid, _ := strconv.Atoi(pidText)
	if got := lifetimePID(t, l); got != pid {
		t.Fatalf("lease belongs to helper rather than exec target: %d != %d", got, pid)
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()
	short := l
	short.Timeout = 100 * time.Millisecond
	if err := short.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("guest attached before readiness")
	}
	if err := short.Ensure(context.Background(), false, env); err == nil {
		t.Fatal("owner overlapped startup orphan")
	}
	if got := lifetimePID(t, l); got != pid {
		t.Fatal("server lease did not survive owner death")
	}
	killServer(t, l)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal("repair after actual orphan termination", err)
	}
	// A normally exiting launcher also leaves the actual foreground process owning the lease.
	command := managedProcess(l, env, false, "ensure")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if lifetimePID(t, l) == pid {
		t.Fatal("dead server was adopted")
	}
}

func TestHeavyLossBeforeNativeConnectCannotAutostart(t *testing.T) {
	l, env := heavyLauncher(t)
	connect := barrier(t, l, "connect")
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	command := managedProcess(l, append(env, "INFRA_TEST_SCCACHE_CONNECT="+connect.Addr().String()), true, "run", "compiler")
	var output strings.Builder
	command.Stdout = &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	waiting, _ := acceptBarrier(t, connect)
	killServer(t, l)
	_ = waiting.Close()
	err := command.Wait()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || output.Len() != 0 {
		t.Fatalf("native autostart succeeded after readiness loss: %v %q", err, output.String())
	}
	if err := l.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("guest repaired dead server")
	}
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal("owner failed to repair stale socket", err)
	}
}

func TestHeavyReplacedEndpointAndIncompatibleRecordFailClosed(t *testing.T) {
	l, env := heavyLauncher(t)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	pid := lifetimePID(t, l)
	publicationPath := filepath.Join(layout.VersionState, "publication.json")
	original, err := os.ReadFile(publicationPath)
	if err != nil {
		t.Fatal(err)
	}
	var incompatible Publication
	_ = json.Unmarshal(original, &incompatible)
	incompatible.Protocol++
	if err := atomicRecord(publicationPath, incompatible); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(context.Background(), false, env); err == nil {
		t.Fatal("incompatible protocol adopted")
	}
	if lifetimePID(t, l) != pid {
		t.Fatal("incompatible record stopped server")
	}
	if err := os.WriteFile(publicationPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(layout.Socket); err != nil {
		t.Fatal(err)
	}
	foreign, err := net.ListenUnix("unix", &net.UnixAddr{Name: layout.Socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if err := l.Ensure(context.Background(), false, env); err == nil {
		t.Fatal("replaced socket adopted or stopped")
	}
	if lifetimePID(t, l) != pid {
		t.Fatal("unreachable owned server lost lifetime lease")
	}
	// No native command may connect to the substituted endpoint after failed validation.
	_ = foreign.SetDeadline(time.Now())
	if conn, err := foreign.Accept(); err == nil {
		_ = conn.Close()
	} // liveEvidence's connection only
	if err := l.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("guest adopted substituted endpoint")
	}
	killServer(t, l)
	_ = foreign.Close()
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal("repair after replacement removed", err)
	}
}

func TestHeavyPassiveCommandsNeverPrepareAndInvalidCommandsNeverCompile(t *testing.T) {
	l, env := heavyLauncher(t)
	for _, args := range [][]string{{"--show-stats"}, {"-s"}, {"-V"}, {"--stats-format=json", "--show-stats"}, {"--stats-format", "json", "--show-stats"}, {"--show-adv-stats"}, {"--version"}, {"--start-server"}, {"--stop-server"}, {"--dist-auth"}} {
		var out strings.Builder
		if _, err := l.Run(context.Background(), false, Invocation{Args: args, Env: env, Stdout: &out}); err == nil || out.Len() != 0 {
			t.Fatalf("unprepared passive/control command ran %v: %v %s", args, err, out.String())
		}
	}
	layout, _ := l.Context.Plan()
	if _, err := os.Stat(layout.Coordination); !os.IsNotExist(err) {
		t.Fatalf("passive/control command created state: %v", err)
	}
}

func TestHeavyGuardAndConfigurationMustRemainValidated(t *testing.T) {
	for _, name := range []string{"guard", "config"} {
		t.Run(name, func(t *testing.T) {
			l, env := heavyLauncher(t)
			if err := l.Ensure(context.Background(), false, env); err != nil {
				t.Fatal(err)
			}
			layout, _ := l.Context.Plan()
			path := filepath.Join(layout.VersionState, name)
			before, err := os.ReadFile(filepath.Join(layout.VersionState, "ready.json"))
			if err != nil {
				t.Fatal(err)
			}
			if name == "guard" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(path, []byte("[dist]\nscheduler_url = 'http://foreign'\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			if _, err := l.Run(context.Background(), true, Invocation{Args: []string{"compiler"}, Env: env, Stdout: &out}); err == nil || out.Len() != 0 {
				t.Fatalf("guest used unvalidated %s: %v %q", name, err, out.String())
			}
			after, _ := os.ReadFile(filepath.Join(layout.VersionState, "ready.json"))
			if string(before) != string(after) {
				t.Fatal("guest repaired state")
			}
			// Restore only this test's corruption so cleanup can request the owned server's shutdown.
			if name == "guard" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			file, err := regular(path, true)
			if err != nil {
				t.Fatal(err)
			}
			_ = file.Close()
		})
	}
}

func TestHeavyOwnerPreparesMissingParentsAndKeepsAuthoritiesStable(t *testing.T) {
	l, env := heavyLauncher(t)
	l.Context.PhysicalCache = filepath.Join(filepath.Dir(l.Context.PhysicalCache), "missing", "cache")
	t.Cleanup(func() { stopFixture(l, env) })
	layout, _ := l.Context.Plan()
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal("owner could not prepare admitted missing descendants", err)
	}
	if _, err := os.Stat(l.Context.PhysicalCache); !os.IsNotExist(err) {
		t.Fatal("the owner made the payload sccache makes itself", err)
	}
	authorities := map[string]string{}
	for _, name := range []string{"entry", "in-use", "lifetime", "roots.lock"} {
		id, err := fileIdentity(filepath.Join(layout.VersionState, name), 0)
		if err != nil {
			t.Fatal(err)
		}
		authorities[name] = id
	}
	if err := os.Mkdir(l.Context.PhysicalCache, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(l.Context.PhysicalCache, "entry")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := l.Restart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	for name, before := range authorities {
		id, err := fileIdentity(filepath.Join(layout.VersionState, name), 0)
		if err != nil || id != before {
			t.Fatalf("authority %s replaced: %q != %q (%v)", name, id, before, err)
		}
	}
	body, err := os.ReadFile(sentinel)
	if err != nil || string(body) != "untouched" {
		t.Fatalf("a restart changed the payload: %s %v", body, err)
	}
	if err := l.Stop(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func TestHeavyHelperTerminationFailsWithoutClientAndReleasesLifetime(t *testing.T) {
	l, env := heavyLauncher(t)
	helper := barrier(t, l, "helper")
	command := managedProcess(l, append(env, "INFRA_TEST_SCCACHE_HELPER="+helper.Addr().String()), false, "run", "compiler")
	var stdout, stderr strings.Builder
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	held, pidText := acceptBarrier(t, helper)
	defer held.Close()
	pid, parseErr := strconv.Atoi(pidText)
	if parseErr != nil || pid <= 0 {
		t.Fatalf("invalid helper pid %q", pidText)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "exited before readiness") {
		t.Fatalf("dead helper ran client: %v %q %q", err, stdout.String(), stderr.String())
	}
	layout, _ := l.Context.Plan()
	if _, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime")); err != nil || held {
		t.Fatalf("dead helper retained lease %v %v", held, err)
	}
	if _, err := os.Stat(filepath.Join(layout.VersionState, "ready.json")); !os.IsNotExist(err) {
		t.Fatal("dead helper published readiness", err)
	}
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal("could not recover helper failure", err)
	}
}

func TestHeavyForeignListenerWithoutLeaseIsPreserved(t *testing.T) {
	l, env := heavyLauncher(t)
	layout, _ := l.Context.Plan()
	if err := prepare(layout); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", layout.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	before, err := fileIdentity(layout.Socket, os.ModeSocket)
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if _, err := l.Run(context.Background(), false, Invocation{Args: []string{"compiler"}, Env: env, Stdout: &output}); err == nil || output.Len() != 0 {
		t.Fatalf("foreign endpoint accepted: %v %s", err, output.String())
	}
	after, err := fileIdentity(layout.Socket, os.ModeSocket)
	if err != nil || before != after {
		t.Fatalf("foreign endpoint replaced: %v", err)
	}
	for _, name := range []string{"publication.json", "ready.json", "lifetime", "guard"} {
		if _, err := os.Stat(filepath.Join(layout.VersionState, name)); !os.IsNotExist(err) {
			t.Fatalf("foreign endpoint adopted via %s: %v", name, err)
		}
	}
}

func TestHeavyClientForwardsStderrAndSignalStatus(t *testing.T) {
	l, env := heavyLauncher(t)
	var stdout, stderr strings.Builder
	code, err := l.Run(context.Background(), false, Invocation{Args: []string{"compiler", "--show-stats"}, Env: env, Stdin: strings.NewReader("compiler stdin"), Stdout: &stdout, Stderr: &stderr})
	if err != nil || code != 23 || stderr.String() != "compiler diagnostic" || !strings.Contains(stdout.String(), `"Input":"compiler stdin"`) {
		t.Fatalf("stream/status forwarding: %d %v %q %q", code, err, stdout.String(), stderr.String())
	}
	code, err = l.Run(context.Background(), false, Invocation{Args: []string{"signal"}, Env: env})
	if err != nil || code != 128+int(syscall.SIGTERM) {
		t.Fatalf("signal status: %d %v", code, err)
	}
}

func TestHeavyStartupCannotPublishAfterLosingLifetimeEvidence(t *testing.T) {
	l, env := heavyLauncher(t)
	stats := barrier(t, l, "stats")
	env = append(env, "INFRA_TEST_SCCACHE_STATS_EXIT="+stats.Addr().String())
	layout, _ := l.Context.Plan()
	if err := prepare(layout); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- l.writer(ctx, layout, env, false, false) }()
	waiting, _ := acceptBarrier(t, stats)
	killServer(t, l)
	_ = waiting.Close()
	if err := <-result; err == nil {
		t.Fatal("published readiness from statistics after actual server lifetime ended")
	}
	if _, err := os.Stat(filepath.Join(layout.VersionState, "ready.json")); !os.IsNotExist(err) {
		t.Fatal("lost startup evidence published ready record", err)
	}
}

func TestHeavyRootRegistryFailureDoesNotAttemptServerRepair(t *testing.T) {
	l, env := heavyLauncher(t)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	pid := lifetimePID(t, l)
	if err := os.WriteFile(filepath.Join(layout.VersionState, "roots.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	l.Timeout = 100 * time.Millisecond
	if err := l.Ensure(context.Background(), false, env); err == nil || !strings.Contains(err.Error(), "malformed sccache record") {
		t.Fatalf("registry diagnostic replaced by repair: %v", err)
	}
	if lifetimePID(t, l) != pid {
		t.Fatal("registry error restarted healthy server")
	}
}

func TestHeavyDiagnosticsCannotAliasLifetimeAuthority(t *testing.T) {
	l, env := heavyLauncher(t)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	if err := l.Stop(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	log := filepath.Join(layout.VersionState, "server.log")
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(layout.VersionState, "lifetime"), log); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if _, err := l.Run(context.Background(), false, Invocation{Args: []string{"compiler"}, Env: env, Stdout: &output}); err == nil || output.Len() != 0 {
		t.Fatalf("diagnostics reused locked inode: %v %s", err, output.String())
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
}

func stopFixture(l Launcher, env []string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = l.Stop(ctx, env)
	layout, err := l.Context.Plan()
	if err != nil {
		return
	}
	// This unique temporary authority belongs only to this fixture. Reap its server on assertion failure too.
	file, err := os.OpenFile(filepath.Join(layout.VersionState, "lifetime"), os.O_RDWR, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Len: 0}
	if unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock) == nil && lock.Type == unix.F_WRLCK && lock.Pid > 0 {
		process, err := os.FindProcess(int(lock.Pid))
		if err == nil {
			_ = process.Kill()
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = until(cleanupCtx, func() (bool, error) {
			lock.Type = unix.F_WRLCK
			err := unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock)
			return lock.Type == unix.F_UNLCK, err
		})
	}
}

func TestHeavyStartupRejectsAbsentServerStatisticsBeforeClient(t *testing.T) {
	for _, field := range []string{"effective_cache_mode", "version", "cache_location", "basedirs", "max_cache_size"} {
		t.Run(field, func(t *testing.T) {
			l, env := heavyLauncher(t)
			var output strings.Builder
			_, err := l.Run(context.Background(), false, Invocation{Args: []string{"compiler"}, Env: append(env, "INFRA_TEST_SCCACHE_NULL_STAT="+field), Stdout: &output})
			if err == nil || output.Len() != 0 {
				t.Fatalf("startup accepted null %s and ran compile: %v %s", field, err, output.String())
			}
			layout, _ := l.Context.Plan()
			if _, err := os.Stat(filepath.Join(layout.VersionState, "ready.json")); !os.IsNotExist(err) {
				t.Fatal("unvalidated server published ready", err)
			}
			if err := l.Ensure(context.Background(), false, env); err != nil {
				t.Fatal("could not repair failed startup", err)
			}
		})
	}
}

func TestHeavySameVersionCatalogsAttachAndRestartPrunesRemovedRoots(t *testing.T) {
	for _, replacement := range []string{"removed", "symlink"} {
		t.Run(replacement, func(t *testing.T) {
			l, env := heavyLauncher(t)
			oldRoot := filepath.Join(filepath.Dir(l.Context.PhysicalCache), "old")
			if err := os.Mkdir(oldRoot, 0700); err != nil {
				t.Fatal(err)
			}
			l.Context.Roots = []string{oldRoot}
			if err := l.Ensure(context.Background(), false, env); err != nil {
				t.Fatal(err)
			}
			pid := lifetimePID(t, l)
			layout, _ := l.Context.Plan()
			other := l
			other.Context.Executable.SHA256 = strings.Repeat("b", 64)
			other.Context.Executable.FileID = "another-verified-catalog"
			other.Context.Roots = []string{filepath.Dir(l.Context.PhysicalCache)}
			other.Context.BudgetBytes = 2 << 30
			if err := other.Ensure(context.Background(), false, env); err != nil {
				t.Fatal("same version catalog split managed ownership", err)
			}
			if lifetimePID(t, l) != pid {
				t.Fatal("catalog change restarted healthy server")
			}
			if err := os.Remove(oldRoot); err != nil {
				t.Fatal(err)
			}
			if replacement == "symlink" {
				if err := os.Symlink(other.Context.Roots[0], oldRoot); err != nil {
					t.Fatal(err)
				}
			}
			if err := other.Restart(context.Background(), env); err != nil {
				t.Fatal(err)
			}
			var r Readiness
			if err := readRecord(filepath.Join(layout.VersionState, "ready.json"), &r); err != nil {
				t.Fatal(err)
			}
			if len(r.Roots) != 1 || r.Roots[0] != other.Context.Roots[0] || r.BudgetBytes != other.Context.BudgetBytes {
				t.Fatalf("restart kept dead root or ignored current budget: %+v", r)
			}
		})
	}
}

func TestHeavyReplacedLifetimeAuthorityCannotOverlapExistingServer(t *testing.T) {
	l, env := heavyLauncher(t)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	pid := lifetimePID(t, l)
	layout, _ := l.Context.Plan()
	lease := filepath.Join(layout.VersionState, "lifetime")
	saved := lease + ".original"
	if err := os.Rename(lease, saved); err != nil {
		t.Fatal(err)
	}
	file, err := regular(lease, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	t.Cleanup(func() {
		stopFixture(l, env)
		_ = os.Remove(lease)
		_ = os.Rename(saved, lease)
		process, _ := os.FindProcess(pid)
		_ = process.Kill()
		waitFor(t, func() (bool, error) { _, held, err := leaseEvidence(lease); return !held, err })
	})
	if err := os.Remove(layout.Socket); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(context.Background(), false, env); err == nil || !strings.Contains(err.Error(), "authority") {
		t.Errorf("lost authority allowed overlapping replacement: %v", err)
	}
}

func TestHeavyRecordPublicationRejectsOversizeBeforeWriting(t *testing.T) {
	l, _ := heavyLauncher(t)
	layout, _ := l.Context.Plan()
	if err := prepare(layout); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(layout.VersionState, "record.json")
	if err := atomicRecord(path, strings.Repeat("x", 64<<10)); err == nil {
		t.Fatal("published record that the reader refuses")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("oversized publication created state", err)
	}
}

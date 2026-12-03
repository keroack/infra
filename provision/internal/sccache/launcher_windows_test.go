//go:build windows

package sccache

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type windowsRequest struct {
	Launcher Launcher
	Env      []string
	Action   string
	Args     []string
}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "managed" {
		var r windowsRequest
		if err := json.Unmarshal([]byte(os.Args[2]), &r); err != nil {
			panic(err)
		}
		var err error
		code := 0
		switch r.Action {
		case "ensure":
			err = r.Launcher.Ensure(context.Background(), false, r.Env)
		case "helper":
			err = ExecServer(r.Launcher.Context.Executable.Path)
		default:
			code, err = r.Launcher.Run(context.Background(), false, Invocation{Args: r.Args, Env: r.Env, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
		os.Exit(code)
	}
	if os.Getenv("INFRA_TEST_SCCACHE_FAKE") == "1" {
		os.Exit(windowsSccache())
	}
	os.Exit(m.Run())
}

func windowsBarrier(key string) error {
	address := os.Getenv(key)
	if address == "" {
		return nil
	}
	conn, err := net.DialTimeout("tcp4", address, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintln(conn, os.Getpid())
	_, err = io.Copy(io.Discard, conn)
	return err
}

func windowsSccache() int {
	address := "127.0.0.1:" + os.Getenv("SCCACHE_SERVER_PORT")
	if os.Getenv("SCCACHE_START_SERVER") == "1" {
		if len(os.Args) != 1 || os.Getenv("SCCACHE_NO_DAEMON") != "1" || os.Getenv("SCCACHE_IDLE_TIMEOUT") != "0" || os.Getenv("SCCACHE_ERROR_LOG") != "" || os.Getenv("KEROACK_SCCACHE_ACTIVE") != "" {
			return 90
		}
		if err := windowsBarrier("INFRA_TEST_SCCACHE_SERVER_BARRIER"); err != nil {
			return 91
		}
		listener, err := net.Listen("tcp4", address)
		if err != nil {
			return 92
		}
		defer listener.Close()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return 93
			}
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			line, _ := bufio.NewReader(conn).ReadString('\n')
			if line == "stats\n" {
				// As sccache 0.19.0 reads its base directories, skipping empty entries (src/config.rs).
				roots := []string{}
				for _, root := range strings.Split(os.Getenv("SCCACHE_BASEDIRS"), ";") {
					if root != "" {
						roots = append(roots, strings.ToLower(strings.ReplaceAll(root, `\`, "/"))+"/")
					}
				}
				budget, _ := strconv.ParseUint(os.Getenv("SCCACHE_CACHE_SIZE"), 10, 64)
				_ = json.NewEncoder(conn).Encode(map[string]any{"version": "0.19.0", "cache_location": "Local disk: " + strconv.Quote(os.Getenv("SCCACHE_DIR")), "max_cache_size": budget, "basedirs": roots, "effective_cache_mode": "ReadWrite"})
			}
			_ = conn.Close()
			if line == "stop\n" {
				_ = listener.Close()
				if err := windowsBarrier("INFRA_TEST_SCCACHE_STOP_BARRIER"); err != nil {
					return 94
				}
				return 0
			}
		}
	}
	if len(os.Args) > 1 && (os.Args[1] == "--show-stats" || os.Args[1] == "--stop-server") {
		conn, err := net.DialTimeout("tcp4", address, time.Second)
		if err != nil {
			return 95
		}
		defer conn.Close()
		if os.Args[1] == "--show-stats" {
			fmt.Fprintln(conn, "stats")
			_, _ = io.Copy(os.Stdout, conn)
		} else {
			fmt.Fprintln(conn, "stop")
			_, _ = io.Copy(io.Discard, conn)
		}
		return 0
	}
	if err := windowsBarrier("INFRA_TEST_SCCACHE_CLIENT_BARRIER"); err != nil {
		return 96
	}
	_, _ = io.Copy(os.Stdout, os.Stdin)
	_ = json.NewEncoder(os.Stdout).Encode(os.Args[1:])
	fmt.Fprintln(os.Stderr, "compiler stderr")
	code, _ := strconv.ParseUint(os.Getenv("INFRA_TEST_SCCACHE_EXIT"), 10, 32)
	return int(code)
}

func windowsFixture(t *testing.T, real bool) (Launcher, []string) {
	t.Helper()
	root := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"INFRA_TEST_SCCACHE_FAKE=1"}
	if real {
		binary = os.Getenv("KEROACK_TEST_WINDOWS_SCCACHE")
		if binary == "" {
			t.Skip("native real-binary qualification requires KEROACK_TEST_WINDOWS_SCCACHE at the pinned 0.19.0 executable")
		}
		env = nil
	}
	// Exercise native executable paths containing spaces and Unicode, with no shell.
	target := filepath.Join(root, "compiler café λ.exe")
	body, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(body)

	if real {
		data, err := os.ReadFile(filepath.Join("..", "..", "catalog.json"))
		if err != nil {
			t.Fatal(err)
		}
		var catalog struct {
			Artifacts []struct {
				ID, Version   string
				CriticalFiles []struct{ Path, SHA256 string } `json:"critical_files"`
			}
		}
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatal(err)
		}
		asset := map[string]string{"amd64": "sccache-windows-x64", "arm64": "sccache-windows-arm64"}[runtime.GOARCH]
		verified := false
		for _, artifact := range catalog.Artifacts {
			if artifact.ID == asset {
				for _, file := range artifact.CriticalFiles {
					if file.Path == "sccache.exe" && file.SHA256 == hex.EncodeToString(digest[:]) {
						verified = true
					}
				}
			}
		}
		if !verified {
			t.Fatal("real qualification executable is not the catalog-pinned native asset")
		}
		for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP"} {
			if value, ok := os.LookupEnv(key); ok {
				env = append(env, key+"="+value)
			}
		}
	}
	if err := os.WriteFile(target, body, 0700); err != nil {
		t.Fatal(err)
	}
	c := cacheContext()
	c.PhysicalCache = filepath.Join(root, "cache")
	c.CollectionTargets = []string{c.PhysicalCache}
	c.Roots = []string{root}
	c.Realm = NativeWindows
	id, err := fileIdentity(target, 0)
	if err != nil {
		t.Fatal(err)
	}
	c.Executable = ExecutableIdentity{Path: target, SHA256: hex.EncodeToString(digest[:]), FileID: id}
	l := Launcher{Context: c, Timeout: 5 * time.Second}
	t.Cleanup(func() {
		_ = l.Stop(context.Background(), env)
		layout, _ := c.Plan()
		var owner endpointRecord
		if readRecord(filepath.Join(layout.VersionState, "endpoint.json"), &owner) == nil && owner.PID != 0 {
			created, image, err := processStamp(owner.PID)
			if err == nil && created == owner.Created && image == id {
				process, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, owner.PID)
				if err == nil {
					_ = windows.TerminateProcess(process, 0)
					_, _ = windows.WaitForSingleObject(process, 5000)
					_ = windows.CloseHandle(process)
				}
			}
		}
		// Remove only this fixture's user-wide reservation, under the native gate.
		authority, err := endpointAuthority()
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		gate, err := lockFile(ctx, filepath.Join(authority, "entry"), false, true)
		if err != nil {
			return
		}
		defer gate.Close()
		registry, err := readRegistry(authority)
		if err != nil {
			return
		}
		delete(registry.Claims, layout.VersionState)
		_ = atomicRecord(filepath.Join(authority, "ports.json"), registry)
	})
	return l, env
}

func windowsManaged(t *testing.T, l Launcher, env []string, action string, args ...string) *exec.Cmd {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(windowsRequest{l, env, action, args})
	return exec.Command(binary, "managed", string(body))
}

func nativeBarrier(t *testing.T) *net.TCPListener {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func nativeAccept(t *testing.T, listener *net.TCPListener) (net.Conn, int) {
	t.Helper()
	_ = listener.SetDeadline(time.Now().Add(8 * time.Second))
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	text, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		t.Fatal(err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	// Retain the process handle so failure cleanup cannot target a reused PID.
	t.Cleanup(func() {
		_ = windows.TerminateProcess(process, 0)
		_, _ = windows.WaitForSingleObject(process, 5000)
		_ = windows.CloseHandle(process)
	})
	return conn, pid
}

func nativeWait(t *testing.T, probe func() (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := until(ctx, probe); err != nil {
		t.Fatal(err)
	}
}

func assertSharingHeld(t *testing.T, path string) {
	t.Helper()
	file, err := openAuthority(path, false, windows.GENERIC_WRITE, 0)
	if file != nil {
		_ = file.Close()
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("child did not retain sharing restriction: %v", err)
	}
}

func TestHeavyWindowsClientInheritanceSurvivesParentAndForwardsStreams(t *testing.T) {
	l, env := windowsFixture(t, false)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	barrier := nativeBarrier(t)
	blocked := append(append([]string{}, env...), "INFRA_TEST_SCCACHE_CLIENT_BARRIER="+barrier.Addr().String())
	command := windowsManaged(t, l, blocked, "run", "compiler")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer command.Process.Kill()
	conn, pid := nativeAccept(t, barrier)
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	_ = command.Process.Kill()
	_ = command.Wait()
	assertSharingHeld(t, filepath.Join(layout.VersionState, "in-use"))
	_ = conn.Close()
	state, err := windows.WaitForSingleObject(child, 8000)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("actual child did not exit: %d, %v", state, err)
	}
	nativeWait(t, func() (bool, error) {
		_, held, err := leaseEvidence(filepath.Join(layout.VersionState, "in-use"))
		return !held, err
	})
	for _, code := range []uint32{3010, 0xc0000005} {
		var stdout, stderr bytes.Buffer
		args := []string{"compiler café", `C:\path with spaces\`, "λ", `a"b`}
		got, err := l.Run(context.Background(), false, Invocation{Args: args, Env: append(append([]string{}, env...), fmt.Sprintf("INFRA_TEST_SCCACHE_EXIT=%d", code)), Stdin: strings.NewReader("stdin token\n"), Stdout: &stdout, Stderr: &stderr})
		encoded, _ := json.Marshal(args)
		if err != nil || uint32(got) != code || stdout.String() != "stdin token\n"+string(encoded)+"\n" || stderr.String() != "compiler stderr\n" {
			t.Fatalf("native forwarding lost: %d, %v, %q, %q", got, err, &stdout, &stderr)
		}
	}
}

func TestHeavyWindowsServerInheritanceBeforeAndAfterLauncherExit(t *testing.T) {
	for _, beforeReady := range []bool{true, false} {
		t.Run(strconv.FormatBool(beforeReady), func(t *testing.T) {
			l, env := windowsFixture(t, false)
			var conn net.Conn
			var barrier *net.TCPListener
			if beforeReady {
				barrier = nativeBarrier(t)
				env = append(env, "INFRA_TEST_SCCACHE_SERVER_BARRIER="+barrier.Addr().String())
			}
			command := windowsManaged(t, l, env, "ensure")
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			defer command.Process.Kill()
			layout, _ := l.Context.Plan()
			if beforeReady {
				conn, _ = nativeAccept(t, barrier)
				_ = command.Process.Kill()
				_ = command.Wait()
			} else if err := command.Wait(); err != nil {
				t.Fatal(err)
			}
			assertSharingHeld(t, filepath.Join(layout.VersionState, "lifetime"))
			if beforeReady {
				short := l
				short.Timeout = 100 * time.Millisecond
				if err := short.Restart(context.Background(), env); err == nil {
					t.Fatal("overlapped orphan foreground server")
				}
				_ = conn.Close()
				layout, _ = endpointLayout(layout)
				nativeWait(t, func() (bool, error) {
					c, err := net.DialTimeout("tcp4", endpointAddress(layout), time.Second)
					if err != nil {
						return false, nil
					}
					_ = c.Close()
					return true, nil
				})
				// Startup orphans have no readiness and cannot be adopted/stopped by repair.
				client, _ := clientEnvironment(l.Context, layout, env)
				stop := exec.Command(l.Context.Executable.Path, "--stop-server")
				stop.Env = client
				if err := stop.Run(); err != nil {
					t.Fatal(err)
				}
			} else if err := l.Stop(context.Background(), env); err != nil {
				t.Fatal(err)
			}
			nativeWait(t, func() (bool, error) {
				_, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime"))
				return !held, err
			})
		})
	}
}

func TestHeavyWindowsDrainExcludesLateReadersUntilActualServerExit(t *testing.T) {
	l, env := windowsFixture(t, false)
	barrier := nativeBarrier(t)
	env = append(env, "INFRA_TEST_SCCACHE_STOP_BARRIER="+barrier.Addr().String())
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	use, err := lockFile(context.Background(), filepath.Join(layout.VersionState, "in-use"), false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer use.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- l.Stop(context.Background(), env) }()
	nativeWait(t, func() (bool, error) {
		f, err := openAuthority(filepath.Join(layout.VersionState, "entry"), false, windows.GENERIC_READ, windows.FILE_SHARE_READ)
		if f != nil {
			_ = f.Close()
		}
		return errors.Is(err, windows.ERROR_SHARING_VIOLATION), nil
	})
	short := l
	short.Timeout = 100 * time.Millisecond
	if err := short.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("late reader crossed writer's drain gate")
	}
	select {
	case err := <-stopped:
		t.Fatalf("writer did not drain reader: %v", err)
	default:
	}
	_ = use.Close()
	conn, _ := nativeAccept(t, barrier)
	assertSharingHeld(t, filepath.Join(layout.VersionState, "lifetime"))
	select {
	case err := <-stopped:
		t.Fatalf("shutdown reply was mistaken for actual exit: %v", err)
	default:
	}
	_ = conn.Close()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestHeavyWindowsEndpointReservationsAreConcurrentAndCatalogIndependent(t *testing.T) {
	root := t.TempDir()
	authority := filepath.Join(root, "user-authority")
	base := cacheContext()
	base.Realm = NativeWindows
	base.PhysicalCache = filepath.Join(root, "shared")
	base.CollectionTargets = nil
	first, _ := base.Plan()
	other := base
	other.Executable.Path = filepath.Join(root, "other-catalog", "sccache.exe")
	other.Roots = []string{root}
	second, _ := other.Plan()
	if first != second {
		t.Fatal("catalog layout split physical endpoint authority")
	}
	var wg sync.WaitGroup
	ports := make(chan uint16, 12)
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := base
			if i >= 6 {
				c.PhysicalCache += strconv.Itoa(i)
			}
			l, _ := c.Plan()
			if err := prepare(l); err != nil {
				errs <- err
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			l, _, err := reserveEndpoint(ctx, l, authority)
			if err != nil {
				errs <- err
				return
			}
			ports <- l.Port
		}(i)
	}
	wg.Wait()
	close(ports)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	counts := make(map[uint16]int)
	for port := range ports {
		counts[port]++
	}
	if len(counts) != 7 {
		t.Fatalf("concurrent allocators reused or split endpoints: %v", counts)
	}
	shared := 0
	for _, count := range counts {
		if count == 6 {
			shared++
		}
	}
	if shared != 1 {
		t.Fatalf("one physical cache acquired multiple reservations: %v", counts)
	}
	registry, err := readRegistry(authority)
	if err != nil {
		t.Fatal(err)
	}
	registry.Protocol++
	if err := atomicRecord(filepath.Join(authority, "ports.json"), registry); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reserveEndpoint(context.Background(), first, authority); err == nil {
		t.Fatal("adopted incompatible user authority")
	}
}

func TestHeavyWindowsContendedEndpointAndPrerequisitesFailClosed(t *testing.T) {
	l, env := windowsFixture(t, false)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	if err := l.Stop(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	layout, err := endpointLayout(layout)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", endpointAddress(layout))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := l.Restart(context.Background(), env); err == nil {
		t.Fatal("replaced or adopted a foreign listener")
	}
	conn, err := net.DialTimeout("tcp4", endpointAddress(layout), time.Second)
	if err != nil {
		t.Fatal("foreign listener was damaged")
	}
	_ = conn.Close()
	for _, realm := range []Realm{NativeLinux, NativeMacOS, DesktopLinux} {
		bad := l
		bad.Context.Realm = realm
		if err := bad.Ensure(context.Background(), false, env); err == nil {
			t.Fatal("accepted unsupported Windows realm")
		}
	}
	if err := ExecServer(l.Context.Executable.Path); err == nil {
		t.Fatal("unguarded helper invocation accepted")
	}
	fresh, _ := windowsFixture(t, false)
	for _, entry := range []string{"sCcAcHe_LoG=debug", "sccache_server_port=\x00", "MALFORMED"} {
		if err := fresh.Ensure(context.Background(), false, []string{entry}); err == nil {
			t.Fatal("accepted malformed native environment")
		}
	}
	state, _ := fresh.Context.Plan()
	if _, err := os.Stat(state.Coordination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("prerequisite failure mutated authority")
	}
}

func TestHeavyWindowsAdditionalInheritanceContainsOnlyIntendedLease(t *testing.T) {
	l, env := windowsFixture(t, false)
	root := t.TempDir()
	use, err := lockFile(context.Background(), filepath.Join(root, "in-use"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer use.Close()
	sentinel, err := lockFile(context.Background(), filepath.Join(root, "unrelated"), true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer sentinel.Close()
	if err := windows.SetHandleInformation(windows.Handle(sentinel.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		t.Fatal(err)
	}
	barrier := nativeBarrier(t)
	env = append(env, "INFRA_TEST_SCCACHE_CLIENT_BARRIER="+barrier.Addr().String())
	done := make(chan error, 1)
	go func() {
		_, err := runClient(context.Background(), l.Context.Executable.Path, Invocation{Args: []string{"compiler"}}, &session{use: use, env: env})
		done <- err
	}()
	conn, _ := nativeAccept(t, barrier)
	if _, err := use.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("launcher retained its own inherited copy: %v", err)
	}
	assertSharingHeld(t, filepath.Join(root, "in-use"))
	_ = sentinel.Close()
	file, err := openAuthority(filepath.Join(root, "unrelated"), false, windows.GENERIC_WRITE, 0)
	if err != nil {
		t.Fatalf("unintended inheritable handle leaked to child: %v", err)
	}
	_ = file.Close()
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestHeavyWindowsHelperTransfersAndClosesLifetimeCopy(t *testing.T) {
	l, env := windowsFixture(t, false)
	layout, _ := l.Context.Plan()
	if err := prepare(layout); err != nil {
		t.Fatal(err)
	}
	layout, err := serverLayout(context.Background(), layout)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := lockFile(context.Background(), filepath.Join(layout.VersionState, "lifetime"), true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	barrier := nativeBarrier(t)
	env = append(env, "INFRA_TEST_SCCACHE_SERVER_BARRIER="+barrier.Addr().String())
	env, err = serverEnvironment(l.Context, layout, env)
	if err != nil {
		t.Fatal(err)
	}
	helper := windowsManaged(t, l, nil, "helper")
	helper.Env = env
	// The helper's only copy is its standard input; no duplicate extra handle.
	helper.Stdin = lease
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer helper.Process.Kill()
	_ = lease.Close()
	conn, pid := nativeAccept(t, barrier)
	_ = helper.Process.Kill()
	_ = helper.Wait()
	assertSharingHeld(t, filepath.Join(layout.VersionState, "lifetime"))
	process, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	_ = conn.Close()
	if err := windows.TerminateProcess(process, 0); err != nil {
		t.Fatal(err)
	}
	state, err := windows.WaitForSingleObject(process, 8000)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatal("actual foreground child did not exit", err)
	}
	file, err := openAuthority(filepath.Join(layout.VersionState, "lifetime"), false, windows.GENERIC_WRITE, 0)
	if err != nil {
		t.Fatalf("lease survived actual process exit: %v", err)
	}
	_ = file.Close()
}

// These witnesses intentionally skip without supplied pinned native binaries.
// A cross-compile, a stand-in, or a successful skip never qualifies activation.
func TestHeavyWindowsRealServerLifetimeSurvivesLauncherExit(t *testing.T) {
	l, env := windowsFixture(t, true)
	command := windowsManaged(t, l, env, "ensure")
	var diagnostic bytes.Buffer
	command.Stderr = &diagnostic
	if err := command.Run(); err != nil {
		t.Fatalf("native real server start: %v: %s", err, &diagnostic)
	}
	layout, _ := l.Context.Plan()
	layout, err := endpointLayout(layout)
	if err != nil {
		t.Fatal(err)
	}
	assertSharingHeld(t, filepath.Join(layout.VersionState, "lifetime"))
	if err := l.Ensure(context.Background(), true, env); err != nil {
		t.Fatal("real stats/ownership failed after launcher exit", err)
	}
	var r endpointRecord
	if err := readRecord(filepath.Join(layout.VersionState, "endpoint.json"), &r); err != nil {
		t.Fatal(err)
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, r.PID)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	if err := l.Stop(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatal("stop returned before real foreground process exit", err)
	}
	file, err := openAuthority(filepath.Join(layout.VersionState, "lifetime"), false, windows.GENERIC_WRITE, 0)
	if err != nil {
		t.Fatalf("real process exit did not release sharing lease: %v", err)
	}
	_ = file.Close()
}

func TestHeavyWindowsRealAutostartGuardRefusesDaemon(t *testing.T) {
	l, env := windowsFixture(t, true)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	if err := l.Stop(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	layout, err := endpointLayout(layout)
	if err != nil {
		t.Fatal(err)
	}
	guarded, err := clientEnvironment(l.Context, layout, env)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, l.Context.Executable.Path, "--zero-stats")
	command.Env = guarded
	body, err := command.CombinedOutput()
	if err == nil || ctx.Err() != nil || !bytes.Contains(body, []byte("Cannot open/write log file")) {
		t.Fatalf("real autostart was not refused before daemonization: %v: %s", err, body)
	}
	if pid, err := tcpOwner(ctx, layout.Port); err != nil || pid != 0 {
		t.Fatalf("unmanaged daemon appeared: %d, %v", pid, err)
	}
	_, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime"))
	if err != nil || held {
		t.Fatalf("autostart acquired managed lifetime: %v, %v", held, err)
	}
}

func TestHeavyWindowsRealClientLeaseSurvivesParentWithCompilerStdin(t *testing.T) {
	l, env := windowsFixture(t, true)
	compiler := os.Getenv("KEROACK_TEST_WINDOWS_CLANG")
	if !validPath(compiler) {
		t.Skip("real stdin qualification additionally requires KEROACK_TEST_WINDOWS_CLANG at a native clang.exe")
	}
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	command := windowsManaged(t, l, env, "run", compiler, "-E", "-x", "c", "-")

	inputRead, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inputRead.Close()
	defer input.Close()
	command.Stdin = inputRead
	output, err := os.CreateTemp(t.TempDir(), "compiler-stdout-")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	command.Stdout = output
	diagnostic, err := os.CreateTemp(t.TempDir(), "compiler-stderr-")
	if err != nil {
		t.Fatal(err)
	}
	defer diagnostic.Close()
	command.Stderr = diagnostic
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer command.Process.Kill()
	_ = inputRead.Close()
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(input, strings.Repeat("int native_stdin_token;\n", 10000))
		written <- err
	}()
	nativeWait(t, func() (bool, error) {
		body := make([]byte, 4096)
		n, err := output.ReadAt(body, 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		return bytes.Contains(body[:n], []byte("native_stdin_token")), nil
	})
	// The real sccache compile client is now executing with stdin still open.
	_ = command.Process.Kill()
	_ = command.Wait()
	assertSharingHeld(t, filepath.Join(layout.VersionState, "in-use"))
	_ = input.Close()
	select {
	case <-written:
	case <-time.After(8 * time.Second):
		t.Fatal("compiler input did not drain")
	}
	nativeWait(t, func() (bool, error) {
		_, held, err := leaseEvidence(filepath.Join(layout.VersionState, "in-use"))
		return !held, err
	})
	var stdout bytes.Buffer
	code, err := l.Run(context.Background(), false, Invocation{Args: []string{compiler, "-E", "-x", "c", "-"}, Env: env, Stdin: strings.NewReader("#error deliberate_native_failure\n"), Stdout: &stdout, Stderr: diagnostic})
	if err != nil || code != 1 {
		t.Fatalf("real compiler failure status was not forwarded: %d, %v", code, err)
	}
}

func TestHeavyWindowsReadinessCannotAdoptStaleOrMismatchedOwnership(t *testing.T) {
	l, env := windowsFixture(t, false)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	layout, err := endpointLayout(layout)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(layout.VersionState, "ready.json")
	var ready Readiness
	if err := readRecord(path, &ready); err != nil {
		t.Fatal(err)
	}
	changed := ready
	changed.Endpoint.Address = "127.0.0.1:1"
	if changed.Endpoint.Address == ready.Endpoint.Address {
		changed.Endpoint.Address = "127.0.0.1:2"
	}
	if err := atomicRecord(path, changed); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("readiness accepted another reserved endpoint")
	}
	if err := l.Restart(context.Background(), env); err == nil {
		t.Fatal("repair stopped an endpoint without validated readiness")
	}
	if err := atomicRecord(path, ready); err != nil {
		t.Fatal(err)
	}
	endpoint := filepath.Join(layout.VersionState, "endpoint.json")
	var record endpointRecord
	if err := readRecord(endpoint, &record); err != nil {
		t.Fatal(err)
	}
	stale := record
	stale.Created++
	if err := atomicRecord(endpoint, stale); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(context.Background(), true, env); err == nil {
		t.Fatal("stale process creation identity was adopted")
	}
	if err := l.Restart(context.Background(), env); err == nil {
		t.Fatal("stale process was stopped or replaced")
	}
	if err := atomicRecord(endpoint, record); err != nil {
		t.Fatal(err)
	}
	if err := l.Ensure(context.Background(), true, env); err != nil {
		t.Fatal("owned process did not survive stale-record refusal", err)
	}
}

func TestHeavyWindowsRootsRefreshOnlyOnManagedRestart(t *testing.T) {
	l, env := windowsFixture(t, false)
	if err := l.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	layout, _ := l.Context.Plan()
	var before, after Readiness
	if err := readRecord(filepath.Join(layout.VersionState, "ready.json"), &before); err != nil {
		t.Fatal(err)
	}
	other := l
	other.Context.Roots = []string{t.TempDir()}
	if err := other.Ensure(context.Background(), false, env); err != nil {
		t.Fatal(err)
	}
	if err := readRecord(filepath.Join(layout.VersionState, "ready.json"), &after); err != nil {
		t.Fatal(err)
	}
	if before.Generation != after.Generation || len(after.Roots) != 1 {
		t.Fatal("root registration restarted healthy native server")
	}
	if err := other.Restart(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if err := readRecord(filepath.Join(layout.VersionState, "ready.json"), &after); err != nil {
		t.Fatal(err)
	}
	if before.Generation == after.Generation || len(after.Roots) != 2 {
		t.Fatalf("restart did not refresh surviving native roots: %+v", after)
	}
}

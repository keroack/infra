package infratest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// DefaultCmdTimeout bounds subprocess execution when CmdOptions.Timeout is unset.
const DefaultCmdTimeout = 2 * time.Minute

// CmdOptions configures RunCmd and TryCmd.
type CmdOptions struct {
	// Dir sets the working directory. Defaults to current directory if empty.
	Dir string
	// Env overrides specific variables on top of BaseEnv(t). Ignored if FullEnv is non-nil.
	Env map[string]string
	// FullEnv replaces the entire process environment verbatim when non-nil.
	FullEnv map[string]string
	// Stdin supplies string input to standard input when StdinBytes is nil.
	Stdin string
	// StdinBytes supplies raw bytes to standard input (takes precedence over Stdin).
	StdinBytes []byte
	// Timeout bounds command execution; defaults to DefaultCmdTimeout when <= 0.
	Timeout time.Duration
}

// CmdResult captures the output and exit status of a subprocess execution.
type CmdResult struct {
	Args     []string
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
}

// TryCmd runs name args... with bounded timeout and returns CmdResult without
// failing the test on a non-zero exit code.
func TryCmd(t testing.TB, opts CmdOptions, name string, args ...string) CmdResult {
	t.Helper()
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultCmdTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var targetEnv map[string]string
	if opts.FullEnv != nil {
		targetEnv = opts.FullEnv
	} else {
		targetEnv = BaseEnv(t)
		if len(opts.Env) > 0 {
			targetEnv = MergeEnv(targetEnv, opts.Env)
		}
	}
	resolved := resolveCommandInPath(name, targetEnv["PATH"])
	cmd := exec.CommandContext(ctx, resolved, args...)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	cmd.Env = EnvToSlice(targetEnv)
	switch {
	case opts.StdinBytes != nil:
		cmd.Stdin = bytes.NewReader(opts.StdinBytes)
	case opts.Stdin != "":
		cmd.Stdin = strings.NewReader(opts.Stdin)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := CmdResult{
		Args:   append([]string{name}, args...),
		Stdout: stdout.String(),
		Stderr: stderr.String(),
		Err:    err,
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}
	return res
}

// resolveCommandInPath resolves a bare executable name against pathEnv so
// custom PATH overrides (such as fake-PATH command stubs) work with os/exec.
func resolveCommandInPath(name, pathEnv string) string {
	if name == "" || pathEnv == "" || strings.ContainsRune(name, os.PathSeparator) || strings.Contains(name, "/") {
		return name
	}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = []string{"", ".exe", ".cmd", ".bat", ".com"}
	}
	for dir := range strings.SplitSeq(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			dir = "."
		}
		for _, ext := range exts {
			candidate := filepath.Join(dir, name+ext)
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0 {
				return candidate
			}
		}
	}
	return name
}

// RunCmd runs name args... and fails the test if the command exits non-zero or fails to start.
func RunCmd(t testing.TB, opts CmdOptions, name string, args ...string) CmdResult {
	t.Helper()
	res := TryCmd(t, opts, name, args...)
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("command failed (exit %d, err %v): %s\nstdout:\n%s\nstderr:\n%s",
			res.ExitCode, res.Err, strings.Join(res.Args, " "), res.Stdout, res.Stderr)
	}
	return res
}

// AssertFailure verifies that res failed (with expectedCode when expectedCode != 0,
// or any non-zero exit code when expectedCode == 0) and that every snippet appears
// in either res.Stderr or res.Stdout.
func AssertFailure(t testing.TB, res CmdResult, expectedCode int, snippets ...string) {
	t.Helper()
	if expectedCode != 0 {
		if res.ExitCode != expectedCode {
			t.Fatalf("expected exit code %d, got %d (err=%v)\nstdout:\n%s\nstderr:\n%s",
				expectedCode, res.ExitCode, res.Err, res.Stdout, res.Stderr)
		}
	} else if res.ExitCode == 0 && res.Err == nil {
		t.Fatalf("expected non-zero exit code, got 0\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	for _, snippet := range snippets {
		if !strings.Contains(res.Stderr, snippet) && !strings.Contains(res.Stdout, snippet) {
			t.Fatalf("expected snippet %q in output\nstdout:\n%s\nstderr:\n%s", snippet, res.Stdout, res.Stderr)
		}
	}
}

// RequireExecutable resolves name on PATH. If unavailable, it fails under CI
// (GITHUB_ACTIONS=true or ACT=true) and skips locally with reason.
func RequireExecutable(t testing.TB, name, reason string) string {
	t.Helper()
	return RequireExecutableWith(t, name, reason, exec.LookPath)
}

// RequireExecutableWith resolves name using lookPath, failing under CI or skipping locally.
func RequireExecutableWith(t testing.TB, name, reason string, lookPath func(string) (string, error)) string {
	t.Helper()
	if path, err := lookPath(name); err == nil && path != "" {
		return path
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" || os.Getenv("ACT") == "true" {
		t.Fatalf("required CI executable is unavailable: %s", name)
	}
	t.Skip(reason)
	return ""
}

// ResolveBash locates Bash on the host, falling back to Git for Windows Bash on Windows.
func ResolveBash() string {
	if runtime.GOOS != "windows" {
		path, err := exec.LookPath("bash")
		if err != nil {
			return ""
		}
		return path
	}
	gitExe, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	out, err := exec.Command(gitExe, "--exec-path").Output()
	if err != nil {
		return ""
	}
	execPath := strings.TrimSpace(string(out))
	if execPath == "" {
		return ""
	}
	candidate := filepath.Clean(filepath.Join(execPath, "..", "..", "..", "bin", "bash.exe"))
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		return candidate
	}
	return ""
}

// RequireBash returns ResolveBash() or skips the test if Bash is unavailable.
func RequireBash(t testing.TB) string {
	t.Helper()
	bash := ResolveBash()
	if bash == "" {
		t.Skip("Bash is not installed")
	}
	return bash
}

// TryBash runs script under Bash with args without failing on non-zero exit.
func TryBash(t testing.TB, opts CmdOptions, script string, args ...string) CmdResult {
	t.Helper()
	bash := RequireBash(t)
	all := make([]string, 0, len(args)+1)
	all = append(all, PosixPath(script))
	all = append(all, args...)
	return TryCmd(t, opts, bash, all...)
}

// RunBash runs script under Bash with args and fails the test on non-zero exit.
func RunBash(t testing.TB, opts CmdOptions, script string, args ...string) CmdResult {
	t.Helper()
	bash := RequireBash(t)
	all := make([]string, 0, len(args)+1)
	all = append(all, PosixPath(script))
	all = append(all, args...)
	return RunCmd(t, opts, bash, all...)
}

// BashPwd returns dir as Bash's `pwd -P` spells it.
func BashPwd(t testing.TB, dir string) string {
	t.Helper()
	bash := RequireBash(t)
	res := RunCmd(t, CmdOptions{}, bash, "-c", `cd -- "$1" && pwd -P`, "bash", dir)
	return strings.TrimSpace(res.Stdout)
}

// PathFromBash converts a POSIX path reported by Bash into a native host path.
func PathFromBash(t testing.TB, value, cwd string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		bash := RequireBash(t)
		res := RunCmd(t, CmdOptions{Dir: cwd}, bash, "-c", `cygpath -wa -- "$1"`, "bash", value)
		return strings.TrimRight(res.Stdout, "\r\n")
	}
	return value
}

// BashFixtureCommand resolves name via Bash `type -P` and returns it shell-quoted.
func BashFixtureCommand(t testing.TB, name, cwd string) string {
	t.Helper()
	bash := RequireBash(t)
	res := RunCmd(t, CmdOptions{Dir: cwd}, bash, "-c", `type -P "$1"`, "bash", name)
	return ShellQuote(strings.TrimSpace(res.Stdout))
}

// ShellQuote quotes s safely for POSIX shells (equivalent to Python's shlex.quote).
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := range len(s) {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '@' || c == '%' || c == '+' || c == '=' || c == ':' || c == ',' || c == '.' || c == '/' || c == '-') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

const bashInterruptionBootstrap = `trap() {
    # The first EXIT trap marks the actual cleanup shell, including a resolver subshell.
    if [[ ${2-} == EXIT && -z ${KEROACK_TEST_SIGNAL_OWNER:-} ]]; then
        export KEROACK_TEST_SIGNAL_OWNER="$BASHPID"
    fi
    if [[ ${2-} == TERM && ${1-} == 'exit 143' &&
          $BASHPID == "${KEROACK_TEST_SIGNAL_OWNER:-}" ]]; then
        builtin trap ': > "$KEROACK_TEST_SIGNAL_DIR/caught"; '"$1" TERM
        return
    fi
    builtin trap "$@"
}

interrupt_at_handoff() {
    [[ ${KEROACK_TEST_SIGNAL_OWNER:-} =~ ^[1-9][0-9]*$ ]] || return 1
    local deadline=$((SECONDS + 20))
    : > "$KEROACK_TEST_SIGNAL_DIR/ready"
    until [[ -e "$KEROACK_TEST_SIGNAL_DIR/term" ]]; do
        [[ ! -e "$KEROACK_TEST_SIGNAL_DIR/abort" ]] && ((SECONDS < deadline)) || return 1
        sleep 0.05
    done
    [[ ! -e "$KEROACK_TEST_SIGNAL_DIR/abort" ]] || return 1
    kill -s TERM "$KEROACK_TEST_SIGNAL_OWNER"
}
`

// InterruptBash starts script under Bash with a signal-handoff trap wrapper,
// waits for the fixture to reach interrupt_at_handoff, runs onHandoff, sends
// TERM via the handoff marker, and verifies expectedExit (default 143 if < 0)
// and empty stdout.
func InterruptBash(t testing.TB, script string, args []string, cwd string, env map[string]string, expectedExit int, onHandoff func()) {
	t.Helper()
	if expectedExit < 0 {
		expectedExit = 143
	}
	bash := RequireBash(t)
	gate := filepath.Join(cwd, "interrupt")
	if err := os.MkdirAll(gate, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", gate, err)
	}
	bootstrap := filepath.Join(gate, "startup.sh")
	WriteText(t, bootstrap, bashInterruptionBootstrap)

	childEnv := MergeEnv(env)
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		childEnv["SystemRoot"] = systemRoot
	}
	childEnv["BASH_ENV"] = PosixPath(bootstrap)
	childEnv["KEROACK_TEST_SIGNAL_DIR"] = PosixPath(gate)
	childEnv["KEROACK_TEST_SIGNAL_OWNER"] = ""

	allArgs := append([]string{PosixPath(script)}, args...)
	cmd := exec.Command(bash, allArgs...)
	cmd.Dir = cwd
	cmd.Env = EnvToSlice(childEnv)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start interrupt bash: %v", err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	abortCleanup := func() {
		_ = os.WriteFile(filepath.Join(gate, "abort"), nil, 0o644)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	defer abortCleanup()

	readyPath := filepath.Join(gate, "ready")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("caller exited before interruption handoff (err=%v): %s", waitErr, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for interruption handoff")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatalf("caller left interruption handoff before release (err=%v): %s", waitErr, stderr.String())
	default:
	}

	if onHandoff != nil {
		onHandoff()
	}
	if err := os.WriteFile(filepath.Join(gate, "term"), nil, 0o644); err != nil {
		t.Fatalf("write term marker: %v", err)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for interrupted process to exit: %s", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(gate, "caught")); err != nil {
		t.Fatalf("TERM did not reach cleanup shell: %s", stderr.String())
	}
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("unexpected wait error: %v", waitErr)
		}
	}
	if exitCode != expectedExit {
		t.Fatalf("expected exit %d, got %d: %s", expectedExit, exitCode, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout, got %q", stdout.String())
	}
}

type builtEngine struct {
	bin     string
	wrapper string
	err     error
}

var compileHostEngine = sync.OnceValue(func() builtEngine {
	root, err := FindRepoRoot()
	if err != nil {
		return builtEngine{err: err}
	}
	dir, err := os.MkdirTemp("", "keroack-provision-test-*")
	if err != nil {
		return builtEngine{err: fmt.Errorf("mktemp for host engine: %w", err)}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Prefer provision/packages.sh engine-path (matching tests/conftest.py _host_engine)
	// so host AppArmor profiles covering the engine cache apply to confine tests,
	// falling back to direct `go build` into a temp dir for offline/read-only CI lanes.
	binPath := ""
	if os.Getenv("GOPROXY") != "off" && os.Getenv("KEROACK_READ_ONLY") != "1" {
		if bash := ResolveBash(); bash != "" {
			packages := filepath.Join(root, "provision", "packages.sh")
			if info, statErr := os.Stat(packages); statErr == nil && !info.IsDir() {
				probe := exec.CommandContext(ctx, bash, PosixPath(packages), "engine-path")
				probe.Dir = root
				if out, probeErr := probe.Output(); probeErr == nil {
					candidate := strings.TrimSpace(string(out))
					if candidate != "" {
						if binInfo, binErr := os.Stat(candidate); binErr == nil && !binInfo.IsDir() {
							binPath = candidate
						}
					}
				}
			}
		}
	}

	if binPath == "" {
		exeName := "keroack-provision"
		if runtime.GOOS == "windows" {
			exeName += ".exe"
		}
		binPath = filepath.Join(dir, exeName)
		cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-o", binPath, "./provision/cmd/keroack-provision")
		cmd.Dir = root
		env := SliceToEnv(os.Environ())
		for _, k := range []string{"GOOS", "GOARCH", "GOFLAGS", "GOEXPERIMENT", "GOAMD64", "GOARM64", "GOROOT"} {
			delete(env, k)
		}
		env["CGO_ENABLED"] = "0"
		env["GOENV"] = "off"
		env["GOWORK"] = "off"
		env["GOTOOLCHAIN"] = "local"
		cmd.Env = EnvToSlice(env)
		out, buildErr := cmd.CombinedOutput()
		if buildErr != nil {
			return builtEngine{err: fmt.Errorf("go build keroack-provision failed: %w\n%s", buildErr, string(out))}
		}
	}

	wrapperPath := filepath.Join(dir, "keroack-provision-wrapper.sh")
	wrapperContent := fmt.Sprintf("#!/bin/sh\ncase ${1-} in --infra) exec %s \"$@\" ;; esac\nexec %s --infra %s \"$@\"\n",
		ShellQuote(PosixPath(binPath)), ShellQuote(PosixPath(binPath)), ShellQuote(PosixPath(root)))
	if err := os.WriteFile(wrapperPath, []byte(wrapperContent), 0o755); err != nil {
		return builtEngine{err: fmt.Errorf("write engine wrapper: %w", err)}
	}
	return builtEngine{bin: binPath, wrapper: wrapperPath}
})

// HostEngine compiles ./provision/cmd/keroack-provision once per `go test`
// binary invocation via sync.OnceValue and returns the compiled binary path.
// It never runs during init() or light tests that do not invoke the engine.
func HostEngine(t testing.TB) string {
	t.Helper()
	res := compileHostEngine()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.bin
}

// HostEngineWrapper returns a POSIX shell wrapper around HostEngine(t) that
// prepends `--infra <RepoRoot>` unless the caller passes `--infra` first
// (matching conftest.HOST_ENGINE for shell/confinement callers).
func HostEngineWrapper(t testing.TB) string {
	t.Helper()
	res := compileHostEngine()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.wrapper
}

func engineArgsWithInfra(t testing.TB, args []string) []string {
	t.Helper()
	if len(args) > 0 && args[0] == "--infra" {
		return args
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, "--infra", RepoRoot(t))
	out = append(out, args...)
	return out
}

// RunEngine runs the compiled keroack-provision binary with env overrides (merged
// over BaseEnv) and dir, automatically prepending `--infra <RepoRoot>` unless
// args already starts with `--infra`. Fails the test on non-zero exit.
func RunEngine(t testing.TB, env map[string]string, dir string, args ...string) CmdResult {
	t.Helper()
	return RunEngineOpts(t, CmdOptions{Dir: dir, Env: env}, args...)
}

// TryEngine runs the compiled keroack-provision binary without failing on non-zero exit.
func TryEngine(t testing.TB, env map[string]string, dir string, args ...string) CmdResult {
	t.Helper()
	return TryEngineOpts(t, CmdOptions{Dir: dir, Env: env}, args...)
}

// RunEngineOpts runs the compiled keroack-provision binary with explicit CmdOptions.
func RunEngineOpts(t testing.TB, opts CmdOptions, args ...string) CmdResult {
	t.Helper()
	bin := HostEngine(t)
	return RunCmd(t, opts, bin, engineArgsWithInfra(t, args)...)
}

// TryEngineOpts runs the compiled keroack-provision binary with explicit
// CmdOptions without failing on non-zero exit.
func TryEngineOpts(t testing.TB, opts CmdOptions, args ...string) CmdResult {
	t.Helper()
	bin := HostEngine(t)
	return TryCmd(t, opts, bin, engineArgsWithInfra(t, args)...)
}

package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

var setupPSPathGitFailures = map[string]string{
	"exit":              "#!/bin/sh\nexit 92\n",
	"invalid-exec-path": "#!/bin/sh\nprintf '/broken\\000path\\n'\n",
}

// The exact user-scope full-Git installation the bootstrap performs when no candidate exists.
var setupPSWingetInstallArgs = []string{
	"install",
	"--id",
	"Git.Git",
	"--exact",
	"--source",
	"winget",
	"--scope",
	"user",
	"--silent",
	"--disable-interactivity",
	"--accept-package-agreements",
	"--accept-source-agreements",
}

const setupPSNativeAppSource = `package main
import (
  "bufio"
  "bytes"
  "fmt"
  "io"
  "os"
  "path/filepath"
  "strconv"
  "strings"
)

func write(path string, content []byte) {
  if err := os.WriteFile(path, content, 0o644); err != nil {
    panic(err)
  }
}

func captureFields(path string, fields []string) {
  var capture bytes.Buffer
  for _, field := range fields {
    capture.WriteString(field)
    capture.WriteByte(0)
  }
  write(path, capture.Bytes())
}

func main() {
  executable, err := os.Executable()
  if err != nil {
    panic(err)
  }
  name := strings.TrimSuffix(strings.ToLower(filepath.Base(executable)), ".exe")
  switch name {
  case "git":
    if len(os.Args) != 2 || os.Args[1] != "--exec-path" {
      os.Exit(92)
    }
    fmt.Println(os.Getenv("FAKE_GIT_EXEC_PATH"))
  case "bash":
    expected := filepath.Clean(os.Getenv("GIT_BASH_EXPECTED"))
    if !strings.EqualFold(filepath.Clean(executable), expected) {
      write(os.Getenv("PATH_BASH_CAPTURE"), []byte("PATH bash was selected\n"))
      os.Exit(91)
    }
    write(os.Getenv("GIT_BASH_CAPTURE"), []byte(executable+"\n"))
    directory, err := os.Getwd()
    if err != nil {
      panic(err)
    }
    captureFields(os.Getenv("HELPER_CAPTURE"), append([]string{directory}, os.Args[2:]...))
    if path := os.Getenv("FULL_ARGS_CAPTURE"); path != "" {
      captureFields(path, os.Args[1:])
    }
    if path := os.Getenv("ENV_CAPTURE"); path != "" {
      captureFields(path, []string{os.Getenv("BASH_ENV"), os.Getenv("ENV")})
    }
    if os.Getenv("GIT_BASH_VERBOSE") == "1" {
      fmt.Println("fixture bash stdout")
      fmt.Fprintln(os.Stderr, "fixture bash stderr")
    }
    if os.Getenv("GIT_BASH_READ_STDIN") == "1" {
      line, err := bufio.NewReader(os.Stdin).ReadString('\n')
      if err != nil {
        panic(err)
      }
      write(os.Getenv("STDIN_CAPTURE"), []byte(strings.TrimRight(line, "\n")))
    }
    status := 0
    if value := os.Getenv("GIT_BASH_STATUS"); value != "" {
      parsed, err := strconv.Atoi(value)
      if err != nil {
        panic(err)
      }
      status = parsed
    }
    os.Exit(status)
  case "winget":
    captureFields(os.Getenv("WINGET_CAPTURE"), os.Args[1:])
    if target := os.Getenv("FAKE_WINGET_TARGET"); target != "" {
      source, err := os.Open(os.Getenv("FAKE_WINGET_SOURCE"))
      if err != nil {
        panic(err)
      }
      defer source.Close()
      destination, err := os.Create(target)
      if err != nil {
        panic(err)
      }
      if _, err := io.Copy(destination, source); err != nil {
        panic(err)
      }
      if err := destination.Close(); err != nil {
        panic(err)
      }
      if err := os.Chmod(target, 0o755); err != nil {
        panic(err)
      }
    }
    status := 0
    if value := os.Getenv("FAKE_WINGET_STATUS"); value != "" {
      parsed, err := strconv.Atoi(value)
      if err != nil {
        panic(err)
      }
      status = parsed
    }
    os.Exit(status)
  default:
    os.Exit(93)
  }
}
`

type setupPSBuiltApp struct {
	path string
	err  error
}

var setupPSBuildNativeApp = sync.OnceValue(func() setupPSBuiltApp {
	root, err := os.MkdirTemp("", "setup-native-application-*")
	if err != nil {
		return setupPSBuiltApp{err: fmt.Errorf("mktemp native app: %w", err)}
	}
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte(setupPSNativeAppSource), 0o644); err != nil {
		return setupPSBuiltApp{err: fmt.Errorf("write native app source: %w", err)}
	}
	executable := filepath.Join(root, "fixture")
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	env := infratest.SliceToEnv(os.Environ())
	for _, name := range []string{"GOOS", "GOARCH", "GOFLAGS", "GOTOOLCHAIN", "GOENV", "GOWORK"} {
		delete(env, name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", executable, source)
	cmd.Dir = root
	cmd.Env = infratest.EnvToSlice(env)
	if out, err := cmd.CombinedOutput(); err != nil {
		return setupPSBuiltApp{err: fmt.Errorf("go build native app: %w\n%s", err, string(out))}
	}
	return setupPSBuiltApp{path: executable}
})

func setupPSNativeApp(t testing.TB) string {
	t.Helper()
	infratest.RequireExecutable(t, "go", "Go is required for portable setup application fixtures")
	built := setupPSBuildNativeApp()
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.path
}

func setupPSRequirePowerShell(t testing.TB) string {
	t.Helper()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil || pwsh == "" {
		t.Skip("PowerShell is not installed")
	}
	return pwsh
}

func setupPSTemplatePath(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "scaffold", "templates", "base", "setup.ps1")
}

func setupPSRun(
	t testing.TB,
	cwd string,
	envOverrides map[string]string,
	stdinText string,
	arguments ...string,
) infratest.CmdResult {
	t.Helper()
	pwsh := setupPSRequirePowerShell(t)
	fullEnv := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	if len(envOverrides) > 0 {
		fullEnv = infratest.MergeEnv(fullEnv, envOverrides)
	}
	args := make([]string, 0, len(arguments)+3)
	args = append(args, "-NoLogo", "-NoProfile", "-NonInteractive")
	args = append(args, arguments...)
	return infratest.TryCmd(
		t,
		infratest.CmdOptions{Dir: cwd, FullEnv: fullEnv, Stdin: stdinText},
		pwsh,
		args...,
	)
}

func setupPSCopyExecutable(t testing.TB, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	perm := info.Mode().Perm()
	if runtime.GOOS != "windows" {
		perm |= 0o755
	}
	infratest.WriteFile(t, dst, data, perm)
}

func setupPSWriteBootstrapProject(t testing.TB, project string) string {
	t.Helper()
	wrapper := filepath.Join(project, "setup.ps1")
	src := setupPSTemplatePath(t)
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	infratest.WriteFile(t, wrapper, data, info.Mode().Perm())
	infratest.WriteText(t, filepath.Join(project, "setup.sh"), "fixture adjacent setup\n")
	return wrapper
}

func setupPSExeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

type setupPSInvokeOpts struct {
	RegistryInstall string
	NoPathGit       bool
	PathGitFailure  string
	Winget          bool
	WingetStatus    string
	BashStatus      int
	Verbose         bool
	ReadStdin       bool
	StdinText       string
	Env             map[string]string
}

// Runs the generated wrapper the way Windows does, with only the host gate and the registry
// source faked: discovery, serialization, launch, and status handling stay the template's own.
func setupPSInvokeBootstrap(
	t testing.TB,
	project string,
	arguments []string,
	cwd string,
	nativeApp string,
	opts setupPSInvokeOpts,
) (infratest.CmdResult, map[string]string) {
	t.Helper()
	parent := filepath.Dir(project)
	captures := map[string]string{
		"env":       filepath.Join(parent, "environment capture"),
		"full_args": filepath.Join(parent, "full argument capture"),
		"git_bash":  filepath.Join(parent, "git bash capture"),
		"helper":    filepath.Join(parent, "helper capture"),
		"path_bash": filepath.Join(parent, "path bash capture"),
		"stdin":     filepath.Join(parent, "stdin capture"),
		"winget":    filepath.Join(parent, "winget capture"),
	}
	install := filepath.Join(parent, "Git for Windows")
	execPath := filepath.Join(install, "mingw64", "libexec", "git-core")
	bashExecutable := filepath.Join(install, "bin", "bash.exe")
	fakeBin := filepath.Join(parent, "fake bin")
	for _, dir := range []string{execPath, filepath.Dir(bashExecutable), fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	expectedBash := bashExecutable
	if !opts.NoPathGit {
		gitExec := filepath.Join(fakeBin, setupPSExeName("git"))
		if opts.PathGitFailure != "" {
			infratest.WriteExecutable(t, gitExec, setupPSPathGitFailures[opts.PathGitFailure])
		} else {
			setupPSCopyExecutable(t, nativeApp, gitExec)
		}
	}
	setupPSCopyExecutable(t, nativeApp, filepath.Join(fakeBin, setupPSExeName("bash")))
	setupPSCopyExecutable(t, nativeApp, bashExecutable)

	overrides := "function Assert-Windows { }\n"
	if opts.RegistryInstall != "" {
		expectedBash = filepath.Join(opts.RegistryInstall, "bin", "bash.exe")
		// The registry-key mock keys on the installed file, so its directory exists up front.
		if err := os.MkdirAll(filepath.Dir(expectedBash), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(expectedBash), err)
		}
		if !opts.Winget {
			// The registry installation already exists: only its key lookup is faked.
			setupPSCopyExecutable(t, nativeApp, expectedBash)
		}
		// A registry key appears exactly when its installation does.
		overrides += "function Get-RegistryInstallPath {\n" +
			"  $candidate = Join-Path -Path $env:FAKE_GIT_INSTALL -ChildPath 'bin/bash.exe'\n" +
			"  if (Test-Path -LiteralPath $candidate -PathType Leaf) {\n" +
			"    return @($env:FAKE_GIT_INSTALL)\n" +
			"  }\n" +
			"  return @()\n" +
			"}\n"
	}
	if opts.Winget {
		setupPSCopyExecutable(t, nativeApp, filepath.Join(fakeBin, setupPSExeName("winget")))
	}

	if arguments == nil {
		arguments = []string{}
	}
	argsJSON, err := json.Marshal(arguments)
	if err != nil {
		t.Fatalf("marshal SETUP_ARGUMENTS: %v", err)
	}
	readStdinStr := ""
	if opts.ReadStdin {
		readStdinStr = "1"
	}
	verboseStr := ""
	if opts.Verbose {
		verboseStr = "1"
	}
	env := map[string]string{
		"ENV_CAPTURE":         captures["env"],
		"FAKE_GIT_EXEC_PATH":  execPath,
		"FULL_ARGS_CAPTURE":   captures["full_args"],
		"GIT_BASH_CAPTURE":    captures["git_bash"],
		"GIT_BASH_EXPECTED":   expectedBash,
		"GIT_BASH_READ_STDIN": readStdinStr,
		"GIT_BASH_STATUS":     strconv.Itoa(opts.BashStatus),
		"GIT_BASH_VERBOSE":    verboseStr,
		"HELPER_CAPTURE":      captures["helper"],
		"PATH":                fakeBin,
		"PATH_BASH_CAPTURE":   captures["path_bash"],
		"SETUP_ARGUMENTS":     string(argsJSON),
		"SETUP_WRAPPER":       filepath.Join(project, "setup.ps1"),
		"STDIN_CAPTURE":       captures["stdin"],
		"WINGET_CAPTURE":      captures["winget"],
	}
	if opts.RegistryInstall != "" {
		env["FAKE_GIT_INSTALL"] = opts.RegistryInstall
	}
	if opts.Winget {
		env["FAKE_WINGET_SOURCE"] = nativeApp
		env["FAKE_WINGET_STATUS"] = opts.WingetStatus
		if opts.RegistryInstall != "" {
			env["FAKE_WINGET_TARGET"] = filepath.Join(opts.RegistryInstall, "bin", "bash.exe")
		}
	}
	if len(opts.Env) > 0 {
		env = infratest.MergeEnv(env, opts.Env)
	}

	// -File hands the harness script the process's own standard input, as Windows would.
	harness := filepath.Join(parent, "bootstrap harness.ps1")
	infratest.WriteText(
		t,
		harness,
		"Set-StrictMode -Version 3.0\n"+
			". $env:SETUP_WRAPPER\n"+
			overrides+
			"$arguments = @((ConvertFrom-Json -InputObject $env:SETUP_ARGUMENTS))\n"+
			"try {\n"+
			"  Invoke-Bootstrap -Arguments ([string[]] $arguments)\n"+
			"} catch {\n"+
			"  Write-Error -Message ('error: ' + $_.Exception.Message) -ErrorAction Continue\n"+
			"  exit 1\n"+
			"}\n"+
			"exit $script:ExitStatus\n",
	)
	res := setupPSRun(t, cwd, env, opts.StdinText, "-File", harness)
	return res, captures
}

func setupPSResolvePath(t testing.TB, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("abs %s: %v", p, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func setupPSReadNulFields(t testing.TB, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	parts := bytes.Split(data, []byte{0})
	if len(parts) > 0 {
		parts = parts[:len(parts)-1]
	}
	return parts
}

func setupPSAssertMissing(t testing.TB, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist, stat err=%v", path, err)
	}
}

func setupPSSymlinkInPlace(t testing.TB, target string) {
	t.Helper()
	replacement := filepath.Join(filepath.Dir(target), filepath.Base(target)+".target")
	if err := os.Rename(target, replacement); err != nil {
		t.Fatalf("rename %s -> %s: %v", target, replacement, err)
	}
	if err := os.Symlink(filepath.Base(replacement), target); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
}

func TestHeavySetupPSBootstrapHelpIsOfflineWithoutGitOrWinget(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{name: "no-args", args: nil},
		{name: "short-h", args: []string{"-h"}},
		{name: "long-help", args: []string{"--help"}},
		{name: "help-verb", args: []string{"help"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			project := filepath.Join(tmpDir, "consumer with spaces")
			wrapper := setupPSWriteBootstrapProject(t, project)
			emptyBin := filepath.Join(tmpDir, "empty bin")
			if err := os.MkdirAll(emptyBin, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", emptyBin, err)
			}

			args := append([]string{"-File", wrapper}, tc.args...)
			res := setupPSRun(t, tmpDir, map[string]string{"PATH": emptyBin}, "", args...)
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			if res.Stderr != "" {
				t.Fatalf("expected empty stderr, got %q", res.Stderr)
			}
			if !strings.Contains(res.Stdout, "Git for Windows") {
				t.Fatalf("expected Git for Windows in stdout:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout, "bash setup.sh help") {
				t.Fatalf("expected bash setup.sh help in stdout:\n%s", res.Stdout)
			}
		})
	}
}

func TestHeavySetupPSBootstrapRequiresWindowsForWork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Windows gate is observable only off Windows")
	}
	setupPSRequirePowerShell(t)
	t.Parallel()
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "consumer with spaces")
	wrapper := setupPSWriteBootstrapProject(t, project)

	res := setupPSRun(t, tmpDir, nil, "", "-File", wrapper, "development")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "Windows is required") {
		t.Fatalf("expected Windows is required in stderr:\n%s", res.Stderr)
	}
}

func TestHeavySetupPSBootstrapHandsOffToAdjacentSetupInGitBash(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	cases := []struct {
		name           string
		arguments      []string
		bashStatus     int
		expectedStatus int
	}{
		{
			name:           "success",
			arguments:      []string{"development"},
			bashStatus:     0,
			expectedStatus: 0,
		},
		{
			name:           "reboot-maps",
			arguments:      []string{"install", "--root", "python=/root with spaces", "all"},
			bashStatus:     194,
			expectedStatus: 3010,
		},
		{
			name:           "other-status-preserved",
			arguments:      []string{"install", "python", "", "--unknown=value", "value with spaces"},
			bashStatus:     7,
			expectedStatus: 7,
		},
		{
			name:           "serializer-boundary",
			arguments:      []string{"install", "--capability", "", "--root", `python=-option-like "quoted"\tail`},
			bashStatus:     7,
			expectedStatus: 7,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			project := filepath.Join(tmpDir, "consumer with spaces")
			setupPSWriteBootstrapProject(t, project)

			res, captures := setupPSInvokeBootstrap(t, project, tc.arguments, tmpDir, nativeApp, setupPSInvokeOpts{
				BashStatus: tc.bashStatus,
				Verbose:    true,
				Winget:     true,
			})

			expected := tc.expectedStatus
			if runtime.GOOS != "windows" {
				expected &= 0xff
			}
			if res.ExitCode != expected {
				t.Fatalf("expected exit %d, got %d\nstderr:\n%s", expected, res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stdout, "fixture bash stdout") {
				t.Fatalf("expected fixture bash stdout in stdout:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stderr, "fixture bash stderr") {
				t.Fatalf("expected fixture bash stderr in stderr:\n%s", res.Stderr)
			}
			records := setupPSReadNulFields(t, captures["full_args"])
			if len(records) < 4 {
				t.Fatalf("expected at least 4 full_args records, got %d", len(records))
			}
			wantPrefix := []string{"--noprofile", "--norc", "--"}
			gotPrefix := []string{string(records[0]), string(records[1]), string(records[2])}
			if !slices.Equal(gotPrefix, wantPrefix) {
				t.Fatalf("expected bash flags %v, got %v", wantPrefix, gotPrefix)
			}
			if bytes.Contains(records[3], []byte(`\`)) {
				t.Fatalf("expected POSIX path without backslashes, got %q", string(records[3]))
			}
			if got, want := setupPSResolvePath(t, string(records[3])), setupPSResolvePath(t, filepath.Join(project, "setup.sh")); got != want {
				t.Fatalf("script path mismatch: got %q, want %q", got, want)
			}
			gotArgs := make([]string, len(records)-4)
			for i, rec := range records[4:] {
				gotArgs[i] = string(rec)
			}
			if !slices.Equal(gotArgs, tc.arguments) {
				t.Fatalf("forwarded args mismatch:\ngot:  %q\nwant: %q", gotArgs, tc.arguments)
			}
			helper := setupPSReadNulFields(t, captures["helper"])
			if len(helper) < 1 {
				t.Fatalf("expected helper capture records")
			}
			if got, want := setupPSResolvePath(t, string(helper[0])), setupPSResolvePath(t, project); got != want {
				t.Fatalf("helper cwd mismatch: got %q, want %q", got, want)
			}
			gotBash := setupPSResolvePath(t, strings.TrimSpace(infratest.ReadText(t, captures["git_bash"])))
			wantBash := setupPSResolvePath(t, filepath.Join(filepath.Dir(project), "Git for Windows", "bin", "bash.exe"))
			if gotBash != wantBash {
				t.Fatalf("git bash mismatch: got %q, want %q", gotBash, wantBash)
			}
			setupPSAssertMissing(t, captures["path_bash"])
			// Usable Git is never reinstalled, though WinGet is available.
			setupPSAssertMissing(t, captures["winget"])
		})
	}
}

func TestHeavySetupPSBootstrapInstallsGitWithWingetThenRediscoversIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fakes stand in for WinGet")
	}
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "consumer with spaces")
	setupPSWriteBootstrapProject(t, project)
	registryInstall := filepath.Join(tmpDir, "Git registry install")

	res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{
		RegistryInstall: registryInstall,
		NoPathGit:       true,
		Winget:          true,
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	wingetRecs := setupPSReadNulFields(t, captures["winget"])
	gotWinget := make([]string, len(wingetRecs))
	for i, r := range wingetRecs {
		gotWinget[i] = string(r)
	}
	if !slices.Equal(gotWinget, setupPSWingetInstallArgs) {
		t.Fatalf("winget args mismatch:\ngot:  %v\nwant: %v", gotWinget, setupPSWingetInstallArgs)
	}
	gotBash := setupPSResolvePath(t, strings.TrimSpace(infratest.ReadText(t, captures["git_bash"])))
	wantBash := setupPSResolvePath(t, filepath.Join(registryInstall, "bin", "bash.exe"))
	if gotBash != wantBash {
		t.Fatalf("git bash mismatch: got %q, want %q", gotBash, wantBash)
	}
	setupPSAssertMissing(t, captures["path_bash"])
	info, err := os.Stat(captures["full_args"])
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected full_args file to exist, err=%v", err)
	}
}

func TestHeavySetupPSBootstrapPreservesFailedWingetStatusAndStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fakes stand in for WinGet")
	}
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "consumer with spaces")
	setupPSWriteBootstrapProject(t, project)

	res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{
		NoPathGit:    true,
		Winget:       true,
		WingetStatus: "7",
	})
	if res.ExitCode != 7 {
		t.Fatalf("expected exit 7, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "Git for Windows") {
		t.Fatalf("expected Git for Windows in stderr:\n%s", res.Stderr)
	}
	info, err := os.Stat(captures["winget"])
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected winget capture file, err=%v", err)
	}
	setupPSAssertMissing(t, captures["git_bash"])
	setupPSAssertMissing(t, captures["full_args"])
}

func TestHeavySetupPSBootstrapWithoutGitOrWingetNamesManualPrerequisite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fakes stand in for WinGet")
	}
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "consumer with spaces")
	setupPSWriteBootstrapProject(t, project)

	res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{
		NoPathGit: true,
	})
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "WinGet") {
		t.Fatalf("expected WinGet in stderr:\n%s", res.Stderr)
	}
	if !strings.Contains(res.Stderr, "gitforwindows.org") {
		t.Fatalf("expected gitforwindows.org in stderr:\n%s", res.Stderr)
	}
	setupPSAssertMissing(t, captures["winget"])
}

func TestHeavySetupPSBootstrapPrefersRegistryInstallOverBrokenPathGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fakes stand in for WinGet")
	}
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	for _, failure := range []string{"exit", "invalid-exec-path"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			project := filepath.Join(tmpDir, "consumer with spaces")
			setupPSWriteBootstrapProject(t, project)
			registryInstall := filepath.Join(tmpDir, "Git registry install")

			res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{
				RegistryInstall: registryInstall,
				PathGitFailure:  failure,
			})
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			gotBash := setupPSResolvePath(t, strings.TrimSpace(infratest.ReadText(t, captures["git_bash"])))
			wantBash := setupPSResolvePath(t, filepath.Join(registryInstall, "bin", "bash.exe"))
			if gotBash != wantBash {
				t.Fatalf("git bash mismatch: got %q, want %q", gotBash, wantBash)
			}
			info, err := os.Stat(captures["full_args"])
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("expected full_args file, err=%v", err)
			}
		})
	}
}

func TestHeavySetupPSBootstrapClearsBashEnvAndEnvForChild(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "consumer with spaces")
	setupPSWriteBootstrapProject(t, project)

	res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{
		Env: map[string]string{
			"BASH_ENV": filepath.Join(tmpDir, "decoy bash env"),
			"ENV":      filepath.Join(tmpDir, "decoy env"),
		},
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	got, err := os.ReadFile(captures["env"])
	if err != nil {
		t.Fatalf("read env capture: %v", err)
	}
	if !bytes.Equal(got, []byte{0, 0}) {
		t.Fatalf("expected cleared BASH_ENV and ENV (\\x00\\x00), got %q", got)
	}
}

func TestHeavySetupPSBootstrapChildInheritsStandardInput(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "consumer with spaces")
	setupPSWriteBootstrapProject(t, project)

	res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{
		ReadStdin: true,
		StdinText: "interactive sentinel\n",
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if got := infratest.ReadText(t, captures["stdin"]); got != "interactive sentinel" {
		t.Fatalf("expected stdin capture %q, got %q", "interactive sentinel", got)
	}
}

func TestHeavySetupPSBootstrapRefusesNonphysicalAdjacentScript(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	nativeApp := setupPSNativeApp(t)
	for _, state := range []string{"missing", "directory", "symlink"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			project := filepath.Join(tmpDir, "consumer with spaces")
			setupPSWriteBootstrapProject(t, project)
			script := filepath.Join(project, "setup.sh")
			switch state {
			case "missing":
				if err := os.Remove(script); err != nil {
					t.Fatalf("remove %s: %v", script, err)
				}
			case "directory":
				if err := os.Remove(script); err != nil {
					t.Fatalf("remove %s: %v", script, err)
				}
				if err := os.Mkdir(script, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", script, err)
				}
			case "symlink":
				setupPSSymlinkInPlace(t, script)
			}

			res, captures := setupPSInvokeBootstrap(t, project, []string{"development"}, tmpDir, nativeApp, setupPSInvokeOpts{})
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			wantErr := "the adjacent setup.sh is missing or not a regular file"
			if state == "symlink" {
				wantErr = "must not traverse a symlink or reparse point"
			}
			if !strings.Contains(res.Stderr, wantErr) {
				t.Fatalf("expected %q in stderr:\n%s", wantErr, res.Stderr)
			}
			setupPSAssertMissing(t, captures["git_bash"])
			setupPSAssertMissing(t, captures["full_args"])
		})
	}
}

func TestHeavySetupPSNativeArgumentSerializerMatchesWindowsContract(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	tmpDir := t.TempDir()
	cases := [][2]string{
		{"", `""`},
		{"plain", `"plain"`},
		{"a b  c", `"a b  c"`},
		{`say "hi"`, `"say \"hi\""`},
		{`back\slash`, `"back\slash"`},
		{`trailing\`, `"trailing\\"`},
		{`trailing\\`, `"trailing\\\\"`},
		{`pre\"post`, `"pre\\\"post"`},
		{`two\\"q`, `"two\\\\\"q"`},
		{`x\"`, `"x\\\""`},
		{"--noprofile", `"--noprofile"`},
		{"--", `"--"`},
		{"-option-like", `"-option-like"`},
		{"h\u00e9llo snow\u2603", "\"h\u00e9llo snow\u2603\""},
	}
	inputs := make([]string, len(cases))
	expected := make([]string, len(cases))
	for i, tc := range cases {
		inputs[i] = tc[0]
		expected[i] = tc[1]
	}
	inputsJSON, err := json.Marshal(inputs)
	if err != nil {
		t.Fatalf("marshal serializer inputs: %v", err)
	}

	capture := filepath.Join(tmpDir, "serializer capture")
	harness := filepath.Join(tmpDir, "serializer harness.ps1")
	infratest.WriteText(
		t,
		harness,
		"Set-StrictMode -Version 3.0\n"+
			". $env:SETUP_WRAPPER\n"+
			"$serialized = @((ConvertFrom-Json -InputObject $env:SERIALIZER_INPUTS) |\n"+
			"  ForEach-Object { ConvertTo-NativeArgument -Argument $_ })\n"+
			"[IO.File]::WriteAllText($env:SERIALIZER_CAPTURE, ($serialized -join \"`n\"),\n"+
			"  [Text.UTF8Encoding]::new($false))\n",
	)

	res := setupPSRun(t, tmpDir, map[string]string{
		"SETUP_WRAPPER":      setupPSTemplatePath(t),
		"SERIALIZER_INPUTS":  string(inputsJSON),
		"SERIALIZER_CAPTURE": capture,
	}, "", "-File", harness)
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	got := strings.Split(infratest.ReadText(t, capture), "\n")
	if !slices.Equal(got, expected) {
		t.Fatalf("serializer outputs mismatch:\ngot:  %q\nwant: %q", got, expected)
	}
}

func TestHeavySetupPSNativeArgumentSerializerRejectsNul(t *testing.T) {
	setupPSRequirePowerShell(t)
	t.Parallel()
	tmpDir := t.TempDir()
	harness := filepath.Join(tmpDir, "nul harness.ps1")
	infratest.WriteText(
		t,
		harness,
		"Set-StrictMode -Version 3.0\n"+
			". $env:SETUP_WRAPPER\n"+
			"try {\n"+
			"  $null = ConvertTo-NativeArgument -Argument \"a`0b\"\n"+
			"} catch {\n"+
			"  [Console]::Error.WriteLine($_.Exception.Message)\n"+
			"  exit 1\n"+
			"}\n"+
			"exit 0\n",
	)

	res := setupPSRun(t, tmpDir, map[string]string{
		"SETUP_WRAPPER": setupPSTemplatePath(t),
	}, "", "-File", harness)
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "NUL") {
		t.Fatalf("expected NUL in stderr:\n%s", res.Stderr)
	}
}

func TestHeavySetupPSBootstrapTemplateHoldsNoProjectOrPackageLogic(t *testing.T) {
	t.Parallel()
	content := infratest.ReadText(t, setupPSTemplatePath(t))
	for _, forbidden := range []string{
		"third_party",
		"tools/cmd/project",
		"project.toml",
		"packages.ps1",
		"packages.sh",
		"install.ps1",
	} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("setup.ps1 must not contain %q", forbidden)
		}
	}
}

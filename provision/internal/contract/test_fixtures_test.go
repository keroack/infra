package contract_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

type tfixStopSentinel struct{}

type tfixRecordingTB struct {
	testing.TB
	failed  bool
	skipped bool
	message string
}

func (r *tfixRecordingTB) Helper() {}

func (r *tfixRecordingTB) Fatalf(format string, args ...any) {
	r.failed = true
	r.message = fmt.Sprintf(format, args...)
	panic(tfixStopSentinel{})
}

func (r *tfixRecordingTB) Fatal(args ...any) {
	r.failed = true
	r.message = fmt.Sprint(args...)
	panic(tfixStopSentinel{})
}

func (r *tfixRecordingTB) Skip(args ...any) {
	r.skipped = true
	r.message = fmt.Sprint(args...)
	panic(tfixStopSentinel{})
}

func (r *tfixRecordingTB) Skipf(format string, args ...any) {
	r.skipped = true
	r.message = fmt.Sprintf(format, args...)
	panic(tfixStopSentinel{})
}

func tfixCaptureTB(t *testing.T, fn func(testing.TB)) (failed, skipped bool, message string) {
	t.Helper()
	rec := &tfixRecordingTB{TB: t}
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(tfixStopSentinel); !ok {
					panic(r)
				}
			}
		}()
		fn(rec)
	}()
	return rec.failed, rec.skipped, rec.message
}

func TestHeavyTfixFixturesGitStartsNoBackgroundMaintenance(t *testing.T) {
	tmpDir := t.TempDir()
	repository := filepath.Join(tmpDir, "repository")
	infratest.InitGitRepo(t, repository, nil)
	trace := filepath.Join(tmpDir, "trace")
	infratest.RunCmd(t, infratest.CmdOptions{
		Dir: repository,
		Env: map[string]string{"GIT_TRACE": trace},
	}, "git", "commit", "--allow-empty", "-qm", "empty")
	if got := infratest.ReadText(t, trace); strings.Contains(got, "maintenance") {
		t.Fatalf("fixture git started background maintenance:\n%s", got)
	}
}

func TestHeavyTfixFixturesCompilerRunsWithoutCallersWrapper(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("Cargo is not installed")
	}
	callerDir := t.TempDir()
	logPath := filepath.Join(callerDir, "wrapped")
	wrapper := filepath.Join(callerDir, "wrapper")
	infratest.WriteExecutable(t, wrapper, fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %s\nexec \"$@\"\n", infratest.ShellQuote(logPath)))
	t.Setenv("RUSTC_WRAPPER", wrapper)

	projDir := t.TempDir()
	infratest.WriteText(t, filepath.Join(projDir, "Cargo.toml"), "[package]\nname = \"fixture\"\nversion = \"0.1.0\"\nedition = \"2024\"\n")
	infratest.WriteText(t, filepath.Join(projDir, "src", "lib.rs"), "")

	// StripRawCompilers drops RUSTC_WRAPPER/RUSTC_WORKSPACE_WRAPPER/SCCACHE_* just as raw_compilers did,
	// while keeping the host's RUSTUP_HOME/RUSTUP_TOOLCHAIN intact for cargo.
	cleanEnv := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	infratest.RunCmd(t, infratest.CmdOptions{Dir: projDir, FullEnv: cleanEnv}, "cargo", "generate-lockfile", "--offline")
	if data, err := os.ReadFile(logPath); err == nil {
		t.Fatalf("compiler wrapper ran unexpectedly:\n%s", string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat wrapper log: %v", err)
	}
}

func TestTfixMissingJqFailsRequiredCIContracts(t *testing.T) {
	for _, envName := range []string{"ACT", "GITHUB_ACTIONS"} {
		t.Run(envName, func(t *testing.T) {
			t.Setenv("ACT", "")
			t.Setenv("GITHUB_ACTIONS", "")
			t.Setenv(envName, "true")

			failed, skipped, msg := tfixCaptureTB(t, func(tb testing.TB) {
				infratest.RequireExecutableWith(tb, "jq", "local jq is optional", func(string) (string, error) {
					return "", exec.ErrNotFound
				})
			})
			if !failed || skipped {
				t.Fatalf("expected failure (not skip), got failed=%v skipped=%v msg=%q", failed, skipped, msg)
			}
			if !strings.Contains(msg, "required CI executable is unavailable: jq") {
				t.Fatalf("failure message = %q, want substring %q", msg, "required CI executable is unavailable: jq")
			}
		})
	}
}

func TestHeavyTfixNativeFixturePreservesArgumentsAndScriptOverrides(t *testing.T) {
	tmpDir := t.TempDir()
	dir := filepath.Join(tmpDir, "-fixture commands with spaces")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	command := filepath.Join(dir, "uv")
	logPath := filepath.Join(tmpDir, "arguments with spaces.log")
	script := fmt.Sprintf("#!/bin/bash\nprintf '%%s\\0' \"$@\" > %s\nprintf original\n", infratest.ShellQuote(infratest.PosixPath(logPath)))
	infratest.WriteNativeCommand(t, command, script)

	entrypoint := command
	if runtime.GOOS == "windows" {
		entrypoint += ".exe"
	}
	arguments := []string{"--option", `space and "quote"`, "é & | ^ < >", `trailing\`}
	var expectedLog bytes.Buffer
	for _, arg := range arguments {
		expectedLog.WriteString(arg)
		expectedLog.WriteByte(0)
	}

	for _, state := range []string{"original", "replacement"} {
		if state == "replacement" {
			replaced := strings.ReplaceAll(script, "printf original", "printf replacement")
			if err := os.WriteFile(command, []byte(replaced), 0o755); err != nil {
				t.Fatalf("overwrite command script: %v", err)
			}
		}
		res := infratest.TryCmd(t, infratest.CmdOptions{
			Dir:     tmpDir,
			Timeout: 30 * time.Second,
		}, entrypoint, arguments...)
		if res.ExitCode != 0 {
			t.Fatalf("state=%s exit=%d stderr=%s", state, res.ExitCode, res.Stderr)
		}
		if res.Stdout != state {
			t.Fatalf("state=%s stdout=%q, want %q", state, res.Stdout, state)
		}
		gotLog, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		if !bytes.Equal(gotLog, expectedLog.Bytes()) {
			t.Fatalf("state=%s log=%q, want %q", state, gotLog, expectedLog.Bytes())
		}
	}
}

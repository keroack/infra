package main_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func launchBashLauncher(t testing.TB, tmpDir string) (string, string, map[string]string) {
	t.Helper()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "launcher with spaces")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	launcher := filepath.Join(root, "provision", "packages.sh")
	trampCopyFile(t, infratest.RepoPath(t, "provision", "packages.sh"), launcher)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)
	capture := filepath.Join(filepath.Dir(launcher), "captured arguments")
	env["CAPTURE_PATH"] = capture
	return launcher, capture, env
}

func launchInfraPrefix(launcher string) []byte {
	infraRoot := filepath.Dir(filepath.Dir(launcher))
	var buf bytes.Buffer
	buf.WriteString("--infra")
	buf.WriteByte(0)
	buf.WriteString(trampShPosix(infraRoot))
	buf.WriteByte(0)
	return buf.Bytes()
}

func launchRunBashLauncher(t testing.TB, launcher string, env map[string]string, args ...string) infratest.CmdResult {
	t.Helper()
	sh := trampRequireSh(t)
	var parts []string
	for _, name := range []string{"CAPTURE_PATH", "ENGINE_STATUS"} {
		val := env[name]
		if val == "" {
			continue
		}
		if name == "CAPTURE_PATH" {
			val = filepath.Base(val)
		}
		parts = append(parts, name+"="+infratest.ShellQuote(val))
	}
	parts = append(parts, "./"+infratest.ShellQuote(filepath.Base(launcher)))
	for _, a := range args {
		parts = append(parts, infratest.ShellQuote(a))
	}
	runner := infratest.ResolveBash()
	if runner == "" {
		runner = sh
	}
	res := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     filepath.Dir(launcher),
		FullEnv: env,
	}, runner, "-c", strings.Join(parts, " "))
	if runtime.GOOS == "windows" && res.ExitCode != 0 && strings.Contains(res.Stderr, "WSL (") {
		t.Skip("POSIX bash is not functional on this Windows host")
	}
	return res
}

func TestHeavyLaunchBashPublicLauncherHelpDelegatesToCatalogEngine(t *testing.T) {
	launcher, capture, env := launchBashLauncher(t, t.TempDir())
	res := launchRunBashLauncher(t, launcher, env, "--help")
	if res.ExitCode != 0 {
		t.Fatalf("--help failed (%d): %s", res.ExitCode, res.Stderr)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	want := append(launchInfraPrefix(launcher), []byte("--help\x00")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("capture = %q, want %q", got, want)
	}
}

func TestHeavyLaunchBashPublicLauncherRequiresActionInsteadOfImplyingAll(t *testing.T) {
	trampRequireSh(t)
	launcher, capture, env := launchBashLauncher(t, t.TempDir())

	res := launchRunBashLauncher(t, launcher, env)
	if res.ExitCode != 1 {
		t.Fatalf("exit = %d, want 1", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "requires an explicit package, capability, or all selection") {
		t.Fatalf("stderr = %q", res.Stderr)
	}
	if _, err := os.Stat(capture); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture should not exist")
	}
	if trampBuilds(t, env) != 0 {
		t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
	}
}

func TestHeavyLaunchBashPublicLauncherForwardsExactArgumentsAndExitStatus(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	launcher, capture, env := launchBashLauncher(t, tmpDir)
	launcherCapture := filepath.Join(tmpDir, "captured launcher")
	env["ENGINE_STATUS"] = "194"
	env["KEROACK_PROVISION_LAUNCHER"] = "powershell"
	env["LAUNCHER_CAPTURE"] = launcherCapture

	res := launchRunBashLauncher(t, launcher, env, "install", "--root", "python=/root with spaces", "python", "3.14.7")
	if res.ExitCode != 194 {
		t.Fatalf("exit = %d, want 194 (stderr=%q)", res.ExitCode, res.Stderr)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	want := append(launchInfraPrefix(launcher), []byte("install\x00--root\x00python=/root with spaces\x00python\x003.14.7\x00")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("capture = %q, want %q", got, want)
	}
	wantKind := "sh"
	if strings.HasSuffix(trampArtifactForSh(t), ".exe") {
		wantKind = "git-bash"
	}
	if gotKind := strings.TrimSpace(infratest.ReadText(t, launcherCapture)); gotKind != wantKind {
		t.Fatalf("launcher kind = %q, want %q", gotKind, wantKind)
	}
}

func TestHeavyLaunchBashPublicLauncherForwardsCatalogOutdated(t *testing.T) {
	trampRequireSh(t)
	launcher, capture, env := launchBashLauncher(t, t.TempDir())

	res := launchRunBashLauncher(t, launcher, env, "catalog", "outdated")
	if res.ExitCode != 0 {
		t.Fatalf("catalog outdated failed (%d): %s", res.ExitCode, res.Stderr)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	want := append(launchInfraPrefix(launcher), []byte("catalog\x00outdated\x00")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("capture = %q, want %q", got, want)
	}
}

func TestHeavyLaunchBashPublicLauncherRejectsInternalActionsBeforeEngine(t *testing.T) {
	trampRequireSh(t)
	launcher, capture, env := launchBashLauncher(t, t.TempDir())

	res := launchRunBashLauncher(t, launcher, env, "runner-contract")
	want := "public package action must be install, verify, plan, env, config, cache, lock, confine, hook, project, act, or catalog"
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, want) {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(capture); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture should not exist")
	}
	if trampBuilds(t, env) != 0 {
		t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
	}
}

func TestHeavyLaunchBashEnvForwardsFormatAndFailureWithoutRepair(t *testing.T) {
	trampRequireSh(t)
	launcher, capture, env := launchBashLauncher(t, t.TempDir())
	env["ENGINE_STATUS"] = "7"

	res := launchRunBashLauncher(t, launcher, env, "env", "--format", "nul")
	if res.ExitCode != 7 {
		t.Fatalf("exit = %d, want 7", res.ExitCode)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	want := append(launchInfraPrefix(launcher), []byte("env\x00--format\x00nul\x00")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("capture = %q, want %q", got, want)
	}
}

func TestHeavyLaunchBashLauncherForwardsConfigurationAndCacheOperations(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"config-set", []string{"config", "set", "--scope", "user", "cache.uv.path", "/disk with spaces/uv"}},
		{"cache-env", []string{"cache", "env", "--for", "container", "--format", "json"}},
		{"env-cache", []string{"env", "--format", "nul", "--cache"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			launcher, capture, env := launchBashLauncher(t, t.TempDir())
			res := launchRunBashLauncher(t, launcher, env, tc.args...)
			if res.ExitCode != 0 {
				t.Fatalf("failed (%d): %s", res.ExitCode, res.Stderr)
			}
			got, err := os.ReadFile(capture)
			if err != nil {
				t.Fatalf("read capture: %v", err)
			}
			want := launchInfraPrefix(launcher)
			for _, a := range tc.args {
				want = append(want, []byte(a)...)
				want = append(want, 0)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("capture = %q, want %q", got, want)
			}
		})
	}
}

func TestHeavyLaunchBashPublicLauncherServesEngineInfoWithoutRunningEngine(t *testing.T) {
	trampRequireSh(t)
	launcher, capture, env := launchBashLauncher(t, t.TempDir())

	res := launchRunBashLauncher(t, launcher, env, "engine-info")
	if res.ExitCode != 0 {
		t.Fatalf("engine-info failed (%d): %s", res.ExitCode, res.Stderr)
	}
	records := trampEngineInfoRecords(t, []byte(res.Stdout))
	if len(records) < 4 {
		t.Fatalf("too few records: %#v", records)
	}
	var headTags []string
	head := map[string]string{}
	for _, rec := range records[:4] {
		headTags = append(headTags, rec.tag)
		head[rec.tag] = rec.value
	}
	if !slices.Equal(headTags, []string{"engine", "key", "platform", "go"}) {
		t.Fatalf("head tags = %v", headTags)
	}
	var inputs []string
	for _, rec := range records[4:] {
		if rec.tag != "input" {
			t.Fatalf("unexpected tag %q", rec.tag)
		}
		inputs = append(inputs, rec.value)
	}
	if info, err := os.Stat(head["engine"]); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("engine %s is not a regular file", head["engine"])
	}
	if filepath.Base(filepath.Dir(head["engine"])) != head["key"] {
		t.Fatalf("engine parent != key: %v", head)
	}
	if head["platform"] != trampPlatformForSh(t) {
		t.Fatalf("platform = %q, want %q", head["platform"], trampPlatformForSh(t))
	}
	wantInputs := []string{"go.mod", "go.sum", "provision/cmd/keroack-provision/main.go", "provision/internal/part/part.go"}
	if !slices.Equal(inputs, wantInputs) {
		t.Fatalf("inputs = %v, want %v", inputs, wantInputs)
	}
	if _, err := os.Stat(capture); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture should not exist")
	}
	if trampBuilds(t, env) != 1 {
		t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
	}
}

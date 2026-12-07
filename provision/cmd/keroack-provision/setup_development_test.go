package main_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

var devSetupDevelopmentArgs = func() []string {
	caps := []string{"bash", "direnv", "gh", "git", "jq", "node", "pwsh", "python", "ripgrep", "uv"}
	out := make([]string, 0, len(caps)*2)
	for _, cap := range caps {
		out = append(out, "--capability", cap)
	}
	return out
}()

func devSetupCopyFile(t testing.TB, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	infratest.WriteFile(t, dst, data, info.Mode().Perm())
}

func devSetupFixtureRoot(t testing.TB, root, starter string) map[string]string {
	t.Helper()
	if starter == "" {
		starter = "python-workspace"
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	for _, rel := range []string{"setup.sh", "tools/cmd/project/setup.sh"} {
		devSetupCopyFile(t, infratest.RepoPath(t, filepath.FromSlash(rel)), filepath.Join(root, filepath.FromSlash(rel)))
	}
	for _, name := range []string{"pyproject.toml", "uv.lock", ".pre-commit-config.yaml"} {
		infratest.WriteText(t, filepath.Join(root, name), "fixture\n")
	}
	for name, text := range infratest.StartedFiles(t, starter, "", "") {
		infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(name)), text)
	}
	infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"infra\"\n")
	infratest.WriteText(t, filepath.Join(root, "tools", "cmd", "project", "install-git-hooks.py"), "fixture\n")

	managed := filepath.Join(root, "managed tools")
	infratest.WriteStub(t, managed, "uv",
		"#!/bin/bash\nset -euo pipefail\n"+
			`printf "uv" >> "$SETUP_LOG"`+"\n"+
			`printf "\t%s" "$@" >> "$SETUP_LOG"`+"\n"+
			`if [[ -n "${UV_PROJECT_ENVIRONMENT:-}" ]]; then`+"\n"+
			`  printf "\tUV_PROJECT_ENVIRONMENT=%s" "$UV_PROJECT_ENVIRONMENT" >> "$SETUP_LOG"`+"\n"+
			"fi\n"+
			`if [[ "$1" == sync ]]; then printf "\tUV_PYTHON=%s" "$UV_PYTHON" >> "$SETUP_LOG"; fi`+"\n"+
			`printf "\n" >> "$SETUP_LOG"`+"\n"+
			`if [[ "$1" == sync ]]; then [[ "$UV_PYTHON_DOWNLOADS" == never ]]; fi`+"\n"+
			`if [[ "$1" == sync && -n "${EXPECT_SYNC_CWD:-}" ]]; then`+"\n"+
			`  [[ "$PWD" == "$EXPECT_SYNC_CWD" ]]; fi`+"\n",
	)
	infratest.WriteText(t, filepath.Join(managed, "python"), "managed interpreter fixture\n")

	launcher := filepath.Join(root, "provision", "packages.sh")
	engineWrapper := infratest.PosixPath(infratest.HostEngineWrapper(t))
	infratest.WriteExecutable(t, launcher,
		"#!/bin/bash\nset -euo pipefail\n"+
			`if [[ "$1" == project && ("$2" == plan || "$2" == install-args) ]]; then`+"\n"+
			"  infra_args=()\n"+
			`  [[ ! -f "${0%/*}/../scaffold/templates/registry.toml" ]] || `+
			`infra_args=(--infra "$(cd -- "${0%/*}/.." && pwd -P)")`+"\n"+
			fmt.Sprintf(`  exec "%s" "${infra_args[@]}" "$@"`, engineWrapper)+"\n"+
			"fi\n"+
			`printf "packages" >> "$SETUP_LOG"`+"\n"+
			`printf "\t%s" "$@" >> "$SETUP_LOG"`+"\n"+
			`printf "\n" >> "$SETUP_LOG"`+"\n"+
			`if [[ "$1 $2" == "project refresh" ]]; then`+"\n"+
			`  printf "engine refresh output\n"; printf "engine refresh diagnostic\n" >&2`+"\n"+
			`  exit "${REFRESH_STATUS:-0}"`+"\n"+
			"fi\n"+
			`if [[ "$1" == install ]]; then`+"\n"+
			`  if [[ "${2:-}" == --capability && "${3:-}" == jq && $# == 5 ]]; then`+"\n"+
			`    [[ "${JQ_INSTALL_STATUS:-0}" == 0 ]] || exit "$JQ_INSTALL_STATUS"`+"\n"+
			`    "$FIXTURE_CP" "$FIXTURE_JQ" "$MANAGED_BIN/jq"`+"\n"+
			"  fi\n"+
			`  exit "${INSTALL_STATUS:-0}"`+"\n"+
			"fi\n"+
			`if [[ "$1" == cache ]]; then`+"\n"+
			`  printf "%s\0" UV_CACHE_DIR "$MANAGED_BIN/uv cache" DONE ""; exit 0`+"\n"+
			"fi\n"+
			`if [[ "$1 $2" == "config apply" ]]; then exit "${APPLY_STATUS:-0}"; fi`+"\n"+
			`if [[ "$1" != env ]]; then exit 0; fi`+"\n"+
			`if [[ "${ACTIVATION_PROBE:-0}" == 1 ]]; then`+"\n"+
			`  printf '%s\n' `+
			`'printf "%s\t%s\n" "${BASH_SOURCE[0]}" `+
			`"$(stat -c %a -- "${BASH_SOURCE[0]}")" >> "$ACTIVATION_LOG"'`+"\n"+
			`  printf "%s\n" "${ACTIVATION_COMMAND:-true}"`+"\n"+
			"fi\n"+
			`[[ "${ENV_STATUS:-0}" == 0 ]] || exit "$ENV_STATUS"`+"\n"+
			`if [[ "${EMPTY_ENV:-0}" == 1 ]]; then exit 0; fi`+"\n"+
			`printf 'export PATH=%q\nexport UV_PYTHON=%q\n' `+
			`"$MANAGED_BIN${PATH:+:$PATH}" "$MANAGED_BIN/python"`+"\n",
	)

	env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	delete(env, "UV_PROJECT_ENVIRONMENT")
	delete(env, "XDG_CACHE_HOME")
	localAppData := filepath.Join(root, "local app data")
	if err := os.MkdirAll(localAppData, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", localAppData, err)
	}
	env["HOME"] = infratest.PosixPath(filepath.Join(root, "fake home"))
	env["LOCALAPPDATA"] = localAppData
	env["SETUP_LOG"] = infratest.PosixPath(filepath.Join(root, "setup.log"))
	env["MANAGED_BIN"] = infratest.PosixPath(managed)
	env["UV_PYTHON"] = "/stale/managed/python"
	return env
}

func devSetupRun(t testing.TB, root string, env map[string]string, cwd string, args ...string) infratest.CmdResult {
	t.Helper()
	if cwd == "" {
		cwd = root
	}
	return infratest.TryBash(t, infratest.CmdOptions{
		Dir:     cwd,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}, filepath.Join(root, "setup.sh"), args...)
}

func devSetupDevelopment(t testing.TB, root string, env map[string]string, cwd string, args ...string) infratest.CmdResult {
	t.Helper()
	all := append([]string{"development"}, args...)
	return devSetupRun(t, root, env, cwd, all...)
}

func devSetupCalls(t testing.TB, root string) [][]string {
	t.Helper()
	logPath := filepath.Join(root, "setup.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("read %s: %v", logPath, err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	out := make([][]string, len(lines))
	for i, line := range lines {
		out[i] = strings.Split(line, "\t")
	}
	return out
}

func devSetupWithoutJq(t testing.TB, root string, env map[string]string, managed bool) {
	t.Helper()
	pathDir := filepath.Join(root, "initial tools")
	if err := os.MkdirAll(pathDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", pathDir, err)
	}
	for _, name := range []string{"bash", "git", "dirname", "mktemp", "rm", "stat"} {
		exe, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("required tool %s not found: %v", name, err)
		}
		devSetupCopyFile(t, exe, filepath.Join(pathDir, name))
	}
	env["PATH"] = infratest.PosixPath(pathDir)
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		jqPath = "jq"
	}
	cpPath, err := exec.LookPath("cp")
	if err != nil {
		cpPath = "cp"
	}
	env["FIXTURE_JQ"] = infratest.PosixPath(jqPath)
	env["FIXTURE_CP"] = infratest.PosixPath(cpPath)
	if managed {
		devSetupCopyFile(t, jqPath, filepath.Join(root, "managed tools", "jq"))
	}
}

func TestHeavyDevSetupAlwaysProvisionsAndUsesExactPython(t *testing.T) {
	infratest.RequireBash(t)
	for _, policy := range []string{"ask", "never", "allow"} {
		t.Run(policy, func(t *testing.T) {
			tmpDir := t.TempDir()
			root := filepath.Join(tmpDir, "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			project := infratest.BashPwd(t, root)
			env["EXPECT_SYNC_CWD"] = project

			res := devSetupDevelopment(t, root, env, tmpDir, "--elevation", policy)
			if res.ExitCode != 0 {
				t.Fatalf("development failed (%d): %s", res.ExitCode, res.Stderr)
			}
			events := devSetupCalls(t, root)
			interpreter := infratest.PosixPath(filepath.Join(root, "managed tools", "python"))
			wantInstall := append([]string{"packages", "install"}, devSetupDevelopmentArgs...)
			wantInstall = append(wantInstall, "--elevation", policy)
			wantHead := [][]string{
				wantInstall,
				{"packages", "env", "--format", "sh"},
				{"packages", "cache", "env", "--format", "nul"},
				{"uv", "sync", "--locked", "UV_PYTHON=" + interpreter},
				{"uv", "run", "--directory", project, "--locked", "python", project + "/tools/cmd/project/install-git-hooks.py", project, project},
			}
			if len(events) < 5 || !reflect.DeepEqual(events[:5], wantHead) {
				t.Fatalf("events[:5] =\n%#v\nwant\n%#v", events, wantHead)
			}
			if !strings.Contains(res.Stdout, "Development environment ready.") {
				t.Fatalf("stdout missing ready message:\n%s", res.Stdout)
			}
		})
	}
}

func TestHeavyDevSetupDevelopmentWritesActsConfigurationWhenItProvisionsAct(t *testing.T) {
	infratest.RequireBash(t)
	for _, starter := range []string{"python-workspace", "python-service"} {
		t.Run(starter, func(t *testing.T) {
			tmpDir := t.TempDir()
			root := filepath.Join(tmpDir, "setup with spaces")
			env := devSetupFixtureRoot(t, root, starter)
			if starter == "python-service" {
				devSetupCopyFile(t,
					infratest.RepoPath(t, "scaffold", "templates", "starter", "python-service", ".keroack", "images.example.json"),
					filepath.Join(root, ".keroack", "images.json"),
				)
			}
			res := devSetupDevelopment(t, root, env, tmpDir)
			if res.ExitCode != 0 {
				t.Fatalf("development failed (%d): %s", res.ExitCode, res.Stderr)
			}
			events := devSetupCalls(t, root)
			for _, scope := range [][]string{{}, {"--root", infratest.PosixPath(root)}} {
				want := append([]string{"packages", "act", "config"}, scope...)
				want = append(want, "--write")
				written := slices.ContainsFunc(events, func(e []string) bool { return slices.Equal(e, want) })
				if written != (starter == "python-service") {
					t.Fatalf("starter=%s scope=%v written=%v, events=%#v", starter, scope, written, events)
				}
			}
		})
	}
}

func TestHeavyDevSetupFailureStopsBeforeDependencies(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		name           string
		overrides      map[string]string
		expectedStatus int
		diagnostic     string
	}{
		{"install-status-7", map[string]string{"INSTALL_STATUS": "7"}, 7, ""},
		{"empty-env", map[string]string{"EMPTY_ENV": "1"}, 1, "exact managed Python interpreter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			maps.Copy(env, tc.overrides)
			res := devSetupDevelopment(t, root, env, root)
			if res.ExitCode != tc.expectedStatus {
				t.Fatalf("exit = %d, want %d (stderr=%q)", res.ExitCode, tc.expectedStatus, res.Stderr)
			}
			if tc.diagnostic != "" && !strings.Contains(res.Stderr, tc.diagnostic) {
				t.Fatalf("stderr %q missing %q", res.Stderr, tc.diagnostic)
			}
			for _, ev := range devSetupCalls(t, root) {
				if len(ev) > 0 && ev[0] == "uv" {
					t.Fatalf("uv should not have been called: %v", ev)
				}
			}
			if strings.Contains(res.Stdout, "Development environment ready.") {
				t.Fatalf("unexpected ready message")
			}
		})
	}
}

func TestHeavyDevSetupFailedConfigApplyNamesEachFileItWrites(t *testing.T) {
	infratest.RequireBash(t)
	root := filepath.Join(t.TempDir(), "setup")
	env := devSetupFixtureRoot(t, root, "python-workspace")
	env["APPLY_STATUS"] = "1"
	res := devSetupDevelopment(t, root, env, root)
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit")
	}
	want := "config apply did not write the machine configuration's files: direnv's configuration, the user's tmpfiles rules and the cache cleanup units"
	if !strings.Contains(res.Stderr, want) {
		t.Fatalf("stderr %q missing %q", res.Stderr, want)
	}
	if strings.Contains(res.Stdout, "Development environment ready.") {
		t.Fatalf("unexpected ready message")
	}
}

func TestHeavyDevSetupInvalidPolicyHasNoProvisioningEffect(t *testing.T) {
	infratest.RequireBash(t)
	root := filepath.Join(t.TempDir(), "setup with spaces")
	env := devSetupFixtureRoot(t, root, "python-workspace")
	res := devSetupDevelopment(t, root, env, root, "--elevation", "automatic")
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit")
	}
	if !strings.Contains(res.Stderr, "invalid elevation policy") {
		t.Fatalf("stderr %q missing invalid elevation policy", res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "setup.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("setup.log should not exist")
	}
}

func TestHeavyDevSetupDependencyHookRunsAtRootAndConfinesTransport(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		name          string
		preparation   string
		syncStatus    int
		cleanupStatus int
		hookStatus    int
		status        int
	}{
		{"ok", "true", 0, 0, 0, 0},
		{"false", "false", 0, 0, 0, 1},
		{"pipefail", "false | true", 0, 0, 0, 1},
		{"unset-var", `echo "$UNSET_PREPARATION_VALUE"`, 0, 0, 0, 1},
		{"sync-29", "true", 29, 0, 0, 29},
		{"cleanup-31", "true", 0, 31, 0, 31},
		{"hook-47", "true", 0, 0, 47, 47},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			root := filepath.Join(tmpDir, "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			project := infratest.BashPwd(t, root)
			env["PROJECT_ROOT"] = project
			env["CALLER_ROOT"] = infratest.BashPwd(t, tmpDir)
			env["GIT_CONFIG_COUNT"] = "0"
			env["GIT_ALLOW_PROTOCOL"] = "https"
			env["SYNC_STATUS"] = strconv.Itoa(tc.syncStatus)
			env["CLEANUP_STATUS"] = strconv.Itoa(tc.cleanupStatus)
			env["HOOK_STATUS"] = strconv.Itoa(tc.hookStatus)

			if err := os.MkdirAll(filepath.Join(root, "working directory"), 0o755); err != nil {
				t.Fatalf("mkdir working directory: %v", err)
			}
			infratest.WriteText(t, filepath.Join(root, "tools", "prepare-python-dependencies.sh"),
				`printf "prepare\t%s\n" "$PWD" >> "$SETUP_LOG"`+"\n"+
					`PREPARED_DIR="$PROJECT_ROOT/prepared transport"`+"\n"+
					`mkdir -- "$PREPARED_DIR"`+"\n"+
					`trap 'status=$?; rm -rf -- "$PREPARED_DIR"; printf "cleanup\t%s\n" "$status" >> "$SETUP_LOG"; (exit "$CLEANUP_STATUS"); exit "$status"' EXIT`+"\n"+
					"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=url.file:///synthetic.insteadOf\n"+
					"export GIT_CONFIG_VALUE_0=https://example.invalid/source GIT_ALLOW_PROTOCOL=file\n"+
					`cd -- "$PROJECT_ROOT/working directory"`+"\n"+
					tc.preparation+"\n"+
					`printf "prepared\n" >> "$SETUP_LOG"`+"\n",
			)
			infratest.WriteExecutable(t, filepath.Join(root, "managed tools", "uv"),
				"#!/bin/bash\nset -euo pipefail\n"+
					`printf 'uv' >> "$SETUP_LOG"`+"\n"+
					`printf '\t%s' "$@" >> "$SETUP_LOG"`+"\n"+
					`printf '\n' >> "$SETUP_LOG"`+"\n"+
					`if [[ "$1" == sync ]]; then`+"\n"+
					`[[ "$UV_PYTHON_DOWNLOADS" == never ]]`+"\n"+
					`[[ "$GIT_CONFIG_COUNT" == 1 && "$GIT_ALLOW_PROTOCOL" == file ]]`+"\n"+
					`[[ "$GIT_CONFIG_KEY_0" == url.file:///synthetic.insteadOf ]]`+"\n"+
					`[[ "$GIT_CONFIG_VALUE_0" == https://example.invalid/source ]]`+"\n"+
					`[[ -d "$PROJECT_ROOT/prepared transport" && "$PWD" == "$PROJECT_ROOT/working directory" ]]`+"\n"+
					`exit "$SYNC_STATUS"`+"\n"+
					"fi\n"+
					`[[ "$GIT_CONFIG_COUNT" == 0 && "$GIT_ALLOW_PROTOCOL" == https ]]`+"\n"+
					`[[ ! -e "$PROJECT_ROOT/prepared transport" && "$PWD" == "$CALLER_ROOT" ]]`+"\n"+
					`exit "$HOOK_STATUS"`+"\n",
			)

			res := devSetupDevelopment(t, root, env, tmpDir)
			if res.ExitCode != tc.status {
				t.Fatalf("exit = %d, want %d (stderr=%q)", res.ExitCode, tc.status, res.Stderr)
			}
			wantInstall := append([]string{"packages", "install"}, devSetupDevelopmentArgs...)
			wantInstall = append(wantInstall, "--elevation", "ask")
			expected := [][]string{
				wantInstall,
				{"packages", "env", "--format", "sh"},
				{"packages", "cache", "env", "--format", "nul"},
				{"prepare", project},
			}
			if tc.preparation == "true" {
				expected = append(expected, []string{"prepared"}, []string{"uv", "sync", "--locked"})
			}
			cleanupCode := 1
			if tc.preparation == "true" {
				cleanupCode = tc.syncStatus
			}
			expected = append(expected, []string{"cleanup", strconv.Itoa(cleanupCode)})
			if tc.preparation == "true" && tc.syncStatus == 0 && tc.cleanupStatus == 0 {
				expected = append(expected, []string{
					"uv", "run", "--directory", project, "--locked", "python",
					project + "/tools/cmd/project/install-git-hooks.py", project, project,
				})
			}
			if tc.status == 0 {
				expected = append(expected, []string{"packages", "config", "apply"})
			}
			if got := devSetupCalls(t, root); !reflect.DeepEqual(got, expected) {
				t.Fatalf("calls =\n%#v\nwant\n%#v", got, expected)
			}
			if _, err := os.Stat(filepath.Join(root, "prepared transport")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("prepared transport was not cleaned up")
			}
			if strings.Contains(res.Stdout, "Development environment ready.") != (tc.status == 0) {
				t.Fatalf("ready message mismatch for status %d: stdout=%q", tc.status, res.Stdout)
			}
		})
	}
}

func TestHeavyDevSetupDependencyHookRejectsNonregularEntries(t *testing.T) {
	infratest.RequireBash(t)
	for _, entry := range []string{"directory", "symlink", "dangling-symlink", "fifo"} {
		t.Run(entry, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			hook := filepath.Join(root, "tools", "prepare-python-dependencies.sh")
			switch entry {
			case "directory":
				if err := os.MkdirAll(hook, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", hook, err)
				}
			case "fifo":
				mkfifo, err := exec.LookPath("mkfifo")
				if err != nil {
					t.Skip("FIFOs are not available")
				}
				infratest.RunCmd(t, infratest.CmdOptions{Dir: root}, mkfifo, hook)
			case "symlink", "dangling-symlink":
				target := filepath.Join(root, "target.sh")
				if entry == "symlink" {
					infratest.WriteText(t, target, "exit 77\n")
				}
				if err := os.Symlink(target, hook); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			default:
				t.Fatalf("unknown entry %q", entry)
			}

			res := devSetupDevelopment(t, root, env, root)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit")
			}
			if !strings.Contains(res.Stderr, "tools/prepare-python-dependencies.sh must be a regular file") {
				t.Fatalf("stderr %q missing regular file diagnostic", res.Stderr)
			}
			if len(devSetupCalls(t, root)) != 0 {
				t.Fatalf("expected no calls, got %#v", devSetupCalls(t, root))
			}
			if strings.Contains(res.Stdout, "Development environment ready.") {
				t.Fatalf("unexpected ready message")
			}
		})
	}
}

func TestHeavyDevSetupActivationSourcesOnlyCompletePrivateScriptAndCleansEveryPath(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		name           string
		producerStatus int
		command        string
		status         int
	}{
		{"ok", 0, "true", 0},
		{"producer-41", 41, "true", 1},
		{"return-43", 0, "return 43", 43},
		{"exit-47", 0, "exit 47", 47},
		{"kill-term", 0, "kill -TERM $$", 143},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			root := filepath.Join(tmpDir, "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			temporary := filepath.Join(tmpDir, "private temporary files")
			if err := os.MkdirAll(temporary, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", temporary, err)
			}
			activationLog := filepath.Join(tmpDir, "activation log")
			env["TMPDIR"] = infratest.PosixPath(temporary)
			env["ACTIVATION_PROBE"] = "1"
			env["ACTIVATION_LOG"] = infratest.PosixPath(activationLog)
			env["ACTIVATION_COMMAND"] = tc.command
			env["ENV_STATUS"] = strconv.Itoa(tc.producerStatus)

			res := devSetupDevelopment(t, root, env, root)
			if res.ExitCode != tc.status {
				t.Fatalf("exit = %d, want %d (stderr=%q)", res.ExitCode, tc.status, res.Stderr)
			}
			if tc.producerStatus != 0 {
				if _, err := os.Stat(activationLog); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("partial producer output was sourced")
				}
			} else {
				parts := strings.Split(strings.TrimSpace(infratest.ReadText(t, activationLog)), "\t")
				if len(parts) != 2 {
					t.Fatalf("malformed activation log: %v", parts)
				}
				script, mode := parts[0], parts[1]
				if filepath.Dir(script) != temporary {
					t.Fatalf("script parent = %q, want %q", filepath.Dir(script), temporary)
				}
				if mode != "600" {
					t.Fatalf("script mode = %q, want 600", mode)
				}
				if _, err := os.Stat(script); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("temporary activation script %s still exists", script)
				}
			}
			leftovers, err := os.ReadDir(temporary)
			if err != nil {
				t.Fatalf("readdir %s: %v", temporary, err)
			}
			if len(leftovers) != 0 {
				t.Fatalf("temporary dir not empty: %v", leftovers)
			}
			if tc.status != 0 {
				for _, ev := range devSetupCalls(t, root) {
					if len(ev) > 0 && (ev[0] == "uv" || ev[0] == "install-git-hooks") {
						t.Fatalf("unexpected call after failure: %v", ev)
					}
				}
			}
		})
	}
}

func TestHeavyDevSetupFirstUsePlansThenActivatesOrInstallsOnlyJq(t *testing.T) {
	infratest.RequireBash(t)
	for _, managed := range []bool{false, true} {
		for _, task := range []string{"install", "development", "warm"} {
			t.Run(fmt.Sprintf("%s/managed=%t", task, managed), func(t *testing.T) {
				tmpDir := t.TempDir()
				root := filepath.Join(tmpDir, "setup with spaces")
				env := devSetupFixtureRoot(t, root, "python-workspace")
				devSetupWithoutJq(t, root, env, managed)
				env["ACTIVATION_PROBE"] = "1"
				activationLog := filepath.Join(tmpDir, "activations")
				env["ACTIVATION_LOG"] = infratest.PosixPath(activationLog)

				if task == "warm" {
					for _, rel := range []string{"scaffold/templates/registry.toml", "provision/catalog.json"} {
						devSetupCopyFile(t, infratest.RepoPath(t, filepath.FromSlash(rel)), filepath.Join(root, filepath.FromSlash(rel)))
					}
					infratest.Git(t, root, "init", "-q", infratest.PosixPath(root))
					infratest.Git(t, root, "-C", infratest.PosixPath(root), "config", "alias.act", `!f() { printf "local-ci\n" >> "$SETUP_LOG"; }; f`)
				}

				res := devSetupRun(t, root, env, root, task)
				if res.ExitCode != 0 {
					t.Fatalf("setup.sh %s failed (%d): %s", task, res.ExitCode, res.Stderr)
				}
				events := devSetupCalls(t, root)
				var preliminary [][]string
				if task != "install" {
					preliminary = append(preliminary, []string{"packages", "env", "--format", "sh"})
					if !managed {
						preliminary = append(preliminary,
							[]string{"packages", "install", "--capability", "jq", "--elevation", "never"},
							[]string{"packages", "env", "--format", "sh"},
						)
					}
				}
				wantInstall := append([]string{"packages", "install"}, devSetupDevelopmentArgs...)
				if task == "warm" {
					wantInstall = append(wantInstall, "--elevation", "never")
				} else if task == "development" {
					wantInstall = append(wantInstall, "--elevation", "ask")
				}
				wantPrefix := append(slices.Clone(preliminary), wantInstall)
				if len(events) < len(wantPrefix) || !reflect.DeepEqual(events[:len(wantPrefix)], wantPrefix) {
					t.Fatalf("events prefix =\n%#v\nwant\n%#v", events, wantPrefix)
				}
				var activations []string
				if _, err := os.Stat(activationLog); err == nil {
					text := strings.TrimRight(infratest.ReadText(t, activationLog), "\n")
					if text != "" {
						activations = strings.Split(text, "\n")
					}
				}
				wantActCount := 3
				if task == "install" {
					wantActCount = 0
				} else if managed {
					wantActCount = 2
				}
				if len(activations) != wantActCount {
					t.Fatalf("activation count = %d, want %d (%v)", len(activations), wantActCount, activations)
				}
				for _, line := range activations {
					if !strings.HasSuffix(line, "\t600") {
						t.Fatalf("activation line %q missing mode 600", line)
					}
					scriptPath, _, _ := strings.Cut(line, "\t")
					if _, err := os.Stat(scriptPath); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("activation script %s still exists", scriptPath)
					}
				}
				hasUv := slices.ContainsFunc(events, func(e []string) bool { return len(e) > 0 && e[0] == "uv" })
				if hasUv != (task != "install") {
					t.Fatalf("hasUv=%v for task=%s", hasUv, task)
				}
				hasLocalCI := slices.ContainsFunc(events, func(e []string) bool { return slices.Equal(e, []string{"local-ci"}) })
				if hasLocalCI != (task == "warm") {
					t.Fatalf("hasLocalCI=%v for task=%s", hasLocalCI, task)
				}
			})
		}
	}
}

func TestHeavyDevSetupInvalidTaskArgumentsPrecedeFirstUsePrerequisites(t *testing.T) {
	infratest.RequireBash(t)
	cases := [][]string{
		{"development", "--elevation", "automatic"},
		{"development", "extra"},
		{"warm", "extra"},
		{"doctor"},
		{"refresh", "--invalid"},
		{"verify"},
		{"verify", "--drift", "extra"},
		{"bump", "short"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			devSetupWithoutJq(t, root, env, false)
			res := devSetupRun(t, root, env, "", args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for %v", args)
			}
			if strings.Contains(res.Stderr, "jq is required") {
				t.Fatalf("stderr unexpectedly mentions jq: %q", res.Stderr)
			}
			if len(devSetupCalls(t, root)) != 0 {
				t.Fatalf("expected no calls, got %#v", devSetupCalls(t, root))
			}
		})
	}
}

func TestHeavyDevSetupPlanningRefusalsPrecedeFirstUseActivation(t *testing.T) {
	infratest.RequireBash(t)
	for _, defect := range []string{"marker", "unsafe-hook"} {
		t.Run(defect, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			devSetupWithoutJq(t, root, env, false)
			if defect == "marker" {
				infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"), "invalid marker\n")
			} else {
				if err := os.Symlink(filepath.Join(root, "missing-hook"), filepath.Join(root, "tools", "prepare-python-dependencies.sh")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			}
			res := devSetupDevelopment(t, root, env, root)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for %s", defect)
			}
			if !strings.Contains(res.Stderr, "unable to plan") {
				t.Fatalf("stderr %q missing 'unable to plan'", res.Stderr)
			}
			if len(devSetupCalls(t, root)) != 0 {
				t.Fatalf("expected no calls, got %#v", devSetupCalls(t, root))
			}
		})
	}
}

func TestHeavyDevSetupDoctorStartupNeverInstallsJq(t *testing.T) {
	infratest.RequireBash(t)
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("managed=%t", managed), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			devSetupWithoutJq(t, root, env, managed)
			res := devSetupRun(t, root, env, "", "doctor", "--offline")
			events := devSetupCalls(t, root)
			for _, ev := range events {
				if len(ev) >= 2 && ev[0] == "packages" && ev[1] == "install" {
					t.Fatalf("doctor unexpectedly called packages install: %v", ev)
				}
			}
			if !slices.ContainsFunc(events, func(e []string) bool { return slices.Equal(e, []string{"packages", "env", "--format", "sh"}) }) {
				t.Fatalf("doctor did not call packages env --format sh: %#v", events)
			}
			if !managed {
				if res.ExitCode == 0 {
					t.Fatalf("expected doctor without jq to fail")
				}
				if !strings.Contains(res.Stderr, "bash setup.sh development") {
					t.Fatalf("stderr %q missing hint", res.Stderr)
				}
			}
		})
	}
}

func TestHeavyDevSetupRefreshDispatchNeedsNeitherPlanNorJq(t *testing.T) {
	infratest.RequireBash(t)
	argSets := [][]string{{"refresh"}, {"refresh", "--check"}, {"verify", "--drift"}}
	for _, status := range []int{0, 43} {
		for _, args := range argSets {
			t.Run(fmt.Sprintf("%s/status=%d", strings.Join(args, "_"), status), func(t *testing.T) {
				root := filepath.Join(t.TempDir(), "setup with spaces")
				env := devSetupFixtureRoot(t, root, "python-workspace")
				devSetupWithoutJq(t, root, env, false)
				env["REFRESH_STATUS"] = strconv.Itoa(status)
				for _, rel := range []string{"pyproject.toml", "uv.lock", ".pre-commit-config.yaml"} {
					if err := os.Remove(filepath.Join(root, rel)); err != nil {
						t.Fatalf("remove %s: %v", rel, err)
					}
				}
				markerPath := filepath.Join(root, ".keroack", "project.toml")
				infratest.WriteText(t, markerPath, infratest.ReadText(t, markerPath)+"\n[hooks]\npre-sync = \"tools/missing-hook.sh\"\n")

				res := devSetupRun(t, root, env, "", args...)
				if res.ExitCode != status {
					t.Fatalf("exit = %d, want %d (stdout=%q stderr=%q)", res.ExitCode, status, res.Stdout, res.Stderr)
				}
				if res.Stdout != "engine refresh output\n" {
					t.Fatalf("stdout = %q", res.Stdout)
				}
				if res.Stderr != "engine refresh diagnostic\n" {
					t.Fatalf("stderr = %q", res.Stderr)
				}
				wantCall := []string{"packages", "project", "refresh", "--root", infratest.BashPwd(t, root)}
				if !slices.Equal(args, []string{"refresh"}) {
					wantCall = append(wantCall, "--check")
				}
				if got := devSetupCalls(t, root); !reflect.DeepEqual(got, [][]string{wantCall}) {
					t.Fatalf("calls = %#v, want %#v", got, [][]string{wantCall})
				}
			})
		}
	}
}

func TestHeavyDevSetupFirstUseFailuresStopBeforeProjectInstall(t *testing.T) {
	infratest.RequireBash(t)
	for _, stage := range []string{"env", "prerequisite", "still-missing"} {
		t.Run(stage, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			devSetupWithoutJq(t, root, env, false)
			switch stage {
			case "env":
				env["ENV_STATUS"] = "41"
			case "prerequisite":
				env["JQ_INSTALL_STATUS"] = "23"
			case "still-missing":
				env["FIXTURE_CP"] = "true"
			default:
				t.Fatalf("unknown stage %q", stage)
			}
			res := devSetupDevelopment(t, root, env, root)
			wantCode := 1
			if stage == "prerequisite" {
				wantCode = 23
			}
			if res.ExitCode != wantCode {
				t.Fatalf("exit = %d, want %d (stderr=%q)", res.ExitCode, wantCode, res.Stderr)
			}
			events := devSetupCalls(t, root)
			for _, ev := range events {
				if len(ev) >= 4 && ev[0] == "packages" && ev[1] == "install" && ev[2] == "--capability" && ev[3] != "jq" {
					t.Fatalf("project capability install ran: %v", ev)
				}
				if len(ev) > 0 && (ev[0] == "uv" || ev[0] == "install-git-hooks") {
					t.Fatalf("post-install step ran: %v", ev)
				}
			}
			if stage == "env" {
				want := [][]string{{"packages", "env", "--format", "sh"}}
				if !reflect.DeepEqual(events, want) {
					t.Fatalf("events = %#v, want %#v", events, want)
				}
			} else if stage == "still-missing" {
				if !strings.Contains(res.Stderr, "bash setup.sh development") {
					t.Fatalf("stderr %q missing hint", res.Stderr)
				}
				want := [][]string{
					{"packages", "env", "--format", "sh"},
					{"packages", "install", "--capability", "jq", "--elevation", "never"},
					{"packages", "env", "--format", "sh"},
				}
				if !reflect.DeepEqual(events, want) {
					t.Fatalf("events = %#v, want %#v", events, want)
				}
			}
		})
	}
}

func TestHeavyDevSetupMissingJqInstallRejectsInvalidInputWithoutInstalling(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		args       []string
		diagnostic string
	}{
		{[]string{"--elevation", "automatic"}, "install accepts one --elevation"},
		{[]string{"--capability"}, "--capability requires a value"},
		{[]string{"--unknown"}, "unknown option"},
		{[]string{"jq", "--root", "jq=relative"}, "root must be absolute"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			tmpDir := t.TempDir()
			root := filepath.Join(tmpDir, "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			devSetupWithoutJq(t, root, env, false)
			temporary := filepath.Join(tmpDir, "private argument files")
			if err := os.MkdirAll(temporary, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", temporary, err)
			}
			env["TMPDIR"] = infratest.PosixPath(temporary)
			allArgs := append([]string{"install"}, tc.args...)
			res := devSetupRun(t, root, env, root, allArgs...)
			for _, ev := range devSetupCalls(t, root) {
				if len(ev) >= 2 && ev[0] == "packages" && ev[1] == "install" {
					t.Fatalf("unexpected packages install: %v", ev)
				}
			}
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit")
			}
			if !strings.Contains(res.Stderr, tc.diagnostic) {
				t.Fatalf("stderr %q missing %q", res.Stderr, tc.diagnostic)
			}
			leftovers, err := os.ReadDir(temporary)
			if err != nil {
				t.Fatalf("readdir %s: %v", temporary, err)
			}
			if len(leftovers) != 0 {
				t.Fatalf("temporary dir not empty: %v", leftovers)
			}
		})
	}
}

func TestHeavyDevSetupMissingJqInstallHonorsFirstRequestedRoot(t *testing.T) {
	infratest.RequireBash(t)
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "setup with spaces")
	env := devSetupFixtureRoot(t, root, "python-workspace")
	devSetupWithoutJq(t, root, env, false)
	requested := "jq=" + infratest.PosixPath(filepath.Join(tmpDir, "chosen jq root"))

	res := devSetupRun(t, root, env, root, "install", "jq", "--root", requested)
	if res.ExitCode != 0 {
		t.Fatalf("install failed (%d): %s", res.ExitCode, res.Stderr)
	}
	want := [][]string{{"packages", "install", "jq", "--root", requested}}
	if got := devSetupCalls(t, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %#v, want %#v", got, want)
	}
	if _, err := os.Stat(filepath.Join(root, "managed tools", "jq")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed tools/jq should not exist")
	}
}

func TestHeavyDevSetupRequiresPythonHookInstaller(t *testing.T) {
	infratest.RequireBash(t)
	for _, entry := range []string{"missing", "symlink"} {
		t.Run(entry, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "setup with spaces")
			env := devSetupFixtureRoot(t, root, "python-workspace")
			installer := filepath.Join(root, "tools", "cmd", "project", "install-git-hooks.py")
			if err := os.Remove(installer); err != nil {
				t.Fatalf("remove installer: %v", err)
			}
			if entry == "symlink" {
				target := filepath.Join(root, "installer.py")
				infratest.WriteText(t, target, "fixture\n")
				if err := os.Symlink(target, installer); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			}

			res := devSetupDevelopment(t, root, env, root)
			if res.ExitCode != 1 {
				t.Fatalf("exit = %d, want 1 (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stderr, "install-git-hooks.py must be a regular non-symlinked file") {
				t.Fatalf("stderr %q missing installer diagnostic", res.Stderr)
			}
			for _, ev := range devSetupCalls(t, root) {
				if len(ev) >= 2 && ev[0] == "uv" && ev[1] == "run" {
					t.Fatalf("uv run should not execute: %v", ev)
				}
			}
			if strings.Contains(res.Stdout, "Development environment ready.") {
				t.Fatalf("unexpected ready message")
			}
		})
	}
}

package contract_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/keroack/infra/internal/infratest"
)

var gitHookRecords = []string{".agents/PLANS.md", ".agents/TASKS.md"}

var gitHookPreviousAdapter = []byte(`#!/bin/bash

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
helper="$root/.agents/hooks/clean-execution-memory.py"
if [[ ! -f "$helper" ]]; then
  helper="$root/third_party/keroack/infra/.agents/hooks/clean-execution-memory.py"
fi
[[ -f "$helper" && ! -L "$helper" ]] || {
  printf 'error: native commit cleanup helper is unavailable in %s\n' "$root" >&2
  exit 1
}
exec uv run --directory "$root" --locked python "$helper" "$hook_dir/pre-commit.framework" "$@"
`)

var gitHookHookDirAdapter = []byte(`#!/bin/bash

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
exec uv run --directory "$root" --locked python -m pre_commit hook-impl \
  --config=.pre-commit-config.yaml --hook-type=pre-commit --hook-dir "$hook_dir" -- "$@"
`)

var gitHookFoldingAdapter = []byte(`#!/bin/bash

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
command -v uv > /dev/null || {
  printf 'error: the pre-commit hook needs uv on PATH; add it or run "bash setup.sh development" in %s, then commit again\n' "$root" >&2
  exit 1
}

# A preserved user hook runs here rather than inside pre-commit, which cannot
# resolve POSIX shebangs such as #!/bin/bash on native Windows.
legacy="$hook_dir/pre-commit.legacy"
legacy_status=0
if [[ -f "$legacy" && -x "$legacy" ]]; then
  PRE_COMMIT_RUNNING_LEGACY=1 "$legacy" "$@" || legacy_status=$?
fi

hooks=(uv run --directory "$root" --locked python -m pre_commit hook-impl
  --config=.pre-commit-config.yaml --hook-type=pre-commit -- "$@")
status=0
if [[ -t 1 ]]; then
  "${hooks[@]}" || status=$?
else
  # Callers without a terminal, such as agents, get failing hooks in full and a
  # count of the passing and skipped ones in place of a line each.
  "${hooks[@]}" | awk '
    /\.\.\.(\(no files to check\))?(Passed|Skipped)$/ { quiet++; next }
    { print }
    END { if (quiet) printf "pre-commit: %d passed or skipped hook(s) not shown\n", quiet }
  ' || status=$?
fi
exit $((legacy_status | status))
`)

var gitHookCheckoutAdapter = []byte(`#!/bin/bash
# Git runs this adapter as its pre-commit and commit-msg hooks: pre-commit's hooks of the stage
# the hook's file name names, in the checkout's own locked environment, so linked checkouts
# sharing one hooks directory each run theirs.

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
hook="${0##*/}"
command -v uv > /dev/null || {
  printf 'error: the %s hook needs uv on PATH; add it or run "bash setup.sh development" in %s, then commit again\n' "$hook" "$root" >&2
  exit 1
}

# A preserved user hook runs here rather than inside pre-commit, which cannot
# resolve POSIX shebangs such as #!/bin/bash on native Windows.
legacy="$hook_dir/$hook.legacy"
legacy_status=0
if [[ -f "$legacy" && -x "$legacy" ]]; then
  PRE_COMMIT_RUNNING_LEGACY=1 "$legacy" "$@" || legacy_status=$?
fi

hooks=(uv run --directory "$root" --locked python -m pre_commit hook-impl
  --config=.pre-commit-config.yaml --hook-type="$hook" -- "$@")
status=0
if [[ -t 1 ]]; then
  "${hooks[@]}" || status=$?
else
  # Callers without a terminal, such as agents, get failing hooks in full and a
  # count of the passing and skipped ones in place of a line each.
  "${hooks[@]}" | awk '
    /\.\.\.(\(no files to check\))?(Passed|Skipped)$/ { quiet++; next }
    { print }
    END { if (quiet) printf "pre-commit: %d passed or skipped hook(s) not shown\n", quiet }
  ' || status=$?
fi
exit $((legacy_status | status))
`)

var gitHookAnnotatedAdapter = bytes.Replace(
	gitHookCheckoutAdapter,
	[]byte("#!/bin/bash\n"),
	[]byte("#!/bin/bash\n# Native gap: Git hooks do not select each invoking checkout's locked pre-commit environment.\n"),
	1,
)

var gitHookSDKContextVars = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT",
	"GIT_OBJECT_DIRECTORY",
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE",
	"GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE",
	"GIT_PREFIX",
	"GIT_INTERNAL_SUPER_PREFIX",
	"GIT_SHALLOW_FILE",
	"GIT_COMMON_DIR",
	"GIT_QUARANTINE_PATH",
}

type gitHookEntryState struct {
	data []byte
	mode os.FileMode
}

func gitHookFileState(t *testing.T, paths []string) map[string]gitHookEntryState {
	t.Helper()
	out := make(map[string]gitHookEntryState, len(paths))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		out[p] = gitHookEntryState{
			data: data,
			mode: info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky),
		}
	}
	return out
}

func gitHookDirFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, filepath.Join(dir, e.Name()))
	}
	slices.Sort(out)
	return out
}

func gitHookSetupProject(t *testing.T, tmpDir string) (string, map[string]string) {
	t.Helper()
	infratest.RequireBash(t)
	py := psLintPython(t)

	root := filepath.Join(tmpDir, "-project with spaces")
	infratest.InitGitRepo(t, root, nil)
	for _, rel := range []string{".agents/hooks/pre-commit.sh", "tools/cmd/project/install-git-hooks.py"} {
		src := infratest.RepoPath(t, filepath.FromSlash(rel))
		dst := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(src)
		if err != nil {
			t.Fatalf("stat %s: %v", src, err)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read %s: %v", src, err)
		}
		infratest.WriteFile(t, dst, data, info.Mode().Perm())
	}
	infratest.WriteText(t, filepath.Join(root, ".gitignore"), strings.Join(gitHookRecords, "\n")+"\n")
	infratest.WriteText(t, filepath.Join(root, ".pre-commit-config.yaml"),
		"default_stages: [pre-commit, pre-push]\n"+
			"repos:\n- repo: local\n  hooks:\n  - id: validation\n"+
			"    name: validation\n    entry: bash validate.sh\n    language: system\n"+
			"    always_run: true\n    pass_filenames: false\n")
	infratest.WriteText(t, filepath.Join(root, "validate.sh"), "printf 'run\\n' >> validation.log\n")
	infratest.Git(t, root, "add", "--all")
	infratest.Git(t, root, "commit", "--quiet", "--message", "fixture hooks")

	fakeBin := filepath.Join(tmpDir, "fake tools")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatalf("mkdir fake tools: %v", err)
	}
	infratest.WriteExecutable(t, filepath.Join(fakeBin, "uv"),
		"#!/bin/bash\nset -euo pipefail\n"+
			"[[ \"$1\" == run && \"$2\" == --directory && \"$4\" == --locked && \"$5\" == python ]]\n"+
			"[[ \"$3\" == \"$(git rev-parse --show-toplevel)\" ]]\n"+
			"shift 5\n"+
			"exec "+infratest.ShellQuote(filepath.ToSlash(py))+" \"$@\"\n")

	env := infratest.MergeEnv(infratest.BaseEnv(t), map[string]string{
		"PATH":            fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"PRE_COMMIT_HOME": filepath.Join(tmpDir, "pre-commit cache"),
	})
	gitHookInstall(t, root, env, true)
	return root, env
}

func gitHookInstall(t *testing.T, root string, env map[string]string, check bool) infratest.CmdResult {
	t.Helper()
	py := psLintPython(t)
	script := filepath.Join(root, "tools", "cmd", "project", "install-git-hooks.py")
	opts := infratest.CmdOptions{Dir: root, FullEnv: env}
	if check {
		return infratest.RunCmd(t, opts, py, script, infratest.PosixPath(root), infratest.PosixPath(root))
	}
	return infratest.TryCmd(t, opts, py, script, infratest.PosixPath(root), infratest.PosixPath(root))
}

func gitHookWriteRecords(t *testing.T, root, status string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o755); err != nil {
		t.Fatalf("mkdir .agents: %v", err)
	}
	p0 := filepath.Join(root, filepath.FromSlash(gitHookRecords[0]))
	p1 := filepath.Join(root, filepath.FromSlash(gitHookRecords[1]))
	infratest.WriteFile(t, p0, []byte(fmt.Sprintf("# Status\r\n\r\n%s\r\n", status)), 0o644)
	infratest.WriteFile(t, p1, []byte("local task work\n\x00\xff\n"), 0o644)
	if err := os.Chmod(p0, 0o751); err != nil {
		t.Fatalf("chmod %s: %v", p0, err)
	}
}

func gitHookCommit(t *testing.T, root string, env map[string]string, extraArgs ...string) infratest.CmdResult {
	t.Helper()
	args := append([]string{"-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always",
		"commit", "--quiet", "--message", "Keep this exact message"}, extraArgs...)
	return infratest.TryCmd(t, infratest.CmdOptions{Dir: root, FullEnv: env}, "git", args...)
}

func gitHookGeneratedLauncher(t *testing.T, root, tmpDir string, env map[string]string) []byte {
	t.Helper()
	py := psLintPython(t)
	template := filepath.Join(tmpDir, "hook template")
	infratest.RunCmd(t, infratest.CmdOptions{Dir: root, FullEnv: env}, py, "-m", "pre_commit", "init-templatedir", template)
	raw, err := os.ReadFile(filepath.Join(template, "hooks", "pre-commit"))
	if err != nil {
		t.Fatalf("read generated launcher: %v", err)
	}
	return bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
}

func gitHookRecordPaths(root string) []string {
	out := make([]string, len(gitHookRecords))
	for i, r := range gitHookRecords {
		out[i] = filepath.Join(root, filepath.FromSlash(r))
	}
	return out
}

func gitHookReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func gitHookIsSymlink(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return info.Mode()&os.ModeSymlink != 0
}

func TestHeavyGitHookCommitsAndPushPreserveLocalRecords(t *testing.T) {
	branches := []struct {
		name   string
		branch string
		status string
	}{
		{"main-active", "main", "active"},
		{"main-completed", "main", "completed"},
		{"main-cancelled", "main", "cancelled"},
		{"main-unknown-multi", "main", "unknown\n# Status\nactive"},
		{"feature-completed", "feature", "completed"},
		{"detached-completed", "detached", "completed"},
	}
	failures := []string{"", "validation", "commit-message"}
	for _, b := range branches {
		for _, failure := range failures {
			failLabel := failure
			if failLabel == "" {
				failLabel = "none"
			}
			t.Run(b.name+"/"+failLabel, func(t *testing.T) {
				tmpDir := t.TempDir()
				project, env := gitHookSetupProject(t, tmpDir)
				if b.branch == "detached" {
					infratest.Git(t, project, "switch", "--detach", "--quiet")
				} else if b.branch == "feature" {
					infratest.Git(t, project, "switch", "--create", b.branch, "--quiet")
				}
				gitHookWriteRecords(t, project, b.status)
				recordPaths := gitHookRecordPaths(project)
				before := gitHookFileState(t, recordPaths)

				snapshot := filepath.Join(project, ".git", "execution-records-old snapshot")
				infratest.WriteFile(t, filepath.Join(snapshot, "PLANS.md"), []byte("previous recovery data"), 0o644)

				switch failure {
				case "validation":
					infratest.WriteText(t, filepath.Join(project, "validate.sh"), "printf 'expected failure' >&2\nexit 1\n")
				case "commit-message":
					infratest.WriteExecutable(t, filepath.Join(project, ".git", "hooks", "commit-msg"), "#!/bin/bash\nexit 1\n")
				}
				infratest.WriteText(t, filepath.Join(project, "README.md"), "staged product\n")
				infratest.Git(t, project, "add", "--all")
				infratest.WriteText(t, filepath.Join(project, "README.md"), "unstaged product\n")
				index := infratest.Git(t, project, "ls-files", "--stage").Stdout
				head := infratest.Git(t, project, "rev-parse", "HEAD").Stdout

				res := gitHookCommit(t, project, env)
				if (res.ExitCode == 0) != (failure == "") {
					t.Fatalf("commit exit=%d for failure=%q:\nstdout:\n%s\nstderr:\n%s", res.ExitCode, failure, res.Stdout, res.Stderr)
				}
				if got := gitHookFileState(t, recordPaths); !reflect.DeepEqual(got, before) {
					t.Fatalf("local records changed on commit")
				}
				if lsRec := infratest.Git(t, project, append([]string{"ls-files", "--"}, gitHookRecords...)...).Stdout; lsRec != "" {
					t.Fatalf("local records unexpectedly tracked: %q", lsRec)
				}
				if gotIdx := infratest.Git(t, project, "ls-files", "--stage").Stdout; gotIdx != index {
					t.Fatalf("index changed during commit")
				}
				if got := infratest.ReadText(t, filepath.Join(project, "README.md")); got != "unstaged product\n" {
					t.Fatalf("README.md worktree content = %q, want unstaged product\\n", got)
				}
				if !bytes.Equal(gitHookReadBytes(t, filepath.Join(snapshot, "PLANS.md")), []byte("previous recovery data")) {
					t.Fatalf("snapshot PLANS.md altered")
				}
				if failure == "" {
					if msg := infratest.Git(t, project, "log", "-1", "--format=%B").Stdout; msg != "Keep this exact message\n\n" {
						t.Fatalf("commit message = %q", msg)
					}
					if shown := infratest.Git(t, project, "show", "HEAD:README.md").Stdout; shown != "staged product\n" {
						t.Fatalf("HEAD:README.md = %q", shown)
					}
				} else {
					if gotHead := infratest.Git(t, project, "rev-parse", "HEAD").Stdout; gotHead != head {
						t.Fatalf("HEAD moved on failed commit: %q -> %q", head, gotHead)
					}
				}

				remote := filepath.Join(tmpDir, "local remote.git")
				infratest.Git(t, tmpDir, "init", "--bare", "--quiet", remote)
				infratest.Git(t, project, "push", "--quiet", remote, "HEAD:refs/heads/records-check")
				if got := gitHookFileState(t, recordPaths); !reflect.DeepEqual(got, before) {
					t.Fatalf("local records changed on push")
				}
				if !bytes.Equal(gitHookReadBytes(t, filepath.Join(snapshot, "PLANS.md")), []byte("previous recovery data")) {
					t.Fatalf("snapshot PLANS.md altered after push")
				}
			})
		}
	}
}

func TestHeavyGitHookUnbornCommitPreservesLocalRecords(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	infratest.Git(t, project, "symbolic-ref", "HEAD", "refs/heads/unborn")
	gitHookWriteRecords(t, project, "completed")
	recordPaths := gitHookRecordPaths(project)
	before := gitHookFileState(t, recordPaths)

	res := gitHookCommit(t, project, env)
	if res.ExitCode != 0 {
		t.Fatalf("unborn commit failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	if cnt := strings.TrimSpace(infratest.Git(t, project, "rev-list", "--count", "HEAD").Stdout); cnt != "1" {
		t.Fatalf("rev-list count = %q, want 1", cnt)
	}
	if msg := infratest.Git(t, project, "log", "-1", "--format=%B").Stdout; msg != "Keep this exact message\n\n" {
		t.Fatalf("commit message = %q", msg)
	}
	if got := gitHookFileState(t, recordPaths); !reflect.DeepEqual(got, before) {
		t.Fatalf("records altered on unborn commit")
	}
	if lsRec := infratest.Git(t, project, append([]string{"ls-files", "--"}, gitHookRecords...)...).Stdout; lsRec != "" {
		t.Fatalf("records tracked on unborn commit: %q", lsRec)
	}
}

func TestHeavyGitHookForcedStagedRecordsRemainUserOwned(t *testing.T) {
	for _, changedRecord := range gitHookRecords {
		t.Run(changedRecord, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := gitHookSetupProject(t, tmpDir)
			gitHookWriteRecords(t, project, "completed")
			infratest.Git(t, project, append([]string{"add", "--force", "--"}, gitHookRecords...)...)
			infratest.WriteFile(t, filepath.Join(project, filepath.FromSlash(changedRecord)), []byte("unstaged active work\n"), 0o644)
			before := map[string][]byte{}
			for _, name := range gitHookRecords {
				before[name] = gitHookReadBytes(t, filepath.Join(project, filepath.FromSlash(name)))
			}
			res := gitHookCommit(t, project, env)
			if res.ExitCode != 0 {
				t.Fatalf("commit failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			for _, name := range gitHookRecords {
				if got := gitHookReadBytes(t, filepath.Join(project, filepath.FromSlash(name))); !bytes.Equal(got, before[name]) {
					t.Fatalf("record %s changed", name)
				}
			}
			lsRec := strings.Split(strings.TrimSuffix(infratest.Git(t, project, append([]string{"ls-files", "--"}, gitHookRecords...)...).Stdout, "\n"), "\n")
			if !reflect.DeepEqual(lsRec, gitHookRecords) {
				t.Fatalf("tracked records = %v, want %v", lsRec, gitHookRecords)
			}
		})
	}
}

func TestHeavyGitHookInstallerIsIdempotentAndPreservesLegacyHook(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure=%v", failure), func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := gitHookSetupProject(t, tmpDir)
			hooks := filepath.Join(project, ".git", "hooks")
			legacyBody := "#!/bin/bash\nprintf 'legacy\\n' >> legacy.log\n"
			if failure {
				legacyBody += "exit 1\n"
			}
			infratest.WriteExecutable(t, filepath.Join(hooks, "pre-commit.legacy"), legacyBody)
			tracked := []string{
				filepath.Join(hooks, "pre-commit"),
				filepath.Join(hooks, "commit-msg"),
				filepath.Join(hooks, "pre-commit.legacy"),
			}
			before := gitHookFileState(t, tracked)
			if !bytes.Equal(gitHookReadBytes(t, filepath.Join(hooks, "commit-msg")), gitHookReadBytes(t, filepath.Join(hooks, "pre-commit"))) {
				t.Fatalf("commit-msg and pre-commit differ")
			}
			gitHookInstall(t, project, env, true)
			if got := gitHookFileState(t, tracked); !reflect.DeepEqual(got, before) {
				t.Fatalf("re-install modified hook files")
			}
			if _, err := os.Stat(filepath.Join(hooks, "pre-commit.framework")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pre-commit.framework should not exist")
			}
			res := gitHookCommit(t, project, env, "--allow-empty")
			if (res.ExitCode == 0) == failure {
				t.Fatalf("commit exit=%d for failure=%v: %s", res.ExitCode, failure, res.Stderr)
			}
			if got := infratest.ReadText(t, filepath.Join(project, "validation.log")); got != "run\n" {
				t.Fatalf("validation.log = %q, want run\\n", got)
			}
			if got := infratest.ReadText(t, filepath.Join(project, "legacy.log")); got != "legacy\n" {
				t.Fatalf("legacy.log = %q, want legacy\\n", got)
			}
		})
	}
}

func TestHeavyGitHookInstallerUpgradesOnlyExactPreviousAdapter(t *testing.T) {
	adapters := []struct {
		id   string
		body []byte
	}{
		{"cleanup", gitHookPreviousAdapter},
		{"hook-dir", gitHookHookDirAdapter},
		{"pre-commit only", gitHookFoldingAdapter},
	}
	for _, a := range adapters {
		for _, modified := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/modified=%v", a.id, modified), func(t *testing.T) {
				tmpDir := t.TempDir()
				project, env := gitHookSetupProject(t, tmpDir)
				hooks := filepath.Join(project, ".git", "hooks")
				prev := append([]byte(nil), a.body...)
				if modified {
					prev = append(prev, []byte("# user edit\n")...)
				}
				infratest.WriteFile(t, filepath.Join(hooks, "pre-commit"), prev, 0o755)
				launcher := gitHookGeneratedLauncher(t, project, tmpDir, env)
				var framework bytes.Buffer
				for _, line := range bytes.SplitAfter(launcher, []byte("\n")) {
					if len(line) == 0 {
						continue
					}
					if bytes.HasPrefix(line, []byte("INSTALL_PYTHON=")) {
						framework.WriteString("INSTALL_PYTHON=\"${KEROACK_PRE_COMMIT_PYTHON:?current interpreter is required}\"\n")
					} else {
						framework.Write(line)
					}
				}
				infratest.WriteFile(t, filepath.Join(hooks, "pre-commit.framework"), framework.Bytes(), 0o755)
				snapshot := filepath.Join(project, ".git", "execution-records-retained snapshot")
				infratest.WriteFile(t, filepath.Join(snapshot, "TASKS.md"), []byte("retained"), 0o644)

				tracked := []string{filepath.Join(hooks, "pre-commit"), filepath.Join(hooks, "pre-commit.framework")}
				before := gitHookFileState(t, tracked)
				res := gitHookInstall(t, project, env, false)
				if (res.ExitCode == 0) == modified {
					t.Fatalf("install exit=%d for modified=%v:\nstderr:\n%s", res.ExitCode, modified, res.Stderr)
				}
				if !bytes.Equal(gitHookReadBytes(t, filepath.Join(snapshot, "TASKS.md")), []byte("retained")) {
					t.Fatalf("snapshot altered")
				}
				if modified {
					if !strings.Contains(res.Stderr, "preserving unknown hook") {
						t.Fatalf("stderr missing preserving unknown hook:\n%s", res.Stderr)
					}
					if got := gitHookFileState(t, tracked); !reflect.DeepEqual(got, before) {
						t.Fatalf("modified hook was overwritten")
					}
				} else {
					wantAdapter := gitHookReadBytes(t, filepath.Join(project, ".agents", "hooks", "pre-commit.sh"))
					if got := gitHookReadBytes(t, filepath.Join(hooks, "pre-commit")); !bytes.Equal(got, wantAdapter) {
						t.Fatalf("pre-commit adapter not upgraded")
					}
					if _, err := os.Stat(filepath.Join(hooks, "pre-commit.framework")); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("pre-commit.framework should have been removed")
					}
					gitHookWriteRecords(t, project, "completed")
					recPaths := gitHookRecordPaths(project)
					original := gitHookFileState(t, recPaths)
					cRes := gitHookCommit(t, project, env, "--allow-empty")
					if cRes.ExitCode != 0 {
						t.Fatalf("commit after upgrade failed: %s", cRes.Stderr)
					}
					if got := gitHookFileState(t, recPaths); !reflect.DeepEqual(got, original) {
						t.Fatalf("records altered after upgrade")
					}
				}
			})
		}
	}
}

func TestHeavyGitHookInstallerAdmitsOnlyExactCheckoutAdapter(t *testing.T) {
	infratest.RequireBash(t)
	py := psLintPython(t)
	installer := infratest.RepoPath(t, "tools", "cmd", "project", "install-git-hooks.py")
	repoRoot := infratest.RepoRoot(t)

	const driver = `
import contextlib, importlib.util, io, json, sys
from pathlib import Path
from types import SimpleNamespace

cfg = json.loads(sys.stdin.read())
installer = Path(cfg["installer"])
repo_root = Path(cfg["repo_root"])
target = cfg["target"]
newline = cfg["newline"].encode("latin1")
modified = cfg["modified"]
checkout_adapter = cfg["checkout_adapter"].encode("latin1")
annotated_adapter = cfg["annotated_adapter"].encode("latin1")

spec = importlib.util.spec_from_file_location("adapter_admission_installer", installer)
assert spec is not None and spec.loader is not None
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

root, infra, common, template = (repo_root / n for n in ("checkout", "infra", "git", "template"))
hooks = common / "hooks"
files = {
    infra / ".agents/hooks/pre-commit.sh": annotated_adapter,
    **{hooks / name: annotated_adapter for name in ("pre-commit", "commit-msg")},
    **{template / "hooks" / name: b"" for name in ("pre-commit", "commit-msg")},
}
previous = checkout_adapter + (b"# user edit\n" if modified else b"")
files[hooks / target] = previous.replace(b"\n", newline)
before = files.copy()

Path.read_bytes = lambda path: files[path]
Path.exists = lambda path: path == hooks or path in files
Path.stat = lambda path: SimpleNamespace(st_mode=0o100755)
module.safe = lambda *args, **kwargs: None
module.checked = lambda *args, **kwargs: str(common)
module.temporary_root = lambda: common
module.subprocess.run = lambda *args, **kwargs: SimpleNamespace(returncode=1)
module.tempfile.TemporaryDirectory = lambda **kwargs: contextlib.nullcontext(template)
module.publish = lambda path, data, mode: files.__setitem__(path, data)
sys.argv = [str(installer), str(root), str(infra)]

err_buf = io.StringIO()
with contextlib.redirect_stderr(err_buf):
    status = module.main()
error = err_buf.getvalue()

assert (status == 0) != modified, error
if modified:
    assert "preserving unknown hook" in error, error
    assert files == before
else:
    assert all(files[hooks / name] == annotated_adapter for name in ("pre-commit", "commit-msg"))
    installed = files.copy()
    err_buf2 = io.StringIO()
    with contextlib.redirect_stderr(err_buf2):
        status2 = module.main()
    assert status2 == 0, err_buf2.getvalue()
    assert files == installed
`

	for _, target := range []string{"pre-commit", "commit-msg"} {
		for _, nl := range []struct {
			id  string
			seq string
		}{{"lf", "\n"}, {"crlf", "\r\n"}} {
			for _, modified := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/modified=%v", target, nl.id, modified), func(t *testing.T) {
					payload, err := json.Marshal(map[string]any{
						"installer":         installer,
						"repo_root":         repoRoot,
						"target":            target,
						"newline":           nl.seq,
						"modified":          modified,
						"checkout_adapter":  string(gitHookCheckoutAdapter),
						"annotated_adapter": string(gitHookAnnotatedAdapter),
					})
					if err != nil {
						t.Fatalf("marshal payload: %v", err)
					}
					infratest.RunCmd(t, infratest.CmdOptions{
						Dir:   repoRoot,
						Stdin: string(payload),
					}, py, "-c", driver)
				})
			}
		}
	}
}

func TestHeavyGitHookInstallerUpgradesOnlyExactCheckoutAdapter(t *testing.T) {
	py := psLintPython(t)
	installer := infratest.RepoPath(t, "tools", "cmd", "project", "install-git-hooks.py")
	for _, target := range []string{"pre-commit", "commit-msg"} {
		for _, nl := range []struct {
			id  string
			seq []byte
		}{{"lf", []byte("\n")}, {"crlf", []byte("\r\n")}} {
			for _, modified := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/modified=%v", target, nl.id, modified), func(t *testing.T) {
					tmpDir := t.TempDir()
					project, env := gitHookSetupProject(t, tmpDir)
					hooks := filepath.Join(project, ".git", "hooks")
					infratest.WriteFile(t, filepath.Join(project, ".agents", "hooks", "pre-commit.sh"), gitHookAnnotatedAdapter, 0o755)
					prev := append([]byte(nil), gitHookCheckoutAdapter...)
					if modified {
						prev = append(prev, []byte("# user edit\n")...)
					}
					prev = bytes.ReplaceAll(prev, []byte("\n"), nl.seq)
					infratest.WriteFile(t, filepath.Join(hooks, target), prev, 0o755)
					before := gitHookFileState(t, gitHookDirFiles(t, hooks))

					bareEnv := infratest.MergeEnv(env, map[string]string{
						"GIT_CONFIG_GLOBAL": os.DevNull,
						"GIT_CONFIG_SYSTEM": os.DevNull,
						"GIT_CONFIG_COUNT":  "0",
					})
					for k := range bareEnv {
						if strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
							delete(bareEnv, k)
						}
					}

					res := infratest.TryCmd(t, infratest.CmdOptions{Dir: project, FullEnv: bareEnv}, py, installer, project, project)
					if (res.ExitCode == 0) == modified {
						t.Fatalf("install exit=%d for modified=%v:\nstderr:\n%s", res.ExitCode, modified, res.Stderr)
					}
					if modified {
						if !strings.Contains(res.Stderr, "preserving unknown hook") {
							t.Fatalf("stderr missing preserving unknown hook:\n%s", res.Stderr)
						}
						if got := gitHookFileState(t, gitHookDirFiles(t, hooks)); !reflect.DeepEqual(got, before) {
							t.Fatalf("hooks changed on rejected upgrade")
						}
					} else {
						for _, name := range []string{"pre-commit", "commit-msg"} {
							if got := gitHookReadBytes(t, filepath.Join(hooks, name)); !bytes.Equal(got, gitHookAnnotatedAdapter) {
								t.Fatalf("%s not upgraded to annotated adapter", name)
							}
						}
						installed := gitHookFileState(t, gitHookDirFiles(t, hooks))
						res2 := infratest.TryCmd(t, infratest.CmdOptions{Dir: project, FullEnv: bareEnv}, py, installer, project, project)
						if res2.ExitCode != 0 {
							t.Fatalf("idempotent re-install failed (exit %d): %s", res2.ExitCode, res2.Stderr)
						}
						if got := gitHookFileState(t, gitHookDirFiles(t, hooks)); !reflect.DeepEqual(got, installed) {
							t.Fatalf("idempotent re-install altered hooks")
						}
					}
				})
			}
		}
	}
}

func TestGitHookInstallerCommandsOpenWithNativeGapReasons(t *testing.T) {
	t.Parallel()
	infratest.RequireBash(t)
	cases := []struct {
		command string
		opening []byte
	}{
		{".agents/hooks/pre-commit.sh", []byte("#!/bin/bash\n# Native gap: ")},
		{"tools/cmd/project/install-git-hooks.py", []byte("# Native gap: ")},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			contents := gitHookReadBytes(t, infratest.RepoPath(t, filepath.FromSlash(tc.command)))
			if !bytes.HasPrefix(contents, tc.opening) {
				t.Fatalf("%s does not start with %q", tc.command, string(tc.opening))
			}
			rest := contents[len(tc.opening):]
			firstLine, _, _ := bytes.Cut(bytes.ReplaceAll(rest, []byte("\r\n"), []byte("\n")), []byte("\n"))
			if len(bytes.TrimSpace(firstLine)) == 0 {
				t.Fatalf("%s has empty Native gap reason", tc.command)
			}
		})
	}
}

func TestHeavyGitHookInstallerRecognizesOnlyKnownCRLFFramework(t *testing.T) {
	for _, target := range []string{"pre-commit", "pre-commit.framework"} {
		for _, modified := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/modified=%v", target, modified), func(t *testing.T) {
				tmpDir := t.TempDir()
				project, env := gitHookSetupProject(t, tmpDir)
				hooks := filepath.Join(project, ".git", "hooks")
				original := bytes.ReplaceAll(gitHookGeneratedLauncher(t, project, tmpDir, env), []byte("\n"), []byte("\r\n"))
				if modified {
					original = append(original, []byte("printf 'user behavior'\r\n")...)
				}
				infratest.WriteFile(t, filepath.Join(hooks, target), original, 0o755)
				beforePaths := gitHookDirFiles(t, hooks)
				before := gitHookFileState(t, beforePaths)
				res := gitHookInstall(t, project, env, false)
				if (res.ExitCode == 0) == modified {
					t.Fatalf("install exit=%d for modified=%v: %s", res.ExitCode, modified, res.Stderr)
				}
				if modified {
					if !strings.Contains(res.Stderr, "preserving unknown hook") {
						t.Fatalf("stderr missing preserving unknown hook: %s", res.Stderr)
					}
					if got := gitHookFileState(t, beforePaths); !reflect.DeepEqual(got, before) {
						t.Fatalf("modified CRLF framework hook altered")
					}
				} else {
					if _, err := os.Stat(filepath.Join(hooks, "pre-commit.framework")); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("pre-commit.framework still exists")
					}
					cRes := gitHookCommit(t, project, env, "--allow-empty")
					if cRes.ExitCode != 0 {
						t.Fatalf("commit failed after CRLF upgrade: %s", cRes.Stderr)
					}
					if got := infratest.ReadText(t, filepath.Join(project, "validation.log")); got != "run\n" {
						t.Fatalf("validation.log = %q, want run\\n", got)
					}
				}
			})
		}
	}
}

func TestHeavyGitHookInstallerFailureRestoresOriginalBytesAndModes(t *testing.T) {
	py := psLintPython(t)
	const driver = `
import importlib.util, json, os, sys
from pathlib import Path

cfg = json.loads(sys.stdin.read())
project = Path(cfg["project"])
failure = cfg["failure"]
spec = importlib.util.spec_from_file_location("git_hook_installer", project / "tools/cmd/project/install-git-hooks.py")
assert spec is not None and spec.loader is not None
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

hooks = project / ".git/hooks"
active, sibling = hooks / "pre-commit", hooks / "pre-commit.framework"
replace, unlink = os.replace, Path.unlink
temporary_file = module.tempfile.NamedTemporaryFile
outputs = []

def track_output(*, dir, prefix, delete):
    output = temporary_file(dir=dir, prefix=prefix, delete=delete)
    outputs.append(output)
    return output

def fail_active_publish(source, destination):
    assert outputs
    assert all(output.closed for output in outputs)
    if failure == "publish" and destination == active:
        raise PermissionError("injected adapter publication failure")
    replace(source, destination)

def fail_sibling_retirement(path, *, missing_ok=False):
    if failure == "retire" and path == sibling:
        raise PermissionError("injected framework retirement failure")
    unlink(path, missing_ok=missing_ok)

os.environ["GIT_CONFIG_GLOBAL"] = os.devnull
os.environ["GIT_CONFIG_SYSTEM"] = os.devnull
module.tempfile.NamedTemporaryFile = track_output
module.os.replace = fail_active_publish
Path.unlink = fail_sibling_retirement

try:
    module.install(project, project)
except PermissionError as err:
    assert "injected" in str(err), str(err)
else:
    raise AssertionError("expected PermissionError")
`
	cases := []struct {
		name            string
		failure         string
		existingSibling bool
	}{
		{"publish-no-sibling", "publish", false},
		{"publish-with-sibling", "publish", true},
		{"retire-with-sibling", "retire", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := gitHookSetupProject(t, tmpDir)
			hooks := filepath.Join(project, ".git", "hooks")
			active := filepath.Join(hooks, "pre-commit")
			sibling := filepath.Join(hooks, "pre-commit.framework")
			infratest.WriteFile(t, active, gitHookPreviousAdapter, 0o751)
			if err := os.Chmod(active, 0o751); err != nil {
				t.Fatalf("chmod active: %v", err)
			}
			if tc.existingSibling {
				infratest.WriteFile(t, sibling, gitHookGeneratedLauncher(t, project, tmpDir, env), 0o640)
				if err := os.Chmod(sibling, 0o640); err != nil {
					t.Fatalf("chmod sibling: %v", err)
				}
			}
			before := gitHookFileState(t, gitHookDirFiles(t, hooks))
			payload, err := json.Marshal(map[string]any{"project": project, "failure": tc.failure})
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			infratest.RunCmd(t, infratest.CmdOptions{
				Dir:     project,
				FullEnv: env,
				Stdin:   string(payload),
			}, py, "-c", driver)

			if got := gitHookFileState(t, gitHookDirFiles(t, hooks)); !reflect.DeepEqual(got, before) {
				t.Fatalf("hook bytes/modes not restored after %s failure", tc.failure)
			}
		})
	}
}

func TestHeavyGitHookInstallerPreservesUnknownOrUnsafeHooks(t *testing.T) {
	for _, target := range []string{"pre-commit", "pre-commit.framework", "pre-commit.legacy"} {
		for _, symlink := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/symlink=%v", target, symlink), func(t *testing.T) {
				tmpDir := t.TempDir()
				project, env := gitHookSetupProject(t, tmpDir)
				hook := filepath.Join(project, ".git", "hooks", target)
				original := []byte("#!/bin/bash\n# user hook\nexit 0\n")
				_ = os.Remove(hook)
				if symlink {
					outside := filepath.Join(tmpDir, "outside hook")
					infratest.WriteFile(t, outside, original, 0o644)
					if err := os.Symlink(outside, hook); err != nil {
						t.Fatalf("symlink %s: %v", hook, err)
					}
				} else {
					infratest.WriteFile(t, hook, original, 0o644)
				}
				res := gitHookInstall(t, project, env, false)
				if target == "pre-commit.legacy" && !symlink {
					if res.ExitCode != 0 {
						t.Fatalf("regular pre-commit.legacy should be allowed: exit=%d stderr=%s", res.ExitCode, res.Stderr)
					}
				} else {
					if res.ExitCode == 0 {
						t.Fatalf("expected non-zero exit for target=%s symlink=%v", target, symlink)
					}
					if !strings.Contains(res.Stderr, "unknown hook") && !strings.Contains(res.Stderr, "unsafe hook storage") {
						t.Fatalf("unexpected stderr: %s", res.Stderr)
					}
				}
				if got := gitHookReadBytes(t, hook); !bytes.Equal(got, original) {
					t.Fatalf("hook bytes altered")
				}
				if gitHookIsSymlink(t, hook) != symlink {
					t.Fatalf("hook symlink state changed")
				}
			})
		}
	}
}

func TestHeavyGitHookInstallerRefusesHooksPathConfiguration(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	preCommit := filepath.Join(project, ".git", "hooks", "pre-commit")
	before := gitHookReadBytes(t, preCommit)
	infratest.Git(t, project, "config", "core.hooksPath", "custom hooks")
	res := gitHookInstall(t, project, env, false)
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit when core.hooksPath is set")
	}
	if !strings.Contains(res.Stderr, "core.hooksPath") {
		t.Fatalf("stderr missing core.hooksPath: %s", res.Stderr)
	}
	if !bytes.Equal(gitHookReadBytes(t, preCommit), before) {
		t.Fatalf("pre-commit hook was modified despite core.hooksPath")
	}
}

func TestHeavyGitHookInstallerPreservesSymlinkedHookDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	hooks := filepath.Join(project, ".git", "hooks")
	outside := filepath.Join(tmpDir, "outside hooks")
	if err := os.Rename(hooks, outside); err != nil {
		t.Fatalf("rename hooks dir: %v", err)
	}
	if err := os.Symlink(outside, hooks); err != nil {
		t.Fatalf("symlink hooks dir: %v", err)
	}
	beforePaths := gitHookDirFiles(t, outside)
	before := gitHookFileState(t, beforePaths)
	res := gitHookInstall(t, project, env, false)
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for symlinked hooks dir")
	}
	if !strings.Contains(res.Stderr, "unsafe hook storage") {
		t.Fatalf("stderr missing unsafe hook storage: %s", res.Stderr)
	}
	if !gitHookIsSymlink(t, hooks) {
		t.Fatalf("hooks dir is no longer a symlink")
	}
	if got := gitHookFileState(t, beforePaths); !reflect.DeepEqual(got, before) {
		t.Fatalf("outside hooks dir contents altered")
	}
}

func TestHeavyGitHookLinkedCheckoutInstallationKeepsPrimaryCheckoutWorking(t *testing.T) {
	for _, keepLinked := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep_linked=%v", keepLinked), func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := gitHookSetupProject(t, tmpDir)
			linked := filepath.Join(tmpDir, "linked checkout")
			infratest.Git(t, project, "worktree", "add", "--quiet", "--detach", linked)
			gitHookInstall(t, linked, env, true)
			if keepLinked {
				gitHookWriteRecords(t, linked, "completed")
				linkedRecs := gitHookRecordPaths(linked)
				beforeLinked := gitHookFileState(t, linkedRecs)
				res := gitHookCommit(t, linked, env, "--allow-empty")
				if res.ExitCode != 0 {
					t.Fatalf("linked checkout commit failed: %s", res.Stderr)
				}
				if got := gitHookFileState(t, linkedRecs); !reflect.DeepEqual(got, beforeLinked) {
					t.Fatalf("linked checkout records altered")
				}
			} else {
				infratest.Git(t, project, "worktree", "remove", linked)
			}
			gitHookWriteRecords(t, project, "completed")
			recPaths := gitHookRecordPaths(project)
			original := gitHookFileState(t, recPaths)
			res := gitHookCommit(t, project, env, "--allow-empty")
			if res.ExitCode != 0 {
				t.Fatalf("primary checkout commit failed: %s", res.Stderr)
			}
			if got := gitHookFileState(t, recPaths); !reflect.DeepEqual(got, original) {
				t.Fatalf("primary checkout records altered")
			}
		})
	}
}

func TestHeavyGitHookSharedLauncherUsesCurrentCheckoutInterpreterWhileOtherIsLive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable interpreter sentinel")
	}
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	py := psLintPython(t)

	linked := filepath.Join(tmpDir, "other live checkout")
	infratest.Git(t, project, "worktree", "add", "--quiet", "--detach", linked)
	foreign := filepath.Join(tmpDir, "other python")
	foreignLog := filepath.Join(tmpDir, "other interpreter.log")
	driver := fmt.Sprintf("import runpy, sys; sys.executable = %q; module = sys.argv[2]; sys.argv = sys.argv[2:]; runpy.run_module(module, run_name='__main__')",
		infratest.PosixPath(foreign))
	infratest.WriteExecutable(t, foreign,
		"#!/bin/bash\nset -euo pipefail\n"+
			fmt.Sprintf("printf 'foreign\\n' >> %s\n", infratest.ShellQuote(infratest.PosixPath(foreignLog)))+
			fmt.Sprintf("exec %s -c %s \"$@\"\n", infratest.ShellQuote(filepath.ToSlash(py)), infratest.ShellQuote(driver)))

	installer := filepath.Join(linked, "tools", "cmd", "project", "install-git-hooks.py")
	installDriver := fmt.Sprintf("import runpy, sys; sys.executable = %q; sys.argv = [%q, %q, %q]; runpy.run_path(%q, run_name='__main__')",
		infratest.PosixPath(foreign), installer, linked, linked, installer)
	infratest.RunCmd(t, infratest.CmdOptions{Dir: linked, FullEnv: env}, py, "-c", installDriver)
	if _, err := os.Stat(foreignLog); err != nil {
		t.Fatalf("expected foreign interpreter log after linked install: %v", err)
	}
	if err := os.Remove(foreignLog); err != nil {
		t.Fatalf("remove foreign log: %v", err)
	}

	commitEnv := infratest.MergeEnv(env, map[string]string{"KEROACK_PRE_COMMIT_PYTHON": infratest.PosixPath(foreign)})
	gitHookWriteRecords(t, project, "completed")
	recPaths := gitHookRecordPaths(project)
	original := gitHookFileState(t, recPaths)
	res := gitHookCommit(t, project, commitEnv, "--allow-empty")
	if res.ExitCode != 0 {
		t.Fatalf("primary commit failed: %s", res.Stderr)
	}
	if _, err := os.Stat(linked); err != nil {
		t.Fatalf("linked checkout missing: %v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign interpreter missing: %v", err)
	}
	if _, err := os.Stat(foreignLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("foreign interpreter was unexpectedly invoked during primary commit (stat err=%v)", err)
	}
	if got := gitHookFileState(t, recPaths); !reflect.DeepEqual(got, original) {
		t.Fatalf("records altered")
	}
	if got := infratest.ReadText(t, filepath.Join(project, "validation.log")); got != "run\n" {
		t.Fatalf("validation.log = %q, want run\\n", got)
	}
}

func TestHeavyGitHookPathValidationRejectsNameSurrogateReparseMetadata(t *testing.T) {
	infratest.RequireBash(t)
	py := psLintPython(t)
	installer := infratest.RepoPath(t, "tools", "cmd", "project", "install-git-hooks.py")
	const driver = `
import importlib.util, json, sys
from pathlib import Path
from types import SimpleNamespace

cfg = json.loads(sys.stdin.read())
spec = importlib.util.spec_from_file_location("reparse_boundary", cfg["installer"])
assert spec is not None and spec.loader is not None
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

parent = Path(cfg["parent"])
leaf = Path(cfg["leaf"])
tagged = parent if cfg["target"] == "parent" else leaf
tag = cfg["tag"]
original_lstat = Path.lstat

def reparse_lstat(path):
    metadata = original_lstat(path)
    if path == tagged:
        return SimpleNamespace(st_mode=metadata.st_mode, st_reparse_tag=tag)
    return metadata

Path.lstat = reparse_lstat
try:
    module.safe(leaf)
except ValueError as err:
    assert "unsafe" in str(err), str(err)
else:
    raise AssertionError("expected ValueError for reparse tag")
`
	for _, target := range []string{"parent", "leaf"} {
		for _, tag := range []uint32{0xA0000003, 0xA000000C, 0xA0000080} {
			t.Run(fmt.Sprintf("%s/0x%X", target, tag), func(t *testing.T) {
				tmpDir := t.TempDir()
				parent := filepath.Join(tmpDir, "metadata directory")
				if err := os.MkdirAll(parent, 0o755); err != nil {
					t.Fatalf("mkdir parent: %v", err)
				}
				leaf := filepath.Join(parent, "hook")
				infratest.WriteFile(t, leaf, []byte("preserved"), 0o644)
				payload, err := json.Marshal(map[string]any{
					"installer": installer,
					"parent":    parent,
					"leaf":      leaf,
					"target":    target,
					"tag":       tag,
				})
				if err != nil {
					t.Fatalf("marshal payload: %v", err)
				}
				infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir, Stdin: string(payload)}, py, "-c", driver)
				if !bytes.Equal(gitHookReadBytes(t, leaf), []byte("preserved")) {
					t.Fatalf("leaf modified during reparse check")
				}
			})
		}
	}
}

func TestHeavyGitHookNativeWindowsJunctionTargetIsPreserved(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("native Windows directory junction oracle")
	}
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	hooks := filepath.Join(project, ".git", "hooks")
	outside := filepath.Join(tmpDir, "junction target")
	if err := os.Rename(hooks, outside); err != nil {
		t.Fatalf("rename hooks: %v", err)
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "cmd.exe", "/d", "/c", "mklink", "/J", hooks, outside)
	beforePaths := gitHookDirFiles(t, outside)
	before := gitHookFileState(t, beforePaths)
	res := gitHookInstall(t, project, env, false)
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for junction hooks dir")
	}
	if !strings.Contains(res.Stderr, "unsafe") {
		t.Fatalf("stderr missing unsafe: %s", res.Stderr)
	}
	if got := gitHookFileState(t, beforePaths); !reflect.DeepEqual(got, before) {
		t.Fatalf("junction target altered")
	}
}

func TestHeavyGitHookConsumerCommitDoesNotRequireInfraCleanupHelper(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	if err := os.RemoveAll(filepath.Join(project, ".agents", "hooks")); err != nil {
		t.Fatalf("remove .agents/hooks: %v", err)
	}
	gitHookWriteRecords(t, project, "completed")
	recPaths := gitHookRecordPaths(project)
	before := gitHookFileState(t, recPaths)
	infratest.Git(t, project, "add", "--all")
	res := gitHookCommit(t, project, env)
	if res.ExitCode != 0 {
		t.Fatalf("commit failed: %s", res.Stderr)
	}
	if got := gitHookFileState(t, recPaths); !reflect.DeepEqual(got, before) {
		t.Fatalf("records altered")
	}
	if got := infratest.ReadText(t, filepath.Join(project, "validation.log")); got != "run\n" {
		t.Fatalf("validation.log = %q, want run\\n", got)
	}
}

func TestHeavyGitHookCommitWithoutTerminalReportsOnlyFailingHooksInFull(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	infratest.WriteText(t, filepath.Join(project, ".pre-commit-config.yaml"),
		"repos:\n- repo: local\n  hooks:\n"+
			"  - id: passing\n    name: passing check\n    entry: bash validate.sh\n"+
			"    language: system\n    always_run: true\n    pass_filenames: false\n"+
			"  - id: unmatched\n    name: unmatched check\n    entry: bash validate.sh\n"+
			"    language: system\n    files: ^never-matches$\n"+
			"  - id: failing\n    name: failing check\n"+
			"    entry: bash -c 'echo run the exact fix >&2; exit 1'\n"+
			"    language: system\n    always_run: true\n    pass_filenames: false\n")
	infratest.Git(t, project, "add", ".pre-commit-config.yaml")

	res := gitHookCommit(t, project, env)
	output := res.Stdout + res.Stderr
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero commit exit:\n%s", output)
	}
	for _, want := range []string{"failing check", "run the exact fix", "pre-commit: 2 passed or skipped hook(s) not shown"} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
	for _, forbid := range []string{"passing check", "unmatched check"} {
		if strings.Contains(output, forbid) {
			t.Fatalf("output unexpectedly showed %q:\n%s", forbid, output)
		}
	}
	if got := infratest.ReadText(t, filepath.Join(project, "validation.log")); got != "run\n" {
		t.Fatalf("validation.log = %q, want run\\n", got)
	}
}

func TestHeavyGitHookCommitMessagesMeetProjectsCommitMsgHooks(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := gitHookSetupProject(t, tmpDir)
	rendered := infratest.ReadYAML[map[string]any](t, infratest.RenderedPreCommit(t, "python"))
	msgHook := preCommitSingleHook(t, rendered, "conventional-commit")

	cfg := infratest.ReadYAML[map[string]any](t, filepath.Join(project, ".pre-commit-config.yaml"))
	repos := cfg["repos"].([]any)
	firstRepo := repos[0].(map[string]any)
	firstRepo["hooks"] = append(firstRepo["hooks"].([]any), msgHook)
	yamlBytes, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	infratest.WriteFile(t, filepath.Join(project, ".pre-commit-config.yaml"), yamlBytes, 0o644)
	infratest.Git(t, project, "add", ".pre-commit-config.yaml")

	refused := gitHookCommit(t, project, env)
	if refused.ExitCode == 0 {
		t.Fatalf("expected non-conventional commit to be refused")
	}
	combined := refused.Stdout + refused.Stderr
	if !strings.Contains(combined, "Conventional Commits") {
		t.Fatalf("output missing Conventional Commits:\n%s", combined)
	}
	if strings.Contains(combined, "[skip ci]") {
		t.Fatalf("output unexpectedly mentions [skip ci]:\n%s", combined)
	}

	accepted := infratest.TryCmd(t, infratest.CmdOptions{Dir: project, FullEnv: env},
		"git", "-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always",
		"commit", "--quiet", "--message", "chore: keep it")
	if accepted.ExitCode != 0 {
		t.Fatalf("conventional commit failed (exit %d):\n%s\n%s", accepted.ExitCode, accepted.Stdout, accepted.Stderr)
	}
}

func TestHeavyGitHookWithoutUvNamesTheFix(t *testing.T) {
	tmpDir := t.TempDir()
	project, _ := gitHookSetupProject(t, tmpDir)
	gitExe, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	tools := filepath.Join(tmpDir, "only git")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir tools: %v", err)
	}
	infratest.WriteExecutable(t, filepath.Join(tools, "git"),
		fmt.Sprintf("#!/bin/sh\nexec %s \"$@\"\n", infratest.ShellQuote(infratest.PosixPath(gitExe))))

	res := infratest.TryBash(t, infratest.CmdOptions{
		Dir: project,
		Env: map[string]string{"PATH": tools},
	}, filepath.Join(project, ".git", "hooks", "pre-commit"))
	if res.ExitCode != 1 {
		t.Fatalf("exit = %d, want 1; stderr: %s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "needs uv on PATH") {
		t.Fatalf("stderr missing 'needs uv on PATH': %s", res.Stderr)
	}
	if !strings.Contains(res.Stderr, `"bash setup.sh development"`) {
		t.Fatalf("stderr missing '\"bash setup.sh development\"': %s", res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(project, "validation.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation.log should not exist when uv is missing")
	}
}

type gitHookSDKFixture struct {
	tools       string
	capture     string
	environment map[string]string
	sdkHead     string
}

func gitHookBuildSDKFixture(t *testing.T, baseDir string) gitHookSDKFixture {
	t.Helper()
	py := psLintPython(t)
	application := filepath.Join(baseDir, "application with spaces")
	infratest.InitGitRepo(t, application, map[string]string{"README.md": "application staged input\n"})
	sdk := filepath.Join(baseDir, "selected SDK with spaces")
	sdkHead := infratest.InitGitRepo(t, sdk, map[string]string{"README.md": "different SDK input\n"})
	tools := filepath.Join(baseDir, "selected SDK tools")
	if err := os.MkdirAll(filepath.Join(tools, "cache"), 0o755); err != nil {
		t.Fatalf("mkdir sdk tools cache: %v", err)
	}
	capture := filepath.Join(tools, "cache", "SDK calls.jsonl")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	ctxJSON, err := json.Marshal(gitHookSDKContextVars)
	if err != nil {
		t.Fatalf("marshal context vars: %v", err)
	}
	for _, name := range []string{"dart", "flutter"} {
		script := fmt.Sprintf("#!%s\n"+
			"import json, os, subprocess, sys\nfrom pathlib import Path\n"+
			"sdk = %q\n"+
			"context = %s\n"+
			"result = subprocess.run([%q, '-C', sdk, 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True)\n"+
			"record = {'tool': Path(sys.argv[0]).name, 'argv': sys.argv[1:], "+
			"'cwd': str(Path.cwd()), 'identity': result.stdout.strip(), "+
			"'context_present': [key for key in context if key in os.environ], "+
			"'sentinel': os.environ['SDK_SENTINEL']}\n"+
			"with Path(os.environ['SDK_CAPTURE']).open('a', encoding='utf-8') as stream:\n"+
			"    stream.write(json.dumps(record) + '\\n')\n"+
			"print('fake SDK stdout')\nprint('fake SDK stderr', file=sys.stderr)\n"+
			"raise SystemExit(int(os.environ.get('SDK_EXIT', '0')))\n",
			py, sdk, string(ctxJSON), realGit)
		infratest.WriteExecutable(t, filepath.Join(tools, name), script)
	}
	index := filepath.Join(application, ".git", "alternate application index")
	infratest.WriteFile(t, index, gitHookReadBytes(t, filepath.Join(application, ".git", "index")), 0o644)
	env := map[string]string{
		"PATH":                 tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_DIR":              infratest.PosixPath(filepath.Join(application, ".git")),
		"GIT_WORK_TREE":        infratest.PosixPath(application),
		"GIT_INDEX_FILE":       infratest.PosixPath(index),
		"GIT_COMMON_DIR":       infratest.PosixPath(filepath.Join(application, ".git")),
		"GIT_OBJECT_DIRECTORY": infratest.PosixPath(filepath.Join(application, ".git", "objects")),
		"SDK_SENTINEL":         "unrelated synthetic value with spaces",
		"SDK_CAPTURE":          capture,
	}
	return gitHookSDKFixture{tools: tools, capture: capture, environment: env, sdkHead: sdkHead}
}

func TestHeavyGitHookActualTemplateSDKHooksPreserveApplicationContextAndIndex(t *testing.T) {
	py := psLintPython(t)
	for _, toolchain := range []string{"dart", "flutter"} {
		t.Run(toolchain, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := gitHookSetupProject(t, tmpDir)
			fixture := gitHookBuildSDKFixture(t, filepath.Join(tmpDir, "SDK fixture"))

			adapterDst := filepath.Join(project, "third_party", "keroack", "infra", "tools", "cmd", "project", "run-sdk.sh")
			infratest.WriteExecutable(t, adapterDst, infratest.ReadText(t, infratest.RepoPath(t, "tools", "cmd", "project", "run-sdk.sh")))

			template := infratest.ReadYAML[map[string]any](t, infratest.RenderedPreCommit(t, toolchain))
			repos := template["repos"].([]any)
			localRepo := repos[len(repos)-1].(map[string]any)
			var sdkHooks []any
			for _, rawHook := range localRepo["hooks"].([]any) {
				if rawHook.(map[string]any)["id"] != "psscriptanalyzer" {
					sdkHooks = append(sdkHooks, rawHook)
				}
			}
			cfgBytes, err := yaml.Marshal(map[string]any{
				"repos": []map[string]any{{"repo": "local", "hooks": sdkHooks}},
			})
			if err != nil {
				t.Fatalf("marshal sdk pre-commit config: %v", err)
			}
			infratest.WriteFile(t, filepath.Join(project, ".pre-commit-config.yaml"), cfgBytes, 0o644)
			infratest.WriteText(t, filepath.Join(project, "pubspec.yaml"), "name: fake_sdk_consumer\n")
			infratest.WriteText(t, filepath.Join(project, "lib", "owned file.dart"), "void main() {}\n")
			infratest.Git(t, project, "add", "--all")

			index := filepath.Join(project, ".git", "selected application index")
			infratest.WriteFile(t, index, gitHookReadBytes(t, filepath.Join(project, ".git", "index")), 0o644)
			expectedIndex := infratest.Git(t, project, "ls-files", "--stage").Stdout

			runEnv := infratest.MergeEnv(env, fixture.environment, map[string]string{
				"PATH":                 fixture.tools + string(os.PathListSeparator) + env["PATH"],
				"GIT_DIR":              infratest.PosixPath(filepath.Join(project, ".git")),
				"GIT_WORK_TREE":        infratest.PosixPath(project),
				"GIT_INDEX_FILE":       infratest.PosixPath(index),
				"GIT_COMMON_DIR":       infratest.PosixPath(filepath.Join(project, ".git")),
				"GIT_OBJECT_DIRECTORY": infratest.PosixPath(filepath.Join(project, ".git", "objects")),
			})
			res := infratest.TryCmd(t, infratest.CmdOptions{Dir: project, FullEnv: runEnv},
				"git", "commit", "--quiet", "--message", "SDK fixture commit")
			if res.ExitCode != 0 {
				t.Fatalf("commit failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			res = infratest.TryCmd(t, infratest.CmdOptions{Dir: project, FullEnv: runEnv},
				py, "-m", "pre_commit", "run", "--all-files", "--hook-stage", "pre-push")
			if res.ExitCode != 0 {
				t.Fatalf("pre-push hook failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
			}

			type sdkCall struct {
				Tool           string   `json:"tool"`
				Argv           []string `json:"argv"`
				Cwd            string   `json:"cwd"`
				Identity       string   `json:"identity"`
				ContextPresent []string `json:"context_present"`
				Sentinel       string   `json:"sentinel"`
			}
			var calls []sdkCall
			for line := range strings.SplitSeq(strings.TrimSuffix(infratest.ReadText(t, fixture.capture), "\n"), "\n") {
				if line == "" {
					continue
				}
				var c sdkCall
				if err := json.Unmarshal([]byte(line), &c); err != nil {
					t.Fatalf("unmarshal sdk call %q: %v", line, err)
				}
				calls = append(calls, c)
			}
			if len(calls) == 0 {
				t.Fatalf("expected SDK hook calls, got none")
			}
			hasPubGet := false
			var formats []sdkCall
			for _, call := range calls {
				if call.Identity != fixture.sdkHead || len(call.ContextPresent) != 0 {
					t.Fatalf("call leaked git context or wrong sdk identity: %+v (want %s)", call, fixture.sdkHead)
				}
				if call.Cwd != project {
					t.Fatalf("call cwd = %q, want %q", call.Cwd, project)
				}
				if call.Sentinel != runEnv["SDK_SENTINEL"] {
					t.Fatalf("call sentinel = %q, want %q", call.Sentinel, runEnv["SDK_SENTINEL"])
				}
				if len(call.Argv) > 0 && call.Argv[0] == "test" {
					t.Fatalf("hook unexpectedly ran tests: %+v", call)
				}
				if len(call.Argv) >= 3 && reflect.DeepEqual(call.Argv[:3], []string{"pub", "get", "--enforce-lockfile"}) {
					hasPubGet = true
				}
				if len(call.Argv) > 0 && call.Argv[0] == "format" {
					formats = append(formats, call)
				}
			}
			if !hasPubGet {
				t.Fatalf("no pub get --enforce-lockfile call observed: %+v", calls)
			}
			if len(formats) == 0 {
				t.Fatalf("no format call observed: %+v", calls)
			}
			wantFormat := []string{"format", "--output=none", "--set-exit-if-changed", "lib/owned file.dart"}
			for _, f := range formats {
				if !reflect.DeepEqual(f.Argv, wantFormat) {
					t.Fatalf("format argv = %v, want %v", f.Argv, wantFormat)
				}
			}
			gotIndex := infratest.RunCmd(t, infratest.CmdOptions{Dir: project, FullEnv: runEnv}, "git", "ls-files", "--stage").Stdout
			if gotIndex != expectedIndex {
				t.Fatalf("index changed during SDK hooks")
			}
			if gotPubspec := infratest.Git(t, project, "show", "HEAD:pubspec.yaml").Stdout; gotPubspec != "name: fake_sdk_consumer\n" {
				t.Fatalf("HEAD:pubspec.yaml = %q", gotPubspec)
			}
		})
	}
}

func TestGitHookInstallerHasNoShellTrampoline(t *testing.T) {
	t.Parallel()
	infratest.RequireBash(t)
	trampoline := infratest.RepoPath(t, "tools", "cmd", "project", "install-git-hooks.sh")
	if _, err := os.Stat(trampoline); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired shell trampoline still exists: %s (err=%v)", trampoline, err)
	}
}

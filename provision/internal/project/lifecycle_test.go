package project_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var lcIdentityEnv = map[string]string{
	"GIT_AUTHOR_NAME":     "T",
	"GIT_AUTHOR_EMAIL":    "t@example.invalid",
	"GIT_COMMITTER_NAME":  "T",
	"GIT_COMMITTER_EMAIL": "t@example.invalid",
}

func lcFakeInfra(t *testing.T, tmpDir string) (string, string) {
	t.Helper()
	infra := filepath.Join(tmpDir, "infra with spaces")
	workspaceDst := filepath.Join(infra, "tools", "cmd", "project", "workspace.sh")
	workspaceSrc := infratest.RepoPath(t, "tools", "cmd", "project", "workspace.sh")
	infratest.WriteExecutable(t, workspaceDst, infratest.ReadText(t, workspaceSrc))

	logPath := filepath.Join(tmpDir, "steps")
	engine := filepath.Join(infra, "engine with spaces")
	logPosix := infratest.PosixPath(logPath)
	enginePosix := infratest.PosixPath(engine)

	infratest.WriteExecutable(t, filepath.Join(infra, "install.sh"), fmt.Sprintf(`#!/bin/sh
set -eu
printf 'resolve' >> "%s"
printf ' <%%s>' "$@" >> "%s"
printf '\n' >> "%s"
if [ "${FAIL_AT:-}" = resolve ]; then echo 'resolution failed' >&2; exit 41; fi
printf '%%s\n' "%s"
`, logPosix, logPosix, logPosix, enginePosix))

	infratest.WriteExecutable(t, engine, fmt.Sprintf(`#!/bin/bash
set -euo pipefail
printf 'create' >> "%s"
printf ' <%%s>' "$@" >> "%s"
printf '\n' >> "%s"
destination="$6"
if [[ "${FAIL_AT:-}" == create ]]; then echo 'creation failed' >&2; exit 42; fi
mkdir -p "$destination"
git -C "$destination" init -q
logged='printf "act %%s %%s\n" "${PWD##*/}" "$*" >> "%s"'
git -C "$destination" config alias.act "!f() { $logged; }; f"
printf '#!/bin/bash\nprintf "commit %%%%s\\n" "${PWD##*/}" >> "%s"\n' \
  > "$destination/.git/hooks/post-commit"
chmod +x "$destination/.git/hooks/post-commit"
printf '#!/bin/bash\nprintf "%%%%s %%%%s\\n" "${PWD##*/}" "$*" >> "%s"\n' \
  > "$destination/setup.sh"
`, logPosix, logPosix, logPosix, logPosix, logPosix, logPosix))

	return infra, logPath
}

func lcCoordinator(t *testing.T, tmpDir, logPath string) string {
	t.Helper()
	cmdPath := filepath.Join(tmpDir, "coordinator")
	infratest.WriteExecutable(t, cmdPath, fmt.Sprintf("#!/bin/bash\nprintf \"register %%s\\n\" \"$*\" >> \"%s\"\n", infratest.PosixPath(logPath)))
	return cmdPath
}

func lcSplitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestHeavyTreeDigestFramesRecordsAndPropagatesScandirErrors(t *testing.T) {
	tmpDir := t.TempDir()
	split := filepath.Join(tmpDir, "split")
	joined := filepath.Join(tmpDir, "joined")
	for _, dir := range []string{split, joined} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	infratest.WriteFile(t, filepath.Join(split, "a"), []byte("left"), 0o644)
	infratest.WriteFile(t, filepath.Join(split, "b"), []byte("right"), 0o644)

	info, err := os.Lstat(filepath.Join(split, "b"))
	if err != nil {
		t.Fatalf("lstat split/b: %v", err)
	}
	fileMode := info.Mode().Perm()
	joinedPayload := append([]byte("leftb\x00"), []byte(fmt.Sprintf("%o\x00file\x00right", fileMode))...)
	infratest.WriteFile(t, filepath.Join(joined, "a"), joinedPayload, 0o644)

	if infratest.TreeDigest(t, split) == infratest.TreeDigest(t, joined) {
		t.Fatalf("expected distinct digests for split and joined trees")
	}

	if err := os.Mkdir(filepath.Join(split, "blocked"), 0o755); err != nil {
		t.Fatalf("mkdir blocked: %v", err)
	}
	injected := fmt.Errorf("%w: injected scandir denial", os.ErrPermission)
	denyBlocked := func(path string) ([]os.DirEntry, error) {
		if filepath.Base(path) == "blocked" {
			return nil, injected
		}
		return os.ReadDir(path)
	}
	_, err = infratest.ComputeTreeDigestWith(split, denyBlocked)
	if err == nil {
		t.Fatalf("expected permission error from injected scandir denial")
	}
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "injected scandir denial") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := infratest.ComputeTreeDigest(split); err != nil {
		t.Fatalf("default ComputeTreeDigest failed after custom readDir: %v", err)
	}
}

func TestHeavyTreeDigestRecordsLinksOrJunctionsWithoutTraversal(t *testing.T) {
	tmpDir := t.TempDir()
	tree := filepath.Join(tmpDir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatalf("mkdir tree: %v", err)
	}
	windows := runtime.GOOS == "windows"
	byteNames := runtime.GOOS == "linux"

	linkName := "external"
	targetAName := "outside-a"
	targetBName := "outside-b"
	if byteNames {
		linkName = string([]byte("link-\xfd"))
		targetAName = string([]byte("outside-\xfe"))
		targetBName = string([]byte("outside-\xff"))
	}
	link := filepath.Join(tree, linkName)
	targetA := filepath.Join(tmpDir, targetAName)
	targetB := filepath.Join(tmpDir, targetBName)
	for _, target := range []string{targetA, targetB} {
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatalf("mkdir %q: %v", target, err)
		}
		infratest.WriteFile(t, filepath.Join(target, "value.bin"), []byte("same"), 0o644)
	}

	pointTo := func(target string) {
		t.Helper()
		if windows {
			infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, "cmd.exe", "/d", "/c", "mklink", "/J", link, target)
			if _, err := os.Readlink(link); err != nil {
				t.Fatalf("expected junction at %s: %v", link, err)
			}
			return
		}
		rel, err := filepath.Rel(tree, target)
		if err != nil {
			t.Fatalf("rel %q -> %q: %v", tree, target, err)
		}
		if err := os.Symlink(rel, link); err != nil {
			t.Fatalf("symlink %q -> %q: %v", link, rel, err)
		}
	}

	pointTo(targetA)
	linked := infratest.TreeDigest(t, tree)
	outsideValue := filepath.Join(targetA, "value.bin")
	infratest.WriteFile(t, outsideValue, []byte("changed outside the tree"), 0o644)
	if got := infratest.TreeDigest(t, tree); got != linked {
		t.Fatalf("modifying symlink target changed digest: got %s, want %s", got, linked)
	}
	if !windows {
		if err := os.Remove(outsideValue); err != nil {
			t.Fatalf("remove outside value: %v", err)
		}
		if err := os.Remove(targetA); err != nil {
			t.Fatalf("remove targetA: %v", err)
		}
		if got := infratest.TreeDigest(t, tree); got != linked {
			t.Fatalf("removing symlink target changed digest: got %s, want %s", got, linked)
		}
	}

	if err := os.Remove(link); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	pointTo(targetB)
	if got := infratest.TreeDigest(t, tree); got == linked {
		t.Fatalf("repointing link to targetB did not change digest (%s)", got)
	}

	if windows {
		seg := strings.Repeat("x", 40)
		longFile := filepath.Join(tree, seg, seg, seg, seg, seg, seg, "value.bin")
		abs, err := filepath.Abs(longFile)
		if err != nil {
			t.Fatalf("abs longFile: %v", err)
		}
		if len(abs) <= 260 {
			t.Fatalf("expected path length > 260, got %d (%s)", len(abs), abs)
		}
		longFile = infratest.ExtendedLengthPath(longFile)
		if err := os.MkdirAll(filepath.Dir(longFile), 0o755); err != nil {
			t.Fatalf("mkdir longFile parent: %v", err)
		}
		infratest.WriteFile(t, longFile, []byte("before"), 0o644)
		before := infratest.TreeDigest(t, tree)
		infratest.WriteFile(t, longFile, []byte("after"), 0o644)
		if after := infratest.TreeDigest(t, tree); after == before {
			t.Fatalf("modifying extended-length file did not change digest")
		}
	}

	raced := filepath.Join(tree, "raced")
	if err := os.Mkdir(raced, 0o755); err != nil {
		t.Fatalf("mkdir raced: %v", err)
	}
	replaceBeforeScan := func(path string) ([]os.DirEntry, error) {
		if filepath.Base(path) == "raced" {
			if err := os.Remove(raced); err != nil {
				return nil, err
			}
			if windows {
				infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, "cmd.exe", "/d", "/c", "mklink", "/J", raced, targetB)
			} else {
				if err := os.Symlink(targetB, raced); err != nil {
					return nil, err
				}
			}
		}
		return os.ReadDir(path)
	}
	_, err := infratest.ComputeTreeDigestWith(tree, replaceBeforeScan)
	if err == nil || !strings.Contains(err.Error(), "filesystem entry changed while hashing") {
		t.Fatalf("expected filesystem entry changed error, got %v", err)
	}
	if _, err := infratest.ComputeTreeDigest(tree); err != nil {
		t.Fatalf("default ComputeTreeDigest failed after race test: %v", err)
	}
}

func TestHeavyWorkspaceStartsEachRepositoryAndRegistersThemWithItsMission(t *testing.T) {
	infratest.RequireBash(t)
	for _, platforms := range []string{"web,linux", "all"} {
		t.Run(platforms, func(t *testing.T) {
			tmpDir := t.TempDir()
			infra, logPath := lcFakeInfra(t, tmpDir)
			parent := filepath.Join(tmpDir, "products with spaces")
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatalf("mkdir parent: %v", err)
			}
			infraRoot := infratest.BashPwd(t, infra)
			parentRoot := infratest.BashPwd(t, parent)
			cmdPath := lcCoordinator(t, tmpDir, logPath)

			res := infratest.TryBash(t, infratest.CmdOptions{Env: lcIdentityEnv},
				filepath.Join(infra, "tools", "cmd", "project", "workspace.sh"),
				"--parent", infratest.PosixPath(parent),
				"--name", "beta",
				"--mission", "Ship the beta.",
				"--coordinator", infratest.PosixPath(cmdPath),
				"python-service:beta-api",
				"flutter-app:beta-app:"+platforms,
			)
			if res.ExitCode != 0 {
				t.Fatalf("workspace.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			want := []string{
				fmt.Sprintf("resolve <--checkout> <%s> <engine-path>", infraRoot),
				fmt.Sprintf("create <--infra> <%s> <project> <create> <--root> <%s/beta-api> <--starter> <python-service>", infraRoot, parentRoot),
				"beta-api development",
				"commit beta-api",
				"act beta-api workflow_dispatch -W .github/workflows/quality.yaml",
				fmt.Sprintf("create <--infra> <%s> <project> <create> <--root> <%s/beta-app> <--starter> <flutter-app> <--platforms> <%s>", infraRoot, parentRoot, platforms),
				"beta-app development",
				"commit beta-app",
				"act beta-app workflow_dispatch -W .github/workflows/quality.yaml",
				"register workspace add beta --mission Ship the beta.",
				fmt.Sprintf("register repo add %s/beta-api --workspace beta --name beta-api", parentRoot),
				fmt.Sprintf("register repo add %s/beta-app --workspace beta --name beta-app", parentRoot),
			}
			got := lcSplitLines(infratest.ReadText(t, logPath))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("lifecycle log mismatch:\ngot:  %#v\nwant: %#v", got, want)
			}
			for _, repo := range []string{"beta-api", "beta-app"} {
				subject := strings.TrimSpace(infratest.Git(t, filepath.Join(parent, repo), "log", "-1", "--format=%s").Stdout)
				if wantSubj := "feat: scaffold " + repo; subject != wantSubj {
					t.Fatalf("%s commit subject = %q, want %q", repo, subject, wantSubj)
				}
			}
		})
	}
}

func TestHeavyWorkspaceRetiresTheShellRenderer(t *testing.T) {
	content := infratest.ReadText(t, infratest.RepoPath(t, "tools", "cmd", "project", "workspace.sh"))
	if strings.Contains(content, "scaffold/bin/scaffold-project.sh") {
		t.Fatalf("workspace.sh still references retired scaffold/bin/scaffold-project.sh")
	}
}

func TestHeavyWorkspaceStopsWhenEngineResolutionOrCreationFails(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		failure    string
		status     int
		diagnostic string
	}{
		{"resolve", 41, "resolution failed"},
		{"create", 42, "creation failed"},
	}
	for _, tc := range cases {
		t.Run(tc.failure, func(t *testing.T) {
			tmpDir := t.TempDir()
			infra, logPath := lcFakeInfra(t, tmpDir)
			parent := filepath.Join(tmpDir, "products")
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatalf("mkdir parent: %v", err)
			}
			infraRoot := infratest.BashPwd(t, infra)
			parentRoot := infratest.BashPwd(t, parent)
			cmdPath := lcCoordinator(t, tmpDir, logPath)

			env := infratest.MergeEnv(lcIdentityEnv, map[string]string{"FAIL_AT": tc.failure})
			res := infratest.TryBash(t, infratest.CmdOptions{Env: env},
				filepath.Join(infra, "tools", "cmd", "project", "workspace.sh"),
				"--parent", infratest.PosixPath(parent),
				"--name", "beta",
				"--mission", "Ship the beta.",
				"--coordinator", infratest.PosixPath(cmdPath),
				"go-module:beta-tool",
				"python-service:beta-api",
			)
			if res.ExitCode != tc.status {
				t.Fatalf("exit code = %d, want %d; stderr: %s", res.ExitCode, tc.status, res.Stderr)
			}
			if !strings.Contains(res.Stderr, tc.diagnostic) {
				t.Fatalf("stderr %q does not contain %q", res.Stderr, tc.diagnostic)
			}
			want := []string{fmt.Sprintf("resolve <--checkout> <%s> <engine-path>", infraRoot)}
			if tc.failure == "create" {
				want = append(want, fmt.Sprintf("create <--infra> <%s> <project> <create> <--root> <%s/beta-tool> <--starter> <go-module>", infraRoot, parentRoot))
			}
			got := lcSplitLines(infratest.ReadText(t, logPath))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("log mismatch:\ngot:  %#v\nwant: %#v", got, want)
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatalf("readdir parent: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("expected empty parent dir, got %d entries", len(entries))
			}
			if strings.Contains(res.Stdout, "COORDINATOR") {
				t.Fatalf("unexpected COORDINATOR output on failure: %q", res.Stdout)
			}
		})
	}
}

func TestHeavyWorkspaceWithoutACoordinatorSaysHowToRegister(t *testing.T) {
	infratest.RequireBash(t)
	tmpDir := t.TempDir()
	infra, logPath := lcFakeInfra(t, tmpDir)
	parent := filepath.Join(tmpDir, "products")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}

	res := infratest.TryBash(t, infratest.CmdOptions{Env: lcIdentityEnv},
		filepath.Join(infra, "tools", "cmd", "project", "workspace.sh"),
		"--parent", infratest.PosixPath(parent),
		"--name", "beta",
		"--mission", "Ship the beta.",
		"go-module:beta-tool",
	)
	if res.ExitCode != 0 {
		t.Fatalf("workspace.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "workspace add beta --mission") {
		t.Fatalf("stdout missing workspace add guidance:\n%s", res.Stdout)
	}
	wantRepo := fmt.Sprintf("repo add %s/beta-tool --workspace beta", infratest.BashPwd(t, parent))
	if !strings.Contains(res.Stdout, wantRepo) {
		t.Fatalf("stdout missing %q:\n%s", wantRepo, res.Stdout)
	}
	for _, line := range lcSplitLines(infratest.ReadText(t, logPath)) {
		if strings.HasPrefix(line, "register") {
			t.Fatalf("unexpected register call without coordinator: %q", line)
		}
	}
}

func TestHeavyWorkspaceRefusesWhatItCannotStart(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		name string
		args []string
	}{
		{"missing-parent", []string{"--name", "beta", "--mission", "m", "go-module:tool"}},
		{"missing-name", []string{"--parent", ".", "--mission", "m", "go-module:tool"}},
		{"missing-mission", []string{"--parent", ".", "--name", "beta", "go-module:tool"}},
		{"missing-repos", []string{"--parent", ".", "--name", "beta", "--mission", "m"}},
		{"bad-repo-spec", []string{"--parent", ".", "--name", "beta", "--mission", "m", "tool"}},
		{"bad-workspace-name", []string{"--parent", ".", "--name", "b eta", "--mission", "m", "go-module:tool"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			infra, logPath := lcFakeInfra(t, tmpDir)
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir},
				filepath.Join(infra, "tools", "cmd", "project", "workspace.sh"),
				tc.args...,
			)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for invalid args %v", tc.args)
			}
			if !strings.Contains(res.Stderr, "Usage: workspace.sh") {
				t.Fatalf("stderr missing Usage: workspace.sh:\n%s", res.Stderr)
			}
			if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected log not to exist, stat err=%v", err)
			}
		})
	}
}

package infratest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type safeGitConfigResult struct {
	path string
	err  error
}

var buildSafeGitConfig = sync.OnceValue(func() safeGitConfigResult {
	root, err := FindRepoRoot()
	if err != nil {
		return safeGitConfigResult{err: err}
	}
	dir, err := os.MkdirTemp("", "keroack-git-config-*")
	if err != nil {
		return safeGitConfigResult{err: fmt.Errorf("mktemp for git config: %w", err)}
	}
	trusted := []string{PosixPath(root)}
	if flutter, err := exec.LookPath("flutter"); err == nil && flutter != "" {
		if resolved, err := filepath.EvalSymlinks(flutter); err == nil {
			flutterRoot := filepath.Dir(filepath.Dir(resolved))
			trusted = append(trusted, PosixPath(flutterRoot))
		}
	}
	var b strings.Builder
	b.WriteString("[safe]\n")
	for _, p := range trusted {
		fmt.Fprintf(&b, "\tdirectory = %q\n", p)
	}
	cfgPath := filepath.Join(dir, "config")
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o644); err != nil {
		return safeGitConfigResult{err: fmt.Errorf("write safe git config: %w", err)}
	}
	return safeGitConfigResult{path: cfgPath}
})

// SafeGitConfig lazily creates (once per test binary via sync.OnceValue) a
// temporary Git global configuration trusting RepoRoot and any installed
// Flutter SDK so Git commands succeed inside act/container environments.
func SafeGitConfig(t testing.TB) string {
	t.Helper()
	res := buildSafeGitConfig()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.path
}

func gitArgs(args []string) []string {
	out := make([]string, 0, len(args)+4)
	out = append(out, "-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always")
	out = append(out, args...)
	return out
}

// Git runs git in cwd with deterministic author/committer/safe-config settings
// and fails the test on non-zero exit.
func Git(t testing.TB, cwd string, args ...string) CmdResult {
	t.Helper()
	return RunCmd(t, CmdOptions{Dir: cwd}, "git", gitArgs(args)...)
}

// TryGit runs git in cwd without failing the test on non-zero exit.
func TryGit(t testing.TB, cwd string, args ...string) CmdResult {
	t.Helper()
	return TryCmd(t, CmdOptions{Dir: cwd}, "git", gitArgs(args)...)
}

// GitWithEnv runs git in cwd with additional env overrides merged over BaseEnv.
func GitWithEnv(t testing.TB, cwd string, env map[string]string, args ...string) CmdResult {
	t.Helper()
	return RunCmd(t, CmdOptions{Dir: cwd, Env: env}, "git", gitArgs(args)...)
}

// InitGitRepo creates a Git repository at dir on branch main, writes files
// (defaulting to {"README.md": "fixture\n"} when files is empty), commits them
// with message "fixture", and returns the HEAD commit SHA.
func InitGitRepo(t testing.TB, dir string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	Git(t, dir, "init", "-q", "-b", "main")
	if len(files) == 0 {
		files = map[string]string{"README.md": "fixture\n"}
	}
	for rel, content := range files {
		WriteText(t, filepath.Join(dir, filepath.FromSlash(rel)), content)
	}
	return GitCommitAll(t, dir, "fixture")
}

// GitCommitAll stages every change in dir, commits with message, and returns HEAD SHA.
func GitCommitAll(t testing.TB, dir, message string) string {
	t.Helper()
	Git(t, dir, "add", "--all")
	Git(t, dir, "commit", "-q", "-m", message)
	return strings.TrimSpace(Git(t, dir, "rev-parse", "HEAD").Stdout)
}

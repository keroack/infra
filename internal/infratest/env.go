package infratest

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// AmbientToolchainVars are developer-shell toolchain variables dropped before
// caller overrides so fixtures redirecting HOME stay isolated.
var AmbientToolchainVars = []string{
	"UV_PROJECT_ENVIRONMENT",
	"GOROOT",
	"GOOS",
	"GOARCH",
	"GOFLAGS",
	"GOTOOLCHAIN",
	"GOENV",
	"GOWORK",
	"CARGO_HOME",
	"RUSTUP_HOME",
	"RUSTUP_TOOLCHAIN",
	"RUSTUP_DIST_SERVER",
	"RUSTUP_DIST_ROOT",
	"RUSTUP_UPDATE_ROOT",
	"RUSTUP_PERMIT_COPY_RENAME",
	"RUSTUP_AUTO_INSTALL",
}

// RunScopedPrefixes are CI/lane environment variable prefixes stripped by OutsideTheRun.
var RunScopedPrefixes = []string{
	"KEROACK_EXECUTION",
	"KEROACK_LANE",
	"KEROACK_TRIGGER",
	"KEROACK_BASE",
	"KEROACK_BILLABLE_",
	"KEROACK_REPORT",
	"KEROACK_CONFINE_",
	"KEROACK_IMPACT_",
	"KEROACK_JOB_IMAGE_",
	"KEROACK_TEST_MODES",
	"GITHUB_",
}

// OutsideTheRun returns a copy of env without ACT or any RUN_SCOPED_PREFIXES variable.
func OutsideTheRun(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		if k == "ACT" || hasAnyPrefix(k, RunScopedPrefixes) {
			continue
		}
		out[k] = v
	}
	return out
}

// StripRawCompilers returns a copy of env without RUSTC_WRAPPER,
// RUSTC_WORKSPACE_WRAPPER, or SCCACHE_* variables so compiler fixtures never
// launch long-lived sccache daemons.
func StripRawCompilers(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		if k == "RUSTC_WRAPPER" || k == "RUSTC_WORKSPACE_WRAPPER" || strings.HasPrefix(k, "SCCACHE_") {
			continue
		}
		out[k] = v
	}
	return out
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// SliceToEnv converts KEY=VALUE entries (such as os.Environ()) into a map.
func SliceToEnv(pairs []string) map[string]string {
	out := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		if k, v, ok := strings.Cut(pair, "="); ok {
			out[k] = v
		}
	}
	return out
}

// EnvToSlice converts an environment map into sorted KEY=VALUE entries.
func EnvToSlice(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// MergeEnv returns a new map starting from base with each overrides map applied in order.
func MergeEnv(base map[string]string, overrides ...map[string]string) map[string]string {
	out := make(map[string]string, len(base))
	maps.Copy(out, base)
	for _, ov := range overrides {
		maps.Copy(out, ov)
	}
	return out
}

// PrependPath returns a copy of env with dirs prepended to PATH using os.PathListSeparator.
func PrependPath(env map[string]string, dirs ...string) map[string]string {
	out := MergeEnv(env)
	if len(dirs) == 0 {
		return out
	}
	current := out["PATH"]
	if current == "" {
		current = os.Getenv("PATH")
	}
	parts := make([]string, 0, len(dirs)+1)
	parts = append(parts, dirs...)
	if current != "" {
		parts = append(parts, current)
	}
	out["PATH"] = strings.Join(parts, string(os.PathListSeparator))
	return out
}

// sanitizedBaseEnv builds the clean base environment without touching the filesystem.
func sanitizedBaseEnv(gitConfigGlobal string) map[string]string {
	env := StripRawCompilers(OutsideTheRun(SliceToEnv(os.Environ())))
	for _, name := range AmbientToolchainVars {
		delete(env, name)
	}
	env["GIT_AUTHOR_EMAIL"] = "integration@example.invalid"
	env["GIT_AUTHOR_NAME"] = "Integration Test"
	env["GIT_COMMITTER_EMAIL"] = "integration@example.invalid"
	env["GIT_COMMITTER_NAME"] = "Integration Test"
	env["GIT_CONFIG_GLOBAL"] = gitConfigGlobal
	env["GIT_CONFIG_SYSTEM"] = os.DevNull
	env["GIT_CONFIG_NOSYSTEM"] = "1"
	env["GIT_CONFIG_COUNT"] = "3"
	env["GIT_CONFIG_KEY_0"] = "core.symlinks"
	env["GIT_CONFIG_VALUE_0"] = "true"
	env["GIT_CONFIG_KEY_1"] = "core.longpaths"
	env["GIT_CONFIG_VALUE_1"] = "true"
	env["GIT_CONFIG_KEY_2"] = "maintenance.auto"
	env["GIT_CONFIG_VALUE_2"] = "false"
	env["GIT_TERMINAL_PROMPT"] = "0"
	return env
}

// BaseEnv returns the sanitized subprocess base environment with a lazily
// created safe-directory Git global config (matching conftest.run).
func BaseEnv(t testing.TB) map[string]string {
	t.Helper()
	return sanitizedBaseEnv(SafeGitConfig(t))
}

// TestEnv holds an isolated temporary directory layout and environment map for tests.
// All directories and files are created strictly inside t.TempDir().
type TestEnv struct {
	Root          string
	Home          string
	XDGConfigHome string
	XDGDataHome   string
	XDGStateHome  string
	XDGCacheHome  string
	DownloadCache string
	BinDir        string
	GitHubEnv     string
	GitHubPath    string
	GitHubOutput  string
	Env           map[string]string
}

type envConfig struct {
	withSpaces        bool
	withSafeGitConfig bool
	overrides         map[string]string
	unset             []string
	prependPaths      []string
	engineCache       string
}

// EnvOption configures NewTestEnv and IsolatedEnv.
type EnvOption func(*envConfig)

// WithSpaces places the TestEnv root inside a directory whose path contains spaces.
func WithSpaces() EnvOption {
	return func(c *envConfig) { c.withSpaces = true }
}

// WithSafeGitConfig points GIT_CONFIG_GLOBAL at SafeGitConfig(t) instead of os.DevNull
// so Git trusts RepoRoot and any installed Flutter SDK under containers/act.
func WithSafeGitConfig() EnvOption {
	return func(c *envConfig) { c.withSafeGitConfig = true }
}

// WithEnv merges overrides into the TestEnv environment.
func WithEnv(overrides map[string]string) EnvOption {
	return func(c *envConfig) {
		if c.overrides == nil {
			c.overrides = make(map[string]string, len(overrides))
		}
		maps.Copy(c.overrides, overrides)
	}
}

// WithVar sets a single variable in the TestEnv environment.
func WithVar(key, value string) EnvOption {
	return func(c *envConfig) {
		if c.overrides == nil {
			c.overrides = map[string]string{}
		}
		c.overrides[key] = value
	}
}

// WithoutVars removes keys from the TestEnv environment after defaults are populated.
func WithoutVars(keys ...string) EnvOption {
	return func(c *envConfig) { c.unset = append(c.unset, keys...) }
}

// WithPrependedPath prepends dirs to PATH in the TestEnv environment.
func WithPrependedPath(dirs ...string) EnvOption {
	return func(c *envConfig) { c.prependPaths = append(c.prependPaths, dirs...) }
}

// WithEngineCache sets KEROACK_ENGINE_CACHE in the TestEnv environment.
func WithEngineCache(dir string) EnvOption {
	return func(c *envConfig) { c.engineCache = dir }
}

// NewTestEnv creates an isolated temporary environment rooted inside t.TempDir()
// (or TempDirWithSpaces(t) with WithSpaces()). It sets HOME, XDG_*_HOME,
// KEROACK_DOWNLOAD_CACHE, GITHUB_ENV, GITHUB_PATH, GITHUB_OUTPUT,
// GIT_CONFIG_NOSYSTEM=1, and GIT_CONFIG_GLOBAL=/dev/null (or SafeGitConfig with
// WithSafeGitConfig()).
func NewTestEnv(t testing.TB, opts ...EnvOption) *TestEnv {
	t.Helper()
	var cfg envConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	root := t.TempDir()
	if cfg.withSpaces {
		root = TempDirWithSpaces(t)
	}
	testEnv := &TestEnv{
		Root:          root,
		Home:          filepath.Join(root, "home"),
		XDGConfigHome: filepath.Join(root, "xdg", "config"),
		XDGDataHome:   filepath.Join(root, "xdg", "data"),
		XDGStateHome:  filepath.Join(root, "xdg", "state"),
		XDGCacheHome:  filepath.Join(root, "xdg", "cache"),
		DownloadCache: filepath.Join(root, "downloads"),
		BinDir:        filepath.Join(root, "bin"),
		GitHubEnv:     filepath.Join(root, "github", "env"),
		GitHubPath:    filepath.Join(root, "github", "path"),
		GitHubOutput:  filepath.Join(root, "github", "output"),
	}
	for _, dir := range []string{
		testEnv.Home,
		testEnv.XDGConfigHome,
		testEnv.XDGDataHome,
		testEnv.XDGStateHome,
		testEnv.XDGCacheHome,
		testEnv.DownloadCache,
		testEnv.BinDir,
		filepath.Dir(testEnv.GitHubEnv),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	for _, file := range []string{testEnv.GitHubEnv, testEnv.GitHubPath, testEnv.GitHubOutput} {
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatalf("create %s: %v", file, err)
		}
	}
	gitGlobal := os.DevNull
	if cfg.withSafeGitConfig {
		gitGlobal = SafeGitConfig(t)
	}
	env := sanitizedBaseEnv(gitGlobal)
	env["HOME"] = testEnv.Home
	env["XDG_CONFIG_HOME"] = testEnv.XDGConfigHome
	env["XDG_DATA_HOME"] = testEnv.XDGDataHome
	env["XDG_STATE_HOME"] = testEnv.XDGStateHome
	env["XDG_CACHE_HOME"] = testEnv.XDGCacheHome
	env["KEROACK_DOWNLOAD_CACHE"] = testEnv.DownloadCache
	env["GITHUB_ENV"] = testEnv.GitHubEnv
	env["GITHUB_PATH"] = testEnv.GitHubPath
	env["GITHUB_OUTPUT"] = testEnv.GitHubOutput
	if cfg.engineCache != "" {
		env["KEROACK_ENGINE_CACHE"] = cfg.engineCache
	}
	if len(cfg.prependPaths) > 0 {
		env = PrependPath(env, cfg.prependPaths...)
	}
	maps.Copy(env, cfg.overrides)
	for _, key := range cfg.unset {
		delete(env, key)
	}
	testEnv.Env = env
	return testEnv
}

// IsolatedEnv returns NewTestEnv(t, opts...).Env for callers that only need the environment map.
func IsolatedEnv(t testing.TB, opts ...EnvOption) map[string]string {
	t.Helper()
	return NewTestEnv(t, opts...).Env
}

// WriteStub writes an executable command stub into e.BinDir and ensures e.BinDir
// is prepended to e.Env["PATH"].
func (e *TestEnv) WriteStub(t testing.TB, name, script string) string {
	t.Helper()
	path := WriteStub(t, e.BinDir, name, script)
	sep := string(os.PathListSeparator)
	parts := strings.Split(e.Env["PATH"], sep)
	if !slices.Contains(parts, e.BinDir) {
		e.Env = PrependPath(e.Env, e.BinDir)
	}
	return path
}

// CmdOptions returns CmdOptions configured with dir and a copy of e.Env as FullEnv.
func (e *TestEnv) CmdOptions(dir string) CmdOptions {
	return CmdOptions{
		Dir:     dir,
		FullEnv: MergeEnv(e.Env),
	}
}

// Run executes name args... inside e's isolated environment, failing the test on non-zero exit.
func (e *TestEnv) Run(t testing.TB, dir, name string, args ...string) CmdResult {
	t.Helper()
	return RunCmd(t, e.CmdOptions(dir), name, args...)
}

// Try executes name args... inside e's isolated environment without failing on non-zero exit.
func (e *TestEnv) Try(t testing.TB, dir, name string, args ...string) CmdResult {
	t.Helper()
	return TryCmd(t, e.CmdOptions(dir), name, args...)
}

// RunEngine executes the compiled keroack-provision binary inside e's isolated environment.
func (e *TestEnv) RunEngine(t testing.TB, dir string, args ...string) CmdResult {
	t.Helper()
	return RunEngineOpts(t, e.CmdOptions(dir), args...)
}

// TryEngine executes the compiled keroack-provision binary inside e's isolated
// environment without failing on non-zero exit.
func (e *TestEnv) TryEngine(t testing.TB, dir string, args ...string) CmdResult {
	t.Helper()
	return TryEngineOpts(t, e.CmdOptions(dir), args...)
}

// WriteExecutable writes content to path with mode 0755, creating parent directories.
func WriteExecutable(t testing.TB, path, content string) {
	t.Helper()
	WriteFile(t, path, []byte(content), 0o755)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatalf("chmod +x %s: %v", path, err)
	}
}

// WriteStub writes an executable command script at filepath.Join(dir, name) and returns its path.
func WriteStub(t testing.TB, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	WriteExecutable(t, path, script)
	return path
}

// WriteNativeCommand writes an executable command fixture at path. On POSIX this
// is identical to WriteExecutable; on Windows it also compiles a native .exe
// shim that forwards all arguments verbatim to Git Bash executing path.
func WriteNativeCommand(t testing.TB, path, content string) {
	t.Helper()
	WriteExecutable(t, path, content)
	if runtime.GOOS != "windows" {
		return
	}
	bash := RequireBash(t)
	srcDir := t.TempDir()
	mainSrc := fmt.Sprintf(`package main
import (
	"os"
	"os/exec"
)
func main() {
	args := append([]string{%q}, os.Args[1:]...)
	cmd := exec.Command(%q, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Exit(1)
	}
}
`, path, bash)
	WriteText(t, filepath.Join(srcDir, "main.go"), mainSrc)
	RunCmd(t, CmdOptions{Dir: srcDir}, "go", "build", "-o", path+".exe", "main.go")
}

// ParseGitHubLines parses GitHub Actions command-file content (GITHUB_ENV or
// GITHUB_OUTPUT), supporting both NAME=value and multiline NAME<<DELIMITER forms.
func ParseGitHubLines(text string) map[string]string {
	found := map[string]string{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	// Drop a single trailing empty element produced by a final newline.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if name, delimiter, ok := strings.Cut(line, "<<"); ok {
			var body []string
			for i++; i < len(lines); i++ {
				if lines[i] == delimiter {
					break
				}
				body = append(body, lines[i])
			}
			found[name] = strings.Join(body, "\n")
			continue
		}
		if key, val, ok := strings.Cut(line, "="); ok {
			found[key] = val
		}
	}
	return found
}

// ParseGitHubFile reads and parses a GITHUB_ENV or GITHUB_OUTPUT file.
func ParseGitHubFile(t testing.TB, path string) map[string]string {
	t.Helper()
	return ParseGitHubLines(ReadText(t, path))
}

// JQWindowsStdoutEnv wraps the real jq on POSIX so non-binary output containing
// LF translates newlines to CRLF and touches a sibling "translated" marker,
// exercising Windows jq text output behavior without requiring Python.
func JQWindowsStdoutEnv(t testing.TB, dir string, env map[string]string) map[string]string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return MergeEnv(env)
	}
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("jq is required for JQWindowsStdoutEnv: %v", err)
	}
	tools := filepath.Join(dir, "jq text output")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	script := fmt.Sprintf(`#!/bin/bash
binary=0
for arg in "$@"; do
  case "$arg" in
    --binary) binary=1 ;;
    --*) ;;
    -*b*) binary=1 ;;
  esac
done
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
%s "$@" > "$tmp"
rc=$?
if [[ "$binary" -eq 0 ]] && [[ "$(LC_ALL=C tr -cd '\n' < "$tmp" | wc -c)" -gt 0 ]]; then
  : > "$(dirname -- "$0")/translated"
  while IFS= read -r line; do
    printf '%%s\r\n' "$line"
  done < "$tmp"
  if [[ -n "$line" ]]; then
    printf '%%s' "$line"
  fi
else
  cat "$tmp"
fi
exit "$rc"
`, ShellQuote(jqPath))
	WriteStub(t, tools, "jq", script)
	return PrependPath(env, tools)
}

// FailTarAfterExtraction writes a tar stub into dir that runs real tar and then
// removes write permissions on extracted blobs directories and exits 2 for `-xf`.
func FailTarAfterExtraction(t testing.TB, dir string) {
	t.Helper()
	tarPath, err := exec.LookPath("tar")
	if err != nil {
		t.Fatalf("tar is required for FailTarAfterExtraction: %v", err)
	}
	script := fmt.Sprintf("#!/bin/bash\n%s \"$@\" || exit $?\nif [[ \"$1\" == -xf ]]; then\n  chmod a-w -- \"$4/blobs\" \"$4/blobs/sha256\" || exit $?\n  exit 2\nfi\n",
		ShellQuote(PosixPath(tarPath)))
	WriteStub(t, dir, "tar", script)
}

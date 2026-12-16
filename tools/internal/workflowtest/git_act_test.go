// Local CI through plain act: the engine renders a checkout's act configuration in its Git
// directory, which git act names act's configuration home, so act reads it as its command line and
// never the machine's, under the repository's lock. A plan's act commands render it first, so any
// clone runs them.
package workflowtest_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

func gitActRequirePOSIX(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("git act holds a util-linux flock")
	}
}

func gitActEngineScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "provision", "packages.sh")
}

type gitActEngineCacheResult struct {
	dir string
	err error
}

var gitActResolveEngineCache = sync.OnceValue(func() gitActEngineCacheResult {
	if existing := os.Getenv("KEROACK_ENGINE_CACHE"); existing != "" {
		return gitActEngineCacheResult{dir: existing}
	}
	root, err := infratest.FindRepoRoot()
	if err != nil {
		return gitActEngineCacheResult{err: err}
	}
	bash := infratest.ResolveBash()
	if bash == "" {
		return gitActEngineCacheResult{err: errors.New("bash is not installed")}
	}
	out, err := exec.Command(bash, filepath.Join(root, "provision", "packages.sh"), "engine-path").CombinedOutput()
	if err != nil {
		return gitActEngineCacheResult{err: fmt.Errorf("resolve engine-path: %w\n%s", err, string(out))}
	}
	enginePath := strings.TrimSpace(string(out))
	return gitActEngineCacheResult{dir: filepath.Dir(filepath.Dir(enginePath))}
})

func gitActEngineCache(t testing.TB) string {
	t.Helper()
	res := gitActResolveEngineCache()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.dir
}

// gitActIsolate gives the engine a home of its own: no machine configuration, and its XDG folders there.
func gitActIsolate(env map[string]string, home string) {
	for name := range env {
		if strings.HasPrefix(name, "XDG_") ||
			strings.HasPrefix(name, "KEROACK_CACHE_") ||
			strings.HasPrefix(name, "KEROACK_BILLABLE_") ||
			name == "KEROACK_DOWNLOAD_CACHE" ||
			name == "KEROACK_CONFIG" ||
			name == "KEROACK_TRIGGER" ||
			name == "KEROACK_BASE" ||
			name == "KEROACK_EXECUTORS" ||
			name == "KEROACK_ACT_CGROUP_PARENT" {
			delete(env, name)
		}
	}
	env["XDG_CONFIG_HOME"] = filepath.Join(home, "config")
	env["XDG_STATE_HOME"] = filepath.Join(home, "state")
	env["XDG_DATA_HOME"] = filepath.Join(home, "data")
	// The prerequisites image would build with the host's real Docker; its tests opt in.
	env["KEROACK_ACT_PREREQUISITES_IMAGE"] = "0"
}

// gitActFakeActScript renders a fake act executable that mirrors how act reads
// $XDG_CONFIG_HOME/act/actrc (~/.config without it), ~/.actrc, and ./.actrc in order,
// expanding ${NAME} from its environment, then its CLI arguments, and writes both the
// resulting word list to logFile and its environment JSON to logFile+".env".
func gitActFakeActScript(t testing.TB, logFile string) string {
	t.Helper()
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("jq is required for fake act: %v", err)
	}
	return fmt.Sprintf(`#!/bin/bash
set -euo pipefail
JQ=%s
if [[ $# -eq 1 && $1 == "--version" ]]; then
  printf 'act version %%s\n' %s
  exit 0
fi
argv_json='[]'
if [[ $# -gt 0 ]]; then
  argv_json="$(printf '%%s\0' "$@" | "$JQ" -Rsc 'split("\u0000")[:-1]')"
fi
cfg="${XDG_CONFIG_HOME:-$HOME/.config}"
{
  for f in "$cfg/act/actrc" "$HOME/.actrc" ".actrc"; do
    if [[ -f "$f" ]]; then
      cat "$f"
      printf '\n'
    fi
  done
} | "$JQ" -Rrn --argjson positional "$argv_json" '
  def trim: sub("^\\s+"; "") | sub("\\s+$"; "");
  [ inputs
    | sub("\r$"; "")
    | gsub("\\$\\{(?<n>[A-Za-z0-9_]+)\\}"; (env[.n] // ""))
    | trim
    | select(length > 0 and (startswith("#") | not))
    | capture("^(?<flag>[^ ]+)(?: (?<val>.*))?$")
    | if (.val // "") != "" then (.flag, .val) else .flag end
  ] + $positional | .[]
' > %s
"$JQ" -n 'env' > %s
`, infratest.ShellQuote(jqPath), infratest.ShellQuote(*infratest.LoadCatalog(t).Package(t, "act").Pin),
		infratest.ShellQuote(logFile), infratest.ShellQuote(logFile+".env"))
}

func gitActFixture(t testing.TB, tmpDir string) (string, map[string]string, string) {
	t.Helper()
	checkout := filepath.Join(tmpDir, "checkout with spaces")
	infratest.InitGitRepo(t, checkout, map[string]string{"tracked.txt": "one\n"})
	binDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", binDir, err)
	}
	logFile := filepath.Join(tmpDir, "act arguments")
	infratest.WriteStub(t, binDir, "act", gitActFakeActScript(t, infratest.PosixPath(logFile)))

	env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	env["PATH"] = binDir + string(os.PathListSeparator) + env["PATH"]
	home := filepath.Join(tmpDir, "empty home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", home, err)
	}
	env["HOME"] = home
	gitActIsolate(env, home)
	env["KEROACK_CACHE_ROOT"] = infratest.PosixPath(filepath.Join(tmpDir, "cache"))
	env["KEROACK_ENGINE_CACHE"] = gitActEngineCache(t)
	return checkout, env, logFile
}

func gitActConfiguration(checkout string) string {
	return filepath.Join(checkout, ".git", "keroack", "act", "actrc")
}

func gitActCacheEnvironment(t testing.TB, env map[string]string) map[string]any {
	t.Helper()
	res := infratest.RunCmd(t, infratest.CmdOptions{
		FullEnv: env,
		Timeout: 120 * time.Second,
	}, "bash", gitActEngineScript(t), "cache", "env", "--for", "host", "--format", "json")
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode cache env json: %v\nstdout:\n%s", err, res.Stdout)
	}
	return out
}

func gitActConfigure(t testing.TB, checkout string, env map[string]string, args ...string) infratest.CmdResult {
	t.Helper()
	cmdArgs := append([]string{gitActEngineScript(t), "act", "config", "--root", "."}, args...)
	cmdArgs = append(cmdArgs, "--write")
	return infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     checkout,
		FullEnv: env,
		Timeout: 120 * time.Second,
	}, "bash", cmdArgs...)
}

func gitActInvoke(t testing.TB, checkout string, env map[string]string, args ...string) infratest.CmdResult {
	t.Helper()
	cmdArgs := append([]string{"act"}, args...)
	return infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     checkout,
		FullEnv: env,
		Timeout: 60 * time.Second,
	}, "git", cmdArgs...)
}

func gitActSeen(t testing.TB, env map[string]string) []string {
	t.Helper()
	firstPath := strings.Split(env["PATH"], string(os.PathListSeparator))[0]
	logFile := filepath.Join(filepath.Dir(firstPath), "act arguments")
	text := strings.ReplaceAll(infratest.ReadText(t, logFile), "\r\n", "\n")
	if text == "" {
		return nil
	}
	text = strings.TrimSuffix(text, "\n")
	return strings.Split(text, "\n")
}

func gitActConfiguredRun(t testing.TB, checkout string, env map[string]string, args ...string) []string {
	t.Helper()
	rendered := gitActConfigure(t, checkout, env, args...)
	if rendered.ExitCode != 0 {
		t.Fatalf("act config failed (exit %d):\nstdout:\n%s\nstderr:\n%s", rendered.ExitCode, rendered.Stdout, rendered.Stderr)
	}
	res := gitActInvoke(t, checkout, env, "-l")
	if res.ExitCode != 0 {
		t.Fatalf("git act -l failed (exit %d):\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	return gitActSeen(t, env)
}

func gitActFlags(args []string, flag string) []string {
	var out []string
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag {
			out = append(out, args[i+1])
		}
	}
	return out
}

// gitActSplitShellWords splits s according to POSIX shell quoting rules (equivalent to Python shlex.split).
func gitActSplitShellWords(t testing.TB, s string) []string {
	t.Helper()
	var words []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if inDouble {
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(s) {
				next := s[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					cur.WriteByte(next)
					i++
				} else {
					cur.WriteByte(c)
				}
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			if inToken {
				words = append(words, cur.String())
				cur.Reset()
				inToken = false
			}
		case '\'':
			inSingle = true
			inToken = true
		case '"':
			inDouble = true
			inToken = true
		case '\\':
			inToken = true
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		default:
			inToken = true
			cur.WriteByte(c)
		}
	}
	if inSingle || inDouble {
		t.Fatalf("unterminated quote in shell options: %q", s)
	}
	if inToken {
		words = append(words, cur.String())
	}
	return words
}

func gitActMounts(t testing.TB, args []string) []string {
	t.Helper()
	optsList := gitActFlags(args, "--container-options")
	if len(optsList) == 0 {
		t.Fatalf("missing --container-options in %v", args)
	}
	options := gitActSplitShellWords(t, optsList[0])
	var out []string
	for i := 0; i < len(options)-1; i++ {
		if options[i] == "-v" {
			out = append(out, options[i+1])
		}
	}
	return out
}

func gitActJobVariables(args []string) map[string]string {
	out := map[string]string{}
	for _, value := range gitActFlags(args, "--env") {
		if k, v, ok := strings.Cut(value, "="); ok {
			out[k] = v
		}
	}
	return out
}

func gitActRuntimeKeys(t testing.TB) (string, string) {
	t.Helper()
	catalogPath := infratest.RepoPath(t, "provision", "catalog.json")
	rawBytes, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatalf("read catalog.json: %v", err)
	}
	cat := infratest.LoadCatalog(t, catalogPath)
	image := strings.TrimPrefix(cat.Artifact(t, "runner-image-linux-x64").URL, "oci://")
	runnerSum := sha256.Sum256([]byte("linux/amd64:" + image))
	catalogSum := sha256.Sum256(rawBytes)
	return hex.EncodeToString(runnerSum[:])[:16], hex.EncodeToString(catalogSum[:])[:16]
}

func gitActCatalogImage(t testing.TB, identity string) string {
	t.Helper()
	return strings.TrimPrefix(infratest.LoadCatalog(t).Artifact(t, identity).URL, "oci://")
}

func gitActBaseImage(t testing.TB) string {
	t.Helper()
	return gitActCatalogImage(t, "runner-image-linux-x64")
}

func gitActPlatform(t testing.TB, args []string) string {
	t.Helper()
	platforms := gitActFlags(args, "--platform")
	if len(platforms) == 0 {
		t.Fatalf("missing --platform in %v", args)
	}
	_, image, ok := strings.Cut(platforms[0], "=")
	if !ok {
		t.Fatalf("malformed --platform value %q", platforms[0])
	}
	return image
}

func gitActPrerequisitesFixture(t testing.TB, tmpDir string, buildStatus int) (string, map[string]string, string) {
	t.Helper()
	checkout, env, _ := gitActFixture(t, tmpDir)
	delete(env, "KEROACK_ACT_PREREQUISITES_IMAGE")
	calls := filepath.Join(tmpDir, "docker calls")
	built := filepath.Join(tmpDir, "built")
	dockerScript := fmt.Sprintf(`#!/bin/bash
printf '%%s\n' "$*" >> %s
case "$1 $2" in
  "image inspect") cat -- %s 2> /dev/null ;;
  build*)
    context="${@: -1}"
    cp -- "$context/install.sh" %s
    cp -- "$context/Dockerfile" %s
    if [[ %d == 0 ]]; then
      for word; do
        [[ $word != io.keroack.act.prerequisites=* ]] || echo "${word#*=}" > %s
      done
    fi
    exit %d
    ;;
esac
`,
		infratest.ShellQuote(infratest.PosixPath(calls)),
		infratest.ShellQuote(infratest.PosixPath(built)),
		infratest.ShellQuote(infratest.PosixPath(filepath.Join(tmpDir, "install.sh"))),
		infratest.ShellQuote(infratest.PosixPath(filepath.Join(tmpDir, "Dockerfile"))),
		buildStatus,
		infratest.ShellQuote(infratest.PosixPath(built)),
		buildStatus,
	)
	infratest.WriteStub(t, filepath.Join(tmpDir, "bin"), "docker", dockerScript)
	return checkout, env, calls
}

var gitActEngineSources = []string{"provision/cmd", "provision/internal", "go.mod", "go.sum"}

var gitActProjectSources = []string{
	".github/actions/bake/action.yaml",
	".github/actions/bake/bake.sh",
	".github/actions/bake/descriptor.jq",
	"tools/cmd/project/run-sdk.sh",
	"scaffold/templates/registry.toml",
	"provision/packages.sh",
	"provision/catalog.json",
	"install.sh",
	"tools/internal/lib/lib.sh",
	"tools/internal/lib/temporary.sh",
}

func gitActPrepareApplicationConsumer(t testing.TB, checkout, starter, platforms string) string {
	t.Helper()
	if starter == "" {
		starter = "dart-tui"
	}
	if platforms == "" {
		platforms = "linux"
	}
	upstream := filepath.Join(filepath.Dir(checkout), filepath.Base(checkout)+"-infra-upstream")
	sources := make(map[string]string, len(gitActProjectSources))
	for _, rel := range gitActProjectSources {
		sources[rel] = infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(rel)))
	}
	infratest.InitGitRepo(t, upstream, sources)
	for _, exe := range []string{".github/actions/bake/bake.sh", "provision/packages.sh", "install.sh"} {
		if err := os.Chmod(filepath.Join(upstream, filepath.FromSlash(exe)), 0o755); err != nil {
			t.Fatalf("chmod %s: %v", exe, err)
		}
	}
	for _, src := range gitActEngineSources {
		infratest.CopyTree(t, infratest.RepoPath(t, filepath.FromSlash(src)), filepath.Join(upstream, filepath.FromSlash(src)))
	}
	addArgs := append([]string{"add"}, gitActEngineSources...)
	infratest.Git(t, upstream, addArgs...)
	infratest.Git(t, upstream, "commit", "-qm", "add the engine's sources")
	pin := strings.TrimSpace(infratest.Git(t, upstream, "rev-parse", "HEAD").Stdout)

	infratest.Git(t, checkout, "submodule", "add", "-q", "--name", "keroack/infra", "--", infratest.PosixPath(upstream), "third_party/keroack/infra")
	infratest.Git(t, checkout, "config", "-f", ".gitmodules", "submodule.keroack/infra.url", "https://github.com/keroack/infra.git")

	rendered := strings.ReplaceAll(
		strings.ReplaceAll(
			infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "bake", ".github", "workflows", "quality.yaml")),
			"__INFRA_COMMIT__", pin,
		),
		"__ARC_RUNNER__", "ubuntu-24.04-2c-3g",
	)
	infratest.WriteText(t, filepath.Join(checkout, ".github", "workflows", "quality.yaml"), rendered)
	infratest.WriteText(t, filepath.Join(checkout, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"example-app\"\n")

	files := infratest.StartedFiles(t, starter, platforms, "example_app")
	addPaths := []string{"add", ".github", ".keroack", ".gitmodules"}
	for rel, content := range files {
		infratest.WriteText(t, filepath.Join(checkout, filepath.FromSlash(rel)), content)
		addPaths = append(addPaths, rel)
	}
	infratest.Git(t, checkout, addPaths...)
	infratest.Git(t, checkout, "commit", "-qm", "pin application workflow")
	return pin
}

func gitActPlanned(t testing.TB, checkout string, env map[string]string) map[string]any {
	t.Helper()
	res := infratest.RunCmd(t, infratest.CmdOptions{
		FullEnv: env,
		Timeout: 120 * time.Second,
	}, "bash", filepath.Join(checkout, "third_party", "keroack", "infra", "provision", "packages.sh"),
		"project", "plan", "--root", checkout, "--execution", "host")
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode plan json: %v\nstdout:\n%s", err, res.Stdout)
	}
	return out
}

func TestHeavyGitActRunsActInItsCheckoutByTheConfigurationRenderedThere(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())

	rendered := gitActConfigure(t, checkout, env)
	if rendered.ExitCode != 0 {
		t.Fatalf("configure failed: %s", rendered.Stderr)
	}
	if filepath.Clean(strings.TrimSpace(rendered.Stdout)) != filepath.Clean(gitActConfiguration(checkout)) {
		t.Fatalf("rendered path = %q, want %q", strings.TrimSpace(rendered.Stdout), gitActConfiguration(checkout))
	}

	arguments := gitActConfiguredRun(t, checkout, env)
	if !slices.Contains(arguments, "--bind") {
		t.Fatalf("missing --bind in %v", arguments)
	}
	if slices.Contains(arguments, "--bind=false") {
		t.Fatalf("unexpected --bind=false in %v", arguments)
	}
	if got := gitActFlags(arguments, "--secret"); !slices.Equal(got, []string{"GITHUB_TOKEN="}) {
		t.Fatalf("--secret = %v, want [GITHUB_TOKEN=]", got)
	}
	policy := filepath.Clean(gitActFlags(arguments, "--env-file")[0])
	for _, flag := range []string{"--env-file", "--secret-file", "--var-file", "--input-file"} {
		got := filepath.Clean(gitActFlags(arguments, flag)[0])
		if got != policy {
			t.Fatalf("%s = %q, want %q", flag, got, policy)
		}
	}
	data, err := os.ReadFile(policy)
	if err != nil {
		t.Fatalf("read policy %s: %v", policy, err)
	}
	if len(data) != 0 {
		t.Fatalf("empty policy file has %d bytes", len(data))
	}
	if status := infratest.Git(t, checkout, "status", "--porcelain", "--ignored").Stdout; status != "" {
		t.Fatalf("git status not clean: %q", status)
	}
	if alias := strings.TrimSpace(infratest.Git(t, checkout, "config", "--get", "alias.act").Stdout); !strings.HasPrefix(alias, "!") {
		t.Fatalf("alias.act = %q, want prefix '!'", alias)
	}
}

func TestHeavyGitActNeverReadsTheMachinesConfiguration(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())

	machine := filepath.Join(env["XDG_CONFIG_HOME"], "act", "actrc")
	infratest.WriteText(t, machine, "--env STALE=machine\n")

	arguments := gitActConfiguredRun(t, checkout, env)
	if !slices.Contains(arguments, "--bind") {
		t.Fatalf("missing --bind in %v", arguments)
	}
	if _, exists := gitActJobVariables(arguments)["STALE"]; exists {
		t.Fatalf("STALE leaked from machine actrc into job variables")
	}
}

func TestHeavyGitActRunsASelfHostedModesLanesOnThisMachine(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())

	arguments := gitActConfiguredRun(t, checkout, env)
	if !slices.Contains(gitActFlags(arguments, "--platform"), "keroack-host=-self-hosted") {
		t.Fatalf("missing keroack-host=-self-hosted in --platform %v", gitActFlags(arguments, "--platform"))
	}
	resolvedCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatalf("eval symlinks %s: %v", checkout, err)
	}
	if got := gitActJobVariables(arguments)["KEROACK_CHECKOUT"]; got != resolvedCheckout {
		t.Fatalf("KEROACK_CHECKOUT = %q, want %q", got, resolvedCheckout)
	}
}

func TestHeavyGitActPassesEachRunWhatItsCallerVaries(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())

	if res := gitActConfigure(t, checkout, env); res.ExitCode != 0 {
		t.Fatalf("configure failed: %s", res.Stderr)
	}
	named, _ := gitActCacheEnvironment(t, env)["billable_ledgers"].(string)
	if named == "" {
		t.Fatalf("the engine names no directory for a run's billable ledger")
	}
	info, err := os.Stat(named)
	if err != nil || !info.IsDir() {
		t.Fatalf("billable ledgers dir %q does not exist: %v", named, err)
	}

	caller := map[string]string{
		"KEROACK_TRIGGER":             "batch",
		"KEROACK_BASE":                "origin/main",
		"KEROACK_EXECUTORS":           "2",
		"KEROACK_BILLABLE_TESTS":      "1",
		"KEROACK_BILLABLE_BUDGET_USD": "0.25",
		"KEROACK_BILLABLE_LEDGER":     filepath.Join(named, "run-1.json"),
		"KEROACK_ACT_CGROUP_PARENT":   "coordinator-run-1.slice",
	}
	for _, given := range []map[string]string{caller, {}} {
		res := gitActInvoke(t, checkout, infratest.MergeEnv(env, given), "-l")
		if res.ExitCode != 0 {
			t.Fatalf("git act -l failed: %s", res.Stderr)
		}
		arguments := gitActSeen(t, env)
		variables := gitActJobVariables(arguments)
		for _, name := range []string{
			"KEROACK_TRIGGER",
			"KEROACK_BASE",
			"KEROACK_EXECUTORS",
			"KEROACK_BILLABLE_TESTS",
			"KEROACK_BILLABLE_BUDGET_USD",
			"KEROACK_BILLABLE_LEDGER",
		} {
			if got := variables[name]; got != given[name] {
				t.Fatalf("%s = %q, want %q", name, got, given[name])
			}
		}
		wantMount := named + ":" + named
		if !slices.Contains(gitActMounts(t, arguments), wantMount) {
			t.Fatalf("missing mount %q in %v", wantMount, gitActMounts(t, arguments))
		}
		options := gitActFlags(arguments, "--container-options")[0]
		wantCgroup := fmt.Sprintf("'--cgroup-parent=%s'", given["KEROACK_ACT_CGROUP_PARENT"])
		if !strings.Contains(options, wantCgroup) {
			t.Fatalf("container options %q missing %q", options, wantCgroup)
		}
		if !strings.Contains(options, "'--shm-size=2g'") {
			t.Fatalf("container options %q missing '--shm-size=2g'", options)
		}
	}
}

func TestHeavyGitActNamesEachRunApart(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())

	if res := gitActConfigure(t, checkout, env); res.ExitCode != 0 {
		t.Fatalf("configure failed: %s", res.Stderr)
	}
	var names []string
	for range 2 {
		if res := gitActInvoke(t, checkout, env, "-l"); res.ExitCode != 0 {
			t.Fatalf("git act -l failed: %s", res.Stderr)
		}
		for _, v := range gitActFlags(gitActSeen(t, env), "--var") {
			if strings.HasPrefix(v, "KEROACK_RUN=") {
				names = append(names, v)
			}
		}
	}
	if len(names) != 2 {
		t.Fatalf("expected 2 KEROACK_RUN vars, got %v", names)
	}
	if names[0] == names[1] {
		t.Fatalf("expected distinct KEROACK_RUN values, got %v", names)
	}
	runRe := regexp.MustCompile(`^KEROACK_RUN= \d+$`)
	for _, name := range names {
		if !runRe.MatchString(name) {
			t.Fatalf("KEROACK_RUN %q did not match ^KEROACK_RUN= \\d+$", name)
		}
	}
}

func TestHeavyGitActHoldsItsRepositorysLock(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	tmpDir := t.TempDir()
	checkout, env, _ := gitActFixture(t, tmpDir)
	linked := filepath.Join(tmpDir, "linked checkout")
	infratest.Git(t, checkout, "worktree", "add", "-q", "--detach", linked)
	for _, dir := range []string{checkout, linked} {
		if res := gitActConfigure(t, dir, env); res.ExitCode != 0 {
			t.Fatalf("configure %s failed: %s", dir, res.Stderr)
		}
	}

	ready := filepath.Join(tmpDir, "ready")
	release := filepath.Join(tmpDir, "release")
	signalled := filepath.Join(tmpDir, "signalled")
	actScript := fmt.Sprintf(`#!/bin/bash
trap 'touch "%s"; exit 143' TERM
echo $$ > "%s.new" && mv "%s.new" "%s"
while [[ ! -e "%s" ]]; do sleep 0.05; done
exit 37
`, infratest.PosixPath(signalled), infratest.PosixPath(ready), infratest.PosixPath(ready), infratest.PosixPath(ready), infratest.PosixPath(release))
	infratest.WriteStub(t, filepath.Join(tmpDir, "bin"), "act", actScript)

	cmd := exec.Command("git", "act", "-l")
	cmd.Dir = checkout
	cmd.Env = infratest.EnvToSlice(env)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("start git act: %v", err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	defer func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	}()

	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("git act exited before act ran (err=%v)", waitErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("act did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, contender := range []string{checkout, linked} {
		if res := gitActInvoke(t, contender, env, "-l"); res.ExitCode != 75 {
			t.Fatalf("contender %s exit = %d, want 75", contender, res.ExitCode)
		}
	}

	otherRoot := filepath.Join(tmpDir, "other")
	if err := os.MkdirAll(otherRoot, 0o755); err != nil {
		t.Fatalf("mkdir other: %v", err)
	}
	other, otherEnv, _ := gitActFixture(t, otherRoot)
	if res := gitActConfigure(t, other, otherEnv); res.ExitCode != 0 {
		t.Fatalf("configure other failed: %s", res.Stderr)
	}
	if res := gitActInvoke(t, other, otherEnv, "-l"); res.ExitCode != 0 {
		t.Fatalf("other repo git act failed: %s", res.Stderr)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(infratest.ReadText(t, ready)))
	if err != nil {
		t.Fatalf("parse ready pid: %v", err)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatalf("kill pid %d with SIGTERM: %v", pid, err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for signalled git act")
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
	if exitCode != 143 {
		t.Fatalf("wait exit = %d, want 143", exitCode)
	}
	if _, err := os.Stat(signalled); err != nil {
		t.Fatalf("signalled marker missing: %v", err)
	}
	infratest.WriteText(t, release, "")
	if res := gitActInvoke(t, linked, env, "-l"); res.ExitCode != 37 {
		t.Fatalf("post-release git act in linked worktree exit = %d, want 37", res.ExitCode)
	}
}

func TestHeavyActConfigRewritesItsActStateAndRefusesLinks(t *testing.T) {
	infratest.RequireBash(t)
	for _, change := range []string{"policy", "configuration", "state-link"} {
		t.Run(change, func(t *testing.T) {
			tmpDir := t.TempDir()
			checkout, env, _ := gitActFixture(t, tmpDir)
			gitActConfiguredRun(t, checkout, env)

			entries, err := filepath.Glob(filepath.Join(tmpDir, "cache", "act", "servers", "*"))
			if err != nil || len(entries) == 0 {
				t.Fatalf("no act server state directory found: %v, %v", entries, err)
			}
			var state string
			for _, e := range entries {
				if info, statErr := os.Stat(e); statErr == nil && info.IsDir() {
					state = e
					break
				}
			}
			if state == "" {
				t.Fatalf("no directory among %v", entries)
			}

			rendered := infratest.ReadText(t, gitActConfiguration(checkout))
			switch change {
			case "policy":
				infratest.WriteText(t, filepath.Join(state, "empty-policy"), "AMBIENT_NAME=opaque-fixture\n")
			case "configuration":
				infratest.WriteText(t, gitActConfiguration(checkout), "--review-injected-flag\n")
			case "state-link":
				moved := filepath.Join(tmpDir, "moved state")
				if err := os.Rename(state, moved); err != nil {
					t.Fatalf("rename state: %v", err)
				}
				if err := os.Symlink(moved, state); err != nil {
					t.Fatalf("symlink state: %v", err)
				}
			}

			rerun := gitActConfigure(t, checkout, env)
			if change == "state-link" {
				if rerun.ExitCode == 0 {
					t.Fatalf("expected non-zero exit for symlinked state")
				}
				if !strings.Contains(rerun.Stderr, "act state path is symlinked") {
					t.Fatalf("stderr = %q, want substring %q", rerun.Stderr, "act state path is symlinked")
				}
				return
			}
			// The engine owns these files: it writes them whole on every run.
			if rerun.ExitCode != 0 {
				t.Fatalf("rerun configure failed: %s", rerun.Stderr)
			}
			policyBytes, err := os.ReadFile(filepath.Join(state, "empty-policy"))
			if err != nil || len(policyBytes) != 0 {
				t.Fatalf("empty-policy = %q (err=%v), want empty", policyBytes, err)
			}
			if got := infratest.ReadText(t, gitActConfiguration(checkout)); got != rendered {
				t.Fatalf("actrc was not restored to rendered content")
			}
		})
	}
}

func TestHeavyActConfigRefusesActConfigurationBesideItsOwn(t *testing.T) {
	infratest.RequireBash(t)
	// act reads ~/.actrc and ./.actrc too, and their options would reach jobs past any flag.
	checkout, env, _ := gitActFixture(t, t.TempDir())
	for _, ambient := range []string{filepath.Join(env["HOME"], ".actrc"), filepath.Join(checkout, ".actrc")} {
		infratest.WriteText(t, ambient, "# a comment is fine\n")
		if res := gitActConfigure(t, checkout, env); res.ExitCode != 0 {
			t.Fatalf("comment-only %s was rejected: %s", ambient, res.Stderr)
		}
		infratest.WriteText(t, ambient, "--container-options -v /:/host\n")
		refused := gitActConfigure(t, checkout, env)
		if refused.ExitCode == 0 {
			t.Fatalf("expected non-zero exit when %s contains options", ambient)
		}
		if !strings.Contains(refused.Stderr, "must be empty or comments only") {
			t.Fatalf("stderr = %q, want substring %q", refused.Stderr, "must be empty or comments only")
		}
		if err := os.Remove(ambient); err != nil {
			t.Fatalf("remove %s: %v", ambient, err)
		}
	}
}

func TestHeavyActConfigDoesNotMaskGitErrors(t *testing.T) {
	infratest.RequireBash(t)
	cases := []struct {
		failedCommand string
		reported      string
	}{
		{"--show-toplevel", "not inside a Git worktree"},
		{"--git-common-dir", "injected git failure: --git-common-dir"},
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.failedCommand, func(t *testing.T) {
			tmpDir := t.TempDir()
			checkout, env, _ := gitActFixture(t, tmpDir)
			gitShim := fmt.Sprintf(`#!/bin/bash
if [[ "$*" == *%s* ]]; then
  printf 'injected git failure: %%s\n' %s >&2
  exit 93
fi
exec %s "$@"
`, infratest.ShellQuote(tc.failedCommand), infratest.ShellQuote(tc.failedCommand), infratest.ShellQuote(realGit))
			infratest.WriteStub(t, filepath.Join(tmpDir, "bin"), "git", gitShim)

			res := gitActConfigure(t, checkout, env)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for %s", tc.failedCommand)
			}
			if !strings.Contains(res.Stderr, tc.reported) {
				t.Fatalf("stderr = %q, want substring %q", res.Stderr, tc.reported)
			}
			if _, err := os.Stat(gitActConfiguration(checkout)); !os.IsNotExist(err) {
				t.Fatalf("actrc should not exist on git failure")
			}
		})
	}
}

func TestHeavyActConfigMountsEveryFamilyAtItsOwnPath(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	cacheNames := []string{"cache-root", "cache with spaces", "cache's directory"}

	for _, cacheName := range cacheNames {
		t.Run(cacheName, func(t *testing.T) {
			tmpDir := t.TempDir()
			checkout, env, _ := gitActFixture(t, tmpDir)
			cacheRoot := filepath.Join(tmpDir, cacheName)
			env["KEROACK_CACHE_ROOT"] = infratest.PosixPath(cacheRoot)
			downloads := filepath.Join(tmpDir, "downloads "+cacheName)
			env["KEROACK_DOWNLOAD_CACHE"] = infratest.PosixPath(downloads)

			arguments := gitActConfiguredRun(t, checkout, env)

			runner, catalog := gitActRuntimeKeys(t)
			root := infratest.PosixPath(cacheRoot)
			downloadsPosix := infratest.PosixPath(downloads)
			cargo := infratest.PosixPath(filepath.Join(env["XDG_STATE_HOME"], "keroack", "infra", "user-data", "cargo"))
			families := map[string]bool{
				downloadsPosix: true,
				root + "/uv":   true,
				root + "/pub":  true,
				root + "/pre-commit/runtimes/" + runner + "/" + catalog: true,
				root + "/ruff":      true,
				root + "/generated": true,
				cargo:               true,
				root + "/sccache":   true,
				root + "/go-mod":    true,
				root + "/go-build":  true,
				root + "/gradle":    true,
				root + "/npm":       true,
				root + "/toolchains/" + runner + "/" + catalog: true,
			}

			given := gitActMounts(t, arguments)
			// Each family at the host's own path, so recorded paths stay valid on both sides.
			singleColonSources := map[string]bool{}
			for _, mount := range given {
				if strings.Count(mount, ":") == 1 {
					src, dst, _ := strings.Cut(mount, ":")
					singleColonSources[src] = true
					if families[src] && dst != src {
						t.Fatalf("family mount target %q != source %q", dst, src)
					}
				}
			}
			for family := range families {
				if !singleColonSources[family] {
					t.Fatalf("missing family mount %q in %v", family, given)
				}
			}
			for _, wantMount := range []string{
				root + "/act/apt-lists/" + runner + ":/var/lib/apt/lists",
				root + "/act/apt-sandbox.conf:/etc/apt/apt.conf.d/99keroack-cache:ro",
				"/tmp/keroack-docker-config",
			} {
				if !slices.Contains(given, wantMount) {
					t.Fatalf("missing mount %q in %v", wantMount, given)
				}
			}

			variables := gitActJobVariables(arguments)
			wantVars := map[string]string{
				"UV_CACHE_DIR":           root + "/uv",
				"PRE_COMMIT_HOME":        root + "/pre-commit/runtimes/" + runner + "/" + catalog,
				"XDG_DATA_HOME":          root + "/toolchains/" + runner + "/" + catalog + "/data-versioned",
				"XDG_STATE_HOME":         root + "/toolchains/" + runner + "/" + catalog + "/state",
				"GOCACHE":                root + "/go-build",
				"CARGO_HOME":             cargo,
				"KEROACK_DOWNLOAD_CACHE": downloadsPosix,
				"SCCACHE_SERVER_UDS":     "/tmp/keroack-sccache.sock",
				"UV_PROJECT_ENVIRONMENT": "/tmp/keroack-uv-project",
				"UV_LINK_MODE":           "copy",
				"PYTHONPYCACHEPREFIX":    root + "/generated/python-bytecode",
			}
			for k, want := range wantVars {
				if got := variables[k]; got != want {
					t.Fatalf("var %s = %q, want %q", k, got, want)
				}
			}
			if _, exists := variables["KEROACK_CARGO_HOME"]; exists {
				t.Fatalf("unexpected KEROACK_CARGO_HOME in %v", variables)
			}
			// mypy keys its cache by module name alone, so each checkout keeps its own.
			if _, exists := variables["MYPY_CACHE_DIR"]; exists {
				t.Fatalf("unexpected MYPY_CACHE_DIR in %v", variables)
			}

			wantSandbox := "APT::Sandbox::User \"root\";\n" +
				fmt.Sprintf("Dir::Cache::Archives \"%s/apt-archives/\";\n", downloadsPosix) +
				"Binary::apt::APT::Keep-Downloaded-Packages \"true\";\n"
			if got := infratest.ReadText(t, filepath.Join(cacheRoot, "act", "apt-sandbox.conf")); got != wantSandbox {
				t.Fatalf("apt-sandbox.conf = %q, want %q", got, wantSandbox)
			}
			if info, err := os.Stat(filepath.Join(downloads, "apt-archives", "partial")); err != nil || !info.IsDir() {
				t.Fatalf("downloads/apt-archives/partial missing: %v", err)
			}
			for family := range families {
				if info, err := os.Stat(family); err != nil || !info.IsDir() {
					t.Fatalf("family dir %q missing: %v", family, err)
				}
			}
		})
	}
}

func TestHeavyActConfigOfflineJobsHaveNoNetworkAndToolsOffline(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	for _, how := range []string{"flag", "configuration", "online"} {
		t.Run(how, func(t *testing.T) {
			checkout, env, _ := gitActFixture(t, t.TempDir())
			if how == "configuration" {
				env["KEROACK_CACHE_OFFLINE"] = "true"
			}
			var extraArgs []string
			if how == "flag" {
				extraArgs = []string{"--offline"}
			}
			arguments := gitActConfiguredRun(t, checkout, env, extraArgs...)
			variables := gitActJobVariables(arguments)
			if how == "online" {
				if slices.Contains(arguments, "--network") {
					t.Fatalf("online run should not pass --network: %v", arguments)
				}
				if slices.Contains(arguments, "--action-offline-mode") {
					t.Fatalf("online run should not pass --action-offline-mode: %v", arguments)
				}
				if _, exists := variables["UV_OFFLINE"]; exists {
					t.Fatalf("online run should not set UV_OFFLINE")
				}
				if _, exists := variables["KEROACK_OFFLINE"]; exists {
					t.Fatalf("online run should not set KEROACK_OFFLINE")
				}
				return
			}
			if got := gitActFlags(arguments, "--network"); !slices.Equal(got, []string{"none"}) {
				t.Fatalf("--network = %v, want [none]", got)
			}
			if !slices.Contains(arguments, "--action-offline-mode") {
				t.Fatalf("missing --action-offline-mode in %v", arguments)
			}
			for k, want := range map[string]string{
				"UV_OFFLINE":        "1",
				"CARGO_NET_OFFLINE": "true",
				"GOPROXY":           "off",
				"KEROACK_OFFLINE":   "1",
			} {
				if got := variables[k]; got != want {
					t.Fatalf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

func TestHeavyActConfigMountsTheObjectStoresACheckoutBorrows(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	tmpDir := t.TempDir()
	checkout, env, _ := gitActFixture(t, tmpDir)
	upstream := filepath.Join(tmpDir, "main checkout")
	infratest.InitGitRepo(t, upstream, map[string]string{"tracked.txt": "one\n"})
	further := filepath.Join(tmpDir, "further store")
	infratest.InitGitRepo(t, further, map[string]string{"tracked.txt": "one\n"})

	infratest.WriteText(t, filepath.Join(upstream, ".git", "objects", "info", "alternates"),
		infratest.PosixPath(filepath.Join(further, ".git", "objects"))+"\n")
	infratest.WriteText(t, filepath.Join(checkout, ".git", "objects", "info", "alternates"),
		infratest.PosixPath(filepath.Join(upstream, ".git", "objects"))+"\n")

	given := gitActMounts(t, gitActConfiguredRun(t, checkout, env))
	for _, store := range []string{filepath.Join(upstream, ".git", "objects"), filepath.Join(further, ".git", "objects")} {
		p := infratest.PosixPath(store)
		want := p + ":" + p + ":ro"
		if !slices.Contains(given, want) {
			t.Fatalf("missing borrowed store mount %q in %v", want, given)
		}
	}
}

func TestHeavyActConfigGivesALinkedWorktreeItsRepositoryGitDirectory(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	tmpDir := t.TempDir()
	checkout, env, _ := gitActFixture(t, tmpDir)
	linked := filepath.Join(tmpDir, "linked checkout")
	infratest.Git(t, checkout, "worktree", "add", "-q", "--detach", infratest.PosixPath(linked))
	own := strings.TrimSpace(infratest.Git(t, linked, "rev-parse", "--path-format=absolute", "--git-dir").Stdout)

	store := filepath.Join(tmpDir, "submodule store")
	infratest.InitGitRepo(t, store, map[string]string{"tracked.txt": "one\n"})
	infratest.WriteText(t, filepath.Join(own, "modules", "lib", "objects", "info", "alternates"),
		infratest.PosixPath(filepath.Join(store, ".git", "objects"))+"\n")

	arguments := gitActConfiguredRun(t, linked, env)
	given := gitActMounts(t, arguments)

	common := infratest.PosixPath(filepath.Join(checkout, ".git"))
	borrowed := infratest.PosixPath(filepath.Join(store, ".git", "objects"))
	if !slices.Contains(given, common+":"+common) {
		t.Fatalf("missing common git dir mount %q in %v", common+":"+common, given)
	}
	hostDirs := strings.Split(gitActJobVariables(arguments)["KEROACK_HOST_DIRECTORIES"], ":")
	if !slices.Contains(hostDirs, common) {
		t.Fatalf("KEROACK_HOST_DIRECTORIES %v missing %q", hostDirs, common)
	}
	if !slices.Contains(given, borrowed+":"+borrowed+":ro") {
		t.Fatalf("missing borrowed submodule mount %q in %v", borrowed+":"+borrowed+":ro", given)
	}
	if status := infratest.Git(t, linked, "status", "--porcelain").Stdout; status != "" {
		t.Fatalf("linked worktree status not clean: %q", status)
	}
}

func TestHeavyActConfigKeepsOneCacheServerPerRepositoryAcrossEdits(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	tmpDir := t.TempDir()
	checkout, env, _ := gitActFixture(t, tmpDir)

	server := func(dir string, vars map[string]string) string {
		return gitActFlags(gitActConfiguredRun(t, dir, vars), "--cache-server-path")[0]
	}

	first := server(checkout, env)
	infratest.WriteText(t, filepath.Join(checkout, "tracked.txt"), "edited\n")
	infratest.WriteText(t, filepath.Join(checkout, "untracked.txt"), "new\n")
	if got := server(checkout, env); got != first {
		t.Fatalf("server path changed after dirty edit: %q != %q", got, first)
	}
	infratest.Git(t, checkout, "commit", "-qam", "edit")
	if got := server(checkout, env); got != first {
		t.Fatalf("server path changed after commit: %q != %q", got, first)
	}
	state := filepath.Dir(first)
	wantRepo := infratest.PosixPath(filepath.Join(checkout, ".git"))
	if got := strings.TrimSpace(infratest.ReadText(t, filepath.Join(state, "repository"))); got != wantRepo {
		t.Fatalf("state/repository = %q, want %q", got, wantRepo)
	}

	// A linked worktree is the same repository; another repository has its own server.
	linked := filepath.Join(tmpDir, "linked checkout")
	infratest.Git(t, checkout, "worktree", "add", "-q", "--detach", infratest.PosixPath(linked))
	if got := server(linked, env); got != first {
		t.Fatalf("linked worktree server = %q, want %q", got, first)
	}
	otherRoot := filepath.Join(tmpDir, "other repository")
	if err := os.MkdirAll(otherRoot, 0o755); err != nil {
		t.Fatalf("mkdir other: %v", err)
	}
	other, otherEnv, _ := gitActFixture(t, otherRoot)
	otherEnv["KEROACK_CACHE_ROOT"] = env["KEROACK_CACHE_ROOT"]
	if got := server(other, otherEnv); got == first {
		t.Fatalf("other repository reused cache server %q", first)
	}
}

func TestHeavyActConfigRefusesCacheStorageInsideTheCheckout(t *testing.T) {
	infratest.RequireBash(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())
	for _, inside := range []string{filepath.Join(checkout, "cache"), filepath.Join(checkout, ".git", "cache")} {
		res := gitActConfigure(t, checkout, infratest.MergeEnv(env, map[string]string{
			"KEROACK_CACHE_ROOT": infratest.PosixPath(inside),
		}))
		if res.ExitCode == 0 {
			t.Fatalf("expected non-zero exit for cache root %s", inside)
		}
		if !strings.Contains(res.Stderr, "overlaps the checkout or its Git metadata") {
			t.Fatalf("stderr = %q, want substring %q", res.Stderr, "overlaps the checkout or its Git metadata")
		}
		if _, err := os.Stat(gitActConfiguration(checkout)); !os.IsNotExist(err) {
			t.Fatalf("actrc should not exist when cache overlaps checkout")
		}
	}
}

func TestHeavyActConfigSharesFamiliesAcrossRepositoriesAndKeysRuntimes(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	tmpDir := t.TempDir()
	first, env, _ := gitActFixture(t, tmpDir)
	secondRoot := filepath.Join(tmpDir, "second")
	if err := os.MkdirAll(secondRoot, 0o755); err != nil {
		t.Fatalf("mkdir second: %v", err)
	}
	second, secondEnv, _ := gitActFixture(t, secondRoot)
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "KEROACK_CACHE_ROOT"} {
		secondEnv[name] = env[name]
	}
	shared := []string{"UV_CACHE_DIR", "PUB_CACHE", "CARGO_HOME", "PRE_COMMIT_HOME", "XDG_DATA_HOME", "GOCACHE"}
	firstVars := gitActJobVariables(gitActConfiguredRun(t, first, env))
	secondVars := gitActJobVariables(gitActConfiguredRun(t, second, secondEnv))
	for _, name := range shared {
		if firstVars[name] != secondVars[name] {
			t.Fatalf("shared var %s differs: %q vs %q", name, firstVars[name], secondVars[name])
		}
	}
}

func TestHeavyActConfigPreinstallsAptPrerequisitesOncePerPackageSet(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)

	cases := []struct {
		name    string
		project string
		tool    string
	}{
		{name: "bare", project: "", tool: ""},
		{name: "macos", project: "macos", tool: ""},
		{name: "macos-cloud-init", project: "macos", tool: "cloud-init"},
		{name: "infra-strace", project: "infra", tool: "strace"},
		{name: "cluster-cloud-init", project: "cluster", tool: "cloud-init"},
	}

	tagRe := regexp.MustCompile(`as (keroack\.invalid/act-prerequisites:[0-9a-f]{32})\n`)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			checkout, env, calls := gitActPrerequisitesFixture(t, tmpDir, 0)
			env["DOCKER_DEFAULT_PLATFORM"] = "linux/arm64"

			if tc.project == "macos" {
				gitActPrepareApplicationConsumer(t, checkout, "dart-tui", "macos")
				infratest.WriteText(t, filepath.Join(checkout, "test", "example_test.dart"), "void main() {}\n")
				if tc.tool != "" {
					infratest.WriteText(t, filepath.Join(checkout, "engine", "go.mod"), "module example.com/engine\n")
					marker := filepath.Join(checkout, ".keroack", "project.toml")
					infratest.WriteText(t, marker,
						infratest.ReadText(t, marker)+
							"\n[components.engine]\npath = \"engine\"\nmodes = [\"heavy\"]\n"+
							fmt.Sprintf("[components.engine.tools]\nheavy-linux = %q\n", tc.tool))
				}
				infratest.Git(t, checkout, "add", "-A")
				infratest.Git(t, checkout, "commit", "-qm", "track a macOS-only test")
				planScript := filepath.Join(checkout, "third_party", "keroack", "infra", "provision", "packages.sh")
				native := infratest.TryCmd(t, infratest.CmdOptions{
					Dir:     checkout,
					FullEnv: env,
					Timeout: 120 * time.Second,
				}, "bash", planScript, "project", "plan", "--root", ".", "--execution", "host", "--host", "macos")
				if native.ExitCode != 0 {
					t.Fatalf("native macos plan failed: %s", native.Stderr)
				}
				var planDoc struct {
					Lanes []struct {
						ID    string `json:"id"`
						Tests any    `json:"tests"`
					} `json:"lanes"`
				}
				if err := json.Unmarshal([]byte(native.Stdout), &planDoc); err != nil {
					t.Fatalf("decode native plan: %v", err)
				}
				foundMac := false
				for _, lane := range planDoc.Lanes {
					if lane.ID == "verify-macos" && lane.Tests != nil {
						if slice, ok := lane.Tests.([]any); !ok || len(slice) > 0 {
							foundMac = true
						}
					}
				}
				if !foundMac {
					t.Fatalf("expected verify-macos lane with tests in %s", native.Stdout)
				}
				ci := infratest.TryCmd(t, infratest.CmdOptions{
					Dir:     checkout,
					FullEnv: env,
					Timeout: 120 * time.Second,
				}, "bash", planScript, "project", "plan", "--root", ".", "--execution", "act", "--host", "linux")
				if ci.ExitCode != 1 {
					t.Fatalf("ci plan exit = %d, want 1", ci.ExitCode)
				}
				if !strings.Contains(ci.Stderr, "holds tests and no lane runs them") {
					t.Fatalf("ci stderr = %q, want substring %q", ci.Stderr, "holds tests and no lane runs them")
				}
			} else if tc.tool != "" {
				starter := "go-module"
				toolchain := "go"
				if tc.project == "infra" {
					starter = "python-library"
					toolchain = "python"
				}
				gitActPrepareApplicationConsumer(t, checkout, starter, "linux")
				hostTool := "strace"
				if tc.tool == "strace" {
					hostTool = "cloud-init"
				}
				infratest.WriteText(t, filepath.Join(checkout, ".keroack", "project.toml"),
					fmt.Sprintf("[project]\nschema = 1\nname = %q\nmodes = [\"heavy\", \"host\"]\n[project.tools]\nheavy-linux = %q\nhost = %q\n",
						tc.project, tc.tool, hostTool))
				infratest.Git(t, checkout, "add", ".keroack/project.toml")
				infratest.Git(t, checkout, "commit", "-qm", "declare the Linux witness")
				plan := gitActPlanned(t, checkout, env)
				var matchingLanes []string
				for _, item := range plan["lanes"].([]any) {
					lane := item.(map[string]any)
					if caps, ok := lane["capabilities"].([]any); ok {
						for _, c := range caps {
							if c == tc.tool {
								matchingLanes = append(matchingLanes, lane["id"].(string))
								break
							}
						}
					}
				}
				if !slices.Equal(matchingLanes, []string{"test-" + toolchain + "-heavy"}) {
					t.Fatalf("lanes with %q = %v, want [test-%s-heavy]", tc.tool, matchingLanes, toolchain)
				}
			}

			infratest.WriteText(t, filepath.Join(tmpDir, "built"), "stale\n")
			doctorArgs := []string{gitActEngineScript(t), "act", "doctor", "--root", "."}
			offline := gitActConfigure(t, checkout, env, "--offline")
			miss := infratest.TryCmd(t, infratest.CmdOptions{
				Dir:     checkout,
				FullEnv: env,
				Timeout: 120 * time.Second,
			}, "bash", doctorArgs...)
			if offline.ExitCode != 0 {
				t.Fatalf("offline configure failed: %s (doctor: %s)", offline.Stderr, miss.Stderr)
			}
			if res := gitActInvoke(t, checkout, env, "-l"); res.ExitCode != 0 {
				t.Fatalf("offline git act -l failed: %s", res.Stderr)
			}
			if got := gitActPlatform(t, gitActSeen(t, env)); got != gitActBaseImage(t) {
				t.Fatalf("offline platform = %q, want base image %q", got, gitActBaseImage(t))
			}
			if _, err := os.Stat(filepath.Join(tmpDir, "install.sh")); !os.IsNotExist(err) {
				t.Fatalf("install.sh should not be created during offline run")
			}

			first := gitActConfigure(t, checkout, env)
			if first.ExitCode != 0 {
				t.Fatalf("online configure failed: %s", first.Stderr)
			}
			tagMatch := tagRe.FindStringSubmatch(first.Stderr)
			if tagMatch == nil {
				t.Fatalf("prerequisites tag not found in stderr:\n%s", first.Stderr)
			}
			tag := tagMatch[1]
			if miss.ExitCode != 1 {
				t.Fatalf("miss doctor exit = %d, want 1", miss.ExitCode)
			}
			wantMiss := fmt.Sprintf("offline: missing the prerequisites image %s\n", tag)
			if !strings.Contains(miss.Stdout, wantMiss) {
				t.Fatalf("miss stdout = %q, want substring %q", miss.Stdout, wantMiss)
			}
			if res := gitActInvoke(t, checkout, env, "-l"); res.ExitCode != 0 {
				t.Fatalf("online git act -l failed: %s", res.Stderr)
			}
			if got := gitActPlatform(t, gitActSeen(t, env)); got != tag {
				t.Fatalf("platform = %q, want %q", got, tag)
			}

			callLines := strings.Split(strings.TrimRight(infratest.ReadText(t, calls), "\n"), "\n")
			var buildLine string
			for _, line := range callLines {
				if strings.HasPrefix(line, "build") {
					buildLine = line
					break
				}
			}
			if buildLine == "" {
				t.Fatalf("no docker build call recorded in %v", callLines)
			}
			for _, wantSub := range []string{
				"--target system",
				"--label io.keroack.cache.family=act",
				"--build-context lists=",
				"/apt-archives -t",
				"--platform linux/amd64",
			} {
				if !strings.Contains(buildLine, wantSub) {
					t.Fatalf("build call %q missing %q", buildLine, wantSub)
				}
			}

			script := infratest.ReadText(t, filepath.Join(tmpDir, "install.sh"))
			var nobleLine string
			for line := range strings.SplitSeq(script, "\n") {
				if strings.HasPrefix(line, "  noble)") {
					nobleLine = line
					break
				}
			}
			if nobleLine == "" {
				t.Fatalf("missing noble case in install.sh:\n%s", script)
			}
			for _, pkg := range []string{"libgtk-3-0t64", "libnss3", "clang", "ninja-build", "rsync", "libicu74"} {
				if !strings.Contains(" "+nobleLine+" ", " "+pkg+" ") {
					t.Fatalf("noble line %q missing package %q", nobleLine, pkg)
				}
			}
			dockerfile := infratest.ReadText(t, filepath.Join(tmpDir, "Dockerfile"))
			if strings.Contains(script, "strace") || strings.Contains(script, "cloud-init") {
				t.Fatal("a lane-only package invalidates the shared apt layer")
			}
			witness := script
			wantWitness := map[string]bool{}
			steps := strings.Split(dockerfile, "\nRUN ")
			if tc.tool != "" {
				wantWitness[tc.tool] = true
				if len(steps) != 3 || !strings.Contains(steps[2], "apt_get install") || !strings.Contains(steps[2], "set -- ") {
					t.Fatal("a selected package requires its own apt layer after the shared install")
				}
				witness = steps[2]
				if !strings.Contains(witness, "<<'KEROACK_APT' bash\n") || !strings.HasSuffix(witness, "\nKEROACK_APT\n") {
					t.Fatal("the selected install must run inside a complete, quoted Bash heredoc")
				}
			} else if len(steps) != 2 {
				t.Fatal("a common-only image should run one apt install")
			}
			for line := range strings.SplitSeq(witness, "\n") {
				if strings.Contains(line, "set -- ") {
					gotWitness := map[string]bool{}
					for _, word := range strings.Fields(line) {
						if word == "strace" || word == "cloud-init" {
							gotWitness[word] = true
						}
					}
					if !maps.Equal(gotWitness, wantWitness) {
						t.Fatalf("line %q witnesses = %v, want %v", line, gotWitness, wantWitness)
					}
				}
			}
			if !strings.Contains(script, "# shellcheck shell=bash") {
				t.Fatalf("install.sh missing shellcheck header")
			}
			if !strings.Contains(script, "apt_get install -y -qq --no-install-recommends") {
				t.Fatalf("install.sh missing apt_get install invocation")
			}
			if strings.Contains(script, "docker-ce") {
				t.Fatalf("install.sh must not include docker-ce")
			}

			wantHeader := fmt.Sprintf("# syntax=%s\nFROM %s AS system\n",
				gitActCatalogImage(t, "dockerfile-frontend-image-linux-x64"), gitActBaseImage(t))
			if !strings.HasPrefix(dockerfile, wantHeader) {
				t.Fatalf("Dockerfile header mismatch:\ngot:\n%s\nwant prefix:\n%s", dockerfile, wantHeader)
			}
			for _, step := range steps[1:] {
				for _, mount := range []string{"from=lists,target=/var/lib/apt/lists,rw", "from=archives,target=/var/cache/apt/archives,rw"} {
					if !strings.Contains(step, "--mount=type=bind,"+mount) {
						t.Fatalf("apt layer missing mount %q:\n%s", mount, step)
					}
				}
			}

			selected := infratest.MergeEnv(env, map[string]string{
				"KEROACK_TRIGGER": "candidate",
				"KEROACK_BASE":    "HEAD",
				"KEROACK_LANE":    "quality",
			})
			if got := gitActPlatform(t, gitActConfiguredRun(t, checkout, selected, "--offline")); got != tag {
				t.Fatalf("cached offline platform = %q, want %q", got, tag)
			}
			ready := infratest.TryCmd(t, infratest.CmdOptions{
				Dir:     checkout,
				FullEnv: selected,
				Timeout: 120 * time.Second,
			}, "bash", doctorArgs...)
			wantReady := fmt.Sprintf("offline: ok the prerequisites image %s\n", tag)
			if !strings.Contains(ready.Stdout, wantReady) {
				t.Fatalf("ready doctor stdout = %q, want substring %q", ready.Stdout, wantReady)
			}
			builds := strings.Split(strings.TrimRight(infratest.ReadText(t, calls), "\n"), "\n")
			buildCount := 0
			for _, line := range builds {
				if strings.HasPrefix(line, "build") {
					buildCount++
				}
			}
			if buildCount != 1 {
				t.Fatalf("expected 1 docker build call, got %d (%v)", buildCount, builds)
			}

			if tc.project == "macos" && tc.tool == "" {
				marker := filepath.Join(checkout, ".keroack", "project.toml")
				infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[project.tools]\nheavy-linux = \"strace\"\n")
				refused := gitActConfigure(t, checkout, env)
				refusedDoctor := infratest.TryCmd(t, infratest.CmdOptions{
					Dir:     checkout,
					FullEnv: env,
					Timeout: 120 * time.Second,
				}, "bash", doctorArgs...)
				for _, res := range []infratest.CmdResult{refused, refusedDoctor} {
					if res.ExitCode != 1 {
						t.Fatalf("expected exit 1 for unused heavy-linux tool key, got %d", res.ExitCode)
					}
					if !strings.Contains(res.Stderr, `tools key "heavy-linux"`) {
						t.Fatalf("stderr = %q, want substring %q", res.Stderr, `tools key "heavy-linux"`)
					}
				}
				afterBuilds := strings.Split(strings.TrimRight(infratest.ReadText(t, calls), "\n"), "\n")
				if !slices.Equal(afterBuilds, builds) {
					t.Fatalf("docker calls changed after rejected tool key: %v vs %v", afterBuilds, builds)
				}
			}
		})
	}
}

func TestHeavyActConfigRunsOnTheRunnerImageWhenPrerequisitesFailOrAreDeclined(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, calls := gitActPrerequisitesFixture(t, t.TempDir(), 7)

	failed := gitActConfigure(t, checkout, env)
	if failed.ExitCode != 0 {
		t.Fatalf("configure should fall back cleanly, got exit %d: %s", failed.ExitCode, failed.Stderr)
	}
	if !strings.Contains(failed.Stderr, "the prerequisites image could not be built") {
		t.Fatalf("stderr = %q, want fallback warning", failed.Stderr)
	}
	if res := gitActInvoke(t, checkout, env, "-l"); res.ExitCode != 0 {
		t.Fatalf("git act -l failed: %s", res.Stderr)
	}
	if got := gitActPlatform(t, gitActSeen(t, env)); got != gitActBaseImage(t) {
		t.Fatalf("fallback platform = %q, want %q", got, gitActBaseImage(t))
	}
	if err := os.Remove(calls); err != nil {
		t.Fatalf("remove calls: %v", err)
	}

	declined := infratest.MergeEnv(env, map[string]string{"KEROACK_ACT_PREREQUISITES_IMAGE": "0"})
	if got := gitActPlatform(t, gitActConfiguredRun(t, checkout, declined)); got != gitActBaseImage(t) {
		t.Fatalf("declined platform = %q, want %q", got, gitActBaseImage(t))
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("docker should not be invoked when prerequisites image is declined")
	}
}

func TestHeavyAPlansActCommandsRunTheCommittedStubInAnyClone(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())
	gitActPrepareApplicationConsumer(t, checkout, "dart-tui", "linux")

	stub := filepath.Join(checkout, ".github", "workflows", "quality.yaml")
	before, err := os.ReadFile(stub)
	if err != nil {
		t.Fatalf("read stub: %v", err)
	}
	plan := gitActPlanned(t, checkout, env)
	commands := plan["commands"].(map[string]any)
	var lane map[string]any
	for _, item := range plan["lanes"].([]any) {
		entry := item.(map[string]any)
		if entry["job"] == "lane" {
			lane = entry
			break
		}
	}
	if lane == nil {
		t.Fatalf("no lane entry with job == 'lane' in plan %v", plan)
	}
	laneID := lane["id"].(string)

	type runCase struct {
		command string
		job     string
	}
	for _, rc := range []runCase{
		{command: commands["ci"].(string), job: ""},
		{command: lane["run"].(string), job: "lane"},
	} {
		_ = os.Remove(gitActConfiguration(checkout))
		infratest.TryGit(t, checkout, "config", "--unset-all", "alias.act")

		res := infratest.TryCmd(t, infratest.CmdOptions{
			Dir:     checkout,
			FullEnv: infratest.MergeEnv(env, map[string]string{"KEROACK_TRIGGER": "landing"}),
			Timeout: 120 * time.Second,
		}, "bash", "-c", rc.command)
		if res.ExitCode != 0 {
			t.Fatalf("plan command %q failed (exit %d):\nstdout:\n%s\nstderr:\n%s",
				rc.command, res.ExitCode, res.Stdout, res.Stderr)
		}
		arguments := gitActSeen(t, env)
		if !slices.Contains(arguments, "workflow_dispatch") {
			t.Fatalf("missing workflow_dispatch in %v", arguments)
		}
		if !slices.Contains(arguments, "--json") {
			t.Fatalf("missing --json in %v", arguments)
		}
		if got := gitActFlags(arguments, "-W"); !slices.Equal(got, []string{".github/workflows/quality.yaml"}) {
			t.Fatalf("-W = %v, want [.github/workflows/quality.yaml]", got)
		}
		if got := gitActJobVariables(arguments)["KEROACK_TRIGGER"]; got != "landing" {
			t.Fatalf("KEROACK_TRIGGER = %q, want landing", got)
		}
		if rc.job != "" {
			if got := gitActFlags(arguments, "--job"); !slices.Equal(got, []string{"lane"}) {
				t.Fatalf("--job = %v, want [lane]", got)
			}
			if got := gitActFlags(arguments, "--matrix"); !slices.Equal(got, []string{"id:" + laneID}) {
				t.Fatalf("--matrix = %v, want [id:%s]", got, laneID)
			}
			// The plan keeps the lane whatever the run's trigger selects; the command's own
			// --env comes after the configuration's, as act takes the last.
			envFlags := gitActFlags(arguments, "--env")
			if len(envFlags) == 0 || envFlags[len(envFlags)-1] != "KEROACK_LANE="+laneID {
				t.Fatalf("last --env = %v, want KEROACK_LANE=%s", envFlags, laneID)
			}
		} else if slices.Contains(arguments, "--job") {
			t.Fatalf("full CI command should not pass --job: %v", arguments)
		}
	}

	after, err := os.ReadFile(stub)
	if err != nil {
		t.Fatalf("re-read stub: %v", err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("committed quality.yaml stub was modified")
	}
}

func TestHeavyActRunsOneJobAfterTheDependencyItNeeds(t *testing.T) {
	// act `--job <name>` runs that job's needs dependency first and skips unrelated sibling jobs.
	tmpDir := t.TempDir()
	shapedJobs := map[string]map[string]any{}
	for _, spec := range []struct{ name, needs string }{
		{"plan", ""},
		{"lane", "plan"},
		{"host-lane", "plan"},
	} {
		job := map[string]any{
			"runs-on": "ubuntu-24.04",
			"steps":   []map[string]any{{"run": "echo " + spec.name}},
		}
		if spec.needs != "" {
			job["needs"] = spec.needs
		}
		shapedJobs[spec.name] = job
	}
	shaped := map[string]any{"on": "workflow_dispatch", "jobs": shapedJobs}
	yamlBytes, err := yaml.Marshal(shaped)
	if err != nil {
		t.Fatalf("marshal workflow yaml: %v", err)
	}
	checkout := filepath.Join(tmpDir, "checkout")
	infratest.InitGitRepo(t, checkout, map[string]string{".github/workflows/q.yaml": string(yamlBytes)})

	home := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	env := infratest.OutsideTheRun(infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ())))
	gitActIsolate(env, home)
	for name := range env {
		if strings.HasPrefix(name, "DOCKER_") ||
			strings.HasPrefix(name, "GH_") ||
			strings.HasPrefix(name, "RUNNER_") ||
			name == "CI" || name == "BASH_ENV" || name == "ENV" {
			delete(env, name)
		}
	}
	env["HOME"] = home
	env["XDG_CACHE_HOME"] = filepath.Join(home, "cache")
	if runtime.GOOS == "windows" {
		env["USERPROFILE"] = home
		env["APPDATA"] = filepath.Join(home, "appdata")
		env["LOCALAPPDATA"] = filepath.Join(home, "localappdata")
	}
	// Disable act's background version notice request so dry-run stays offline on online hosts too.
	env["ACT_DISABLE_VERSION_CHECK"] = "1"

	emptyPolicy := filepath.Join(tmpDir, "empty-policy")
	infratest.WriteFile(t, emptyPolicy, nil, 0o644)

	actBin, err := exec.LookPath("act")
	if err != nil || actBin == "" {
		t.Fatalf("act is not provisioned: %v", err)
	}

	succeededRe := regexp.MustCompile(`\[q\.yaml/([a-z-]+)\] .*Job succeeded`)
	for _, pair := range []struct{ job, other string }{
		{"lane", "host-lane"},
		{"host-lane", "lane"},
	} {
		res := infratest.TryCmd(t, infratest.CmdOptions{
			Dir:     checkout,
			FullEnv: env,
			Timeout: 60 * time.Second,
		}, actBin,
			"-n",
			"workflow_dispatch",
			"-W", ".github/workflows/q.yaml",
			"--job", pair.job,
			"-P", "ubuntu-24.04=-self-hosted",
			// In a --network none lane, act's default outbound-IP probe yields <nil> and fails
			// starting its cache server; disable it and keep daemon, actions, and files inert.
			"--no-cache-server",
			"--action-offline-mode",
			"--container-daemon-socket", "-",
			"--action-cache-path", filepath.Join(home, "actions"),
			"--env-file", emptyPolicy,
			"--secret-file", emptyPolicy,
			"--var-file", emptyPolicy,
			"--input-file", emptyPolicy,
			"--secret", "GITHUB_TOKEN=",
		)
		combined := res.Stdout + res.Stderr
		matches := succeededRe.FindAllStringSubmatch(combined, -1)
		ran := make([]string, 0, len(matches))
		for _, m := range matches {
			ran = append(ran, m[1])
		}
		if res.ExitCode != 0 || !slices.Equal(ran, []string{"plan", pair.job}) {
			t.Fatalf("exit=%d ran=%v, want exit=0 ran=[plan %s]\noutput:\n%s", res.ExitCode, ran, pair.job, combined)
		}
		if slices.Contains(ran, pair.other) {
			t.Fatalf("unexpected sibling job %q ran in %v", pair.other, ran)
		}
	}
}

func TestHeavyActConfigGivesJobsAPrivateDirectoryTheirDockerDaemonSees(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	checkout, env, _ := gitActFixture(t, t.TempDir())

	arguments := gitActConfiguredRun(t, checkout, env)
	shared := gitActJobVariables(arguments)["KEROACK_DOCKER_TMP"]
	wantParent := fmt.Sprintf("/tmp/kdt-%d", os.Getuid())
	if filepath.Dir(shared) != wantParent {
		t.Fatalf("KEROACK_DOCKER_TMP parent = %q, want %q", filepath.Dir(shared), wantParent)
	}
	if len(shared) > 32 {
		t.Fatalf("len(KEROACK_DOCKER_TMP) = %d (%q), want <= 32", len(shared), shared)
	}
	if !slices.Contains(gitActMounts(t, arguments), shared+":"+shared) {
		t.Fatalf("missing mount %q in %v", shared+":"+shared, gitActMounts(t, arguments))
	}
	for _, dir := range []string{filepath.Dir(shared), shared} {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatalf("lstat %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s must not be a symlink", dir)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %04o, want 0700", dir, info.Mode().Perm())
		}
	}
}

func TestHeavyActConfigMapsCanonicalSubmoduleRefreshesPinRejectsDefectsAndWithholdsSecrets(t *testing.T) {
	infratest.RequireBash(t)
	gitActRequirePOSIX(t)
	tmpDir := t.TempDir()
	checkout, env, logFile := gitActFixture(t, tmpDir)
	pin1 := gitActPrepareApplicationConsumer(t, checkout, "dart-tui", "linux")
	infra := filepath.Join(checkout, "third_party", "keroack", "infra")

	ambientEnv := infratest.MergeEnv(env, map[string]string{
		"GITHUB_DELIVERY_READ_TOKEN": "ambient-fake-secret-token",
		"GIT_CONFIG_COUNT":           "1",
		"GIT_CONFIG_KEY_0":           "http.extraHeader",
		"GIT_CONFIG_VALUE_0":         "Authorization: basic c2VjcmV0",
	})
	arguments := gitActConfiguredRun(t, checkout, ambientEnv)
	wantRepoMap1 := fmt.Sprintf("keroack/infra@%s=%s", pin1, infratest.PosixPath(infra))
	if got := gitActFlags(arguments, "--local-repository"); !slices.Equal(got, []string{wantRepoMap1}) {
		t.Fatalf("--local-repository = %v, want [%s]", got, wantRepoMap1)
	}

	renderedRC := infratest.ReadText(t, gitActConfiguration(checkout))
	actEnvRaw := infratest.ReadText(t, logFile+".env")
	var actEnv map[string]string
	if err := json.Unmarshal([]byte(actEnvRaw), &actEnv); err != nil {
		t.Fatalf("decode act env json: %v", err)
	}

	// Simulate a self-hosted job child inheriting act's environment via git act's env -i filter.
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("jq is required: %v", err)
	}
	hostEnvRes := infratest.RunCmd(t, infratest.CmdOptions{Dir: checkout, FullEnv: actEnv}, jqPath, "-n", "env")
	hostCfgRes := infratest.RunCmd(t, infratest.CmdOptions{Dir: checkout, FullEnv: actEnv}, "git", "config", "--list")

	argsJoined := strings.Join(arguments, "\n")
	for _, leaked := range []string{
		"GITHUB_DELIVERY_READ_TOKEN",
		"ambient-fake-secret-token",
		"GIT_CONFIG_COUNT",
		"GIT_CONFIG_KEY_0",
		"GIT_CONFIG_VALUE_0",
		"c2VjcmV0",
	} {
		if strings.Contains(renderedRC, leaked) {
			t.Fatalf("secret %q leaked into rendered actrc", leaked)
		}
		if strings.Contains(argsJoined, leaked) {
			t.Fatalf("secret %q leaked into act arguments", leaked)
		}
		if strings.Contains(actEnvRaw, leaked) {
			t.Fatalf("secret %q leaked into act environment", leaked)
		}
		if strings.Contains(hostEnvRes.Stdout, leaked) {
			t.Fatalf("secret %q leaked into self-hosted child environment", leaked)
		}
		if strings.Contains(hostCfgRes.Stdout, leaked) {
			t.Fatalf("secret %q leaked into self-hosted child git config", leaked)
		}
	}

	upstream := filepath.Join(filepath.Dir(checkout), filepath.Base(checkout)+"-infra-upstream")
	infratest.Git(t, upstream, "commit", "--allow-empty", "-qm", "moved pin")
	pin2 := strings.TrimSpace(infratest.Git(t, upstream, "rev-parse", "HEAD").Stdout)
	infratest.Git(t, infra, "fetch", "-q", infratest.PosixPath(upstream), pin2)
	infratest.Git(t, infra, "checkout", "-q", "--detach", pin2)
	infratest.Git(t, checkout, "add", "third_party/keroack/infra")
	infratest.Git(t, checkout, "commit", "-qm", "move pin")

	arguments2 := gitActConfiguredRun(t, checkout, ambientEnv)
	wantRepoMap2 := fmt.Sprintf("keroack/infra@%s=%s", pin2, infratest.PosixPath(infra))
	if got := gitActFlags(arguments2, "--local-repository"); !slices.Equal(got, []string{wantRepoMap2}) {
		t.Fatalf("moved --local-repository = %v, want [%s]", got, wantRepoMap2)
	}
	if strings.Contains(infratest.ReadText(t, gitActConfiguration(checkout)), pin1) {
		t.Fatalf("old pin %s still present in actrc", pin1)
	}

	// Standalone .git directory and dirty checkout are refused before writing actrc.
	store := filepath.Join(checkout, ".git", "modules", "keroack", "infra")
	standalone := filepath.Join(tmpDir, "standalone-git")
	infratest.CopyTree(t, store, standalone)
	if err := os.Remove(filepath.Join(infra, ".git")); err != nil {
		t.Fatalf("remove submodule .git file: %v", err)
	}
	infratest.CopyTree(t, standalone, filepath.Join(infra, ".git"))
	infratest.Git(t, infra, "config", "--unset", "core.worktree")
	if err := os.Remove(gitActConfiguration(checkout)); err != nil {
		t.Fatalf("remove actrc: %v", err)
	}
	badStandalone := gitActConfigure(t, checkout, env)
	if badStandalone.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for standalone .git directory")
	}
	if !strings.Contains(badStandalone.Stderr, "registered keroack/infra submodule Git directory") {
		t.Fatalf("stderr = %q, want submodule Git directory error", badStandalone.Stderr)
	}
	if _, err := os.Stat(gitActConfiguration(checkout)); !os.IsNotExist(err) {
		t.Fatalf("actrc should not be written for standalone .git")
	}

	// Restore pointer, then check wrong-HEAD, dirty and missing checkout refusals.
	if err := os.RemoveAll(filepath.Join(infra, ".git")); err != nil {
		t.Fatalf("remove standalone .git dir: %v", err)
	}
	infratest.WriteText(t, filepath.Join(infra, ".git"), "gitdir: ../../../.git/modules/keroack/infra\n")
	infratest.Git(t, infra, "config", "core.worktree", infra)
	infratest.Git(t, infra, "checkout", "-q", "--detach", pin1)
	badHead := gitActConfigure(t, checkout, env)
	if badHead.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for wrong-HEAD submodule")
	}
	if !strings.Contains(badHead.Stderr, "not checked out at its recorded gitlink") {
		t.Fatalf("stderr = %q, want wrong-HEAD error", badHead.Stderr)
	}
	if _, err := os.Stat(gitActConfiguration(checkout)); !os.IsNotExist(err) {
		t.Fatalf("actrc should not be written for wrong-HEAD submodule")
	}

	infratest.Git(t, infra, "checkout", "-q", "--detach", pin2)
	infratest.WriteText(t, filepath.Join(infra, "untracked.txt"), "dirty\n")
	badDirty := gitActConfigure(t, checkout, env)
	if badDirty.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for dirty submodule")
	}
	if !strings.Contains(badDirty.Stderr, "holds changes its commit does not") {
		t.Fatalf("stderr = %q, want dirty submodule error", badDirty.Stderr)
	}
	if _, err := os.Stat(gitActConfiguration(checkout)); !os.IsNotExist(err) {
		t.Fatalf("actrc should not be written for dirty submodule")
	}

	if err := os.RemoveAll(infra); err != nil {
		t.Fatalf("remove infra dir: %v", err)
	}
	badMissing := gitActConfigure(t, checkout, env)
	if badMissing.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for missing submodule checkout")
	}
	if _, err := os.Stat(gitActConfiguration(checkout)); !os.IsNotExist(err) {
		t.Fatalf("actrc should not be written for missing submodule checkout")
	}
}

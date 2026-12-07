package workflowtest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var projChkInfraFiles = []string{
	"provision/catalog.json",
	"scaffold/templates/registry.toml",
	"tools/pytest/keroack_pytest_modes.py",
}

// projChkRanJSON names a test that ran, which a declared mode's whole run must give.
const projChkRanJSON = `{"tests":[{"id":"tests/test_a.py::test_a","outcome":"passed"}],"flaky":[]}`

var projChkSync = []string{
	"uv\tsync\t--locked",
	"flutter\tpub\tget\t--enforce-lockfile",
	"flutter\tgen-l10n",
}

const projChkChrome = "--dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true\t--concurrency=1\t--fail-fast\t" +
	"--reporter\texpanded\t--file-reporter\tjson:.cache/lanes/"

const projChkModedTests = `import pytest


@pytest.mark.contract
def test_contract():
    pass


@pytest.mark.heavy
def test_heavy():
    pass


@pytest.mark.e2e
def test_e2e():
    pass


@pytest.mark.billable
def test_billable():
    pass


@pytest.mark.quarantine
def test_quarantine():
    pass
`

const projChkHeavyTest = "import pytest\n\n\n@pytest.mark.heavy\ndef test_heavy():\n    pass\n"

var projChkSelectedProject = map[string]string{
	"src/a.py":        "A = 1\n",
	"src/b.py":        "B = 1\n",
	"tests/test_a.py": "def test_a():\n    pass\n",
	"tests/test_b.py": "def test_b():\n    pass\n",
}

var projChkLightTests = []string{"uv", "run", "--offline", "--no-sync", "pytest", "-p", "no:cacheprovider"}

var projChkContractTests = append(
	slices.Clone(projChkLightTests),
	"-m",
	"((contract and not billable) or cassette) and not heavy and not host and not e2e and not quarantine",
)

var projChkRecordedProject = map[string]string{
	"pkg/__init__.py": "",
	"pkg/a.py":        "A = 1\n",
	"pkg/b.py":        "from pkg.a import A\n\nB = A\n",
	"tests/test_a.py": "from pkg.a import A\n\n\ndef test_a():\n    assert A == 1\n",
	"tests/test_b.py": "from pkg.b import B\n\n\ndef test_b():\n    assert B\n",
	// The contract mode the project declares holds a test, which its whole run runs.
	"tests/test_c.py": "import pytest\n\n\n@pytest.mark.contract\ndef test_c():\n    pass\n",
}

type projChkPytestInfo struct {
	pythonExe     string
	pytestRuntime string
	err           error
}

var projChkDetectPytest = sync.OnceValue(func() projChkPytestInfo {
	root, err := infratest.FindRepoRoot()
	if err != nil {
		return projChkPytestInfo{err: err}
	}
	probeScript := "import pathlib, pytest, sys; print(sys.executable); print(pathlib.Path(pytest.__file__).resolve().parents[1])"
	tryPython := func(exe string) (projChkPytestInfo, bool) {
		if exe == "" {
			return projChkPytestInfo{}, false
		}
		out, err := exec.Command(exe, "-c", probeScript).Output()
		if err != nil {
			return projChkPytestInfo{}, false
		}
		lines := projChkSplitLines(string(out))
		if len(lines) < 2 || lines[0] == "" || lines[1] == "" {
			return projChkPytestInfo{}, false
		}
		return projChkPytestInfo{pythonExe: lines[0], pytestRuntime: lines[1]}, true
	}

	var candidates []string
	if runtime.GOOS == "windows" {
		candidates = append(candidates, filepath.Join(root, ".venv", "Scripts", "python.exe"))
		if venv := os.Getenv("VIRTUAL_ENV"); venv != "" {
			candidates = append(candidates, filepath.Join(venv, "Scripts", "python.exe"))
		}
	} else {
		candidates = append(candidates,
			filepath.Join(root, ".venv", "bin", "python"),
			filepath.Join(root, ".venv", "bin", "python3"),
		)
		if venv := os.Getenv("VIRTUAL_ENV"); venv != "" {
			candidates = append(candidates,
				filepath.Join(venv, "bin", "python"),
				filepath.Join(venv, "bin", "python3"),
			)
		}
	}
	for _, name := range []string{"python3", "python"} {
		if found, lookErr := exec.LookPath(name); lookErr == nil {
			candidates = append(candidates, found)
		}
	}
	for _, cand := range candidates {
		if info, ok := tryPython(cand); ok {
			return info
		}
	}
	if uvBin, lookErr := exec.LookPath("uv"); lookErr == nil {
		for _, mode := range [][]string{
			{"run", "--project", root, "--offline", "--no-sync", "python", "-c", probeScript},
			{"run", "--project", root, "--locked", "python", "-c", probeScript},
		} {
			out, runErr := exec.Command(uvBin, mode...).Output()
			if runErr != nil {
				continue
			}
			lines := projChkSplitLines(string(out))
			if len(lines) >= 2 && lines[0] != "" && lines[1] != "" {
				return projChkPytestInfo{pythonExe: lines[0], pytestRuntime: lines[1]}
			}
		}
	}
	return projChkPytestInfo{err: fmt.Errorf("no Python interpreter with pytest available")}
})

func projChkPytestRuntime(t testing.TB) (string, string) {
	t.Helper()
	info := projChkDetectPytest()
	if info.err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" || os.Getenv("ACT") == "true" {
			t.Fatalf("required pytest runtime unavailable in CI: %v", info.err)
		}
		t.Skipf("pytest runtime unavailable: %v", info.err)
	}
	return info.pythonExe, info.pytestRuntime
}

func projChkPythonExe(t testing.TB) string {
	t.Helper()
	if info := projChkDetectPytest(); info.err == nil {
		return info.pythonExe
	}
	for _, name := range []string{"python3", "python"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return infratest.RequireExecutable(t, "python3", "Python is not installed")
}

// projChkEngineRoute routes the fixture's packages.sh to the compiled host engine,
// forwarding CHECK_HOST for project plan and optional PROJCHK_MODE_CHECK_OVERRIDE.
func projChkEngineRoute(t testing.TB) string {
	t.Helper()
	engine := infratest.PosixPath(infratest.HostEngine(t))
	return fmt.Sprintf(`#!/bin/bash
[[ "$1 $2" != "project plan" ]] ||
  set -- "$@" ${CHECK_HOST:+--host "$CHECK_HOST"}
if [[ "$1 $2" == "project plan" && -n "${PROJCHK_MODE_CHECK_OVERRIDE:-}" ]]; then
  out="$("%s" --infra "$(cd "${0%%/*}/.." && pwd)" "$@")" || exit $?
  printf '%%s\n' "$out" | jq --arg cmd "$PROJCHK_MODE_CHECK_OVERRIDE" \
    '(.lanes[] | select(.id == "quality-python") | .mode_check) = $cmd'
  exit 0
fi
exec "%s" --infra "$(cd "${0%%/*}/.." && pwd)" "$@"
`, engine, engine)
}

type projChkFixture struct {
	root   string
	env    map[string]string
	log    string
	binDir string
}

// projChkNewFixture builds a consumer of starter, building for platforms, declaring its modes;
// Python's fixture defaults to contract.
func projChkNewFixture(t testing.TB, baseDir, starter, platforms, tools string, modes []string) projChkFixture {
	t.Helper()
	pythonExe, pytestRuntime := projChkPytestRuntime(t)
	root := filepath.Join(baseDir, "-consumer with spaces")
	files := infratest.StartedFiles(t, starter, platforms, "example_app")
	files["version.txt"] = "v0.1.0\n"
	infratest.InitGitRepo(t, root, files)

	if modes == nil {
		registry := infratest.ReadTOMLMap(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
		starters, _ := registry["starters"].(map[string]any)
		starterMap, _ := starters[starter].(map[string]any)
		if rawModes, ok := starterMap["modes"].([]any); ok {
			modes = make([]string, 0, len(rawModes))
			for _, m := range rawModes {
				modes = append(modes, fmt.Sprint(m))
			}
		} else if strings.HasPrefix(starter, "python-") {
			modes = []string{"contract"}
		} else {
			modes = []string{}
		}
	}

	var markerText strings.Builder
	markerText.WriteString("[project]\nschema = 1\nname = \"example-app\"\n")
	modesJSON, err := json.Marshal(modes)
	if err != nil {
		t.Fatalf("marshal modes: %v", err)
	}
	fmt.Fprintf(&markerText, "modes = %s\n", string(modesJSON))
	if tools != "" {
		fmt.Fprintf(&markerText, "[project.tools]\nlight = %q\n", tools)
	}
	infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"), markerText.String())

	upstream := filepath.Join(baseDir, "infra-upstream")
	upstreamFiles := make(map[string]string, len(projChkInfraFiles))
	for _, rel := range projChkInfraFiles {
		upstreamFiles[rel] = infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(rel)))
	}
	infratest.InitGitRepo(t, upstream, upstreamFiles)
	infratest.WriteExecutable(t, filepath.Join(upstream, "provision", "packages.sh"), projChkEngineRoute(t))
	infratest.Git(t, upstream, "add", "-A")
	infratest.Git(t, upstream, "commit", "-qm", "fixture infra", "--allow-empty")

	infratest.Git(t, root,
		"submodule", "add", "-q",
		"--name", "keroack/infra",
		"--", infratest.PosixPath(upstream), "third_party/keroack/infra",
	)
	// As every consumer's .gitmodules does, it names its Infra.
	infratest.Git(t, root,
		"config", "-f", ".gitmodules",
		"submodule.keroack/infra.url",
		"https://github.com/keroack/infra.git",
	)
	infratest.Git(t, root, "add", ".gitmodules")
	infratest.Git(t, root, "commit", "-qm", "pin infra")

	infra := filepath.Join(root, "third_party", "keroack", "infra")
	binDir := filepath.Join(baseDir, "bin")
	scratch := filepath.Join(binDir, "cache")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatalf("mkdir scratch: %v", err)
	}
	logPath := filepath.Join(scratch, "commands")
	pytestPath := infratest.ShellQuote(pytestRuntime + string(os.PathListSeparator) + filepath.Join(infra, "tools", "pytest"))
	fakeToolScript := `#!/bin/bash
set -euo pipefail
if [[ -z "${KEROACK_REPORT+x}" && ( "$1" == test || " $* " == *" --collect-only "* ) ]]; then
  { printf '%s' "${0##*/}"; printf '\t%s' "$@"; printf '\n'; } >> "$CHECK_LOG.proofs"
  [[ "${0##*/}" != uv ]] || exit 0
  exit 79
fi
printf '%s' "${0##*/}" >> "$CHECK_LOG"
printf '\t%s' "$@" >> "$CHECK_LOG"
printf '\n' >> "$CHECK_LOG"
if [[ "$1" == test ]]; then
  printf 'test-config\t%s\n' "${DART_TEST_CONFIG:-unset}" >> "$CHECK_LOG"
fi
# A file reporter gets the run's record of its tests.
previous=
for argument; do
  [[ "$previous" != --file-reporter ]] || printf '%s' "${TEST_RECORD:-}" > "${argument#json:}"
  previous="$argument"
done
if [[ "${0##*/}" == "${FAIL_TOOL:-}" ]]; then exit 19; fi
if [[ -n "${FAIL_ARGUMENT:-}" && " $* " == *" $FAIL_ARGUMENT "* ]]; then exit 23; fi
if [[ "${0##*/}" == dart && "$1" == compile ]]; then
  # The executable answers --version with the define it was compiled with.
  output="${*: -1}"
  {
    printf '#!/bin/bash\n'
    printf 'if [[ "${1:-}" == --version ]]; then echo %q; exit; fi\n' "${3#-DPROJECT_VERSION=}"
    printf 'printf "help\\n" >> "$CHECK_LOG"\n'
    # An unreproducible compiler writes where it built into what it built.
    [[ -z "${UNREPRODUCIBLE_COMPILE:-}" ]] || printf '# %s\n' "$output"
  } > "$output"
  chmod +x "$output"
fi
` + fmt.Sprintf(`
if [[ "${0##*/}" == uv && -n "${KEROACK_IMPACT_COLLECTION_RECORD:-}" && " $* " == *" pytest "* ]]; then
  while [[ "$1" != pytest ]]; do shift; done
  unset PYTEST_PLUGINS PYTEST_XDIST_WORKER PYTEST_XDIST_WORKER_COUNT PYTEST_XDIST_TESTRUNUID
  unset PYTEST_DEBUG_TEMPROOT
  export PYTHONPATH=%s
  exec %s -m pytest -p keroack_pytest_modes "${@:2}"
fi
`, pytestPath, infratest.ShellQuote(pythonExe))

	for _, cmd := range []string{"dart", "flutter", "uv"} {
		infratest.WriteStub(t, binDir, cmd, fakeToolScript)
	}
	env := map[string]string{
		"PATH":                          binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"CHECK_LOG":                     logPath,
		"UV_CACHE_DIR":                  scratch,
		"KEROACK_CACHE_UV_PATH":         scratch,
		"CARGO_TARGET_DIR":              scratch,
		"DART_TEST_CONFIG":              filepath.Join(root, "caller global test configuration.yaml"),
		"PYTEST_XDIST_AUTO_NUM_WORKERS": "",
		"PYTEST_ADDOPTS":                "",
		"KEROACK_OFFLINE":               "",
		"CHECK_HOST":                    "",
		"KEROACK_TRIGGER":               "",
		"KEROACK_BILLABLE_TESTS":        "",
	}
	return projChkFixture{root: root, env: env, log: logPath, binDir: binDir}
}

func projChkLaneStamp(t testing.TB, root string) (string, string, string) {
	t.Helper()
	commit := strings.TrimSpace(infratest.Git(t, root, "rev-parse", "--short", "HEAD").Stdout)
	dirty := ""
	if strings.TrimSpace(infratest.Git(t, root, "status", "--porcelain").Stdout) != "" {
		dirty = ".dirty"
	}
	count := strings.TrimSpace(infratest.Git(t, root, "rev-list", "--count", "HEAD").Stdout)
	return "0.1.0", "0.1.0+" + commit + dirty, count
}

func projChkRecorded(lane string) string {
	return "\t--file-reporter\tjson:.cache/lanes/" + lane + ".json.raw"
}

func projChkCommitTestFiles(t testing.TB, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		content := ""
		if strings.Contains(name, "heavy") {
			content = "@Tags(['heavy'])\nlibrary;\n"
		}
		infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	infratest.Git(t, root, "add", "test")
	infratest.Git(t, root, "commit", "-qm", "tests")
}

func projChkSplitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{}
	}
	return strings.Split(text, "\n")
}

func projChkReadLines(t testing.TB, path string) []string {
	t.Helper()
	return projChkSplitLines(infratest.ReadText(t, path))
}

func projChkModedFixture(t testing.TB, baseDir string) projChkFixture {
	t.Helper()
	fx := projChkNewFixture(t, baseDir, "python-workspace", "", "", []string{"contract", "heavy", "e2e", "billable", "quarantine"})
	infratest.WriteText(t, filepath.Join(fx.root, "tests", "test_modes.py"), projChkModedTests)
	infratest.Git(t, fx.root, "add", "tests/test_modes.py")
	return fx
}

func projChkComponentFixture(t testing.TB, baseDir string) projChkFixture {
	t.Helper()
	fx := projChkNewFixture(t, baseDir, "python-workspace", "", "", []string{"contract", "heavy"})
	marker := filepath.Join(fx.root, ".keroack", "project.toml")
	infratest.WriteText(t, marker, infratest.ReadText(t, marker)+
		"\n[components.sub]\npath = \"sub\"\nmodes = [\"contract\", \"heavy\"]\n")
	for _, testsDir := range []string{filepath.Join(fx.root, "tests"), filepath.Join(fx.root, "sub", "tests")} {
		infratest.WriteText(t, filepath.Join(testsDir, "test_heavy.py"), projChkHeavyTest)
	}
	for _, manifest := range []string{"pyproject.toml", "uv.lock"} {
		infratest.WriteText(t, filepath.Join(fx.root, "sub", manifest), "")
	}
	infratest.WriteText(t, filepath.Join(fx.root, "sub", "pytest.ini"), "[pytest]\n")
	infratest.Git(t, fx.root, "add", "-A")
	infratest.Git(t, fx.root, "commit", "-qm", "parts")
	infratest.WriteText(t, filepath.Join(fx.root, "sub", "tests", "test_light.py"), "def test_light():\n    pass\n")
	infratest.Git(t, fx.root, "add", "-A")
	infratest.Git(t, fx.root, "commit", "-qm", "the component's change")
	return fx
}

func projChkSelectionFixture(t testing.TB, baseDir string, files map[string]string) projChkFixture {
	t.Helper()
	if files == nil {
		files = projChkSelectedProject
	}
	fx := projChkNewFixture(t, baseDir, "python-workspace", "", "", nil)
	marker := filepath.Join(fx.root, ".keroack", "project.toml")
	infratest.WriteText(t, marker, strings.Replace(infratest.ReadText(t, marker), "name = ", "id = \"example\"\nname = ", 1))
	for name, text := range files {
		infratest.WriteText(t, filepath.Join(fx.root, filepath.FromSlash(name)), text)
	}
	infratest.Git(t, fx.root, "add", "-A")
	infratest.Git(t, fx.root, "commit", "-qm", "the project")
	fx.env["KEROACK_CACHE_IMPACT_PATH"] = filepath.Join(baseDir, "impact")
	fx.env["KEROACK_IMPACT_MAP"] = ""
	return fx
}

func projChkRecordMap(t testing.TB, root string, env map[string]string) string {
	t.Helper()
	tree := strings.TrimSpace(infratest.Git(t, root, "rev-parse", "HEAD^{tree}").Stdout)
	impact := map[string]any{
		"schema":   2,
		"recorder": 4,
		"project":  "example",
		"tree":     tree,
		"built":    "2026-10-26T00:00:00Z",
		"from":     nil,
		"full":     "2026-10-26T00:00:00Z",
		"modes":    []string{"light", "contract", "heavy", "host", "e2e"},
		"parts": map[string]any{
			"": map[string]any{
				"path": ".",
				"units": map[string]any{
					"tests/test_a.py": map[string]any{"light": 3},
					"tests/test_b.py": map[string]any{"light": 2},
				},
			},
		},
		"paths": []string{"src/a.py", "src/b.py", "tests/test_a.py", "tests/test_b.py"},
		"edges": [][]int{{}, {}, {0}, {1}},
	}
	file := filepath.Join(env["KEROACK_CACHE_IMPACT_PATH"], "example", tree, "map-2.json")
	infratest.WriteJSON(t, file, impact)
	return tree
}

func projChkPrinted(t testing.TB, stderr, what string) []map[string]any {
	t.Helper()
	prefix := what + " "
	var out []map[string]any
	for _, line := range projChkSplitLines(stderr) {
		if strings.HasPrefix(line, prefix) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(line[len(prefix):]), &doc); err != nil {
				t.Fatalf("unmarshal %q line %q: %v", what, line, err)
			}
			out = append(out, doc)
		}
	}
	return out
}

func projChkPytestRuns(t testing.TB, logPath string) [][]string {
	t.Helper()
	if _, err := os.Stat(logPath); err != nil {
		return nil
	}
	var out [][]string
	for _, line := range projChkReadLines(t, logPath) {
		parts := strings.Split(line, "\t")
		if slices.Contains(parts, "pytest") {
			out = append(out, parts)
		}
	}
	return out
}

func projChkHookRuns(t testing.TB, logPath string) [][]string {
	t.Helper()
	wantPrefix := []string{"uv", "run", "--locked", "pre-commit", "run"}
	var out [][]string
	for _, line := range projChkReadLines(t, logPath) {
		parts := strings.Split(line, "\t")
		if len(parts) >= 5 && slices.Equal(parts[:5], wantPrefix) {
			out = append(out, parts[5:])
		}
	}
	return out
}

func projChkRecordingFixture(t testing.TB, baseDir string) (projChkFixture, string) {
	t.Helper()
	pythonExe, pytestRuntime := projChkPytestRuntime(t)
	templateDir := infratest.RepoPath(t, "scaffold", "templates")
	configuration := infratest.ReadText(t, filepath.Join(templateDir, "starter", "python-workspace", "pyproject.toml"))
	files := make(map[string]string, len(projChkRecordedProject)+3)
	for k, v := range projChkRecordedProject {
		files[k] = v
	}
	files[".gitignore"] = ".cache/\n"
	files["pyproject.toml"] = strings.Replace(configuration, "pythonpath = [", `pythonpath = [".", `, 1)
	files["tests/conftest.py"] = infratest.ReadText(t, filepath.Join(templateDir, "toolchain", "python", "tests", "conftest.py"))

	fx := projChkSelectionFixture(t, baseDir, files)
	marker := filepath.Join(fx.root, ".keroack", "project.toml")
	infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[components.engine]\npath = \"go.mod\"\n")
	infratest.WriteText(t, filepath.Join(fx.root, "go.mod"), "module example\n\ngo 1.27\n")
	// Its pyproject.toml holds pytest's configuration, which the starter's pytest.ini would outrank.
	if err := os.Remove(filepath.Join(fx.root, "pytest.ini")); err != nil {
		t.Fatalf("remove pytest.ini: %v", err)
	}
	infratest.Git(t, fx.root, "add", "-A")
	infratest.Git(t, fx.root, "commit", "-qm", "an engine")

	infratest.WriteStub(t, fx.binDir, "uv", fmt.Sprintf(`#!/bin/bash
set -euo pipefail
record="$CHECK_LOG"
[[ " $* " != *" --collect-only "* ]] || record+=.proofs
(IFS=$'\t'; printf 'uv\t%%s\n' "$*") >> "$record"
[[ " $* " == *" pytest "* ]] || exit 0
while [[ "$1" != pytest ]]; do shift; done
unset PYTEST_PLUGINS PYTEST_XDIST_WORKER PYTEST_XDIST_WORKER_COUNT PYTEST_XDIST_TESTRUNUID
unset PYTEST_DEBUG_TEMPROOT
export PYTHONPATH=%s
exec %s -m pytest "${@:2}"
`, infratest.ShellQuote(pytestRuntime), infratest.ShellQuote(pythonExe)))

	return fx, filepath.Join(fx.env["KEROACK_CACHE_IMPACT_PATH"], "example")
}

func projChkRecordHead(t testing.TB, root string, env map[string]string) []infratest.CmdResult {
	t.Helper()
	var results []infratest.CmdResult
	for _, lane := range []string{"quality-python", "test-python-contract"} {
		res := infratest.RunLaneAction(t, root, env, lane, infratest.LaneOptions{Act: true})
		if res.ExitCode != 0 {
			t.Fatalf("record head lane %s failed (exit %d):\nstdout:\n%s\nstderr:\n%s", lane, res.ExitCode, res.Stdout, res.Stderr)
		}
		results = append(results, res)
	}
	return results
}

func projChkRustComponent(t testing.TB, root string) {
	t.Helper()
	marker := filepath.Join(root, ".keroack", "project.toml")
	infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[components.server]\npath = \"server\"\n")
	infratest.WriteText(t, filepath.Join(root, "server", "Cargo.toml"), "[workspace]\n")
	infratest.Git(t, root, "add", "--", "server/Cargo.toml")
}

func projChkPythonFixture(t testing.TB, baseDir, hooks string) (projChkFixture, string) {
	t.Helper()
	fx := projChkNewFixture(t, baseDir, "python-service", "", "", nil)
	if hooks != "" {
		marker := filepath.Join(fx.root, ".keroack", "project.toml")
		infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[hooks]\n"+hooks)
	}
	infratest.WriteText(t, filepath.Join(fx.root, "tests", "test_light.py"), "def test_light():\n    pass\n")
	events := filepath.Join(fx.binDir, "cache", "events")
	infratest.WriteStub(t, fx.binDir, "uv", `#!/bin/bash
printf "%s\n" "$*" >> "$EVENTS"
[[ "$*" != "run --locked python tools/admission.py fetch" ]] ||
  exit "${PREPARE_STATUS:-0}"
`)
	fx.env = infratest.MergeEnv(fx.env, map[string]string{"EVENTS": events})
	return fx, events
}

func projChkAssertJSONValueEqual(t testing.TB, got any, wantJSON string) {
	t.Helper()
	gotBytes, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal got: %v", err)
	}
	var gotNorm, wantNorm any
	if err := json.Unmarshal(gotBytes, &gotNorm); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &wantNorm); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(gotNorm, wantNorm) {
		t.Fatalf("JSON mismatch:\ngot:  %s\nwant: %s", string(gotBytes), wantJSON)
	}
}

func projChkAssertJSONFileEqual(t testing.TB, path, wantJSON string) {
	t.Helper()
	got := infratest.ReadJSON[any](t, path)
	projChkAssertJSONValueEqual(t, got, wantJSON)
}

func projChkLaneIDs(lanes []map[string]any) []string {
	ids := make([]string, 0, len(lanes))
	for _, lane := range lanes {
		ids = append(ids, fmt.Sprint(lane["id"]))
	}
	return ids
}

func projChkJSONLines(t testing.TB, events []map[string]any) string {
	t.Helper()
	var b strings.Builder
	for _, ev := range events {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.String()
}

func projChkStringSet(items []any) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[fmt.Sprint(item)] = true
	}
	return out
}

func projChkIsRelativeTo(t testing.TB, target, base string) bool {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// 1. test_flutter_quality_runs_the_vm_and_selected_web_runs_chrome_in_entries_of_its_own (3 items)
func TestHeavyProjChkFlutterQualityRunsTheVMAndSelectedWebRunsChromeInEntriesOfItsOwn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		platforms string
		chrome    bool
	}{
		{"linux-False", "linux", false},
		{"web-True", "web", true},
		{"ios windows-False", "ios windows", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", tc.platforms, "", nil)
			projChkCommitTestFiles(t, fx.root, "test/nested dir/b c_test.dart", "test/a_test.dart", "test/support/fake.dart")

			result := infratest.RunLaneAction(t, fx.root, fx.env, "quality", infratest.LaneOptions{Act: true})
			if result.ExitCode != 0 {
				t.Fatalf("quality failed: %s", result.Stderr)
			}
			wantQuality := append(slices.Clone(projChkSync),
				"uv\trun\t--locked\tpre-commit\trun\t--all-files\t--show-diff-on-failure",
				"flutter\tanalyze\t--no-pub",
			)
			if got := projChkReadLines(t, fx.log); !slices.Equal(got, wantQuality) {
				t.Fatalf("quality commands:\ngot:  %#v\nwant: %#v", got, wantQuality)
			}
			_ = os.Remove(fx.log)

			result = infratest.RunLaneAction(t, fx.root, fx.env, "quality-flutter", infratest.LaneOptions{Act: true})
			if result.ExitCode != 0 {
				t.Fatalf("quality-flutter failed: %s", result.Stderr)
			}
			wantFlutter := append(slices.Clone(projChkSync),
				"flutter\ttest\t--no-pub\t--concurrency\t4"+projChkRecorded("quality-flutter"),
				"test-config\tunset",
			)
			if got := projChkReadLines(t, fx.log); !slices.Equal(got, wantFlutter) {
				t.Fatalf("quality-flutter commands:\ngot:  %#v\nwant: %#v", got, wantFlutter)
			}
			_ = os.Remove(fx.log)

			lanes, planned := infratest.PlannedLanes(t, fx.root, fx.env, infratest.LaneOptions{Act: true})
			if planned.ExitCode != 0 {
				t.Fatalf("plan failed: %s", planned.Stderr)
			}
			if !tc.chrome {
				if slices.Contains(projChkLaneIDs(lanes), "test-flutter-light-web-shard-1") {
					t.Fatalf("unexpected web shard lane for %q: %v", tc.platforms, projChkLaneIDs(lanes))
				}
				return
			}
			result = infratest.RunLaneAction(t, fx.root, fx.env, "test-flutter-light-web-shard-1", infratest.LaneOptions{Act: true})
			if result.ExitCode != 0 {
				t.Fatalf("web shard failed: %s", result.Stderr)
			}
			wantChrome := append(slices.Clone(projChkSync),
				"flutter\ttest\t--platform\tchrome\t--no-pub\t"+projChkChrome+
					"test-flutter-light-web-shard-1.json.raw\ttest/a_test.dart\ttest/nested dir/b c_test.dart",
				"test-config\tunset",
			)
			if got := projChkReadLines(t, fx.log); !slices.Equal(got, wantChrome) {
				t.Fatalf("web shard commands:\ngot:  %#v\nwant: %#v", got, wantChrome)
			}
		})
	}
}

// 2. test_dart_target_compiles_executes_help_and_runs_its_tests
func TestHeavyProjChkDartTargetCompilesExecutesHelpAndRunsItsTests(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "dart-tui", "linux", "", nil)
	_, version, _ := projChkLaneStamp(t, fx.root)
	result := infratest.RunLaneAction(t, fx.root, fx.env, "verify-linux", infratest.LaneOptions{Act: false})
	if result.ExitCode != 0 {
		t.Fatalf("verify-linux failed: %s", result.Stderr)
	}
	want := []string{
		"uv\tsync\t--locked",
		"dart\tpub\tget\t--enforce-lockfile",
		fmt.Sprintf("dart\tcompile\texe\t-DPROJECT_VERSION=%s\tbin/example_app.dart\t-o\tbuild/example_app", version),
		fmt.Sprintf("dart\tcompile\texe\t-DPROJECT_VERSION=%s\tbin/example_app.dart\t-o\tbuild/example_app.again", version),
		"help",
		"dart\ttest\t--concurrency\t4" + projChkRecorded("verify-linux"),
		"test-config\tunset",
	}
	if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
		t.Fatalf("dart verify-linux commands:\ngot:  %#v\nwant: %#v", got, want)
	}
}

// 3. test_a_dart_target_fails_when_its_executable_built_again_differs
func TestHeavyProjChkDartTargetFailsWhenItsExecutableBuiltAgainDiffers(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "dart-tui", "linux", "", nil)
	fx.env["UNREPRODUCIBLE_COMPILE"] = "1"
	result := infratest.RunLaneAction(t, fx.root, fx.env, "verify-linux", infratest.LaneOptions{Act: false})
	if result.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for unreproducible build")
	}
	if !strings.Contains(result.Stdout+result.Stderr, "build/example_app build/example_app.again differ") {
		t.Fatalf("missing differ message in output:\nstdout:\n%s\nstderr:\n%s", result.Stdout, result.Stderr)
	}
	if slices.Contains(projChkReadLines(t, fx.log), "help") {
		t.Fatalf("help must not execute after unreproducible compile failure")
	}
}

// 4. test_a_lane_stamps_the_tree_it_checks_over_an_outer_lanes_stamp (2 items)
func TestHeavyProjChkLaneStampsTheTreeItChecksOverAnOuterLanesStamp(t *testing.T) {
	t.Parallel()
	for _, versioned := range []bool{true, false} {
		t.Run(strconv.FormatBool(versioned), func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "dart-tui", "linux", "", nil)
			fx.env["KEROACK_RELEASE"] = "9.9.9"
			fx.env["KEROACK_VERSION"] = "9.9.9+feed123"
			fx.env["KEROACK_BUILD_NUMBER"] = "7"
			version := ""
			if versioned {
				_, version, _ = projChkLaneStamp(t, fx.root)
			} else {
				if err := os.Remove(filepath.Join(fx.root, "version.txt")); err != nil {
					t.Fatalf("remove version.txt: %v", err)
				}
			}
			result := infratest.RunLaneAction(t, fx.root, fx.env, "verify-linux", infratest.LaneOptions{Act: false})
			if result.ExitCode != 0 {
				t.Fatalf("verify-linux failed: %s", result.Stderr)
			}
			compilePrefix := strings.Join([]string{"dart", "compile", "exe", "-DPROJECT_VERSION=" + version, "bin/example_app.dart"}, "\t") + "\t"
			found := false
			for _, line := range projChkReadLines(t, fx.log) {
				if strings.HasPrefix(line, compilePrefix) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("did not find compile line with prefix %q in %v", compilePrefix, projChkReadLines(t, fx.log))
			}
		})
	}
}

// 5. test_a_failed_lane_reports_each_test_its_runner_recorded
func TestHeavyProjChkFailedLaneReportsEachTestItsRunnerRecorded(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "dart-tui", "linux", "", nil)
	projChkCommitTestFiles(t, fx.root, "test/a_test.dart")
	events := []map[string]any{
		{"type": "suite", "suite": map[string]any{"id": 0, "path": "test/a_test.dart"}},
		{"type": "testStart", "test": map[string]any{"id": 1, "name": "passes", "suiteID": 0}},
		{"type": "testDone", "testID": 1, "result": "success", "skipped": false, "hidden": false},
		{"type": "testStart", "test": map[string]any{"id": 2, "name": "fails", "suiteID": 0}},
		{"type": "testDone", "testID": 2, "result": "failure", "skipped": false, "hidden": false},
	}
	fx.env["TEST_RECORD"] = projChkJSONLines(t, events)
	fx.env["FAIL_ARGUMENT"] = "--file-reporter"
	result := infratest.RunLaneAction(t, fx.root, fx.env, "verify-linux", infratest.LaneOptions{Act: false})
	if result.ExitCode == 0 {
		t.Fatalf("expected failure:\nstdout:\n%s\nstderr:\n%s", result.Stdout, result.Stderr)
	}
	projChkAssertJSONFileEqual(t, filepath.Join(fx.root, ".cache", "lanes", "verify-linux.json"), `{
		"tests": [
			{"id": "test/a_test.dart::passes", "outcome": "passed"},
			{"id": "test/a_test.dart::fails", "outcome": "failed", "phase": "call", "kind": "error"}
		],
		"flaky": [],
		"complete": false,
		"build": "passed",
		"test_exits": [23],
		"confine": {"offline": true, "read_only": true}
	}`)
}

// 6. test_sdk_tests_run_the_registrys_worker_count_whatever_the_caller_shares
func TestHeavyProjChkSDKTestsRunTheRegistrysWorkerCountWhateverTheCallerShares(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	fx := projChkNewFixture(t, filepath.Join(base, "flutter"), "flutter-app", "web", "", nil)
	projChkCommitTestFiles(t, fx.root, "test/a_test.dart")
	fx.env["PYTEST_XDIST_AUTO_NUM_WORKERS"] = "3"
	for _, lane := range []string{"quality-flutter", "test-flutter-light-web-shard-1"} {
		res := infratest.RunLaneAction(t, fx.root, fx.env, lane, infratest.LaneOptions{Act: true})
		if res.ExitCode != 0 {
			t.Fatalf("%s failed: %s", lane, res.Stderr)
		}
	}
	var tests []string
	for _, line := range projChkReadLines(t, fx.log) {
		if strings.HasPrefix(line, "flutter\ttest") {
			tests = append(tests, line)
		}
	}
	if len(tests) != 2 {
		t.Fatalf("expected 2 flutter test invocations, got %d: %v", len(tests), tests)
	}
	wantFirst := "flutter\ttest\t--no-pub\t--concurrency\t4" + projChkRecorded("quality-flutter")
	if tests[0] != wantFirst {
		t.Fatalf("first test = %q, want %q", tests[0], wantFirst)
	}
	if !slices.Contains(strings.Split(tests[1], "\t"), "--concurrency=1") {
		t.Fatalf("second test missing --concurrency=1: %q", tests[1])
	}

	dartFx := projChkNewFixture(t, filepath.Join(base, "dart"), "dart-tui", "linux", "", nil)
	dartFx.env["PYTEST_XDIST_AUTO_NUM_WORKERS"] = "2"
	res := infratest.RunLaneAction(t, dartFx.root, dartFx.env, "verify-linux", infratest.LaneOptions{Act: false})
	if res.ExitCode != 0 {
		t.Fatalf("verify-linux failed: %s", res.Stderr)
	}
	wantDart := "dart\ttest\t--concurrency\t4" + projChkRecorded("verify-linux")
	if !slices.Contains(projChkReadLines(t, dartFx.log), wantDart) {
		t.Fatalf("expected %q in %v", wantDart, projChkReadLines(t, dartFx.log))
	}
}

// 7. test_sdk_tests_keep_heavy_browser_eligibility_with_serial_reporting (3 items)
func TestHeavyProjChkSDKTestsKeepHeavyBrowserEligibilityWithSerialReporting(t *testing.T) {
	t.Parallel()
	for _, browserStatus := range []int{0, 23, 79} {
		t.Run(strconv.Itoa(browserStatus), func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "web", "", []string{"heavy"})
			fx.env["TEST_RECORD"] = projChkJSONLines(t, []map[string]any{
				{"type": "suite", "suite": map[string]any{"id": 0, "path": "test/browser_heavy_test.dart"}},
				{"type": "testStart", "test": map[string]any{"id": 1, "name": "heavy renders", "suiteID": 0}},
				{"type": "testDone", "testID": 1, "result": "success", "skipped": false, "hidden": false},
			})
			fx.env["FAIL_ARGUMENT"] = "chrome"
			flutterPath := filepath.Join(fx.binDir, "flutter")
			infratest.WriteExecutable(t, flutterPath, strings.ReplaceAll(
				infratest.ReadText(t, flutterPath), "exit 23;", fmt.Sprintf("exit %d;", browserStatus),
			))
			projChkCommitTestFiles(t, fx.root, "test/browser_heavy_test.dart")

			res := infratest.RunLaneAction(t, fx.root, fx.env, "test-flutter-heavy", infratest.LaneOptions{Act: true, Trigger: "landing"})
			if res.ExitCode != 0 {
				t.Fatalf("test-flutter-heavy failed: %s", res.Stderr)
			}
			res = infratest.RunLaneAction(t, fx.root, fx.env, "test-flutter-heavy-web-shard-1", infratest.LaneOptions{Act: true, Trigger: "landing"})
			wantCode := browserStatus
			if browserStatus == 79 {
				wantCode = 0
			}
			if res.ExitCode != wantCode {
				t.Fatalf("web shard exit = %d, want %d: %s", res.ExitCode, wantCode, res.Stderr)
			}
			var tests []string
			for _, line := range projChkReadLines(t, fx.log) {
				if strings.HasPrefix(line, "flutter\ttest") {
					tests = append(tests, line)
				}
			}
			want := []string{
				"flutter\ttest\t--no-pub\t--run-skipped\t--tags\theavy && !(host || e2e || billable || quarantine)\t--concurrency\t4" +
					projChkRecorded("test-flutter-heavy"),
				"flutter\ttest\t--platform\tchrome\t--no-pub\t--run-skipped\t--tags\theavy && !(host || e2e || billable || quarantine)\t" +
					projChkChrome + "test-flutter-heavy-web-shard-1.json.raw\ttest/browser_heavy_test.dart",
			}
			if !slices.Equal(tests, want) {
				t.Fatalf("flutter test commands:\ngot:  %#v\nwant: %#v", tests, want)
			}
		})
	}
}

// 8. test_each_web_share_runs_as_a_lane_of_its_own_and_a_failing_one_fails_the_checks (2 items)
func TestHeavyProjChkEachWebShareRunsAsALaneOfItsOwnAndAFailingOneFailsTheChecks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		passes bool
	}{
		{"23-False", 23, false},
		{"79-True", 79, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "web", "", []string{"host"})
			var testFiles []string
			for i := range 13 {
				testFiles = append(testFiles, fmt.Sprintf("test/case%02d_test.dart", i))
			}
			projChkCommitTestFiles(t, fx.root, testFiles...)

			lanes, planned := infratest.PlannedLanes(t, fx.root, fx.env, infratest.LaneOptions{Act: true})
			if planned.ExitCode != 0 {
				t.Fatalf("plan failed: %s", planned.Stderr)
			}
			var shares []string
			for _, id := range projChkLaneIDs(lanes) {
				if strings.Contains(id, "-web-") {
					shares = append(shares, id)
				}
			}
			wantShares := []string{"test-flutter-light-web-shard-1", "test-flutter-light-web-shard-2"}
			if !slices.Equal(shares, wantShares) {
				t.Fatalf("shares = %v, want %v", shares, wantShares)
			}
			fx.env["FAIL_ARGUMENT"] = "test/case11_test.dart"
			flutterPath := filepath.Join(fx.binDir, "flutter")
			infratest.WriteExecutable(t, flutterPath, strings.ReplaceAll(
				infratest.ReadText(t, flutterPath), "exit 23;", fmt.Sprintf("exit %d;", tc.status),
			))
			results := map[string]infratest.CmdResult{}
			for _, lane := range shares {
				results[lane] = infratest.RunLaneAction(t, fx.root, fx.env, lane, infratest.LaneOptions{Act: true})
			}
			if results["test-flutter-light-web-shard-1"].ExitCode != 0 {
				t.Fatalf("shard-1 failed: %s", results["test-flutter-light-web-shard-1"].Stderr)
			}
			wantShard2 := tc.status
			if tc.passes {
				wantShard2 = 0
			}
			if results["test-flutter-light-web-shard-2"].ExitCode != wantShard2 {
				t.Fatalf("shard-2 exit = %d, want %d", results["test-flutter-light-web-shard-2"].ExitCode, wantShard2)
			}
			var files [][]string
			for _, line := range projChkReadLines(t, fx.log) {
				if strings.Contains(line, "--platform") {
					var shardFiles []string
					for _, word := range strings.Split(line, "\t") {
						if strings.HasSuffix(word, "_test.dart") {
							shardFiles = append(shardFiles, word)
						}
					}
					files = append(files, shardFiles)
				}
			}
			wantFiles := [][]string{
				{"test/case00_test.dart", "test/case02_test.dart", "test/case04_test.dart", "test/case06_test.dart", "test/case08_test.dart", "test/case10_test.dart", "test/case12_test.dart"},
				{"test/case01_test.dart", "test/case03_test.dart", "test/case05_test.dart", "test/case07_test.dart", "test/case09_test.dart", "test/case11_test.dart"},
			}
			if !reflect.DeepEqual(files, wantFiles) {
				t.Fatalf("sharded files:\ngot:  %#v\nwant: %#v", files, wantFiles)
			}
		})
	}
}

// 9. test_flutter_quality_failure_preserves_status_and_cleans_owned_browser (6 items)
func TestHeavyProjChkFlutterQualityFailurePreservesStatusAndCleansOwnedBrowser(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		argument    string
		lastCommand string
		hasLast     bool
	}{
		{"sync", "sync", "uv\tsync\t--locked", true},
		{"pub", "pub", "flutter\tpub\tget\t--enforce-lockfile", true},
		{"gen-l10n", "gen-l10n", "flutter\tgen-l10n", true},
		{"analyze", "analyze", "flutter\tanalyze\t--no-pub", true},
		{"test", "test", "flutter\ttest\t--no-pub\t--concurrency\t4" + projChkRecorded("quality-flutter"), true},
		{"chrome", "chrome", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "web", "", nil)
			projChkCommitTestFiles(t, fx.root, "test/a_test.dart")
			fx.env["FAIL_ARGUMENT"] = tc.argument
			fx.env["TEST_RECORD"] = projChkJSONLines(t, []map[string]any{
				{"type": "suite", "suite": map[string]any{"id": 0, "path": "test/a_test.dart"}},
				{"type": "testStart", "test": map[string]any{"id": 1, "name": "renders", "suiteID": 0}},
				{"type": "testDone", "testID": 1, "result": "error", "skipped": false, "hidden": false},
			})
			flutterPath := filepath.Join(fx.binDir, "flutter")
			orig := infratest.ReadText(t, flutterPath)
			patched := strings.Replace(orig,
				`if [[ "${0##*/}" == "${FAIL_TOOL:-}" ]]`,
				`if [[ " $* " == *" --platform chrome "* ]]; then
  [[ "$CHROME_EXECUTABLE" == chrome ]] || exit 87
  mkdir -p build/fake-browser
  trap 'status=$?; rmdir build/fake-browser; exit "$status"' EXIT
fi
if [[ "${0##*/}" == "${FAIL_TOOL:-}" ]]`,
				1,
			)
			infratest.WriteExecutable(t, flutterPath, patched)

			lane := "test-flutter-light-web-shard-1"
			if tc.argument == "test" {
				lane = "quality-flutter"
			} else if tc.hasLast {
				lane = "quality"
			}
			result := infratest.RunLaneAction(t, fx.root, fx.env, lane, infratest.LaneOptions{Act: true})
			if result.ExitCode != 23 {
				t.Fatalf("exit = %d, want 23\nstdout:\n%s\nstderr:\n%s", result.ExitCode, result.Stdout, result.Stderr)
			}
			var commands []string
			for _, line := range projChkReadLines(t, fx.log) {
				if !strings.HasPrefix(line, "test-config\t") {
					commands = append(commands, line)
				}
			}
			if tc.hasLast {
				if len(commands) == 0 || commands[len(commands)-1] != tc.lastCommand {
					t.Fatalf("last command = %q, want %q (all: %v)", commands, tc.lastCommand, commands)
				}
				for _, line := range commands {
					if strings.Contains(line, "--platform") {
						t.Fatalf("unexpected --platform in commands: %v", commands)
					}
				}
			} else {
				wantCmds := append(slices.Clone(projChkSync), commands[len(commands)-1])
				if !slices.Equal(commands, wantCmds) {
					t.Fatalf("commands = %#v, want %#v", commands, wantCmds)
				}
				if !strings.Contains(commands[len(commands)-1], "--platform\tchrome") {
					t.Fatalf("expected --platform\\tchrome in %q", commands[len(commands)-1])
				}
				projChkAssertJSONFileEqual(t, filepath.Join(fx.root, ".cache", "lanes", "test-flutter-light-web-shard-1.json"), `{
					"tests": [
						{"id": "test/a_test.dart::renders", "outcome": "failed", "phase": "call", "kind": "error"}
					],
					"flaky": [],
					"complete": false,
					"build": "passed",
					"test_exits": [23],
					"confine": {"offline": true, "read_only": true}
				}`)
			}
			if _, err := os.Stat(filepath.Join(fx.root, "build", "fake-browser")); !os.IsNotExist(err) {
				t.Fatalf("build/fake-browser should have been cleaned up")
			}
		})
	}
}

// 10. test_a_lanes_tests_run_confined_only_where_its_mode_confines_them (2 items)
func TestHeavyProjChkLanesTestsRunConfinedOnlyWhereItsModeConfinesThem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		lane     string
		confined bool
	}{
		{"quality-python-True", "quality-python", true},
		{"test-python-heavy-False", "test-python-heavy", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := projChkModedFixture(t, t.TempDir())
			infratest.Git(t, fx.root, "commit", "-qm", "every mode's tests")
			callers := filepath.Join(fx.binDir, "cache", "callers")
			infratest.WriteStub(t, fx.binDir, "uv", fmt.Sprintf(`#!/bin/bash
[[ " $* " == *" pytest "* ]] || exit 0
shell="$(ps -o ppid= -p "$PPID")"
# The proof's stdout capture adds a Bash parent; collection retains its writer.
[[ -n ${KEROACK_REPORT+x}${KEROACK_IMPACT_COLLECTION_RECORD+x} ]] || shell="$(ps -o ppid= -p "${shell// /}")"
ps -o args= -p "${shell// /}" >> "$CALLERS"
# A declared mode's whole run that runs no test fails its lane.
[[ -z "${KEROACK_REPORT:-}" ]] || printf %%s %s > "$KEROACK_REPORT"
`, infratest.ShellQuote(projChkRanJSON)))

			env := infratest.MergeEnv(fx.env, map[string]string{"CALLERS": callers})
			result := infratest.RunLaneAction(t, fx.root, env, tc.lane, infratest.LaneOptions{Act: true, Trigger: "landing"})
			if result.ExitCode != 0 {
				t.Fatalf("%s failed:\nstdout:\n%s\nstderr:\n%s", tc.lane, result.Stdout, result.Stderr)
			}
			var got []bool
			for _, line := range projChkReadLines(t, callers) {
				fields := strings.Fields(line)
				got = append(got, filepath.Base(fields[0]) != "bash")
			}
			want := []bool{tc.confined, tc.confined}
			if tc.lane == "quality-python" {
				want = append(want, tc.confined)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("callers confinement = %v, want %v (raw: %v)", got, want, projChkReadLines(t, callers))
			}
		})
	}
}

// 11. test_project_plan_refuses_non_table_marker_fields (3 items)
func TestHeavyProjChkProjectPlanRefusesNonTableMarkerFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id     string
		key    string
		marker string
	}{
		{"components", "components", "components = \"checkout\"\n[project]\nschema = 1\nname = \"demo\"\n"},
		{"project-tools", "project.tools", "[project]\nschema = 1\nname = \"demo\"\ntools = \"kubectl\"\n"},
		{"component-tools", "components.app.tools", "[project]\nschema = 1\nname = \"demo\"\n[components.app]\npath = \"app\"\ntools = \"kubectl\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "consumer")
			infratest.InitGitRepo(t, root, map[string]string{
				".keroack/project.toml": tc.marker,
				"go.mod":                "module demo\n",
				"app/go.mod":            "module app\n",
			})
			result := infratest.TryEngine(t, nil, root, "project", "plan", "--root", root)
			if result.ExitCode == 0 {
				t.Fatalf("project plan exited 0 with scalar %s", tc.key)
			}
			want := tc.key + " must be a table, got String"
			if !strings.Contains(result.Stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, result.Stderr)
			}
		})
	}
}

// 12. test_outside_the_run_strips_keroack_execution (LIGHT, 1 item)
func TestProjChkOutsideTheRunStripsKeroackExecution(t *testing.T) {
	t.Parallel()
	got := infratest.OutsideTheRun(map[string]string{"KEROACK_EXECUTION": "estate", "KEEP": "1"})
	want := map[string]string{"KEEP": "1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("OutsideTheRun = %#v, want %#v", got, want)
	}
}

// 13. test_a_landing_plan_keeps_every_lane_its_map_records_whatever_its_base (3 items)
func TestHeavyProjChkLandingPlanKeepsEveryLaneItsMapRecordsWhateverItsBase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		base string
	}{
		{"HEAD~1", "HEAD~1"},
		{"empty", ""},
		{"no-such-ref", "no-such-ref"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := projChkComponentFixture(t, t.TempDir())
			lanes, planned := infratest.PlannedLanes(t, fx.root, fx.env, infratest.LaneOptions{Act: true, Trigger: "landing", Base: tc.base})
			if planned.ExitCode != 0 {
				t.Fatalf("plan failed: %s", planned.Stderr)
			}
			want := []string{
				"quality-python",
				"quality",
				"quality-sub",
				"test-python-contract",
				"test-sub-contract",
				"test-python-heavy",
				"test-sub-heavy",
			}
			if got := projChkLaneIDs(lanes); !slices.Equal(got, want) {
				t.Fatalf("lanes = %v, want %v", got, want)
			}
		})
	}
}

// 14. test_a_candidate_lane_runs_the_hooks_on_what_its_change_touches
func TestHeavyProjChkCandidateLaneRunsTheHooksOnWhatItsChangeTouches(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	projChkRecordMap(t, fx.root, fx.env)
	infratest.WriteText(t, filepath.Join(fx.root, "src", "b.py"), "B = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "b changes")
	_ = os.Remove(fx.log)

	for _, trigger := range []string{"candidate", "landing"} {
		_ = os.Remove(fx.log)
		res := infratest.RunLaneAction(t, fx.root, fx.env, "quality", infratest.LaneOptions{Act: true, Trigger: trigger, Base: base})
		if res.ExitCode != 0 {
			t.Fatalf("%s failed:\nstdout:\n%s\nstderr:\n%s", trigger, res.Stdout, res.Stderr)
		}
		want := [][]string{{"--from-ref", base, "--to-ref", "HEAD", "--show-diff-on-failure"}}
		if got := projChkHookRuns(t, fx.log); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s hook runs = %#v, want %#v", trigger, got, want)
		}
	}
	for _, pair := range [][2]string{{"candidate", ""}, {"weekly", base}} {
		trigger, since := pair[0], pair[1]
		_ = os.Remove(fx.log)
		res := infratest.RunLaneAction(t, fx.root, fx.env, "quality", infratest.LaneOptions{Act: true, Trigger: trigger, Base: since})
		if res.ExitCode != 0 {
			t.Fatalf("%s failed:\nstdout:\n%s\nstderr:\n%s", trigger, res.Stdout, res.Stderr)
		}
		want := [][]string{{"--all-files", "--show-diff-on-failure"}}
		if got := projChkHookRuns(t, fx.log); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s hook runs = %#v, want %#v", trigger, got, want)
		}
	}
}

// 15. test_a_candidate_lane_runs_only_the_selected_test_files_and_reports_the_counts
func TestHeavyProjChkCandidateLaneRunsOnlyTheSelectedTestFilesAndReportsTheCounts(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	tree := projChkRecordMap(t, fx.root, fx.env)
	infratest.WriteText(t, filepath.Join(fx.root, "src", "b.py"), "B = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "b changes")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	wantRuns := [][]string{projChkLightTests, append(slices.Clone(projChkLightTests), "tests/test_b.py")}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, wantRuns) {
		t.Fatalf("pytest runs:\ngot:  %#v\nwant: %#v", got, wantRuns)
	}
	projChkAssertJSONValueEqual(t, projChkPrinted(t, res.Stderr, "selection"), fmt.Sprintf(`[{
		"scope": "mapped_tests",
		"selected": 2,
		"total": 5,
		"units": [1, 2],
		"why": "map",
		"map": %q,
		"drift": 0,
		"uncounted": [],
		"new": [],
		"files": ["tests/test_b.py"]
	}]`, tree[:12]))
	selIdx := strings.Index(res.Stderr, "selection {")
	laneIdx := strings.Index(res.Stderr, "lane: uv run --offline")
	if selIdx < 0 || laneIdx < 0 || selIdx >= laneIdx {
		t.Fatalf("expected 'selection {' before 'lane: uv run --offline' in stderr:\n%s", res.Stderr)
	}
}

// 16. test_a_candidate_lane_without_a_map_runs_the_reached_parts_and_says_why
func TestHeavyProjChkCandidateLaneWithoutAMapRunsTheReachedPartsAndSaysWhy(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	infratest.WriteText(t, filepath.Join(fx.root, "src", "b.py"), "B = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "b changes")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	wantRuns := [][]string{projChkLightTests, projChkLightTests}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, wantRuns) {
		t.Fatalf("pytest runs:\ngot:  %#v\nwant: %#v", got, wantRuns)
	}
	projChkAssertJSONValueEqual(t, projChkPrinted(t, res.Stderr, "selection"), `[{
		"scope": "mapped_tests",
		"selected": null,
		"total": null,
		"units": null,
		"why": "no map",
		"map": null,
		"drift": null,
		"uncounted": [""],
		"new": []
	}]`)
}

// 17. test_a_candidate_lane_reports_new_test_files_without_assuming_their_counts
func TestHeavyProjChkCandidateLaneReportsNewTestFilesWithoutAssumingTheirCounts(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	tree := projChkRecordMap(t, fx.root, fx.env)
	infratest.WriteText(t, filepath.Join(fx.root, "tests", "test_new.py"), "def test_new():\n    pass\n")
	infratest.Git(t, fx.root, "add", "tests/test_new.py")
	infratest.Git(t, fx.root, "commit", "-qm", "a new test")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	wantRuns := [][]string{projChkLightTests, append(slices.Clone(projChkLightTests), "tests/test_new.py")}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, wantRuns) {
		t.Fatalf("pytest runs:\ngot:  %#v\nwant: %#v", got, wantRuns)
	}
	projChkAssertJSONValueEqual(t, projChkPrinted(t, res.Stderr, "selection"), fmt.Sprintf(`[{
		"scope": "mapped_tests",
		"selected": 0,
		"total": 5,
		"units": [0, 2],
		"why": "map",
		"map": %q,
		"drift": 0,
		"uncounted": [],
		"new": ["tests/test_new.py"],
		"files": ["tests/test_new.py"]
	}]`, tree[:12]))
}

// 18. test_a_lane_reports_mapped_drift_counts_while_an_uncounted_go_part_runs_whole
func TestHeavyProjChkLaneReportsMappedDriftCountsWhileAnUncountedGoPartRunsWhole(t *testing.T) {
	t.Parallel()
	files := make(map[string]string, len(projChkSelectedProject)+41)
	for k, v := range projChkSelectedProject {
		files[k] = v
	}
	extraNames := make([]string, 41)
	for i := range 41 {
		name := fmt.Sprintf("tests/test_%02d.py", i)
		extraNames[i] = name
		files[name] = "def test_extra():\n    pass\n"
	}
	fx := projChkSelectionFixture(t, t.TempDir(), files)
	marker := filepath.Join(fx.root, ".keroack", "project.toml")
	infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[components.engine]\npath = \"engine\"\n")
	infratest.WriteText(t, filepath.Join(fx.root, "engine", "go.mod"), "module example\n\ngo 1.27\n")
	infratest.WriteText(t, filepath.Join(fx.root, "engine", "engine.go"), "package engine\n")
	infratest.Git(t, fx.root, "add", "-A")
	infratest.Git(t, fx.root, "commit", "-qm", "an unrecorded Go part")

	tree := projChkRecordMap(t, fx.root, fx.env)
	mapFile := filepath.Join(fx.env["KEROACK_CACHE_IMPACT_PATH"], "example", tree, "map-2.json")
	impact := infratest.ReadJSONMap(t, mapFile)
	parts := impact["parts"].(map[string]any)
	rootPart := parts[""].(map[string]any)
	units := rootPart["units"].(map[string]any)
	paths := impact["paths"].([]any)
	edges := impact["edges"].([]any)
	for index, name := range extraNames {
		count := 3
		if index < 11 {
			count = 4
		}
		units[name] = map[string]any{"light": count}
		paths = append(paths, name)
		edges = append(edges, []any{})
	}
	impact["paths"] = paths
	impact["edges"] = edges
	infratest.WriteJSON(t, mapFile, impact)

	infratest.WriteText(t, filepath.Join(fx.root, "src", "a.py"), "A = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "drift from the map")
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	infratest.WriteText(t, filepath.Join(fx.root, "engine", "engine.go"), "package engine\n\nconst changed = true\n")
	infratest.Git(t, fx.root, "commit", "-qam", "change the Go part")

	infratest.WriteStub(t, fx.binDir, "go", `#!/bin/bash
if [[ "$1" == env ]]; then printf "%s\n" "$UV_CACHE_DIR"; exit; fi
(IFS=$'\t'; printf "go\t%s\n" "$*") >> "$CHECK_LOG"
`)
	infratest.WriteStub(t, fx.binDir, "golangci-lint", "#!/bin/bash\n")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, [][]string{projChkLightTests}) {
		t.Fatalf("pytest runs = %#v, want [%#v]", got, projChkLightTests)
	}
	engineRes := infratest.RunLaneAction(t, fx.root, fx.env, "quality-engine", infratest.LaneOptions{Act: true, Base: base})
	if engineRes.ExitCode != 0 {
		t.Fatalf("quality-engine failed: %s", engineRes.Stderr)
	}
	wantGoTest := "go\ttest\t-count=1\t-short\t-skip\t^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)\t./...\t-json"
	if !slices.Contains(projChkReadLines(t, fx.log), wantGoTest) {
		t.Fatalf("expected %q in %v", wantGoTest, projChkReadLines(t, fx.log))
	}
	selections := projChkPrinted(t, res.Stderr, "selection")
	if len(selections) != 1 {
		t.Fatalf("expected 1 selection line, got %d: %v", len(selections), selections)
	}
	selection := selections[0]
	subset := map[string]any{
		"selected": selection["selected"],
		"total":    selection["total"],
		"units":    selection["units"],
		"map":      selection["map"],
		"drift":    selection["drift"],
	}
	projChkAssertJSONValueEqual(t, subset, fmt.Sprintf(`{
		"selected": 0,
		"total": 139,
		"units": [0, 43],
		"map": %q,
		"drift": 1
	}`, tree[:12]))
	projChkAssertJSONValueEqual(t, selection["uncounted"], `[]`)
	engineSelections := projChkPrinted(t, engineRes.Stderr, "selection")
	var engineUncounted []any
	for _, each := range engineSelections {
		engineUncounted = append(engineUncounted, each["uncounted"])
	}
	projChkAssertJSONValueEqual(t, engineUncounted, `[["engine"]]`)
}

// 19. test_a_part_with_no_selected_test_runs_no_test_lane
func TestHeavyProjChkPartWithNoSelectedTestRunsNoTestLane(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	projChkRecordMap(t, fx.root, fx.env)
	infratest.WriteText(t, filepath.Join(fx.root, "README.md"), "Read by no test.\n")
	infratest.Git(t, fx.root, "add", "README.md")
	infratest.Git(t, fx.root, "commit", "-qm", "a readme")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	if strings.Contains(res.Stderr, "lane: uv run --offline") {
		t.Fatalf("unexpected test lane invocation in stderr:\n%s", res.Stderr)
	}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, [][]string{projChkLightTests}) {
		t.Fatalf("pytest runs = %#v, want collection alone", got)
	}
	syncCount := 0
	for _, line := range projChkReadLines(t, fx.log) {
		if line == "uv\tsync\t--locked" {
			syncCount++
		}
	}
	if syncCount != 1 {
		t.Fatalf("expected 1 uv sync, got %d", syncCount)
	}
	selections := projChkPrinted(t, res.Stderr, "selection")
	if len(selections) != 1 {
		t.Fatalf("expected 1 selection line, got %d", len(selections))
	}
	projChkAssertJSONValueEqual(t, map[string]any{
		"selected": selections[0]["selected"],
		"files":    selections[0]["files"],
	}, `{"selected": 0, "files": []}`)
}

// 20. test_a_light_lane_proves_modes_with_an_empty_selection
func TestHeavyProjChkLightLaneProvesModesWithAnEmptySelection(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	projChkRecordMap(t, fx.root, fx.env)
	infratest.WriteText(t, filepath.Join(fx.root, "README.md"), "Read by no test.\n")
	infratest.Git(t, fx.root, "add", "README.md")
	infratest.Git(t, fx.root, "commit", "-qm", "a readme")

	env := infratest.MergeEnv(fx.env, map[string]string{
		"PROJCHK_MODE_CHECK_OVERRIDE": "printf '%s\\n' proof-tail >&2; exit 79",
	})
	res := infratest.RunLaneAction(t, fx.root, env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 79 {
		t.Fatalf("exit = %d, want 79:\n%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "proof-tail") {
		t.Fatalf("stderr missing proof-tail:\n%s", res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(fx.root, ".cache", "lanes", "quality-python.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no lane report when selection is empty")
	}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, [][]string{projChkLightTests}) {
		t.Fatalf("pytest runs = %#v, want collection alone", got)
	}
	selections := projChkPrinted(t, res.Stderr, "selection")
	if len(selections) != 1 {
		t.Fatalf("expected 1 selection line, got %d", len(selections))
	}
	projChkAssertJSONValueEqual(t, map[string]any{
		"selected": selections[0]["selected"],
		"files":    selections[0]["files"],
	}, `{"selected": 0, "files": []}`)
}

// 21. test_a_candidate_lane_says_what_moving_the_infra_pin_reaches
func TestHeavyProjChkCandidateLaneSaysWhatMovingTheInfraPinReaches(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	projChkRecordMap(t, fx.root, fx.env)
	infra := filepath.Join(fx.root, "third_party", "keroack", "infra")
	infratest.WriteText(t, filepath.Join(infra, "docs", "pins.md"), "Read by no consumer test.\n")
	infratest.Git(t, infra, "add", "docs/pins.md")
	infratest.Git(t, infra, "commit", "-qm", "docs")
	infratest.Git(t, fx.root, "add", "third_party/keroack/infra")
	infratest.Git(t, fx.root, "commit", "-qm", "move the pin")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	if strings.Contains(res.Stderr, "lane: uv run --offline") {
		t.Fatalf("unexpected test lane invocation:\n%s", res.Stderr)
	}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, [][]string{projChkLightTests}) {
		t.Fatalf("pytest runs = %#v, want collection alone", got)
	}
	selections := projChkPrinted(t, res.Stderr, "selection")
	if len(selections) != 1 {
		t.Fatalf("expected 1 selection line, got %d", len(selections))
	}
	projChkAssertJSONValueEqual(t, selections[0]["pin"], `{"reach": "plan", "by": "docs/pins.md"}`)
}

// 22. test_a_lane_run_expands_no_selection
func TestHeavyProjChkLaneRunExpandsNoSelection(t *testing.T) {
	t.Parallel()
	fx := projChkSelectionFixture(t, t.TempDir(), nil)
	projChkRecordMap(t, fx.root, fx.env)
	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Trigger: "landing"})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, [][]string{projChkLightTests, projChkLightTests}) {
		t.Fatalf("pytest runs = %#v, want two full runs", got)
	}
	if sel := projChkPrinted(t, res.Stderr, "selection"); len(sel) != 0 {
		t.Fatalf("expected no selection lines, got %v", sel)
	}
}

// 23. test_a_candidate_without_a_base_runs_its_lanes_whole_and_records_their_map
func TestHeavyProjChkCandidateWithoutABaseRunsItsLanesWholeAndRecordsTheirMap(t *testing.T) {
	t.Parallel()
	fx, family := projChkRecordingFixture(t, t.TempDir())
	tree := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD^{tree}").Stdout)
	results := projChkRecordHead(t, fx.root, fx.env)
	impacts := projChkPrinted(t, results[1].Stderr, "impact")
	var gotImpacts []map[string]any
	for _, line := range impacts {
		gotImpacts = append(gotImpacts, map[string]any{
			"tree":  line["tree"],
			"full":  line["full"],
			"from":  line["from"],
			"units": line["units"],
		})
	}
	projChkAssertJSONValueEqual(t, gotImpacts, fmt.Sprintf(`[{"tree": %q, "full": true, "from": null, "units": 3}]`, tree))

	impact := infratest.ReadJSONMap(t, filepath.Join(family, tree, "map-2.json"))
	parts := impact["parts"].(map[string]any)
	rootPart := parts[""].(map[string]any)
	projChkAssertJSONValueEqual(t, rootPart["units"], `{
		"tests/test_a.py": {"light": 1},
		"tests/test_b.py": {"light": 1},
		"tests/test_c.py": {"contract": 1}
	}`)
	rawPaths := impact["paths"].([]any)
	paths := make([]string, len(rawPaths))
	for i, p := range rawPaths {
		paths[i] = fmt.Sprint(p)
	}
	reads := map[string]map[string]bool{}
	for node, rawTargets := range impact["edges"].([]any) {
		set := map[string]bool{}
		for _, target := range rawTargets.([]any) {
			set[paths[int(target.(float64))]] = true
		}
		reads[paths[node]] = set
	}
	if !reads["tests/test_a.py"]["pkg/a.py"] || !reads["tests/test_a.py"]["tests/conftest.py"] {
		t.Fatalf("tests/test_a.py reads missing pkg/a.py or tests/conftest.py: %v", reads["tests/test_a.py"])
	}
	if !reads["tests/test_b.py"]["pkg/b.py"] || !reads["tests/test_b.py"]["tests/conftest.py"] {
		t.Fatalf("tests/test_b.py reads missing pkg/b.py or tests/conftest.py: %v", reads["tests/test_b.py"])
	}
	if reads["tests/test_b.py"]["pkg/a.py"] {
		t.Fatalf("tests/test_b.py should not directly read pkg/a.py: %v", reads["tests/test_b.py"])
	}
	if !reads["pkg/b.py"]["pkg/a.py"] {
		t.Fatalf("pkg/b.py reads missing pkg/a.py: %v", reads["pkg/b.py"])
	}
}

// 24. test_a_candidates_lanes_select_run_and_record_their_own_tests
func TestHeavyProjChkCandidatesLanesSelectRunAndRecordTheirOwnTests(t *testing.T) {
	t.Parallel()
	fx, family := projChkRecordingFixture(t, t.TempDir())
	projChkRecordHead(t, fx.root, fx.env)
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	mapped := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD^{tree}").Stdout)
	infratest.WriteText(t, filepath.Join(fx.root, "pkg", "b.py"), "B = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "b changes")
	tree := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD^{tree}").Stdout)
	_ = os.Remove(fx.log)

	light := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if light.ExitCode != 0 {
		t.Fatalf("quality-python failed:\nstdout:\n%s\nstderr:\n%s", light.Stdout, light.Stderr)
	}
	selections := projChkPrinted(t, light.Stderr, "selection")
	if len(selections) != 1 {
		t.Fatalf("expected 1 selection line, got %d: %v", len(selections), selections)
	}
	selection := selections[0]
	projChkAssertJSONValueEqual(t, map[string]any{
		"scope": selection["scope"],
		"why":   selection["why"],
		"map":   selection["map"],
		"drift": selection["drift"],
	}, fmt.Sprintf(`{"scope": "mapped_tests", "why": "map", "map": %q, "drift": 0}`, mapped[:12]))
	wantKeys := []string{"drift", "files", "map", "new", "scope", "selected", "total", "uncounted", "units", "why"}
	gotKeys := make([]string, 0, len(selection))
	for k := range selection {
		gotKeys = append(gotKeys, k)
	}
	slices.Sort(gotKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("selection keys = %v, want %v (selection=%v)", gotKeys, wantKeys, selection)
	}
	filesSet := projChkStringSet(selection["files"].([]any))
	if !filesSet["tests/test_b.py"] {
		t.Fatalf("expected tests/test_b.py in selection files: %v", selection)
	}
	if !strings.Contains(light.Stderr, "map not recorded (") || !strings.Contains(light.Stderr, "waiting for :contract") {
		t.Fatalf("expected waiting-for-contract notice in stderr:\n%s", light.Stderr)
	}
	mapPath := filepath.Join(family, tree, "map-2.json")
	if _, err := os.Stat(mapPath); !os.IsNotExist(err) {
		t.Fatalf("map should not exist yet before contract lane runs")
	}

	contract := infratest.RunLaneAction(t, fx.root, fx.env, "test-python-contract", infratest.LaneOptions{Act: true, Base: base})
	if contract.ExitCode != 0 {
		t.Fatalf("test-python-contract failed:\nstdout:\n%s\nstderr:\n%s", contract.Stdout, contract.Stderr)
	}
	wantRuns := [][]string{
		projChkLightTests,
		append(slices.Clone(projChkLightTests), "tests/test_b.py"),
		projChkContractTests,
	}
	if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, wantRuns) {
		t.Fatalf("pytest runs:\ngot:  %#v\nwant: %#v", got, wantRuns)
	}
	if strings.Contains(contract.Stderr, "map not recorded") {
		t.Fatalf("unexpected map-not-recorded in contract stderr:\n%s", contract.Stderr)
	}
	var gotImpacts []map[string]any
	for _, line := range projChkPrinted(t, contract.Stderr, "impact") {
		gotImpacts = append(gotImpacts, map[string]any{"tree": line["tree"], "full": line["full"]})
	}
	projChkAssertJSONValueEqual(t, gotImpacts, fmt.Sprintf(`[{"tree": %q, "full": false}]`, tree))
	if info, err := os.Stat(mapPath); err != nil || info.IsDir() {
		t.Fatalf("expected merged map file at %s: %v", mapPath, err)
	}
}

// 25. test_a_lane_runs_what_its_stage_selects (2 items)
func TestHeavyProjChkLaneRunsWhatItsStageSelects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		trigger string
		changed string
		runs    [][]string
	}{
		{"candidate-README.md", "candidate", "README.md", [][]string{projChkLightTests}},
		{"weekly-pkg/b.py", "weekly", "pkg/b.py", [][]string{projChkLightTests, projChkLightTests}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx, _ := projChkRecordingFixture(t, t.TempDir())
			projChkRecordHead(t, fx.root, fx.env)
			base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
			infratest.WriteText(t, filepath.Join(fx.root, filepath.FromSlash(tc.changed)), "B = 2\n")
			infratest.Git(t, fx.root, "add", "-A")
			infratest.Git(t, fx.root, "commit", "-qm", "a change")
			_ = os.Remove(fx.log)

			res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Trigger: tc.trigger, Base: base})
			if res.ExitCode != 0 {
				t.Fatalf("quality-python failed:\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
			}
			if got := projChkPytestRuns(t, fx.log); !reflect.DeepEqual(got, tc.runs) {
				t.Fatalf("pytest runs:\ngot:  %#v\nwant: %#v", got, tc.runs)
			}
			if !strings.Contains(res.Stderr, "map not recorded") {
				t.Fatalf("expected 'map not recorded' in stderr:\n%s", res.Stderr)
			}
		})
	}
}

// 26. test_a_lane_collects_its_tests_as_confined_as_it_runs_them
func TestHeavyProjChkLaneCollectsItsTestsAsConfinedAsItRunsThem(t *testing.T) {
	t.Parallel()
	fx, _ := projChkRecordingFixture(t, t.TempDir())
	written := filepath.Join(fx.root, "collected")
	conftest := filepath.Join(fx.root, "tests", "conftest.py")
	quotedWritten, err := json.Marshal(written)
	if err != nil {
		t.Fatalf("marshal path: %v", err)
	}
	infratest.WriteText(t, conftest, infratest.ReadText(t, conftest)+
		"\n\ntry:\n"+
		fmt.Sprintf("    with open(%s, 'a', encoding='utf-8') as stream:\n", string(quotedWritten))+
		"        stream.write(__import__('os').environ.get('PYTEST_ADDOPTS', '') + '\\n')\n"+
		"except OSError:\n    pass\n")
	infratest.Git(t, fx.root, "commit", "-qam", "a conftest that writes")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed:\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	runs := projChkPytestRuns(t, fx.log)
	if len(runs) == 0 || !slices.Equal(runs[0], projChkLightTests) {
		t.Fatalf("first pytest run = %v, want %v", runs, projChkLightTests)
	}
	if _, statErr := os.Stat(written); !os.IsNotExist(statErr) {
		t.Fatalf("conftest wrote into checkout during collection: %q", infratest.ReadText(t, written))
	}
}

// 27. test_a_candidate_without_a_map_to_update_records_none
func TestHeavyProjChkCandidateWithoutAMapToUpdateRecordsNone(t *testing.T) {
	t.Parallel()
	fx, family := projChkRecordingFixture(t, t.TempDir())
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	infratest.WriteText(t, filepath.Join(fx.root, "pkg", "b.py"), "B = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "b changes")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed:\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	if impacts := projChkPrinted(t, res.Stderr, "impact"); len(impacts) != 0 {
		t.Fatalf("expected no impact lines, got %v", impacts)
	}
	if _, err := os.Stat(family); !os.IsNotExist(err) {
		t.Fatalf("impact family directory should not exist: %s", family)
	}
}

// 28. test_a_candidate_lane_whose_recording_fails_passes_and_says_why
func TestHeavyProjChkCandidateLaneWhoseRecordingFailsPassesAndSaysWhy(t *testing.T) {
	t.Parallel()
	fx, family := projChkRecordingFixture(t, t.TempDir())
	projChkRecordHead(t, fx.root, fx.env)
	infra := filepath.Join(fx.root, "third_party", "keroack", "infra")
	infratest.WriteExecutable(t, filepath.Join(infra, "provision", "packages.sh"),
		"#!/bin/bash\nset -euo pipefail\n"+
			`if [[ "${1:-}" == project && "${2:-}" == impact && " $* " == *" --merge "* ]]; then`+"\n"+
			`  printf 'error: recording %s did not complete\n' "$(printf 'x%.0s' {1..2000})" >&2`+"\n"+
			"  exit 1\nfi\n"+
			strings.TrimPrefix(projChkEngineRoute(t), "#!/bin/bash\n"),
	)
	infratest.Git(t, infra, "add", "provision/packages.sh")
	infratest.Git(t, infra, "commit", "-qm", "a failing merge")
	pin := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout)
	infratest.Git(t, fx.root, "update-index", "--add", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
	infratest.Git(t, fx.root, "commit", "-qm", "pin a failing merge")
	base := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD").Stdout)
	infratest.WriteText(t, filepath.Join(fx.root, "pkg", "b.py"), "B = 2\n")
	infratest.Git(t, fx.root, "commit", "-qam", "b changes")

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Base: base})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed:\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	var lines []string
	for _, line := range projChkSplitLines(res.Stderr) {
		if strings.HasPrefix(line, "map not recorded (") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("expected 1 'map not recorded (' line, got %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "error: recording x") {
		t.Fatalf("expected 'error: recording x' in %q", lines[0])
	}
	if len(lines[0]) > 400 {
		t.Fatalf("line too long (%d > 400): %q", len(lines[0]), lines[0])
	}
	tree := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "HEAD^{tree}").Stdout)
	if _, err := os.Stat(filepath.Join(family, tree)); !os.IsNotExist(err) {
		t.Fatalf("failed merge should leave no map directory for %s", tree)
	}
}

// 29. test_a_lane_that_does_not_block_reports_its_tests_failure_and_passes
func TestHeavyProjChkLaneThatDoesNotBlockReportsItsTestsFailureAndPasses(t *testing.T) {
	t.Parallel()
	fx := projChkModedFixture(t, t.TempDir())
	failing := infratest.MergeEnv(fx.env, map[string]string{"FAIL_ARGUMENT": "pytest"})
	quarantine := infratest.MergeEnv(failing, map[string]string{"KEROACK_LANE": "test-python-quarantine"})
	res := infratest.RunLaneAction(t, fx.root, quarantine, "test-python-quarantine", infratest.LaneOptions{Act: true})
	if res.ExitCode != 0 {
		t.Fatalf("quarantine lane should pass on test failure, got exit %d: %s", res.ExitCode, res.Stderr)
	}
	res = infratest.RunLaneAction(t, fx.root, failing, "test-python-heavy", infratest.LaneOptions{Act: true, Trigger: "landing"})
	if res.ExitCode != 1 {
		t.Fatalf("blocking heavy lane exit = %d, want 1: %s", res.ExitCode, res.Stderr)
	}
}

// 30. test_a_billable_lane_runs_with_the_grant (2 items)
func TestHeavyProjChkBillableLaneRunsWithTheGrant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		grantEnv map[string]string
		trigger  string
	}{
		{"candidate", map[string]string{"KEROACK_BILLABLE_TESTS": "1"}, "candidate"},
		{"release", map[string]string{"KEROACK_BILLABLE_TESTS": "1", "KEROACK_BILLABLE_BUDGET_USD": "0.5"}, "release"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := projChkModedFixture(t, t.TempDir())
			env := infratest.MergeEnv(fx.env, tc.grantEnv)
			res := infratest.RunLaneAction(t, fx.root, env, "test-python-billable", infratest.LaneOptions{Act: true, Trigger: tc.trigger})
			if res.ExitCode != 0 {
				t.Fatalf("billable lane failed: %s", res.Stderr)
			}
			want := []string{
				"uv\tsync\t--locked",
				"uv\trun\t--no-sync\tpytest\t-p\tno:cacheprovider\t--reruns\t1\t-m\tbillable and not quarantine",
			}
			if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
				t.Fatalf("commands = %#v, want %#v", got, want)
			}
		})
	}
}

// 31. test_a_light_lanes_tests_run_without_the_network
func TestHeavyProjChkLightLanesTestsRunWithoutTheNetwork(t *testing.T) {
	t.Parallel()
	pythonExe := projChkPythonExe(t)
	fx := projChkNewFixture(t, t.TempDir(), "python-workspace", "", "", nil)
	infratest.WriteStub(t, fx.binDir, "uv", fmt.Sprintf(`#!/bin/bash
[[ "$*" == "run --offline --no-sync pytest -p no:cacheprovider" ]] || exit 0
exec %s -c '
import errno, os, socket
try:
    socket.create_connection(("192.0.2.1", 9), timeout=2)
    outcome = "reached"
except OSError as error:
    outcome = "unreachable" if error.errno == errno.ENETUNREACH else "other"
with open(os.environ["CHECK_LOG"], "a") as log:
    log.write(outcome + "\n")
'
`, infratest.ShellQuote(pythonExe)))

	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-python", infratest.LaneOptions{Act: true, Trigger: "landing"})
	if res.ExitCode != 0 {
		t.Fatalf("quality-python failed: %s", res.Stderr)
	}
	if strings.Contains(res.Stderr, "CPU") {
		t.Fatalf("unexpected CPU diagnostic in stderr:\n%s", res.Stderr)
	}
	if runtime.GOOS == "linux" {
		want := []string{"unreachable", "unreachable"}
		if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
			t.Fatalf("outcomes = %v, want %v", got, want)
		}
	} else if !strings.Contains(res.Stderr, "only Linux takes the network away") {
		t.Fatalf("expected non-Linux network notice in stderr:\n%s", res.Stderr)
	}
}

// 32. test_a_contract_lanes_tests_write_their_scratch_and_temporary_directory_alone
func TestHeavyProjChkContractLanesTestsWriteTheirScratchAndTemporaryDirectoryAlone(t *testing.T) {
	t.Parallel()
	pythonExe := projChkPythonExe(t)
	base := t.TempDir()
	fx := projChkModedFixture(t, base)
	cache := filepath.Join(base, "uv cache")
	infratest.WriteStub(t, fx.binDir, "uv", fmt.Sprintf(`#!/bin/bash
[[ "$*" == *"(contract and not billable) or cassette"* ]] || exit 0
printf %%s %s > "$KEROACK_REPORT"
exec %s -c '
import os, pathlib, tempfile
def outcome(path):
    try:
        pathlib.Path(path).write_text("kept")
        return "written"
    except OSError:
        return "refused"
print("scratch", outcome(os.path.join(os.environ["UV_CACHE_DIR"], "kept")))
print("temporary", outcome(os.path.join(tempfile.gettempdir(), "kept")))
print("checkout", outcome("kept"))
print("marked", os.environ.get("KEROACK_READ_ONLY"))
'
`, infratest.ShellQuote(projChkRanJSON), infratest.ShellQuote(pythonExe)))

	env := infratest.MergeEnv(fx.env, map[string]string{"UV_CACHE_DIR": cache})
	res := infratest.RunLaneAction(t, fx.root, env, "test-python-contract", infratest.LaneOptions{Act: true, Trigger: "landing"})
	if res.ExitCode != 0 {
		t.Fatalf("test-python-contract failed: %s", res.Stderr)
	}
	if runtime.GOOS == "linux" {
		want := []string{
			"scratch written", "temporary written", "checkout refused", "marked 1",
			"scratch written", "temporary written", "checkout refused", "marked 1",
		}
		if got := projChkSplitLines(res.Stdout); !slices.Equal(got, want) {
			t.Fatalf("stdout lines:\ngot:  %#v\nwant: %#v", got, want)
		}
		if _, err := os.Stat(filepath.Join(fx.root, "kept")); !os.IsNotExist(err) {
			t.Fatalf("checkout file should not exist")
		}
	} else if !strings.Contains(res.Stderr, "only Linux withholds writes") {
		t.Fatalf("expected non-Linux read-only notice in stderr:\n%s", res.Stderr)
	}
}

// 33. test_python_plan_exports_the_project_tools
func TestHeavyProjChkPythonPlanExportsTheProjectTools(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "python-workspace", "", "rsync node go", nil)
	lanes, planned := infratest.PlannedLanes(t, fx.root, fx.env, infratest.LaneOptions{Act: false})
	if planned.ExitCode != 0 {
		t.Fatalf("plan failed: %s", planned.Stderr)
	}
	wantIDs := []string{"quality-python", "quality", "test-python-contract"}
	if got := projChkLaneIDs(lanes); !slices.Equal(got, wantIDs) {
		t.Fatalf("lane ids = %v, want %v", got, wantIDs)
	}
	var qualityPy map[string]any
	for _, lane := range lanes {
		if lane["id"] == "quality-python" {
			qualityPy = lane
			break
		}
	}
	projChkAssertJSONValueEqual(t, qualityPy["capabilities"], `["go", "node", "python", "rsync", "uv"]`)
}

// 34. test_plan_names_each_lane_and_runs_them_one_at_a_time_under_act (2 items)
func TestHeavyProjChkPlanNamesEachLaneAndRunsThemOneAtATimeUnderAct(t *testing.T) {
	t.Parallel()
	cases := []struct {
		execution string
		targets   []string
		deferred  []string
	}{
		{"hosted", []string{"ios", "linux", "web"}, []string{}},
		{"act", []string{"linux", "web"}, []string{"build-ios"}},
	}
	for _, tc := range cases {
		t.Run(tc.execution, func(t *testing.T) {
			t.Parallel()
			modes := []string{"contract", "heavy", "host", "e2e", "billable", "quarantine"}
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "ios linux web", "", modes)
			projChkRustComponent(t, fx.root)
			marker := filepath.Join(fx.root, ".keroack", "project.toml")
			infratest.WriteText(t, marker, infratest.ReadText(t, marker)+
				`modes = ["contract", "heavy", "host", "e2e", "billable", "quarantine"]`+"\n")

			packages := filepath.Join(fx.root, "third_party", "keroack", "infra", "provision", "packages.sh")
			planRes := infratest.RunBash(t, infratest.CmdOptions{Dir: fx.root, Env: fx.env},
				packages, "project", "plan", "--root", fx.root, "--execution", tc.execution)
			var plan map[string]any
			if err := json.Unmarshal([]byte(planRes.Stdout), &plan); err != nil {
				t.Fatalf("unmarshal plan: %v\n%s", err, planRes.Stdout)
			}

			ids := []string{"quality-flutter", "quality"}
			for _, target := range tc.targets {
				ids = append(ids, "build-"+target)
			}
			ids = append(ids, "quality-server")
			for _, mode := range modes {
				ids = append(ids, "test-flutter-"+mode, "test-server-"+mode)
			}
			rawLanes := plan["lanes"].([]any)
			lanes := make([]map[string]any, len(rawLanes))
			for i, raw := range rawLanes {
				lanes[i] = raw.(map[string]any)
			}
			if got := projChkLaneIDs(lanes); !slices.Equal(got, ids) {
				t.Fatalf("lane ids:\ngot:  %v\nwant: %v", got, ids)
			}
			deferredJSON, _ := json.Marshal(tc.deferred)
			projChkAssertJSONValueEqual(t, plan["deferred"], string(deferredJSON))
			if int(plan["expected_lanes"].(float64)) != len(ids) {
				t.Fatalf("expected_lanes = %v, want %d", plan["expected_lanes"], len(ids))
			}
			wantParallel := len(ids)
			if tc.execution == "act" {
				wantParallel = 1
			}
			if int(plan["max_parallel"].(float64)) != wantParallel {
				t.Fatalf("max_parallel = %v, want %d", plan["max_parallel"], wantParallel)
			}
			var component map[string]any
			for _, lane := range lanes {
				if lane["id"] == "quality-server" {
					component = lane
				}
				if _, hasProfile := lane["profile"]; hasProfile {
					t.Fatalf("unexpected profile field in lane %v", lane["id"])
				}
			}
			if component["name"] != "Rust (server)" || component["component"] != "server" || component["path"] != "server" {
				t.Fatalf("unexpected quality-server metadata: %v", component)
			}
			projChkAssertJSONValueEqual(t, component["capabilities"], `["jq", "rust"]`)
		})
	}
}

// 35. test_component_lane_runs_at_its_path_with_its_env
func TestHeavyProjChkComponentLaneRunsAtItsPathWithItsEnv(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "linux", "", nil)
	projChkRustComponent(t, fx.root)
	infratest.WriteStub(t, fx.binDir, "cargo", `#!/bin/bash
{ printf "%s\t%s\t%s" "$PWD" "$CARGO_INCREMENTAL" "$SCCACHE_BASEDIRS"; printf "\t%s" "$@"; printf "\n"; } >> "$CHECK_LOG"
`)
	res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-server", infratest.LaneOptions{Act: true})
	if res.ExitCode != 0 {
		t.Fatalf("quality-server failed: %s", res.Stderr)
	}
	server := infratest.BashPwd(t, filepath.Join(fx.root, "server"))
	checkout := infratest.BashPwd(t, fx.root)
	prefix := fmt.Sprintf("%s\t0\t%s\t", server, checkout)
	want := []string{
		prefix + "fmt\t--check",
		prefix + "test\t--workspace\t--locked\t--no-run",
		prefix + "clippy\t--workspace\t--all-targets\t--locked\t--config\tbuild.warnings=\"deny\"",
		prefix + "test\t--workspace\t--locked\t--offline\t--message-format=json",
	}
	for _, selection := range [][]string{
		{"contract_", "--skip", "host_", "--skip", "e2e_", "--skip", "billable", "--skip", "quarantine_"},
		{"--skip", "contract_", "--skip", "host_", "--skip", "e2e_", "--skip", "billable", "--skip", "quarantine_"},
		{"host_", "--skip", "e2e_", "--skip", "billable", "--skip", "quarantine_"},
		{"e2e_", "--skip", "billable", "--skip", "quarantine_"},
		{"billable", "--skip", "quarantine_"},
		{"quarantine_", "--skip", "billable"},
	} {
		want = append(want, prefix+"test\t--offline\t--workspace\t--locked\t--\t--list\t--ignored\t"+strings.Join(selection, "\t"))
	}
	if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
		t.Fatalf("cargo invocations:\ngot:  %#v\nwant: %#v", got, want)
	}
}

// 36. test_a_lane_runs_with_its_systems_environment_and_the_commits_time
func TestHeavyProjChkLaneRunsWithItsSystemsEnvironmentAndTheCommitsTime(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "linux", "", nil)
	projChkRustComponent(t, fx.root)
	infratest.WriteStub(t, fx.binDir, "cargo", `#!/bin/bash
printf "%s %s %s\n" "$TZ" "$PYTHONHASHSEED" "$SOURCE_DATE_EPOCH" >> "$CHECK_LOG"
`)
	env := infratest.MergeEnv(fx.env, map[string]string{"SOURCE_DATE_EPOCH": ""})
	res := infratest.RunLaneAction(t, fx.root, env, "quality-server", infratest.LaneOptions{Act: true})
	if res.ExitCode != 0 {
		t.Fatalf("quality-server failed: %s", res.Stderr)
	}
	committed := strings.TrimSpace(infratest.Git(t, fx.root, "log", "-1", "--format=%ct").Stdout)
	want := make([]string, 10)
	for i := range want {
		want[i] = fmt.Sprintf("UTC 0 %s", committed)
	}
	if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
		t.Fatalf("logged env lines = %v, want %v", got, want)
	}
}

// 37. test_rust_lane_rejects_unformatted_source_without_rewriting_it (2 items)
func TestHeavyProjChkRustLaneRejectsUnformattedSourceWithoutRewritingIt(t *testing.T) {
	// Mutates process env via t.Setenv; not parallel.
	infratest.RequireExecutable(t, "cargo", "Cargo is not installed")
	cases := []struct {
		name      string
		component bool
	}{
		{"standalone", false},
		{"component", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			persistent := filepath.Join(base, "persistent cargo family")
			retained := filepath.Join(persistent, "retained")
			infratest.WriteText(t, retained, "existing cache")
			t.Setenv("KEROACK_CACHE_CARGO_BUILD_PATH", persistent)
			t.Setenv("CARGO_BUILD_BUILD_DIR", filepath.Join(persistent, "{workspace-path-hash}"))

			starter, platforms := "rust-workspace", ""
			if tc.component {
				starter, platforms = "flutter-app", "linux"
			}
			fx := projChkNewFixture(t, base, starter, platforms, "", nil)
			for _, name := range []string{"CARGO_HOME", "RUSTUP_HOME", "RUSTUP_TOOLCHAIN"} {
				if val, ok := os.LookupEnv(name); ok {
					fx.env[name] = val
				}
			}
			buildDir := filepath.Join(base, "cargo-build")
			fx.env["KEROACK_CACHE_CARGO_BUILD_PATH"] = buildDir
			fx.env["CARGO_BUILD_BUILD_DIR"] = filepath.Join(buildDir, "{workspace-path-hash}")
			if tc.component {
				projChkRustComponent(t, fx.root)
			}
			workspace := fx.root
			lane := "quality-rust"
			if tc.component {
				workspace = filepath.Join(fx.root, "server")
				lane = "quality-server"
			}
			infratest.WriteText(t, filepath.Join(workspace, "Cargo.toml"), "[workspace]\nmembers = [\"fixture\"]\nresolver = \"3\"\n")
			crate := filepath.Join(workspace, "fixture")
			infratest.WriteText(t, filepath.Join(crate, "Cargo.toml"), "[package]\nname = \"formatting-fixture\"\nversion = \"0.1.0\"\nedition = \"2024\"\n")
			source := filepath.Join(crate, "src", "lib.rs")
			unformatted := []byte("pub fn answer()->u32{42}\n")
			infratest.WriteFile(t, source, unformatted, 0o644)
			infratest.RunCmd(t, infratest.CmdOptions{Dir: workspace, Env: fx.env}, "cargo", "generate-lockfile", "--offline")

			rejected := infratest.RunLaneAction(t, fx.root, fx.env, lane, infratest.LaneOptions{Act: true})
			if rejected.ExitCode == 0 {
				t.Fatalf("Rust lane accepted valid but unformatted source")
			}
			if !strings.Contains(rejected.Stderr, "lane: cargo fmt --check") {
				t.Fatalf("stderr missing cargo fmt --check:\n%s", rejected.Stderr)
			}
			if !strings.Contains(rejected.Stdout, "Diff in ") {
				t.Fatalf("stdout missing Diff in:\n%s", rejected.Stdout)
			}
			if strings.Contains(rejected.Stderr, "lane: cargo test") {
				t.Fatalf("cargo test must not run after fmt failure:\n%s", rejected.Stderr)
			}
			if gotBytes, err := os.ReadFile(source); err != nil || !bytes.Equal(gotBytes, unformatted) {
				t.Fatalf("source was modified: %q vs %q", gotBytes, unformatted)
			}
			var synchronized []string
			if _, err := os.Stat(fx.log); err == nil {
				synchronized = projChkReadLines(t, fx.log)
			}
			wantSync := []string{"uv\tsync\t--locked"}
			if tc.component {
				wantSync = nil
			}
			if !slices.Equal(synchronized, wantSync) {
				t.Fatalf("synchronized = %v, want %v", synchronized, wantSync)
			}

			infratest.RunCmd(t, infratest.CmdOptions{Dir: workspace, Env: fx.env}, "cargo", "fmt")
			formatted, err := os.ReadFile(source)
			if err != nil {
				t.Fatalf("read formatted source: %v", err)
			}
			if bytes.Equal(formatted, unformatted) {
				t.Fatalf("cargo fmt did not change source")
			}
			accepted := infratest.RunLaneAction(t, fx.root, fx.env, lane, infratest.LaneOptions{Act: true})
			if accepted.ExitCode != 0 {
				t.Fatalf("formatted lane failed:\nstdout:\n%s\nstderr:\n%s", accepted.Stdout, accepted.Stderr)
			}
			if gotBytes, err := os.ReadFile(source); err != nil || !bytes.Equal(gotBytes, formatted) {
				t.Fatalf("source changed during accepted run")
			}
			entries, err := os.ReadDir(persistent)
			if err != nil || len(entries) != 1 || entries[0].Name() != "retained" {
				t.Fatalf("temporary Rust fixture grew the caller's cache: %v (err=%v)", entries, err)
			}
			metaOut := infratest.RunCmd(t, infratest.CmdOptions{Dir: workspace, Env: fx.env},
				"cargo", "metadata", "--no-deps", "--offline", "--format-version=1").Stdout
			var meta map[string]any
			if err := json.Unmarshal([]byte(metaOut), &meta); err != nil {
				t.Fatalf("unmarshal cargo metadata: %v", err)
			}
			if !projChkIsRelativeTo(t, fmt.Sprint(meta["build_directory"]), buildDir) {
				t.Fatalf("build_directory %q is not relative to %q", meta["build_directory"], buildDir)
			}
		})
	}
}

// 38. test_rust_lane_fails_on_any_warning (2 items)
func TestHeavyProjChkRustLaneFailsOnAnyWarning(t *testing.T) {
	t.Parallel()
	infratest.RequireExecutable(t, "cargo", "Cargo is not installed")
	cases := []struct {
		id           string
		answer       string
		dependencies string
		warning      string
	}{
		{"compiler", "let unused = 1;\n    42", "", "unused variable: `unused`"},
		{"cargo", "42", "\n[dependencies]\nunused.path = \"../unused\"\n", "unused dependency `unused`"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			fx := projChkNewFixture(t, base, "rust-workspace", "", "", nil)
			for _, name := range []string{"CARGO_HOME", "RUSTUP_HOME", "RUSTUP_TOOLCHAIN"} {
				if val, ok := os.LookupEnv(name); ok {
					fx.env[name] = val
				}
			}
			fx.env["CARGO_BUILD_BUILD_DIR"] = filepath.Join(base, "cargo-build")
			infratest.WriteText(t, filepath.Join(fx.root, "Cargo.toml"), "[workspace]\nmembers = [\"fixture\", \"unused\"]\nresolver = \"3\"\n")
			for _, crate := range []struct{ name, source, manifest string }{
				{"fixture", tc.answer, tc.dependencies},
				{"unused", "42", ""},
			} {
				infratest.WriteText(t, filepath.Join(fx.root, crate.name, "src", "lib.rs"),
					fmt.Sprintf("pub fn answer() -> u32 {\n    %s\n}\n", crate.source))
				infratest.WriteText(t, filepath.Join(fx.root, crate.name, "Cargo.toml"),
					fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2024\"\n%s", crate.name, crate.manifest))
			}
			infratest.RunCmd(t, infratest.CmdOptions{Dir: fx.root, Env: fx.env}, "cargo", "generate-lockfile", "--offline")

			res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-rust", infratest.LaneOptions{Act: true})
			if res.ExitCode == 0 {
				t.Fatalf("Rust lane passed with %s", tc.warning)
			}
			for _, snippet := range []string{"lane: cargo clippy", tc.warning, "warnings are denied by `build.warnings` configuration"} {
				if !strings.Contains(res.Stderr, snippet) {
					t.Fatalf("stderr missing %q:\n%s", snippet, res.Stderr)
				}
			}
		})
	}
}

// 39. test_rust_lane_confines_set_build_paths_and_allows_empty_or_unset_build_dir
func TestHeavyProjChkRustLaneConfinesSetBuildPathsAndAllowsEmptyOrUnsetBuildDir(t *testing.T) {
	// Unsets process CARGO_BUILD_BUILD_DIR temporarily; not parallel.
	pythonExe := projChkPythonExe(t)
	if prev, ok := os.LookupEnv("CARGO_BUILD_BUILD_DIR"); ok {
		_ = os.Unsetenv("CARGO_BUILD_BUILD_DIR")
		t.Cleanup(func() { _ = os.Setenv("CARGO_BUILD_BUILD_DIR", prev) })
	}
	base := t.TempDir()
	for _, setting := range []string{"path", "template", "empty", "unset"} {
		caseDir := filepath.Join(base, setting)
		fx := projChkNewFixture(t, caseDir, "flutter-app", "linux", "", nil)
		projChkRustComponent(t, fx.root)
		buildCache := filepath.Join(caseDir, "build cache with spaces")
		sibling := filepath.Join(caseDir, "sibling cache")
		if err := os.MkdirAll(buildCache, 0o755); err != nil {
			t.Fatalf("mkdir buildCache: %v", err)
		}
		if err := os.MkdirAll(sibling, 0o755); err != nil {
			t.Fatalf("mkdir sibling: %v", err)
		}
		switch setting {
		case "path", "template":
			val := buildCache
			if setting == "template" {
				val += "/{workspace-path-hash}/build/{target-triple}"
			}
			fx.env["CARGO_BUILD_BUILD_DIR"] = val
			fx.env["KEROACK_CACHE_CARGO_BUILD_PATH"] = val
		case "empty":
			fx.env["CARGO_BUILD_BUILD_DIR"] = ""
		case "unset":
		}
		fx.env["BUILD_WRITE_WITNESS"] = filepath.Join(buildCache, "workspace", "kept")
		fx.env["SIBLING_WRITE_WITNESS"] = filepath.Join(sibling, "kept")

		infratest.WriteStub(t, fx.binDir, "cargo", fmt.Sprintf(`#!/bin/bash
[[ "$*" == *" --offline"* ]] || exit 0
exec %s -c '
import os, pathlib
def outcome(path):
    try:
        path = pathlib.Path(path)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("kept")
        return "written"
    except OSError:
        return "refused"
print("target", outcome(os.path.join(os.environ["CARGO_TARGET_DIR"], "kept")))
print("build", outcome(os.environ["BUILD_WRITE_WITNESS"]))
print("sibling", outcome(os.environ["SIBLING_WRITE_WITNESS"]))
print("checkout", outcome("kept"))
print("marked", os.environ.get("KEROACK_READ_ONLY"))
'
`, infratest.ShellQuote(pythonExe)))

		res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-server", infratest.LaneOptions{Act: true})
		if res.ExitCode != 0 {
			t.Fatalf("%s failed: %s", setting, res.Stderr)
		}
		if runtime.GOOS == "linux" {
			expectedBuild := "refused"
			if setting == "path" || setting == "template" {
				expectedBuild = "written"
			}
			want := []string{
				"target written",
				"build " + expectedBuild,
				"sibling refused",
				"checkout refused",
				"marked 1",
			}
			if got := projChkSplitLines(res.Stdout); !slices.Equal(got, want) {
				t.Fatalf("%s stdout:\ngot:  %#v\nwant: %#v", setting, got, want)
			}
		} else if !strings.Contains(res.Stderr, "only Linux withholds writes") {
			t.Fatalf("%s expected non-Linux read-only notice:\n%s", setting, res.Stderr)
		}
	}
}

// 40. test_python_post_sync_hook_runs_between_sync_and_checks (2 items)
func TestHeavyProjChkPythonPostSyncHookRunsBetweenSyncAndChecks(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(strconv.FormatBool(fails), func(t *testing.T) {
			t.Parallel()
			fx, events := projChkPythonFixture(t, t.TempDir(), `post-sync = "uv run --locked python tools/admission.py fetch"`+"\n")
			prepStatus := "0"
			wantExit := 0
			if fails {
				prepStatus = "23"
				wantExit = 23
			}
			env := infratest.MergeEnv(fx.env, map[string]string{"PREPARE_STATUS": prepStatus})
			res := infratest.RunLaneAction(t, fx.root, env, "quality", infratest.LaneOptions{Act: true, Trigger: "landing"})
			if res.ExitCode != wantExit {
				t.Fatalf("exit = %d, want %d: %s", res.ExitCode, wantExit, res.Stderr)
			}
			want := []string{"sync --locked", "run --locked python tools/admission.py fetch"}
			if !fails {
				want = append(want, "run --locked pre-commit run --all-files --show-diff-on-failure")
			}
			if got := projChkReadLines(t, events); !slices.Equal(got, want) {
				t.Fatalf("events = %#v, want %#v", got, want)
			}
		})
	}
}

// 41. test_python_dependency_hook_confines_transport_and_cleans_before_post_sync (12 items)
func TestHeavyProjChkPythonDependencyHookConfinesTransportAndCleansBeforePostSync(t *testing.T) {
	t.Parallel()
	prepCases := []struct {
		name          string
		preparation   string
		syncStatus    int
		cleanupStatus int
		status        int
	}{
		{"true-0-0-0", "true", 0, 0, 0},
		{"false-0-0-1", "false", 0, 0, 1},
		{"pipefail-0-0-1", "false | true", 0, 0, 1},
		{"unset-0-0-1", `echo "$UNSET_PREPARATION_VALUE"`, 0, 0, 1},
		{"sync-29", "true", 29, 0, 29},
		{"cleanup-31", "true", 0, 31, 31},
	}
	for _, declared := range []bool{false, true} {
		for _, tc := range prepCases {
			t.Run(fmt.Sprintf("%t-%s", declared, tc.name), func(t *testing.T) {
				t.Parallel()
				hook := "tools/prepare-python-dependencies.sh"
				hooks := ""
				if declared {
					hook = "tools/prepare-dependencies.sh"
					hooks = fmt.Sprintf("pre-sync = %q\n", hook)
				}
				hooks += "post-sync = \"uv run --locked python tools/admission.py fetch\"\n"
				fx, events := projChkPythonFixture(t, t.TempDir(), hooks)
				if err := os.MkdirAll(filepath.Join(fx.root, "working directory"), 0o755); err != nil {
					t.Fatalf("mkdir working directory: %v", err)
				}
				infratest.WriteText(t, filepath.Join(fx.root, filepath.FromSlash(hook)),
					`printf "prepare\t%s\n" "$PWD" >> "$EVENTS"
PREPARED_DIR="$PROJECT_ROOT/prepared transport"
mkdir -- "$PREPARED_DIR"
trap 'status=$?; rm -rf -- "$PREPARED_DIR"; printf "cleanup\t%s\n" "$status" >> "$EVENTS"; (exit "$CLEANUP_STATUS"); exit "$status"' EXIT
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=url.file:///synthetic.insteadOf
export GIT_CONFIG_VALUE_0=https://example.invalid/source GIT_ALLOW_PROTOCOL=file
cd -- "$PROJECT_ROOT/working directory"
`+tc.preparation+"\n"+`printf "prepared\n" >> "$EVENTS"
`)
				// The hook's own Git transport must not outlive the sync.
				infratest.WriteStub(t, fx.binDir, "uv", `#!/bin/bash
set -euo pipefail
printf 'uv' >> "$EVENTS"
printf '\t%s' "$@" >> "$EVENTS"
printf '\n' >> "$EVENTS"
if [[ "$1" == sync ]]; then
  [[ "$GIT_CONFIG_COUNT" == 1 && "$GIT_ALLOW_PROTOCOL" == file ]]
  [[ "$GIT_CONFIG_KEY_0" == url.file:///synthetic.insteadOf ]]
  [[ "$GIT_CONFIG_VALUE_0" == https://example.invalid/source ]]
  [[ -d "$PROJECT_ROOT/prepared transport" && "$PWD" == "$PROJECT_ROOT/working directory" ]]
  exit "$SYNC_STATUS"
fi
[[ "${GIT_CONFIG_COUNT:-}" != 1 && "$GIT_ALLOW_PROTOCOL" == https ]]
[[ ! -e "$PROJECT_ROOT/prepared transport" && "$PWD" == "$PROJECT_ROOT" ]]
`)
				rootPwd := infratest.BashPwd(t, fx.root)
				env := infratest.MergeEnv(fx.env, map[string]string{
					"PROJECT_ROOT":       rootPwd,
					"GIT_ALLOW_PROTOCOL": "https",
					"SYNC_STATUS":        strconv.Itoa(tc.syncStatus),
					"CLEANUP_STATUS":     strconv.Itoa(tc.cleanupStatus),
				})
				res := infratest.RunLaneAction(t, fx.root, env, "quality", infratest.LaneOptions{Act: true, Trigger: "landing"})
				if res.ExitCode != tc.status {
					t.Fatalf("exit = %d, want %d: %s", res.ExitCode, tc.status, res.Stderr)
				}
				want := []string{"prepare\t" + rootPwd}
				cleanupCode := 1
				if tc.preparation == "true" {
					want = append(want, "prepared", "uv\tsync\t--locked")
					cleanupCode = tc.syncStatus
				}
				want = append(want, fmt.Sprintf("cleanup\t%d", cleanupCode))
				if tc.status == 0 {
					want = append(want,
						"uv\trun\t--locked\tpython\ttools/admission.py\tfetch",
						"uv\trun\t--locked\tpre-commit\trun\t--all-files\t--show-diff-on-failure",
					)
				}
				if got := projChkReadLines(t, events); !slices.Equal(got, want) {
					t.Fatalf("events:\ngot:  %#v\nwant: %#v", got, want)
				}
				if _, err := os.Stat(filepath.Join(fx.root, "prepared transport")); !os.IsNotExist(err) {
					t.Fatalf("prepared transport directory was not cleaned up")
				}
			})
		}
	}
}

// 42. test_python_dependency_hook_rejects_nonregular_entries (4 items)
func TestHeavyProjChkPythonDependencyHookRejectsNonregularEntries(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"directory", "symlink", "dangling-symlink", "fifo"} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			fx, events := projChkPythonFixture(t, base, "")
			hook := filepath.Join(fx.root, "tools", "prepare-python-dependencies.sh")
			if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
				t.Fatalf("mkdir tools: %v", err)
			}
			switch entry {
			case "directory":
				if err := os.Mkdir(hook, 0o755); err != nil {
					t.Fatalf("mkdir hook: %v", err)
				}
			case "fifo":
				if runtime.GOOS == "windows" {
					t.Skip("FIFOs are not available")
				}
				mkfifoPath, err := exec.LookPath("mkfifo")
				if err != nil {
					t.Skip("FIFOs are not available")
				}
				infratest.RunCmd(t, infratest.CmdOptions{Dir: base}, mkfifoPath, hook)
			case "symlink", "dangling-symlink":
				target := filepath.Join(base, "target.sh")
				if entry == "symlink" {
					infratest.WriteText(t, target, "exit 77\n")
				}
				if err := os.Symlink(target, hook); err != nil {
					t.Fatalf("symlink hook: %v", err)
				}
			}
			_, result := infratest.PlannedLanes(t, fx.root, fx.env, infratest.LaneOptions{Act: true})
			if result.ExitCode == 0 {
				t.Fatalf("expected plan failure for nonregular hook %s", entry)
			}
			if !strings.Contains(result.Stderr, "tools/prepare-python-dependencies.sh must be a regular file") {
				t.Fatalf("stderr missing expected diagnostic:\n%s", result.Stderr)
			}
			if _, err := os.Stat(events); !os.IsNotExist(err) {
				t.Fatalf("events file should not exist")
			}
		})
	}
}

// 43. test_hosted_lane_action_dispatches_fixed_releases_and_leaves_ios_unsigned (6 items)
func TestHeavyProjChkHostedLaneActionDispatchesFixedReleasesAndLeavesIOSUnsigned(t *testing.T) {
	t.Parallel()
	cases := []struct {
		platform  string
		arguments []string
	}{
		{"android", []string{"apk", "--release", "--no-pub"}},
		{"ios", []string{"ios", "--release", "--no-codesign", "--no-pub"}},
		{"linux", []string{"linux", "--release", "--no-pub"}},
		{"macos", []string{"macos", "--release", "--no-pub"}},
		{"web", []string{"web", "--release", "--no-pub"}},
		{"windows", []string{"windows", "--release", "--no-pub"}},
	}
	for _, tc := range cases {
		t.Run(tc.platform, func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", tc.platform, "", nil)
			release, version, count := projChkLaneStamp(t, fx.root)
			res := infratest.RunLaneAction(t, fx.root, fx.env, "build-"+tc.platform, infratest.LaneOptions{Act: false})
			if res.ExitCode != 0 {
				t.Fatalf("build-%s failed: %s", tc.platform, res.Stderr)
			}
			buildParts := append([]string{"flutter", "build"}, tc.arguments...)
			buildParts = append(buildParts,
				"--build-name="+release,
				"--build-number="+count,
				"--dart-define=PROJECT_VERSION="+version,
			)
			want := append(slices.Clone(projChkSync), strings.Join(buildParts, "\t"))
			if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
				t.Fatalf("commands:\ngot:  %#v\nwant: %#v", got, want)
			}
		})
	}
}

// 44. test_flutter_build_uses_numeric_build_name_and_full_semver_dart_define
func TestHeavyProjChkFlutterBuildUsesNumericBuildNameAndFullSemverDartDefine(t *testing.T) {
	t.Parallel()
	fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "linux", "", nil)
	infratest.WriteText(t, filepath.Join(fx.root, "version.txt"), "v1.2.3-rc.1\n")
	infratest.GitCommitAll(t, fx.root, "prerelease version")
	commit := strings.TrimSpace(infratest.Git(t, fx.root, "rev-parse", "--short", "HEAD").Stdout)
	count := strings.TrimSpace(infratest.Git(t, fx.root, "rev-list", "--count", "HEAD").Stdout)

	res := infratest.RunLaneAction(t, fx.root, fx.env, "build-linux", infratest.LaneOptions{Act: false})
	if res.ExitCode != 0 {
		t.Fatalf("build-linux failed: %s", res.Stderr)
	}
	want := append(slices.Clone(projChkSync), strings.Join([]string{
		"flutter", "build", "linux", "--release", "--no-pub",
		"--build-name=1.2.3",
		"--build-number=" + count,
		"--dart-define=PROJECT_VERSION=1.2.3-rc.1+" + commit,
	}, "\t"))
	if got := projChkReadLines(t, fx.log); !slices.Equal(got, want) {
		t.Fatalf("commands:\ngot:  %#v\nwant: %#v", got, want)
	}
}

// 45. test_web_entries_run_on_another_host_than_an_unsupported_browser_host (2 items)
func TestHeavyProjChkWebEntriesRunOnAnotherHostThanAnUnsupportedBrowserHost(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"macos", "windows"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			fx := projChkNewFixture(t, t.TempDir(), "flutter-app", "web", "", nil)
			projChkCommitTestFiles(t, fx.root, "test/a_test.dart")
			fx.env["CHECK_HOST"] = host
			packages := filepath.Join(fx.root, "third_party", "keroack", "infra", "provision", "packages.sh")
			planRes := infratest.RunBash(t, infratest.CmdOptions{Dir: fx.root, Env: fx.env},
				packages, "project", "plan", "--root", fx.root, "--execution", "host")
			var plan struct {
				Deferred []string `json:"deferred"`
			}
			if err := json.Unmarshal([]byte(planRes.Stdout), &plan); err != nil {
				t.Fatalf("unmarshal plan: %v", err)
			}
			if !slices.Contains(plan.Deferred, "test-flutter-light-web-shard-1") {
				t.Fatalf("expected web shard in deferred for %s: %v", host, plan.Deferred)
			}
			res := infratest.RunLaneAction(t, fx.root, fx.env, "quality-flutter", infratest.LaneOptions{Act: false})
			if res.ExitCode != 0 {
				t.Fatalf("quality-flutter failed: %s", res.Stderr)
			}
			wantLine := "flutter\ttest\t--no-pub\t--concurrency\t4" + projChkRecorded("quality-flutter")
			if !slices.Contains(projChkReadLines(t, fx.log), wantLine) {
				t.Fatalf("expected %q in %v", wantLine, projChkReadLines(t, fx.log))
			}
		})
	}
}

// 46. test_infra_supplies_node_to_the_heavy_lanes_that_verify_its_report
func TestHeavyProjChkInfraSuppliesNodeToTheHeavyLanesThatVerifyItsReport(t *testing.T) {
	t.Parallel()
	repoRoot := infratest.RepoRoot(t)
	planned := infratest.RunEngine(t, nil, repoRoot,
		"project", "plan", "--root", repoRoot, "--execution", "hosted", "--host", "linux")
	var plan struct {
		Lanes []struct {
			ID           string   `json:"id"`
			Capabilities []string `json:"capabilities"`
		} `json:"lanes"`
	}
	if err := json.Unmarshal([]byte(planned.Stdout), &plan); err != nil {
		t.Fatalf("unmarshal plan: %v", err)
	}
	capabilities := make(map[string][]string, len(plan.Lanes))
	for _, lane := range plan.Lanes {
		capabilities[lane.ID] = lane.Capabilities
	}
	for _, lane := range []string{"test-go-heavy"} {
		if !slices.Contains(capabilities[lane], "node") {
			t.Fatalf("lane %s missing node capability: %v", lane, capabilities[lane])
		}
	}
}

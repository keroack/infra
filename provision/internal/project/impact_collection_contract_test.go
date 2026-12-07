package project_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/keroack/infra/internal/infratest"
)

// A lane's collection imports every test module, collect-only; a run collecting an unselected one
// fails.
const impactForbidding = "if os.environ.get('FORBID_KNOWN_COLLECTION')" +
	" and '--collect-only' not in sys.argv" +
	" and '--collect-only' not in os.environ.get('PYTEST_ADDOPTS', ''):\n"

func impactPythonExecutable(t *testing.T) string {
	t.Helper()
	if py := os.Getenv("UV_PYTHON"); py != "" {
		return py
	}
	venvPy := infratest.RepoPath(t, ".venv", "bin", "python")
	if runtime.GOOS == "windows" {
		venvPy = infratest.RepoPath(t, ".venv", "Scripts", "python.exe")
	}
	if info, err := os.Stat(venvPy); err == nil && !info.IsDir() {
		return venvPy
	}
	for _, candidate := range []string{"python3", "python"} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	t.Fatalf("no Python executable found for impact collection tests")
	return ""
}

func impactRecordHead(t *testing.T, root string, env map[string]string) []infratest.CmdResult {
	t.Helper()
	binDir := filepath.Join(filepath.Dir(root), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", binDir, err)
	}
	infratest.WriteExecutable(t, filepath.Join(binDir, "pre-commit"), "#!/bin/bash\n")
	env["PATH"] = binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	lanes, planned := infratest.PlannedLanes(t, root, env, infratest.LaneOptions{Act: true})
	if planned.ExitCode != 0 {
		t.Fatalf("planned lanes failed (exit %d):\nstdout:\n%s\nstderr:\n%s", planned.ExitCode, planned.Stdout, planned.Stderr)
	}
	results := make([]infratest.CmdResult, 0, len(lanes))
	for _, lane := range lanes {
		id, _ := lane["id"].(string)
		results = append(results, infratest.RunLaneAction(t, root, env, id, infratest.LaneOptions{Act: true}))
	}
	return results
}

func impactRecorded(t *testing.T, results []infratest.CmdResult) string {
	t.Helper()
	var combined strings.Builder
	for i, res := range results {
		if res.ExitCode != 0 {
			var all []string
			for _, r := range results {
				all = append(all, r.Stdout+r.Stderr)
			}
			t.Fatalf("lane %d failed (exit %d); outputs:\n%s", i, res.ExitCode, strings.Join(all, "\n---\n"))
		}
		combined.WriteString(res.Stdout)
		combined.WriteString(res.Stderr)
	}
	return combined.String()
}

func impactSelection(t *testing.T, output string) map[string]any {
	t.Helper()
	var matches []string
	for line := range strings.SplitSeq(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		if after, ok := strings.CutPrefix(line, "selection "); ok {
			matches = append(matches, after)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("expected 1 selection line, got %d in:\n%s", len(matches), output)
	}
	var selected map[string]any
	if err := json.Unmarshal([]byte(matches[0]), &selected); err != nil {
		t.Fatalf("unmarshal selection %q: %v", matches[0], err)
	}
	return selected
}

func impactLockedPythonProject(t *testing.T, root string, pythonpath []string, pythonFiles string) {
	t.Helper()
	const fixture = "provision/internal/project/testdata/native-python-tests"
	repoRoot := infratest.RepoRoot(t)
	for _, name := range []string{"pyproject.toml", "uv.lock"} {
		committed := infratest.Git(t, repoRoot, "show", "HEAD:"+fixture+"/"+name).Stdout
		infratest.WriteText(t, filepath.Join(root, name), committed)
	}
	quoted := make([]string, len(pythonpath))
	for i, p := range pythonpath {
		quoted[i] = infratest.ShellQuote(p)
	}
	var ini strings.Builder
	ini.WriteString("[pytest]\n")
	ini.WriteString("testpaths = tests\n")
	fmt.Fprintf(&ini, "pythonpath = %s\n", strings.Join(quoted, " "))
	ini.WriteString("addopts = -m 'not contract and not heavy and not host and not e2e and not billable and not quarantine'\n")
	if pythonFiles != "" {
		fmt.Fprintf(&ini, "python_files = %s\n", pythonFiles)
	}
	infratest.WriteText(t, filepath.Join(root, "pytest.ini"), ini.String())
}

func impactSingleGlob(t *testing.T, pattern string) string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	if len(matches) != 1 {
		t.Fatalf("glob %s matched %d paths (%v), want 1", pattern, len(matches), matches)
	}
	return matches[0]
}

func impactMapKeys(m map[string]any) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func impactStringSlice(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestHeavyImpactUsesDefaultCollectionAndKeepsNamedForeignTests(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "parent")
	owner := filepath.Join(root, "integration", "frozen")
	current := filepath.Join(root, "current")
	empty := filepath.Join(root, "empty")
	infra := filepath.Join(root, "third_party", "keroack", "infra")
	plugin := filepath.Join(infra, "tools", "pytest")

	projects := []struct {
		dir        string
		pythonpath []string
	}{
		{root, []string{".", plugin}},
		{owner, []string{"src", plugin}},
		{current, []string{plugin}},
		{empty, []string{plugin}},
	}
	for _, p := range projects {
		if err := os.MkdirAll(filepath.Join(p.dir, ".keroack"), 0o755); err != nil {
			t.Fatalf("mkdir .keroack: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(p.dir, "tests"), 0o755); err != nil {
			t.Fatalf("mkdir tests: %v", err)
		}
		infratest.WriteText(t, filepath.Join(p.dir, ".keroack", "project.toml"),
			"[project]\nschema = 1\nid = \"collection-fixture\"\nname = \"collection-fixture\"\n")
		impactLockedPythonProject(t, p.dir, p.pythonpath, "test_*.py spec_*.py")
		infratest.WriteText(t, filepath.Join(p.dir, "tests", "conftest.py"),
			"pytest_plugins = [\"keroack_pytest_modes\"]\n")
	}

	markerPath := filepath.Join(root, ".keroack", "project.toml")
	infratest.WriteText(t, markerPath, infratest.ReadText(t, markerPath)+
		"modes = [\"contract\"]\n"+
		"[components.current]\npath = \"current\"\nmodes = [\"contract\"]\n"+
		"[components.empty]\npath = \"empty\"\n")

	infratest.WriteText(t, filepath.Join(root, "tests", "test_known.py"),
		"import os\nimport sys\n\n"+impactForbidding+
			"    raise AssertionError('the selector collected the full default suite')\n\n"+
			"def test_known():\n    assert True\n")
	infratest.WriteText(t, filepath.Join(root, "README.md"), "collection fixture\n")
	infratest.WriteText(t, filepath.Join(root, ".gitignore"), ".cache/\n.venv/\n__pycache__/\n")
	infratest.WriteText(t, filepath.Join(root, "conftest.py"),
		"import pytest\n\n@pytest.hookimpl(tryfirst=True)\n"+
			"def pytest_collection_modifyitems(items):\n"+
			"    for item in items:\n"+
			"        if item.path.name == 'spec_contract.py':\n"+
			"            item.add_marker(pytest.mark.contract)\n")
	infratest.WriteText(t, filepath.Join(root, "tests", "spec_contract.py"),
		"import os\nimport sys\n\n"+impactForbidding+
			"    raise AssertionError('the selector collected an unaffected native command')\n\n"+
			"def test_extra():\n    assert True\n")
	infratest.WriteText(t, filepath.Join(empty, "tests", "test_empty.py"), "")
	infratest.WriteText(t, filepath.Join(current, "tests", "test_current.py"),
		"import os\nimport pytest\n\nif os.environ.get('FORBID_KNOWN_COLLECTION'):\n"+
			"    raise AssertionError('the selector collected an unaffected component')\n\n"+
			"def test_current_light():\n    assert True\n\n@pytest.mark.contract\n"+
			"def test_current_contract():\n    assert True\n")
	infratest.WriteText(t, filepath.Join(owner, "src", "owner_dependency.py"), "ANSWER = 41\n")
	infratest.WriteText(t, filepath.Join(owner, "tests", "conftest.py"), "import owner_dependency\n")
	const foreign = "integration/frozen/tests/test_foreign.py"
	infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(foreign)),
		"from owner_dependency import ANSWER\n\n"+
			"def test_foreign():\n    assert ANSWER == 42, 'owned integration assertion'\n")

	env := map[string]string{
		"UV_OFFLINE":                     "1",
		"UV_PYTHON_DOWNLOADS":            "never",
		"UV_PYTHON":                      impactPythonExecutable(t),
		"KEROACK_CACHE_IMPACT_PATH":      filepath.Join(tmpDir, "maps"),
		"PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
		"PYTEST_PLUGINS":                 "pytest_rerunfailures",
	}
	for _, dir := range []string{root, owner, current, empty} {
		infratest.RunCmd(t, infratest.CmdOptions{Dir: dir, Env: env}, "uv", "sync", "--locked", "--offline")
	}

	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	registryPath := filepath.Join(source, "scaffold", "templates", "registry.toml")
	configuration := infratest.ReadText(t, registryPath)
	var regDoc struct {
		Toolchains struct {
			Python struct {
				Lane struct {
					Tests []string `toml:"tests"`
				} `toml:"lane"`
			} `toml:"python"`
		} `toml:"toolchains"`
	}
	if _, err := toml.Decode(configuration, &regDoc); err != nil {
		t.Fatalf("decode registry.toml: %v", err)
	}
	commands := regDoc.Toolchains.Python.Lane.Tests
	const section = "[toolchains.python.lane]\n"
	const nextSection = "[toolchains.python.modes.contract]\n"
	before, body, ok := strings.Cut(configuration, section)
	if !ok {
		t.Fatalf("registry.toml missing %q", section)
	}
	light, after, ok := strings.Cut(body, nextSection)
	if !ok {
		t.Fatalf("registry.toml missing %q", nextSection)
	}
	marshalWithSpace := func(items []string) string {
		parts := make([]string, len(items))
		for i, item := range items {
			b, err := json.Marshal(item)
			if err != nil {
				t.Fatalf("marshal %q: %v", item, err)
			}
			parts[i] = string(b)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	native := "tests = " + marshalWithSpace(commands)
	if strings.Count(light, native) != 1 {
		t.Fatalf("expected 1 occurrence of %q in light section, got %d:\n%s", native, strings.Count(light, native), light)
	}
	doubled := append(append([]string(nil), commands...), commands...)
	infratest.WriteText(t, registryPath,
		before+section+strings.Replace(light, native, "tests = "+marshalWithSpace(doubled), 1)+nextSection+after)
	infratest.Git(t, source, "add", "scaffold/templates/registry.toml")
	infratest.Git(t, source, "commit", "-qm", "fixture native collection commands")

	infratest.Git(t, root, "init", "-q")
	infratest.Git(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "--name", "keroack/infra", "--", source, "third_party/keroack/infra")
	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "collection fixture")

	recOut := impactRecorded(t, impactRecordHead(t, root, env))
	if !strings.Contains(recOut, "\nimpact ") {
		t.Fatalf("expected impact record line in output:\n%s", recOut)
	}

	mapPath := impactSingleGlob(t, filepath.Join(tmpDir, "maps", "collection-fixture", "*", "map-2.json"))
	impactDoc := infratest.ReadJSONMap(t, mapPath)
	parts := impactDoc["parts"].(map[string]any)
	rootUnits := parts[""].(map[string]any)["units"].(map[string]any)
	wantRootUnits := map[string]bool{"tests/test_known.py": true, "tests/spec_contract.py": true}
	if !reflect.DeepEqual(impactMapKeys(rootUnits), wantRootUnits) {
		t.Fatalf("the root map must inventory the root's native default collection: got %v, want %v", rootUnits, wantRootUnits)
	}
	if !reflect.DeepEqual(rootUnits["tests/spec_contract.py"], map[string]any{"contract": float64(1)}) {
		t.Fatalf("spec_contract units = %#v, want {contract: 1}", rootUnits["tests/spec_contract.py"])
	}
	wantParts := map[string]bool{"": true, "current": true, "empty": true}
	if !reflect.DeepEqual(impactMapKeys(parts), wantParts) {
		t.Fatalf("parts keys = %v, want %v", impactMapKeys(parts), wantParts)
	}
	currentUnits := parts["current"].(map[string]any)["units"].(map[string]any)
	if !reflect.DeepEqual(impactMapKeys(currentUnits), map[string]bool{"current/tests/test_current.py": true}) {
		t.Fatalf("current units = %v", currentUnits)
	}
	if !reflect.DeepEqual(currentUnits["current/tests/test_current.py"], map[string]any{"light": float64(1), "contract": float64(1)}) {
		t.Fatalf("current/tests/test_current.py units = %#v", currentUnits["current/tests/test_current.py"])
	}
	emptyUnits := parts["empty"].(map[string]any)["units"].(map[string]any)
	if len(emptyUnits) != 0 {
		t.Fatalf("empty part units = %#v, want empty map", emptyUnits)
	}

	imported := infratest.RunEngine(t, infratest.MergeEnv(env, map[string]string{"FORBID_KNOWN_COLLECTION": "1"}),
		root, "project", "impact", "--root", root, "--import", mapPath)
	var importedDoc map[string]any
	if err := json.Unmarshal([]byte(imported.Stdout), &importedDoc); err != nil {
		t.Fatalf("decode import output: %v", err)
	}
	if importedDoc["units"] != float64(3) {
		t.Fatalf("imported units = %#v, want 3", importedDoc["units"])
	}

	infratest.WriteText(t, filepath.Join(root, "tests", "test_new.py"), "def test_new():\n    assert 2 + 2 == 4\n")
	infratest.Git(t, root, "add", "tests/test_new.py")
	infratest.Git(t, root, "commit", "-qm", "a new test")
	selected := infratest.RunLaneAction(t, root, infratest.MergeEnv(env, map[string]string{"FORBID_KNOWN_COLLECTION": "1"}),
		"quality-python", infratest.LaneOptions{Act: true, Base: "HEAD~1"})
	if selected.ExitCode != 0 {
		t.Fatalf("quality-python failed (exit %d):\n%s\n%s", selected.ExitCode, selected.Stdout, selected.Stderr)
	}
	sel := impactSelection(t, selected.Stderr)
	if sel["why"] != "map" {
		t.Fatalf("selection why = %#v, want map", sel["why"])
	}
	if !reflect.DeepEqual(impactStringSlice(sel["files"]), []string{"tests/test_new.py"}) {
		t.Fatalf("selection files = %#v, want [tests/test_new.py]", sel["files"])
	}
	if !strings.Contains(selected.Stdout, "1 passed") {
		t.Fatalf("expected '1 passed' in stdout:\n%s", selected.Stdout)
	}

	// A pin move whose Infra diff reaches no test is no global change: it selects by the map, so
	// the engine asks for the native collection as for any other change.
	infratest.Git(t, infra, "commit", "--allow-empty", "-qm", "an empty fixture pin")
	infratest.Git(t, root, "add", "third_party/keroack/infra")
	infratest.Git(t, root, "commit", "-qm", "move the pin by nothing")
	moved := infratest.RunEngine(t, env, root, "project", "affected", "--root", root, "--base", "HEAD~1")
	var movedDoc map[string]any
	if err := json.Unmarshal([]byte(moved.Stdout), &movedDoc); err != nil {
		t.Fatalf("decode moved affected: %v", err)
	}
	movedSel := movedDoc["selection"].(map[string]any)
	if !reflect.DeepEqual(movedSel["pin"], map[string]any{"reach": "plan"}) {
		t.Fatalf("moved selection pin = %#v, want {reach: plan}", movedSel["pin"])
	}
	if movedSel["why"] != "collection unavailable" {
		t.Fatalf("moved selection why = %#v, want collection unavailable", movedSel["why"])
	}
	if _, ok := movedSel["collection"]; !ok {
		t.Fatalf("moved selection missing collection key: %#v", movedSel)
	}

	for _, operand := range []string{"pyproject.toml", "third_party/keroack/infra"} {
		if operand == "pyproject.toml" {
			manifestPath := filepath.Join(root, operand)
			infratest.WriteText(t, manifestPath, infratest.ReadText(t, manifestPath)+"\n# changed manifest\n")
		} else {
			// A move whose Infra diff reaches the engine runs every test.
			infratest.WriteText(t, filepath.Join(infra, "provision", "moved.txt"), "moved\n")
			infratest.Git(t, infra, "add", "provision/moved.txt")
			infratest.Git(t, infra, "commit", "-qm", "new fixture pin")
		}
		infratest.Git(t, root, "add", operand)
		infratest.Git(t, root, "commit", "-qm", "change "+operand)
		full := infratest.RunEngine(t, env, root, "project", "affected", "--root", root, "--base", "HEAD~1")
		var fullDoc map[string]any
		if err := json.Unmarshal([]byte(full.Stdout), &fullDoc); err != nil {
			t.Fatalf("decode full affected for %s: %v", operand, err)
		}
		fullSel := fullDoc["selection"].(map[string]any)
		if fullSel["why"] != "global: "+operand {
			t.Fatalf("full selection why = %#v, want %q", fullSel["why"], "global: "+operand)
		}
		for partName, rawPart := range fullSel["parts"].(map[string]any) {
			part := rawPart.(map[string]any)
			if part["units"] != nil {
				t.Fatalf("operand %s part %q units = %#v, want nil", operand, partName, part["units"])
			}
		}
		if _, ok := fullSel["collection"]; ok {
			t.Fatalf("operand %s unexpectedly had collection key: %#v", operand, fullSel)
		}
		if operand == "pyproject.toml" {
			infratest.Git(t, root, "reset", "-q", "--hard", "HEAD~1")
		}
	}

	classified := infratest.RunEngine(t, nil, root, "project", "classify", "--root", root, "--", foreign)
	var classifiedDoc []map[string]any
	if err := json.Unmarshal([]byte(classified.Stdout), &classifiedDoc); err != nil {
		t.Fatalf("decode classify: %v", err)
	}
	wantClassified := []map[string]any{{"path": foreign, "class": "test"}}
	if !reflect.DeepEqual(classifiedDoc, wantClassified) {
		t.Fatalf("classify = %#v, want %#v", classifiedDoc, wantClassified)
	}

	named := infratest.TryEngine(t, env, owner, "project", "test", "--root", owner, "--", "tests/test_foreign.py")
	if named.ExitCode != 1 {
		t.Fatalf("named foreign test exit = %d, want 1:\n%s\n%s", named.ExitCode, named.Stdout, named.Stderr)
	}
	if !strings.Contains(named.Stdout, "AssertionError: owned integration assertion") {
		t.Fatalf("named foreign test stdout missing assertion:\n%s", named.Stdout)
	}
	if strings.Contains(named.Stdout+named.Stderr, "ModuleNotFoundError") {
		t.Fatalf("named foreign test unexpectedly had ModuleNotFoundError:\n%s\n%s", named.Stdout, named.Stderr)
	}

	infratest.WriteText(t, filepath.Join(empty, "tests", "test_empty.py"), "import unavailable_owned_test_dependency\n")
	infratest.WriteText(t, filepath.Join(empty, "tests", "test_good.py"), "def test_good():\n    assert True\n")
	failedRecord := filepath.Join(tmpDir, "failed-recording")
	if err := os.Mkdir(failedRecord, 0o755); err != nil {
		t.Fatalf("mkdir failed-recording: %v", err)
	}
	failed := infratest.TryCmd(t, infratest.CmdOptions{
		Dir: empty,
		Env: infratest.MergeEnv(env, map[string]string{
			"KEROACK_IMPACT_RECORD": failedRecord,
			"KEROACK_IMPACT_ROOT":   root,
			"KEROACK_IMPACT_MODE":   "light",
		}),
	}, "uv", "run", "--offline", "--no-sync", "pytest", "-p", "no:cacheprovider")
	if failed.ExitCode != 2 {
		t.Fatalf("failed collection exit = %d, want 2:\n%s\n%s", failed.ExitCode, failed.Stdout, failed.Stderr)
	}
	if !strings.Contains(failed.Stdout+failed.Stderr, "ModuleNotFoundError") {
		t.Fatalf("expected ModuleNotFoundError:\n%s\n%s", failed.Stdout, failed.Stderr)
	}
	failedPartial := impactSingleGlob(t, filepath.Join(failedRecord, "*.json"))
	failedPartialDoc := infratest.ReadJSONMap(t, failedPartial)
	if !reflect.DeepEqual(failedPartialDoc["units"], map[string]any{"empty/tests/test_good.py": float64(1)}) {
		t.Fatalf("failed partial units = %#v", failedPartialDoc["units"])
	}

	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "mixed failed collection")
	mixed := impactRecordHead(t, root, env)
	anyFailed := false
	for _, r := range mixed {
		if r.ExitCode != 0 {
			anyFailed = true
			break
		}
	}
	if !anyFailed {
		t.Fatalf("expected at least one lane to fail on mixed failed collection")
	}
	mixedTree := strings.TrimSpace(infratest.Git(t, root, "rev-parse", "HEAD^{tree}").Stdout)
	if _, err := os.Stat(filepath.Join(tmpDir, "maps", "collection-fixture", mixedTree, "map-2.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("map-2.json must not exist for failed mixed collection (err=%v)", err)
	}

	infratest.WriteText(t, filepath.Join(empty, "tests", "test_empty.py"), "")
	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "complete native collection")
	impactRecorded(t, impactRecordHead(t, root, env))
	recoveredTree := strings.TrimSpace(infratest.Git(t, root, "rev-parse", "HEAD^{tree}").Stdout)
	recovered := infratest.ReadJSONMap(t, filepath.Join(tmpDir, "maps", "collection-fixture", recoveredTree, "map-2.json"))
	recoveredParts := recovered["parts"].(map[string]any)
	if !reflect.DeepEqual(impactMapKeys(recoveredParts), wantParts) {
		t.Fatalf("recovered parts = %v, want %v", impactMapKeys(recoveredParts), wantParts)
	}
	if !reflect.DeepEqual(recoveredParts["current"], parts["current"]) {
		t.Fatalf("recovered current part mismatch:\ngot:  %#v\nwant: %#v", recoveredParts["current"], parts["current"])
	}

	infratest.WriteText(t, filepath.Join(root, "tests", "conftest.py"), "raise RuntimeError('default conftest unavailable')\n")
	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "unavailable native collector")
	refused := impactRecordHead(t, root, env)
	anyRefused := false
	for _, r := range refused {
		if r.ExitCode != 0 {
			anyRefused = true
			break
		}
	}
	if !anyRefused {
		t.Fatalf("expected at least one lane to fail on unavailable native collector")
	}
	tree := strings.TrimSpace(infratest.Git(t, root, "rev-parse", "HEAD^{tree}").Stdout)
	if _, err := os.Stat(filepath.Join(tmpDir, "maps", "collection-fixture", tree, "map-2.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("map-2.json must not exist when collector is unavailable (err=%v)", err)
	}
}

func TestHeavyImpactConftestModeChangeRunsKnownFileInNewCandidateMode(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "project")
	infra := filepath.Join(root, "third_party", "keroack", "infra")
	if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatalf("mkdir .keroack: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tests"), 0o755); err != nil {
		t.Fatalf("mkdir tests: %v", err)
	}
	infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"),
		"[project]\nschema = 1\nid = \"mode-change\"\nname = \"mode-change\"\nmodes = [\"contract\"]\n")
	impactLockedPythonProject(t, root, []string{filepath.Join(infra, "tools", "pytest")}, "")
	infratest.WriteText(t, filepath.Join(root, "tests", "conftest.py"),
		"pytest_plugins = [\"keroack_pytest_modes\"]\n")
	hookPath := filepath.Join(root, "conftest.py")
	hookContent := "import pytest\n\n@pytest.hookimpl(tryfirst=True)\n" +
		"def pytest_collection_modifyitems(items):\n" +
		"    for item in items:\n" +
		"        if item.path.name == 'test_contract.py':\n" +
		"            item.add_marker(pytest.mark.contract)\n"
	infratest.WriteText(t, hookPath, hookContent)
	for _, name := range []string{"test_known.py", "test_contract.py"} {
		infratest.WriteText(t, filepath.Join(root, "tests", name), "def test_ok():\n    assert True\n")
	}
	infratest.WriteText(t, filepath.Join(root, ".gitignore"), ".cache/\n.venv/\n__pycache__/\n")
	env := map[string]string{
		"UV_OFFLINE":                     "1",
		"UV_PYTHON_DOWNLOADS":            "never",
		"UV_PYTHON":                      impactPythonExecutable(t),
		"KEROACK_CACHE_IMPACT_PATH":      filepath.Join(tmpDir, "maps"),
		"PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
		"PYTEST_PLUGINS":                 "pytest_rerunfailures",
		"PYTEST_ADDOPTS":                 "-p xdist.plugin -n 0",
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: root, Env: env}, "uv", "sync", "--locked", "--offline")
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	infratest.Git(t, root, "init", "-q")
	infratest.Git(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "--name", "keroack/infra", "--", source, "third_party/keroack/infra")
	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "known light file")
	impactRecorded(t, impactRecordHead(t, root, env))

	mapPath := impactSingleGlob(t, filepath.Join(tmpDir, "maps", "mode-change", "*", "map-2.json"))
	impactDoc := infratest.ReadJSONMap(t, mapPath)
	knownUnits := impactDoc["parts"].(map[string]any)[""].(map[string]any)["units"].(map[string]any)["tests/test_known.py"]
	if !reflect.DeepEqual(knownUnits, map[string]any{"light": float64(1)}) {
		t.Fatalf("test_known.py units = %#v, want {light: 1}", knownUnits)
	}

	infratest.WriteText(t, hookPath, strings.Replace(hookContent,
		"item.path.name == 'test_contract.py'",
		"item.path.name in {'test_contract.py', 'test_known.py'}", 1))
	infratest.Git(t, root, "commit", "-qam", "test_known.py becomes contract")
	selected := infratest.RunLaneAction(t, root, env, "test-python-contract", infratest.LaneOptions{Act: true, Base: "HEAD~1"})
	if selected.ExitCode != 0 {
		t.Fatalf("test-python-contract failed (exit %d):\n%s\n%s", selected.ExitCode, selected.Stdout, selected.Stderr)
	}
	sel := impactSelection(t, selected.Stderr)
	if sel["why"] != "map" {
		t.Fatalf("selection why = %#v, want map\nstderr:\n%s", sel["why"], selected.Stderr)
	}
	wantFiles := []string{"tests/test_contract.py", "tests/test_known.py"}
	if !reflect.DeepEqual(impactStringSlice(sel["files"]), wantFiles) {
		t.Fatalf("selection files = %#v, want %v", sel["files"], wantFiles)
	}
	if !strings.Contains(selected.Stdout, "2 passed") {
		t.Fatalf("expected '2 passed' in output:\n%s\n%s", selected.Stdout, selected.Stderr)
	}
}

func TestHeavyImpactProductionDefectFailsUnchangedHeavyTestReachedByCandidate(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "project")
	infra := filepath.Join(root, "third_party", "keroack", "infra")
	if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatalf("mkdir .keroack: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tests"), 0o755); err != nil {
		t.Fatalf("mkdir tests: %v", err)
	}
	infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"),
		"[project]\nschema = 1\nid = \"heavy-reach\"\nname = \"heavy-reach\"\nmodes = [\"heavy\"]\n")
	impactLockedPythonProject(t, root, []string{".", filepath.Join(infra, "tools", "pytest")}, "")
	infratest.WriteText(t, filepath.Join(root, "tests", "conftest.py"),
		"pytest_plugins = [\"keroack_pytest_modes\"]\n")
	infratest.WriteText(t, filepath.Join(root, "price.py"), "def total(items):\n    return sum(items)\n")
	infratest.WriteText(t, filepath.Join(root, "tests", "test_price.py"),
		"import pytest\n\nimport price\n\n\n@pytest.mark.heavy\ndef test_total():\n"+
			"    assert price.total([1, 2]) == 3, 'the total of 1 and 2 is 3'\n")
	infratest.WriteText(t, filepath.Join(root, "tests", "test_other.py"),
		"import pytest\n\n\n@pytest.mark.heavy\ndef test_other():\n    assert True\n")
	infratest.WriteText(t, filepath.Join(root, ".gitignore"), ".cache/\n.venv/\n__pycache__/\n")

	env := map[string]string{
		"UV_OFFLINE":                     "1",
		"UV_PYTHON_DOWNLOADS":            "never",
		"UV_PYTHON":                      impactPythonExecutable(t),
		"KEROACK_CACHE_IMPACT_PATH":      filepath.Join(tmpDir, "maps"),
		"PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
		"PYTEST_PLUGINS":                 "pytest_rerunfailures",
		"PYTEST_ADDOPTS":                 "-p xdist.plugin -n 0",
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: root, Env: env}, "uv", "sync", "--locked", "--offline")
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	infratest.Git(t, root, "init", "-q")
	infratest.Git(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "--name", "keroack/infra", "--", source, "third_party/keroack/infra")
	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "a total and its heavy test")
	impactRecorded(t, impactRecordHead(t, root, env))

	mapPath := impactSingleGlob(t, filepath.Join(tmpDir, "maps", "heavy-reach", "*", "map-2.json"))
	impactDoc := infratest.ReadJSONMap(t, mapPath)
	modes := impactStringSlice(impactDoc["modes"])
	hasHeavy := false
	for _, m := range modes {
		if m == "heavy" {
			hasHeavy = true
			break
		}
	}
	if !hasHeavy {
		t.Fatalf("impact modes = %v, want heavy", modes)
	}
	priceUnits := impactDoc["parts"].(map[string]any)[""].(map[string]any)["units"].(map[string]any)["tests/test_price.py"].(map[string]any)
	if priceUnits["heavy"] != float64(1) {
		t.Fatalf("test_price.py heavy units = %#v, want 1", priceUnits["heavy"])
	}

	infratest.WriteText(t, filepath.Join(root, "price.py"), "def total(items):\n    return sum(items) + 1\n")
	infratest.Git(t, root, "commit", "-qam", "a defect in production code alone")
	diffNames := strings.Fields(infratest.Git(t, root, "diff", "--name-only", "HEAD~1").Stdout)
	if !reflect.DeepEqual(diffNames, []string{"price.py"}) {
		t.Fatalf("diff names = %v, want [price.py]", diffNames)
	}

	failed := infratest.RunLaneAction(t, root, env, "test-python-heavy", infratest.LaneOptions{Act: true, Base: "HEAD~1"})
	output := failed.Stdout + failed.Stderr
	if failed.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for production defect:\n%s", output)
	}
	sel := impactSelection(t, failed.Stderr)
	if sel["why"] != "map" {
		t.Fatalf("selection why = %#v, want map\nstderr:\n%s", sel["why"], failed.Stderr)
	}
	if !reflect.DeepEqual(impactStringSlice(sel["files"]), []string{"tests/test_price.py"}) {
		t.Fatalf("selection files = %#v, want [tests/test_price.py]", sel["files"])
	}
	if !strings.Contains(output, "AssertionError: the total of 1 and 2 is 3") {
		t.Fatalf("output missing expected AssertionError:\n%s", output)
	}
}

func TestHeavyImpactNativeRecordingReportsCollectionCompletionIndependentlyOfTestExit(t *testing.T) {
	cases := []struct {
		workers int
		outcome string
	}{
		{2, "complete"},
		{2, "assertion"},
		{2, "collection"},
		{2, "lost-worker"},
		{0, "collection"},
		{0, "retry"},
		{2, "controller-lost"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("workers=%d-%s", tc.workers, tc.outcome), func(t *testing.T) {
			tmpDir := t.TempDir()
			root := filepath.Join(tmpDir, "project")
			if err := os.MkdirAll(filepath.Join(root, "tests"), 0o755); err != nil {
				t.Fatalf("mkdir tests: %v", err)
			}
			record := filepath.Join(tmpDir, "record")
			if err := os.Mkdir(record, 0o755); err != nil {
				t.Fatalf("mkdir record: %v", err)
			}
			impactLockedPythonProject(t, root, []string{infratest.RepoPath(t, "tools", "pytest")}, "")
			infratest.WriteText(t, filepath.Join(root, "conftest.py"),
				"import os\nimport pytest\n\npytest_plugins = [\"keroack_pytest_modes\"]\n\n"+
					"@pytest.hookimpl(tryfirst=True)\n"+
					"def pytest_sessionfinish(session):\n"+
					"    if os.environ[\"NATIVE_OUTCOME\"] == \"controller-lost\" and not (\n"+
					"        hasattr(session.config, \"workerinput\")\n"+
					"    ):\n"+
					"        os._exit(23)\n")
			infratest.WriteText(t, filepath.Join(root, "tests", "test_good.py"),
				"import os\n\ndef test_good():\n"+
					"    assert os.environ['NATIVE_OUTCOME'] != 'assertion', 'fully collected failure'\n")
			infratest.WriteText(t, filepath.Join(root, "tests", "test_other.py"),
				"import os\n\n"+
					"if os.environ['NATIVE_OUTCOME'] == 'collection' and (\n"+
					"    os.environ.get('PYTEST_XDIST_WORKER', 'gw0') == 'gw0'\n"+
					"):\n"+
					"    raise ImportError('native collection failed')\n"+
					"if os.environ['NATIVE_OUTCOME'] == 'lost-worker' and (\n"+
					"    os.environ.get('PYTEST_XDIST_WORKER') == 'gw0'\n"+
					"):\n"+
					"    os._exit(17)\n\n"+
					"def test_other():\n    assert True\n")

			baseEnv := infratest.BaseEnv(t)
			for _, name := range []string{"PYTEST_XDIST_WORKER", "PYTEST_XDIST_WORKER_COUNT", "PYTEST_XDIST_TESTRUNUID"} {
				delete(baseEnv, name)
			}
			syncEnv := infratest.MergeEnv(baseEnv, map[string]string{
				"UV_OFFLINE":                     "1",
				"UV_PYTHON_DOWNLOADS":            "never",
				"UV_PYTHON":                      impactPythonExecutable(t),
				"PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
				"PYTEST_ADDOPTS":                 "-p xdist.plugin",
				"NATIVE_OUTCOME":                 tc.outcome,
			})
			infratest.RunCmd(t, infratest.CmdOptions{Dir: root, FullEnv: syncEnv}, "uv", "sync", "--locked", "--offline")

			arguments := []string{
				"-p", "no:cacheprovider",
				"-n", strconv.Itoa(tc.workers),
				"--max-worker-restart=0",
				"--continue-on-collection-errors",
			}
			native := append([]string{"pytest"}, arguments...)
			if tc.outcome == "retry" {
				argsJSON, err := json.Marshal(arguments)
				if err != nil {
					t.Fatalf("marshal arguments: %v", err)
				}
				native = []string{
					"python", "-c",
					fmt.Sprintf("import os, pytest; os.environ['NATIVE_OUTCOME'] = 'collection'; pytest.main(%s); os.environ['NATIVE_OUTCOME'] = 'complete'; raise SystemExit(pytest.main(%s))",
						string(argsJSON), string(argsJSON)),
				}
			}
			runEnv := infratest.MergeEnv(syncEnv, map[string]string{
				"KEROACK_IMPACT_RECORD":    record,
				"KEROACK_IMPACT_ROOT":      root,
				"KEROACK_IMPACT_MODE":      "light",
				"KEROACK_IMPACT_COMPONENT": "",
				"KEROACK_IMPACT_CONTEXT":   "native-candidate-context",
				"KEROACK_IMPACT_COMMAND":   "7",
			})
			uvArgs := append([]string{"run", "--offline", "--no-sync"}, native...)
			res := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, FullEnv: runEnv}, "uv", uvArgs...)
			infratest.WriteJSON(t, filepath.Join(tmpDir, "native-result.json"), map[string]any{
				"exit":   res.ExitCode,
				"stdout": res.Stdout,
				"stderr": res.Stderr,
			})

			combined := res.Stdout + res.Stderr
			switch tc.outcome {
			case "complete":
				if res.ExitCode != 0 {
					t.Fatalf("complete exit = %d:\n%s", res.ExitCode, combined)
				}
			case "assertion":
				if res.ExitCode != 1 {
					t.Fatalf("assertion exit = %d, want 1:\n%s", res.ExitCode, combined)
				}
				if !strings.Contains(combined, "AssertionError: fully collected failure") {
					t.Fatalf("missing AssertionError:\n%s", combined)
				}
			case "controller-lost":
				if res.ExitCode != 23 {
					t.Fatalf("controller-lost exit = %d, want 23:\n%s", res.ExitCode, combined)
				}
			case "collection", "retry":
				if !strings.Contains(combined, "ImportError: native collection failed") {
					t.Fatalf("missing ImportError:\n%s", combined)
				}
				if tc.outcome == "retry" {
					if res.ExitCode != 0 {
						t.Fatalf("retry exit = %d, want 0:\n%s", res.ExitCode, combined)
					}
					if !strings.Contains(res.Stdout, "2 passed") {
						t.Fatalf("retry missing '2 passed':\n%s", res.Stdout)
					}
				}
			default:
				if !strings.Contains(combined, "crashed") {
					t.Fatalf("lost-worker missing 'crashed':\n%s", combined)
				}
			}

			partialPaths, err := filepath.Glob(filepath.Join(record, "*.json"))
			if err != nil {
				t.Fatalf("glob partials: %v", err)
			}
			var partials []map[string]any
			for _, p := range partialPaths {
				partials = append(partials, infratest.ReadJSONMap(t, p))
			}

			hasGood := false
			for _, partial := range partials {
				units, _ := partial["units"].(map[string]any)
				if units["tests/test_good.py"] == float64(1) {
					hasGood = true
					break
				}
			}
			if !hasGood {
				t.Fatalf("no partial recorded tests/test_good.py=1: %#v", partials)
			}

			if tc.outcome == "complete" || tc.outcome == "assertion" || tc.outcome == "controller-lost" {
				for _, partial := range partials {
					if partial["collection_complete"] != true {
						t.Fatalf("expected all partials collection_complete=true, got %#v", partials)
					}
				}
			} else {
				foundFalse := false
				for _, partial := range partials {
					if partial["collection_complete"] == false {
						foundFalse = true
						break
					}
				}
				if !foundFalse {
					t.Fatalf("expected at least one partial with collection_complete=false, got %#v", partials)
				}
			}

			wantWorkers := map[bool]bool{false: true}
			if tc.workers > 0 {
				wantWorkers[true] = true
			}
			if tc.outcome == "controller-lost" {
				wantWorkers = map[bool]bool{true: true}
			}
			gotWorkers := map[bool]bool{}
			gotContexts := map[string]bool{}
			gotCommands := map[float64]bool{}
			for _, partial := range partials {
				if w, ok := partial["worker"].(bool); ok {
					gotWorkers[w] = true
				}
				if c, ok := partial["context"].(string); ok {
					gotContexts[c] = true
				}
				if cmd, ok := partial["command"].(float64); ok {
					gotCommands[cmd] = true
				}
			}
			if !reflect.DeepEqual(gotWorkers, wantWorkers) {
				t.Fatalf("worker provenance = %v, want %v (partials=%#v)", gotWorkers, wantWorkers, partials)
			}
			if !reflect.DeepEqual(gotContexts, map[string]bool{"native-candidate-context": true}) {
				t.Fatalf("contexts = %v, want {native-candidate-context}", gotContexts)
			}
			if !reflect.DeepEqual(gotCommands, map[float64]bool{7: true}) {
				t.Fatalf("commands = %v, want {7}", gotCommands)
			}
		})
	}
}

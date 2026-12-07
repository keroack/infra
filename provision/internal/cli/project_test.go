package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/project"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// pinned is what a consumer's commands that run its pinned engine first run: the check that the
// pinned Infra is its gitlink's.
const pinned = "git diff --quiet --ignore-submodules=none -- third_party/keroack/infra || { echo 'error: the pinned Infra differs from its gitlink' >&2; exit 1; }; "

func runProjectVerb(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := RunWith(append([]string{"project"}, args...), &stdout, &stderr, Options{RepositoryRoot: "../../.."})
	return status, stdout.String(), stderr.String()
}

func TestProjectHelpAdvertisesImpactMapImport(t *testing.T) {
	status, out, diagnostic := runProjectVerb(t, "help")
	if status != 0 {
		t.Fatalf("project help failed: %d\n%s\n%s", status, out, diagnostic)
	}
	if strings.Contains(out, "job-image") {
		t.Fatalf("public project help must not advertise retired job-image:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "keroack-provision project impact ") && strings.Contains(line, "--import FILE") {
			return
		}
	}
	t.Fatalf("public project help must advertise project impact --import FILE: %d\n%s\n%s", status, out, diagnostic)
}

func TestProjectAnswersFromTheCheckoutsRegistry(t *testing.T) {
	status, out, stderr := runProjectVerb(t, "plan", "--root", "../project/testdata/dart-tui", "--execution", "act", "--host", "linux")
	var plan struct {
		Name     string
		Deferred []string
	}
	deferred := []string{"verify-macos", "verify-windows", "test-heavy-macos", "test-heavy-windows"}
	if status != 0 || json.Unmarshal([]byte(out), &plan) != nil || plan.Name != "demo-tui" || !slices.Equal(plan.Deferred, deferred) {
		t.Fatalf("%d %s %s", status, out, stderr)
	}
	status, out, _ = runProjectVerb(t, "describe", "--starter", "dart-tui", "--platforms", "windows,linux", "--registry", "../../../scaffold/templates/registry.toml")
	if status != 0 || !strings.Contains(out, `"selected": [
    "linux",
    "windows"
  ]`) {
		t.Fatalf("%d %s", status, out)
	}
	// Every link set's skills stand under known_skills, the name a reader of the description
	// finds them by: the service's among them, which this starter does not link.
	var description map[string]json.RawMessage
	var known []string
	if err := json.Unmarshal([]byte(out), &description); err != nil || json.Unmarshal(description["known_skills"], &known) != nil || !slices.Contains(known, "fastapi-router-py") {
		t.Fatalf("describe prints no known_skills holding the service's: %v %s", err, out)
	}
}

func publishedPlanSchema(t *testing.T) (*jsonschema.Schema, map[string]any) {
	t.Helper()
	status, out, stderr := runProjectVerb(t, "schema")
	if status != 0 {
		t.Fatalf("schema: %d %s", status, stderr)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(out), &document); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	url := document["$id"].(string)
	if err := compiler.AddResource(url, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	return schema, document
}

// This projection keeps the coordinator's required JSON names independent of producer types,
// schemas and goldens. platform, test_first and legacy triggers remain optional to the reader.
func assertPlanReader(t *testing.T, output string, requiredLanes, deferred []string, qualityTimeout int) {
	t.Helper()
	// Go's struct decoder folds case; the consumer requires these exact names.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &fields); err != nil {
		t.Fatal(err)
	}
	var commands map[string]json.RawMessage
	if err := json.Unmarshal(fields["commands"], &commands); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"fix", "test", "ci"} {
		if _, ok := commands[key]; !ok {
			t.Errorf("missing reader command %q", key)
		}
	}
	var lanes []map[string]json.RawMessage
	if err := json.Unmarshal(fields["lanes"], &lanes); err != nil {
		t.Fatal(err)
	}
	for index, lane := range lanes {
		for _, key := range []string{"id", "run", "timeout", "mode"} {
			if _, ok := lane[key]; !ok {
				t.Errorf("reader lane %d is missing %q", index, key)
			}
		}
		// Schema 10 drops executor: every lane runs through act, as its run says.
		if _, ok := lane["executor"]; ok {
			t.Errorf("reader lane %d names an executor", index)
		}
	}
	var reader struct {
		Commands struct {
			Fix  string `json:"fix"`
			Test string `json:"test"`
			CI   string `json:"ci"`
		} `json:"commands"`
		Lanes []struct {
			ID      string `json:"id"`
			Job     string `json:"job"`
			Run     string `json:"run"`
			Timeout int    `json:"timeout"`
			Mode    string `json:"mode"`
		} `json:"lanes"`
		Deferred []string `json:"deferred"`
	}
	if err := json.Unmarshal([]byte(output), &reader); err != nil {
		t.Fatal(err)
	}
	if reader.Commands.Fix != "uv run --locked pre-commit run --all-files" ||
		reader.Commands.Test != pinned+"bash third_party/keroack/infra/provision/packages.sh project test --root . --" ||
		reader.Commands.CI != pinned+"bash third_party/keroack/infra/provision/packages.sh act config --root . --write > /dev/null && git act --json workflow_dispatch -W .github/workflows/quality.yaml" {
		t.Errorf("unusable coordinator commands: %+v", reader.Commands)
	}
	command := pinned + "bash third_party/keroack/infra/provision/packages.sh act config --root . --write > /dev/null && git act --json workflow_dispatch -W .github/workflows/quality.yaml --job %[2]s --matrix id:%[1]s --env KEROACK_LANE=%[1]s"
	var ids []string
	for _, lane := range reader.Lanes {
		ids = append(ids, lane.ID)
		if lane.ID == "" || !slices.Contains([]string{"lane", "host-lane"}, lane.Job) || lane.Run != fmt.Sprintf(command, lane.ID, lane.Job) ||
			lane.Timeout <= 0 || !slices.Contains([]string{"light", "contract", "heavy", "host", "native", "e2e", "billable", "quarantine"}, lane.Mode) {
			t.Errorf("unusable coordinator lane: %+v", lane)
		}
		if lane.ID == "quality" && (lane.Timeout != qualityTimeout || lane.Mode != "light") {
			t.Errorf("quality needs %d minutes in light mode: %+v", qualityTimeout, lane)
		}
	}
	for _, id := range requiredLanes {
		if !slices.Contains(ids, id) {
			t.Errorf("missing reader lane %q in %v", id, ids)
		}
	}
	if !slices.Equal(reader.Deferred, deferred) {
		t.Errorf("deferred %v, want %v", reader.Deferred, deferred)
	}
}

func TestContractProjectPlansFollowThePublishedSchemaAndReader(t *testing.T) {
	schema, document := publishedPlanSchema(t)
	version := document["properties"].(map[string]any)["schema"].(map[string]any)["const"]
	for _, fixture := range []struct {
		name, host     string
		lanes          []string
		deferred       []string
		executions     []string
		qualityTimeout int
	}{
		{"python-service", "linux", []string{"quality-python", "quality"}, nil, []string{"hosted", "act", "host", "estate"}, 20},
		{"python-components", "linux", []string{"quality-python", "quality", "quality-client", "quality-contracts"}, nil, []string{"hosted", "act", "host"}, 20},
		{"python-components", "linux", []string{"quality-python", "quality", "quality-client", "quality-contracts"}, []string{"quality-tooling", "test-python-host", "test-client-host", "test-contracts-host", "test-tooling-host", "test-python-billable", "test-client-billable"}, []string{"estate"}, 20},
		{"flutter-web", "linux", []string{"quality-flutter", "test-flutter-light-web-shard-1", "quality"}, nil, []string{"hosted", "act", "host", "estate"}, 20},
		{"flutter-components", "linux", []string{"quality-flutter", "quality", "quality-server", "build-macos", "build-windows"}, nil, []string{"hosted"}, 20},
		{"flutter-components", "linux", []string{"quality-flutter", "quality", "quality-server"}, []string{"build-macos", "build-windows"}, []string{"estate"}, 20},
		{"dart-tui", "linux", []string{"quality", "verify-linux"}, []string{"verify-macos", "verify-windows", "test-heavy-macos", "test-heavy-windows", "test-host-linux", "test-billable-linux"}, []string{"estate"}, 20},
		{"flutter-web", "windows", []string{"quality-flutter", "quality"}, []string{"test-flutter-light-web-shard-1"}, []string{"host"}, 20},
	} {
		for _, execution := range fixture.executions {
			t.Run(fixture.name+"/"+execution+"/"+fixture.host, func(t *testing.T) {
				status, out, stderr := runProjectVerb(t, "plan", "--root", "../project/testdata/"+fixture.name,
					"--execution", execution, "--host", fixture.host)
				if status != 0 {
					t.Fatalf("plan: %d %s", status, stderr)
				}
				var instance map[string]any
				if err := json.Unmarshal([]byte(out), &instance); err != nil {
					t.Fatal(err)
				}
				if instance["schema"] != version {
					t.Errorf("plan schema %v, published version %v", instance["schema"], version)
				}
				if err := schema.Validate(instance); err != nil {
					t.Fatal(err)
				}
				assertPlanReader(t, out, fixture.lanes, fixture.deferred, fixture.qualityTimeout)
			})
		}
	}
}

func TestContractProjectSchemaRejectsInvalidPlans(t *testing.T) {
	schema, _ := publishedPlanSchema(t)
	status, output, stderr := runProjectVerb(t, "plan", "--root", "../project/testdata/python-service", "--execution", "host", "--host", "linux")
	if status != 0 {
		t.Fatalf("plan: %d %s", status, stderr)
	}
	for _, test := range []struct {
		name, path, problem string
		change              func(map[string]any)
	}{
		{"missing fix", "/commands", "fix", func(p map[string]any) { delete(p["commands"].(map[string]any), "fix") }},
		{"missing test", "/commands", "test", func(p map[string]any) { delete(p["commands"].(map[string]any), "test") }},
		{"missing ci", "/commands", "ci", func(p map[string]any) { delete(p["commands"].(map[string]any), "ci") }},
		{"command type", "/commands/test", "string", func(p map[string]any) { p["commands"].(map[string]any)["test"] = true }},
		{"lanes type", "/lanes", "array", func(p map[string]any) { p["lanes"] = "quality" }},
		{"missing timeout", "/lanes/0", "timeout", func(p map[string]any) { delete(p["lanes"].([]any)[0].(map[string]any), "timeout") }},
		{"zero timeout", "/lanes/0/timeout", "minimum", func(p map[string]any) { p["lanes"].([]any)[0].(map[string]any)["timeout"] = 0 }},
		{"negative timeout", "/lanes/0/timeout", "minimum", func(p map[string]any) { p["lanes"].([]any)[0].(map[string]any)["timeout"] = -1 }},
		{"fractional timeout", "/lanes/0/timeout", "integer", func(p map[string]any) { p["lanes"].([]any)[0].(map[string]any)["timeout"] = 1.5 }},
		{"executor", "/lanes/0", "executor", func(p map[string]any) { p["lanes"].([]any)[0].(map[string]any)["executor"] = "act" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var instance map[string]any
			if err := json.Unmarshal([]byte(output), &instance); err != nil {
				t.Fatal(err)
			}
			test.change(instance)
			if err := schema.Validate(instance); err == nil || !strings.Contains(err.Error(), test.path) || !strings.Contains(err.Error(), test.problem) {
				t.Errorf("want %s failure at %s, got %v", test.problem, test.path, err)
			}
		})
	}
}

func TestProjectRefusesWhatItCannotAnswer(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"plan"},
		{"plan", "--root"},
		{"plan", "--root", "../project/testdata/dart-tui", "--kind", "dart-tui"},
		{"plan", "--root", "../project/testdata/dart-tui", "--root", "."},
		{"plan", "--root", "../project/testdata/dart-tui", "--execution", "cloud"},
		{"describe", "--starter", "dart-tui", "--platforms", ""},
		{"describe", "--root", "../project/testdata/dart-tui", "--starter", "dart-tui"},
		{"describe", "--starter", "dart-tui", "--registry", "missing.toml"},
		{"schema", "extra"},
		{"job-image"},
		{"job-image", "--check"},
		{"bump"},
	} {
		if status, out, _ := runProjectVerb(t, args...); status == 0 {
			t.Errorf("project %v succeeded: %s", args, out)
		}
	}
}

// affected names the parts a change reaches, as JSON, from the commits since a base or what the
// index stages, and the tests it selects; a base Git cannot read fails, so a caller selects
// everything.
func TestProjectAffectedNamesThePartsAChangeReaches(t *testing.T) {
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", t.TempDir())
	t.Setenv("KEROACK_IMPACT_MAP", "")
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\n" +
			"[components.engine]\npath = \"go.mod\"\n",
		"go.mod": "module demo\n", "engine.go": "package demo\n", "tests/test_a.py": "", "pytest.ini": "[pytest]\n",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "start")
	if err := os.WriteFile(filepath.Join(root, "engine.go"), []byte("package demo\n\nconst x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "engine.go")
	engine := `{"why":"no map","parts":{"":{"units":[]},"engine":{"units":null}},"selected":null,"total":null,"units":null,` +
		`"new":[],"uncounted":["","engine"]}`
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--base", "HEAD"}, `{"reached":[],"selection":{"why":"no map","parts":{"":{"units":[]},"engine":{"units":[]}},` +
			`"selected":null,"total":null,"units":null,"new":[],"uncounted":["","engine"]}}`},
	} {
		status, out, stderr := runProjectVerb(t, append([]string{"affected", "--root", root}, test.args...)...)
		if status != 0 || strings.TrimSpace(out) != test.want {
			t.Errorf("%v: %d %s %s", test.args, status, out, stderr)
		}
	}
	git("commit", "-qm", "change")
	if status, out, stderr := runProjectVerb(t, "affected", "--root", root, "--base", "HEAD~1"); status != 0 ||
		strings.TrimSpace(out) != `{"reached":["engine"],"selection":`+engine+`}` {
		t.Errorf("--base HEAD~1: %d %s %s", status, out, stderr)
	}
	for _, args := range [][]string{{"--base", "no-such-ref"}, {}, {"--staged"}, {"--base", "HEAD", "--staged"}} {
		if status, out, _ := runProjectVerb(t, append([]string{"affected", "--root", root}, args...)...); status == 0 {
			t.Errorf("%v succeeded: %s", args, out)
		}
	}
}

// KEROACK_IMPACT_MAP names the map a selection reads in place of the family's, as a runner's.
func TestTheMapEnvironmentVariableNamesTheMap(t *testing.T) {
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", t.TempDir())
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(output))
	}
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n", "pytest.ini": "[pytest]\n",
		"src/a.py": "", "src/b.py": "", "tests/test_a.py": "# pytest.mark.contract\n", "tests/test_b.py": "",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "start")
	named := filepath.Join(t.TempDir(), "map.json")
	impact := `{"schema":2,"recorder":` + fmt.Sprint(project.Recorder) + `,"project":"demo","tree":"` + git("rev-parse", "HEAD^{tree}") + `",` +
		`"parts":{"":{"path":".","units":{"tests/test_a.py":{"light":1},"tests/test_b.py":{"light":1}}}},` +
		`"paths":["tests/test_a.py","tests/test_b.py","src/a.py","src/b.py"],"edges":[[2],[3],[],[]]}`
	if err := os.WriteFile(named, []byte(impact), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src/a.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "change")
	impactCollection(t, root, "tests/test_a.py", "tests/test_b.py")
	for _, test := range []struct{ named, why, units string }{{"", "no map", "null"}, {named, "map", `["tests/test_a.py"]`}} {
		t.Setenv("KEROACK_IMPACT_MAP", test.named)
		status, out, stderr := runProjectVerb(t, "affected", "--root", root, "--base", "HEAD~1")
		var affected struct {
			Selection struct {
				Why   string
				Parts map[string]struct{ Units json.RawMessage }
			}
		}
		if status != 0 || json.Unmarshal([]byte(out), &affected) != nil || affected.Selection.Why != test.why ||
			string(affected.Selection.Parts[""].Units) != test.units {
			t.Errorf("KEROACK_IMPACT_MAP=%q: %d %s %s", test.named, status, out, stderr)
		}
	}
}

// impactRepository is a committed Python project, demo, whose impact family is a temporary
// directory, and its git.
func impactRepository(t *testing.T) (string, string, func(...string) string) {
	t.Helper()
	t.Setenv("KEROACK_IMPACT_MAP", "")
	family, root := t.TempDir(), t.TempDir()
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", family)
	git := func(args ...string) string {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(output))
	}
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n", "pytest.ini": "[pytest]\n",
		"src/a.py": "", "tests/test_a.py": "# pytest.mark.contract\n",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "start")
	return root, family, git
}

// impact plans HEAD's map, merges the partials a recording left, and plans again: a tree the
// family holds a map of is present.
func TestAMapIsRecordedOncePerTree(t *testing.T) {
	root, family, git := impactRepository(t)
	context := impactCollection(t, root, "tests/test_a.py")
	tree := git("rev-parse", "HEAD^{tree}")
	plan := func() string {
		t.Helper()
		status, out, stderr := runProjectVerb(t, "impact", "--root", root)
		if status != 0 {
			t.Fatalf("impact: %d %s", status, stderr)
		}
		return strings.TrimSpace(out)
	}
	if got, want := plan(), `{"tree":"`+tree+`","present":false,"full":true,"from":null,"parts":{"":{"units":null}},"can_import":true}`; got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
	record := t.TempDir()
	if err := os.WriteFile(filepath.Join(record, "light-1.json"),
		[]byte(`{"recorder":`+fmt.Sprint(project.Recorder)+`,"context":"`+context+`","command":0,"collection_complete":true,"worker":false,"mode":"light","units":{"tests/test_a.py":2},"edges":{"tests/test_a.py":["src/a.py"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(record, "contract-1.json"), []byte(`{"recorder":`+fmt.Sprint(project.Recorder)+`,"context":"`+context+`","command":0,"collection_complete":true,"worker":false,"mode":"contract","units":{"tests/test_a.py":0},"edges":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	status, out, stderr := runProjectVerb(t, "impact", "--root", root, "--merge", record)
	written, err := os.Stat(filepath.Join(family, "demo", tree, fmt.Sprintf("map-%d.json", project.MapSchema)))
	if err != nil || status != 0 || strings.TrimSpace(out) != fmt.Sprintf(`{"tree":"%s","full":true,"from":null,"units":1,"edges":1,"bytes":%d}`, tree, written.Size()) {
		t.Errorf("merge: %d %s %s (%v)", status, out, stderr, err)
	}
	git("commit", "-q", "--allow-empty", "-m", "the same tree")
	if got, want := plan(), `{"tree":"`+tree+`","present":true,"full":false,"from":null,"parts":null,"can_import":true}`; got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
	torn := t.TempDir()
	if err := os.WriteFile(filepath.Join(torn, "light-2.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"--root", root, "--merge", record, "--nearest", "HEAD"},
		{"--root", root, "--merge", filepath.Join(record, "absent")}, {"--root", root, "--merge", torn}} {
		if status, out, _ := runProjectVerb(t, append([]string{"impact"}, args...)...); status == 0 {
			t.Errorf("impact %v succeeded: %s", args, out)
		}
	}
}

// impactCollection supplies the protocol data for the CLI's synthetic graph fixtures. Native
// discovery is covered by the pinned prepared consumer test.
func impactCollection(t *testing.T, root string, units ...string) string {
	t.Helper()
	tree, err := exec.Command("git", "-C", root, "rev-parse", "HEAD^{tree}").Output()
	if err != nil {
		t.Fatal(err)
	}
	context := strings.TrimSpace(string(tree))
	collection := map[string]any{"schema": 1, "context": context,
		"parts":    map[string]map[string][]string{"": {"light": units, "contract": units}},
		"commands": map[string]map[string]int{"": {"light": 1, "contract": 1}}}
	data, _ := json.Marshal(collection)
	file := filepath.Join(t.TempDir(), "collection.json")
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEROACK_IMPACT_COLLECTION", file)
	return context
}

// --nearest names the map a selection from a base reads, for a runner's gate; none when the
// family holds no map on the base's chain.
func TestNearestNamesTheMapASelectionWouldUse(t *testing.T) {
	t.Setenv("KEROACK_IMPACT_MAP", "")
	root, family, git := impactRepository(t)
	nearest := func(ref string) string {
		t.Helper()
		status, out, stderr := runProjectVerb(t, "impact", "--root", root, "--nearest", ref)
		if status != 0 {
			t.Fatalf("--nearest %s: %d %s", ref, status, stderr)
		}
		return out
	}
	if got := nearest("HEAD"); got != "" {
		t.Errorf("without a map --nearest names %q", got)
	}
	file := filepath.Join(family, "demo", git("rev-parse", "HEAD^{tree}"), fmt.Sprintf("map-%d.json", project.MapSchema))
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"x = 1\n", "x = 2\n"} {
		if err := os.WriteFile(filepath.Join(root, "src/a.py"), []byte(change), 0o644); err != nil {
			t.Fatal(err)
		}
		git("commit", "-qam", "change")
	}
	if got := nearest("HEAD~1"); got != file+"\n" {
		t.Errorf("--nearest HEAD~1 names %q, want %q", got, file)
	}
}

type returnedImpact struct {
	root, file string
	data       []byte
	git        func(...string) string
}

// The runner recorded from a newer ancestor than the host. Import must retain
// the returned complete graph rather than merging it with the host's lineage.
func returnedImpactFixture(t *testing.T) returnedImpact {
	t.Helper()
	root, source, git := impactRepository(t)
	status, out, diagnostic := runProjectVerb(t, "impact", "--root", root)
	var capability struct {
		CanImport bool `json:"can_import"`
	}
	if status != 0 || json.Unmarshal([]byte(out), &capability) != nil || !capability.CanImport {
		t.Fatalf("impact plan must advertise full-map import before runner placement: %d %s %s", status, out, diagnostic)
	}
	host := t.TempDir()
	currentUnits := []string{"tests/test_a.py"}
	record := func(family string, units map[string]int, edges map[string][]string) {
		t.Helper()
		t.Setenv("KEROACK_CACHE_IMPACT_PATH", family)
		context := impactCollection(t, root, currentUnits...)
		dir := t.TempDir()
		data, err := json.Marshal(map[string]any{"recorder": project.Recorder, "mode": "light", "units": units, "edges": edges,
			"context": context, "command": 0, "collection_complete": true, "worker": false})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "light.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		zero := map[string]int{}
		for _, unit := range currentUnits {
			zero[unit] = 0
		}
		data, _ = json.Marshal(map[string]any{"recorder": project.Recorder, "mode": "contract", "units": zero, "edges": map[string][]string{},
			"context": context, "command": 0, "collection_complete": true, "worker": false})
		if err := os.WriteFile(filepath.Join(dir, "contract.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		if status, out, diagnostic := runProjectVerb(t, "impact", "--root", root, "--merge", dir); status != 0 {
			t.Fatalf("record source fixture: %d %s %s", status, out, diagnostic)
		}
	}
	record(host, map[string]int{"tests/test_a.py": 99}, map[string][]string{"tests/test_a.py": {"src/a.py"}})
	for name, text := range map[string]string{"src/b.py": "", "tests/test_b.py": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-qm", "runner's newer complete baseline")
	currentUnits = append(currentUnits, "tests/test_b.py")
	record(source, map[string]int{"tests/test_a.py": 2, "tests/test_b.py": 3},
		map[string][]string{"tests/test_a.py": {"src/a.py"}, "tests/test_b.py": {"src/b.py"}})
	if err := os.WriteFile(filepath.Join(root, "src/a.py"), []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "runner's finished tree")
	record(source, map[string]int{"tests/test_a.py": 4}, map[string][]string{"tests/test_a.py": {"src/a.py"}})
	status, out, diagnostic = runProjectVerb(t, "impact", "--root", root, "--nearest", "HEAD")
	if status != 0 || strings.TrimSpace(out) == "" {
		t.Fatalf("export source map: %d %s %s", status, out, diagnostic)
	}
	data, err := os.ReadFile(strings.TrimSpace(out))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "returned.json")
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", host)
	t.Setenv("KEROACK_IMPACT_MAP", "")
	return returnedImpact{root, file, data, git}
}

func TestHeavyImpactRepositoryDoesNotUseAnOuterSelectionMap(t *testing.T) {
	t.Setenv("KEROACK_IMPACT_MAP", "")
	outer := returnedImpactFixture(t)
	t.Setenv("KEROACK_IMPACT_MAP", outer.file)
	root, _, _ := impactRepository(t)
	impactCollection(t, root, "tests/test_a.py")
	status, out, diagnostic := runProjectVerb(t, "impact", "--root", root)
	var plan project.ImpactPlan
	if status != 0 || json.Unmarshal([]byte(out), &plan) != nil || !plan.Full || plan.From != nil {
		t.Fatalf("a new fixture must plan its own full map independently of the outer selection: %d %s %s", status, out, diagnostic)
	}
}

func TestHeavyImportedImpactMapDrivesHostSelectionAndExport(t *testing.T) {
	p := returnedImpactFixture(t)
	status, out, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file)
	var imported project.Recorded
	var original project.ImpactMap
	if err := json.Unmarshal(p.data, &original); err != nil {
		t.Fatal(err)
	}
	if status != 0 || json.Unmarshal([]byte(out), &imported) != nil || imported.Tree != original.Tree || imported.Full ||
		imported.From == nil || original.From == nil || *imported.From != *original.From || imported.Units != 2 || imported.Edges != 2 || imported.Bytes != len(p.data) {
		t.Fatalf("complete returned map import: %d %s %s", status, out, diagnostic)
	}
	status, exported, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--nearest", "HEAD")
	published, err := os.ReadFile(strings.TrimSpace(exported))
	if status != 0 || err != nil || !bytes.Equal(published, p.data) || strings.TrimSpace(exported) == p.file {
		t.Fatalf("host export must preserve the complete returned map without ancestry merge: %d %q %s (%v)", status, exported, diagnostic, err)
	}
	status, out, diagnostic = runProjectVerb(t, "impact", "--root", p.root)
	var plan struct {
		CanImport bool `json:"can_import"`
		Present   bool
	}
	if status != 0 || json.Unmarshal([]byte(out), &plan) != nil || !plan.CanImport || !plan.Present {
		t.Fatalf("present map must retain import capability: %d %s %s", status, out, diagnostic)
	}
	if err := os.WriteFile(filepath.Join(p.root, "src/a.py"), []byte("x = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git("commit", "-qam", "change")
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	status, out, diagnostic = runProjectVerb(t, "affected", "--root", p.root, "--base", "HEAD~1")
	var affected struct {
		Selection struct {
			Why   string
			Total int
			Parts map[string]project.PartSelection
		}
	}
	if status != 0 || json.Unmarshal([]byte(out), &affected) != nil || affected.Selection.Why != "collection unavailable" || affected.Selection.Parts[""].Units != nil {
		t.Fatalf("a pure API without prepared discovery must fail closed: %d %s %s", status, out, diagnostic)
	}
	impactCollection(t, p.root, "tests/test_a.py", "tests/test_b.py")
	status, out, diagnostic = runProjectVerb(t, "affected", "--root", p.root, "--base", "HEAD~1")
	if status != 0 || json.Unmarshal([]byte(out), &affected) != nil || affected.Selection.Why != "map" || affected.Selection.Total != 7 ||
		!slices.Equal(affected.Selection.Parts[""].Units, []string{"tests/test_a.py"}) {
		t.Fatalf("host selection must use the imported runner counts/graph: %d %s %s", status, out, diagnostic)
	}
}

func TestHeavyAnImportedMapCannotHideAnUnmappedNativeUnit(t *testing.T) {
	p := returnedImpactFixture(t)
	var impact project.ImpactMap
	if err := json.Unmarshal(p.data, &impact); err != nil {
		t.Fatal(err)
	}
	delete(impact.Parts[""].Units, "tests/test_a.py")
	data, _ := json.Marshal(impact)
	if err := os.WriteFile(p.file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if status, out, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file); status != 0 {
		t.Fatalf("pure import must accept native units without reconstructing default discovery: %d %s %s", status, out, diagnostic)
	}
	if err := os.WriteFile(filepath.Join(p.root, "src/b.py"), []byte("x = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git("commit", "-qam", "change")
	impactCollection(t, p.root, "tests/test_a.py", "tests/test_b.py")
	status, out, diagnostic := runProjectVerb(t, "affected", "--root", p.root, "--base", "HEAD~1")
	var result struct{ Selection project.Selection }
	if status != 0 || json.Unmarshal([]byte(out), &result) != nil || result.Selection.Why != "map" ||
		!slices.Equal(result.Selection.Parts[""].Units, []string{"tests/test_a.py", "tests/test_b.py"}) ||
		!slices.Equal(result.Selection.Parts[""].Modes["contract"], []string{"tests/test_a.py", "tests/test_b.py"}) {
		t.Fatalf("an unmapped native unit must run in every applicable mode: %d %s %s", status, out, diagnostic)
	}
}

func TestHeavyImpactImportRefusesInvalidMapsWithoutPoisoningHostCache(t *testing.T) {
	p := returnedImpactFixture(t)
	if status, out, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file); status != 0 {
		t.Fatalf("establish a good imported host map: %d %s %s", status, out, diagnostic)
	}
	status, published, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--nearest", "HEAD")
	if status != 0 {
		t.Fatalf("host export: %d %s %s", status, published, diagnostic)
	}
	for _, test := range []struct {
		name   string
		change func(*project.ImpactMap)
	}{
		{"schema", func(m *project.ImpactMap) { m.Schema++ }},
		{"recorder", func(m *project.ImpactMap) { m.Recorder++ }},
		{"project", func(m *project.ImpactMap) { m.Project = "other" }},
		{"tree", func(m *project.ImpactMap) { m.Tree = p.git("rev-parse", "HEAD~1^{tree}") }},
		{"part path", func(m *project.ImpactMap) { part := m.Parts[""]; part.Path = "other"; m.Parts[""] = part }},
		{"missing part", func(m *project.ImpactMap) { delete(m.Parts, "") }},
		{"extra part", func(m *project.ImpactMap) { m.Parts["foreign"] = m.Parts[""] }},
		{"extra unit", func(m *project.ImpactMap) { m.Parts[""].Units["tests/test_other.py"] = map[string]int{"light": 1} }},
		{"unknown mode", func(m *project.ImpactMap) { m.Parts[""].Units["tests/test_a.py"]["unknown"] = 1 }},
		{"negative count", func(m *project.ImpactMap) { m.Parts[""].Units["tests/test_a.py"]["light"] = -1 }},
		{"untracked path", func(m *project.ImpactMap) { m.Paths[0] = "not-tracked.py" }},
		{"escaping path", func(m *project.ImpactMap) { m.Paths[0] = "../outside" }},
		{"duplicate path", func(m *project.ImpactMap) { m.Paths[1] = m.Paths[0] }},
		{"units outside its paths", func(m *project.ImpactMap) { m.Paths, m.Edges = []string{}, [][]int{} }},
		{"unsorted paths", func(m *project.ImpactMap) { slices.Reverse(m.Paths) }},
		{"missing edge row", func(m *project.ImpactMap) { m.Edges = m.Edges[:len(m.Edges)-1] }},
		{"negative edge", func(m *project.ImpactMap) { m.Edges[0] = []int{-1} }},
		{"invalid edge", func(m *project.ImpactMap) { m.Edges[0] = []int{len(m.Paths)} }},
		{"duplicate edge", func(m *project.ImpactMap) { m.Edges[0] = []int{1, 1} }},
		{"unsorted edges", func(m *project.ImpactMap) { m.Edges[0] = []int{2, 1} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var changed project.ImpactMap
			if err := json.Unmarshal(p.data, &changed); err != nil {
				t.Fatal(err)
			}
			test.change(&changed)
			data, err := json.Marshal(changed)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.file, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if status, out, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file); status == 0 {
				t.Fatalf("invalid returned %s map accepted: %s %s", test.name, out, diagnostic)
			}
			if data, err := os.ReadFile(strings.TrimSpace(published)); err != nil || !bytes.Equal(data, p.data) {
				t.Fatalf("invalid %s map replaced the good host map: %s (%v)", test.name, data, err)
			}
		})
	}
	for _, data := range [][]byte{[]byte("{"), append(bytes.Clone(p.data), []byte(" {}")...), bytes.Replace(p.data, []byte(`"schema":2`), []byte(`"unknown":1,"schema":2`), 1)} {
		if err := os.WriteFile(p.file, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if status, out, _ := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file); status == 0 {
			t.Fatalf("malformed/unknown returned map accepted: %s", out)
		}
		if data, err := os.ReadFile(strings.TrimSpace(published)); err != nil || !bytes.Equal(data, p.data) {
			t.Fatalf("malformed map replaced the good host map: %s (%v)", data, err)
		}
	}
	if err := os.WriteFile(p.file, p.data, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"--merge", "--nearest"} {
		if status, out, diagnostic := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file, option, "HEAD"); status == 0 || !strings.Contains(diagnostic, "at most one") {
			t.Fatalf("import combined with %s must refuse the ambiguous operation: %d %s %s", option, status, out, diagnostic)
		}
	}
	marker := filepath.Join(p.root, ".keroack/project.toml")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, append(data, []byte("[project.tools]\nlight = \"go\"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, out, _ := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file); status == 0 {
		t.Fatalf("an uncommitted project/tool selection accepted the old tree map: %s", out)
	}
	if data, err := os.ReadFile(strings.TrimSpace(published)); err != nil || !bytes.Equal(data, p.data) {
		t.Fatalf("refused import changed the good host map: %s (%v)", data, err)
	}
	if err := os.WriteFile(marker, bytes.Replace(data, []byte(`id = "demo"`), []byte(`id = "../escaped"`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git("add", ".keroack/project.toml")
	p.git("commit", "-qm", "invalid cache project address")
	var escaping project.ImpactMap
	if err := json.Unmarshal(p.data, &escaping); err != nil {
		t.Fatal(err)
	}
	escaping.Project, escaping.Tree = "../escaped", p.git("rev-parse", "HEAD^{tree}")
	data, err = json.Marshal(escaping)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if status, out, _ := runProjectVerb(t, "impact", "--root", p.root, "--import", p.file); status == 0 {
		t.Fatalf("a committed project id outside the impact family was accepted: %s", out)
	}
}

// A test run runs each part's sync, then its tests, from its path, and stops at the first
// failure with its status. Its commands see the estate's caches and none of the caller's other
// variables, as a lane's do, but the worker budget a coordinator gives it.
func TestProjectTestRunsEachPartsSyncThenItsTestsFailingFast(t *testing.T) {
	t.Setenv("SOME_TOKEN", "secret")
	t.Setenv("PYTEST_XDIST_AUTO_NUM_WORKERS", "3")
	t.Setenv("UV_CACHE_DIR", "")
	infra, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	files := map[string]string{
		"registry.toml": "[env.linux]\n[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
			"[toolchains.demo]\nmarkers = [{ file = \"demo.toml\" }]\nlayers = [\"base\"]\nsync = [\"echo sync ${SOME_TOKEN:-none} ${UV_CACHE_DIR:+cached} ${PYTEST_XDIST_AUTO_NUM_WORKERS:-all} >> \\\"{root}/ran.log\\\"\"]\n" +
			"[toolchains.demo.tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\n" +
			"run = \"test \\\"$KEROACK_REPORT\\\" = \\\"{root}/.cache/lanes/test.json\\\"; for test in {selected}; do sh \\\"$test\\\" >> \\\"{root}/ran.log\\\"; done\"\n" +
			"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n",
		"project with spaces/.keroack/project.toml":     "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n[components.child]\npath = \"nested/part\"\n",
		"project with spaces/demo.toml":                 "",
		"project with spaces/nested/part/demo.toml":     "",
		"project with spaces/tests/pass.sh":             "echo passed\n",
		"project with spaces/tests/fail.sh":             "echo failed\nexit 3\n",
		"project with spaces/nested/part/tests/pass.sh": "echo nested passed\n",
		"project with spaces/nested/part/tests/fail.sh": "echo nested failed\nexit 3\n",
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	project, registry := filepath.Join(root, "project with spaces"), filepath.Join(root, "registry.toml")
	t.Chdir(project)
	ran := func() string {
		text, _ := os.ReadFile(filepath.Join(project, "ran.log"))
		return string(text)
	}
	for _, spelling := range []string{project, "."} {
		t.Run(spelling, func(t *testing.T) {
			for _, test := range []struct {
				paths  []string
				status int
				log    string
			}{
				{[]string{"tests/pass.sh", "nested/part/tests/pass.sh"}, 0, "sync none cached 3\npassed\nsync none cached 3\nnested passed\n"},
				{[]string{"nested/part/tests/fail.sh", "tests/pass.sh"}, 3, "sync none cached 3\nnested failed\n"},
				{[]string{"tests/fail.sh", "tests/pass.sh", "nested/part/tests/pass.sh"}, 3, "sync none cached 3\nfailed\n"},
			} {
				if err := os.Remove(filepath.Join(project, "ran.log")); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				args := append([]string{"project", "test", "--root", spelling, "--registry", registry, "--"}, test.paths...)
				status, out, stderr := run(t, Options{RepositoryRoot: infra}, args...)
				if status != test.status || ran() != test.log {
					t.Fatalf("%v: status %d, ran %q: %s %s", test.paths, status, ran(), out, stderr)
				}
				report, err := os.ReadFile(filepath.Join(project, ".cache", "lanes", "test.json"))
				if err != nil || !json.Valid(report) {
					t.Fatalf("absolute checkout report: %s (%v)", report, err)
				}
			}
		})
	}
	alias := filepath.Join(root, "project alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"test", "plan"} {
		args := []string{"project", operation, "--root", alias, "--registry", registry}
		if operation == "test" {
			args = append(args, "--", "tests/pass.sh")
		}
		before := ran()
		if status, _, stderr := run(t, Options{RepositoryRoot: infra}, args...); status == 0 || !strings.Contains(stderr, "repository root must be a physical directory") || ran() != before {
			t.Fatalf("%s must refuse a linked checkout before sync: status %d, %s", operation, status, stderr)
		}
	}
	t.Setenv("KEROACK_CACHE_UV_PATH", filepath.Join(project, "cache"))
	before := ran()
	if status, _, stderr := run(t, Options{RepositoryRoot: infra}, "project", "test", "--root", ".", "--registry", registry, "--", "tests/pass.sh"); status == 0 || !strings.Contains(stderr, "overlaps the checkout") || ran() != before {
		t.Fatalf("overlapping cache must refuse before sync: status %d, ran %q, %s", status, ran(), stderr)
	}
}

// A test run's report, .cache/lanes/test.json, is fresh whatever its status: each part's report,
// filtered and named from the repository, joined; it is complete only where every part ran to
// its end, and a request refused before any part runs, as one past its bound, reports nothing run;
// one whose runner's arguments spell past it fails before its runner. Both say they refused it
// for its size.
func TestProjectTestReportsEveryPartsTestsWhateverItsStatus(t *testing.T) {
	root := t.TempDir()
	toolchain := func(name string) string {
		return "[toolchains." + name + "]\nmarkers = [{ file = \"" + name + ".toml\" }]\nlayers = [\"base\"]\n" +
			"[toolchains." + name + ".tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\nreport = \"lines\"\n" +
			"run = \"for test in {selected}; do echo \\\"$test $(sh \\\"$test\\\" && echo passed || echo failed)\\\" >> \\\"$KEROACK_REPORT.raw\\\"; done; ! grep -q failed \\\"$KEROACK_REPORT.raw\\\" {report}\"\n" +
			"[toolchains." + name + ".lane]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n"
	}
	files := map[string]string{
		"registry.toml": "[env.linux]\n[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
			"[reports.lines]\nrecord = \"\"\nfilter = \"{tests: [inputs | split(\\\" \\\") | {id: (.[0] + \\\"::case\\\"), outcome: .[1]}], flaky: [], complete: true, build: \\\"passed\\\"}\"\n" +
			toolchain("demo") + toolchain("part") + regexp.MustCompile(`(?m)^run = .*$`).ReplaceAllLiteralString(toolchain("quiet"), `run = "true"`) +
			strings.Replace(toolchain("long"), "[toolchains.long.tests]\n", "[toolchains.long.tests]\n"+`select = "printf '%s\\0' \"$(printf '%030000d' 0)\""`+"\n", 1),
		"project/.keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n[components.sub]\npath = \"sub\"\n" +
			"[components.quiet]\npath = \"quiet\"\n[components.long]\npath = \"long\"\n",
		"project/demo.toml": "", "project/sub/part.toml": "", "project/quiet/quiet.toml": "", "project/long/long.toml": "",
		"project/tests/fail.sh":          "exit 3\n",
		"project/sub/tests/pass.sh":      "exit 0\n",
		"project/quiet/tests/pass.sh":    "exit 0\n",
		"project/long/tests/pass.sh":     "exit 0\n",
		"project/.cache/lanes/test.json": "stale",
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	project, registry := filepath.Join(root, "project"), filepath.Join(root, "registry.toml")
	var oversized []string
	for index := range 250 {
		oversized = append(oversized, fmt.Sprintf("tests/%0120d.sh", index))
	}
	for _, run := range []struct {
		files  []string
		status int
		report string
	}{
		{oversized, 1, `{"complete":false,"refused":"size","flaky":[],"tests":[]}`},
		{[]string{"long/tests/pass.sh"}, 2, `{"complete":false,"refused":"size","flaky":[],"tests":[],"test_exits":[2]}`},
		{[]string{"sub/tests/pass.sh", "README.md"}, 1, `{"complete":false,"refused":"unclaimed","flaky":[],"tests":[]}`},
		{[]string{"sub/tests/pass.sh", "tests/fail.sh"}, 1,
			`{"build":"passed","complete":true,"flaky":[],"tests":[{"id":"sub/tests/pass.sh::case","outcome":"passed"},{"id":"tests/fail.sh::case","outcome":"failed"}],"test_exits":[0,1]}`},
		{[]string{"tests/fail.sh", "sub/tests/pass.sh"}, 1,
			`{"complete":false,"flaky":[],"tests":[{"id":"tests/fail.sh::case","outcome":"failed"}],"test_exits":[1]}`},
		// A part whose run reports nothing leaves the run's completeness unknown.
		{[]string{"quiet/tests/pass.sh", "sub/tests/pass.sh"}, 0, `{"flaky":[],"tests":[{"id":"sub/tests/pass.sh::case","outcome":"passed"}],"test_exits":[0,0]}`},
	} {
		status, out, stderr := runProjectVerb(t, append([]string{"test", "--root", project, "--registry", registry, "--"}, run.files...)...)
		report, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "test.json"))
		if status != run.status || string(report) != run.report {
			t.Errorf("%v: status %d, report %s: %s %s", run.files, status, report, out, stderr)
		}
	}
}

// A test run that cannot start a part, or read the report a part wrote, still reports what its
// earlier parts ran, incomplete, with the error that ended it.
func TestProjectTestReportsItsEarlierPartsWhenAPartCannotRunOrReport(t *testing.T) {
	root := t.TempDir()
	toolchain := func(name, run string) string {
		return "[toolchains." + name + "]\nmarkers = [{ file = \"" + name + ".toml\" }]\nlayers = [\"base\"]\n" +
			"[toolchains." + name + ".tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\nreport = \"lines\"\nrun = \"" + run + " {report}\"\n" +
			"[toolchains." + name + ".lane]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n"
	}
	files := map[string]string{
		"registry.toml": "[env.linux]\n[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
			"[reports.lines]\nrecord = \"\"\nfilter = \"{tests: [inputs | {id: ., outcome: \\\"passed\\\"}], flaky: [], complete: true}\"\n" +
			// The project's own run removes gone, which then cannot start.
			toolchain("demo", "rm -rf gone; echo first >> \\\"$KEROACK_REPORT.raw\\\"") + toolchain("broken", "echo '{' > \\\"$KEROACK_REPORT\\\""),
		"project/.keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" +
			"[components.gone]\npath = \"gone\"\n[components.broken]\npath = \"broken\"\n",
		"project/demo.toml": "", "project/tests/pass.sh": "exit 0\n",
		"project/broken/broken.toml": "", "project/broken/tests/pass.sh": "exit 0\n",
	}
	project, registry := filepath.Join(root, "project"), filepath.Join(root, "registry.toml")
	for ended, last := range map[string]string{"gone": "gone/tests/pass.sh", "lanes/test.json": "broken/tests/pass.sh"} {
		files["project/gone/demo.toml"], files["project/gone/tests/pass.sh"] = "", "exit 0\n"
		for name, text := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		status, out, stderr := runProjectVerb(t, "test", "--root", project, "--registry", registry, "--", "tests/pass.sh", last)
		report, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "test.json"))
		exits := "[0]"
		if ended == "lanes/test.json" {
			exits = "[0,0]"
		}
		if status == 0 || !strings.Contains(stderr, ended) || string(report) != `{"complete":false,"flaky":[],"tests":[{"id":"first","outcome":"passed"}],"test_exits":`+exits+`}` {
			t.Errorf("%s: status %d, report %s: %s %s", ended, status, report, out, stderr)
		}
	}
}

// A test run's build failed on unresolved names only where every part whose build failed says so;
// a part that says another cause, or none, makes the run's cause other, whatever their order.
func TestProjectTestSaysItsBuildFailedOnUnresolvedNamesOnlyWhereEveryFailedPartDoes(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"registry.toml": "[env.linux]\n[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
			"[toolchains.demo]\nmarkers = [{ file = \"demo.toml\" }]\nlayers = [\"base\"]\n" +
			"[toolchains.demo.tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\nrun = \"cp report.json \\\"$KEROACK_REPORT\\\"\"\n" +
			"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n",
		"project/.keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n", "project/demo.toml": "",
	}
	for part, build := range map[string]string{
		"unresolved": `"build":"failed","build_cause":"unresolved"`, "named": `"build":"failed","build_cause":"unresolved"`,
		"other": `"build":"failed","build_cause":"other"`, "unsaid": `"build":"failed"`, "built": `"build":"passed"`,
	} {
		files["project/.keroack/project.toml"] += "[components." + part + "]\npath = \"" + part + "\"\n"
		files["project/"+part+"/demo.toml"] = ""
		files["project/"+part+"/tests/a.sh"] = "exit 0\n"
		files["project/"+part+"/report.json"] = `{` + build + `,"complete":true,"flaky":[],"tests":[]}`
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	project, registry := filepath.Join(root, "project"), filepath.Join(root, "registry.toml")
	for _, run := range []struct {
		parts []string
		cause string
		exits []int
	}{
		{[]string{"unresolved"}, "unresolved", []int{0}},
		{[]string{"unresolved", "named"}, "unresolved", []int{0, 0}},
		{[]string{"built", "unresolved", "built"}, "unresolved", []int{0, 0}},
		{[]string{"unresolved", "other"}, "other", []int{0, 0}},
		{[]string{"other", "unresolved"}, "other", []int{0, 0}},
		{[]string{"unresolved", "unsaid"}, "other", []int{0, 0}},
		{[]string{"unsaid", "unresolved"}, "other", []int{0, 0}},
		{[]string{"unsaid"}, "other", []int{0}},
	} {
		args := []string{"test", "--root", project, "--registry", registry, "--"}
		for _, part := range run.parts {
			args = append(args, part+"/tests/a.sh")
		}
		status, out, stderr := runProjectVerb(t, args...)
		report, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "test.json"))
		exits, err := json.Marshal(run.exits)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"build":"failed","build_cause":"` + run.cause + `","complete":true,"flaky":[],"tests":[],"test_exits":` + string(exits) + `}`; status != 0 || string(report) != want {
			t.Errorf("%v: status %d, report %s, want %s: %s %s", run.parts, status, report, want, out, stderr)
		}
	}
}

// A part's run names the engine that runs it by {engine}, whatever its path spells, and runs it
// there; a requested file's name is never read as the template's syntax.
func TestProjectTestNamesItsEngineToItsParts(t *testing.T) {
	for _, scripted := range []bool{false, true} {
		root := t.TempDir()
		engine, use := "", "printf '%s' {engine} > engine"
		if scripted {
			engine, use = filepath.Join(root, "an engine's", "keroack-provision"), "{engine} > engine"
		}
		files := map[string]string{
			"registry.toml": "[env.linux]\n[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
				"[toolchains.demo]\nmarkers = [{ file = \"demo.toml\" }]\nlayers = [\"base\"]\n" +
				"[toolchains.demo.tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\nrun = \"" + use + "; printf '%s' {selected} > selected\"\n" +
				"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 5\ncommands = [\"true\"]\n",
			"project/.keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n", "project/demo.toml": "",
			"project/tests/a_{engine}.sh": "exit 0\n",
			"project/tests/a_{root}.sh":   "exit 0\n",
		}
		if scripted {
			files["an engine's/keroack-provision"] = "#!/bin/sh\nprintf '%s' \"$0\"\n"
		}
		for name, text := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.Executable()
		if scripted {
			defer func(was func() (string, error)) { executable = was }(executable)
			executable, want = func() (string, error) { return engine, nil }, engine
		}
		project := filepath.Join(root, "project")
		status, _, stderr := runProjectVerb(t, "test", "--root", project, "--registry", filepath.Join(root, "registry.toml"), "--", "tests/a_{engine}.sh", "tests/a_{root}.sh")
		named, _ := os.ReadFile(filepath.Join(project, "engine"))
		selected, _ := os.ReadFile(filepath.Join(project, "selected"))
		if status != 0 || err != nil || string(named) != want || string(selected) != "tests/a_{engine}.shtests/a_{root}.sh" {
			t.Errorf("status %d, engine %q, not %q (%v), selected %q: %s", status, named, want, err, selected, stderr)
		}
	}
}

// A run's plan keeps the lanes its trigger selects, or the one it names; billable lanes only
// with the user's grant, within a budget its environment gives.
func TestAPlanForARunKeepsTheLanesItRuns(t *testing.T) {
	planned := func(env map[string]string, args ...string) map[string]any {
		t.Helper()
		for _, name := range []string{"KEROACK_BILLABLE_TESTS", "KEROACK_BILLABLE_BUDGET_USD"} {
			t.Setenv(name, env[name])
		}
		status, out, stderr := runProjectVerb(t, append([]string{"plan", "--root", "../project/testdata/python-components",
			"--execution", "hosted", "--host", "linux"}, args...)...)
		if status != 0 {
			t.Fatalf("%v: %d %s", args, status, stderr)
		}
		var plan map[string]any
		if err := json.Unmarshal([]byte(out), &plan); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	lanes := func(plan map[string]any) map[string]any {
		found := map[string]any{}
		for _, lane := range plan["lanes"].([]any) {
			found[lane.(map[string]any)["id"].(string)] = lane.(map[string]any)["env"]
		}
		return found
	}
	release := planned(map[string]string{"KEROACK_BILLABLE_BUDGET_USD": "0.5"}, "--trigger", "release")
	if schema, _ := publishedPlanSchema(t); schema.Validate(release) != nil {
		t.Errorf("a run's plan follows the published schema: %v", schema.Validate(release))
	}
	if _, budgeted := lanes(release)["test-python-billable"]; budgeted ||
		fmt.Sprint(release["grant_only"]) != "[test-python-billable test-client-billable]" {
		t.Errorf("release: %v, grant only %v", lanes(release), release["grant_only"])
	}
	granted := lanes(planned(map[string]string{"KEROACK_BILLABLE_TESTS": "1", "KEROACK_BILLABLE_BUDGET_USD": "0.5"}, "--trigger", "candidate"))
	if within, _ := granted["test-client-billable"].(map[string]any); within["KEROACK_BILLABLE_BUDGET_USD"] != "0.5" {
		t.Errorf("the grant runs every billable lane within the caller's budget: %v", granted)
	}
	if alone := lanes(planned(nil, "--trigger", "candidate", "--lane", "test-python-heavy")); len(alone) != 1 {
		t.Errorf("a named lane runs alone: %v", alone)
	}
}

// A lane whose map covers its mode and shows no test of it reads the change returns 3, with the
// fact a coordinator binds and the map's counts; without a map it runs every test.
func TestProjectSelectReportsResolvedNoneBeforeReturningThree(t *testing.T) {
	root, family, git := impactRepository(t)
	marker := filepath.Join(root, ".keroack/project.toml")
	text, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(strings.Replace(string(text), `["contract"]`, `["heavy"]`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tests/test_a.py"), []byte("# pytest.mark.heavy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "heavy fixture")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "src/a.py"), []byte("changed = True\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-qam", "code only")
	collection := func() string {
		context := git("rev-parse", "HEAD^{tree}")
		data, _ := json.Marshal(map[string]any{"schema": 1, "context": context, "parts": map[string]map[string][]string{"": {"heavy": {"tests/test_a.py"}}}, "commands": map[string]map[string]int{"": {"heavy": 1}}})
		file := filepath.Join(t.TempDir(), "collection.json")
		if err := os.WriteFile(file, data, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KEROACK_IMPACT_COLLECTION", file)
		return context
	}
	context := collection()
	status, out, diagnostic := runProjectVerb(t, "select", "--root", root, "--lane", "test-python-heavy", "--trigger", "candidate", "--base", base)
	if status != 0 || !strings.Contains(out, "selected=\n") || strings.Contains(diagnostic, "empty_selection") {
		t.Fatalf("without a map the change runs every test: %d %s %s", status, out, diagnostic)
	}
	tree := git("rev-parse", base+"^{tree}")
	impact := project.ImpactMap{Schema: project.MapSchema, Recorder: project.Recorder, Project: "demo", Tree: tree,
		Built: "2026-01-01T00:00:00Z", Full: "2026-01-01T00:00:00Z", Modes: []string{"heavy"},
		Parts: map[string]project.MapPart{"": {Path: ".", Units: map[string]map[string]int{"tests/test_a.py": {"heavy": 1}}}},
		Paths: []string{"src/a.py", "tests/test_a.py"}, Edges: [][]int{{}, {}}}
	file := filepath.Join(family, "demo", tree, fmt.Sprintf("map-%d.json", project.MapSchema))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(impact)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	status, out, diagnostic = runProjectVerb(t, "select", "--root", root, "--lane", "test-python-heavy", "--trigger", "candidate", "--base", base)
	var summary map[string]any
	for _, line := range strings.Split(diagnostic, "\n") {
		if strings.HasPrefix(line, "selection ") {
			if summary != nil {
				t.Fatal("duplicate selection")
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "selection ")), &summary); err != nil {
				t.Fatal(err)
			}
		}
	}
	if status != 3 {
		t.Fatalf("native none did not return3: %d %s %s", status, out, diagnostic)
	}
	expected := map[string]any{"lane": "test-python-heavy", "context": context}
	if !reflect.DeepEqual(summary["empty_selection"], expected) {
		t.Fatalf("status3 lost resolved-none evidence: %s", diagnostic)
	}
	if status != 3 || !strings.Contains(out, "selected=\n") || !strings.Contains(out, "context="+context+"\n") || summary["why"] != "map" || summary["selected"] != float64(0) {
		t.Fatalf("status %d: %s %s", status, out, diagnostic)
	}
	if _, err := os.Stat(filepath.Join(root, ".cache/lanes/test-python-heavy.json")); !os.IsNotExist(err) {
		t.Fatalf("none selection wrote a report: %v", err)
	}
	for _, row := range []struct{ trigger, file string }{{"weekly", ""}, {"candidate", "tests/test_a.py"}} {
		if row.file != "" {
			if err := os.WriteFile(filepath.Join(root, row.file), []byte("# pytest.mark.heavy\n# changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git("commit", "-qam", "test changed")
			collection()
		}
		status, out, diagnostic := runProjectVerb(t, "select", "--root", root, "--lane", "test-python-heavy", "--trigger", row.trigger, "--base", base)
		if status != 0 || strings.Contains(diagnostic, "empty_selection") || row.file != "" && !strings.Contains(out, "selected='"+row.file+"'") {
			t.Fatalf("all/files selection: %d %s %s", status, out, diagnostic)
		}
	}
}

func TestReplannersHonorExecutionScope(t *testing.T) {
	root, _, git := impactRepository(t)
	marker := filepath.Join(root, ".keroack/project.toml")
	text, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(strings.Replace(string(text), `["contract"]`, `["contract", "host"]`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "contract and host modes")
	report := `{"tests":[{"id":"tests/test_a.py","outcome":"passed"}],"flaky":[]}`
	for _, laneID := range []string{"test-python-host", "test-python-contract"} {
		file := filepath.Join(root, ".cache/lanes", laneID+".json")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(report), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	callers := []struct {
		verb string
		args []string
	}{
		{"collect", []string{"--root", root, "--trigger", "candidate"}},
		{"select", []string{"--root", root, "--trigger", "candidate"}},
		{"check-run", []string{"--root", root}},
	}
	for _, caller := range callers {
		t.Run(caller.verb, func(t *testing.T) {
			t.Setenv("KEROACK_EXECUTION", "")
			t.Setenv("ACT", "")
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-host"}, caller.args...)...); status != 0 {
				t.Fatalf("default hosted %s test-python-host: %d %s %s", caller.verb, status, out, stderr)
			}

			// ACT=true selects act, which also keeps Linux host lanes planned.
			t.Setenv("ACT", "true")
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-host"}, caller.args...)...); status != 0 {
				t.Fatalf("ACT=true %s test-python-host: %d %s %s", caller.verb, status, out, stderr)
			}
			t.Setenv("ACT", "")

			// Explicit --execution estate refuses deferred test-python-host and keeps test-python-contract.
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-host", "--execution", "estate"}, caller.args...)...); status == 0 || !strings.Contains(stderr, "planned here") {
				t.Fatalf("--execution estate %s test-python-host: %d %s %s", caller.verb, status, out, stderr)
			}
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-contract", "--execution", "estate"}, caller.args...)...); status != 0 {
				t.Fatalf("--execution estate %s test-python-contract: %d %s %s", caller.verb, status, out, stderr)
			}

			// KEROACK_EXECUTION=estate without --execution applies the same scope.
			t.Setenv("KEROACK_EXECUTION", "estate")
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-host"}, caller.args...)...); status == 0 || !strings.Contains(stderr, "planned here") {
				t.Fatalf("KEROACK_EXECUTION=estate %s test-python-host: %d %s %s", caller.verb, status, out, stderr)
			}
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-contract"}, caller.args...)...); status != 0 {
				t.Fatalf("KEROACK_EXECUTION=estate %s test-python-contract: %d %s %s", caller.verb, status, out, stderr)
			}

			// Unknown --execution is rejected with an error naming all four scopes.
			if status, out, stderr := runProjectVerb(t, append([]string{caller.verb, "--lane", "test-python-contract", "--execution", "cloud"}, caller.args...)...); status == 0 || !strings.Contains(stderr, "estate") {
				t.Fatalf("--execution cloud %s: %d %s %s", caller.verb, status, out, stderr)
			}
		})
	}

	// Discriminate hosted vs act vs estate on a cross-platform lane when --execution is omitted.
	dartRoot, _ := filepath.Abs("../project/testdata/dart-tui")
	t.Run("dart_verify_macos_discriminates_execution", func(t *testing.T) {
		for _, tc := range []struct {
			name, act, envExec string
			wantStatus         int
		}{
			{"hosted plans verify-macos", "", "", 0},
			{"act drops verify-macos", "true", "hosted", 1},
			{"estate drops verify-macos", "", "estate", 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("ACT", tc.act)
				t.Setenv("KEROACK_EXECUTION", tc.envExec)
				for _, args := range [][]string{
					{"collect", "--root", dartRoot, "--lane", "verify-macos", "--trigger", "candidate"},
					{"select", "--root", dartRoot, "--lane", "verify-macos", "--trigger", "candidate"},
				} {
					status, out, stderr := runProjectVerb(t, args...)
					if (status == 0) != (tc.wantStatus == 0) {
						t.Fatalf("%v status=%d wantStatus=%d out=%q stderr=%q", args, status, tc.wantStatus, out, stderr)
					}
				}
			})
		}
	})

	// Scoped project plan stamps Execution onto every planned lane while unscoped plans omit it.
	t.Run("scoped_plan_stamps_lane_execution", func(t *testing.T) {
		status, out, stderr := runProjectVerb(t, "plan", "--root", root, "--execution", "estate", "--host", "linux", "--trigger", "candidate")
		if status != 0 {
			t.Fatalf("scoped estate plan: %d %s", status, stderr)
		}
		var scoped struct {
			Lanes []map[string]any `json:"lanes"`
		}
		if err := json.Unmarshal([]byte(out), &scoped); err != nil {
			t.Fatal(err)
		}
		for _, lane := range scoped.Lanes {
			if lane["execution"] != "estate" {
				t.Errorf("scoped lane %v execution=%v, want estate", lane["id"], lane["execution"])
			}
		}
		status, raw, stderr := runProjectVerb(t, "plan", "--root", root, "--execution", "estate", "--host", "linux")
		if status != 0 {
			t.Fatalf("unscoped estate plan: %d %s", status, stderr)
		}
		var unscoped struct {
			Lanes []map[string]any `json:"lanes"`
		}
		if err := json.Unmarshal([]byte(raw), &unscoped); err != nil {
			t.Fatal(err)
		}
		for _, lane := range unscoped.Lanes {
			if _, present := lane["execution"]; present {
				t.Errorf("unscoped lane %v execution=%v, want omitted", lane["id"], lane["execution"])
			}
		}
	})
	// Single-lane dispatch and replanners refuse quarantine and billable lanes under estate.
	t.Run("estate_refuses_quarantine_and_billable_single_lane", func(t *testing.T) {
		text, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, []byte(strings.Replace(string(text), `["contract", "host"]`, `["contract", "host", "billable", "quarantine"]`, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-qm", "add billable and quarantine modes")
		t.Setenv("ACT", "")
		t.Setenv("KEROACK_EXECUTION", "estate")
		t.Setenv("KEROACK_BILLABLE_TESTS", "1")
		for _, laneID := range []string{"test-python-quarantine", "test-python-billable"} {
			for _, args := range [][]string{
				{"plan", "--root", root, "--execution", "estate", "--host", "linux", "--trigger", "release", "--lane", laneID},
				{"collect", "--root", root, "--lane", laneID, "--trigger", "candidate"},
				{"select", "--root", root, "--lane", laneID, "--trigger", "candidate"},
				{"check-run", "--root", root, "--lane", laneID},
			} {
				if status, out, stderr := runProjectVerb(t, args...); status == 0 || !strings.Contains(stderr, "planned here") {
					t.Fatalf("estate accepted deferred %s (%v): %d %s %s", laneID, args, status, out, stderr)
				}
			}
		}
		if status, out, stderr := runProjectVerb(t, "plan", "--root", "../project/testdata/python-components", "--execution", "estate", "--host", "linux", "--trigger", "candidate", "--lane", "quality-tooling"); status == 0 || !strings.Contains(stderr, "planned here") {
			t.Fatalf("estate accepted deferred node-tests lane quality-tooling: %d %s %s", status, out, stderr)
		}
		if status, _, stderr := runProjectVerb(t, "plan", "--root", "../project/testdata/python-components", "--execution", "hosted", "--host", "linux", "--trigger", "candidate", "--lane", "quality-tooling"); status != 0 {
			t.Fatalf("hosted refused quality-tooling: %d %s", status, stderr)
		}
	})
}

func TestProjectExecutionCommand(t *testing.T) {
	for _, tc := range []struct {
		act, envExec, want string
	}{
		{"", "", "hosted"},
		{"", "estate", "estate"},
		{"", "act", "act"},
		{"true", "", "act"},
		{"true", "estate", "act"},
	} {
		t.Run(tc.act+"/"+tc.envExec, func(t *testing.T) {
			t.Setenv("ACT", tc.act)
			t.Setenv("KEROACK_EXECUTION", tc.envExec)
			status, out, stderr := runProjectVerb(t, "execution")
			if status != 0 || strings.TrimSpace(out) != tc.want {
				t.Fatalf("project execution ACT=%q KEROACK_EXECUTION=%q -> (%d, %q, %q), want %q",
					tc.act, tc.envExec, status, out, stderr, tc.want)
			}
		})
	}
	if status, _, _ := runProjectVerb(t, "execution", "--root", "."); status == 0 {
		t.Fatal("project execution accepted unexpected option")
	}
}

func TestProjectSelectQuotesEachTestIdentity(t *testing.T) {
	root, family, git := impactRepository(t)
	identities := []string{"tests/test_a space.py", "tests/test_it's.py", "tests/test_$(touch injected).py", "tests/test_a; touch injected; echo x.py"}
	slices.Sort(identities)
	units := map[string]map[string]int{}
	for _, identity := range identities {
		if err := os.WriteFile(filepath.Join(root, identity), []byte("# pytest.mark.contract\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		units[identity] = map[string]int{"light": 1, "contract": 1}
	}
	git("add", "-A")
	git("commit", "-qm", "test identities")
	base := git("rev-parse", "HEAD")
	tree := git("rev-parse", "HEAD^{tree}")
	impact := project.ImpactMap{Schema: project.MapSchema, Recorder: project.Recorder, Project: "demo", Tree: tree,
		Built: "2026-01-01T00:00:00Z", Full: "2026-01-01T00:00:00Z", Modes: []string{"light", "contract"},
		Parts: map[string]project.MapPart{"": {Path: ".", Units: units}},
		Paths: identities, Edges: make([][]int, len(identities))}
	file := filepath.Join(family, "demo", tree, fmt.Sprintf("map-%d.json", project.MapSchema))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(impact)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, identity := range identities {
		if err := os.WriteFile(filepath.Join(root, identity), []byte("# pytest.mark.contract\n# changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("commit", "-qam", "changed tests")
	data, _ = json.Marshal(map[string]any{"schema": 1, "context": git("rev-parse", "HEAD^{tree}"),
		"parts":    map[string]map[string][]string{"": {"contract": identities}},
		"commands": map[string]map[string]int{"": {"contract": 1}}})
	file = filepath.Join(t.TempDir(), "collection.json")
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEROACK_IMPACT_COLLECTION", file)
	status, out, diagnostic := runProjectVerb(t, "select", "--root", root, "--lane", "test-python-contract", "--trigger", "candidate", "--base", base, "--execution", "estate")
	if status != 0 {
		t.Fatalf("select: %d %s %s", status, out, diagnostic)
	}
	selected := strings.TrimPrefix(strings.Split(out, "\n")[0], "selected=")
	command := exec.Command("bash", "-euo", "pipefail", "-c", strings.ReplaceAll(`printf '%s\0' {selected}`, "{selected}", selected))
	command.Dir = root
	output, err := command.CombinedOutput()
	want := strings.Join(identities, "\x00") + "\x00"
	if err != nil || string(output) != want {
		t.Errorf("selected identities must each run as one literal argument: %q, want %q (%v); select: %s %s", output, want, err, out, diagnostic)
	}
	if _, err := os.Stat(filepath.Join(root, "injected")); !os.IsNotExist(err) {
		t.Errorf("a selected identity executed shell syntax: %v", err)
	}
}

func TestProjectCheckVersionsCLI(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	for rel, body := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\n",
		"go.mod":                "module demo\n\ngo 1.27\n",
		"version.txt":           "v0.2.0-rc.1\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-qm", "initial")

	status, out, diag := runProjectVerb(t, "check-versions", "--root", root, "--tag", "v0.2.0-rc.1")
	if status != 0 {
		t.Fatalf("valid check-versions failed: status=%d out=%s diag=%s", status, out, diag)
	}
	status, out, diag = runProjectVerb(t, "check-versions", "--root", root, "--tag", "v0.2.0")
	if status != 1 || !strings.Contains(out, "does not match version.txt") {
		t.Fatalf("mismatched tag should fail: status=%d out=%s diag=%s", status, out, diag)
	}
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("v0.1.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, out, diag = runProjectVerb(t, "check-versions", "--root", root)
	if status != 1 || !strings.Contains(out, "advance monotonically") {
		t.Fatalf("downgrade should fail: status=%d out=%s diag=%s", status, out, diag)
	}
}

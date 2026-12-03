package project

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAHooksOnlyLanePreservesItsPartsCollectionAndRecordsNothing(t *testing.T) {
	p := newImpactProject(t)
	light, quality := p.lane("quality-python"), p.lane("quality")
	if len(quality.Tests) != 0 || light.Component != quality.Component || light.Mode != quality.Mode {
		t.Fatal("the hooks-only lane must share the own light lane's part and mode")
	}
	if environment, err := p.registry.CollectLane(p.root, light, "candidate"); err != nil || len(environment) == 0 {
		t.Fatalf("the own light lane must collect its tests: %v (%v)", environment, err)
	}
	tree := p.git("rev-parse", "HEAD^{tree}")
	files := []string{
		filepath.Join(".cache", "impact", "collection", tree, "_", "light", "prepared.json"),
		filepath.Join(".cache", "impact", "record", tree, "_", "light", "prepared.json"),
	}
	for _, file := range files {
		p.write(file, "the own light lane's existing data\n")
	}
	if environment, err := p.registry.CollectLane(p.root, quality, "candidate"); err != nil || len(environment) != 0 {
		t.Errorf("the hooks-only lane collects in %v (%v), want no environment", environment, err)
	}
	selection, err := p.registry.SelectLane(p.root, p.maps, quality, "candidate", "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if selection.Record != "" || !slices.Equal(selection.Hooks, []string{"--all-files"}) {
		t.Errorf("the hooks-only lane selects %+v, want hooks alone and no impact recording", selection)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(p.root, file))
		if err != nil || string(data) != "the own light lane's existing data\n" {
			t.Errorf("the hooks-only lane changed %s: %q (%v)", file, data, err)
		}
	}
}

func TestIncompleteStaleOrUnownedCollectionCannotSelectTests(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*collectionFixture)
	}{
		{"schema", func(c *collectionFixture) { c.Schema++ }},
		{"stale candidate", func(c *collectionFixture) { c.Context = "another candidate" }},
		{"missing part", func(c *collectionFixture) { delete(c.Parts, "") }},
		{"extra part", func(c *collectionFixture) { c.Parts["foreign"] = map[string][]string{"light": {}} }},
		{"missing mode", func(c *collectionFixture) { delete(c.Parts[""], "contract") }},
		{"unfinished mode", func(c *collectionFixture) { c.Parts[""]["light"] = nil }},
		{"unknown mode", func(c *collectionFixture) { c.Parts[""]["other"] = []string{} }},
		{"unfinished command", func(c *collectionFixture) { c.Commands[""]["light"]-- }},
		{"extra command", func(c *collectionFixture) { c.Commands[""]["light"]++ }},
		{"duplicate unit", func(c *collectionFixture) { c.Parts[""]["light"] = append(c.Parts[""]["light"], "tests/test_a.py") }},
		{"untracked unit", func(c *collectionFixture) {
			c.Parts[""]["light"] = append(c.Parts[""]["light"], "tests/test_absent.py")
		}},
		{"path escape", func(c *collectionFixture) { c.Parts[""]["light"] = []string{"../tests/test_a.py"} }},
		{"path alias", func(c *collectionFixture) { c.Parts[""]["light"] = []string{"tests/../tests/test_a.py"} }},
		{"wrong owner", func(c *collectionFixture) { c.Parts[""]["light"] = append(c.Parts[""]["light"], "engine.go") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			p.record("HEAD", nil)
			p.write("README.md", "changed\n")
			p.commit()
			file := p.collection()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var collection collectionFixture
			if err := json.Unmarshal(data, &collection); err != nil {
				t.Fatal(err)
			}
			test.change(&collection)
			data, _ = json.Marshal(collection)
			if err := os.WriteFile(file, data, 0o644); err != nil {
				t.Fatal(err)
			}
			changes, err := Changes(p.root, "HEAD~1")
			if err != nil {
				t.Fatal(err)
			}
			_, selected, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
			if err != nil || selected.Why == "map" || selected.Parts[""].Units != nil {
				t.Fatalf("invalid collection certified a selective run: %+v (%v)", selected, err)
			}
		})
	}
}

func TestPreparedCollectionSelectsANewEligibleUnitWithoutCollectingModules(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("tests/spec_native.py", "raise RuntimeError('data APIs must not import test modules')\n")
	p.commit()
	p.write("tests/conftest.py", "raise RuntimeError('data APIs must not import project code')\n")
	changes := []Change{{Path: "tests/spec_native.py", Status: 'A'}}
	file := p.collection()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var collection collectionFixture
	if err := json.Unmarshal(data, &collection); err != nil {
		t.Fatal(err)
	}
	for mode := range collection.Parts[""] {
		collection.Parts[""][mode] = append(collection.Parts[""][mode], "tests/spec_native.py")
	}
	data, _ = json.Marshal(collection)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, selected, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || selected.Why != "map" || !slices.Equal(selected.Parts[""].Units, []string{"tests/spec_native.py"}) {
		t.Fatalf("new eligible unit did not retain selective execution: %+v (%v)", selected, err)
	}
	t.Setenv("KEROACK_IMPACT_COLLECTION", filepath.Join(t.TempDir(), "missing.json"))
	if _, err := p.registry.PlanImpact(p.root, p.maps, false); err != nil {
		t.Fatalf("pure planning executed project code: %v", err)
	}
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	_, fallback, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || fallback.Why != "collection unavailable" || fallback.Parts[""].Units != nil {
		t.Fatalf("missing inventory did not fail closed: %+v (%v)", fallback, err)
	}
}

func TestMergeRequiresACompleteCurrentNativeCollection(t *testing.T) {
	p := newImpactProject(t)
	record := t.TempDir()
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	p.partial(record, "light", map[string]int{"tests/test_a.py": 1}, nil)
	if _, err := p.registry.MergeImpact(p.root, p.maps, record, false); err == nil {
		t.Fatal("a partial recording without native discovery was published as a complete map")
	}
	if _, err := os.Stat(filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), mapFile)); !os.IsNotExist(err) {
		t.Fatalf("refused merge changed the map: %v", err)
	}
}

func TestMissingCollectionPlansTheNativeCommandsNeededBeforeRecording(t *testing.T) {
	p := newImpactProject(t)
	p.write("tests/conftest.py", "raise RuntimeError('planning must not import project code')\n")
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	plan, err := p.registry.PlanImpact(p.root, p.maps, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Reason != "collection unavailable" || plan.Collection == nil || plan.Collection.Context == "" {
		t.Fatalf("recording plan omitted the required native discovery request: %+v", plan)
	}
	if got := asJSON(plan.Collection.Parts); got != `{"":{"contract":1,"light":1}}` || !plan.Full || plan.Parts[""].Units != nil {
		t.Fatalf("recording plan did not require both complete native candidate commands: %s, %+v", got, plan)
	}
}

func TestNativeCollectionPreservesModeSpecificFiles(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("tests/test_new.py", "")
	p.commit()
	file := p.collection()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var collection collectionFixture
	if err := json.Unmarshal(data, &collection); err != nil {
		t.Fatal(err)
	}
	collection.Parts[""]["contract"] = slices.DeleteFunc(collection.Parts[""]["contract"], func(unit string) bool { return unit == "tests/test_new.py" })
	data, _ = json.Marshal(collection)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, selected, err := p.registry.Select(p.root, "HEAD~1", []Change{{Path: "tests/test_new.py", Status: 'A'}}, p.maps, "", nil)
	if err != nil || selected.Why != "map" || !slices.Equal(selected.Parts[""].Modes["light"], []string{"tests/test_new.py"}) || len(selected.Parts[""].Modes["contract"]) != 0 {
		t.Fatalf("native mode discovery was flattened: %+v (%v)", selected, err)
	}
}

func TestAConftestModeChangeRunsKnownFilesInEveryEligibleCandidateMode(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("tests/conftest.py", "# the native hook now assigns contract to test_b.py\n")
	p.commit()
	p.collection()
	_, selected, err := p.registry.Select(p.root, "HEAD~1", []Change{{Path: "tests/conftest.py", Status: 'M'}}, p.maps, "", nil)
	if err != nil || selected.Why != "map" || !slices.Equal(selected.Parts[""].Modes["contract"], []string{"tests/test_a.py", "tests/test_b.py"}) {
		t.Fatalf("historical mode counts suppressed a currently eligible dependent: %+v (%v)", selected, err)
	}
}

func TestNativeCandidateModesIncludeAnAlternateIndexesFirstContract(t *testing.T) {
	p := newImpactProject(t)
	p.write("tests/test_a.py", "")
	p.commit()
	p.record("HEAD", nil)
	index := filepath.Join(p.root, ".git", "index")
	defaultIndex, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	alternate := filepath.Join(t.TempDir(), "candidate-index")
	if err := os.WriteFile(alternate, defaultIndex, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_INDEX_FILE", alternate)
	p.write("tests/test_candidate_contract.py", "import pytest\n@pytest.mark.contract\ndef test_contract(): pass\n")
	p.git("add", "tests/test_candidate_contract.py")
	unchanged, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(defaultIndex, unchanged) {
		t.Fatalf("the default index changed: %v", err)
	}
	plan, err := p.registry.Plan(p.root, p.engine(), "host", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan.Lanes, func(lane Planned) bool { return lane.Component == "" && lane.Mode == "contract" }) {
		t.Fatal("the prepared native candidate plan omitted its first contract mode")
	}
	p.git("commit", "-qm", "candidate")
	p.collection()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	_, selected, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || selected.Why != "map" || !slices.Equal(selected.Parts[""].Modes["contract"], []string{"tests/test_candidate_contract.py"}) {
		t.Fatalf("the current candidate index did not retain contract selection: %+v (%v)", selected, err)
	}
}

// Without a usable collection, a change another part's tests read by the map runs that part whole.
func TestAnUnusableCollectionRunsEveryRecordedPartWhole(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", func(m *ImpactMap) {
		m.Paths = append(m.Paths, "engine.go")
		m.Edges = append(m.Edges, []int{})
		m.Edges[1] = append(m.Edges[1], len(m.Paths)-1)
	})
	p.write("engine.go", "package demo\n\nconst x = 1\n")
	p.commit()
	if err := os.WriteFile(p.collection(), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	_, selected, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || selected.Why == "map" || selected.Parts[""].Units != nil || selected.Parts["engine"].Units != nil {
		t.Fatalf("an unusable collection left a part the change reaches by the map unrun: %+v (%v)", selected, err)
	}
}

package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// collectingUv is a uv whose test commands list the project's two test files as pytest's
// collection reports them, where the lane's collection asks for them.
const collectingUv = `#!/bin/bash
[[ -n "${KEROACK_IMPACT_COLLECTION_RECORD:-}" && "$PYTEST_ADDOPTS" == *--collect-only* ]] || exit 0
printf '{"schema": 1, "context": "%s", "component": "%s", "mode": "%s", "units": ["tests/test_a.py", "tests/test_b.py"]}' \
  "$KEROACK_IMPACT_CONTEXT" "$KEROACK_IMPACT_COMPONENT" "$KEROACK_IMPACT_MODE" \
  > "$KEROACK_IMPACT_COLLECTION_RECORD/$KEROACK_IMPACT_MODE-$$.json"
`

func (p *impactProject) lane(id string) Planned {
	p.t.Helper()
	plan, err := p.registry.Plan(p.root, p.engine(), "hosted", "linux")
	if err != nil {
		p.t.Fatal(err)
	}
	index := slices.IndexFunc(plan.Lanes, func(lane Planned) bool { return lane.ID == id })
	if index < 0 {
		p.t.Fatalf("no lane %s", id)
	}
	return plan.Lanes[index]
}

// collect lists lane's test files at trigger as the lane action's collection does, unconfined.
func (p *impactProject) collect(lane Planned, trigger string) {
	p.t.Helper()
	environment, err := p.registry.CollectLane(p.root, lane, trigger)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, test := range lane.Tests {
		command := exec.Command("bash", "-euo", "pipefail", "-c", strings.ReplaceAll(test, "{selected}", ""))
		command.Dir, command.Env = filepath.Join(p.root, lane.Path), append(os.Environ(), environment...)
		_ = command.Run()
	}
}

// A lane collects its test files natively, into an emptied directory of its part and mode, where
// it records its impact and its stage selects from them: a candidate's, a landing's and a full
// run's; a lane that records none collects nothing.
func TestALaneCollectsItsTestsWhereItsStageSelectsFromThem(t *testing.T) {
	p := newImpactProject(t)
	quality := p.lane("quality-python")
	tree := p.git("rev-parse", "HEAD^{tree}")
	dir := filepath.Join(p.root, ".cache", "impact", "collection", tree, "_", "light")
	p.write(".cache/impact/collection/"+tree+"/_/light/stale.json", "{}")
	for _, trigger := range []string{"candidate", "landing", "weekly"} {
		environment, err := p.registry.CollectLane(p.root, quality, trigger)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"PYTEST_ADDOPTS=--collect-only", "KEROACK_IMPACT_COLLECTION_RECORD=" + dir, "KEROACK_IMPACT_ROOT=" + p.root,
			"KEROACK_IMPACT_CONTEXT=" + tree, "KEROACK_IMPACT_COMPONENT=", "KEROACK_IMPACT_MODE=light"}
		if !slices.Equal(environment, want) {
			t.Errorf("at %s the lane collects in %v", trigger, environment)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("at %s the collection starts from %v: %v", trigger, entries, err)
		}
	}
	plan, err := p.registry.Plan(p.root, p.engine(), "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	engine := plan.Lanes[slices.IndexFunc(plan.Lanes, func(lane Planned) bool { return lane.Component == "engine" && len(lane.Tests) > 0 })]
	if environment, err := p.registry.CollectLane(p.root, engine, "candidate"); err != nil || environment != nil {
		t.Errorf("%s collects in %v: %v", engine.ID, environment, err)
	}
}

// A lane selects its own tests after its sync, as its run's stage says: a candidate's and a
// landing's lane collect their files natively and run those their change reaches by the map, or
// none, recording the map where the family lacks it; a weekly run's lane runs every test.
func TestALaneSelectsItsTestsAsItsStageSays(t *testing.T) {
	p := newImpactProject(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(collectingUv), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	base := p.git("rev-parse", "HEAD")
	current := func(m *ImpactMap) { m.Full = time.Now().UTC().Format(time.RFC3339) }
	p.record("HEAD", current)
	p.write("src/b.py", "changed = True\n")
	p.commit()
	quality := p.lane("quality-python")
	selected := func(trigger, base string) *LaneSelection {
		t.Helper()
		p.collect(quality, trigger)
		selection, err := p.registry.SelectLane(p.root, p.maps, quality, trigger, base, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		return selection
	}
	var summary bytes.Buffer
	p.collect(quality, "candidate")
	if _, err := p.registry.SelectLane(p.root, p.maps, quality, "candidate", base, &summary); err != nil {
		t.Fatal(err)
	}
	// The map counts the lane's own mode's tests alone: eight light, beside one contract test.
	if !strings.Contains(summary.String(), `"selected":5,"total":8`) {
		t.Errorf("the lane counts %s", summary.String())
	}
	mapped := selected("candidate", base)
	if !slices.Equal(mapped.Run, []string{"tests/test_b.py"}) || mapped.Record == "" ||
		filepath.Dir(filepath.Dir(filepath.Dir(mapped.Record))) != filepath.Join(p.root, ".cache", "impact", "record") {
		t.Errorf("a candidate's lane runs %v, recording in %q", mapped.Run, mapped.Record)
	}
	// A recording's context is Git's own name of the candidate's tree.
	if tree := p.git("rev-parse", "HEAD^{tree}"); mapped.Context != tree || filepath.Base(filepath.Dir(filepath.Dir(mapped.Record))) != tree {
		t.Errorf("a candidate's context %q, recording in %q, want the tree %s", mapped.Context, mapped.Record, tree)
	}
	// A full run runs every test and records the tree's full map.
	if weekly := selected("weekly", base); weekly.Run != nil || weekly.Record == "" {
		t.Errorf("a weekly lane runs %v, recording in %q", weekly.Run, weekly.Record)
	}
	if landing := selected("landing", base); !slices.Equal(landing.Run, mapped.Run) || landing.Record != mapped.Record {
		t.Errorf("a landing lane runs %v, recording in %q", landing.Run, landing.Record)
	}
	// A candidate without a base, as a landed tip's recording runs, runs every test and records.
	if whole := selected("candidate", ""); whole.Run != nil || whole.Record == "" {
		t.Errorf("a candidate's lane without a base runs %v, recording in %q", whole.Run, whole.Record)
	}
	// A map records a committed tree: a worktree holding a change, staged or not, runs its
	// selection and records none.
	p.write("src/a.py", "dirty = True\n")
	if dirty := selected("candidate", ""); dirty.Record != "" {
		t.Errorf("a dirty worktree records in %q", dirty.Record)
	}
	p.git("add", "src/a.py")
	if staged := selected("candidate", ""); staged.Record != "" {
		t.Errorf("a staged change records in %q", staged.Record)
	}
	p.git("reset", "-q", "--hard")
	// A file Git neither tracks nor ignores may change what the tests observe, as an untracked
	// conftest.py does; the lane says why it records no map.
	p.write("conftest.py", "import os\n")
	var why bytes.Buffer
	p.collect(quality, "candidate")
	if untracked, err := p.registry.SelectLane(p.root, p.maps, quality, "candidate", "", &why); err != nil || untracked.Record != "" ||
		!strings.Contains(why.String(), "map not recorded (the worktree differs from HEAD: conftest.py)") {
		t.Errorf("an untracked conftest.py records in %q, saying %q: %v", untracked.Record, why.String(), err)
	}
	if err := os.Remove(filepath.Join(p.root, "conftest.py")); err != nil {
		t.Fatal(err)
	}
	untouched := p.git("rev-parse", "HEAD")
	p.record("HEAD", current)
	p.write("README.md", "read me\n")
	p.commit()
	if none := selected("candidate", untouched); none.Run == nil || len(none.Run) != 0 {
		t.Errorf("a change no test reads runs %v", none.Run)
	}
}

// A lane runs its hooks as its run's stage says: a candidate's, given its base, on the files from
// the base to HEAD; one without a base, or at a stage that runs every test, on every file.
func TestALaneScopesItsHooksAsItsStageSays(t *testing.T) {
	p := newImpactProject(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(collectingUv), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := p.git("rev-parse", "HEAD")
	p.write("src/b.py", "changed = True\n")
	p.commit()
	quality := p.lane("quality")
	for _, run := range []struct {
		trigger, base string
		hooks         []string
	}{
		{"candidate", base, []string{"--from-ref", base, "--to-ref", "HEAD"}},
		{"candidate", "", []string{"--all-files"}},
		{"weekly", base, []string{"--all-files"}},
	} {
		selection, err := p.registry.SelectLane(p.root, p.maps, quality, run.trigger, run.base, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(selection.Hooks, run.hooks) {
			t.Errorf("at %s from %q the hooks run %v", run.trigger, run.base, selection.Hooks)
		}
	}
}

// A lane's collection and selection keep to its own part and mode: the project's light lane
// selects by its map though no other lane, of another part or mode, collected yet.
func TestALanesSelectionKeepsToItsOwnPartAndMode(t *testing.T) {
	p := newImpactProject(t)
	marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" +
		"[components.engine]\npath = \"go.mod\"\n[components.contracts]\npath = \"contracts\"\n"
	p.write(".keroack/project.toml", marker)
	p.write("contracts/pyproject.toml", "")
	p.write("contracts/pytest.ini", "[pytest]\n")
	p.write("contracts/uv.lock", "")
	p.write("contracts/tests/test_c.py", "")
	p.commit()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(collectingUv), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	base := p.git("rev-parse", "HEAD")
	p.record("HEAD", func(m *ImpactMap) {
		m.Full = time.Now().UTC().Format(time.RFC3339)
		m.Parts["contracts"] = MapPart{Path: "contracts", Units: map[string]map[string]int{}}
	})
	p.write("src/b.py", "changed = True\n")
	p.commit()
	p.collect(p.lane("quality-python"), "candidate")
	selected, err := p.registry.SelectLane(p.root, p.maps, p.lane("quality-python"), "candidate", base, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(selected.Run, []string{"tests/test_b.py"}) {
		t.Errorf("the project's light lane runs %v", selected.Run)
	}
}

// Every trigger names its stage, one of mapped and full; no default stands in.
func TestEachTriggerNamesItsStage(t *testing.T) {
	registry := string(must(os.ReadFile(filepath.Join(infraRoot, "scaffold", "templates", "registry.toml"))))
	for _, stage := range []string{"", "landing = \"reached\"\n"} {
		edited := strings.Replace(registry, "landing = \"mapped\"\n", stage, 1)
		if _, err := ReadRegistry(strings.NewReader(edited)); err == nil || !strings.Contains(err.Error(), "stage of landing") {
			t.Errorf("%q: %v", stage, err)
		}
	}
}

// A lane of billable tests, of whatever kind, runs only with the user's grant, whatever budget
// the caller gives: a Go part's, and the python-components fixture's Python and Dart lanes.
func TestABillableLaneSelectsNothingWithoutTheGrant(t *testing.T) {
	p := newImpactProject(t)
	p.write("engine_test.go", "package demo\n\nimport \"testing\"\n\nfunc TestBillableProvider(t *testing.T) {}\n")
	p.commit()
	plan, err := p.registry.Plan(p.root, p.engine(), "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(plan.Lanes, func(lane Planned) bool { return lane.Mode == "billable" && lane.Component == "engine" })
	if index < 0 {
		t.Fatal("no billable lane of the Go part")
	}
	for _, grant := range []struct{ tests, budget string }{{"", ""}, {"", "0.5"}, {"1", ""}, {"1", "0.5"}} {
		t.Setenv("KEROACK_BILLABLE_TESTS", grant.tests)
		t.Setenv("KEROACK_BILLABLE_BUDGET_USD", grant.budget)
		_, err := p.registry.SelectLane(p.root, p.maps, plan.Lanes[index], "release", "", os.Stderr)
		if refused := grant.tests != "1"; (err != nil) != refused ||
			refused && !strings.Contains(err.Error(), "runs billable tests only with the user's grant") {
			t.Errorf("grant %+v: %v", grant, err)
		}
	}
	root, components := componentsPlan(t, p.registry)
	t.Setenv("KEROACK_BILLABLE_TESTS", "")
	t.Setenv("KEROACK_BILLABLE_BUDGET_USD", "0.5")
	for _, lane := range components.Lanes {
		if lane.Mode != "billable" {
			continue
		}
		if _, err := p.registry.SelectLane(root, p.maps, lane, "release", "", os.Stderr); err == nil ||
			!strings.Contains(err.Error(), "runs billable tests only with the user's grant") {
			t.Errorf("%s within a budget, without the grant: %v", lane.ID, err)
		}
	}
}

// A change of a project's or a part's own manifest runs the parts it reaches whole in every mode,
// at a candidate as at a landing, whatever the map covers.
func TestAManifestChangeRunsThePartsItReachesWholeInEveryModeAtEveryStage(t *testing.T) {
	p := newImpactProject(t)
	p.declare("heavy", "host")
	p.write("tests/test_h.py", "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n")
	p.write("tests/test_o.py", "import pytest\n\n@pytest.mark.host\ndef test_o():\n    pass\n")
	p.write("engine_test.go", "package demo\n\nimport \"testing\"\n\nfunc TestHeavyEngine(t *testing.T) {}\n")
	p.commit()
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
	})
	for _, manifest := range []struct {
		file  string
		lanes []string
	}{{"pyproject.toml", []string{"test-python-heavy", "test-python-host"}}, {"go.mod", []string{"test-engine-heavy"}}} {
		base := p.git("rev-parse", "HEAD")
		p.write(manifest.file, "# "+manifest.file+" changed\n")
		p.commit()
		for _, trigger := range []string{"candidate", "landing"} {
			for _, id := range manifest.lanes {
				lane := p.lane(id)
				p.laneCollection("", lane.Mode, func(string) bool { return false })
				selection, err := p.registry.SelectLane(p.root, p.maps, lane, trigger, base, io.Discard)
				if err != nil || selection.Run != nil {
					t.Errorf("a %s changing %s runs %+v of %s, %v", trigger, manifest.file, selection, id, err)
				}
			}
		}
	}
}

// A Python tests component's test files may sit at its root, where pytest finds them, as an
// integration suite's do: a heavy one plans the component's heavy lane, which runs it when it
// changes, by a map covering heavy that records the suite.
func TestAPythonTestsComponentsRootTestFilesAreItsTests(t *testing.T) {
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"+
		"[components.suite]\npath = \"integration/suite\"\nmodes = [\"heavy\"]\n")
	heavy := "import pytest\n\n@pytest.mark.heavy\ndef test_s():\n    pass\n"
	p.write("integration/suite/pyproject.toml", "")
	p.write("integration/suite/pytest.ini", "[pytest]\n")
	p.drop()
	p.write("integration/suite/uv.lock", "")
	p.write("integration/suite/test_s.py", heavy)
	p.commit()
	base := p.git("rev-parse", "HEAD")
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
		m.Parts["suite"] = MapPart{Path: "integration/suite", Units: map[string]map[string]int{"integration/suite/test_s.py": {"heavy": 1}}}
		m.Paths, m.Edges = append(m.Paths, "integration/suite/test_s.py"), append(m.Edges, []int{})
	})
	p.write("integration/suite/test_s.py", heavy+"# changed\n")
	p.commit()
	p.laneCollection("suite", "heavy", func(string) bool { return false })
	selection, err := p.registry.SelectLane(p.root, p.maps, p.lane("test-suite-heavy"), "candidate", base, io.Discard)
	if err != nil || !slices.Equal(selection.Run, []string{"test_s.py"}) {
		t.Errorf("the suite's heavy lane runs %v, %v", selection, err)
	}
}

// A mode its map covers whose lane's collection is unusable cannot say which test files the
// change reaches are its own, as an integration suite with an environment of its own is not: its
// recorded part runs the mode whole.
func TestAMappedModeWithoutAUsableCollectionRunsItsPartWhole(t *testing.T) {
	p := newImpactProject(t)
	p.declare("heavy", "host")
	heavy := "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n"
	p.write("tests/test_h.py", heavy)
	p.write("integration/suite/test_i.py", heavy)
	p.commit()
	lane, base := p.lane("test-python-heavy"), p.git("rev-parse", "HEAD")
	p.record("HEAD", func(m *ImpactMap) { fresh(m); m.Modes = []string{"light", "contract", "heavy", "host", "e2e"} })
	p.write("integration/suite/test_i.py", heavy+"# changed\n")
	p.commit()
	if err := os.WriteFile(p.collection(), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	var reported strings.Builder
	selection, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", base, &reported)
	if err != nil || selection.Run != nil || !strings.Contains(reported.String(), "collection invalid") {
		t.Errorf("the heavy lane runs %v, %v: %s", selection, err, reported.String())
	}
}

// A candidate's heavy lane whose map covers heavy runs the heavy test files its change reaches,
// though it changes none of them, and records; a part that records no impact runs whole where
// the change reaches it.
func TestACandidatesHeavyLaneRunsTheUnchangedHeavyTestsItsChangeReaches(t *testing.T) {
	p := newImpactProject(t)
	p.declare("heavy", "host")
	p.write("tests/test_b.py", "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n")
	p.write("engine_test.go", "package demo\n\nimport \"testing\"\n\nfunc TestHeavyEngine(t *testing.T) {}\n")
	p.commit()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(collectingUv), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	base := p.git("rev-parse", "HEAD")
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
		m.Parts[""].Units["tests/test_b.py"]["heavy"] = 1
	})
	p.write("src/b.py", "changed = True\n")
	p.write("engine.go", "package demo\n\nconst changed = true\n")
	p.commit()
	heavy := p.lane("test-python-heavy")
	p.collect(heavy, "candidate")
	selected, err := p.registry.SelectLane(p.root, p.maps, heavy, "candidate", base, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(selected.Run, []string{"tests/test_b.py"}) || selected.Record == "" {
		t.Errorf("the heavy lane runs %v, recording in %q", selected.Run, selected.Record)
	}
	engine := p.lane("test-engine-heavy")
	if selected, err := p.registry.SelectLane(p.root, p.maps, engine, "candidate", base, os.Stderr); err != nil || selected.Run != nil {
		t.Errorf("the engine's heavy lane runs %v: %v", selected, err)
	}
}

// A lane of a mode its map does not cover runs the parts its change reaches whole, saying so, and
// an update from that map still covers only the modes its base covers.
func TestAModeItsMapDoesNotCoverRunsTheReachedPartsWholeAndStaysUncovered(t *testing.T) {
	p := newImpactProject(t)
	p.declare("heavy", "host")
	p.write("tests/test_b.py", "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n")
	p.commit()
	base := p.git("rev-parse", "HEAD")
	p.record("HEAD", func(m *ImpactMap) { fresh(m); m.Modes = []string{"light", "contract"} })
	p.write("src/b.py", "changed = True\n")
	p.commit()
	p.laneCollection("", "heavy", func(string) bool { return false })
	var summary bytes.Buffer
	selected, err := p.registry.SelectLane(p.root, p.maps, p.lane("test-python-heavy"), "candidate", base, &summary)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Run != nil || !strings.Contains(summary.String(), `"why":"mode uncovered"`) {
		t.Errorf("the heavy lane runs %v, reporting %s", selected.Run, summary.String())
	}
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_b.py": 0}, map[string][]string{"tests/test_b.py": {"src/b.py"}})
	p.partial(record, "contract", map[string]int{"tests/test_b.py": 0}, nil)
	impact, _ := p.merge(record)
	if !slices.Equal(impact.Modes, []string{"light", "contract"}) {
		t.Errorf("the update covers %v", impact.Modes)
	}
}

// A lock's change at landing runs whole a component its changed packages reach, as a
// change of the component's own manifest does; a change reaching none reaches no part.
func TestALandingLockChangeRunsTheHeavyComponentItReachesWhole(t *testing.T) {
	p := lockedComponents(t)
	p.write("tools/tests/test_t.py", "import pytest\n\n@pytest.mark.heavy\ndef test_t():\n    pass\n")
	p.commit()
	bumped := uvLock(nil, "tools=. 0.1.0 pyyaml", "pyyaml 6.0.3")
	for _, test := range []struct {
		name, lock string
		whole      bool
	}{
		{"a changed package", bumped, true},
		{"its layout alone", strings.ReplaceAll(bumped, "\n[[package]]", "\n\n[[package]]"), false},
	} {
		base := p.git("rev-parse", "HEAD")
		p.write("tools/uv.lock", test.lock)
		p.commit()
		p.laneCollection("tools", "heavy", func(string) bool { return false })
		selection, err := p.registry.SelectLane(p.root, p.maps, p.lane("test-tools-heavy"), "landing", base, io.Discard)
		if err != nil || (selection.Run == nil) != test.whole {
			t.Errorf("%s: the landing's heavy lane runs %#v, %v", test.name, selection, err)
		}
	}
}

// A lock's change runs the component it reaches whole in each mode, whatever the map covers and
// whatever the stage's manifest policy: a candidate's and a landing's heavy and host lanes alike.
func TestALockChangeRunsTheComponentItReachesWholeInEveryMode(t *testing.T) {
	p := lockedComponents(t)
	p.write("tools/tests/test_t.py", "import pytest\n\n@pytest.mark.heavy\ndef test_t():\n    pass\n\n"+
		"@pytest.mark.host\ndef test_o():\n    pass\n")
	p.commit()
	base := p.git("rev-parse", "HEAD")
	p.write("tools/uv.lock", uvLock(nil, "tools=. 0.1.0 pyyaml", "pyyaml 6.0.3"))
	p.commit()
	for _, trigger := range []string{"candidate", "landing"} {
		for _, mode := range []string{"heavy", "host"} {
			p.laneCollection("tools", mode, func(string) bool { return false })
			selection, err := p.registry.SelectLane(p.root, p.maps, p.lane("test-tools-"+mode), trigger, base, io.Discard)
			if err != nil || selection.Run != nil {
				t.Errorf("a %s's %s lane runs %#v, %v", trigger, mode, selection, err)
			}
		}
	}
}

func TestMapAdmissionPreservesScopedWholePolicies(t *testing.T) {
	for _, test := range []struct {
		name, mode, file, why string
		incompatible, whole   bool
	}{
		{"affected global", "light", ".keroack/project.toml", "global: .keroack/project.toml", false, true},
		{"host global", "host", ".keroack/project.toml", "global: .keroack/project.toml", false, true},
		{"incompatible whole mode", "light", "src/a.py", "parts changed", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			p.declare("host")
			base := p.git("rev-parse", "HEAD")
			p.record("HEAD", func(m *ImpactMap) {
				fresh(m)
				m.Modes = []string{"light", "contract", "host"}
				if test.incompatible {
					part := m.Parts[""]
					part.Path = "elsewhere"
					m.Parts[""] = part
				}
			})
			data, err := os.ReadFile(filepath.Join(p.root, test.file))
			if err != nil {
				t.Fatal(err)
			}
			p.write(test.file, string(data)+"\n# changed\n")
			p.commit()
			p.laneCollection("", test.mode, func(string) bool { return false })
			changes, err := Changes(p.root, base)
			if err != nil {
				t.Fatal(err)
			}
			_, selected, err := p.registry.Select(p.root, base, changes, p.maps, "", &laneScope{"", test.mode})
			if err != nil || selected.Why != test.why || (selected.Parts[""].Units == nil) != test.whole || !test.whole && len(selected.Parts[""].Units) != 0 {
				t.Errorf("the scoped selection policy must survive map admission: %+v, %v", selected, err)
			}
		})
	}
}

// A map recorded for other parts selects nothing of a Rust lane: the lane runs its part whole.
func TestAnIncompatibleMapSelectsNothingOfARustLane(t *testing.T) {
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	registry := loadRegistry(t)
	for mode, name := range map[string]string{"host": "a_scoped_host_test", "e2e": "a_scoped_e2e_test"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.CopyFS(root, os.DirFS("testdata/rust-workspace")); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, ".keroack", "project.toml")
			rust, err := os.ReadFile(marker)
			rust = bytes.Replace(rust, []byte(`modes = ["heavy", "host"]`), []byte(`modes = ["heavy", "host", "e2e"]`), 1)
			if err != nil {
				t.Fatal(err)
			}
			cargo := filepath.Join(root, "Cargo.toml")
			manifest, err := os.ReadFile(cargo)
			if err != nil {
				t.Fatal(err)
			}
			pytest := filepath.Join(root, "pytest.ini")
			if err := errors.Join(os.Remove(cargo), os.WriteFile(pytest, []byte("[pytest]\n"), 0o644),
				os.WriteFile(marker, []byte(strings.Replace(string(rust), `modes = ["heavy", "host", "e2e"]`, `modes = ["host", "e2e"]`, 1)), 0o644)); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) string {
				t.Helper()
				output, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).Output()
				if err != nil {
					t.Fatalf("git %v: %v", args, err)
				}
				return strings.TrimSpace(string(output))
			}
			git("init", "-q")
			git("add", "-A")
			git("commit", "-qm", "recorded Python parts")
			tree := git("rev-parse", "HEAD^{tree}")
			stamp := time.Now().UTC().Format(time.RFC3339)
			impact := ImpactMap{Schema: MapSchema, Recorder: Recorder, Project: "demo-rust", Tree: tree, Built: stamp, Full: stamp,
				Modes: []string{"host", "e2e"}, Parts: map[string]MapPart{"": {Path: ".", Units: map[string]map[string]int{}}},
				Paths: []string{}, Edges: [][]int{}}
			data, _ := json.Marshal(impact)
			file := filepath.Join(t.TempDir(), "map.json")
			if err := os.WriteFile(file, data, 0o644); err != nil {
				t.Fatal(err)
			}
			parts, err := registry.parts(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, why := readMap(file, "", parts); why != "map" {
				t.Fatalf("the recorded map must fit its original project parts: %s", why)
			}
			if err := errors.Join(os.WriteFile(marker, rust, 0o644), os.WriteFile(cargo, manifest, 0o644), os.Remove(pytest)); err != nil {
				t.Fatal(err)
			}
			git("add", "-A")
			git("commit", "-qm", "adopt Rust parts")
			base := git("rev-parse", "HEAD")
			if err := os.WriteFile(filepath.Join(root, "tests", "scoped.rs"), []byte("#[test]\n#[ignore]\nfn "+name+"() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git("add", "-A")
			git("commit", "-qm", "change the scoped test")
			plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("KEROACK_IMPACT_MAP", file)
			selection, err := registry.SelectLane(root, t.TempDir(), *lane(plan, "test-rust-"+mode), "candidate", base, io.Discard)
			if err != nil || selection.Run != nil {
				t.Errorf("an incompatible recorded map must run the %s lane whole: %+v, %v", mode, selection, err)
			}
		})
	}
}

// A change a component reads runs it whole in each mode, at a candidate and at a landing,
// whatever its stage's manifest policy: a suite reading itself its end-to-end lane, and the
// clients the shared bridge they run.
func TestAChangeAComponentReadsRunsItWholeInEveryMode(t *testing.T) {
	for changed, lanes := range map[string][]string{
		"integration/customer-identity/stage_gui.py":                {"test-customer-identity-heavy", "test-customer-identity-e2e"},
		"integration/standing-consent/bridge.py":                    {"test-standing-consent-gui-heavy", "test-standing-consent-tui-e2e"},
		"integration/standing-consent/bridge/lib/stdio_bridge.dart": {"test-standing-consent-gui-host", "test-standing-consent-tui-heavy"},
	} {
		p := reachingComponents(t)
		base := p.git("rev-parse", "HEAD")
		p.write(changed, "changed = True\n")
		p.commit()
		for _, trigger := range []string{"candidate", "landing"} {
			for _, id := range lanes {
				lane := p.lane(id)
				p.laneCollection(lane.Component, lane.Mode, func(string) bool { return false })
				selection, err := p.registry.SelectLane(p.root, p.maps, lane, trigger, base, io.Discard)
				if err != nil || selection.Run != nil {
					t.Errorf("%s: a %s's %s lane runs %#v, %v", changed, trigger, id, selection, err)
				}
			}
		}
	}
}

// A full map covering every candidate mode selects each mode's lane by dependency reach, its
// changed test files and the unchanged ones a changed file reaches, and every lane records.
func TestACoveredMapSelectsEveryModeByDependencyReach(t *testing.T) {
	p := newImpactProject(t)
	p.declare("heavy", "host", "e2e")
	for _, mode := range []string{"heavy", "host", "e2e"} {
		p.write("tests/test_changed_"+mode+".py", "# pytest.mark."+mode+"\n")
	}
	p.commit()
	base := p.git("rev-parse", "HEAD")
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
		m.Parts[""].Units["tests/test_b.py"] = map[string]int{"heavy": 1, "host": 1, "e2e": 1}
		m.Edges[0] = []int{3, 4}
	})
	p.write("src/b.py", "changed = True\n")
	for _, mode := range []string{"heavy", "host", "e2e"} {
		p.write("tests/test_changed_"+mode+".py", "# pytest.mark."+mode+"\n# changed\n")
	}
	p.commit()
	file := p.collection()
	var collection collectionFixture
	if err := json.Unmarshal(must(os.ReadFile(file)), &collection); err != nil {
		t.Fatal(err)
	}
	for mode := range collection.Parts[""] {
		if mode == "light" || mode == "contract" {
			collection.Parts[""][mode] = []string{"tests/test_a.py"}
		} else {
			collection.Parts[""][mode] = []string{"tests/test_b.py", "tests/test_changed_" + mode + ".py"}
		}
	}
	if err := os.WriteFile(file, must(json.Marshal(collection)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		mode, lane string
		units      []string
	}{
		{"light", "quality-python", []string{"tests/test_a.py"}},
		{"contract", "test-python-contract", []string{"tests/test_a.py"}},
		{"heavy", "test-python-heavy", []string{"tests/test_b.py", "tests/test_changed_heavy.py"}},
		{"host", "test-python-host", []string{"tests/test_b.py", "tests/test_changed_host.py"}},
		{"e2e", "test-python-e2e", []string{"tests/test_b.py", "tests/test_changed_e2e.py"}},
	} {
		scoped := collection
		scoped.Parts = map[string]map[string][]string{"": {row.mode: collection.Parts[""][row.mode]}}
		scoped.Commands = map[string]map[string]int{"": {row.mode: collection.Commands[""][row.mode]}}
		if err := os.WriteFile(file, must(json.Marshal(scoped)), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, trigger := range []string{"candidate", "landing"} {
			selected, err := p.registry.SelectLane(p.root, p.maps, p.lane(row.lane), trigger, base, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(selected.Run, row.units) || selected.Record == "" {
				t.Errorf("%s %s runs %v, recording in %q, want %v and a recording", trigger, row.mode, selected.Run, selected.Record, row.units)
			}
		}
		for _, trigger := range []string{"weekly", "release"} {
			selected, err := p.registry.SelectLane(p.root, p.maps, p.lane(row.lane), trigger, base, io.Discard)
			if err != nil || selected.Run != nil || selected.Record == "" {
				t.Errorf("%s %s must run and record whole: %+v, %v", trigger, row.mode, selected, err)
			}
		}
	}
}

// A lane that resolves to no test says so with the fact a coordinator binds: a mapped lane whose
// map shows no test of its mode reads the change, with the map's counts, and a part the change
// does not reach; a lane that runs every test, or a file, claims none.
func TestResolvedEmptyLaneSummaryBindsTheNativeNoneDecision(t *testing.T) {
	for _, id := range []string{"test-python-heavy", "test-python-host", "test-engine-heavy"} {
		t.Run(id, func(t *testing.T) {
			p := newImpactProject(t)
			p.declare("heavy", "host")
			p.write("tests/test_h.py", "# pytest.mark.heavy\n")
			p.write("tests/test_o.py", "# pytest.mark.host\n")
			p.write("engine_test.go", "package demo\n\nimport \"testing\"\nfunc TestHeavyEngine(t *testing.T) {}\n")
			p.commit()
			base := p.git("rev-parse", "HEAD")
			lane := p.lane(id)
			// The map covers the lane's mode, and none of its units reads src/a.py.
			p.record("HEAD", func(m *ImpactMap) {
				fresh(m)
				m.Modes = []string{"light", "contract", lane.Mode}
				m.Parts[""].Units["tests/test_h.py"] = map[string]int{"heavy": 1}
				m.Parts[""].Units["tests/test_o.py"] = map[string]int{"host": 1}
				m.Edges[0] = []int{4}
				m.Paths, m.Edges = append(m.Paths, "tests/test_h.py", "tests/test_o.py"), append(m.Edges, []int{}, []int{})
			})
			p.write("src/a.py", "changed = True\n")
			p.commit()
			if lane.Component == "" {
				p.laneCollection("", lane.Mode, func(string) bool { return false })
			}
			var summary bytes.Buffer
			selected, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", base, &summary)
			if err != nil {
				t.Fatal(err)
			}
			if selected.Run == nil || len(selected.Run) != 0 {
				t.Fatalf("expected native none, got %v", selected.Run)
			}
			var fact map[string]any
			for _, line := range strings.Split(summary.String(), "\n") {
				if strings.HasPrefix(line, "selection ") {
					if fact != nil {
						t.Fatal("selection emitted more than once")
					}
					if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "selection ")), &fact); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := map[string]any{"lane": id, "context": p.git("rev-parse", "HEAD^{tree}")}
			if !reflect.DeepEqual(fact["empty_selection"], want) {
				t.Fatalf("resolved none lost its bound fact: %v, want %v", fact, want)
			}
			if lane.Component == "" && (fact["why"] != "map" || fact["selected"] != float64(0)) {
				t.Fatalf("a mapped none reports %v, want why map and selected 0", fact)
			}
			for _, full := range []struct{ trigger, base string }{{"weekly", base}, {"candidate", ""}} {
				summary.Reset()
				all, err := p.registry.SelectLane(p.root, p.maps, lane, full.trigger, full.base, &summary)
				if err != nil || all.Run != nil || strings.Contains(summary.String(), "empty_selection") {
					t.Fatalf("all selection claimed none: %v %v %s", all, err, summary.String())
				}
			}
			if lane.Component == "" {
				t.Setenv("KEROACK_IMPACT_COLLECTION", filepath.Join(t.TempDir(), "missing-collection.json"))
				summary.Reset()
				all, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", base, &summary)
				if err != nil || all.Run != nil || strings.Contains(summary.String(), "empty_selection") {
					t.Fatalf("unresolved all selection claimed none: %v %v %s", all, err, summary.String())
				}
			}
			// The engine's part records no impact: a change reaching it runs it whole.
			if id == "test-engine-heavy" {
				p.write("engine.go", "package demo\n// changed\n")
				p.commit()
				summary.Reset()
				whole, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", base, &summary)
				if err != nil || whole.Run != nil || strings.Contains(summary.String(), "empty_selection") {
					t.Fatalf("a reached part's selection claimed none: %v %v %s", whole, err, summary.String())
				}
				return
			}
			changed := "tests/test_h.py"
			if id == "test-python-host" {
				changed = "tests/test_o.py"
			}
			p.write(changed, string(must(os.ReadFile(filepath.Join(p.root, changed))))+"\n")
			p.commit()
			if lane.Component == "" {
				p.laneCollection("", lane.Mode, func(string) bool { return false })
			}
			summary.Reset()
			files, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", base, &summary)
			if err != nil || len(files.Run) != 1 || strings.Contains(summary.String(), "empty_selection") {
				t.Fatalf("file selection claimed none: %v %v %s", files, err, summary.String())
			}
		})
	}
}

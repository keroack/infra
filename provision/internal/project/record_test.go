package project

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// partial supplies one completed native command for the graph fixtures, with any other fields.
func (p *impactProject) partial(dir, mode string, units map[string]int, edges map[string][]string, fields ...map[string]any) {
	p.t.Helper()
	recording := map[string]any{
		"recorder": Recorder, "mode": mode, "units": units, "edges": edges,
		"context": p.git("rev-parse", "HEAD^{tree}"),
		"command": 0, "collection_complete": true, "worker": false,
	}
	for _, more := range fields {
		maps.Copy(recording, more)
	}
	data, _ := json.Marshal(recording)
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.json", mode, len(files))), data, 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *impactProject) plan() string {
	p.t.Helper()
	p.collection()
	plan, err := p.registry.PlanImpact(p.root, p.maps, false)
	if err != nil {
		p.t.Fatal(err)
	}
	data, _ := json.Marshal(plan)
	return strings.ReplaceAll(string(data), p.git("rev-parse", "HEAD^{tree}"), "head")
}

// merge records the partials in dir into HEAD's map and reads it back, with what the merge reported.
func (p *impactProject) merge(dir string) (*ImpactMap, *Recorded) {
	p.t.Helper()
	return p.mergeAt(dir, false)
}

// mergeAt merges the recordings in dir, in full at a full stage.
func (p *impactProject) mergeAt(dir string, full bool) (*ImpactMap, *Recorded) {
	p.t.Helper()
	p.collection()
	recorded, err := p.registry.MergeImpact(p.root, p.maps, dir, full)
	if err != nil {
		p.t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), mapFile))
	if err != nil {
		p.t.Fatal(err)
	}
	var impact ImpactMap
	if err := json.Unmarshal(data, &impact); err != nil {
		p.t.Fatal(err)
	}
	if recorded.Bytes != len(data) {
		p.t.Errorf("the merge reported %d bytes, wrote %d", recorded.Bytes, len(data))
	}
	return &impact, recorded
}

// graph is a map's edges by path.
func graph(impact *ImpactMap) map[string][]string {
	edges := map[string][]string{}
	for node, targets := range impact.Edges {
		edges[impact.Paths[node]] = []string{}
		for _, target := range targets {
			edges[impact.Paths[node]] = append(edges[impact.Paths[node]], impact.Paths[target])
		}
	}
	return edges
}

func asJSON(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

// fresh stamps a map's lineage as fully built an hour ago.
func fresh(m *ImpactMap) { m.Full = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) }

func TestAnIndependentImpactProjectStartsWithoutTheOuterMap(t *testing.T) {
	t.Setenv("KEROACK_IMPACT_MAP", "")
	outer := newImpactProject(t)
	outer.write("src/a.py", "x = 1\n")
	outer.commit()
	t.Setenv("KEROACK_IMPACT_MAP", outer.record("HEAD", fresh))
	p := newImpactProject(t)
	p.collection()
	plan, err := p.registry.PlanImpact(p.root, p.maps, false)
	if err != nil || !plan.Full || plan.From != nil {
		t.Fatalf("a new fixture must plan its own first full map independently of the outer selection: plan=%+v error=%v", plan, err)
	}
}

func TestTheFirstMapRecordsEveryUnit(t *testing.T) {
	p := newImpactProject(t)
	if got, want := p.plan(), `{"tree":"head","present":false,"full":true,"from":null,"parts":{"":{"units":null}},"can_import":true}`; got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 0},
		map[string][]string{"tests/test_a.py": {"src/a.py", "tests/conftest.py"}, "src/a.py": {"docs/a.json"}})
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0},
		map[string][]string{"tests/test_b.py": {"docs/", "src/b.py"}})
	impact, recorded := p.merge(record)
	if built, err := time.Parse(time.RFC3339, impact.Built); err != nil || time.Since(built) > time.Hour || impact.Full != impact.Built {
		t.Errorf("built %q, full %q", impact.Built, impact.Full)
	}
	impact.Built, impact.Full, recorded.Bytes = "", "", 0
	if got, want := asJSON(impact.Parts), `{"":{"path":".","units":{"tests/test_a.py":{"contract":1,"light":3},"tests/test_b.py":{}}}}`; got != want {
		t.Errorf("parts\n%s, want\n%s", got, want)
	}
	if got, want := asJSON(graph(impact)), `{"docs/":[],"docs/a.json":[],"src/a.py":["docs/a.json"],"src/b.py":[],`+
		`"tests/conftest.py":[],"tests/test_a.py":["src/a.py","tests/conftest.py"],"tests/test_b.py":["docs/","src/b.py"]}`; got != want {
		t.Errorf("edges\n%s, want\n%s", got, want)
	}
	tree := p.git("rev-parse", "HEAD^{tree}")
	if impact.Schema != MapSchema || impact.Recorder != Recorder || impact.Project != "demo" || impact.Tree != tree || impact.From != nil ||
		!slices.Equal(impact.Modes, []string{"light", "contract", "heavy", "host", "e2e"}) {
		t.Errorf("map %+v", impact)
	}
	if got, want := asJSON(recorded), `{"tree":"`+tree+`","full":true,"from":null,"units":2,"edges":5,"bytes":0}`; got != want {
		t.Errorf("recorded\n%s, want\n%s", got, want)
	}
}

// The units an update runs are those the change since the map reaches, and the new ones.
func TestAnUpdateRecordsTheUnitsTheChangeSinceTheLastMapReaches(t *testing.T) {
	p := newImpactProject(t)
	tree := p.git("rev-parse", "HEAD^{tree}")
	p.record("HEAD", fresh)
	p.write("docs/a.json", `{"a": 1}`)
	p.write("tests/test_c.py", "def test_c(): pass\n")
	p.commit()
	ac := `["tests/test_a.py","tests/test_c.py"]`
	want := `{"tree":"head","present":false,"full":false,"from":"` + tree + `","parts":{"":{"units":` + ac +
		`,"modes":{"contract":` + ac + `,"light":` + ac + `}}},"can_import":true}`
	if got := p.plan(); got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
}

// An update re-runs what reads a nested project's changed manifest, which is no global change.
func TestAnUpdateRecordsTheReadersOfANestedProjectsManifest(t *testing.T) {
	p := nestedProject(t)
	tree := p.git("rev-parse", "HEAD^{tree}")
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		readsNested(m)
	})
	p.write("fixtures/demo/pyproject.toml", "[project]\n")
	p.commit()
	b := `["tests/test_b.py"]`
	want := `{"tree":"head","present":false,"full":false,"from":"` + tree + `","parts":{"":{"units":` + b +
		`,"modes":{"contract":` + b + `,"light":` + b + `}}},"can_import":true}`
	if got := p.plan(); got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
}

// A gate on a runner is handed its base's map, which that machine's family does not hold: its
// recording updates the map it was handed.
func TestAnUpdatePlansFromTheMapASelectionNamed(t *testing.T) {
	p := newImpactProject(t)
	tree := p.git("rev-parse", "HEAD^{tree}")
	family := p.record("HEAD", fresh)
	named := filepath.Join(t.TempDir(), "map.json")
	data, err := os.ReadFile(family)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(named, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(family)); err != nil {
		t.Fatal(err)
	}
	p.write("docs/a.json", `{"a": 1}`)
	p.commit()
	t.Setenv("KEROACK_IMPACT_MAP", named)
	a := `["tests/test_a.py"]`
	want := `{"tree":"head","present":false,"full":false,"from":"` + tree + `","parts":{"":{"units":` + a +
		`,"modes":{"contract":` + a + `,"light":` + a + `}}},"can_import":true}`
	if got := p.plan(); got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
}

// An update re-records whole each component a lock's change since its map reaches, as a
// selection runs it, and leaves the others to the map.
func TestAnUpdateRerecordsTheComponentsALockChangeReachesWhole(t *testing.T) {
	for _, test := range []struct {
		lock, whole string
		after       []string
	}{
		{"uv.lock", "", []string{"demo=. 0.1.0 requests", "requests 2.32.0 urllib3", "urllib3 2.6.0", "orphan 1.0.0"}},
		{"tools/uv.lock", "tools", []string{"tools=. 0.1.0 pyyaml", "pyyaml 6.0.3"}},
	} {
		p := lockedComponents(t)
		p.write(test.lock, uvLock(nil, test.after...))
		p.commit()
		p.collection()
		plan, err := p.registry.PlanImpact(p.root, p.maps, false)
		if err != nil || plan.Full {
			t.Fatalf("%s: plan %+v, %v", test.lock, plan, err)
		}
		for _, part := range []string{"", "tools"} {
			if units := plan.Parts[part].Units; (units == nil) != (part == test.whole) || units != nil && len(units) > 0 {
				t.Errorf("%s: the update re-runs %#v of part %q", test.lock, units, part)
			}
		}
	}
}

// A full stage's run records the tree's full map from its own recordings alone, though a recent
// ancestor's map would serve an incremental one, and a full map stands in for an incremental one
// the family holds of its tree.
func TestAFullStageRecordsAFullMap(t *testing.T) {
	p := newImpactProject(t)
	var ancestor string
	p.record("HEAD", func(m *ImpactMap) { fresh(m); ancestor = m.Full })
	p.write("src/a.py", "import src.b\n")
	p.commit()
	incremental := t.TempDir()
	p.partial(incremental, "light", map[string]int{"tests/test_a.py": 4}, map[string][]string{"tests/test_a.py": {"src/a.py"}})
	p.partial(incremental, "contract", map[string]int{"tests/test_a.py": 1}, nil)
	p.merge(incremental)
	if plan, err := p.registry.PlanImpact(p.root, p.maps, true); err != nil || plan.Present || !plan.Full || plan.From != nil {
		t.Errorf("a full stage plans %+v over an incremental map: %v", plan, err)
	}
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 4, "tests/test_b.py": 5},
		map[string][]string{"tests/test_a.py": {"src/a.py"}, "tests/test_b.py": {"src/b.py"}})
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0}, nil)
	impact, recorded := p.mergeAt(record, true)
	if impact.From != nil || impact.Full == ancestor || impact.Full != impact.Built || !recorded.Full {
		t.Errorf("from %v, full %q, built %q, recorded %+v", impact.From, impact.Full, impact.Built, recorded)
	}
	if got, want := asJSON(graph(impact)), `{"src/a.py":[],"src/b.py":[],"tests/test_a.py":["src/a.py"],"tests/test_b.py":["src/b.py"]}`; got != want {
		t.Errorf("edges\n%s, want\n%s", got, want)
	}
	if plan, err := p.registry.PlanImpact(p.root, p.maps, true); err != nil || !plan.Present {
		t.Errorf("a full stage plans %+v over the tree's full map: %v", plan, err)
	}
}

func TestAMergeReplacesAChangedFilesEdgesAndKeepsTheRest(t *testing.T) {
	p := newImpactProject(t)
	tree := p.git("rev-parse", "HEAD^{tree}")
	var full string
	p.record("HEAD", func(m *ImpactMap) { fresh(m); full = m.Full })
	p.write("src/a.py", "import src.b\n")
	p.commit()
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 4},
		map[string][]string{"tests/test_a.py": {"src/a.py", "tests/conftest.py"}, "src/a.py": {"src/b.py"}})
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 1}, nil)
	impact, recorded := p.merge(record)
	if got, want := asJSON(graph(impact)), `{"docs/":[],"docs/a.json":[],"src/a.py":["src/b.py"],"src/b.py":[],`+
		`"tests/conftest.py":[],"tests/test_a.py":["src/a.py","tests/conftest.py"],"tests/test_b.py":["docs/","src/b.py","tests/conftest.py"]}`; got != want {
		t.Errorf("edges\n%s, want\n%s", got, want)
	}
	if got, want := asJSON(impact.Parts[""].Units), `{"tests/test_a.py":{"contract":1,"light":4},"tests/test_b.py":{"light":5}}`; got != want {
		t.Errorf("units\n%s, want\n%s", got, want)
	}
	if part, recorded := impact.Parts["engine"]; recorded {
		t.Fatalf("incremental map claimed a non-recording component was recorded: %+v", part)
	}
	if impact.From == nil || *impact.From != tree || impact.Full != full || impact.Built == full || recorded.Full {
		t.Errorf("from %v, full %q, built %q, recorded %+v", impact.From, impact.Full, impact.Built, recorded)
	}
}

func TestAMergeDropsUntrackedAndSubmodulePaths(t *testing.T) {
	p := newImpactProject(t)
	p.git("init", "-q", "third_party/lib")
	p.write("third_party/lib/x.py", "")
	p.git("-C", "third_party/lib", "add", "-A")
	p.git("-C", "third_party/lib", "commit", "-qm", "pin")
	p.commit()
	p.write(".venv/lib/site.py", "")
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5}, map[string][]string{
		"tests/test_a.py":   {".venv/lib/site.py", "docs/", "src/a.py", "third_party/lib/", "third_party/lib/x.py", "third_party/lib", "./"},
		".venv/lib/site.py": {"src/a.py"}})
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 0, "tests/test_b.py": 0}, nil)
	impact, _ := p.merge(record)
	if got, want := asJSON(graph(impact)), `{"./":[],"docs/":[],"src/a.py":[],"tests/test_a.py":["./","docs/","src/a.py"],"tests/test_b.py":[]}`; got != want {
		t.Errorf("edges\n%s, want\n%s", got, want)
	}
}

// A merge records each unit among its map's paths, whatever its recordings saw it read: the
// map it writes is one graph, which the import accepts.
func TestAMergeRecordsEachUnitAmongItsPaths(t *testing.T) {
	p := newImpactProject(t)
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5}, nil)
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0}, nil)
	impact, recorded := p.merge(record)
	if got, want := asJSON(graph(impact)), `{"tests/test_a.py":[],"tests/test_b.py":[]}`; got != want {
		t.Errorf("edges\n%s, want\n%s", got, want)
	}
	file := filepath.Join(p.maps, "demo", recorded.Tree, mapFile)
	if imported, err := p.registry.ImportImpact(p.root, t.TempDir(), file); err != nil || imported.Units != 2 {
		t.Errorf("the import refuses the map the merge wrote: %+v, %v", imported, err)
	}
}

// A map is a committed tree's: a merge refuses a worktree whose tracked files, index or pinned
// submodules differ from HEAD's, or that holds a file Git neither tracks nor ignores, as its
// recordings may have observed other bytes.
func TestAMergeRefusesAWorktreeOtherThanHEAD(t *testing.T) {
	for _, test := range []struct {
		name  string
		dirty func(p *impactProject)
	}{
		{"changed", func(p *impactProject) { p.write("src/a.py", "dirty = True\n") }},
		{"staged", func(p *impactProject) { p.write("src/a.py", "dirty = True\n"); p.git("add", "src/a.py") }},
		{"moved pin", func(p *impactProject) {
			p.git("-C", "third_party/lib", "commit", "-q", "--allow-empty", "-m", "moved")
		}},
		{"untracked conftest.py", func(p *impactProject) { p.write("conftest.py", "import os\n") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			p.git("init", "-q", "third_party/lib")
			p.git("-C", "third_party/lib", "commit", "-q", "--allow-empty", "-m", "pin")
			p.commit()
			record := t.TempDir()
			p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 0}, nil)
			p.partial(record, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0}, nil)
			test.dirty(p)
			p.collection()
			_, err := p.registry.MergeImpact(p.root, p.maps, record, false)
			if err == nil || !strings.Contains(err.Error(), "a map records a clean committed tree") {
				t.Errorf("merge: %v", err)
			}
		})
	}
}

// A lineage rebuilds in full when its last full build is a week older than HEAD's commit, or its
// map is refused.
func TestAWeekOldLineageRebuildsInFull(t *testing.T) {
	for _, test := range []struct {
		name   string
		age    time.Duration
		change func(*ImpactMap)
		full   bool
	}{
		{"six days", 6 * 24 * time.Hour, func(*ImpactMap) {}, false},
		{"eight days", 8 * 24 * time.Hour, func(*ImpactMap) {}, true},
		{"another recorder", time.Hour, func(m *ImpactMap) { m.Recorder = Recorder + 1 }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			committed, _ := time.Parse(time.RFC3339, p.git("show", "-s", "--format=%cI", "HEAD"))
			p.record("HEAD", func(m *ImpactMap) {
				m.Full = committed.Add(-test.age).UTC().Format(time.RFC3339)
				test.change(m)
			})
			p.write("README.md", "read me\n")
			p.commit()
			var plan ImpactPlan
			if err := json.Unmarshal([]byte(p.plan()), &plan); err != nil || plan.Full != test.full || (plan.From == nil) != test.full {
				t.Errorf("plans %s (%v)", p.plan(), err)
			}
		})
	}
}

func TestAScheduledEmptyPartNeedsItsOwnCommandCompletion(t *testing.T) {
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n"+
		"[components.tools]\npath = \"tools\"\nmodes = [\"contract\"]\n")
	for _, name := range []string{"tools/pyproject.toml", "tools/uv.lock", "tools/tests/conftest.py"} {
		p.write(name, "")
	}
	p.write("tools/pytest.ini", "[pytest]\n")
	p.drop()
	p.commit()
	if got, want := p.plan(), `{"tree":"head","present":false,"full":true,"from":null,"parts":{"":{"units":null},"tools":{"units":null}},"can_import":true}`; got != want {
		t.Errorf("plan\n%s, want\n%s", got, want)
	}
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5}, map[string][]string{})
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 0, "tests/test_b.py": 0}, nil)
	if _, err := p.registry.MergeImpact(p.root, p.maps, record, false); err == nil {
		t.Fatal("the scheduled empty component was published without its native command receipts")
	}
	if _, err := os.Stat(filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), mapFile)); !os.IsNotExist(err) {
		t.Fatalf("incomplete empty component changed the map: %v", err)
	}
	for _, mode := range []string{"light", "contract"} {
		data, _ := json.Marshal(map[string]any{
			"recorder": Recorder, "component": "tools", "mode": mode, "units": map[string]int{}, "edges": map[string][]string{},
			"context": p.git("rev-parse", "HEAD^{tree}"),
			"command": 0, "collection_complete": true, "worker": false,
		})
		if err := os.WriteFile(filepath.Join(record, "tools-"+mode+".json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	impact, _ := p.merge(record)
	if got, want := asJSON(impact.Parts), `{"":{"path":".","units":{"tests/test_a.py":{"light":3},"tests/test_b.py":{"light":5}}},"tools":{"path":"tools","units":{}}}`; got != want {
		t.Errorf("parts\n%s, want\n%s", got, want)
	}
}

func TestImpactPlanningRequiresNativeCollectionBeforeIncrementalDiffOrPresentMap(t *testing.T) {
	for _, test := range []struct {
		name, fail, trace, errorPrefix, want string
		prepare                              func(*impactProject)
	}{
		{"first full", "never", "ls-tree\n", "", `{"tree":"head","present":false,"full":true,"from":null,"parts":{"":{"units":null}},"can_import":true}`, func(*impactProject) {}},
		{"stale full", "never", "ls-tree\n", "", `{"tree":"head","present":false,"full":true,"from":null,"parts":{"":{"units":null}},"can_import":true}`, func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) { m.Full = "2000-01-01T00:00:00Z" })
			p.write("README.md", "change\n")
			p.commit()
		}},
		{"present without ancestor", "never", "ls-tree\n", "", `{"tree":"head","present":true,"full":false,"from":null,"parts":null,"can_import":true}`, func(p *impactProject) { p.record("HEAD", fresh) }},
		{"incremental diff failure", "diff", "ls-tree\ndiff\n", "listing the changed paths: exit status 23:", "", func(p *impactProject) {
			p.record("HEAD", fresh)
			p.write("src/a.py", "change\n")
			p.commit()
		}},
		{"incremental listing failure", "ls-tree", "ls-tree\n", "listing the collection's candidate: exit status 23", "", func(p *impactProject) {
			p.record("HEAD", fresh)
			p.write("src/a.py", "change\n")
			p.commit()
		}},
		{"present after incremental listing", "ls-tree", "ls-tree\n", "listing the collection's candidate: exit status 23", "", func(p *impactProject) {
			p.record("HEAD", fresh)
			p.write("src/a.py", "change\n")
			p.commit()
			p.record("HEAD", fresh)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			test.prepare(p)
			p.collection()
			tree := p.git("rev-parse", "HEAD^{tree}")
			log := failImpactGit(t, test.fail)
			plan, err := p.registry.PlanImpact(p.root, p.maps, false)
			if test.errorPrefix != "" {
				if err == nil || !strings.HasPrefix(err.Error(), test.errorPrefix) || plan != nil {
					t.Fatalf("plan %+v, error %v, want %q", plan, err, test.errorPrefix)
				}
				t.Log(test.errorPrefix)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.ReplaceAll(asJSON(plan), tree, "head"); got != test.want {
					t.Fatalf("plan\n%s, want\n%s", got, test.want)
				} else {
					t.Log(got)
				}
			}
			trace, readErr := os.ReadFile(log)
			if readErr != nil && !os.IsNotExist(readErr) || string(trace) != test.trace {
				t.Fatalf("Git commands %q (%v), want %q", trace, readErr, test.trace)
			}
			t.Logf("Git commands %q", trace)
		})
	}
}
func TestMissingScheduledModeCountsCannotPublishAnEmptyUnit(t *testing.T) {
	for _, missing := range []string{"light", "contract"} {
		t.Run(missing, func(t *testing.T) {
			p := newImpactProject(t)
			p.collection()
			record := t.TempDir()
			counts := map[string]map[string]int{"light": {"tests/test_a.py": 3, "tests/test_b.py": 5}, "contract": {"tests/test_a.py": 1, "tests/test_b.py": 0}}
			delete(counts[missing], "tests/test_b.py")
			for mode, units := range counts {
				p.partial(record, mode, units, nil)
			}
			if _, err := p.registry.MergeImpact(p.root, p.maps, record, false); err == nil {
				t.Fatal("missing collection completion was published as a known zero-count unit")
			}
			if _, err := os.Stat(filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), mapFile)); !os.IsNotExist(err) {
				t.Fatalf("incomplete recording published a map: %v", err)
			}
		})
	}
}

func TestMissingNativeCollectionCannotPublishWithoutScheduledCommands(t *testing.T) {
	p := newImpactProject(t)
	p.registry.Toolchains["python"].Lane.Tests = nil
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	record := t.TempDir()
	recorded, err := p.registry.MergeImpact(p.root, p.maps, record, false)
	file := filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), mapFile)
	if _, statErr := os.Stat(file); !os.IsNotExist(statErr) {
		t.Fatalf("missing native collection published a map without any scheduled command receipts: %v", statErr)
	}
	if err == nil || recorded != nil {
		t.Fatalf("missing native collection was accepted: %+v, %v", recorded, err)
	}
	_, err = p.registry.Plan(p.root, p.engine(), "host", "linux")
	if want := "root holds tests and no lane runs them: name a platform one of its testing targets builds for"; err == nil || err.Error() != want {
		t.Fatalf("plan error %v, want %q", err, want)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("a refused plan published its map: %v", err)
	}
}

func TestFreshRecordingRefusesANativePartWithTestsAndNoScheduledCommands(t *testing.T) {
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n"+
		"[components.tools]\npath = \"tools\"\nmodes = [\"contract\"]\n")
	for _, name := range []string{"tools/uv.lock", "tools/tests/test_t.py"} {
		p.write(name, "")
	}
	p.write("tools/pyproject.toml", "[tool.pytest.ini_options]\n")
	p.drop()
	p.registry.Toolchains["python-tests"].Lane.Tests = nil
	p.commit()
	_, err := p.registry.Plan(p.root, p.engine(), "host", "linux")
	if want := "tools holds tests and no lane runs them: name a platform one of its testing targets builds for"; err == nil || err.Error() != want {
		t.Fatalf("plan error %v, want %q", err, want)
	}
}

func TestIncrementalRecordingInheritsPartsWithNoPlannedWork(t *testing.T) {
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n"+
		"[components.tools]\npath = \"tools\"\nmodes = [\"contract\"]\n")
	for _, name := range []string{"tools/pyproject.toml", "tools/uv.lock", "tools/tests/test_t.py"} {
		p.write(name, "")
	}
	p.write("tools/pytest.ini", "[pytest]\n")
	p.drop()
	p.commit()
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		m.Parts["tools"] = MapPart{Path: "tools", Units: map[string]map[string]int{"tools/tests/test_t.py": {"light": 7}}}
		m.Paths, m.Edges = append(m.Paths, "tools/tests/test_t.py"), append(m.Edges, []int{})
	})
	p.write("src/a.py", "changed\n")
	p.commit()
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 4}, nil)
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 1}, nil)
	impact, _ := p.merge(record)
	if got := asJSON(impact.Parts["tools"]); got != `{"path":"tools","units":{"tools/tests/test_t.py":{"light":7}}}` {
		t.Fatalf("an unchanged unscheduled component lost its recorded data: %s", got)
	}
}

func TestMergeRecordsNativeFilesOutsideClassifiedTestPatterns(t *testing.T) {
	p := newImpactProject(t)
	p.write("tests/spec_native.py", "")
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
	for mode := range collection.Parts[""] {
		collection.Parts[""][mode] = []string{"tests/spec_native.py"}
	}
	data, _ = json.Marshal(collection)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/spec_native.py": 1}, nil)
	p.partial(record, "contract", map[string]int{"tests/spec_native.py": 0}, nil)
	recorded, err := p.registry.MergeImpact(p.root, p.maps, record, false)
	if err != nil {
		t.Fatalf("native File collector membership could not be recorded: %v", err)
	}
	data, err = os.ReadFile(filepath.Join(p.maps, "demo", recorded.Tree, mapFile))
	if err != nil {
		t.Fatal(err)
	}
	var impact ImpactMap
	if err := json.Unmarshal(data, &impact); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(impact.Parts[""].Units); got != `{"tests/spec_native.py":{"light":1}}` || recorded.Units != 1 {
		t.Fatalf("native File membership was replaced by classified test patterns: %s, %+v", got, recorded)
	}
}

func TestImportAcceptsNativeFilesOutsideClassifiedTestPatterns(t *testing.T) {
	p := newImpactProject(t)
	p.write("tests/spec_native.py", "")
	p.commit()
	built := time.Now().UTC().Format(time.RFC3339)
	impact := ImpactMap{Schema: MapSchema, Recorder: Recorder, Project: "demo", Tree: p.git("rev-parse", "HEAD^{tree}"), Built: built, Full: built,
		Parts: map[string]MapPart{"": {Path: ".", Units: map[string]map[string]int{
			"tests/spec_native.py": {"light": 1}}}}, Paths: []string{"tests/spec_native.py"}, Edges: [][]int{{}}}
	data, err := json.Marshal(impact)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "returned.json")
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	recorded, err := p.registry.ImportImpact(p.root, p.maps, file)
	if err != nil || recorded.Units != 1 {
		t.Fatalf("returned native File membership was refused without host collection: %+v (%v)", recorded, err)
	}
}

func TestMergeRequiresEveryScheduledNativeCommandToFinishCollection(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, failure := range []string{"failed sibling", "repeated successful command", "failed then complete retry", "stale context", "missing metadata", "worker receipts only", "missing provenance", "unknown provenance", "failed worker with complete controller"} {
			t.Run(fmt.Sprintf("existing=%t/%s", existing, failure), func(t *testing.T) {
				p := newImpactProject(t)
				quality := p.registry.Toolchains["python"].Lane
				quality.Tests = append(quality.Tests, quality.Tests...)
				file := filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), mapFile)
				var before []byte
				if existing {
					p.record("HEAD", fresh)
					var err error
					before, err = os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
				}
				data, err := os.ReadFile(p.collection())
				if err != nil {
					t.Fatal(err)
				}
				var inventory collectionFixture
				if err := json.Unmarshal(data, &inventory); err != nil {
					t.Fatal(err)
				}
				if inventory.Commands[""]["light"] != 2 {
					t.Fatal("the fixture must schedule both native light commands")
				}
				record := t.TempDir()
				write := func(name, mode string, command int, complete, worker bool, units map[string]int) {
					data, err := json.Marshal(map[string]any{
						"recorder": Recorder, "context": inventory.Context, "component": "", "mode": mode,
						"command": command, "collection_complete": complete, "units": units, "edges": map[string][]string{},
						"worker": worker,
					})
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(record, name+".json"), data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				write("first-light", "light", 0, true, failure == "worker receipts only", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5})
				if failure == "failed sibling" {
					write("second-light", "light", 1, false, false, map[string]int{})
				} else if failure == "repeated successful command" {
					write("second-light", "light", 0, true, false, map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5})
				} else {
					write("second-light", "light", 1, true, failure == "worker receipts only", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5})
					if failure == "failed then complete retry" {
						write("failed-before-retry", "light", 1, false, false, map[string]int{})
					} else if failure == "failed worker with complete controller" {
						write("failed-worker", "light", 1, false, true, map[string]int{})
					} else if failure == "stale context" || failure == "missing metadata" ||
						failure == "missing provenance" || failure == "unknown provenance" {
						data, err := os.ReadFile(filepath.Join(record, "second-light.json"))
						if err != nil {
							t.Fatal(err)
						}
						var report map[string]any
						if err := json.Unmarshal(data, &report); err != nil {
							t.Fatal(err)
						}
						if failure == "stale context" {
							report["context"] = "another candidate"
						} else if failure == "missing metadata" {
							delete(report, "command")
							delete(report, "collection_complete")
						} else if failure == "missing provenance" {
							delete(report, "worker")
						} else {
							report["worker"] = "unknown"
						}
						data, err = json.Marshal(report)
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(record, "second-light.json"), data, 0o644); err != nil {
							t.Fatal(err)
						}
					}
				}
				write("contract", "contract", 0, true, false, map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0})
				if _, err := p.registry.MergeImpact(p.root, p.maps, record, false); err == nil {
					t.Errorf("merge accepted %s without complete native light command 1 proof", failure)
				}
				after, err := os.ReadFile(file)
				if existing {
					if err != nil || string(after) != string(before) {
						t.Errorf("incomplete command recording overwrote the existing map: %v", err)
					}
				} else if !os.IsNotExist(err) {
					t.Errorf("incomplete command recording published a fresh map: %v", err)
				}
			})
		}
	}
}

// A map of another schema at the tree, an older pin's, is none of this one's: it keeps HEAD's
// from being recorded no more than it is read.
func TestAnOlderSchemasMapAtTheTreeIsNotThisOnes(t *testing.T) {
	p := newImpactProject(t)
	older := filepath.Join(p.maps, "demo", p.git("rev-parse", "HEAD^{tree}"), "map.json")
	if err := os.MkdirAll(filepath.Dir(older), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(older, []byte(`{"schema":1,"recorder":1,"from":null}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := p.plan(); !strings.Contains(got, `"present":false`) {
		t.Errorf("an older schema's map stands in for HEAD's: %s", got)
	}
}

// A file at a tree's place that a selection would not read as a map is none the family holds of
// it: a plan counts the tree's map absent, at a mapped stage and at a full one, a lane records
// its replacement as at a tree with none, and the merge replaces the file.
func TestAMapNoSelectionWouldReadIsRecordedAgain(t *testing.T) {
	for _, test := range []struct {
		name  string
		place func(p *impactProject)
	}{
		{"another recorder", func(p *impactProject) { p.record("HEAD", func(m *ImpactMap) { m.Recorder = Recorder - 1 }) }},
		{"other parts", func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) { m.Parts["tools"] = MapPart{Path: "tools", Units: map[string]map[string]int{}} })
		}},
		{"units outside its paths", func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) { m.Paths, m.Edges = []string{}, [][]int{} })
		}},
		{"bytes that are no map", func(p *impactProject) {
			if err := os.WriteFile(p.record("HEAD", nil), []byte("{"), 0o644); err != nil {
				p.t.Fatal(err)
			}
		}},
		{"another tree", func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) { m.Tree = p.git("rev-parse", "HEAD:src") })
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			test.place(p)
			p.collection()
			for _, full := range []bool{false, true} {
				if plan, err := p.registry.PlanImpact(p.root, p.maps, full); err != nil || plan.Present || !plan.Full || plan.From != nil {
					t.Errorf("full stage %v: the plan is %+v, %v, want the tree's map absent and recorded in full", full, plan, err)
				}
			}
			if selected, err := p.registry.SelectLane(p.root, p.maps, p.lane("quality-python"), "candidate", "", io.Discard); err != nil || selected.Record == "" {
				t.Errorf("the lane records in %+v, %v, want a recording", selected, err)
			}
			record := t.TempDir()
			p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5}, nil)
			p.partial(record, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0}, nil)
			if impact, _ := p.merge(record); impact.Recorder != Recorder || len(impact.Parts) != 1 || len(impact.Paths) != 2 {
				t.Errorf("the merge left %+v at the tree", impact)
			}
			if plan, err := p.registry.PlanImpact(p.root, p.maps, false); err != nil || !plan.Present {
				t.Errorf("after its replacement the plan is %+v, %v, want the tree's map present", plan, err)
			}
		})
	}
}

// A map stands for a tree in the family only where it names the tree whose place it stands in:
// the first tree's map in the second tree's place is none of the second's, so an update at a
// later tip records in full and a selection runs the reached parts whole. The same map handed by
// name stands in no place, and is read as the map of the tree it names, whatever the family holds.
func TestAMapIsReadForTheTreeWhosePlaceItStandsIn(t *testing.T) {
	p := newImpactProject(t)
	first := p.git("rev-parse", "HEAD^{tree}")
	recorded := p.record("HEAD", fresh)
	named := filepath.Join(t.TempDir(), "map.json")
	if err := os.WriteFile(named, must(os.ReadFile(recorded)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(recorded)); err != nil {
		t.Fatal(err)
	}
	p.write("src/a.py", "x = 1\n")
	p.commit()
	p.record("HEAD", func(m *ImpactMap) { fresh(m); m.Tree = first })
	p.write("README.md", "read me\n")
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	p.collection()
	for _, test := range []struct {
		named string
		read  bool
	}{{"", false}, {named, true}} {
		t.Setenv("KEROACK_IMPACT_MAP", test.named)
		plan, err := p.registry.PlanImpact(p.root, p.maps, false)
		if err != nil || plan.Full == test.read || (plan.From != nil && *plan.From == first) != test.read {
			t.Errorf("named %q: the plan is %+v, %v, want an update from the first tree's map: %v", test.named, plan, err, test.read)
		}
		_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, test.named, nil)
		if err != nil || (selection.Map != nil && selection.Map.Tree == first) != test.read || (selection.Why == "map unreadable") == test.read {
			t.Errorf("named %q: the selection is %+v, %v, want the first tree's map read: %v", test.named, selection, err, test.read)
		}
	}
}

// A recording of another recorder's version, such as an older plugin's, merges into no map: the
// map would claim observations its recordings never made.
func TestAMergeRefusesARecordingOfAnotherRecorder(t *testing.T) {
	p := newImpactProject(t)
	record := t.TempDir()
	p.partial(record, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5}, nil, map[string]any{"recorder": Recorder - 1})
	p.partial(record, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0}, nil)
	p.collection()
	if _, err := p.registry.MergeImpact(p.root, p.maps, record, false); err == nil || !strings.Contains(err.Error(), "recorder") {
		t.Errorf("merged a recording of another recorder: %v", err)
	}
}

// A lock change's update records the component it reaches whole, as the selection ran it: a
// merge refuses recordings that leave one of its units out, and with every one writes the tree's
// map from the one before.
func TestALockChangesUpdateMergesTheComponentItReachesWhole(t *testing.T) {
	p := lockedComponents(t)
	from := p.git("rev-parse", "HEAD^{tree}")
	p.write("uv.lock", uvLock(nil, "demo=. 0.1.0 requests", "requests 2.32.0 urllib3", "urllib3 2.6.0", "orphan 1.0.0"))
	p.commit()
	partial := t.TempDir()
	p.partial(partial, "light", map[string]int{"tests/test_a.py": 3}, nil)
	p.partial(partial, "contract", map[string]int{"tests/test_a.py": 1}, nil)
	p.collection()
	if _, err := p.registry.MergeImpact(p.root, p.maps, partial, false); err == nil || !strings.Contains(err.Error(), "tests/test_b.py") {
		t.Errorf("a merge left the reached component's tests/test_b.py out: %v", err)
	}
	complete := t.TempDir()
	p.partial(complete, "light", map[string]int{"tests/test_a.py": 3, "tests/test_b.py": 5}, nil)
	p.partial(complete, "contract", map[string]int{"tests/test_a.py": 1, "tests/test_b.py": 0}, nil)
	recorded, err := p.registry.MergeImpact(p.root, p.maps, complete, false)
	if err != nil || recorded.Full || recorded.From == nil || *recorded.From != from {
		t.Errorf("the update recorded %+v, %v", recorded, err)
	}
}

// A manifest change's update re-records whole the parts it reaches, whose edges the dependencies
// it changes may change: the project's manifest, or a lock it cannot read, every part; a
// component's own manifest that component alone. Only the validation run's own recordings of
// every unit complete the merge.
func TestAManifestChangesUpdateReRecordsThePartsItReaches(t *testing.T) {
	for _, test := range []struct {
		name, file string
		whole      []string
	}{
		{"the project's manifest", "pyproject.toml", []string{"", "tools"}},
		{"a lock it cannot read", "uv.lock", []string{"", "tools"}},
		{"a component's manifest", "tools/pyproject.toml", []string{"tools"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := lockedComponents(t)
			p.write(test.file, "# changed\n")
			p.commit()
			p.collection()
			plan, err := p.registry.PlanImpact(p.root, p.maps, false)
			if err != nil || plan.Full {
				t.Fatalf("the update plans %+v, %v", plan, err)
			}
			for _, part := range []string{"", "tools"} {
				if units := plan.Parts[part].Units; (units == nil) != slices.Contains(test.whole, part) {
					t.Errorf("part %q records %#v", part, units)
				}
			}
			partial := t.TempDir()
			p.partial(partial, "light", map[string]int{"tests/test_a.py": 3}, nil)
			p.partial(partial, "contract", map[string]int{"tests/test_a.py": 1}, nil)
			if _, err := p.registry.MergeImpact(p.root, p.maps, partial, false); err == nil || !strings.Contains(err.Error(), "did not complete") {
				t.Errorf("a merge without the reached parts' recordings: %v", err)
			}
		})
	}
}

// A move of the Infra pin re-records only where its Infra diff reaches every test: one reaching
// the plan alone records what the consumer's own change reaches.
func TestAPinMoveReachingThePlanAloneReRecordsNothingWhole(t *testing.T) {
	for _, test := range []struct {
		file  string
		whole bool
	}{{"docs/caching.md", false}, {"provision/internal/cli/cli.go", true}} {
		t.Run(test.file, func(t *testing.T) {
			p := pinnedProject(t, test.file)
			p.record("HEAD", fresh)
			p.movePin(test.file)
			p.collection()
			plan, err := p.registry.PlanImpact(p.root, p.maps, false)
			if err != nil || plan.Full || (plan.Parts[""].Units == nil) != test.whole {
				t.Errorf("the update plans %+v, %v", plan, err)
			}
		})
	}
}

// A map's update re-records whole the components a moved gitlink reaches, and only them, as a
// lock's change they hold does.
func TestAnUpdateRerecordsTheComponentsAGitlinkReachesWhole(t *testing.T) {
	for name, change := range map[string]func(*impactProject){
		"a gitlink": func(p *impactProject) {
			p.gitlink("integration/a/.sources/dep", "2222222222222222222222222222222222222222")
		},
		"a gitlink and its holder's lock": func(p *impactProject) {
			p.gitlink("integration/a/.sources/dep", "2222222222222222222222222222222222222222")
			p.write("integration/a/uv.lock", uvLock(nil, "suite=. 0.1.0 pyyaml", "pyyaml 6.0.3"))
		},
	} {
		p := reachingComponents(t)
		p.record("HEAD", recordsSuites)
		change(p)
		p.commit()
		p.collection()
		plan, err := p.registry.PlanImpact(p.root, p.maps, false)
		if err != nil || plan.Full {
			t.Fatalf("%s: plan %+v, %v", name, plan, err)
		}
		for part, chosen := range plan.Parts {
			if whole := part == "a" || part == "b"; (chosen.Units == nil) != whole || !whole && len(chosen.Units) > 0 {
				t.Errorf("%s: the update re-runs %#v of part %q", name, chosen.Units, part)
			}
		}
	}
}

// recordsSuites records the Python suites of reachingComponents, in a fresh map.
func recordsSuites(m *ImpactMap) {
	fresh(m)
	for name, path := range map[string]string{"a": "a", "b": "a/b", "twin": "twin", "search-intents": "search-intents",
		"customer-identity": "customer-identity", "application-read": "application-read", "standing-consent": "standing-consent"} {
		test := "integration/" + path + "/test_suite.py"
		m.Parts[name] = MapPart{Path: "integration/" + path, Units: map[string]map[string]int{test: {"light": 1}}}
		m.Paths, m.Edges = append(m.Paths, test), append(m.Edges, []int{})
	}
}

// An update from a full base covers the modes its base covers, all five: it plans their reached
// units, needs every one's receipt, and keeps its base's lineage; a full merge needs every mode.
func TestAnUpdateCoversTheModesItsBaseCovers(t *testing.T) {
	for _, change := range []string{"src/a.py", "pyproject.toml"} {
		t.Run(change, func(t *testing.T) {
			p := newImpactProject(t)
			p.declare("heavy", "host", "e2e")
			from := p.git("rev-parse", "HEAD^{tree}")
			fullStamp := ""
			p.record("HEAD", func(m *ImpactMap) {
				fresh(m)
				fullStamp = m.Full
				m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
				m.Parts[""].Units["tests/test_b.py"] = map[string]int{"heavy": 1, "host": 1, "e2e": 1}
				m.Edges[1] = []int{2, 4}
			})
			p.write(change, "# changed\n")
			p.commit()
			file := p.collection()
			var collection collectionFixture
			if err := json.Unmarshal(must(os.ReadFile(file)), &collection); err != nil {
				t.Fatal(err)
			}
			for mode := range collection.Parts[""] {
				unit := "tests/test_b.py"
				if mode == "light" || mode == "contract" {
					unit = "tests/test_a.py"
				}
				collection.Parts[""][mode] = []string{unit}
			}
			if err := os.WriteFile(file, must(json.Marshal(collection)), 0o644); err != nil {
				t.Fatal(err)
			}
			plan, err := p.registry.PlanImpact(p.root, p.maps, false)
			if err != nil || plan.Full || plan.From == nil || *plan.From != from {
				t.Fatalf("incremental plan %+v, %v", plan, err)
			}
			five := []string{"light", "contract", "heavy", "host", "e2e"}
			reached := map[string][]string{"light": {"tests/test_a.py"}, "contract": {"tests/test_a.py"},
				"heavy": {"tests/test_b.py"}, "host": {"tests/test_b.py"}, "e2e": {"tests/test_b.py"}}
			if change == "src/a.py" && (!slices.Equal(plan.Parts[""].Units, []string{"tests/test_a.py", "tests/test_b.py"}) ||
				!maps.EqualFunc(plan.Parts[""].Modes, reached, slices.Equal)) {
				t.Errorf("the update plans %+v, want the reached units of all five modes", plan.Parts[""])
			}
			receipts := func(record string, modes []string) {
				for _, mode := range modes {
					p.partial(record, mode, map[string]int{reached[mode][0]: 1}, nil)
				}
			}
			for _, missing := range five {
				record := t.TempDir()
				receipts(record, slices.DeleteFunc(slices.Clone(five), func(mode string) bool { return mode == missing }))
				if _, err := p.registry.MergeImpact(p.root, p.maps, record, false); err == nil {
					t.Errorf("an update missing the covered %s mode's receipt was accepted", missing)
				}
			}
			record := t.TempDir()
			receipts(record, five)
			recorded, err := p.registry.MergeImpact(p.root, p.maps, record, false)
			if err != nil {
				t.Errorf("every covered mode's receipt must complete the update: %v", err)
				return
			}
			returned := filepath.Join(p.maps, "demo", recorded.Tree, mapFile)
			var impact ImpactMap
			if err := json.Unmarshal(must(os.ReadFile(returned)), &impact); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(impact.Modes, five) || impact.Full != fullStamp || impact.From == nil || *impact.From != from {
				t.Errorf("the update's coverage and lineage %+v", impact)
			}
			importedFamily := t.TempDir()
			t.Setenv("KEROACK_IMPACT_COLLECTION", "")
			if imported, err := p.registry.ImportImpact(p.root, importedFamily, returned); err != nil || imported.Full || imported.From == nil || *imported.From != from {
				t.Fatalf("partial coverage import %+v, %v", imported, err)
			}
			imported := filepath.Join(importedFamily, "demo", recorded.Tree, mapFile)
			if string(must(os.ReadFile(imported))) != string(must(os.ReadFile(returned))) {
				t.Error("native map transfer changed coverage or lineage")
			}
			t.Setenv("KEROACK_IMPACT_COLLECTION", file)
			partial := t.TempDir()
			receipts(partial, five[:4])
			if _, err := p.registry.MergeImpact(p.root, p.maps, partial, true); err == nil {
				t.Error("a full recording missing the e2e mode's receipt was accepted")
			}
			if full, err := p.registry.MergeImpact(p.root, p.maps, record, true); err != nil || !full.Full || full.From != nil {
				t.Errorf("complete full recording %+v, %v", full, err)
			}
		})
	}
}

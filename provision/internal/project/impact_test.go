package project

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/keroack/infra/provision/internal/gittest"
)

// impactProject is a committed Python project with a Go component at its root, and the impact
// family its maps live in.
type impactProject struct {
	t          *testing.T
	root, maps string
	registry   *Registry
}

func newImpactProject(t *testing.T) *impactProject {
	t.Helper()
	t.Setenv("KEROACK_IMPACT_MAP", "")
	p := &impactProject{t: t, root: t.TempDir(), maps: t.TempDir(), registry: loadRegistry(t)}
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n" +
			"[components.engine]\npath = \"go.mod\"\nmodes = [\"contract\", \"heavy\", \"host\", \"e2e\", \"billable\", \"quarantine\"]\n",
		"pyproject.toml": "", "pytest.ini": "[pytest]\n", "uv.lock": "", "go.mod": "module demo\n", "engine.go": "package demo\n", ".gitignore": ".cache/\n.venv/\n",
		"src/a.py": "", "src/b.py": "", "docs/a.json": "{}", "README.md": "",
		"tests/conftest.py": "", "tests/test_a.py": "# pytest.mark.contract\n", "tests/test_b.py": "",
	} {
		p.write(name, text)
	}
	p.git("init", "-q", "-b", "main")
	p.commit()
	return p
}

// declare commits the modes the project's root declares beyond contract.
func (p *impactProject) declare(modes ...string) {
	p.t.Helper()
	marker := string(must(os.ReadFile(filepath.Join(p.root, ".keroack", "project.toml"))))
	p.write(".keroack/project.toml", strings.Replace(marker, `modes = ["contract"]`, `modes = ["`+strings.Join(append([]string{"contract"}, modes...), `", "`)+`"]`, 1))
	p.commit()
}

func (p *impactProject) git(args ...string) string {
	p.t.Helper()
	command := exec.Command("git", append([]string{"-C", p.root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	output, err := command.Output()
	if err != nil {
		p.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(output))
}

// drop removes the root's Go engine, which a marker naming no engine component leaves unclaimed.
func (p *impactProject) drop() {
	p.t.Helper()
	if err := os.Remove(filepath.Join(p.root, "go.mod")); err != nil {
		p.t.Fatal(err)
	}
}

func (p *impactProject) write(name, text string) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(p.root, name)), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.root, name), []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *impactProject) commit() {
	p.t.Helper()
	p.git("add", "-A")
	p.git("commit", "-qm", "change")
}

// record writes the map of ref's tree, which covers the light and contract modes, as a recorded
// map names its modes: tests/test_a.py (three light tests, one contract) reads src/a.py, which
// reads docs/a.json, and tests/test_b.py (five light tests) reads src/b.py and lists docs/; both
// load tests/conftest.py.
func (p *impactProject) record(ref string, change func(*ImpactMap)) string {
	p.t.Helper()
	tree := p.git("rev-parse", ref+"^{tree}")
	impact := ImpactMap{Schema: MapSchema, Recorder: Recorder, Project: "demo", Tree: tree, Modes: []string{"light", "contract"},
		Parts: map[string]MapPart{"": {Path: ".", Units: map[string]map[string]int{
			"tests/test_a.py": {"light": 3, "contract": 1}, "tests/test_b.py": {"light": 5}}}},
		Paths: []string{"tests/test_a.py", "tests/test_b.py", "src/a.py", "src/b.py", "tests/conftest.py", "docs/a.json", "docs/"},
		Edges: [][]int{{2, 4}, {3, 4, 6}, {5}, {}, {}, {}, {}}}
	if change != nil {
		change(&impact)
	}
	file := filepath.Join(p.maps, "demo", tree, mapFile)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		p.t.Fatal(err)
	}
	data, _ := json.Marshal(impact)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		p.t.Fatal(err)
	}
	return file
}

// selection is what the change since base selects, as JSON, its map's
// tree spelled map.
func (p *impactProject) selection(base string) string {
	p.t.Helper()
	return p.selectionNamed(base, "")
}

func (p *impactProject) selectionNamed(base, named string) string {
	p.t.Helper()
	changes, err := Changes(p.root, base)
	if err != nil {
		p.t.Fatal(err)
	}
	p.collection()
	_, selection, err := p.registry.Select(p.root, base, changes, p.maps, named, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	if selection.Map != nil {
		selection.Map.Tree = "map"
	}
	data, _ := json.Marshal(selection)
	return string(data)
}

// collection supplies the synthetic graph fixture's declared tests; native discovery itself
// is exercised by the pinned consumer in provision/internal/project/impact_collection_contract_test.go.
type collectionFixture struct {
	Schema   int                            `json:"schema"`
	Context  string                         `json:"context"`
	Parts    map[string]map[string][]string `json:"parts"`
	Commands map[string]map[string]int      `json:"commands"`
}

func (p *impactProject) collection() string {
	p.t.Helper()
	parts, err := p.registry.parts(p.root)
	if err != nil {
		p.t.Fatal(err)
	}
	plan, err := p.registry.Plan(p.root, p.engine(), "host", "linux")
	if err != nil {
		p.t.Fatal(err)
	}
	collection := collectionFixture{Schema: 1, Context: p.git("rev-parse", "HEAD^{tree}"),
		Parts: map[string]map[string][]string{}, Commands: map[string]map[string]int{}}
	for _, part := range parts {
		if part.rule.RecordsImpact {
			collection.Commands[part.component] = map[string]int{}
		}
	}
	for _, lane := range plan.Lanes {
		if _, recorded := collection.Commands[lane.Component]; recorded && slices.Contains(lane.Triggers, "candidate") && len(lane.Tests) > 0 {
			collection.Commands[lane.Component][lane.Mode] += len(lane.Tests)
		}
	}
	classified, err := p.registry.Classify(p.root, strings.Split(p.git("ls-tree", "-r", "-z", "--name-only", "HEAD"), "\x00"))
	if err != nil {
		p.t.Fatal(err)
	}
	for component, modes := range collection.Commands {
		collection.Parts[component] = map[string][]string{}
		for mode := range modes {
			collection.Parts[component][mode] = []string{}
			for _, file := range classified {
				if file.Component == component && file.Class == "test" && !slices.Contains(collection.Parts[component][mode], file.Path) {
					collection.Parts[component][mode] = append(collection.Parts[component][mode], file.Path)
				}
			}
		}
	}
	file := filepath.Join(p.t.TempDir(), "collection.json")
	data, _ := json.Marshal(collection)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		p.t.Fatal(err)
	}
	p.t.Setenv("KEROACK_IMPACT_COLLECTION", file)
	return file
}

// laneCollection is what a lane of the component's mode collects of the candidate: its tests but
// those unlisted.
func (p *impactProject) laneCollection(component, mode string, unlisted func(string) bool) {
	p.t.Helper()
	file := p.collection()
	var collection collectionFixture
	if err := json.Unmarshal(must(os.ReadFile(file)), &collection); err != nil {
		p.t.Fatal(err)
	}
	collection.Parts = map[string]map[string][]string{component: {mode: slices.DeleteFunc(collection.Parts[component][mode], unlisted)}}
	collection.Commands = map[string]map[string]int{component: {mode: collection.Commands[component][mode]}}
	if err := os.WriteFile(file, must(json.Marshal(collection)), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func TestAChangeSelectsTheTestFilesWhoseFilesItReaches(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("docs/a.json", `{"a": 1}`)
	p.commit()
	want := `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":["tests/test_a.py"],` +
		`"modes":{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}},"engine":{"units":null}},` +
		`"selected":4,"total":9,"units":[1,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("docs/a.json selects\n%s, want\n%s", got, want)
	}
	p.record("HEAD", nil)
	p.write("README.md", "read me\n")
	p.commit()
	want = `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":[],"modes":{"contract":[],"e2e":[],"heavy":[],"host":[],"light":[]}},` +
		`"engine":{"units":null}},"selected":0,"total":9,"units":[0,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("README.md selects\n%s, want\n%s", got, want)
	}
}

// A change to a project manifest or lockfile, or a pin, reaches every test.
func TestAProjectManifestLockfileOrPinChangeSelectsEveryTest(t *testing.T) {
	for _, test := range []struct {
		path   string
		change func(p *impactProject)
	}{
		{"uv.lock", func(p *impactProject) { p.write("uv.lock", "version = 1\n") }},
		// A manifest that reads as a lock is no lock: only the project's lock file is one.
		{"pyproject.toml", func(p *impactProject) {
			p.write("pyproject.toml", "version = 1\n")
			p.commit()
			p.record("HEAD", nil)
			p.write("pyproject.toml", "version = 1\n# changed\n")
		}},
		{"tests/e2e/pyproject.toml", func(p *impactProject) { p.write("tests/e2e/pyproject.toml", "[project]\n") }},
		{".keroack/project.toml", func(p *impactProject) {
			text, _ := os.ReadFile(filepath.Join(p.root, ".keroack/project.toml"))
			p.write(".keroack/project.toml", string(text)+"# moved\n")
		}},
		{"third_party/lib", func(p *impactProject) {
			p.git("init", "-q", "third_party/lib")
			p.git("-C", "third_party/lib", "commit", "-q", "--allow-empty", "-m", "pin")
		}},
	} {
		t.Run(test.path, func(t *testing.T) {
			p := newImpactProject(t)
			p.record("HEAD", nil)
			test.change(p)
			p.commit()
			want := `{"why":"global: ` + test.path + `","map":{"tree":"map","drift":0},` +
				`"parts":{"":{"units":null},"engine":{"units":null}},"selected":9,"total":9,"units":[2,2],"new":[],"uncounted":["engine"]}`
			if got := p.selection("HEAD~1"); got != want {
				t.Errorf("got\n%s, want\n%s", got, want)
			}
		})
	}
}

// readsNested makes tests/test_b.py read a nested project's manifest and lock, as a fixture
// project's test would.
func readsNested(m *ImpactMap) {
	for _, file := range []string{"fixtures/demo/pyproject.toml", "fixtures/demo/uv.lock"} {
		m.Paths = append(m.Paths, file)
		m.Edges = append(m.Edges, []int{})
		m.Edges[1] = append(m.Edges[1], len(m.Paths)-1)
	}
}

// nestedProject is an impact project holding a project of its own in fixtures/demo, a directory
// below the root with its own uv.lock, such as a test's fixture project or a template.
func nestedProject(t *testing.T) *impactProject {
	t.Helper()
	p := newImpactProject(t)
	p.write("fixtures/demo/pyproject.toml", "")
	p.write("fixtures/demo/uv.lock", "")
	p.commit()
	return p
}

// A nested project's manifests are its own, not this project's: their change selects what reads
// them, as any file's does.
func TestANestedProjectsManifestsSelectWhatReadsThem(t *testing.T) {
	for name, change := range map[string]func(p *impactProject){
		"its manifest": func(p *impactProject) { p.write("fixtures/demo/pyproject.toml", "[project]\n") },
		"its lock":     func(p *impactProject) { p.write("fixtures/demo/uv.lock", "version = 1\n") },
		"its removal":  func(p *impactProject) { p.git("rm", "-rq", "fixtures/demo") },
	} {
		t.Run(name, func(t *testing.T) {
			p := nestedProject(t)
			p.record("HEAD", readsNested)
			change(p)
			p.commit()
			want := `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":["tests/test_b.py"],` +
				`"modes":{"contract":["tests/test_b.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_b.py"]}},"engine":{"units":null}},` +
				`"selected":5,"total":9,"units":[1,2],"new":[],"uncounted":["engine"]}`
			if got := p.selection("HEAD~1"); got != want {
				t.Errorf("got\n%s, want\n%s", got, want)
			}
		})
	}
}

// A part's own manifest or lockfile reaches that part's tests alone: it runs that part
// whole, and the map selects the rest as for any file.
func TestAPartsOwnManifestRunsThatPartWhole(t *testing.T) {
	for _, file := range []string{"tools/uv.lock", "tools/pyproject.toml", "go.mod"} {
		t.Run(file, func(t *testing.T) {
			p := newImpactProject(t)
			marker, err := os.ReadFile(filepath.Join(p.root, ".keroack/project.toml"))
			if err != nil {
				t.Fatal(err)
			}
			p.write(".keroack/project.toml", string(marker)+"[components.tools]\npath = \"tools\"\n")
			p.write("tools/pyproject.toml", "")
			p.write("tools/pytest.ini", "[pytest]\n")
			p.write("tools/uv.lock", "")
			p.write("tools/tests/test_t.py", "")
			p.commit()
			p.record("HEAD", func(m *ImpactMap) {
				m.Parts["tools"] = MapPart{Path: "tools", Units: map[string]map[string]int{
					"tools/tests/test_t.py": {"light": 2},
				}}
				m.Paths, m.Edges = append(m.Paths, "tools/tests/test_t.py"), append(m.Edges, []int{})
			})
			p.write(file, "changed\n")
			p.commit()
			tools, selected := `{"units":null}`, 2
			if file == "go.mod" {
				tools, selected = `{"units":[],"modes":{"contract":[],"e2e":[],"heavy":[],"host":[],"light":[]}}`, 0
			}
			want := `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":[],"modes":{"contract":[],"e2e":[],"heavy":[],"host":[],"light":[]}},` +
				`"engine":{"units":null},"tools":` + tools + `},"selected":` + fmt.Sprint(selected) + `,"total":11,"units":[` +
				fmt.Sprint(selected/2) + `,3],"new":[],"uncounted":["engine"]}`
			if got := p.selection("HEAD~1"); got != want {
				t.Errorf("got\n%s, want\n%s", got, want)
			}
		})
	}
}

// commits adds count commits on main, each changing one file, in one fast-import.
func (p *impactProject) commits(count int) {
	p.t.Helper()
	var stream strings.Builder
	for index := range count {
		fmt.Fprintf(&stream, "commit refs/heads/main\ncommitter t <t@t> 0 +0000\ndata 0\n")
		if index == 0 {
			stream.WriteString("from refs/heads/main^0\n")
		}
		fmt.Fprintf(&stream, "M 100644 inline counter\ndata %d\n%d\n\n", len(fmt.Sprint(index))+1, index)
	}
	command := exec.Command("git", "-C", p.root, "fast-import", "--quiet")
	command.Stdin = strings.NewReader(stream.String())
	if output, err := command.CombinedOutput(); err != nil {
		p.t.Fatalf("fast-import: %v %s", err, output)
	}
	p.git("reset", "-q", "--hard")
}

func TestWithoutAUsableMapTheChangedPartsRunWhole(t *testing.T) {
	for _, test := range []struct {
		name, why string
		prepare   func(p *impactProject)
	}{
		{"no map", "no map", func(p *impactProject) {}},
		{"beyond recent", "no map", func(p *impactProject) {
			p.record("HEAD", nil)
			p.commits(100)
		}},
		{"another recorder", "recorder changed", func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) { m.Recorder = Recorder + 1 })
		}},
		{"other parts", "parts changed", func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) {
				m.Parts["tools"] = MapPart{Path: "tools", Units: map[string]map[string]int{}}
			})
		}},
		{"another schema", "map unreadable", func(p *impactProject) {
			p.record("HEAD", func(m *ImpactMap) { m.Schema = MapSchema + 1 })
		}},
		{"unreadable", "map unreadable", func(p *impactProject) {
			if err := os.WriteFile(p.record("HEAD", nil), []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			test.prepare(p)
			p.write("engine.go", "package demo\n\nconst x = 1\n")
			p.commit()
			changes, err := Changes(p.root, "HEAD~1")
			if err != nil {
				t.Fatal(err)
			}
			reached, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
			if err != nil || !slices.Equal(reached, []string{"engine"}) || selection.Why != test.why || len(selection.Parts) != 2 {
				t.Fatalf("%+v %v, want why %q", selection, err, test.why)
			}
			for part, selected := range selection.Parts {
				if (selected.Units == nil) != slices.Contains(reached, part) || selected.Modes != nil {
					t.Errorf("part %q selects %+v, reached %q", part, selected, reached)
				}
			}
		})
	}
}

// A map that is not one graph is no map: one row of edges for each of its paths, each edge one
// of them, its paths distinct and each unit of its parts among them. Following another would
// index past it or lose what a change reaches. The parts its change reaches run whole, as with
// any map the engine cannot read.
func TestAMapThatIsNotOneGraphSelectsTheReachedPartsWhole(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*ImpactMap)
	}{
		{"an edge row too many", func(m *ImpactMap) { m.Edges = append(m.Edges, []int{}) }},
		{"a missing edge row", func(m *ImpactMap) { m.Edges = m.Edges[:len(m.Edges)-1] }},
		{"an edge past its paths", func(m *ImpactMap) { m.Edges[0] = []int{len(m.Paths)} }},
		{"a negative edge", func(m *ImpactMap) { m.Edges[0] = []int{-1} }},
		{"a path named twice", func(m *ImpactMap) { m.Paths, m.Edges = append(m.Paths, "src/a.py"), append(m.Edges, []int{}) }},
		{"units and no paths", func(m *ImpactMap) { m.Paths, m.Edges = []string{}, [][]int{} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			p.record("HEAD", test.change)
			p.write("src/a.py", "x = 1\n")
			p.commit()
			changes, err := Changes(p.root, "HEAD~1")
			if err != nil {
				t.Fatal(err)
			}
			p.collection()
			reached, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if selection.Why != "map unreadable" || selection.Map != nil {
				t.Fatalf("the selection is by %q with map %+v, want a map unreadable and none", selection.Why, selection.Map)
			}
			if !slices.Contains(reached, "") || selection.Parts[""].Units != nil {
				t.Errorf("reached %q selects %+v of the part src/a.py is in, want it whole", reached, selection.Parts[""])
			}
		})
	}
}

// The drift since the map joins the change: what it reaches by the map's edges runs too.
func TestDriftSinceTheMapJoinsTheChange(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("src/a.py", "x = 1\n")
	p.commit()
	p.write("README.md", "read me\n")
	p.commit()
	want := `{"why":"map","map":{"tree":"map","drift":1},"parts":{"":{"units":["tests/test_a.py"],` +
		`"modes":{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}},"engine":{"units":null}},` +
		`"selected":4,"total":9,"units":[1,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

func TestAFileAddedToAListedDirectorySelectsItsReaders(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("docs/b.json", "{}")
	p.commit()
	want := `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":["tests/test_b.py"],` +
		`"modes":{"contract":["tests/test_b.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_b.py"]}},"engine":{"units":null}},` +
		`"selected":5,"total":9,"units":[1,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

func TestNewAndChangedTestFilesRunInEveryTestLane(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("tests/test_b.py", "def test_b(): pass\n")
	p.write("tests/test_c.py", "def test_c(): pass\n")
	p.commit()
	both := `["tests/test_b.py","tests/test_c.py"]`
	want := `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":` + both +
		`,"modes":{"contract":` + both + `,"e2e":[],"heavy":[],"host":[],"light":` + both + `}},"engine":{"units":[]}},` +
		`"selected":5,"total":9,"units":[1,2],"new":["tests/test_c.py"],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
	// Both new files and changed files in the drift run in every currently eligible mode.
	p.write("README.md", "read me\n")
	p.commit()
	want = `{"why":"map","map":{"tree":"map","drift":1},"parts":{"":{"units":` + both + `,` +
		`"modes":{"contract":` + both + `,"e2e":[],"heavy":[],"host":[],"light":` + both + `}},"engine":{"units":null}},` +
		`"selected":5,"total":9,"units":[1,2],"new":["tests/test_c.py"],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

func TestTheSmallerOfMapAndPartSelectionRuns(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	p.write("src/a.py", "x = 1\n")
	p.commit()
	p.write("engine.go", "package demo\n\nconst x = 1\n")
	p.commit()
	want := `{"why":"drift","map":{"tree":"map","drift":1},"parts":{"":{"units":[]},"engine":{"units":null}},` +
		`"selected":0,"total":9,"units":[0,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

// Whole parts stand in for the map's selection only where they cover every part the change
// itself reaches by the map: a change to the unrecorded Go part that a recorded Python test
// reads runs that test, though the Go part alone counts none of the map's.
func TestPartSelectionKeepsWhatTheChangeReachesByTheMap(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", func(m *ImpactMap) {
		m.Paths = append(m.Paths, "engine.go")
		m.Edges = append(m.Edges, []int{})
		m.Edges[1] = append(m.Edges[1], len(m.Paths)-1)
	})
	p.write("engine.go", "package demo\n\nconst x = 1\n")
	p.commit()
	if got := p.selection("HEAD~1"); !strings.Contains(got, `"parts":{"":{"units":["tests/test_b.py"]`) {
		t.Errorf("the change to the Go part runs %s", got)
	}
}

func TestCountsComeFromTheNearestMapEvenWhenItIsRefused(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", func(m *ImpactMap) { m.Recorder = Recorder + 1 })
	p.write("src/a.py", "x = 1\n")
	p.commit()
	want := `{"why":"recorder changed","map":{"tree":"map","drift":0},"parts":{"":{"units":null},"engine":{"units":[]}},` +
		`"selected":9,"total":9,"units":[2,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

// Reading a map marks it used, so the family's collector keeps the maps gates still read.
func TestASelectionMarksItsMapUsed(t *testing.T) {
	p := newImpactProject(t)
	directory := filepath.Dir(p.record("HEAD", nil))
	old := time.Now().Add(-10 * 24 * time.Hour)
	for _, path := range []string{filepath.Join(directory, mapFile), directory} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	p.selection("HEAD")
	if info, err := os.Stat(directory); err != nil || time.Since(info.ModTime()) > time.Hour {
		t.Errorf("the map's directory was last used %v (%v)", info.ModTime(), err)
	}
}

// A part's selection, spelled as one shell argument, stays under Linux's 128 KiB per argument:
// a longer one runs the part whole.
func TestASelectionTooLongToSpellRunsItsPartWhole(t *testing.T) {
	p := newImpactProject(t)
	p.record("HEAD", nil)
	for index := range 700 {
		p.write(fmt.Sprintf("tests/test_%s_%03d.py", strings.Repeat("x", 90), index), "")
	}
	p.commit()
	var selection Selection
	if err := json.Unmarshal([]byte(p.selection("HEAD~1")), &selection); err != nil {
		t.Fatal(err)
	}
	if selection.Parts[""].Units != nil || selection.Why != "map" {
		t.Errorf("%d units selected (%s)", len(selection.Parts[""].Units), selection.Why)
	}
}

func TestSelectionUsesNativeEligibilityRatherThanHistoricalCounts(t *testing.T) {
	for _, test := range []struct {
		name, dependencyModes  string
		counts                 map[string]int
		known                  bool
		selected, total, units int
	}{
		{"nil counts", `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`, nil, true, 0, 5, 2},
		{"empty counts", `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`, map[string]int{}, true, 0, 5, 2},
		{"zero counts", `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`, map[string]int{"contract": 0, "light": 0}, true, 0, 5, 2},
		{"missing contract", `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`, map[string]int{"light": 3}, true, 3, 8, 2},
		{"missing light", `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`, map[string]int{"contract": 1}, true, 1, 6, 2},
		{"new unit", `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`, nil, false, 0, 5, 1},
	} {
		for _, direct := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/direct=%v", test.name, direct), func(t *testing.T) {
				p := newImpactProject(t)
				p.record("HEAD", func(m *ImpactMap) {
					if test.known {
						m.Parts[""].Units["tests/test_a.py"] = test.counts
					} else {
						delete(m.Parts[""].Units, "tests/test_a.py")
					}
				})
				file := "src/a.py"
				modes, units, selectedUnits := test.dependencyModes, `["tests/test_a.py"]`, 1
				if direct {
					file = "tests/test_a.py"
					modes = `{"contract":["tests/test_a.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_a.py"]}`
				}
				p.write(file, "changed\n")
				p.commit()
				newUnits := `[]`
				if !test.known {
					newUnits, selectedUnits = `["tests/test_a.py"]`, 0
				}
				want := fmt.Sprintf(`{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":%s,"modes":%s},"engine":{"units":[]}},"selected":%d,"total":%d,"units":[%d,%d],"new":%s,"uncounted":["engine"]}`,
					units, modes, test.selected, test.total, selectedUnits, test.units, newUnits)
				if got := p.selection("HEAD~1"); got != want {
					t.Fatalf("selection\n%s, want\n%s", got, want)
				} else {
					t.Log(got)
				}
			})
		}
	}
}

func TestSelectionUsesTheMostSpecificOwner(t *testing.T) {
	p := newImpactProject(t)
	marker, err := os.ReadFile(filepath.Join(p.root, ".keroack/project.toml"))
	if err != nil {
		t.Fatal(err)
	}
	p.write(".keroack/project.toml", string(marker)+"[components.tools]\npath = \"tests/nested\"\nmodes = [\"contract\"]\n")
	p.write("tests/nested/pyproject.toml", "")
	p.write("tests/nested/pytest.ini", "[pytest]\n")
	p.write("tests/nested/uv.lock", "")
	p.write("tests/nested/tests/test_owned.py", "")
	p.commit()
	p.record("HEAD", func(m *ImpactMap) {
		m.Parts["tools"] = MapPart{Path: "tests/nested", Units: map[string]map[string]int{
			"tests/nested/tests/test_owned.py": {},
		}}
		m.Paths, m.Edges = append(m.Paths, "tests/nested/tests/test_owned.py"), append(m.Edges, []int{})
	})
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "candidate-index"))
	p.git("read-tree", "HEAD")
	p.git("rm", "--cached", "tests/test_b.py")
	p.write("tests/test_c.py", "")
	p.write("tests/test_untracked.py", "")
	p.write("tests/nested/tests/test_owned.py", "changed\n")
	p.git("add", "tests/test_c.py", "tests/nested/tests/test_owned.py")
	changes, err := diff(p.root, "--cached")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ base, want string }{
		{"HEAD", `{"why":"map","map":{"tree":"map","drift":0},"parts":{"":{"units":["tests/test_b.py"],"modes":{"contract":["tests/test_b.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/test_b.py"]}},"engine":{"units":[]},"tools":{"units":["tests/nested/tests/test_owned.py"],"modes":{"contract":["tests/nested/tests/test_owned.py"],"e2e":[],"heavy":[],"host":[],"light":["tests/nested/tests/test_owned.py"]}}},"selected":5,"total":9,"units":[2,3],"new":[],"uncounted":["engine"]}`},
	} {
		t.Run("base="+test.base, func(t *testing.T) {
			p.collection()
			reached, selection, err := p.registry.Select(p.root, test.base, changes, p.maps, "", nil)
			if err != nil || !slices.Equal(reached, []string{"", "tools"}) {
				t.Fatalf("reached %q: %v", reached, err)
			}
			selection.Map.Tree = "map"
			if got := asJSON(selection); got != test.want {
				t.Fatalf("selection\n%s, want\n%s", got, test.want)
			} else {
				t.Log(got)
			}
		})
	}
}

// failImpactGit delegates to the real Git except for one injected command failure, retaining
// the observable order of diffs and candidate listings.
func failImpactGit(t *testing.T, fail string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	script := "#!/bin/sh\n# Native gap: this test injects a native Git failure while recording command order.\n" +
		"case \"$3\" in diff|ls-tree) printf '%s\\n' \"$3\" >> " + quote(log) + ";; esac\n" +
		"if [ \"$3\" = " + quote(fail) + " ]; then exit 23; fi\nexec " + quote(git) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestSelectionChecksNativeCollectionAfterMapBeforeDrift(t *testing.T) {
	for _, test := range []struct {
		name, fail, base, trace, errorPrefix, want string
		mapChange                                  func(*ImpactMap)
		change                                     Change
	}{
		{"no map", "ls-tree", "HEAD", "", "", `{"why":"no map","parts":{"":{"units":null},"engine":{"units":[]}},"selected":null,"total":null,"units":null,"new":[],"uncounted":["","engine"]}`, nil, Change{Path: "src/a.py", Status: 'M'}},
		{"global", "diff", "HEAD", "", "", `{"why":"global: uv.lock","map":{"tree":"map","drift":0},"parts":{"":{"units":null},"engine":{"units":null}},"selected":9,"total":9,"units":[2,2],"new":[],"uncounted":["engine"]}`, func(*ImpactMap) {}, Change{Path: "uv.lock", Status: 'M'}},
		{"diff failure", "diff", "HEAD", "ls-tree\ndiff\n", "listing the changed paths: exit status 23:", "", func(*ImpactMap) {}, Change{Path: "src/a.py", Status: 'M'}},
		{"a map of another tree", "never", "HEAD", "", "", `{"why":"map unreadable","parts":{"":{"units":null},"engine":{"units":[]}},"selected":null,"total":null,"units":null,"new":[],"uncounted":["","engine"]}`, func(m *ImpactMap) { m.Tree = "not-a-tree" }, Change{Path: "src/a.py", Status: 'M'}},
		{"HEAD listing failure", "ls-tree", "HEAD", "ls-tree\n", "listing the collection's candidate: exit status 23", "", func(*ImpactMap) {}, Change{Path: "src/a.py", Status: 'M'}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			if test.mapChange != nil {
				p.record("HEAD", test.mapChange)
			}
			p.collection()
			log := failImpactGit(t, test.fail)
			_, selection, err := p.registry.Select(p.root, test.base, []Change{test.change}, p.maps, "", nil)
			if test.errorPrefix != "" {
				if err == nil || !strings.HasPrefix(err.Error(), test.errorPrefix) || selection != nil {
					t.Fatalf("selection %+v, error %v, want %q", selection, err, test.errorPrefix)
				}
				t.Log(test.errorPrefix)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if selection.Map != nil {
					selection.Map.Tree = "map"
				}
				if got := asJSON(selection); got != test.want {
					t.Fatalf("selection\n%s, want\n%s", got, test.want)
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

// A lane's selection counts its own part's tests of its mode alone, which a coordinator sums
// over the run's lanes; the project's selection counts every recorded part's.
func TestALanesSelectionCountsItsOwnPartAlone(t *testing.T) {
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"+
		"[components.engine]\npath = \"go.mod\"\n[components.contracts]\npath = \"contracts\"\n")
	p.write("contracts/pyproject.toml", "")
	p.write("contracts/pytest.ini", "[pytest]\n")
	p.write("contracts/uv.lock", "")
	p.write("contracts/tests/test_c.py", "")
	p.commit()
	p.record("HEAD", func(m *ImpactMap) {
		m.Parts["contracts"] = MapPart{Path: "contracts",
			Units: map[string]map[string]int{"contracts/tests/test_c.py": {"light": 20}}}
		m.Paths, m.Edges = append(m.Paths, "contracts/tests/test_c.py"), append(m.Edges, []int{})
	})
	p.write("README.md", "read me\n")
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	p.collection()
	for scope, want := range map[*laneScope]int{nil: 29, {component: "", mode: "light"}: 8, {component: "contracts", mode: "light"}: 20} {
		_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", scope)
		if err != nil {
			t.Fatal(err)
		}
		if selection.Total == nil || *selection.Total != want {
			t.Errorf("scope %v counts %v, want %d", scope, selection.Total, want)
		}
	}
}

// A component that runs no tests, such as a repository's audit, is no part a map selects for.
func TestAnUntestedComponentIsNoPartOfASelection(t *testing.T) {
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"+
		"[components.repository]\npath = \".gitleaks.toml\"\n")
	p.write(".gitleaks.toml", "")
	p.drop()
	p.commit()
	p.record("HEAD", nil)
	p.write("docs/a.json", `{"a": 2}`)
	p.commit()
	if got := p.selection("HEAD~1"); strings.Contains(got, "repository") {
		t.Errorf("the audit is part of a selection: %s", got)
	}
}

// lockedComponents is an impact project whose root and tools component each hold a lock of their
// own, with a map recording both parts: the root's demo depends on requests, which depends on
// urllib3, and its lock also holds orphan, which no member depends on; tools depends on pyyaml.
func lockedComponents(t *testing.T) *impactProject {
	t.Helper()
	p := newImpactProject(t)
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n"+
		"[components.tools]\npath = \"tools\"\nmodes = [\"contract\", \"heavy\", \"host\"]\n")
	p.write("tools/pytest.ini", "[pytest]\n")
	p.drop()
	p.write("uv.lock", uvLock(nil, "demo=. 0.1.0 requests", "requests 2.32.0 urllib3", "urllib3 2.5.0", "orphan 1.0.0"))
	p.write("tools/pyproject.toml", "")
	p.write("tools/uv.lock", uvLock(nil, "tools=. 0.1.0 pyyaml", "pyyaml 6.0.2"))
	p.write("tools/tests/test_t.py", "")
	p.commit()
	p.record("HEAD", recordsTools)
	return p
}

// recordsTools records the tools component of lockedComponents, in a fresh map.
func recordsTools(m *ImpactMap) {
	fresh(m)
	m.Parts["tools"] = MapPart{Path: "tools", Units: map[string]map[string]int{"tools/tests/test_t.py": {"light": 1}}}
	m.Paths, m.Edges = append(m.Paths, "tools/tests/test_t.py"), append(m.Edges, []int{})
}

// A lock's change runs whole each component whose workspace member depends on a package the change
// adds, removes or changes, by either version of the lock, and leaves the others to the map:
// a component of another lock, and one the changed packages do not reach. A component at the
// lock's own directory, where the lock names no member, may depend on any of its packages.
func TestALockChangeRunsTheComponentsItReachesWhole(t *testing.T) {
	for _, test := range []struct {
		name, lock    string
		before, after []string
		whole         []string
	}{
		{"the root's lock", "uv.lock", nil, []string{"demo=. 0.1.0 requests", "requests 2.32.0 urllib3", "urllib3 2.6.0", "orphan 1.0.0"}, []string{""}},
		{"a component's lock", "tools/uv.lock", nil, []string{"tools=. 0.1.0 pyyaml", "pyyaml 6.0.3"}, []string{"tools"}},
		{"a package no member reaches", "uv.lock", nil, []string{"demo=. 0.1.0 requests", "requests 2.32.0 urllib3", "urllib3 2.5.0", "orphan 1.1.0"}, nil},
		{"a lock naming no member", "tools/uv.lock", []string{"pyyaml 6.0.2"}, []string{"pyyaml 6.0.3"}, []string{"tools"}},
	} {
		// Without a map, the lock's change runs what it reaches alone, not every part as a file no
		// part claims would.
		for _, mapped := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, mapped %v", test.name, mapped), func(t *testing.T) {
				p := lockedComponents(t)
				if !mapped {
					p.maps = t.TempDir()
				}
				if test.before != nil {
					p.write(test.lock, uvLock(nil, test.before...))
					p.commit()
					p.record("HEAD", recordsTools)
				}
				p.write(test.lock, uvLock(nil, test.after...))
				p.commit()
				if !mapped {
					p.maps = t.TempDir()
				}
				changes, err := Changes(p.root, "HEAD~1")
				if err != nil {
					t.Fatal(err)
				}
				p.collection()
				_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, part := range []string{"", "tools"} {
					if units := selection.Parts[part].Units; (units == nil) != slices.Contains(test.whole, part) || units != nil && len(units) > 0 {
						t.Errorf("why %q: part %q runs %#v", selection.Why, part, units)
					}
				}
			})
		}
	}
}

// A lock's change since the map joins the change as any drift does: the component it reaches runs
// whole.
func TestALockChangeSinceTheMapRunsTheComponentsItReachesWhole(t *testing.T) {
	p := lockedComponents(t)
	p.write("uv.lock", uvLock(nil, "demo=. 0.1.0 requests", "requests 2.32.0 urllib3", "urllib3 2.6.0", "orphan 1.0.0"))
	p.commit()
	p.write("README.md", "read me\n")
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	p.collection()
	_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || selection.Parts[""].Units != nil || selection.Parts["tools"].Units == nil {
		t.Errorf("why %q, parts %+v, %v", selection.Why, selection.Parts, err)
	}
}

// The parts a change reaches are named once each, in order, whether a lock's change or a file a
// part owns reaches them.
func TestThePartsAChangeReachesAreNamedOnce(t *testing.T) {
	p := lockedComponents(t)
	p.write("tools/uv.lock", uvLock(nil, "tools=. 0.1.0 pyyaml", "pyyaml 6.0.3"))
	p.write("tools/tests/test_t.py", "# changed\n")
	p.write("src/a.py", "changed = True\n")
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	p.collection()
	reached, _, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || !slices.Equal(reached, []string{"", "tools"}) {
		t.Errorf("the change reaches %q, %v", reached, err)
	}
}

// A lock's change runs the component it reaches whole even by a map that already holds it, as
// one named at the candidate's own tree does.
func TestALockChangeRunsItsComponentWholeByAMapHoldingIt(t *testing.T) {
	p := lockedComponents(t)
	p.write("tools/uv.lock", uvLock(nil, "tools=. 0.1.0 pyyaml", "pyyaml 6.0.3"))
	p.commit()
	named := p.record("HEAD", recordsTools)
	if got := p.selectionNamed("HEAD~1", named); !strings.Contains(got, `"tools":{"units":null}`) {
		t.Errorf("the lock's change selects %s", got)
	}
}

// A manifest change since the map, whose update recorded no map, leaves the map's edges of the
// parts it reaches unobserved: those parts run whole, as a lock's change since the map does.
func TestAManifestChangeSinceTheMapRunsThePartsItReachesWhole(t *testing.T) {
	for _, test := range []struct {
		file  string
		whole []string
	}{
		{"pyproject.toml", []string{"", "tools"}},
		{"tools/pyproject.toml", []string{"tools"}},
		// A lock's change no package of which reaches its component is no manifest's.
		{"tools/uv.lock", nil},
	} {
		t.Run(test.file, func(t *testing.T) {
			p := lockedComponents(t)
			text := "# changed\n"
			if test.file == "tools/uv.lock" {
				text = strings.ReplaceAll(uvLock(nil, "tools=. 0.1.0 pyyaml", "pyyaml 6.0.2"), "\n[[package]]", "\n\n[[package]]")
			}
			p.write(test.file, text)
			p.commit()
			p.write("README.md", "read me\n")
			p.commit()
			changes, err := Changes(p.root, "HEAD~1")
			if err != nil {
				t.Fatal(err)
			}
			p.collection()
			_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{"", "tools"} {
				if units := selection.Parts[part].Units; (units == nil) != slices.Contains(test.whole, part) {
					t.Errorf("why %q: part %q runs %#v", selection.Why, part, units)
				}
			}
		})
	}
}

// A part a manifest change since the map invalidates runs whole even where whole parts would cost
// less than the map's selection: a change another part owns, which the map selects in part,
// never trades it away.
func TestAManifestChangeSinceTheMapKeepsItsPartWholeUnderACheaperFallback(t *testing.T) {
	p := lockedComponents(t)
	p.record("HEAD", func(m *ImpactMap) {
		recordsTools(m)
		m.Parts["tools"].Units["tools/tests/test_t.py"]["light"] = 20
	})
	p.write("tools/pyproject.toml", "# changed\n")
	p.commit()
	p.write("src/a.py", "changed = True\n")
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	p.collection()
	_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
	if err != nil || selection.Parts["tools"].Units != nil {
		t.Errorf("why %q: parts %+v, %v", selection.Why, selection.Parts, err)
	}
}

// A lock several members share reaches each member its change reaches alone: a package of
// one member's optional or development group reaches that member, and so does its removal from
// the lock; the other member, which the change does not reach, keeps to the map.
func TestASharedLocksChangeReachesTheMembersItReaches(t *testing.T) {
	member := func(name, path, groups string) string {
		return fmt.Sprintf("\n[[package]]\nname = %q\nversion = \"0.1.0\"\nsource = { editable = %q }\n%s", name, path, groups)
	}
	pinned := func(name, version string) string {
		return fmt.Sprintf("\n[[package]]\nname = %q\nversion = %q\nsource = { registry = \"https://pypi.org/simple\" }\n"+
			"sdist = { url = \"https://example.com/%s.tar.gz\", hash = \"sha256:%s\" }\n", name, version, name, version)
	}
	head := "version = 1\nrevision = 3\nrequires-python = \">=3.14\"\n"
	tools := member("tools", "tools", "\n[package.optional-dependencies]\nyaml = [{ name = \"pyyaml\" }]\n\n[package.dev-dependencies]\ndev = [{ name = \"ruff\" }]\n")
	before := head + member("demo", ".", "dependencies = [{ name = \"requests\" }]\n") + tools +
		pinned("requests", "2.32.0") + pinned("pyyaml", "6.0.2") + pinned("ruff", "0.9.0")
	for _, test := range []struct {
		name, after string
		whole       []string
	}{
		{"an optional group's package", strings.Replace(before, `"6.0.2"`, `"6.0.3"`, 1), []string{"tools"}},
		{"a development group's package", strings.Replace(before, `"0.9.0"`, `"0.9.1"`, 1), []string{"tools"}},
		{"a removed member", strings.Replace(before, tools, "", 1), []string{"tools"}},
		{"the other member's package", strings.Replace(before, `"2.32.0"`, `"2.32.1"`, 1), []string{""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newImpactProject(t)
			p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n"+
				"[components.tools]\npath = \"tools\"\nmodes = [\"contract\"]\n")
			p.write("tools/pytest.ini", "[pytest]\n")
			p.drop()
			p.write("uv.lock", before)
			p.write("tools/pyproject.toml", "")
			p.write("tools/uv.lock", "")
			p.write("tools/tests/test_t.py", "")
			p.commit()
			p.record("HEAD", recordsTools)
			p.write("uv.lock", test.after)
			p.commit()
			changes, err := Changes(p.root, "HEAD~1")
			if err != nil {
				t.Fatal(err)
			}
			p.collection()
			_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{"", "tools"} {
				if units := selection.Parts[part].Units; (units == nil) != slices.Contains(test.whole, part) {
					t.Errorf("why %q: part %q runs %#v", selection.Why, part, units)
				}
			}
		})
	}
}

// reachingComponents is a workspace of integration suites, components of their own that hold
// their upstreams as gitlinks and run one another's files: a component nested in another, two at
// one path, and components that declare the files they read beyond their own.
func reachingComponents(t *testing.T) *impactProject {
	t.Helper()
	p := newImpactProject(t)
	component := func(name, path string, more ...string) string {
		return "[components." + name + "]\npath = \"" + path + "\"\n" + strings.Join(more, "\n") + "\n"
	}
	drivers := `reads = ["integration/search-intents/*.py", "integration/search-intents/uv.lock", "integration/search-intents/drivers/bridge/**"]`
	clients := `reads = ["integration/standing-consent/*.py", "integration/standing-consent/bridge/**"]`
	p.write(".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"contract\"]\n"+
		component("a", "integration/a")+component("b", "integration/a/b")+
		component("twin", "integration/twin/pytest.ini")+component("twin-browser", "integration/twin/package.json")+
		component("profile-journal", "integration/profile-journal")+
		component("resume-browser", "integration/resume-browser", `reads = ["integration/profile-journal/**"]`)+
		component("search-intents", "integration/search-intents")+
		component("search-intents-gui", "integration/search-intents/drivers/gui", drivers)+
		component("search-intents-tui", "integration/search-intents/drivers/tui", drivers)+
		component("customer-identity", "integration/customer-identity/pytest.ini", `modes = ["heavy", "e2e"]`, `reads = ["integration/customer-identity/**"]`)+
		component("customer-identity-browser", "integration/customer-identity/package.json")+
		component("application-read", "integration/application-read",
			`reads = ["integration/application-read/**", "integration/customer-identity/provision_postgres.py"]`)+
		component("standing-consent", "integration/standing-consent")+
		component("standing-consent-gui", "integration/standing-consent/gui", `modes = ["heavy", "host"]`, clients)+
		component("standing-consent-tui", "integration/standing-consent/tui", `modes = ["heavy", "e2e"]`, clients))
	p.drop()
	for _, python := range []string{"a", "a/b", "twin", "search-intents", "customer-identity", "application-read", "standing-consent"} {
		p.write("integration/"+python+"/pyproject.toml", "")
		p.write("integration/"+python+"/pytest.ini", "[pytest]\n")
		p.write("integration/"+python+"/uv.lock", uvLock(nil, "suite=. 0.1.0 pyyaml", "pyyaml 6.0.2"))
		p.write("integration/"+python+"/test_suite.py", "")
	}
	for _, node := range []string{"twin", "profile-journal", "resume-browser", "customer-identity"} {
		p.write("integration/"+node+"/package.json", "{}")
		p.write("integration/"+node+"/package-lock.json", "{}")
		p.write("integration/"+node+"/run.test.cjs", "")
	}
	for dart, pubspec := range map[string]string{"search-intents/drivers/gui": flutterPubspec, "search-intents/drivers/tui": dartPubspec,
		"standing-consent/gui": flutterPubspec, "standing-consent/tui": dartPubspec} {
		p.write("integration/"+dart+"/pubspec.yaml", pubspec)
		p.write("integration/"+dart+"/pubspec.lock", "")
		p.write("integration/"+dart+"/test/driver_test.dart", "")
	}
	p.write("integration/profile-journal/static_host.cjs", "")
	p.write("integration/search-intents/bridge.py", "")
	p.write("integration/customer-identity/browser_trust.spec.cjs", "")
	p.write("integration/customer-identity/provision_postgres.py", "")
	p.write("integration/customer-identity/stage_gui.py", "")
	p.write("integration/standing-consent/bridge.py", "")
	p.write("integration/standing-consent/bridge/lib/stdio_bridge.dart", "")
	p.commit()
	for _, held := range []string{"integration/a/.sources/dep", "integration/a/b/.sources/dep", "integration/twin/.sources/dep", "vendor/dep"} {
		p.gitlink(held, "1111111111111111111111111111111111111111")
	}
	p.commit()
	return p
}

// gitlink points the gitlink at path, a directory of the worktree, to commit, adding it where
// the index holds none.
func (p *impactProject) gitlink(path, commit string) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Join(p.root, path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	p.git("update-index", "--add", "--cacheinfo", "160000,"+commit+","+path)
}

// isSubset says whether every one of these is among those.
func isSubset(these, those []string) bool {
	return !slices.ContainsFunc(these, func(one string) bool { return !slices.Contains(those, one) })
}

// A component's reach runs it whole: a gitlink but the Infra pin, moved, added or removed, every
// part at or beneath the deepest part holding it but the project itself; a change a component
// declares it reads, that component. Neither is global, and what else the change reaches it still
// reaches: a lock's change its components, a file its owner, a path no rule claims every part.
func TestAComponentsReachRunsItWhole(t *testing.T) {
	moved := func(path string) func(*impactProject) {
		return func(p *impactProject) { p.gitlink(path, "2222222222222222222222222222222222222222") }
	}
	changed := func(paths ...string) func(*impactProject) {
		return func(p *impactProject) {
			for _, path := range paths {
				p.write(path, "changed = True\n")
			}
		}
	}
	for _, test := range []struct {
		name   string
		change func(*impactProject)
		whole  []string
		// only says the change reaches no other part; global names the path whose change reaches
		// every test.
		only   bool
		global string
	}{
		{"1 a component's gitlink moved", moved("integration/a/.sources/dep"), []string{"a", "b"}, true, ""},
		{"2 a gitlink of a component nested in another", moved("integration/a/b/.sources/dep"), []string{"b"}, true, ""},
		{"3 a gitlink added", func(p *impactProject) {
			p.gitlink("integration/a/.sources/new", "3333333333333333333333333333333333333333")
			p.write(".gitmodules", "[submodule \"new\"]\n")
		}, []string{"a", "b"}, false, ""},
		{"3 a gitlink removed", func(p *impactProject) { p.git("rm", "-q", "--cached", "integration/a/.sources/dep") }, []string{"a", "b"}, true, ""},
		{"4 a gitlink moved and its holder's lock", func(p *impactProject) {
			moved("integration/a/.sources/dep")(p)
			p.write("integration/a/uv.lock", uvLock(nil, "suite=. 0.1.0 pyyaml", "pyyaml 6.0.3"))
		}, []string{"a", "b"}, true, ""},
		{"5 a gitlink the project holds", moved("vendor/dep"), nil, false, "vendor/dep"},
		{"6 a file another component reads", changed("integration/profile-journal/static_host.cjs"), []string{"profile-journal", "resume-browser"}, false, ""},
		{"7 a Python input the drivers read", changed("integration/search-intents/bridge.py"), []string{"search-intents-gui", "search-intents-tui"}, false, ""},
		{"8 a lock the drivers read", changed("integration/search-intents/uv.lock"), []string{"search-intents", "search-intents-gui", "search-intents-tui"}, false, ""},
		{"9 a file the suite reads of its own", changed("integration/customer-identity/browser_trust.spec.cjs"), []string{"customer-identity", "customer-identity-browser"}, false, ""},
		{"10 a gitlink under two components at one path", moved("integration/twin/.sources/dep"), []string{"twin", "twin-browser"}, true, ""},
		{"11 a file of a component reading itself", changed("integration/customer-identity/stage_gui.py"), []string{"customer-identity"}, false, ""},
		{"12 a file a suite shares", changed("integration/customer-identity/provision_postgres.py"), []string{"customer-identity", "application-read"}, false, ""},
		{"13 the shared bridge the clients run", changed("integration/standing-consent/bridge/lib/stdio_bridge.dart"), []string{"standing-consent-gui", "standing-consent-tui"}, false, ""},
		{"13 the Python bridge the clients launch", changed("integration/standing-consent/bridge.py"), []string{"standing-consent-gui", "standing-consent-tui"}, false, ""},
	} {
		// A map, holding the suites or none, selects no less.
		for _, mapped := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, mapped %v", test.name, mapped), func(t *testing.T) {
				p := reachingComponents(t)
				if mapped {
					p.record("HEAD", recordsSuites)
				}
				test.change(p)
				p.commit()
				changes, err := Changes(p.root, "HEAD~1")
				if err != nil {
					t.Fatal(err)
				}
				p.collection()
				_, selection, err := p.registry.Select(p.root, "HEAD~1", changes, p.maps, "", nil)
				if err != nil {
					t.Fatal(err)
				}
				if global := strings.TrimPrefix(selection.Why, "global: "); global != test.global && (test.global != "" || global != selection.Why) {
					t.Errorf("why %q, want global %q", selection.Why, test.global)
				}
				// A part runs whole where its units are nil, some where they are some, and none
				// where they are none.
				var whole, some []string
				for component, chosen := range selection.Parts {
					if chosen.Units == nil {
						whole = append(whole, component)
					} else if len(chosen.Units) > 0 {
						some = append(some, component)
					}
				}
				slices.Sort(whole)
				if test.only && (!slices.Equal(whole, slices.Sorted(slices.Values(test.whole))) || len(some) > 0) || !isSubset(test.whole, whole) {
					t.Errorf("parts run whole %q and in part %q, want whole %q (only %v)", whole, some, test.whole, test.only)
				}
				plan, err := p.registry.Plan(p.root, p.engine(), "hosted", "linux")
				if err != nil {
					t.Fatal(err)
				}
				if err := p.registry.Scope(p.root, plan, Run{Trigger: "candidate", Base: "HEAD~1"}); err != nil {
					t.Fatal(err)
				}
				for _, component := range test.whole {
					if !slices.ContainsFunc(plan.Lanes, func(lane Planned) bool { return lane.Component == component && len(lane.Tests) > 0 }) {
						t.Errorf("a candidate runs no test lane of %q: %v", component, laneIDs(plan))
					}
				}
			})
		}
	}
}

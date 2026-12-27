package project

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var update = flag.Bool("update", false, "rewrite the golden plans and renders")

// A lane running these tests may bound its own executors; their plans are told none unless a
// test says.
func TestMain(m *testing.M) {
	os.Unsetenv("KEROACK_EXECUTORS")
	// Fixtures under the temporary directory are planned from disk, so it must lie outside every checkout.
	if files, err := trackedFiles(os.TempDir()); files != nil || err != nil {
		fmt.Fprintf(os.Stderr, "TMPDIR %s lies inside a Git checkout or cannot be placed (%v): run with TMPDIR unset or /tmp\n", os.TempDir(), err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

// The Infra checkout that plans every fixture, none of them its own.
const infraRoot = "../../.."

const registryPath = infraRoot + "/scaffold/templates/registry.toml"

const fixtureModes = `modes = ["contract", "heavy", "host", "e2e", "billable", "quarantine"]` + "\n"

func loadRegistry(t *testing.T) *Registry {
	t.Helper()
	registry, err := LoadRegistry(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func TestTheQualityLaneProvisionsWhatItsHooksRun(t *testing.T) {
	infra, _ := filepath.Abs("testdata/infra")
	flutter := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.server]", `path = "Cargo.toml"`),
		"pubspec.yaml":          flutterPubspec, "Cargo.toml": "[workspace]\n",
	})
	for _, test := range []struct{ name, root, formatter string }{
		{"infra", infra, "go"}, {"flutter", flutter, "rust"},
	} {
		t.Run(test.name, func(t *testing.T) {
			quality := lane(planned(t, test.root), "quality")
			if !slices.Contains(quality.Capabilities, test.formatter) || slices.Contains(quality.Capabilities, "gitleaks") {
				t.Errorf("quality provisions %v, want %s and no gitleaks", quality.Capabilities, test.formatter)
			}
		})
	}
}

func TestTheQualityLaneRunsTheHooksAlone(t *testing.T) {
	markers, _ := filepath.Glob("testdata/*/.keroack/project.toml")
	for _, marker := range markers {
		root, _ := filepath.Abs(filepath.Dir(filepath.Dir(marker)))
		t.Run(filepath.Base(root), func(t *testing.T) {
			plan := planned(t, root)
			if quality := lane(plan, "quality"); len(quality.Tests) != 0 || quality.Confine != nil {
				t.Errorf("quality runs tests %v with confinement %+v", quality.Tests, quality.Confine)
			}
			for _, mode := range plan.Lanes {
				if mode.Component != "" || mode.Mode == "light" {
					continue
				}
				light := slices.IndexFunc(plan.Lanes, func(candidate Planned) bool {
					return candidate.Component == "" && candidate.Mode == "light" && len(candidate.Tests) > 0 && candidate.Platform == mode.Platform
				})
				if light < 0 || slices.ContainsFunc(mode.Capabilities, func(tool string) bool { return !slices.Contains(plan.Lanes[light].Capabilities, tool) }) {
					t.Errorf("%s provisions %v beyond its own light lane", mode.ID, mode.Capabilities)
				}
			}
		})
	}
}

// Each fixture's hosted plan, every lane planned, is its golden file: the contract the
// workflow, setup and coordinators read.
func TestPlansMatchTheirGoldenFiles(t *testing.T) {
	registry := loadRegistry(t)
	markers, _ := filepath.Glob("testdata/*/.keroack/project.toml")
	if len(markers) == 0 {
		t.Fatal("no fixtures")
	}
	for _, marker := range markers {
		dir := filepath.Dir(filepath.Dir(marker))
		t.Run(filepath.Base(dir), func(t *testing.T) {
			root, _ := filepath.Abs(dir)
			plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.MarshalIndent(plan, "", "  ")
			got = append(bytes.ReplaceAll(got, []byte(root), []byte("<root>")), '\n')
			golden := dir + ".json"
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// Values, not bytes: the formatters own the files' layout.
			var have, want any
			_ = json.Unmarshal(got, &have)
			if err := json.Unmarshal(must(os.ReadFile(golden)), &want); err != nil || !reflect.DeepEqual(have, want) {
				t.Fatalf("%s differs from the plan; rerun with -update and review the diff\n%s", golden, got)
			}
		})
	}
}

// A plan says whether any of its parts records an impact map, which only a recording part's
// toolchain does: a coordinator keeps a landed tip's map current only where one is recorded.
func TestAPlanSaysWhetherItsPartsRecordImpact(t *testing.T) {
	registry := loadRegistry(t)
	for fixture, records := range map[string]bool{"python-library": true, "rust-workspace": false} {
		root, _ := filepath.Abs("testdata/" + fixture)
		plan, err := registry.Plan(root, infraRoot, "act", "linux")
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		_ = json.Unmarshal(must(json.Marshal(plan)), &fields)
		if fields["schema"] != 11.0 || fields["records_impact"] != records {
			t.Errorf("%s: schema %v, records_impact %v, want 11 and %v", fixture, fields["schema"], fields["records_impact"], records)
		}
	}
}

// A registry that names a coordinator's commands names its job ones too, which every lane's job
// runs by: one missing or empty is refused, so no plan names an empty command.
func TestARegistrysCommandsNameItsJobs(t *testing.T) {
	data, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	registry := string(data)
	for _, key := range []string{"job", "own-job"} {
		line := regexp.MustCompile(`(?m)^` + key + ` = ".*\{job\}.*"\n`).FindString(registry)
		if line == "" {
			t.Fatalf("the registry holds no %s", key)
		}
		for _, changed := range []string{"", key + " = \"\"\n"} {
			if _, err := ReadRegistry(strings.NewReader(strings.Replace(registry, line, changed, 1))); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("%q in place of %q: %v", changed, line, err)
			}
		}
	}
}

// A coordinator runs what the plan names: the fix, each lane through act as CI runs it, given
// test files and local CI, each by the pinned Infra's path; Infra's own checkout, whose workflow
// has no lane jobs, runs its lanes on this host, its own copies and its gate.
func TestThePlanNamesWhatACoordinatorRuns(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs("testdata/infra")
	planned := func(infra string) *Plan {
		t.Helper()
		plan, err := registry.Plan(root, infra, "host", "linux")
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	consumer, own := planned(infraRoot), planned(root)
	commands := func(plan *Plan) map[string]any {
		var named map[string]any
		_ = json.Unmarshal(must(json.Marshal(plan.Commands)), &named)
		return named
	}
	act := "act config --root . --write > /dev/null && git act --json workflow_dispatch -W .github/workflows/"
	// The candidate's local CI gates it and, run without a base, records its map: neither a
	// native gate nor an impact command remains.
	// A consumer's first refuse a pinned Infra other than its gitlink's.
	pinned := "git diff --quiet --ignore-submodules=none -- third_party/keroack/infra || { echo 'error: the pinned Infra differs from its gitlink' >&2; exit 1; }; "
	// Local CI runs too by job, each workflow job's lanes as act runs that job's needs and matrix.
	consumerAct := pinned + "bash third_party/keroack/infra/provision/packages.sh " + act
	want := map[string]any{"fix": "uv run --locked pre-commit run --all-files",
		"test": pinned + "bash third_party/keroack/infra/provision/packages.sh project test --root . --",
		"ci":   consumerAct + "quality.yaml",
		"jobs": map[string]any{"lane": consumerAct + "quality.yaml --job lane", "host-lane": consumerAct + "quality.yaml --job host-lane"}}
	if got := commands(consumer); !reflect.DeepEqual(got, want) {
		t.Errorf("a consumer's commands: %v", got)
	}
	// Infra's own checkout runs its own copies, and its workflow's gate as a candidate's.
	ownAct := "bash provision/packages.sh " + act + "quality.yaml"
	want = map[string]any{"fix": want["fix"], "test": "bash provision/packages.sh project test --root . --", "ci": ownAct + " --job quality",
		"jobs": map[string]any{"lane": ownAct + " --job lane", "host-lane": ownAct + " --job host-lane"}}
	if got := commands(own); !reflect.DeepEqual(got, want) {
		t.Errorf("Infra's own commands: %v", got)
	}
	// A plan without host lanes has the container job's command alone.
	if plan, err := componentProject(t, "modes = []\n", map[string]string{}); err != nil || !reflect.DeepEqual(commands(plan)["jobs"], map[string]any{"lane": consumerAct + "quality.yaml --job lane"}) {
		t.Errorf("a plan without host lanes runs its jobs %v, %v", commands(plan)["jobs"], err)
	}
	if len(consumer.Lanes) == 0 || len(own.Lanes) != len(consumer.Lanes) {
		t.Fatalf("lanes: %d, %d", len(consumer.Lanes), len(own.Lanes))
	}
	// Every lane runs through act: a consumer's as its stub's lane job, Infra's as its workflow's.
	for index, lane := range consumer.Lanes {
		if lane.Run != pinned+"bash third_party/keroack/infra/provision/packages.sh act config --root . --write > /dev/null && git act --json workflow_dispatch -W .github/workflows/quality.yaml --job "+lane.Job+" --matrix id:"+lane.ID+" --env KEROACK_LANE="+lane.ID ||
			own.Lanes[index].Run != "bash provision/packages.sh act config --root . --write > /dev/null && git act --json workflow_dispatch -W .github/workflows/quality.yaml --job "+lane.Job+" --matrix id:"+lane.ID+" --env KEROACK_LANE="+lane.ID {
			t.Errorf("lane %s runs %q, in Infra %q", lane.ID, lane.Run, own.Lanes[index].Run)
		}
	}
}

// A toolchain that records impact runs a selection's test files in every test command a candidate
// runs, by its {selected}, so a registry whose command would run the whole part fails to load.
func TestARecordingToolchainSelectsInEveryCandidateTestCommand(t *testing.T) {
	const registry = "[env.linux]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\n" +
		"[[modes]]\nname = \"contract\"\nlabel = \"Contract tests\"\ntriggers = [\"candidate\"]\n" +
		"[[modes]]\nname = \"heavy\"\nlabel = \"Heavy tests\"\ntriggers = [\"landing\"]\n" +
		"[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ncommands = [\"true\"]\n" +
		"[toolchains.demo]\nmode-check = \"true\"\nmarkers = [{ file = \"demo\" }]\n" +
		"[toolchains.demo.tests]\ntests = [\"t\"]\ncode = [\"c\"]\nrun = \"true\"\nrecords-impact = true\n" +
		"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Demo\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ntests = [\"run {selected}\"]\n" +
		"[toolchains.demo.modes.contract]\nfind = \"x\"\ntimeout = 1\ntests = [\"run -m contract {selected}\"]\n" +
		"[toolchains.demo.modes.heavy]\nfind = \"x\"\ntimeout = 1\ntests = [\"run -m heavy\"]\n"
	if _, err := ReadRegistry(strings.NewReader(registry)); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ old, new string }{
		"a lane":           {`tests = ["run {selected}"]`, `tests = ["run"]`},
		"a candidate mode": {`"run -m contract {selected}"`, `"run -m contract"`},
	} {
		_, err := ReadRegistry(strings.NewReader(strings.Replace(registry, test.old, test.new, 1)))
		if err == nil || !strings.Contains(err.Error(), "demo records impact, so each test command a candidate runs selects by its {selected}") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A coordinator that classes a change's paths itself reads every part's globs from the root.
func TestThePlanGivesATestFirstCheckItsGlobsFromTheRoot(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs("testdata/python-components")
	plan, err := registry.Plan(root, infraRoot, "host", "linux")
	if err != nil {
		t.Fatal(err)
	}
	want := &TestFirst{
		Tests: []string{"packages/client/test/**/*_test.dart", "contracts/test_*.py", "contracts/tests/**/test_*.py", "contracts/integration/**/test_*.py",
			"tooling/**/*.test.js", "tooling/**/*.test.mjs", "tooling/**/*.test.cjs", "tests/**/test_*.py", "integration/**/test_*.py"},
		Code: []string{"packages/client/**/*.dart", "contracts/**/*.py", "tooling/**/*.js", "tooling/**/*.mjs",
			"tooling/**/*.cjs", "**/*.py"},
	}
	if !reflect.DeepEqual(plan.TestFirst, want) {
		t.Errorf("%+v", plan.TestFirst)
	}
}

// act runs Linux jobs one at a time; the rest is deferred.
func TestExecutionScopesDeferWhatTheyCannotRun(t *testing.T) {
	registry := loadRegistry(t)
	for _, test := range []struct {
		fixture, execution, host string
		deferred                 []string
	}{
		{"flutter-components", "act", "linux", []string{"build-macos", "build-windows"}},
		{"flutter-components", "act", "macos", []string{"build-macos", "build-windows"}},
		{"flutter-components", "host", "linux", []string{"build-macos", "build-windows"}},
		{"flutter-components", "host", "macos", []string{"build-linux", "build-windows"}},
		{"flutter-components", "host", "windows", []string{"build-linux", "build-macos"}},
		{"flutter-web", "host", "windows", []string{"test-flutter-light-web-shard-1"}},
		{"dart-tui", "host", "macos", []string{
			"verify-linux", "verify-windows", "test-heavy-linux", "test-heavy-windows", "test-host-linux", "test-billable-linux",
		}},
		{"python-service", "host", "windows", []string{}},
	} {
		root, _ := filepath.Abs(filepath.Join("testdata", test.fixture))
		plan, err := registry.Plan(root, infraRoot, test.execution, test.host)
		if err != nil {
			t.Fatal(err)
		}
		want := len(plan.Lanes)
		if test.execution == "act" {
			want = 1
		}
		if !slices.Equal(plan.Deferred, test.deferred) || plan.MaxParallel != want || plan.ExpectedLanes != len(plan.Lanes) {
			t.Errorf("%s %s on %s: deferred %v, %d at once", test.fixture, test.execution, test.host, plan.Deferred, plan.MaxParallel)
		}
		// act runs Linux jobs alone, so another platform's lanes wait for a hosted run; this host
		// runs its own platform's too, natively, as its run says.
		for _, lane := range plan.Lanes {
			if lane.host != "linux" && (test.execution == "act" || lane.host != test.host) {
				t.Errorf("%s %s on %s runs %s, a %s lane", test.fixture, test.execution, test.host, lane.ID, lane.host)
			}
			native := strings.HasSuffix(lane.Run, "bash third_party/keroack/infra/provision/packages.sh project run --root . --lane "+lane.ID)
			if native != (lane.host != "linux") || !native && !strings.Contains(lane.Run, "git act") {
				t.Errorf("%s %s on %s runs %s by %q", test.fixture, test.execution, test.host, lane.ID, lane.Run)
			}
		}
	}
}

// A Go project's declared heavy and host modes add their lanes, even outside a Git checkout.
// A host test's lane runs where its mode places it: on the runner its mode names, which act maps
// to this machine rather than a job container.
func TestAGoProjectsHeavyAndHostTestsAddTheirLanes(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo-go\"\nname = \"demo-go\"\nmodes = [\"heavy\", \"host\"]\n",
		"go.mod":                "module example.com/demo\n\ngo 1.27\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, lane := range plan.Lanes {
		ids = append(ids, lane.ID)
	}
	if !slices.Equal(ids, []string{"quality-go", "quality", "test-go-heavy", "test-go-host"}) {
		t.Fatalf("lanes %v", ids)
	}
	if heavy := lane(plan, "test-go-heavy"); heavy.Runner != "ubuntu-24.04" || heavy.Placement != "" || heavy.Job != "lane" ||
		!strings.Contains(heavy.Run, " --job lane --matrix id:test-go-heavy ") {
		t.Errorf("the heavy lane runs in a job container: %+v", heavy)
	}
	if host := lane(plan, "test-go-host"); host.Runner != "keroack-host" || host.Placement != "self-hosted" ||
		!slices.Equal(host.Triggers, []string{"candidate", "landing", "weekly", "release"}) || !host.Blocking ||
		host.Job != "host-lane" || !strings.Contains(host.Run, " --job host-lane --matrix id:test-go-host ") {
		t.Errorf("the host lane runs elsewhere than on this machine: %+v", host)
	}
	// Infra's own checkout runs its host lanes in its own workflow's host-lane job.
	own, err := registry.Plan(root, root, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if host := lane(own, "test-go-host"); !strings.Contains(host.Run, " -W .github/workflows/quality.yaml --job host-lane --matrix id:test-go-host ") {
		t.Errorf("Infra's own host lane runs %q", host.Run)
	}
}

// trackedProject writes files into a new Git repository, which tracks them.
func trackedProject(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	return root
}

// plannedModes are a plan's lanes beyond light, by id, each with the modes its runner is told the
// part declares.
func plannedModes(t *testing.T, root string) (map[string]string, []string) {
	t.Helper()
	plan, err := loadRegistry(t).Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatalf("the plan refuses the project: %v", err)
	}
	declared, moded := map[string]string{}, []string{}
	for _, lane := range plan.Lanes {
		if modes, ok := lane.Env["KEROACK_TEST_MODES"]; ok {
			declared[lane.ID] = modes
		}
		if lane.Mode != "light" {
			moded = append(moded, lane.ID)
		}
	}
	return declared, moded
}

// A part declaring no modes runs its light tests alone.
func TestAPartDeclaringNoModesPlansNoModeLanes(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(), "go.mod": "module demo\n",
		"demo_test.go": "package demo\nfunc TestLight(t *testing.T) {}\n",
	})
	declared, moded := plannedModes(t, root)
	if len(moded) != 0 || !maps.Equal(declared, map[string]string{"quality-go": "light"}) {
		t.Errorf("mode lanes %v, told %v, want light alone", moded, declared)
	}
}

// A part's declared modes are exactly its mode lanes, and its test lanes tell their runners
// them, light among them; an empty or absent declaration plans none.
func TestAPartsDeclaredModesAreItsModeLanes(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"heavy\"]\n" +
			"[components.engine]\npath = \"go.mod\"\n" +
			"[components.contracts]\npath = \"contracts\"\nmodes = []\n",
		"pytest.ini": "[pytest]\n", "contracts/pytest.ini": "[pytest]\n", "contracts/pyproject.toml": "",
		"contracts/uv.lock":         "",
		"contracts/tests/test_c.py": "def test_c():\n    pass\n",
		"go.mod":                    "module example.com/demo\n\ngo 1.27\n",
		"tests/test_a.py":           "import pytest\n\n@pytest.mark.heavy\ndef test_a():\n    pass\n",
	})
	declared, moded := plannedModes(t, root)
	if want := []string{"test-python-heavy"}; !slices.Equal(moded, want) {
		t.Errorf("mode lanes %v, want %v", moded, want)
	}
	if want := map[string]string{"quality-python": "light heavy", "test-python-heavy": "light heavy", "quality-contracts": "light", "quality-engine": "light"}; !maps.Equal(declared, want) {
		t.Errorf("lanes tell their runners %v, want %v", declared, want)
	}
}

// A part declares each mode once, and only one its toolchain defines beyond light.
func TestAPartDeclaresOnlyModesItsToolchainDefines(t *testing.T) {
	for _, declaration := range []string{`modes = ["light"]`, `modes = ["smoke"]`, `modes = ["heavy", "heavy"]`} {
		for _, component := range []bool{false, true} {
			files := map[string]string{"pytest.ini": "[pytest]\n"}
			marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"
			if component {
				marker, files["go.mod"] = marker+"[components.engine]\npath = \"go.mod\"\n", "module demo\n"
			}
			files[".keroack/project.toml"] = marker + declaration + "\n"
			if _, err := loadRegistry(t).ReadMarker(trackedProject(t, files)); err == nil || !strings.Contains(err.Error(), "its toolchain does not define") {
				t.Errorf("%s (component %v): %v", declaration, component, err)
			}
		}
	}
	root := trackedProject(t, map[string]string{".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" +
		"[components.repository]\npath = \".gitleaks.toml\"\nmodes = [\"heavy\"]\n", ".gitleaks.toml": ""})
	if _, err := loadRegistry(t).ReadMarker(root); err == nil || !strings.Contains(err.Error(), "its toolchain does not define") {
		t.Errorf("a toolchain without modes declares heavy: %v", err)
	}
}

// Every toolchain's part can declare exactly its heavy tests' mode.
func TestEveryToolchainsPartDeclaresItsModes(t *testing.T) {
	registry := loadRegistry(t)
	for name, toolchain := range registry.Toolchains {
		if len(toolchain.Modes) == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			files := map[string]string{".keroack/project.toml": marker(`modes = ["heavy"]`)}
			maps.Copy(files, markedBy[name])
			if len(toolchain.Layers) == 0 {
				files = map[string]string{".keroack/project.toml": marker("[components.part]", `path = "part"`, `modes = ["heavy"]`)}
				for _, required := range toolchain.Requires {
					files["part/"+required] = ""
				}
				for file, text := range markedBy[name] {
					files["part/"+file] = text
				}
			}
			plan, err := registry.Plan(trackedProject(t, files), infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatalf("a part of %s cannot declare heavy: %v", name, err)
			}
			moded := 0
			for _, lane := range plan.Lanes {
				if len(lane.Tests) > 0 && lane.Env["KEROACK_TEST_SCOPE"] != lane.Scope {
					t.Errorf("%s tells its runner scope %q, want %q", lane.ID, lane.Env["KEROACK_TEST_SCOPE"], lane.Scope)
				}
				if lane.Mode == "light" {
					continue
				}
				moded++
				if lane.Mode != "heavy" || lane.Env["KEROACK_TEST_MODES"] != "light heavy" {
					t.Errorf("a heavy-only part plans %s with modes %q", lane.ID, lane.Env["KEROACK_TEST_MODES"])
				}
			}
			if moded == 0 {
				t.Error("a heavy-only part plans no heavy lane")
			}
		})
	}
}

func TestAStarterDeclaresOnlyItsToolchainsModes(t *testing.T) {
	text := string(must(os.ReadFile(registryPath)))
	for _, modes := range []string{`["light"]`, `["smoke"]`, `["heavy", "heavy"]`} {
		changed := strings.Replace(text, "[starters.dart-tui]\n", "[starters.dart-tui]\nmodes = "+modes+"\n", 1)
		changed = strings.Replace(changed, "modes = [\"heavy\"]\n", "", 1)
		if _, err := ReadRegistry(strings.NewReader(changed)); err == nil || !strings.Contains(err.Error(), "its toolchain does not define") {
			t.Errorf("a starter declaring %s must name its toolchain's modes once each: %v", modes, err)
		}
	}
}

func TestPlanningDoesNotInspectTrackedTestsForModes(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.part]", `path = "tests/part"`, `modes = ["heavy"]`),
		"pytest.ini":            "[pytest]\n", "tests/part/pyproject.toml": pytestProject, "tests/part/uv.lock": "",
		"tests/part/tests/test_heavy.py": "@pytest.mark.heavy\ndef test_x(): pass\n",
	})
	registry := loadRegistry(t)
	before, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	file := "tests/test_later.py"
	if err := os.WriteFile(filepath.Join(root, file), []byte("@pytest.mark.heavy\ndef test_x(): pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "add", file).CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	after, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatalf("planning inspected a test's mode declaration: %v", err)
	}
	for _, id := range []string{"quality-python", "quality-part"} {
		proof, _ := registryFields(t, *lane(before, id))["mode_check"].(string)
		next, _ := registryFields(t, *lane(after, id))["mode_check"].(string)
		if proof == "" || proof != next {
			t.Errorf("%s proof depends on tracked source text: %q -> %q", id, proof, next)
		}
	}
}

func TestAPlanRefusesTestsWithoutATestingEntry(t *testing.T) {
	for _, test := range []struct {
		name, platform, execution, host string
		holdsTests, refused             bool
	}{
		{"unsupported platform with tests", "web", "hosted", "linux", true, true},
		{"unsupported platform without tests", "web", "hosted", "linux", false, false},
		{"testing target", "linux", "hosted", "linux", true, false},
		{"testing target on its host", "linux", "host", "linux", true, false},
		{"testing target on another host", "linux", "host", "macos", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := map[string]string{
				".keroack/project.toml": marker(),
				"pubspec.yaml":          dartPubspec + "platforms:\n  " + test.platform + ":\n",
			}
			if test.holdsTests {
				files["test/x_test.dart"] = "void main() {}\n"
			}
			_, err := loadRegistry(t).Plan(trackedProject(t, files), infraRoot, test.execution, test.host)
			want := "root holds tests and no lane runs them: name a platform one of its testing targets builds for"
			if test.refused {
				if err == nil || err.Error() != want {
					t.Fatalf("plan error %v, want %q", err, want)
				}
			} else if err != nil {
				t.Fatalf("a part with no uncovered tests was refused: %v", err)
			}
		})
	}
}

func TestPlanningLeavesModeMembershipToTheRunner(t *testing.T) {
	for _, test := range []struct {
		name, toolchain, file, text, mode string
		declared                          []string
	}{
		{name: "go", toolchain: "go", file: "demo_test.go", text: "func TestHeavyX(t *testing.T) {}", mode: "heavy"},
		{name: "python", toolchain: "python", file: "tests/test_demo.py", text: "@pytest.mark.heavy\ndef test_x(): pass", mode: "heavy"},
		{name: "python string", toolchain: "python", file: "tests/test_demo.py", text: "\"\"\"@pytest.mark.heavy\"\"\"\ndef test_x(): pass", mode: "heavy"},
		{name: "rust unit", toolchain: "rust", file: "src/lib.rs", text: "#[ignore]\nfn host_x() {}", mode: "host", declared: []string{"heavy"}},
		{name: "dart", toolchain: "dart", file: "test/demo_test.dart", text: "@Tags(['heavy'])\nlibrary;", mode: "heavy"},
		{name: "flutter", toolchain: "flutter", file: "test/demo_test.dart", text: "@Tags(['heavy'])\nlibrary;", mode: "heavy"},
		{name: "node", toolchain: "node-tests", file: "demo.test.mjs", text: "test('heavy: x', () => {});", mode: "heavy"},
		{name: "node expression", toolchain: "node-tests", file: "demo.test.mjs", text: "test(name, () => {});", mode: "heavy", declared: []string{"contract", "host", "native", "e2e", "billable", "quarantine"}},
		{name: "cmake", toolchain: "cmake", file: "tests/CMakeLists.txt", text: "set_tests_properties(x PROPERTIES LABELS heavy)", mode: "heavy"},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry := loadRegistry(t)
			files := maps.Clone(markedBy[test.toolchain])
			files[test.file] = test.text
			prefix, part := "", "root"
			declaration := func(modes []string) string {
				if len(modes) == 0 {
					return ""
				}
				data, _ := json.Marshal(modes)
				return "modes = " + string(data)
			}
			markerText := func(modes []string) string { return marker(declaration(modes)) }
			if test.toolchain == "node-tests" {
				prefix, part = "part/", "part"
				nested := map[string]string{}
				for _, required := range registry.Toolchains[test.toolchain].Requires {
					nested[prefix+required] = ""
				}
				for file, text := range files {
					nested[prefix+file] = text
				}
				files = nested
				markerText = func(modes []string) string { return marker("[components.part]", `path = "part"`, declaration(modes)) }
			}
			initial := append([]string{}, test.declared...)
			files[".keroack/project.toml"] = markerText(initial)
			root := trackedProject(t, files)
			first, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatalf("planning inspected %s for mode membership: %v", prefix+test.file, err)
			}
			if err := os.WriteFile(filepath.Join(root, prefix+test.file), []byte("no test declarations here\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			second, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			carried := false
			for _, entry := range first.Lanes {
				if entry.Mode != "light" || len(entry.Tests) == 0 {
					continue
				}
				carried = true
				proof, _ := registryFields(t, entry)["mode_check"].(string)
				next, _ := registryFields(t, *lane(second, entry.ID))["mode_check"].(string)
				if proof == "" || proof != next || entry.Env["KEROACK_TEST_SCOPE"] != part {
					t.Errorf("%s does not leave membership to its scoped native proof: %q -> %q, %v", entry.ID, proof, next, entry.Env)
				}
			}
			if !carried {
				t.Fatal("no testing entry carries the native proof")
			}
		})
	}
}

// flutterProject writes a Flutter project selecting platforms, with the components the marker
// lines declare and the files given in the order named, which Git tracks. The fixture declares
// all Flutter modes unless its marker lines select them.
func flutterProject(t *testing.T, platforms, components string, files [][2]string) string {
	t.Helper()
	root := t.TempDir()
	marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" + components
	if meta, err := toml.Decode(marker, &Marker{}); err == nil && !meta.IsDefined("project", "modes") {
		marker = strings.Replace(marker, "[project]\n", "[project]\n"+fixtureModes, 1)
	}
	files = append(slices.Clone(files), [2]string{".keroack/project.toml", marker}, [2]string{"pubspec.yaml", flutterPubspec})
	for _, platform := range strings.Fields(platforms) {
		files = append(files, [2]string{platform + "/README", platform + "\n"})
	}
	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file[0])), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file[0]), []byte(file[1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	return root
}

var quotedWord = regexp.MustCompile(`'([^']*)'`)

// shared are the test files a Web entry's command names.
func shared(command string) []string {
	var files []string
	for _, match := range quotedWord.FindAllStringSubmatch(command, -1) {
		if strings.HasSuffix(match[1], "_test.dart") {
			files = append(files, match[1])
		}
	}
	return files
}

// selection is a Flutter command's package:test tag selection.
var selection = regexp.MustCompile(`--run-skipped --tags "[^"]*"`)

// A Web project's Chrome tests run in entries of their own beside the quality lane and each of its
// mode lanes but billable's, and beside each lane of its Flutter test components, on deterministic
// shares of each part's test files: every one of its test/'s, each in one share alone, at most the
// registry's files per entry, dealt round-robin in their sorted order. Each entry runs its lane's
// sync and mode, with its tag selection, where Chrome runs, and reports apart; the lanes run the
// VM's tests as they did, and the project's other components run no Chrome.
func TestAWebProjectsChromeTestsRunInSharesOfTheirOwn(t *testing.T) {
	registry := loadRegistry(t)
	modes := "@Tags(['contract', 'heavy', 'host', 'e2e', 'billable', 'quarantine'])\nlibrary;\n"
	files := [][2]string{{"test/zz/modes_test.dart", modes}, {"test/support/helper.dart", ""},
		{"integration_test/flow_test.dart", ""}, {"test/a b/c d_test.dart", ""}, {"test/a/c_test.dart", ""},
		{"test/notes_test.dart.txt", ""}, {"packages/tool/test/modes_test.dart", modes},
		{"packages/client/test/modes_test.dart", modes}, {"packages/ui_kit/test/a b/modes_test.dart", modes},
		{"packages/ui_kit/test/support/helper.dart", ""}}
	for number := 22; number > 0; number-- {
		files = append(files, [2]string{fmt.Sprintf("test/deep/n%02d/case_test.dart", number), ""})
	}
	for number := 12; number > 0; number-- {
		files = append(files, [2]string{fmt.Sprintf("packages/client/test/n%02d/case_test.dart", number), ""})
	}
	for part, pubspec := range map[string]string{"packages/client": flutterPubspec, "packages/tool": dartPubspec, "packages/ui_kit": flutterPubspec} {
		files = append(files, [2]string{part + "/pubspec.yaml", pubspec}, [2]string{part + "/pubspec.lock", "packages: {}\n"})
	}
	components := "[components.client]\npath = \"packages/client\"\n" + fixtureModes +
		"[components.kit]\npath = \"packages/ui_kit\"\n" + fixtureModes +
		"[components.tool]\npath = \"packages/tool\"\n" + fixtureModes
	// Each part's light lane, by the path its files lie under.
	parts := map[string]string{"-flutter": ".", "-client": "packages/client", "-kit": "packages/ui_kit"}
	discovered := map[string][]string{}
	for _, file := range files {
		for _, path := range parts {
			relative, under := strings.CutPrefix(file[0], strings.TrimPrefix(path+"/", "./"))
			if under && strings.HasPrefix(relative, "test/") && strings.HasSuffix(relative, "_test.dart") {
				discovered[path] = append(discovered[path], relative)
			}
		}
	}
	selected := flutterProject(t, "linux web", components, files)
	plan, err := registry.Plan(selected, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := registry.Plan(selected, infraRoot, "hosted", "linux")
	if !reflect.DeepEqual(plan, again) {
		t.Error("a second plan differs")
	}
	toolchain := registry.Toolchains["flutter"]
	quality, definition := lane(plan, "quality"), registry.quality(toolchain)
	if quality == nil || !slices.Equal(quality.Tests, recorded(registry, definition.Tests)) ||
		!slices.Equal(quality.Commands, slices.Concat(quality.Sync, definition.Commands)) || slices.Contains(quality.Capabilities, "chrome") {
		t.Fatalf("the quality lane changed: %+v", quality)
	}
	for _, id := range []string{"quality-client", "quality-kit"} {
		if vm := lane(plan, id); vm == nil || !slices.Equal(vm.Tests, recorded(registry, registry.Toolchains["flutter-tests"].Lane.Tests)) ||
			slices.Contains(vm.Capabilities, "chrome") {
			t.Fatalf("the %s lane changed: %+v", id, vm)
		}
	}
	reports, entries := map[string]bool{}, 0
	for scope, path := range parts {
		slices.Sort(discovered[path])
		for _, mode := range []string{"light", "contract", "heavy", "host", "e2e", "quarantine"} {
			id, held := "test"+scope+"-"+mode, discovered[path]
			if mode == "light" {
				id = "quality" + scope
			} else {
				// A mode's entries deal only the files holding its tests.
				held = slices.DeleteFunc(slices.Clone(held), func(file string) bool { return !strings.HasSuffix(file, "modes_test.dart") })
			}
			count := (len(held) + 11) / 12
			base := lane(plan, id)
			if base == nil {
				t.Fatalf("no %s", id)
			}
			var dealt []string
			for index := 1; index <= count; index++ {
				entry := lane(plan, fmt.Sprintf("test%s-%s-web-shard-%d", scope, mode, index))
				if entry == nil || len(entry.Tests) != 1 {
					t.Fatalf("test%s-%s-web-shard-%d: %+v", scope, mode, index, entry)
				}
				entries++
				command := entry.Tests[0]
				share := shared(command)
				for position := index - 1; position < len(held); position += count {
					dealt = append(dealt, held[position])
				}
				if !slices.Equal(share, dealt[len(dealt)-len(share):]) || len(share) == 0 || len(share) > 12 {
					t.Errorf("%s shares %q", entry.ID, share)
				}
				report := entry.Env["KEROACK_REPORT"]
				for _, flag := range []string{"CHROME_EXECUTABLE=chrome flutter test --platform chrome --no-pub", registry.Reports["dart"].Record,
					"--dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true", "--concurrency=1", "--fail-fast", "--reporter expanded",
					strings.Join(selection.FindAllString(base.Tests[0], -1), "")} {
					if !strings.Contains(command, flag) {
						t.Errorf("%s is missing %s: %s", entry.ID, flag, command)
					}
				}
				if strings.Contains(command, "--tags") != (mode != "light") {
					t.Errorf("%s selects tags as %s does not: %s", entry.ID, id, command)
				}
				if reports[path+report] {
					t.Errorf("%s reports where another entry does", entry.ID)
				}
				reports[path+report] = true
				if entry.Mode != base.Mode || entry.Timeout != base.Timeout || !slices.Equal(entry.Triggers, base.Triggers) ||
					entry.Blocking != base.Blocking || !reflect.DeepEqual(entry.Confine, base.Confine) ||
					!reflect.DeepEqual(unreported(entry.Env), unreported(base.Env)) || entry.Path != base.Path || entry.Component != base.Component ||
					entry.Platform != "web" || !slices.Equal(entry.Commands, base.Sync) || !slices.Equal(entry.Sync, base.Sync) ||
					entry.Runner != base.Runner ||
					!slices.Equal(entry.Capabilities, sorted(append(slices.Clone(base.Capabilities), "chrome"))) ||
					entry.Name != fmt.Sprintf("%s (Web %d/%d)", base.Name, index, count) {
					t.Errorf("%s differs from %s beyond Chrome: %+v", entry.ID, id, entry)
				}
			}
			if slices.Sort(dealt); !slices.Equal(dealt, held) || lane(plan, fmt.Sprintf("test%s-%s-web-shard-%d", scope, mode, count+1)) != nil {
				t.Errorf("%s's shares cover %q", id, dealt)
			}
		}
	}
	if entries != (3+2+1)+5*3 {
		t.Errorf("%d Web entries", entries)
	}
	for _, planned := range plan.Lanes {
		web := strings.Contains(planned.ID, "-web-")
		inChrome := slices.ContainsFunc(planned.Tests, func(test string) bool { return strings.Contains(test, "--platform chrome") })
		if web != inChrome || web && strings.Contains(planned.ID, "billable") {
			t.Errorf("%s runs %q", planned.ID, planned.Tests)
		}
		if planned.Component == "tool" && (web || slices.Contains(planned.Capabilities, "chrome")) {
			t.Errorf("the Dart component's %s runs Chrome", planned.ID)
		}
	}
	if billable := lane(plan, "test-flutter-billable"); billable == nil || !slices.Equal(billable.Tests, recorded(registry, []string{strings.ReplaceAll(toolchain.Modes["billable"].Tests[0], "{select}", toolchain.Modes["billable"].Select)})) {
		t.Errorf("the billable lane changed: %+v", billable)
	}
	for host, deferred := range map[string]bool{"linux": false, "macos": true} {
		scoped, err := registry.Plan(selected, infraRoot, "host", host)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(scoped.Deferred, "quality") || slices.Contains(scoped.Deferred, "quality-client") ||
			slices.Contains(scoped.Deferred, "test-flutter-light-web-shard-1") != deferred ||
			slices.Contains(scoped.Deferred, "test-flutter-heavy-web-shard-1") != deferred ||
			slices.Contains(scoped.Deferred, "test-kit-e2e-web-shard-1") != deferred {
			t.Errorf("on %s: deferred %v", host, scoped.Deferred)
		}
	}
	unselected, err := registry.Plan(flutterProject(t, "linux", components, files), infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	var ids, wanted []string
	for _, planned := range unselected.Lanes {
		ids = append(ids, planned.ID)
	}
	for _, planned := range plan.Lanes {
		if !strings.Contains(planned.ID, "-web-") && planned.ID != "build-web" {
			wanted = append(wanted, planned.ID)
		}
	}
	if !slices.Equal(ids, wanted) {
		t.Errorf("without the Web: %v, want %v", ids, wanted)
	}
}

// A share holds at most the registry's files per entry, and no share is empty: a project with no
// test file plans no Chrome entry, rather than one that would run the whole directory.
func TestWebSharesGrowWithTheTestFiles(t *testing.T) {
	registry := loadRegistry(t)
	for count, sizes := range map[int][]int{0: {}, 1: {1}, 12: {12}, 13: {7, 6}, 25: {9, 8, 8}} {
		var files [][2]string
		for number := range count {
			files = append(files, [2]string{fmt.Sprintf("test/case%02d_test.dart", number), ""})
		}
		plan, err := registry.Plan(flutterProject(t, "web", "", files), infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, planned := range plan.Lanes {
			if planned.Platform == "web" && planned.ID != "build-web" {
				got = append(got, len(shared(planned.Tests[0])))
			}
		}
		if !slices.Equal(got, sizes) {
			t.Errorf("%d files: shares of %v, want %v", count, got, sizes)
		}
	}
}

// A web share spells its files into its command, which later passes expand, so a test file whose
// name holds a placeholder they expand is refused at planning, never rewritten into a share that
// runs nothing. Any other brace name, {files} among them (expanded before the share joins the
// command), is planned as it is.
func TestAWebShareRefusesATestFileNamedWithAPlaceholderItsCommandExpands(t *testing.T) {
	registry := loadRegistry(t)
	for _, token := range []string{"root", "package", "reruns", "report", "selected", "select"} {
		name := "test/a_{" + token + "}_test.dart"
		_, err := registry.Plan(flutterProject(t, "web", "", [][2]string{{name, ""}}), infraRoot, "hosted", "linux")
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "placeholder") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"test/a_{files}_test.dart", "test/a_{id}_test.dart"} {
		plan, err := registry.Plan(flutterProject(t, "web", "", [][2]string{{name, ""}}), infraRoot, "hosted", "linux")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var shares [][]string
		for _, planned := range plan.Lanes {
			if planned.Platform == "web" && planned.ID != "build-web" {
				shares = append(shares, shared(planned.Tests[0]))
			}
		}
		if len(shares) == 0 || slices.ContainsFunc(shares, func(share []string) bool { return !slices.Equal(share, []string{name}) }) {
			t.Errorf("%s: shares %v", name, shares)
		}
	}
}

// componentProject writes a Python workspace with the components the marker lines declare and
// the files given, and plans it on Linux. The fixture declares all Python modes unless its
// marker lines select them.
func componentProject(t *testing.T, components string, files map[string]string) (*Plan, error) {
	t.Helper()
	registry := loadRegistry(t)
	root := t.TempDir()
	files[".keroack/project.toml"] = "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" + components
	if meta, err := toml.Decode(files[".keroack/project.toml"], &Marker{}); err == nil && !meta.IsDefined("project", "modes") {
		files[".keroack/project.toml"] = strings.Replace(files[".keroack/project.toml"], "[project]\n", "[project]\n"+fixtureModes, 1)
	}
	files["pyproject.toml"] = pytestProject
	files["uv.lock"] = "version = 1\n"
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The plan finds a lane's tests in the files Git tracks.
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	return registry.Plan(root, infraRoot, "hosted", "linux")
}

// A project names its own warm steps and offline checks, which its plan runs from its root after
// its toolchain's.
func TestAProjectNamesItsOwnWarmStepsAndOfflineChecks(t *testing.T) {
	plan, err := componentProject(t, "warm = [\"fetch the fixtures\"]\ndoctor = [{ what = \"the fixtures\", run = \"check the fixtures\" }]\n", map[string]string{})
	if err != nil {
		t.Fatalf("the plan refused the project's own steps: %v", err)
	}
	if !slices.Contains(plan.Warm, Step{Path: ".", Run: "fetch the fixtures"}) || !slices.Contains(plan.Doctor, Step{Path: ".", What: "the fixtures", Run: "check the fixtures"}) {
		t.Errorf("warm %v, doctor %v", plan.Warm, plan.Doctor)
	}
}

// Each lane says when it runs and whether it blocks a landing: the registry's modes table, not
// code, decides, names the mode's lanes, and runs a mode's lane once a part, beside the part's
// first Linux lane, where it says so.
func TestEachLaneSaysWhenItRunsAndWhetherItBlocks(t *testing.T) {
	marks := "import pytest\n"
	for _, mode := range []string{"contract", "heavy", "e2e", "billable", "quarantine"} {
		marks += "\n\n@pytest.mark." + mode + "\ndef test_" + mode + "():\n    pass\n"
	}
	plan, err := componentProject(t, "", map[string]string{"tests/test_lanes.py": marks})
	if err != nil {
		t.Fatal(err)
	}
	type when struct {
		name     string
		triggers []string
		blocking bool
	}
	want := map[string]when{
		"quality-python":         {"Python", []string{"candidate", "landing", "weekly", "release"}, true},
		"quality":                {"Quality", []string{"candidate", "landing", "weekly", "release"}, true},
		"test-python-contract":   {"Contract tests", []string{"candidate", "landing", "weekly", "release"}, true},
		"test-python-heavy":      {"Heavy tests", []string{"candidate", "landing", "weekly", "release"}, true},
		"test-python-host":       {"Host tests", []string{"candidate", "landing", "weekly", "release"}, true},
		"test-python-e2e":        {"End-to-end tests", []string{"candidate", "landing", "weekly", "release"}, true},
		"test-python-billable":   {"Billable tests", []string{"release", "grant"}, true},
		"test-python-quarantine": {"Quarantined tests", []string{}, false},
	}
	var ids []string
	for _, planned := range plan.Lanes {
		ids = append(ids, planned.ID)
		expected, ok := want[planned.ID]
		if !ok || planned.Name != expected.name || !slices.Equal(planned.Triggers, expected.triggers) || planned.Blocking != expected.blocking {
			t.Errorf("%s: %q, triggers %v, blocking %v", planned.ID, planned.Name, planned.Triggers, planned.Blocking)
		}
	}
	if !slices.Equal(ids, []string{"quality-python", "quality", "test-python-contract", "test-python-heavy", "test-python-host", "test-python-e2e", "test-python-billable", "test-python-quarantine"}) {
		t.Errorf("lanes %v", ids)
	}
}

// A lane's tests run as its mode says: light and contract ones offline and read-only but for the
// runner's scratch and a fresh temporary directory, and the other modes' unconfined.
func TestEachLanesTestsRunConfinedAsItsModeSays(t *testing.T) {
	marks := "import pytest\n"
	for _, mode := range []string{"contract", "heavy", "e2e", "billable", "quarantine"} {
		marks += "\n\n@pytest.mark." + mode + "\ndef test_" + mode + "():\n    pass\n"
	}
	plan, err := componentProject(t, "", map[string]string{"tests/test_lanes.py": marks})
	if err != nil {
		t.Fatal(err)
	}
	scratch := []string{"${UV_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/uv}"}
	want := map[string]*Confinement{
		"quality-python":       {Offline: true, ReadOnly: true, Writable: scratch, Temporary: []string{"TMPDIR"}},
		"test-python-contract": {Offline: true, ReadOnly: true, Writable: scratch, Temporary: []string{"TMPDIR"}},
	}
	for _, planned := range plan.Lanes {
		if !reflect.DeepEqual(planned.Confine, want[planned.ID]) {
			t.Errorf("%s: confined %+v", planned.ID, planned.Confine)
		}
		data, err := json.Marshal(planned)
		if err != nil {
			t.Fatal(err)
		}
		var entry map[string]any
		if err := json.Unmarshal(data, &entry); err != nil {
			t.Fatal(err)
		}
		if _, exists := entry["budget"]; exists {
			t.Errorf("%s names a CPU budget: %s", planned.ID, data)
		}
	}
}

func lane(plan *Plan, id string) *Planned {
	for index := range plan.Lanes {
		if plan.Lanes[index].ID == id {
			return &plan.Lanes[index]
		}
	}
	return nil
}

// A Flutter test suite with its own pubspec is a component with a Flutter lane of its own.
func TestAFlutterTestSuiteIsAComponentWithItsOwnLane(t *testing.T) {
	plan, err := componentProject(t, "[components.gui]\npath = \"suites/gui\"\n", map[string]string{
		"suites/gui/pubspec.yaml":          flutterPubspec,
		"suites/gui/pubspec.lock":          "packages: {}\n",
		"suites/gui/test/screen_test.dart": "void main() {}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	gui := lane(plan, "quality-gui")
	if gui == nil || gui.Path != "suites/gui" || !slices.Contains(gui.Capabilities, "flutter") ||
		!slices.Equal(gui.Tests, recorded(loadRegistry(t), []string{"flutter test --no-pub --concurrency 4 {report}"})) ||
		!strings.HasPrefix(gui.Commands[0], "flutter pub get --enforce-lockfile") {
		t.Fatalf("%+v", gui)
	}
}

// A component's pre-sync file, named from the repository root, is sourced before its first sync
// command, from the component's path, as the project's is before its own; one outside the
// repository or missing is refused.
func TestAComponentsPreSyncIsSourcedBeforeItsSync(t *testing.T) {
	files := func(path string) map[string]string {
		dir := strings.TrimSuffix(strings.TrimSuffix(path, "pubspec.yaml"), "/")
		return map[string]string{
			"tools/prepare-client.sh":                 "export CLIENT_SOURCES=prepared\n",
			filepath.Join(dir, "pubspec.yaml"):        dartPubspec,
			filepath.Join(dir, "pubspec.lock"):        "packages: {}\n",
			filepath.Join(dir, "test", "a_test.dart"): "void main() {}\n",
		}
	}
	// The root's pubspec, beside its pytest configuration, is the component's where it names it.
	for path, want := range map[string]string{
		"packages/client": ". ../../tools/prepare-client.sh; dart pub get --enforce-lockfile",
		"pubspec.yaml":    ". ./tools/prepare-client.sh; dart pub get --enforce-lockfile",
	} {
		marker := "[components.client]\npath = \"" + path + "\"\npre-sync = \"tools/prepare-client.sh\"\n"
		plan, err := componentProject(t, marker, files(path))
		if err != nil {
			t.Fatal(err)
		}
		if client := lane(plan, "quality-client"); client == nil || !slices.Contains(client.Commands, want) {
			t.Errorf("%s: %+v", path, client)
		}
	}
	for _, pre := range []string{"../outside.sh", "tools/missing.sh"} {
		marker := "[components.client]\npath = \"packages/client\"\npre-sync = \"" + pre + "\"\n"
		if _, err := componentProject(t, marker, files("packages/client")); err == nil || !strings.Contains(err.Error(), "components.client.pre-sync") {
			t.Errorf("%s: %v", pre, err)
		}
	}
	server := map[string]string{"tools/prepare-client.sh": "\n", "server/Cargo.toml": "[workspace]\n", "server/Cargo.lock": "version = 4\n"}
	marker := "[components.server]\npath = \"server\"\npre-sync = \"tools/prepare-client.sh\"\n"
	if _, err := componentProject(t, marker, server); err == nil || !strings.Contains(err.Error(), "needs a toolchain with sync commands") {
		t.Errorf("a toolchain without sync: %v", err)
	}
}

// A Node part's native tests run weekly and at release, on this host in the host lanes' job, and
// its native lane checks the run's own record for every name native.expected lists.
func TestHeavyANodePartsNativeLanePassesOnlyItsExpectedIds(t *testing.T) {
	const source = `
import { describe, test } from 'node:test';
test('native: suite full', () => {});
test('native: literal # \\ >', () => {});
describe('group', () => {
  test('native: suite volume', () => { throw new Error('fixture'); });
  test('native: suite nested', () => {});
});
describe('native: container', () => test('leaf', () => {}));
test('native: suite skipped', { skip: '' }, () => {});
test('native: suite todo', { todo: true }, () => {});
test('native: expected failure', { expectFailure: true }, () => { throw new Error('expected'); });
`
	files := map[string]string{"suite/package.json": "{}", "suite/package-lock.json": "{}",
		"suite/native.test.mjs": source}
	plan, err := componentProject(t, "[components.suite]\npath = \"suite\"\nmodes = [\"native\"]\n", files)
	if err != nil {
		t.Fatal(err)
	}
	native := lane(plan, "test-suite-native")
	if native == nil || !slices.Equal(native.Triggers, []string{"weekly", "release"}) || native.Placement != "self-hosted" ||
		native.Job != "host-lane" || native.Timeout != 120 || len(native.Tests) != 2 {
		t.Fatalf("%+v", native)
	}
	light := lane(plan, "quality-suite")
	if light == nil || !strings.Contains(strings.Join(light.Tests, " "), "|native|") {
		t.Errorf("the light lane runs native tests: %+v", light)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "native.test.mjs"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(command string) (string, int) {
		t.Helper()
		child := exec.Command("bash", "-euo", "pipefail", "-c", command)
		child.Dir, child.Env = dir, append(os.Environ(), "KEROACK_REPORT="+filepath.Join(dir, "report.json"))
		output, err := child.CombinedOutput()
		if err == nil {
			return string(output), 0
		}
		if exit, ok := err.(*exec.ExitError); ok {
			return string(output), exit.ExitCode()
		}
		t.Fatalf("running the native lane: %v", err)
		return "", -1
	}
	if output, status := run(native.Tests[0]); status != 1 || !strings.Contains(output, "native: suite volume") {
		t.Fatalf("fixture's Node run exited %d: %s", status, output)
	}
	for _, test := range []struct {
		expected, missing string
	}{
		{"", ""},
		{"native: suite full\nnative: suite nested\nnative: literal # \\ >", ""},
		{"native: suite full\nnative: suite volume\nnative: suite skipped\nnative: suite todo\nnative: expected failure\nnative: container\nnative: suite absent\n",
			"native.expected: native: suite volume did not pass\nnative.expected: native: suite skipped did not pass\n" +
				"native.expected: native: suite todo did not pass\nnative.expected: native: expected failure did not pass\n" +
				"native.expected: native: container did not pass\nnative.expected: native: suite absent did not pass\n"},
	} {
		if test.expected != "" {
			if err := os.WriteFile(filepath.Join(dir, "native.expected"), []byte(test.expected), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		output, status := run(native.Tests[1])
		if (status != 0) != (test.missing != "") || output != test.missing {
			t.Errorf("%q: exit %d, missing names %q, want %q", test.expected, status, output, test.missing)
		}
	}
}

// A tag below deliver/ asks for a delivery, and a component's release tags lie below its name.
func TestAComponentIsNotNamedForDeliveryTags(t *testing.T) {
	files := map[string]string{"suite/pyproject.toml": "", "suite/pytest.ini": "[pytest]\n", "suite/uv.lock": ""}
	if _, err := componentProject(t, "[components.deliver]\npath = \"suite\"\n", files); err == nil ||
		!strings.Contains(err.Error(), "component deliver needs another name") {
		t.Errorf("a component named deliver: %v", err)
	}
}

// A component reads files by globs from the repository root, inside it: an empty glob, an
// absolute one or one leaving the repository is refused.
func TestAComponentReadsGlobsInsideTheRepository(t *testing.T) {
	files := map[string]string{"suite/pyproject.toml": "", "suite/pytest.ini": "[pytest]\n", "suite/uv.lock": ""}
	marker := "[components.suite]\npath = \"suite\"\nreads = [%q]\n"
	if _, err := componentProject(t, fmt.Sprintf(marker, "integration/shared/**"), files); err != nil {
		t.Errorf("a glob inside the repository: %v", err)
	}
	for _, glob := range []string{"", "/etc/passwd", "../outside/**", "integration/../../outside"} {
		if _, err := componentProject(t, fmt.Sprintf(marker, glob), files); err == nil || !strings.Contains(err.Error(), "component suite reads") {
			t.Errorf("%q: %v", glob, err)
		}
	}
}

// A toolchain that names the systems it develops on says so to a host of another: a CMake project
// develops on Linux.
func TestDevelopmentNotesAHostTheToolchainDoesNotDevelopOn(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs(filepath.Join("testdata", "cmake-project"))
	for host, notes := range map[string][]string{
		"linux": {}, "macos": {"A cmake project develops on linux."},
	} {
		plan, err := registry.Plan(root, infraRoot, "host", host)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(plan.Development.Notes, notes) {
			t.Errorf("%s: notes %q, want %q", host, plan.Development.Notes, notes)
		}
	}
}

// A lane of a mode that reruns retries a failed test by its toolchain's own runner: Python's heavy
// and billable lanes do, a Python tests component's among them; a light lane and a Dart lane do
// not.
func TestALaneOfAModeThatRerunsRetriesByItsToolchainsRunner(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs(filepath.Join("testdata", "python-components"))
	plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	retried := map[string]bool{}
	for _, planned := range plan.Lanes {
		for _, test := range planned.Tests {
			if strings.Contains(test, "{reruns}") {
				t.Errorf("%s leaves {reruns} in %q", planned.ID, test)
			}
			retried[planned.ID] = retried[planned.ID] || strings.Contains(test, " --reruns 1 ")
		}
	}
	want := map[string]bool{"test-python-heavy": true, "test-python-billable": true, "test-contracts-heavy": true}
	for _, id := range []string{"test-python-heavy", "test-python-billable", "quality", "test-contracts-heavy", "test-client-billable"} {
		if retried[id] != want[id] {
			t.Errorf("%s retries %v", id, retried[id])
		}
	}
}

// Every lane that runs tests reports each one's outcome in the checkout's .cache/lanes, from its
// path: Python's plugin writes the report, and every other toolchain's test commands record their
// runner's own account, which the lane's report filter turns into it.
func TestEveryLaneThatRunsTestsReportsThem(t *testing.T) {
	registry := loadRegistry(t)
	var given struct {
		Reports map[string]struct{ Capabilities []string }
	}
	if _, err := toml.DecodeFile(registryPath, &given); err != nil {
		t.Fatal(err)
	}
	for name, report := range given.Reports {
		if !slices.Equal(report.Capabilities, []string{"jq"}) {
			t.Errorf("report %s declares helpers %v, want [jq]", name, report.Capabilities)
		}
	}
	markers, _ := filepath.Glob("testdata/*/.keroack/project.toml")
	for _, marker := range markers {
		root, _ := filepath.Abs(filepath.Dir(filepath.Dir(marker)))
		plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		for _, lane := range plan.Lanes {
			if len(lane.Tests) == 0 {
				continue
			}
			want, _ := filepath.Rel(lane.Path, filepath.Join(".cache", "lanes", lane.ID+".json"))
			if lane.Env["KEROACK_REPORT"] != filepath.ToSlash(want) {
				t.Errorf("%s reports in %q", lane.ID, lane.Env["KEROACK_REPORT"])
			}
			python := strings.HasPrefix(lane.Tests[0], "uv run")
			if python == (lane.Report != "") {
				t.Errorf("%s has report filter %q", lane.ID, lane.Report)
			}
			if lane.Report != "" && !slices.Contains(lane.Capabilities, "jq") {
				t.Errorf("%s provisions %v without its report helper jq", lane.ID, lane.Capabilities)
			}
			for _, test := range lane.Tests {
				if strings.Contains(test, "{report}") || !python && !strings.Contains(test, "$KEROACK_REPORT.raw") {
					t.Errorf("%s records no report in %q", lane.ID, test)
				}
			}
		}
	}
}

// A run told how many executors it has (KEROACK_EXECUTORS) deals a lane's Chrome tests into no
// more entries than that, every file still in one; untold, each entry holds its share at most.
func TestChromeEntriesAreBoundedByTheExecutors(t *testing.T) {
	registry := loadRegistry(t)
	var files [][2]string
	for number := range 30 {
		files = append(files, [2]string{fmt.Sprintf("test/n%02d_test.dart", number), ""})
	}
	root := flutterProject(t, "linux web", "", files)
	for executors, want := range map[string]int{"": 3, "2": 2, "5": 3} {
		t.Setenv("KEROACK_EXECUTORS", executors)
		plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		var dealt []string
		entries := 0
		for _, lane := range plan.Lanes {
			if strings.HasPrefix(lane.ID, "test-flutter-light-web-shard-") {
				entries++
				dealt = append(dealt, shared(lane.Tests[0])...)
			}
		}
		if entries != want || len(dealt) != len(files) {
			t.Errorf("%q executors: %d entries hold %d files", executors, entries, len(dealt))
		}
	}
}

// recorded are Dart's test commands as its lanes run them, recording their tests.
func recorded(registry *Registry, tests []string) []string {
	var out []string
	for _, test := range tests {
		out = append(out, strings.ReplaceAll(test, "{report}", registry.Reports["dart"].Record))
	}
	return out
}

// unreported is a lane's environment but for its report, which names the lane.
func unreported(env map[string]string) map[string]string {
	env = maps.Clone(env)
	delete(env, "KEROACK_REPORT")
	return env
}

func compileSchema(t *testing.T, document map[string]any) *jsonschema.Schema {
	t.Helper()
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
	return schema
}

func TestContractGoldenPlansFollowTheSchema(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal(PlanSchema(), &document); err != nil {
		t.Fatal(err)
	}
	schema := compileSchema(t, document)
	goldens, err := filepath.Glob("testdata/*.json")
	if err != nil || len(goldens) == 0 {
		t.Fatalf("goldens: %v, %v", goldens, err)
	}
	for _, golden := range goldens {
		t.Run(filepath.Base(golden), func(t *testing.T) {
			data, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			var plan any
			if err := json.Unmarshal(data, &plan); err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(plan); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A plan without a pin is a preview, which no job runs: the schema holds every other plan's lanes
// to the pin that planned them.
func TestContractOnlyAPreviewPlansLanesWithoutAPin(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal(PlanSchema(), &document); err != nil {
		t.Fatal(err)
	}
	schema := compileSchema(t, document)
	planned, err := loadRegistry(t).Plan(flutterProject(t, "linux", "", nil), infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	var plan map[string]any
	if err := json.Unmarshal(must(json.Marshal(planned)), &plan); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(plan); err != nil || plan["preview"] != true {
		t.Errorf("a pinless plan: preview %v, %v", plan["preview"], err)
	}
	delete(plan, "preview")
	if schema.Validate(plan) == nil {
		t.Error("the schema takes a plan without a pin that is no preview")
	}
}

func must(data []byte, _ error) []byte { return data }

// The registry follows its schema, and the schema names exactly the keys the engine decodes.
func TestContractRegistryFollowsItsSchema(t *testing.T) {
	var schema, registry map[string]any
	if err := json.Unmarshal(must(os.ReadFile("../../../scaffold/templates/registry.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	if _, err := toml.DecodeFile(registryPath, &registry); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(registry)
	if err != nil {
		t.Fatal(err)
	}
	var instance any
	if err := json.Unmarshal(data, &instance); err != nil {
		t.Fatal(err)
	}
	if err := compileSchema(t, schema).Validate(instance); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []struct {
		name  string
		table map[string]any
	}{
		{"project.quality", instance.(map[string]any)["project"].(map[string]any)["quality"].(map[string]any)},
		{"toolchains.dart.quality", instance.(map[string]any)["toolchains"].(map[string]any)["dart"].(map[string]any)["quality"].(map[string]any)},
	} {
		for _, tests := range [][]any{{}, {"true"}} {
			owner.table["tests"] = tests
			if compileSchema(t, schema).Validate(instance) == nil {
				t.Errorf("the schema admits [%s] with tests = %v", owner.name, tests)
			}
			delete(owner.table, "tests")
			value, _ := json.Marshal(tests)
			text := strings.Replace(string(must(os.ReadFile(registryPath))), "["+owner.name+"]\n", "["+owner.name+"]\ntests = "+string(value)+"\n", 1)
			if _, err := ReadRegistry(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), owner.name+".tests") {
				t.Errorf("the loader admits [%s] with tests = %v: %v", owner.name, tests, err)
			}
		}
	}
	report := instance.(map[string]any)["reports"].(map[string]any)["dart"].(map[string]any)
	for _, row := range []struct {
		code  int
		valid bool
	}{
		{-1, false}, {0, true}, {1, true}, {79, true}, {127, true}, {128, false},
	} {
		report["no-tests-exit"] = row.code
		if err := compileSchema(t, schema).Validate(instance); (err == nil) != row.valid {
			t.Errorf("schema no-tests-exit %d: %v, want valid=%t", row.code, err, row.valid)
		}
		text := strings.Replace(string(must(os.ReadFile(registryPath))), "no-tests-exit = 79", fmt.Sprintf("no-tests-exit = %d", row.code), 1)
		if _, err := ReadRegistry(strings.NewReader(text)); (err == nil) != row.valid {
			t.Errorf("loader no-tests-exit %d: %v, want valid=%t", row.code, err, row.valid)
		}
	}
	delete(report, "no-tests-exit")
	if err := compileSchema(t, schema).Validate(instance); err != nil {
		t.Errorf("an undeclared native no-tests status remains valid: %v", err)
	}
	report["no-tests-exit"] = 79

	// A coordinator runs a project's act commands as the registry gives them.
	commands := instance.(map[string]any)["project"].(map[string]any)["commands"].(map[string]any)
	for _, name := range []string{"lane", "ci", "own-ci", "job", "own-job"} {
		given := commands[name]
		delete(commands, name)
		if compileSchema(t, schema).Validate(instance) == nil {
			t.Errorf("the registry's schema admits it without its %s command", name)
		}
		commands[name] = given
	}
	// The engine refuses a registry without its pin-reach table, and so does the schema.
	reach := instance.(map[string]any)["pin-reach"]
	delete(instance.(map[string]any), "pin-reach")
	if compileSchema(t, schema).Validate(instance) == nil {
		t.Error("the registry's schema admits it without its pin-reach table")
	}
	instance.(map[string]any)["pin-reach"] = reach
	// What a project that declares images carries names no markers, which its descriptor stands
	// for, and no link sets: the engine refuses the [project.images] the schema refuses.
	images := instance.(map[string]any)["project"].(map[string]any)["images"].(map[string]any)
	for key, line := range map[string]string{"markers": `markers = [{ file = "docker-bake.json" }]`, "links": `links = ["service"]`} {
		images[key] = []any{}
		if compileSchema(t, schema).Validate(instance) == nil {
			t.Errorf("the registry's schema admits [project.images] with %s", key)
		}
		delete(images, key)
		text := strings.Replace(string(must(os.ReadFile(registryPath))), "[project.images]\n", "[project.images]\n"+line+"\n", 1)
		if _, err := ReadRegistry(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), "[project.images] names no "+key) {
			t.Errorf("the engine admits [project.images] with %s: %v", key, err)
		}
	}
	// What it provisions is named as the schema's names are: the engine refuses the capability
	// names of [project.images] the schema refuses.
	shipped := images["capabilities"]
	const imageHeader = "\n[project.images]\n"
	prefix, body, _ := strings.Cut(string(must(os.ReadFile(registryPath))), imageHeader)
	for _, name := range []string{"Docker", ""} {
		images["capabilities"] = []any{name}
		if compileSchema(t, schema).Validate(instance) == nil {
			t.Errorf("the registry's schema admits [project.images] with the capability %q", name)
		}
		text := prefix + imageHeader + strings.Replace(body, `capabilities = ["act", "docker"]`, fmt.Sprintf("capabilities = [%q]", name), 1)
		if _, err := ReadRegistry(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), "[project.images] names an invalid capability") {
			t.Errorf("the engine admits [project.images] with the capability %q: %v", name, err)
		}
	}
	images["capabilities"] = shipped
	defs := schema["$defs"].(map[string]any)
	doctor := defs["doctor"].(map[string]any)["items"]
	for _, pair := range [][2]any{{schema, Registry{}}, {defs["toolchain"], Toolchain{}}, {defs["mark"], Mark{}}, {defs["option"], Option{}}, {defs["lane"], Lane{}}, {defs["quality"], Quality{}}, {defs["starter"], Starter{}}, {defs["target"], Target{}},
		{defs["platform"], Platform{}}, {defs["checks"], Checks{}}, {defs["links"], LinkSet{}}, {doctor, Check{}}, {defs["tests"], TestRule{}},
		{defs["project"], ProjectRole{}}, {defs["projectQuality"], ProjectQuality{}}, {defs["mode"], Mode{}}, {defs["modeRule"], ModeRule{}}, {defs["pinReach"], PinReach{}},
		{schema["properties"].(map[string]any)["reports"].(map[string]any)["additionalProperties"], Report{}}} {
		def, value := pair[0], pair[1]
		var keys, tags []string
		for key := range def.(map[string]any)["properties"].(map[string]any) {
			keys = append(keys, key)
		}
		// A field the file never holds says so by "-".
		for field := range reflect.TypeOf(value).Fields() {
			if tag := field.Tag.Get("toml"); tag != "-" {
				tags = append(tags, tag)
			}
		}
		slices.Sort(keys)
		slices.Sort(tags)
		if !slices.Equal(keys, tags) {
			t.Errorf("%T: the schema names %v, the engine %v", value, keys, tags)
		}
	}
}

// The modes table says when each mode's lanes run, so a registry whose table leaves a mode
// unscheduled, names a run no trigger stands for or misses light fails to load.
// The snapshot predates selector extraction; neither it nor consumers need historical Git objects.
func TestModeSelectorsPreserveLaneExpansion(t *testing.T) {
	var base map[string]map[string][]string
	if err := json.Unmarshal(must(os.ReadFile("testdata/mode-selectors/base.json")), &base); err != nil {
		t.Fatal(err)
	}
	text := string(must(os.ReadFile(registryPath)))
	var raw struct {
		Toolchains map[string]struct {
			Modes map[string]struct{ Select string }
		}
	}
	if _, err := toml.Decode(text, &raw); err != nil {
		t.Fatal(err)
	}
	registry := loadRegistry(t)
	capture := func(command, runner, selected, grant string) ([]byte, int) {
		t.Helper()
		function := runner + `() { printf '%s\0' "$@"; }; `
		if runner == "cargo" {
			function = `cargo() { if [[ "$1" == metadata ]]; then printf '%s' '{"packages":[]}'; else printf '%s\0' "$@"; fi; }; `
		}
		command = strings.NewReplacer("{selected}", selected, "{report}", "--fixture-report", "{reruns}", "--fixture-rerun").Replace(command)
		child := exec.Command("bash", "-euo", "pipefail", "-c", function+command)
		child.Dir = t.TempDir()
		child.Env = []string{"PATH=" + os.Getenv("PATH"), "KEROACK_REPORT=" + filepath.Join(child.Dir, "report")}
		if grant != "unset" {
			child.Env = append(child.Env, "KEROACK_BILLABLE_TESTS="+grant)
		}
		var stderr bytes.Buffer
		child.Stderr = &stderr
		output, err := child.Output()
		if err != nil {
			if exited, ok := err.(*exec.ExitError); ok {
				return output, exited.ExitCode()
			}
			t.Fatalf("capturing %s: %v %s", command, err, stderr.String())
		}
		return output, 0
	}
	withoutTags := func(data []byte) []byte {
		var kept [][]byte
		words := bytes.Split(data, []byte{0})
		for i := 0; i < len(words); i++ {
			if string(words[i]) == "--tags" || string(words[i]) == "--exclude-tags" {
				i++
				continue
			}
			kept = append(kept, words[i])
		}
		return bytes.Join(kept, []byte{0})
	}
	for name, toolchain := range registry.Toolchains {
		owner := cmp.Or(toolchain.ComponentOf, name)
		for mode, row := range toolchain.Modes {
			t.Run(name+"/"+mode, func(t *testing.T) {
				selection := raw.Toolchains[owner].Modes[mode].Select
				old := base[owner][mode]
				if owner == "go" {
					old = slices.Clone(old)
					old[0] = strings.Replace(old[0], "go test ", "go test -count=1 ", 1)
				}
				if owner == "python" {
					if selection != "" || !slices.Equal(row.Tests, old) {
						t.Error("Python acquired a selector or changed its commands")
					}
					return
				}
				if selection == "" || !strings.Contains(row.Tests[0], "{select}") {
					t.Fatal("a selector-backed mode needs selection data and a {select} command")
				}
				commands := slices.Clone(row.Tests)
				for i := range commands {
					commands[i] = strings.ReplaceAll(commands[i], "{select}", selection)
				}
				if owner != "dart" && owner != "flutter" && !slices.Equal(commands, old) {
					t.Fatalf("literal substitution changed commands:\n%q\nwant %q", commands, old)
				}
				pairs := [][2]string{{old[0], commands[0]}}
				if owner == "flutter" && mode != "billable" {
					web := toolchain.Targets["web"].Checks
					if web == nil {
						web = registry.Toolchains[owner].Targets["web"].Checks
					}
					if !strings.Contains(web.Modes[mode][0], "{select}") {
						t.Fatal("a Web command must use its lane's selector")
					}
					pairs = append(pairs, [2]string{base["flutter-web"][mode][0], strings.ReplaceAll(web.Modes[mode][0], "{select}", selection)})
				}
				for _, pair := range pairs {
					runner := strings.Fields(old[0])[0]
					for _, selected := range []string{"", "'nested/test with spaces'"} {
						for _, grant := range []string{"unset", "", "1"} {
							before, oldStatus := capture(toolchain.Tests.selecting(strings.ReplaceAll(pair[0], "{files}", selected), false), runner, selected, grant)
							after, status := capture(toolchain.Tests.selecting(strings.ReplaceAll(pair[1], "{files}", selected), false), runner, selected, grant)
							if status != oldStatus || status != 0 && !(owner == "flutter" && mode == "billable" && grant == "unset") {
								t.Fatalf("grant %q selected %q: exits %d -> %d", grant, selected, oldStatus, status)
							}
							if owner == "dart" || owner == "flutter" {
								if status == 0 && (bytes.Count(after, []byte("--tags\x00")) != 1 || bytes.Contains(after, []byte("--exclude-tags\x00"))) {
									t.Fatalf("selection is not one --tags argument: %q", after)
								}
								before, after = withoutTags(before), withoutTags(after)
							}
							if !bytes.Equal(before, after) {
								t.Fatalf("grant %q selected %q: argument bytes changed:\n%q\n%q", grant, selected, before, after)
							}
						}
					}
				}
			})
		}
	}
	// Changing data must reach the compiler, rather than leaving a hard-coded old command.
	if raw.Toolchains["go"].Modes["heavy"].Select == "" {
		return // the absent-selector assertions above are the baseline red
	}
	changed := strings.Replace(text, `select = "^TestHeavy"`, `select = "^TestChanged"`, 1)
	mutant, err := ReadRegistry(strings.NewReader(changed))
	if err != nil || changed == text {
		t.Fatalf("changing the selector: %v", err)
	}
	report := mutant.Reports["go"]
	report.Record = "--fixture-report"
	mutant.Reports["go"] = report
	root := trackedProject(t, map[string]string{".keroack/project.toml": marker(`modes = ["heavy"]`), "go.mod": "module fixture\n"})
	plan, err := mutant.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	got, status := capture(lane(plan, "test-go-heavy").Tests[0], "go", "", "unset")
	if status != 0 || !bytes.Contains(got, []byte("^TestChanged\x00")) || bytes.Contains(got, []byte("{select}")) {
		t.Fatalf("compiled lane ignored the changed selector: %d %q", status, got)
	}
	var schema map[string]any
	if err := json.Unmarshal(must(os.ReadFile("../../../scaffold/templates/registry.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	definition := map[string]any{"$id": "https://keroack.invalid/mode-selector-test", "$ref": "#/$defs/mode", "$defs": schema["$defs"]}
	for _, value := range []any{"^TestHeavy", 1} {
		row := map[string]any{"select": value, "find": "x", "tests": []any{"run {select}"}, "timeout": 1}
		if err := compileSchema(t, definition).Validate(row); (err == nil) != (value == "^TestHeavy") {
			t.Errorf("schema selector %s: %v", strconv.Quote(fmt.Sprint(value)), err)
		}
	}
}

func TestModeProofUsesEachPartsMissingModes(t *testing.T) {
	registry := loadRegistry(t)
	for name, toolchain := range registry.Toolchains {
		if len(toolchain.Modes) == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			files := maps.Clone(markedBy[name])
			component := ""
			if len(toolchain.Layers) == 0 {
				component = "part"
				nested := map[string]string{}
				for file, text := range files {
					nested["part/"+file] = text
				}
				for _, required := range toolchain.Requires {
					if _, present := nested["part/"+required]; !present {
						nested["part/"+required] = ""
					}
				}
				files = nested
				files[".keroack/project.toml"] = marker("[components.part]", `path = "part"`)
			} else {
				files[".keroack/project.toml"] = marker()
			}
			root := trackedProject(t, files)
			plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			carriers := 0
			for _, entry := range plan.Lanes {
				proof, present := registryFields(t, entry)["mode_check"].(string)
				want := entry.Component == component && entry.Mode == "light" && len(entry.Tests) > 0 && !strings.Contains(entry.ID, "-shard-")
				if present != want || present && proof == "" {
					t.Errorf("%s proof present %v, want %v: %q", entry.ID, present, want, proof)
				}
				if want {
					carriers++
					if entry.Env["KEROACK_TEST_SCOPE"] != cmp.Or(component, "root") || entry.Env["KEROACK_TEST_MODES"] != "light" {
						t.Errorf("%s declarations/scope: %v", entry.ID, entry.Env)
					}
					if strings.Contains(proof, "native.expected") || strings.Contains(proof, "{selected}") || strings.Contains(proof, "GOFLAGS=") {
						t.Errorf("%s proof includes ordinary selection, a witness or overwritten flags: %s", entry.ID, proof)
					}
				}
			}
			if carriers == 0 {
				t.Fatal("no base testing carrier proved the part")
			}
			if name == "dart" && carriers != len(toolchain.Targets) {
				t.Fatalf("Dart testing targets carried %d proofs, want %d", carriers, len(toolchain.Targets))
			}
			var document map[string]any
			if err := json.Unmarshal(PlanSchema(), &document); err != nil {
				t.Fatal(err)
			}
			if err := compileSchema(t, document).Validate(registryFields(t, plan)); component == "" && err != nil || plan.Schema != 11 {
				t.Fatalf("the optional proof does not follow plan schema 11: %v", err)
			}
			var modes []string
			for _, rule := range registry.Modes {
				if _, ok := toolchain.Modes[rule.Name]; ok {
					modes = append(modes, rule.Name)
				}
			}
			declaration, _ := json.Marshal(modes)
			text := marker("modes = " + string(declaration))
			if component != "" {
				text = marker("[components.part]", `path = "part"`, "modes = "+string(declaration))
			}
			if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			all, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range all.Lanes {
				if _, present := registryFields(t, entry)["mode_check"]; present {
					t.Errorf("all modes declared: %s still carries a proof", entry.ID)
				}
			}
		})
	}
}

func TestModeProofUsesSharedSelectors(t *testing.T) {
	text := string(must(os.ReadFile(registryPath)))
	text = strings.Replace(text, `select = "^TestHeavy"`, `select = "^TestChanged"`, 1)
	registry, err := ReadRegistry(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	root := trackedProject(t, map[string]string{".keroack/project.toml": marker(`modes = ["contract", "host", "e2e", "billable", "quarantine"]`), "go.mod": "module fixture\n"})
	plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	proof, _ := registryFields(t, *lane(plan, "quality-go"))["mode_check"].(string)
	if !strings.Contains(proof, "^TestChanged") || strings.Contains(proof, "^TestHeavy") || strings.Contains(proof, "holds a contract test") || strings.Count(proof, "found=$(") != 1 {
		t.Fatalf("proof ignored the missing mode's shared selector: %s", proof)
	}
}

func TestAWebShardDoesNotRepeatItsPartsModeProof(t *testing.T) {
	registry := loadRegistry(t)
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.client]", `path = "client"`),
		"pubspec.yaml":          flutterPubspec, "pubspec.lock": "", "web/index.html": "",
		"test/a_test.dart": "void main() {}\n", "client/pubspec.yaml": flutterPubspec,
		"client/pubspec.lock": "", "client/test/b_test.dart": "void main() {}\n",
	})
	plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	var carriers, shards int
	for _, entry := range plan.Lanes {
		proof, _ := registryFields(t, entry)["mode_check"].(string)
		if strings.Contains(entry.ID, "-shard-") {
			shards++
			if proof != "" {
				t.Errorf("a Web shard repeated the proof: %s", entry.ID)
			}
		} else if proof != "" {
			carriers++
		}
	}
	if carriers != 2 || shards != 2 {
		t.Fatalf("got %d base proofs and %d Web shards", carriers, shards)
	}
	var document map[string]any
	if err := json.Unmarshal(PlanSchema(), &document); err != nil {
		t.Fatal(err)
	}
	schema, instance := compileSchema(t, document), registryFields(t, plan)
	if err := schema.Validate(instance); err != nil {
		t.Fatal(err)
	}
	entry := instance["lanes"].([]any)[0].(map[string]any)
	entry["mode_check"] = 1
	if schema.Validate(instance) == nil {
		t.Error("the plan schema accepted a non-string proof")
	}
	delete(entry, "mode_check")
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("the proof is not optional: %v", err)
	}
}

func TestModeProofProtocolFailsClosed(t *testing.T) {
	base := loadRegistry(t)
	root := trackedProject(t, map[string]string{".keroack/project.toml": marker(`modes = ["contract", "host", "billable", "quarantine"]`), "go.mod": "module fixture\n"})
	plan, err := base.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if proof, _ := registryFields(t, *lane(plan, "quality-go"))["mode_check"].(string); proof == "" {
		t.Fatal("the base light testing entry has no mode_check")
	}
	for _, test := range []struct {
		name, check, join string
		status            int
		want              string
	}{
		{"none", "true # {select}", "", 0, ""},
		{"finding", "printf '%s\\n' 'name; $(touch injected)' # {select}", "", 1, "root holds a heavy test and does not declare that mode: add it to its modes\nname; $(touch injected)"},
		{"joined", "printf '%s\\n' '{select}'", " || ", 1, "root holds tests of a mode it does not declare, one of heavy, e2e: (^TestHeavy) || (^TestE2E): add that mode to its modes"},
		{"no answer", "printf '%s\\n' partial; printf '%s\\n' native-error >&2; exit 37 # {select}", "", 37, "native-error"},
		{"pipefail", "bash -c 'echo native-error >&2; exit 23' | { cat; true; } # {select}", "", 23, "native-error"},
		{"errexit", "false; echo hidden # {select}", "", 1, ""},
		{"once", "printf '%s\\n' once >&2", "", 0, "once"},
		{"selector-free none", "true", "", 0, ""},
		{"selector-free finding", "printf '%s\\n' native-finding", "", 1, "root holds a test of a mode it does not declare\nnative-finding"},
		{"selector-free no answer", "printf '%s\\n' partial; printf '%s\\n' native-error >&2; exit 37", "", 37, "native-error"},
		{"isolated", `[[ -z ${KEROACK_REPORT+x}${KEROACK_BILLABLE_TESTS+x}${KEROACK_BILLABLE_BUDGET_USD+x}${KEROACK_BILLABLE_LEDGER+x}${KEROACK_IMPACT_RECORD+x}${KEROACK_IMPACT_COLLECTION_RECORD+x}${KEROACK_IMPACT_CONTEXT+x}${KEROACK_IMPACT_COMMAND+x} && $GOFLAGS == -tags=proof && $KEROACK_TEST_SCOPE == root && $KEROACK_TEST_MODES == 'light contract host billable quarantine' ]] # {select}`, "", 0, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var raw map[string]any
			if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
				t.Fatal(err)
			}
			toolchain := raw["toolchains"].(map[string]any)["go"].(map[string]any)
			toolchain["mode-check"], toolchain["mode-join"] = test.check, test.join
			var encoded bytes.Buffer
			if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
				t.Fatal(err)
			}
			registry, err := ReadRegistry(&encoded)
			if err != nil {
				t.Fatal(err)
			}
			planned, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			entry := lane(planned, "quality-go")
			proof, _ := registryFields(t, *entry)["mode_check"].(string)
			child := exec.Command("bash", "-euo", "pipefail", "-c", proof)
			child.Dir = root
			child.Env = []string{"PATH=" + os.Getenv("PATH"), "GOFLAGS=-tags=proof"}
			for name, value := range entry.Env {
				child.Env = append(child.Env, name+"="+value)
			}
			for _, name := range []string{"KEROACK_REPORT", "KEROACK_BILLABLE_TESTS", "KEROACK_BILLABLE_BUDGET_USD", "KEROACK_BILLABLE_LEDGER", "KEROACK_IMPACT_RECORD", "KEROACK_IMPACT_COLLECTION_RECORD", "KEROACK_IMPACT_CONTEXT", "KEROACK_IMPACT_COMMAND"} {
				value := "fixture"
				if name == "KEROACK_BILLABLE_TESTS" {
					value = "1"
				}
				child.Env = append(child.Env, name+"="+value)
			}
			var stdout, stderr bytes.Buffer
			child.Stdout, child.Stderr = &stdout, &stderr
			err = child.Run()
			status := 0
			if exited, ok := err.(*exec.ExitError); ok {
				status = exited.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if status != test.status || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.want) || strings.Contains(stderr.String(), "hidden") {
				t.Fatalf("proof status %d, want %d; stdout %q; stderr %q", status, test.status, stdout.String(), stderr.String())
			}
			if test.name == "once" && strings.Count(stderr.String(), "once") != 1 {
				t.Fatalf("a selector-free proof ran more than once: %s", stderr.String())
			}
			if test.name == "selector-free finding" && strings.Count(stderr.String(), "native-finding") != 1 {
				t.Fatalf("a selector-free finding was repeated: %s", stderr.String())
			}
			if test.name == "no answer" && strings.Count(stderr.String(), "native-error") != 1 {
				t.Fatalf("a no-answer command did not end the proof: %s", stderr.String())
			}
			if test.name == "finding" && (strings.Count(stderr.String(), "does not declare that mode") != 2 || strings.Index(stderr.String(), "holds a heavy test") > strings.Index(stderr.String(), "holds a e2e test")) {
				t.Fatalf("findings did not accumulate in mode order: %s", stderr.String())
			}
			if _, err := os.Stat(filepath.Join(root, "injected")); !os.IsNotExist(err) {
				t.Fatal("a native test name was evaluated as shell code")
			}
		})
	}
}

func TestTheModesTableFailsClosed(t *testing.T) {
	const registry = "[env.linux]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
		"[[modes]]\nname = \"heavy\"\nlabel = \"Heavy tests\"\ntriggers = [\"weekly\"]\nblocking = true\n" +
		"[toolchains.demo]\nmode-check = \"true\"\nmarkers = [{ file = \"demo\" }]\n" +
		"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Demo\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ntests = [\"true\"]\n" +
		"[toolchains.demo.tests]\ntests = [\"t\"]\ncode = [\"c\"]\nrun = \"true\"\n" +
		"[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ncommands = [\"true\"]\n" +
		"[toolchains.demo.modes.heavy]\nfind = \"x\"\ntimeout = 1\ntests = [\"true\"]\n"
	if _, err := ReadRegistry(strings.NewReader(registry)); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ old, new, want string }{
		"an unknown trigger":          {`triggers = ["weekly"]`, `triggers = ["soak"]`, `mode heavy names an unknown trigger "soak"`},
		"a commit's trigger":          {`triggers = ["weekly"]`, `triggers = ["commit"]`, `mode heavy names an unknown trigger "commit"`},
		"a batch's trigger":           {`triggers = ["weekly"]`, `triggers = ["batch"]`, `mode heavy names an unknown trigger "batch"`},
		"a nightly trigger":           {`triggers = ["weekly"]`, `triggers = ["nightly"]`, `mode heavy names an unknown trigger "nightly"`},
		"no triggers":                 {`triggers = ["weekly"]`, `triggers = []`, `mode "heavy" needs a name of its own and triggers`},
		"an invalid name":             {`name = "heavy"`, `name = "Heavy"`, `mode "Heavy" needs a name of its own and triggers`},
		"a mode twice":                {`name = "heavy"`, `name = "light"`, `mode "light" needs a name of its own and triggers`},
		"no light":                    {`name = "light"`, `name = "contract"`, "modes needs light"},
		"a toolchain's unknown mode":  {"modes.heavy]", "modes.soak]", "mode soak of demo must be a labeled mode"},
		"a toolchain's light mode":    {"modes.heavy]", "modes.light]", "mode light of demo must be a labeled mode"},
		"a toolchain's unlabeled one": {`label = "Heavy tests"`, "", "mode heavy of demo must be a labeled mode"},
	} {
		_, err := ReadRegistry(strings.NewReader(strings.Replace(registry, test.old, test.new, 1)))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A mode that blocks nothing may be scheduled nowhere: its lanes run only when asked by name.
	unscheduled := strings.Replace(registry, "triggers = [\"weekly\"]\nblocking = true", "triggers = []\nblocking = false", 1)
	if _, err := ReadRegistry(strings.NewReader(unscheduled)); err != nil {
		t.Errorf("an unscheduled mode that blocks nothing: %v", err)
	}
}

// A target's checks each run a share of at least one file, in a mode of their toolchain and of each
// component toolchain they name, on a known host, so a registry whose checks would run the whole
// directory, nothing or nowhere fails to load.
func TestATargetsChecksFailClosed(t *testing.T) {
	const registry = "[env.linux]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\n" +
		"[[modes]]\nname = \"heavy\"\nlabel = \"Heavy tests\"\ntriggers = [\"candidate\"]\n" +
		"[platforms.web]\nlabel = \"Web\"\nrunner = \"ubuntu-24.04\"\nhost = \"linux\"\ntimeout = 1\n" +
		"[toolchains.demo]\nlayers = [\"base\"]\nmode-check = \"true\"\nmarkers = [{ file = \"demo\" }]\ntrees = true\n" +
		"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Demo\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ntests = [\"true\"]\n" +
		"[toolchains.demo.tests]\ntests = [\"t\"]\ncode = [\"c\"]\nrun = \"true\"\n" +
		"[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ncommands = [\"true\"]\n" +
		"[toolchains.demo.modes.heavy]\nfind = \"x\"\ntimeout = 1\ntests = [\"true\"]\n" +
		"[toolchains.suite]\nmode-check = \"true\"\nmarkers = [{ file = \"suite\" }]\n" +
		"[toolchains.suite.tests]\ntests = [\"t\"]\ncode = [\"c\"]\nrun = \"true\"\n" +
		"[toolchains.suite.lane]\nhost = \"linux\"\nname = \"Suite\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ntests = [\"true\"]\n" +
		"[toolchains.suite.modes.heavy]\nfind = \"x\"\ntimeout = 1\ntests = [\"true\"]\n" +
		"[toolchains.demo.targets.web]\ncommands = [\"true\"]\ntests = [\"true\"]\n" +
		"[toolchains.demo.targets.web.checks]\ncomponents = [\"suite\"]\nhosts = [\"linux\"]\nfiles = \"test/*\"\nper-entry = 1\n" +
		"modes = { light = [\"run {files}\"], heavy = [\"run {files}\"] }\n"
	if _, err := ReadRegistry(strings.NewReader(registry)); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ old, new, want string }{
		"no share":                      {"per-entry = 1", "per-entry = 0", "run a share of at least one file"},
		"the whole tree":                {`"run {files}"`, `"run"`, "run a share of at least one file in a mode of the toolchain, by its {files}: light"},
		"an unknown mode":               {"light = [", "soak = [", "run a share of at least one file in a mode of the toolchain, by its {files}: soak"},
		"an unknown host":               {`hosts = ["linux"]`, `hosts = ["plan9"]`, `name an unknown host "plan9"`},
		"a toolchain no component runs": {`components = ["suite"]`, `components = ["missing"]`, `name a toolchain a component runs: "missing"`},
		"no own lane":                   {"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Demo\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ntests = [\"true\"]\n", "", "its checks run beside its own part's lane"},
		"a component toolchain's missing mode": {"[toolchains.suite.modes.heavy]\nfind = \"x\"\ntimeout = 1\ntests = [\"true\"]\n", "",
			"run a share of at least one file in a mode of the toolchain, by its {files}: heavy"},
	} {
		_, err := ReadRegistry(strings.NewReader(strings.Replace(registry, test.old, test.new, 1)))
		if err == nil || !strings.Contains(err.Error(), "checks of target web of demo "+test.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The registry names only capabilities, layers and templates that exist. A project's layers, those
// of no toolchain, of each toolchain and of each with its options, hold its stubs and the shared
// files but for the two the engine renders, the pre-commit configuration and AGENTS.md (from the
// scaffold/agents instructions): the scaffold would keep a layer's copy of those instead.
func TestRegistryNamesWhatExists(t *testing.T) {
	registry := loadRegistry(t)
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	capabilities := func(names []string) {
		for _, name := range names {
			if _, ok := cat.Capabilities[name]; !ok {
				t.Errorf("unknown capability %s", name)
			}
		}
	}
	validations := func(name string, paths []string) {
		for _, path := range paths {
			if _, err := (worktreeSource{infraRoot}).read(path); err != nil {
				t.Errorf("%s names invalid validation %s: %v", name, path, err)
			}
		}
	}
	type project struct {
		name          string
		layers, stubs []string
	}
	capabilities(slices.Concat(registry.Project.Develop, registry.Project.Quality.Capabilities))
	projects := []project{{"a project of no toolchain", registry.Project.Layers, registry.Project.Stubs}}
	for name, toolchain := range registry.Toolchains {
		capabilities(slices.Concat(toolchain.Capabilities, toolchain.Quality.Capabilities))
		for file, template := range toolchain.Shared {
			if info, err := os.Stat(filepath.Join(filepath.Dir(registryPath), template)); err != nil || !info.Mode().IsRegular() {
				t.Errorf("%s shares %s from a missing template %s", name, file, template)
			}
		}
		validations(name, toolchain.Validation)
		if toolchain.Lane != nil {
			capabilities(toolchain.Lane.Capabilities)
		}
		for _, target := range toolchain.Targets {
			capabilities(slices.Concat(target.Capabilities, target.Develop))
			if target.Checks != nil {
				capabilities(target.Checks.Capabilities)
			}
		}
		if len(toolchain.Layers) == 0 {
			continue
		}
		layers, stubs := slices.Concat(registry.Project.Layers, toolchain.Layers), slices.Clone(registry.Project.Stubs)
		projects = append(projects, project{name, layers, stubs})
		for _, option := range toolchain.options() {
			capabilities(option.Capabilities)
			validations(name, option.Validation)
			layers, stubs = slices.Concat(layers, option.Layers), slices.Concat(stubs, option.Stubs)
		}
		projects = append(projects, project{name + " with its options", layers, stubs})
	}
	for _, project := range projects {
		for _, layer := range project.layers {
			if info, err := os.Stat(filepath.Join(filepath.Dir(registryPath), layer)); err != nil || !info.IsDir() {
				t.Errorf("%s names a missing layer %s", project.name, layer)
			}
		}
		for _, file := range slices.Concat(project.stubs, registry.Shared) {
			held := false
			for _, layer := range project.layers {
				info, err := os.Stat(filepath.Join(filepath.Dir(registryPath), layer, file))
				held = held || err == nil && info.Mode().IsRegular()
			}
			if rendered := file == ".pre-commit-config.yaml" || file == "AGENTS.md"; held == rendered {
				t.Errorf("%s: a layer holding %s is %v", project.name, file, held)
			}
		}
	}
}

// started renders what project create renders from the starter into a new project named demo,
// building for every platform its toolchain targets, without publishing it: the catalog, and the
// marker its rendered files detect.
func started(t *testing.T, registry *Registry, name string) ([]managedOutput, *Marker) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".keroack", "project.toml"), []byte(marker()), 0o644); err != nil {
		t.Fatal(err)
	}
	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	starter := registry.Starters[name]
	source := pinnedWorktree{worktreeSource{infraRoot}, strings.Repeat("a", 40)}
	created, err := resolvedCatalog(root, source, registry, marker, false, &creation{starter, registry.Toolchains[starter.Toolchain].targets()})
	if err != nil {
		t.Fatal(err)
	}
	return created, marker
}

// A starter is create's alone: the project it renders detects as its toolchain, and refresh then
// renders every file it owns there as create rendered it. The registry refuses a starter whose
// toolchain cannot be a project's own part.
func TestEveryStarterDetectsAsItsToolchain(t *testing.T) {
	registry := loadRegistry(t)
	if len(registry.Starters) == 0 {
		t.Fatal("no starters")
	}
	for name, starter := range registry.Starters {
		t.Run(name, func(t *testing.T) {
			created, marker := started(t, registry, name)
			if marker.detected.toolchain != starter.Toolchain {
				t.Fatalf("a %s project detects as %q, not %s", name, marker.detected.toolchain, starter.Toolchain)
			}
			rendered := map[string][]byte{}
			for _, file := range created {
				rendered[file.path] = file.data
			}
			source := pinnedWorktree{worktreeSource{infraRoot}, strings.Repeat("a", 40)}
			refreshed, err := managedCatalog(t.TempDir(), source, registry, marker, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range refreshed {
				if file.path != "AGENTS.md" && !bytes.Equal(rendered[file.path], file.data) {
					t.Errorf("refresh renders %s otherwise than create", file.path)
				}
			}
		})
	}
	text := string(must(os.ReadFile(registryPath)))
	component := strings.Replace(text, "[starters.go-module]\ntoolchain = \"go\"", "[starters.go-module]\ntoolchain = \"node-tests\"", 1)
	if component == text {
		t.Fatal("the starter fixture did not change")
	}
	if _, err := ReadRegistry(strings.NewReader(component)); err == nil || !strings.Contains(err.Error(), "starter go-module needs a toolchain of a project's own part") {
		t.Errorf("a starter of a component toolchain: %v", err)
	}
}

// Each capability list resolves where it is used: a lane's and a target's on its runner's
// platform, and a starter's project's development, with its targets' for that system, on exactly
// the platforms below, those of the systems it develops on whose catalog has every supplier.
func TestCapabilityListsResolveWhereTheyAreUsed(t *testing.T) {
	registry := loadRegistry(t)
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	resolves := func(platform string, capabilities []string) error {
		_, err := (&engine.Engine{Catalog: cat, Platform: platform}).ResolveSelection(engine.Request{
			Action: engine.ActionPlan, SelectionKind: engine.SelectionCapabilities, Capabilities: capabilities})
		return err
	}
	runners := map[string]string{"ubuntu-24.04": "linux-x64", "macos-15": "macos-arm64", "windows-2025": "windows-x64"}
	onRunner := func(where, runner string, capabilities []string) {
		platform, ok := runners[runner]
		if !ok {
			t.Errorf("%s: no catalog platform for runner %s", where, runner)
		} else if err := resolves(platform, slices.Concat(registry.Project.Capabilities, capabilities)); err != nil {
			t.Errorf("%s on %s: %v", where, platform, err)
		}
	}
	everywhere := []string{"linux-arm64", "linux-x64", "macos-arm64", "macos-x64", "windows-arm64", "windows-x64"}
	flutter := []string{"linux-x64", "macos-arm64", "macos-x64", "windows-x64"}
	develops := map[string][]string{
		"python-workspace": everywhere, "python-library": everywhere,
		"python-service": everywhere,
		"dart-tui":       everywhere, "flutter-app": flutter, "rust-workspace": everywhere, "go-module": everywhere,
		"cmake-project": {"linux-arm64", "linux-x64"},
	}
	for name, toolchain := range registry.Toolchains {
		if toolchain.Lane != nil {
			onRunner(name+" lane", toolchain.Lane.Runner, toolchain.Lane.Capabilities)
		}
		quality := registry.quality(toolchain)
		for platform, target := range toolchain.Targets {
			onRunner(name+" target "+platform, registry.Platforms[platform].Runner, target.Capabilities)
			if target.Checks != nil {
				onRunner(name+" quality with "+platform, quality.Runner, slices.Concat(quality.Capabilities, target.Checks.Capabilities))
			}
		}
		if len(toolchain.Layers) == 0 {
			continue
		}
		onRunner(name+" quality", quality.Runner, quality.Capabilities)
	}
	// A starter's project develops with its toolchain's and its options' capabilities.
	for name := range registry.Starters {
		_, marker := started(t, registry, name)
		toolchain := registry.Toolchains[marker.detected.toolchain]
		developed := slices.Concat(registry.Project.Develop, toolchain.Capabilities)
		for _, option := range marker.detected.options {
			developed = append(developed, option.Capabilities...)
		}
		var platforms []string
		for platform := range cat.Platforms {
			system, _, _ := strings.Cut(platform, "-")
			if len(toolchain.Hosts) > 0 && !slices.Contains(toolchain.Hosts, system) {
				continue
			}
			development := slices.Clone(developed)
			for id, target := range toolchain.Targets {
				if slices.Contains(target.Hosts, system) || len(target.Hosts) == 0 && registry.Platforms[id].Host == system {
					development = append(development, target.Develop...)
				}
			}
			if resolves(platform, development) == nil {
				platforms = append(platforms, platform)
			}
		}
		slices.Sort(platforms)
		if !slices.Equal(platforms, develops[name]) {
			t.Errorf("%s develops on %v, want %v", name, platforms, develops[name])
		}
	}
}

func TestDescribeSelectsPlatformsInTheToolchainsOrder(t *testing.T) {
	registry := loadRegistry(t)
	description, err := registry.Describe("flutter-app", "web,linux")
	if err != nil || !slices.Equal(description.Selected, []string{"linux", "web"}) {
		t.Fatalf("%+v %v", description, err)
	}
	if all, _ := registry.Describe("dart-tui", "all"); !slices.Equal(all.Selected, []string{"linux", "macos", "windows"}) {
		t.Fatalf("%+v", all)
	}
	for _, bad := range [][2]string{{"python-service", "linux"}, {"flutter-app", "web,web"}, {"flutter-app", "tvos"},
		{"dart-tui", "linux,"}, {"dart-tui", "linux,,web"}, {"dart-tui", "Linux"}, {"dart-tui", "ios"},
		{"dart-tui", "all,linux"}, {"rust-workspace", "linux"}, {"cobol", ""}} {
		if _, err := registry.Describe(bad[0], bad[1]); err == nil {
			t.Errorf("Describe(%q, %q) succeeded", bad[0], bad[1])
		}
	}
}

// A starter's description carries its project's link sets in order, its options' among them,
// every set's rules for the reruns that drop unclaimed ones, and the dependency names a package
// must not take.
func TestDescribeNamesTheStartersLinksAndReservedNames(t *testing.T) {
	registry := loadRegistry(t)
	flutter, _ := registry.Describe("flutter-app", "")
	if !slices.Equal(flutter.Rules, []string{"bash", "powershell", "python", "python-uv", "dart", "dart-pub", "flutter", "flutter-hot-reload", "flutter-pub"}) ||
		!slices.Contains(flutter.Skills, "dart-add-unit-test") || !slices.Contains(flutter.Skills, "android-cli") || !slices.Contains(flutter.Reserved, "go-router") {
		t.Fatalf("%+v", flutter)
	}
	terminal, _ := registry.Describe("dart-tui", "")
	if slices.Contains(terminal.Rules, "flutter") || slices.Contains(terminal.Skills, "android-cli") || !slices.Contains(terminal.Skills, "dart-add-unit-test") {
		t.Fatalf("%+v", terminal)
	}
	service, _ := registry.Describe("python-service", "")
	if !slices.Equal(service.KnownRules, flutter.KnownRules) || len(service.KnownRules) != 9 || !slices.Contains(service.Skills, "fastapi-router-py") {
		t.Fatalf("%+v", service)
	}
}

// A managed project's description is what its files say: its own part's toolchain, its marker's
// name and the platforms it builds for, even before the files its lanes read hold what they need.
func TestDescribeProjectReadsTheMarkerAlone(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".keroack"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte("[project]\nschema = 1\nname = \"demo\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "pubspec.yaml"), []byte("platforms:\n  windows:\n  linux:\n"), 0o644)
	description, err := registry.DescribeProject(root)
	if err != nil || description.Name != "demo" || description.Toolchain != "dart" || !slices.Equal(description.Selected, []string{"linux", "windows"}) {
		t.Fatalf("%+v %v", description, err)
	}
	if _, err := registry.Plan(root, infraRoot, "host", "linux"); err == nil {
		t.Fatal("planned a Dart project whose pubspec.yaml names no package")
	}
	_ = os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte("[project]\nschema = 2\n"), 0o644)
	if _, err := registry.DescribeProject(root); err == nil {
		t.Fatal("described a marker of an unsupported schema")
	}
}

// A project may opt into registry link sets in project.links (such as cloudflare) without
// duplicating sets it already inherits, and unknown or repeated names are refused.
func TestDescribeProjectSelectsAndValidatesOptInLinks(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, ".keroack"), 0o755)

	writeMarker := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeMarker("[project]\nschema = 1\nname = \"demo\"\n")
	baseline, err := registry.DescribeProject(root)
	if err != nil {
		t.Fatalf("baseline DescribeProject: %v", err)
	}
	if slices.Contains(baseline.Skills, "cloudflare") || !slices.Contains(baseline.KnownSkills, "cloudflare") ||
		slices.Contains(baseline.Skills, "tailscale") || !slices.Contains(baseline.KnownSkills, "tailscale") {
		t.Fatalf("baseline opt-in selection: skills=%v known=%v", baseline.Skills, baseline.KnownSkills)
	}

	writeMarker("[project]\nschema = 1\nname = \"demo\"\nlinks = [\"buf\", \"cloudflare\", \"docker\", \"playwright\", \"stripe\", \"tailscale\", \"terraform\", \"web\"]\n")
	opted, err := registry.DescribeProject(root)
	if err != nil {
		t.Fatalf("opted-in DescribeProject: %v", err)
	}
	for _, skill := range []string{"protobuf", "cloudflare", "cf-cli", "wrangler", "workers-best-practices", "turnstile-spin", "web-perf", "cloudflare-one", "gateway-workers", "docker-build-strategies", "docker-docs", "playwright-cli", "stripe-best-practices", "stripe-docs", "tailscale", "refactor-module", "terraform-style-guide", "terraform-test", "chrome-devtools", "modern-web-guidance"} {
		if !slices.Contains(opted.Skills, skill) {
			t.Fatalf("opted-in Skills missing %q: %v", skill, opted.Skills)
		}
	}

	writeMarker("[project]\nschema = 1\nname = \"demo\"\nlinks = [\"universal\", \"buf\", \"cloudflare\", \"docker\", \"playwright\", \"stripe\", \"tailscale\", \"terraform\", \"web\"]\n")
	deduped, err := registry.DescribeProject(root)
	if err != nil {
		t.Fatalf("overlapping DescribeProject: %v", err)
	}
	if !slices.Equal(deduped.Rules, opted.Rules) || !slices.Equal(deduped.Skills, opted.Skills) {
		t.Fatalf("overlapping project.links duplicated entries: rules=%v/%v skills=%v/%v", deduped.Rules, opted.Rules, deduped.Skills, opted.Skills)
	}

	for name, body := range map[string]string{
		"unknown":   "[project]\nschema = 1\nname = \"demo\"\nlinks = [\"nonexistent\"]\n",
		"duplicate": "[project]\nschema = 1\nname = \"demo\"\nlinks = [\"cloudflare\", \"cloudflare\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			writeMarker(body)
			if _, err := registry.DescribeProject(root); err == nil {
				t.Fatalf("DescribeProject accepted %s project.links", name)
			}
		})
	}
}

// A polyglot repository without a root toolchain inherits the rule and skill link sets of its
// components' toolchains (such as dart-tests and flutter-tests), deduplicated across components.
func TestDescribeProjectIncludesComponentToolchainLinks(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("services/core/Cargo.toml", "[package]\nname = \"core\"\nversion = \"0.1.0\"\n")
	write("contracts/pubspec.yaml", "name: demo_contracts\n")
	write("contracts/pubspec.lock", "packages: {}\n")
	write("clients/gui/pubspec.yaml", "name: demo_gui\ndependencies:\n  flutter:\n    sdk: flutter\n")
	write("clients/gui/pubspec.lock", "packages: {}\n")

	write(".keroack/project.toml", "[project]\nschema = 1\nname = \"poly\"\n\n[components.core]\npath = \"services/core/Cargo.toml\"\n\n[components.contracts]\npath = \"contracts/pubspec.yaml\"\n")
	dartOnly, err := registry.DescribeProject(root)
	if err != nil {
		t.Fatalf("dart-only DescribeProject: %v", err)
	}
	if !slices.Contains(dartOnly.Rules, "dart") || !slices.Contains(dartOnly.Skills, "dart-add-unit-test") {
		t.Fatalf("dart component did not link dart set: rules=%v skills=%v", dartOnly.Rules, dartOnly.Skills)
	}
	if slices.Contains(dartOnly.Rules, "flutter") || slices.Contains(dartOnly.Skills, "flutter-add-widget-test") {
		t.Fatalf("dart-only component unexpectedly linked flutter set: rules=%v skills=%v", dartOnly.Rules, dartOnly.Skills)
	}

	write(".keroack/project.toml", "[project]\nschema = 1\nname = \"poly\"\n\n[components.core]\npath = \"services/core/Cargo.toml\"\n\n[components.contracts]\npath = \"contracts/pubspec.yaml\"\n\n[components.gui]\npath = \"clients/gui/pubspec.yaml\"\n")
	withFlutter, err := registry.DescribeProject(root)
	if err != nil {
		t.Fatalf("flutter DescribeProject: %v", err)
	}
	for _, rule := range []string{"dart", "dart-pub", "flutter", "flutter-hot-reload", "flutter-pub"} {
		if !slices.Contains(withFlutter.Rules, rule) {
			t.Fatalf("flutter component missing rule %q: %v", rule, withFlutter.Rules)
		}
	}
	for _, skill := range []string{"dart-add-unit-test", "flutter-add-widget-test", "chrome-devtools", "android-cli"} {
		if !slices.Contains(withFlutter.Skills, skill) {
			t.Fatalf("flutter component missing skill %q: %v", skill, withFlutter.Skills)
		}
	}
	// Deduplicated across dart-tests and flutter-tests (both select the dart link set).
	sortedSkills := slices.Clone(withFlutter.Skills)
	slices.Sort(sortedSkills)
	if len(slices.Compact(sortedSkills)) != len(withFlutter.Skills) {
		t.Fatalf("duplicate skills across components: %v", withFlutter.Skills)
	}

	write(".keroack/project.toml", "[project]\nschema = 1\nname = \"poly\"\n\n[components.core]\npath = \"services/core/Cargo.toml\"\n")
	rustOnly, err := registry.DescribeProject(root)
	if err != nil {
		t.Fatalf("rust-only DescribeProject: %v", err)
	}
	if slices.Contains(rustOnly.Rules, "dart") || slices.Contains(rustOnly.Skills, "dart-add-unit-test") ||
		slices.Contains(rustOnly.Rules, "flutter") || slices.Contains(rustOnly.Skills, "flutter-add-widget-test") {
		t.Fatalf("rust-only component retained dart/flutter links: rules=%v skills=%v", rustOnly.Rules, rustOnly.Skills)
	}
}

func TestAgentsAreInfrasInstructionsThenTheProjects(t *testing.T) {
	registry := loadRegistry(t)
	infra, root := t.TempDir(), t.TempDir()
	write := func(path, text string) {
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(infra, "scaffold/agents/base.md"), "# Agent instructions\n\nEvery project.\n")
	write(filepath.Join(infra, "scaffold/agents/python.md"), "The Python part.\n\n")
	write(filepath.Join(infra, "scaffold/agents/python-package.md"), "The package.\n")
	write(filepath.Join(infra, "scaffold/agents/rust.md"), "The Rust part.\n")
	// A component toolchain without template layers holds no instructions of its own.
	write(filepath.Join(root, ".keroack/project.toml"), "[project]\nschema = 1\nname = \"demo\"\n"+
		"[components.server]\npath = \"server\"\n[components.contracts]\npath = \"contracts\"\n")
	write(filepath.Join(root, "pyproject.toml"), pytestProject+"[tool.hatch.version]\npath = \"version.py\"\n")
	write(filepath.Join(root, "server/Cargo.toml"), "")
	write(filepath.Join(root, "contracts/pyproject.toml"), pytestProject)
	write(filepath.Join(root, "contracts/uv.lock"), "")
	// One Validation section holds the project's own part's text, its options', then its
	// components'.
	infras := agentsHeader + "\n\n# Agent instructions\n\nEvery project.\n\n## Validation\n\nThe Python part.\n\nThe package.\n\nThe Rust part.\n"
	if got, err := registry.Agents(root, infra); err != nil || got != infras {
		t.Fatalf("%q %v", got, err)
	}
	write(filepath.Join(root, "own.md"), "## Project\n\nIts own.\n")
	if err := os.Symlink("../own.md", filepath.Join(root, ".keroack/agents.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Agents(root, infra); err == nil {
		t.Fatal("read the project's instructions through a symlink")
	}
	_ = os.Remove(filepath.Join(root, ".keroack/agents.md"))
	write(filepath.Join(root, ".keroack/agents.md"), "## Project\n\nIts own.\n")
	if got, err := registry.Agents(root, infra); err != nil || got != infras+"\n## Project\n\nIts own.\n" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestVerbatimFilesMustBeExactPhysicalPaths(t *testing.T) {
	registry := loadRegistry(t)
	marker := "[project]\nschema = 1\nname = \"demo\"\nverbatim = "
	for _, test := range []struct {
		name, value, diagnostic string
	}{
		{"empty path", `[""]`, "canonical"},
		{"root directory", `["."]`, "canonical"},
		{"absolute", `["/abs"]`, "canonical"},
		{"parent", `["../original.txt"]`, "canonical"},
		{"nested parent", `["fixtures/../original.txt"]`, "canonical"},
		{"empty segment", `["fixtures//original.txt"]`, "canonical"},
		{"dot segment", `["./original.txt"]`, "canonical"},
		{"nested dot", `["fixtures/./original.txt"]`, "canonical"},
		{"trailing slash", `["fixtures/"]`, "canonical"},
		{"newline", `["a\nb"]`, "printable"},
		{"tab", `["a\tb"]`, "printable"},
		{"control", `["a\u007fb"]`, "printable"},
		{"nonbreaking space", `["a\u00a0b"]`, "printable"},
		{"line separator", `["a\u2028b"]`, "printable"},
		{"duplicate", `["original.txt", "original.txt"]`, "duplicate"},
		{"missing", `["missing.txt"]`, "missing"},
		{"glob", `["fixtures/*.txt"]`, "missing"},
		{"directory", `["fixtures"]`, "regular file"},
		{"file symlink", `["linked.txt"]`, "regular file"},
		{"directory symlink", `["linked/original.txt"]`, "real directories"},
		{"scalar", `"original.txt"`, "incompatible"},
		{"non-string element", `[1]`, "incompatible"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{".keroack", "fixtures"} {
				if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range []string{"original.txt", "fixtures/original.txt"} {
				if err := os.WriteFile(filepath.Join(root, path), []byte("original  "), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for link, target := range map[string]string{"linked.txt": "original.txt", "linked": "fixtures"} {
				if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(marker+test.value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.ReadMarker(root); err == nil || !strings.Contains(err.Error(), test.diagnostic) {
				t.Fatalf("want %q refusal, got %v", test.diagnostic, err)
			}
		})
	}
}

func TestPreCommitRendersVerbatimPathsLiterallyInDeclarationOrder(t *testing.T) {
	registry := loadRegistry(t)
	paths := []string{"fixtures/kept original+(1)[x]{2}$^.txt", "fixtures/#tag.txt"}
	for _, declaration := range []string{"", "verbatim = []\n", "verbatim = [\"" + strings.Join(paths, "\", \"") + "\"]\n"} {
		t.Run(declaration, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".keroack"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, "fixtures"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, path := range paths {
				if err := os.WriteFile(filepath.Join(root, path), []byte("original  "), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			marker := "[project]\nschema = 1\nname = \"demo\"\n" + declaration
			if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(marker), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := registry.PreCommit(root, infraRoot)
			if err != nil {
				t.Fatal(err)
			}
			want := "        exclude: |\n          (?x)^(\n" +
				`            \.claude/CLAUDE\.md|\.(claude|agents|qwen)/(rules/[^/]+\.md|skills/[^/]+)|` + "\n"
			if strings.Contains(declaration, "fixtures/") {
				want += `            fixtures/kept\ original\+\(1\)\[x\]\{2\}\$\^\.txt|` + "\n" +
					`            fixtures/\#tag\.txt|` + "\n"
			}
			want += `            \.agents/worktrees` + "\n          )$\n"
			if strings.Count(got, want) != 3 ||
				strings.Contains(got, "{verbatim}") || strings.Contains(got, "            \n") {
				t.Fatalf("missing exact shared exclusion %q in:\n%s", want, got)
			}
			again, err := registry.PreCommit(root, infraRoot)
			if err != nil || got != again {
				t.Fatalf("unstable rendering: %v", err)
			}
		})
	}
}

func TestPreCommitOnlyInfraExcludesTheExactDecoderAsset(t *testing.T) {
	registry := loadRegistry(t)
	marker, err := registry.ReadMarker(infraRoot)
	if err != nil {
		t.Fatal(err)
	}
	base := "      - id: check-added-large-files\n        args: [--maxkb=512]\n"
	consumer, err := renderPreCommit(worktreeSource{infraRoot}, marker, registry.rendering(marker), false)
	if err != nil || !strings.Contains(consumer, base+"      - id: check-case-conflict\n") {
		t.Fatalf("consumer large-file check changed: %v", err)
	}
	own, err := renderPreCommit(worktreeSource{infraRoot}, marker, registry.rendering(marker), true)
	if err != nil {
		t.Fatal(err)
	}
	_, rule, ok := strings.Cut(own, base+"        exclude: ")
	if !ok {
		t.Fatal("Infra's decoder asset exclusion is missing")
	}
	pattern, _, _ := strings.Cut(rule, "\n")
	if pattern != `^\.github/actions/images/bin/layer-cache-decoder-linux-amd64\Z` {
		t.Fatalf("wrong pre-commit exclusion for the decoder asset: %q", pattern)
	}
}

// The base layer's native-gap gate reaches every toolchain's rendering: it spells no {infra} or
// {links} placeholder, so its lines render byte for byte wherever the engine writes them.
func TestPreCommitRendersTheBaseNativeGapGate(t *testing.T) {
	registry := loadRegistry(t)
	base, err := os.ReadFile(infraRoot + "/scaffold/pre-commit/base.yaml")
	if err != nil {
		t.Fatal(err)
	}
	parts := []string{
		"- id: native-gap\n",
		"language: pygrep\n",
		"args: [--multiline, --negate]\n",
		"types: [file, text]\n",
		"(?x)\\A\n",
		"[ ]Native[ ]gap:\n",
	}
	for _, part := range parts {
		if !strings.Contains(string(base), part) {
			t.Errorf("the base layer lost %q", part)
		}
	}
	for toolchain, definition := range registry.Toolchains {
		if len(definition.Layers) == 0 {
			continue
		}
		t.Run(toolchain, func(t *testing.T) {
			files := maps.Clone(markedBy[toolchain])
			files[".keroack/project.toml"] = "[project]\nschema = 1\nname = \"demo\"\n"
			got, err := registry.PreCommit(trackedProject(t, files), infraRoot)
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range parts {
				if !strings.Contains(got, part) {
					t.Errorf("%s renders without %q", toolchain, part)
				}
			}
		})
	}
}

// A marker or tree the plan cannot vouch for fails the plan rather than being read some way.
func TestPlanFailsClosed(t *testing.T) {
	registry := loadRegistry(t)
	marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"
	cases := map[string]struct {
		marker string
		files  map[string]string
		link   string
	}{
		"unknown field":           {marker + "colour = \"blue\"\n", nil, ""},
		"capitalized field":       {marker + "Kind = \"python-library\"\n", nil, ""},
		"quoted schema":           {strings.Replace(marker, "schema = 1", "schema = \"1\"", 1) + "", nil, ""},
		"invalid name":            {strings.Replace(marker, "name = \"demo\"", "name = \"Demo\"", 1) + "", nil, ""},
		"two root toolchains":     {marker, map[string]string{"go.mod": "", "Cargo.toml": ""}, ""},
		"duplicate tool":          {marker + "[project.tools]\nlight = \"go go\"\n", nil, ""},
		"retired infra commit":    {marker + "infra-commit = \"" + strings.Repeat("a", 40) + "\"\n", nil, ""},
		"layered component":       {marker + "[components.app]\n", nil, ""},
		"component outside":       {marker + "[components.server]\npath = \"../server\"\n", nil, ""},
		"component without crate": {marker + "[components.server]\npath = \"server\"\n", nil, ""},
		"component of two toolchains": {marker + "[components.server]\npath = \"server\"\n",
			map[string]string{"server/Cargo.toml": "", "server/go.mod": ""}, ""},
		"component of a missing file": {marker + "[components.server]\npath = \"server/Cargo.toml\"\n", map[string]string{"server/go.mod": ""}, ""},
		"missing declared hook":       {marker + "[hooks]\npre-sync = \"tools/prepare.sh\"\n", nil, ""},
		"symlinked hook":              {marker + "", map[string]string{"elsewhere.sh": ""}, "tools/prepare-python-dependencies.sh"},
		"symlinked marker":            {"", map[string]string{"marker.toml": marker + ""}, ".keroack/project.toml"},
		"plain http artifact":         {marker + "" + artifact("tool.jar", "http://example.invalid/tool.jar", 1), nil, ""},
		"capitalized artifact":        {marker + "" + artifact("Tool.jar", "https://example.invalid/tool.jar", 1), nil, ""},
		"sizeless artifact":           {marker + "" + artifact("tool.jar", "https://example.invalid/tool.jar", 0), nil, ""},
		"duplicate artifact": {marker + "" + artifact("tool.jar", "https://example.invalid/a", 1) +
			artifact("tool.jar", "https://example.invalid/b", 1), nil, ""},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{}
			for path, text := range test.files {
				files[path] = text
			}
			if test.marker != "" {
				files[".keroack/project.toml"] = test.marker
			}
			for path, text := range files {
				_ = os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755)
				_ = os.WriteFile(filepath.Join(root, path), []byte(text), 0o644)
			}
			if test.link != "" {
				_ = os.MkdirAll(filepath.Dir(filepath.Join(root, test.link)), 0o755)
				target := map[bool]string{true: "../marker.toml", false: "../elsewhere.sh"}[strings.HasPrefix(test.link, ".keroack")]
				if err := os.Symlink(target, filepath.Join(root, test.link)); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := registry.Plan(root, infraRoot, "host", "linux")
			if err == nil {
				t.Fatalf("planned %+v", plan)
			}
			t.Log(err)
		})
	}
}

// testedProject is a Python workspace with a Go engine at its root and a Rust server beneath.
func testedProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for relative, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\n" +
			"[components.engine]\npath = \"go.mod\"\n[components.server]\npath = \"server\"\n",
		"pyproject.toml": pytestProject, "go.mod": "module demo\n", "server/Cargo.toml": "[workspace]\n",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, relative)), 0o755)
		if err := os.WriteFile(filepath.Join(root, relative), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestClassifyTakesTheMostSpecificClaim(t *testing.T) {
	got, err := loadRegistry(t).Classify(testedProject(t), []string{
		"tests/test_a.py", "tests/conftest.py", "tools/a.py", "provision/x_test.go", "provision/x.go",
		"provision/testdata/f.json", "server/tests/it.rs", "server/src/lib.rs", "README.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Classified{
		{"tests/test_a.py", "", "test"}, {"tests/conftest.py", "", "support"}, {"tools/a.py", "", "code"},
		{"provision/x_test.go", "engine", "test"}, {"provision/x.go", "engine", "code"},
		{"provision/testdata/f.json", "engine", "support"}, {"server/tests/it.rs", "server", "test"},
		{"server/src/lib.rs", "server", "code"}, {"README.md", "", "other"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
}

// Flutter runs integration_test/ only on a device and never beside unit tests, so neither a
// Flutter project nor a Flutter test component claims it as a test or a test's support: the
// project's rule leaves its files other, the component's takes them as code, as it takes every
// Dart file, and Test refuses a run naming one as unclaimed.
func TestFlutterPartsClaimNoIntegrationTest(t *testing.T) {
	registry := loadRegistry(t)
	component := [][2]string{{"packages/client/pubspec.yaml", flutterPubspec}, {"packages/client/pubspec.lock", "packages: {}\n"}}
	for _, part := range []struct {
		name, components, prefix string
		files                    [][2]string
		classes                  []string
	}{
		{"own", "", "", nil, []string{"test", "other", "other"}},
		{"component", "[components.client]\npath = \"packages/client\"\n" + fixtureModes, "packages/client/", component, []string{"test", "code", "code"}},
	} {
		t.Run(part.name, func(t *testing.T) {
			paths := []string{part.prefix + "test/a_test.dart", part.prefix + "integration_test/flow_test.dart", part.prefix + "integration_test/support/robot.dart"}
			files := slices.Clone(part.files)
			for _, path := range paths {
				files = append(files, [2]string{path, ""})
			}
			root := flutterProject(t, "linux", part.components, files)
			classified, err := registry.Classify(root, paths)
			if err != nil {
				t.Fatal(err)
			}
			var classes []string
			for _, entry := range classified {
				classes = append(classes, entry.Class)
			}
			if !slices.Equal(classes, part.classes) {
				t.Errorf("classified %+v, want %v", classified, part.classes)
			}
			_, err = registry.Test(root, "linux", paths[:2])
			if refused, ok := errors.AsType[Refused](err); !ok || refused.Reason != RefusedUnclaimed {
				t.Errorf("Test(%q) = %v, want it refused as unclaimed", paths[:2], err)
			}
		})
	}
}

func TestPythonToolchainsClassifyAndSelectIntegrationTests(t *testing.T) {
	registry := loadRegistry(t)
	hatch := "[tool.hatch.version]\npath = \"version.py\"\n"
	for _, toolchain := range []struct {
		name, project, component string
		capabilities             []string
	}{
		{"workspace", pytestProject, "", nil},
		{"library", pytestProject + hatch, "", nil},
		{"service", pytestProject + hatch, "", []string{}},
		{"component", pytestProject, "contracts", nil},
	} {
		t.Run(toolchain.name, func(t *testing.T) {
			root := t.TempDir()
			marker := "[project]\nschema = 1\nname = \"integration-fixture\"\n"
			if err := os.WriteFile(filepath.Join(root, "pyproject.toml"), []byte(toolchain.project), 0o644); err != nil {
				t.Fatal(err)
			}
			if toolchain.capabilities != nil {
				if err := os.WriteFile(filepath.Join(root, "docker-bake.json"), []byte(`{"target": {"service": {}}}`), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			prefix, runPath := "", "."
			if toolchain.component != "" {
				marker += fmt.Sprintf("[components.%s]\npath = %q\n", toolchain.component, toolchain.component)
				prefix, runPath = toolchain.component+"/", toolchain.component
				if err := os.MkdirAll(filepath.Join(root, toolchain.component), 0o755); err != nil {
					t.Fatal(err)
				}
				for required, text := range map[string]string{"pyproject.toml": pytestProject, "uv.lock": ""} {
					if err := os.WriteFile(filepath.Join(root, toolchain.component, required), []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(marker), 0o644); err != nil {
				t.Fatal(err)
			}
			var paths []string
			var want []Classified
			for _, file := range []struct{ path, class string }{
				{"tests/unit/test_existing.py", "test"},
				{"tests/fixture.py", "support"},
				{"integration/test_root.py", "test"},
				{"integration/walking-skeleton/test_bootstrap.py", "test"},
				{"integration/walking skeleton/test_bootstrap.py", "test"},
				{"integration/walking-skeleton/bootstrap.py", "code"},
				{"integration/walking-skeleton/helper.py", "code"},
				{"integration/walking-skeleton/not_test_bootstrap.py", "code"},
				{"integration/walking-skeleton/test_bootstrap.pyc", "other"},
				{"integration/README.md", "other"},
				{"integrations/test_bootstrap.py", "code"},
				{"unrelated/test_bootstrap.py", "code"},
			} {
				paths = append(paths, prefix+file.path)
				component := toolchain.component
				if file.class == "other" {
					component = ""
				}
				want = append(want, Classified{prefix + file.path, component, file.class})
			}
			classified, err := registry.Classify(root, paths)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(classified, want) {
				t.Errorf("classified integration paths as %+v, want %+v", classified, want)
			}
			files := []string{prefix + "integration/walking skeleton/test_bootstrap.py", prefix + "tests/unit/test_existing.py"}
			runs, err := registry.Test(root, "linux", files)
			if err != nil {
				t.Fatalf("native test selection refused an integration test: %v", err)
			}
			// A project's own part takes its toolchain's and options' capabilities, then the project's.
			capabilities := slices.Concat(toolchain.capabilities, []string{"python", "uv"})
			expected := []TestRun{{toolchain.component, runPath, []string{"uv sync --locked",
				"uv run --no-sync pytest -q -p no:cacheprovider -m '' -x 'integration/walking skeleton/test_bootstrap.py' 'tests/unit/test_existing.py'"}, "", capabilities, map[string]string{"KEROACK_TEST_MODES": "light", "KEROACK_TEST_SCOPE": cmp.Or(toolchain.component, "root")}}}
			if !reflect.DeepEqual(runs, expected) {
				t.Errorf("planned %+v, want %+v", runs, expected)
			}
			for _, file := range []string{"integration/walking-skeleton/bootstrap.py", "tests/fixture.py"} {
				if _, err := registry.Test(root, "linux", []string{prefix + file}); err == nil {
					t.Errorf("selected non-test %s", prefix+file)
				}
			}
		})
	}
}

func TestHeavyNativeSelectionRunsAnIntegrationTestAgainstItsProductionModule(t *testing.T) {
	for _, tool := range []string{"uv", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	root := t.TempDir()
	infra, err := filepath.Abs(infraRoot)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		".keroack/project.toml":                     "[project]\nschema = 1\nname = \"integration-fixture\"\nmodes = [\"heavy\"]\n",
		"conftest.py":                               "pytest_plugins = [\"keroack_pytest_modes\"]\n",
		"tests/test_unselected.py":                  "raise AssertionError('an unselected test was collected')\n",
		"integration/walking-skeleton/bootstrap.py": "ANSWER = 41\n",
		"integration/walking-skeleton/test_bootstrap.py": "from pathlib import Path\nfrom runpy import run_path\n\nimport pytest\n\n" +
			"@pytest.mark.heavy\ndef test_bootstrap():\n    answer = run_path(str(Path(__file__).with_name('bootstrap.py')))['ANSWER']\n" +
			"    assert answer == 42, 'bootstrap answer'\n",
	} {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"pyproject.toml", "uv.lock"} {
		text, err := os.ReadFile(filepath.Join(infra, "provision/internal/project/testdata/native-python-tests", name))
		if err != nil {
			t.Fatalf("read the locked pytest fixture's %s: %v", name, err)
		}
		// The project names Infra's plugin directory itself: a test run passes none of its caller's
		// variables but act's and the caches'.
		if name == "pyproject.toml" {
			text = append(text, fmt.Sprintf("pythonpath = [%q]\n", filepath.Join(infra, "tools", "pytest"))...)
		}
		if err := os.WriteFile(filepath.Join(root, name), text, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The nested project test resolves the host cache from Infra configuration.
	// In an offline lane, use the cache mounted for that lane.
	if os.Getenv("KEROACK_OFFLINE") == "1" {
		t.Setenv("KEROACK_CACHE_OFFLINE", "true")
		if cache := os.Getenv("UV_CACHE_DIR"); cache != "" {
			t.Setenv("KEROACK_CACHE_UV_PATH", cache)
		}
	}
	selected := func() ([]byte, error) {
		command := exec.Command("bash", filepath.Join(infra, "provision/packages.sh"), "project", "test", "--root", root,
			"--", "integration/walking-skeleton/test_bootstrap.py")
		command.Dir = root
		return command.CombinedOutput()
	}
	if output, err := selected(); err == nil || !strings.Contains(string(output), "AssertionError: bootstrap answer") {
		t.Fatalf("the selected integration test must fail its production assertion: %v\n%s", err, output)
	}
	if err := os.WriteFile(filepath.Join(root, "integration/walking-skeleton/bootstrap.py"), []byte("ANSWER = 42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := selected(); err != nil || !strings.Contains(string(output), "1 passed") {
		t.Fatalf("the selected integration test must pass corrected production code without collecting other tests: %v\n%s", err, output)
	}
}

// Each lane names its part's sync, which a run of its tests alone runs first: a component's is
// its own toolchain's.
func TestEachLaneNamesItsPartsSync(t *testing.T) {
	root, _ := filepath.Abs("testdata/python-components")
	plan, err := loadRegistry(t).Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		Lanes []struct {
			ID   string   `json:"id"`
			Sync []string `json:"sync"`
		} `json:"lanes"`
	}
	if err := json.Unmarshal(must(json.Marshal(plan)), &read); err != nil {
		t.Fatal(err)
	}
	synced := map[string][]string{}
	for _, planned := range read.Lanes {
		synced[planned.ID] = planned.Sync
	}
	want := map[string][]string{
		"quality": {"uv sync --locked"}, "test-python-heavy": {"uv sync --locked"},
		"quality-client": {"dart pub get --enforce-lockfile"}, "quality-tooling": {"npm ci --no-audit --no-fund"},
	}
	for id, sync := range want {
		if !slices.Equal(synced[id], sync) {
			t.Errorf("%s: %q", id, synced[id])
		}
	}
}

// A change reaches the part whose tests rule claims each path it changes, and every part with a
// path no rule claims, which any part's tests may read.
func TestAChangeReachesThePartsItsPathsBelongTo(t *testing.T) {
	registry, root := loadRegistry(t), testedProject(t)
	for _, test := range []struct {
		changed, reached []string
	}{
		{[]string{"provision/x.go"}, []string{"engine"}},
		{[]string{"tests/test_a.py"}, []string{""}},
		{[]string{"tools/a.py", "server/tests/it.rs", "server/src/lib.rs"}, []string{"", "server"}},
		{[]string{"provision/x.go", "README.md"}, []string{"", "engine", "server"}},
		{nil, []string{}},
	} {
		reached, err := registry.Affected(root, test.changed)
		if err != nil || !slices.Equal(reached, test.reached) {
			t.Errorf("%v reaches %q, %v", test.changed, reached, err)
		}
	}
}

func TestTestRunsEachPartsSyncThenItsTestsFromItsPath(t *testing.T) {
	registry, root := loadRegistry(t), testedProject(t)
	runs, err := registry.Test(root, "linux", []string{
		"server/tests/it.rs", "tests/test_a.py", "provision/x_test.go", "provision/y_test.go", "tests/test_b c.py",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []TestRun{
		// A Rust run takes the targets its rule's select gives the files.
		{"server", "server", []string{strings.NewReplacer("{selected}", "'tests/it.rs'", "{report}", registry.Reports["libtest"].Record).
			Replace(registry.Toolchains["rust"].Tests.selecting(registry.Toolchains["rust"].Tests.Run, true))}, registry.Reports["libtest"].Filter, []string{"jq", "rust", "sccache"}, map[string]string{"KEROACK_TEST_MODES": "light", "KEROACK_TEST_SCOPE": "server"}},
		// The project's own part takes the project's capabilities too.
		{"", ".", []string{"uv sync --locked",
			"uv run --no-sync pytest -q -p no:cacheprovider -m '' -x 'tests/test_a.py' 'tests/test_b c.py'"}, "", []string{"python", "uv"}, map[string]string{"KEROACK_TEST_MODES": "light", "KEROACK_TEST_SCOPE": "root"}},
		// Its run takes the packages its rule's select gives the files.
		{"engine", ".", []string{strings.NewReplacer("{selected}", "'provision/x_test.go' 'provision/y_test.go'", "{report}", registry.Reports["go"].Record, "{engine}", `"$KEROACK_ENGINE"`).
			Replace(registry.Toolchains["go"].Tests.selecting(registry.Toolchains["go"].Tests.Run, true))}, registry.Reports["go"].Filter, []string{"go", "golangci-lint", "jq"}, map[string]string{"KEROACK_TEST_MODES": "light", "KEROACK_TEST_SCOPE": "engine"}},
	}
	if len(runs) != len(want) {
		t.Fatalf("%+v", runs)
	}
	for index := range want {
		if !reflect.DeepEqual(runs[index], want[index]) {
			t.Errorf("run %d: %+v", index, runs[index])
		}
	}
	if _, err := registry.Test(root, "linux", []string{"tools/a.py"}); err == nil {
		t.Error("planned a run of code that is no test")
	}
}

func TestGlobsSpanDirectoriesOnlyWithTwoStars(t *testing.T) {
	for glob, cases := range map[string]map[string]bool{
		"**/*.py":             {"a.py": true, "x/y/a.py": true, "a.pyc": false, "aXpy": false},
		"tests/**":            {"tests/a": true, "tests/a/b": true, "test/a": false},
		"*_test.go":           {"b_test.go": true, "a/b_test.go": false},
		"test/**/*_test.dart": {"test/a_test.dart": true, "test/x/a_test.dart": true, "lib/a_test.dart": false},
		"src/?.rs":            {"src/a.rs": true, "src/ab.rs": false, "src/a/b.rs": false},
	} {
		for path, want := range cases {
			if got := globPattern(glob).MatchString(path); got != want {
				t.Errorf("%s matching %s: %v", glob, path, got)
			}
		}
	}
}

func artifact(name, url string, size int) string {
	return fmt.Sprintf("[[artifacts]]\nname = %q\nurl = %q\nsha256 = %q\nsize = %d\n", name, url, strings.Repeat("a", 64), size)
}

func TestArtifactsAreDeclaredByNameURLDigestAndSize(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	declared := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" +
		artifact("tool-1.2.jar", "https://example.invalid/tool-1.2.jar", 3)
	if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(declared), 0o644); err != nil {
		t.Fatal(err)
	}
	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []Artifact{{Name: "tool-1.2.jar", URL: "https://example.invalid/tool-1.2.jar", SHA256: strings.Repeat("a", 64), Size: 3}}
	if !slices.Equal(marker.Artifacts, want) {
		t.Errorf("read %v", marker.Artifacts)
	}
}

func TestTheMapCheckReportsWhereTheMapDriftsFromTheTree(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755)
		if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		command := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	git("init", "-q")
	for _, file := range []string{"src/demo/__init__.py", "tests/test_demo.py", ".github/workflows/quality.yaml", "README.md"} {
		write(file, "x\n")
	}
	write("AGENTS.md", "## Validation\n\n- `nowhere/`: text outside the map.\n\n## Repository map\n\n"+
		"- `src/demo/`: the package; `docs/elsewhere.md` names a file outside the tree.\n- `tests/`: the tests.\n\n## Notes\n")
	git("add", "-A")
	check := func(want ...string) {
		t.Helper()
		problems, err := CheckMap(root)
		if err != nil || !slices.Equal(problems, want) {
			t.Fatalf("problems %q %v, want %q", problems, err, want)
		}
	}
	check()
	write("tools/run.sh", "x\n")
	git("add", "tools/run.sh")
	check("the map names nothing under tools/")
	write("AGENTS.md", "## Repository map\n\n- `src/demo/`: the package.\n- `tests/gone.py`: gone.\n- `tools/`: scripts.\n")
	check("the map names tests/gone.py, which does not exist")
	write("AGENTS.md", "# Agent instructions\n")
	check("AGENTS.md has no ## Repository map")
}

// A mode's Chrome entries deal only the test files that hold its tests: no entry of a mode runs a
// share that holds none, while the light entries deal every test file.
func TestAModesWebSharesDealOnlyTheFilesHoldingItsTests(t *testing.T) {
	registry := loadRegistry(t)
	files := [][2]string{{"test/heavy_test.dart", "@Tags(['heavy'])\nlibrary;\n"},
		{"test/named_test.dart", "void main() => test('heavy lifting', () {});\n"}}
	for number := range 25 {
		files = append(files, [2]string{fmt.Sprintf("test/case%02d_test.dart", number), ""})
	}
	plan, err := registry.Plan(flutterProject(t, "web", "", files), infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	dealt := map[string][]string{}
	for _, planned := range plan.Lanes {
		if planned.Platform == "web" && planned.ID != "build-web" {
			dealt[planned.Mode] = append(dealt[planned.Mode], shared(planned.Tests[0])...)
		}
	}
	if len(dealt["light"]) != 27 || !slices.Equal(dealt["heavy"], []string{"test/heavy_test.dart"}) {
		t.Errorf("light deals %d files, heavy %v", len(dealt["light"]), dealt["heavy"])
	}
}

// Each planned lane's id is its own: a component named as the root toolchain's extra lane would plan
// that lane's ids twice, which selection, matching the first, would confuse, so the plan fails.
func TestAPlanRefusesALaneIdTwoLanesWouldShare(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/rust-workspace")); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, ".keroack", "project.toml")
	text := string(must(os.ReadFile(marker))) + "\n[components.rust]\npath = \"tools\"\n"
	if err := os.WriteFile(marker, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"tools/pyproject.toml": pytestProject, "tools/uv.lock": "", "tools/tests/test_a.py": ""} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.Plan(root, infraRoot, "hosted", "linux"); err == nil || !strings.Contains(err.Error(), "quality-rust") {
		t.Errorf("a plan with two quality-rust lanes: %v", err)
	}
}

// A mode's Chrome entries keep every file whose tests the mode's find pattern cannot rule out:
// tags passed by name, and any file beside a helper that declares the mode's tags.
func TestAModesWebSharesKeepTheFilesWhoseModeTheTextLeavesOpen(t *testing.T) {
	registry := loadRegistry(t)
	dealt := func(files ...[2]string) map[string][]string {
		t.Helper()
		plan, err := registry.Plan(flutterProject(t, "web", "", files), infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		dealt := map[string][]string{}
		for _, planned := range plan.Lanes {
			if planned.Platform == "web" && planned.ID != "build-web" {
				dealt[planned.Mode] = append(dealt[planned.Mode], shared(planned.Tests[0])...)
			}
		}
		return dealt
	}
	named := dealt([2]string{"test/named_test.dart", "const heavyTags = ['heavy'];\nvoid main() => test('x', () {}, tags: heavyTags);\n"},
		[2]string{"test/plain_test.dart", "void main() => test('y', () {});\n"})
	if !slices.Equal(named["heavy"], []string{"test/named_test.dart"}) {
		t.Errorf("tags by name: heavy deals %v", named["heavy"])
	}
	// Any tags expression but literals leaves the mode open: a call, a qualified name, a list
	// holding either, an external helper's; literals alone rule it out.
	open := dealt([2]string{"test/called_test.dart", "void main() => test('x', () {}, tags: modeTags());\n"},
		[2]string{"test/qualified_test.dart", "void main() => test('x', () {}, tags: lib.heavyTags);\n"},
		[2]string{"test/listed_test.dart", "void main() => test('x', () {}, tags: ['slow', modes.heavy]);\n"},
		[2]string{"test/literal_test.dart", "void main() => test('x', () {}, tags: ['slow', 'web']);\n"},
		[2]string{"test/direct_test.dart", "void main() => test('x', () {}, tags: ['heavy']);\n"})
	if !slices.Equal(open["heavy"], []string{"test/called_test.dart", "test/direct_test.dart", "test/listed_test.dart", "test/qualified_test.dart"}) {
		t.Errorf("tags by expression: heavy deals %v", open["heavy"])
	}
	helped := dealt([2]string{"test/support/heavy.dart", "void heavyTest(String name, void Function() body) => test(name, body, tags: ['heavy']);\n"},
		[2]string{"test/helped_test.dart", "void main() => heavyTest('x', () {});\n"},
		[2]string{"test/plain_test.dart", "void main() => test('y', () {});\n"})
	if !slices.Equal(helped["heavy"], []string{"test/helped_test.dart", "test/plain_test.dart"}) || len(helped["contract"]) != 0 {
		t.Errorf("a helper's tags: heavy deals %v, contract %v", helped["heavy"], helped["contract"])
	}
}

// A Linux host's plan holds only lanes act runs there, each run by act: another platform's wait
// for its own host.
func TestALinuxHostPlanRunsOnlyWhatActRuns(t *testing.T) {
	registry := loadRegistry(t)
	markers, _ := filepath.Glob("testdata/*/.keroack/project.toml")
	for _, marker := range markers {
		root, _ := filepath.Abs(filepath.Dir(filepath.Dir(marker)))
		plan, err := registry.Plan(root, infraRoot, "host", "linux")
		if err != nil {
			t.Fatal(err)
		}
		for _, lane := range plan.Lanes {
			if lane.host != "linux" || !strings.Contains(lane.Run, "git act") {
				t.Errorf("%s on Linux runs %s, a %s lane, by %q", filepath.Base(root), lane.ID, lane.host, lane.Run)
			}
		}
	}
}

// A Web entry runs, of its share, the files its lane's selection names: its whole share where the
// lane runs every test, none where the selection names none of its files.
func TestAWebEntryRunsTheShareOfItsSelection(t *testing.T) {
	registry := loadRegistry(t)
	modes := "@Tags(['heavy'])\nlibrary;\n"
	files := [][2]string{{"test/a b_test.dart", modes}, {"test/c_test.dart", modes}}
	plan, err := registry.Plan(flutterProject(t, "linux web", "", files), infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	entry := lane(plan, "test-flutter-heavy-web-shard-1")
	if entry == nil {
		t.Fatal("no heavy Web entry")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "flutter"), []byte("#!/bin/bash\nfor word; do [[ $word == *_test.dart ]] && echo \"$word\"; done; exit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_REPORT", filepath.Join(t.TempDir(), "report.json"))
	for selected, want := range map[string]string{"": "test/a b_test.dart\ntest/c_test.dart\n",
		"'test/c_test.dart' 'test/other_test.dart'": "test/c_test.dart\n", "'test/other_test.dart'": ""} {
		command := strings.NewReplacer("{selected}", selected, "{report}", "").Replace(entry.Tests[0])
		output, err := exec.Command("bash", "-euo", "pipefail", "-c", command).Output()
		if err != nil || string(output) != want {
			t.Errorf("selecting %q ran %q, %v", selected, output, err)
		}
	}
}

func TestNativeNoTestsSemanticsBelongToThePlannedReport(t *testing.T) {
	registry := loadRegistry(t)
	text, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"-1", "128"} {
		if _, err := ReadRegistry(strings.NewReader(strings.Replace(string(text), "no-tests-exit = 79", "no-tests-exit = "+code, 1))); err == nil {
			t.Errorf("accepted invalid native no-tests exit %s", code)
		}
	}
	for _, fixture := range []string{"dart-tui", "flutter-web", "flutter-components"} {
		root, _ := filepath.Abs("testdata/" + fixture)
		plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		for _, lane := range plan.Lanes {
			if len(lane.Tests) == 0 || lane.Report != registry.Reports["dart"].Filter {
				continue
			}
			data, _ := json.Marshal(lane)
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["no_tests_exit"] != float64(79) {
				t.Fatalf("%s/%s lost the runner's native no-tests declaration", fixture, lane.ID)
			}
			for _, command := range lane.Tests {
				if strings.Contains(command, "-eq 79") {
					t.Fatalf("%s still hides original native exits: %s", lane.ID, command)
				}
			}
		}
	}
}

func TestEstateExecutionPlansOnlyWhatALinuxJobContainerRuns(t *testing.T) {
	registry := loadRegistry(t)
	markers, _ := filepath.Glob("testdata/*/.keroack/project.toml")
	for _, path := range markers {
		root, _ := filepath.Abs(filepath.Dir(filepath.Dir(path)))
		t.Run("fixture/"+filepath.Base(root), func(t *testing.T) {
			hosted, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			estate, err := registry.Plan(root, infraRoot, "estate", "linux")
			if err != nil {
				t.Fatalf("estate plan: %v", err)
			}
			if estate.MaxParallel != 1 || estate.ExpectedLanes != len(estate.Lanes) {
				t.Errorf("max_parallel=%d expected_lanes=%d len(lanes)=%d, want 1 and equal",
					estate.MaxParallel, estate.ExpectedLanes, len(estate.Lanes))
			}
			plannedByID := map[string]Planned{}
			for _, planned := range estate.Lanes {
				plannedByID[planned.ID] = planned
				if planned.host != "linux" {
					t.Errorf("%s runs non-linux host %q", planned.ID, planned.host)
				}
				if planned.Placement == "self-hosted" || planned.Job == "host-lane" {
					t.Errorf("%s keeps self-hosted placement=%q job=%q", planned.ID, planned.Placement, planned.Job)
				}
				if planned.Mode == "e2e" || planned.Mode == "billable" || planned.Mode == "quarantine" {
					t.Errorf("%s runs deferred mode %q under estate", planned.ID, planned.Mode)
				}
				tcName := toolchainName(registry, planned.toolchain)
				if tcName == "node-tests" && len(planned.Tests) > 0 {
					t.Errorf("%s keeps node-tests lane under estate without tag exclusion", planned.ID)
				}
				if planned.ModeCheck != "" {
					t.Errorf("%s keeps mode_check under estate: %q", planned.ID, planned.ModeCheck)
				}
				if len(planned.Tests) > 0 && tcName != "" {
					for _, command := range planned.Tests {
						assertEstateRunnerExclusion(t, planned.ID, tcName, planned.Mode, command)
					}
				}
				if slices.Contains(planned.Capabilities, "docker") {
					t.Errorf("%s provisions docker capability: %v", planned.ID, planned.Capabilities)
				}
				if planned.Confine != nil && planned.Confine.Offline {
					t.Errorf("%s keeps offline confinement under estate: %+v", planned.ID, planned.Confine)
				}
			}
			var wantDeferred []string
			for _, ref := range hosted.Lanes {
				shouldDefer := ref.host != "linux" || ref.Placement == "self-hosted" ||
					ref.Mode == "e2e" || ref.Mode == "billable" || ref.Mode == "quarantine" ||
					(toolchainName(registry, ref.toolchain) == "node-tests" && len(ref.Tests) > 0) ||
					slices.Contains(ref.Capabilities, "docker")
				if shouldDefer {
					wantDeferred = append(wantDeferred, ref.ID)
					if _, kept := plannedByID[ref.ID]; kept {
						t.Errorf("%s was planned instead of deferred", ref.ID)
					}
					continue
				}
				got, ok := plannedByID[ref.ID]
				if !ok {
					t.Errorf("%s was unexpectedly missing from estate plan", ref.ID)
					continue
				}
				if got.ModeCheck == ref.ModeCheck && ref.ModeCheck != "" {
					t.Errorf("%s did not drop hosted mode_check under estate", ref.ID)
				}
				if ref.Confine != nil && ref.Confine.ReadOnly && (got.Confine == nil || !got.Confine.ReadOnly) {
					t.Errorf("%s lost read_only confinement: %+v", ref.ID, got.Confine)
				}
			}
			if !slices.Equal(estate.Deferred, wantDeferred) {
				t.Errorf("deferred %v, want %v", estate.Deferred, wantDeferred)
			}
		})
	}

	t.Run("defers e2e and docker lanes including sync and keeps plans with all tests deferred", func(t *testing.T) {
		e2eDocker := trackedProject(t, map[string]string{
			".keroack/project.toml": marker(
				`modes = ["heavy", "host", "e2e", "billable", "quarantine"]`,
				"[project.tools]",
				`heavy = "docker"`,
				`host = "docker"`,
			),
			"pyproject.toml":     pytestProject,
			"uv.lock":            "",
			"tests/test_unit.py": "def test_ok():\n    assert True\n",
		})
		estate, err := registry.Plan(e2eDocker, infraRoot, "estate", "macos")
		if err != nil {
			t.Fatal(err)
		}
		if estate.MaxParallel != 1 {
			t.Errorf("estate on macos host gave max_parallel=%d, want 1", estate.MaxParallel)
		}
		if light := lane(estate, "quality-python"); light == nil || light.Confine == nil || !light.Confine.ReadOnly || light.Confine.Offline || len(light.Confine.Writable) == 0 {
			t.Errorf("quality-python confinement = %+v, want read_only without offline", light)
		}
		// Overlapping deferral causes (host placement + docker capability) must list a deferred lane once,
		// alongside billable and quarantine lanes.
		if want := []string{"test-python-heavy", "test-python-host", "test-python-e2e", "test-python-billable", "test-python-quarantine"}; !slices.Equal(estate.Deferred, want) {
			t.Errorf("deferred %v, want %v", estate.Deferred, want)
		}
		for _, id := range estate.Deferred {
			if lane(estate, id) != nil {
				t.Errorf("deferred lane %s still planned", id)
			}
		}
		for _, deferredRun := range []Run{
			{Trigger: "candidate", Lane: "test-python-quarantine"},
			{Trigger: "release", Lane: "test-python-billable", Granted: true},
		} {
			scoped, err := registry.Plan(e2eDocker, infraRoot, "estate", "linux")
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.Scope(e2eDocker, scoped, deferredRun); err == nil || !strings.Contains(err.Error(), "planned here") {
				t.Errorf("estate Scope(%+v) succeeded instead of refusing: err=%v lanes=%v", deferredRun, err, scoped.Lanes)
			}
		}

		// R88-03 & R88-04: project-wide sync = "docker" with tracked tests defers every lane (including
		// command-only quality, whose sync commands need Docker) instead of stripping the capability or
		// aborting the plan when every testing lane is deferred.
		syncDocker := trackedProject(t, map[string]string{
			".keroack/project.toml": marker(`modes = ["host"]`, "[project.tools]", `sync = "docker"`),
			"go.mod":                "module example.com/demo\n\ngo 1.27\n",
			"demo_test.go":          "package demo\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n",
		})
		hostedSync, err := registry.Plan(syncDocker, infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		if q := lane(hostedSync, "quality"); q == nil || !slices.Contains(q.Capabilities, "docker") {
			t.Fatalf("hosted baseline quality capabilities = %+v, want docker", q)
		}
		estateSync, err := registry.Plan(syncDocker, infraRoot, "estate", "linux")
		if err != nil {
			t.Fatalf("estate plan aborted when sync needed docker: %v", err)
		}
		if len(estateSync.Lanes) != 0 {
			t.Errorf("estate kept lanes whose sync needs docker: %+v", estateSync.Lanes)
		}
		if want := []string{"quality-go", "quality", "test-go-host"}; !slices.Equal(estateSync.Deferred, want) {
			t.Errorf("sync = docker deferred %v, want %v", estateSync.Deferred, want)
		}

		// R88-04: when every testing lane is deferred under estate (light needs docker, host is
		// self-hosted), command-only lanes without docker remain planned alongside named deferrals.
		testsDeferred := trackedProject(t, map[string]string{
			".keroack/project.toml": marker(`modes = ["host"]`, "[project.tools]", `light = "docker"`),
			"go.mod":                "module example.com/demo\n\ngo 1.27\n",
			"demo_test.go":          "package demo\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n",
		})
		estateTestsDeferred, err := registry.Plan(testsDeferred, infraRoot, "estate", "linux")
		if err != nil {
			t.Fatalf("estate plan aborted when all testing lanes were deferred: %v", err)
		}
		if lane(estateTestsDeferred, "quality") == nil {
			t.Errorf("estate dropped command-only quality lane: lanes=%v", estateTestsDeferred.Lanes)
		}
		if want := []string{"quality-go", "test-go-host"}; !slices.Equal(estateTestsDeferred.Deferred, want) {
			t.Errorf("all tests deferred = %v, want %v", estateTestsDeferred.Deferred, want)
		}

		// Component sync = "docker" defers that component's lanes (including its part with tracked tests)
		// while retaining root's unaffected lanes.
		compSyncDocker := trackedProject(t, map[string]string{
			".keroack/project.toml": marker("[components.part]", `path = "part"`, "[components.part.tools]", `sync = "docker"`),
			"go.mod":                "module example.com/demo\n\ngo 1.27\n",
			"demo_test.go":          "package demo\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n",
			"part/pyproject.toml":   pytestProject,
			"part/uv.lock":          "",
			"part/tests/test_a.py":  "def test_ok():\n    assert True\n",
		})
		estateComp, err := registry.Plan(compSyncDocker, infraRoot, "estate", "linux")
		if err != nil {
			t.Fatalf("estate component sync docker failed: %v", err)
		}
		if lane(estateComp, "quality") == nil || lane(estateComp, "quality-go") == nil {
			t.Errorf("estate dropped unaffected root lanes: %+v", estateComp.Lanes)
		}
		if !slices.Equal(estateComp.Deferred, []string{"quality-part"}) {
			t.Errorf("component sync docker deferred %v, want [quality-part]", estateComp.Deferred)
		}

		// Absence of any configured testing target for tracked tests is still refused under estate.
		uncovered := trackedProject(t, map[string]string{
			".keroack/project.toml": marker(),
			"pubspec.yaml":          dartPubspec + "platforms:\n  web:\n",
			"test/x_test.dart":      "void main() {}\n",
		})
		if _, err := registry.Plan(uncovered, infraRoot, "estate", "linux"); err == nil ||
			!strings.Contains(err.Error(), "holds tests and no lane runs them") {
			t.Errorf("estate accepted uncovered tests without any configured testing target: %v", err)
		}
	})

	t.Run("container execution regardless of host flag", func(t *testing.T) {
		root, _ := filepath.Abs("testdata/dart-tui")
		estate, err := registry.Plan(root, infraRoot, "estate", "macos")
		if err != nil {
			t.Fatal(err)
		}
		if lane(estate, "verify-linux") == nil {
			t.Errorf("estate on macos host should still plan verify-linux")
		}
		if verify := lane(estate, "verify-linux"); verify == nil || strings.Contains(verify.Run, "project run") {
			t.Errorf("verify-linux under estate rewrote Run to native: %+v", verify)
		}
		if !slices.Contains(estate.Deferred, "verify-macos") || !slices.Contains(estate.Deferred, "test-heavy-macos") {
			t.Errorf("estate on macos host failed to defer macos lanes: %v", estate.Deferred)
		}
	})

	t.Run("existing executions preserve confinement and self-hosted lanes", func(t *testing.T) {
		root, _ := filepath.Abs("testdata/dart-tui")
		for _, execution := range []string{"hosted", "act", "host"} {
			plan, err := registry.Plan(root, infraRoot, execution, "linux")
			if err != nil {
				t.Fatal(err)
			}
			if host := lane(plan, "test-host-linux"); host == nil || host.Placement != "self-hosted" {
				t.Errorf("%s dropped self-hosted lane test-host-linux: %+v", execution, host)
			}
			if verify := lane(plan, "verify-linux"); verify == nil || verify.Confine == nil || !verify.Confine.Offline {
				t.Errorf("%s dropped offline confinement on verify-linux: %+v", execution, verify)
			}
		}
	})

	t.Run("unknown execution error names all four", func(t *testing.T) {
		root, _ := filepath.Abs("testdata/python-service")
		_, err := registry.Plan(root, infraRoot, "cloud", "linux")
		if err == nil {
			t.Fatal("accepted unknown execution")
		}
		for _, execution := range []string{"act", "estate", "host", "hosted"} {
			if !strings.Contains(err.Error(), execution) {
				t.Errorf("unknown execution error %q omits %q", err.Error(), execution)
			}
		}
	})

	t.Run("defers node-tests component under estate while keeping hosted act and host", func(t *testing.T) {
		nodeRoot := trackedProject(t, map[string]string{
			".keroack/project.toml": marker("[components.ui]", `path = "ui"`, `modes = ["contract", "e2e"]`),
			"go.mod":                "module example.com/demo\n\ngo 1.27\n",
			"demo_test.go":          "package demo\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n",
			"ui/package.json":       `{"name":"ui"}` + "\n",
			"ui/package-lock.json":  `{"name":"ui","lockfileVersion":3}` + "\n",
			"ui/a.test.js":          "test('light: ok', () {});\n",
		})
		estate, err := registry.Plan(nodeRoot, infraRoot, "estate", "linux")
		if err != nil {
			t.Fatal(err)
		}
		if lane(estate, "quality-ui") != nil || lane(estate, "test-ui-contract") != nil {
			t.Errorf("estate kept node-tests lanes without tag exclusion: %+v", estate.Lanes)
		}
		if want := []string{"quality-ui", "test-ui-contract", "test-ui-e2e"}; !slices.Equal(estate.Deferred, want) {
			t.Errorf("estate node-tests deferred = %v, want %v", estate.Deferred, want)
		}
		for _, deferredID := range []string{"quality-ui", "test-ui-contract"} {
			scoped, err := registry.Plan(nodeRoot, infraRoot, "estate", "linux")
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.Scope(nodeRoot, scoped, Run{Trigger: "candidate", Lane: deferredID}); err == nil || !strings.Contains(err.Error(), "planned here") {
				t.Errorf("estate accepted single-lane dispatch for %s: err=%v lanes=%v", deferredID, err, scoped.Lanes)
			}
		}
		for _, execution := range []string{"hosted", "act", "host"} {
			kept, err := registry.Plan(nodeRoot, infraRoot, execution, "linux")
			if err != nil {
				t.Fatal(err)
			}
			if lane(kept, "quality-ui") == nil || lane(kept, "test-ui-contract") == nil {
				t.Errorf("%s dropped node-tests lanes: %+v", execution, kept.Lanes)
			}
		}
	})
}

func toolchainName(registry *Registry, target *Toolchain) string {
	for name, candidate := range registry.Toolchains {
		if candidate == target {
			return name
		}
	}
	return ""
}

func assertEstateRunnerExclusion(t *testing.T, laneID, toolchain, mode, command string) {
	t.Helper()
	// Unwrap only exact shard / batching headers when present so filenames inside share=()
	// never satisfy prefix checks.
	trimmed := command
	if _, after, ok := strings.Cut(trimmed, `; fi; `); ok && strings.HasPrefix(trimmed, "share=(") {
		trimmed = after
	}
	if _, after, ok := strings.Cut(trimmed, `elif (( ${#group[@]} || ! ran )); then `); ok && strings.HasPrefix(trimmed, "shopt -s lastpipe; ") {
		trimmed = after
	}
	switch toolchain {
	case "python", "python-tests":
		prefixes := map[string]string{
			"light":    "uv run --offline --no-sync pytest -p no:cacheprovider -m 'not contract and not heavy and not host and not e2e and not billable and not quarantine' ",
			"contract": "uv run --offline --no-sync pytest -p no:cacheprovider -m '((contract and not billable) or cassette) and not heavy and not host and not e2e and not billable and not quarantine' ",
			"heavy":    "uv run --no-sync pytest -p no:cacheprovider --reruns 1 --durations=25 -m 'heavy and not host and not e2e and not billable and not quarantine' ",
		}
		if want := prefixes[mode]; want == "" || !strings.HasPrefix(trimmed, want) {
			t.Errorf("%s (%s) python command = %q, want prefix %q", laneID, mode, trimmed, want)
		}
	case "dart", "dart-tests":
		want := `dart test --exclude-tags "e2e || billable || quarantine" `
		if !strings.HasPrefix(trimmed, want) {
			t.Errorf("%s (%s) dart command = %q, want prefix %q", laneID, mode, trimmed, want)
		}
	case "flutter", "flutter-tests":
		wantVM := `flutter test --exclude-tags "e2e || billable || quarantine" `
		wantWeb := `CHROME_EXECUTABLE=chrome flutter test --exclude-tags "e2e || billable || quarantine" `
		if !strings.HasPrefix(trimmed, wantVM) && !strings.HasPrefix(trimmed, wantWeb) {
			t.Errorf("%s (%s) flutter command = %q, want prefix %q or %q", laneID, mode, trimmed, wantVM, wantWeb)
		}
	case "rust":
		prefixes := map[string]string{
			"light":    "cargo test --workspace --locked --offline --message-format=json -- --skip e2e_ --skip billable --skip quarantine_ ",
			"contract": "cargo test --workspace --locked --offline --message-format=json -- --ignored contract_ --skip host_ --skip e2e_ --skip billable --skip quarantine_ ",
			"heavy":    `cargo test --locked --message-format=json "${group[@]}" -- --ignored --skip contract_ --skip host_ --skip e2e_ --skip billable --skip quarantine_ `,
		}
		if want := prefixes[mode]; want == "" || !strings.HasPrefix(trimmed, want) {
			t.Errorf("%s (%s) rust command = %q, want prefix %q", laneID, mode, trimmed, want)
		}
	case "go":
		prefixes := map[string]string{
			"light":    "go test -count=1 -short -skip '^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)' ",
			"contract": "go test -count=1 -skip '^Test(E2E|Billable|Quarantine)' -run ",
			"heavy":    "go test -count=1 -skip '^Test(E2E|Billable|Quarantine)' -run ",
		}
		if want := prefixes[mode]; want == "" || !strings.HasPrefix(trimmed, want) {
			t.Errorf("%s (%s) go command = %q, want prefix %q", laneID, mode, trimmed, want)
		}
	case "cmake":
		prefixes := map[string]string{
			"light":    "ctest --preset default -LE 'contract|heavy|host|e2e|billable|quarantine' ",
			"contract": "ctest --preset default -L contract -LE 'heavy|host|e2e|billable|quarantine' ",
			"heavy":    "ctest --preset default -L heavy -LE 'host|e2e|billable|quarantine' ",
		}
		if want := prefixes[mode]; want == "" || !strings.HasPrefix(trimmed, want) {
			t.Errorf("%s (%s) cmake command = %q, want prefix %q", laneID, mode, trimmed, want)
		}
	default:
		t.Errorf("%s uses unexpected test toolchain %q under estate: %s", laneID, toolchain, command)
	}
}

func TestEstateOmitsModeCheckAndExcludesDeferredAtRunnerWhileHostedAndActProveDeclarations(t *testing.T) {
	registry := loadRegistry(t)
	cmakeLists := "cmake_minimum_required(VERSION 3.24)\nproject(demo)\nenable_testing()\n"
	cmakePresets := `{"version":3,"configurePresets":[{"name":"default","binaryDir":"build"}]}` + "\n"
	for _, tc := range []struct {
		name, laneID string
		files        map[string]string
		extraModes   string
		extraLanes   []string
	}{
		{
			name:   "python",
			laneID: "quality-python",
			files: map[string]string{
				"pyproject.toml":  pytestProject,
				"uv.lock":         "",
				"tests/test_a.py": "def test_ok():\n    assert True\n",
			},
			extraModes: `"contract", "heavy"`,
			extraLanes: []string{"test-python-contract", "test-python-heavy"},
		},
		{
			name:   "dart",
			laneID: "verify-linux",
			files: map[string]string{
				"pubspec.yaml":     dartPubspec + "platforms:\n  linux:\n",
				"pubspec.lock":     "",
				"test/a_test.dart": "void main() {}\n",
			},
			extraModes: `"contract", "heavy"`,
			extraLanes: []string{"test-contract-linux", "test-heavy-linux"},
		},
		{
			name:   "flutter-vm-and-web",
			laneID: "quality-flutter",
			files: map[string]string{
				"pubspec.yaml":     flutterPubspec,
				"pubspec.lock":     "",
				"web/index.html":   "",
				"test/a_test.dart": "void main() {}\n",
				"test/c_test.dart": "@Tags(['contract'])\nlibrary;\nvoid main() {}\n",
				"test/h_test.dart": "@Tags(['heavy'])\nlibrary;\nvoid main() {}\n",
			},
			extraModes: `"contract", "heavy"`,
			extraLanes: []string{"test-flutter-contract", "test-flutter-heavy", "test-flutter-light-web-shard-1", "test-flutter-contract-web-shard-1", "test-flutter-heavy-web-shard-1"},
		},
		{
			name:   "go",
			laneID: "quality-go",
			files: map[string]string{
				"go.mod":       "module example.com/demo\n\ngo 1.27\n",
				"demo_test.go": "package demo\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n",
			},
			extraModes: `"contract", "heavy"`,
			extraLanes: []string{"test-go-contract", "test-go-heavy"},
		},
		{
			name:   "rust",
			laneID: "quality-rust",
			files: map[string]string{
				"Cargo.toml":      "[package]\nname = \"demo\"\nversion = \"0.1.0\"\nedition = \"2024\"\n",
				"Cargo.lock":      "",
				"tests/a_test.rs": "#[test]\nfn ok() {}\n",
			},
			extraModes: `"contract", "heavy"`,
			extraLanes: []string{"test-rust-contract", "test-rust-heavy"},
		},
		{
			name:   "cmake",
			laneID: "quality-cmake",
			files: map[string]string{
				"CMakeLists.txt":    cmakeLists,
				"CMakePresets.json": cmakePresets,
				"tests/a_test.cpp":  "int main() { return 0; }\n",
			},
			extraModes: `"contract", "heavy"`,
			extraLanes: []string{"test-cmake-contract", "test-cmake-heavy"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := maps.Clone(tc.files)
			files[".keroack/project.toml"] = marker("modes = [" + tc.extraModes + ", \"e2e\", \"billable\", \"quarantine\"]")
			root := trackedProject(t, files)
			estate, err := registry.Plan(root, infraRoot, "estate", "linux")
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range append([]string{tc.laneID}, tc.extraLanes...) {
				planned := lane(estate, id)
				if planned == nil {
					t.Fatalf("estate dropped %s: lanes=%+v deferred=%v", id, estate.Lanes, estate.Deferred)
				}
				if planned.ModeCheck != "" {
					t.Errorf("%s keeps mode_check under estate: %q", id, planned.ModeCheck)
				}
				if len(planned.Tests) == 0 {
					t.Errorf("%s has empty tests under estate", id)
				}
				for _, command := range planned.Tests {
					assertEstateRunnerExclusion(t, id, toolchainName(registry, planned.toolchain), planned.Mode, command)
				}
			}
			hosted, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			actPlan, err := registry.Plan(root, infraRoot, "act", "linux")
			if err != nil {
				t.Fatal(err)
			}
			hLight, aLight := lane(hosted, tc.laneID), lane(actPlan, tc.laneID)
			if hLight == nil || hLight.ModeCheck == "" || aLight == nil || aLight.ModeCheck != hLight.ModeCheck {
				t.Fatalf("hosted/act light mode_check changed or missing: hosted=%v act=%v", hLight, aLight)
			}
			if hHeavy := lane(hosted, tc.extraLanes[1]); hHeavy != nil && slices.Equal(hHeavy.Tests, lane(estate, tc.extraLanes[1]).Tests) && tc.name == "dart" {
				t.Errorf("dart estate heavy tests matched hosted without --exclude-tags")
			}
		})
	}
}

func TestEstateWebShardPreservesFilenamesHoldingRunnerTextAndInsertsExclusionAtStart(t *testing.T) {
	registry := loadRegistry(t)
	root := trackedProject(t, map[string]string{
		".keroack/project.toml":                marker(`modes = ["contract", "e2e"]`),
		"pubspec.yaml":                         flutterPubspec,
		"pubspec.lock":                         "",
		"web/index.html":                       "",
		"test/flutter test a_test.dart":        "void main() {}\n",
		"test/z flutter test e2e_test.dart":    "@Tags(['e2e'])\nlibrary;\nvoid main() {}\n",
		"test/flutter test contract_test.dart": "@Tags(['contract'])\nlibrary;\nvoid main() {}\n",
	})
	estate, err := registry.Plan(root, infraRoot, "estate", "linux")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"test-flutter-light-web-shard-1", "test-flutter-contract-web-shard-1"} {
		shard := lane(estate, id)
		if shard == nil || len(shard.Tests) != 1 {
			t.Fatalf("missing web shard %s: %+v", id, estate.Lanes)
		}
		command := shard.Tests[0]
		deal, invocation, ok := strings.Cut(command, `(( ${#kept[@]} )) || exit 0; share=("${kept[@]}"); fi; `)
		if !ok {
			t.Fatalf("%s missing share header: %s", id, command)
		}
		if strings.Contains(deal, "--exclude-tags") {
			t.Errorf("%s corrupted filename inside share header: %s", id, deal)
		}
		if !strings.Contains(deal, `'test/flutter test a_test.dart'`) && id == "test-flutter-light-web-shard-1" {
			t.Errorf("%s lost literal filename: %s", id, deal)
		}
		if !strings.Contains(deal, `'test/flutter test contract_test.dart'`) && id == "test-flutter-contract-web-shard-1" {
			t.Errorf("%s lost literal contract filename: %s", id, deal)
		}
		wantPrefix := `CHROME_EXECUTABLE=chrome flutter test --exclude-tags "e2e || billable || quarantine" `
		if !strings.HasPrefix(invocation, wantPrefix) {
			t.Errorf("%s invocation = %q, want prefix %q", id, invocation, wantPrefix)
		}
	}
	for _, execution := range []string{"hosted", "act"} {
		other, err := registry.Plan(root, infraRoot, execution, "linux")
		if err != nil {
			t.Fatal(err)
		}
		shard := lane(other, "test-flutter-light-web-shard-1")
		if shard == nil || len(shard.Tests) != 1 {
			t.Fatalf("%s missing web shard: %+v", execution, other.Lanes)
		}
		_, invocation, ok := strings.Cut(shard.Tests[0], `(( ${#kept[@]} )) || exit 0; share=("${kept[@]}"); fi; `)
		if !ok || !strings.HasPrefix(invocation, "CHROME_EXECUTABLE=chrome flutter test --platform chrome ") {
			t.Errorf("%s altered web shard command: %s", execution, shard.Tests[0])
		}
	}
}

func TestEstateRefusesCommandNotStartingWithDeclaredPrefixAndChainedCommands(t *testing.T) {
	dartRoot := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"pubspec.yaml":          dartPubspec + "platforms:\n  linux:\n",
		"pubspec.lock":          "",
		"test/a_test.dart":      "void main() {}\n",
	})
	flutterRoot := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"pubspec.yaml":          flutterPubspec,
		"pubspec.lock":          "",
		"web/index.html":        "",
		"test/a_test.dart":      "void main() {}\n",
	})

	for _, tc := range []struct {
		name, root, laneID string
		mutate             func(*Registry)
	}{
		{
			name:   "dart command not starting with declared prefix",
			root:   dartRoot,
			laneID: "verify-linux",
			mutate: func(r *Registry) {
				target := r.Toolchains["dart"].Targets["linux"]
				target.Tests = []string{"env FOO=1 dart test --concurrency 4 {report}"}
				r.Toolchains["dart"].Targets["linux"] = target
			},
		},
		{
			name:   "flutter web shard command not starting with declared prefix",
			root:   flutterRoot,
			laneID: "test-flutter-light-web-shard-1",
			mutate: func(r *Registry) {
				r.Toolchains["flutter"].Targets["web"].Checks.Modes["light"] = []string{
					"env X=1 CHROME_EXECUTABLE=chrome flutter test --platform chrome --no-pub --dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true --concurrency=1 --fail-fast --reporter expanded {report} {files}",
				}
			},
		},
		{
			name:   "dart chained command after declared prefix",
			root:   dartRoot,
			laneID: "verify-linux",
			mutate: func(r *Registry) {
				target := r.Toolchains["dart"].Targets["linux"]
				target.Tests = []string{"dart test --concurrency 4 {report}; dart test"}
				r.Toolchains["dart"].Targets["linux"] = target
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := loadRegistry(t)
			tc.mutate(registry)
			if plan, err := registry.Plan(tc.root, infraRoot, "estate", "linux"); err == nil || !strings.Contains(err.Error(), tc.laneID) {
				t.Fatalf("estate accepted %s (plan=%v, err=%v), want error naming %s", tc.name, plan != nil, err, tc.laneID)
			}
			for _, execution := range []string{"hosted", "act"} {
				if _, err := registry.Plan(tc.root, infraRoot, execution, "linux"); err != nil {
					t.Errorf("%s broke %s execution: %v", tc.name, execution, err)
				}
			}
		})
	}
}

func TestEstatePlainInvocations(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"pubspec.yaml":          dartPubspec + "platforms:\n  linux:\n",
		"pubspec.lock":          "",
		"test/a_test.dart":      "void main() {}\n",
	})
	for _, tc := range []struct {
		name, command, character string
	}{
		{"double quoted backtick", "dart test \"file `dart test --tags e2e`\"", "`"},
		{"substitution in matched prefix", "dart test \"file `dart test --tags e2e`\"", "`"},
		{"unquoted backtick", "dart test `dart test --tags e2e`", "`"},
		{"double quoted substitution", `dart test "$(dart test --tags e2e)"`, "$("},
		{"unquoted substitution", `dart test $(dart test --tags e2e)`, "$("},
		{"continued substitution", "dart test $\\\n(dart test --tags e2e)", "$\\"},
		{"double quoted continued substitution", "dart test \"$\\\n(dart test --tags e2e)\"", "$\\"},
		{"ANSI-C escaped apostrophe", `dart test $'it\'s' && dart test --tags e2e`, "$'"},
		{"single quoted backslash", `dart test '\literal'`, "\\"},
		{"double quoted backslash", `dart test "\literal"`, "\\"},
		{"single quoted ANSI-C spelling", `dart test 'literal $'`, "$'"},
		{"double quoted ANSI-C spelling", `dart test "$'literal'"`, "$'"},
		{"apostrophe in comment", "dart test a # author's note\ndart test --tags e2e", "#"},
		{"balanced comment apostrophes", "dart test a # author's note\ndart test --tags e2e # author's note", "#"},
		{"single quoted hash", `dart test '# literal'`, "#"},
		{"double quoted hash", `dart test "# literal"`, "#"},
		{"single quoted newline", "dart test 'a\nb'", "\n"},
		{"double quoted newline", "dart test \"a\nb\"", "\n"},
		{"unfinished single quote", `dart test 'unfinished`, "'"},
		{"unfinished double quote", `dart test "unfinished`, "\""},
		{"semicolon", "dart test a; dart test b", ";"},
		{"and", "dart test a && dart test b", "&"},
		{"or", "dart test a || dart test b", "|"},
		{"pipe", "dart test a | dart test b", "|"},
		{"background", "dart test a & dart test b", "&"},
		{"input redirection", "dart test < input", "<"},
		{"output redirection", "dart test > output", ">"},
		{"newline", "dart test a\ndart test b", "\n"},
		{"single quoted mixed literals", "dart test '` \" ; && || | & < >'", ""},
		{"single quoted dollar substitution", `dart test '$(literal)'`, "$("},
		{"double quoted mixed operators", "dart test \"' ; && || | & < >\"", ""},
		{"bare dollar", "dart test $", "$"},
		{"special parameter", "dart test $?", "$?"},
		{"positional parameter", "dart test $1", "$1"},
		{"single quoted special parameter", "dart test '$?'", "$?"},
		{"variable references", `dart test "$HOME" "$_name" "${HOME}"`, ""},
		{"selection slot", `dart test "${selected}(dart test --tags e2e)"`, "${"},
		{"escaped literals", "dart test \\` \\$(literal) \\; \\& \\| \\< \\>", "\\"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := loadRegistry(t)
			target := registry.Toolchains["dart"].Targets["linux"]
			target.Tests = []string{tc.command}
			registry.Toolchains["dart"].Targets["linux"] = target
			if tc.name == "substitution in matched prefix" {
				registry.Toolchains["dart"].ExcludeDeferred[0].Prefix = tc.command
			}
			plan, err := registry.Plan(root, infraRoot, "estate", "linux")
			if tc.name == "double quoted backtick" {
				sentinel := filepath.Join(t.TempDir(), "deferred-body")
				if err == nil {
					command := exec.Command("bash", "-c", `dart() { case " $* " in *" --tags e2e "*) : > "$SENTINEL";; esac; }; `+lane(plan, "verify-linux").Tests[0])
					command.Env = []string{"PATH=" + os.Getenv("PATH"), "SENTINEL=" + sentinel}
					if output, runErr := command.CombinedOutput(); runErr != nil {
						t.Fatalf("fixture runner: %v: %s", runErr, output)
					}
				}
				if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
					t.Errorf("nested deferred body ran before estate refused the command: %v", statErr)
				}
			}
			if tc.character != "" {
				if err == nil || !strings.Contains(err.Error(), "verify-linux") || !strings.Contains(err.Error(), fmt.Sprintf("character %q", tc.character)) {
					t.Errorf("estate must refuse %s naming verify-linux and character %q: %v", tc.command, tc.character, err)
				}
			} else if err != nil || lane(plan, "verify-linux") == nil {
				t.Errorf("estate refused a literal argument: %v", err)
			}
			for _, execution := range []string{"hosted", "act"} {
				other, err := registry.Plan(root, infraRoot, execution, "linux")
				if err != nil || lane(other, "verify-linux") == nil || !slices.Equal(lane(other, "verify-linux").Tests, []string{tc.command}) {
					t.Errorf("%s changed command %q: %v", execution, tc.command, err)
				}
			}
		})
	}
	for _, tc := range []struct {
		name, replacement, want string
	}{
		{"second runner", `dart test --exclude-tags "{modes}" && dart test --tags e2e `, `character "&"`},
		{"replacement backtick", "dart test --exclude-tags \"{modes}\" \"`dart test --tags e2e`\" ", "character \"`\""},
		{"replacement substitution", `dart test --exclude-tags "{modes}" "$(dart test --tags e2e)" `, `character "$("`},
		{"replacement continued substitution", "dart test --exclude-tags \"{modes}\" \"$\\\n(dart test --tags e2e)\" ", `character "$\\"`},
		{"replacement ANSI-C escaped apostrophe", `dart test --exclude-tags "{modes}" $'it\'s' && dart test --tags e2e `, `character "$'"`},
		{"replacement apostrophe in comment", "dart test --exclude-tags \"{modes}\" a # author's note\ndart test --tags e2e ", `character "#"`},
		{"replacement balanced comment apostrophes", "dart test --exclude-tags \"{modes}\" a # author's note\ndart test --tags e2e # author's note ", `character "#"`},
		{"replacement unfinished single quote", `dart test --exclude-tags "{modes}" 'unfinished `, `unfinished quote (character "'")`},
		{"replacement unfinished double quote", `dart test --exclude-tags "{modes}" "unfinished `, `unfinished quote (character "\"")`},
		{"replacement mixed single quotes", `dart test --exclude-tags "{modes}" 'literal " ; && | < >' `, ""},
		{"replacement mixed double quotes", `dart test --exclude-tags "{modes}" "literal ' ; && | < >" `, ""},
		{"different runner", `flutter test --exclude-tags "{modes}" `, "runner prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := loadRegistry(t)
			registry.Toolchains["dart"].ExcludeDeferred[0].With = tc.replacement
			plan, err := registry.Plan(root, infraRoot, "estate", "linux")
			if tc.want == "" {
				if err != nil || lane(plan, "verify-linux") == nil {
					t.Errorf("estate refused mixed quoting in replacement %q: %v", tc.replacement, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "verify-linux") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("estate accepted invalid replacement %q, want verify-linux and %q: %v", tc.replacement, tc.want, err)
			}
		})
	}
}

func TestEstateJudgesExpandedInvocations(t *testing.T) {
	for _, form := range []struct {
		name, laneID string
		files        map[string]string
	}{
		{"python", "test-python-heavy", map[string]string{
			".keroack/project.toml": marker(`modes = ["heavy"]`),
			"pyproject.toml":        pytestProject,
			"uv.lock":               "",
			"tests/test_a.py":       "def test_a(): pass\n",
		}},
		{"python-tests", "test-part-heavy", map[string]string{
			".keroack/project.toml": marker("[components.part]", `path = "part"`, `modes = ["heavy"]`),
			"pyproject.toml":        toolsProject,
			"uv.lock":               "",
			"part/pyproject.toml":   pytestProject,
			"part/uv.lock":          "",
			"part/tests/test_a.py":  "def test_a(): pass\n",
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			root := trackedProject(t, form.files)
			withHash := filepath.Join(t.TempDir(), "expanded#root")
			if err := os.Rename(root, withHash); err != nil {
				t.Fatal(err)
			}
			root = withHash
			for _, tc := range []struct {
				name, arguments, character, source string
			}{
				{"shipped", "--reruns 1", "", "reruns"},
				{"comment", "--reruns 1 # retry", "#", "reruns"},
				{"newline", "--reruns 1\nuv run pytest", "\n", "reruns"},
				{"substitution", "--reruns $(uv run pytest)", "$(", "reruns"},
				{"backtick", "--reruns `uv run pytest`", "`", "reruns"},
				{"unfinished single quote", "--reruns '1", "'", "unfinished"},
				{"unfinished double quote", "--reruns \"1", "\"", "unfinished"},
				{"exclusion expansion", "--reruns 1 # retry", "#", "exclusion"},
				{"root expansion", "--reruns 1", "#", "root"},
				{"unused retry value", "--reruns 1 # unused", "", "unused"},
				{"literal report placeholder", "{report}", "", "reruns"},
				{"report slot boundary", "$", "${", "report-boundary"},
				{"report slot before variable", "$", "${", "report-variable"},
				{"selection in retry arguments", `"${selected}(uv run pytest)"`, "${", "reruns"},
				{"selection in command", "--reruns 1", "${", "command"},
				{"selection in replacement", "--reruns 1", "${", "replacement"},
				{"dollar in retry arguments", "$?", "$?", "reruns"},
				{"selection tag expansion", "--reruns 1", "${", "select"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var raw map[string]any
					if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
						t.Fatal(err)
					}
					toolchains := raw["toolchains"].(map[string]any)
					toolchains[form.name].(map[string]any)["tests"].(map[string]any)["reruns"] = tc.arguments
					for _, value := range toolchains["python"].(map[string]any)["exclude-deferred"].([]any) {
						rule := value.(map[string]any)
						if !strings.Contains(rule["prefix"].(string), "{reruns}") {
							continue
						}
						switch tc.source {
						case "unfinished":
							for _, field := range []string{"prefix", "with"} {
								rule[field] = strings.ReplaceAll(rule[field].(string), "{reruns} ", "")
							}
						case "exclusion":
							rule["with"] = strings.ReplaceAll(rule["with"].(string), "{reruns}", "")
							rule["terms"] = map[string]string{"e2e": "{reruns}"}
						case "root":
							rule["with"] = rule["with"].(string) + ` "{root}"`
						case "report-boundary":
							rule["with"] = strings.ReplaceAll(rule["with"].(string), "{reruns}", "") + " {reruns}{report}(uv run pytest)"
						case "report-variable":
							rule["with"] = strings.ReplaceAll(rule["with"].(string), "{reruns}", "") + " {reruns}{report}HOME"
						case "unused":
							rule["with"] = strings.ReplaceAll(rule["with"].(string), "{reruns}", "")
						}
					}
					if tc.source == "command" || tc.source == "unfinished" {
						python := toolchains["python"].(map[string]any)
						heavy := python["modes"].(map[string]any)["heavy"].(map[string]any)
						tests := heavy["tests"].([]any)
						if tc.source == "command" {
							tests[0] = strings.ReplaceAll(tests[0].(string), "{selected}", `"${selected}(uv run pytest)"`)
						} else {
							tests[0] = strings.ReplaceAll(strings.ReplaceAll(tests[0].(string), "{reruns} ", ""), "{selected}", "{selected} {reruns}")
						}
					}
					var encoded strings.Builder
					if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
						t.Fatal(err)
					}
					registry, err := ReadRegistry(strings.NewReader(encoded.String()))
					if err != nil {
						t.Fatalf("argument values must remain estate-scoped: %v", err)
					}
					if tc.source == "select" {
						definition := registry.Toolchains[form.name].Modes["heavy"]
						definition.Select = "tag"
						definition.Tests = []string{strings.ReplaceAll(definition.Tests[0], "{selected}", `"${select}" {selected}`)}
						registry.Toolchains[form.name].Modes["heavy"] = definition
					}
					if tc.source == "replacement" {
						for i := range registry.Toolchains[form.name].ExcludeDeferred {
							rule := &registry.Toolchains[form.name].ExcludeDeferred[i]
							if strings.Contains(rule.Prefix, "{reruns}") {
								rule.With += ` "${selected}(uv run pytest)"`
							}
						}
					}
					plan, err := registry.Plan(root, infraRoot, "estate", "linux")
					if tc.character != "" {
						if err == nil || !strings.Contains(err.Error(), form.laneID) || !strings.Contains(err.Error(), fmt.Sprintf("character %q", tc.character)) {
							t.Errorf("estate accepted expanded %s %q, want %s and character %q: %v", tc.source, tc.arguments, form.laneID, tc.character, err)
						}
					} else if err != nil || lane(plan, form.laneID) == nil {
						t.Errorf("estate refused valid expanded invocation: %v", err)
					} else if tc.source == "reruns" && !strings.Contains(lane(plan, form.laneID).Tests[0], tc.arguments) {
						t.Errorf("estate changed argument value %q: %s", tc.arguments, lane(plan, form.laneID).Tests[0])
					}
					for _, execution := range []string{"hosted", "act"} {
						other, err := registry.Plan(root, infraRoot, execution, "linux")
						if err != nil || lane(other, form.laneID) == nil || !strings.Contains(lane(other, form.laneID).Tests[0], tc.arguments) {
							t.Errorf("%s changed expanded arguments %q: %v", execution, tc.arguments, err)
						}
					}
				})
			}
			for _, quoting := range []struct{ name, mark string }{
				{"unquoted", ""}, {"double quoted", `"`}, {"single quoted", "'"},
			} {
				t.Run("selected slot/"+quoting.name, func(t *testing.T) {
					registry := loadRegistry(t)
					definition := registry.Toolchains[form.name].Modes["heavy"]
					slot := quoting.mark + "{selected}" + quoting.mark
					definition.Tests = []string{strings.ReplaceAll(definition.Tests[0], "{selected}", slot)}
					registry.Toolchains[form.name].Modes["heavy"] = definition
					plan, err := registry.Plan(root, infraRoot, "estate", "linux")
					if quoting.mark != "" {
						if err == nil || !strings.Contains(err.Error(), form.laneID) || !strings.Contains(err.Error(), `slot "{selected}"`) {
							t.Errorf("estate must refuse %s selection slot naming %s and the slot: %v", quoting.name, form.laneID, err)
						}
					} else if err != nil || lane(plan, form.laneID) == nil {
						t.Errorf("estate refused shipped unquoted selection slot: %v", err)
					}
					for _, execution := range []string{"hosted", "act"} {
						other, err := registry.Plan(root, infraRoot, execution, "linux")
						if err != nil || lane(other, form.laneID) == nil || !strings.Contains(lane(other, form.laneID).Tests[0], slot) {
							t.Errorf("%s changed %s selection slot: %v", execution, quoting.name, err)
						}
					}
				})
			}
		})
	}
}

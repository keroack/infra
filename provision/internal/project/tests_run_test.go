package project

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/keroack/infra/provision/internal/config"
)

// A component's native test run sources its pre-sync file before its sync, as its lanes do.
func TestAComponentsTestRunSourcesItsPreSync(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" +
			"[components.client]\npath = \"packages/client\"\npre-sync = \"tools/prepare-client.sh\"\n",
		"pyproject.toml": "[tool.pytest.ini_options]\n", "uv.lock": "", "tools/prepare-client.sh": "\n",
		"packages/client/pubspec.yaml": "name: client\n", "packages/client/pubspec.lock": "packages: {}\n",
		"packages/client/test/a_test.dart": "void main() {}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := loadRegistry(t).Test(root, "linux", []string{"packages/client/test/a_test.dart"})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || !slices.Contains(runs[0].Commands, ". ../../tools/prepare-client.sh; dart pub get --enforce-lockfile") {
		t.Errorf("the client's run: %+v", runs)
	}
}

// A toolchain's native test run records its runner's account as its lanes do, so the run reports its
// tests whatever its status.
func TestContractEachTestRunRecordsItsReport(t *testing.T) {
	registry := loadRegistry(t)
	for name, toolchain := range registry.Toolchains {
		if toolchain.Tests != nil && toolchain.Tests.Report != "" && !strings.Contains(toolchain.Tests.Run, "{report}") {
			t.Errorf("%s's test run %q records no report", name, toolchain.Tests.Run)
		}
	}
}

func TestEveryDirectTestRunProvisionsItsReportHelpers(t *testing.T) {
	registry := loadRegistry(t)
	for name, file := range map[string]string{
		"go": "example_test.go", "rust": "tests/example.rs", "cmake": "tests/example_test.cpp",
		"dart": "test/example_test.dart", "flutter": "test/example_test.dart",
		"dart-tests": "test/example_test.dart", "flutter-tests": "test/example_test.dart", "node-tests": "test/example.test.js",
	} {
		t.Run(name, func(t *testing.T) {
			toolchain := registry.Toolchains[name]
			files := map[string]string{".keroack/project.toml": marker()}
			prefix := ""
			if len(toolchain.Layers) == 0 {
				prefix = "part/"
				files[".keroack/project.toml"] = marker("[components.part]", `path = "part"`)
			}
			for path, text := range markedBy[name] {
				files[prefix+path] = text
			}
			for _, required := range toolchain.Requires {
				if _, present := files[prefix+required]; !present {
					files[prefix+required] = ""
				}
			}
			files[prefix+file] = ""
			runs, err := registry.Test(trackedProject(t, files), "linux", []string{prefix + file})
			if err != nil || len(runs) != 1 {
				t.Fatalf("direct run: %v, %v", runs, err)
			}
			if !slices.Contains(runs[0].Capabilities, "jq") {
				t.Errorf("%s direct run provisions %v without its report helper jq", name, runs[0].Capabilities)
			}
		})
	}
}

// A lane of the heavy, host or end-to-end mode selects its test files by reach and hands its
// runner the selection, {selected}, which no command of those modes may drop. Light and contract
// commands may run their part whole.
func TestContractEachHeavyHostAndE2ECommandRunsItsSelection(t *testing.T) {
	registry := loadRegistry(t)
	for name, toolchain := range registry.Toolchains {
		for mode, definition := range toolchain.Modes {
			for _, command := range definition.Tests {
				if slices.Contains([]string{"heavy", "host", "e2e"}, mode) && !strings.Contains(command, "{selected}") {
					t.Errorf("%s's %s tests run no selection: %s", name, mode, command)
				}
			}
		}
	}
}

// rendered is the toolchain's mode command as a lane runs it on the selected shell words, from dir.
func rendered(t *testing.T, toolchain, mode, selected, dir string) string {
	t.Helper()
	rule := loadRegistry(t).Toolchains[toolchain]
	command := rule.Tests.selecting(strings.ReplaceAll(rule.Modes[mode].Tests[0], "{select}", rule.Modes[mode].Select), false)
	run := exec.Command("bash", "-euo", "pipefail", "-c", strings.NewReplacer("{selected}", selected, "{report}", "").Replace(command))
	run.Dir = dir
	output, err := run.Output()
	if err != nil {
		t.Errorf("%s %s %q: %v", toolchain, mode, selected, err)
	}
	return string(output)
}

// stub puts a runner on PATH that prints its arguments, one a line, or for cargo metadata the
// workspace's targets.
func stub(t *testing.T, name, metadata string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/bash\n[[ ${1:-} == metadata ]] && exec printf '%s' " + config.ShellQuote(metadata) + "\nprintf '%s\\n' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A Rust selection runs the integration-test targets whose sources Cargo's metadata names, each
// in its own package by its target name, which a manifest may set apart from the file's, so a
// target another package names alike stays out; any other file, such as a module a target
// includes, or none, runs the mode's every package.
func TestARustSelectionRunsTheTargetsItsFilesAre(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stub(t, "cargo", `{"packages": [{"name": "a", "targets": [`+
		`{"kind": ["lib"], "name": "a", "src_path": "`+dir+`/crates/a/src/lib.rs"},`+
		`{"kind": ["test"], "name": "api_suite", "src_path": "`+dir+`/crates/a/tests/api.rs"}]},`+
		`{"name": "b", "targets": [{"kind": ["test"], "name": "api_suite", "src_path": "`+dir+`/crates/b/tests/api.rs"}]},`+
		`{"name": "root", "targets": [{"kind": ["test"], "name": "flows", "src_path": "`+dir+`/tests/flows/main.rs"}]}]}`)
	// Targets of several packages run in one cargo invocation a package, which keeps each
	// package to its own targets.
	for _, mode := range []string{"heavy", "host", "e2e"} {
		for selected, want := range map[string][]string{
			"crates/a/tests/api.rs tests/flows/main.rs":   {"-p\na\n--test\napi_suite\n--\n", "-p\nroot\n--test\nflows\n--\n"},
			"tests/flows/helper.rs crates/a/tests/api.rs": {"--workspace\n--\n"},
			"": {"--workspace\n--\n"},
		} {
			invocations := strings.Split(rendered(t, "rust", mode, selected, dir), "test\n--locked\n--message-format=json\n")[1:]
			if len(invocations) != len(want) || slices.IndexFunc(invocations, func(invocation string) bool {
				return !strings.HasPrefix(invocation, want[slices.Index(invocations, invocation)])
			}) >= 0 {
				t.Errorf("%s %q: cargo %q", mode, selected, invocations)
			}
		}
	}
	rule := loadRegistry(t).Toolchains["rust"].Tests
	if !strings.Contains(rule.Run, "{selected}") {
		t.Errorf("a Rust project's test run %q takes no selection", rule.Run)
	}
}

// A Go selection runs its files' packages; none runs the module's every package.
func TestAGoSelectionRunsItsFilesPackages(t *testing.T) {
	stub(t, "go", "")
	for _, mode := range []string{"heavy", "host", "e2e"} {
		for selected, want := range map[string]string{"internal/a/a_test.go 'b c/b_test.go'": "./internal/a\n./b c\n", "": "./...\n"} {
			if output := rendered(t, "go", mode, selected, t.TempDir()); !strings.HasSuffix(output, want) {
				t.Errorf("%s %q: go %q", mode, selected, output)
			}
		}
	}
}

// A CTest selection runs the mode whole: CTest registers its tests under names of their own,
// which no file name gives, so no selection can name every test its files hold.
func TestACTestSelectionRunsItsModeWhole(t *testing.T) {
	stub(t, "ctest", "")
	for _, mode := range []string{"heavy", "host", "e2e"} {
		for _, selected := range []string{"tests/a_test.cpp 'tests/b (1)_test.cpp'", ""} {
			if output := rendered(t, "cmake", mode, selected, t.TempDir()); !strings.HasSuffix(output, "quarantine\n") {
				t.Errorf("%s %q: ctest %q", mode, selected, output)
			}
		}
	}
}

// A selection spelled within its bound, with the longest test command a lane runs it in, stays
// within the strictest platform's command line, Windows' 32,767 characters.
func TestContractASelectionsCommandFitsEveryPlatform(t *testing.T) {
	longest := ""
	for _, toolchain := range loadRegistry(t).Toolchains {
		var tests []string
		for _, mode := range toolchain.Modes {
			tests = append(tests, mode.Tests...)
		}
		if toolchain.Lane != nil {
			tests = append(tests, toolchain.Lane.Tests...)
		}
		for _, test := range tests {
			if test = toolchain.Tests.selecting(test, false); len(test) > len(longest) {
				longest = test
			}
		}
	}
	if spelledLimit+len(longest) >= 32767 {
		t.Errorf("a %d-character selection in %q exceeds Windows' command line", spelledLimit, longest)
	}
}

// A shell that reaps completed children must still propagate the selector's own status.
func TestSelectionSurvivesChildReaping(t *testing.T) {
	for status, want := range map[int]string{0: "<two words>", 101: ""} {
		rule := TestRule{Select: fmt.Sprintf(`printf 'two words\0'; exit %d`, status)}
		command := strings.ReplaceAll(rule.selecting(`printf '<%s>' {selected}`, false), "{selected}", "")
		run := exec.Command("bash", "-euo", "pipefail", "-c", "trap 'wait' CHLD; "+command)
		output, err := run.CombinedOutput()
		if run.ProcessState == nil || run.ProcessState.ExitCode() != status || string(output) != want {
			t.Errorf("selector exit %d: got %q, %v, want %q and the same status", status, output, err, want)
		}
	}
}

// A selection whose translation fails, such as cargo metadata offline without its index, fails
// the run: it never runs the mode whole in place of the files it selected.
func TestASelectionsFailedTranslationFailsItsRun(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte("#!/bin/bash\n[[ $1 == metadata ]] && exit 101\necho ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	rule := loadRegistry(t).Toolchains["rust"]
	command := strings.NewReplacer("{selected}", "tests/api.rs", "{report}", "").Replace(rule.Tests.selecting(strings.ReplaceAll(rule.Modes["heavy"].Tests[0], "{select}", rule.Modes["heavy"].Select), false))
	run := exec.Command("bash", "-euo", "pipefail", "-c", command)
	run.Dir = t.TempDir()
	if output, err := run.CombinedOutput(); err == nil || strings.Contains(string(output), "ran") {
		t.Errorf("a failed translation ran %q, %v", output, err)
	}
}

// A Rust selection spanning packages runs one cargo a package, in order, each appending its
// account to the lane's one report; a package whose tests fail fails the selection, and no later
// package's run starts.
func TestARustSelectionsPackagesShareItsReportAndAFailureStopsTheRest(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	metadata := `{"packages": [{"name": "a", "targets": [{"kind": ["test"], "name": "ta", "src_path": "` + dir + `/a/tests/ta.rs"}]},` +
		`{"name": "b", "targets": [{"kind": ["test"], "name": "tb", "src_path": "` + dir + `/b/tests/tb.rs"}]}]}`
	bin := t.TempDir()
	script := "#!/bin/bash\n[[ $1 == metadata ]] && exec printf '%s' " + config.ShellQuote(metadata) + "\n" +
		"echo \"ran $*\"\n[[ \" $* \" != *\" -p ${FAILING:-none} \"* ]]\n"
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	registry := loadRegistry(t)
	rule := registry.Toolchains["rust"]
	command := strings.NewReplacer("{selected}", "b/tests/tb.rs a/tests/ta.rs", "{report}", registry.Reports["libtest"].Record).
		Replace(rule.Tests.selecting(strings.ReplaceAll(rule.Modes["heavy"].Tests[0], "{select}", rule.Modes["heavy"].Select), false))
	for _, test := range []struct {
		failing string
		ran     []string
	}{
		{"", []string{"-p a --test ta", "-p b --test tb"}},
		{"a", []string{"-p a --test ta"}},
	} {
		report := filepath.Join(t.TempDir(), "report")
		run := exec.Command("bash", "-euo", "pipefail", "-c", command)
		run.Dir, run.Env = dir, append(os.Environ(), "KEROACK_REPORT="+report, "FAILING="+test.failing)
		_, err := run.CombinedOutput()
		recorded, _ := os.ReadFile(report + ".raw")
		var ran []string
		for _, line := range strings.Split(strings.TrimSpace(string(recorded)), "\n") {
			for _, group := range []string{"-p a --test ta", "-p b --test tb"} {
				if strings.Contains(line, group) {
					ran = append(ran, group)
				}
			}
		}
		if (err != nil) != (test.failing != "") || !slices.Equal(ran, test.ran) {
			t.Errorf("failing %q: report %q, %v", test.failing, recorded, err)
		}
	}
}

// A selection whose rendered arguments, quoted as a native command line quotes them, outgrow the
// bound a selection's spelling keeps to runs the mode whole: Rust's package and target names may
// spell far longer than their files.
func TestARenderedSelectionPastItsBoundRunsTheModeWhole(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var targets, files []string
	for index := range 20 {
		name := fmt.Sprintf("t%02d%s", index, strings.Repeat("x", 1500))
		targets = append(targets, `{"kind": ["test"], "name": "`+name+`", "src_path": "`+dir+fmt.Sprintf("/tests/t%02d.rs", index)+`"}`)
		files = append(files, fmt.Sprintf("tests/t%02d.rs", index))
	}
	stub(t, "cargo", `{"packages": [{"name": "p", "targets": [`+strings.Join(targets, ",")+`]}]}`)
	if output := rendered(t, "rust", "heavy", strings.Join(files, " "), dir); !strings.HasPrefix(output, "test\n--locked\n--message-format=json\n--workspace\n--\n") {
		t.Errorf("an oversized selection runs cargo %.200q", output)
	}
	if output := rendered(t, "rust", "heavy", strings.Join(files[:2], " "), dir); !strings.Contains(output, "--test\nt01") {
		t.Errorf("a selection within its bound runs cargo %.200q", output)
	}
}

// sentinels writes files under dir, each a sentinel test that writes its own name into ran/ when
// it runs, and returns the names that ran after command.
func sentinels(t *testing.T, dir string, files map[string]string, command string) []string {
	t.Helper()
	for name, text := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.ReplaceAll(text, "RAN", filepath.ToSlash(filepath.Join(dir, "ran")))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "ran"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := exec.Command("bash", "-euo", "pipefail", "-c", command)
	run.Dir = dir
	if output, err := run.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, output)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "ran"))
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	for _, entry := range entries {
		ran = append(ran, entry.Name())
	}
	return ran
}

// A Go heavy selection, through the real go test, runs the selected file's package's heavy
// sentinel and not the unselected package's.
func TestHeavyAGoSelectionRunsItsSentinelsThroughGoTest(t *testing.T) {
	rule := loadRegistry(t).Toolchains["go"]
	sentinel := func(pkg, name string) string {
		return "package " + pkg + "\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestHeavy" + name +
			"(t *testing.T) { _ = os.WriteFile(\"RAN/" + name + "\", nil, 0o644) }\n"
	}
	files := map[string]string{"go.mod": "module sentinel\n\ngo 1.22\n",
		"a/a_test.go": sentinel("a", "Selected"), "b/b_test.go": sentinel("b", "Unselected")}
	command := strings.NewReplacer("{selected}", "a/a_test.go", "{report}", "").Replace(rule.Tests.selecting(strings.ReplaceAll(rule.Modes["heavy"].Tests[0], "{select}", rule.Modes["heavy"].Select), false))
	if ran := sentinels(t, t.TempDir(), files, command); !slices.Equal(ran, []string{"Selected"}) {
		t.Errorf("go test ran %v", ran)
	}
}

func TestGoPlanAndDirectRunForceExecution(t *testing.T) {
	native := regexp.MustCompile(`(?:^|\bthen |[{;] )go test [^;\n]+`)
	check := func(t *testing.T, commands []string) {
		t.Helper()
		for _, command := range commands {
			for _, invocation := range native.FindAllString(command, -1) {
				flags := strings.Fields(invocation)
				if slices.Contains(flags, "-list") {
					continue
				}
				if !slices.Contains(flags, "-count=1") {
					t.Errorf("test execution can be cached: %s", invocation)
				}
			}
		}
	}
	// Check the prefix rules even if a missing flag makes the registry refuse to plan.
	var raw Registry
	if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
		t.Fatal(err)
	}
	goToolchain := raw.Toolchains["go"]
	for _, rule := range goToolchain.ExcludeDeferred {
		check(t, []string{rule.Prefix, rule.With})
	}
	check(t, goToolchain.Lane.Tests)
	for mode, rule := range goToolchain.Modes {
		t.Run("registry/"+mode, func(t *testing.T) { check(t, rule.Tests) })
	}
	registry := loadRegistry(t)
	var modes []string
	for mode := range registry.Toolchains["go"].Modes {
		modes = append(modes, strconv.Quote(mode))
	}
	slices.Sort(modes)
	for _, operator := range []string{"", `[[project.go-operator-e2e]]
package = "fixture"
tests = ["TestE2EOperator"]
`} {
		root := trackedProject(t, map[string]string{
			".keroack/project.toml": marker("modes = ["+strings.Join(modes, ", ")+"]", operator),
			"go.mod":                "module fixture\n",
			"a_test.go":             goOperatorSentinel,
		})
		for _, scope := range []string{"hosted", "estate"} {
			plan, err := registry.Plan(root, infraRoot, scope, "linux")
			if err != nil {
				t.Fatalf("%s plan: %v", scope, err)
			}
			for _, lane := range plan.Lanes {
				t.Run(scope+"/"+lane.ID, func(t *testing.T) { check(t, lane.Tests) })
			}
		}
		runs, err := registry.Test(root, "linux", []string{"a_test.go"})
		if err != nil || len(runs) != 1 {
			t.Fatalf("direct run: %v, %v", runs, err)
		}
		t.Run("project test", func(t *testing.T) { check(t, runs[0].Commands) })
	}
}

func TestHeavyAGoLaneRerunsAfterAFileReadByItsSubprocessChanges(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(`modes = ["heavy"]`),
		"go.mod":                "module fixture\n\ngo 1.22\n",
		"input":                 "good",
		"a_test.go": `package fixture
import (
    "os/exec"
    "testing"
)
func TestHeavyInput(t *testing.T) {
    value, err := exec.Command("cat", "input").Output()
    if err != nil || string(value) != "good" {
        t.Fatalf("subprocess input = %q, err = %v", value, err)
    }
}
`,
	})
	command := strings.ReplaceAll(lane(planned(t, root), "test-go-heavy").Tests[0], "{selected}", "")
	report := filepath.Join(root, "report")
	t.Logf("lane command: %s", command)
	status, output := runGoSelection(t, root, command, report)
	if status != 0 {
		t.Fatalf("first run exited %d: %s", status, output)
	}
	t.Logf("first run: %s", output)
	if err := os.WriteFile(filepath.Join(root, "input"), []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, output = runGoSelection(t, root, command, report)
	if status != 1 || !strings.Contains(output, `subprocess input = "bad"`) {
		t.Fatalf("second run exited %d, want changed input failure: %s", status, output)
	}
	t.Logf("second run: %s", output)
}

// A Rust heavy selection, through the real cargo test, runs each selected target's ignored
// sentinel in its own package, not a same-named target of another package, though the two
// packages hold targets named alike crosswise.
func TestHeavyARustSelectionRunsItsSentinelsThroughCargoTest(t *testing.T) {
	rule := loadRegistry(t).Toolchains["rust"]
	sentinel := func(name string) string {
		return "#[test]\n#[ignore]\nfn heavy_" + name + "() { std::fs::write(\"RAN/" + name + "\", \"\").unwrap(); }\n"
	}
	files := map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"a\", \"b\"]\nresolver = \"2\"\n",
		"a/Cargo.toml": "[package]\nname = \"a\"\nversion = \"0.1.0\"\nedition = \"2021\"\n", "a/src/lib.rs": "",
		"a/tests/shared.rs": sentinel("selected"), "a/tests/other.rs": sentinel("other"),
		"b/Cargo.toml": "[package]\nname = \"b\"\nversion = \"0.1.0\"\nedition = \"2021\"\n", "b/src/lib.rs": "",
		"b/tests/shared.rs": sentinel("namesake"), "b/tests/other.rs": sentinel("chosen")}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARGO_TARGET_DIR", filepath.Join(dir, "target"))
	command := "cargo generate-lockfile --offline -q; " +
		strings.NewReplacer("{selected}", "a/tests/shared.rs b/tests/other.rs", "{report}", "").Replace(rule.Tests.selecting(strings.ReplaceAll(rule.Modes["heavy"].Tests[0], "{select}", rule.Modes["heavy"].Select), false))
	if ran := sentinels(t, dir, files, command); !slices.Equal(ran, []string{"chosen", "selected"}) {
		t.Errorf("cargo test ran %v", ran)
	}
}

// A direct run of test files too long to spell within the strictest command line is refused
// before any shell starts, naming its part and the bound: its part's runner, run whole, would
// run tests of every mode the request never named.
func TestADirectRunPastItsBoundIsRefused(t *testing.T) {
	p := newImpactProject(t)
	var files []string
	for index := range 2000 {
		files = append(files, fmt.Sprintf("tests/test_%04d.py", index))
	}
	if runs, err := p.registry.Test(p.root, "linux", files); err == nil || !strings.Contains(err.Error(), "2000 test files") ||
		!strings.Contains(err.Error(), strconv.Itoa(spelledLimit)) {
		t.Errorf("an oversized request runs %.300q, %v", fmt.Sprint(runs), err)
	}
	if runs, err := p.registry.Test(p.root, "linux", files[:2]); err != nil || !strings.Contains(runs[0].Commands[len(runs[0].Commands)-1], "tests/test_0001.py") {
		t.Errorf("a run within its bound runs %+v, %v", runs, err)
	}
}

// A direct run whose files spell within their bound, but whose runner's arguments for them, as
// its Select prints them, spell past it, fails before its runner starts: Rust's package and
// target names may spell far longer than their files. Its report says it refused for its size.
func TestADirectRunPastItsBoundOnceRenderedFailsBeforeItsRunner(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, ".keroack", "project.toml"),
		[]byte("[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"), 0o644),
		os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte("[package]\nname = \"p\"\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	var targets, files []string
	for index := range 20 {
		name := fmt.Sprintf("t%02d%s", index, strings.Repeat("x", 1500))
		targets = append(targets, `{"kind": ["test"], "name": "`+name+`", "src_path": "`+dir+fmt.Sprintf("/tests/t%02d.rs", index)+`"}`)
		files = append(files, fmt.Sprintf("tests/t%02d.rs", index))
	}
	stub(t, "cargo", `{"packages": [{"name": "p", "targets": [`+strings.Join(targets, ",")+`]}]}`)
	t.Setenv("KEROACK_REPORT", filepath.Join(dir, "report"))
	runs, err := loadRegistry(t).Test(dir, "linux", files)
	if err != nil || len(runs) != 1 {
		t.Fatalf("the run: %+v, %v", runs, err)
	}
	run := exec.Command("bash", "-euo", "pipefail", "-c", runs[0].Commands[len(runs[0].Commands)-1])
	run.Dir = dir
	if output, err := run.CombinedOutput(); err == nil || strings.Contains(string(output), "--workspace") || !strings.Contains(string(output), "past") {
		t.Errorf("an oversized rendering runs %.300q, %v", output, err)
	}
	if report, _ := os.ReadFile(filepath.Join(dir, "report")); string(report) != `{"complete":false,"refused":"size","flaky":[],"tests":[]}` {
		t.Errorf("an oversized rendering reports %q", report)
	}
}

// A Go request past its bound, through the real go test, runs none of the module's tests: not
// the requested package's, nor an unrelated package's, nor a billable test's, which only a grant
// admits.
func TestHeavyAnOversizedDirectRunRunsNoTest(t *testing.T) {
	sentinel := func(pkg, name string) string {
		return "package " + pkg + "\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc Test" + name +
			"(t *testing.T) { _ = os.WriteFile(\"RAN/" + name + "\", nil, 0o644) }\n"
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, ".keroack", "project.toml"),
		[]byte("[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"), 0o644),
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sentinel\n\ngo 1.22\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"go.mod": "module sentinel\n\ngo 1.22\n", "a/a_test.go": sentinel("a", "Requested"),
		"b/b_test.go": sentinel("b", "Unrelated"), "c/c_test.go": sentinel("c", "BillableSpend")}
	var requested []string
	for index := range 2000 {
		requested = append(requested, fmt.Sprintf("a/a_%04d_test.go", index))
	}
	t.Setenv("KEROACK_REPORT", filepath.Join(dir, "report"))
	command := "true"
	runs, err := loadRegistry(t).Test(dir, "linux", requested)
	if err == nil {
		command = runs[0].Commands[len(runs[0].Commands)-1]
	}
	if ran := sentinels(t, dir, files, command); err == nil || len(ran) > 0 {
		t.Errorf("an oversized request ran %v, %v", ran, err)
	}
}

// A mode lane whose part holds no test of its mode passes under its toolchain's own runner, whatever
// it selects: Go, Rust, Node and CTest each run nothing and succeed, the part's light test aside.
func TestHeavyModeProofMatchesNativeSelection(t *testing.T) {
	for _, fixture := range []struct {
		toolchain, file, none, found, broken, prepare, finding, failure string
		files                                                           map[string]string
	}{
		{"go", "proof_test.go", "package fixture\nimport \"testing\"\nfunc TestLight(t *testing.T) { t.Run(\"TestHeavySubtest\", func(t *testing.T) {}) }\n",
			"package fixture\nimport \"testing\"\nfunc TestHeavyFound(t *testing.T) {}\n", "package fixture\nfunc broken(\n", "true", "TestHeavyFound", "proof_test.go",
			map[string]string{"go.mod": "module fixture\n\ngo 1.22\n"}},
		{"rust", "src/lib.rs", "#[test] fn light() {}\n#[test] fn heavy_unignored() {}\n",
			"#[test] #[ignore] fn heavy_found() {}\nmod nested { #[test] #[ignore] fn heavy_nested() {} }\n/// ```ignore\n/// assert_eq!(1, 1);\n/// ```\npub fn ignored_doc() {}\n",
			"pub fn broken(\n", "cargo generate-lockfile --offline -q", "heavy_found: test", "error:",
			map[string]string{"Cargo.toml": "[package]\nname = \"fixture\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"}},
		{"node-tests", "proof.test.mjs", "import {test} from 'node:test'; test('light', () => {});\n",
			"import {test,describe} from 'node:test'; describe('outer', () => { test('heavy: nested', () => {}); }); test('heavy: skipped', {skip:true}, () => {}); test('heavy: escaped > name \\\\ tail', () => {});\n",
			"throw new Error('fixture-load-error');\n", "true", "heavy: nested", "fixture-load-error", map[string]string{"package.json": "{}\n", "package-lock.json": "{\"lockfileVersion\":3}\n"}},
		{"cmake", "CMakeLists.txt", "cmake_minimum_required(VERSION 3.28)\nproject(fixture NONE)\nenable_testing()\nadd_test(NAME light COMMAND true)\n",
			"cmake_minimum_required(VERSION 3.28)\nproject(fixture NONE)\nenable_testing()\nfunction(labelled name)\nadd_test(NAME ${name} COMMAND true)\nset_tests_properties(${name} PROPERTIES LABELS \"${ARGN}\")\nendfunction()\nlabelled(labelled-heavy heavy)\nlabelled(disabled-heavy heavy)\nset_tests_properties(disabled-heavy PROPERTIES DISABLED TRUE)\nlabelled(overlap heavy e2e)\n",
			"broken(\n", "cmake --preset default > /dev/null", "labelled-heavy", "CTestTestfile.cmake",
			map[string]string{"CMakePresets.json": `{"version":6,"configurePresets":[{"name":"default","binaryDir":"${sourceDir}/build"}],"testPresets":[{"name":"default","configurePreset":"default"}]}`}},
	} {
		t.Run(fixture.toolchain, func(t *testing.T) {
			registry := loadRegistry(t)
			toolchain := registry.Toolchains[fixture.toolchain]
			toolchain.Modes = map[string]Mode{"heavy": toolchain.Modes["heavy"]}
			files := maps.Clone(fixture.files)
			files[fixture.file] = fixture.none
			prefix, scope := "", "root"
			files[".keroack/project.toml"] = marker()
			if fixture.toolchain == "node-tests" {
				prefix, scope = "part/", "part"
				nested := map[string]string{".keroack/project.toml": marker("[components.part]", `path = "part"`)}
				for name, text := range files {
					if name != ".keroack/project.toml" {
						nested[prefix+name] = text
					}
				}
				files = nested
			}
			root := trackedProject(t, files)
			plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			id := "quality-" + fixture.toolchain
			if scope != "root" {
				id = "quality-" + scope
			}
			proof, _ := registryFields(t, *lane(plan, id))["mode_check"].(string)
			if proof == "" {
				t.Fatal("the native fixture has no planned mode_check")
			}
			dir := filepath.Join(root, prefix)
			t.Setenv("CARGO_TARGET_DIR", filepath.Join(root, "target"))
			for _, phase := range []struct {
				name, source string
				status       int
			}{{"none", fixture.none, 0}, {"found", fixture.found, 1}, {"error", fixture.broken, -1}} {
				if phase.name == "error" && fixture.toolchain == "cmake" {
					if err := os.WriteFile(filepath.Join(dir, "build/CTestTestfile.cmake"), []byte(phase.source), 0o644); err != nil {
						t.Fatal(err)
					}
				} else {
					sentinels(t, dir, map[string]string{fixture.file: phase.source}, fixture.prepare)
				}
				child := exec.Command("bash", "-euo", "pipefail", "-c", proof)
				child.Dir, child.Env = dir, append(os.Environ(), "KEROACK_BILLABLE_TESTS=1", "KEROACK_REPORT="+filepath.Join(root, "ordinary.json"))
				var stdout, stderr bytes.Buffer
				child.Stdout, child.Stderr = &stdout, &stderr
				err := child.Run()
				status := 0
				if exited, ok := err.(*exec.ExitError); ok {
					status = exited.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
				if stdout.Len() != 0 || phase.status >= 0 && status != phase.status || phase.status < 0 && status == 0 {
					t.Fatalf("%s: status %d, stdout %q, stderr %s", phase.name, status, stdout.String(), stderr.String())
				}
				diagnostic := scope + " holds a heavy test and does not declare that mode: add it to its modes"
				if phase.name == "found" && (!strings.Contains(stderr.String(), diagnostic) || !strings.Contains(stderr.String(), fixture.finding)) {
					t.Fatalf("native finding was lost: %s", stderr.String())
				}
				if phase.name == "none" && strings.Contains(stderr.String(), "does not declare") || phase.name == "error" && !strings.Contains(stderr.String(), fixture.failure) {
					t.Fatalf("native none/error was misreported: %s", stderr.String())
				}
				if _, err := os.Stat(filepath.Join(root, "ordinary.json")); !os.IsNotExist(err) {
					t.Fatal("proof wrote an ordinary report")
				}
			}
		})
	}
}

func TestHeavyModeProofKeepsNativeDiscoveryBoundaries(t *testing.T) {
	registry := loadRegistry(t)
	probe := func(t *testing.T, dir, tool, mode string) string {
		t.Helper()
		row := registry.Toolchains[tool]
		check, _ := registryFields(t, row)["ModeCheck"].(string)
		command := strings.NewReplacer("{select}", row.Modes[mode].Select, "{mode}", mode).Replace(check)
		child := exec.Command("bash", "-euo", "pipefail", "-c", "unset KEROACK_BILLABLE_TESTS\n"+command)
		child.Dir = dir
		var stderr bytes.Buffer
		child.Stderr = &stderr
		out, err := child.Output()
		if err != nil {
			t.Fatalf("%s/%s: %v: %s", tool, mode, err, stderr.String())
		}
		return string(out)
	}
	t.Run("go", func(t *testing.T) {
		dir := t.TempDir()
		sentinels(t, dir, map[string]string{
			"go.mod":           "module fixture\n\ngo 1.22\n",
			"base_test.go":     "package fixture\nimport \"testing\"\nfunc TestLight(t *testing.T) { t.Run(\"TestHeavySubtest\", func(t *testing.T) {}) }\nfunc TestQuarantineAllowed(t *testing.T) {}\nfunc TestQuarantineBillableSpend(t *testing.T) {}\n",
			"included_test.go": "//go:build proof\n\npackage fixture\nimport \"testing\"\nfunc TestHeavyIncluded(t *testing.T) {}\n",
			"excluded_test.go": "//go:build other\n\npackage fixture\nimport \"testing\"\nfunc TestHeavyExcluded(t *testing.T) {}\n",
		}, "true")
		t.Setenv("GOFLAGS", "-tags=proof")
		if got := probe(t, dir, "go", "heavy"); got != "TestHeavyIncluded\n" {
			t.Fatalf("Go listing lost its native build flags: %q", got)
		}
		t.Setenv("KEROACK_BILLABLE_TESTS", "1")
		if got := probe(t, dir, "go", "quarantine"); got != "TestQuarantineAllowed\n" {
			t.Fatalf("Go quarantine listing admitted an ungranted billable name: %q", got)
		}
	})
	t.Run("go flags", func(t *testing.T) {
		dir := t.TempDir()
		sentinels(t, dir, map[string]string{
			"go.mod":        "module fixture\n\ngo 1.22\n",
			"proof_test.go": "package fixture\nimport \"testing\"\nfunc TestHeavyFound(t *testing.T) {}\n",
		}, "true")
		for _, flags := range []string{"-json", "-skip=TestHeavyFound"} {
			t.Run(flags, func(t *testing.T) {
				t.Setenv("GOFLAGS", flags)
				if got := probe(t, dir, "go", "heavy"); got != "TestHeavyFound\n" {
					t.Fatalf("Go listing with GOFLAGS=%s lost an undeclared heavy test: %q", flags, got)
				}
			})
		}
	})
	t.Run("rust", func(t *testing.T) {
		dir := t.TempDir()
		files := map[string]string{
			"Cargo.toml":           "[package]\nname = \"fixture\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"src/lib.rs":           "#[test] fn heavy_unignored() {}\n/// ```ignore\n/// assert_eq!(1, 1);\n/// ```\npub fn documentation() {}\nmod nested { #[test] #[ignore] fn heavy_found() {} }\n",
			"tests/integration.rs": "#[test] #[ignore] fn integration_found() {}\n",
		}
		for _, name := range []string{"contract_found", "host_found", "e2e_found", "billable_found", "quarantine_found", "quarantine_billable"} {
			files["src/lib.rs"] += "#[test] #[ignore] fn " + name + "() {}\n"
		}
		sentinels(t, dir, files, "cargo generate-lockfile --offline -q")
		for mode, want := range map[string][]string{
			"contract": {"contract_found"}, "heavy": {"nested::heavy_found", "integration_found", "src/lib.rs - documentation (line 2)"},
			"host": {"host_found"}, "e2e": {"e2e_found"}, "billable": {"billable_found"}, "quarantine": {"quarantine_found"},
		} {
			var got []string
			for _, line := range strings.Split(strings.TrimSpace(probe(t, dir, "rust", mode)), "\n") {
				got = append(got, strings.TrimSuffix(line, ": test"))
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("Rust %s: %v, want %v", mode, got, want)
			}
		}
	})
	t.Run("cmake", func(t *testing.T) {
		dir := t.TempDir()
		sentinels(t, dir, map[string]string{
			"CMakeLists.txt":    "cmake_minimum_required(VERSION 3.28)\nproject(fixture NONE)\nenable_testing()\nadd_test(NAME light COMMAND true)\n",
			"CMakePresets.json": `{"version":6,"configurePresets":[{"name":"base","hidden":true,"binaryDir":"${sourceDir}/build"},{"name":"default","inherits":"base"}],"testPresets":[{"name":"base","hidden":true,"configurePreset":"default"},{"name":"default","inherits":"base"}]}`,
		}, "cmake --preset default > /dev/null")
		if got := probe(t, dir, "cmake", "heavy"); got != "" {
			t.Fatalf("an inherited default preset found a heavy test: %q", got)
		}
		sentinels(t, dir, map[string]string{"CMakeLists.txt": "cmake_minimum_required(VERSION 3.28)\nproject(fixture NONE)\nenable_testing()\nfunction(labelled name)\nadd_test(NAME ${name} COMMAND true)\nset_tests_properties(${name} PROPERTIES LABELS \"${ARGN}\")\nendfunction()\nlabelled(found heavy)\nlabelled(disabled heavy)\nset_tests_properties(disabled PROPERTIES DISABLED TRUE)\nlabelled(overlap heavy e2e)\n"}, "cmake --preset default > /dev/null")
		found := strings.Fields(probe(t, dir, "cmake", "heavy"))
		slices.Sort(found)
		if !slices.Equal(found, []string{"disabled", "found"}) {
			t.Fatalf("CTest lost disabled membership or its overlapping-label exclusion: %v", found)
		}
		for _, file := range []string{"CMakeCache.txt", "CTestTestfile.cmake"} {
			path := filepath.Join(dir, "build", file)
			if err := os.Rename(path, path+".saved"); err != nil {
				t.Fatal(err)
			}
			check, _ := registryFields(t, registry.Toolchains["cmake"])["ModeCheck"].(string)
			command := strings.ReplaceAll(check, "{select}", registry.Toolchains["cmake"].Modes["heavy"].Select)
			child := exec.Command("bash", "-euo", "pipefail", "-c", command)
			child.Dir = dir
			output, err := child.CombinedOutput()
			if exited, ok := err.(*exec.ExitError); !ok || exited.ExitCode() != 2 || !strings.Contains(string(output), "needs the configured tree in build") {
				t.Fatalf("missing %s did not fail preflight: %v %s", file, err, output)
			}
			if err := os.Rename(path+".saved", path); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("node", func(t *testing.T) {
		dir := t.TempDir()
		sentinels(t, dir, map[string]string{"proof.test.mjs": "import {describe,test} from 'node:test';\ndescribe('heavy: suite', () => { test('e2e: nested', () => {}); });\n"}, "true")
		for mode, name := range map[string]string{"heavy": "heavy: suite", "e2e": "e2e: nested"} {
			if got := probe(t, dir, "node-tests", mode); !strings.Contains(got, name) || mode == "heavy" && strings.Contains(got, "e2e: nested") {
				t.Errorf("Node's nested name lost %s membership: %s", mode, got)
			}
		}
		// A union can run this ordinary child only through the heavy suite; separate probes
		// preserve the e2e probe's lack of a native matching record.
		if err := os.WriteFile(filepath.Join(dir, "proof.test.mjs"), []byte("import {describe,test} from 'node:test'; describe('heavy: suite', () => { test('light', () => {}); });\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := probe(t, dir, "node-tests", "e2e"); got != "" {
			t.Fatalf("Node fabricated membership from its passing file record: %q", got)
		}
		for _, name := range []string{"heavy: skipped", `heavy: escaped > name \\ tail`} {
			encoded, _ := json.Marshal(name)
			if err := os.WriteFile(filepath.Join(dir, "proof.test.mjs"), []byte("import {test} from 'node:test'; test("+string(encoded)+", {skip:true}, () => {});\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := probe(t, dir, "node-tests", "heavy"); !strings.Contains(got, "ok 1 - heavy:") || !strings.Contains(got, "# SKIP") {
				t.Fatalf("Node's own-skipped/escaped name lost native membership: %q", got)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "proof.test.mjs"), []byte("import {test} from 'node:test'; test('quarantine: billable: spend', () => {}); test('quarantine: safe', () => {});\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := probe(t, dir, "node-tests", "quarantine"); !strings.Contains(got, "quarantine: safe") || strings.Contains(got, "billable:") {
			t.Fatalf("Node's quarantine proof admitted an ungranted billable selection: %q", got)
		}
	})
}

func TestHeavyAnEmptyModeLanePassesUnderItsRunner(t *testing.T) {
	registry := loadRegistry(t)
	for toolchain, files := range map[string]map[string]string{
		"go": {"go.mod": "module empty\n\ngo 1.22\n", "a_test.go": "package empty\n\nimport \"testing\"\n\nfunc TestLight(t *testing.T) {}\n"},
		"rust": {"Cargo.toml": "[package]\nname = \"empty\"\nversion = \"0.1.0\"\nedition = \"2021\"\n", "src/lib.rs": "",
			"tests/light.rs": "#[test]\nfn light() {}\n"},
		"node-tests": {"package.json": "{}\n", "a.test.mjs": "import test from 'node:test';\n\ntest('light', () => {});\n"},
		"cmake": {"CMakeLists.txt": "cmake_minimum_required(VERSION 3.28)\nproject(empty NONE)\nenable_testing()\nadd_test(NAME light COMMAND true)\n",
			"CMakePresets.json": `{"version": 6, "configurePresets": [{"name": "default", "binaryDir": "${sourceDir}/build"}],` +
				`"testPresets": [{"name": "default", "configurePreset": "default"}]}`},
	} {
		t.Run(toolchain, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("CARGO_TARGET_DIR", filepath.Join(dir, "target"))
			prepared := map[string]string{"rust": "cargo generate-lockfile --offline -q", "cmake": "cmake --preset default > /dev/null"}[toolchain]
			sentinels(t, dir, files, cmp.Or(prepared, "true"))
			rule := registry.Toolchains[toolchain]
			for mode, definition := range rule.Modes {
				for _, test := range definition.Tests {
					command := strings.NewReplacer("{selected}", "", "{report}", registry.Reports[rule.Tests.Report].Record).Replace(rule.Tests.selecting(strings.ReplaceAll(test, "{select}", definition.Select), false))
					run := exec.Command("bash", "-euo", "pipefail", "-c", command)
					run.Dir, run.Env = dir, append(os.Environ(), "KEROACK_REPORT="+filepath.Join(dir, mode))
					if output, err := run.CombinedOutput(); err != nil {
						t.Errorf("%s's empty %s lane: %v\n%s", toolchain, mode, err, output)
					}
				}
			}
		})
	}
}

// A Go run asks the engine for its build's cause only when a package failed to build, never
// after a test's assertion failed.
func TestHeavyAGoRunAsksItsBuildsCauseOnlyOfAFailedBuild(t *testing.T) {
	rule := loadRegistry(t).Toolchains["go"].Tests
	for source, want := range map[string]struct {
		asked bool
		event string
	}{
		"func TestA(t *testing.T) { t.Fatal(\"red\") }\n": {false, `"Action":"fail","Package":"m/a","Test":"TestA"`},
		"func TestA(t *testing.T) { _ = New() }\n":        {true, `"Action":"build-fail"`},
	} {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		sentinels(t, dir, map[string]string{"go.mod": "module m\n\ngo 1.22\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\n" + source}, "true")
		engine := filepath.Join(dir, "engine")
		if err := os.WriteFile(engine, []byte("#!/bin/sh\ntouch \"$0.asked\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		report := loadRegistry(t).Reports[rule.Report]
		command := strings.NewReplacer("{selected}", "a/a_test.go", "{report}", report.Record, "{engine}", engine).Replace(rule.selecting(rule.Run, true))
		run := exec.Command("bash", "-euo", "pipefail", "-c", command)
		run.Dir, run.Env = dir, append(os.Environ(), "KEROACK_REPORT="+filepath.Join(dir, "report.json"))
		var exit *exec.ExitError
		if err := run.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Errorf("%q: %v, want go test's exit 1", source, err)
		}
		if raw, _ := os.ReadFile(filepath.Join(dir, "report.json.raw")); !strings.Contains(string(raw), want.event) {
			t.Errorf("%q: the run recorded no %s: %s", source, want.event, raw)
		}
		if _, err := os.Stat(engine + ".asked"); (err == nil) != want.asked {
			t.Errorf("%q: asked %v, want %v", source, err == nil, want.asked)
		}
	}
}

// A project test whose test file cannot build on names it cannot resolve says so, from its
// compiler's own diagnostics, which its toolchain's run records: cargo's JSON messages, and dart
// analyze's after Dart's failed run, and go/types' codes, which the engine reads after Go's. A
// real compiler's other error leaves the cause other, and so does one package's of two.
func TestHeavyARunsFailedBuildSaysWhetherItsNamesWereUnresolved(t *testing.T) {
	t.Setenv("GOFLAGS", "") // the plain build its causes mean, whatever the caller's
	registry := loadRegistry(t)
	engine := filepath.Join(t.TempDir(), "keroack-provision")
	if output, err := exec.Command("go", "build", "-o", engine, "../../cmd/keroack-provision").CombinedOutput(); err != nil {
		t.Fatalf("building the engine: %v %s", err, output)
	}
	module := map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n\ntype T struct{}\n\nfunc Old() int { return 1 }\n",
		"a/x_test.go": "package a_test\n\nimport (\n\t\"testing\"\n\n\t\"m/a\"\n)\n\nfunc TestOld(t *testing.T) { _ = a.Old() }\n",
		"b/b.go":      "package b\n", "b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n"}
	with := func(files map[string]string) map[string]string {
		files, given := maps.Clone(module), files
		maps.Copy(files, given)
		return files
	}
	for _, test := range []struct {
		toolchain, file, prepare string
		files                    map[string]string
		cause                    string
	}{
		{"rust", "tests/a.rs", "cargo generate-lockfile --offline -q",
			map[string]string{"Cargo.toml": "[package]\nname = \"r\"\nversion = \"0.1.0\"\nedition = \"2021\"\n", "src/lib.rs": "",
				"tests/a.rs": "use r::missing;\n\n#[test]\nfn t() {\n    undefined_fn();\n}\n"}, "unresolved"},
		{"rust", "tests/a.rs", "cargo generate-lockfile --offline -q",
			map[string]string{"Cargo.toml": "[package]\nname = \"r\"\nversion = \"0.1.0\"\nedition = \"2021\"\n", "src/lib.rs": "",
				"tests/a.rs": "#[test]\nfn t() {\n    let _x: u8 = \"s\";\n}\n"}, "other"},
		{"dart-tests", "test/a_test.dart", "dart pub get --offline > /dev/null",
			map[string]string{"pubspec.yaml": "name: p\nenvironment:\n  sdk: ^3.0.0\ndev_dependencies:\n  test: any\n",
				"test/a_test.dart": "import 'package:test/test.dart';\nimport 'gone.dart';\n\nvoid main() => test('t', () => undefinedFn());\n"}, "unresolved"},
		{"dart", "test/a_test.dart", "dart pub get --offline > /dev/null",
			map[string]string{"pubspec.yaml": "name: p\nenvironment:\n  sdk: ^3.0.0\ndev_dependencies:\n  test: any\n",
				"test/a_test.dart": "import 'package:test/test.dart';\n\nvoid main() => test('t', () => undefinedFn());\n"}, "unresolved"},
		{"flutter", "test/a_test.dart", "flutter pub get --offline > /dev/null",
			map[string]string{"pubspec.yaml": "name: p\nenvironment:\n  sdk: ^3.0.0\ndependencies:\n  flutter:\n    sdk: flutter\ndev_dependencies:\n  flutter_test:\n    sdk: flutter\n",
				"test/a_test.dart": "import 'package:flutter_test/flutter_test.dart';\n\nvoid main() => test('t', () => Nope());\n"}, "unresolved"},
		{"flutter-tests", "test/a_test.dart", "flutter pub get --offline > /dev/null",
			map[string]string{"pubspec.yaml": "name: p\nenvironment:\n  sdk: ^3.0.0\ndependencies:\n  flutter:\n    sdk: flutter\ndev_dependencies:\n  flutter_test:\n    sdk: flutter\n",
				"test/a_test.dart": "import 'package:flutter_test/flutter_test.dart';\n\nvoid main() => test('t', () => Nope());\n"}, "unresolved"},
		{"dart-tests", "test/a_test.dart", "dart pub get --offline > /dev/null",
			map[string]string{"pubspec.yaml": "name: p\nenvironment:\n  sdk: ^3.0.0\ndev_dependencies:\n  test: any\n",
				"test/a_test.dart": "import 'package:test/test.dart';\n\nvoid main() => test('t', () { int i = 's'; });\n"}, "other"},
		{"go", "a/a_test.go", "true", with(map[string]string{
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { _, _, _ = New(), T{}.Method, T{Field: 1} }\n"}), "unresolved"},
		{"go", "a/a_test.go", "true", with(map[string]string{
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { var _ int = Old() + \"s\" }\n"}), "other"},
		{"go", "a/a_test.go b/b_test.go", "true", with(map[string]string{
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { _ = New() }\n",
			"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { var _ int = \"s\" }\n"}), "other"},
	} {
		t.Run(test.toolchain+" "+test.cause, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("CARGO_TARGET_DIR", filepath.Join(dir, "target"))
			sentinels(t, dir, test.files, test.prepare)
			rule := registry.Toolchains[test.toolchain].Tests
			report := registry.Reports[rule.Report]
			command := strings.NewReplacer("{selected}", test.file, "{report}", report.Record, "{engine}", engine).Replace(rule.selecting(rule.Run, true))
			run := exec.Command("bash", "-euo", "pipefail", "-c", command)
			run.Dir, run.Env = dir, append(os.Environ(), "KEROACK_REPORT="+filepath.Join(dir, "report.json"))
			if output, err := run.CombinedOutput(); err == nil {
				t.Fatalf("the run passed: %s", output)
			}
			filter := exec.Command("jq", "-nRc", "--arg", "checkout", dir+"/", report.Filter, filepath.Join(dir, "report.json.raw"))
			output, err := filter.Output()
			if err != nil || !strings.Contains(string(output), `"build":"failed","build_cause":"`+test.cause+`"`) {
				t.Errorf("%v: %s", err, output)
			}
		})
	}
}

const goOperatorInventory = `
[[project.go-operator-e2e]]
package = "fixture/bootstrap"
tests = ["TestE2EOperator"]
`

const goOperatorSentinel = `package bootstrap_test

import "testing"

func TestE2EOperator(t *testing.T) { t.Fatal("operator sentinel executed") }
`

func runGoSelection(t *testing.T, root, command, report string) (int, string) {
	t.Helper()
	child := exec.Command("bash", "-euo", "pipefail", "-c", command)
	child.Dir = root
	child.Env = append(os.Environ(), "KEROACK_REPORT="+report)
	output, err := child.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(output)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(output)
}

func assertGoReport(t *testing.T, raw, filter string, want ...string) {
	t.Helper()
	output, err := exec.Command("jq", "-nR", filter, raw).CombinedOutput()
	if err != nil {
		t.Fatalf("filtering Go reports: %v: %s", err, output)
	}
	var report struct {
		Complete bool
		Tests    []struct{ ID, Outcome string }
	}
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, test := range report.Tests {
		got = append(got, test.ID+" "+test.Outcome)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !report.Complete || !slices.Equal(got, want) {
		t.Errorf("report = %s, want complete with %v", output, want)
	}
	events, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(events), "\n") {
		var event struct{ Package, Test string }
		if line != "" && json.Unmarshal([]byte(line), &event) == nil &&
			(event.Package == "fixture/bootstrap" && event.Test == "TestE2EOperator" ||
				event.Package == "fixture/nested/disjoint" && event.Test == "TestE2EDifferent") {
			t.Errorf("operator event in the source report: %s", line)
		}
	}
}

func TestHeavyGoOperatorProofChecksExactNativeInventory(t *testing.T) {
	for _, row := range []struct {
		name, modes, bootstrap, peer string
		status                       int
		want, absent                 []string
	}{
		{"operator-only", "", goOperatorSentinel, "", 0,
			[]string{"operator-only", "fixture/bootstrap::TestE2EOperator"}, []string{"does not declare"}},
		{"mixed-undeclared", "", goOperatorSentinel + "\nfunc TestE2EOperatorRoundTrip(t *testing.T) {}\n", "func TestE2EOperator(t *testing.T) {}", 1,
			[]string{"root holds a e2e test and does not declare that mode", "fixture/bootstrap::TestE2EOperatorRoundTrip", "fixture/nested/peer::TestE2EOperator"}, nil},
		{"declared", fixtureModes, goOperatorSentinel, "func TestE2EOperator(t *testing.T) {}", 0,
			[]string{"operator-only", "fixture/bootstrap::TestE2EOperator"}, []string{"fixture/nested/peer::TestE2EOperator"}},
		{"stale", fixtureModes, goOperatorSentinel, "func TestE2EGone(t *testing.T) {}", 1,
			[]string{"operator-only proof outstanding: fixture/bootstrap::TestE2EOperator", "stale go-operator-e2e identity: fixture/bootstrap::TestE2EGone"}, []string{"does not declare"}},
		{"broken", fixtureModes, goOperatorSentinel + "\nfunc broken(\n", "", 1,
			[]string{"operator_test.go", "expected"}, []string{"stale", "does not declare"}},
		{"other-mode", "", goOperatorSentinel + "\nfunc TestHeavyOrdinary(t *testing.T) {}\n", "", 1,
			[]string{"operator-only", "root holds a heavy test and does not declare that mode", "TestHeavyOrdinary"}, []string{"holds a e2e test"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := map[string]string{
				".keroack/project.toml":      marker(row.modes) + goOperatorInventory,
				"go.mod":                     "module fixture\n\ngo 1.22\n",
				"bootstrap/base.go":          "package bootstrap\n",
				"bootstrap/operator_test.go": row.bootstrap,
				"nested/peer/peer_test.go":   "package peer\nimport \"testing\"\nfunc TestLight(t *testing.T) {}\n" + row.peer + "\n",
			}
			switch row.name {
			case "stale":
				files[".keroack/project.toml"] = strings.Replace(files[".keroack/project.toml"],
					`"TestE2EOperator"`, `"TestE2EOperator", "TestE2EGone"`, 1)
			case "operator-only":
				files[".keroack/project.toml"] += "\n[components.child]\npath = \"child\"\n"
				files["child/go.mod"] = "module fixture/child\n\ngo 1.22\n"
				files["child/child_test.go"] = strings.Replace(goOperatorSentinel, "package bootstrap_test", "package child", 1)
			}
			root := trackedProject(t, files)
			plan := planned(t, root)
			if row.modes == "" && lane(plan, "test-go-e2e") != nil {
				t.Error("the inventory declares an E2E lane")
			}
			report := filepath.Join(root, "report")
			status, output := runGoSelection(t, root, lane(plan, "quality-go").ModeCheck, report)
			if status != row.status {
				t.Errorf("proof status %d, want %d: %s", status, row.status, output)
			}
			for _, want := range row.want {
				if !strings.Contains(output, want) {
					t.Errorf("proof did not report %q: %s", want, output)
				}
			}
			for _, absent := range row.absent {
				if strings.Contains(output, absent) {
					t.Errorf("unexpected proof diagnostic %q: %s", absent, output)
				}
			}
			if row.name == "operator-only" {
				status, output := runGoSelection(t, filepath.Join(root, "child"), lane(plan, "quality-child").ModeCheck, report)
				if status != 1 || !strings.Contains(output, "child holds a e2e test and does not declare that mode") ||
					!strings.Contains(output, "\nTestE2EOperator\n") || strings.Contains(output, "go-operator-e2e") {
					t.Errorf("the Go component lost its own mode proof: %d %s", status, output)
				}
			}
			for _, file := range []string{report, report + ".raw"} {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Errorf("proof wrote to the ordinary report: %s", file)
				}
			}
		})
	}
}

func TestHeavyGoOperatorExclusionsPartitionNativeRuns(t *testing.T) {
	for _, name := range []string{"mixed", "disjoint", "failed-group", "e2e-targeted", "targeted", "targeted-build", "targeted-load", "targeted-inherited-skip", "targeted-list-mode"} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{
				".keroack/project.toml":      marker(`modes = ["e2e"]`) + goOperatorInventory,
				"go.mod":                     "module fixture\n\ngo 1.22\n",
				"bootstrap/base.go":          "package bootstrap\n",
				"bootstrap/operator_test.go": goOperatorSentinel + "\nfunc TestE2EOperatorRoundTrip(t *testing.T) {}\n",
				"nested/peer/peer_test.go":   "package peer\nimport \"testing\"\nfunc TestE2EOperator(t *testing.T) {}\n",
			}
			want := []string{"fixture/bootstrap::TestE2EOperatorRoundTrip passed", "fixture/nested/peer::TestE2EOperator passed"}
			status := 0
			switch name {
			case "disjoint":
				files[".keroack/project.toml"] += strings.NewReplacer("fixture/bootstrap", "fixture/nested/disjoint",
					"TestE2EOperator", "TestE2EDifferent").Replace(goOperatorInventory)
				files["bootstrap/operator_test.go"] += "\nfunc TestE2EDifferent(t *testing.T) {}\n"
				files["nested/disjoint/disjoint_test.go"] = "package disjoint\nimport \"testing\"\n" +
					"func TestE2EDifferent(t *testing.T) { t.Fatal(\"second operator sentinel executed\") }\n" +
					"func TestE2EOperator(t *testing.T) {}\n"
				want = append(want, "fixture/bootstrap::TestE2EDifferent passed", "fixture/nested/disjoint::TestE2EOperator passed")
			case "failed-group":
				files["nested/peer/peer_test.go"] = "package peer\nimport \"testing\"\nfunc TestE2EOperator(t *testing.T) { t.Fatal(\"ordinary failure\") }\n"
				want[1], status = "fixture/nested/peer::TestE2EOperator failed", 1
			case "targeted":
				files["bootstrap/operator_test.go"] += "\nfunc TestLight(t *testing.T) {}\n"
				want = append(want, "fixture/bootstrap::TestLight passed")
			case "e2e-targeted":
				want = want[:1]
			case "targeted-load":
				files["bootstrap/base.go"] += "import _ \"fixture/missing\"\n"
				want, status = want[1:], 1
			case "targeted-inherited-skip", "targeted-list-mode":
				files["bootstrap/tagged_test.go"] = "//go:build inventory\n\n" + goOperatorSentinel
				files["bootstrap/operator_test.go"] = `package bootstrap_test
import "testing"
func TestE2EOperatorRoundTrip(t *testing.T) {}
` + `
func TestLight(t *testing.T) {
	t.Run("with space", func(t *testing.T) { t.Fatal("inherited skip was lost") })
	t.Run("other", func(t *testing.T) {})
}
`
				want = append(want, "fixture/bootstrap::TestLight passed", "fixture/bootstrap::TestLight/other passed")
			case "targeted-build":
				files["bootstrap/operator_test.go"] += "\nfunc TestLight(t *testing.T) { _ = Undefined }\n"
				want, status = want[1:], 1
			}
			files["nested/unselected/unselected_test.go"] = "package unselected\nimport \"testing\"\nfunc TestLight(t *testing.T) {}\n"
			root := trackedProject(t, files)
			report := filepath.Join(root, "report")
			if name == "targeted-inherited-skip" || name == "targeted-list-mode" {
				flags := "GOFLAGS=-short -tags=inventory -skip=^TestE2EOperatorRoundTrip$ '-skip=^TestLight$/^with[ _]space$'"
				if name == "targeted-list-mode" {
					flags += " -m"
				}
				settings := filepath.Join(root, "go.env")
				if err := os.WriteFile(settings, []byte(flags+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GOENV", settings)
				t.Setenv("GOFLAGS", "")
			}
			var command, filter string
			if strings.HasPrefix(name, "targeted") {
				runs, err := loadRegistry(t).Test(root, "linux", []string{"bootstrap/operator_test.go", "nested/peer/peer_test.go"})
				if err != nil || len(runs) != 1 {
					t.Fatalf("planning direct Go test: %v, %v", runs, err)
				}
				run := runs[0]
				command, filter = run.Commands[len(run.Commands)-1], run.Report
				engine := filepath.Join(root, "engine")
				t.Setenv("KEROACK_ENGINE", engine)
				if err := os.WriteFile(engine, []byte("#!/bin/bash\n[[ $1 == go-build-cause ]] || exit 2\nshift\nprintf '%s\\n' \"$@\" > \"$0.asked\"\n"+
					"printf '%s\\n' '{\"ImportPath\":\"fixture/bootstrap\",\"BuildCause\":\"unresolved\"}'\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				entry := lane(planned(t, root), "test-go-e2e")
				selected := ""
				if name == "e2e-targeted" {
					selected = "bootstrap/operator_test.go"
				}
				command, filter = strings.ReplaceAll(entry.Tests[0], "{selected}", selected), entry.Report
			}
			got, output := runGoSelection(t, root, command, report)
			if got != status {
				t.Errorf("run status %d, want %d: %s", got, status, output)
			}
			if name == "targeted-load" && !strings.Contains(output, "fixture/missing") {
				t.Errorf("native package-load diagnostic was lost: %s", output)
			}
			if name == "targeted-build" {
				asked, err := os.ReadFile(filepath.Join(root, "engine.asked"))
				if err != nil || string(asked) != "./bootstrap\n./nested/peer\n" || !strings.Contains(output, "undefined: Undefined") {
					t.Errorf("native build diagnosis: %q, %v: %s", asked, err, output)
				}
				raw, err := os.ReadFile(report + ".raw")
				if err != nil || !bytes.Contains(raw, []byte(`"BuildCause":"unresolved"`)) {
					t.Errorf("build cause was lost: %v: %s", err, raw)
				}
			}
			assertGoReport(t, report+".raw", filter, want...)
		})
	}
}

func TestHeavyGoOperatorInventoryRefusesNonUniqueSelection(t *testing.T) {
	for _, duplicate := range []bool{true, false} {
		name := "ambiguous"
		if !duplicate {
			name = "stale"
		}
		t.Run(name, func(t *testing.T) {
			const ordinary = "\nfunc TestE2EOrdinary(t *testing.T) { t.Fatal(\"ordinary companion executed\") }\n"
			files := map[string]string{
				".keroack/project.toml":      marker(`modes = ["e2e"]`) + goOperatorInventory,
				"go.mod":                     "module fixture\n\ngo 1.22\n",
				"bootstrap/base.go":          "package bootstrap\n",
				"bootstrap/operator_test.go": "package bootstrap_test\nimport \"testing\"\n" + ordinary,
				"nested/peer/peer_test.go":   "package peer\nimport \"testing\"\nfunc TestE2EOperator(t *testing.T) {}\n",
			}
			if duplicate {
				files["bootstrap/operator_test.go"] = goOperatorSentinel + ordinary
				files["bootstrap/internal_test.go"] = strings.ReplaceAll(goOperatorSentinel, "package bootstrap_test", "package bootstrap")
			}
			root := trackedProject(t, files)
			plan := planned(t, root)
			direct, err := loadRegistry(t).Test(root, "linux", []string{"bootstrap/operator_test.go"})
			if err != nil {
				t.Fatal(err)
			}
			report := filepath.Join(root, "report")
			for _, call := range []struct{ name, command string }{
				{"proof", lane(plan, "quality-go").ModeCheck},
				{"e2e", strings.ReplaceAll(lane(plan, "test-go-e2e").Tests[0], "{selected}", "bootstrap/operator_test.go")},
				{"direct", direct[0].Commands[len(direct[0].Commands)-1]},
			} {
				t.Run(call.name, func(t *testing.T) {
					status, output := runGoSelection(t, root, call.command, report)
					if status == 0 || !strings.Contains(output, name+" go-operator-e2e identity: fixture/bootstrap::TestE2EOperator") ||
						strings.Contains(output, "companion executed") || strings.Contains(output, "outstanding: fixture/bootstrap::TestE2EOperator") {
						t.Errorf("%s inventory status %d: %s", name, status, output)
					}
				})
			}
			peer, err := loadRegistry(t).Test(root, "linux", []string{"nested/peer/peer_test.go"})
			if err != nil {
				t.Fatal(err)
			}
			report = filepath.Join(root, "peer-report")
			if status, output := runGoSelection(t, root, peer[0].Commands[len(peer[0].Commands)-1], report); status != 0 {
				t.Fatalf("unrelated peer failed: %d %s", status, output)
			}
			assertGoReport(t, report+".raw", peer[0].Report, "fixture/nested/peer::TestE2EOperator passed")
		})
	}
}

func TestHeavyGoOperatorSelectionReplaysLiteralPackages(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml":      marker(`modes = ["e2e"]`) + goOperatorInventory,
		"go.mod":                     "module fixture\n\ngo 1.22\n",
		"bootstrap/base.go":          "package bootstrap\n",
		"bootstrap/operator_test.go": goOperatorSentinel + "\nfunc TestE2EOperatorRoundTrip(t *testing.T) {}\n",
		"nested/peer/peer_test.go":   "package peer\nimport \"testing\"\nfunc TestE2EOperator(t *testing.T) {}\n",
		"nested/other/other_test.go": "package other\nimport \"testing\"\nfunc TestUnselected(t *testing.T) { t.Fatal(\"selection widened\") }\n",
	})
	moved := filepath.Join(t.TempDir(), "checkout...")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	runs, err := loadRegistry(t).Test(moved, "linux", []string{"bootstrap/operator_test.go", "nested/peer/peer_test.go", "missing/missing_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEROACK_ENGINE", "true")
	report := filepath.Join(moved, "report")
	status, output := runGoSelection(t, moved, runs[0].Commands[len(runs[0].Commands)-1], report)
	if status != 1 || !strings.Contains(output, "directory not found") || !strings.Contains(output, "checkout.../missing") ||
		strings.Contains(output, "directory prefix") {
		t.Errorf("literal selection status %d: %s", status, output)
	}
	want := []string{"fixture/bootstrap::TestE2EOperatorRoundTrip passed", "fixture/nested/peer::TestE2EOperator passed"}
	assertGoReport(t, report+".raw", runs[0].Report, want...)
	entry := lane(planned(t, moved), "test-go-e2e")
	report = filepath.Join(moved, "whole-report")
	if status, output := runGoSelection(t, moved, strings.ReplaceAll(entry.Tests[0], "{selected}", ""), report); status != 0 {
		t.Fatalf("whole selection status %d: %s", status, output)
	}
	assertGoReport(t, report+".raw", entry.Report, want...)

	direct := exec.Command("env", "-u", "CLUSTER_LIVE_PROOFS", "GOFLAGS=-short", "go", "test", "-short", "-run", "^TestE2EOperator$", "./bootstrap")
	direct.Dir = moved
	if output, err := direct.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("operator sentinel executed")) {
		t.Errorf("native operator selection did not reach the synthetic witness: %v %s", err, output)
	}
}

func TestHeavyGoOperatorInventoryRequiresDiscoverySelector(t *testing.T) {
	for _, row := range []string{"missing-mode", "blank", "invalid", "missing-proof"} {
		t.Run(row, func(t *testing.T) {
			registry := loadRegistry(t)
			goTool := registry.Toolchains["go"]
			goTool.ModeCheck = "true"
			e2e := goTool.Modes["e2e"]
			switch row {
			case "missing-mode":
				delete(goTool.Modes, "e2e")
			case "blank":
				e2e.Select = " "
				goTool.Modes["e2e"] = e2e
			case "invalid":
				e2e.Select = "["
				goTool.Modes["e2e"] = e2e
			case "missing-proof":
				goTool.ModeCheck = ""
				goTool.Modes = nil
			}
			if err := registry.check(); err != nil {
				t.Fatalf("the registry without the opt-in marker must remain admissible: %v", err)
			}

			root := trackedProject(t, map[string]string{
				".keroack/project.toml":      marker() + goOperatorInventory,
				"go.mod":                     "module fixture\n\ngo 1.22\n",
				"bootstrap/base.go":          "package bootstrap\n",
				"bootstrap/operator_test.go": goOperatorSentinel,
			})
			plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err == nil || !strings.Contains(err.Error(), "go-operator-e2e requires a Go mode proof and a nonempty valid E2E discovery selector") {
				t.Errorf("planning with %s: %v", row, err)
				if err == nil && row == "missing-mode" {
					status, output := runGoSelection(t, root, lane(plan, "quality-go").ModeCheck, filepath.Join(root, "report"))
					t.Logf("rendered proof with missing selector: status %d\n%s", status, output)
				}
			}
			if _, err := registry.Test(root, "linux", []string{"bootstrap/operator_test.go"}); err == nil ||
				!strings.Contains(err.Error(), "go-operator-e2e requires a Go mode proof and a nonempty valid E2E discovery selector") {
				t.Errorf("direct selection with %s: %v", row, err)
			}
			if err := os.WriteFile(filepath.Join(root, ".keroack/project.toml"), []byte(marker()), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.Test(root, "linux", []string{"bootstrap/operator_test.go"}); err != nil {
				t.Errorf("a legacy consumer was refused: %v", err)
			}
		})
	}
}

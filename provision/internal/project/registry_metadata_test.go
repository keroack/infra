package project

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// A lane's role is structural: a toolchain without a lane of its own cannot be a component, and a
// toolchain's lane runs as its component's whatever the toolchain's name.
func TestHeavyLaneRolesDoNotDependOnIDs(t *testing.T) {
	t.Run("a toolchain without a lane cannot be a component", func(t *testing.T) {
		registry := loadRegistry(t)
		registry.Toolchains["go"].Lane = nil
		if _, err := registry.ReadMarker(testedProject(t)); err == nil {
			t.Error("accepted a component of a toolchain without a lane")
		}
	})
	t.Run("a toolchain's lane runs as a component whatever its name", func(t *testing.T) {
		registry := loadRegistry(t)
		toolchain := registry.Toolchains["go"]
		registry.Toolchains["golang"] = toolchain
		delete(registry.Toolchains, "go")
		plan, err := registry.Plan(testedProject(t), infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		engine := slices.DeleteFunc(slices.Clone(plan.Lanes), func(lane Planned) bool { return lane.Component != "engine" || lane.Mode != "light" })
		if len(engine) != 1 || engine[0].ID != "quality-engine" || !slices.Equal(engine[0].Commands, toolchain.Lane.Commands) {
			t.Errorf("the component's lane depends on its toolchain's name: %+v", engine)
		}
	})
}

const hostRegistry = `
shared = []
[stages]
candidate = "mapped"
landing = "mapped"
weekly = "full"
release = "full"
grant = "full"
[[pin-reach]]
reach = "suites"
modes = ["light"]
paths = ["**"]
[project]
requires = []
sync = ["sync"]
[project.quality]
name = "Linux"
runner = "linux-runner"
host = "linux"
timeout = 1
commands = ["quality"]
[env.linux]
SYSTEM = "linux"
[env.studio]
SYSTEM = "studio"
[[modes]]
name = "light"
triggers = ["candidate"]
blocking = true
[[modes]]
name = "contract"
label = "Contract tests"
blocking = true
triggers = ["candidate"]
once = true
hosts = ["studio"]
[[modes]]
name = "heavy"
label = "Heavy tests"
blocking = true
triggers = ["candidate"]
hosts = ["studio"]
[platforms.custom]
label = "Custom"
runner = "custom-runner"
host = "studio"
timeout = 1
[toolchains.demo]
mode-check = "true"
markers = [{ file = "demo_test.go" }]
layers = ["base"]
hosts = ["studio"]
trees = true
[toolchains.demo.tests]
tests = ["*_test.go"]
code = ["*.go"]
run = "true"
[toolchains.demo.lane]
name = "Studio"
runner = "studio-runner"
host = "studio"
timeout = 1
tests = ["light"]
[toolchains.demo.modes.contract]
find = "witness"
timeout = 1
tests = ["contract"]
[toolchains.demo.modes.heavy]
find = "witness"
timeout = 1
tests = ["heavy"]
[toolchains.demo.targets.custom]
hosts = ["studio"]
commands = ["build"]
[toolchains.demo.targets.custom.checks]
hosts = ["studio"]
files = "*_test.go"
per-entry = 1
modes = { light = ["check {files}"] }
`

func TestHeavyDeclaredHostsSelectEnvironmentAndModes(t *testing.T) {
	registry, err := ReadRegistry(strings.NewReader(hostRegistry))
	if err != nil {
		t.Errorf("declared registry host was refused: %v", err)
		return
	}
	root := t.TempDir()
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\nmodes = [\"contract\", \"heavy\"]\n",
		"demo_test.go":          "// witness\n", "custom/README": "",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	plan, err := registry.Plan(root, infraRoot, "hosted", "studio")
	if err != nil {
		t.Errorf("registry host could not plan: %v", err)
		return
	}
	var modes []string
	for _, lane := range plan.Lanes {
		if lane.Mode != "light" {
			modes = append(modes, lane.ID)
		}
	}
	if want := []string{"test-demo-contract", "test-demo-heavy"}; !slices.Equal(modes, want) {
		t.Errorf("mode hosts and cardinality: %v, want %v", modes, want)
	}
	for id, system := range map[string]string{"quality": "linux", "quality-demo": "studio", "test-demo-contract": "studio", "test-demo-light-custom-shard-1": "studio", "build-custom": "studio"} {
		if got := lane(plan, id); got == nil || got.Env["SYSTEM"] != system {
			t.Errorf("%s environment = %+v, want %s", id, got, system)
		}
	}
	// A hosted run plans each declared host's lanes; this host runs its own and Linux's.
	local, err := registry.Plan(root, infraRoot, "host", "studio")
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	for _, lane := range local.Lanes {
		ran = append(ran, lane.ID)
	}
	if !slices.Equal(ran, []string{"quality-demo", "test-demo-light-custom-shard-1", "quality", "build-custom", "test-demo-contract", "test-demo-heavy"}) ||
		len(local.Deferred) != 0 {
		t.Errorf("on studio: ran %v, deferred %v", ran, local.Deferred)
	}
	if _, err := registry.Plan(root, infraRoot, "host", "missing"); err == nil {
		t.Error("planned undeclared host")
	}
	var document map[string]any
	if err := json.Unmarshal(PlanSchema(), &document); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(plan)
	var instance any
	if err := json.Unmarshal(data, &instance); err != nil {
		t.Fatal(err)
	}
	if err := compileSchema(t, document).Validate(instance); err != nil {
		t.Errorf("registry-named host plan violates schema 8: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(must(os.ReadFile("../../../scaffold/templates/registry.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if _, err := toml.Decode(hostRegistry, &raw); err != nil {
		t.Fatal(err)
	}
	data, _ = json.Marshal(raw)
	if err := json.Unmarshal(data, &instance); err != nil {
		t.Fatal(err)
	}
	if err := compileSchema(t, schema).Validate(instance); err != nil {
		t.Errorf("registry-named host violates registry schema: %v", err)
	}
}

func TestContractHostReferencesRequireRegistryEnvironments(t *testing.T) {
	text := string(must(os.ReadFile(registryPath)))
	for name, input := range map[string]string{
		"invalid host name": strings.Replace(text, "[env.windows]", "[env.Bad]", 1),
		"checks":            strings.Replace(text, "[toolchains.flutter.targets.web.checks]\ncomponents = [\"flutter-tests\"]\nhosts = [\"linux\"]", "[toolchains.flutter.targets.web.checks]\ncomponents = [\"flutter-tests\"]\nhosts = [\"missing\"]", 1),
		"platform":          strings.Replace(text, "[env.windows]", "[env.unused]", 1),
		"toolchain":         strings.Replace(text, "hosts = [\"linux\"]\ncapabilities = [\"cpp\", \"sccache\"]", "hosts = [\"missing\"]\ncapabilities = [\"cpp\", \"sccache\"]", 1),
		"missing lane host": strings.Replace(text, "[toolchains.go.lane]\nhost = \"linux\"", "[toolchains.go.lane]", 1),
		"lane":              strings.Replace(text, "[toolchains.go.lane]\nhost = \"linux\"", "[toolchains.go.lane]\nhost = \"missing\"", 1),
		"mode":              strings.Replace(text, "name = \"heavy\"", "name = \"heavy\"\nhosts = [\"missing\"]", 1),
		"target":            strings.Replace(text, "hosts = [\"linux\", \"macos\", \"windows\"]", "hosts = [\"missing\"]", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if input == text {
				t.Fatal("host fixture did not change")
			}
			if _, err := ReadRegistry(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), "host") {
				t.Errorf("undeclared host reference must fail: %v", err)
			}
		})
	}
}

func registryFields(t *testing.T, value any) map[string]any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestContractCurrentToolchainsDeclareExistingLaneAndValidationBehavior(t *testing.T) {
	registry := loadRegistry(t)
	for name, toolchain := range registry.Toolchains {
		t.Run(name, func(t *testing.T) {
			if toolchain.Lane != nil {
				if fields := registryFields(t, *toolchain.Lane); fields["Host"] != "linux" {
					t.Errorf("%s's lane must declare its current host: %v", name, fields)
				}
			}
			validation := registryFields(t, toolchain)["Validation"]
			if len(toolchain.Layers) > 0 {
				if want := []any{"scaffold/agents/" + name + ".md"}; !reflect.DeepEqual(validation, want) {
					t.Errorf("current instructions: %v, want %v", validation, want)
				}
			} else if validation != nil {
				t.Errorf("component-only toolchain gained validation: %v", validation)
			}
		})
	}
	for _, rule := range registry.Modes {
		declared := registryFields(t, rule)["Hosts"]
		if rule.Once && !reflect.DeepEqual(declared, []any{"linux"}) {
			t.Errorf("%s must declare its current once host: %v", rule.Name, declared)
		}
	}
}

// A test component's toolchain runs its tests' modes and links its rules and skills as the
// toolchain it serves does, from that toolchain's one table; a toolchain names one of its own
// modes, never one that names another's.
func TestATestComponentToolchainRunsItsModesAsTheToolchainItServes(t *testing.T) {
	registry := loadRegistry(t)
	for component, served := range map[string]string{"python-tests": "python", "dart-tests": "dart", "flutter-tests": "flutter"} {
		if !reflect.DeepEqual(registry.Toolchains[component].Modes, registry.Toolchains[served].Modes) {
			t.Errorf("%s runs its modes otherwise than %s", component, served)
		}
		if !slices.Equal(registry.Toolchains[component].Links, registry.Toolchains[served].Links) {
			t.Errorf("%s links %v, want %v from %s", component, registry.Toolchains[component].Links, registry.Toolchains[served].Links, served)
		}
	}
	text := string(must(os.ReadFile(registryPath)))
	for name, input := range map[string]string{
		"unknown": strings.Replace(text, `component-of = "dart"`, `component-of = "missing"`, 1),
		"chained": strings.Replace(text, `component-of = "dart"`, `component-of = "python-tests"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if input == text {
				t.Fatal("component-of fixture did not change")
			}
			if _, err := ReadRegistry(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), "modes of") {
				t.Errorf("component-of must name a toolchain with modes of its own: %v", err)
			}
		})
	}
	t.Run("redefined links", func(t *testing.T) {
		input := strings.Replace(text, "component-of = \"dart\"\n", "component-of = \"dart\"\nlinks = [\"dart\"]\n", 1)
		if input == text {
			t.Fatal("component-of links fixture did not change")
		}
		if _, err := ReadRegistry(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), "inherits links from dart") {
			t.Errorf("component-of must inherit links rather than redefine them: %v", err)
		}
	})
}

func TestRegistryRequiresModeProofCarriersAndSharedSelectors(t *testing.T) {
	for _, test := range []struct {
		name, want string
		change     func(map[string]any)
	}{
		{"command-only carrier", "go defines modes but its lane runs no tests: give it light tests or remove its modes", func(goTable map[string]any) { goTable["lane"].(map[string]any)["tests"] = []string{} }},
		{"no carrier", "go defines modes but has no light testing entry", func(goTable map[string]any) { delete(goTable, "lane") }},
		{"only an own part can use targets", "go defines modes but has no light testing entry", func(goTable map[string]any) {
			delete(goTable, "lane")
			delete(goTable, "layers")
			goTable["trees"] = true
			goTable["targets"] = map[string]any{"web": map[string]any{"commands": []string{"true"}, "tests": []string{"true"}}}
		}},
		{"shards are not a carrier", "go defines modes but has no light testing entry", func(goTable map[string]any) {
			delete(goTable, "lane")
			goTable["trees"] = true
			goTable["targets"] = map[string]any{"web": map[string]any{"commands": []string{"true"}, "checks": map[string]any{"files": "*_test.go", "per-entry": 1, "modes": map[string]any{"light": []string{"run {files}"}}}}}
		}},
		{"no proof", "go defines modes but names no mode-check", func(goTable map[string]any) { delete(goTable, "mode-check") }},
		{"no selector", "mode heavy of go needs select and a test command using {select}", func(goTable map[string]any) {
			delete(goTable["modes"].(map[string]any)["heavy"].(map[string]any), "select")
		}},
		{"hard-coded command", "mode heavy of go needs select and a test command using {select}", func(goTable map[string]any) {
			goTable["modes"].(map[string]any)["heavy"].(map[string]any)["tests"] = []string{"go test -count=1 -run old ./..."}
		}},
		{"join without selection", "go names mode-join without a mode-check using {select}", func(goTable map[string]any) { goTable["mode-check"], goTable["mode-join"] = "true", " || " }},
		{"listing needs no find", "", func(goTable map[string]any) {
			delete(goTable["modes"].(map[string]any)["heavy"].(map[string]any), "find")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var raw map[string]any
			if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
				t.Fatal(err)
			}
			if test.name == "only an own part can use targets" {
				delete(raw["starters"].(map[string]any), "go-module")
			}
			test.change(raw["toolchains"].(map[string]any)["go"].(map[string]any))
			var encoded strings.Builder
			if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
				t.Fatal(err)
			}
			_, err := ReadRegistry(strings.NewReader(encoded.String()))
			if test.want == "" {
				if err != nil {
					t.Fatalf("an unused find was required: %v", err)
				}
			} else if err == nil || err.Error() != "registry: "+test.want {
				t.Fatalf("want registry: %s, got %v", test.want, err)
			}
		})
	}
}

func TestModeProofSchemasAndRetainedShardFinds(t *testing.T) {
	text := string(must(os.ReadFile(registryPath)))
	var hostInput map[string]any
	if _, err := toml.Decode(text, &hostInput); err != nil {
		t.Fatal(err)
	}
	hostInput["toolchains"].(map[string]any)["go"].(map[string]any)["modes"].(map[string]any)["host"].(map[string]any)["tests"] = []string{"custom_host_runner '{select}'"}
	var encoded strings.Builder
	if err := toml.NewEncoder(&encoded).Encode(hostInput); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegistry(strings.NewReader(encoded.String())); err != nil {
		t.Errorf("checkExcludeDeferred rejected a self-hosted command: %v", err)
	}
	for _, name := range []string{"flutter", "flutter-tests"} {
		registry := loadRegistry(t)
		row := registry.Toolchains[name].Modes["heavy"]
		row.Find = ""
		registry.Toolchains[name].Modes["heavy"] = row
		if err := registry.check(); err == nil || !strings.Contains(err.Error(), "checks of target web of flutter") {
			t.Errorf("%s's non-light shards accepted a missing find: %v", name, err)
		}
	}
	if _, err := ReadRegistry(strings.NewReader(strings.Replace(text, `select = "^TestHeavy"`, "find = '['\nselect = \"^TestHeavy\"", 1))); err == nil || !strings.Contains(err.Error(), "needs a find pattern") {
		t.Errorf("an invalid supplied find was accepted: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(must(os.ReadFile("../../../scaffold/templates/registry.schema.json")), &document); err != nil {
		t.Fatal(err)
	}
	schema := compileSchema(t, document)
	var instance map[string]any
	if _, err := toml.Decode(text, &instance); err != nil {
		t.Fatal(err)
	}
	instance = registryFields(t, instance)
	row := instance["toolchains"].(map[string]any)["go"].(map[string]any)
	if err := schema.Validate(instance); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"mode-check", "mode-join", "exclude-deferred", "test-suffix"} {
		original, present := row[key]
		row[key] = 1
		if schema.Validate(instance) == nil {
			t.Errorf("the registry schema accepted an integer %s", key)
		}
		if present {
			row[key] = original
		} else {
			delete(row, key)
		}
	}
	dartRule := instance["toolchains"].(map[string]any)["dart"].(map[string]any)["exclude-deferred"].([]any)[0].(map[string]any)
	runner, declared := dartRule["runner"]
	delete(dartRule, "runner")
	if schema.Validate(instance) == nil {
		t.Error("the registry schema accepted an exclusion without a runner")
	}
	for _, invalid := range []any{"", 1} {
		dartRule["runner"] = invalid
		if schema.Validate(instance) == nil {
			t.Errorf("the registry schema accepted runner %v", invalid)
		}
	}
	if declared {
		dartRule["runner"] = runner
	} else {
		delete(dartRule, "runner")
	}
	for _, retired := range []string{"mode-check-defer", "mode-check-exclude"} {
		row[retired] = "retired"
		if schema.Validate(instance) == nil {
			t.Errorf("the registry schema accepted retired %s", retired)
		}
		delete(row, retired)
		retiredInput := strings.Replace(text, "[toolchains.dart]\n", "[toolchains.dart]\n"+retired+" = \"retired\"\n", 1)
		if _, err := ReadRegistry(strings.NewReader(retiredInput)); err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("ReadRegistry accepted retired %s: %v", retired, err)
		}
	}
	for _, invalid := range []struct {
		name    string
		rule    string
		wantErr string
	}{
		{"empty prefix", `[{ prefix = "", with = "dart test --exclude-tags \"{modes}\" ", join = " || " }]`, "needs prefix"},
		{"missing modes placeholder", `[{ prefix = "dart test ", with = "dart test --exclude-tags ", join = " || " }]`, "names no {modes}"},
		{"empty join", `[{ prefix = "dart test ", with = "dart test --exclude-tags \"{modes}\" ", join = "" }]`, "needs join"},
	} {
		dartPos := strings.Index(text, "[toolchains.dart]")
		start := strings.Index(text[dartPos:], "exclude-deferred = [\n") + dartPos
		end := strings.Index(text[start:], "]\n") + start + 2
		mutated := text[:start] + "exclude-deferred = " + invalid.rule + "\n" + text[end:]
		if _, err := ReadRegistry(strings.NewReader(mutated)); err == nil || !strings.Contains(err.Error(), invalid.wantErr) {
			t.Errorf("%s: want %q, got %v", invalid.name, invalid.wantErr, err)
		}
	}
	// Changing any retained command (target, lane, target checks, or mode) so it lacks a leading
	// declared prefix fails ReadRegistry; execution safety is checked only under estate.
	for _, tc := range []struct {
		name, old, replacement string
	}{
		{"unmatched target command", `"dart test --concurrency 4 {report}"`, `"dart_custom_runner {report}"`},
		{"non-prefix target command", `"dart test --concurrency 4 {report}"`, `"env X=1 dart test --concurrency 4 {report}"`},
		{"unmatched lane command", `"flutter test --no-pub --concurrency 4 {report}"`, `"flutter_custom {report}"`},
		{"non-prefix lane command", `"flutter test --no-pub --concurrency 4 {report}"`, `"env X=1 flutter test --no-pub --concurrency 4 {report}"`},
		{"unmatched target check command", `"CHROME_EXECUTABLE=chrome flutter test --platform chrome --no-pub --dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true --concurrency=1 --fail-fast --reporter expanded {report} {files}"`, `"CHROME_EXECUTABLE=chrome flutter_custom {report} {files}"`},
		{"non-prefix target check command", `"CHROME_EXECUTABLE=chrome flutter test --platform chrome --no-pub --dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true --concurrency=1 --fail-fast --reporter expanded {report} {files}"`, `"env X=1 CHROME_EXECUTABLE=chrome flutter test --platform chrome --no-pub --dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true --concurrency=1 --fail-fast --reporter expanded {report} {files}"`},
		{"unmatched mode command", `'''go test -count=1 -run '{select}' {selected} {report}'''`, `'''go_custom '{select}' {selected} {report}'''`},
		{"non-prefix mode command", `'''go test -count=1 -run '{select}' {selected} {report}'''`, `'''env X=1 go test -count=1 -run '{select}' {selected} {report}'''`},
	} {
		if !strings.Contains(text, tc.old) {
			t.Fatalf("%s: fixture target missing from registry.toml: %s", tc.name, tc.old)
		}
		mutated := strings.Replace(text, tc.old, tc.replacement, 1)
		if _, err := ReadRegistry(strings.NewReader(mutated)); err == nil || !strings.Contains(err.Error(), "exclude-deferred") {
			t.Errorf("%s passed ReadRegistry: %v", tc.name, err)
		}
	}
	if !strings.Contains(text, `"dart test --run-skipped --tags \"{select}\" {report} {selected}"`) {
		t.Fatal("e2e mode command fixture target missing")
	}
	allowedDeferred := strings.Replace(text, `"dart test --run-skipped --tags \"{select}\" {report} {selected}"`, `"dart_custom_e2e --tags \"{select}\" {report} {selected}"`, 1)
	if _, err := ReadRegistry(strings.NewReader(allowedDeferred)); err != nil {
		t.Errorf("checkExcludeDeferred rejected a deferred e2e command: %v", err)
	}

}

func TestNativeProofRegistryDropsScanOnlyData(t *testing.T) {
	registry := loadRegistry(t)
	for name, toolchain := range registry.Toolchains {
		for mode, row := range toolchain.Modes {
			if name != "flutter" && name != "flutter-tests" && row.Find != "" {
				t.Errorf("%s/%s retains an unused declaration scanner", name, mode)
			}
		}
		if toolchain.Tests != nil && name != "flutter" && name != "flutter-tests" && toolchain.Tests.Indirect != "" {
			t.Errorf("%s retains an unused indirect reader", name)
		}
	}
	text := string(must(os.ReadFile(registryPath)))
	for key, value := range map[string]string{"modes-in": `["**/*.rs"]`, "inert": `"text"`} {
		input := strings.Replace(text, "[toolchains.rust.tests]\n", "[toolchains.rust.tests]\n"+key+" = "+value+"\n", 1)
		if _, err := ReadRegistry(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("the retired %s test rule was accepted: %v", key, err)
		}
		var document map[string]any
		if err := json.Unmarshal(must(os.ReadFile("../../../scaffold/templates/registry.schema.json")), &document); err != nil {
			t.Fatal(err)
		}
		var instance map[string]any
		if _, err := toml.Decode(input, &instance); err != nil {
			t.Fatal(err)
		}
		if compileSchema(t, document).Validate(registryFields(t, instance)) == nil {
			t.Errorf("the registry schema accepted the retired %s test rule", key)
		}
	}
}

func TestComponentFormsInheritModeProofsAndRefuseOverrides(t *testing.T) {
	registry := loadRegistry(t)
	for component, parent := range map[string]string{"python-tests": "python", "dart-tests": "dart", "flutter-tests": "flutter"} {
		own, source := registryFields(t, registry.Toolchains[component]), registryFields(t, registry.Toolchains[parent])
		if source["ModeCheck"] == nil || source["ModeCheck"] == "" || own["ModeCheck"] != source["ModeCheck"] || own["ModeJoin"] != source["ModeJoin"] {
			t.Errorf("%s does not inherit %s's mode proof and join", component, parent)
		}
		if source["ExcludeDeferred"] == nil || fmt.Sprint(own["ExcludeDeferred"]) != fmt.Sprint(source["ExcludeDeferred"]) {
			t.Errorf("%s does not inherit %s's exclude-deferred rules: own=%v source=%v", component, parent, own["ExcludeDeferred"], source["ExcludeDeferred"])
		}
		for _, key := range []string{"mode-check", "mode-join"} {
			for _, value := range []string{"", "override"} {
				var raw map[string]any
				if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
					t.Fatal(err)
				}
				raw["toolchains"].(map[string]any)[component].(map[string]any)[key] = value
				var encoded strings.Builder
				if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
					t.Fatal(err)
				}
				_, err := ReadRegistry(strings.NewReader(encoded.String()))
				want := fmt.Sprintf("registry: %s inherits mode-check and mode-join from %s", component, parent)
				if err == nil || err.Error() != want {
					t.Errorf("%s=%q: want %s, got %v", key, value, want, err)
				}
			}
		}
		if own["TestSuffix"] != source["TestSuffix"] || parent == "python" && source["TestSuffix"] != " || [ $? -eq 5 ]" {
			t.Errorf("%s does not inherit %s's test-suffix: own=%v source=%v", component, parent, own["TestSuffix"], source["TestSuffix"])
		}
		var raw map[string]any
		if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
			t.Fatal(err)
		}
		raw["toolchains"].(map[string]any)[component].(map[string]any)["exclude-deferred"] = []any{map[string]any{"prefix": "x", "with": "{modes}", "join": ","}}
		var encoded strings.Builder
		if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
			t.Fatal(err)
		}
		_, err := ReadRegistry(strings.NewReader(encoded.String()))
		want := fmt.Sprintf("registry: %s inherits exclude-deferred from %s", component, parent)
		if err == nil || err.Error() != want {
			t.Errorf("exclude-deferred override: want %s, got %v", want, err)
		}
	}
}

// A component form that names how it selects its platforms builds its source's targets and names
// none of its own; one that names neither builds for no platform.
func TestComponentFormsBuildTheirSourcesTargetsWhereTheySelectPlatforms(t *testing.T) {
	registry := loadRegistry(t)
	for component, parent := range map[string]string{"python-tests": "", "dart-tests": "", "flutter-tests": "flutter"} {
		targets := registry.Toolchains[component].Targets
		if parent == "" && len(targets) != 0 || parent != "" && (len(targets) == 0 || targets["web"].Checks != registry.Toolchains[parent].Targets["web"].Checks) {
			t.Errorf("%s builds %v, want %q's targets", component, slices.Sorted(maps.Keys(targets)), parent)
		}
	}
	reading := func(component string, change map[string]any) (*Registry, error) {
		var raw map[string]any
		if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
			t.Fatal(err)
		}
		maps.Copy(raw["toolchains"].(map[string]any)[component].(map[string]any), change)
		var encoded strings.Builder
		if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
			t.Fatal(err)
		}
		return ReadRegistry(strings.NewReader(encoded.String()))
	}
	if read, err := reading("dart-tests", map[string]any{"platforms-file": "pubspec.yaml"}); err != nil || len(read.Toolchains["dart-tests"].Targets) != len(registry.Toolchains["dart"].Targets) {
		t.Errorf("a component form naming its platforms file does not build its source's targets: %v", err)
	}
	if _, err := reading("flutter-tests", map[string]any{"targets": map[string]any{"web": map[string]any{"commands": []any{"true"}}}}); err == nil ||
		err.Error() != "registry: flutter-tests inherits targets from flutter" {
		t.Errorf("a component form's own targets: %v", err)
	}
}

func TestRegistryExclusionsArePlainRunnerReplacements(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(map[string]any)
	}{
		{"missing runner", "runner prefix", func(rule map[string]any) { delete(rule, "runner") }},
		{"different matched runner", "runner prefix", func(rule map[string]any) { rule["prefix"] = "other test " }},
		{"different replacement runner", "runner prefix", func(rule map[string]any) { rule["with"] = `flutter test --exclude-tags "{modes}" ` }},
		{"second runner", `character "&"`, func(rule map[string]any) {
			rule["with"] = `dart test --exclude-tags "{modes}" && dart test --tags e2e `
		}},
		{"backtick", "character \"`\"", func(rule map[string]any) {
			rule["with"] = "dart test --exclude-tags \"{modes}\" \"`dart test --tags e2e`\" "
		}},
		{"substitution", `character "$("`, func(rule map[string]any) {
			rule["with"] = `dart test --exclude-tags "{modes}" "$(dart test --tags e2e)" `
		}},
		{"special parameter", `character "$?"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "$?" ` }},
		{"selection slot", `character "${"`, func(rule map[string]any) {
			rule["with"] = `dart test --exclude-tags "{modes}" "${selected}(dart test)" `
		}},
		{"report slot", `character "${"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "${report}HOME" ` }},
		{"root slot", `character "${"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "${root}" ` }},
		{"package slot", `character "${"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "${package}" ` }},
		{"reruns slot", `character "${"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "${reruns}" ` }},
		{"select slot", `character "${"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "${select}" ` }},
		{"modes slot", `character "${"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "${modes}" ` }},
		{"continued substitution", `character "$\\"`, func(rule map[string]any) {
			rule["with"] = "dart test --exclude-tags \"{modes}\" \"$\\\n(dart test --tags e2e)\" "
		}},
		{"ANSI-C escaped apostrophe", `character "$'"`, func(rule map[string]any) {
			rule["with"] = `dart test --exclude-tags "{modes}" $'it\'s' && dart test --tags e2e `
		}},
		{"quoted ANSI-C spelling", `character "$'"`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "$'literal'" ` }},
		{"apostrophe in comment", `character "#"`, func(rule map[string]any) {
			rule["with"] = "dart test --exclude-tags \"{modes}\" a # author's note\ndart test --tags e2e "
		}},
		{"balanced comment apostrophes", `character "#"`, func(rule map[string]any) {
			rule["with"] = "dart test --exclude-tags \"{modes}\" a # author's note\ndart test --tags e2e # author's note "
		}},
		{"unfinished single quote", `unfinished quote (character "'")`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" 'unfinished ` }},
		{"unfinished double quote", `unfinished quote (character "\"")`, func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "unfinished ` }},
		{"mixed single quotes", "", func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" 'literal " ; && | < >' ` }},
		{"mixed double quotes", "", func(rule map[string]any) { rule["with"] = `dart test --exclude-tags "{modes}" "literal ' ; && | < >" ` }},
		{"expanded terms", `character "&"`, func(rule map[string]any) { rule["terms"] = map[string]string{"e2e": `e2e" && dart test --tags e2e #`} }},
		{"expanded join", `character "&"`, func(rule map[string]any) { rule["join"] = `" && dart test --tags e2e #` }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]any
			if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
				t.Fatal(err)
			}
			dart := raw["toolchains"].(map[string]any)["dart"].(map[string]any)
			rules := dart["exclude-deferred"].([]any)
			rule := maps.Clone(rules[0].(map[string]any))
			tc.change(rule)
			dart["exclude-deferred"] = append(rules, rule)
			var encoded strings.Builder
			if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
				t.Fatal(err)
			}
			_, err := ReadRegistry(strings.NewReader(encoded.String()))
			if tc.want == "" {
				if err != nil {
					t.Errorf("ReadRegistry refused %s: %v", tc.name, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "exclude-deferred") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadRegistry accepted %s, want %q: %v", tc.name, tc.want, err)
			}
		})
	}
}

func TestRegistryCommandSafetyIsEstateScoped(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"pubspec.yaml":          dartPubspec + "platforms:\n  linux:\n",
		"pubspec.lock":          "",
		"test/a_test.dart":      "void main() {}\n",
	})
	for _, command := range []string{"dart test a && dart test b", "dart test \"`dart test --tags e2e`\""} {
		var raw map[string]any
		if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
			t.Fatal(err)
		}
		raw["toolchains"].(map[string]any)["dart"].(map[string]any)["targets"].(map[string]any)["linux"].(map[string]any)["tests"] = []string{command}
		var encoded strings.Builder
		if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
			t.Fatal(err)
		}
		registry, err := ReadRegistry(strings.NewReader(encoded.String()))
		if err != nil {
			t.Errorf("command safety must remain estate-only: %v", err)
			continue
		}
		if _, err := registry.Plan(root, infraRoot, "estate", "linux"); err == nil || !strings.Contains(err.Error(), "verify-linux") {
			t.Errorf("estate accepted unsafe registry command %q: %v", command, err)
		}
		for _, execution := range []string{"hosted", "act"} {
			if plan, err := registry.Plan(root, infraRoot, execution, "linux"); err != nil || !slices.Equal(lane(plan, "verify-linux").Tests, []string{command}) {
				t.Errorf("%s changed command %q: %v", execution, command, err)
			}
		}
	}
}

func TestRegistryDeclaresExactTestSuffix(t *testing.T) {
	var raw map[string]any
	if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
		t.Fatal(err)
	}
	python := raw["toolchains"].(map[string]any)["python"].(map[string]any)
	if python["test-suffix"] != " || [ $? -eq 5 ]" {
		t.Errorf("Python's empty-suite exception must be registry data, got %v", python["test-suffix"])
	}
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"pyproject.toml":        pytestProject,
		"uv.lock":               "",
		"tests/test_a.py":       "def test_ok():\n    assert True\n",
	})
	for _, tc := range []struct {
		name, suffix, command string
		allowed               bool
	}{
		{"shipped suffix", " || [ $? -eq 5 ]", " || [ $? -eq 5 ]", true},
		{"suffix in middle", " || [ $? -eq 5 ]", " || [ $? -eq 5 ] --extra", false},
		{"replacement suffix in middle", " || [ $? -eq 5 ]", " || [ $? -eq 5 ]", false},
		{"undeclared suffix", "", " || [ $? -eq 5 ]", false},
		{"changed suffix", " || [ $? -eq 79 ]", " || [ $? -eq 79 ]", true},
		{"old suffix after change", " || [ $? -eq 79 ]", " || [ $? -eq 5 ]", false},
		{"substitution in suffix", " || echo $(dart test --tags e2e)", " || echo $(dart test --tags e2e)", true},
		{"comment in suffix", " || echo # comment", " || echo # comment", true},
		{"newline in suffix", " || echo\ntrue", " || echo\ntrue", true},
		{"special parameter before suffix", " || [ $? -eq 5 ]", " $? || [ $? -eq 5 ]", false},
		{"one character changed", " || [ $? -eq 5 ]", " || [ $? -eq 6 ]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			python["test-suffix"] = tc.suffix
			rule := python["exclude-deferred"].([]any)[0].(map[string]any)
			replacement := rule["with"].(string)
			if tc.name == "replacement suffix in middle" {
				rule["with"] = replacement + tc.suffix
			}
			defer func() { rule["with"] = replacement }()
			python["lane"].(map[string]any)["tests"] = []string{"uv run --offline --no-sync pytest -p no:cacheprovider {selected}" + tc.command}
			var encoded strings.Builder
			if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
				t.Fatal(err)
			}
			registry, err := ReadRegistry(strings.NewReader(encoded.String()))
			if err != nil {
				t.Errorf("test-suffix must load without changing hosted/act: %v", err)
				return
			}
			if tc.name == "replacement suffix in middle" {
				toolchain := registry.Toolchains["python"]
				if _, err := toolchain.excluding(toolchain.Lane.Tests[0], []string{"e2e", "billable", "quarantine"}); err == nil || !strings.Contains(err.Error(), `character "|"`) {
					t.Errorf("excluding must refuse the replacement's displaced suffix before planning: %v", err)
				}
			}
			plan, err := registry.Plan(root, infraRoot, "estate", "linux")
			if tc.allowed {
				if err != nil || lane(plan, "quality-python") == nil || !strings.HasSuffix(lane(plan, "quality-python").Tests[0], tc.command) {
					t.Errorf("estate refused declared suffix %q: %v", tc.suffix, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "quality-python") || !strings.Contains(err.Error(), "character") {
				t.Errorf("estate accepted suffix %q with declaration %q: %v", tc.command, tc.suffix, err)
			}
		})
	}
	for _, value := range []string{"", " || [ $? -eq 5 ]"} {
		component := raw["toolchains"].(map[string]any)["python-tests"].(map[string]any)
		component["test-suffix"] = value
		var encoded strings.Builder
		if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRegistry(strings.NewReader(encoded.String())); err == nil || !strings.Contains(err.Error(), "python-tests inherits test-suffix from python") {
			t.Errorf("component overrode its parent's test-suffix with %q: %v", value, err)
		}
	}
}

func TestRegistryQuotedSelectionReplacementIsEstateScoped(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"pyproject.toml":        pytestProject,
		"uv.lock":               "",
		"tests/test_a.py":       "def test_a(): pass",
	})
	baseline := loadRegistry(t)
	for _, quoting := range []struct{ name, mark string }{
		{"double quoted", `"`}, {"single quoted", "'"},
	} {
		t.Run(quoting.name, func(t *testing.T) {
			var raw map[string]any
			if _, err := toml.DecodeFile(registryPath, &raw); err != nil {
				t.Fatal(err)
			}
			python := raw["toolchains"].(map[string]any)["python"].(map[string]any)
			rule := python["exclude-deferred"].([]any)[0].(map[string]any)
			rule["with"] = strings.ReplaceAll(rule["with"].(string), "{selected}", quoting.mark+"{selected}"+quoting.mark)
			var encoded strings.Builder
			if err := toml.NewEncoder(&encoded).Encode(raw); err != nil {
				t.Fatal(err)
			}
			registry, err := ReadRegistry(strings.NewReader(encoded.String()))
			if err != nil {
				t.Errorf("ReadRegistry must accept %s replacement before choosing execution: %v", quoting.name, err)
				return
			}
			for _, execution := range []string{"hosted", "act"} {
				want, err := baseline.Plan(root, infraRoot, execution, "linux")
				if err != nil {
					t.Fatal(err)
				}
				got, err := registry.Plan(root, infraRoot, execution, "linux")
				if err != nil {
					t.Errorf("%s must accept %s replacement: %v", execution, quoting.name, err)
					continue
				}
				wantJSON, wantErr := json.Marshal(want)
				gotJSON, gotErr := json.Marshal(got)
				if wantErr != nil || gotErr != nil || string(gotJSON) != string(wantJSON) {
					t.Errorf("%s emitted plan changed after quoting unused replacement (marshal: %v, %v)", execution, wantErr, gotErr)
				}
			}
			if _, err := registry.Plan(root, infraRoot, "estate", "linux"); err == nil || !strings.Contains(err.Error(), "quality-python") || !strings.Contains(err.Error(), `slot "{selected}"`) {
				t.Errorf("estate must refuse %s replacement naming quality-python and the slot: %v", quoting.name, err)
			}
		})
	}
}

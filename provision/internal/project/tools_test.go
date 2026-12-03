package project

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestMarkerRefusesScalarsForEveryMapField(t *testing.T) {
	registry := loadRegistry(t)
	// Build the native TOML shape around each map found by reflection, including maps
	// added to a component or a row of an array of tables.
	var visit func(reflect.Type, toml.Key, func(any) any)
	visit = func(typ reflect.Type, key toml.Key, wrap func(any) any) {
		// Only containers are walked: a scalar kind is a leaf with no map beneath it.
		switch kind := typ.Kind(); {
		case kind == reflect.Struct:
			for field := range typ.Fields() {
				name, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
				if !field.IsExported() || name == "-" {
					continue
				}
				if name == "" {
					name = strings.ToLower(field.Name)
				}
				visit(field.Type, append(slices.Clone(key), name), func(value any) any {
					return wrap(map[string]any{name: value})
				})
			}
		case kind == reflect.Array || kind == reflect.Slice:
			visit(typ.Elem(), key, func(value any) any { return wrap([]any{value}) })
		case kind == reflect.Pointer:
			visit(typ.Elem(), key, wrap)
		case kind == reflect.Map:
			t.Run(key.String(), func(t *testing.T) {
				document := wrap("not a table").(map[string]any)
				if _, present := document["project"]; !present {
					document["project"] = map[string]any{}
				}
				if project, table := document["project"].(map[string]any); table {
					project["schema"], project["name"] = 1, "demo"
				}
				source, err := toml.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				root := trackedProject(t, map[string]string{
					".keroack/project.toml": string(source), "go.mod": "module demo\n",
				})
				_, err = registry.ReadMarker(root)
				if err == nil || !strings.Contains(err.Error(), key.String()) ||
					!strings.Contains(strings.ToLower(err.Error()), "string") {
					t.Errorf("want a type error naming %s and its string value, got %v", key, err)
				}
			})
			visit(typ.Elem(), append(slices.Clone(key), "app"), func(value any) any {
				return wrap(map[string]any{"app": value})
			})
		}
	}
	visit(reflect.TypeFor[Marker](), nil, func(value any) any { return value })
}

func TestAPartsToolsReachTheLanesThatUseThem(t *testing.T) {
	for _, test := range []struct{ name, manifest, text, light, heavy string }{
		{"go", "go.mod", "module demo\n", "quality-go", "test-go-heavy"},
		{"dart target", "pubspec.yaml", dartPubspec + "platforms:\n  linux:\n", "verify-linux", "test-heavy-linux"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := trackedProject(t, map[string]string{
				".keroack/project.toml": marker(`modes = ["heavy"]`, "[project.tools]", `sync = "jq"`, `light = "yq"`, `heavy = "helm"`),
				test.manifest:           test.text,
			})
			plan := planned(t, root)
			for id, tools := range map[string][]string{"quality": {"jq"}, test.light: {"jq", "yq"}, test.heavy: {"jq", "helm"}} {
				entry := lane(plan, id)
				if entry == nil {
					t.Fatalf("no lane %s", id)
				}
				for _, tool := range []string{"jq", "yq", "helm"} {
					if slices.Contains(entry.Capabilities, tool) != slices.Contains(tools, tool) {
						t.Errorf("%s provisions %v, want scoped tools %v", id, entry.Capabilities, tools)
					}
				}
			}
			for _, tool := range []string{"jq", "yq", "helm"} {
				if !slices.Contains(plan.Development.Capabilities, tool) {
					t.Errorf("development lacks %s", tool)
				}
			}
		})
	}
}

func TestAComponentsToolsStayInItsLanes(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[project.tools]", `light = "buf"`, "[components.server]", `path = "Cargo.toml"`, `modes = ["heavy"]`, "[components.server.tools]", `sync = "node"`, `heavy = "buf"`),
		"pubspec.yaml":          flutterPubspec, "Cargo.toml": "[workspace]\n", "web/index.html": "",
	})
	plan := planned(t, root)
	for id, tools := range map[string][]string{
		"quality": {"node"}, "quality-flutter": {"buf"}, "build-web": {},
		"quality-server": {"node"}, "test-server-heavy": {"node", "buf"},
	} {
		entry := lane(plan, id)
		if entry == nil {
			t.Fatalf("no lane %s", id)
		}
		for _, tool := range []string{"buf", "node"} {
			if slices.Contains(entry.Capabilities, tool) != slices.Contains(tools, tool) {
				t.Errorf("%s provisions %v, want scoped tools %v", id, entry.Capabilities, tools)
			}
		}
	}
}

func TestAToolsKeyIsSyncLightOrADeclaredMode(t *testing.T) {
	for _, test := range []struct {
		key, value string
		valid      bool
	}{
		{"sync", "jq", true}, {"light", "yq", true}, {"heavy", "helm", true},
		{"heavy-linux", "strace", true}, {"light-linux", "jq", false},
		{"host", "jq", false}, {"unknown", "jq", false}, {"sync", "jq jq", false},
		{"light", "jq  yq", false}, {"sync", "", false}, {"sync", "Jq", false},
	} {
		for _, component := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s=%q/component=%t", test.key, test.value, component), func(t *testing.T) {
				section := "project"
				lines := []string{`modes = ["heavy"]`}
				files := map[string]string{"go.mod": "module demo\n"}
				if component {
					section = "components.part"
					lines = append(lines, "[components.part]", `path = "part"`, `modes = ["heavy"]`)
					files["part/go.mod"] = "module part\n"
				}
				files[".keroack/project.toml"] = marker(append(lines, "["+section+".tools]", fmt.Sprintf("%s = %q", test.key, test.value))...)
				_, err := loadRegistry(t).ReadMarker(trackedProject(t, files))
				if (err == nil) != test.valid {
					t.Errorf("tools %s=%q: %v, want valid=%t", test.key, test.value, err, test.valid)
				}
			})
		}
	}
}

func TestLinuxHeavyToolsRequireDeclaredHeavyMode(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[project.tools]", `heavy-linux = "strace"`),
		"go.mod":                "module demo\n",
	})
	if _, err := loadRegistry(t).ReadMarker(root); err == nil {
		t.Fatal("heavy-linux accepted without the heavy mode")
	}
}

func TestProjectTestProvisionsEveryToolOfItsPart(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(`modes = ["heavy"]`, "[project.tools]", `sync = "gitleaks"`, `light = "yq"`, `heavy = "helm"`, `heavy-linux = "cloud-init"`,
			"[components.server]", `path = "server"`, `modes = ["heavy"]`, "[components.server.tools]", `sync = "rsync"`, `light = "buf"`, `heavy = "kubectl"`, `heavy-linux = "strace"`),
		"go.mod": "module demo\n", "demo_test.go": "package demo\n", "server/Cargo.toml": "[workspace]\n", "server/tests/it.rs": "#[test]\nfn it() {}\n",
	})
	registry := loadRegistry(t)
	want := [][]string{{"gitleaks", "yq", "helm"}, {"rsync", "buf", "kubectl"}}
	linuxTools := []string{"cloud-init", "strace"}
	for _, host := range []string{"linux", "macos", "windows"} {
		t.Run(host, func(t *testing.T) {
			runs, err := registry.Test(root, host, []string{"demo_test.go", "server/tests/it.rs"})
			if err != nil || len(runs) != len(want) {
				t.Fatalf("direct test runs %v: %v", runs, err)
			}
			for index, run := range runs {
				for _, tool := range slices.Concat(slices.Concat(want...), linuxTools) {
					hasTool := slices.Contains(want[index], tool) || host == "linux" && tool == linuxTools[index]
					if slices.Contains(run.Capabilities, tool) != hasTool {
						t.Errorf("part %q provisions %s=%t, expected %t: %v", run.Component, tool, !hasTool, hasTool, run.Capabilities)
					}
				}
			}
		})
	}
	for _, tool := range slices.Concat(want...) {
		if !slices.Contains(planned(t, root).Development.Capabilities, tool) {
			t.Errorf("development lacks %s", tool)
		}
	}
}

func TestDartTargetsProvisionOnlyTheirCommandTools(t *testing.T) {
	for _, phase := range []string{"", "light", "heavy"} {
		t.Run("pwsh="+phase, func(t *testing.T) {
			lines := []string{`modes = ["heavy"]`}
			if phase != "" {
				lines = append(lines, "[project.tools]", phase+` = "pwsh"`)
			}
			if phase == "heavy" {
				lines = append(lines, `heavy-linux = "strace"`)
			}
			root := trackedProject(t, map[string]string{
				".keroack/project.toml": marker(lines...),
				"pubspec.yaml":          dartPubspec + "platforms:\n  linux:\n  macos:\n  windows:\n",
				"test/heavy_test.dart":  "import 'package:test/test.dart';\nvoid main() { test('heavy', () {}, tags: ['heavy']); }\n",
			})
			plan := planned(t, root)
			if quality := lane(plan, "quality"); quality == nil || !slices.Contains(quality.Capabilities, "pwsh") {
				t.Fatalf("hooks quality lacks PowerShell: %+v", quality)
			}
			for _, target := range []string{"linux", "macos", "windows"} {
				for id, mode := range map[string]string{"verify-" + target: "light", "test-heavy-" + target: "heavy"} {
					entry := lane(plan, id)
					if entry == nil {
						t.Fatalf("no lane %s", id)
					}
					if got, want := slices.Contains(entry.Capabilities, "pwsh"), phase == mode; got != want {
						t.Errorf("%s provisions pwsh=%t with tools.%s, want %t: %v", id, got, phase, want, entry.Capabilities)
					}
					if got, want := slices.Contains(entry.Capabilities, "strace"), phase == "heavy" && mode == "heavy" && target == "linux"; got != want {
						t.Errorf("%s provisions strace=%t, want %t: %v", id, got, want, entry.Capabilities)
					}
				}
			}
		})
	}
}

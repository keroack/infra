package project

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTargetTestModesRestrictOnlyRootTargetShares(t *testing.T) {
	t.Setenv("KEROACK_EXECUTORS", "")
	registry := loadRegistry(t)
	const project = `modes = ["contract", "heavy"]
[project.tools]
heavy = "node"
[components.identity]
path = "identity/package.json"
modes = ["heavy"]
[components.identity.tools]
heavy = "flutter"
[components.widgets]
path = "widgets"
modes = ["contract"]
`
	const contract = "@TestOn('vm')\n@Tags(['contract'])\nlibrary;\n"
	const heavy = "@TestOn('browser')\n@Tags(['heavy'])\nlibrary;\n"
	root := flutterProject(t, "web", project, [][2]string{
		{"test/approval_test.dart", contract},
		{"test/journal_test.dart", heavy},
		{"test/app_test.dart", "void main() {}\n"},
		{"identity/package.json", "{}\n"},
		{"identity/package-lock.json", "{\"lockfileVersion\":3}\n"},
		{"identity/bridge.test.mjs", "import test from 'node:test'; test('heavy: bridge', () => {});\n"},
		{"widgets/pubspec.yaml", flutterPubspec},
		{"widgets/pubspec.lock", ""},
		{"widgets/test/contract_test.dart", contract},
	})
	inherited, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"test-flutter-contract", "test-flutter-heavy", "test-flutter-light-web-shard-1",
		"test-flutter-contract-web-shard-1", "test-flutter-heavy-web-shard-1",
		"quality-identity", "test-identity-heavy", "test-widgets-contract-web-shard-1",
	} {
		if lane(inherited, id) == nil {
			t.Fatalf("inherited plan missed %s", id)
		}
	}
	marker := filepath.Join(root, ".keroack/project.toml")
	original := string(must(os.ReadFile(marker)))
	for _, row := range []struct {
		name, mapping string
		excluded      []string
	}{
		{"target-omitted", "", nil},
		{"heavy", "web = [\"heavy\"]\n", []string{"contract"}},
		{"light-only", "web = []\n", []string{"contract", "heavy"}},
		{"all-explicit", "web = [\"contract\", \"heavy\"]\n", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := os.WriteFile(marker, []byte(original+"\n[project.target-test-modes]\n"+row.mapping), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			want := slices.DeleteFunc(slices.Clone(inherited.Lanes), func(entry Planned) bool {
				return entry.Component == "" && entry.Platform == "web" && slices.Contains(row.excluded, entry.Mode)
			})
			if got.Schema != 11 || !reflect.DeepEqual(got.Lanes, want) {
				ids := func(entries []Planned) []string {
					var ids []string
					for _, entry := range entries {
						ids = append(ids, entry.ID)
					}
					return ids
				}
				t.Errorf("plan schema %d lanes %v, want schema 11 and %v", got.Schema, ids(got.Lanes), ids(want))
			}
			if row.name == "all-explicit" {
				// The VM-only file is a candidate share. Its native zero-case report still fails.
				chrome := lane(got, "test-flutter-contract-web-shard-1")
				if chrome == nil {
					t.Fatal("the selected contract share was dropped")
				}
				for _, report := range []string{`{"tests":[]}`, `{"tests":[{"outcome":"skipped"}]}`} {
					none, err := registry.RanNone(root, *chrome, []byte(report))
					if err != nil || !none {
						t.Errorf("%s accepted %s: %v", chrome.ID, report, err)
					}
				}
			}
		})
	}
}

func TestComponentTargetTestModesPlan(t *testing.T) {
	registry := loadRegistry(t)
	const parts = `[components.gui]
path = "gui"
modes = ["contract"]
[components.other]
path = "other"
modes = ["contract"]
`
	const contract = "@TestOn('vm')\n@Tags(['contract'])\nlibrary;\n"
	root := flutterProject(t, "", parts, [][2]string{
		{"gui/pubspec.yaml", flutterPubspec},
		{"gui/pubspec.lock", ""},
		{"gui/web/README", "web"},
		{"gui/test/contract_test.dart", contract},
		{"other/pubspec.yaml", flutterPubspec},
		{"other/pubspec.lock", ""},
		{"other/web/README", "web"},
		{"other/test/contract_test.dart", contract},
	})
	before, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	const webContract = "test-gui-contract-web-shard-1"
	if lane(before, webContract) == nil || lane(before, "test-other-contract-web-shard-1") == nil {
		t.Fatal("the baseline must include both Web contract shards")
	}
	path := filepath.Join(root, ".keroack/project.toml")
	marker := string(must(os.ReadFile(path)))
	if err := os.WriteFile(path, []byte(marker+"\n[components.gui.target-test-modes]\nweb = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatalf("planning the component selection: %v", err)
	}
	var ids []string
	for _, entry := range after.Lanes {
		if entry.Component == "gui" {
			ids = append(ids, entry.ID)
		}
	}
	golden := []string{"quality-gui", "test-gui-light-web-shard-1", "build-gui-web", "test-gui-contract"}
	if !slices.Equal(ids, golden) {
		t.Errorf("GUI lanes = %v, golden = %v", ids, golden)
	}
	before.Lanes = slices.DeleteFunc(before.Lanes, func(entry Planned) bool { return entry.ID == webContract })
	before.ExpectedLanes--
	before.MaxParallel--
	if !bytes.Equal(must(json.Marshal(after)), must(json.Marshal(before))) {
		t.Error("the component selection changed plan bytes beyond the excluded Web contract shard")
	}
}

func TestTargetTestModesRejectInvalidRows(t *testing.T) {
	registry := loadRegistry(t)
	for _, row := range []struct{ name, platforms, field, diagnostic string }{
		{"table", "web", "target-test-modes = []\n", "%s.target-test-modes must be a table"},
		{"list", "web", "[%s.target-test-modes]\nweb = \"heavy\"\n", "project marker:"},
		{"unknown-target", "web", "[%s.target-test-modes]\nbrowser = []\n", "browser requires a detected target with checks"},
		{"undetected-target", "linux", "[%s.target-test-modes]\nweb = []\n", "web requires a detected target with checks"},
		{"target-without-checks", "linux", "[%s.target-test-modes]\nlinux = []\n", "linux requires a detected target with checks"},
		{"undeclared-mode", "web", "[%s.target-test-modes]\nweb = [\"contract\"]\n", `"contract" must be declared`},
		{"unsupported-mode", "web", "[%s.target-test-modes]\nweb = [\"billable\"]\n", `"billable" must be declared`},
		{"duplicate-mode", "web", "[%s.target-test-modes]\nweb = [\"heavy\", \"heavy\"]\n", `"heavy" must be declared`},
		{"implicit-light", "web", "[%s.target-test-modes]\nweb = [\"light\"]\n", `"light" must be declared`},
	} {
		for _, part := range []string{"project", "components.gui"} {
			t.Run(part+"/"+row.name, func(t *testing.T) {
				field := strings.ReplaceAll(row.field, "%s", part)
				diagnostic := strings.ReplaceAll(row.diagnostic, "%s", part)
				marker := "modes = [\"heavy\", \"billable\"]\n"
				var files [][2]string
				if part == "components.gui" {
					marker += "[components.gui]\npath = \"gui\"\nmodes = [\"heavy\", \"billable\"]\n"
					files = [][2]string{{"gui/pubspec.yaml", flutterPubspec}, {"gui/pubspec.lock", ""}, {"gui/" + row.platforms + "/README", ""}}
				}
				root := flutterProject(t, row.platforms, marker+field, files)
				_, err := registry.ReadMarker(root)
				if err == nil || !strings.Contains(err.Error(), diagnostic) ||
					(part == "components.gui" && !strings.Contains(err.Error(), part)) {
					t.Errorf("want %s diagnostic %q, got %v", part, diagnostic, err)
				}
			})
		}
	}
}

func TestExplicitTargetModeNeedsCandidateFilesIfItBlocksWithoutAGrant(t *testing.T) {
	registry := loadRegistry(t)
	web := registry.Toolchains["flutter"].Targets["web"].Checks
	web.Modes["billable"] = web.Modes["heavy"]
	for _, row := range []struct {
		mode  string
		fails bool
	}{{"contract", true}, {"quarantine", false}, {"billable", false}} {
		t.Run(row.mode, func(t *testing.T) {
			root := flutterProject(t, "web", "modes = [\""+row.mode+"\"]\n[project.target-test-modes]\nweb = [\""+row.mode+"\"]\n",
				[][2]string{{"test/real_light_test.dart", "void main() {}\n"}})
			_, err := registry.Plan(root, infraRoot, "hosted", "linux")
			if row.fails {
				if err == nil || !strings.Contains(err.Error(), "target web mode "+row.mode+" has no candidate test files") {
					t.Errorf("want an empty target mode diagnostic, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

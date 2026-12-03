package project

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A lane's id says what it runs: quality[-<component>], test[-<component>]-<mode>[-<runtime>]
// [-shard-<n>], build[-<component>]-<platform> for a target that only compiles and
// verify[-<component>]-<platform> for one that also runs tests.
func TestLaneIDsFollowTheLaneGrammar(t *testing.T) {
	registry := loadRegistry(t)
	for fixture, want := range map[string][]string{
		"cmake-project":      {"quality-cmake", "quality", "test-cmake-host"},
		"dart-tui":           {"quality", "verify-linux", "verify-macos", "verify-windows", "test-heavy-linux", "test-heavy-macos", "test-heavy-windows", "test-host-linux", "test-billable-linux"},
		"flutter-components": {"quality-flutter", "quality", "build-linux", "build-macos", "build-web", "build-windows", "quality-server", "test-server-heavy"},
		"flutter-web":        {"quality-flutter", "test-flutter-light-web-shard-1", "quality", "build-web"},
		"go-module":          {"quality-go", "quality", "test-go-host"},
		"infra":              {"quality-python", "quality", "quality-engine", "test-python-contract", "test-engine-contract", "test-engine-heavy", "test-engine-host"},
		"polyglot-components": {"quality", "quality-automation", "quality-core", "quality-fixtures", "quality-gui", "test-gui-light-web-shard-1",
			"build-gui-web", "quality-tui", "test-core-heavy", "test-gui-heavy", "test-gui-heavy-web-shard-1"},
		"python-components": {"quality-python", "quality", "quality-client", "quality-contracts", "quality-tooling", "test-python-contract", "test-client-contract", "test-contracts-contract", "test-python-heavy", "test-contracts-heavy", "test-python-host", "test-client-host", "test-contracts-host", "test-tooling-host", "test-python-billable", "test-client-billable"},
		"rust-workspace":    {"quality", "quality-rust", "test-rust-heavy", "test-rust-host"},
	} {
		root, _ := filepath.Abs(filepath.Join("testdata", fixture))
		plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		if got := laneIDs(plan); !slices.Equal(got, want) {
			t.Errorf("%s: lanes %v, want %v", fixture, got, want)
		}
	}
}

// A component's lane runs, after its sync and from its own directory, its toolchain's quality
// commands and, for a Python package, Ruff and mypy from its locked environment; a Python test
// suite that is no package runs none of them.
func TestComponentLanesRunTheirToolchainsQualityCommands(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("testdata", "polyglot-components"))
	plan := planned(t, root)
	pythonPackage := []string{"uv sync --locked", "uv run --offline --no-sync ruff format --check", "uv run --offline --no-sync ruff check",
		"uv run --offline --no-sync mypy"}
	for id, want := range map[string]struct {
		path     string
		commands []string
	}{
		"quality-core":       {"services/core", pythonPackage},
		"quality-automation": {"services/automation", pythonPackage},
		"quality-fixtures":   {"integration/fixtures", []string{"uv sync --locked"}},
		"quality-gui":        {"clients/gui", slices.Concat(flutterComponentSync, []string{"flutter analyze --no-pub"})},
		"quality-tui":        {"clients/tui", []string{"dart pub get --enforce-lockfile", "dart analyze"}},
	} {
		got := lane(plan, id)
		if got == nil {
			t.Fatalf("no lane %s", id)
		}
		if got.Path != want.path || !slices.Equal(got.Commands, want.commands) {
			t.Errorf("%s runs %q from %s, want %q from %s", id, got.Commands, got.Path, want.commands, want.path)
		}
	}
}

// A Flutter component's sync generates its localizations where it configures them, before its
// analysis, tests and builds, which skip pub.
var flutterComponentSync = []string{"flutter pub get --enforce-lockfile ${KEROACK_OFFLINE:+--offline}", "[[ ! -f l10n.yaml ]] || flutter gen-l10n"}

// A component whose toolchain builds for the platforms its trees name builds each from its own
// path, after its sync, in a lane named for it, and runs that target's checks beside its lanes;
// a Dart component, whose toolchain builds for no platform of its own, plans no build.
func TestAComponentBuildsAndChecksItsOwnTargetsFromItsPath(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("testdata", "polyglot-components"))
	plan := planned(t, root)
	build := lane(plan, "build-gui-web")
	if build == nil {
		t.Fatalf("no web build among %v", laneIDs(plan))
	}
	if build.Component != "gui" || build.Platform != "web" || build.Path != "clients/gui" || !slices.Equal(build.Sync, flutterComponentSync) ||
		len(build.Commands) != 3 || !strings.HasPrefix(build.Commands[2], "flutter build web --release --no-pub") {
		t.Errorf("the web build runs %q from %s for %q on %q", build.Commands, build.Path, build.Component, build.Platform)
	}
	for id, file := range map[string]string{"test-gui-light-web-shard-1": "widget_test.dart", "test-gui-heavy-web-shard-1": "heavy_test.dart"} {
		entry := lane(plan, id)
		if entry == nil || entry.Component != "gui" || entry.Path != "clients/gui" || !slices.Contains(entry.Capabilities, "chrome") ||
			len(entry.Tests) != 1 || !strings.Contains(entry.Tests[0], "--platform chrome") || !strings.Contains(entry.Tests[0], file) {
			t.Errorf("%s is %+v", id, entry)
		}
	}
	for _, planned := range plan.Lanes {
		if planned.Component == "tui" && planned.Platform != "" {
			t.Errorf("the Dart component plans %s", planned.ID)
		}
	}
}

// A target that both the own part and a component select builds from each part's path, and its
// checks run once beside the component's lanes.
func TestATargetBothPartsSelectIsCheckedOnceBesideTheComponent(t *testing.T) {
	plan := planned(t, trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.gui]", `path = "gui"`),
		"pubspec.yaml":          flutterPubspec, "web/index.html": "", "test/app_test.dart": "void main() {}\n",
		"gui/pubspec.yaml": flutterPubspec, "gui/pubspec.lock": "", "gui/web/index.html": "", "gui/test/gui_test.dart": "void main() {}\n",
	}))
	var gui []string
	for _, planned := range plan.Lanes {
		if planned.Component == "gui" {
			gui = append(gui, planned.ID)
		}
	}
	if want := []string{"quality-gui", "test-gui-light-web-shard-1", "build-gui-web"}; !slices.Equal(gui, want) || lane(plan, "build-web") == nil {
		t.Errorf("lanes %v, want the component's %v and the own part's build-web", laneIDs(plan), want)
	}
}

// A platform that another host builds is noted once, though both the own part and a component
// select it.
func TestAPlatformAnotherHostBuildsIsNotedOnce(t *testing.T) {
	plan := planned(t, trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.gui]", `path = "gui"`),
		"pubspec.yaml":          flutterPubspec, "macos/README": "",
		"gui/pubspec.yaml": flutterPubspec, "gui/pubspec.lock": "", "gui/macos/README": "",
	}))
	if notes := slices.DeleteFunc(slices.Clone(plan.Development.Notes), func(note string) bool { return !strings.Contains(note, "macos") }); len(notes) != 1 {
		t.Errorf("the plan notes %q", plan.Development.Notes)
	}
}

// Each lane names its scope, the project's own (root) or its component's, which pairs a lane
// across plans whose ids differ.
func TestEachLaneNamesItsScope(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs(filepath.Join("testdata", "python-components"))
	plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	scopes := map[string]string{}
	for _, lane := range plan.Lanes {
		scopes[lane.ID] = lane.Scope
	}
	for id, want := range map[string]string{"quality": "root", "test-python-heavy": "root", "quality-client": "client",
		"test-contracts-heavy": "contracts"} {
		if scopes[id] != want {
			t.Errorf("%s's scope is %q, want %q", id, scopes[id], want)
		}
	}
}

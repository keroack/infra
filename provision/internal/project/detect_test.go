package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A Flutter pubspec, a Dart one and pytest's configuration, as each tool reads them.
const (
	flutterPubspec = "name: demo\nenvironment:\n  sdk: \">=3.13.0 <4.0.0\"\ndependencies:\n  flutter:\n    sdk: flutter\n"
	dartPubspec    = "name: demo\nenvironment:\n  sdk: \">=3.13.0 <4.0.0\"\n"
	pytestProject  = "[project]\nname = \"demo\"\nversion = \"0\"\n\n[tool.pytest.ini_options]\naddopts = \"-q\"\n"
	toolsProject   = "[project]\nname = \"demo\"\nversion = \"0\"\n"
)

// planned plans root as hosted Linux does, failing the test where the plan is refused.
func planned(t *testing.T, root string) *Plan {
	t.Helper()
	plan, err := loadRegistry(t).Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatalf("the plan refuses the project: %v", err)
	}
	return plan
}

// refused plans root, failing the test unless the plan is refused with an error naming each of
// names.
func refused(t *testing.T, root string, names ...string) {
	t.Helper()
	_, err := loadRegistry(t).Plan(root, infraRoot, "hosted", "linux")
	if err == nil {
		t.Fatalf("planned a project it should refuse, naming %v", names)
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal names no %s: %v", name, err)
		}
	}
}

func marker(lines ...string) string {
	return "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" + strings.Join(lines, "\n") + "\n"
}

func TestComponentsUseTheirToolchainsComponentForm(t *testing.T) {
	for toolchain, manifest := range map[string]map[string]string{
		"python-tests":  {"pyproject.toml": pytestProject, "uv.lock": ""},
		"flutter-tests": {"pubspec.yaml": flutterPubspec, "pubspec.lock": ""},
		"dart-tests":    {"pubspec.yaml": dartPubspec, "pubspec.lock": ""},
	} {
		t.Run(toolchain, func(t *testing.T) {
			files := map[string]string{".keroack/project.toml": marker("[components.part]", `path = "part"`)}
			for file, text := range manifest {
				files["part/"+file] = text
			}
			marker, err := loadRegistry(t).ReadMarker(trackedProject(t, files))
			if err != nil {
				t.Fatal(err)
			}
			if got := marker.Components["part"].toolchain; got != toolchain {
				t.Errorf("component detects as %s, want %s", got, toolchain)
			}
		})
	}
}

// The own part is the toolchain detected at the root whose marker file no component resolves to:
// a Flutter root and a server's Cargo.toml, Infra's pytest configuration beside its
// engine's go.mod and its audit's gitleaks configuration.
func TestTheOwnPartIsTheRootToolchainNoComponentClaims(t *testing.T) {
	agents := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.server]", "path = \"Cargo.toml\""),
		"pubspec.yaml":          flutterPubspec, "Cargo.toml": "[workspace]\n", "web/index.html": "",
	})
	if got := laneIDs(planned(t, agents)); !slices.Contains(got, "quality") || !slices.Contains(got, "quality-server") ||
		!slices.Contains(got, "build-web") || slices.Contains(got, "quality-rust") {
		t.Errorf("a Flutter root beside a Rust server plans %v", got)
	}
	infra := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.engine]", "path = \"go.mod\"", "[components.repository]", "path = \".gitleaks.toml\""),
		"pyproject.toml":        pytestProject, "go.mod": "module demo\n", ".gitleaks.toml": "",
	})
	plan := planned(t, infra)
	if got := laneIDs(plan); !slices.Contains(got, "quality-engine") || !slices.Contains(got, "quality-repository") ||
		!slices.Contains(got, "quality-python") || slices.Contains(got, "quality-go") {
		t.Errorf("a Python root beside a Go engine and an audit plans %v", got)
	}
	if engine := lane(plan, "quality-engine"); engine == nil || engine.Path != "." {
		t.Errorf("a component naming go.mod runs from its directory: %+v", engine)
	}
}

// A root that holds two own-capable toolchains no component claims is refused, naming both.
func TestARootWithTwoUnclaimedToolchainsIsRefused(t *testing.T) {
	refused(t, trackedProject(t, map[string]string{".keroack/project.toml": marker(), "go.mod": "module demo\n", "Cargo.toml": "[workspace]\n"}),
		"go.mod", "Cargo.toml")
}

// A component directory holding two toolchains' markers is refused, naming them; its path naming
// one marker file selects that toolchain.
func TestAComponentDirectoryWithTwoToolchainsIsRefusedAndAMarkerFileSelectsOne(t *testing.T) {
	files := map[string]string{"tools/pyproject.toml": pytestProject, "tools/uv.lock": "", "tools/package.json": "{}\n", "tools/package-lock.json": "{}\n"}
	files[".keroack/project.toml"] = marker("[components.tools]", "path = \"tools\"")
	refused(t, trackedProject(t, files), "tools/pyproject.toml", "tools/package.json")
	files[".keroack/project.toml"] = marker("[components.tools]", "path = \"tools/package.json\"")
	plan := planned(t, trackedProject(t, files))
	if tools := lane(plan, "quality-tools"); tools == nil || tools.Path != "tools" || !slices.Contains(tools.Capabilities, "node") {
		t.Errorf("tools/package.json is no Node component at tools: %+v", tools)
	}
	files[".keroack/project.toml"] = marker("[components.tools]", "path = \"tools/missing.json\"")
	refused(t, trackedProject(t, files), "tools/missing.json")
}

// The uv project every Infra project keeps its tools in configures no pytest, so it is no Python
// part.
func TestAToolingPyprojectIsNoPythonPart(t *testing.T) {
	plan := planned(t, trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pyproject.toml": toolsProject, "go.mod": "module demo\n"}))
	if got := laneIDs(plan); !slices.Contains(got, "quality-go") || slices.Contains(got, "test-python-contract") {
		t.Errorf("a Go project with a tools pyproject plans %v", got)
	}
}

// A pubspec that depends on the Flutter SDK marks a Flutter part, and any other a Dart one.
func TestAPubspecOnTheFlutterSdkIsFlutter(t *testing.T) {
	flutter := planned(t, trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pubspec.yaml": flutterPubspec}))
	dart := planned(t, trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pubspec.yaml": dartPubspec}))
	if quality := lane(flutter, "quality"); quality == nil || !slices.Contains(quality.Capabilities, "flutter") {
		t.Errorf("a pubspec on the Flutter SDK is no Flutter part: %+v", quality)
	}
	if quality := lane(dart, "quality"); quality == nil || !slices.Contains(quality.Capabilities, "dart") || slices.Contains(quality.Capabilities, "flutter") {
		t.Errorf("a pubspec without the Flutter SDK is no Dart part: %+v", quality)
	}
}

// A Flutter project builds for the platforms whose root directory holds tracked files; a Dart one
// for those its pubspec's platforms field names, every one where it names none.
func TestFlutterPlatformsAreItsDirectoriesAndDartsItsPubspec(t *testing.T) {
	flutter := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pubspec.yaml": flutterPubspec, "web/index.html": "", "linux/CMakeLists.txt": ""})
	if err := os.MkdirAll(filepath.Join(flutter, "windows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(flutter, "windows", "untracked.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := planned(t, flutter).Platforms; !slices.Equal(got, []string{"linux", "web"}) {
		t.Errorf("a Flutter project with linux/, web/ and an untracked windows/ builds for %v", got)
	}
	named := dartPubspec + "platforms:\n  windows:\n  linux:\n"
	if got := planned(t, trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pubspec.yaml": named})).Platforms; !slices.Equal(got, []string{"linux", "windows"}) {
		t.Errorf("a pubspec naming windows and linux builds for %v", got)
	}
	if got := planned(t, trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pubspec.yaml": dartPubspec})).Platforms; !slices.Equal(got, []string{"linux", "macos", "windows"}) {
		t.Errorf("a pubspec naming no platforms builds for %v", got)
	}
}

// Detection reads the root and each declared component's path alone: a manifest in a fixture,
// a template or a vendored tree is no part.
func TestDetectionLooksOnlyAtTheRootAndDeclaredPaths(t *testing.T) {
	plan := planned(t, trackedProject(t, map[string]string{
		".keroack/project.toml": marker(), "go.mod": "module demo\n", "testdata/fixture/Cargo.toml": "[workspace]\n",
		"third_party/vendored/pubspec.yaml": flutterPubspec, "templates/pyproject.toml": pytestProject,
	}))
	if got := laneIDs(plan); !slices.Contains(got, "quality-go") || slices.ContainsFunc(got, func(id string) bool { return strings.Contains(id, "rust") }) || slices.Contains(got, "test-python-contract") {
		t.Errorf("nested manifests reached the plan: %v", got)
	}
}

// Detection reads the files Git tracks, so an untracked manifest is no part where Git tracks
// others; outside a Git checkout it reads the worktree.
func TestDetectionReadsTrackedFilesOnly(t *testing.T) {
	root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "go.mod": "module demo\n"})
	if err := os.WriteFile(filepath.Join(root, "Cargo.toml"), []byte("[workspace]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := laneIDs(planned(t, root)); !slices.Contains(got, "quality-go") {
		t.Errorf("an untracked Cargo.toml reached the plan: %v", got)
	}
	untracked := t.TempDir()
	for name, text := range map[string]string{".keroack/project.toml": marker(), "go.mod": "module demo\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(untracked, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(untracked, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := laneIDs(planned(t, untracked)); !slices.Contains(got, "quality-go") {
		t.Errorf("outside Git, the worktree's go.mod is no part: %v", got)
	}
}

func TestTrackedBakeChecksProvisionLocalCI(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker(),
		"go.mod":                "module demo\n",
		ciDescriptor:            `{"schema":1,"bake_file":"docker-bake.json","checks":{"ci":{"paths":["."]}}}`,
	})
	tools := planned(t, root).Development.Capabilities
	if !slices.Contains(tools, "act") || !slices.Contains(tools, "docker") {
		t.Errorf("development capabilities = %v, want act and Docker for local Bake checks", tools)
	}
}

// A project that tracks its image descriptor declares images, whatever its parts are: Infra
// owns its image workflow and it develops with act and Docker. No recipe is Infra's: a bake
// target or a Dockerfile brings nothing, and neither does a descriptor Git does not track.
func TestATrackedImageDescriptorBringsTheImageWorkflowAndNoRecipe(t *testing.T) {
	const workflow = ".github/workflows/build-image.yaml"
	const descriptor = `{"schema": 1, "bake_file": "docker-bake.json", "images": {"service": {"repository": "registry.example.invalid/demo", "build_paths": ["Dockerfile"]}}}`
	bake := `{"target": {"service": {}}}`
	carries := func(plan *Plan) (bool, bool) {
		tools := plan.Development.Capabilities
		return slices.Contains(plan.Stubs, workflow), slices.Contains(tools, "docker") && slices.Contains(tools, "act")
	}
	for name, test := range map[string]struct {
		files    map[string]string
		declared bool
	}{
		"a Python service that declares its images": {map[string]string{"pyproject.toml": pytestProject, "docker-bake.json": bake, "Dockerfile": "FROM scratch\n", imageDescriptor: descriptor}, true},
		"a Python service that declares none":       {map[string]string{"pyproject.toml": pytestProject, "docker-bake.json": bake, "Dockerfile": "FROM scratch\n"}, false},
		"a Go module that declares its images":      {map[string]string{"go.mod": "module demo\n", "Dockerfile": "FROM scratch\n", imageDescriptor: descriptor}, true},
		"a project without a part of its own":       {map[string]string{imageDescriptor: descriptor}, true},
	} {
		test.files[".keroack/project.toml"] = marker()
		plan := planned(t, trackedProject(t, test.files))
		if stub, tools := carries(plan); stub != test.declared || tools != test.declared || slices.Contains(plan.Stubs, "Dockerfile") {
			t.Errorf("%s: workflow %v, act and Docker %v, want both %v and no recipe: stubs %v", name, stub, tools, test.declared, plan.Stubs)
		}
	}
	root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "go.mod": "module demo\n"})
	if err := os.WriteFile(filepath.Join(root, imageDescriptor), []byte(descriptor), 0o644); err != nil {
		t.Fatal(err)
	}
	if stub, tools := carries(planned(t, root)); stub || tools {
		t.Errorf("a descriptor Git does not track brought the workflow %v, act and Docker %v", stub, tools)
	}
}

// The descriptor declares by its presence, asked without opening it: a tracked regular file it
// could not read declares as any other, and what is no regular file of the worktree, a
// symlink or a path it lacks, declares nothing. None keeps the project from planning.
func TestTheImageDescriptorDeclaresByItsPresenceUnread(t *testing.T) {
	for name, test := range map[string]struct {
		place    func(file string) error
		declared bool
	}{
		"a file the engine cannot read": {func(file string) error { return os.Chmod(file, 0) }, true},
		"a symlink to a descriptor": {func(file string) error {
			if err := os.Remove(file); err != nil {
				return err
			}
			return os.Symlink("images.example.json", file)
		}, false},
		"a path the worktree lacks": {os.Remove, false},
	} {
		t.Run(name, func(t *testing.T) {
			root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "go.mod": "module demo\n",
				imageDescriptor: "{}", ".keroack/images.example.json": "{}"})
			if err := test.place(filepath.Join(root, imageDescriptor)); err != nil {
				t.Fatal(err)
			}
			plan, err := loadRegistry(t).Plan(root, infraRoot, "hosted", "linux")
			if err != nil {
				t.Fatalf("the descriptor keeps the project from planning: %v", err)
			}
			if got := slices.Contains(plan.Stubs, ".github/workflows/build-image.yaml"); got != test.declared {
				t.Errorf("the project declares images %v, want %v", got, test.declared)
			}
		})
	}
}

// A marker its toolchain names by the file alone is asked of Git and the worktree, never opened:
// a tracked regular file marks, though the engine could not read it, and a tracked path the
// worktree does not hold as one, a symlink, a directory or a path it lacks, refuses the plan,
// naming it. An untracked path marks nothing, as TestDetectionReadsTrackedFilesOnly holds.
func TestAMarkerNamedByItsFileAloneIsATrackedRegularFileUnread(t *testing.T) {
	const regular = "go.mod must be a regular file reached through real directories"
	replace := func(with func(file string) error) func(file string) error {
		return func(file string) error {
			if err := os.Remove(file); err != nil {
				return err
			}
			return with(file)
		}
	}
	for name, test := range map[string]struct {
		place   func(file string) error
		refusal string
	}{
		"a file the engine cannot read": {func(file string) error { return os.Chmod(file, 0) }, ""},
		"a symlink to a manifest":       {replace(func(file string) error { return os.Symlink("go.mod.example", file) }), regular},
		"a directory":                   {replace(func(file string) error { return os.Mkdir(file, 0o755) }), regular},
		"a path the worktree lacks":     {os.Remove, "go.mod is missing"},
	} {
		t.Run(name, func(t *testing.T) {
			root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "go.mod": "module demo\n", "go.mod.example": "module demo\n"})
			if err := test.place(filepath.Join(root, "go.mod")); err != nil {
				t.Fatal(err)
			}
			plan, err := loadRegistry(t).Plan(root, infraRoot, "hosted", "linux")
			if test.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), test.refusal) {
					t.Fatalf("the plan answers %v, want it refused: %s", err, test.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("the marker keeps the project from planning: %v", err)
			}
			if !slices.Contains(laneIDs(plan), "quality-go") {
				t.Errorf("a marker the engine cannot read marks no Go part: %v", laneIDs(plan))
			}
		})
	}
}

// A component's path is asked whether it is a file by its presence, which opens nothing: a file
// the engine could not read, a symlink leading nowhere or a path the worktree lacks is refused
// as a path marking no toolchain is, never by a failed read.
func TestAComponentsPathIsAskedForItsPresenceUnread(t *testing.T) {
	for name, place := range map[string]func(file string) error{
		"a file the engine cannot read": func(file string) error { return os.Chmod(file, 0) },
		"a symlink that leads nowhere": func(file string) error {
			if err := os.Remove(file); err != nil {
				return err
			}
			return os.Symlink("absent.json", file)
		},
		"a path the worktree lacks": os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			root := trackedProject(t, map[string]string{
				".keroack/project.toml": marker("[components.images]", "path = \""+imageDescriptor+"\""), imageDescriptor: "{}",
			})
			if err := place(filepath.Join(root, imageDescriptor)); err != nil {
				t.Fatal(err)
			}
			refused(t, root, "component images needs one toolchain", imageDescriptor)
		})
	}
}

// A mark that names a key, a pattern or a bake target reads its file, as before: one the
// worktree lacks keeps the project from planning, by the read's own error.
func TestAMarkThatReadsItsFileStillReadsIt(t *testing.T) {
	root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pyproject.toml": pytestProject})
	if err := os.Remove(filepath.Join(root, "pyproject.toml")); err != nil {
		t.Fatal(err)
	}
	refused(t, root, "pyproject.toml")
}

// A Python service is a project whose docker-bake.json holds a target building its root
// Dockerfile, bake's defaults or spelled out: it links every service skill. A bake building
// another directory's image makes no service, nor does a bake beside another toolchain: such a
// project links none of them.
func TestOnlyABakeTargetBuildingTheRootDockerfileLinksTheServiceSkills(t *testing.T) {
	registry := loadRegistry(t)
	skills := registry.Links["service"].Skills
	if len(skills) == 0 {
		t.Fatal("the registry's service link set names no skill")
	}
	for name, test := range map[string]struct {
		manifest, text, bake string
		service              bool
	}{
		"the root Dockerfile, spelled out":        {"pyproject.toml", pytestProject, `{"target": {"service": {"context": ".", "dockerfile": "Dockerfile"}}}`, true},
		"the root Dockerfile, by bake's defaults": {"pyproject.toml", pytestProject, `{"target": {"service": {}}}`, true},
		"another directory's Dockerfile":          {"pyproject.toml", pytestProject, `{"target": {"keycloak": {"context": "images/keycloak", "dockerfile": "Dockerfile"}}}`, false},
		"a Go module's bake":                      {"go.mod", "module demo\n", `{"target": {"service": {}}}`, false},
	} {
		root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), test.manifest: test.text, "docker-bake.json": test.bake})
		description, err := registry.DescribeProject(root)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var linked []string
		for _, skill := range skills {
			if slices.Contains(description.Skills, skill) {
				linked = append(linked, skill)
			}
		}
		if want := map[bool]int{true: len(skills), false: 0}[test.service]; len(linked) != want {
			t.Errorf("%s: links %v of the service skills %v, want %d of them: %v", name, linked, skills, want, description.Skills)
		}
	}
}

// A Python project whose hatch configuration reads its version from version.py owns that stub,
// the package layer and its instructions; one without owns none of them.
func TestAPythonPackageOwnsTheVersionItsHatchConfigurationReads(t *testing.T) {
	registry := loadRegistry(t)
	for project, owned := range map[string]bool{
		pytestProject + "\n[tool.hatch.version]\npath = \"version.py\"\n": true,
		pytestProject: false,
		pytestProject + "\n[tool.hatch.version]\npath = \"src/demo/__about__.py\"\n": false,
	} {
		root := trackedProject(t, map[string]string{".keroack/project.toml": marker(), "pyproject.toml": project})
		plan := planned(t, root)
		agents, err := registry.Agents(root, infraRoot)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(plan.Stubs, "version.py"); got != owned || strings.Contains(agents, "`uv build` makes the wheel and sdist.") != owned {
			t.Errorf("%q: owns version.py %v, want %v; AGENTS.md %q", project, got, owned, agents)
		}
	}
}

// A project without a toolchain of its own plans its quality lane, which runs its pre-commit hooks
// alone, and its components' lanes; its paths belong to no part of its own.
func TestAProjectWithoutAToolchainPlansItsQualityLaneAndComponents(t *testing.T) {
	registry := loadRegistry(t)
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("[components.tooling]", "path = \"tooling\""),
		"pyproject.toml":        toolsProject, "tooling/package.json": "{}\n", "tooling/package-lock.json": "{}\n",
		"tooling/a.test.mjs": "", "src/main.go": "package main\n",
	})
	plan := planned(t, root)
	quality := lane(plan, "quality")
	if quality == nil || len(quality.Tests) != 0 || !slices.Equal(quality.Commands[len(quality.Sync):], registry.Project.Quality.Commands) ||
		!slices.Equal(quality.Capabilities, sorted(slices.Concat(registry.Project.Quality.Capabilities, registry.Project.Capabilities))) {
		t.Errorf("the quality lane of a project without a toolchain: %+v", quality)
	}
	if got := laneIDs(plan); !slices.Contains(got, "quality-tooling") || slices.Contains(got, "test-tooling-heavy") || slices.Contains(got, "test-python-heavy") {
		t.Errorf("a project without a toolchain plans %v", got)
	}
	classified, err := registry.Classify(root, []string{"src/main.go", "tooling/a.test.mjs"})
	if err != nil || classified[0].Class != "other" || classified[1].Component != "tooling" || classified[1].Class != "test" {
		t.Errorf("classify: %+v %v", classified, err)
	}
	if reached, err := registry.Affected(root, []string{"src/main.go"}); err != nil || !slices.Equal(reached, []string{"tooling"}) {
		t.Errorf("a path of no part reaches %v, %v", reached, err)
	}
}

// A marker's kind and platforms lines, the retired declarations, are ignored: the project plans
// as detected.
func TestAnIgnoredKindLinePlansAsDetected(t *testing.T) {
	root := trackedProject(t, map[string]string{
		".keroack/project.toml": marker("kind = \"python-workspace\"", "platforms = \"web\"", "[components.server]", "kind = \"node-tests\"", "path = \"Cargo.toml\""),
		"go.mod":                "module demo\n", "Cargo.toml": "[workspace]\n",
	})
	plan := planned(t, root)
	if got := laneIDs(plan); !slices.Contains(got, "quality-go") || slices.Contains(got, "test-server-heavy") || len(plan.Platforms) != 0 {
		t.Errorf("a marker's ignored lines decided its plan: %v, platforms %v", got, plan.Platforms)
	}
}

// A map whose parts carry no kind, as this engine records them, reads as a map; one an older
// engine recorded, whose parts name their kind, reads as one too, parts matching by path.
func TestAMapWithoutPartKindsStaysUsable(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs("testdata/python-components")
	parts, err := registry.parts(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, recorded := range []string{
		`{"": {"path": ".", "units": {}}, "contracts": {"path": "contracts", "units": {}}}`,
		`{"": {"kind": "python-workspace", "path": ".", "units": {}}, "contracts": {"kind": "python-tests", "path": "contracts", "units": {}}}`,
	} {
		impact := &ImpactMap{Recorder: Recorder}
		if err := json.Unmarshal([]byte(recorded), &impact.Parts); err != nil {
			t.Fatal(err)
		}
		if why := impact.compatibility(parts); why != "map" {
			t.Errorf("%s reads as %q", recorded, why)
		}
	}
}

// markedBy are files that mark a part of each toolchain at their directory.
var markedBy = map[string]map[string]string{
	"python": {"pytest.ini": "[pytest]\n"}, "python-tests": {"pytest.ini": "[pytest]\n"},
	"dart": {"pubspec.yaml": dartPubspec}, "dart-tests": {"pubspec.yaml": dartPubspec},
	"flutter": {"pubspec.yaml": flutterPubspec}, "flutter-tests": {"pubspec.yaml": flutterPubspec},
	"go": {"go.mod": "module demo\n"}, "rust": {"Cargo.toml": "[workspace]\n"}, "cmake": {"CMakePresets.json": "{}\n"},
	"node-tests": {"package.json": "{}\n"}, "repository-audit": {".gitleaks.toml": ""},
}

func TestGoOperatorInventoryNamesOnlyExactRootGoTests(t *testing.T) {
	for _, row := range []struct {
		name, declaration, want string
	}{
		{"root", goOperatorInventory, ""},
		{"same-package-different-test", goOperatorInventory + strings.ReplaceAll(goOperatorInventory, "TestE2EOperator", "TestE2EDifferent"), ""},
		{"different-package-same-test", goOperatorInventory + strings.ReplaceAll(goOperatorInventory, "fixture/bootstrap", "fixture/peer"), ""},
		{"duplicate", goOperatorInventory + goOperatorInventory, "duplicate go-operator-e2e identity fixture/bootstrap::TestE2EOperator"},
		{"duplicate-in-row", strings.Replace(goOperatorInventory, `"TestE2EOperator"`, `"TestE2EOperator", "TestE2EOperator"`, 1), "duplicate go-operator-e2e identity fixture/bootstrap::TestE2EOperator"},
		{"empty-row", "[[project.go-operator-e2e]]\n", "literal Go import path"},
		{"empty-tests", strings.Replace(goOperatorInventory, `"TestE2EOperator"`, "", 1), "needs at least one test"},
		{"package-wildcard", strings.ReplaceAll(goOperatorInventory, "fixture/bootstrap", "fixture/*"), "literal Go import path"},
		{"package-ellipsis", strings.ReplaceAll(goOperatorInventory, "fixture/bootstrap", "fixture/...peer"), "literal Go import path"},
		{"package-relative", strings.ReplaceAll(goOperatorInventory, "fixture/bootstrap", "./bootstrap"), "literal Go import path"},
		{"package-meta", strings.ReplaceAll(goOperatorInventory, "fixture/bootstrap", "all"), "literal Go import path"},
		{"test-regexp", strings.ReplaceAll(goOperatorInventory, "TestE2EOperator", "TestE2E.*"), "literal top-level TestE2E"},
		{"subtest", strings.ReplaceAll(goOperatorInventory, "TestE2EOperator", "TestE2EOperator/child"), "literal top-level TestE2E"},
		{"wrong-mode", strings.ReplaceAll(goOperatorInventory, "TestE2EOperator", "TestHeavyOperator"), "literal top-level TestE2E"},
		{"unknown-row-key", goOperatorInventory + "reason = \"live\"\n", "unsupported project marker field: project.go-operator-e2e.reason"},
		{"component-field", "[components.engine]\npath = \"sub\"\n" + strings.ReplaceAll(goOperatorInventory, "project.", "components.engine."), "unsupported project marker field: components.engine.go-operator-e2e"},
		{"go-is-component", "[components.engine]\npath = \"go.mod\"\n" + goOperatorInventory, "requires a detected root Go project"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := trackedProject(t, map[string]string{
				".keroack/project.toml": marker(row.declaration),
				"go.mod":                "module fixture\n",
				"sub/go.mod":            "module fixture/sub\n",
			})
			_, err := loadRegistry(t).ReadMarker(root)
			if row.want == "" && err != nil || row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Errorf("marker error = %v, want %q", err, row.want)
			}
		})
	}
}

// A part at a directory builds for the targets its own files there select: the trees beneath it,
// or the platforms its own platforms file names.
func TestAPartSelectsItsPlatformsFromItsOwnDirectory(t *testing.T) {
	targets := map[string]Target{"linux": {}, "web": {}}
	files := renderedFiles{"pubspec.yaml": {data: []byte("platforms:\n  linux:\n")}, "web/index.html": {},
		"part/pubspec.yaml": {data: []byte("platforms:\n  web:\n")}, "part/linux/main.cc": {}}
	for _, test := range []struct {
		toolchain *Toolchain
		dir       string
		want      []string
	}{
		{&Toolchain{Targets: targets, Trees: true}, ".", []string{"web"}},
		{&Toolchain{Targets: targets, Trees: true}, "part", []string{"linux"}},
		{&Toolchain{Targets: targets, PlatformsFile: "pubspec.yaml"}, ".", []string{"linux"}},
		{&Toolchain{Targets: targets, PlatformsFile: "pubspec.yaml"}, "part", []string{"web"}},
	} {
		if got, err := test.toolchain.platforms(files, test.dir); err != nil || !slices.Equal(got, test.want) {
			t.Errorf("trees=%v at %s selects %v, %v; want %v", test.toolchain.Trees, test.dir, got, err, test.want)
		}
	}
}

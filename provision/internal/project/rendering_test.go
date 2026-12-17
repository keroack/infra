package project

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// renders is what refresh writes into a consumer: the template layer each managed file copies
// ("rendered" for the two the engine composes), the pre-commit layers its configuration joins,
// AGENTS.md from its Validation section on, the links it manages and the links it drops.
type renders struct {
	Files     map[string]string `json:"files"`
	PreCommit []string          `json:"pre-commit"`
	Agents    []string          `json:"agents"`
	Links     map[string]string `json:"links"`
	Obsolete  []string          `json:"obsolete"`
}

// pinnedWorktree is Infra's worktree as a consumer whose gitlink records commit renders it.
type pinnedWorktree struct {
	worktreeSource
	commit string
}

func (s pinnedWorktree) revision() string { return s.commit }

// Each fixture's refresh renders its golden file, testdata/renders/<fixture>.json.
func TestRefreshRendersMatchTheirGoldenFiles(t *testing.T) {
	registry := loadRegistry(t)
	markers, _ := filepath.Glob("testdata/*/.keroack/project.toml")
	if len(markers) == 0 {
		t.Fatal("no fixtures")
	}
	templates := filepath.Join(infraRoot, "scaffold", "templates")
	pin := strings.Repeat("a", 40)
	for _, path := range markers {
		dir := filepath.Dir(filepath.Dir(path))
		t.Run(filepath.Base(dir), func(t *testing.T) {
			root, _ := filepath.Abs(dir)
			marker, err := registry.ReadMarker(root)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, pin}, registry, marker, false)
			if err != nil {
				t.Fatal(err)
			}
			links, obsolete, err := refreshLinks(worktreeSource{infraRoot}, registry, marker, false)
			if err != nil {
				t.Fatal(err)
			}
			got := renders{Files: map[string]string{}, Links: map[string]string{}, Obsolete: []string{}}
			for _, file := range catalog {
				switch file.path {
				case "AGENTS.md":
					_, validation, _ := strings.Cut(string(file.data), "\n## Validation\n")
					got.Files[file.path], got.Agents = "rendered", strings.Split("## Validation\n"+strings.TrimSuffix(validation, "\n"), "\n")
				case ".pre-commit-config.yaml":
					_, layers, _ := strings.Cut(string(file.data), "pre-commit layers (")
					layers, _, _ = strings.Cut(layers, ")")
					got.Files[file.path], got.PreCommit = "rendered", strings.Split(layers, ", ")
				default:
					var sources []string
					// A component's stub, at its path, copies its layer's template of its own name.
					name := cmp.Or(registry.rendering(marker).sources[file.path], file.path)
					for _, pattern := range []string{filepath.Join(templates, "*", name), filepath.Join(templates, "*", "*", name)} {
						candidates, _ := filepath.Glob(pattern)
						for _, candidate := range candidates {
							if data, err := os.ReadFile(candidate); err == nil {
								rendered := bytes.ReplaceAll(data, []byte("__INFRA_COMMIT__"), []byte(pin))
								rendered = bytes.ReplaceAll(rendered, []byte(arcRunnerToken), []byte(defaultARCRunner))
								if bytes.Equal(rendered, file.data) {
									relative, _ := filepath.Rel(templates, candidate)
									sources = append(sources, strings.TrimSuffix(filepath.ToSlash(relative), "/"+name))
								}
							}
						}
					}
					got.Files[file.path] = strings.Join(sources, " ")
				}
			}
			for _, link := range links {
				got.Links[link.path] = link.target
			}
			for _, link := range obsolete {
				got.Obsolete = append(got.Obsolete, link.path)
			}
			slices.Sort(got.Obsolete)
			data, _ := json.MarshalIndent(got, "", "  ")
			golden := filepath.Join("testdata", "renders", filepath.Base(dir)+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, append(data, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// Values, not bytes: the formatters own the files' layout.
			var have, want any
			_ = json.Unmarshal(data, &have)
			if err := json.Unmarshal(must(os.ReadFile(golden)), &want); err != nil || !reflect.DeepEqual(have, want) {
				t.Fatalf("%s differs from what refresh renders; rerun with -update and review the diff\n%s", golden, data)
			}
		})
	}
}

func TestGoStarterDescribesItsPlannedLightCommand(t *testing.T) {
	readme := string(must(os.ReadFile(filepath.Join(infraRoot, "scaffold", "templates", "starter", "go-module", "README.md"))))
	for _, command := range loadRegistry(t).Toolchains["go"].Lane.Tests {
		want := strings.TrimSuffix(command, " {report}")
		if !strings.Contains(readme, "`"+want+"`") {
			t.Errorf("Go starter README omits the lane's light command: %s", want)
		}
	}
}

// Refresh keeps each Python package component's version.py, Infra's, beside the component's own
// version.txt, which it reads, as it keeps a Python package project's; a test suite that is no
// package gets none.
func TestRefreshKeepsEachPackageComponentsVersionModule(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs(filepath.Join("testdata", "polyglot-components"))
	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, strings.Repeat("a", 40)}, registry, marker, false)
	if err != nil {
		t.Fatal(err)
	}
	module := must(os.ReadFile(filepath.Join(infraRoot, "scaffold", "templates", "toolchain", "python-package", "version.py")))
	var modules []string
	for _, file := range catalog {
		if filepath.Base(file.path) == "version.py" {
			modules = append(modules, file.path)
			if !bytes.Equal(file.data, module) {
				t.Errorf("%s is not Infra's version module", file.path)
			}
		}
	}
	if slices.Sort(modules); !slices.Equal(modules, []string{"services/automation/version.py", "services/core/version.py"}) {
		t.Errorf("refresh keeps version modules %v", modules)
	}
}

// __INFRA_COMMIT__ renders as the commit a source was captured at, in a layer's template, as the
// images stub of a service, and in a toolchain's shared one alike. Infra's own worktree has no
// commit a consumer could pin, and refuses either.
func TestTheInfraCommitRendersOnlyFromACommit(t *testing.T) {
	stub := "toolchain/images/.github/workflows/build-image.yaml"
	pin := strings.Repeat("b", 40)
	for fixture, pinned := range map[string][]string{
		"python-service": {".github/workflows/build-image.yaml", "pinned.yaml"},
		"python-library": {"pinned.yaml"},
	} {
		t.Run(fixture, func(t *testing.T) {
			registry := loadRegistry(t)
			// The stub's template again, as a shared template of the fixtures' toolchain.
			registry.Toolchains["python"].Shared = map[string]string{"pinned.yaml": stub}
			root, _ := filepath.Abs(filepath.Join("testdata", fixture))
			marker, err := registry.ReadMarker(root)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, pin}, registry, marker, false)
			if err != nil {
				t.Fatal(err)
			}
			var rendered []string
			for _, file := range catalog {
				if strings.Contains(string(file.data), "@"+pin+"\n") {
					rendered = append(rendered, file.path)
				}
			}
			expected := append(slices.Clone(pinned), ".github/workflows/quality.yaml")
			slices.Sort(expected)
			if slices.Sort(rendered); !slices.Equal(rendered, expected) {
				t.Errorf("the pin renders in %v, want %v", rendered, expected)
			}
			_, err = managedCatalog(root, worktreeSource{infraRoot}, registry, marker, false)
			want := "template source scaffold/templates/toolchain/bake/.github/workflows/quality.yaml names __INFRA_COMMIT__, which only a consumer's recorded Infra gitlink resolves"
			if err == nil || err.Error() != want {
				t.Errorf("a worktree rendered the pin: %v", err)
			}
		})
	}
}

func TestOwnRefreshSkipsStubsContainingInfraCommitToken(t *testing.T) {
	registry := loadRegistry(t)
	infraMarker, err := registry.ReadMarker(infraRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := managedCatalog(infraRoot, worktreeSource{infraRoot}, registry, infraMarker, true); err != nil {
		t.Errorf("own worktree refresh failed: %v", err)
	}
}

func TestQualityWorkflowRendersBothRemoteUsesAndAcquisitionPinAcrossPins(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs(filepath.Join("testdata", "python-service"))
	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	pinA, pinB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	renderQuality := func(pin string) string {
		catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, pin}, registry, marker, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range catalog {
			if file.path == ".github/workflows/quality.yaml" {
				return string(file.data)
			}
		}
		t.Fatal(".github/workflows/quality.yaml not rendered")
		return ""
	}
	first, second := renderQuality(pinA), renderQuality(pinB)
	wantUses := "uses: keroack/infra/.github/actions/bake@" + pinB
	if got := strings.Count(second, wantUses); got != 2 {
		t.Errorf("second pin quality.yaml expected 2 occurrences of %q, got %d", wantUses, got)
	}
	for _, stale := range []string{pinA, infraCommitToken} {
		if strings.Contains(second, stale) {
			t.Errorf("second pin quality.yaml retained stale token %q", stale)
		}
	}
	if first == second {
		t.Errorf("quality.yaml did not change between pins")
	}
}

// Shared templates prefer the project's own part, then components by name; hooks include every
// toolchain's layers once.
func TestRenderingSelectionPreservesProjectAndComponentPrecedence(t *testing.T) {
	registry := loadRegistry(t)
	registry.Shared = []string{"common"}
	registry.Toolchains["python"].Shared = map[string]string{"same": "project/same", "z-root": "project/z"}
	registry.Toolchains["go"].Shared = map[string]string{"a-go": "go/a", "clash": "go/clash", "same": "go/same"}
	registry.Toolchains["rust"].Shared = map[string]string{"b-rust": "rust/b", "clash": "rust/clash"}
	registry.Toolchains["python-tests"].Shared = map[string]string{"d-tests": "tests/d"}
	registry.Toolchains["python-tests"].PreCommit = []string{"go", "suite"}
	root, infra := t.TempDir(), t.TempDir()
	write := func(base, path, text string) {
		t.Helper()
		path = filepath.Join(base, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(root, ".keroack/project.toml", `[project]
schema = 1
name = "demo"
[components.z]
path = "go.mod"
[components.y]
path = "Cargo.toml"
[components.c]
path = "c"
[components.b]
path = "Cargo.toml"
[components.a]
path = "go.mod"
`)
	for _, path := range []string{"pyproject.toml", "uv.lock", ".pre-commit-config.yaml", "go.mod", "Cargo.toml", "c/pyproject.toml", "c/uv.lock"} {
		write(root, path, "")
	}
	write(root, "pytest.ini", "[pytest]\n")
	write(root, "c/pytest.ini", "[pytest]\n")
	plan, err := registry.Plan(root, infra, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"common", "same", "z-root", "a-go", "clash", "b-rust", "d-tests"}; !slices.Equal(plan.Shared, want) {
		t.Errorf("shared = %v, want %v", plan.Shared, want)
	}
	if want := (map[string]string{"same": "project/same", "z-root": "project/z", "a-go": "go/a",
		"clash": "go/clash", "b-rust": "rust/b", "d-tests": "tests/d"}); !maps.Equal(plan.Templates, want) {
		t.Errorf("templates = %v, want %v", plan.Templates, want)
	}
	for _, fragment := range []string{"base", "python", "go", "rust"} {
		write(infra, "scaffold/agents/"+fragment+".md", fragment+"\n")
	}
	wantAgents := agentsHeader + "\n\nbase\n\n## Validation\n\npython\n\ngo\n\nrust\n"
	if got, err := registry.Agents(root, infra); err != nil || got != wantAgents {
		t.Errorf("agents = %q, %v; want %q", got, err, wantAgents)
	}
	for _, layer := range []string{"base", "python", "go", "rust", "suite"} {
		write(infra, "scaffold/pre-commit/"+layer+".yaml", "# "+layer+"\nrepos:\n  - repo: {infra}/"+layer+"\n")
	}
	wantHooks := "# Infra renders this file from its pre-commit layers (base, python, go, rust, suite);\n" +
		"# `bash setup.sh refresh` rewrites it, so changes belong in Infra.\n" +
		"# base\nrepos:\n  - repo: third_party/keroack/infra/base\n\n  - repo: third_party/keroack/infra/python\n" +
		"\n  - repo: third_party/keroack/infra/go\n\n  - repo: third_party/keroack/infra/rust\n\n  - repo: third_party/keroack/infra/suite\n"
	if got, err := registry.PreCommit(root, infra); err != nil || got != wantHooks {
		t.Errorf("pre-commit = %q, %v; want %q", got, err, wantHooks)
	}
}

// The lock identity follows the pyproject.toml the layers select: only a real
// [build-system] table makes the lock editable; one named in a comment does not.
func TestRenderingLockIdentityFollowsTheBuildSystemTable(t *testing.T) {
	toolchain := &Toolchain{Layers: []string{"starter/demo"}}
	for _, test := range []struct {
		name, buildSystem string
		editable          bool
	}{
		{"comment", "# [build-system] stays a comment\n", false},
		{"table", "[build-system]\nrequires = [\"hatchling\"]\nbuild-backend = \"hatchling.build\"\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := t.TempDir()
			write := func(path, text string) {
				t.Helper()
				path = filepath.Join(source, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("scaffold/templates/starter/demo/pyproject.toml", test.buildSystem+
				"[project]\nname = \"__PYTHON_DISTRIBUTION_NAME__\"\nversion = \"0.0.0\"\nrequires-python = \">=3.14\"\n")
			write("scaffold/templates/starter/demo/uv.lock", "version = 1\n[[package]]\nname = \"__PYTHON_DISTRIBUTION_NAME__\"\nversion = \"__PYTHON_LOCK_VERSION__\"\nsource = { __PYTHON_LOCK_SOURCE__ = \".\" }\n")
			marker := &Marker{}
			marker.Project.Name = "demo-project"
			templates, err := layerTemplates(worktreeSource{source}, toolchain.Layers, marker, nil, toolchain, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			lock := string(templates["uv.lock"].data)
			if strings.Contains(lock, `editable = "."`) != test.editable {
				t.Fatalf("lock source identity: %s", lock)
			}
			if strings.Contains(lock, `version = "0.0.0"`) == test.editable {
				t.Fatalf("lock version line: %s", lock)
			}
		})
	}
}

func TestHeavyValidationFragmentsAreReusableAndSourceSelected(t *testing.T) {
	input := strings.Replace(hostRegistry, "[toolchains.demo]\n", "[toolchains.demo]\nvalidation = [\"scaffold/templates/shared.md\", \"scaffold/templates/common.md\", \"scaffold/templates/shared.md\"]\n", 1) + `
[toolchains.more]
markers = [{ file = "more" }]
validation = ["scaffold/templates/other.md", "scaffold/templates/common.md"]
[toolchains.more.lane]
name = "More"
runner = "linux-runner"
host = "linux"
timeout = 1
commands = ["true"]
`
	registry, err := ReadRegistry(strings.NewReader(input))
	if err != nil {
		t.Errorf("reusable validation declarations were refused: %v", err)
		return
	}
	root, infra := t.TempDir(), t.TempDir()
	write := func(base, name, text string) {
		t.Helper()
		path := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(root, ".keroack/project.toml", "[project]\nschema = 1\nname = \"demo\"\n[components.z]\npath = \"z\"\n[components.a]\npath = \"a\"\n")
	for _, name := range []string{"demo_test.go", "z/more", "a/demo_test.go"} {
		write(root, name, "")
	}
	for name, text := range map[string]string{"scaffold/agents/base.md": "base\n", "scaffold/templates/shared.md": "shared\n", "scaffold/templates/common.md": "common\n", "scaffold/templates/other.md": "other\n"} {
		write(infra, name, text)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "fragments"}} {
		if _, err := sourceGit(infra, args...); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := captureSource(infra, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	write(infra, "scaffold/templates/shared.md", "worktree\n")
	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		selected source
		shared   string
	}{
		{"committed", committed, "shared"}, {"worktree", worktreeSource{infra}, "worktree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := agentsHeader + "\n\nbase\n\n## Validation\n\n" + test.shared + "\n\ncommon\n\nother\n"
			for range 3 {
				got, err := renderAgents(root, test.selected, registry.rendering(marker))
				if err != nil || got != want {
					t.Errorf("reused fragment order/dedup/source: %q, %v; want %q", got, err, want)
				}
			}
		})
	}
	want := agentsHeader + "\n\nbase\n\n## Validation\n\nworktree\n\ncommon\n\nother\n"
	if got, err := registry.Agents(root, infra); err != nil || got != want {
		t.Errorf("Agents = %q, %v; want %q", got, err, want)
	}
}

func TestHeavyValidationFragmentsRefuseMissingAndUnsafeSources(t *testing.T) {
	root, infra := t.TempDir(), t.TempDir()
	for name, text := range map[string]string{
		filepath.Join(root, ".keroack/project.toml"):    "[project]\nschema = 1\nname = \"demo\"\n",
		filepath.Join(root, "demo_test.go"):             "",
		filepath.Join(infra, "scaffold/agents/base.md"): "base\n",
		filepath.Join(infra, "outside.md"):              "outside\n",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../../outside.md", filepath.Join(infra, "scaffold/agents/link.md")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "sources"}} {
		if _, err := sourceGit(infra, args...); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := captureSource(infra, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"missing.md", "../outside.md", "/outside.md", "scaffold/agents/link.md", ".git/config", `C:\outside.md`} {
		t.Run(path, func(t *testing.T) {
			input := strings.Replace(hostRegistry, "[toolchains.demo]\n", "[toolchains.demo]\nvalidation = ["+fmt.Sprintf("%q", path)+"]\n", 1)
			registry, err := ReadRegistry(strings.NewReader(input))
			if err != nil {
				t.Errorf("validation paths are not modeled: %v", err)
				return
			}
			marker, err := registry.ReadMarker(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, selected := range []source{worktreeSource{infra}, committed} {
				if _, err := renderAgents(root, selected, registry.rendering(marker)); err == nil {
					t.Errorf("%T rendered missing/unsafe fragment %q", selected, path)
				}
			}
		})
	}
}

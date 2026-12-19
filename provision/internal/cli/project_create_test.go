package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/project"
)

func creationRun(t *testing.T, infra, root, starter string, extra ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	args := append([]string{"project", "create", "--root", root, "--starter", starter}, extra...)
	status := RunWith(args, &out, &stderr, Options{RepositoryRoot: infra})
	return status, out.String(), stderr.String()
}

func creationSource(t *testing.T) string {
	t.Helper()
	source := t.TempDir()
	refreshSources(t, source)
	refreshWrite(t, source, "scaffold/templates/base/.gitignore", ".vscode/settings.json\n")
	refreshWrite(t, source, "scaffold/templates/base/.vscode/settings_recommended.json", "{}\n")
	refreshWrite(t, source, "scaffold/templates/toolchain/demo/.keroack/agents.md", "## __PROJECT_TITLE__\n")
	refreshWrite(t, source, "scaffold/templates/starter/demo/demo.toml", "")
	refreshWrite(t, source, "scaffold/templates/toolchain/demo/pyproject.toml", "[project]\nname = \"__PYTHON_DISTRIBUTION_NAME__\"\nversion = \"0.0.0\"\nrequires-python = \">=3.14\"\n")
	refreshWrite(t, source, "scaffold/templates/base/uv.lock", "version = 1\nrevision = 3\nrequires-python = \">=3.14\"\n[[package]]\nname = \"__PYTHON_DISTRIBUTION_NAME__\"\nversion = \"__PYTHON_LOCK_VERSION__\"\nsource = { __PYTHON_LOCK_SOURCE__ = \".\" }\n")
	refreshWrite(t, source, "scaffold/templates/base/assets/__PACKAGE_NAME__.txt", "__PROJECT_NAME__\r\n__APPLE_BUNDLE_NAME__")
	refreshGit(t, source, "init", "-q", "-b", "main")
	refreshGit(t, source, "add", ".")
	refreshGit(t, source, "update-index", "--chmod=+x", "scaffold/templates/base/binary")
	refreshGit(t, source, "commit", "-qm", "creation source")
	return source
}

// infraTemplates commits a copy of this checkout's templates, and the rules and skills a project
// links to, links kept as links.
func infraTemplates(t *testing.T) string {
	t.Helper()
	source := t.TempDir()
	for _, tree := range []string{"scaffold", ".agents/rules", ".agents/skills", ".claude/rules", ".qwen/rules"} {
		err := filepath.WalkDir(filepath.Join("../../..", tree), func(path string, entry os.DirEntry, err error) error {
			relative, _ := filepath.Rel("../../..", path)
			target := filepath.Join(source, relative)
			switch {
			case err != nil:
				return err
			case entry.IsDir():
				return os.MkdirAll(target, 0o755)
			case entry.Type()&os.ModeSymlink != 0:
				link, err := os.Readlink(path)
				if err != nil {
					return err
				}
				return os.Symlink(link, target)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, info.Mode().Perm())
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	refreshGit(t, source, "init", "-q", "-b", "main")
	refreshGit(t, source, "add", ".")
	refreshGit(t, source, "commit", "-qm", "Infra's templates")
	return source
}

func TestHeavyACreatedDartTuiProjectPlansItsHeavyModesAlone(t *testing.T) {
	source := infraTemplates(t)
	root := filepath.Join(t.TempDir(), "demo-terminal")
	if status, out, stderr := creationRun(t, source, root, "dart-tui", "--platforms", "all"); status != 0 {
		t.Fatalf("create dart-tui: %d %s %s", status, out, stderr)
	}
	registry, err := project.LoadRegistry(filepath.Join(source, "scaffold/templates/registry.toml"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := registry.Plan(root, source, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	var modes []string
	for _, lane := range plan.Lanes {
		if lane.Mode != "light" {
			modes = append(modes, lane.ID)
		}
	}
	if !slices.Equal(modes, []string{"test-heavy-linux", "test-heavy-macos", "test-heavy-windows"}) {
		t.Errorf("created dart-tui plans mode lanes %v, want heavy alone on its three platforms", modes)
	}
	marker := filepath.Join(root, ".keroack/project.toml")
	id, err := exec.Command("git", "config", "-f", marker, "--get", "project.id").CombinedOutput()
	if err != nil || strings.TrimSpace(string(id)) != "demo-terminal" {
		t.Errorf("git config -f %s --get project.id: %s (%v)", marker, id, err)
	}
	t.Logf("git config -f %s --get project.id: %s", marker, strings.TrimSpace(string(id)))
}

// project create renders a starter from Infra's own templates, committed: its toolchain's and
// options' layers, then its own, into a project whose files detect as that toolchain with those
// options, and which a project refresh then finds as it renders it. Its marker names the project
// and the starter's modes; create takes no kind.
func TestHeavyProjectCreateTakesAStarter(t *testing.T) {
	source := infraTemplates(t)
	root := filepath.Join(t.TempDir(), "demo-service")
	if status, out, stderr := creationRun(t, source, root, "python-service"); status != 0 {
		t.Fatalf("create --starter python-service: %d %s %s", status, out, stderr)
	}
	if marker, _ := os.ReadFile(filepath.Join(root, ".keroack/project.toml")); string(marker) != "[project]\nschema = 1\nid = \"demo-service\"\nname = \"demo-service\"\n" {
		t.Errorf("the marker declares more than the project: %s", marker)
	}
	// The options' layers render the recipe and the stubs, the starter's its sources.
	for _, name := range []string{"Dockerfile", "version.py", "pyproject.toml", "README.md", "docker-bake.json"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("create rendered no %s: %v", name, err)
		}
	}
	var description project.Description
	if status, out, stderr := runProjectVerb(t, "describe", "--root", root); status != 0 || json.Unmarshal([]byte(out), &description) != nil ||
		description.Toolchain != "python" || !slices.Contains(description.Layers, "toolchain/python-package") || !slices.Contains(description.Layers, "toolchain/python-images") {
		t.Errorf("a created service detects otherwise: %d %s %s", status, out, stderr)
	}
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Errorf("a created project drifts: %d %s %s", status, out, stderr)
	}
	var out, stderr bytes.Buffer
	if RunWith([]string{"project", "create", "--root", filepath.Join(t.TempDir(), "demo-kind"), "--kind", "python-service"}, &out, &stderr, Options{RepositoryRoot: source}) == 0 {
		t.Error("create took --kind")
	}
}

// A service's recipe is its project's once create has rendered it. A service, a Go project or a
// project without a part of its own that tracks its image descriptor gains the workflow on
// refresh, keeping its recipe's bytes and mode, and reports no drift; a service declaring no
// images carries no workflow.
func TestHeavyRefreshLeavesAServicesRecipeToItsProject(t *testing.T) {
	source := infraTemplates(t)
	root := filepath.Join(t.TempDir(), "demo-service")
	if status, out, stderr := creationRun(t, source, root, "python-service"); status != 0 {
		t.Fatalf("create --starter python-service: %d %s %s", status, out, stderr)
	}
	recipe := filepath.Join(root, "Dockerfile")
	starter, err := os.ReadFile(filepath.Join(source, "scaffold/templates/toolchain/python-images/Dockerfile"))
	if created, readErr := os.ReadFile(recipe); err != nil || readErr != nil || !bytes.Equal(created, starter) {
		t.Fatalf("create rendered another recipe than its starter's: %v %v", err, readErr)
	}
	refreshGit(t, root, "commit", "-qm", "initial project")
	own := []byte("FROM scratch\n# the project's own recipe\n")
	if err := os.WriteFile(recipe, own, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(recipe, 0o755); err != nil {
		t.Fatal(err)
	}
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh: %d %s %s", status, out, stderr)
	}
	kept, err := os.ReadFile(recipe)
	if err != nil || !bytes.Equal(kept, own) {
		t.Fatalf("refresh rewrote the project's recipe: %q, %v", kept, err)
	}
	if info, err := os.Stat(recipe); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("refresh changed the recipe's mode: %v, %v", info, err)
	}
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Errorf("the project's own recipe reads as drift: %d %s %s", status, out, stderr)
	}
	workflow := filepath.Join(root, ".github/workflows/build-image.yaml")
	if _, err := os.Stat(workflow); !os.IsNotExist(err) {
		t.Fatalf("create or refresh brought an image workflow to a service that declares no images: %v", err)
	}
	const descriptor = `{"schema": 1, "bake_file": "docker-bake.json", "images": {"service": {"repository": "registry.example.invalid/demo", "build_paths": ["Dockerfile"]}}}`
	if err := os.WriteFile(filepath.Join(root, ".keroack/images.json"), []byte(descriptor), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshGit(t, root, "add", ".keroack/images.json")
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh declared service: %d %s %s", status, out, stderr)
	}
	if _, err := os.Stat(workflow); err != nil {
		t.Fatalf("refresh brought no image workflow: %v", err)
	}
	template, err := os.ReadFile(filepath.Join(source, "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Each project pins the images action at the Infra commit it was created from.
	template = bytes.ReplaceAll(template, []byte("__INFRA_COMMIT__"), []byte(refreshGit(t, source, "rev-parse", "HEAD")))
	template = bytes.ReplaceAll(template, []byte("__ARC_RUNNER__"), []byte("ubuntu-24.04-2c-3g"))
	if kept, err := os.ReadFile(workflow); err != nil || !bytes.Equal(kept, template) {
		t.Fatalf("refresh rendered another workflow than its template: %q, %v", kept, err)
	}
	if kept, err := os.ReadFile(recipe); err != nil || !bytes.Equal(kept, own) {
		t.Fatalf("adopting images rewrote the project's recipe: %q, %v", kept, err)
	}
	if info, err := os.Stat(recipe); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("adopting images changed the recipe's mode: %v, %v", info, err)
	}
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Errorf("declared service drifts: %d %s %s", status, out, stderr)
	}

	other := filepath.Join(t.TempDir(), "demo-go")
	if status, out, stderr := creationRun(t, source, other, "go-module"); status != 0 {
		t.Fatalf("create --starter go-module: %d %s %s", status, out, stderr)
	}
	refreshGit(t, other, "commit", "-qm", "initial Go project")
	otherRecipe := filepath.Join(other, "Dockerfile")
	if err := os.WriteFile(otherRecipe, own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, ".keroack/images.json"), []byte(descriptor), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshGit(t, other, "add", "Dockerfile", ".keroack/images.json")
	if status, out, stderr := refreshApply(t, source, other); status != 0 {
		t.Fatalf("refresh declared Go project: %d %s %s", status, out, stderr)
	}
	otherWorkflow := filepath.Join(other, ".github/workflows/build-image.yaml")
	if _, err := os.Stat(otherWorkflow); err != nil {
		t.Fatalf("refresh brought no Go project's image workflow: %v", err)
	}
	if kept, err := os.ReadFile(otherWorkflow); err != nil || !bytes.Equal(kept, template) {
		t.Fatalf("refresh rendered another Go project's workflow than its template: %q, %v", kept, err)
	}
	if kept, err := os.ReadFile(otherRecipe); err != nil || !bytes.Equal(kept, own) {
		t.Fatalf("refresh rewrote the Go project's recipe: %q, %v", kept, err)
	}
	if info, err := os.Stat(otherRecipe); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("refresh changed the Go recipe's mode: %v, %v", info, err)
	}
	if status, out, stderr := refreshRun(t, source, other); status != 0 {
		t.Errorf("declared Go project drifts: %d %s %s", status, out, stderr)
	}
	bare := filepath.Join(t.TempDir(), "demo-bare")
	if status, out, stderr := creationRun(t, source, bare, "go-module"); status != 0 {
		t.Fatalf("create --starter go-module without an own part: %d %s %s", status, out, stderr)
	}
	refreshGit(t, bare, "commit", "-qm", "initial project without an own part")
	refreshGit(t, bare, "rm", "-q", "go.mod")
	bareRecipe := filepath.Join(bare, "Dockerfile")
	if err := os.WriteFile(bareRecipe, own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bare, ".keroack/images.json"), []byte(descriptor), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshGit(t, bare, "add", "Dockerfile", ".keroack/images.json")
	status, out, stderr := runProjectVerb(t, "describe", "--root", bare)
	if status != 0 {
		t.Fatalf("describe a project without an own part: %d %s %s", status, out, stderr)
	}
	var description project.Description
	if err := json.Unmarshal([]byte(out), &description); err != nil {
		t.Fatal(err)
	}
	if description.Toolchain != "" {
		t.Fatalf("a project without its go.mod keeps a part of its own: %+v", description)
	}
	if status, out, stderr := refreshApply(t, source, bare); status != 0 {
		t.Fatalf("refresh declared project without an own part: %d %s %s", status, out, stderr)
	}
	bareWorkflow := filepath.Join(bare, ".github/workflows/build-image.yaml")
	if kept, err := os.ReadFile(bareWorkflow); err != nil || !bytes.Equal(kept, template) {
		t.Fatalf("refresh brought a project without a part of its own no image workflow, or another than its template: %q, %v", kept, err)
	}
	if kept, err := os.ReadFile(bareRecipe); err != nil || !bytes.Equal(kept, own) {
		t.Fatalf("refresh rewrote the recipe of a project without an own part: %q, %v", kept, err)
	}
	if info, err := os.Stat(bareRecipe); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("refresh changed the recipe's mode for a project without an own part: %v, %v", info, err)
	}
	if status, out, stderr := refreshRun(t, source, bare); status != 0 {
		t.Errorf("declared project without an own part drifts: %d %s %s", status, out, stderr)
	}

}

// The images stub pins Infra's images action at the commit the consumer's gitlink records:
// refresh renders it so, and moving the gitlink moves the pin.
func TestHeavyRefreshPinsTheImagesActionAtTheRecordedGitlink(t *testing.T) {
	source := infraTemplates(t)
	root := filepath.Join(t.TempDir(), "demo-go")
	if status, out, stderr := creationRun(t, source, root, "go-module"); status != 0 {
		t.Fatalf("create --starter go-module: %d %s %s", status, out, stderr)
	}
	refreshWrite(t, root, ".keroack/images.json", `{"schema": 1, "bake_file": "docker-bake.json", "images": {"service": {"repository": "registry.example.invalid/demo", "build_paths": ["Dockerfile"]}}}`)
	refreshGit(t, root, "add", ".keroack/images.json")
	refreshGit(t, root, "commit", "-qm", "declare an image")
	checkout := filepath.Join(root, "third_party/keroack/infra")
	for _, moved := range []bool{false, true} {
		if moved {
			refreshGit(t, source, "commit", "-q", "--allow-empty", "-m", "a later Infra")
			refreshGit(t, checkout, "fetch", "-q", source, "main")
			refreshGit(t, checkout, "checkout", "-q", "FETCH_HEAD")
			refreshGit(t, root, "add", "third_party/keroack/infra")
		}
		gitlink := refreshGit(t, root, "rev-parse", ":third_party/keroack/infra")
		if status, out, stderr := refreshApply(t, source, root); status != 0 {
			t.Fatalf("refresh (gitlink moved: %t): %d %s %s", moved, status, out, stderr)
		}
		workflow, err := os.ReadFile(filepath.Join(root, ".github/workflows/build-image.yaml"))
		if want := "uses: keroack/infra/.github/actions/images@" + gitlink + "\n"; err != nil || !strings.Contains(string(workflow), want) {
			t.Fatalf("refresh pinned the images action elsewhere than the recorded gitlink %s (moved: %t): %q, %v", gitlink, moved, workflow, err)
		}
	}
}

func TestHeavyRefreshRendersScopedSiblingsFromOneStagedView(t *testing.T) {
	source := infraTemplates(t)
	for _, name := range []string{"tools/internal/images/scoped.sh", "tools/cmd/images/descriptor.jq"} {
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if os.IsNotExist(err) {
			continue // The baseline lacks the scoped exporter.
		}
		if err != nil {
			t.Fatal(err)
		}
		refreshWrite(t, source, name, string(data))
	}
	refreshGit(t, source, "add", ".")
	refreshGit(t, source, "commit", "--allow-empty", "-qm", "Infra image source")
	root := filepath.Join(t.TempDir(), "consumer")
	if status, out, stderr := creationRun(t, source, root, "go-module"); status != 0 {
		t.Fatalf("create: %d %s %s", status, out, stderr)
	}
	sibling := t.TempDir()
	refreshGit(t, sibling, "init", "-q")
	refreshWrite(t, sibling, "contracts/internal/python/.package", "internal\n")
	refreshWrite(t, sibling, "contracts/product/python/.package", "product\n")
	refreshGit(t, sibling, "add", ".")
	refreshGit(t, sibling, "commit", "-qm", "SDKs")
	const parent = "third_party/acme/sdk"
	refreshGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", "acme/sdk", sibling, parent)
	refreshGit(t, root, "config", "-f", ".gitmodules", "submodule.acme/sdk.url", "https://github.com/acme/sdk.git")
	descriptor := func(internal string) string {
		return fmt.Sprintf(`{"schema":1,"bake_file":"docker-bake.json","images":{"Scoped":{"repository":"registry.example.invalid/demo","build_paths":["Dockerfile",{"gitlink":%q,"directories":[{"path":"contracts/internal/python","tree":%q},{"path":"contracts/product/python","tree":%q}]}]}}}`,
			parent, internal, refreshGit(t, sibling, "rev-parse", "HEAD:contracts/product/python"))
	}
	tree := refreshGit(t, sibling, "rev-parse", "HEAD:contracts/internal/python")
	refreshWrite(t, root, ".keroack/images.json", descriptor(tree))
	refreshGit(t, root, "add", ".gitmodules", ".keroack/images.json")
	// The selected inventory includes neither of these worktree edits.
	refreshWrite(t, root, ".keroack/images.json", descriptor(strings.Repeat("f", 40)))
	refreshGit(t, root, "config", "-f", ".gitmodules", "submodule.acme/sdk.url", "https://github.com/acme/wrong.git")
	const workflow = ".github/workflows/build-image.yaml"
	assertRender := func(pin string) {
		t.Helper()
		if status, out, stderr := refreshApply(t, source, root); status != 0 {
			t.Fatalf("refresh: %d %s %s", status, out, stderr)
		}
		rendered, err := os.ReadFile(filepath.Join(root, workflow))
		action := "uses: acme/sdk/.github/actions/source@" + pin + "\n"
		if err != nil || strings.Count(string(rendered), action) != 1 ||
			strings.Index(string(rendered), action) >= strings.Index(string(rendered), "id: images") {
			t.Fatalf("refresh must render one exact sibling action before images: %s, %v", rendered, err)
		}
	}
	assertRender(refreshGit(t, sibling, "rev-parse", "HEAD"))
	refreshGit(t, root, "add", "--", workflow)
	refreshGit(t, sibling, "commit", "--allow-empty", "-qm", "Same packages at a new pin")
	pin := refreshGit(t, sibling, "rev-parse", "HEAD")
	checkout := filepath.Join(root, parent)
	refreshGit(t, checkout, "fetch", "-q", sibling, pin)
	refreshGit(t, root, "update-index", "--cacheinfo", "160000", pin, parent)
	if status, out, stderr := refreshRun(t, source, root); status == 0 || !strings.Contains(out+stderr, workflow) {
		t.Fatalf("the moved stage-zero pin must show workflow drift: %d %s %s", status, out, stderr)
	}
	assertRender(pin)
	t.Run("workflow bytes", func(t *testing.T) {
		if status, out, stderr := refreshRun(t, source, root); status == 0 || !strings.Contains(out+stderr, "stage-zero "+workflow) {
			t.Fatalf("a correct worktree workflow must expose stale stage-zero bytes: %d %s %s", status, out, stderr)
		}
	})
	refreshGit(t, root, "add", "--", workflow)
	t.Run("workflow mode", func(t *testing.T) {
		refreshGit(t, root, "update-index", "--chmod=+x", "--", workflow)
		defer refreshGit(t, root, "update-index", "--chmod=-x", "--", workflow)
		if status, out, stderr := refreshRun(t, source, root); status == 0 || !strings.Contains(out+stderr, "stage-zero "+workflow) {
			t.Fatalf("matching workflow bytes must expose an executable stage-zero mode: %d %s %s", status, out, stderr)
		}
	})
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Fatalf("matching staged workflow must pass: %d %s %s", status, out, stderr)
	}
	t.Run("patch directory", func(t *testing.T) {
		patch := parent + ".patch/fragment"
		refreshWrite(t, root, patch, "invalid patch directory")
		refreshGit(t, root, "add", "--", patch)
		defer refreshGit(t, root, "update-index", "--force-remove", "--", patch)
		if status, out, stderr := refreshRun(t, source, root); status == 0 || !strings.Contains(out+stderr, "has an invalid patch entry") {
			t.Fatalf("a staged directory cannot stand in for a scoped patch: %d %s %s", status, out, stderr)
		}
	})
	refreshGit(t, root, "add", ".keroack/images.json")
	if status, out, stderr := refreshRun(t, source, root); status == 0 || !strings.Contains(out+stderr, "Git tree witness differs") {
		t.Fatalf("a staged wrong witness must refuse: %d %s %s", status, out, stderr)
	}
}

func TestHeavyRefreshRendersMultiImageWorkflow(t *testing.T) {
	source := infraTemplates(t)
	for _, name := range []string{"tools/internal/images/scoped.sh", "tools/cmd/images/descriptor.jq"} {
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if err != nil {
			t.Fatal(err)
		}
		refreshWrite(t, source, name, string(data))
	}
	refreshGit(t, source, "add", ".")
	refreshGit(t, source, "commit", "--allow-empty", "-qm", "Infra image source")
	root := filepath.Join(t.TempDir(), "consumer")
	if status, out, stderr := creationRun(t, source, root, "go-module"); status != 0 {
		t.Fatalf("create: %d %s %s", status, out, stderr)
	}
	const descriptor = `{"schema":1,"bake_file":"docker-bake.json","runner":"ubuntu-24.04-4c-8g","images":{"core":{"repository":"registry.example.invalid/p/core","build_paths":["services/core/Dockerfile"],"platforms":["linux/amd64","linux/arm64"]},"automation":{"repository":"registry.example.invalid/p/automation","build_paths":["services/automation/Dockerfile"],"platforms":["linux/amd64","linux/arm64"]},"browser":{"repository":"registry.example.invalid/p/browser","build_paths":["services/browser/Dockerfile"]}}}`
	refreshWrite(t, root, ".keroack/images.json", descriptor)
	refreshGit(t, root, "add", ".keroack/images.json")
	refreshGit(t, root, "commit", "-qm", "declare three images")
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh multi-image: %d %s %s", status, out, stderr)
	}
	const workflow = ".github/workflows/build-image.yaml"
	rendered, err := os.ReadFile(filepath.Join(root, workflow))
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	for _, want := range []string{
		"workflow_dispatch:\n    inputs:\n      targets:",
		"      verify_reproducibility:\n",
		"    runs-on: ubuntu-24.04-4c-8g\n",
		"        with:\n          verify-reproducibility: ${{ inputs.verify_reproducibility == true }}\n          targets: ${{ inputs.targets }}\n",
		"- name: Upload the automation image archive\n",
		"if: fromJSON(steps.images.outputs.archives || '{}')['automation'] != null\n",
		"path: ${{ fromJSON(steps.images.outputs.archives || '{}')['automation'] }}\n",
		"- name: Upload the browser image archive\n",
		"- name: Upload the core image archive\n",
		"- name: Upload the image receipt\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("multi-image workflow missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "steps.images.outputs.archive\n") || strings.Contains(text, "Upload the image archive\n") {
		t.Fatalf("multi-image workflow kept single-archive upload:\n%s", text)
	}
	if strings.Index(text, "Upload the automation") >= strings.Index(text, "Upload the browser") ||
		strings.Index(text, "Upload the browser") >= strings.Index(text, "Upload the core") {
		t.Fatalf("multi-image upload steps are not sorted deterministically:\n%s", text)
	}
	bashRender := exec.Command("bash", "-euo", "pipefail", "-c",
		`source "$1"; scoped_workflow "$2" "" "$3" "$4" < "$5"`, "scoped-workflow",
		filepath.Join(source, "tools/internal/images/scoped.sh"),
		refreshGit(t, source, "rev-parse", "HEAD"), "automation\nbrowser\ncore", "ubuntu-24.04-4c-8g",
		filepath.Join(source, "scaffold/templates/toolchain/images", workflow))
	bashRender.Env = append(os.Environ(), "BASH_ENV=")
	if other, err := bashRender.CombinedOutput(); err != nil || !bytes.Equal(other, rendered) {
		t.Fatalf("Go and Bash image workflow rendering differ (%v):\n%s", err, other)
	}
	// Multi-image non-scoped refresh --check must pass cleanly without requiring staging first.
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Fatalf("multi-image refresh --check failed: %d %s %s", status, out, stderr)
	}
	// Malformed runner in multi-image non-scoped descriptor must fail refresh.
	refreshWrite(t, root, ".keroack/images.json", strings.Replace(descriptor, "ubuntu-24.04-4c-8g", "keroack-yqb1-jaaas-large", 1))
	if status, out, stderr := refreshApply(t, source, root); status == 0 {
		t.Fatalf("refresh accepted invalid runner in multi-image descriptor: %s %s", out, stderr)
	}
	refreshWrite(t, root, ".keroack/images.json", descriptor)

	// Parity with Bash scoped_workflow when a multi-image descriptor also uses scoped siblings.
	sibling := t.TempDir()
	refreshGit(t, sibling, "init", "-q")
	refreshWrite(t, sibling, "contracts/product/.package", "product\n")
	refreshGit(t, sibling, "add", ".")
	refreshGit(t, sibling, "commit", "-qm", "SDK")
	const parent = "third_party/acme/sdk"
	refreshGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", "acme/sdk", sibling, parent)
	refreshGit(t, root, "config", "-f", ".gitmodules", "submodule.acme/sdk.url", "https://github.com/acme/sdk.git")
	tree := refreshGit(t, sibling, "rev-parse", "HEAD:contracts/product")
	scopedDesc := fmt.Sprintf(`{"schema":1,"bake_file":"docker-bake.json","runner":"ubuntu-24.04-12c-16g","images":{"core":{"repository":"registry.example.invalid/p/core","build_paths":["services/core/Dockerfile",{"gitlink":%q,"directories":[{"path":"contracts/product","tree":%q}]}]},"browser":{"repository":"registry.example.invalid/p/browser","build_paths":["services/browser/Dockerfile"]}}}`, parent, tree)
	refreshWrite(t, root, ".keroack/images.json", scopedDesc)
	refreshGit(t, root, "add", ".gitmodules", ".keroack/images.json")
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh scoped multi-image: %d %s %s", status, out, stderr)
	}
	scopedRendered, err := os.ReadFile(filepath.Join(root, workflow))
	if err != nil {
		t.Fatal(err)
	}
	scopedText := string(scopedRendered)
	pin := refreshGit(t, sibling, "rev-parse", "HEAD")
	for _, want := range []string{
		"uses: acme/sdk/.github/actions/source@" + pin + "\n",
		"      verify_reproducibility:\n",
		"    runs-on: ubuntu-24.04-12c-16g\n",
		"        with:\n          verify-reproducibility: ${{ inputs.verify_reproducibility == true }}\n          targets: ${{ inputs.targets }}\n",
		"- name: Upload the browser image archive\n",
		"- name: Upload the core image archive\n",
		"- name: Upload the image receipt\n",
	} {
		if !strings.Contains(scopedText, want) {
			t.Fatalf("scoped multi-image workflow missing %q:\n%s", want, scopedText)
		}
	}
	// Malformed runner in scoped descriptor must fail refresh via descriptor.jq.
	refreshWrite(t, root, ".keroack/images.json", strings.Replace(scopedDesc, "ubuntu-24.04-12c-16g", "ubuntu-24.04-large", 1))
	refreshGit(t, root, "add", ".keroack/images.json")
	if status, out, stderr := refreshApply(t, source, root); status == 0 {
		t.Fatalf("refresh accepted invalid runner in scoped descriptor: %s %s", out, stderr)
	}
}

// Non-scoped multi-image refresh must read both targets and runner from the working tree
// when .keroack/images.json is present, preventing split-brain renders before git add and
// infra-drift failures immediately after staging.
func TestHeavyRefreshMultiImageUsesWorkingTreeDescriptor(t *testing.T) {
	source := infraTemplates(t)
	root := filepath.Join(t.TempDir(), "consumer")
	if status, out, stderr := creationRun(t, source, root, "go-module"); status != 0 {
		t.Fatalf("create: %d %s %s", status, out, stderr)
	}
	const workflow = ".github/workflows/build-image.yaml"
	const oneTarget = `{"schema":1,"bake_file":"docker-bake.json","images":{"api":{"repository":"registry.example.invalid/p/api","build_paths":["Dockerfile"]}}}`
	const twoTargets = `{"schema":1,"bake_file":"docker-bake.json","runner":"ubuntu-24.04-4c-8g","images":{"api":{"repository":"registry.example.invalid/p/api","build_paths":["Dockerfile"]},"web":{"repository":"registry.example.invalid/p/web","build_paths":["web/Dockerfile"]}}}`
	const threeTargets = `{"schema":1,"bake_file":"docker-bake.json","runner":"ubuntu-24.04-8c-16g","images":{"api":{"repository":"registry.example.invalid/p/api","build_paths":["Dockerfile"]},"web":{"repository":"registry.example.invalid/p/web","build_paths":["web/Dockerfile"]},"worker":{"repository":"registry.example.invalid/p/worker","build_paths":["worker/Dockerfile"]}}}`

	// Commit a 1-target descriptor.
	refreshWrite(t, root, ".keroack/images.json", oneTarget)
	refreshGit(t, root, "add", ".keroack/images.json")
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("initial refresh: %d %s %s", status, out, stderr)
	}
	refreshGit(t, root, "add", ".")
	refreshGit(t, root, "commit", "-qm", "single image target")

	// Add a 2nd target and runner in the working tree WITHOUT git add, then refresh.
	refreshWrite(t, root, ".keroack/images.json", twoTargets)
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh after unstaged 2nd target: %d %s %s", status, out, stderr)
	}
	rendered, err := os.ReadFile(filepath.Join(root, workflow))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"runs-on: ubuntu-24.04-4c-8g\n",
		"Upload the api image archive\n",
		"Upload the web image archive\n",
	} {
		if !strings.Contains(string(rendered), want) {
			t.Fatalf("unstaged 2-target refresh missing %q:\n%s", want, rendered)
		}
	}
	// Staging .keroack/images.json and build-image.yaml must pass refresh --check with zero drift.
	refreshGit(t, root, "add", ".keroack/images.json", workflow)
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Fatalf("refresh --check failed after staging 2-target workflow: %d %s %s", status, out, stderr)
	}

	// Add a 3rd target and change runner in working tree WITHOUT git add, then refresh and stage.
	refreshWrite(t, root, ".keroack/images.json", threeTargets)
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh after unstaged 3rd target: %d %s %s", status, out, stderr)
	}
	rendered, err = os.ReadFile(filepath.Join(root, workflow))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"runs-on: ubuntu-24.04-8c-16g\n",
		"Upload the api image archive\n",
		"Upload the web image archive\n",
		"Upload the worker image archive\n",
	} {
		if !strings.Contains(string(rendered), want) {
			t.Fatalf("unstaged 3-target refresh missing %q:\n%s", want, rendered)
		}
	}
	refreshGit(t, root, "add", ".keroack/images.json", workflow)
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Fatalf("refresh --check failed after staging 3-target workflow: %d %s %s", status, out, stderr)
	}

	// Removing working-tree .keroack/images.json falls back cleanly to the staged multi-image blob.
	if err := os.Remove(filepath.Join(root, ".keroack/images.json")); err != nil {
		t.Fatal(err)
	}
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Fatalf("refresh --check failed when falling back to staged multi-image blob: %d %s %s", status, out, stderr)
	}
}

// A project that stops being a service loses the service skills at its next refresh: --check
// names each link refresh wrote for them, refresh removes them from the worktree and the index,
// and the skills every project links stay, as does a skill of the project's own.
func TestHeavyRefreshRetiresTheServiceSkillsOfAProjectNoLongerAService(t *testing.T) {
	source := infraTemplates(t)
	registry, err := project.LoadRegistry(filepath.Join(source, "scaffold/templates/registry.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var service []string
	for _, skill := range registry.Links["service"].Skills {
		service = append(service, ".agents/skills/"+skill, ".claude/skills/"+skill)
	}
	kept := []string{".agents/skills/local/SKILL.md"}
	for _, skill := range registry.Links["universal"].Skills {
		kept = append(kept, ".agents/skills/"+skill, ".claude/skills/"+skill)
	}
	if len(service) == 0 || len(kept) == 1 {
		t.Fatal("the registry's service or universal link set names no skill")
	}
	root := filepath.Join(t.TempDir(), "demo-service")
	if status, out, stderr := creationRun(t, source, root, "python-service"); status != 0 {
		t.Fatalf("create --starter python-service: %d %s %s", status, out, stderr)
	}
	refreshWrite(t, root, ".agents/skills/local/SKILL.md", "the project's own skill\n")
	refreshGit(t, root, "add", ".agents/skills/local/SKILL.md")
	refreshGit(t, root, "commit", "-qm", "initial service")
	for _, link := range service {
		if _, err := os.Readlink(filepath.Join(root, link)); err != nil {
			t.Fatalf("create linked a service no %s: %v", link, err)
		}
	}
	// Its only bake target now builds another directory's image: the project is no service.
	refreshWrite(t, root, "docker-bake.json", `{"target": {"keycloak": {"context": "images/keycloak", "dockerfile": "Dockerfile"}}}`+"\n")
	status, out, stderr := refreshRun(t, source, root)
	for _, link := range service {
		if status != 1 || !strings.Contains(out, link+" is an obsolete managed link") {
			t.Fatalf("--check of a project no longer a service names no %s: %d %s %s", link, status, out, stderr)
		}
	}
	if status, out, stderr := refreshApply(t, source, root); status != 0 {
		t.Fatalf("refresh of a project no longer a service: %d %s %s", status, out, stderr)
	}
	for _, link := range service {
		if _, err := os.Lstat(filepath.Join(root, link)); !os.IsNotExist(err) || refreshGit(t, root, "ls-files", "--", link) != "" {
			t.Errorf("refresh kept %s of a project no longer a service: %v", link, err)
		}
	}
	for _, name := range kept {
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Errorf("refresh removed %s: %v", name, err)
		}
	}
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Errorf("the project drifts after its refresh: %d %s %s", status, out, stderr)
	}
}

// project create starts a project in an absent destination, or in one holding a marker alone,
// which it keeps, through one catalog; refresh starts none from a marker alone, which names no
// starter.
func TestHeavyProjectCreateAndMarkerInitializationShareCatalog(t *testing.T) {
	source := creationSource(t)
	for _, markerOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "marker"}[markerOnly], func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "Demo_Project")
			if markerOnly {
				refreshWrite(t, root, ".keroack/project.toml", "[project]\nschema = 1\nid = \"demo-project\"\nname = \"demo-project\"\n")
				refreshGit(t, root, "init", "-q")
				before := refreshTree(t, root)
				if status, out, stderr := refreshRun(t, source, root); status != 1 || !strings.Contains(out, "drift:") || stderr != "" {
					t.Fatalf("check: %d %s %s", status, out, stderr)
				}
				if status, _, stderr := refreshApply(t, source, root); status == 0 || !strings.Contains(stderr, "project create --root "+root+" --starter STARTER") {
					t.Fatalf("refresh started a project from a marker alone: %d %s", status, stderr)
				}
				if got := refreshTree(t, root); len(got) != len(before) {
					t.Fatal("check or refresh initialized files")
				}
			}
			status, out, stderr := creationRun(t, source, root, "demo")
			if status != 0 {
				t.Fatalf("creation: %d %s %s", status, out, stderr)
			}
			for name, want := range map[string]string{"common": "last\r\nno final newline", "binary": "\x00\xff\r\n", "assets/demo_project.txt": "demo-project\r\ndemoProject", ".keroack/agents.md": "## Demo Project\n", ".vscode/settings.json": "{}\n", "application.lock": "once owned\n"} {
				if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
					t.Fatalf("%s: %q %v", name, got, err)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(root, "AGENTS.md")); !strings.Contains(string(got), "## Demo Project") {
				t.Fatal("prospective instructions omitted")
			}
			if got := refreshGit(t, root, "ls-files", "--stage", "binary"); !strings.HasPrefix(got, "100755 ") {
				t.Fatalf("mode: %s", got)
			}
			if got := refreshGit(t, filepath.Join(root, "third_party/keroack/infra"), "config", "--get", "remote.origin.url"); got != "https://github.com/keroack/infra.git" {
				t.Fatal(got)
			}
			if status, out, stderr := refreshRun(t, source, root); status != 0 {
				t.Fatalf("check initialized: %d %s %s", status, out, stderr)
			}
			refreshGit(t, root, "commit", "-qm", "initial project")
			if err := os.Remove(filepath.Join(root, "application.lock")); err != nil {
				t.Fatal(err)
			}
			if status, out, stderr := refreshApply(t, source, root); status != 0 {
				t.Fatalf("refresh: %d %s %s", status, out, stderr)
			}
			if _, err := os.Stat(filepath.Join(root, "application.lock")); !os.IsNotExist(err) {
				t.Fatal("reinitialized deletion")
			}
		})
	}
}

func TestHeavyProjectCreatePreflightPreservesDestination(t *testing.T) {
	for _, test := range []struct {
		name, diagnostic string
		change           func(*testing.T, string, string)
	}{
		{"lock", "needs to be updated", func(t *testing.T, source, root string) {
			refreshWrite(t, source, "scaffold/templates/toolchain/demo/pyproject.toml", "[project]\nname = \"different\"\nversion = \"0.0.0\"\nrequires-python = \">=3.14\"\n")
		}},
		{"overridden token", "unresolved token", func(t *testing.T, source, root string) {
			refreshWrite(t, source, "scaffold/templates/base/common", "__UNKNOWN_TOKEN__\n")
		}},
		{"shared collision", "collision", func(t *testing.T, source, root string) {
			refreshWrite(t, source, "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `shared = { "explicit" = "root/explicit" }`, `shared = { "explicit" = "root/explicit", "application.lock/nested" = "root/explicit" }`, 1))
		}},
		{"registry mode", "registry must have", func(t *testing.T, source, root string) {
			if err := os.Chmod(filepath.Join(source, "scaffold/templates/registry.toml"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"content token in path", "unresolved token", func(t *testing.T, source, root string) {
			refreshWrite(t, source, "scaffold/templates/base/__PYTHON_LOCK_VERSION__.txt", "content")
		}},
		{"shared reserved path", "reserved component", func(t *testing.T, source, root string) {
			refreshWrite(t, source, "scaffold/templates/root/con", "reserved output\n")
			refreshWrite(t, source, "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `shared = { "explicit" = "root/explicit" }`, `shared = { "explicit" = "root/explicit", "con.txt" = "root/con" }`, 1))
		}},
		{"unsafe path", "nonportable", func(t *testing.T, source, root string) {
			refreshWrite(t, source, "scaffold/templates/base/trailing.", "bad")
		}},
		{"special source", "regular file", func(t *testing.T, source, root string) {
			if err := os.Symlink("common", filepath.Join(source, "scaffold/templates/base/link")); err != nil {
				t.Fatal(err)
			}
		}},
		{"ignored", "ignored", func(t *testing.T, source, root string) { refreshWrite(t, root, ".git/info/exclude", "common\n") }},
		{"hidden index", "index", func(t *testing.T, source, root string) {
			refreshWrite(t, root, ".keroack/project.toml", "[project]\nschema=1\nname=\"demo\"\n")
			refreshGit(t, root, "add", ".keroack/project.toml")
			refreshGit(t, root, "update-index", "--skip-worktree", ".keroack/project.toml")
		}},
		{"symlinks", "core.symlinks", func(t *testing.T, source, root string) { refreshGit(t, root, "config", "core.symlinks", "false") }},
		{"occupied", "empty", func(t *testing.T, source, root string) { refreshWrite(t, root, "foreign", "keep") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := creationSource(t)
			root := t.TempDir()
			refreshGit(t, root, "init", "-q", "-b", "original")
			test.change(t, source, root)
			refreshGit(t, source, "add", "--all")
			refreshGit(t, source, "commit", "--allow-empty", "-qm", "preflight case")
			before := refreshTree(t, root)
			index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			head := refreshGit(t, root, "symbolic-ref", "HEAD")
			status, out, stderr := creationRun(t, source, root, "demo", "--name", "demo")
			if status == 0 || !strings.Contains(stderr, test.diagnostic) {
				t.Fatalf("preflight: %d %s %s", status, out, stderr)
			}
			after := refreshTree(t, root)
			if !maps.Equal(before, after) {
				t.Fatalf("preflight mutated tree: %v -> %v", before, after)
			}
			afterIndex, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			if !bytes.Equal(index, afterIndex) || refreshGit(t, root, "symbolic-ref", "HEAD") != head {
				t.Fatal("preflight changed Git state")
			}
		})
	}
}

func TestContractProjectCreateRejectsInvalidInputsAndDestination(t *testing.T) {
	source := creationSource(t)
	parent := t.TempDir()
	t.Chdir(parent)
	for _, extra := range [][]string{{"--name", "Invalid"}, {"--name", strings.Repeat("a", 64)}, {"--platforms", "all"}, {"--unknown", "x"}, {"--starter", "missing"}, {"--kind", "demo"}} {
		root := filepath.Join(parent, "absent")
		status, _, _ := creationRun(t, source, root, "demo", extra...)
		if status == 0 {
			t.Fatalf("accepted %v", extra)
		}
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatal("invalid input created destination")
		}
	}
	for _, root := range []string{filepath.Join(parent, "missing") + "/../escape", parent + "//duplicate", "C:drive-relative", source, filepath.Join(source, "child")} {
		if status, _, stderr := creationRun(t, source, root, "demo"); status == 0 {
			t.Fatalf("accepted unsafe path %q: %s", root, stderr)
		}
	}
	linked := filepath.Join(parent, "linked")
	target := t.TempDir()
	if err := os.Symlink(target, linked); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := creationRun(t, source, filepath.Join(linked, "child"), "demo"); status == 0 {
		t.Fatal("followed destination symlink")
	}
}

func TestHeavyProjectCreateRetainsPartialPublicationAndForeignRegistration(t *testing.T) {
	source := creationSource(t)
	fake := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "project")
	t.Setenv("CREATION_REAL_GIT", realGit)
	t.Setenv("CREATION_DESTINATION", root)
	refreshWrite(t, fake, "git", `#!/bin/sh
case " $* " in
 *" checkout -q --detach "*)
  "$CREATION_REAL_GIT" "$@" || exit
  printf foreign > "$CREATION_DESTINATION/.gitmodules"
  exit 0 ;;
esac
exec "$CREATION_REAL_GIT" "$@"
`)
	if err := os.Chmod(filepath.Join(fake, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "partial changes may remain") || !strings.Contains(stderr, "changed during refresh publication") {
		t.Fatalf("partial error: %d %s", status, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, ".gitmodules")); string(got) != "foreign" {
		t.Fatalf("foreign registration replaced: %q", got)
	}
	if got := refreshGit(t, root, "ls-files"); got != "" {
		t.Fatalf("foreign index changed: %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "third_party/keroack/infra/.git")); err != nil {
		t.Fatalf("partial clone erased: %v", err)
	}
}

// A [build-system] named only in a pyproject comment keeps the virtual lock identity,
// so the rendered lock stays the consistent one uv validates.
func TestHeavyProjectCreateKeepsVirtualLockForCommentedBuildSystem(t *testing.T) {
	source := creationSource(t)
	refreshWrite(t, source, "scaffold/templates/toolchain/demo/pyproject.toml", "# [build-system] stays a comment\n[project]\nname = \"__PYTHON_DISTRIBUTION_NAME__\"\nversion = \"0.0.0\"\nrequires-python = \">=3.14\"\n")
	refreshGit(t, source, "add", "--all")
	refreshGit(t, source, "commit", "-qm", "commented build system")
	root := filepath.Join(t.TempDir(), "project")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status != 0 {
		t.Fatalf("creation: %d %s", status, stderr)
	}
	lock, err := os.ReadFile(filepath.Join(root, "uv.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lock), `source = { virtual = "." }`) {
		t.Fatalf("lock identity: %s", lock)
	}
}

func TestHeavyProjectCreateClearsInvokingGitContext(t *testing.T) {
	source := creationSource(t)
	outer := t.TempDir()
	refreshGit(t, outer, "init", "-q")
	refreshWrite(t, outer, "foreign", "staged")
	refreshGit(t, outer, "add", "foreign")
	before, _ := os.ReadFile(filepath.Join(outer, ".git/index"))
	t.Setenv("GIT_DIR", filepath.Join(outer, ".git"))
	t.Setenv("GIT_WORK_TREE", outer)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(outer, ".git/index"))
	root := filepath.Join(t.TempDir(), "created")
	if status, out, stderr := creationRun(t, source, root, "demo"); status != 0 {
		t.Fatalf("creation under Git hook context: %d %s %s", status, out, stderr)
	}
	after, _ := os.ReadFile(filepath.Join(outer, ".git/index"))
	if !bytes.Equal(before, after) {
		t.Fatal("creation changed invoking index")
	}
	if target, err := os.Readlink(filepath.Join(root, ".claude/CLAUDE.md")); err != nil || target != "../AGENTS.md" {
		t.Fatalf("link: %q %v", target, err)
	}
}

func TestContractProjectCreatePreservesMarkerRace(t *testing.T) {
	source := creationSource(t)
	root := t.TempDir()
	refreshGit(t, root, "init", "-q", "-b", "original")
	marker := "[project]\nschema=1\nname=\"demo\"\n"
	refreshWrite(t, root, ".keroack/project.toml", marker)
	tools := t.TempDir()
	refreshWrite(t, tools, "uv", `#!/bin/sh
printf raced-marker > "$CREATION_MARKER"
exit 0
`)
	if err := os.Chmod(filepath.Join(tools, "uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREATION_MARKER", filepath.Join(root, ".keroack/project.toml"))
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	if status, _, stderr := creationRun(t, source, root, "demo"); status == 0 || !strings.Contains(stderr, "changed") {
		t.Fatalf("marker race: %d %s", status, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, ".keroack/project.toml")); string(got) != "raced-marker" {
		t.Fatalf("foreign marker overwritten: %q", got)
	}
	if got := refreshGit(t, root, "ls-files"); got != "" {
		t.Fatalf("index changed: %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "application.lock")); !os.IsNotExist(err) {
		t.Fatal("published after marker race")
	}
}

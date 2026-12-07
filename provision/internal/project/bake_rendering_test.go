package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, root, relative, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPublicMarkerFieldIsRemoved(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	writeTestFile(t, root, ".keroack/project.toml", "[project]\nschema = 1\nname = \"demo\"\npublic = true\n")
	writeTestFile(t, root, "pyproject.toml", "[project]\nname = \"demo\"\nversion = \"0.1.0\"\n")
	writeTestFile(t, root, "uv.lock", "version = 1\n")
	if _, err := registry.ReadMarker(root); err == nil || !strings.Contains(err.Error(), "unsupported project marker field: project.public") {
		t.Fatalf("ReadMarker accepted retired project.public or wrong error: %v", err)
	}
}

func TestBakeConsumerRendersLeanQualityWorkflowWithoutLegacyPlanOrToken(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	writeTestFile(t, root, ".keroack/project.toml", "[project]\nschema = 1\nname = \"demo\"\n")
	writeTestFile(t, root, ".keroack/ci.json", "{\"schema\":1,\"bake_file\":\"docker-bake.json\",\"checks\":{\"ci\":{\"paths\":[\".\"]}}}\n")
	writeTestFile(t, root, "pyproject.toml", "[project]\nname = \"demo\"\nversion = \"0.1.0\"\n")
	writeTestFile(t, root, "uv.lock", "version = 1\n")

	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatalf("ReadMarker failed: %v", err)
	}
	pin := strings.Repeat("c", 40)
	catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, pin}, registry, marker, false)
	if err != nil {
		t.Fatalf("managedCatalog failed: %v", err)
	}
	var quality string
	for _, file := range catalog {
		if file.path == qualityWorkflow {
			quality = string(file.data)
		}
	}
	if quality == "" {
		t.Fatalf("managedCatalog did not render %s", qualityWorkflow)
	}
	for _, want := range []string{
		"on:\n  push:\n    branches: [main]\n  pull_request:\n",
		"concurrency:\n  group: ${{ github.workflow }}-${{ github.event_name }}-${{ github.event.pull_request.number || github.ref }}\n  cancel-in-progress: ${{ github.ref != 'refs/heads/main' }}\n",
		"checks-arc:",
		"checks-hosted:",
		"name: Project checks",
		"github.event.repository.private",
		"vars.KEROACK_CI_RUNNERS",
		"vars.KEROACK_IMAGE_RUNNERS",
		"fetch-depth: 0",
		"filter: blob:none",
		"uses: keroack/infra/.github/actions/bake@" + pin,
	} {
		if !strings.Contains(quality, want) {
			t.Errorf("Bake quality.yaml missing %q\n%s", want, quality)
		}
	}
	for _, forbid := range []string{
		"GITHUB_DELIVERY_READ_TOKEN",
		"secrets.",
		"/.github/actions/plan@",
		"/.github/actions/lane@",
		"host-lane:",
	} {
		if strings.Contains(quality, forbid) {
			t.Errorf("Bake quality.yaml must not contain %q", forbid)
		}
	}
}

func TestOwnBakeRefreshRendersLocalBakeActionWithoutPinToken(t *testing.T) {
	registry := loadRegistry(t)
	root := t.TempDir()
	writeTestFile(t, root, ".keroack/project.toml", "[project]\nschema = 1\nid = \"keroack-infra\"\nname = \"infra\"\n")
	writeTestFile(t, root, ".keroack/ci.json", "{\"schema\":1,\"bake_file\":\"docker-bake.json\",\"checks\":{\"ci\":{\"paths\":[\".\"]}}}\n")
	writeTestFile(t, root, ".keroack/agents.md", "## Repository map\n")
	writeTestFile(t, root, "pyproject.toml", "[project]\nname = \"infra\"\nversion = \"0.1.0\"\n")
	writeTestFile(t, root, "uv.lock", "version = 1\n")

	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatalf("ReadMarker failed: %v", err)
	}
	catalog, err := managedCatalog(root, worktreeSource{infraRoot}, registry, marker, true)
	if err != nil {
		t.Fatalf("own managedCatalog failed: %v", err)
	}
	var quality string
	for _, file := range catalog {
		if file.path == qualityWorkflow {
			quality = string(file.data)
		}
	}
	if quality == "" {
		t.Fatalf("own managedCatalog with .keroack/ci.json did not render %s", qualityWorkflow)
	}
	if strings.Contains(quality, "uses: ./.github/actions/bake") {
		t.Errorf("own Bake quality.yaml must not use local action syntax rejected by ARC:\n%s", quality)
	}
	wantStep := strings.Join([]string{
		"        id: bake",
		"        shell: bash",
		"        env:",
		"          TARGETS: ${{ inputs.targets }}",
		"          GITHUB_BASE_SHA: ${{ github.event.pull_request.base.sha }}",
		"          GITHUB_BEFORE_SHA: ${{ github.event.before }}",
		"        run: bash .github/actions/bake/bake.sh",
	}, "\n") + "\n"
	if got := strings.Count(quality, wantStep); got != 2 {
		t.Errorf("own Bake quality.yaml must invoke bash .github/actions/bake/bake.sh in both jobs (got %d):\n%s", got, quality)
	}
	for _, forbid := range []string{"__INFRA_COMMIT__", "ACTION_REF:"} {
		if strings.Contains(quality, forbid) {
			t.Errorf("own Bake quality.yaml must not contain %q", forbid)
		}
	}
}

func TestNonBakeConsumerRendersUnifiedBakeQualityWorkflow(t *testing.T) {
	registry := loadRegistry(t)
	root, _ := filepath.Abs(filepath.Join("testdata", "python-library"))
	marker, err := registry.ReadMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	pin := strings.Repeat("d", 40)
	catalog, err := managedCatalog(root, pinnedWorktree{worktreeSource{infraRoot}, pin}, registry, marker, false)
	if err != nil {
		t.Fatal(err)
	}
	var quality string
	for _, file := range catalog {
		if file.path == qualityWorkflow {
			quality = string(file.data)
		}
	}
	for _, want := range []string{
		"on:\n  push:\n    branches: [main]\n  pull_request:\n",
		"concurrency:\n  group: ${{ github.workflow }}-${{ github.event_name }}-${{ github.event.pull_request.number || github.ref }}\n  cancel-in-progress: ${{ github.ref != 'refs/heads/main' }}\n",
		"checks-arc:",
		"checks-hosted:",
		"name: Project checks",
		"uses: keroack/infra/.github/actions/bake@" + pin,
	} {
		if !strings.Contains(quality, want) {
			t.Errorf("unified quality.yaml missing %q\n%s", want, quality)
		}
	}
	for _, forbid := range []string{
		"GITHUB_DELIVERY_READ_TOKEN",
		"secrets.",
		"x-access-token",
		"/.github/actions/plan@",
		"/.github/actions/lane@",
		"host-lane:",
	} {
		if strings.Contains(quality, forbid) {
			t.Errorf("unified quality.yaml must not contain %q", forbid)
		}
	}
}

func TestBuildImageWorkflowGatesOnRunnersAndSkipsEmptyUploads(t *testing.T) {
	const exactRelease = "github.ref == 'refs/heads/main' && github.sha == vars.KEROACK_IMAGE_RELEASE_SHA"
	routeChecks := []string{
		"${{ (" + exactRelease + " && format('build-images-release-{0}', github.sha)) || format('build-images-{0}', github.ref) }}",
		"&& ((" + exactRelease + " && vars.KEROACK_IMAGE_RELEASE_RUNNER != '')",
		"|| ((github.ref != 'refs/heads/main' || github.sha != vars.KEROACK_IMAGE_RELEASE_SHA) && vars.KEROACK_IMAGE_RUNNERS != ''))",
		"${{ (" + exactRelease + " && vars.KEROACK_IMAGE_RELEASE_RUNNER) || vars.KEROACK_IMAGE_RUNNERS }}",
		"${{ fromJSON((" + exactRelease + " && vars.KEROACK_IMAGE_RELEASE_TIMEOUT_MINUTES) || vars.KEROACK_IMAGE_TIMEOUT_MINUTES || '45') }}",
	}
	raw, err := os.ReadFile(filepath.Join(infraRoot, "scaffold", "templates", "toolchain", "images", imageWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"  workflow_run:",
		"    workflows: [\"Quality\"]\n    types: [completed]\n    branches: [main]\n",
		"vars.ACT != 'true'",
		"github.event_name != 'workflow_run'",
		"github.event.workflow_run.conclusion == 'success'",
		"github.event.workflow_run.head_branch == 'main'",
		"github.event.workflow_run.head_repository.full_name == github.repository",
		"github.event.workflow_run.head_sha == github.sha",
		"if: steps.images.outputs.archive != ''",
		"if: steps.images.outputs.receipt != ''",
		"fetch-depth: 0",
		"filter: blob:none",
		"uses: keroack/infra/.github/actions/images@__INFRA_COMMIT__",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("build-image.yaml template missing %q\n%s", want, text)
		}
	}
	if strings.Contains(text, "\n  push:\n") {
		t.Errorf("build-image.yaml template must gate on workflow_run, not push:\n%s", text)
	}
	multi, err := renderMultiImageWorkflow(pinnedWorktree{worktreeSource{infraRoot}, strings.Repeat("e", 40)}, []string{"api", "web"})
	if err != nil {
		t.Fatalf("renderMultiImageWorkflow failed: %v", err)
	}
	multiText := string(multi)
	for _, want := range []string{
		"  workflow_run:",
		"    workflows: [\"Quality\"]\n    types: [completed]\n    branches: [main]\n",
		"vars.ACT != 'true'",
		"github.event.workflow_run.head_sha == github.sha",
		"if: fromJSON(steps.images.outputs.archives || '{}')['api'] != null",
		"if: fromJSON(steps.images.outputs.archives || '{}')['web'] != null",
		"if: steps.images.outputs.receipt != ''",
		"fetch-depth: 0",
		"filter: blob:none",
	} {
		if !strings.Contains(multiText, want) {
			t.Errorf("multi-image build-image.yaml missing %q\n%s", want, multiText)
		}
	}
	for _, variant := range []struct{ name, body string }{{"single", text}, {"multi", multiText}} {
		fields := strings.Join(strings.Fields(variant.body), " ")
		for _, want := range routeChecks {
			if !strings.Contains(fields, want) {
				t.Errorf("%s build-image.yaml missing route %q", variant.name, want)
			}
		}
	}
}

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
		"vars.KEROACK_ARC_ENABLED == 'true'",
		"    permissions:\n      actions: read\n      contents: read\n      pull-requests: read\n    runs-on: ubuntu-24.04-2c-3g\n",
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
		"KEROACK_CI_RUNNERS",
		"KEROACK_IMAGE_RUNNERS",
		"KEROACK_IMAGE_RELEASE_RUNNER",
		"__ARC_RUNNER__",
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
	committed, err := os.ReadFile(filepath.Join(infraRoot, qualityWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	if quality != string(committed) {
		t.Errorf("rendered %s differs from Infra's checked-in workflow", qualityWorkflow)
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
		"          GITHUB_TOKEN: ${{ github.token }}",
		"        run: bash .github/actions/bake/bake.sh",
	}, "\n") + "\n"
	if got := strings.Count(quality, wantStep); got != 2 {
		t.Errorf("own Bake quality.yaml must invoke bash .github/actions/bake/bake.sh in both jobs (got %d):\n%s", got, quality)
	}
	for _, want := range []string{
		"vars.KEROACK_ARC_ENABLED == 'true'",
		"    permissions:\n      actions: read\n      contents: read\n      pull-requests: read\n    runs-on: ubuntu-24.04-2c-3g\n",
		"gh api \"repos/keroack/infra/tarball/$GITHUB_SHA\" |\n",
	} {
		if !strings.Contains(quality, want) {
			t.Errorf("own Bake quality.yaml missing %q\n%s", want, quality)
		}
	}
	for _, forbid := range []string{"__INFRA_COMMIT__", "__ARC_RUNNER__", "ACTION_REF:", "KEROACK_CI_RUNNERS", "KEROACK_IMAGE_RUNNERS"} {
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
		"vars.KEROACK_ARC_ENABLED == 'true'",
		"    permissions:\n      actions: read\n      contents: read\n      pull-requests: read\n    runs-on: ubuntu-24.04-2c-3g\n",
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
		"KEROACK_CI_RUNNERS",
		"KEROACK_IMAGE_RUNNERS",
		"__ARC_RUNNER__",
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
		"vars.ACT != 'true' && vars.KEROACK_ARC_ENABLED == 'true'",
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
		"vars.KEROACK_ARC_ENABLED == 'true'",
		"runs-on: __ARC_RUNNER__\n",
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
	for _, forbid := range []string{
		"\n  push:\n",
		"KEROACK_IMAGE_RUNNERS",
		"KEROACK_IMAGE_RELEASE_RUNNER",
		"KEROACK_CI_RUNNERS",
	} {
		if strings.Contains(text, forbid) {
			t.Errorf("build-image.yaml template must not contain %q:\n%s", forbid, text)
		}
	}
	multi, err := renderMultiImageWorkflow(pinnedWorktree{worktreeSource{infraRoot}, strings.Repeat("e", 40)}, []string{"api", "web"}, defaultARCRunner)
	if err != nil {
		t.Fatalf("renderMultiImageWorkflow failed: %v", err)
	}
	multiText := string(multi)
	for _, want := range []string{
		"  workflow_run:",
		"    workflows: [\"Quality\"]\n    types: [completed]\n    branches: [main]\n",
		"vars.ACT != 'true'",
		"vars.KEROACK_ARC_ENABLED == 'true'",
		"runs-on: ubuntu-24.04-2c-3g\n",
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
	for _, forbid := range []string{"__ARC_RUNNER__", "KEROACK_IMAGE_RUNNERS", "KEROACK_IMAGE_RELEASE_RUNNER"} {
		if strings.Contains(multiText, forbid) {
			t.Errorf("multi-image build-image.yaml must not contain %q:\n%s", forbid, multiText)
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

func TestWorkflowDescriptorsRenderValidatedARCRunner(t *testing.T) {
	registry := loadRegistry(t)
	pin := strings.Repeat("f", 40)

	type variant struct {
		name       string
		workflow   string
		descriptor string
		own        bool
		payload    func(runnerClause string) string
	}
	variants := []variant{
		{
			name:       "consumer-quality",
			workflow:   qualityWorkflow,
			descriptor: ciDescriptor,
			payload: func(runnerClause string) string {
				return `{"schema":1,"bake_file":"docker-bake.json"` + runnerClause + `,"checks":{"ci":{"paths":["."]}}}` + "\n"
			},
		},
		{
			name:       "own-quality",
			workflow:   qualityWorkflow,
			descriptor: ciDescriptor,
			own:        true,
			payload: func(runnerClause string) string {
				return `{"schema":1,"bake_file":"docker-bake.json"` + runnerClause + `,"checks":{"ci":{"paths":["."]}}}` + "\n"
			},
		},
		{
			name:       "consumer-images",
			workflow:   imageWorkflow,
			descriptor: imageDescriptor,
			payload: func(runnerClause string) string {
				return `{"schema":1,"bake_file":"docker-bake.json"` + runnerClause + `,"images":{"app":{"repository":"registry.example.invalid/demo","build_paths":["Dockerfile"]}}}` + "\n"
			},
		},
	}

	validCases := []struct {
		name         string
		runnerClause string
		wantRunner   string
	}{
		{name: "omitted-default", runnerClause: "", wantRunner: "ubuntu-24.04-2c-3g"},
		{name: "explicit-default", runnerClause: `,"runner":"ubuntu-24.04-2c-3g"`, wantRunner: "ubuntu-24.04-2c-3g"},
		{name: "medium-hardware", runnerClause: `,"runner":"ubuntu-24.04-4c-8g"`, wantRunner: "ubuntu-24.04-4c-8g"},
		{name: "large-hardware", runnerClause: `,"runner":"ubuntu-24.04-12c-16g"`, wantRunner: "ubuntu-24.04-12c-16g"},
	}

	invalidCases := []struct {
		name         string
		runnerClause string
	}{
		{name: "empty", runnerClause: `,"runner":""`},
		{name: "null", runnerClause: `,"runner":null`},
		{name: "number", runnerClause: `,"runner":42`},
		{name: "regional-small", runnerClause: `,"runner":"keroack-yqb1-ci-small"`},
		{name: "regional-product-large", runnerClause: `,"runner":"keroack-yqb1-jaaas-large"`},
		{name: "small-label", runnerClause: `,"runner":"ubuntu-24.04-small"`},
		{name: "large-label", runnerClause: `,"runner":"ubuntu-24.04-large"`},
		{name: "arch-suffix", runnerClause: `,"runner":"ubuntu-24.04-2c-3g-amd64"`},
		{name: "region-prefix", runnerClause: `,"runner":"yqb1-ubuntu-24.04-2c-3g"`},
		{name: "zero-cores", runnerClause: `,"runner":"ubuntu-24.04-0c-3g"`},
		{name: "leading-zero-cores", runnerClause: `,"runner":"ubuntu-24.04-02c-3g"`},
		{name: "zero-ram", runnerClause: `,"runner":"ubuntu-24.04-2c-0g"`},
		{name: "trailing-newline", runnerClause: `,"runner":"ubuntu-24.04-2c-3g\n"`},
		{name: "unescaped-dot", runnerClause: `,"runner":"ubuntu-24x04-2c-3g"`},
	}

	setupRoot := func(t *testing.T, v variant, runnerClause string) string {
		t.Helper()
		root := t.TempDir()
		writeTestFile(t, root, ".keroack/project.toml", "[project]\nschema = 1\nname = \"demo\"\n")
		writeTestFile(t, root, ".keroack/agents.md", "## Repository map\n")
		writeTestFile(t, root, "pyproject.toml", "[project]\nname = \"demo\"\nversion = \"0.1.0\"\n")
		writeTestFile(t, root, "uv.lock", "version = 1\n")
		writeTestFile(t, root, v.descriptor, v.payload(runnerClause))
		return root
	}

	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			var src source = pinnedWorktree{worktreeSource{infraRoot}, pin}
			if v.own {
				src = worktreeSource{infraRoot}
			}
			for _, tc := range validCases {
				t.Run("valid/"+tc.name, func(t *testing.T) {
					root := setupRoot(t, v, tc.runnerClause)
					marker, err := registry.ReadMarker(root)
					if err != nil {
						t.Fatalf("ReadMarker failed: %v", err)
					}
					catalog, err := managedCatalog(root, src, registry, marker, v.own)
					if err != nil {
						t.Fatalf("managedCatalog failed: %v", err)
					}
					var rendered string
					for _, file := range catalog {
						if file.path == v.workflow {
							rendered = string(file.data)
						}
					}
					if rendered == "" {
						t.Fatalf("managedCatalog did not render %s", v.workflow)
					}
					wantLine := "    runs-on: " + tc.wantRunner + "\n"
					if !strings.Contains(rendered, wantLine) {
						t.Errorf("%s missing %q:\n%s", v.workflow, wantLine, rendered)
					}
					if strings.Contains(rendered, "__ARC_RUNNER__") {
						t.Errorf("%s retained unresolved __ARC_RUNNER__:\n%s", v.workflow, rendered)
					}
				})
			}
			for _, tc := range invalidCases {
				t.Run("invalid/"+tc.name, func(t *testing.T) {
					root := setupRoot(t, v, tc.runnerClause)
					marker, err := registry.ReadMarker(root)
					if err != nil {
						t.Fatalf("ReadMarker failed: %v", err)
					}
					if _, err := managedCatalog(root, src, registry, marker, v.own); err == nil {
						t.Fatalf("managedCatalog unexpectedly accepted invalid runner %s in %s", tc.name, v.descriptor)
					}
				})
			}
		})
	}
}

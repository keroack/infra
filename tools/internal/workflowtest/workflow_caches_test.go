package workflowtest_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

type wfCacheActionStep struct {
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

func wfCacheImagesActionDir(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, ".github", "actions", "images")
}

func wfCachePrepareImages(t testing.TB, consumer, output string, env map[string]string) infratest.CmdResult {
	t.Helper()
	actionDir := wfCacheImagesActionDir(t)
	merged := infratest.MergeEnv(map[string]string{
		"ACT":                            "",
		"ACTION_REF":                     "",
		"KEROACK_LOCAL_IMAGE_REPOSITORY": "",
		"GITHUB_EVENT_NAME":              "push",
		"GITHUB_REF":                     "refs/heads/main",
		"GITHUB_ACTION_PATH":             actionDir,
		"GITHUB_OUTPUT":                  output,
	}, env)
	return infratest.TryBash(t, infratest.CmdOptions{Dir: consumer, Env: merged}, filepath.Join(actionDir, "prepare.sh"))
}

func wfCachePreparePolicy(t testing.TB, tmpDir string, env, files map[string]string) (infratest.CmdResult, string) {
	t.Helper()
	consumer := filepath.Join(tmpDir, "consumer")
	infratest.InitGitRepo(t, consumer, files)
	output := filepath.Join(tmpDir, "github-output.txt")
	return wfCachePrepareImages(t, consumer, output, env), output
}

func wfCacheImageDescriptor(t testing.TB, names ...string) string {
	t.Helper()
	images := make(map[string]any, len(names))
	for _, name := range names {
		images[name] = map[string]any{
			"repository":  "registry.invalid/team/" + name,
			"build_paths": []string{name},
		}
	}
	data, err := json.Marshal(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images":    images,
	})
	if err != nil {
		t.Fatalf("marshal image descriptor: %v", err)
	}
	return string(data)
}

func wfCacheReference(gitRef string) string {
	sum := sha256.Sum256([]byte("api:" + gitRef))
	return "registry.invalid/team/api:cache-v2-" + hex.EncodeToString(sum[:])
}

func TestImagesActionProvisionsOnlyForDockerAndLogsInNowhere(t *testing.T) {
	t.Parallel()
	actionPath := filepath.Join(wfCacheImagesActionDir(t), "action.yaml")
	source := infratest.ReadText(t, actionPath)

	var action struct {
		Runs struct {
			Steps []wfCacheActionStep `yaml:"steps"`
		} `yaml:"runs"`
	}
	if err := yaml.Unmarshal([]byte(source), &action); err != nil {
		t.Fatalf("unmarshal %s: %v", actionPath, err)
	}

	stepsByName := make(map[string]wfCacheActionStep, len(action.Runs.Steps))
	names := make([]string, 0, len(action.Runs.Steps))
	for _, step := range action.Runs.Steps {
		stepsByName[step.Name] = step
		names = append(names, step.Name)
	}

	checkIdx := slices.Index(names, "Check the pin and read the descriptor")
	provisionIdx := slices.Index(names, "Provision the image tools")
	if checkIdx < 0 || provisionIdx < 0 || !(checkIdx < provisionIdx) {
		t.Fatalf("expected 'Check the pin and read the descriptor' (%d) before 'Provision the image tools' (%d) in %v",
			checkIdx, provisionIdx, names)
	}

	// Docker, and so its tools, serve local CI alone; the estate's runners bring their own.
	const dockerCond = "steps.prepare.outputs.present == 'true' && steps.prepare.outputs.client == 'docker'"
	for _, name := range names[provisionIdx : len(names)-1] {
		if got := stepsByName[name].If; got != dockerCond {
			t.Fatalf("step %q if = %q, want %q", name, got, dockerCond)
		}
	}
	const buildCond = "steps.prepare.outputs.present == 'true' && steps.prepare.outputs.changed != 'false'"
	if got := stepsByName["Build the declared images"].If; got != buildCond {
		t.Fatalf("step 'Build the declared images' if = %q, want %q", got, buildCond)
	}
	wantEnv := map[string]string{"ELEVATION": "${{ inputs.elevation }}"}
	if !maps.Equal(stepsByName["Provision the image tools"].Env, wantEnv) {
		t.Fatalf("step 'Provision the image tools' env = %v, want %v",
			stepsByName["Provision the image tools"].Env, wantEnv)
	}

	capRe := regexp.MustCompile(`--capability\s+(\S+)`)
	matches := capRe.FindAllStringSubmatch(stepsByName["Provision the image tools"].Run, -1)
	caps := make([]string, 0, len(matches))
	for _, m := range matches {
		caps = append(caps, m[1])
	}
	wantCaps := []string{"bash", "docker", "git", "jq"}
	if !slices.Equal(caps, wantCaps) {
		t.Fatalf("capabilities = %v, want %v", caps, wantCaps)
	}

	// The action holds no registry credential, and no step logs in.
	secretRe := regexp.MustCompile(`(?i)login|password|secret`)
	if secretRe.MatchString(source) {
		t.Fatalf("images action.yaml must not mention login/password/secret")
	}
	for _, name := range names {
		if strings.Contains(strings.ToLower(name), "nerdctl") {
			t.Fatalf("unexpected nerdctl step %q", name)
		}
	}
}

func TestHeavyTheActionRunsOnlyAtTheGitlinkItIsPinnedTo(t *testing.T) {
	a40 := strings.Repeat("a", 40)
	b40 := strings.Repeat("b", 40)
	cases := []struct {
		name      string
		pinned    bool
		reference string
		gitlink   string // empty means expected success (Python None)
	}{
		{name: "another pin", pinned: true, reference: b40, gitlink: a40},
		{name: "its gitlink", pinned: true, reference: a40, gitlink: ""},
		{name: "a local action", pinned: true, reference: "", gitlink: ""},
		{name: "no gitlink", pinned: false, reference: a40, gitlink: "none"},
		// The ref as the workflow wrote it must be the gitlink itself, not a name that resolves to it.
		{name: "its short form", pinned: true, reference: strings.Repeat("a", 12), gitlink: a40},
		{name: "its upper case", pinned: true, reference: strings.Repeat("A", 40), gitlink: a40},
		{name: "a branch", pinned: true, reference: "main", gitlink: a40},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			consumer := filepath.Join(tmpDir, "consumer")
			infratest.InitGitRepo(t, consumer, map[string]string{
				".keroack/images.json": wfCacheImageDescriptor(t, "api"),
			})
			if tc.pinned {
				cacheinfo := "160000," + a40 + ",third_party/keroack/infra"
				// Recorded in the index alone: the gitlink's checkout is not the action's to read.
				infratest.Git(t, consumer, "update-index", "--add", "--cacheinfo", cacheinfo)
				infratest.Git(t, consumer, "commit", "-q", "-m", "pin Infra")
			}
			res := wfCachePrepareImages(t, consumer, filepath.Join(tmpDir, "output"), map[string]string{
				"ACTION_REF": tc.reference,
			})
			if tc.gitlink == "" {
				if res.ExitCode != 0 {
					t.Fatalf("exit = %d, want 0\nstderr:\n%s", res.ExitCode, res.Stderr)
				}
				return
			}
			if res.ExitCode != 1 {
				t.Fatalf("exit = %d, want 1\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			wantMsg := fmt.Sprintf(
				"error: the workflow pins Infra at %s, and this checkout's gitlink is %s: pin the action to the gitlink",
				tc.reference, tc.gitlink,
			)
			if !strings.Contains(res.Stderr, wantMsg) {
				t.Fatalf("stderr = %q, want substring %q", res.Stderr, wantMsg)
			}
		})
	}
}

func TestHeavyOutsideActTheActionExportsDeclaredImagesAndPublishesNothing(t *testing.T) {
	cases := []struct {
		name            string
		act             string
		images          []string
		targets         string
		client          string
		expectedTargets string
	}{
		{name: "remote-single", act: "", images: []string{"api"}, targets: "", client: "remote", expectedTargets: "api"},
		{name: "act-single", act: "true", images: []string{"api"}, targets: "", client: "docker", expectedTargets: "api"},
		{name: "remote-two", act: "", images: []string{"api", "worker"}, targets: "", client: "remote", expectedTargets: "api worker"},
		{name: "act-two", act: "true", images: []string{"api", "worker"}, targets: "", client: "docker", expectedTargets: "api worker"},
		{name: "remote-subset-two", act: "", images: []string{"core", "automation", "browser"}, targets: "core automation", client: "remote", expectedTargets: "automation core"},
		{name: "remote-subset-one", act: "", images: []string{"core", "automation", "browser"}, targets: "browser", client: "remote", expectedTargets: "browser"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			descriptor := map[string]string{
				".keroack/images.json": wfCacheImageDescriptor(t, tc.images...),
			}
			res, output := wfCachePreparePolicy(t, tmpDir, map[string]string{
				"ACT":     tc.act,
				"TARGETS": tc.targets,
			}, descriptor)
			if res.ExitCode != 0 {
				t.Fatalf("exit = %d, want 0\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			outputs := infratest.ParseGitHubFile(t, output)
			if got := outputs["client"]; got != tc.client {
				t.Fatalf("client = %q, want %q", got, tc.client)
			}
			if got := outputs["targets"]; got != tc.expectedTargets {
				t.Fatalf("targets = %q, want %q", got, tc.expectedTargets)
			}
			for _, forbidden := range []string{"policy", "publish", "host"} {
				if _, exists := outputs[forbidden]; exists {
					t.Fatalf("unexpected output key %q in %v", forbidden, outputs)
				}
			}
		})
	}
}

func TestHeavyPrepareRejectsInvalidTargetSelection(t *testing.T) {
	cases := []struct {
		name          string
		targets       string
		expectedError string
	}{
		{name: "unknown", targets: "missing", expectedError: "unknown image target: missing"},
		{name: "duplicate", targets: "api api", expectedError: "duplicate image target: api"},
		{name: "invalid", targets: "../escape", expectedError: "invalid image target: ../escape"},
		{name: "newline", targets: "api\nworker", expectedError: "targets cannot contain CR or LF"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			descriptor := map[string]string{
				".keroack/images.json": wfCacheImageDescriptor(t, "api", "worker"),
			}
			res, output := wfCachePreparePolicy(t, tmpDir, map[string]string{
				"ACT":     "",
				"TARGETS": tc.targets,
			}, descriptor)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for invalid targets %q", tc.targets)
			}
			if !strings.Contains(res.Stderr, tc.expectedError) {
				t.Fatalf("stderr = %q, want substring %q", res.Stderr, tc.expectedError)
			}
			if _, err := os.Stat(output); err == nil {
				outputs := infratest.ParseGitHubFile(t, output)
				if _, exists := outputs["present"]; exists {
					t.Fatalf("unexpected 'present' output on rejected target selection: %v", outputs)
				}
			}
		})
	}
}

func TestHeavyPrepareChecksDualPlatformRequirementAgainstSelectedTargets(t *testing.T) {
	cases := []struct {
		name     string
		act      string
		targets  string
		accepted bool
	}{
		{name: "act-single-subset", act: "true", targets: "browser", accepted: true},
		{name: "act-dual-subset", act: "true", targets: "core", accepted: false},
		{name: "act-all-with-dual", act: "true", targets: "", accepted: false},
		{name: "remote-all", act: "", targets: "", accepted: true},
		{name: "remote-mixed", act: "", targets: "core browser", accepted: true},
	}

	descriptorBytes, err := json.Marshal(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"core": map[string]any{
				"repository":  "registry.invalid/team/core",
				"build_paths": []string{"core"},
				"platforms":   []string{"linux/amd64", "linux/arm64"},
			},
			"browser": map[string]any{
				"repository":  "registry.invalid/team/browser",
				"build_paths": []string{"browser"},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal descriptor: %v", err)
	}
	descriptor := map[string]string{".keroack/images.json": string(descriptorBytes)}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			res, output := wfCachePreparePolicy(t, tmpDir, map[string]string{
				"ACT":     tc.act,
				"TARGETS": tc.targets,
			}, descriptor)
			if (res.ExitCode == 0) != tc.accepted {
				t.Fatalf("exit = %d, accepted = %v\nstderr:\n%s", res.ExitCode, tc.accepted, res.Stderr)
			}
			outputs := infratest.ParseGitHubFile(t, output)
			if !tc.accepted {
				if !strings.Contains(res.Stderr, "requires the remote OCI exporter") {
					t.Fatalf("stderr = %q, want substring %q", res.Stderr, "requires the remote OCI exporter")
				}
				if _, exists := outputs["present"]; exists {
					t.Fatalf("unexpected 'present' in outputs %v", outputs)
				}
				return
			}
			if got := outputs["present"]; got != "true" {
				t.Fatalf("outputs['present'] = %q, want true", got)
			}
		})
	}
}

func TestHeavyLocalImagePolicyRequiresTheNamespaceLocalCINames(t *testing.T) {
	cases := []struct {
		name       string
		act        string
		repository string
		accepted   bool
	}{
		{name: "act-empty-derives-namespace", act: "true", repository: "", accepted: true},
		{name: "act-64-hex-rejected", act: "true", repository: "keroack.invalid/act/" + strings.Repeat("a", 64), accepted: false},
		{name: "act-32-hex-accepted", act: "true", repository: "keroack.invalid/act/" + strings.Repeat("a", 32), accepted: true},
		{name: "act-wrong-prefix-rejected", act: "true", repository: "registry.invalid/team/" + strings.Repeat("a", 32), accepted: false},
		{name: "non-act-local-repo-rejected", act: "", repository: "keroack.invalid/act/" + strings.Repeat("a", 32), accepted: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			res, output := wfCachePreparePolicy(t, tmpDir, map[string]string{
				"ACT":                            tc.act,
				"KEROACK_LOCAL_IMAGE_REPOSITORY": tc.repository,
			}, nil)
			if (res.ExitCode == 0) != tc.accepted {
				t.Fatalf("exit = %d, accepted = %v\nstderr:\n%s", res.ExitCode, tc.accepted, res.Stderr)
			}
			if !tc.accepted {
				if _, err := os.Stat(output); !os.IsNotExist(err) {
					t.Fatalf("output file %s should not exist when rejected", output)
				}
				return
			}
			wantRepo := tc.repository
			if wantRepo == "" {
				// A bare act names none: the checkout's own namespace comes from its Git directory.
				gitDir := filepath.Join(tmpDir, "consumer", ".git")
				resolved, err := filepath.EvalSymlinks(gitDir)
				if err != nil {
					t.Fatalf("eval symlinks %s: %v", gitDir, err)
				}
				sum := sha256.Sum256([]byte("keroack-act-repository:" + resolved))
				wantRepo = "keroack.invalid/act/" + hex.EncodeToString(sum[:])[:32]
			}
			want := map[string]string{
				"client":     "docker",
				"repository": wantRepo,
				"present":    "false",
			}
			got := infratest.ParseGitHubFile(t, output)
			if !maps.Equal(got, want) {
				t.Fatalf("outputs = %v, want %v", got, want)
			}
		})
	}
}

func TestHeavyRegistryCachePolicyIsOwnedByTheSharedBuildCLI(t *testing.T) {
	toolchain := infratest.ReadJSON[struct {
		Buildx   string `json:"buildx"`
		Buildkit string `json:"buildkit"`
	}](t, infratest.RepoPath(t, "tools", "internal", "images", "toolchain.json"))

	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("jq is required: %v", err)
	}
	buildImages := infratest.RepoPath(t, "tools", "cmd", "images", "build.sh")

	cases := []struct {
		name    string
		gitRef  string
		publish string
	}{
		{name: "main-publish", gitRef: "refs/heads/main", publish: "true"},
		{name: "tag-publish", gitRef: "refs/tags/v1.2.3", publish: "true"},
		{name: "feature-nopublish", gitRef: "refs/heads/feature/example", publish: "false"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repository := filepath.Join(tmpDir, "consumer with spaces")
			imagesJSON, err := json.Marshal(map[string]any{
				"schema":    1,
				"bake_file": "docker-bake.json",
				"images": map[string]any{
					"api": map[string]any{
						"repository":  "registry.invalid/team/api",
						"build_paths": []string{"service"},
					},
				},
			})
			if err != nil {
				t.Fatalf("marshal images.json: %v", err)
			}
			bakeJSON, err := json.Marshal(map[string]any{
				"target": map[string]any{
					"api": map[string]any{"context": "service", "dockerfile": "Dockerfile"},
				},
			})
			if err != nil {
				t.Fatalf("marshal docker-bake.json: %v", err)
			}
			infratest.InitGitRepo(t, repository, map[string]string{
				".keroack/images.json": string(imagesJSON),
				"docker-bake.json":     string(bakeJSON),
				"service/Dockerfile":   "FROM scratch\nCOPY payload.txt /payload.txt\n",
				"service/payload.txt":  "fixture\n",
				"version.txt":          "v1.2.3\n",
			})

			binaries := filepath.Join(tmpDir, "fake tools")
			if err := os.MkdirAll(binaries, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", binaries, err)
			}
			fakeDockerScript := fmt.Sprintf(`#!/bin/bash
set -euo pipefail
JQ=%s
log="$CACHE_DOCKER_LOG"
state="$CACHE_DOCKER_STATE"
digest="sha256:$(printf 'a%%.0s' {1..64})"
args=("$@")
recipe_file=""

finish() {
  local code="${1:-0}"
  local argv_json='[]'
  if [[ ${#args[@]} -gt 0 ]]; then
    argv_json="$(printf '%%s\0' "${args[@]}" | "$JQ" -Rsc 'split("\u0000")[:-1]')"
  fi
  if [[ -n "$recipe_file" ]]; then
    "$JQ" -cn --argjson arguments "$argv_json" --slurpfile recipe "$recipe_file" \
      '{arguments: $arguments, recipe: $recipe[0]}' >> "$log"
  else
    "$JQ" -cn --argjson arguments "$argv_json" '{arguments: $arguments}' >> "$log"
  fi
  exit "$code"
}

if [[ ${#args[@]} -ge 2 && ${args[0]} == "buildx" && ${args[1]} == "version" ]]; then
  printf 'github.com/docker/buildx v%%s fixture\n' "$CACHE_BUILDX"
elif [[ ${#args[@]} -ge 2 && ${args[0]} == "buildx" && ${args[1]} == "bake" ]]; then
  file_path=""
  meta_path=""
  has_print=0
  for ((i = 0; i < ${#args[@]}; i++)); do
    case "${args[$i]}" in
      --file) file_path="${args[$((i + 1))]}" ;;
      --metadata-file) meta_path="${args[$((i + 1))]}" ;;
      --print) has_print=1 ;;
    esac
  done
  if [[ $has_print -eq 1 ]]; then
    "$JQ" -c '.' "$file_path"
  else
    recipe_file="$file_path"
    target_name="${args[$((${#args[@]} - 1))]}"
    "$JQ" -cn --arg name "$target_name" --arg d "$digest" '{($name): {"containerimage.digest": $d}}' > "$meta_path"
  fi
elif [[ ${#args[@]} -ge 3 && ${args[0]} == "buildx" && ${args[1]} == "imagetools" && ${args[2]} == "inspect" ]]; then
  has_raw=0
  has_format=0
  for arg in "${args[@]}"; do
    case "$arg" in
      --raw) has_raw=1 ;;
      --format) has_format=1 ;;
    esac
  done
  if [[ $has_raw -eq 1 ]]; then
    last="${args[$((${#args[@]} - 1))]}"
    printf 'ERROR: %%s: not found\n' "${last,,}" >&2
    finish 1
  fi
  if [[ $has_format -eq 1 ]]; then
    printf '%%s\n' "$digest"
  fi
elif [[ ${#args[@]} -ge 2 && ${args[0]} == "buildx" && ${args[1]} == "ls" ]]; then
  if [[ -f "$state" ]]; then
    "$JQ" -r '[.name, "docker-container", "1", (.name + "0"), .image, .owner] | join("|")' "$state"
  fi
elif [[ ${#args[@]} -ge 2 && ${args[0]} == "buildx" && ${args[1]} == "create" ]]; then
  bname=""
  bimage=""
  bowner=""
  for ((i = 0; i < ${#args[@]}; i++)); do
    if [[ ${args[$i]} == "--name" ]]; then
      bname="${args[$((i + 1))]}"
    elif [[ ${args[$i]} == "--driver-opt" ]]; then
      opt="${args[$((i + 1))]}"
      case "$opt" in
        image=*) bimage="${opt#image=}" ;;
        env.KEROACK_IMAGE_OWNER=*) bowner="${opt#env.KEROACK_IMAGE_OWNER=}" ;;
      esac
    fi
  done
  "$JQ" -cn --arg name "$bname" --arg image "$bimage" --arg owner "$bowner" \
    '{name: $name, image: $image, owner: $owner}' > "$state"
elif [[ ${#args[@]} -ge 2 && ${args[0]} == "container" && ${args[1]} == "inspect" ]]; then
  printf '%%s\n' "$CACHE_BUILDKIT"
elif [[ (${#args[@]} -ge 2 && ${args[0]} == "buildx" && ${args[1]} == "inspect") || ${args[0]:-} == "tag" || ${args[0]:-} == "push" ]]; then
  :
else
  printf 'unexpected docker operation: %%s\n' "${args[*]}" >&2
  finish 91
fi
finish 0
`, infratest.ShellQuote(jqPath))
			infratest.WriteStub(t, binaries, "docker", fakeDockerScript)

			dockerLog := filepath.Join(tmpDir, "docker.jsonl")
			res := infratest.RunBash(t, infratest.CmdOptions{
				Dir: filepath.Dir(repository),
				Env: map[string]string{
					"CACHE_BUILDX":       toolchain.Buildx,
					"CACHE_BUILDKIT":     toolchain.Buildkit,
					"CACHE_DOCKER_LOG":   dockerLog,
					"CACHE_DOCKER_STATE": filepath.Join(tmpDir, "builder.json"),
					"PATH":               binaries + string(os.PathListSeparator) + os.Getenv("PATH"),
				},
			}, buildImages,
				"build",
				"--repository-root", infratest.PosixPath(repository),
				"--git-ref", tc.gitRef,
				"--policy", "registry",
				"--publish", tc.publish,
			)
			if res.ExitCode != 0 {
				t.Fatalf("exit = %d, want 0\nstderr:\n%s", res.ExitCode, res.Stderr)
			}

			type dockerTarget struct {
				Platforms []string            `json:"platforms"`
				CacheFrom []map[string]string `json:"cache-from"`
				CacheTo   []map[string]string `json:"cache-to"`
			}
			type dockerCall struct {
				Arguments []string `json:"arguments"`
				Recipe    *struct {
					Target map[string]dockerTarget `json:"target"`
				} `json:"recipe"`
			}

			var execution *dockerTarget
			for line := range strings.SplitSeq(infratest.ReadText(t, dockerLog), "\n") {
				if line == "" {
					continue
				}
				var call dockerCall
				if err := json.Unmarshal([]byte(line), &call); err != nil {
					t.Fatalf("decode docker log %q: %v", line, err)
				}
				if call.Recipe != nil {
					target := call.Recipe.Target["api"]
					execution = &target
					break
				}
			}
			if execution == nil {
				t.Fatalf("no bake execution recipe recorded in %s", dockerLog)
			}
			if !slices.Equal(execution.Platforms, []string{"linux/amd64"}) {
				t.Fatalf("platforms = %v, want [linux/amd64]", execution.Platforms)
			}

			current := wfCacheReference(tc.gitRef)
			mainRef := wfCacheReference("refs/heads/main")
			wantRefs := map[string]bool{current: true, mainRef: true}
			gotRefs := map[string]bool{}
			for _, entry := range execution.CacheFrom {
				if entry["type"] != "registry" {
					t.Fatalf("cache-from entry type = %q, want registry: %v", entry["type"], entry)
				}
				gotRefs[entry["ref"]] = true
			}
			if !maps.Equal(gotRefs, wantRefs) {
				t.Fatalf("cache-from refs = %v, want %v", gotRefs, wantRefs)
			}
			if len(execution.CacheFrom) != len(wantRefs) {
				t.Fatalf("len(cache-from) = %d, want %d (no duplicates): %v",
					len(execution.CacheFrom), len(wantRefs), execution.CacheFrom)
			}

			if tc.publish == "true" {
				wantCacheTo := []map[string]string{{
					"type":              "registry",
					"ref":               current,
					"mode":              "max",
					"compression":       "zstd",
					"oci-mediatypes":    "true",
					"force-compression": "true",
				}}
				if len(execution.CacheTo) != 1 || !maps.Equal(execution.CacheTo[0], wantCacheTo[0]) {
					t.Fatalf("cache-to = %v, want %v", execution.CacheTo, wantCacheTo)
				}
			} else if len(execution.CacheTo) != 0 {
				t.Fatalf("cache-to = %v, want empty", execution.CacheTo)
			}
		})
	}
}

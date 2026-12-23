package workflowtest_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

var bakeActNeutralEnv = map[string]string{
	"ACT":                          "",
	"ACTION_REF":                   "",
	"BUILDKIT_HOST":                "",
	"DOCKER_AUTH_CONFIG":           "",
	"DOCKER_CONFIG":                "",
	"GITHUB_API_URL":               "",
	"GITHUB_BASE_SHA":              "",
	"GITHUB_BEFORE_SHA":            "",
	"GITHUB_EVENT_NAME":            "",
	"GITHUB_OUTPUT":                "",
	"GITHUB_REF":                   "",
	"GITHUB_REPOSITORY":            "keroack/example",
	"GITHUB_STEP_SUMMARY":          "",
	"GITHUB_TOKEN":                 "",
	"KEROACK_BUILDKIT_TLS_DIR":     "",
	"KEROACK_BUILDX_BINARY":        "",
	"KEROACK_CARGO_BUILD_JOBS":     "",
	"KEROACK_LAYER_CACHE_AUTHFILE": "",
	"KEROACK_LAYER_CACHE_CA":       "",
	"KEROACK_LAYER_CACHE_MODE":     "",
	"KEROACK_LAYER_CACHE_PROJECT":  "",
	"TARGETS":                      "",
}

type bakeActCall struct {
	Bin                string             `json:"bin"`
	Argv               []string           `json:"argv"`
	Cwd                string             `json:"cwd"`
	Env                map[string]*string `json:"env"`
	DockerConfigExists *bool              `json:"docker_config_exists,omitempty"`
	DockerConfigMode   string             `json:"docker_config_mode,omitempty"`
	DockerDirMode      string             `json:"docker_dir_mode,omitempty"`
}

func bakeActMakeRecordingStub(t testing.TB, dir, name, logPath string) string {
	t.Helper()
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("jq is required for bake recording stub: %v", err)
	}
	script := fmt.Sprintf(`#!/bin/bash
set -euo pipefail
JQ=%s
_env_val() {
  local k="$1"
  if [[ ${!k+x} == x ]]; then
    "$JQ" -Rn --arg v "${!k}" '$v'
  else
    printf 'null'
  fi
}
_mode_oct() {
  local p="$1" m
  if m="$(stat -c '%%a' "$p" 2>/dev/null)"; then
    printf '0o%%s' "$m"
  else
    printf '0o%%s' "$(stat -f '%%Lp' "$p")"
  fi
}
env_json="$("$JQ" -cn \
  --argjson BUILDKIT_HOST "$(_env_val BUILDKIT_HOST)" \
  --argjson BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP "$(_env_val BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP)" \
  --argjson BUILDX_BUILDER "$(_env_val BUILDX_BUILDER)" \
  --argjson BUILDX_CONFIG "$(_env_val BUILDX_CONFIG)" \
  --argjson DOCKER_AUTH_CONFIG "$(_env_val DOCKER_AUTH_CONFIG)" \
  --argjson DOCKER_CONFIG "$(_env_val DOCKER_CONFIG)" \
  --argjson GITHUB_TOKEN "$(_env_val GITHUB_TOKEN)" \
  --argjson KEROACK_LAYER_CACHE_AUTHFILE "$(_env_val KEROACK_LAYER_CACHE_AUTHFILE)" \
  --argjson SSL_CERT_FILE "$(_env_val SSL_CERT_FILE)" \
  '{
    BUILDKIT_HOST: $BUILDKIT_HOST,
    BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP: $BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP,
    BUILDX_BUILDER: $BUILDX_BUILDER,
    BUILDX_CONFIG: $BUILDX_CONFIG,
    DOCKER_AUTH_CONFIG: $DOCKER_AUTH_CONFIG,
    DOCKER_CONFIG: $DOCKER_CONFIG,
    GITHUB_TOKEN: $GITHUB_TOKEN,
    KEROACK_LAYER_CACHE_AUTHFILE: $KEROACK_LAYER_CACHE_AUTHFILE,
    SSL_CERT_FILE: $SSL_CERT_FILE
  }')"
extra='{}'
if [[ -n ${DOCKER_CONFIG:-} ]]; then
  cfg="$DOCKER_CONFIG/config.json"
  if [[ -f "$cfg" ]]; then
    extra="$("$JQ" -cn --arg cm "$(_mode_oct "$cfg")" --arg dm "$(_mode_oct "$DOCKER_CONFIG")" \
      '{docker_config_exists: true, docker_config_mode: $cm, docker_dir_mode: $dm}')"
  else
    extra='{"docker_config_exists":false}'
  fi
fi
argv_json='[]'
if [[ $# -gt 0 ]]; then
  argv_json="$(printf '%%s\0' "$@" | "$JQ" -Rsc 'split("\u0000")[:-1]')"
fi
"$JQ" -cn \
  --arg bin %s \
  --arg cwd "$PWD" \
  --argjson argv "$argv_json" \
  --argjson env "$env_json" \
  --argjson extra "$extra" \
  '({bin: $bin, argv: $argv, cwd: $cwd, env: $env} + $extra)' >> %s
for arg in "$@"; do
  # As the real one does with a folder outside the checkout.
  if [[ "$arg" == *.contexts.*=oci-layout://* ]]; then
    from="${arg#*oci-layout://}"
    [[ " $* " == *" --allow fs.read=${from%%%%@*} "* ]] || { echo 'ERROR: additional privileges requested' >&2; exit 1; }
  fi
  [[ "$arg" == *.output=type=oci,dest=* ]] || continue
  dest="${arg#*dest=}" dest="${dest%%%%,*}"
  printf '{"manifests":[{"digest":"sha256:new"}]}' > "$dest/index.json"
  [[ "${STUB_FAILS:-}" != export ]] || exit 1
done
[[ "$1" != bake || " $* " != *" ${STUB_FAILS:-none} "* ]] || exit 1
`, infratest.ShellQuote(jqPath), infratest.ShellQuote(name), infratest.ShellQuote(logPath))
	return infratest.WriteStub(t, dir, name, script)
}

func bakeActReadCalls(t testing.TB, logPath string) []bakeActCall {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read call log %s: %v", logPath, err)
	}
	var calls []bakeActCall
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "" {
			continue
		}
		var call bakeActCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatalf("decode call log line %q: %v", line, err)
		}
		calls = append(calls, call)
	}
	return calls
}

func bakeActMarshalJSON(t testing.TB, v any) string {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(data) + "\n"
}

func bakeActSampleCIRepo(t testing.TB, root string, withImages bool) string {
	t.Helper()
	files := map[string]string{
		".keroack/ci.json": bakeActMarshalJSON(t, map[string]any{
			"schema":    1,
			"bake_file": "docker-bake.json",
			"checks": map[string]any{
				"core-ci": map[string]any{
					"paths":        []string{"services/core", "contracts/**"},
					"cache_source": "core",
				},
				"gui-ci": map[string]any{
					"paths": []string{"clients/gui", "contracts/dart/**"},
				},
				"lint": map[string]any{
					"paths": []string{"**/*.sh", "scripts/*.py"},
				},
			},
		}),
		"docker-bake.json": bakeActMarshalJSON(t, map[string]any{
			"target": map[string]any{
				"core-ci": map[string]any{"context": ".", "dockerfile": "Dockerfile", "target": "ci"},
				"gui-ci":  map[string]any{"context": ".", "dockerfile": "Dockerfile", "target": "ci"},
				"lint":    map[string]any{"context": ".", "dockerfile": "Dockerfile", "target": "ci"},
			},
		}),
		"services/core/main.rs": "fn main() {}\n",
		"clients/gui/app.dart":  "void main() {}\n",
		"contracts/buf.yaml":    "version: v2\n",
		"docs/notes.md":         "notes\n",
	}
	if withImages {
		files[".keroack/images.json"] = bakeActMarshalJSON(t, map[string]any{
			"schema":    1,
			"bake_file": "docker-bake.json",
			"images": map[string]any{
				"core": map[string]any{
					"repository":  "registry.example.invalid:18443/app/core",
					"build_paths": []string{"services/core"},
				},
				"gui-ci": map[string]any{
					"repository":  "registry.example.invalid:18443/app/gui-ci",
					"build_paths": []string{"clients/gui"},
				},
			},
		})
	}
	return infratest.InitGitRepo(t, root, files)
}

func bakeActRun(t testing.TB, repo, tmpDir string, env map[string]string, check bool) (infratest.CmdResult, []bakeActCall, map[string]string) {
	t.Helper()
	stubDir := filepath.Join(tmpDir, "stubs")
	if err := os.MkdirAll(stubDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", stubDir, err)
	}
	logPath := filepath.Join(tmpDir, "calls.jsonl")
	_ = os.Remove(logPath)

	buildxStub := bakeActMakeRecordingStub(t, stubDir, "buildx", logPath)
	bakeActMakeRecordingStub(t, stubDir, "docker", logPath)

	outputFile := filepath.Join(tmpDir, "github_output")
	infratest.WriteText(t, outputFile, "")
	summaryFile := filepath.Join(tmpDir, "github_summary")
	infratest.WriteText(t, summaryFile, "")
	runnerTemp := filepath.Join(tmpDir, "runner_temp")
	if err := os.MkdirAll(runnerTemp, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", runnerTemp, err)
	}

	actionDir := infratest.RepoPath(t, ".github", "actions", "bake")
	scriptPath := filepath.Join(actionDir, "bake.sh")

	merged := infratest.MergeEnv(bakeActNeutralEnv, map[string]string{
		"GITHUB_ACTION_PATH":  actionDir,
		"GITHUB_OUTPUT":       outputFile,
		"GITHUB_STEP_SUMMARY": summaryFile,
		"GITHUB_WORKSPACE":    repo,
		"RUNNER_TEMP":         runnerTemp,
		"PATH":                stubDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, env)
	if merged["BUILDKIT_HOST"] != "" && merged["KEROACK_BUILDX_BINARY"] == "" {
		merged["KEROACK_BUILDX_BINARY"] = buildxStub
	}

	opts := infratest.CmdOptions{Dir: repo, Env: merged}
	var res infratest.CmdResult
	if check {
		res = infratest.RunBash(t, opts, scriptPath)
	} else {
		res = infratest.TryBash(t, opts, scriptPath)
	}

	outputs := map[string]string{}
	for line := range strings.SplitSeq(infratest.ReadText(t, outputFile), "\n") {
		if key, val, ok := strings.Cut(line, "="); ok {
			outputs[key] = val
		}
	}
	return res, bakeActReadCalls(t, logPath), outputs
}

func bakeActFileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: infratest.PosixPath(path)}).String()
}

func bakeActSHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestBakeActionManifestExposesLeanPublicContract(t *testing.T) {
	t.Parallel()
	actionPath := infratest.RepoPath(t, ".github", "actions", "bake", "action.yaml")
	source := infratest.ReadText(t, actionPath)

	var action struct {
		Inputs map[string]struct {
			Default *string `yaml:"default"`
		} `yaml:"inputs"`
		Outputs map[string]any `yaml:"outputs"`
		Runs    struct {
			Using string `yaml:"using"`
			Steps []struct {
				ID  string            `yaml:"id"`
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"runs"`
	}
	if err := yaml.Unmarshal([]byte(source), &action); err != nil {
		t.Fatalf("unmarshal %s: %v", actionPath, err)
	}

	if action.Runs.Using != "composite" {
		t.Fatalf("runs.using = %q, want composite", action.Runs.Using)
	}
	inputKeys := slices.Sorted(maps.Keys(action.Inputs))
	if !slices.Equal(inputKeys, []string{"targets"}) {
		t.Fatalf("inputs keys = %v, want [targets]", inputKeys)
	}
	if action.Inputs["targets"].Default == nil || *action.Inputs["targets"].Default != "" {
		t.Fatalf("inputs.targets.default = %v, want empty string", action.Inputs["targets"].Default)
	}
	outputKeys := slices.Sorted(maps.Keys(action.Outputs))
	if !slices.Equal(outputKeys, []string{"selected", "skipped"}) {
		t.Fatalf("outputs keys = %v, want [selected skipped]", outputKeys)
	}
	if strings.Contains(source, "secrets.") {
		t.Fatalf("bake action manifest must not reference secrets.")
	}
	if len(action.Runs.Steps) != 1 {
		t.Fatalf("len(runs.steps) = %d, want 1", len(action.Runs.Steps))
	}
	step := action.Runs.Steps[0]
	if step.ID != "bake" {
		t.Fatalf("step.id = %q, want bake", step.ID)
	}
	wantEnv := map[string]string{
		"ACTION_REF":        "${{ github.action_ref }}",
		"TARGETS":           "${{ inputs.targets }}",
		"GITHUB_BASE_SHA":   "${{ github.event.pull_request.base.sha }}",
		"GITHUB_BEFORE_SHA": "${{ github.event.before }}",
		"GITHUB_TOKEN":      "${{ github.token }}",
	}
	for k, want := range wantEnv {
		if got := step.Env[k]; got != want {
			t.Fatalf("step.env[%q] = %q, want %q", k, got, want)
		}
	}
}

func TestHeavyBakeRejectsInvalidCIDescriptor(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
	}{
		{
			name:    "unsupported-schema",
			payload: map[string]any{"schema": 2, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{"."}}}},
		},
		{
			name:    "empty-checks",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{}},
		},
		{
			name:    "empty-paths",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{}}}},
		},
		{
			name:    "parent-bake-file",
			payload: map[string]any{"schema": 1, "bake_file": "../escape.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{"."}}}},
		},
		{
			name:    "dot-bake-file",
			payload: map[string]any{"schema": 1, "bake_file": ".", "checks": map[string]any{"ci": map[string]any{"paths": []string{"."}}}},
		},
		{
			name:    "parent-path",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{"../a"}}}},
		},
		{
			name:    "absolute-path",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{"/abs"}}}},
		},
		{
			name:    "dotgit-path",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{".git/HEAD"}}}},
		},
		{
			name:    "unknown-check-field",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}, "unknown": true}}},
		},
		{
			name:    "invalid-cache-source",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}, "cache_source": "bad/name"}}},
		},
		{
			name:    "unknown-top-level-field",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "extra": 1, "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-empty",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-null",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": nil, "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-non-string",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": 42, "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-regional",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "keroack-yqb1-ci-small", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-small",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "ubuntu-24.04-small", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-arch",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "ubuntu-24.04-2c-3g-amd64", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-leading-zero",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "ubuntu-24.04-02c-3g", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-trailing-newline",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "ubuntu-24.04-2c-3g\n", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
		{
			name:    "runner-unescaped-dot",
			payload: map[string]any{"schema": 1, "bake_file": "docker-bake.json", "runner": "ubuntu-24x04-2c-3g", "checks": map[string]any{"ci": map[string]any{"paths": []string{"src"}}}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			infratest.WriteText(t, filepath.Join(repo, ".keroack", "ci.json"), bakeActMarshalJSON(t, tc.payload))

			res, calls, _ := bakeActRun(t, repo, tmpDir, map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch"}, false)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit code for invalid descriptor %s", tc.name)
			}
			if !strings.Contains(res.Stderr, "Invalid CI descriptor") {
				t.Fatalf("stderr = %q, want substring %q", res.Stderr, "Invalid CI descriptor")
			}
			if len(calls) != 0 {
				t.Fatalf("expected no buildx/docker calls, got %+v", calls)
			}
		})
	}
}

func TestHeavyBakeAcceptsValidHardwareRunnerInCIDescriptor(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	bakeActSampleCIRepo(t, repo, true)
	descPath := filepath.Join(repo, ".keroack", "ci.json")
	desc := infratest.ReadJSONMap(t, descPath)
	desc["runner"] = "ubuntu-24.04-4c-8g"
	infratest.WriteText(t, descPath, bakeActMarshalJSON(t, desc))

	res, calls, outputs := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"TARGETS":           "lint",
	}, false)
	if res.ExitCode != 0 {
		t.Fatalf("expected valid runner in ci.json to succeed, exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}
	if !maps.Equal(outputs, map[string]string{"selected": "lint", "skipped": "false"}) {
		t.Fatalf("outputs = %v, want selected=lint skipped=false", outputs)
	}
	if len(calls) != 1 {
		t.Fatalf("len(calls) = %d, want 1", len(calls))
	}
}

func TestHeavyBakePullRequestPathScopingAndZeroTargetSkip(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	base := bakeActSampleCIRepo(t, repo, true)

	// Docs-only change: 0 targets affected -> exit 0 cleanly without calling buildx.
	infratest.WriteText(t, filepath.Join(repo, "docs", "notes.md"), "updated\n")
	infratest.GitCommitAll(t, repo, "docs update")
	res, calls, outputs := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "pull_request",
		"GITHUB_BASE_SHA":   base,
	}, true)
	if res.ExitCode != 0 {
		t.Fatalf("exit = %d, want 0", res.ExitCode)
	}
	if len(calls) != 0 {
		t.Fatalf("calls = %+v, want empty", calls)
	}
	if !maps.Equal(outputs, map[string]string{"selected": "", "skipped": "true"}) {
		t.Fatalf("outputs = %v, want selected='' skipped='true'", outputs)
	}

	// Changing services/core selects only core-ci.
	infratest.WriteText(t, filepath.Join(repo, "services", "core", "main.rs"), "fn main() { println!(); }\n")
	infratest.GitCommitAll(t, repo, "core update")
	res, calls, outputs = bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "pull_request",
		"GITHUB_BASE_SHA":   base,
	}, true)
	if res.ExitCode != 0 {
		t.Fatalf("exit = %d, want 0", res.ExitCode)
	}
	if !maps.Equal(outputs, map[string]string{"selected": "core-ci", "skipped": "false"}) {
		t.Fatalf("outputs = %v, want selected='core-ci' skipped='false'", outputs)
	}
	if len(calls) != 1 {
		t.Fatalf("len(calls) = %d, want 1", len(calls))
	}
	if calls[0].Bin != "docker" {
		t.Fatalf("calls[0].Bin = %q, want docker", calls[0].Bin)
	}
	if len(calls[0].Argv) < 2 || !slices.Equal(calls[0].Argv[:2], []string{"buildx", "bake"}) {
		t.Fatalf("calls[0].Argv[:2] = %v, want [buildx bake]", calls[0].Argv)
	}
	for _, wantArg := range []string{"--set", "*.output=type=cacheonly", "--progress=plain"} {
		if !slices.Contains(calls[0].Argv, wantArg) {
			t.Fatalf("missing %q in argv %v", wantArg, calls[0].Argv)
		}
	}
	if got := calls[0].Argv[len(calls[0].Argv)-1]; got != "core-ci" {
		t.Fatalf("last arg = %q, want core-ci", got)
	}
}

func TestHeavyBakeControlFileChangesRunAllTargets(t *testing.T) {
	controlFiles := []string{
		".keroack/ci.json",
		"docker-bake.json",
		".github/workflows/quality.yaml",
	}
	for _, controlFile := range controlFiles {
		t.Run(controlFile, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			base := bakeActSampleCIRepo(t, repo, true)
			targetPath := filepath.Join(repo, filepath.FromSlash(controlFile))
			if strings.HasSuffix(controlFile, ".json") {
				infratest.WriteText(t, targetPath, infratest.ReadText(t, targetPath)+"\n")
			} else {
				infratest.WriteText(t, targetPath, "name: Quality\n")
			}
			infratest.GitCommitAll(t, repo, "touch "+controlFile)

			_, calls, outputs := bakeActRun(t, repo, tmpDir, map[string]string{
				"GITHUB_EVENT_NAME": "pull_request",
				"GITHUB_BASE_SHA":   base,
			}, true)
			wantOutputs := map[string]string{"selected": "core-ci gui-ci lint", "skipped": "false"}
			if !maps.Equal(outputs, wantOutputs) {
				t.Fatalf("outputs = %v, want %v", outputs, wantOutputs)
			}
			lastArgv := calls[len(calls)-1].Argv
			wantTargets := []string{"core-ci", "gui-ci", "lint"}
			if len(lastArgv) < 3 || !slices.Equal(lastArgv[len(lastArgv)-3:], wantTargets) {
				t.Fatalf("last 3 args = %v, want %v", lastArgv, wantTargets)
			}
		})
	}
}

// bakeActPushEnv is a push to main where GitHub, unless it answers status, knows passed as the last commit whose checks did.
func bakeActPushEnv(t *testing.T, passed string, status int) map[string]string {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks := r.URL.Query()
		if r.URL.Path != "/repos/keroack/example/actions/workflows/quality.yaml/runs" ||
			asks.Get("branch") != "main" || asks.Get("event") != "push" || asks.Get("status") != "success" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		runs := []map[string]any{}
		if passed != "" {
			runs = append(runs, map[string]any{"head_sha": passed})
		}
		_, _ = w.Write([]byte(bakeActMarshalJSON(t, map[string]any{"workflow_runs": runs})))
	}))
	t.Cleanup(github.Close)
	return map[string]string{
		"GITHUB_API_URL":    github.URL,
		"GITHUB_EVENT_NAME": "push",
		"GITHUB_REF":        "refs/heads/main",
		"GITHUB_TOKEN":      "fixture-token",
	}
}

// TestHeavyBakePushChecksAllSinceTheLastPassedCommit lands two commits, the first of which changed
// core-ci's files and the second lint's: what a failed or cancelled push changed is checked with the next.
func TestHeavyBakePushChecksAllSinceTheLastPassedCommit(t *testing.T) {
	const all = "core-ci gui-ci lint"
	for _, tc := range []struct {
		name   string
		passed func(first, second string) string
		status int
		env    map[string]string
		want   string
	}{
		{name: "the push before passed", passed: func(_, second string) string { return second }, want: "lint"},
		{name: "the push before did not pass", passed: func(first, _ string) string { return first }, want: "core-ci lint"},
		{name: "none passed", passed: func(_, _ string) string { return "" }, want: all},
		{name: "a commit this checkout lacks", passed: func(_, _ string) string { return strings.Repeat("a", 40) }, want: all},
		{name: "a commit main does not hold", passed: func(_, _ string) string { return "aside" }, want: all},
		{name: "another branch", passed: func(_, second string) string { return second }, env: map[string]string{"GITHUB_REF": "refs/heads/topic"}, want: all},
		{name: "GitHub fails", passed: func(_, second string) string { return second }, status: http.StatusForbidden, want: all},
		{name: "no token", passed: func(_, second string) string { return second }, env: map[string]string{"GITHUB_TOKEN": ""}, want: all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			first := bakeActSampleCIRepo(t, repo, true)
			infratest.WriteText(t, filepath.Join(repo, "services", "core", "lib.rs"), "\n")
			second := infratest.GitCommitAll(t, repo, "feat: change core")
			infratest.WriteText(t, filepath.Join(repo, "scripts", "check.py"), "print('ok')\n")
			infratest.GitCommitAll(t, repo, "feat: add script")
			passed := tc.passed(first, second)
			if passed == "aside" {
				passed = strings.TrimSpace(infratest.Git(t, repo, "commit-tree", "-p", second, "-m", "aside", "HEAD^{tree}").Stdout)
			}
			_, calls, outputs := bakeActRun(t, repo, tmpDir, infratest.MergeEnv(bakeActPushEnv(t, passed, tc.status), tc.env), true)
			if want := map[string]string{"selected": tc.want, "skipped": "false"}; !maps.Equal(outputs, want) {
				t.Fatalf("outputs = %v, want %v", outputs, want)
			}
			targets := strings.Fields(tc.want)
			if argv := calls[len(calls)-1].Argv; !slices.Equal(argv[len(argv)-len(targets):], targets) {
				t.Fatalf("built %v, want %v", argv, targets)
			}
		})
	}
}

// TestHeavyBakeSkipsACommitItsPullRequestAlreadyPassed lands one commit on main and lets GitHub's
// answers vary: only the exact commit a pull request into main passed on its own parent goes
// untested, and anything unclear runs the checks.
func TestHeavyBakeSkipsACommitItsPullRequestAlreadyPassed(t *testing.T) {
	const token = "fixture-token"
	type answers struct {
		older                       string
		passed, pulls, events, runs any
	}
	type object = map[string]any
	for _, tc := range []struct {
		name    string
		change  string
		commits int
		env     map[string]string
		answer  func(a *answers)
		status  int
		skipped bool
		unasked bool
	}{
		{name: "landed as its pull request passed it", skipped: true},
		{name: "GitHub refuses", status: http.StatusForbidden},
		{name: "GitHub fails", status: http.StatusInternalServerError},
		{name: "GitHub answers another shape", answer: func(a *answers) { a.pulls = object{"message": "moved"} }},
		{name: "no pull request", answer: func(a *answers) { a.pulls = []object{} }},
		{name: "only an older commit than the one before it passed", answer: func(a *answers) { a.passed = []object{{"head_sha": a.older}} }},
		{name: "a pull request into another branch", answer: func(a *answers) {
			a.pulls.([]object)[0]["base"].(object)["ref"] = "release"
		}},
		{name: "a second pull request of the same commit", answer: func(a *answers) {
			a.pulls = append(a.pulls.([]object), object{"number": 8})
		}},
		{name: "a pull request of a later commit", answer: func(a *answers) {
			a.pulls.([]object)[0]["head"].(object)["sha"] = strings.Repeat("a", 40)
		}},
		{name: "a pull request whose base is not the commit's parent", answer: func(a *answers) {
			a.pulls.([]object)[0]["base"].(object)["sha"] = strings.Repeat("a", 40)
		}},
		{name: "a pull request from a fork", answer: func(a *answers) {
			a.pulls.([]object)[0]["head"].(object)["repo"] = object{"full_name": "stranger/example"}
		}},
		{name: "a pull request moved to main after its checks", answer: func(a *answers) {
			a.events = []object{{"event": "base_ref_changed"}}
		}},
		{name: "more events than one page", answer: func(a *answers) {
			a.events = slices.Repeat([]object{{"event": "labeled"}}, 100)
		}},
		{name: "no run", answer: func(a *answers) { a.runs = object{"workflow_runs": []object{}} }},
		{name: "a failed run", answer: func(a *answers) {
			a.runs.(object)["workflow_runs"].([]object)[0]["conclusion"] = "failure"
		}},
		{name: "a passing run of a closed pull request beside its own failed one", answer: func(a *answers) {
			runs := a.runs.(object)
			own := maps.Clone(runs["workflow_runs"].([]object)[0])
			own["conclusion"] = "failure"
			runs["workflow_runs"], runs["total_count"] = append(runs["workflow_runs"].([]object), own), 2
		}},
		{name: "a push run", answer: func(a *answers) {
			a.runs.(object)["workflow_runs"].([]object)[0]["event"] = "push"
		}},
		{name: "a fork's run", answer: func(a *answers) {
			a.runs.(object)["workflow_runs"].([]object)[0]["head_repository"] = object{"full_name": "stranger/example"}
		}},
		{name: "a run of another commit", answer: func(a *answers) {
			a.runs.(object)["workflow_runs"].([]object)[0]["head_sha"] = strings.Repeat("a", 40)
		}},
		{name: "two commits at once", commits: 2, unasked: true},
		{name: "a lockfile", change: "services/core/Cargo.lock", unasked: true},
		{name: "a dependency manifest", change: "services/core/Cargo.toml", unasked: true},
		{name: "a build definition", change: "services/core/ci.Dockerfile", unasked: true},
		{name: "a build context", change: "services/core/ci.Dockerfile.dockerignore", unasked: true},
		{name: "the Bake file", change: "docker-bake.json", unasked: true},
		{name: "the check declarations", change: ".keroack/ci.json", unasked: true},
		{name: "a workflow", change: ".github/workflows/other.yaml", unasked: true},
		{name: "a lockfile in a folder Git quotes", change: "od\"d/Cargo.lock", unasked: true},
		{name: "what the bake action loads from Infra", change: "tools/internal/lib/lib.sh", unasked: true},
		{name: "a pull request's own checks", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, unasked: true},
		{name: "another branch", env: map[string]string{"GITHUB_REF": "refs/heads/topic"}, unasked: true},
		{name: "targets asked for", env: map[string]string{"TARGETS": "core-ci"}, unasked: true},
		{name: "local CI", env: map[string]string{"ACT": "true"}, unasked: true},
		{name: "no token", env: map[string]string{"GITHUB_TOKEN": ""}, unasked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			older := bakeActSampleCIRepo(t, repo, true)
			infratest.WriteText(t, filepath.Join(repo, "services", "core", "old.rs"), "\n")
			before := infratest.GitCommitAll(t, repo, "feat: the commit before")
			for range max(1, tc.commits) - 1 {
				infratest.WriteText(t, filepath.Join(repo, "docs", "notes.md"), "more\n")
				infratest.GitCommitAll(t, repo, "docs: more")
			}
			path := filepath.Join(repo, "services", "core", "main.rs")
			if tc.change != "" {
				path = filepath.Join(repo, filepath.FromSlash(tc.change))
			}
			var old string
			if _, err := os.Stat(path); err == nil {
				old = infratest.ReadText(t, path)
			}
			infratest.WriteText(t, path, old+"\n")
			infratest.WriteText(t, filepath.Join(repo, "services", "core", "lib.rs"), "\n")
			head := infratest.GitCommitAll(t, repo, "feat: change")

			a := answers{
				older:  older,
				passed: []object{{"head_sha": before}},
				pulls: []object{{
					"number": 7,
					"head":   object{"sha": head, "repo": object{"full_name": "keroack/example"}},
					"base":   object{"sha": before, "ref": "main"},
				}},
				events: []object{{"event": "merged"}, {"event": "closed"}},
				runs: object{"total_count": 1, "workflow_runs": []object{{
					"head_sha": head, "event": "pull_request", "conclusion": "success",
					"head_repository": object{"full_name": "keroack/example"}, "html_url": "https://github.example.invalid/runs/1",
				}}},
			}
			if tc.answer != nil {
				tc.answer(&a)
			}
			asked := 0
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("event") == "push" && tc.status == 0 {
					_, _ = w.Write([]byte(bakeActMarshalJSON(t, object{"workflow_runs": a.passed})))
					return
				}
				asked++
				body, known := map[string]any{
					"/repos/keroack/example/commits/" + head + "/pulls":          a.pulls,
					"/repos/keroack/example/issues/7/events":                     a.events,
					"/repos/keroack/example/actions/workflows/quality.yaml/runs": a.runs,
				}[r.URL.Path]
				switch {
				case r.Header.Get("Authorization") != "Bearer "+token:
					w.WriteHeader(http.StatusUnauthorized)
				case tc.status != 0:
					w.WriteHeader(tc.status)
				case !known:
					w.WriteHeader(http.StatusNotFound)
				default:
					_, _ = w.Write([]byte(bakeActMarshalJSON(t, body)))
				}
			}))
			t.Cleanup(github.Close)

			res, calls, outputs := bakeActRun(t, repo, tmpDir, infratest.MergeEnv(map[string]string{
				"GITHUB_API_URL":    github.URL,
				"GITHUB_BASE_SHA":   before,
				"GITHUB_BEFORE_SHA": before,
				"GITHUB_EVENT_NAME": "push",
				"GITHUB_REF":        "refs/heads/main",
				"GITHUB_TOKEN":      token,
			}, tc.env), true)

			if skipped := outputs["skipped"] == "true"; skipped != tc.skipped || (len(calls) == 0) != tc.skipped {
				t.Fatalf("outputs = %v after %d builds, want skipped %v\n%s", outputs, len(calls), tc.skipped, res.Stderr)
			}
			if tc.unasked && asked != 0 {
				t.Errorf("asked GitHub %d times, want none", asked)
			}
			if tc.skipped && !strings.Contains(res.Stderr, "#7") {
				t.Errorf("stderr %q does not name the pull request", res.Stderr)
			}
			for _, call := range calls {
				if call.Env["GITHUB_TOKEN"] != nil && *call.Env["GITHUB_TOKEN"] != "" {
					t.Errorf("%s holds the job's token", call.Bin)
				}
			}
		})
	}
}

func TestHeavyBakeWorkflowDispatchHandlesEmptyAndExplicitTargets(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	bakeActSampleCIRepo(t, repo, true)

	_, calls, outputs := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
	}, true)
	wantAll := map[string]string{"selected": "core-ci gui-ci lint", "skipped": "false"}
	if !maps.Equal(outputs, wantAll) {
		t.Fatalf("outputs = %v, want %v", outputs, wantAll)
	}
	lastArgv := calls[len(calls)-1].Argv
	if len(lastArgv) < 3 || !slices.Equal(lastArgv[len(lastArgv)-3:], []string{"core-ci", "gui-ci", "lint"}) {
		t.Fatalf("last 3 args = %v, want [core-ci gui-ci lint]", lastArgv)
	}

	_, calls, outputs = bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"TARGETS":           "lint core-ci",
	}, true)
	wantExplicit := map[string]string{"selected": "core-ci lint", "skipped": "false"}
	if !maps.Equal(outputs, wantExplicit) {
		t.Fatalf("outputs = %v, want %v", outputs, wantExplicit)
	}
	lastArgv = calls[len(calls)-1].Argv
	if len(lastArgv) < 2 || !slices.Equal(lastArgv[len(lastArgv)-2:], []string{"core-ci", "lint"}) {
		t.Fatalf("last 2 args = %v, want [core-ci lint]", lastArgv)
	}

	bad, calls, _ := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"TARGETS":           "unknown",
	}, false)
	if bad.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unknown target")
	}
	if len(calls) != 0 {
		t.Fatalf("calls = %+v, want empty", calls)
	}
}

func TestHeavyBakeSupportsThreePolymorphicBackends(t *testing.T) {
	backends := []string{"remote-mtls", "remote-loopback", "local"}
	for _, backend := range backends {
		t.Run(backend, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			env := map[string]string{
				"GITHUB_EVENT_NAME": "workflow_dispatch",
				"TARGETS":           "core-ci",
			}
			tlsDir := filepath.Join(tmpDir, "tls")
			switch backend {
			case "remote-mtls":
				for _, name := range []string{"ca.crt", "tls.crt", "tls.key"} {
					infratest.WriteText(t, filepath.Join(tlsDir, name), "dummy\n")
				}
				env["BUILDKIT_HOST"] = "tcp://buildkit.example.invalid:1234"
				env["KEROACK_BUILDKIT_TLS_DIR"] = tlsDir
			case "remote-loopback":
				env["BUILDKIT_HOST"] = "tcp://127.0.0.1:1234"
			case "local":
			}

			_, calls, outputs := bakeActRun(t, repo, tmpDir, env, true)
			if !maps.Equal(outputs, map[string]string{"selected": "core-ci", "skipped": "false"}) {
				t.Fatalf("outputs = %v, want selected='core-ci' skipped='false'", outputs)
			}
			if backend == "local" {
				if len(calls) != 1 {
					t.Fatalf("len(calls) = %d, want 1", len(calls))
				}
				if calls[0].Bin != "docker" {
					t.Fatalf("calls[0].Bin = %q, want docker", calls[0].Bin)
				}
				if len(calls[0].Argv) < 2 || !slices.Equal(calls[0].Argv[:2], []string{"buildx", "bake"}) {
					t.Fatalf("calls[0].Argv[:2] = %v, want [buildx bake]", calls[0].Argv)
				}
				if slices.Contains(calls[0].Argv, "--builder") {
					t.Fatalf("local backend should not pass --builder: %v", calls[0].Argv)
				}
				return
			}

			if len(calls) != 2 {
				t.Fatalf("len(calls) = %d, want 2: %+v", len(calls), calls)
			}
			createCall, bakeCall := calls[0], calls[1]
			if createCall.Bin != "buildx" {
				t.Fatalf("createCall.Bin = %q, want buildx", createCall.Bin)
			}
			wantCreatePrefix := []string{"create", "--name", "keroack-bake", "--driver", "remote"}
			if len(createCall.Argv) < 5 || !slices.Equal(createCall.Argv[:5], wantCreatePrefix) {
				t.Fatalf("createCall.Argv[:5] = %v, want %v", createCall.Argv, wantCreatePrefix)
			}
			if createCall.Argv[len(createCall.Argv)-1] != env["BUILDKIT_HOST"] {
				t.Fatalf("createCall last arg = %q, want %q", createCall.Argv[len(createCall.Argv)-1], env["BUILDKIT_HOST"])
			}
			if createCall.Env["BUILDX_CONFIG"] == nil {
				t.Fatalf("createCall BUILDX_CONFIG must be set")
			}
			if createCall.Env["BUILDKIT_HOST"] != nil {
				t.Fatalf("createCall BUILDKIT_HOST = %q, want unset", *createCall.Env["BUILDKIT_HOST"])
			}
			if backend == "remote-mtls" {
				for _, wantOpt := range []string{
					"cacert=" + filepath.Join(tlsDir, "ca.crt"),
					"cert=" + filepath.Join(tlsDir, "tls.crt"),
					"key=" + filepath.Join(tlsDir, "tls.key"),
				} {
					if !slices.Contains(createCall.Argv, wantOpt) {
						t.Fatalf("missing %q in createCall argv %v", wantOpt, createCall.Argv)
					}
				}
			} else if slices.Contains(createCall.Argv, "--driver-opt") {
				t.Fatalf("remote-loopback should not pass --driver-opt: %v", createCall.Argv)
			}
			if bakeCall.Bin != "buildx" {
				t.Fatalf("bakeCall.Bin = %q, want buildx", bakeCall.Bin)
			}
			wantBakePrefix := []string{"bake", "--builder", "keroack-bake"}
			if len(bakeCall.Argv) < 3 || !slices.Equal(bakeCall.Argv[:3], wantBakePrefix) {
				t.Fatalf("bakeCall.Argv[:3] = %v, want %v", bakeCall.Argv, wantBakePrefix)
			}
			if bakeCall.Env["BUILDX_CONFIG"] == nil || *bakeCall.Env["BUILDX_CONFIG"] != *createCall.Env["BUILDX_CONFIG"] {
				t.Fatalf("bakeCall BUILDX_CONFIG = %v, want %q", bakeCall.Env["BUILDX_CONFIG"], *createCall.Env["BUILDX_CONFIG"])
			}
			// Temp BUILDX_CONFIG cleaned up after run.
			if _, err := os.Stat(*createCall.Env["BUILDX_CONFIG"]); !os.IsNotExist(err) {
				t.Fatalf("temp BUILDX_CONFIG %q was not cleaned up", *createCall.Env["BUILDX_CONFIG"])
			}
		})
	}
}

func TestHeavyBakeWiresReadonlyHarborCacheFromAndCargoBuildJobs(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	bakeActSampleCIRepo(t, repo, true)
	authfile := filepath.Join(tmpDir, "auth.json")
	infratest.WriteFile(t, authfile, []byte("{\"auths\":{}}\n"), 0o600)
	if err := os.Chmod(authfile, 0o600); err != nil {
		t.Fatalf("chmod authfile: %v", err)
	}
	caFile := filepath.Join(tmpDir, "ca.crt")
	infratest.WriteText(t, caFile, "ca\n")

	_, calls, outputs := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME":            "workflow_dispatch",
		"GITHUB_REPOSITORY":            "Keroack/Example-Repo",
		"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
		"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/cache",
		"KEROACK_LAYER_CACHE_AUTHFILE": authfile,
		"KEROACK_LAYER_CACHE_CA":       caFile,
		"KEROACK_CARGO_BUILD_JOBS":     "2",
	}, true)
	wantOutputs := map[string]string{"selected": "core-ci gui-ci lint", "skipped": "false"}
	if !maps.Equal(outputs, wantOutputs) {
		t.Fatalf("outputs = %v, want %v", outputs, wantOutputs)
	}
	bakeCall := calls[len(calls)-1]
	argv := bakeCall.Argv

	coreCIHash := bakeActSHA256Hex("core-ci:refs/heads/main")
	coreHash := bakeActSHA256Hex("core:refs/heads/main")
	guiHash := bakeActSHA256Hex("gui-ci:refs/heads/main")
	lintHash := bakeActSHA256Hex("lint:refs/heads/main")
	expectedCoreCICache := "core-ci.cache-from=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/ci/core-ci:cache-v2-" + coreCIHash
	expectedCoreCache := "core-ci.cache-from=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/core:cache-v2-" + coreHash
	expectedGuiCICache := "gui-ci.cache-from=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/ci/gui-ci:cache-v2-" + guiHash
	expectedGuiCache := "gui-ci.cache-from=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/gui-ci:cache-v2-" + guiHash
	expectedLintCICache := "lint.cache-from=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/ci/lint:cache-v2-" + lintHash

	for _, wantCache := range []string{
		expectedCoreCICache,
		expectedCoreCache,
		expectedGuiCICache,
		expectedGuiCache,
		expectedLintCICache,
	} {
		if !slices.Contains(argv, wantCache) {
			t.Fatalf("missing %q in argv %v", wantCache, argv)
		}
	}
	if slices.Index(argv, expectedCoreCICache) > slices.Index(argv, expectedCoreCache) {
		t.Fatalf("expected CI check cache-from before release cache_source fallback in argv %v", argv)
	}
	// Read-only checks must neutralize any cache-to from docker-bake.json and never export cache-to.
	var cacheToArgs []string
	for _, arg := range argv {
		if strings.Contains(arg, "cache-to") {
			cacheToArgs = append(cacheToArgs, arg)
		}
	}
	if !slices.Equal(cacheToArgs, []string{"*.cache-to="}) {
		t.Fatalf("cache-to args = %v, want [*.cache-to=]", cacheToArgs)
	}
	for _, wantJob := range []string{
		"core-ci.args.CARGO_BUILD_JOBS=2",
		"gui-ci.args.CARGO_BUILD_JOBS=2",
		"lint.args.CARGO_BUILD_JOBS=2",
	} {
		if !slices.Contains(argv, wantJob) {
			t.Fatalf("missing %q in argv %v", wantJob, argv)
		}
	}
	if bakeCall.Env["SSL_CERT_FILE"] == nil || *bakeCall.Env["SSL_CERT_FILE"] != caFile {
		t.Fatalf("SSL_CERT_FILE = %v, want %q", bakeCall.Env["SSL_CERT_FILE"], caFile)
	}
	if bakeCall.Env["DOCKER_AUTH_CONFIG"] != nil {
		t.Fatalf("DOCKER_AUTH_CONFIG = %q, want unset", *bakeCall.Env["DOCKER_AUTH_CONFIG"])
	}
	if bakeCall.Env["KEROACK_LAYER_CACHE_AUTHFILE"] != nil {
		t.Fatalf("KEROACK_LAYER_CACHE_AUTHFILE = %q, want unset", *bakeCall.Env["KEROACK_LAYER_CACHE_AUTHFILE"])
	}
	if bakeCall.DockerConfigExists == nil || !*bakeCall.DockerConfigExists {
		t.Fatalf("docker_config_exists = %v, want true", bakeCall.DockerConfigExists)
	}
	if bakeCall.DockerConfigMode != "0o600" {
		t.Fatalf("docker_config_mode = %q, want 0o600", bakeCall.DockerConfigMode)
	}
	if bakeCall.DockerDirMode != "0o700" {
		t.Fatalf("docker_dir_mode = %q, want 0o700", bakeCall.DockerDirMode)
	}
	if bakeCall.Env["DOCKER_CONFIG"] == nil {
		t.Fatalf("DOCKER_CONFIG must be set during bake call")
	}
	if _, err := os.Stat(*bakeCall.Env["DOCKER_CONFIG"]); !os.IsNotExist(err) {
		t.Fatalf("temp DOCKER_CONFIG %q was not cleaned up", *bakeCall.Env["DOCKER_CONFIG"])
	}

	// Explicit KEROACK_LAYER_CACHE_MODE=ro on pull_request keeps cache-to strictly empty
	// while still importing CI check caches and skipping non-OCI check target names.
	descPath := filepath.Join(repo, ".keroack", "ci.json")
	desc := infratest.ReadJSONMap(t, descPath)
	checks := desc["checks"].(map[string]any)
	checks["MyCheck"] = map[string]any{"paths": []string{"docs"}}
	infratest.WriteText(t, descPath, bakeActMarshalJSON(t, desc))
	prRes, prCalls, _ := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME":            "pull_request",
		"GITHUB_REF":                   "refs/pull/14/merge",
		"GITHUB_REPOSITORY":            "Keroack/Example-Repo",
		"TARGETS":                      "core-ci MyCheck",
		"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
		"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/cache",
		"KEROACK_LAYER_CACHE_AUTHFILE": authfile,
		"KEROACK_LAYER_CACHE_CA":       caFile,
		"KEROACK_LAYER_CACHE_MODE":     "ro",
	}, true)
	if prRes.ExitCode != 0 {
		t.Fatalf("pull_request ro exit = %d, stderr = %s", prRes.ExitCode, prRes.Stderr)
	}
	prArgv := prCalls[len(prCalls)-1].Argv
	if !slices.Contains(prArgv, expectedCoreCICache) || !slices.Contains(prArgv, expectedCoreCache) {
		t.Fatalf("pull_request missing CI/release cache-from in argv %v", prArgv)
	}
	for _, arg := range prArgv {
		if strings.Contains(arg, "MyCheck.cache-") {
			t.Fatalf("unexpected cache arg for non-OCI target name: %q in argv %v", arg, prArgv)
		}
	}
	var prCacheTo []string
	for _, arg := range prArgv {
		if strings.Contains(arg, "cache-to") {
			prCacheTo = append(prCacheTo, arg)
		}
	}
	if !slices.Equal(prCacheTo, []string{"*.cache-to="}) {
		t.Fatalf("pull_request cache-to args = %v, want [*.cache-to=]", prCacheTo)
	}
}

func TestHeavyBakeExportsMainCILayerCacheWhenModeIsRW(t *testing.T) {
	for _, tc := range []struct {
		name    string
		event   string
		backend string
	}{
		{name: "push-remote-mtls", event: "push", backend: "remote-mtls"},
		{name: "dispatch-remote-loopback", event: "workflow_dispatch", backend: "remote-loopback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			authfile := filepath.Join(tmpDir, "auth.json")
			infratest.WriteFile(t, authfile, []byte("{\"auths\":{}}\n"), 0o600)
			caFile := filepath.Join(tmpDir, "ca.crt")
			infratest.WriteText(t, caFile, "ca\n")

			env := map[string]string{
				"GITHUB_EVENT_NAME":            tc.event,
				"GITHUB_REF":                   "refs/heads/main",
				"GITHUB_REPOSITORY":            "Keroack/Example-Repo",
				"TARGETS":                      "core-ci gui-ci lint",
				"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/cache",
				"KEROACK_LAYER_CACHE_AUTHFILE": authfile,
				"KEROACK_LAYER_CACHE_CA":       caFile,
				"KEROACK_LAYER_CACHE_MODE":     "rw",
			}
			if tc.backend == "remote-mtls" {
				tlsDir := filepath.Join(tmpDir, "tls")
				for _, name := range []string{"ca.crt", "tls.crt", "tls.key"} {
					infratest.WriteText(t, filepath.Join(tlsDir, name), "dummy\n")
				}
				env["BUILDKIT_HOST"] = "tcp://buildkit.example.invalid:1234"
				env["KEROACK_BUILDKIT_TLS_DIR"] = tlsDir
			} else {
				env["BUILDKIT_HOST"] = "tcp://127.0.0.1:1234"
			}

			_, calls, outputs := bakeActRun(t, repo, tmpDir, env, true)
			if !maps.Equal(outputs, map[string]string{"selected": "core-ci gui-ci lint", "skipped": "false"}) {
				t.Fatalf("outputs = %v", outputs)
			}
			argv := calls[len(calls)-1].Argv

			var cacheToArgs []string
			for _, arg := range argv {
				if strings.Contains(arg, "cache-to") {
					cacheToArgs = append(cacheToArgs, arg)
				}
			}
			wantCacheTo := []string{
				"*.cache-to=",
				"core-ci.cache-to=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/ci/core-ci:cache-v2-" +
					bakeActSHA256Hex("core-ci:refs/heads/main") +
					",mode=max,compression=zstd,oci-mediatypes=true,force-compression=true,ignore-error=true",
				"gui-ci.cache-to=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/ci/gui-ci:cache-v2-" +
					bakeActSHA256Hex("gui-ci:refs/heads/main") +
					",mode=max,compression=zstd,oci-mediatypes=true,force-compression=true,ignore-error=true",
				"lint.cache-to=type=registry,ref=registry.example.invalid:18443/cache/keroack/example-repo/ci/lint:cache-v2-" +
					bakeActSHA256Hex("lint:refs/heads/main") +
					",mode=max,compression=zstd,oci-mediatypes=true,force-compression=true,ignore-error=true",
			}
			if !slices.Equal(cacheToArgs, wantCacheTo) {
				t.Fatalf("cache-to args =\n%v\nwant:\n%v", cacheToArgs, wantCacheTo)
			}
			// Release image cache namespace (/gui-ci) must never be a cache-to destination.
			for _, arg := range cacheToArgs {
				if strings.Contains(arg, "/example-repo/gui-ci:") || strings.Contains(arg, "/example-repo/core:") {
					t.Fatalf("CI check cache-to collided with release image cache namespace: %q", arg)
				}
			}
		})
	}
}

// bakeActKeep writes what a run kept, as Buildx writes an image folder, and returns its layer's file and its digest.
func bakeActKeep(t *testing.T, folder string) (layer, digest string) {
	t.Helper()
	blob := func(content string) (string, string) {
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		file := filepath.Join(folder, "blobs", "sha256", sum)
		infratest.WriteText(t, file, content)
		return file, "sha256:" + sum
	}
	layer, files := blob("compiled by " + filepath.Base(folder))
	_, config := blob("{}")
	_, manifest := blob(`{"config":{"digest":"` + config + `"},"layers":[{"digest":"` + files + `"}]}`)
	infratest.WriteText(t, filepath.Join(folder, "index.json"), `{"manifests":[{"digest":"`+manifest+`"}]}`)
	return layer, manifest
}

func TestHeavyBakeStartsChecksFromTheFilesMainCompiled(t *testing.T) {
	const start = "core-ci.contexts.compiled=oci-layout://"
	remove := func(t *testing.T, file string) {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	index := func(layer string) string { return filepath.Join(filepath.Dir(layer), "..", "..", "index.json") }
	for _, tc := range []struct {
		name, event, mode, fails string
		kept                     []string
		damage                   func(t *testing.T, layer string)
		start                    string
		wantRuns                 int
		wantKept                 []string
		wantFailure              bool
	}{
		{name: "a pull request reads the newest and writes nothing", event: "pull_request", mode: "ro", kept: []string{"1000000001", "1000000002"},
			start: "1000000002", wantRuns: 1, wantKept: []string{"1000000001", "1000000002"}},
		{name: "a pull request compiles by itself before main left any", event: "pull_request", mode: "ro", wantRuns: 1},
		{name: "main starts from the newest and leaves its own beside it", event: "push", mode: "rw", kept: []string{"1000000001", "1000000002"},
			start: "1000000002", wantRuns: 3, wantKept: []string{"1000000002", "new"}},
		{name: "a dispatched check compiles everything again", event: "workflow_dispatch", mode: "rw", kept: []string{"1000000001"},
			wantRuns: 3, wantKept: []string{"1000000001", "new"}},
		{name: "a failed check leaves nothing", event: "push", mode: "rw", fails: "bake", kept: []string{"1000000001"},
			start: "1000000001", wantRuns: 1, wantKept: []string{"1000000001"}, wantFailure: true},
		{name: "a check passes when its files cannot be kept", event: "push", mode: "rw", fails: "export", kept: []string{"1000000001"},
			start: "1000000001", wantRuns: 3, wantKept: []string{"1000000001"}},
		{name: "a missing index", event: "pull_request", mode: "ro", kept: []string{"1000000001"}, wantRuns: 1, wantKept: []string{"1000000001"},
			damage: func(t *testing.T, layer string) { remove(t, index(layer)) }},
		{name: "an empty index", event: "pull_request", mode: "ro", kept: []string{"1000000001"}, wantRuns: 1, wantKept: []string{"1000000001"},
			damage: func(t *testing.T, layer string) { infratest.WriteText(t, index(layer), "") }},
		{name: "an index of nothing", event: "pull_request", mode: "ro", kept: []string{"1000000001"}, wantRuns: 1, wantKept: []string{"1000000001"},
			damage: func(t *testing.T, layer string) { infratest.WriteText(t, index(layer), "{}") }},
		{name: "a missing layer", event: "pull_request", mode: "ro", kept: []string{"1000000001"}, wantRuns: 1, wantKept: []string{"1000000001"},
			damage: remove},
		{name: "a changed layer", event: "pull_request", mode: "ro", kept: []string{"1000000001"}, wantRuns: 1, wantKept: []string{"1000000001"},
			damage: func(t *testing.T, layer string) { infratest.WriteText(t, layer, "") }},
		{name: "main leaves good files after damaged ones", event: "push", mode: "rw", kept: []string{"1000000001"}, wantRuns: 3,
			wantKept: []string{"1000000001", "new"}, damage: remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			descriptor := filepath.Join(repo, ".keroack", "ci.json")
			infratest.WriteText(t, descriptor, strings.Replace(infratest.ReadText(t, descriptor), `"cache_source"`, `"compiled": true, "cache_source"`, 1))
			authfile, caFile := filepath.Join(tmpDir, "auth.json"), filepath.Join(tmpDir, "ca.crt")
			infratest.WriteFile(t, authfile, []byte("{\"auths\":{}}\n"), 0o600)
			infratest.WriteText(t, caFile, "ca\n")
			compiled := filepath.Join(tmpDir, "compiled")
			kept := filepath.Join(compiled, "keroack", "example-repo", "core-ci")
			var want []string
			for _, run := range tc.kept {
				layer, digest := bakeActKeep(t, filepath.Join(kept, run))
				if run == tc.start {
					want = []string{run + "@" + digest}
				}
				if tc.damage != nil {
					tc.damage(t, layer)
				}
			}

			res, calls, _ := bakeActRun(t, repo, tmpDir, map[string]string{
				"GITHUB_EVENT_NAME":            tc.event,
				"GITHUB_REF":                   "refs/heads/main",
				"GITHUB_REPOSITORY":            "Keroack/Example-Repo",
				"TARGETS":                      "core-ci lint",
				"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/cache",
				"KEROACK_LAYER_CACHE_AUTHFILE": authfile,
				"KEROACK_LAYER_CACHE_CA":       caFile,
				"KEROACK_LAYER_CACHE_MODE":     tc.mode,
				"KEROACK_COMPILED_DIR":         compiled,
				"STUB_FAILS":                   tc.fails,
			}, false)
			if failed := res.ExitCode != 0; failed != tc.wantFailure {
				t.Fatalf("exit %d: %s", res.ExitCode, res.Stderr)
			}

			var runs [][]string
			for _, call := range calls {
				if call.Argv[0] == "bake" {
					runs = append(runs, call.Argv)
				}
			}
			if len(runs) != tc.wantRuns {
				t.Fatalf("%d bake runs, want %d: %v", len(runs), tc.wantRuns, runs)
			}
			for i, argv := range runs {
				var starts []string
				for _, arg := range argv {
					if strings.Contains(arg, ".contexts.") {
						starts = append(starts, strings.TrimPrefix(arg, start+kept+"/"))
					}
				}
				if !slices.Equal(starts, want) {
					t.Errorf("run %d starts from %q, want %q", i, starts, want)
				}
				writes := tc.mode == "rw"
				if got := slices.Contains(argv, "core-ci.args.KEEP_COMPILED=1"); got != writes {
					t.Errorf("run %d keeps what it compiled: %t, want %t: %v", i, got, writes, argv)
				}
				// The run before the last is the check, of the stage a pull request's own check builds.
				if got := slices.Contains(argv, "core-ci.target=ci-compiled"); got != (i == 2) {
					t.Errorf("run %d builds the kept files instead of the check: %t: %v", i, got, argv)
				}
				for _, arg := range argv {
					if _, to, writes := strings.Cut(arg, ".output=type=oci,dest="); writes && !strings.HasPrefix(strings.TrimPrefix(to, kept+"/"), "tmp.") {
						t.Errorf("run %d writes where a reader looks: %s", i, arg)
					}
				}
				if slices.ContainsFunc(argv, func(arg string) bool { return strings.HasPrefix(arg, "core-ci.cache-to=") }) {
					t.Errorf("run %d sends the compiled files to the registry: %v", i, argv)
				}
			}
			if last := runs[len(runs)-1]; tc.wantRuns == 3 && (slices.Contains(last, "lint") || slices.Contains(last, "*.output=type=cacheonly")) {
				t.Errorf("the last run does more than keep core-ci's files: %v", last)
			}

			entries, err := os.ReadDir(kept)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			var left []string
			for _, entry := range entries {
				name := entry.Name()
				if raw, _ := os.ReadFile(filepath.Join(kept, name, "index.json")); strings.Contains(string(raw), "sha256:new") {
					name = "new"
				}
				left = append(left, name)
			}
			if !slices.Equal(left, tc.wantKept) {
				t.Errorf("kept %q, want %q", left, tc.wantKept)
			}
		})
	}
}

// The builder drops old results when it is full, and would compile a check again to keep it after all the others.
func TestHeavyBakeKeepsEachCheckBeforeTheNextStarts(t *testing.T) {
	for _, tc := range []struct {
		name, fails string
		wantRuns    []string
		wantKept    int
	}{
		{name: "every check passes", wantKept: 1,
			wantRuns: []string{"check lint", "check core-ci", "keep core-ci", "check gui-ci", "keep gui-ci"}},
		{name: "a later check fails", fails: "gui-ci",
			wantRuns: []string{"check lint", "check core-ci", "keep core-ci", "check gui-ci"}},
		{name: "a check whose files are not kept fails", fails: "lint", wantRuns: []string{"check lint"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			descriptor := filepath.Join(repo, ".keroack", "ci.json")
			var ci map[string]any
			if err := json.Unmarshal([]byte(infratest.ReadText(t, descriptor)), &ci); err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{"core-ci", "gui-ci"} {
				ci["checks"].(map[string]any)[target].(map[string]any)["compiled"] = true
			}
			infratest.WriteText(t, descriptor, bakeActMarshalJSON(t, ci))
			authfile, caFile := filepath.Join(tmpDir, "auth.json"), filepath.Join(tmpDir, "ca.crt")
			infratest.WriteFile(t, authfile, []byte("{\"auths\":{}}\n"), 0o600)
			infratest.WriteText(t, caFile, "ca\n")
			compiled := filepath.Join(tmpDir, "compiled")

			res, calls, _ := bakeActRun(t, repo, tmpDir, map[string]string{
				"GITHUB_EVENT_NAME":            "push",
				"GITHUB_REF":                   "refs/heads/main",
				"GITHUB_REPOSITORY":            "Keroack/Example-Repo",
				"TARGETS":                      "core-ci gui-ci lint",
				"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/cache",
				"KEROACK_LAYER_CACHE_AUTHFILE": authfile,
				"KEROACK_LAYER_CACHE_CA":       caFile,
				"KEROACK_LAYER_CACHE_MODE":     "rw",
				"KEROACK_COMPILED_DIR":         compiled,
				"STUB_FAILS":                   tc.fails,
			}, false)
			if failed := res.ExitCode != 0; failed != (tc.fails != "") {
				t.Fatalf("exit %d: %s", res.ExitCode, res.Stderr)
			}

			var runs []string
			for _, call := range calls {
				if call.Argv[0] != "bake" {
					continue
				}
				kind := "check "
				if slices.ContainsFunc(call.Argv, func(arg string) bool { return strings.HasSuffix(arg, ".target=ci-compiled") }) {
					kind = "keep "
				}
				last := slices.Index(call.Argv, "--progress=plain")
				var targets []string
				for i := last + 1; i < len(call.Argv); i++ {
					if call.Argv[i] == "--set" {
						i++
						continue
					}
					targets = append(targets, call.Argv[i])
				}
				runs = append(runs, kind+strings.Join(targets, " "))
			}
			if !slices.Equal(runs, tc.wantRuns) {
				t.Errorf("runs %q, want %q", runs, tc.wantRuns)
			}
			for _, target := range []string{"core-ci", "gui-ci"} {
				entries, err := os.ReadDir(filepath.Join(compiled, "keroack", "example-repo", target))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if len(entries) != tc.wantKept {
					t.Errorf("%s holds %v, want %d kept", target, entries, tc.wantKept)
				}
			}
		})
	}
}

func TestHeavyBakeFailsClosedOnDisallowedOrInvalidCacheMode(t *testing.T) {
	cases := []struct {
		name          string
		extraEnv      map[string]string
		omitCacheVars bool
		expectedError string
	}{
		{
			name: "rw-on-pull-request",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "pull_request",
				"GITHUB_REF":               "refs/pull/42/merge",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-on-pull-request-even-if-ref-main",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "pull_request",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-on-pull-request-target",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "pull_request_target",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-on-workflow-run",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "workflow_run",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-on-non-main-branch",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "push",
				"GITHUB_REF":               "refs/heads/feat/pr",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-with-empty-ref",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "push",
				"GITHUB_REF":               "",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-under-act",
			extraEnv: map[string]string{
				"ACT":                      "true",
				"GITHUB_EVENT_NAME":        "push",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "rw-on-local-backend",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "push",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "",
				"KEROACK_LAYER_CACHE_MODE": "rw",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE=rw requires",
		},
		{
			name: "invalid-mode-value",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "push",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "write",
			},
			expectedError: "KEROACK_LAYER_CACHE_MODE must be ro or rw",
		},
		{
			name: "mode-without-cache-triple",
			extraEnv: map[string]string{
				"GITHUB_EVENT_NAME":        "push",
				"GITHUB_REF":               "refs/heads/main",
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_LAYER_CACHE_MODE": "ro",
			},
			omitCacheVars: true,
			expectedError: "must be set together",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			authfile := filepath.Join(tmpDir, "auth.json")
			infratest.WriteFile(t, authfile, []byte("{\"auths\":{}}\n"), 0o600)
			caFile := filepath.Join(tmpDir, "ca.crt")
			infratest.WriteText(t, caFile, "ca\n")

			base := map[string]string{
				"TARGETS": "core-ci",
			}
			if !tc.omitCacheVars {
				base["KEROACK_LAYER_CACHE_PROJECT"] = "registry.example.invalid:18443/cache"
				base["KEROACK_LAYER_CACHE_AUTHFILE"] = authfile
				base["KEROACK_LAYER_CACHE_CA"] = caFile
			}
			env := infratest.MergeEnv(base, tc.extraEnv)
			bad, calls, _ := bakeActRun(t, repo, tmpDir, env, false)
			if bad.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for %s, stdout=%s stderr=%s", tc.name, bad.Stdout, bad.Stderr)
			}
			if !strings.Contains(bad.Stderr, tc.expectedError) {
				t.Fatalf("stderr = %q, want substring %q", bad.Stderr, tc.expectedError)
			}
			if len(calls) != 0 {
				t.Fatalf("expected zero buildx/docker calls for %s, got %+v", tc.name, calls)
			}
		})
	}
}

func TestHeavyBakeEnforcesInfraGitlinkPinWhenActionRefIsSet(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	bakeActSampleCIRepo(t, repo, true)

	bad, calls, _ := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"ACTION_REF":        strings.Repeat("a", 40),
	}, false)
	if bad.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code when ACTION_REF does not match gitlink")
	}
	if !strings.Contains(bad.Stderr, "gitlink") {
		t.Fatalf("stderr = %q, want substring gitlink", bad.Stderr)
	}
	if len(calls) != 0 {
		t.Fatalf("calls = %+v, want empty", calls)
	}
}

func TestHeavyBakeFailsClosedOnInvalidBackendCacheOrJobsEnv(t *testing.T) {
	cases := []struct {
		name          string
		extraEnv      map[string]string
		expectedError string
	}{
		{
			name:          "tls-dir-without-host",
			extraEnv:      map[string]string{"KEROACK_BUILDKIT_TLS_DIR": "/nonexistent"},
			expectedError: "KEROACK_BUILDKIT_TLS_DIR requires BUILDKIT_HOST",
		},
		{
			name: "missing-tls-dir",
			extraEnv: map[string]string{
				"BUILDKIT_HOST":            "tcp://127.0.0.1:1234",
				"KEROACK_BUILDKIT_TLS_DIR": "/nonexistent",
			},
			expectedError: "must name a directory",
		},
		{
			name:          "layer-cache-project-without-authfile",
			extraEnv:      map[string]string{"KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/cache"},
			expectedError: "must be set together",
		},
		{
			name:          "cargo-jobs-zero",
			extraEnv:      map[string]string{"KEROACK_CARGO_BUILD_JOBS": "0"},
			expectedError: "positive integer",
		},
		{
			name:          "cargo-jobs-non-numeric",
			extraEnv:      map[string]string{"KEROACK_CARGO_BUILD_JOBS": "abc"},
			expectedError: "positive integer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			bakeActSampleCIRepo(t, repo, true)
			env := infratest.MergeEnv(map[string]string{
				"GITHUB_EVENT_NAME": "workflow_dispatch",
				"TARGETS":           "core-ci",
			}, tc.extraEnv)
			bad, calls, _ := bakeActRun(t, repo, tmpDir, env, false)
			if bad.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for %s", tc.name)
			}
			if !strings.Contains(bad.Stderr, tc.expectedError) {
				t.Fatalf("stderr = %q, want substring %q", bad.Stderr, tc.expectedError)
			}
			if len(calls) != 0 {
				t.Fatalf("calls = %+v, want empty", calls)
			}
		})
	}
}

func TestHeavyBakeHandlesBloblessCloneRenameAndNonASCIIPathsWithoutPromisorFetch(t *testing.T) {
	tmpDir := t.TempDir()
	origin := filepath.Join(tmpDir, "origin.git")
	infratest.Git(t, tmpDir, "init", "--bare", "-b", "main", origin)
	infratest.Git(t, origin, "config", "uploadpack.allowFilter", "true")

	seed := filepath.Join(tmpDir, "seed")
	bakeActSampleCIRepo(t, seed, true)
	infratest.WriteText(t, filepath.Join(seed, "services", "core", "move.txt"), strings.Repeat("move payload\n", 20))
	beforeMove := infratest.GitCommitAll(t, seed, "add movable file on main")
	baseSHA := beforeMove
	infratest.Git(t, seed, "remote", "add", "origin", bakeActFileURI(origin))
	infratest.Git(t, seed, "push", "-q", "origin", "main")

	// Move a file from services/core into clients/gui so rename detection needs the deleted blob.
	infratest.Git(t, seed, "checkout", "-q", "-b", "feature")
	infratest.Git(t, seed, "mv", "services/core/move.txt", "clients/gui/move.txt")
	// Change the moved blob OID so rename detection needs the deleted blob from origin.
	infratest.WriteText(t, filepath.Join(seed, "clients", "gui", "move.txt"), strings.Repeat("move payload\n", 20)+"edited\n")
	infratest.GitCommitAll(t, seed, "rename across targets with edit")
	infratest.Git(t, seed, "push", "-q", "origin", "feature")

	// Blobless clone mimicking actions/checkout (fetch-depth: 0, filter: blob:none).
	clone := filepath.Join(tmpDir, "clone")
	infratest.Git(t, tmpDir, "clone", "-q", "--filter=blob:none", "--branch", "feature", bakeActFileURI(origin), clone)
	// Break origin so any lazy promisor blob fetch fails immediately (no credentials).
	infratest.Git(t, clone, "remote", "set-url", "origin", bakeActFileURI(filepath.Join(tmpDir, "missing.git")))
	// Confirm the fixture actually reproduces the promisor crash without --no-renames.
	if res := infratest.TryGit(t, clone, "diff", "--name-only", beforeMove+"..HEAD"); res.ExitCode == 0 {
		t.Fatalf("expected promisor crash without --no-renames, got exit 0")
	}

	// push diff must avoid promisor fetches and select both old and new targets.
	_, calls, out := bakeActRun(t, clone, tmpDir, bakeActPushEnv(t, beforeMove, 0), true)
	wantBoth := map[string]string{"selected": "core-ci gui-ci", "skipped": "false"}
	if !maps.Equal(out, wantBoth) {
		t.Fatalf("push outputs = %v, want %v", out, wantBoth)
	}
	lastArgv := calls[len(calls)-1].Argv
	if len(lastArgv) < 2 || !slices.Equal(lastArgv[len(lastArgv)-2:], []string{"core-ci", "gui-ci"}) {
		t.Fatalf("last 2 args = %v, want [core-ci gui-ci]", lastArgv)
	}

	// pull_request diff (merge-base..HEAD) must also work without promisor blob fetch.
	_, _, outPR := bakeActRun(t, clone, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "pull_request",
		"GITHUB_BASE_SHA":   baseSHA,
	}, true)
	if !maps.Equal(outPR, wantBoth) {
		t.Fatalf("pull_request outputs = %v, want %v", outPR, wantBoth)
	}

	// Non-ASCII path must not be octal-quoted by core.quotePath into breaking prefix matching.
	beforeUnicode := strings.TrimSpace(infratest.Git(t, seed, "rev-parse", "HEAD").Stdout)
	infratest.WriteText(t, filepath.Join(seed, "services", "core", "café.txt"), "hi\n")
	infratest.GitCommitAll(t, seed, "non-ascii filename")
	_, _, outU := bakeActRun(t, seed, tmpDir, bakeActPushEnv(t, beforeUnicode, 0), true)
	wantCore := map[string]string{"selected": "core-ci", "skipped": "false"}
	if !maps.Equal(outU, wantCore) {
		t.Fatalf("non-ascii outputs = %v, want %v", outU, wantCore)
	}
}

func bakeActSubmodules(t *testing.T, tmpDir string) (repo, pin, before, subLog string) {
	t.Helper()
	repo = filepath.Join(tmpDir, "repo")
	bakeActSampleCIRepo(t, repo, true)
	pin = strings.Repeat("b", 40)
	privatePin := strings.Repeat("c", 40)
	infratest.WriteText(t, filepath.Join(repo, ".gitmodules"),
		"[submodule \"keroack/infra\"]\n"+
			"\tpath = third_party/keroack/infra\n"+
			"\turl = https://github.com/keroack/infra.git\n"+
			"[submodule \"keroack/private\"]\n"+
			"\tpath = third_party/keroack/private\n"+
			"\turl = https://github.com/keroack/private.git\n")
	infratest.Git(t, repo, "add", ".gitmodules")
	infratest.Git(t, repo, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,third_party/keroack/infra", pin))
	infratest.Git(t, repo, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,third_party/keroack/private", privatePin))
	for _, sub := range []string{"infra", "private"} {
		if err := os.MkdirAll(filepath.Join(repo, "third_party", "keroack", sub), 0o755); err != nil {
			t.Fatalf("mkdir submodule dir %s: %v", sub, err)
		}
	}
	before = infratest.GitCommitAll(t, repo, "register infra and private submodules")

	// Fake git shim intercepts ONLY `submodule update` so no real network call runs.
	shimBin := filepath.Join(tmpDir, "stubs")
	if err := os.MkdirAll(shimBin, 0o755); err != nil {
		t.Fatalf("mkdir stubs: %v", err)
	}
	subLog = filepath.Join(tmpDir, "submodule-calls.jsonl")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found: %v", err)
	}
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("jq not found: %v", err)
	}
	gitShimScript := fmt.Sprintf(`#!/bin/bash
set -euo pipefail
REAL_GIT=%s
JQ=%s
LOG=%s
PIN=%s
has_submodule=0
has_update=0
has_dash_c=0
has_infra=0
has_rev_parse=0
for arg in "$@"; do
  case "$arg" in
    submodule) has_submodule=1 ;;
    update) has_update=1 ;;
    -C) has_dash_c=1 ;;
    third_party/keroack/infra) has_infra=1 ;;
    rev-parse) has_rev_parse=1 ;;
  esac
done
if [[ $has_submodule -eq 1 && $has_update -eq 1 ]]; then
  if [[ ${GIT_TERMINAL_PROMPT+x} == x ]]; then
    prompt_json="$("$JQ" -Rn --arg v "$GIT_TERMINAL_PROMPT" '$v')"
  else
    prompt_json='null'
  fi
  argv_json='[]'
  if [[ $# -gt 0 ]]; then
    argv_json="$(printf '%%s\0' "$@" | "$JQ" -Rsc 'split("\u0000")[:-1]')"
  fi
  "$JQ" -cn --argjson argv "$argv_json" --argjson prompt "$prompt_json" '{argv: $argv, prompt: $prompt}' >> "$LOG"
  mkdir -p third_party/keroack/infra
  printf 'gitdir: fake\n' > third_party/keroack/infra/.git
  exit 0
fi
if [[ $has_dash_c -eq 1 && $has_infra -eq 1 && $has_rev_parse -eq 1 ]]; then
  printf '%%s\n' "$PIN"
  exit 0
fi
exec "$REAL_GIT" "$@"
`, infratest.ShellQuote(realGit), infratest.ShellQuote(jqPath), infratest.ShellQuote(subLog), infratest.ShellQuote(pin))
	infratest.WriteStub(t, shimBin, "git", gitShimScript)
	return repo, pin, before, subLog
}

func TestBakeWithoutInfraCheckoutStillRequiresTheActionPin(t *testing.T) {
	tmpDir := t.TempDir()
	repo, pin, _, subLog := bakeActSubmodules(t, tmpDir)
	path := filepath.Join(repo, ".keroack", "ci.json")
	const descriptor = `{"schema":1,"bake_file":"docker-bake.json","checks":{"core-ci":{"paths":["."]}},"infra_checkout":%s}`
	infratest.WriteText(t, path, fmt.Sprintf(descriptor, "false"))
	env := map[string]string{"ACTION_REF": pin}
	res, calls, outputs := bakeActRun(t, repo, tmpDir, env, false)
	if res.ExitCode != 0 || len(calls) != 1 || outputs["selected"] != "core-ci" {
		t.Fatalf("expected core-ci to run without Infra, got %v, %d calls, stderr %s", outputs, len(calls), res.Stderr)
	}
	if _, err := os.Stat(subLog); !os.IsNotExist(err) {
		t.Fatalf("expected no submodule updates, stat returned %v", err)
	}
	badPin, _, _ := bakeActRun(t, repo, tmpDir, map[string]string{"ACTION_REF": strings.Repeat("c", 40)}, false)
	infratest.AssertFailure(t, badPin, 1, "pin the action to the gitlink")
	infratest.WriteText(t, path, fmt.Sprintf(descriptor, `"false"`))
	badType, _, _ := bakeActRun(t, repo, tmpDir, env, false)
	infratest.AssertFailure(t, badType, 1, "Invalid CI descriptor")
}

func TestHeavyBakeInitializesOnlyPublicInfraSubmoduleWhenUninitialized(t *testing.T) {
	tmpDir := t.TempDir()
	repo, _, before, subLog := bakeActSubmodules(t, tmpDir)

	// Zero-change push skips Bake and must NOT initialize the submodule.
	infratest.WriteText(t, filepath.Join(repo, "README.md"), "unrelated\n")
	infratest.GitCommitAll(t, repo, "unrelated doc change")
	_, callsSkip, outSkip := bakeActRun(t, repo, tmpDir, bakeActPushEnv(t, before, 0), true)
	if !maps.Equal(outSkip, map[string]string{"selected": "", "skipped": "true"}) {
		t.Fatalf("skip outputs = %v, want selected='' skipped='true'", outSkip)
	}
	if len(callsSkip) != 0 {
		t.Fatalf("callsSkip = %+v, want empty", callsSkip)
	}
	if _, err := os.Stat(subLog); !os.IsNotExist(err) {
		t.Fatalf("submodule log %s should not exist on skip", subLog)
	}

	// Non-empty uninitialized third_party/keroack/infra must fail closed.
	stray := filepath.Join(repo, "third_party", "keroack", "infra", "stray.txt")
	infratest.WriteText(t, stray, "stray\n")
	bad, _, _ := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"TARGETS":           "core-ci",
	}, false)
	if bad.ExitCode == 0 {
		t.Fatalf("expected failure for non-empty uninitialized submodule")
	}
	if !strings.Contains(bad.Stderr, "empty uninitialized submodule") {
		t.Fatalf("stderr = %q, want substring %q", bad.Stderr, "empty uninitialized submodule")
	}
	if err := os.Remove(stray); err != nil {
		t.Fatalf("remove stray: %v", err)
	}

	// Selected target initializes only third_party/keroack/infra (never private sibling).
	_, callsRun, outRun := bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"TARGETS":           "core-ci",
	}, true)
	if !maps.Equal(outRun, map[string]string{"selected": "core-ci", "skipped": "false"}) {
		t.Fatalf("outRun = %v, want selected='core-ci' skipped='false'", outRun)
	}
	if len(callsRun) != 1 {
		t.Fatalf("len(callsRun) = %d, want 1", len(callsRun))
	}

	type subCall struct {
		Argv   []string `json:"argv"`
		Prompt *string  `json:"prompt"`
	}
	readSubCalls := func() []subCall {
		lines := strings.Split(strings.TrimSpace(infratest.ReadText(t, subLog)), "\n")
		var out []subCall
		for _, line := range lines {
			if line == "" {
				continue
			}
			var sc subCall
			if err := json.Unmarshal([]byte(line), &sc); err != nil {
				t.Fatalf("decode subcall %q: %v", line, err)
			}
			out = append(out, sc)
		}
		return out
	}

	subCalls := readSubCalls()
	if len(subCalls) != 1 {
		t.Fatalf("len(subCalls) = %d, want 1", len(subCalls))
	}
	if subCalls[0].Prompt == nil || *subCalls[0].Prompt != "0" {
		t.Fatalf("GIT_TERMINAL_PROMPT = %v, want '0'", subCalls[0].Prompt)
	}
	argv := subCalls[0].Argv
	for _, wantOpt := range []string{
		"submodule.keroack/infra.url=https://github.com/keroack/infra.git",
		"credential.helper=",
		"http.followRedirects=false",
		"protocol.file.allow=never",
	} {
		if !slices.Contains(argv, wantOpt) {
			t.Fatalf("missing %q in submodule argv %v", wantOpt, argv)
		}
	}
	wantTail := []string{"submodule", "update", "--init", "--depth", "1", "--checkout", "--", "third_party/keroack/infra"}
	if len(argv) < 8 || !slices.Equal(argv[len(argv)-8:], wantTail) {
		t.Fatalf("submodule argv tail = %v, want %v", argv, wantTail)
	}
	for _, arg := range argv {
		if strings.Contains(arg, "private") {
			t.Fatalf("submodule argv must not mention private sibling: %v", argv)
		}
	}

	// Already initialized submodule skips re-running submodule update.
	_, _, _ = bakeActRun(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"TARGETS":           "core-ci",
	}, true)
	if got := len(readSubCalls()); got != 1 {
		t.Fatalf("expected 1 total submodule call after second run, got %d", got)
	}
}

func TestHeavyBakeTrustsDifferentOwnerCheckout(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	before := bakeActSampleCIRepo(t, repo, true)
	infratest.WriteText(t, filepath.Join(repo, "services", "core", "main.rs"), "fn main() { /* edited */ }\n")
	infratest.GitCommitAll(t, repo, "edit core under different-owner checkout")

	_, calls, out := bakeActRun(t, repo, tmpDir, infratest.MergeEnv(bakeActPushEnv(t, before, 0),
		map[string]string{"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1"}), true)
	if !maps.Equal(out, map[string]string{"selected": "core-ci", "skipped": "false"}) {
		t.Fatalf("outputs = %v, want selected='core-ci' skipped='false'", out)
	}
	lastArgv := calls[len(calls)-1].Argv
	if lastArgv[len(lastArgv)-1] != "core-ci" {
		t.Fatalf("last arg = %q, want core-ci", lastArgv[len(lastArgv)-1])
	}
}

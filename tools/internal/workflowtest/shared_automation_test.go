package workflowtest_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// sharedAutoFakeEngine logs each call, installs and plans nothing, and runs a confined command
// unless CONFINE_REFUSES is set.
const sharedAutoFakeEngine = `#!/bin/bash
printf '%s\n' "$*" >> "$ENGINE_LOG"
case "$1 ${2:-}" in
  "install "* | "project collect" | "project select" | "project check-run") exit 0 ;;
  "confine "*)
    if [[ -n "${CONFINE_REFUSES:-}" ]]; then
      echo 'error: loopback stays down: operation not permitted' >&2
      exit 1
    fi
    while [[ "$1" != -- ]]; do shift; done
    shift
    exec "$@"
    ;;
esac
exit 1
`

// sharedAutoPrivilegeShim logs and refuses any sudo or sysctl request.
const sharedAutoPrivilegeShim = `#!/bin/bash
printf '%s\n' "${0##*/} $*" >> "$PRIVILEGE_LOG"
exit 97
`

var sharedAutoPriorOutput = []byte("prior=é=kept")

// sharedAutoRunnerImageBuildx maps each runner image tag to the Buildx version it ships.
var sharedAutoRunnerImageBuildx = map[string]string{
	"2.339.1": "0.39.1",
}

// sharedAutoCleanEnv builds a FullEnv map matching no_ambient_cache_bindings
// (stripping ambient KEROACK_LAYER_CACHE_* before applying overrides).
func sharedAutoCleanEnv(t testing.TB, overrides map[string]string) map[string]string {
	t.Helper()
	env := infratest.BaseEnv(t)
	delete(env, "KEROACK_LAYER_CACHE_PROJECT")
	delete(env, "KEROACK_LAYER_CACHE_AUTHFILE")
	delete(env, "KEROACK_LAYER_CACHE_CA")
	return infratest.MergeEnv(env, overrides)
}

func sharedAutoSplitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{}
	}
	return strings.Split(text, "\n")
}

func sharedAutoReadLines(t testing.TB, path string) []string {
	t.Helper()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return []string{}
	}
	return sharedAutoSplitLines(infratest.ReadText(t, path))
}

func sharedAutoCopyFile(t testing.TB, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	infratest.WriteFile(t, dst, data, 0o644)
}

func sharedAutoGlob(t testing.TB, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %q: %v", pattern, err)
	}
	return matches
}

func sharedAutoAssertJSONValueEqual(t testing.TB, got any, wantJSON string) {
	t.Helper()
	gotBytes, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal got: %v", err)
	}
	var gotNorm, wantNorm any
	if err := json.Unmarshal(gotBytes, &gotNorm); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &wantNorm); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(gotNorm, wantNorm) {
		t.Fatalf("JSON mismatch:\ngot:  %s\nwant: %s", string(gotBytes), wantJSON)
	}
}

func sharedAutoResolved(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func sharedAutoIsRelativeTo(target, base string) bool {
	rel, err := filepath.Rel(sharedAutoResolved(base), sharedAutoResolved(target))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

type sharedAutoSimulatedRunner struct {
	infra    string
	consumer string
	temp     string
	env      map[string]string
}

func (r *sharedAutoSimulatedRunner) engineCalls(t testing.TB) []string {
	t.Helper()
	return sharedAutoReadLines(t, r.env["ENGINE_LOG"])
}

func (r *sharedAutoSimulatedRunner) installs(t testing.TB) []string {
	t.Helper()
	var out []string
	for _, call := range r.engineCalls(t) {
		if strings.HasPrefix(call, "install ") {
			out = append(out, call)
		}
	}
	return out
}

func (r *sharedAutoSimulatedRunner) privilegeRequests(t testing.TB) []string {
	t.Helper()
	return sharedAutoReadLines(t, r.env["PRIVILEGE_LOG"])
}

func sharedAutoNewRunner(t testing.TB) *sharedAutoSimulatedRunner {
	t.Helper()
	base := t.TempDir()
	upstream := filepath.Join(base, "infra-upstream")
	infratest.CopyTree(t, infratest.RepoPath(t, ".github", "actions"), filepath.Join(upstream, ".github", "actions"))
	sharedAutoCopyFile(t, infratest.RepoPath(t, "provision", "catalog.json"), filepath.Join(upstream, "provision", "catalog.json"))
	infratest.WriteExecutable(t, filepath.Join(upstream, "provision", "packages.sh"), sharedAutoFakeEngine)
	infratest.Git(t, upstream, "init", "-q", "-b", "main")
	infratest.GitCommitAll(t, upstream, "fixture")

	consumer := filepath.Join(base, "consumer")
	infratest.InitGitRepo(t, consumer, map[string]string{"version.txt": "v0.1.0\n"})
	infratest.Git(t, consumer,
		"submodule", "add", "-q",
		"--name", "keroack/infra",
		"--", infratest.PosixPath(upstream), "third_party/keroack/infra",
	)
	infratest.Git(t, consumer,
		"config", "-f", ".gitmodules",
		"submodule.keroack/infra.url",
		"https://github.com/keroack/infra.git",
	)
	infratest.Git(t, consumer, "add", ".gitmodules")
	infratest.Git(t, consumer, "commit", "-qm", "canonical consumer")

	infra := filepath.Join(consumer, "third_party", "keroack", "infra")
	shims := filepath.Join(base, "shims")
	for _, name := range []string{"sudo", "sysctl"} {
		infratest.WriteStub(t, shims, name, sharedAutoPrivilegeShim)
	}
	temp := filepath.Join(base, "runner temp")
	if err := os.MkdirAll(temp, 0o755); err != nil {
		t.Fatalf("mkdir runner temp: %v", err)
	}
	env := map[string]string{
		"PATH":             shims + string(os.PathListSeparator) + os.Getenv("PATH"),
		"ENGINE_LOG":       filepath.Join(base, "engine.log"),
		"PRIVILEGE_LOG":    filepath.Join(base, "privilege.log"),
		"GITHUB_WORKSPACE": consumer,
		"GITHUB_ENV":       filepath.Join(temp, "github.env"),
		"RUNNER_TEMP":      temp,
		"RUNNER_OS":        "Linux",
		"ACT":              "",
	}
	return &sharedAutoSimulatedRunner{infra: infra, consumer: consumer, temp: temp, env: env}
}

var (
	sharedAutoJoinRe     = regexp.MustCompile(`^join\((.+), '([^']*)'\)$`)
	sharedAutoFromJSONRe = regexp.MustCompile(`^fromJSON\(([\w.-]+)\)((?:\.[\w-]+)*)$`)
	sharedAutoDottedRe   = regexp.MustCompile(`^[\w-]+(?:\.[\w-]+)+$`)
	sharedAutoExpandRe   = regexp.MustCompile(`\$\{\{ (.+?) \}\}`)
	sharedAutoCondRe     = regexp.MustCompile(`^([\w.-]+) (==|!=) '([^']*)'$`)
)

func sharedAutoEvaluated(t testing.TB, expression string, context map[string]any) any {
	t.Helper()
	if expression == "fromJSON(inputs.entry).tests[0]" {
		inputs := context["inputs"].(map[string]any)
		var entry map[string]any
		if err := json.Unmarshal([]byte(fmt.Sprint(inputs["entry"])), &entry); err != nil {
			t.Fatalf("fromJSON(inputs.entry): %v", err)
		}
		if tests, ok := entry["tests"].([]any); ok && len(tests) > 0 {
			return tests[0]
		}
		return ""
	}
	if strings.HasPrefix(expression, "!") {
		val := sharedAutoEvaluated(t, expression[1:], context)
		switch v := val.(type) {
		case bool:
			return !v
		case string:
			return v == ""
		default:
			return val == nil
		}
	}
	if m := sharedAutoJoinRe.FindStringSubmatch(expression); m != nil {
		raw := sharedAutoEvaluated(t, m[1], context)
		items, ok := raw.([]any)
		if !ok {
			t.Fatalf("join target not slice: %T", raw)
		}
		parts := make([]string, len(items))
		for i, item := range items {
			parts[i] = fmt.Sprint(item)
		}
		return strings.Join(parts, m[2])
	}
	var value any
	var path string
	if m := sharedAutoFromJSONRe.FindStringSubmatch(expression); m != nil {
		raw := fmt.Sprint(sharedAutoEvaluated(t, m[1], context))
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			t.Fatalf("fromJSON(%s): %v", m[1], err)
		}
		path = m[2]
	} else if sharedAutoDottedRe.MatchString(expression) {
		value = context
		path = "." + expression
	} else {
		t.Fatalf("unsupported expression: %s", expression)
	}
	for _, key := range strings.Split(path, ".")[1:] {
		if m, ok := value.(map[string]any); ok {
			if next, exists := m[key]; exists {
				value = next
			} else {
				value = ""
			}
		} else {
			value = ""
		}
	}
	return value
}

func sharedAutoText(value any) string {
	if value == nil {
		return ""
	}
	if b, ok := value.(bool); ok {
		if b {
			return "true"
		}
		return "false"
	}
	return fmt.Sprint(value)
}

func sharedAutoExpanded(t testing.TB, value string, context map[string]any) string {
	t.Helper()
	return sharedAutoExpandRe.ReplaceAllStringFunc(value, func(match string) string {
		inner := sharedAutoExpandRe.FindStringSubmatch(match)[1]
		return sharedAutoText(sharedAutoEvaluated(t, inner, context))
	})
}

func sharedAutoHolds(t testing.TB, condition string, context map[string]any) bool {
	t.Helper()
	for _, term := range strings.Split(condition, " && ") {
		if term == "" || term == "always()" {
			continue
		}
		if term == "fromJSON(inputs.entry).tests[0]" {
			val := sharedAutoEvaluated(t, term, context)
			if val == nil || val == "" || val == false {
				return false
			}
			continue
		}
		m := sharedAutoCondRe.FindStringSubmatch(term)
		if m == nil {
			t.Fatalf("unsupported condition: %s", condition)
		}
		eq := sharedAutoText(sharedAutoEvaluated(t, m[1], context)) == m[3]
		if eq != (m[2] == "==") {
			return false
		}
	}
	return true
}

type sharedAutoStepsRun struct {
	exitCode int
	stderr   string
	failed   string
}

type sharedAutoRunStepsOpts struct {
	selected func(step map[string]any) bool
	outputs  map[string]map[string]string
	env      map[string]string
}

func sharedAutoRunSteps(t testing.TB, runner *sharedAutoSimulatedRunner, action string, inputs map[string]string, opts sharedAutoRunStepsOpts) sharedAutoStepsRun {
	t.Helper()
	actionDir := filepath.Join(runner.infra, ".github", "actions", action)
	definition := infratest.ReadYAML[map[string]any](t, filepath.Join(actionDir, "action.yaml"))
	stepsCtx := map[string]any{}
	for stepID, values := range opts.outputs {
		outMap := make(map[string]any, len(values))
		for k, v := range values {
			outMap[k] = v
		}
		stepsCtx[stepID] = map[string]any{"outputs": outMap}
	}
	context := map[string]any{
		"runner": map[string]any{"os": "Linux"},
		"github": map[string]any{
			"workspace":  runner.consumer,
			"action_ref": strings.TrimSpace(infratest.Git(t, runner.infra, "rev-parse", "HEAD").Stdout),
		},
		"steps": stepsCtx,
	}
	inputsCtx := map[string]any{}
	if declaredInputs, ok := definition["inputs"].(map[string]any); ok {
		for name, rawDecl := range declaredInputs {
			decl, _ := rawDecl.(map[string]any)
			defVal := ""
			if rawDef, exists := decl["default"]; exists && rawDef != nil {
				defVal = sharedAutoExpanded(t, fmt.Sprint(rawDef), context)
			}
			inputsCtx[name] = defVal
		}
	}
	for k, v := range inputs {
		inputsCtx[k] = v
	}
	context["inputs"] = inputsCtx

	githubEnv := runner.env["GITHUB_ENV"]
	if _, err := os.Stat(githubEnv); os.IsNotExist(err) {
		infratest.WriteText(t, githubEnv, "")
	}
	runsMap := definition["runs"].(map[string]any)
	rawSteps := runsMap["steps"].([]any)
	bash := infratest.RequireBash(t)
	var stderr strings.Builder
	for index, rawStep := range rawSteps {
		step := rawStep.(map[string]any)
		variables := infratest.MergeEnv(runner.env, opts.env, infratest.ParseGitHubFile(t, githubEnv))
		envCtx := make(map[string]any, len(variables))
		for k, v := range variables {
			envCtx[k] = v
		}
		context["env"] = envCtx
		runScript, hasRun := step["run"].(string)
		if !hasRun {
			continue
		}
		if opts.selected != nil && !opts.selected(step) {
			continue
		}
		cond, _ := step["if"].(string)
		if !sharedAutoHolds(t, cond, context) {
			continue
		}
		outputFile := filepath.Join(runner.temp, fmt.Sprintf("output-%d", index))
		infratest.WriteText(t, outputFile, "")
		workDirSpec := "${{ github.workspace }}"
		if wd, ok := step["working-directory"].(string); ok && wd != "" {
			workDirSpec = wd
		}
		directory := sharedAutoExpanded(t, workDirSpec, context)
		stepEnv := infratest.MergeEnv(variables, map[string]string{
			"GITHUB_ACTION_PATH": actionDir,
			"GITHUB_OUTPUT":      outputFile,
		})
		if declaredEnv, ok := step["env"].(map[string]any); ok {
			for k, v := range declaredEnv {
				stepEnv[k] = sharedAutoExpanded(t, sharedAutoText(v), context)
			}
		}
		res := infratest.TryCmd(t, infratest.CmdOptions{
			Dir:     directory,
			FullEnv: sharedAutoCleanEnv(t, stepEnv),
		}, bash, "-eo", "pipefail", "-c", runScript)
		stderr.WriteString(res.Stderr)
		if stepID, ok := step["id"].(string); ok && stepID != "" {
			parsedOut := infratest.ParseGitHubFile(t, outputFile)
			outMap := make(map[string]any, len(parsedOut))
			for k, v := range parsedOut {
				outMap[k] = v
			}
			stepsCtx[stepID] = map[string]any{"outputs": outMap}
		}
		allowed := false
		if coe, exists := step["continue-on-error"]; exists {
			allowed = sharedAutoExpanded(t, sharedAutoText(coe), context) == "true"
		}
		if res.ExitCode != 0 && !allowed {
			return sharedAutoStepsRun{exitCode: res.ExitCode, stderr: stderr.String(), failed: fmt.Sprint(step["name"])}
		}
	}
	return sharedAutoStepsRun{exitCode: 0, stderr: stderr.String(), failed: ""}
}

func sharedAutoActionWorkspace(t testing.TB, baseDir string) (string, string) {
	t.Helper()
	workspace := filepath.Join(baseDir, "consumer")
	descriptor := map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"api": map[string]any{
				"repository":  "fixture.example.invalid/product/api",
				"build_paths": []string{"Dockerfile"},
			},
		},
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatalf("marshal descriptor: %v", err)
	}
	commit := infratest.InitGitRepo(t, workspace, map[string]string{
		".keroack/images.json": string(raw),
	})
	return workspace, commit
}

const sharedAutoStageProject = "registry.example.invalid:18443/estate-build-cache/stage"

// sharedAutoStagedReceipt writes the receipt a staged build of sharedAutoActionWorkspace's image leaves,
// for a fake CLI to copy.
func sharedAutoStagedReceipt(t testing.TB, baseDir, commit, repository string) string {
	t.Helper()
	recipe := strings.Repeat("a", 64)
	path := filepath.Join(baseDir, "staged-receipt.json")
	infratest.WriteJSON(t, path, map[string]any{
		"schema":        1,
		"source_commit": commit,
		"git_ref":       "refs/heads/main",
		"images": map[string]any{"api": map[string]any{
			"repository":       "fixture.example.invalid/product/api",
			"recipe_sha256":    recipe,
			"container_client": "remote",
			"platform":         "linux/amd64",
			"source":           "built",
			"published":        false,
			"digest":           nil,
			"reference":        nil,
		}},
		"export": map[string]any{"buildkit": "v0.34.2", "staged": map[string]any{"api": map[string]any{
			"ref":    sharedAutoStageProject + "/" + repository + "/api:build-v2-" + recipe,
			"digest": "sha256:" + strings.Repeat("b", 64),
		}}},
	})
	return infratest.PosixPath(path)
}

func sharedAutoImageAdapterFixture(t testing.TB, baseDir string) (string, string) {
	t.Helper()
	infra := filepath.Join(baseDir, "infra")
	for _, rel := range []string{
		".github/actions/images/build.sh",
		"tools/internal/images/layer-cache.sh",
		"tools/internal/images/scoped.sh",
		"tools/internal/lib/lib.sh",
		"tools/internal/lib/temporary.sh",
	} {
		sharedAutoCopyFile(t, infratest.RepoPath(t, filepath.FromSlash(rel)), filepath.Join(infra, filepath.FromSlash(rel)))
	}
	tool := filepath.Join(infra, "tools", "cmd", "images", "build.sh")
	if err := os.MkdirAll(filepath.Dir(tool), 0o755); err != nil {
		t.Fatalf("mkdir tool dir: %v", err)
	}
	return filepath.Join(infra, ".github", "actions", "images", "build.sh"), tool
}

func sharedAutoWriteDualOCITar(t testing.TB, path, tag string) (string, map[string]string, string) {
	t.Helper()
	shaHex := func(data []byte) string {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	children := map[string]string{
		"linux/amd64": "sha256:" + shaHex([]byte(tag+"-amd64")),
		"linux/arm64": "sha256:" + shaHex([]byte(tag+"-arm64")),
	}
	indexBlob, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []map[string]any{
			{
				"mediaType": "application/vnd.oci.image.manifest.v1+json",
				"digest":    children["linux/amd64"],
				"size":      128,
				"platform":  map[string]string{"os": "linux", "architecture": "amd64"},
			},
			{
				"mediaType": "application/vnd.oci.image.manifest.v1+json",
				"digest":    children["linux/arm64"],
				"size":      128,
				"platform":  map[string]string{"os": "linux", "architecture": "arm64"},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal indexBlob: %v", err)
	}
	rootDigest := "sha256:" + shaHex(indexBlob)
	topIndex, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"manifests": []map[string]any{
			{
				"mediaType": "application/vnd.oci.image.index.v1+json",
				"digest":    rootDigest,
				"size":      len(indexBlob),
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal topIndex: %v", err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	entries := []struct {
		name string
		data []byte
	}{
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", topIndex},
		{"blobs/sha256/" + strings.TrimPrefix(rootDigest, "sha256:"), indexBlob},
	}
	for _, e := range entries {
		hdr := &tar.Header{
			Name: e.name,
			Mode: 0o644,
			Size: int64(len(e.data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if _, err := tw.Write(e.data); err != nil {
			t.Fatalf("tar write %s: %v", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	infratest.WriteFile(t, path, buf.Bytes(), 0o644)
	return rootDigest, children, shaHex(buf.Bytes())
}

func sharedAutoMultiImageWorkspace(t testing.TB, baseDir string) (string, string) {
	t.Helper()
	workspace := filepath.Join(baseDir, "multi-consumer")
	descriptor := map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"core": map[string]any{
				"repository":  "fixture.example.invalid/product/core",
				"build_paths": []string{"services/core/Dockerfile"},
				"platforms":   []string{"linux/amd64", "linux/arm64"},
			},
			"automation": map[string]any{
				"repository":  "fixture.example.invalid/product/automation",
				"build_paths": []string{"services/automation/Dockerfile"},
				"platforms":   []string{"linux/amd64", "linux/arm64"},
			},
			"browser": map[string]any{
				"repository":  "fixture.example.invalid/product/browser",
				"build_paths": []string{"services/browser/Dockerfile"},
			},
		},
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatalf("marshal multi descriptor: %v", err)
	}
	commit := infratest.InitGitRepo(t, workspace, map[string]string{
		".keroack/images.json": string(raw),
	})
	return workspace, commit
}

func sharedAutoLayerCacheActionFixture(t testing.TB, baseDir string, symlinkAuth bool) (entry, tool, temp, auth, caPath, canaryB64 string) {
	t.Helper()
	entry, tool = sharedAutoImageAdapterFixture(t, baseDir)
	temp = filepath.Join(baseDir, "runner temp")
	if err := os.MkdirAll(temp, 0o755); err != nil {
		t.Fatalf("mkdir runner temp: %v", err)
	}
	ca := filepath.Join(baseDir, "harbor-ca.crt")
	infratest.WriteText(t, ca, "-----BEGIN CERTIFICATE-----\n")
	canaryRaw := "cache-robot:fake-canary-secret"
	canaryB64 = base64.StdEncoding.EncodeToString([]byte(canaryRaw))
	realAuth := filepath.Join(baseDir, "projected-secret.json")
	infratest.WriteJSON(t, realAuth, map[string]any{
		"auths": map[string]any{
			"registry.example.invalid:18443": map[string]any{"auth": canaryB64},
		},
	})
	if symlinkAuth {
		auth = filepath.Join(baseDir, "config.json")
		if err := os.Symlink(realAuth, auth); err != nil {
			t.Fatalf("symlink auth: %v", err)
		}
	} else {
		auth = realAuth
	}
	return entry, tool, temp, auth, infratest.PosixPath(ca), canaryB64
}

// 1. test_images_action_forwards_the_callers_elevation_and_defaults_to_never
func TestHeavySharedAutoImagesActionForwardsTheCallersElevationAndDefaultsToNever(t *testing.T) {
	t.Parallel()
	runner := sharedAutoNewRunner(t)
	opts := sharedAutoRunStepsOpts{
		selected: func(step map[string]any) bool { return step["name"] == "Provision the image tools" },
		outputs:  map[string]map[string]string{"prepare": {"present": "true", "client": "docker"}},
	}
	for _, elevation := range []map[string]string{{}, {"elevation": "never"}, {"elevation": "allow"}} {
		provisioned := sharedAutoRunSteps(t, runner, "images", elevation, opts)
		if provisioned.exitCode != 0 {
			t.Fatalf("elevation %v failed (exit %d): %s", elevation, provisioned.exitCode, provisioned.stderr)
		}
	}
	var gotTail [][]string
	for _, install := range runner.installs(t) {
		fields := strings.Fields(install)
		gotTail = append(gotTail, fields[len(fields)-2:])
	}
	wantTail := [][]string{
		{"--elevation", "never"},
		{"--elevation", "never"},
		{"--elevation", "allow"},
	}
	if !reflect.DeepEqual(gotTail, wantTail) {
		t.Fatalf("install elevation tails = %#v, want %#v", gotTail, wantTail)
	}
	if reqs := runner.privilegeRequests(t); len(reqs) != 0 {
		t.Fatalf("unexpected privilege requests: %v", reqs)
	}
	if err := os.Remove(runner.env["ENGINE_LOG"]); err != nil {
		t.Fatalf("remove ENGINE_LOG: %v", err)
	}
	refused := sharedAutoRunSteps(t, runner, "images", map[string]string{"elevation": "ask"}, opts)
	if refused.exitCode != 2 || refused.failed != "Provision the image tools" {
		t.Fatalf("refused = (%d, %q), want (2, %q)", refused.exitCode, refused.failed, "Provision the image tools")
	}
	if calls := runner.engineCalls(t); len(calls) != 0 {
		t.Fatalf("expected no engine calls on refused elevation, got %v", calls)
	}
}

// 2. test_no_workflow_or_shared_action_changes_a_hosts_policy (LIGHT)
func TestSharedAutoNoWorkflowOrSharedActionChangesAHostsPolicy(t *testing.T) {
	t.Parallel()
	policyRe := regexp.MustCompile(`sysctl|apparmor`)
	paths := []string{
		".github/workflows/quality.yaml",
		".github/actions/bake/action.yaml",
		".github/actions/images/action.yaml",
		"scaffold/templates/toolchain/bake/.github/workflows/quality.yaml",
		"scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
	}
	var changes [][2]string
	for _, rel := range paths {
		doc := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, filepath.FromSlash(rel)))
		var steps []any
		if runs, ok := doc["runs"].(map[string]any); ok {
			steps, _ = runs["steps"].([]any)
		} else if jobs, ok := doc["jobs"].(map[string]any); ok {
			for _, rawJob := range jobs {
				job, _ := rawJob.(map[string]any)
				jobSteps, _ := job["steps"].([]any)
				steps = append(steps, jobSteps...)
			}
		}
		for _, rawStep := range steps {
			step, _ := rawStep.(map[string]any)
			runText, _ := step["run"].(string)
			if policyRe.MatchString(runText) {
				changes = append(changes, [2]string{rel, fmt.Sprint(step["name"])})
			}
		}
	}
	if len(changes) != 0 {
		t.Fatalf("host policy changes found in workflows/actions: %v", changes)
	}
}

// 3. test_image_action_runs_its_own_cli_and_publishes_receipt (5 items)
func TestHeavySharedAutoImageActionRunsItsOwnCLIAndPublishesReceipt(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	baseEnv := map[string]string{
		"CLIENT":           "docker",
		"COMMIT_OID":       commit,
		"GIT_REF":          "refs/heads/main",
		"LOCAL_REPOSITORY": "",
	}
	expectedArgs := []string{
		"build",
		"--repository-root", "/consumer with spaces",
		"--descriptor", ".keroack/images.json",
		"--commit-oid", commit,
		"--git-ref", "refs/heads/main",
		"--policy", "local",
		"--publish", "false",
		"--container-client", "docker",
	}
	cases := []struct {
		name      string
		payload   string
		cliStatus int
		accepted  bool
	}{
		{"not-json-0-False", "not-json", 0, false},
		{"proposed-23-False", `{"schema":1,"images":{},"result":"proposed"}`, 23, false},
		{"valid-schema-1-0-True", `{"schema":1,"images":{}}`, 0, true},
		{"schema-2-0-False", `{"schema":2,"images":{}}`, 0, false},
		{"images-array-0-False", `{"schema":1,"images":[]}`, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			root := filepath.Join(base, "action checkout with spaces")
			actionPath := filepath.Join(root, ".github", "actions", "images")
			entry := filepath.Join(actionPath, "build.sh")
			sharedAutoCopyFile(t, infratest.RepoPath(t, ".github", "actions", "images", "build.sh"), entry)
			toolPath := filepath.Join(root, "tools", "cmd", "images", "build.sh")
			infratest.WriteExecutable(t, toolPath, `#!/bin/bash
set -euo pipefail
printf '%s\n' "$@" > "$ARGUMENT_LOG"
while [[ "$1" != --output ]]; do shift; done
printf '%s\n' "$CLI_RECEIPT" > "$2"
exit "$CLI_STATUS"
`)
			output := filepath.Join(base, "output")
			logPath := filepath.Join(base, "arguments")
			env := sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{
				"ACT":                "",
				"GITHUB_WORKSPACE":   "/consumer with spaces",
				"GITHUB_ACTION_PATH": infratest.PosixPath(actionPath),
				"RUNNER_TEMP":        infratest.PosixPath(base),
				"GITHUB_OUTPUT":      infratest.PosixPath(output),
				"ARGUMENT_LOG":       logPath,
				"CLI_RECEIPT":        tc.payload,
				"CLI_STATUS":         fmt.Sprintf("%d", tc.cliStatus),
			}))
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: env}, entry)
			arguments := sharedAutoReadLines(t, logPath)
			if len(arguments) < 2 || !slices.Equal(arguments[:len(arguments)-2], expectedArgs) {
				t.Fatalf("arguments[:-2] = %#v, want %#v", arguments, expectedArgs)
			}
			if arguments[len(arguments)-2] != "--output" {
				t.Fatalf("arguments[-2] = %q, want --output", arguments[len(arguments)-2])
			}
			receipt := infratest.PathFromBash(t, arguments[len(arguments)-1], base)
			if !filepath.IsAbs(receipt) {
				t.Fatalf("receipt path %q is not absolute", receipt)
			}
			if !tc.accepted {
				if tc.cliStatus != 0 {
					if res.ExitCode != tc.cliStatus {
						t.Fatalf("exit = %d, want %d", res.ExitCode, tc.cliStatus)
					}
				} else if res.ExitCode == 0 {
					t.Fatalf("expected non-zero exit code for rejected payload %q", tc.payload)
				}
				if data, err := os.ReadFile(output); err == nil && len(data) != 0 {
					t.Fatalf("expected empty or absent output, got %q", string(data))
				}
				if _, err := os.Stat(receipt); !os.IsNotExist(err) {
					t.Fatalf("receipt %s should not exist on rejection", receipt)
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("expected success, got exit %d: %s", res.ExitCode, res.Stderr)
			}
			wantOut := map[string]string{"receipt": arguments[len(arguments)-1]}
			if got := infratest.ParseGitHubFile(t, output); !reflect.DeepEqual(got, wantOut) {
				t.Fatalf("GITHUB_OUTPUT = %#v, want %#v", got, wantOut)
			}
			if got := infratest.ReadText(t, receipt); got != tc.payload+"\n" {
				t.Fatalf("receipt = %q, want %q", got, tc.payload+"\n")
			}
		})
	}
}

// 4. test_image_action_copies_its_receipt_where_local_ci_asks (6 items)
func TestHeavySharedAutoImageActionCopiesItsReceiptWhereLocalCIAsks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		act   string
		fault string
	}{
		{"true-none", "true", ""},
		{"empty-none", "", ""},
		{"true-append", "true", "append"},
		{"true-append-eof", "true", "append-eof"},
		{"true-rename", "true", "rename"},
		{"true-rename-signal", "true", "rename-signal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			actionPath := filepath.Join(base, "infra", ".github", "actions", "images")
			entry := filepath.Join(actionPath, "build.sh")
			sharedAutoCopyFile(t, infratest.RepoPath(t, ".github", "actions", "images", "build.sh"), entry)
			tool := filepath.Join(base, "infra", "tools", "cmd", "images", "build.sh")
			infratest.WriteExecutable(t, tool, `#!/bin/bash
while [[ "$1" != --output ]]; do shift; done
printf "%s" "$2" > "$RECEIPT_PATH"
printf '%s\n' '{"schema":1,"images":{}}' > "$2"
`)
			workspace := filepath.Join(base, "consumer")
			if err := os.MkdirAll(workspace, 0o755); err != nil {
				t.Fatalf("mkdir workspace: %v", err)
			}
			copyPath := filepath.Join(workspace, ".qualification", "act", "images.json")
			output := filepath.Join(base, "output")
			fixtureTools := filepath.Join(base, "fixture tools")
			if err := os.MkdirAll(fixtureTools, 0o755); err != nil {
				t.Fatalf("mkdir fixtureTools: %v", err)
			}
			marker := filepath.Join(base, "fault-fired")
			receiptPath := filepath.Join(base, "receipt-path")
			quotedMarker := infratest.ShellQuote(infratest.PosixPath(marker))
			if tc.fault == "append-eof" || tc.fault == "rename" || tc.fault == "rename-signal" {
				infratest.WriteFile(t, output, sharedAutoPriorOutput, 0o644)
			}
			if tc.fault != "" {
				infratest.WriteFile(t, copyPath, []byte("prior act receipt"), 0o644)
				if tc.fault == "append" || tc.fault == "append-eof" {
					infratest.WriteStub(t, fixtureTools, "cat",
						fmt.Sprintf("#!/bin/bash\nhead -c 8 | tee -- %s\nexit 74\n", quotedMarker))
				} else {
					move := infratest.BashFixtureCommand(t, "mv", base)
					infratest.WriteStub(t, fixtureTools, "mv", fmt.Sprintf(`#!/bin/bash
set -euo pipefail
touch -- %s
if [[ %s == rename ]]; then exit 75; fi
%s "$@"
interrupt_at_handoff
`, quotedMarker, infratest.ShellQuote(tc.fault), move))
				}
			}
			env := sharedAutoCleanEnv(t, map[string]string{
				"ACT":                   tc.act,
				"KEROACK_IMAGE_RECEIPT": ".qualification/act/images.json",
				"GITHUB_WORKSPACE":      infratest.PosixPath(workspace),
				"GITHUB_ACTION_PATH":    infratest.PosixPath(actionPath),
				"RUNNER_TEMP":           infratest.PosixPath(base),
				"GITHUB_OUTPUT":         infratest.PosixPath(output),
				"RECEIPT_PATH":          infratest.PosixPath(receiptPath),
				"PATH":                  fixtureTools + string(os.PathListSeparator) + os.Getenv("PATH"),
				"CLIENT":                "docker",
				"COMMIT_OID":            strings.Repeat("a", 40),
				"GIT_REF":               "refs/heads/main",
			})
			if tc.fault == "rename-signal" {
				infratest.InterruptBash(t, entry, nil, workspace, env, 0, func() {
					if staging := sharedAutoGlob(t, filepath.Join(filepath.Dir(copyPath), ".keroack-receipt.*")); len(staging) != 0 {
						t.Fatalf("unexpected staging files: %v", staging)
					}
					sharedAutoAssertJSONValueEqual(t, infratest.ReadJSON[any](t, copyPath), `{"schema": 1, "images": {}}`)
					wantOut := map[string]string{
						"prior":   "é=kept",
						"receipt": infratest.ReadText(t, receiptPath),
					}
					if got := infratest.ParseGitHubFile(t, output); !reflect.DeepEqual(got, wantOut) {
						t.Fatalf("handoff output = %#v, want %#v", got, wantOut)
					}
				})
			} else {
				res := infratest.TryBash(t, infratest.CmdOptions{Dir: workspace, FullEnv: env}, entry)
				if tc.fault != "" {
					if res.ExitCode == 0 {
						t.Fatalf("expected failure for fault %q", tc.fault)
					}
				} else if res.ExitCode != 0 {
					t.Fatalf("unexpected failure (exit %d): %s", res.ExitCode, res.Stderr)
				}
			}
			if tc.fault != "" {
				if info, err := os.Stat(marker); err != nil || info.IsDir() {
					t.Fatalf("fault marker did not fire: %v", err)
				}
			}
			if tc.fault == "append" || tc.fault == "append-eof" || tc.fault == "rename" {
				if got, err := os.ReadFile(copyPath); err != nil || !bytes.Equal(got, []byte("prior act receipt")) {
					t.Fatalf("prior act receipt altered: %q (err=%v)", got, err)
				}
				if tc.fault == "append" {
					if _, err := os.Stat(output); !os.IsNotExist(err) {
						t.Fatalf("output should not exist after append fault")
					}
				} else {
					if got, err := os.ReadFile(output); err != nil || !bytes.Equal(got, sharedAutoPriorOutput) {
						t.Fatalf("prior output altered: %q", got)
					}
				}
				if tc.fault == "append" || tc.fault == "append-eof" {
					wantMarker := []byte("receipt=")
					if tc.fault == "append-eof" {
						wantMarker = []byte("\nreceipt")
					}
					if got, err := os.ReadFile(marker); err != nil || !bytes.Equal(got, wantMarker) {
						t.Fatalf("marker = %q, want %q", got, wantMarker)
					}
				}
				if leftovers := sharedAutoGlob(t, filepath.Join(base, "keroack-images.*.json")); len(leftovers) != 0 {
					t.Fatalf("leftover receipts: %v", leftovers)
				}
				entries, err := os.ReadDir(filepath.Dir(copyPath))
				if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(copyPath) {
					t.Fatalf("unexpected copy parent contents: %v", entries)
				}
				return
			}
			outputs := infratest.ParseGitHubFile(t, output)
			if tc.fault == "rename-signal" && outputs["prior"] != "é=kept" {
				t.Fatalf("missing prior output: %#v", outputs)
			}
			receipt := infratest.PathFromBash(t, outputs["receipt"], base)
			if sharedAutoResolved(filepath.Dir(receipt)) != sharedAutoResolved(base) {
				t.Fatalf("receipt parent %q != %q", filepath.Dir(receipt), base)
			}
			expectedOut := map[string]string{"receipt": infratest.ReadText(t, receiptPath)}
			if tc.fault == "rename-signal" {
				expectedOut["prior"] = "é=kept"
			}
			if !reflect.DeepEqual(outputs, expectedOut) {
				t.Fatalf("outputs = %#v, want %#v", outputs, expectedOut)
			}
			sharedAutoAssertJSONValueEqual(t, infratest.ReadJSON[any](t, receipt), `{"schema": 1, "images": {}}`)
			copyInfo, copyErr := os.Stat(copyPath)
			copyExists := copyErr == nil && !copyInfo.IsDir()
			if copyExists != (tc.act == "true") {
				t.Fatalf("copy exists = %v, want %v", copyExists, tc.act == "true")
			}
			if tc.act != "" {
				receiptBytes, _ := os.ReadFile(receipt)
				copyBytes, _ := os.ReadFile(copyPath)
				if !bytes.Equal(copyBytes, receiptBytes) {
					t.Fatalf("copy bytes differ from receipt bytes")
				}
				bash := infratest.RequireBash(t)
				modes := infratest.RunCmd(t, infratest.CmdOptions{Dir: base},
					bash, "-c", `stat -c "%a" -- "$@"`, "bash", infratest.PosixPath(receipt), infratest.PosixPath(copyPath))
				if got := sharedAutoSplitLines(modes.Stdout); !slices.Equal(got, []string{"600", "644"}) {
					t.Fatalf("modes = %v, want [600 644]", got)
				}
			}
		})
	}
}

// 5. test_shared_action_selects_remote_export_for_a_declared_dual_image (2 items)
func TestHeavySharedAutoSharedActionSelectsRemoteExportForADeclaredDualImage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id  string
		act bool
	}{
		{"remote", false},
		{"act", true},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			workspace := filepath.Join(base, "consumer")
			infratest.InitGitRepo(t, workspace, nil)
			infratest.WriteJSON(t, filepath.Join(workspace, ".keroack", "images.json"), map[string]any{
				"schema":    1,
				"bake_file": "docker-bake.json",
				"images": map[string]any{
					"api": map[string]any{
						"repository":  "fixture.example.invalid/product/api",
						"build_paths": []string{"Dockerfile"},
						"platforms":   []string{"linux/amd64", "linux/arm64"},
					},
				},
			})
			infratest.GitCommitAll(t, workspace, "declare a dual image")
			output := filepath.Join(base, "output")
			actionPath := infratest.RepoPath(t, ".github", "actions", "images")
			actStr := "false"
			if tc.act {
				actStr = "true"
			}
			env := sharedAutoCleanEnv(t, map[string]string{
				"ACT":                actStr,
				"GITHUB_ACTION_PATH": infratest.PosixPath(actionPath),
				"GITHUB_OUTPUT":      infratest.PosixPath(output),
				"GITHUB_REF":         "refs/heads/main",
			})
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: workspace, FullEnv: env}, filepath.Join(actionPath, "prepare.sh"))
			outputs := map[string]string{}
			if _, err := os.Stat(output); err == nil {
				outputs = infratest.ParseGitHubFile(t, output)
			}
			if tc.act {
				if res.ExitCode == 0 {
					t.Fatalf("expected failure under act for dual image")
				}
				if !strings.Contains(res.Stderr, "requires the remote OCI exporter") {
					t.Fatalf("stderr missing expected diagnostic:\n%s", res.Stderr)
				}
				if _, ok := outputs["present"]; ok {
					t.Fatalf("unexpected present output: %v", outputs)
				}
			} else {
				if res.ExitCode != 0 {
					t.Fatalf("prepare.sh failed: %s", res.Stderr)
				}
				if outputs["client"] != "remote" || outputs["present"] != "true" {
					t.Fatalf("outputs = %#v, want client=remote present=true", outputs)
				}
			}
		})
	}
}

// 6. test_on_the_estate_runners_the_action_exports_into_its_own_directory (5 items)
func TestHeavySharedAutoOnTheEstateRunnersTheActionExportsIntoItsOwnDirectory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id     string
		client string
		prior  []byte
	}{
		{"new-remote", "remote", nil},
		{"new-docker", "docker", nil},
		{"empty", "remote", []byte{}},
		{"lf", "remote", append(slices.Clone(sharedAutoPriorOutput), '\n')},
		{"eof", "remote", slices.Clone(sharedAutoPriorOutput)},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			entry, tool := sharedAutoImageAdapterFixture(t, base)
			infratest.WriteExecutable(t, tool, `#!/bin/bash
printf "%s\n" "$@" > "$ARGUMENT_LOG"
printf "%s\n" "$DOCKER_AUTH_CONFIG" > "$AUTH_LOG"
while [[ "$1" != --output ]]; do shift; done
archive="${2%/*}/api.oci.tar"
if [[ "$CLIENT" == remote ]]; then printf 'archive bytes' > "$archive"; fi
sha="$(printf 'archive bytes' | sha256sum)"
printf '{"schema":1,"images":{"api":{}},"export":{"archives":{"api":{"sha256":"%s"}}}}\n' \
  "${sha%% *}" > "$2"
`)
			temp := filepath.Join(base, "runner temp")
			if err := os.MkdirAll(temp, 0o755); err != nil {
				t.Fatalf("mkdir runner temp: %v", err)
			}
			output := filepath.Join(base, "output")
			if tc.prior != nil {
				infratest.WriteFile(t, output, tc.prior, 0o644)
			}
			workspace, commit := sharedAutoActionWorkspace(t, base)
			authConfig := `{"auths":{"fixture.example.invalid":{}}}`
			overrides := infratest.JQWindowsStdoutEnv(t, base, map[string]string{
				"ACT":                "",
				"CLIENT":             tc.client,
				"BUILDKIT_HOST":      "tcp://127.0.0.1:1234",
				"RUNNER_TEMP":        infratest.PosixPath(temp),
				"GITHUB_WORKSPACE":   infratest.PosixPath(workspace),
				"GITHUB_ACTION_PATH": infratest.PosixPath(filepath.Dir(entry)),
				"GITHUB_OUTPUT":      infratest.PosixPath(output),
				"ARGUMENT_LOG":       infratest.PosixPath(filepath.Join(base, "arguments")),
				"AUTH_LOG":           infratest.PosixPath(filepath.Join(base, "ordinary-auth")),
				"DOCKER_AUTH_CONFIG": authConfig,
				"COMMIT_OID":         commit,
				"GIT_REF":            "refs/heads/main",
				"LOCAL_REPOSITORY":   "",
			})
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: sharedAutoCleanEnv(t, overrides)}, entry)
			if runtime.GOOS != "windows" {
				if info, err := os.Stat(filepath.Join(base, "jq text output", "translated")); err != nil || info.IsDir() {
					t.Fatalf("expected jq windows stdout translated marker: %v", err)
				}
			}
			if res.ExitCode != 0 {
				t.Fatalf("build.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			if got := strings.TrimSpace(infratest.ReadText(t, filepath.Join(base, "ordinary-auth"))); got != authConfig {
				t.Fatalf("ordinary-auth = %q, want %q", got, authConfig)
			}
			arguments := sharedAutoReadLines(t, filepath.Join(base, "arguments"))
			if len(arguments) < 1 || (len(arguments)-1)%2 != 0 {
				t.Fatalf("unexpected arguments parity: %v", arguments)
			}
			given := map[string]string{}
			for i := 1; i < len(arguments); i += 2 {
				given[arguments[i]] = arguments[i+1]
			}
			outputs := infratest.ParseGitHubFile(t, output)
			outBytes, err := os.ReadFile(output)
			if err != nil {
				t.Fatalf("read output: %v", err)
			}
			wantPrefix := tc.prior
			if len(wantPrefix) == 0 {
				wantPrefix = []byte("receipt=")
			}
			if !bytes.HasPrefix(outBytes, wantPrefix) {
				t.Fatalf("output %q does not start with %q", outBytes, wantPrefix)
			}
			directory := filepath.Join(temp, "keroack-images")
			if tc.client == "docker" {
				if _, ok := outputs["archive"]; ok {
					t.Fatalf("unexpected archive output for docker client: %v", outputs)
				}
				if _, ok := given["--export-directory"]; ok {
					t.Fatalf("unexpected --export-directory for docker client: %v", given)
				}
				return
			}
			expectedFlags := map[string]string{
				"--container-client": "remote",
				"--buildkit-host":    "tcp://127.0.0.1:1234",
				"--export-directory": infratest.PosixPath(directory),
				"--buildx-binary":    "/usr/local/lib/docker/cli-plugins/docker-buildx",
				"--policy":           "local",
				"--publish":          "false",
				"--output":           infratest.PosixPath(filepath.Join(directory, "images-receipt.json")),
			}
			for flag, want := range expectedFlags {
				if given[flag] != want {
					t.Fatalf("flag %s = %q, want %q", flag, given[flag], want)
				}
			}
			archivesJSON, _ := json.Marshal(map[string]string{"api": infratest.PosixPath(filepath.Join(directory, "api.oci.tar"))})
			wantOutputs := map[string]string{
				"receipt":  infratest.PosixPath(filepath.Join(directory, "images-receipt.json")),
				"archive":  infratest.PosixPath(filepath.Join(directory, "api.oci.tar")),
				"archives": string(archivesJSON),
			}
			if len(tc.prior) > 0 {
				wantOutputs["prior"] = "é=kept"
			}
			if !reflect.DeepEqual(outputs, wantOutputs) {
				t.Fatalf("outputs:\ngot:  %#v\nwant: %#v", outputs, wantOutputs)
			}
			if info, err := os.Stat(infratest.PathFromBash(t, outputs["receipt"], base)); err != nil || info.IsDir() {
				t.Fatalf("receipt missing: %v", err)
			}
			archiveBytes, err := os.ReadFile(infratest.PathFromBash(t, outputs["archive"], base))
			if err != nil || !bytes.Equal(archiveBytes, []byte("archive bytes")) {
				t.Fatalf("archive bytes = %q (err=%v), want 'archive bytes'", archiveBytes, err)
			}
		})
	}
}

// 7. test_remote_action_exports_multiple_images_and_target_subsets (4 items)
func TestHeavySharedAutoRemoteActionExportsMultipleImagesAndTargetSubsets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id              string
		targets         string
		expectedTargets []string
		corruptTarget   string
	}{
		{"all-mixed", "", []string{"automation", "browser", "core"}, ""},
		{"single-subset", "core", []string{"core"}, ""},
		{"multi-subset", "core browser", []string{"browser", "core"}, ""},
		{"rollback-on-corrupt-dual", "", []string{"automation", "browser", "core"}, "automation"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			entry, tool := sharedAutoImageAdapterFixture(t, base)
			infraRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(entry))))
			sharedAutoCopyFile(t, infratest.RepoPath(t, "tools", "cmd", "images", "dual-receipt.jq"), filepath.Join(infraRoot, "tools", "cmd", "images", "dual-receipt.jq"))
			sharedAutoCopyFile(t, infratest.RepoPath(t, "tools", "cmd", "images", "descriptor.jq"), filepath.Join(infraRoot, "tools", "cmd", "images", "descriptor.jq"))
			workspace, commit := sharedAutoMultiImageWorkspace(t, base)
			temp := filepath.Join(base, "runner temp")
			if err := os.MkdirAll(temp, 0o755); err != nil {
				t.Fatalf("mkdir temp: %v", err)
			}
			output := filepath.Join(base, "output")
			argLog := filepath.Join(base, "args.json")
			premade := filepath.Join(base, "premade")
			if err := os.MkdirAll(premade, 0o755); err != nil {
				t.Fatalf("mkdir premade: %v", err)
			}
			dualMeta := map[string]any{}
			for _, name := range []string{"automation", "core"} {
				rootDigest, children, archiveSHA := sharedAutoWriteDualOCITar(t, filepath.Join(premade, name+".oci.tar"), name)
				dualMeta[name] = map[string]any{"digest": rootDigest, "children": children, "sha256": archiveSHA}
			}
			browserBytes := []byte("browser single archive")
			infratest.WriteFile(t, filepath.Join(premade, "browser.oci.tar"), browserBytes, 0o644)
			browserSum := sha256.Sum256(browserBytes)
			browserSHA := hex.EncodeToString(browserSum[:])
			dualMetaPath := filepath.Join(premade, "dual_meta.json")
			infratest.WriteJSON(t, dualMetaPath, dualMeta)

			// Pure bash+jq fake CLI reproducing the exact receipt and archive export contract.
			infratest.WriteExecutable(t, tool, fmt.Sprintf(`#!/bin/bash
set -euo pipefail
jq -nc '$ARGS.positional' --args -- "$@" > "$ARGUMENT_LOG"
selected=()
receipt_path=""
export_dir=""
while (( $# > 0 )); do
  case "$1" in
    --target) selected+=("$2"); shift 2 ;;
    --output) receipt_path="$2"; shift 2 ;;
    --export-directory) export_dir="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if (( ${#selected[@]} == 0 )); then
  selected=(automation browser core)
fi
premade=%s
printf 'unrelated' > "$export_dir/keep-unrelated.oci.tar"
for name in "${selected[@]}"; do
  cp -- "$premade/$name.oci.tar" "$export_dir/$name.oci.tar"
done
jq -n \
  --arg commit %s \
  --arg browser_sha %s \
  --arg corrupt "${CORRUPT_TARGET:-}" \
  --slurpfile dual_meta %s \
'($dual_meta[0]) as $dm |
  reduce $ARGS.positional[] as $name ({images:{}, archives:{}};
    if ($dm | has($name)) then
      .images[$name] = {
        repository: ("fixture.example.invalid/product/" + $name),
        container_client: "remote",
        source: "built",
        published: false,
        digest: null,
        reference: null,
        platforms: ["linux/amd64", "linux/arm64"]
      } |
      .archives[$name] = ($dm[$name] | if $name == $corrupt then .sha256 = ("0" * 64) else . end)
    else
      .images[$name] = {
        repository: ("fixture.example.invalid/product/" + $name),
        container_client: "remote",
        source: "built",
        published: false,
        digest: null,
        reference: null,
        platform: "linux/amd64"
      } |
      .archives[$name] = {digest: ("sha256:" + ("b" * 64)), sha256: $browser_sha}
    end
  ) |
  {
    schema: 1,
    source_commit: $commit,
    git_ref: "refs/heads/main",
    images: .images,
    export: {buildkit: "v0.25.0", archives: .archives}
  }' --args -- "${selected[@]}" > "$receipt_path"
`, infratest.ShellQuote(infratest.PosixPath(premade)), infratest.ShellQuote(commit), infratest.ShellQuote(browserSHA), infratest.ShellQuote(infratest.PosixPath(dualMetaPath))))

			env := sharedAutoCleanEnv(t, map[string]string{
				"ACT":                "",
				"CLIENT":             "remote",
				"BUILDKIT_HOST":      "tcp://127.0.0.1:1234",
				"RUNNER_TEMP":        infratest.PosixPath(temp),
				"GITHUB_WORKSPACE":   infratest.PosixPath(workspace),
				"GITHUB_ACTION_PATH": infratest.PosixPath(filepath.Dir(entry)),
				"GITHUB_OUTPUT":      infratest.PosixPath(output),
				"ARGUMENT_LOG":       infratest.PosixPath(argLog),
				"COMMIT_OID":         commit,
				"GIT_REF":            "refs/heads/main",
				"LOCAL_REPOSITORY":   "",
				"TARGETS":            tc.targets,
				"CORRUPT_TARGET":     tc.corruptTarget,
			})
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: env}, entry)
			directory := filepath.Join(temp, "keroack-images")
			if tc.corruptTarget != "" {
				if res.ExitCode == 0 {
					t.Fatalf("expected failure for corrupt target %q", tc.corruptTarget)
				}
				if data, err := os.ReadFile(output); err == nil && len(data) != 0 {
					t.Fatalf("expected empty or absent output on rollback, got %q", string(data))
				}
				entries, err := os.ReadDir(directory)
				if err != nil {
					t.Fatalf("readdir %s: %v", directory, err)
				}
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				slices.Sort(names)
				if !slices.Equal(names, []string{"keep-unrelated.oci.tar"}) {
					t.Fatalf("directory after rollback = %v, want [keep-unrelated.oci.tar]", names)
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("build.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			cliArgs := infratest.ReadJSON[[]string](t, argLog)
			var forwarded []string
			for i, a := range cliArgs {
				if a == "--target" && i+1 < len(cliArgs) {
					forwarded = append(forwarded, cliArgs[i+1])
				}
			}
			var wantForwarded []string
			if tc.targets != "" {
				wantForwarded = tc.expectedTargets
			}
			if !slices.Equal(forwarded, wantForwarded) {
				t.Fatalf("forwarded targets = %v, want %v", forwarded, wantForwarded)
			}
			outputs := infratest.ParseGitHubFile(t, output)
			expectedMap := map[string]string{}
			for _, name := range tc.expectedTargets {
				expectedMap[name] = infratest.PosixPath(filepath.Join(directory, name+".oci.tar"))
			}
			if outputs["receipt"] != infratest.PosixPath(filepath.Join(directory, "images-receipt.json")) {
				t.Fatalf("receipt = %q", outputs["receipt"])
			}
			var gotArchives map[string]string
			if err := json.Unmarshal([]byte(outputs["archives"]), &gotArchives); err != nil {
				t.Fatalf("unmarshal archives output %q: %v", outputs["archives"], err)
			}
			if !reflect.DeepEqual(gotArchives, expectedMap) {
				t.Fatalf("archives = %#v, want %#v", gotArchives, expectedMap)
			}
			wantArchive := ""
			if len(tc.expectedTargets) == 1 {
				wantArchive = expectedMap[tc.expectedTargets[0]]
			}
			if outputs["archive"] != wantArchive {
				t.Fatalf("archive = %q, want %q", outputs["archive"], wantArchive)
			}
		})
	}
}

// 8. test_remote_prepare_sync_initializes_only_selected_whole_submodules
func TestHeavySharedAutoRemotePrepareSyncInitializesOnlySelectedWholeSubmodules(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	publicDep := filepath.Join(base, "public-dep")
	infratest.InitGitRepo(t, publicDep, map[string]string{"lib.rs": "pub fn ok() {}\n"})
	depCommit := strings.TrimSpace(infratest.Git(t, publicDep, "rev-parse", "HEAD").Stdout)
	infraPin := strings.Repeat("a", 40)
	consumer := filepath.Join(base, "consumer")
	descRaw, _ := json.Marshal(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"core": map[string]any{
				"repository":  "fixture.example.invalid/p/core",
				"build_paths": []string{"core/Dockerfile"},
			},
			"browser": map[string]any{
				"repository":  "fixture.example.invalid/p/browser",
				"build_paths": []string{"browser/Dockerfile", "third_party/public/dep"},
			},
		},
	})
	infratest.InitGitRepo(t, consumer, map[string]string{
		"core/Dockerfile":      "FROM scratch\n",
		"browser/Dockerfile":   "FROM scratch\n",
		".keroack/images.json": string(descRaw),
	})
	infratest.Git(t, consumer, "-c", "protocol.file.allow=always", "submodule", "add", "-q", infratest.PosixPath(publicDep), "third_party/public/dep")
	infratest.Git(t, consumer, "update-index", "--add", "--cacheinfo", "160000,"+infraPin+",third_party/keroack/infra")
	infratest.Git(t, consumer, "config", "-f", ".gitmodules", "submodule.keroack/infra.path", "third_party/keroack/infra")
	infratest.Git(t, consumer, "config", "-f", ".gitmodules", "submodule.keroack/infra.url", infratest.PosixPath(filepath.Join(base, "nonexistent-private-infra.git")))
	infratest.Git(t, consumer, "add", ".gitmodules")
	infratest.Git(t, consumer, "commit", "-qm", "add public and private submodules")
	infratest.Git(t, consumer, "submodule", "deinit", "-f", "--", "third_party/public/dep")

	actionPath := infratest.RepoPath(t, ".github", "actions", "images")
	prepareSh := filepath.Join(actionPath, "prepare.sh")
	baseEnv := map[string]string{
		"ACT":                "",
		"ACTION_REF":         infraPin,
		"GITHUB_ACTION_PATH": infratest.PosixPath(actionPath),
		"GIT_ALLOW_PROTOCOL": "file",
	}

	// Wrong ACTION_REF fails pin check before touching any submodule.
	badPin := infratest.TryBash(t, infratest.CmdOptions{
		Dir:     consumer,
		FullEnv: sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{"ACTION_REF": strings.Repeat("b", 40), "TARGETS": "browser"})),
	}, prepareSh, "--sync")
	if badPin.ExitCode == 0 {
		t.Fatalf("expected failure for wrong ACTION_REF")
	}
	if !strings.Contains(badPin.Stderr, "pin the action to the gitlink") {
		t.Fatalf("stderr missing pin diagnostic:\n%s", badPin.Stderr)
	}
	if _, err := os.Stat(filepath.Join(consumer, "third_party", "public", "dep", "lib.rs")); !os.IsNotExist(err) {
		t.Fatalf("public dep should not be initialized on bad pin")
	}

	// Selecting only core skips all submodule clones.
	coreOnly := infratest.TryBash(t, infratest.CmdOptions{
		Dir:     consumer,
		FullEnv: sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{"TARGETS": "core"})),
	}, prepareSh, "--sync")
	if coreOnly.ExitCode != 0 {
		t.Fatalf("core-only sync failed: %s", coreOnly.Stderr)
	}
	if _, err := os.Stat(filepath.Join(consumer, "third_party", "public", "dep", "lib.rs")); !os.IsNotExist(err) {
		t.Fatalf("public dep should not be initialized for core target")
	}
	if _, err := os.Stat(filepath.Join(consumer, "third_party", "keroack", "infra", ".git")); !os.IsNotExist(err) {
		t.Fatalf("private infra must never be cloned")
	}

	// Selecting all targets clones ONLY third_party/public/dep, never private infra.
	syncAll := infratest.TryBash(t, infratest.CmdOptions{
		Dir:     consumer,
		FullEnv: sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{"TARGETS": ""})),
	}, prepareSh, "--sync")
	if syncAll.ExitCode != 0 {
		t.Fatalf("sync-all failed: %s", syncAll.Stderr)
	}
	if info, err := os.Stat(filepath.Join(consumer, "third_party", "public", "dep", "lib.rs")); err != nil || info.IsDir() {
		t.Fatalf("public dep lib.rs missing: %v", err)
	}
	if got := strings.TrimSpace(infratest.Git(t, filepath.Join(consumer, "third_party", "public", "dep"), "rev-parse", "HEAD").Stdout); got != depCommit {
		t.Fatalf("public dep HEAD = %q, want %q", got, depCommit)
	}
	if _, err := os.Stat(filepath.Join(consumer, "third_party", "keroack", "infra", ".git")); !os.IsNotExist(err) {
		t.Fatalf("private infra must never be cloned")
	}
}

// 9. test_image_action_rolls_back_after_cli_success (4 items)
func TestHeavySharedAutoImageActionRollsBackAfterCLISuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fault  string
		staged bool
	}{
		{"validation", false}, {"partial-append", false}, {"signal", false},
		{"validation", true}, {"partial-append", true}, {"signal", true}, {"auth-cleanup", true},
	} {
		fault := tc.fault
		t.Run(fmt.Sprintf("%s-staged-%t", fault, tc.staged), func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			entry, tool, temp, auth, caPath, _ := sharedAutoLayerCacheActionFixture(t, base, false)
			workspace, commit := sharedAutoActionWorkspace(t, base)
			infratest.WriteExecutable(t, tool, `#!/bin/bash
while [[ "$1" != --output ]]; do shift; done
if [[ -n "$STAGED_RECEIPT" ]]; then
  printf 'unrelated' > "${2%/*}/other.oci.tar"
  if [[ "$FAULT" == validation ]]; then printf '{}' > "$2"; else cp -- "$STAGED_RECEIPT" "$2"; fi
  exit
fi
archive="${2%/*}/api.oci.tar"
printf 'archive bytes' > "$archive"
printf 'unrelated' > "${2%/*}/other.oci.tar"
sha="$(sha256sum < "$archive")"
if [[ "$FAULT" == validation ]]; then sha=invalid; fi
printf '{"schema":1,"images":{"api":{}},"export":{"archives":{"api":{"sha256":"%s"}}}}\n' \
  "${sha%% *}" > "$2"
`)
			fixtureTools := filepath.Join(base, "fault tools")
			if err := os.MkdirAll(fixtureTools, 0o755); err != nil {
				t.Fatalf("mkdir fixtureTools: %v", err)
			}
			marker := filepath.Join(base, "failed")
			remove := infratest.BashFixtureCommand(t, "rm", base)
			catCmd := infratest.BashFixtureCommand(t, "cat", base)
			infratest.WriteStub(t, fixtureTools, "rm", fmt.Sprintf(`#!/bin/bash
if [[ "$FAULT" == auth-cleanup && "${*: -1}" == */.keroack-layer-cache.* &&
      ! -e "$FAULT_MARKER" ]]; then
  touch -- "$FAULT_MARKER"
  exit 73
fi
exec %s "$@"
`, remove))
			infratest.WriteStub(t, fixtureTools, "cat", fmt.Sprintf(`#!/bin/bash
if [[ "$FAULT" == partial-append || "$FAULT" == signal ]]; then
  head -c 8 | tee -- "$FAULT_MARKER"
  if [[ "$FAULT" == signal ]]; then kill -TERM "$PPID"; fi
  exit 74
fi
exec %s "$@"
`, catCmd))
			output := filepath.Join(base, "command-file")
			infratest.WriteFile(t, output, sharedAutoPriorOutput, 0o644)
			overrides := map[string]string{
				"PATH":               fixtureTools + string(os.PathListSeparator) + os.Getenv("PATH"),
				"FAULT":              fault,
				"FAULT_MARKER":       infratest.PosixPath(marker),
				"ACT":                "",
				"CLIENT":             "remote",
				"BUILDKIT_HOST":      "tcp://127.0.0.1:1234",
				"RUNNER_TEMP":        infratest.PosixPath(temp),
				"GITHUB_WORKSPACE":   infratest.PosixPath(workspace),
				"GITHUB_ACTION_PATH": infratest.PosixPath(filepath.Dir(entry)),
				"GITHUB_OUTPUT":      infratest.PosixPath(output),
				"GITHUB_REPOSITORY":  "keroack/service",
				"GITHUB_EVENT_NAME":  "push",
				"COMMIT_OID":         commit,
				"GIT_REF":            "refs/heads/main",
				"STAGED_RECEIPT":     "",
			}
			if tc.staged {
				overrides["STAGED_RECEIPT"] = sharedAutoStagedReceipt(t, base, commit, "keroack/service")
				overrides["KEROACK_IMAGE_STAGE_PROJECT"] = sharedAutoStageProject
				overrides["KEROACK_LAYER_CACHE_AUTHFILE"] = infratest.PosixPath(auth)
				overrides["KEROACK_LAYER_CACHE_CA"] = caPath
			}
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: workspace, FullEnv: sharedAutoCleanEnv(t, overrides)}, entry)
			if res.ExitCode == 0 {
				t.Fatalf("expected failure for fault %q: %s", fault, res.Stderr)
			}
			if fault == "signal" && res.ExitCode != 143 {
				t.Fatalf("signal exit = %d, want 143: %s", res.ExitCode, res.Stderr)
			}
			if fault != "validation" {
				if _, err := os.Stat(marker); err != nil {
					t.Fatalf("fault marker missing for %q: %v", fault, err)
				}
			}
			if got, err := os.ReadFile(output); err != nil || !bytes.Equal(got, sharedAutoPriorOutput) {
				t.Fatalf("output not rolled back: %q", got)
			}
			if fault == "partial-append" || fault == "signal" {
				if got, err := os.ReadFile(marker); err != nil || !bytes.Equal(got, []byte("\nreceipt")) {
					t.Fatalf("marker = %q, want %q", got, "\nreceipt")
				}
			}
			if leftovers := sharedAutoGlob(t, filepath.Join(temp, ".keroack-layer-cache.*")); len(leftovers) != 0 {
				t.Fatalf("leftover layer-cache dirs: %v", leftovers)
			}
			exportDir := filepath.Join(temp, "keroack-images")
			entries, err := os.ReadDir(exportDir)
			if err != nil {
				t.Fatalf("readdir exportDir: %v", err)
			}
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			slices.Sort(names)
			if !slices.Equal(names, []string{"other.oci.tar"}) {
				t.Fatalf("export dir entries = %v, want [other.oci.tar]", names)
			}
			if got, err := os.ReadFile(filepath.Join(exportDir, "other.oci.tar")); err != nil || !bytes.Equal(got, []byte("unrelated")) {
				t.Fatalf("unrelated archive modified: %q", got)
			}
		})
	}
}

// 10. test_on_estate_runners_the_action_binds_layer_cache_privately_and_cleans_up (12 items)
func TestHeavySharedAutoOnEstateRunnersTheActionBindsLayerCachePrivatelyAndCleansUp(t *testing.T) {
	t.Parallel()
	for _, eventName := range []string{"push", "workflow_dispatch", "workflow_run"} {
		for _, restrictiveUmask := range []bool{false, true} {
			for _, symlinkAuth := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s-%t-%t", eventName, restrictiveUmask, symlinkAuth), func(t *testing.T) {
					t.Parallel()
					base := t.TempDir()
					entry, tool, temp, auth, caPath, canaryB64 := sharedAutoLayerCacheActionFixture(t, base, symlinkAuth)
					if restrictiveUmask {
						infratest.WriteText(t, entry, strings.Replace(infratest.ReadText(t, entry), "set -euo pipefail", "set -euo pipefail\numask 0777", 1))
					}
					// Pure bash+jq fake CLI capturing DOCKER_CONFIG permissions, symlink status, env scrubbing, and args.
					infratest.WriteExecutable(t, tool, `#!/bin/bash
set -euo pipefail
CONFIG_MODES="$(stat -c '%a' -- "$DOCKER_CONFIG" "$DOCKER_CONFIG/config.json")"
umask 077
is_symlink=false
[[ ! -L "$DOCKER_CONFIG/config.json" ]] || is_symlink=true
cfg_bytes="$(cat -- "$DOCKER_CONFIG/config.json")"
jq -n \
  --arg docker_config "${DOCKER_CONFIG:-}" \
  --arg config_modes "$CONFIG_MODES" \
  --argjson config_file_is_symlink "$is_symlink" \
  --arg config_bytes "$cfg_bytes" \
  --argjson docker_auth_config "$(if [[ -n "${DOCKER_AUTH_CONFIG+x}" ]]; then jq -Rn --arg v "$DOCKER_AUTH_CONFIG" '$v'; else echo null; fi)" \
  --argjson layer_cache_authfile "$(if [[ -n "${KEROACK_LAYER_CACHE_AUTHFILE+x}" ]]; then jq -Rn --arg v "$KEROACK_LAYER_CACHE_AUTHFILE" '$v'; else echo null; fi)" \
  --argjson layer_cache_ca "$(if [[ -n "${KEROACK_LAYER_CACHE_CA+x}" ]]; then jq -Rn --arg v "$KEROACK_LAYER_CACHE_CA" '$v'; else echo null; fi)" \
'{
  args: $ARGS.positional,
  docker_config: $docker_config,
  config_modes: ($config_modes | split("\n")),
  config_file_is_symlink: $config_file_is_symlink,
  config_bytes: $config_bytes,
  docker_auth_config: $docker_auth_config,
  layer_cache_authfile: $layer_cache_authfile,
  layer_cache_ca: $layer_cache_ca
}' --args -- "$@" > "$ARGUMENT_LOG"
receipt=""
while (( $# > 0 )); do
  if [[ "$1" == --output ]]; then receipt="$2"; shift 2; else shift; fi
done
cp -- "$STAGED_RECEIPT" "$receipt"
`)
					output := filepath.Join(base, "output")
					infratest.WriteFile(t, output, []byte("prior=kept\n"), 0o644)
					argLog := filepath.Join(base, "observed.json")
					workspace, commit := sharedAutoActionWorkspace(t, base)
					env := sharedAutoCleanEnv(t, map[string]string{
						"ACT":                          "",
						"CLIENT":                       "remote",
						"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
						"RUNNER_TEMP":                  infratest.PosixPath(temp),
						"GITHUB_WORKSPACE":             infratest.PosixPath(workspace),
						"GITHUB_ACTION_PATH":           infratest.PosixPath(filepath.Dir(entry)),
						"GITHUB_OUTPUT":                infratest.PosixPath(output),
						"GITHUB_REPOSITORY":            "Keroack/Demo-Service",
						"GITHUB_EVENT_NAME":            eventName,
						"ARGUMENT_LOG":                 infratest.PosixPath(argLog),
						"COMMIT_OID":                   commit,
						"GIT_REF":                      "refs/heads/main",
						"LOCAL_REPOSITORY":             "",
						"DOCKER_AUTH_CONFIG":           `{"auths":{"ambient":{}}}`,
						"STAGED_RECEIPT":               sharedAutoStagedReceipt(t, base, commit, "keroack/demo-service"),
						"KEROACK_IMAGE_STAGE_PROJECT":  sharedAutoStageProject,
						"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/estate-build-cache",
						"KEROACK_LAYER_CACHE_AUTHFILE": infratest.PosixPath(auth),
						"KEROACK_LAYER_CACHE_CA":       caPath,
					})
					res := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: env}, entry)
					if res.ExitCode != 0 {
						t.Fatalf("build.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
					}
					var observed struct {
						Args                []string `json:"args"`
						DockerConfig        string   `json:"docker_config"`
						ConfigModes         []string `json:"config_modes"`
						ConfigFileIsSymlink bool     `json:"config_file_is_symlink"`
						ConfigBytes         string   `json:"config_bytes"`
						DockerAuthConfig    *string  `json:"docker_auth_config"`
						LayerCacheAuthfile  *string  `json:"layer_cache_authfile"`
						LayerCacheCA        *string  `json:"layer_cache_ca"`
					}
					observed = infratest.ReadJSON[struct {
						Args                []string `json:"args"`
						DockerConfig        string   `json:"docker_config"`
						ConfigModes         []string `json:"config_modes"`
						ConfigFileIsSymlink bool     `json:"config_file_is_symlink"`
						ConfigBytes         string   `json:"config_bytes"`
						DockerAuthConfig    *string  `json:"docker_auth_config"`
						LayerCacheAuthfile  *string  `json:"layer_cache_authfile"`
						LayerCacheCA        *string  `json:"layer_cache_ca"`
					}](t, argLog)

					idx := slices.Index(observed.Args, "--layers-from")
					if idx < 0 || idx+1 >= len(observed.Args) {
						t.Fatalf("missing --layers-from in args: %v", observed.Args)
					}
					wantCache := "registry.example.invalid:18443/estate-build-cache/keroack/demo-service/ci"
					if observed.Args[idx+1] != wantCache {
						t.Fatalf("--layers-from = %q, want %q", observed.Args[idx+1], wantCache)
					}
					exportDir := filepath.Join(temp, "keroack-images")
					dockerConfig := infratest.PathFromBash(t, observed.DockerConfig, base)
					if sharedAutoResolved(filepath.Dir(dockerConfig)) != sharedAutoResolved(temp) {
						t.Fatalf("docker_config parent %q != %q", filepath.Dir(dockerConfig), temp)
					}
					if !strings.HasPrefix(filepath.Base(dockerConfig), ".keroack-layer-cache.") {
						t.Fatalf("docker_config basename %q unexpected", filepath.Base(dockerConfig))
					}
					if sharedAutoResolved(dockerConfig) == sharedAutoResolved(exportDir) || sharedAutoIsRelativeTo(dockerConfig, exportDir) {
						t.Fatalf("docker_config %q must not overlap exportDir %q", dockerConfig, exportDir)
					}
					if !slices.Equal(observed.ConfigModes, []string{"700", "600"}) {
						t.Fatalf("config_modes = %v, want [700 600]", observed.ConfigModes)
					}
					if observed.ConfigFileIsSymlink {
						t.Fatalf("config.json must not be a symlink")
					}
					if !strings.Contains(observed.ConfigBytes, canaryB64) {
						t.Fatalf("config_bytes missing canary")
					}
					if observed.DockerAuthConfig != nil {
						t.Fatalf("DOCKER_AUTH_CONFIG leaked: %q", *observed.DockerAuthConfig)
					}
					if observed.LayerCacheAuthfile != nil {
						t.Fatalf("KEROACK_LAYER_CACHE_AUTHFILE leaked: %q", *observed.LayerCacheAuthfile)
					}
					if observed.LayerCacheCA == nil || sharedAutoResolved(infratest.PathFromBash(t, *observed.LayerCacheCA, base)) != sharedAutoResolved(caPath) {
						t.Fatalf("KEROACK_LAYER_CACHE_CA = %v, want %q", observed.LayerCacheCA, caPath)
					}
					if leftovers := sharedAutoGlob(t, filepath.Join(temp, ".keroack-layer-cache.*")); len(leftovers) != 0 {
						t.Fatalf("leftover auth dirs: %v", leftovers)
					}
					if info, err := os.Stat(filepath.Join(exportDir, "images-receipt.json")); err != nil || info.IsDir() {
						t.Fatalf("receipt missing: %v", err)
					}
					wantOut := map[string]string{
						"prior":    "kept",
						"receipt":  infratest.PosixPath(filepath.Join(exportDir, "images-receipt.json")),
						"archive":  "",
						"archives": "{}",
					}
					if got := infratest.ParseGitHubFile(t, output); !reflect.DeepEqual(got, wantOut) {
						t.Fatalf("outputs:\ngot:  %#v\nwant: %#v", got, wantOut)
					}
					outputText := infratest.ReadText(t, output)
					for _, secret := range []string{"cache-robot:fake-canary-secret", canaryB64} {
						if strings.Contains(res.Stdout+res.Stderr, secret) {
							t.Fatalf("secret leaked in stdio")
						}
						if strings.Contains(outputText, secret) {
							t.Fatalf("secret leaked in GITHUB_OUTPUT")
						}
						for _, a := range observed.Args {
							if strings.Contains(a, secret) {
								t.Fatalf("secret leaked in CLI args")
							}
						}
					}
				})
			}
		}
	}
}

// 11. test_image_action_staged_transport_skips_archive_outputs_and_validates_receipt (4 items)
func TestHeavySharedAutoImageActionStagedTransportSkipsArchiveOutputsAndValidatesReceipt(t *testing.T) {
	t.Parallel()
	for _, reused := range []bool{false, true} {
		for _, dual := range []bool{false, true} {
			reusedLabel := "built"
			if reused {
				reusedLabel = "reused"
			}
			dualLabel := "single"
			if dual {
				dualLabel = "dual"
			}
			t.Run(reusedLabel+"-"+dualLabel, func(t *testing.T) {
				t.Parallel()
				base := t.TempDir()
				entry, tool, temp, auth, caPath, canaryB64 := sharedAutoLayerCacheActionFixture(t, base, false)
				workspace := filepath.Join(base, "consumer")
				infratest.InitGitRepo(t, workspace, nil)
				targetDecl := map[string]any{
					"repository":  "registry.example.invalid:18443/product/api",
					"build_paths": []string{"Dockerfile"},
				}
				if dual {
					targetDecl["platforms"] = []string{"linux/amd64", "linux/arm64"}
				}
				infratest.WriteJSON(t, filepath.Join(workspace, ".keroack", "images.json"), map[string]any{
					"schema":    1,
					"bake_file": "docker-bake.json",
					"images":    map[string]any{"api": targetDecl},
				})
				commit := infratest.GitCommitAll(t, workspace, "declare api")
				recipeSHA := strings.Repeat("a", 64)
				stageProject := "registry.example.invalid:18443/product-build-cache/stage"
				stageRef := fmt.Sprintf("%s/keroack/demo-service/api:build-v2-%s", stageProject, recipeSHA)
				stagedEntry := map[string]any{"ref": stageRef, "digest": "sha256:" + strings.Repeat("b", 64)}
				source := "built"
				var buildkit any = "v0.34.2"
				if reused {
					source = "reused"
					buildkit = nil
				}
				imageEntry := map[string]any{
					"repository":       "registry.example.invalid:18443/product/api",
					"recipe_sha256":    recipeSHA,
					"source_tree":      strings.Repeat("1", 40),
					"container_client": "remote",
					"source":           source,
					"published":        false,
					"digest":           nil,
					"reference":        nil,
				}
				if dual {
					imageEntry["platforms"] = []string{"linux/amd64", "linux/arm64"}
					stagedEntry["children"] = map[string]string{
						"linux/amd64": "sha256:" + strings.Repeat("c", 64),
						"linux/arm64": "sha256:" + strings.Repeat("d", 64),
					}
				} else {
					imageEntry["platform"] = "linux/amd64"
				}
				fakeReceipt := map[string]any{
					"schema":        1,
					"source_commit": commit,
					"git_ref":       "refs/heads/main",
					"images":        map[string]any{"api": imageEntry},
					"export":        map[string]any{"buildkit": buildkit, "staged": map[string]any{"api": stagedEntry}},
				}
				receiptTemplate := filepath.Join(base, "receipt-template.json")
				infratest.WriteJSON(t, receiptTemplate, fakeReceipt)
				argLog := filepath.Join(base, "args.json")
				infratest.WriteExecutable(t, tool, fmt.Sprintf(`#!/bin/bash
set -euo pipefail
jq -nc '$ARGS.positional' --args -- "$@" > %s
out=""
while (( $# > 0 )); do
  if [[ "$1" == --output ]]; then out="$2"; shift 2; else shift; fi
done
cp -- %s "$out"
`, infratest.ShellQuote(infratest.PosixPath(argLog)), infratest.ShellQuote(infratest.PosixPath(receiptTemplate))))

				output := filepath.Join(base, "output")
				infratest.WriteFile(t, output, nil, 0o644)
				baseEnv := map[string]string{
					"ACT":                          "",
					"CLIENT":                       "remote",
					"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
					"RUNNER_TEMP":                  infratest.PosixPath(temp),
					"GITHUB_WORKSPACE":             infratest.PosixPath(workspace),
					"GITHUB_ACTION_PATH":           infratest.PosixPath(filepath.Dir(entry)),
					"GITHUB_OUTPUT":                infratest.PosixPath(output),
					"GITHUB_REPOSITORY":            "Keroack/Demo-Service",
					"GITHUB_EVENT_NAME":            "workflow_run",
					"COMMIT_OID":                   commit,
					"GIT_REF":                      "refs/heads/main",
					"LOCAL_REPOSITORY":             "",
					"KEROACK_IMAGE_STAGE_PROJECT":  stageProject,
					"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/product-build-cache",
					"KEROACK_LAYER_CACHE_AUTHFILE": infratest.PosixPath(auth),
					"KEROACK_LAYER_CACHE_CA":       caPath,
				}
				res := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: sharedAutoCleanEnv(t, baseEnv)}, entry)
				if res.ExitCode != 0 {
					t.Fatalf("staged build.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
				}
				args := infratest.ReadJSON[[]string](t, argLog)
				if slices.Contains(args, "--export-directory") {
					t.Fatalf("unexpected --export-directory in staged mode: %v", args)
				}
				stageIdx := slices.Index(args, "--stage-prefix")
				if stageIdx < 0 || args[stageIdx+1] != stageProject+"/keroack/demo-service" {
					t.Fatalf("--stage-prefix mismatch in %v", args)
				}
				cachePrefix := "registry.example.invalid:18443/product-build-cache/keroack/demo-service/ci"
				if cacheIdx := slices.Index(args, "--layers-from"); cacheIdx < 0 || args[cacheIdx+1] != cachePrefix {
					t.Fatalf("want --layers-from %s in %v", cachePrefix, args)
				}
				wantOut := map[string]string{
					"receipt":  infratest.PosixPath(filepath.Join(temp, "keroack-images", "images-receipt.json")),
					"archive":  "",
					"archives": "{}",
				}
				if got := infratest.ParseGitHubFile(t, output); !reflect.DeepEqual(got, wantOut) {
					t.Fatalf("outputs = %#v, want %#v", got, wantOut)
				}
				if leftovers := sharedAutoGlob(t, filepath.Join(temp, ".keroack-layer-cache.*")); len(leftovers) != 0 {
					t.Fatalf("leftover auth dirs: %v", leftovers)
				}
				if strings.Contains(res.Stdout+res.Stderr, canaryB64) {
					t.Fatalf("canary leaked in stdio")
				}

				// Refuses tampered staged ref prefix and cleans up private auth and receipt.
				badTemp := filepath.Join(base, "bad-staged-temp")
				if err := os.MkdirAll(badTemp, 0o755); err != nil {
					t.Fatalf("mkdir badTemp: %v", err)
				}
				badOut := filepath.Join(base, "bad-staged-out")
				infratest.WriteFile(t, badOut, nil, 0o644)
				stagedEntry["ref"] = fmt.Sprintf("registry.example.invalid:18443/wrong/prefix/api:build-v2-%s", recipeSHA)
				infratest.WriteJSON(t, receiptTemplate, fakeReceipt)
				badEnv := sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{
					"RUNNER_TEMP":   infratest.PosixPath(badTemp),
					"GITHUB_OUTPUT": infratest.PosixPath(badOut),
				}))
				delete(badEnv, "KEROACK_LAYER_CACHE_PROJECT")
				bad := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: badEnv}, entry)
				if bad.ExitCode == 0 {
					t.Fatalf("expected failure for tampered staged ref prefix")
				}
				if !strings.Contains(bad.Stderr, "staged receipt is invalid") {
					t.Fatalf("stderr missing staged receipt diagnostic:\n%s", bad.Stderr)
				}
				if leftovers := sharedAutoGlob(t, filepath.Join(badTemp, ".keroack-layer-cache.*")); len(leftovers) != 0 {
					t.Fatalf("leftover auth dirs after tampered receipt: %v", leftovers)
				}
				if _, err := os.Stat(filepath.Join(badTemp, "keroack-images", "images-receipt.json")); !os.IsNotExist(err) {
					t.Fatalf("receipt should not exist after tampered rejection")
				}
				if got, err := os.ReadFile(badOut); err != nil || len(got) != 0 {
					t.Fatalf("bad_out should be empty, got %q", got)
				}
			})
		}
	}
}

// 12. test_image_action_cleans_private_auth_and_withholds_outputs_on_failure_and_interruption
func TestHeavySharedAutoImageActionCleansPrivateAuthAndWithholdsOutputsOnFailureAndInterruption(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	entry, tool, temp, auth, caPath, canaryB64 := sharedAutoLayerCacheActionFixture(t, base, false)
	workspace, commit := sharedAutoActionWorkspace(t, base)
	baseEnv := map[string]string{
		"PATH":                         os.Getenv("PATH"),
		"ACT":                          "",
		"CLIENT":                       "remote",
		"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
		"RUNNER_TEMP":                  infratest.PosixPath(temp),
		"GITHUB_WORKSPACE":             infratest.PosixPath(workspace),
		"GITHUB_ACTION_PATH":           infratest.PosixPath(filepath.Dir(entry)),
		"GITHUB_REPOSITORY":            "keroack/service",
		"GITHUB_EVENT_NAME":            "push",
		"COMMIT_OID":                   commit,
		"GIT_REF":                      "refs/heads/main",
		"KEROACK_IMAGE_STAGE_PROJECT":  sharedAutoStageProject,
		"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/estate-build-cache",
		"KEROACK_LAYER_CACHE_AUTHFILE": infratest.PosixPath(auth),
		"KEROACK_LAYER_CACHE_CA":       caPath,
	}

	// 1. CLI nonzero failure cleans auth_dir, keeps no receipt, writes no GITHUB_OUTPUT.
	t1 := filepath.Join(base, "t1")
	if err := os.MkdirAll(t1, 0o755); err != nil {
		t.Fatalf("mkdir t1: %v", err)
	}
	infratest.WriteExecutable(t, tool, "#!/bin/bash\nwhile [[ \"$1\" != --output ]]; do shift; done\nprintf \"{}\" > \"$2\"\nexit 42\n")
	outFail := filepath.Join(base, "out-fail")
	resFail := infratest.TryBash(t, infratest.CmdOptions{
		Dir:     base,
		FullEnv: sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{"RUNNER_TEMP": infratest.PosixPath(t1), "GITHUB_OUTPUT": infratest.PosixPath(outFail)})),
	}, entry)
	if resFail.ExitCode != 42 {
		t.Fatalf("resFail exit = %d, want 42", resFail.ExitCode)
	}
	if leftovers := sharedAutoGlob(t, filepath.Join(t1, ".keroack-layer-cache.*")); len(leftovers) != 0 {
		t.Fatalf("t1 leftover auth dirs: %v", leftovers)
	}
	if _, err := os.Stat(filepath.Join(t1, "keroack-images", "images-receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("t1 receipt should not exist")
	}
	if data, err := os.ReadFile(outFail); err == nil && len(data) != 0 {
		t.Fatalf("outFail should be absent or empty, got %q", data)
	}
	if strings.Contains(resFail.Stderr, canaryB64) {
		t.Fatalf("canary leaked in resFail stderr")
	}

	// 2. Invalid receipt cleans auth_dir and receipt, writes no GITHUB_OUTPUT.
	t2 := filepath.Join(base, "t2")
	if err := os.MkdirAll(t2, 0o755); err != nil {
		t.Fatalf("mkdir t2: %v", err)
	}
	badRan := filepath.Join(base, "bad-ran")
	infratest.WriteExecutable(t, tool, fmt.Sprintf("#!/bin/bash\ntouch %s\nwhile [[ \"$1\" != --output ]]; do shift; done\nprintf \"{}\" > \"$2\"\n", infratest.ShellQuote(infratest.PosixPath(badRan))))
	outBad := filepath.Join(base, "out-bad")
	resBad := infratest.TryBash(t, infratest.CmdOptions{
		Dir:     base,
		FullEnv: sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{"RUNNER_TEMP": infratest.PosixPath(t2), "GITHUB_OUTPUT": infratest.PosixPath(outBad)})),
	}, entry)
	if _, err := os.Stat(badRan); err != nil {
		t.Fatalf("badRan marker missing: %v", err)
	}
	if resBad.ExitCode == 0 {
		t.Fatalf("expected failure for invalid receipt")
	}
	if leftovers := sharedAutoGlob(t, filepath.Join(t2, ".keroack-layer-cache.*")); len(leftovers) != 0 {
		t.Fatalf("t2 leftover auth dirs: %v", leftovers)
	}
	if _, err := os.Stat(filepath.Join(t2, "keroack-images", "images-receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("t2 receipt should not exist")
	}
	if data, err := os.ReadFile(outBad); err == nil && len(data) != 0 {
		t.Fatalf("outBad should be absent or empty, got %q", data)
	}

	// 3. Cancel while the CLI holds a valid receipt at the handoff.
	t3 := filepath.Join(base, "t3")
	if err := os.MkdirAll(t3, 0o755); err != nil {
		t.Fatalf("mkdir t3: %v", err)
	}
	infratest.WriteExecutable(t, tool, fmt.Sprintf(`#!/bin/bash
set -euo pipefail
while [[ "$1" != --output ]]; do shift; done
cp -- %s "$2"
interrupt_at_handoff
`, infratest.ShellQuote(sharedAutoStagedReceipt(t, base, commit, "keroack/service"))))
	outTerm := filepath.Join(base, "out-term")
	outputsDir := filepath.Join(t3, "keroack-images")
	termEnv := sharedAutoCleanEnv(t, infratest.MergeEnv(baseEnv, map[string]string{
		"RUNNER_TEMP":   infratest.PosixPath(t3),
		"GITHUB_OUTPUT": infratest.PosixPath(outTerm),
	}))
	infratest.InterruptBash(t, entry, nil, base, termEnv, 143, func() {
		authDirs := sharedAutoGlob(t, filepath.Join(t3, ".keroack-layer-cache.*"))
		if len(authDirs) != 1 {
			t.Fatalf("expected 1 auth dir at handoff, got %v", authDirs)
		}
		authDir := authDirs[0]
		config := filepath.Join(authDir, "config.json")
		linfo, err := os.Lstat(config)
		if err != nil || !linfo.Mode().IsRegular() || linfo.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("config.json not regular non-symlink: %v (err=%v)", linfo, err)
		}
		bash := infratest.RequireBash(t)
		modes := infratest.RunCmd(t, infratest.CmdOptions{Dir: base},
			bash, "-c", `stat -c "%a" -- "$@"`, "bash", infratest.PosixPath(authDir), infratest.PosixPath(config))
		if got := sharedAutoSplitLines(modes.Stdout); !slices.Equal(got, []string{"700", "600"}) {
			t.Fatalf("modes = %v, want [700 600]", got)
		}
		if info, err := os.Stat(filepath.Join(outputsDir, "images-receipt.json")); err != nil || info.IsDir() {
			t.Fatalf("receipt missing at handoff: %v", err)
		}
		if _, err := os.Stat(outTerm); !os.IsNotExist(err) {
			t.Fatalf("outTerm should not exist at handoff")
		}
	})
	if leftovers := sharedAutoGlob(t, filepath.Join(t3, ".keroack-layer-cache.*")); len(leftovers) != 0 {
		t.Fatalf("t3 leftover auth dirs after TERM: %v", leftovers)
	}
	if entries, err := os.ReadDir(outputsDir); err != nil || len(entries) != 0 {
		t.Fatalf("t3 outputs dir not empty after TERM: %v (err=%v)", entries, err)
	}
	if data, err := os.ReadFile(outTerm); err == nil && len(data) != 0 {
		t.Fatalf("outTerm should be absent or empty after TERM, got %q", data)
	}
}

// 13. test_image_action_refuses_disallowed_or_incomplete_layer_cache_bindings (15 items)
func TestHeavySharedAutoImageActionRefusesDisallowedOrIncompleteLayerCacheBindings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		overrides map[string]string
	}{
		{"no-stage-project", map[string]string{"KEROACK_IMAGE_STAGE_PROJECT": ""}},
		{"authfile-only", map[string]string{"KEROACK_IMAGE_STAGE_PROJECT": "", "KEROACK_LAYER_CACHE_PROJECT": "", "KEROACK_LAYER_CACHE_CA": ""}},
		{"ca-only", map[string]string{"KEROACK_IMAGE_STAGE_PROJECT": "", "KEROACK_LAYER_CACHE_PROJECT": "", "KEROACK_LAYER_CACHE_AUTHFILE": ""}},
		{"absent-authfile", map[string]string{"KEROACK_LAYER_CACHE_AUTHFILE": ""}},
		{"docker-client", map[string]string{"CLIENT": "docker"}},
		{"act-true", map[string]string{"ACT": "true"}},
		{"non-main-ref", map[string]string{"GIT_REF": "refs/heads/feature"}},
		{"pull-request-event", map[string]string{"GITHUB_EVENT_NAME": "pull_request"}},
		{"bad-repo-empty", map[string]string{"GITHUB_REPOSITORY": ""}},
		{"bad-repo-one-segment", map[string]string{"GITHUB_REPOSITORY": "keroack"}},
		{"bad-repo-three-segments", map[string]string{"GITHUB_REPOSITORY": "keroack/a/b"}},
		{"bad-owner", map[string]string{"GITHUB_REPOSITORY": "../service"}},
		{"bad-repository", map[string]string{"GITHUB_REPOSITORY": "keroack/.."}},
		{"absent-estate-ca", map[string]string{"KEROACK_LAYER_CACHE_CA": ""}},
		{"missing-authfile", map[string]string{"KEROACK_LAYER_CACHE_AUTHFILE": "/nonexistent/auth.json"}},
		{"missing-ca", map[string]string{"KEROACK_LAYER_CACHE_CA": "/nonexistent/ca.crt"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			entry, tool, temp, auth, caPath, _ := sharedAutoLayerCacheActionFixture(t, base, false)
			invoked := filepath.Join(base, "cli-called")
			infratest.WriteExecutable(t, tool, fmt.Sprintf("#!/bin/bash\ntouch %s\n", infratest.ShellQuote(infratest.PosixPath(invoked))))
			output := filepath.Join(base, "output")
			workspace, commit := sharedAutoActionWorkspace(t, base)
			env := sharedAutoCleanEnv(t, infratest.MergeEnv(map[string]string{
				"ACT":                          "",
				"CLIENT":                       "remote",
				"BUILDKIT_HOST":                "tcp://127.0.0.1:1234",
				"RUNNER_TEMP":                  infratest.PosixPath(temp),
				"GITHUB_WORKSPACE":             infratest.PosixPath(workspace),
				"GITHUB_ACTION_PATH":           infratest.PosixPath(filepath.Dir(entry)),
				"GITHUB_OUTPUT":                infratest.PosixPath(output),
				"GITHUB_REPOSITORY":            "keroack/service",
				"GITHUB_EVENT_NAME":            "push",
				"COMMIT_OID":                   commit,
				"GIT_REF":                      "refs/heads/main",
				"KEROACK_IMAGE_STAGE_PROJECT":  sharedAutoStageProject,
				"KEROACK_LAYER_CACHE_PROJECT":  "registry.example.invalid:18443/estate-build-cache",
				"KEROACK_LAYER_CACHE_AUTHFILE": infratest.PosixPath(auth),
				"KEROACK_LAYER_CACHE_CA":       caPath,
			}, tc.overrides))
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: base, FullEnv: env}, entry)
			if res.ExitCode == 0 {
				t.Fatalf("case %s unexpectedly succeeded", tc.name)
			}
			if _, err := os.Stat(invoked); !os.IsNotExist(err) {
				t.Fatalf("case %s invoked CLI despite invalid binding", tc.name)
			}
			if leftovers := sharedAutoGlob(t, filepath.Join(temp, ".keroack-layer-cache.*")); len(leftovers) != 0 {
				t.Fatalf("case %s left auth dirs: %v", tc.name, leftovers)
			}
			if data, err := os.ReadFile(output); err == nil && len(data) != 0 {
				t.Fatalf("case %s wrote output: %q", tc.name, data)
			}
		})
	}
}

// 14. test_image_stub_builds_on_the_repository_runners_at_the_gitlink_and_uploads_for_a_day (LIGHT)
func TestSharedAutoImageStubBuildsOnTheRepositoryRunnersAtTheGitlinkAndUploadsForADay(t *testing.T) {
	t.Parallel()
	stubPath := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "images", ".github", "workflows", "build-image.yaml")
	source := infratest.ReadText(t, stubPath)
	workflow := infratest.ReadYAML[map[string]any](t, stubPath)

	onBlock := workflow["on"].(map[string]any)
	if _, hasPush := onBlock["push"]; hasPush {
		t.Fatalf("build-image.yaml must not trigger on push")
	}
	sharedAutoAssertJSONValueEqual(t, onBlock["workflow_run"], `{
		"workflows": ["Quality"],
		"types": ["completed"],
		"branches": ["main"]
	}`)
	dispatch, ok := onBlock["workflow_dispatch"].(map[string]any)
	if !ok {
		t.Fatalf("workflow_dispatch must be a mapping, got %T", onBlock["workflow_dispatch"])
	}
	dispatchInputs := dispatch["inputs"].(map[string]any)
	verifyRepro := dispatchInputs["verify_reproducibility"].(map[string]any)
	if verifyRepro["type"] != "boolean" || verifyRepro["default"] != false {
		t.Fatalf("unexpected verify_reproducibility input: %#v", verifyRepro)
	}
	sharedAutoAssertJSONValueEqual(t, workflow["permissions"], `{"contents": "read"}`)
	if workflow["concurrency"] != nil {
		t.Fatalf("build-image.yaml must not declare workflow-level concurrency (skipped workflow_run completions would cancel live main builds): %#v", workflow["concurrency"])
	}
	jobs := workflow["jobs"].(map[string]any)
	if len(jobs) != 1 || jobs["build"] == nil {
		t.Fatalf("expected sole job 'build', got %v", jobs)
	}
	job := jobs["build"].(map[string]any)
	concurrency, ok := job["concurrency"].(map[string]any)
	if !ok {
		t.Fatalf("expected job-level concurrency on jobs.build, got %T", job["concurrency"])
	}
	wantGroup := strings.Fields(
		"${{ (github.ref == 'refs/heads/main' && github.sha == vars.KEROACK_IMAGE_RELEASE_SHA " +
			"&& format('build-images-release-{0}', github.sha)) || format('build-images-{0}', github.ref) }}",
	)
	if gotGroup := strings.Fields(fmt.Sprint(concurrency["group"])); !slices.Equal(gotGroup, wantGroup) {
		t.Fatalf("concurrency group:\ngot:  %v\nwant: %v", gotGroup, wantGroup)
	}
	if concurrency["cancel-in-progress"] != true {
		t.Fatalf("cancel-in-progress = %v, want true", concurrency["cancel-in-progress"])
	}
	wantIf := strings.Fields(
		"vars.ACT != 'true' " +
			"&& vars.KEROACK_ARC_ENABLED == 'true' " +
			"&& (github.event_name != 'workflow_run' " +
			"|| (github.event.workflow_run.conclusion == 'success' " +
			"&& github.event.workflow_run.head_branch == 'main' " +
			"&& github.event.workflow_run.head_repository.full_name == github.repository " +
			"&& github.event.workflow_run.head_sha == github.sha))",
	)
	if gotIf := strings.Fields(fmt.Sprint(job["if"])); !slices.Equal(gotIf, wantIf) {
		t.Fatalf("job if:\ngot:  %v\nwant: %v", gotIf, wantIf)
	}
	if gotRunsOn := fmt.Sprint(job["runs-on"]); gotRunsOn != "__ARC_RUNNER__" {
		t.Fatalf("runs-on = %q, want %q", gotRunsOn, "__ARC_RUNNER__")
	}
	wantTimeout := strings.Fields(
		"${{ fromJSON((github.ref == 'refs/heads/main' && github.sha == vars.KEROACK_IMAGE_RELEASE_SHA " +
			"&& vars.KEROACK_IMAGE_RELEASE_TIMEOUT_MINUTES) || vars.KEROACK_IMAGE_TIMEOUT_MINUTES || '45') }}",
	)
	if gotTimeout := strings.Fields(fmt.Sprint(job["timeout-minutes"])); !slices.Equal(gotTimeout, wantTimeout) {
		t.Fatalf("timeout-minutes:\ngot:  %v\nwant: %v", gotTimeout, wantTimeout)
	}
	container := job["container"].(map[string]any)
	quality := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "bake", ".github", "workflows", "quality.yaml"))
	arc := quality["jobs"].(map[string]any)["checks-arc"].(map[string]any)
	if want := arc["container"].(map[string]any)["image"]; container["image"] != want {
		t.Fatalf("image workflow uses %q, Quality uses %q", container["image"], want)
	}
	steps := job["steps"].([]any)
	if len(steps) < 3 {
		t.Fatalf("expected at least 3 steps, got %d", len(steps))
	}
	checkout := steps[0].(map[string]any)
	images := steps[1].(map[string]any)
	uploads := steps[2:]

	if !strings.HasPrefix(fmt.Sprint(checkout["uses"]), "actions/checkout@") {
		t.Fatalf("checkout uses = %v", checkout["uses"])
	}
	sharedAutoAssertJSONValueEqual(t, checkout["with"], `{
		"persist-credentials": false,
		"fetch-depth": 0,
		"filter": "blob:none"
	}`)
	if images["id"] != "images" {
		t.Fatalf("images id = %v", images["id"])
	}
	if images["uses"] != "keroack/infra/.github/actions/images@__INFRA_COMMIT__" {
		t.Fatalf("images uses = %v", images["uses"])
	}
	sharedAutoAssertJSONValueEqual(t, images["with"], `{
		"verify-reproducibility": "${{ inputs.verify_reproducibility == true }}"
	}`)

	action := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".github", "actions", "images", "action.yaml"))
	actionInputs := action["inputs"].(map[string]any)
	actionVerify := actionInputs["verify-reproducibility"].(map[string]any)
	if actionVerify["default"] != "false" {
		t.Fatalf("action verify-reproducibility default = %#v, want \"false\"", actionVerify["default"])
	}
	var buildStep map[string]any
	for _, rawStep := range action["runs"].(map[string]any)["steps"].([]any) {
		step := rawStep.(map[string]any)
		if step["id"] == "build" {
			buildStep = step
			break
		}
	}
	if buildStep == nil {
		t.Fatalf("build step not found in .github/actions/images/action.yaml")
	}
	buildEnv := buildStep["env"].(map[string]any)
	if buildEnv["KEROACK_VERIFY_REPRODUCIBILITY"] != "${{ inputs.verify-reproducibility }}" {
		t.Fatalf("KEROACK_VERIFY_REPRODUCIBILITY = %v", buildEnv["KEROACK_VERIFY_REPRODUCIBILITY"])
	}

	var uploadIfs []string
	var uploadWiths []any
	uploadUses := map[string]bool{}
	for _, rawUpload := range uploads {
		u := rawUpload.(map[string]any)
		uploadIfs = append(uploadIfs, fmt.Sprint(u["if"]))
		uploadWiths = append(uploadWiths, u["with"])
		uploadUses[fmt.Sprint(u["uses"])] = true
	}
	wantIfs := []string{
		"steps.images.outputs.archive != ''",
		"steps.images.outputs.receipt != ''",
	}
	if !slices.Equal(uploadIfs, wantIfs) {
		t.Fatalf("upload ifs = %v, want %v", uploadIfs, wantIfs)
	}
	sharedAutoAssertJSONValueEqual(t, uploadWiths, `[
		{"path": "${{ steps.images.outputs.archive }}", "archive": false, "retention-days": 1, "if-no-files-found": "error"},
		{"path": "${{ steps.images.outputs.receipt }}", "archive": false, "retention-days": 1, "if-no-files-found": "error"}
	]`)
	wantUploadUses := map[string]bool{"actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9": true}
	if !reflect.DeepEqual(uploadUses, wantUploadUses) {
		t.Fatalf("upload uses = %v, want %v", uploadUses, wantUploadUses)
	}
	if strings.Contains(source, "secrets.") {
		t.Fatalf("build-image.yaml must not reference secrets.")
	}
}

// 15. test_the_stubs_runner_image_ships_the_buildx_infra_pins (LIGHT)
func TestSharedAutoTheStubsRunnerImageShipsTheBuildxInfraPins(t *testing.T) {
	t.Parallel()
	toolchain := infratest.ReadJSONMap(t, infratest.RepoPath(t, "tools", "internal", "images", "toolchain.json"))
	buildx := fmt.Sprint(toolchain["buildx"])
	workflow := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "images", ".github", "workflows", "build-image.yaml"))
	image := fmt.Sprint(workflow["jobs"].(map[string]any)["build"].(map[string]any)["container"].(map[string]any)["image"])
	tagRe := regexp.MustCompile(`^ghcr\.io/actions/actions-runner:([^@]+)@sha256:[0-9a-f]{64}$`)
	m := tagRe.FindStringSubmatch(image)
	if m == nil {
		t.Fatalf("runner image %q does not match expected pattern", image)
	}
	if got := sharedAutoRunnerImageBuildx[m[1]]; got != buildx {
		t.Fatalf("The stub's runner image %s ships Buildx %q, and toolchain.json pins %q: moving either pin means reading the runner image's Buildx and moving both, with this table.", m[1], got, buildx)
	}
}

// 16. test_local_cis_job_image_carries_the_buildx_infra_pins (LIGHT)
func TestSharedAutoLocalCIsJobImageCarriesTheBuildxInfraPins(t *testing.T) {
	t.Parallel()
	toolchain := infratest.ReadJSONMap(t, infratest.RepoPath(t, "tools", "internal", "images", "toolchain.json"))
	buildx := fmt.Sprint(toolchain["buildx"])
	catalog := infratest.LoadCatalog(t)
	client := catalog.Artifact(t, "buildx-linux-x64")
	wantURL := fmt.Sprintf("https://github.com/docker/buildx/releases/download/v%s/buildx-v%s.linux-amd64", buildx, buildx)
	if client.Version != buildx || client.URL != wantURL {
		t.Fatalf("buildx-linux-x64 = (%q, %q), want (%q, %q)", client.Version, client.URL, buildx, wantURL)
	}
}

// 17. test_outside_the_run_strips_ambient_act_while_preserving_unrelated_vars (LIGHT)
func TestSharedAutoOutsideTheRunStripsAmbientActWhilePreservingUnrelatedVars(t *testing.T) {
	t.Parallel()
	cleaned := infratest.OutsideTheRun(map[string]string{
		"ACT":               "true",
		"KEROACK_EXECUTION": "estate",
		"ACTIVATION_PROBE":  "1",
		"ACTION_REF":        "v1",
		"PATH":              "/usr/bin",
	})
	want := map[string]string{
		"ACTIVATION_PROBE": "1",
		"ACTION_REF":       "v1",
		"PATH":             "/usr/bin",
	}
	if !reflect.DeepEqual(cleaned, want) {
		t.Fatalf("OutsideTheRun = %#v, want %#v", cleaned, want)
	}
}

// 18. test_every_action_syncs_before_it_provisions (LIGHT)
func TestSharedAutoEveryActionSyncsBeforeItProvisions(t *testing.T) {
	t.Parallel()
	actionPath := infratest.RepoPath(t, ".github", "actions", "images", "action.yaml")
	source := infratest.ReadText(t, actionPath)
	for _, removed := range []string{"verify-clean", "verify-remotes", "prepare-sync"} {
		if strings.Contains(source, removed) {
			t.Fatalf("removed token %q still present in action.yaml", removed)
		}
	}
	doc := infratest.ReadYAML[map[string]any](t, actionPath)
	rawSteps := doc["runs"].(map[string]any)["steps"].([]any)
	names := make([]string, len(rawSteps))
	steps := make([]map[string]any, len(rawSteps))
	for i, raw := range rawSteps {
		s := raw.(map[string]any)
		steps[i] = s
		names[i] = fmt.Sprint(s["name"])
	}
	first := []string{"Synchronize pinned submodules", "Check the pin and read the descriptor"}
	syncIdx := slices.Index(names, "Synchronize pinned submodules")
	if syncIdx < 0 || len(names) < len(first) || !slices.Equal(names[:len(first)], first) {
		t.Fatalf("first steps = %v, want prefix %v", names, first)
	}
	if !strings.Contains(fmt.Sprint(steps[syncIdx]["run"]), `bash "$GITHUB_ACTION_PATH/prepare.sh" --sync`) {
		t.Fatalf("sync step run = %v", steps[syncIdx]["run"])
	}
	if _, hasIf := steps[syncIdx]["if"]; hasIf {
		t.Fatalf("sync step must not have an if condition: %v", steps[syncIdx]["if"])
	}
	provIdx := -1
	for i, name := range names {
		if strings.HasPrefix(name, "Provision") {
			provIdx = i
			break
		}
	}
	if provIdx < 0 || slices.Index(names, first[len(first)-1]) >= provIdx {
		t.Fatalf("prepare step must precede Provision step (names=%v)", names)
	}
}

// 19. test_local_act_guide_prescribes_no_ownership_change_by_hand (LIGHT)
func TestSharedAutoLocalActGuidePrescribesNoOwnershipChangeByHand(t *testing.T) {
	t.Parallel()
	guide := infratest.ReadText(t, infratest.RepoPath(t, "docs", "local-act-validation.md"))
	blockRe := regexp.MustCompile("(?s)```[^\\n]*\\n(.*?)```")
	sudoRe := regexp.MustCompile(`\bsudo\b`)
	var offenders []string
	for _, m := range blockRe.FindAllStringSubmatch(guide, -1) {
		if sudoRe.MatchString(m[1]) {
			offenders = append(offenders, m[1])
		}
	}
	if len(offenders) != 0 {
		t.Fatalf("fenced blocks reaching sudo found in docs/local-act-validation.md: %v", offenders)
	}
}

// 20. test_pre_commit_configurations_carry_no_submodule_remote_pin_hook (LIGHT, 4 items)
func TestSharedAutoPreCommitConfigurationsCarryNoSubmoduleRemotePinHook(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		pathFn func(t *testing.T) string
	}{
		{"root", func(t *testing.T) string { return infratest.RepoPath(t, ".pre-commit-config.yaml") }},
		{"dart", func(t *testing.T) string { return infratest.RenderedPreCommit(t, "dart") }},
		{"flutter", func(t *testing.T) string { return infratest.RenderedPreCommit(t, "flutter") }},
		{"python", func(t *testing.T) string { return infratest.RenderedPreCommit(t, "python") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgPath := tc.pathFn(t)
			source := infratest.ReadText(t, cfgPath)
			if strings.Contains(source, "verify-remotes") {
				t.Fatalf("%s still contains verify-remotes", cfgPath)
			}
			doc := infratest.ReadYAML[map[string]any](t, cfgPath)
			var hookIDs []string
			for _, rawRepo := range doc["repos"].([]any) {
				repo := rawRepo.(map[string]any)
				if rawHooks, ok := repo["hooks"].([]any); ok {
					for _, rawHook := range rawHooks {
						hook := rawHook.(map[string]any)
						hookIDs = append(hookIDs, fmt.Sprint(hook["id"]))
					}
				}
			}
			if slices.Contains(hookIDs, "submodule-remote-pins") {
				t.Fatalf("%s still carries submodule-remote-pins hook: %v", cfgPath, hookIDs)
			}
		})
	}
}

// 21. test_every_checkout_step_is_named_checkout_for_the_timing_it_reports (LIGHT, 3 items)
func TestSharedAutoEveryCheckoutStepIsNamedCheckoutForTheTimingItReports(t *testing.T) {
	t.Parallel()
	workflows := []string{
		".github/workflows/quality.yaml",
		"scaffold/templates/toolchain/bake/.github/workflows/quality.yaml",
		"scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
	}
	for _, workflow := range workflows {
		t.Run(workflow, func(t *testing.T) {
			t.Parallel()
			doc := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, filepath.FromSlash(workflow)))
			jobs := doc["jobs"].(map[string]any)
			duplicates := map[string][]string{}
			badCheckouts := map[string][]string{}
			anyCheckout := false
			for name, rawJob := range jobs {
				job := rawJob.(map[string]any)
				rawSteps, _ := job["steps"].([]any)
				var ids []string
				seen := map[string]bool{}
				var checkouts []string
				for _, rawStep := range rawSteps {
					step := rawStep.(map[string]any)
					if idVal, hasID := step["id"]; hasID {
						idStr := fmt.Sprint(idVal)
						ids = append(ids, idStr)
						seen[idStr] = true
					}
					if strings.HasPrefix(fmt.Sprint(step["uses"]), "actions/checkout@") {
						idStr := ""
						if idVal, hasID := step["id"]; hasID {
							idStr = fmt.Sprint(idVal)
						}
						checkouts = append(checkouts, idStr)
					}
				}
				if len(seen) < len(ids) {
					duplicates[name] = ids
				}
				if len(checkouts) > 0 {
					anyCheckout = true
					if !slices.Equal(checkouts, []string{"checkout"}) {
						badCheckouts[name] = checkouts
					}
				}
			}
			if len(duplicates) != 0 {
				t.Fatalf("duplicate step ids in %s: %v", workflow, duplicates)
			}
			if len(badCheckouts) != 0 {
				t.Fatalf("checkout steps without sole id 'checkout' in %s: %v", workflow, badCheckouts)
			}
			if !anyCheckout {
				t.Fatalf("no checkout step found in %s", workflow)
			}
		})
	}
}

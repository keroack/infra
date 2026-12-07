package imagetest_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const (
	imgPipeRemotePolicy  = "The remote client exports archives and publishes nothing: build with --policy local."
	imgPipeRemoteAddress = "--buildkit-host must name the runner's BuildKit daemon as tcp://HOST:PORT or unix:///PATH."
	imgPipeRemoteExport  = "--export-directory must be an existing empty directory the caller owns, named by its canonical absolute path."
	imgPipeRemoteAlone   = "--buildkit-host and --export-directory are for the remote client alone."

	imgPipeScopedParent   = "third_party/acme/sdk"
	imgPipeScopedWorkflow = ".github/workflows/build-image.yaml"
)

var imgPipeScopedPackages = map[string]string{
	"api":    "contracts/internal/python",
	"worker": "contracts/product/python",
}

type imgPipeToolchainSpec struct {
	Buildx            string `json:"buildx"`
	Nerdctl           string `json:"nerdctl"`
	Buildkit          string `json:"buildkit"`
	LayerCacheDecoder struct {
		Producer  string `json:"producer"`
		Version   string `json:"version"`
		Platforms map[string]struct {
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"platforms"`
	} `json:"layer_cache_decoder"`
}

type imgPipeToolchainResult struct {
	spec imgPipeToolchainSpec
	err  error
}

var imgPipeLoadToolchain = sync.OnceValue(func() imgPipeToolchainResult {
	root, err := infratest.FindRepoRoot()
	if err != nil {
		return imgPipeToolchainResult{err: err}
	}
	data, err := os.ReadFile(filepath.Join(root, "tools", "internal", "images", "toolchain.json"))
	if err != nil {
		return imgPipeToolchainResult{err: err}
	}
	var spec imgPipeToolchainSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return imgPipeToolchainResult{err: err}
	}
	return imgPipeToolchainResult{spec: spec}
})

func imgPipeToolchain(t testing.TB) imgPipeToolchainSpec {
	t.Helper()
	res := imgPipeLoadToolchain()
	if res.err != nil {
		t.Fatalf("load toolchain.json: %v", res.err)
	}
	return res.spec
}

func imgPipeBuildImagesScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "cmd", "images", "build.sh")
}

type imgPipeStubBuildResult struct {
	bin string
	err error
}

var imgPipeCompileStub = sync.OnceValue(func() imgPipeStubBuildResult {
	baseDir := ""
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		baseDir = "/tmp"
	}
	dir, err := os.MkdirTemp(baseDir, "keroack-imgpipe-stub-*")
	if err != nil {
		return imgPipeStubBuildResult{err: fmt.Errorf("mktemp for imgpipe stub: %w", err)}
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dir, 0o755)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module imgpipestub\n\ngo 1.27.3\n"), 0o644); err != nil {
		return imgPipeStubBuildResult{err: fmt.Errorf("write stub go.mod: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(imgPipeStubSource), 0o644); err != nil {
		return imgPipeStubBuildResult{err: fmt.Errorf("write stub main.go: %w", err)}
	}
	binName := "imgpipe-stub"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dir, binName)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-o", binPath, ".")
	cmd.Dir = dir
	env := infratest.SliceToEnv(os.Environ())
	for _, k := range []string{"GOOS", "GOARCH", "GOFLAGS", "GOEXPERIMENT", "GOAMD64", "GOARM64", "GOROOT"} {
		delete(env, k)
	}
	env["CGO_ENABLED"] = "0"
	env["GOENV"] = "off"
	env["GOWORK"] = "off"
	env["GOTOOLCHAIN"] = "local"
	cmd.Env = infratest.EnvToSlice(env)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return imgPipeStubBuildResult{err: fmt.Errorf("build imgpipe stub: %w\n%s", err, string(out))}
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(binPath, 0o755)
	}
	return imgPipeStubBuildResult{bin: binPath}
})

func imgPipeStubBinary(t testing.TB) string {
	t.Helper()
	res := imgPipeCompileStub()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.bin
}

func imgPipeWriteStubShim(t testing.TB, dir, name, mode string) string {
	t.Helper()
	bin := imgPipeStubBinary(t)
	script := fmt.Sprintf("#!/bin/sh\nexec %s %s \"$0\" \"$@\"\n",
		infratest.ShellQuote(infratest.PosixPath(bin)),
		infratest.ShellQuote(mode))
	return infratest.WriteStub(t, dir, name, script)
}

func imgPipePathEntry0(env map[string]string) string {
	pathVal := env["PATH"]
	if idx := strings.IndexByte(pathVal, os.PathListSeparator); idx >= 0 {
		return pathVal[:idx]
	}
	return pathVal
}

func imgPipePathWithPrefix(prefix string) string {
	base := os.Getenv("PATH")
	if base == "" {
		return prefix
	}
	return prefix + string(os.PathListSeparator) + base
}

func imgPipeSHA256Hex(s string) string {
	return infratest.BytesSHA256([]byte(s))
}

func imgPipeImageFixture(t testing.TB, dir string) string {
	t.Helper()
	repository := filepath.Join(dir, "consumer with spaces")
	images := map[string]any{}
	targets := map[string]any{}
	for _, name := range []string{"api", "worker"} {
		images[name] = map[string]any{
			"repository":  fmt.Sprintf("registry.example.invalid/org/%s", name),
			"build_paths": []string{fmt.Sprintf("components/%s", name)},
		}
		targets[name] = map[string]any{
			"context":    fmt.Sprintf("components/%s", name),
			"dockerfile": "Dockerfile",
			"args":       map[string]string{"FLAVOR": name},
		}
	}
	descriptor := map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images":    images,
	}
	recipe := map[string]any{"target": targets}
	descJSON, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatalf("marshal descriptor: %v", err)
	}
	recipeJSON, err := json.Marshal(recipe)
	if err != nil {
		t.Fatalf("marshal recipe: %v", err)
	}
	files := map[string]string{
		".keroack/images.json": string(descJSON),
		"docker-bake.json":     string(recipeJSON),
		"version.txt":          "v1.0.0\n",
		"README.md":            "Not a build input\n",
		"deploy/readme.txt":    "Not a build input\n",
	}
	for _, name := range []string{"api", "worker"} {
		files[fmt.Sprintf("components/%s/Dockerfile", name)] = "FROM scratch\nCOPY payload.txt /payload.txt\n"
		files[fmt.Sprintf("components/%s/payload.txt", name)] = name
	}
	infratest.InitGitRepo(t, repository, files)
	return repository
}

func imgPipeDockerFixture(t testing.TB, dir string) map[string]string {
	t.Helper()
	tools := filepath.Join(dir, "fake tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	imgPipeWriteStubShim(t, tools, "docker", "docker")
	return map[string]string{
		"PATH":                imgPipePathWithPrefix(tools),
		"PIPELINE_DOCKER_LOG": filepath.Join(dir, "docker.jsonl"),
		"PIPELINE_BUILDKIT":   imgPipeToolchain(t).Buildkit,
	}
}

func imgPipeNerdctlFixture(t testing.TB, dir, repository string) map[string]string {
	t.Helper()
	tools := filepath.Join(dir, "nerdctl tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	stateRoot := filepath.Join(dir, "builder state")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", stateRoot, err)
	}
	if err := os.Chmod(stateRoot, 0o700); err != nil {
		t.Fatalf("chmod %s: %v", stateRoot, err)
	}
	nerdctlDir := filepath.Join(stateRoot, "nerdctl")
	if err := os.MkdirAll(nerdctlDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", nerdctlDir, err)
	}
	if err := os.Chmod(nerdctlDir, 0o700); err != nil {
		t.Fatalf("chmod %s: %v", nerdctlDir, err)
	}
	builder := "fixture-buildkit"
	builderRoot := filepath.Join(stateRoot, builder)
	for _, sub := range []string{"socket", "cache"} {
		if err := os.MkdirAll(filepath.Join(builderRoot, sub), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}
	address := filepath.Join(dir, "containerd.sock")
	imgPipeCreateUnixSocket(t, address)
	imgPipeCreateUnixSocket(t, filepath.Join(builderRoot, "socket", "buildkitd.sock"))

	resolvedRepo := imgPipeResolvePath(t, repository)
	resolvedState := imgPipeResolvePath(t, stateRoot)
	resolvedAddr := imgPipeResolvePath(t, address)
	buildkit := imgPipeToolchain(t).Buildkit

	h := sha256.New()
	for _, v := range []string{resolvedRepo, builder, resolvedState, resolvedAddr, "images", "overlayfs", buildkit} {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	owner := hex.EncodeToString(h.Sum(nil))

	metaLines := []any{
		"docker.io/" + buildkit,
		owner,
		true,
		map[string]any{
			"Type":        "bind",
			"RW":          true,
			"Source":      filepath.Join(builderRoot, "socket"),
			"Destination": "/run/buildkit",
		},
		map[string]any{
			"Type":        "bind",
			"RW":          true,
			"Source":      filepath.Join(builderRoot, "cache"),
			"Destination": "/var/lib/buildkit",
		},
	}
	var metaParts []string
	for _, item := range metaLines {
		b, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal metadata line: %v", err)
		}
		metaParts = append(metaParts, string(b))
	}
	metadataPath := filepath.Join(dir, "builder.json")
	infratest.WriteText(t, metadataPath, strings.Join(metaParts, "\n"))

	for _, client := range []string{"buildx", "nerdctl", "docker"} {
		imgPipeWriteStubShim(t, tools, client, "nerdctl")
	}
	return map[string]string{
		"PATH":                       imgPipePathWithPrefix(tools),
		"PIPELINE_DOCKER_LOG":        filepath.Join(dir, "nerdctl.jsonl"),
		"FAKE_IMAGE_STORE":           filepath.Join(dir, "images.json"),
		"FAKE_BUILDER_METADATA":      metadataPath,
		"IMAGE_CONTAINER_CLIENT":     "nerdctl",
		"IMAGE_CONTAINERD_ADDRESS":   address,
		"IMAGE_CONTAINERD_NAMESPACE": "images",
		"IMAGE_BUILDER_STATE_ROOT":   stateRoot,
		"IMAGE_BUILDX_BINARY":        filepath.Join(tools, "buildx"),
	}
}

func imgPipeRemoteFixture(t testing.TB, dir string) (map[string]string, string, []string) {
	t.Helper()
	tools := filepath.Join(dir, "remote tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	for _, client := range []string{"buildx", "docker", "nerdctl"} {
		imgPipeWriteStubShim(t, tools, client, "remote")
	}
	exports := filepath.Join(dir, "exports")
	if err := os.MkdirAll(exports, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", exports, err)
	}
	if err := os.Chmod(exports, 0o700); err != nil {
		t.Fatalf("chmod %s: %v", exports, err)
	}
	exports = imgPipeResolvePath(t, exports)
	env := map[string]string{
		"PATH":                imgPipePathWithPrefix(tools),
		"PIPELINE_DOCKER_LOG": filepath.Join(dir, "remote.jsonl"),
		"FAKE_CAPTURE_ENV":    "0",
	}
	args := []string{
		"--container-client", "remote",
		"--buildkit-host", "tcp://127.0.0.1:1234",
		"--export-directory", infratest.BashPwd(t, exports),
		"--buildx-binary", infratest.BashPwd(t, tools) + "/buildx",
	}
	return env, exports, args
}

type imgPipeFakeCurlOptions struct {
	Authority  string
	Status     int
	Body       *string
	ExitCode   int
	ConfigData map[string]any
}

func imgPipeInstallFakeCurl(t testing.TB, dir string, env map[string]string, opts imgPipeFakeCurlOptions) (map[string]string, string, string) {
	t.Helper()
	tools := imgPipePathEntry0(env)
	imgPipeWriteStubShim(t, tools, "curl", "curl")

	status := opts.Status
	if status == 0 {
		status = 200
	}
	var body string
	if opts.Body != nil {
		body = *opts.Body
	} else {
		defaultBody, err := json.Marshal(map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config": map[string]any{
				"mediaType": "application/vnd.buildkit.cacheconfig.v0",
				"digest":    "sha256:" + strings.Repeat("d", 64),
				"size":      12,
			},
			"layers": []any{},
		})
		if err != nil {
			t.Fatalf("marshal default curl body: %v", err)
		}
		body = string(defaultBody)
	}
	digest := "sha256:" + imgPipeSHA256Hex(body)
	controlPath := filepath.Join(dir, "curl-control.json")
	infratest.WriteJSON(t, controlPath, map[string]any{
		"status":    status,
		"body":      body,
		"exit_code": opts.ExitCode,
	})
	curlLog := filepath.Join(dir, "curl-log.json")
	dockerConfig := filepath.Join(dir, "docker-config")
	if err := os.MkdirAll(dockerConfig, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dockerConfig, err)
	}
	_ = os.Chmod(dockerConfig, 0o700)
	token := base64.StdEncoding.EncodeToString([]byte("cache-robot:fake-canary-secret"))
	payload := opts.ConfigData
	if payload == nil {
		payload = map[string]any{
			"auths": map[string]any{
				opts.Authority: map[string]any{"auth": token},
			},
		}
	}
	infratest.WriteJSON(t, filepath.Join(dockerConfig, "config.json"), payload)
	updated := infratest.MergeEnv(env, map[string]string{
		"DOCKER_CONFIG":     dockerConfig,
		"FAKE_CURL_CONTROL": controlPath,
		"FAKE_CURL_LOG":     curlLog,
	})
	return updated, curlLog, digest
}

func imgPipeStagedRemoteFixture(t testing.TB, dir string) (map[string]string, string, string, []string) {
	t.Helper()
	authority := "registry.example.invalid:18443"
	tools := filepath.Join(dir, "staged-tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	imgPipeWriteStubShim(t, tools, "buildx", "staged-buildx")
	imgPipeWriteStubShim(t, tools, "curl", "staged-curl")
	store := filepath.Join(dir, "stage-store.json")
	infratest.WriteText(t, store, "{}")
	curlLog := filepath.Join(dir, "stage-curl.json")
	dockerConfig := filepath.Join(dir, "stage-docker-config")
	if err := os.MkdirAll(dockerConfig, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dockerConfig, err)
	}
	_ = os.Chmod(dockerConfig, 0o700)
	token := base64.StdEncoding.EncodeToString([]byte("stage-robot:fake-canary-secret"))
	infratest.WriteJSON(t, filepath.Join(dockerConfig, "config.json"), map[string]any{
		"auths": map[string]any{
			authority: map[string]any{"auth": token},
		},
	})
	ca := filepath.Join(dir, "harbor-ca.crt")
	infratest.WriteText(t, ca, "-----BEGIN CERTIFICATE-----\n")
	env := map[string]string{
		"PATH":                   imgPipePathWithPrefix(tools),
		"PIPELINE_DOCKER_LOG":    filepath.Join(dir, "staged-buildx.jsonl"),
		"FAKE_STAGE_STORE":       store,
		"FAKE_CURL_LOG":          curlLog,
		"DOCKER_CONFIG":          dockerConfig,
		"KEROACK_LAYER_CACHE_CA": ca,
	}
	args := []string{
		"--container-client", "remote",
		"--buildkit-host", "tcp://127.0.0.1:1234",
		"--buildx-binary", infratest.BashPwd(t, tools) + "/buildx",
	}
	return env, store, curlLog, args
}

func imgPipeImageArguments(t testing.TB, repository, action string, extra ...string) []string {
	t.Helper()
	var decoder []string
	if action == "build" && slices.Contains(extra, "--layer-cache") && !slices.Contains(extra, "--cache-decoder") {
		decoder = infratest.CacheDecoderOptions(t, "")
	}
	args := make([]string, 0, 5+len(extra)+len(decoder))
	args = append(args, action, "--repository-root", filepath.ToSlash(repository), "--git-ref", "refs/heads/main")
	args = append(args, extra...)
	args = append(args, decoder...)
	return args
}

func imgPipeInvoke(t testing.TB, repository string, env map[string]string, action string, args ...string) infratest.CmdResult {
	t.Helper()
	return imgPipeInvokeAt(t, imgPipeBuildImagesScript(t), repository, filepath.Dir(repository), env, action, args...)
}

func imgPipeInvokeAt(t testing.TB, script, repository, cwd string, env map[string]string, action string, args ...string) infratest.CmdResult {
	t.Helper()
	return infratest.TryBash(t, infratest.CmdOptions{Dir: cwd, Env: env}, script, imgPipeImageArguments(t, repository, action, args...)...)
}

func imgPipePlan(t testing.TB, repository string, env map[string]string) map[string]any {
	t.Helper()
	res := imgPipeInvoke(t, repository, env, "plan")
	if res.ExitCode != 0 {
		t.Fatalf("plan failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	return imgPipeUnmarshalJSONMap(t, res.Stdout)
}

func imgPipeUnmarshalJSONMap(t testing.TB, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal json map: %v\nbody: %s", err, text)
	}
	return out
}

func imgPipeCalls(t testing.TB, env map[string]string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(env["PIPELINE_DOCKER_LOG"])
	if err != nil {
		t.Fatalf("read docker log %s: %v", env["PIPELINE_DOCKER_LOG"], err)
	}
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimRight(string(data), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("unmarshal docker log line %q: %v", line, err)
		}
		out = append(out, row)
	}
	return out
}

func imgPipeCallsIfExists(t testing.TB, env map[string]string) []map[string]any {
	t.Helper()
	if _, err := os.Stat(env["PIPELINE_DOCKER_LOG"]); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return imgPipeCalls(t, env)
}

func imgPipeRowArgs(row map[string]any) []string {
	raw, ok := row["args"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func imgPipeRowOp(row map[string]any) []string {
	raw, ok := row["operation"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func imgPipePermitted(args []string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--allow" {
			out = append(out, args[i+1])
		}
	}
	return out
}

func imgPipeMetadataBuilds(rows []map[string]any) []map[string]any {
	var builds []map[string]any
	for _, row := range rows {
		if slices.Contains(imgPipeRowArgs(row), "--metadata-file") {
			builds = append(builds, row)
		}
	}
	return builds
}

func imgPipeMapAt(t testing.TB, root map[string]any, keys ...string) map[string]any {
	t.Helper()
	cur := root
	for _, k := range keys {
		next, ok := cur[k].(map[string]any)
		if !ok {
			t.Fatalf("expected object at key %q in %v", k, cur)
		}
		cur = next
	}
	return cur
}

func imgPipeStringSlice(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func imgPipeResolvePath(t testing.TB, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("abs %s: %v", p, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func imgPipeDirEntryNames(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

func imgPipeExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func imgPipeIsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func imgPipeLinkDirectory(t testing.TB, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		infratest.RunCmd(t, infratest.CmdOptions{Dir: filepath.Dir(link)}, "cmd.exe", "/d", "/c", "mklink", "/J", link, target)
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func imgPipeReceiptMoveFixture(t testing.TB, tools, output string, directoryConflict bool) {
	t.Helper()
	move := infratest.BashFixtureCommand(t, "mv", filepath.Dir(tools))
	conflictStr := "false"
	if directoryConflict {
		conflictStr = "true"
	}
	script := fmt.Sprintf(`#!/bin/bash
set -euo pipefail
destination="${*: -1}"
if [[ "$destination" != %s ]]; then
  exec %s "$@"
fi
if %s; then
  mkdir -- "$destination"
  printf 'preserve me' > "$destination/unrelated.txt"
  exec %s "$@"
fi
%s "$@"
interrupt_at_handoff
`, infratest.ShellQuote(output), move, conflictStr, move, move)
	infratest.WriteStub(t, tools, "mv", script)
}

const imgPipeInterruptBootstrap = `trap() {
    # The first EXIT trap marks the actual cleanup shell, including a resolver subshell.
    if [[ ${2-} == EXIT && -z ${KEROACK_TEST_SIGNAL_OWNER:-} ]]; then
        export KEROACK_TEST_SIGNAL_OWNER="$BASHPID"
    fi
    if [[ ${2-} == TERM && ${1-} == 'exit 143' &&
          $BASHPID == "${KEROACK_TEST_SIGNAL_OWNER:-}" ]]; then
        builtin trap ': > "$KEROACK_TEST_SIGNAL_DIR/caught"; '"$1" TERM
        return
    fi
    builtin trap "$@"
}

interrupt_at_handoff() {
    [[ ${KEROACK_TEST_SIGNAL_OWNER:-} =~ ^[1-9][0-9]*$ ]] || return 1
    local deadline=$((SECONDS + 20))
    : > "$KEROACK_TEST_SIGNAL_DIR/ready"
    until [[ -e "$KEROACK_TEST_SIGNAL_DIR/term" ]]; do
        [[ ! -e "$KEROACK_TEST_SIGNAL_DIR/abort" ]] && ((SECONDS < deadline)) || return 1
        sleep 0.05
    done
    [[ ! -e "$KEROACK_TEST_SIGNAL_DIR/abort" ]] || return 1
    kill -s TERM "$KEROACK_TEST_SIGNAL_OWNER"
}
`

// imgPipeInterruptBash wraps infratest.InterruptBash for non-zero expected exits
// and supports expectedExit == 0 (when a signal arrives after the atomic receipt rename).
func imgPipeInterruptBash(t testing.TB, script string, args []string, cwd string, env map[string]string, expectedExit int, onHandoff func()) {
	t.Helper()
	merged := infratest.MergeEnv(infratest.BaseEnv(t), env)
	if expectedExit > 0 {
		infratest.InterruptBash(t, script, args, cwd, merged, expectedExit, onHandoff)
		return
	}
	bash := infratest.RequireBash(t)
	gate := filepath.Join(cwd, "interrupt")
	if err := os.MkdirAll(gate, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", gate, err)
	}
	bootstrap := filepath.Join(gate, "startup.sh")
	infratest.WriteText(t, bootstrap, imgPipeInterruptBootstrap)

	childEnv := infratest.MergeEnv(merged)
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		childEnv["SystemRoot"] = systemRoot
	}
	childEnv["BASH_ENV"] = infratest.PosixPath(bootstrap)
	childEnv["KEROACK_TEST_SIGNAL_DIR"] = infratest.PosixPath(gate)
	childEnv["KEROACK_TEST_SIGNAL_OWNER"] = ""

	allArgs := append([]string{infratest.PosixPath(script)}, args...)
	cmd := exec.Command(bash, allArgs...)
	cmd.Dir = cwd
	cmd.Env = infratest.EnvToSlice(childEnv)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start interrupt bash: %v", err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	defer func() {
		_ = os.WriteFile(filepath.Join(gate, "abort"), nil, 0o644)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}()

	readyPath := filepath.Join(gate, "ready")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("caller exited before interruption handoff (err=%v): %s", waitErr, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for interruption handoff")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatalf("caller left interruption handoff before release (err=%v): %s", waitErr, stderr.String())
	default:
	}

	if onHandoff != nil {
		onHandoff()
	}
	if err := os.WriteFile(filepath.Join(gate, "term"), nil, 0o644); err != nil {
		t.Fatalf("write term marker: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for interrupted process to exit: %s", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(gate, "caught")); err != nil {
		t.Fatalf("TERM did not reach cleanup shell: %s", stderr.String())
	}
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("unexpected wait error: %v", waitErr)
		}
	}
	if exitCode != expectedExit {
		t.Fatalf("expected exit %d, got %d: %s", expectedExit, exitCode, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout, got %q", stdout.String())
	}
}

type imgPipeResolvedCacheFixture struct {
	Repository string
	Env        map[string]string
	Exports    string
	Args       []string
	Prefix     string
	Digest     string
}

func imgPipeNewResolvedCache(t testing.TB, dir string) imgPipeResolvedCacheFixture {
	t.Helper()
	repository := imgPipeImageFixture(t, dir)
	env, exports, args := imgPipeRemoteFixture(t, dir)
	prefix := "registry.example.invalid/build-cache/org/repo"
	env, _, digest := imgPipeInstallFakeCurl(t, dir, env, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	buildArgs := append(slices.Clone(args), "--layer-cache", prefix)
	control := imgPipeInvoke(t, repository, env, "build", buildArgs...)
	if control.ExitCode != 0 {
		t.Fatalf("resolved cache setup failed: %s", control.Stderr)
	}
	doc := imgPipeUnmarshalJSONMap(t, control.Stdout)
	published := imgPipeMapAt(t, doc, "export", "archives")
	workerBytes, err := os.ReadFile(filepath.Join(exports, "worker.oci.tar"))
	if err != nil {
		t.Fatalf("read worker.oci.tar: %v", err)
	}
	infratest.WriteFile(t, filepath.Join(dir, "worker-archive-input"), workerBytes, 0o644)
	entries, err := os.ReadDir(exports)
	if err != nil {
		t.Fatalf("readdir exports: %v", err)
	}
	for _, entry := range entries {
		archivePath := filepath.Join(exports, entry.Name())
		name := strings.TrimSuffix(entry.Name(), ".oci.tar")
		got := infratest.FileSHA256(t, archivePath)
		want := imgPipeMapAt(t, published, name)["sha256"].(string)
		if got != want {
			t.Fatalf("archive %s sha256 = %s, want %s", name, got, want)
		}
		if err := os.Remove(archivePath); err != nil {
			t.Fatalf("remove %s: %v", archivePath, err)
		}
	}
	if err := os.Remove(env["PIPELINE_DOCKER_LOG"]); err != nil {
		t.Fatalf("remove docker log: %v", err)
	}
	return imgPipeResolvedCacheFixture{
		Repository: repository,
		Env:        env,
		Exports:    exports,
		Args:       args,
		Prefix:     prefix,
		Digest:     digest,
	}
}

func imgPipeEstateArchive(t testing.TB, path, fault string, payload []byte) string {
	t.Helper()
	if payload == nil {
		payload = []byte("estate producer fixture\n")
	}
	addEntry := func(tw *tar.Writer, name string, data []byte) {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write tar body %s: %v", name, err)
		}
	}
	descriptor := func(kind string, content []byte) map[string]any {
		return map[string]any{
			"mediaType": "application/vnd.oci.image." + kind,
			"size":      len(content),
			"digest":    "sha256:" + infratest.BytesSHA256(content),
		}
	}

	var layerTar bytes.Buffer
	ltw := tar.NewWriter(&layerTar)
	addEntry(ltw, "content.txt", payload)
	if err := ltw.Close(); err != nil {
		t.Fatalf("close layer tar: %v", err)
	}
	var layerGz bytes.Buffer
	gw := gzip.NewWriter(&layerGz)
	gw.ModTime = time.Unix(0, 0)
	if _, err := gw.Write(layerTar.Bytes()); err != nil {
		t.Fatalf("write layer gzip: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close layer gzip: %v", err)
	}
	layerData := layerGz.Bytes()
	layerInfo := descriptor("layer.v1.tar+gzip", layerData)
	blobs := map[string][]byte{
		layerInfo["digest"].(string): layerData,
	}

	var leaves []map[string]any
	for _, arch := range []string{"amd64", "arm64"} {
		cfgArch := arch
		if fault == "wrong config platform" {
			cfgArch = "amd64"
		}
		cfgBytes, err := json.Marshal(map[string]any{
			"architecture": cfgArch,
			"os":           "linux",
			"rootfs": map[string]any{
				"type":     "layers",
				"diff_ids": []string{"sha256:" + infratest.BytesSHA256(layerTar.Bytes())},
			},
		})
		if err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		cfgInfo := descriptor("config.v1+json", cfgBytes)
		manifestBytes, err := json.Marshal(map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config":        cfgInfo,
			"layers":        []any{layerInfo},
			"annotations":   map[string]string{"fixture.target.architecture": arch},
		})
		if err != nil {
			t.Fatalf("marshal manifest: %v", err)
		}
		leaf := descriptor("manifest.v1+json", manifestBytes)
		leaf["platform"] = map[string]any{"os": "linux", "architecture": arch}
		leaves = append(leaves, leaf)
		blobs[cfgInfo["digest"].(string)] = cfgBytes
		if fault != "missing child" || arch != "arm64" {
			blobs[leaf["digest"].(string)] = manifestBytes
		}
	}
	switch fault {
	case "missing layer":
		delete(blobs, layerInfo["digest"].(string))
	case "duplicate platform":
		leaves[1]["platform"] = leaves[0]["platform"]
	case "duplicate child":
		leaves[1]["digest"] = leaves[0]["digest"]
	case "missing platform":
		leaves = leaves[:len(leaves)-1]
	}

	indexBytes, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     leaves,
	})
	if err != nil {
		t.Fatalf("marshal index: %v", err)
	}
	indexInfo := descriptor("index.v1+json", indexBytes)
	if fault != "missing manifest blob" {
		if fault == "mismatched manifest bytes" {
			blobs[indexInfo["digest"].(string)] = append(slices.Clone(indexBytes), '\n')
		} else {
			blobs[indexInfo["digest"].(string)] = indexBytes
		}
	}

	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	addEntry(tw, "oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	topIndex, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"manifests":     []any{indexInfo},
	})
	if err != nil {
		t.Fatalf("marshal top index: %v", err)
	}
	addEntry(tw, "index.json", topIndex)
	if fault == "duplicate tar child" {
		addEntry(tw, "blobs/sha256/"+strings.TrimPrefix(leaves[1]["digest"].(string), "sha256:"), []byte("conflicting child"))
	}
	blobKeys := make([]string, 0, len(blobs))
	for k := range blobs {
		blobKeys = append(blobKeys, k)
	}
	slices.Sort(blobKeys)
	for _, digest := range blobKeys {
		addEntry(tw, "blobs/sha256/"+strings.TrimPrefix(digest, "sha256:"), blobs[digest])
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close estate tar: %v", err)
	}
	infratest.WriteFile(t, path, out.Bytes(), 0o644)
	return indexInfo["digest"].(string)
}

func imgPipeIsTarArchive(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	tr := tar.NewReader(f)
	_, err = tr.Next()
	return err == nil
}

func imgPipeScopedImageFixture(t testing.TB, repository, dependency string, hosted bool) (string, map[string]map[string]string) {
	t.Helper()
	descriptorPath := filepath.Join(repository, ".keroack", "images.json")
	descriptor := infratest.ReadJSONMap(t, descriptorPath)

	depFiles := map[string]string{"excluded": "no"}
	for target, child := range imgPipeScopedPackages {
		depFiles[child+"/.package"] = target
	}
	infratest.InitGitRepo(t, dependency, depFiles)
	infratest.Git(t, dependency, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("9", 40)+",excluded-nested")
	infratest.Git(t, dependency, "config", "-f", ".gitmodules", "submodule.excluded-nested.path", "excluded-nested")
	infratest.Git(t, dependency, "config", "-f", ".gitmodules", "submodule.excluded-nested.url", "./inaccessible")
	infratest.Git(t, dependency, "add", "--", ".gitmodules")
	infratest.Git(t, dependency, "commit", "-qm", "record excluded nested checkout")
	first := strings.TrimSpace(infratest.Git(t, dependency, "rev-parse", "HEAD").Stdout)

	infratest.Git(t, repository, "submodule", "add", "-q", "--name", "acme/sdk", infratest.PosixPath(dependency), imgPipeScopedParent)
	infratest.Git(t, repository, "config", "-f", ".gitmodules", "submodule.acme/sdk.url", "https://github.com/acme/sdk.git")

	witnesses := map[string]map[string]string{}
	for _, target := range []string{"api", "worker"} {
		child := imgPipeScopedPackages[target]
		witnesses[target] = map[string]string{
			"path": child,
			"tree": strings.TrimSpace(infratest.Git(t, dependency, "rev-parse", first+":"+child).Stdout),
		}
	}
	images := imgPipeMapAt(t, descriptor, "images")
	declarations := map[string][]map[string]string{}
	if hosted {
		delete(images, "worker")
		declarations["api"] = []map[string]string{witnesses["api"], witnesses["worker"]}
	} else {
		for _, target := range []string{"api", "worker"} {
			declarations[target] = []map[string]string{witnesses[target]}
		}
	}
	for target, dirs := range declarations {
		img := imgPipeMapAt(t, images, target)
		buildPaths, _ := img["build_paths"].([]any)
		buildPaths = append(buildPaths, map[string]any{
			"gitlink":     imgPipeScopedParent,
			"directories": dirs,
		})
		img["build_paths"] = buildPaths
	}
	infratest.WriteJSON(t, descriptorPath, descriptor)
	infratest.GitCommitAll(t, repository, "declare scoped SDKs")
	return first, witnesses
}

const imgPipeStubSource = `package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "imgpipe-stub requires <mode> <argv0> [args...]")
		os.Exit(99)
	}
	mode := os.Args[1]
	argv0 := os.Args[2]
	args := os.Args[3:]
	switch mode {
	case "docker":
		runDocker(args)
	case "nerdctl":
		runNerdctl(filepath.Base(argv0), args)
	case "remote":
		runRemote(filepath.Base(argv0), args)
	case "curl":
		runCurl(args)
	case "staged-buildx":
		runStagedBuildx(filepath.Base(argv0), args)
	case "staged-curl":
		runStagedCurl(args)
	case "sha256sum":
		runSHA256Sum(args)
	default:
		fmt.Fprintf(os.Stderr, "unknown imgpipe-stub mode %q\n", mode)
		os.Exit(99)
	}
}

func appendJSONLine(logPath string, record any) {
	data, err := json.Marshal(record)
	if err != nil {
		fmt.Fprintln(os.Stderr, "marshal record:", err)
		os.Exit(98)
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open log:", err)
		os.Exit(98)
	}
	_, _ = f.Write(append(data, '\n'))
	_ = f.Close()
}

func argAfter(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func readJSONFile(path string) map[string]any {
	b, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read json:", err)
		os.Exit(98)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		fmt.Fprintln(os.Stderr, "unmarshal json:", err)
		os.Exit(98)
	}
	return out
}

func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func envOrNil(key string) any {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return nil
}

func printCacheImportProgress(target map[string]any) {
	list, ok := target["cache-from"].([]any)
	if !ok {
		return
	}
	for _, raw := range list {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if ref, ok := entry["ref"].(string); ok {
			fmt.Fprintf(os.Stderr, "#4 importing cache manifest from %s\n#4 DONE 0.0s\n", ref)
		}
	}
}

func runDocker(args []string) {
	record := map[string]any{"args": args}
	logPath := os.Getenv("PIPELINE_DOCKER_LOG")
	finish := func(code int) {
		appendJSONLine(logPath, record)
		os.Exit(code)
	}

	if len(args) >= 2 && args[0] == "buildx" && args[1] == "version" {
		fmt.Println("github.com/docker/buildx v0.38.1 fixture")
	} else if len(args) >= 2 && args[0] == "buildx" && args[1] == "bake" {
		recipe := readJSONFile(argAfter(args, "--file"))
		if slices.Contains(args, "--print") {
			b, _ := json.Marshal(recipe)
			fmt.Println(string(b))
		} else {
			name := args[len(args)-1]
			targets := recipe["target"].(map[string]any)
			target := targets[name].(map[string]any)
			root := target["context"].(string)
			record["recipe"] = recipe
			if os.Getenv("PIPELINE_RECORD_CONFIG") == "true" {
				record["docker_config"] = resolvePath(os.Getenv("DOCKER_CONFIG"))
				record["buildx_config"] = resolvePath(os.Getenv("BUILDX_CONFIG"))
				_, hasAuth := os.LookupEnv("DOCKER_AUTH_CONFIG")
				record["docker_auth_override"] = hasAuth
			}
			if os.Getenv("PIPELINE_RECORD_SCOPE") == "true" {
				scoped := map[string]string{}
				cwd, _ := os.Getwd()
				tp := filepath.Join(cwd, "third_party")
				if _, err := os.Stat(tp); err == nil {
					_ = filepath.WalkDir(tp, func(p string, d fs.DirEntry, err error) error {
						if err != nil || d.IsDir() {
							return nil
						}
						info, statErr := os.Stat(p)
						if statErr != nil || !info.Mode().IsRegular() {
							return nil
						}
						rel, relErr := filepath.Rel(cwd, p)
						if relErr != nil {
							return nil
						}
						b, readErr := os.ReadFile(p)
						if readErr == nil {
							scoped[filepath.ToSlash(rel)] = string(b)
						}
						return nil
					})
				}
				record["scoped_files"] = scoped
			}
			var files []string
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				info, statErr := os.Stat(p)
				if statErr == nil && info.Mode().IsRegular() {
					files = append(files, filepath.Base(p))
				}
				return nil
			})
			slices.Sort(files)
			record["files"] = files
			payloadBytes, err := os.ReadFile(filepath.Join(root, "payload.txt"))
			if err != nil {
				fmt.Fprintln(os.Stderr, "read payload.txt:", err)
				finish(57)
			}
			record["payload"] = string(payloadBytes)
			if name == os.Getenv("PIPELINE_FAIL_TARGET") {
				finish(53)
			}
			if os.Getenv("PIPELINE_REFUSE_SECOND_SOLVE") == "true" && slices.Contains(args, "--no-cache") {
				fmt.Fprintln(os.Stderr, "second solve refused")
				finish(55)
			}
			metadataPath := argAfter(args, "--metadata-file")
			if rawMeta, ok := os.LookupEnv("PIPELINE_METADATA_TEXT"); ok {
				text := strings.ReplaceAll(rawMeta, "__TARGET__", name)
				if text != "ABSENT" {
					_ = os.WriteFile(metadataPath, []byte(text), 0o644)
				}
			} else {
				meta, _ := json.Marshal(map[string]any{
					name: map[string]any{"containerimage.digest": "sha256:" + strings.Repeat("a", 64)},
				})
				_ = os.WriteFile(metadataPath, meta, 0o644)
			}
			if slices.Contains(args, "--progress=plain") {
				printCacheImportProgress(target)
			}
		}
	} else if len(args) >= 2 && (args[0] == "image" || args[0] == "manifest") && args[1] == "inspect" {
		if os.Getenv("PIPELINE_CACHE_HIT") != "true" {
			fmt.Fprintln(os.Stderr, "manifest unknown")
			finish(1)
		}
	} else if len(args) >= 2 && args[0] == "buildx" && args[1] == "ls" {
		statePath := strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".builder.json"
		if _, err := os.Stat(statePath); err == nil {
			b := readJSONFile(statePath)
			bName, _ := b["name"].(string)
			bImage, _ := b["image"].(string)
			bOwner, _ := b["owner"].(string)
			fmt.Println(strings.Join([]string{bName, "docker-container", "1", bName + "0", bImage, bOwner}, "|"))
		}
		if os.Getenv("PIPELINE_FOREIGN_BUILDER") == "true" {
			fmt.Println("foreign|docker-container|1|foreign0|moby/buildkit:mutable|")
		}
	} else if len(args) >= 2 && args[0] == "buildx" && args[1] == "create" {
		var img, owner string
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--driver-opt" {
				if v, ok := strings.CutPrefix(args[i+1], "image="); ok {
					img = v
				}
				if v, ok := strings.CutPrefix(args[i+1], "env.KEROACK_IMAGE_OWNER="); ok {
					owner = v
				}
			}
		}
		builder := map[string]string{
			"name":  argAfter(args, "--name"),
			"image": img,
			"owner": owner,
		}
		statePath := strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".builder.json"
		b, _ := json.Marshal(builder)
		_ = os.WriteFile(statePath, b, 0o644)
		fmt.Println("fixture builder")
	} else if len(args) >= 2 && args[0] == "buildx" && args[1] == "inspect" {
		if slices.Contains(args, "--format") {
			fmt.Fprintln(os.Stderr, "unknown flag: --format")
			finish(125)
		}
	} else if len(args) >= 2 && args[0] == "container" && args[1] == "inspect" {
		fmt.Println(os.Getenv("PIPELINE_BUILDKIT"))
	} else if len(args) >= 3 && args[0] == "buildx" && args[1] == "imagetools" && args[2] == "inspect" {
		if slices.Contains(args, "--raw") && os.Getenv("PIPELINE_CACHE_HIT") != "true" {
			fmt.Fprintf(os.Stderr, "ERROR: %s: not found\n", args[len(args)-1])
			finish(1)
		}
		fmt.Println("sha256:" + strings.Repeat("a", 64))
	} else if len(args) == 0 || (args[0] != "tag" && args[0] != "push" && args[0] != "pull") {
		fmt.Fprintln(os.Stderr, "unexpected docker operation", args)
		finish(91)
	}
	finish(0)
}

func runNerdctl(client string, args []string) {
	record := map[string]any{
		"client":        client,
		"args":          args,
		"buildx_config": envOrNil("BUILDX_CONFIG"),
	}
	logPath := os.Getenv("PIPELINE_DOCKER_LOG")
	finish := func(code int) {
		appendJSONLine(logPath, record)
		os.Exit(code)
	}
	storePath := os.Getenv("FAKE_IMAGE_STORE")
	var images []string
	if b, err := os.ReadFile(storePath); err == nil {
		_ = json.Unmarshal(b, &images)
	}
	saveImages := func() {
		b, _ := json.Marshal(images)
		_ = os.WriteFile(storePath, b, 0o644)
	}

	if client == "docker" {
		fmt.Fprintln(os.Stderr, "Docker must not be invoked")
		finish(95)
	}
	if client == "buildx" {
		if len(args) == 1 && args[0] == "version" {
			fmt.Println("github.com/docker/buildx v0.38.1 fixture")
		} else if len(args) >= 1 && args[0] == "bake" {
			recipe := readJSONFile(argAfter(args, "--file"))
			if slices.Contains(args, "--print") {
				b, _ := json.Marshal(recipe)
				fmt.Println(string(b))
			} else {
				name := args[len(args)-1]
				targets := recipe["target"].(map[string]any)
				target := targets[name].(map[string]any)
				record["recipe"] = recipe
				ctxDir := target["context"].(string)
				var files []string
				_ = filepath.WalkDir(ctxDir, func(p string, d fs.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return nil
					}
					info, statErr := os.Stat(p)
					if statErr == nil && info.Mode().IsRegular() {
						rel, relErr := filepath.Rel(ctxDir, p)
						if relErr == nil {
							files = append(files, filepath.ToSlash(rel))
						}
					}
					return nil
				})
				slices.Sort(files)
				record["files"] = files
				if name == os.Getenv("PIPELINE_FAIL_TARGET") {
					finish(53)
				}
				outputs := target["output"].([]any)
				dest := outputs[0].(map[string]any)["dest"].(string)
				tagsBytes, _ := json.Marshal(target["tags"])
				_ = os.WriteFile(dest, tagsBytes, 0o644)
				meta, _ := json.Marshal(map[string]any{
					name: map[string]any{"containerimage.digest": "sha256:" + strings.Repeat("c", 64)},
				})
				_ = os.WriteFile(argAfter(args, "--metadata-file"), meta, 0o644)
			}
		} else if len(args) >= 1 && args[0] == "create" {
			if argAfter(args, "--driver") != "remote" || !strings.HasPrefix(args[len(args)-1], "unix://") || slices.Contains(args, "--use") {
				fmt.Fprintln(os.Stderr, "invalid buildx create args:", args)
				finish(96)
			}
		} else if len(args) >= 1 && args[0] == "inspect" {
			// ok
		} else if len(args) >= 2 && args[0] == "imagetools" && args[1] == "inspect" {
			if slices.Contains(args, "--raw") && os.Getenv("PIPELINE_CACHE_HIT") != "true" {
				fmt.Fprintf(os.Stderr, "ERROR: %s: not found\n", args[len(args)-1])
				finish(1)
			}
			fmt.Println("sha256:" + strings.Repeat("a", 64))
		} else {
			finish(91)
		}
		finish(0)
	}

	if len(args) == 1 && args[0] == "--version" {
		ver := os.Getenv("FAKE_NERDCTL_VERSION")
		if ver == "" {
			ver = "2.4.1"
		}
		fmt.Println("nerdctl version " + ver)
		finish(0)
	}
	expectedPrefix := []string{
		"--data-root", os.Getenv("IMAGE_BUILDER_STATE_ROOT") + "/nerdctl",
		"--address", os.Getenv("IMAGE_CONTAINERD_ADDRESS"),
		"--namespace", "images",
		"--snapshotter", "overlayfs",
	}
	if len(args) < len(expectedPrefix) || !slices.Equal(args[:len(expectedPrefix)], expectedPrefix) {
		fmt.Fprintf(os.Stderr, "unexpected nerdctl prefix: %v != %v\n", args, expectedPrefix)
		finish(97)
	}
	op := args[len(expectedPrefix):]
	record["operation"] = op
	if len(op) >= 2 && op[0] == "container" && op[1] == "inspect" {
		b, err := os.ReadFile(os.Getenv("FAKE_BUILDER_METADATA"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			finish(1)
		}
		fmt.Println(string(b))
	} else if len(op) >= 2 && op[0] == "image" && op[1] == "inspect" {
		if fail := os.Getenv("FAKE_INSPECT_FAILURE"); fail != "" {
			fmt.Fprintln(os.Stderr, fail)
			finish(1)
		}
		if !slices.Contains(images, op[len(op)-1]) && os.Getenv("PIPELINE_CACHE_HIT") != "true" {
			fmt.Fprintf(os.Stderr, "time=\"2026-09-14T17:00:00Z\" level=fatal msg=\"1 errors:\\nno such image: %s\"\n", op[len(op)-1])
			finish(1)
		}
		fmt.Println("[]")
	} else if len(op) >= 1 && op[0] == "load" {
		if os.Getenv("FAKE_LOAD_FAILURE") == "true" {
			finish(54)
		}
		b, err := os.ReadFile(argAfter(op, "--input"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			finish(1)
		}
		var loaded []string
		if err := json.Unmarshal(b, &loaded); err != nil {
			fmt.Fprintln(os.Stderr, err)
			finish(1)
		}
		images = append(images, loaded...)
		saveImages()
	} else if len(op) >= 1 && op[0] == "pull" {
		images = append(images, op[len(op)-1])
		saveImages()
	} else if len(op) >= 3 && op[0] == "tag" {
		if !slices.Contains(images, op[1]) {
			fmt.Fprintln(os.Stderr, "tag missing source:", op[1])
			finish(93)
		}
		images = append(images, op[2])
		saveImages()
	} else if len(op) >= 1 && op[0] == "push" {
		if !slices.Contains(images, op[len(op)-1]) {
			fmt.Fprintln(os.Stderr, "push missing image:", op[len(op)-1])
			finish(94)
		}
	} else {
		finish(92)
	}
	finish(0)
}

func runRemote(client string, args []string) {
	record := map[string]any{"client": client, "args": args}
	logPath := os.Getenv("PIPELINE_DOCKER_LOG")
	finish := func(code int) {
		appendJSONLine(logPath, record)
		os.Exit(code)
	}
	if client != "buildx" {
		fmt.Fprintln(os.Stderr, client+" must not be invoked")
		finish(95)
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Println("github.com/docker/buildx v0.38.1 fixture")
	} else if len(args) >= 1 && args[0] == "bake" {
		recipe := readJSONFile(argAfter(args, "--file"))
		if slices.Contains(args, "--print") {
			b, _ := json.Marshal(recipe)
			fmt.Println(string(b))
		} else {
			record["recipe"] = recipe
			name := args[len(args)-1]
			targets := recipe["target"].(map[string]any)
			target := targets[name].(map[string]any)
			ctxDir := target["context"].(string)
			var chunks [][]byte
			symlinks := []string{}
			_ = filepath.WalkDir(ctxDir, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.Type()&os.ModeSymlink != 0 {
					symlinks = append(symlinks, p)
					return nil
				}
				if d.IsDir() {
					return nil
				}
				if b, readErr := os.ReadFile(p); readErr == nil {
					chunks = append(chunks, b)
				}
				return nil
			})
			contextBytes := bytes.Join(chunks, []byte{0})
			canary := []byte("cache-robot:fake-canary-secret")
			canarySecret := []byte("fake-canary-secret")
			canaryB64 := []byte(base64.StdEncoding.EncodeToString(canary))
			record["context_has_canary"] = bytes.Contains(contextBytes, canary) ||
				bytes.Contains(contextBytes, canarySecret) ||
				bytes.Contains(contextBytes, canaryB64)
			record["context_symlinks"] = symlinks
			if contexts, ok := target["contexts"].(map[string]any); ok && len(contexts) > 0 {
				namedDirs := map[string]bool{}
				for k, v := range contexts {
					if s, ok := v.(string); ok {
						info, err := os.Stat(s)
						namedDirs[k] = err == nil && info.IsDir()
					}
				}
				record["named_context_directories"] = namedDirs
			}
			dfBytes, _ := os.ReadFile(target["dockerfile"].(string))
			record["run_secret_mount"] = bytes.Contains(dfBytes, []byte("--mount=type=secret"))
			if os.Getenv("FAKE_CAPTURE_ENV") == "1" {
				envMap := map[string]string{}
				for _, pair := range os.Environ() {
					if k, v, ok := strings.Cut(pair, "="); ok {
						envMap[k] = v
					}
				}
				record["environment"] = envMap
			} else {
				record["environment"] = nil
			}
			outputs := target["output"].([]any)
			dest := outputs[0].(map[string]any)["dest"].(string)
			parentInfo, err := os.Stat(filepath.Dir(dest))
			if err == nil {
				record["archive_parent_mode"] = int(parentInfo.Mode().Perm())
			}
			record["progress_no_trunc"] = envOrNil("PROGRESS_NO_TRUNC")
			_, hasDAC := os.LookupEnv("DOCKER_AUTH_CONFIG")
			record["docker_auth_config_present"] = hasDAC
			record["ssl_cert_file"] = envOrNil("SSL_CERT_FILE")
			_, hasSSLKeyLog := os.LookupEnv("SSLKEYLOGFILE")
			record["ssl_key_log_present"] = hasSSLKeyLog
			secretNames := []string{}
			for _, pair := range os.Environ() {
				if k, _, ok := strings.Cut(pair, "="); ok {
					if strings.Contains(k, "AUTHFILE") || strings.Contains(k, "SECRET") || strings.Contains(k, "TOKEN") {
						secretNames = append(secretNames, k)
					}
				}
			}
			record["env_secret_names"] = secretNames
			if progress := os.Getenv("FAKE_BAKE_PROGRESS"); progress != "" {
				fmt.Fprint(os.Stderr, strings.ReplaceAll(progress, "__TARGET__", name))
			} else if slices.Contains(args, "--progress=plain") {
				printCacheImportProgress(target)
			}
			digest := os.Getenv("FAKE_IMAGE_DIGEST")
			if digest == "" {
				digest = "sha256:" + strings.Repeat("c", 64)
			}
			fixture := os.Getenv("FAKE_OCI_ARCHIVE")
			if slices.Contains(args, "--no-cache") {
				if v := os.Getenv("FAKE_REBUILD_ARCHIVE"); v != "" {
					fixture = v
				}
				if v := os.Getenv("FAKE_REBUILD_DIGEST"); v != "" {
					digest = v
				}
			}
			if fixture != "" {
				b, err := os.ReadFile(fixture)
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					finish(1)
				}
				_ = os.WriteFile(dest, b, 0o644)
			} else {
				digestsStr := os.Getenv("FAKE_ARCHIVE_DIGESTS")
				if digestsStr == "" {
					digestsStr = digest
				}
				var manifests []map[string]string
				for _, d := range strings.Fields(digestsStr) {
					manifests = append(manifests, map[string]string{"digest": d})
				}
				indexBytes, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": manifests})
				var buf bytes.Buffer
				tw := tar.NewWriter(&buf)
				_ = tw.WriteHeader(&tar.Header{Name: "index.json", Mode: 0o644, Size: int64(len(indexBytes)), Typeflag: tar.TypeReg})
				_, _ = tw.Write(indexBytes)
				_ = tw.Close()
				_ = os.WriteFile(dest, buf.Bytes(), 0o644)
			}
			meta, _ := json.Marshal(map[string]any{
				name: map[string]any{"containerimage.digest": digest},
			})
			_ = os.WriteFile(argAfter(args, "--metadata-file"), meta, 0o644)
			if name == os.Getenv("PIPELINE_FAIL_AFTER_ARCHIVE") {
				fmt.Fprintln(os.Stderr, "quota exceeded during export")
				finish(54)
			}
		}
	} else if len(args) >= 1 && args[0] == "create" {
		// ok
	} else if len(args) >= 1 && args[0] == "inspect" && slices.Contains(args, "--bootstrap") {
		fmt.Println("Name:          keroack-remote\nDriver:        remote")
		ver, ok := os.LookupEnv("FAKE_BUILDKIT_VERSION")
		if !ok {
			ver = "v0.34.2"
		}
		if ver != "" {
			fmt.Println("BuildKit version: " + ver)
		}
	} else {
		finish(91)
	}
	finish(0)
}

func runCurl(args []string) {
	configBytes, _ := io.ReadAll(os.Stdin)
	type curlControl struct {
		Status       int     ` + "`json:\"status\"`" + `
		Body         string  ` + "`json:\"body\"`" + `
		ExitCode     int     ` + "`json:\"exit_code\"`" + `
		HeaderDigest *string ` + "`json:\"header_digest\"`" + `
	}
	b, err := os.ReadFile(os.Getenv("FAKE_CURL_CONTROL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var ctrl curlControl
	if err := json.Unmarshal(b, &ctrl); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if ctrl.Status == 0 {
		ctrl.Status = 200
	}
	logPath := os.Getenv("FAKE_CURL_LOG")
	var records []map[string]any
	if existing, err := os.ReadFile(logPath); err == nil {
		_ = json.Unmarshal(existing, &records)
	}
	authPresent := false
	for line := range strings.SplitSeq(string(configBytes), "\n") {
		if strings.Contains(line, "Authorization:") {
			authPresent = true
			break
		}
	}
	records = append(records, map[string]any{
		"args":          args,
		"auth_present":  authPresent,
		"sslkeylogfile": envOrNil("SSLKEYLOGFILE"),
	})
	recBytes, _ := json.Marshal(records)
	_ = os.WriteFile(logPath, recBytes, 0o644)

	outputPath := argAfter(args, "--output")
	_ = os.WriteFile(outputPath, []byte(ctrl.Body), 0o644)
	if hdrPath := argAfter(args, "--dump-header"); hdrPath != "" {
		digest := "sha256:" + sha256Hex([]byte(ctrl.Body))
		headerDigest := digest
		if ctrl.HeaderDigest != nil {
			headerDigest = *ctrl.HeaderDigest
		}
		headers := fmt.Sprintf("HTTP/1.1 %d OK\r\n", ctrl.Status)
		if headerDigest != "" {
			headers += fmt.Sprintf("Docker-Content-Digest: %s\r\n", headerDigest)
		}
		_ = os.WriteFile(hdrPath, []byte(headers), 0o644)
	}
	fmt.Printf("%d", ctrl.Status)
	if ctrl.ExitCode != 0 {
		os.Exit(ctrl.ExitCode)
	}
}

func stagedManifestFor(targetName string, platforms []any, salt string) (string, string) {
	var doc map[string]any
	if len(platforms) == 2 {
		amd := "sha256:" + sha256Hex([]byte(fmt.Sprintf("%s:amd64:%s", targetName, salt)))
		arm := "sha256:" + sha256Hex([]byte(fmt.Sprintf("%s:arm64:%s", targetName, salt)))
		doc = map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.index.v1+json",
			"manifests": []any{
				map[string]any{
					"mediaType": "application/vnd.oci.image.manifest.v1+json",
					"digest":    amd,
					"size":      512,
					"platform":  map[string]any{"os": "linux", "architecture": "amd64"},
				},
				map[string]any{
					"mediaType": "application/vnd.oci.image.manifest.v1+json",
					"digest":    arm,
					"size":      512,
					"platform":  map[string]any{"os": "linux", "architecture": "arm64"},
				},
			},
		}
	} else {
		cfg := "sha256:" + sha256Hex([]byte(fmt.Sprintf("%s:cfg:%s", targetName, salt)))
		layer := "sha256:" + sha256Hex([]byte(fmt.Sprintf("%s:layer:%s", targetName, salt)))
		doc = map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config": map[string]any{
				"mediaType": "application/vnd.oci.image.config.v1+json",
				"digest":    cfg,
				"size":      128,
			},
			"layers": []any{
				map[string]any{
					"mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
					"digest":    layer,
					"size":      256,
				},
			},
		}
	}
	bodyBytes, _ := json.Marshal(doc)
	return string(bodyBytes), "sha256:" + sha256Hex(bodyBytes)
}

func runStagedBuildx(client string, args []string) {
	record := map[string]any{"client": client, "args": args}
	logPath := os.Getenv("PIPELINE_DOCKER_LOG")
	storePath := os.Getenv("FAKE_STAGE_STORE")
	finish := func(code int) {
		appendJSONLine(logPath, record)
		os.Exit(code)
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Println("github.com/docker/buildx v0.38.1 fixture")
	} else if len(args) >= 1 && args[0] == "create" {
		// ok
	} else if len(args) >= 1 && args[0] == "inspect" && slices.Contains(args, "--bootstrap") {
		fmt.Println("Name:          keroack-remote\nDriver:        remote")
		ver := os.Getenv("FAKE_BUILDKIT_VERSION")
		if ver == "" {
			ver = "v0.34.2"
		}
		fmt.Println("BuildKit version: " + ver)
	} else if len(args) >= 1 && args[0] == "bake" {
		recipe := readJSONFile(argAfter(args, "--file"))
		if slices.Contains(args, "--print") {
			b, _ := json.Marshal(recipe)
			fmt.Println(string(b))
		} else {
			name := args[len(args)-1]
			targets := recipe["target"].(map[string]any)
			target := targets[name].(map[string]any)
			record["recipe"] = recipe
			record["ssl_cert_file"] = envOrNil("SSL_CERT_FILE")
			_, hasDAC := os.LookupEnv("DOCKER_AUTH_CONFIG")
			record["docker_auth_config_present"] = hasDAC
			if slices.Contains(args, "--progress=plain") {
				printCacheImportProgress(target)
			}
			outputs := target["output"].([]any)
			out := outputs[0].(map[string]any)
			platforms, _ := target["platforms"].([]any)
			body, digest := stagedManifestFor(name, platforms, "")
			if slices.Contains(args, "--no-cache") {
				if v := os.Getenv("FAKE_REBUILD_DIGEST"); v != "" {
					digest = v
				}
			} else if out["type"] == "registry" {
				store := map[string]string{}
				if b, err := os.ReadFile(storePath); err == nil {
					_ = json.Unmarshal(b, &store)
				}
				if os.Getenv("FAKE_STAGE_OMIT_PUSH") != name {
					pushedBody := body
					if os.Getenv("FAKE_STAGE_CORRUPT_PUSH") == name {
						pushedBody, _ = stagedManifestFor(name, platforms, "tampered")
					}
					store[out["name"].(string)] = pushedBody
					sb, _ := json.Marshal(store)
					_ = os.WriteFile(storePath, sb, 0o644)
				}
			}
			meta, _ := json.Marshal(map[string]any{
				name: map[string]any{"containerimage.digest": digest},
			})
			_ = os.WriteFile(argAfter(args, "--metadata-file"), meta, 0o644)
		}
	} else {
		finish(91)
	}
	finish(0)
}

var stagedURLPattern = regexp.MustCompile(` + "`^https?://([^/]+)/v2/(.+)/manifests/([^/]+)$`" + `)

func runStagedCurl(args []string) {
	configBytes, _ := io.ReadAll(os.Stdin)
	store := map[string]string{}
	if b, err := os.ReadFile(os.Getenv("FAKE_STAGE_STORE")); err == nil {
		_ = json.Unmarshal(b, &store)
	}
	logPath := os.Getenv("FAKE_CURL_LOG")
	var records []map[string]any
	if existing, err := os.ReadFile(logPath); err == nil {
		_ = json.Unmarshal(existing, &records)
	}
	rawURL := args[len(args)-1]
	m := stagedURLPattern.FindStringSubmatch(rawURL)
	if m == nil {
		fmt.Fprintf(os.Stderr, "unexpected url: %s\n", rawURL)
		os.Exit(1)
	}
	ref := m[1] + "/" + m[2] + ":" + m[3]
	records = append(records, map[string]any{
		"url":          rawURL,
		"ref":          ref,
		"auth_present": strings.Contains(string(configBytes), "Authorization:"),
	})
	recBytes, _ := json.Marshal(records)
	_ = os.WriteFile(logPath, recBytes, 0o644)

	outputPath := argAfter(args, "--output")
	headerPath := argAfter(args, "--dump-header")
	if body, ok := store[ref]; ok {
		digest := "sha256:" + sha256Hex([]byte(body))
		_ = os.WriteFile(outputPath, []byte(body), 0o644)
		_ = os.WriteFile(headerPath, []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nDocker-Content-Digest: %s\r\n", digest)), 0o644)
		fmt.Print("200")
	} else {
		body := ` + "`{\"errors\":[{\"code\":\"NOT_FOUND\"}]}`" + `
		_ = os.WriteFile(outputPath, []byte(body), 0o644)
		_ = os.WriteFile(headerPath, []byte("HTTP/1.1 404 Not Found\r\n"), 0o644)
		fmt.Print("404")
	}
}

func runSHA256Sum(args []string) {
	realBin := os.Getenv("IMGPIPE_REAL_SHA256SUM")
	if len(args) > 0 {
		cmd := exec.Command(realBin, args...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				os.Exit(ee.ExitCode())
			}
			os.Exit(1)
		}
		os.Exit(0)
	}
	data, _ := io.ReadAll(os.Stdin)
	sample, _ := os.ReadFile(os.Getenv("IMGPIPE_SHA_SAMPLE"))
	stage := os.Getenv("IMGPIPE_SHA_STAGE")
	fault := os.Getenv("IMGPIPE_SHA_FAULT")
	selected := bytes.Equal(data, sample)
	if selected && stage == "second-archive" {
		raw, _ := os.ReadFile(os.Getenv("PIPELINE_DOCKER_LOG"))
		lines := strings.Split(strings.TrimRight(string(raw), "\r\n"), "\n")
		selected = false
		if len(lines) > 0 && lines[len(lines)-1] != "" {
			var last map[string]any
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err == nil {
				if rawArgs, ok := last["args"].([]any); ok && len(rawArgs) > 0 {
					var a []string
					for _, x := range rawArgs {
						if s, ok := x.(string); ok {
							a = append(a, s)
						}
					}
					selected = slices.Contains(a, "--metadata-file") && a[len(a)-1] == "worker"
				}
			}
		}
	}
	if selected {
		_ = os.WriteFile(os.Getenv("IMGPIPE_SHA_FIRED"), []byte(stage), 0o644)
		if fault == "malformed" {
			_, _ = os.Stdout.Write([]byte("invalid checksum  -\n"))
			os.Exit(0)
		}
	}
	cmd := exec.Command(realBin)
	cmd.Stdin = bytes.NewReader(data)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	rc := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			rc = ee.ExitCode()
		} else {
			rc = 1
		}
	}
	_, _ = os.Stdout.Write(out.Bytes())
	if selected && fault == "io" && rc == 0 {
		os.Exit(74)
	}
	os.Exit(rc)
}
`

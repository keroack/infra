package imagetest_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

const (
	imgBaseRepository = "registry.example.invalid/acme/widget"
)

var (
	imgBaseImage          = imgBaseRepository + "@sha256:" + strings.Repeat("a", 64)
	imgBaseDigestCacheRef = "registry.example.invalid/p/api@sha256:" + strings.Repeat("a", 64)

	// These descriptors follow BuildKit's exported manifest and index shapes.
	imgBaseCacheConfigDescriptor = map[string]any{
		"mediaType": "application/vnd.buildkit.cacheconfig.v0",
		"digest":    "sha256:" + strings.Repeat("b", 64),
		"size":      24,
	}
	imgBaseCacheLayerDescriptor = map[string]any{
		"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
		"digest":    "sha256:" + strings.Repeat("c", 64),
		"size":      128,
	}
)

type imgBaseBuiltBinary struct {
	path string
	err  error
}

const imgBaseFakeCurlMainSource = `package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type controlDoc struct {
	Status       *int    ` + "`json:\"status\"`" + `
	Body         string  ` + "`json:\"body\"`" + `
	HeaderDigest *string ` + "`json:\"header_digest\"`" + `
	HeaderName   string  ` + "`json:\"header_name\"`" + `
	ExitCode     int     ` + "`json:\"exit_code\"`" + `
}

type recordDoc struct {
	Args             []string          ` + "`json:\"args\"`" + `
	Stdin            string            ` + "`json:\"stdin\"`" + `
	DockerAuthConfig *string           ` + "`json:\"docker_auth_config\"`" + `
	SSLKeyLogFile    *string           ` + "`json:\"sslkeylogfile\"`" + `
	WorkMode         uint32            ` + "`json:\"work_mode\"`" + `
	ConfigMode       uint32            ` + "`json:\"config_mode\"`" + `
	Environment      map[string]string ` + "`json:\"environment\"`" + `
}

func main() {
	args := os.Args[1:]
	stdinBytes, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read stdin: %v\n", err)
		os.Exit(1)
	}
	controlRaw, err := os.ReadFile(os.Getenv("FAKE_CURL_CONTROL"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "read control: %v\n", err)
		os.Exit(1)
	}
	var ctrl controlDoc
	if err := json.Unmarshal(controlRaw, &ctrl); err != nil {
		fmt.Fprintf(os.Stderr, "parse control: %v\n", err)
		os.Exit(1)
	}
	logPath := os.Getenv("FAKE_CURL_LOG")
	var records []recordDoc
	if existing, err := os.ReadFile(logPath); err == nil {
		if err := json.Unmarshal(existing, &records); err != nil {
			fmt.Fprintf(os.Stderr, "parse log: %v\n", err)
			os.Exit(1)
		}
	}
	outIdx := slices.Index(args, "--output")
	if outIdx < 0 || outIdx+1 >= len(args) {
		fmt.Fprintln(os.Stderr, "missing --output argument")
		os.Exit(1)
	}
	outputPath := args[outIdx+1]
	workDir := filepath.Dir(outputPath)
	workInfo, err := os.Stat(workDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stat work dir: %v\n", err)
		os.Exit(1)
	}
	cfgInfo, err := os.Stat(filepath.Join(workDir, "cfg"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "stat cfg: %v\n", err)
		os.Exit(1)
	}

	var dockerAuth *string
	if v, ok := os.LookupEnv("DOCKER_AUTH_CONFIG"); ok {
		dockerAuth = &v
	}
	var sslKeyLog *string
	if v, ok := os.LookupEnv("SSLKEYLOGFILE"); ok {
		sslKeyLog = &v
	}
	var capturedEnv map[string]string
	if os.Getenv("FAKE_CURL_CAPTURE_ENV") == "1" {
		capturedEnv = make(map[string]string)
		for _, pair := range os.Environ() {
			if k, v, ok := strings.Cut(pair, "="); ok {
				capturedEnv[k] = v
			}
		}
	}

	records = append(records, recordDoc{
		Args:             args,
		Stdin:            string(stdinBytes),
		DockerAuthConfig: dockerAuth,
		SSLKeyLogFile:    sslKeyLog,
		WorkMode:         uint32(workInfo.Mode().Perm()),
		ConfigMode:       uint32(cfgInfo.Mode().Perm()),
		Environment:      capturedEnv,
	})
	encodedLog, err := json.Marshal(records)
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal log: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(logPath, encodedLog, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write log: %v\n", err)
		os.Exit(1)
	}

	statusNum := 200
	if ctrl.Status != nil {
		statusNum = *ctrl.Status
	}
	status := strconv.Itoa(statusNum)
	bodyBytes := []byte(ctrl.Body)
	if err := os.WriteFile(outputPath, bodyBytes, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write body: %v\n", err)
		os.Exit(1)
	}
	if hdrIdx := slices.Index(args, "--dump-header"); hdrIdx >= 0 && hdrIdx+1 < len(args) {
		sum := sha256.Sum256(bodyBytes)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		headerDigest := digest
		if ctrl.HeaderDigest != nil {
			headerDigest = *ctrl.HeaderDigest
		}
		headerName := ctrl.HeaderName
		if headerName == "" {
			headerName = "Docker-Content-Digest"
		}
		headers := fmt.Sprintf("HTTP/1.1 %s OK\r\n%s: %s\r\n", status, headerName, headerDigest)
		if err := os.WriteFile(args[hdrIdx+1], []byte(headers), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write headers: %v\n", err)
			os.Exit(1)
		}
	}
	fmt.Print(status)
	if ctrl.ExitCode != 0 {
		os.Exit(ctrl.ExitCode)
	}
}
`

var imgBaseCompileFakeCurl = sync.OnceValue(func() imgBaseBuiltBinary {
	dir, err := os.MkdirTemp("", "keroack-fake-curl-*")
	if err != nil {
		return imgBaseBuiltBinary{err: fmt.Errorf("mktemp for fake-curl: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fake_curl\n\ngo 1.27\n"), 0o644); err != nil {
		return imgBaseBuiltBinary{err: fmt.Errorf("write fake-curl go.mod: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(imgBaseFakeCurlMainSource), 0o644); err != nil {
		return imgBaseBuiltBinary{err: fmt.Errorf("write fake-curl main.go: %w", err)}
	}
	exeName := "fake-curl"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	binPath := filepath.Join(dir, exeName)
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", binPath, ".")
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
	if out, err := cmd.CombinedOutput(); err != nil {
		return imgBaseBuiltBinary{err: fmt.Errorf("build fake-curl: %w\n%s", err, string(out))}
	}
	return imgBaseBuiltBinary{path: binPath}
})

func imgBaseFakeCurlBin(t testing.TB) string {
	t.Helper()
	res := imgBaseCompileFakeCurl()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.path
}

func imgBaseComposeScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "internal", "images", "compose-image-references.sh")
}

func imgBaseLayerCacheScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "internal", "images", "layer-cache.sh")
}

func imgBaseProbeScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "internal", "images", "probe-image-availability.sh")
}

func imgBasePublishScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "internal", "images", "publish-image.sh")
}

func imgBaseSHA256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func imgBaseMustJSON(t testing.TB, doc any) string {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(data)
}

func imgBaseCloneMap(src map[string]any, updates map[string]any) map[string]any {
	out := make(map[string]any, len(src)+len(updates))
	maps.Copy(out, src)
	maps.Copy(out, updates)
	return out
}

func imgBaseRunCompose(t testing.TB, repo, commit, buildPaths string, check bool, overrides map[string]string) infratest.CmdResult {
	t.Helper()
	if buildPaths == "" {
		buildPaths = "build"
	}
	env := map[string]string{
		"BUILD_PATHS":   buildPaths,
		"COMMIT_OID":    commit,
		"GITHUB_OUTPUT": filepath.ToSlash(filepath.Join(repo, "github-output.txt")),
		"GIT_REF":       "refs/heads/feature/example",
		"REPOSITORY":    imgBaseRepository,
		"SUFFIX":        "runtime",
		"VERSION":       "v1.2.3",
	}
	maps.Copy(env, overrides)
	opts := infratest.CmdOptions{Dir: repo, Env: env}
	if check {
		return infratest.RunBash(t, opts, imgBaseComposeScript(t), "compose")
	}
	return infratest.TryBash(t, opts, imgBaseComposeScript(t), "compose")
}

func imgBaseCompose(t testing.TB, repo, commit, buildPaths, gitRef, version string) map[string]string {
	t.Helper()
	if buildPaths == "" {
		buildPaths = "build"
	}
	if gitRef == "" {
		gitRef = "refs/heads/feature/example"
	}
	if version == "" {
		version = "v1.2.3"
	}
	res := imgBaseRunCompose(t, repo, commit, buildPaths, true, map[string]string{
		"GIT_REF": gitRef,
		"VERSION": version,
	})
	if res.Stderr != "" {
		t.Fatalf("expected empty stderr, got %q", res.Stderr)
	}
	values := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimRight(strings.ReplaceAll(res.Stdout, "\r\n", "\n"), "\n"), "\n") {
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("malformed compose output line %q", line)
		}
		values[k] = v
	}
	if _, err := os.Stat(filepath.Join(repo, "github-output.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected github-output.txt not to exist, stat err=%v", err)
	}
	expectedKeys := []string{"branch", "build_input", "cache", "full_commit", "version"}
	actualKeys := make([]string, 0, len(values))
	for k := range values {
		actualKeys = append(actualKeys, k)
	}
	slices.Sort(actualKeys)
	if !slices.Equal(actualKeys, expectedKeys) {
		t.Fatalf("compose keys = %v, want %v", actualKeys, expectedKeys)
	}
	if !strings.HasSuffix(values["full_commit"], commit) {
		t.Fatalf("full_commit %q does not end with %q", values["full_commit"], commit)
	}
	return values
}

func imgBaseComposeFailure(t testing.TB, repo, commit, buildPaths, message string) {
	t.Helper()
	res := imgBaseRunCompose(t, repo, commit, buildPaths, false, nil)
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, message) {
		t.Fatalf("expected failure containing %q, got exit=%d stderr=%q", message, res.ExitCode, res.Stderr)
	}
}

func imgBaseExportContext(t testing.TB, repo, commit, buildPaths string) string {
	t.Helper()
	if buildPaths == "" {
		buildPaths = "build"
	}
	destination := filepath.Join(filepath.Dir(repo), filepath.Base(repo)+"-context")
	res := infratest.RunBash(t, infratest.CmdOptions{
		Dir: repo,
		Env: map[string]string{
			"BUILD_PATHS": buildPaths,
			"COMMIT_OID":  commit,
		},
	}, imgBaseComposeScript(t), "export", infratest.PosixPath(destination))
	if res.Stdout != "" || res.Stderr != "" {
		t.Fatalf("expected empty stdout/stderr from export, got stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	return destination
}

func imgBaseImageRepository(t testing.TB, dir string) (string, string) {
	t.Helper()
	repo := filepath.Join(dir, "image repository")
	oid := infratest.InitGitRepo(t, repo, map[string]string{
		"README.md":                  "unrelated\n",
		"build/Dockerfile":           "FROM scratch\n",
		"build/app.sh":               "#!/bin/sh\n",
		"build/file with spaces.txt": "space\n",
	})
	return repo, oid
}

func imgBaseSubmoduleRepository(t testing.TB, dir string) (string, string, string) {
	t.Helper()
	dependency := filepath.Join(dir, "dependency")
	infratest.InitGitRepo(t, dependency, map[string]string{"value.txt": "one\n"})
	repo, _ := imgBaseImageRepository(t, dir)
	infratest.Git(t, repo, "submodule", "add", "-q", infratest.PosixPath(dependency), "build/vendor")
	return repo, dependency, infratest.GitCommitAll(t, repo, "add vendored dependency")
}

func imgBaseRecordPatch(t testing.TB, repo string) string {
	t.Helper()
	diff := infratest.Git(t, filepath.Join(repo, "build", "vendor"), "diff", "HEAD", "--binary").Stdout
	infratest.WriteFile(t, filepath.Join(repo, "build", "vendor.patch"), []byte(diff), 0o644)
	return infratest.GitCommitAll(t, repo, "record vendor patch")
}

func imgBaseRunFakeDocker(t testing.TB, dir, script, command, dockerCase string, values map[string]string) (infratest.CmdResult, [][]string, string) {
	t.Helper()
	execDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(execDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", execDir, err)
	}
	logPath := filepath.Join(dir, "docker.jsonl")
	infratest.WriteStub(t, execDir, "docker", `#!/bin/bash
set -euo pipefail
if [[ -n "${FAKE_DOCKER_LOG:-}" ]]; then
  jq -cn '$ARGS.positional' --args -- "$@" >> "$FAKE_DOCKER_LOG"
fi
case "${FAKE_DOCKER_CASE:-available}" in
  available) exit 0 ;;
  missing-local)
    echo "Error: No such image: requested" >&2
    exit 1
    ;;
  missing-remote)
    echo "no such manifest: requested" >&2
    exit 1
    ;;
  missing-buildx)
    echo "ERROR: ${IMAGE:-}: not found" >&2
    exit 1
    ;;
  transport-buildx)
    echo "ERROR: registry endpoint not found while resolving transport" >&2
    exit 1
    ;;
  authentication)
    echo "unauthorized: authentication required" >&2
    exit 1
    ;;
  *)
    exit 125
    ;;
esac
`)
	output := filepath.Join(dir, "github-output.txt")
	env := map[string]string{
		"FAKE_DOCKER_CASE": dockerCase,
		"FAKE_DOCKER_LOG":  logPath,
		"GITHUB_OUTPUT":    filepath.ToSlash(output),
		"PATH":             execDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	maps.Copy(env, values)
	res := infratest.TryBash(t, infratest.CmdOptions{Dir: dir, Env: env}, script, command)
	var calls [][]string
	if data, err := os.ReadFile(logPath); err == nil {
		for line := range strings.SplitSeq(strings.TrimRight(string(data), "\r\n"), "\n") {
			if line == "" {
				continue
			}
			var call []string
			if err := json.Unmarshal([]byte(line), &call); err != nil {
				t.Fatalf("parse docker log line %q: %v", line, err)
			}
			calls = append(calls, call)
		}
	}
	return res, calls, output
}

func imgBaseDirEntryNames(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func imgBaseAssertScratchClean(t testing.TB, scratchRoot string) {
	t.Helper()
	allowedInfra := filepath.Join(scratchRoot, "infra")
	var leftovers []string
	err := filepath.WalkDir(scratchRoot, func(path string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path != scratchRoot && path != allowedInfra {
			leftovers = append(leftovers, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk scratch %s: %v", scratchRoot, err)
	}
	if len(leftovers) > 0 {
		t.Fatalf("unexpected scratch leftovers under %s: %v", scratchRoot, leftovers)
	}
}

type imgBaseProbeOpts struct {
	authority    string
	status       *int
	body         *string
	headerDigest *string
	headerName   string
	exitCode     int
	configData   any
}

type imgBaseProbeSetup struct {
	env         map[string]string
	curlLog     string
	scratchRoot string
	digest      string
	canaryRaw   string
	canaryB64   string
}

type imgBaseCurlRecord struct {
	Args             []string          `json:"args"`
	Stdin            string            `json:"stdin"`
	DockerAuthConfig *string           `json:"docker_auth_config"`
	SSLKeyLogFile    *string           `json:"sslkeylogfile"`
	WorkMode         uint32            `json:"work_mode"`
	ConfigMode       uint32            `json:"config_mode"`
	Environment      map[string]string `json:"environment"`
}

func imgBaseIntPtr(v int) *int       { return &v }
func imgBaseStrPtr(v string) *string { return &v }

func imgBaseSetupLayerCacheProbe(t testing.TB, tmpDir string, opts imgBaseProbeOpts) imgBaseProbeSetup {
	t.Helper()
	authority := opts.authority
	if authority == "" {
		authority = "registry.example.invalid"
	}
	status := 200
	if opts.status != nil {
		status = *opts.status
	}
	headerName := opts.headerName
	if headerName == "" {
		headerName = "Docker-Content-Digest"
	}
	tools := filepath.Join(tmpDir, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	fakeCurlBin := imgBaseFakeCurlBin(t)
	infratest.WriteStub(t, tools, "curl", fmt.Sprintf("#!/bin/sh\nexec %s \"$@\"\n", infratest.ShellQuote(infratest.PosixPath(fakeCurlBin))))

	var body string
	if opts.body != nil {
		body = *opts.body
	} else {
		body = imgBaseMustJSON(t, map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config":        imgBaseCacheConfigDescriptor,
			"layers":        []any{imgBaseCacheLayerDescriptor},
		})
	}
	digest := "sha256:" + imgBaseSHA256Hex(body)
	control := map[string]any{
		"status":      status,
		"body":        body,
		"exit_code":   opts.exitCode,
		"header_name": headerName,
	}
	if opts.headerDigest != nil {
		control["header_digest"] = *opts.headerDigest
	}
	controlPath := filepath.Join(tmpDir, "curl-control.json")
	infratest.WriteText(t, controlPath, imgBaseMustJSON(t, control))
	curlLog := filepath.Join(tmpDir, "curl-log.json")

	canaryRaw := "cache-robot:fake-canary-secret-token"
	canaryB64 := base64.StdEncoding.EncodeToString([]byte(canaryRaw))

	dockerConfig := filepath.Join(tmpDir, "docker-config")
	if err := os.MkdirAll(dockerConfig, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dockerConfig, err)
	}
	cfgFile := filepath.Join(dockerConfig, "config.json")
	switch cfg := opts.configData.(type) {
	case string:
		infratest.WriteText(t, cfgFile, cfg)
	case nil:
		infratest.WriteText(t, cfgFile, imgBaseMustJSON(t, map[string]any{
			"auths": map[string]any{
				authority: map[string]any{"auth": canaryB64},
			},
		}))
	default:
		infratest.WriteText(t, cfgFile, imgBaseMustJSON(t, cfg))
	}

	scratchRoot := filepath.Join(tmpDir, "scratch")
	if err := os.MkdirAll(scratchRoot, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", scratchRoot, err)
	}
	env := map[string]string{
		"PATH":                  tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TMPDIR":                scratchRoot,
		"DOCKER_CONFIG":         dockerConfig,
		"FAKE_CURL_CONTROL":     controlPath,
		"FAKE_CURL_LOG":         curlLog,
		"FAKE_CURL_CAPTURE_ENV": "0",
		"DOCKER_AUTH_CONFIG":    `{"auths":{"leaked":{}}}`,
		"SSLKEYLOGFILE":         filepath.Join(tmpDir, "sslkeys.log"),
	}
	return imgBaseProbeSetup{
		env:         env,
		curlLog:     curlLog,
		scratchRoot: scratchRoot,
		digest:      digest,
		canaryRaw:   canaryRaw,
		canaryB64:   canaryB64,
	}
}

func imgBaseRunLayerCache(t testing.TB, tmpDir string, env map[string]string, args ...string) infratest.CmdResult {
	t.Helper()
	return imgBaseRunLayerCacheWith(t, imgBaseLayerCacheScript(t), "", tmpDir, env, args...)
}

func imgBaseRunLayerCacheWith(t testing.TB, script, decoderArtifact, tmpDir string, env map[string]string, args ...string) infratest.CmdResult {
	t.Helper()
	allArgs := slices.Clone(args)
	if len(args) > 0 && args[0] == "resolve" {
		allArgs = append(allArgs, infratest.CacheDecoderOptions(t, decoderArtifact)...)
	}
	return infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir, Env: env}, script, allArgs...)
}

func imgBaseResolveSymlinkAbs(t testing.TB, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("abs %s: %v", path, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatalf("eval symlinks %s: %v", abs, err)
	}
	return resolved
}

func TestHeavyComposeRejectsFailedHiddenIndexFlagInspection(t *testing.T) {
	tmpDir := t.TempDir()
	repo, oid := imgBaseImageRepository(t, tmpDir)
	infratest.Git(t, repo, "update-index", "--assume-unchanged", "--", "build/Dockerfile")
	infratest.WriteText(t, filepath.Join(repo, "build", "Dockerfile"), "FROM hidden-dirty\n")
	before, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read git index: %v", err)
	}
	tools := filepath.Join(tmpDir, "fake git")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	infratest.WriteStub(t, tools, "git", `#!/bin/bash
for argument in "$@"; do
  if [[ "$argument" == --no-assume-unchanged ]]; then
    echo 'injected index update failure' >&2
    exit 77
  fi
done
exec "$REAL_GIT" "$@"
`)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	res := imgBaseRunCompose(t, repo, oid, "build", false, map[string]string{
		"REAL_GIT": realGit,
		"PATH":     tools + string(os.PathListSeparator) + os.Getenv("PATH"),
	})
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit, got 0")
	}
	if !strings.Contains(res.Stderr, "injected index update failure") {
		t.Fatalf("expected injected error in stderr, got %q", res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(repo, "github-output.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected github-output.txt not to exist, err=%v", err)
	}
	after, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatalf("read git index after: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("git index bytes changed on failed inspection")
	}
}

func TestHeavyComposeHashesSelectedGitRecordsAndScopesReferences(t *testing.T) {
	tmpDir := t.TempDir()
	repo, commit := imgBaseImageRepository(t, tmpDir)
	gitRef := "refs/heads/feature/example"
	first := imgBaseCompose(t, repo, commit, "build", gitRef, "v1.2.3")
	version := imgBaseCompose(t, repo, commit, "build", gitRef, "v9.8.7")
	otherRef := imgBaseCompose(t, repo, commit, "build", "refs/heads/feature-example", "v1.2.3")
	refHash := imgBaseSHA256Hex(gitRef)

	if first["build_input"] != version["build_input"] {
		t.Fatalf("build_input changed across versions: %q vs %q", first["build_input"], version["build_input"])
	}
	if first["cache"] != version["cache"] {
		t.Fatalf("cache changed across versions: %q vs %q", first["cache"], version["cache"])
	}
	for _, name := range []string{"version", "branch", "full_commit"} {
		if first[name] == version[name] {
			t.Fatalf("expected %s to change across versions, both %q", name, first[name])
		}
	}
	if first["branch"] == otherRef["branch"] {
		t.Fatalf("expected branch to differ across refs: %q", first["branch"])
	}
	if first["cache"] == otherRef["cache"] {
		t.Fatalf("expected cache to differ across refs: %q", first["cache"])
	}
	if !strings.HasSuffix(first["branch"], "-branch-"+refHash) {
		t.Fatalf("branch %q missing -branch-%s suffix", first["branch"], refHash)
	}
	if !strings.HasSuffix(first["cache"], ":runtime-cache-"+refHash) {
		t.Fatalf("cache %q missing :runtime-cache-%s suffix", first["cache"], refHash)
	}
	if !strings.Contains(first["build_input"], ":runtime-build-") {
		t.Fatalf("build_input %q missing :runtime-build-", first["build_input"])
	}

	infratest.WriteText(t, filepath.Join(repo, "build", "Dockerfile"), "FROM busybox\n")
	selected := imgBaseCompose(t, repo, infratest.GitCommitAll(t, repo, "selected content"), "build", "", "")
	infratest.WriteText(t, filepath.Join(repo, "README.md"), "unrelated change\n")
	unrelated := imgBaseCompose(t, repo, infratest.GitCommitAll(t, repo, "unrelated content"), "build", "", "")
	if selected["build_input"] == first["build_input"] {
		t.Fatalf("expected build_input to change after editing selected Dockerfile")
	}
	if unrelated["build_input"] != selected["build_input"] {
		t.Fatalf("expected unrelated README edit to preserve build_input: %q vs %q", unrelated["build_input"], selected["build_input"])
	}

	if err := os.Chmod(filepath.Join(repo, "build", "app.sh"), 0o755); err != nil {
		t.Fatalf("chmod app.sh: %v", err)
	}
	infratest.Git(t, repo, "update-index", "--chmod=+x", "build/app.sh")
	mode := imgBaseCompose(t, repo, infratest.GitCommitAll(t, repo, "mode"), "build", "", "")
	infratest.Git(t, repo, "mv", "build/app.sh", "build/renamed.sh")
	renamed := imgBaseCompose(t, repo, infratest.GitCommitAll(t, repo, "path"), "build", "", "")
	if mode["build_input"] == unrelated["build_input"] {
		t.Fatalf("expected mode change to alter build_input")
	}
	if renamed["build_input"] == mode["build_input"] {
		t.Fatalf("expected path rename to alter build_input")
	}
}

func TestHeavyExportContainsOnlyCommittedSelectedContent(t *testing.T) {
	tmpDir := t.TempDir()
	repo, _ := imgBaseImageRepository(t, tmpDir)
	executable := filepath.Join(repo, "build", "app.sh")
	if err := os.Chmod(executable, 0o755); err != nil {
		t.Fatalf("chmod app.sh: %v", err)
	}
	infratest.Git(t, repo, "update-index", "--chmod=+x", "build/app.sh")
	link := filepath.Join(repo, "build", "app-link")
	linkCreated := os.Symlink("app.sh", link) == nil
	commit := infratest.GitCommitAll(t, repo, "context modes")
	for _, name := range []string{".env", ".secrets", ".vars", ".input"} {
		infratest.WriteText(t, filepath.Join(repo, name), "ambient\n")
	}
	contextDir := imgBaseExportContext(t, repo, commit, "build")
	expected := []string{"Dockerfile", "app.sh", "file with spaces.txt"}
	if linkCreated {
		expected = append(expected, "app-link")
	}
	slices.Sort(expected)
	if got := imgBaseDirEntryNames(t, filepath.Join(contextDir, "build")); !slices.Equal(got, expected) {
		t.Fatalf("exported build entries = %v, want %v", got, expected)
	}
	if got := infratest.ReadText(t, filepath.Join(contextDir, "build", "app.sh")); got != "#!/bin/sh\n" {
		t.Fatalf("exported app.sh = %q, want #!/bin/sh\\n", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(contextDir, "build", "app.sh"))
		if err != nil {
			t.Fatalf("stat exported app.sh: %v", err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("exported app.sh not executable: mode=%o", info.Mode())
		}
	}
	if linkCreated {
		exportedLink := filepath.Join(contextDir, "build", "app-link")
		info, err := os.Lstat(exportedLink)
		if err != nil {
			t.Fatalf("lstat exported symlink: %v", err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected exported app-link to be a symlink, mode=%v", info.Mode())
		}
		target, err := os.Readlink(exportedLink)
		if err != nil {
			t.Fatalf("readlink exported app-link: %v", err)
		}
		if target != "app.sh" {
			t.Fatalf("exported symlink target = %q, want app.sh", target)
		}
	}
}

func TestHeavyExportRejectsExistingOrRacedDestination(t *testing.T) {
	tmpDir := t.TempDir()
	repo, commit := imgBaseImageRepository(t, tmpDir)
	environment := map[string]string{"BUILD_PATHS": "build", "COMMIT_OID": commit}

	existing := filepath.Join(tmpDir, "existing context")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", existing, err)
	}
	infratest.WriteText(t, filepath.Join(existing, "ambient.txt"), "kept\n")
	res := infratest.TryBash(t, infratest.CmdOptions{Dir: repo, Env: environment}, imgBaseComposeScript(t), "export", infratest.PosixPath(existing))
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "destination already exists") {
		t.Fatalf("expected destination already exists failure, got exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if got := imgBaseDirEntryNames(t, existing); !slices.Equal(got, []string{"ambient.txt"}) {
		t.Fatalf("existing dir modified: %v", got)
	}

	raceHook := filepath.Join(tmpDir, "race-hook.sh")
	infratest.WriteExecutable(t, raceHook, `function mv() {
destination="${!#}"
command mkdir -- "$destination"
printf 'raced\n' > "$destination/ambient.txt"
command mv "$@"
}
`)
	raced := filepath.Join(tmpDir, "raced context")
	raceEnv := infratest.MergeEnv(environment, map[string]string{"BASH_ENV": infratest.PosixPath(raceHook)})
	res = infratest.TryBash(t, infratest.CmdOptions{Dir: repo, Env: raceEnv}, imgBaseComposeScript(t), "export", infratest.PosixPath(raced))
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "appeared during publication") {
		t.Fatalf("expected appeared during publication failure, got exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if got := imgBaseDirEntryNames(t, raced); !slices.Equal(got, []string{"ambient.txt"}) {
		t.Fatalf("raced dir unexpected entries: %v", got)
	}
	leftovers, err := filepath.Glob(filepath.Join(tmpDir, ".keroack-image-context.*"))
	if err != nil {
		t.Fatalf("glob leftovers: %v", err)
	}
	if len(leftovers) > 0 {
		t.Fatalf("unexpected staged context leftovers: %v", leftovers)
	}
}

func TestHeavyGitlinkAndRecordedPatchDefineExportedContext(t *testing.T) {
	tmpDir := t.TempDir()
	repo, dependency, firstCommit := imgBaseSubmoduleRepository(t, tmpDir)
	first := imgBaseCompose(t, repo, firstCommit, "build", "", "")

	infratest.WriteText(t, filepath.Join(dependency, "value.txt"), "two\n")
	secondOID := infratest.GitCommitAll(t, dependency, "second")
	vendor := filepath.Join(repo, "build", "vendor")
	infratest.Git(t, vendor, "fetch", "-q", infratest.PosixPath(dependency), secondOID)
	infratest.Git(t, vendor, "checkout", "-q", "--detach", secondOID)
	infratest.Git(t, repo, "add", "build/vendor")
	second := imgBaseCompose(t, repo, infratest.GitCommitAll(t, repo, "advance gitlink"), "build", "", "")
	if second["build_input"] == first["build_input"] {
		t.Fatalf("expected advancing gitlink to change build_input")
	}

	extra := filepath.Join(vendor, "extra.txt")
	infratest.WriteText(t, extra, "untracked\n")
	head := strings.TrimSpace(infratest.Git(t, repo, "rev-parse", "HEAD").Stdout)
	imgBaseComposeFailure(t, repo, head, "build", "not a clean checkout")
	if err := os.Remove(extra); err != nil {
		t.Fatalf("remove extra.txt: %v", err)
	}

	infratest.WriteText(t, filepath.Join(vendor, "value.txt"), "patched\n")
	patchedCommit := imgBaseRecordPatch(t, repo)
	patched := imgBaseCompose(t, repo, patchedCommit, "build", "", "")
	imgBaseComposeFailure(t, repo, patchedCommit, "build/vendor", "is outside BUILD_PATHS")

	infratest.WriteText(t, filepath.Join(vendor, "value.txt"), "patched differently\n")
	changedCommit := imgBaseRecordPatch(t, repo)
	changed := imgBaseCompose(t, repo, changedCommit, "build", "", "")
	if changed["build_input"] == patched["build_input"] {
		t.Fatalf("expected modified vendor patch to change build_input")
	}
	contextDir := imgBaseExportContext(t, repo, changedCommit, "build")
	if got := infratest.ReadText(t, filepath.Join(contextDir, "build", "vendor", "value.txt")); got != "patched differently\n" {
		t.Fatalf("exported vendor value.txt = %q, want %q", got, "patched differently\n")
	}
	if _, err := os.Stat(filepath.Join(contextDir, "build", "vendor", ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected exported vendor .git not to exist, err=%v", err)
	}
}

func TestHeavyNestedGitlinkContentIsExportedAndValidated(t *testing.T) {
	tmpDir := t.TempDir()
	leaf := filepath.Join(tmpDir, "nested dependency")
	infratest.InitGitRepo(t, leaf, map[string]string{"nested payload.txt": "nested committed content\n"})
	dependency := filepath.Join(tmpDir, "dependency")
	infratest.InitGitRepo(t, dependency, map[string]string{"parent.txt": "parent\n"})
	infratest.Git(t, dependency, "submodule", "add", "-q", infratest.PosixPath(leaf), "nested")
	infratest.GitCommitAll(t, dependency, "nested gitlink")

	repo, _ := imgBaseImageRepository(t, tmpDir)
	infratest.Git(t, repo, "submodule", "add", "-q", infratest.PosixPath(dependency), "build/vendor")
	infratest.Git(t, repo, "submodule", "update", "--init", "--recursive")
	commit := infratest.GitCommitAll(t, repo, "recursive dependency")

	contextDir := imgBaseExportContext(t, repo, commit, "build")
	got := infratest.ReadText(t, filepath.Join(contextDir, "build", "vendor", "nested", "nested payload.txt"))
	if got != "nested committed content\n" {
		t.Fatalf("exported nested payload = %q, want %q", got, "nested committed content\n")
	}
	var dotGitPaths []string
	err := filepath.WalkDir(contextDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Name() == ".git" {
			dotGitPaths = append(dotGitPaths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk context %s: %v", contextDir, err)
	}
	if len(dotGitPaths) > 0 {
		t.Fatalf("unexpected .git entries in exported context: %v", dotGitPaths)
	}

	nested := filepath.Join(repo, "build", "vendor", "nested")
	infratest.Git(t, nested, "update-index", "--assume-unchanged", "nested payload.txt")
	infratest.WriteText(t, filepath.Join(nested, "nested payload.txt"), "hidden dirty content")
	res := imgBaseRunCompose(t, repo, commit, "build", false, nil)
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "not a clean checkout") {
		t.Fatalf("expected dirty nested gitlink failure, got exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
}

func TestHeavyComposeRejectsUnsafeOrUncommittedInputs(t *testing.T) {
	tmpDir := t.TempDir()
	repo, commit := imgBaseImageRepository(t, tmpDir)
	imgBaseComposeFailure(t, repo, commit, "build\nmissing", "selects no Git records")
	infratest.WriteText(t, filepath.Join(repo, "deploy", "base", "deployment.yaml"), "deployment\n")
	linkCreated := os.Symlink("build", filepath.Join(repo, "build-link")) == nil
	commit = infratest.GitCommitAll(t, repo, "unsafe paths")
	for _, p := range []string{".", "deploy", "deploy/base"} {
		imgBaseComposeFailure(t, repo, commit, p, "must not cover deploy/")
	}
	if linkCreated {
		imgBaseComposeFailure(t, repo, commit, "build-link", "must not be a symlink")
	}
	for _, supplied := range []string{commit[:12], strings.Repeat("0", 40)} {
		if res := imgBaseRunCompose(t, repo, supplied, "build", false, nil); res.ExitCode == 0 {
			t.Fatalf("expected non-zero exit for COMMIT_OID=%q", supplied)
		}
	}
	for _, tc := range []struct {
		overrides map[string]string
		message   string
	}{
		{map[string]string{"GIT_REF": "refs/heads/invalid ref"}, "GIT_REF must be one explicit ref"},
		{map[string]string{"VERSION": "v" + strings.Repeat("x", 120)}, "image tag is invalid or exceeds 128 characters"},
	} {
		res := imgBaseRunCompose(t, repo, commit, "build", false, tc.overrides)
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, tc.message) {
			t.Fatalf("overrides %v: expected failure containing %q, got exit=%d stderr=%q", tc.overrides, tc.message, res.ExitCode, res.Stderr)
		}
	}

	for _, dirtyKind := range []string{"staged", "unstaged", "untracked", "assume-unchanged", "skip-worktree"} {
		caseRoot := filepath.Join(tmpDir, dirtyKind)
		if err := os.MkdirAll(caseRoot, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", caseRoot, err)
		}
		caseRepo, caseCommit := imgBaseImageRepository(t, caseRoot)
		dockerfile := filepath.Join(caseRepo, "build", "Dockerfile")
		switch dirtyKind {
		case "staged":
			infratest.WriteText(t, dockerfile, "FROM staged\n")
			infratest.Git(t, caseRepo, "add", "build/Dockerfile")
		case "unstaged":
			infratest.WriteText(t, dockerfile, "FROM unstaged\n")
		case "assume-unchanged", "skip-worktree":
			infratest.Git(t, caseRepo, "update-index", "--"+dirtyKind, "build/Dockerfile")
			infratest.WriteText(t, dockerfile, fmt.Sprintf("FROM %s\n", dirtyKind))
		default:
			infratest.WriteText(t, filepath.Join(caseRepo, "build", "untracked.txt"), "untracked\n")
		}
		res := imgBaseRunCompose(t, caseRepo, caseCommit, "build", false, nil)
		if res.ExitCode == 0 {
			t.Fatalf("dirty kind %q: expected non-zero exit", dirtyKind)
		}
		outputPath := filepath.Join(caseRepo, "github-output.txt")
		if data, err := os.ReadFile(outputPath); err == nil && strings.Contains(string(data), "build_input=") {
			t.Fatalf("dirty kind %q: unexpectedly wrote build_input= to github-output.txt", dirtyKind)
		}
	}
}

func TestHeavyProbeClassifiesAvailabilityAndOperationalErrors(t *testing.T) {
	tmpDir := t.TempDir()
	cases := []struct {
		mode      string
		inspector string
		caseName  string
		expected  string
		success   bool
	}{
		{"local", "manifest", "available", "available", true},
		{"local", "manifest", "missing-local", "missing", true},
		{"remote", "manifest", "missing-remote", "missing", true},
		{"remote", "manifest", "authentication", "error", false},
		{"remote", "buildx", "available", "available", true},
		{"remote", "buildx", "missing-buildx", "missing", true},
		{"remote", "buildx", "authentication", "error", false},
		{"remote", "buildx", "transport-buildx", "error", false},
	}
	for index, tc := range cases {
		caseDir := filepath.Join(tmpDir, strconv.Itoa(index))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", caseDir, err)
		}
		res, calls, output := imgBaseRunFakeDocker(t, caseDir, imgBaseProbeScript(t), "probe", tc.caseName, map[string]string{
			"IMAGE":            imgBaseImage,
			"MODE":             tc.mode,
			"REMOTE_INSPECTOR": tc.inspector,
		})
		if (res.ExitCode == 0) != tc.success {
			t.Fatalf("case %d (%+v): exit=%d, want success=%v (stderr=%q)", index, tc, res.ExitCode, tc.success, res.Stderr)
		}
		wantStdout := fmt.Sprintf("status=%s\n", tc.expected)
		if res.Stdout != wantStdout {
			t.Fatalf("case %d (%+v): stdout=%q, want %q", index, tc, res.Stdout, wantStdout)
		}
		if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("case %d: expected github-output.txt not to exist, err=%v", index, err)
		}
		if len(calls) == 0 {
			t.Fatalf("case %d: expected docker to be invoked", index)
		}
	}
}

func TestHeavyProbeRejectsMalformedImageReferenceFailClosed(t *testing.T) {
	tmpDir := t.TempDir()
	res, calls, output := imgBaseRunFakeDocker(t, tmpDir, imgBaseProbeScript(t), "probe", "available", map[string]string{
		"IMAGE": "not a valid image",
		"MODE":  "local",
	})
	if res.ExitCode != 2 {
		t.Fatalf("exit=%d, want 2 (stderr=%q)", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "Malformed image reference") {
		t.Fatalf("expected Malformed image reference in stderr, got %q", res.Stderr)
	}
	if res.Stdout != "status=error\n" {
		t.Fatalf("stdout=%q, want %q", res.Stdout, "status=error\n")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected github-output.txt not to exist, err=%v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("expected zero docker calls, got %v", calls)
	}
}

func TestHeavyPublishTagsOnceAndPushesOnlyForTrue(t *testing.T) {
	tmpDir := t.TempDir()
	source := imgBaseRepository + ":source"
	first := imgBaseRepository + ":first"
	second := imgBaseRepository + ":second"
	destinations := first + "\n" + second + "\n" + first
	for _, push := range []string{"false", "true"} {
		caseDir := filepath.Join(tmpDir, push)
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", caseDir, err)
		}
		res, calls, _ := imgBaseRunFakeDocker(t, caseDir, imgBasePublishScript(t), "publish", "available", map[string]string{
			"DESTINATIONS": destinations,
			"PUSH":         push,
			"SOURCE":       source,
		})
		if res.ExitCode != 0 {
			t.Fatalf("push=%s: exit=%d stderr=%q", push, res.ExitCode, res.Stderr)
		}
		expected := [][]string{
			{"tag", source, first},
			{"tag", source, second},
		}
		if push == "true" {
			expected = append(expected, []string{"push", first}, []string{"push", second})
		}
		if len(calls) != len(expected) {
			t.Fatalf("push=%s: calls=%v, want %v", push, calls, expected)
		}
		for i := range expected {
			if !slices.Equal(calls[i], expected[i]) {
				t.Fatalf("push=%s: call[%d]=%v, want %v", push, i, calls[i], expected[i])
			}
		}
	}
}

func TestHeavyLayerCacheResolveFetchesManifestComputesDigestAndHidesCanary(t *testing.T) {
	cases := []struct {
		name string
		thin bool
	}{
		{name: "runner-checkout", thin: false},
		{name: "explicit-artifact", thin: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			script := imgBaseLayerCacheScript(t)
			decoderArtifact := ""
			if tc.thin {
				infra := infratest.ThinImageTools(t)
				script = filepath.Join(infra, "tools", "internal", "images", "layer-cache.sh")
				decoderArtifact = infratest.CacheDecoderArtifact(t)
			}
			setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{})
			env := infratest.JQWindowsStdoutEnv(t, tmpDir, setup.env)
			tagRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("a", 64)
			res := imgBaseRunLayerCacheWith(t, script, decoderArtifact, tmpDir, env, "resolve", tagRef)

			if runtime.GOOS != "windows" {
				marker := filepath.Join(tmpDir, "jq text output", "translated")
				if info, err := os.Stat(marker); err != nil || info.IsDir() {
					t.Fatalf("expected jq windows stdout marker %s to exist, err=%v", marker, err)
				}
			}
			if res.ExitCode != 0 {
				t.Fatalf("resolve failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			if strings.TrimSpace(res.Stdout) == "" {
				t.Fatalf("expected non-empty stdout")
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
				t.Fatalf("parse stdout json %q: %v", res.Stdout, err)
			}
			if len(got) != 3 || got["status"] != "resolved" || got["requested"] != tagRef || got["digest"] != setup.digest {
				t.Fatalf("resolve payload = %#v, want status=resolved requested=%q digest=%q", got, tagRef, setup.digest)
			}
			if res.Stderr != "" {
				t.Fatalf("expected empty stderr, got %q", res.Stderr)
			}
			combined := res.Stdout + res.Stderr
			if strings.Contains(combined, setup.canaryRaw) || strings.Contains(combined, setup.canaryB64) {
				t.Fatalf("canary leaked in output: %q", combined)
			}

			records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
			if len(records) != 1 {
				t.Fatalf("expected 1 curl record, got %d", len(records))
			}
			row := records[0]
			if len(row.Args) < 3 || row.Args[0] != "-q" || row.Args[1] != "--config" || row.Args[2] != "-" {
				t.Fatalf("unexpected curl prefix args: %v", row.Args)
			}
			if idx := slices.Index(row.Args, "--max-redirs"); idx < 0 || idx+1 >= len(row.Args) || row.Args[idx+1] != "0" {
				t.Fatalf("missing --max-redirs 0 in %v", row.Args)
			}
			if idx := slices.Index(row.Args, "--proto"); idx < 0 || idx+1 >= len(row.Args) || row.Args[idx+1] != "=https" {
				t.Fatalf("missing --proto =https in %v", row.Args)
			}
			for _, flag := range []string{"--connect-timeout", "--max-time"} {
				idx := slices.Index(row.Args, flag)
				if idx < 0 || idx+1 >= len(row.Args) {
					t.Fatalf("missing %s in %v", flag, row.Args)
				}
				v, err := strconv.ParseFloat(row.Args[idx+1], 64)
				if err != nil || v <= 0 {
					t.Fatalf("invalid %s value %q", flag, row.Args[idx+1])
				}
			}
			for _, forbidden := range []string{"--retry", "--location", "-L", "--insecure", "-k"} {
				if slices.Contains(row.Args, forbidden) {
					t.Fatalf("forbidden curl flag %q present in %v", forbidden, row.Args)
				}
			}
			manifestURL := "https://registry.example.invalid/v2/build-cache/org/repo/api/manifests/cache-v2-" + strings.Repeat("a", 64)
			if row.Args[len(row.Args)-1] != manifestURL {
				t.Fatalf("curl URL = %q, want %q", row.Args[len(row.Args)-1], manifestURL)
			}
			if !strings.Contains(row.Stdin, "Authorization: Basic "+setup.canaryB64) {
				t.Fatalf("curl stdin missing basic auth header")
			}
			for _, arg := range row.Args {
				if strings.Contains(arg, setup.canaryB64) || strings.Contains(arg, setup.canaryRaw) {
					t.Fatalf("canary leaked in curl argv: %v", row.Args)
				}
			}
			if row.SSLKeyLogFile != nil {
				t.Fatalf("expected SSLKEYLOGFILE unset in curl env, got %q", *row.SSLKeyLogFile)
			}
			if row.DockerAuthConfig != nil {
				t.Fatalf("expected DOCKER_AUTH_CONFIG unset in curl env, got %q", *row.DockerAuthConfig)
			}
			if row.WorkMode != 0o700 {
				t.Fatalf("work_mode = %#o, want 0700", row.WorkMode)
			}
			if row.ConfigMode != 0o600 {
				t.Fatalf("config_mode = %#o, want 0600", row.ConfigMode)
			}
			imgBaseAssertScratchClean(t, setup.scratchRoot)
		})
	}
}

func TestHeavyLayerCacheResolveAcceptsOCIIndexAndHeaderTrailingOWSAndCacert(t *testing.T) {
	tmpDir := t.TempDir()
	indexBody := imgBaseMustJSON(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     []any{imgBaseCacheLayerDescriptor, imgBaseCacheConfigDescriptor},
	})
	digest := "sha256:" + imgBaseSHA256Hex(indexBody)
	cacert := filepath.Join(tmpDir, "harbor-ca.crt")
	infratest.WriteText(t, cacert, "-----BEGIN CERTIFICATE-----\n")

	setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{
		body:         imgBaseStrPtr(indexBody),
		headerDigest: imgBaseStrPtr(digest + "  "),
	})
	tagRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("b", 64)
	res := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", "--cacert", filepath.Base(cacert), tagRef)
	if res.ExitCode != 0 {
		t.Fatalf("resolve failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("parse stdout: %v", err)
	}
	if got["digest"] != setup.digest {
		t.Fatalf("digest = %v, want %q", got["digest"], setup.digest)
	}
	records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
	idx := slices.Index(records[0].Args, "--cacert")
	if idx < 0 || idx+1 >= len(records[0].Args) {
		t.Fatalf("missing --cacert in curl args: %v", records[0].Args)
	}
	if gotPath, wantPath := imgBaseResolveSymlinkAbs(t, records[0].Args[idx+1]), imgBaseResolveSymlinkAbs(t, cacert); gotPath != wantPath {
		t.Fatalf("--cacert path = %q, want %q", gotPath, wantPath)
	}
}

func TestHeavyLayerCacheResolveClassifiesStructured404AsColdMiss(t *testing.T) {
	cases := []struct {
		name   string
		errors []map[string]string
	}{
		{"errors0", []map[string]string{{"code": "MANIFEST_UNKNOWN"}}},
		{"errors1", []map[string]string{{"code": "NAME_UNKNOWN"}}},
		{"errors2", []map[string]string{{"code": "NOT_FOUND"}}},
		{"errors3", []map[string]string{{"code": "NAME_UNKNOWN"}, {"code": "MANIFEST_UNKNOWN"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			body := imgBaseMustJSON(t, map[string]any{"errors": tc.errors})
			setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{
				status:       imgBaseIntPtr(404),
				body:         imgBaseStrPtr(body),
				headerDigest: imgBaseStrPtr(""),
			})
			tagRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("c", 64)
			res := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", tagRef)
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d: %s", res.ExitCode, res.Stderr)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
				t.Fatalf("parse stdout %q: %v", res.Stdout, err)
			}
			digestVal, hasDigest := got["digest"]
			if len(got) != 3 || got["status"] != "cold" || got["requested"] != tagRef || !hasDigest || digestVal != nil {
				t.Fatalf("cold payload = %#v, want status=cold requested=%q digest=nil", got, tagRef)
			}
			wantDiag := fmt.Sprintf("layer-cache: cold miss for %s", tagRef)
			if !strings.Contains(res.Stderr, wantDiag) {
				t.Fatalf("stderr %q missing %q", res.Stderr, wantDiag)
			}
			combined := res.Stdout + res.Stderr
			if strings.Contains(combined, setup.canaryRaw) || strings.Contains(combined, setup.canaryB64) {
				t.Fatalf("canary leaked in output")
			}
			records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
			if len(records) != 1 {
				t.Fatalf("expected 1 curl call, got %d", len(records))
			}
			imgBaseAssertScratchClean(t, setup.scratchRoot)
		})
	}
}

func TestHeavyLayerCacheResolveRefusesAmbiguousOrErrorProbeResponses(t *testing.T) {
	cases := []struct {
		name string
		opts imgBaseProbeOpts
	}{
		{"text-404", imgBaseProbeOpts{status: imgBaseIntPtr(404), body: imgBaseStrPtr("not found")}},
		{"empty-errors-404", imgBaseProbeOpts{status: imgBaseIntPtr(404), body: imgBaseStrPtr(`{"errors":[]}`)}},
		{"unauthorized-errors-404", imgBaseProbeOpts{status: imgBaseIntPtr(404), body: imgBaseStrPtr(`{"errors":[{"code":"UNAUTHORIZED"}]}`)}},
		{"mixed-errors-404", imgBaseProbeOpts{status: imgBaseIntPtr(404), body: imgBaseStrPtr(`{"errors":[{"code":"MANIFEST_UNKNOWN"},{"code":"DENIED"}]}`)}},
		{"http-401", imgBaseProbeOpts{status: imgBaseIntPtr(401), body: imgBaseStrPtr(`{"errors":[{"code":"UNAUTHORIZED"}]}`)}},
		{"http-401-unknown", imgBaseProbeOpts{status: imgBaseIntPtr(401), body: imgBaseStrPtr(`{"errors":[{"code":"NAME_UNKNOWN"}]}`)}},
		{"http-302", imgBaseProbeOpts{status: imgBaseIntPtr(302), body: imgBaseStrPtr("")}},
		{"http-500", imgBaseProbeOpts{status: imgBaseIntPtr(500), body: imgBaseStrPtr("oops")}},
		{"curl-tls-failure", imgBaseProbeOpts{exitCode: 60, body: imgBaseStrPtr("")}},
		{"curl-partial-body", imgBaseProbeOpts{exitCode: 18}},
		{"bad-manifest-json", imgBaseProbeOpts{status: imgBaseIntPtr(200), body: imgBaseStrPtr("<html>ok</html>")}},
		{"non-v2-manifest", imgBaseProbeOpts{status: imgBaseIntPtr(200), body: imgBaseStrPtr(`{"schemaVersion":1,"manifests":[{"digest":"sha256:` + strings.Repeat("a", 64) + `"}]}`)}},
		{"empty-manifests-index", imgBaseProbeOpts{status: imgBaseIntPtr(200), body: imgBaseStrPtr(`{"schemaVersion":2,"manifests":[]}`)}},
		{
			"config-digest-with-line-ending",
			imgBaseProbeOpts{
				body: imgBaseStrPtr(imgBaseMustJSON(t, map[string]any{
					"schemaVersion": 2,
					"config":        imgBaseCloneMap(imgBaseCacheConfigDescriptor, map[string]any{"digest": "sha256:" + strings.Repeat("a", 64) + "\n"}),
					"layers":        []any{},
				})),
			},
		},
		{
			"index-digest-with-line-ending",
			imgBaseProbeOpts{
				body: imgBaseStrPtr(imgBaseMustJSON(t, map[string]any{
					"schemaVersion": 2,
					"manifests": []any{
						imgBaseCloneMap(imgBaseCacheLayerDescriptor, map[string]any{"digest": "sha256:" + strings.Repeat("a", 64) + "\n"}),
					},
				})),
			},
		},
		{
			"malformed-layer-descriptor",
			imgBaseProbeOpts{
				body: imgBaseStrPtr(imgBaseMustJSON(t, map[string]any{
					"schemaVersion": 2,
					"config":        imgBaseCacheConfigDescriptor,
					"layers": []any{
						imgBaseCloneMap(imgBaseCacheLayerDescriptor, map[string]any{"digest": "sha256:" + strings.Repeat("b", 64) + "\n"}),
					},
				})),
			},
		},
		{
			"mixed-manifest-and-index",
			imgBaseProbeOpts{
				body: imgBaseStrPtr(imgBaseMustJSON(t, map[string]any{
					"schemaVersion": 2,
					"config":        imgBaseCacheConfigDescriptor,
					"layers":        []any{},
					"manifests":     []any{imgBaseCacheLayerDescriptor},
				})),
			},
		},
		{"header-digest-mismatch", imgBaseProbeOpts{status: imgBaseIntPtr(200), headerDigest: imgBaseStrPtr("sha256:" + strings.Repeat("0", 64))}},
		{"mixed-case-header-digest-mismatch", imgBaseProbeOpts{headerName: "dOCkEr-coNTent-dIGeST", headerDigest: imgBaseStrPtr("sha256:" + strings.Repeat("0", 64))}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			controlSetup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{})
			tagRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("d", 64)
			control := imgBaseRunLayerCache(t, tmpDir, controlSetup.env, "resolve", tagRef)
			if control.ExitCode != 0 {
				t.Fatalf("control resolve failed (exit %d): %s", control.ExitCode, control.Stderr)
			}

			setup := imgBaseSetupLayerCacheProbe(t, tmpDir, tc.opts)
			if tc.name == "mixed-case-header-digest-mismatch" {
				setup.env["POSIXLY_CORRECT"] = "1"
			}
			res := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", tagRef)
			if res.ExitCode == 0 {
				t.Fatalf("case %s: expected non-zero exit, got 0 (stdout=%q)", tc.name, res.Stdout)
			}
			if res.Stdout != "" {
				t.Fatalf("case %s: expected empty stdout, got %q", tc.name, res.Stdout)
			}
			if strings.Contains(res.Stderr, setup.canaryRaw) || strings.Contains(res.Stderr, setup.canaryB64) {
				t.Fatalf("case %s: canary leaked in stderr", tc.name)
			}
			imgBaseAssertScratchClean(t, setup.scratchRoot)
		})
	}
}

func TestHeavyLayerCacheResolveRefusesInvalidOrHelperDockerConfigBeforeCurl(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	cases := []struct {
		name       string
		configData any
	}{
		{
			"wrong-authority",
			map[string]any{"auths": map[string]any{"other.example.invalid": map[string]any{"auth": b64("u:p")}}},
		},
		{
			"substring-authority",
			map[string]any{"auths": map[string]any{"registry.example.invalid/sub": map[string]any{"auth": b64("u:p")}}},
		},
		{
			"cred-helper-active",
			map[string]any{
				"credHelpers": map[string]any{"registry.example.invalid": "ecr-login"},
				"auths":       map[string]any{"registry.example.invalid": map[string]any{"auth": b64("u:p")}},
			},
		},
		{
			"creds-store-no-override",
			map[string]any{
				"credsStore": "desktop",
				"auths":      map[string]any{"registry.example.invalid": map[string]any{"auth": b64("u:p")}},
			},
		},
		{
			"identity-token",
			map[string]any{
				"auths": map[string]any{
					"registry.example.invalid": map[string]any{"auth": b64("u:p"), "identitytoken": "tok"},
				},
			},
		},
		{
			"registry-token",
			map[string]any{
				"auths": map[string]any{
					"registry.example.invalid": map[string]any{"auth": b64("u:p"), "registrytoken": "tok"},
				},
			},
		},
		{
			"invalid-base64",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": "not*base64"}}},
		},
		{
			"noncanonical-base64",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": "dTpwYR=="}}},
		},
		{
			"missing-colon",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": b64("useronly")}}},
		},
		{
			"empty-pass",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": b64("user:")}}},
		},
		{
			"empty-user",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": b64(":pass")}}},
		},
		{
			"control-char",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": b64("user:pa\nss")}}},
		},
		{
			"nul-char",
			map[string]any{"auths": map[string]any{"registry.example.invalid": map[string]any{"auth": b64("user:pa\x00ss")}}},
		},
		{
			"malformed-json",
			"{bad-json",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			controlSetup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{})
			tagRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("e", 64)
			control := imgBaseRunLayerCache(t, tmpDir, controlSetup.env, "resolve", tagRef)
			if control.ExitCode != 0 {
				t.Fatalf("control resolve failed (exit %d): %s", control.ExitCode, control.Stderr)
			}

			setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{configData: tc.configData})
			res := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", tagRef)
			if res.ExitCode == 0 {
				t.Fatalf("case %s: expected non-zero exit, got 0", tc.name)
			}
			if !strings.Contains(res.Stderr, "missing or malformed auth") {
				t.Fatalf("case %s: stderr %q missing 'missing or malformed auth'", tc.name, res.Stderr)
			}
			if strings.Contains(res.Stderr, "jq:") {
				t.Fatalf("case %s: unexpected jq diagnostic in stderr: %q", tc.name, res.Stderr)
			}
			if res.Stdout != "" {
				t.Fatalf("case %s: expected empty stdout, got %q", tc.name, res.Stdout)
			}
			records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
			if len(records) != 1 {
				t.Fatalf("case %s: expected curl not to be called after control (records=%d)", tc.name, len(records))
			}
			imgBaseAssertScratchClean(t, setup.scratchRoot)
		})
	}
}

func TestHeavyLayerCacheRefusesAmbiguousWireCredentialControls(t *testing.T) {
	documents := []struct {
		name string
		doc  string
	}{
		{"credsstore-case", `{"auths":{"REG":{"auth":"dTpw"}},"CredsStore":"fixture"}`},
		{"identitytoken-case", `{"auths":{"REG":{"auth":"dTpw","IdentityToken":"synthetic"}}}`},
		{"identitytoken-bool", `{"auths":{"REG":{"auth":"dTpw","identitytoken":false}}}`},
		{"duplicate-auth-key", `{"auths":{"REG":{"auth":"dTpw","auth":"dTpw"}}}`},
		{"duplicate-auths-object", `{"auths":{"other.example.invalid":{"auth":"dTpw"}},"auths":{"REG":{"auth":"dTpw"}}}`},
		{"duplicate-credhelper-key", `{"auths":{"REG":{"auth":"dTpw"}},"credHelpers":{"REG":"fixture","REG":""}}`},
		{"credsstore-bool", `{"auths":{"REG":{"auth":"dTpw"}},"credHelpers":{"REG":""},"credsStore":false}`},
	}
	authority := "registry.example.invalid"
	quotedAuthority := imgBaseMustJSON(t, authority)
	for _, tc := range documents {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{
				configData: strings.ReplaceAll(tc.doc, `"REG"`, quotedAuthority),
			})
			res := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", authority+"/cache/target:tag")
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for %s", tc.name)
			}
			if !strings.Contains(res.Stderr, "missing or malformed auth") {
				t.Fatalf("stderr %q missing 'missing or malformed auth'", res.Stderr)
			}
			if _, err := os.Stat(setup.curlLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected curl not to be invoked, log stat err=%v", err)
			}
		})
	}
}

func TestHeavyLayerCacheResolveAllowsCredsStoreWithEmptyCredHelperOverrideAndRejectsSymlink(t *testing.T) {
	tmpDir := t.TempDir()
	token := base64.StdEncoding.EncodeToString([]byte("cache-robot:secret"))
	setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{
		configData: map[string]any{
			"credsStore":  "desktop",
			"credHelpers": map[string]any{"registry.example.invalid": ""},
			"auths":       map[string]any{"registry.example.invalid": map[string]any{"auth": token}},
		},
	})
	tagRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("f", 64)
	ok := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", tagRef)
	if ok.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d: %s", ok.ExitCode, ok.Stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(ok.Stdout), &got); err != nil {
		t.Fatalf("parse stdout: %v", err)
	}
	if got["digest"] != setup.digest {
		t.Fatalf("digest = %v, want %q", got["digest"], setup.digest)
	}

	dockerConfig := setup.env["DOCKER_CONFIG"]
	realCfg := filepath.Join(dockerConfig, "real.json")
	cfgPath := filepath.Join(dockerConfig, "config.json")
	if err := os.Rename(cfgPath, realCfg); err != nil {
		t.Fatalf("rename config.json: %v", err)
	}
	if err := os.Symlink(realCfg, cfgPath); err != nil {
		t.Fatalf("symlink config.json: %v", err)
	}
	refused := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", tagRef)
	if refused.ExitCode == 0 {
		t.Fatalf("expected symlink config.json to be refused")
	}
	records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
	if len(records) != 1 {
		t.Fatalf("expected curl not to be invoked for symlink config.json, records=%d", len(records))
	}
}

func TestHeavyLayerCacheResolveLoopbackSwitchAllowsOnlyLoopbackHTTP(t *testing.T) {
	tmpDir := t.TempDir()
	token := base64.StdEncoding.EncodeToString([]byte("fixture:fake-password"))
	setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{
		authority: "127.0.0.1:5000",
		configData: map[string]any{
			"auths": map[string]any{
				"127.0.0.1:5000":           map[string]any{"auth": token},
				"registry.example.invalid": map[string]any{"auth": token},
			},
		},
	})
	setup.env["http_proxy"] = "http://proxy.example.invalid:3128"
	setup.env["no_proxy"] = ""

	localRef := "127.0.0.1:5000/build-cache/org/repo/api:cache-v2-" + strings.Repeat("a", 64)
	ok := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", "--allow-http-loopback", localRef)
	if ok.ExitCode != 0 {
		t.Fatalf("expected loopback resolve to succeed, got %d: %s", ok.ExitCode, ok.Stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(ok.Stdout), &got); err != nil {
		t.Fatalf("parse stdout: %v", err)
	}
	if got["digest"] != setup.digest {
		t.Fatalf("digest = %v, want %q", got["digest"], setup.digest)
	}
	records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
	row := records[0]
	if idx := slices.Index(row.Args, "--proto"); idx < 0 || idx+1 >= len(row.Args) || row.Args[idx+1] != "=http" {
		t.Fatalf("expected --proto =http in %v", row.Args)
	}
	foundNoProxy := false
	for i := 0; i+1 < len(row.Args); i++ {
		if row.Args[i] == "--noproxy" && row.Args[i+1] == "*" {
			foundNoProxy = true
			break
		}
	}
	if !foundNoProxy {
		t.Fatalf("expected (--noproxy, *) pair in %v", row.Args)
	}

	remoteRef := "registry.example.invalid/build-cache/org/repo/api:cache-v2-" + strings.Repeat("a", 64)
	refused := imgBaseRunLayerCache(t, tmpDir, setup.env, "resolve", "--allow-http-loopback", remoteRef)
	if refused.ExitCode == 0 {
		t.Fatalf("expected remote ref with --allow-http-loopback to fail")
	}
	if !strings.Contains(refused.Stderr, "localhost or 127.0.0.1") {
		t.Fatalf("stderr %q missing 'localhost or 127.0.0.1'", refused.Stderr)
	}
	recordsAfter := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
	if len(recordsAfter) != 1 {
		t.Fatalf("expected curl not to be invoked for refused remote loopback ref, records=%d", len(recordsAfter))
	}
}

func TestHeavyLayerCacheResolveHidesFakeCanariesFromTraceAndExportedEnvironment(t *testing.T) {
	tmpDir := t.TempDir()
	bashBin := infratest.RequireBash(t)
	setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{})
	// This subprocess receives only the fake environment, so recording it reads no live secret.
	fullEnv := infratest.MergeEnv(setup.env, map[string]string{"FAKE_CURL_CAPTURE_ENV": "1"})
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		fullEnv["SystemRoot"] = systemRoot
	}
	args := []string{"-x", infratest.PosixPath(imgBaseLayerCacheScript(t)), "resolve", "registry.example.invalid/p/api:main"}
	args = append(args, infratest.CacheDecoderOptions(t, "")...)
	res := infratest.TryCmd(t, infratest.CmdOptions{Dir: tmpDir, FullEnv: fullEnv}, bashBin, args...)
	if res.ExitCode != 0 {
		t.Fatalf("bash -x resolve failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	if strings.Contains(res.Stderr, "Authorization: Basic") {
		t.Fatalf("Authorization: Basic leaked into trace stderr")
	}
	records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
	record := records[0]
	envJSON := imgBaseMustJSON(t, record.Environment)
	argsJSON := imgBaseMustJSON(t, record.Args)
	combined := res.Stdout + res.Stderr
	for _, canary := range []string{setup.canaryRaw, setup.canaryB64} {
		if strings.Contains(combined, canary) {
			t.Fatalf("canary %q leaked into stdout/stderr", canary)
		}
		if strings.Contains(envJSON, canary) {
			t.Fatalf("canary %q leaked into curl exported environment", canary)
		}
		if strings.Contains(argsJSON, canary) {
			t.Fatalf("canary %q leaked into curl args", canary)
		}
	}
}

func TestHeavyLayerCacheResolveCleansPrivateScratchOnInterruption(t *testing.T) {
	tmpDir := t.TempDir()
	setup := imgBaseSetupLayerCacheProbe(t, tmpDir, imgBaseProbeOpts{})
	curl := filepath.Join(tmpDir, "tools", "curl")
	recorder := filepath.Join(tmpDir, "tools", "curl-recorder")
	if err := os.Rename(curl, recorder); err != nil {
		t.Fatalf("rename curl: %v", err)
	}
	infratest.WriteExecutable(t, curl, fmt.Sprintf(`#!/bin/bash
set -euo pipefail
response="$(%s "$@")"
interrupt_at_handoff
printf '%%s' "$response"
`, infratest.ShellQuote(infratest.PosixPath(recorder))))

	args := append([]string{"resolve", "registry.example.invalid/p/api:main"}, infratest.CacheDecoderOptions(t, "")...)
	var work string
	infratest.InterruptBash(t, imgBaseLayerCacheScript(t), args, tmpDir, setup.env, 143, func() {
		records := infratest.ReadJSON[[]imgBaseCurlRecord](t, setup.curlLog)
		if len(records) != 1 {
			t.Fatalf("expected 1 curl record during handoff, got %d", len(records))
		}
		record := records[0]
		outIdx := slices.Index(record.Args, "--output")
		if outIdx < 0 || outIdx+1 >= len(record.Args) {
			t.Fatalf("missing --output in %v", record.Args)
		}
		work = filepath.Dir(record.Args[outIdx+1])
		if gotParent, wantParent := filepath.Dir(imgBaseResolveSymlinkAbs(t, work)), imgBaseResolveSymlinkAbs(t, filepath.Join(setup.scratchRoot, "infra")); gotParent != wantParent {
			t.Fatalf("work parent = %q, want %q", gotParent, wantParent)
		}
		workInfo, err := os.Stat(work)
		if err != nil || !workInfo.IsDir() {
			t.Fatalf("expected work dir %s to exist during handoff, err=%v", work, err)
		}
		cfgInfo, err := os.Stat(filepath.Join(work, "cfg"))
		if err != nil || !cfgInfo.Mode().IsRegular() {
			t.Fatalf("expected work/cfg regular file during handoff, err=%v", err)
		}
		if record.WorkMode != 0o700 || record.ConfigMode != 0o600 {
			t.Fatalf("modes = (%#o, %#o), want (0700, 0600)", record.WorkMode, record.ConfigMode)
		}
	})
	if work == "" {
		t.Fatalf("onHandoff did not capture work directory")
	}
	if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected work dir %s to be removed after interruption, err=%v", work, err)
	}
	imgBaseAssertScratchClean(t, setup.scratchRoot)
}

type imgBaseProgressObserved struct {
	Reference string   `json:"reference"`
	Vertices  []string `json:"vertices"`
	Completed bool     `json:"completed"`
	Failed    bool     `json:"failed"`
}

type imgBaseProgressPayload struct {
	Accepted          bool                      `json:"accepted"`
	Reason            string                    `json:"reason"`
	NativeExit        int                       `json:"native_exit"`
	ExpectedImports   []string                  `json:"expected_imports"`
	ObservedImports   []imgBaseProgressObserved `json:"observed_imports"`
	UnexpectedImports []string                  `json:"unexpected_imports"`
	FailedVertices    []string                  `json:"failed_vertices"`
}

func TestHeavyLayerCacheCheckProgressJudgesImportCompletionAndVertexErrors(t *testing.T) {
	ref := imgBaseDigestCacheRef
	workerRef := strings.Replace(ref, "/api@", "/worker@", 1)
	cases := []struct {
		name       string
		expected   []string
		nativeExit int
		logText    string
		accepted   bool
		reason     string
	}{
		{
			"accepted-single-import",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n", ref) +
				"#4 inferred cache manifest type: application/vnd.oci.image.manifest.v1+json done\n" +
				"#8 [internal] load build definition\n#8 DONE 0.0s\n" +
				fmt.Sprintf("#4 importing cache manifest from %s\n", ref) +
				"#4 DONE 0.0s\n" +
				"#9 exporting to oci image format\n#9 DONE 0.1s\n",
			true,
			"accepted",
		},
		{
			"accepted-empty-expected",
			[]string{},
			0,
			"#1 [internal] load build definition\n#1 DONE 0.0s\n",
			true,
			"accepted",
		},
		{
			"cache-import-error-http-seeker",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n", ref) +
				"#4 inferred cache manifest type: application/vnd.oci.image.manifest.v1+json done\n" +
				"#4 ERROR: httpReadSeeker: failed open: secret canary must not copy\n" +
				"#8 exporting to oci image format\n#8 DONE 0.1s\n",
			false,
			"cache-import-error",
		},
		{
			"cache-import-error-canceled",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 CANCELED\n", ref),
			false,
			"cache-import-error",
		},
		{
			"cache-import-error-late",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE 0.0s\n#4 ERROR: late\n", ref),
			false,
			"cache-import-error",
		},
		{
			"missing-import-observation-no-import",
			[]string{ref},
			0,
			"#6 [1/1] COPY input.txt /\n#6 CACHED\n#6 DONE 0.0s\n",
			false,
			"missing-import-observation",
		},
		{
			"missing-import-observation-cached-only",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 CACHED\n", ref),
			false,
			"missing-import-observation",
		},
		{
			"missing-import-observation-done-rubbish",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE rubbish\n", ref),
			false,
			"missing-import-observation",
		},
		{
			"changed-vertex-identity-step-mutation",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 [1/1] mut\n#4 DONE 0.0s\n", ref),
			false,
			"changed-vertex-identity",
		},
		{
			"duplicate-import-observation",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE 0.0s\n#5 importing cache manifest from %s\n#5 DONE 0.0s\n", ref, ref),
			false,
			"duplicate-import-observation",
		},
		{
			"changed-vertex-identity-consecutive-repeat",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 importing cache manifest from %s\n#4 DONE 0.0s\n", ref, ref),
			false,
			"changed-vertex-identity",
		},
		{
			"changed-vertex-identity-different-ref",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#8 [internal] load build definition\n#8 DONE 0.0s\n#4 importing cache manifest from %s\n#4 DONE 0.0s\n", ref, workerRef),
			false,
			"changed-vertex-identity",
		},
		{
			"changed-vertex-identity-reused-after-done",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE 0.0s\n#8 [internal] load build definition\n#8 DONE 0.0s\n#4 importing cache manifest from %s\n#4 DONE 0.0s\n", ref, ref),
			false,
			"changed-vertex-identity",
		},
		{
			"unexpected-import-tag",
			[]string{ref},
			0,
			"#4 importing cache manifest from registry.example.invalid/p/api:cache-v2-tag\n#4 DONE 0.0s\n",
			false,
			"unexpected-import",
		},
		{
			"missing-import-observation-wrong-vertex-done",
			[]string{ref},
			0,
			fmt.Sprintf("#5 DONE 0.0s\n#4 importing cache manifest from %s\n", ref),
			false,
			"missing-import-observation",
		},
		{
			"progress-error-canceled",
			[]string{},
			0,
			"#8 CANCELED\n#8 DONE 0.0s\n",
			false,
			"progress-error",
		},
		{
			"unexpected-import-when-none-expected",
			[]string{},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE\n", ref),
			false,
			"unexpected-import",
		},
		{
			"progress-error-export-error",
			[]string{ref},
			0,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE 0.0s\n#8 ERROR writing cache export\n", ref),
			false,
			"progress-error",
		},
		{
			"native-error",
			[]string{ref},
			17,
			fmt.Sprintf("#4 importing cache manifest from %s\n#4 DONE 0.0s\n", ref),
			false,
			"native-error",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			logPath := filepath.Join(tmpDir, "progress.log")
			if !tc.accepted {
				var controlLog strings.Builder
				for i, exp := range tc.expected {
					fmt.Fprintf(&controlLog, "#%d importing cache manifest from %s\n#%d DONE 0.0s\n", i+1, exp, i+1)
				}
				infratest.WriteText(t, logPath, controlLog.String())
				ctrlArgs := append([]string{"check-progress", logPath, "0"}, tc.expected...)
				control := imgBaseRunLayerCache(t, tmpDir, nil, ctrlArgs...)
				if control.ExitCode != 0 {
					t.Fatalf("control check-progress failed (exit %d): %s", control.ExitCode, control.Stderr)
				}
			}

			infratest.WriteText(t, logPath, tc.logText)
			runArgs := append([]string{"check-progress", logPath, strconv.Itoa(tc.nativeExit)}, tc.expected...)
			res := imgBaseRunLayerCache(t, tmpDir, nil, runArgs...)
			if (res.ExitCode == 0) != tc.accepted {
				t.Fatalf("exit=%d, want accepted=%v (stderr=%q stdout=%q)", res.ExitCode, tc.accepted, res.Stderr, res.Stdout)
			}
			var payload imgBaseProgressPayload
			if err := json.Unmarshal([]byte(res.Stdout), &payload); err != nil {
				t.Fatalf("parse stdout %q: %v", res.Stdout, err)
			}
			if payload.Accepted != tc.accepted {
				t.Fatalf("payload.accepted=%v, want %v", payload.Accepted, tc.accepted)
			}
			if payload.Reason != tc.reason {
				t.Fatalf("payload.reason=%q, want %q", payload.Reason, tc.reason)
			}
			if payload.NativeExit != tc.nativeExit {
				t.Fatalf("payload.native_exit=%d, want %d", payload.NativeExit, tc.nativeExit)
			}
			if !slices.Equal(payload.ExpectedImports, tc.expected) {
				t.Fatalf("payload.expected_imports=%v, want %v", payload.ExpectedImports, tc.expected)
			}
			if tc.accepted && len(tc.expected) > 0 {
				if len(payload.ObservedImports) != 1 {
					t.Fatalf("observed_imports=%+v, want 1 item", payload.ObservedImports)
				}
				obs := payload.ObservedImports[0]
				if obs.Reference != tc.expected[0] || !slices.Equal(obs.Vertices, []string{"4"}) || !obs.Completed || obs.Failed {
					t.Fatalf("observed_imports[0]=%+v, want reference=%q vertices=[4] completed=true failed=false", obs, tc.expected[0])
				}
			}
			if tc.reason == "cache-import-error" {
				if len(payload.ObservedImports) == 0 || payload.ObservedImports[0].Completed || !payload.ObservedImports[0].Failed {
					t.Fatalf("cache-import-error observed_imports=%+v", payload.ObservedImports)
				}
				if !slices.Equal(payload.FailedVertices, []string{"4"}) {
					t.Fatalf("failed_vertices=%v, want [4]", payload.FailedVertices)
				}
			}
			if tc.reason == "progress-error" {
				if !slices.Equal(payload.FailedVertices, []string{"8"}) {
					t.Fatalf("failed_vertices=%v, want [8]", payload.FailedVertices)
				}
			}
			for _, forbidden := range []string{"httpReadSeeker", "secret canary must not copy", "writing cache export"} {
				if strings.Contains(res.Stdout, forbidden) {
					t.Fatalf("stdout unexpectedly contained %q: %q", forbidden, res.Stdout)
				}
			}
		})
	}
}

func TestHeavyLayerCacheCheckProgressRecordsEachCompletedDigestImport(t *testing.T) {
	cases := []struct {
		name    string
		useMawk bool
	}{
		{"default-awk", false},
		{"mawk", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			var env map[string]string
			if tc.useMawk {
				mawk, err := exec.LookPath("mawk")
				if err != nil {
					t.Skip("mawk is not installed")
				}
				infratest.WriteStub(t, tmpDir, "awk", fmt.Sprintf("#!/bin/sh\nexec %s \"$@\"\n", infratest.ShellQuote(infratest.PosixPath(mawk))))
				env = map[string]string{"PATH": tmpDir + string(os.PathListSeparator) + os.Getenv("PATH")}
			}
			other := strings.Replace(imgBaseDigestCacheRef, "/api@", "/worker@", 1)
			logPath := filepath.Join(tmpDir, "progress.log")
			infratest.WriteText(t, logPath,
				fmt.Sprintf("#7 importing cache manifest from %s\n", imgBaseDigestCacheRef)+
					fmt.Sprintf("#3 importing cache manifest from %s\n#7 DONE 0.1s\n#3 DONE\n", other),
			)
			res := imgBaseRunLayerCache(t, tmpDir, env, "check-progress", logPath, "0", imgBaseDigestCacheRef, other)
			if res.ExitCode != 0 {
				t.Fatalf("check-progress failed (exit %d): %s%s", res.ExitCode, res.Stderr, res.Stdout)
			}
			var payload imgBaseProgressPayload
			if err := json.Unmarshal([]byte(res.Stdout), &payload); err != nil {
				t.Fatalf("parse stdout %q: %v", res.Stdout, err)
			}
			if !payload.Accepted || payload.Reason != "accepted" || payload.NativeExit != 0 {
				t.Fatalf("unexpected header fields: %+v", payload)
			}
			if !slices.Equal(payload.ExpectedImports, []string{imgBaseDigestCacheRef, other}) {
				t.Fatalf("expected_imports=%v", payload.ExpectedImports)
			}
			wantObs := []imgBaseProgressObserved{
				{Reference: imgBaseDigestCacheRef, Vertices: []string{"7"}, Completed: true, Failed: false},
				{Reference: other, Vertices: []string{"3"}, Completed: true, Failed: false},
			}
			if len(payload.ObservedImports) != len(wantObs) {
				t.Fatalf("observed_imports=%+v, want %+v", payload.ObservedImports, wantObs)
			}
			for i := range wantObs {
				got := payload.ObservedImports[i]
				if got.Reference != wantObs[i].Reference || !slices.Equal(got.Vertices, wantObs[i].Vertices) || got.Completed != wantObs[i].Completed || got.Failed != wantObs[i].Failed {
					t.Fatalf("observed_imports[%d]=%+v, want %+v", i, got, wantObs[i])
				}
			}
			if len(payload.UnexpectedImports) != 0 || len(payload.FailedVertices) != 0 {
				t.Fatalf("expected empty unexpected_imports/failed_vertices, got %+v", payload)
			}
		})
	}
}

func TestHeavyLayerCacheMainDispatchesHelpAndRejectsBadSubcommandOrTagExpected(t *testing.T) {
	tmpDir := t.TempDir()
	helpRes := imgBaseRunLayerCache(t, tmpDir, nil, "--help")
	if helpRes.ExitCode != 0 {
		t.Fatalf("--help failed (exit %d): %s", helpRes.ExitCode, helpRes.Stderr)
	}
	if !strings.Contains(helpRes.Stdout, "resolve") || !strings.Contains(helpRes.Stdout, "check-progress") {
		t.Fatalf("--help stdout missing commands: %q", helpRes.Stdout)
	}
	if badCmd := imgBaseRunLayerCache(t, tmpDir, nil, "unknown"); badCmd.ExitCode == 0 {
		t.Fatalf("expected unknown subcommand to fail")
	}
	logPath := filepath.Join(tmpDir, "progress.log")
	infratest.WriteText(t, logPath, "")
	if badExp := imgBaseRunLayerCache(t, tmpDir, nil, "check-progress", logPath, "0", "registry.example.invalid/p/api:tag"); badExp.ExitCode == 0 {
		t.Fatalf("expected tag reference in check-progress expected args to fail")
	}
}

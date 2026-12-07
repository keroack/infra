package imagetest_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

type imgEnhBuiltBinary struct {
	path string
	err  error
}

const imgEnhFakeBuildxMainSource = `package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal json: %v\n", err)
		os.Exit(1)
	}
	return data
}

func main() {
	argv := os.Args[1:]
	logPath := os.Getenv("FAKE_BUILDX_LOG")
	buildxVersion := os.Getenv("FAKE_BUILDX_VERSION")
	dual := os.Getenv("FAKE_BUILDX_DUAL") == "true"

	record := map[string]any{"argv": argv}
	if len(argv) >= 1 && argv[0] == "version" {
		fmt.Printf("github.com/docker/buildx v%s 0000000\n", buildxVersion)
		os.Exit(0)
	}
	if len(argv) >= 1 && argv[0] == "inspect" {
		fmt.Println("Name: keroack-remote")
		fmt.Println("BuildKit version: v0.29.0")
		os.Exit(0)
	}
	if len(argv) >= 1 && argv[0] == "bake" && slices.Contains(argv, "--print") {
		idx := slices.Index(argv, "--file")
		if idx < 0 || idx+1 >= len(argv) {
			fmt.Fprintln(os.Stderr, "missing --file")
			os.Exit(1)
		}
		raw, err := os.ReadFile(argv[idx+1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "read recipe: %v\n", err)
			os.Exit(1)
		}
		fmt.Print(string(raw))
		os.Exit(0)
	}
	if len(argv) >= 1 && argv[0] == "bake" && slices.Contains(argv, "--metadata-file") {
		fileIdx := slices.Index(argv, "--file")
		metaIdx := slices.Index(argv, "--metadata-file")
		if fileIdx < 0 || fileIdx+1 >= len(argv) || metaIdx < 0 || metaIdx+1 >= len(argv) {
			fmt.Fprintln(os.Stderr, "missing --file or --metadata-file")
			os.Exit(1)
		}
		filePath := argv[fileIdx+1]
		metaPath := argv[metaIdx+1]
		target := argv[len(argv)-1]

		rawRecipe, err := os.ReadFile(filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read recipe: %v\n", err)
			os.Exit(1)
		}
		var recipe map[string]any
		if err := json.Unmarshal(rawRecipe, &recipe); err != nil {
			fmt.Fprintf(os.Stderr, "parse recipe: %v\n", err)
			os.Exit(1)
		}
		record["recipe"] = recipe

		targetsMap := recipe["target"].(map[string]any)
		targetObj := targetsMap[target].(map[string]any)
		outputs := targetObj["output"].([]any)
		dest := outputs[0].(map[string]any)["dest"].(string)

		cfgBytes := mustJSON(map[string]any{"architecture": "amd64", "os": "linux"})
		cfgDigest := sha256Digest(cfgBytes)
		layerBytes := []byte("layer")
		layerDigest := sha256Digest(layerBytes)
		manifest := map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config": map[string]any{
				"mediaType": "application/vnd.oci.image.config.v1+json",
				"digest":    cfgDigest,
				"size":      len(cfgBytes),
			},
			"layers": []any{
				map[string]any{
					"mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
					"digest":    layerDigest,
					"size":      len(layerBytes),
				},
			},
		}
		manifestBytes := mustJSON(manifest)
		manifestDigest := sha256Digest(manifestBytes)

		var rootDigest string
		var topIndex map[string]any
		blobs := map[string][]byte{}
		if dual {
			armCfg := mustJSON(map[string]any{"architecture": "arm64", "os": "linux"})
			armCfgDigest := sha256Digest(armCfg)
			armManifest := map[string]any{
				"schemaVersion": 2,
				"mediaType":     "application/vnd.oci.image.manifest.v1+json",
				"config": map[string]any{
					"mediaType": "application/vnd.oci.image.config.v1+json",
					"digest":    armCfgDigest,
					"size":      len(armCfg),
				},
				"layers": []any{
					map[string]any{
						"mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
						"digest":    layerDigest,
						"size":      len(layerBytes),
					},
				},
			}
			armBytes := mustJSON(armManifest)
			armDigest := sha256Digest(armBytes)
			indexObj := map[string]any{
				"schemaVersion": 2,
				"mediaType":     "application/vnd.oci.image.index.v1+json",
				"manifests": []any{
					map[string]any{
						"mediaType": "application/vnd.oci.image.manifest.v1+json",
						"digest":    manifestDigest,
						"size":      len(manifestBytes),
						"platform":  map[string]any{"os": "linux", "architecture": "amd64"},
					},
					map[string]any{
						"mediaType": "application/vnd.oci.image.manifest.v1+json",
						"digest":    armDigest,
						"size":      len(armBytes),
						"platform":  map[string]any{"os": "linux", "architecture": "arm64"},
					},
				},
			}
			rootBytes := mustJSON(indexObj)
			rootDigest = sha256Digest(rootBytes)
			topIndex = map[string]any{
				"schemaVersion": 2,
				"manifests": []any{
					map[string]any{
						"mediaType": "application/vnd.oci.image.index.v1+json",
						"digest":    rootDigest,
						"size":      len(rootBytes),
					},
				},
			}
			blobs[cfgDigest] = cfgBytes
			blobs[armCfgDigest] = armCfg
			blobs[layerDigest] = layerBytes
			blobs[manifestDigest] = manifestBytes
			blobs[armDigest] = armBytes
			blobs[rootDigest] = rootBytes
		} else {
			rootDigest = manifestDigest
			topIndex = map[string]any{
				"schemaVersion": 2,
				"manifests": []any{
					map[string]any{
						"mediaType": "application/vnd.oci.image.manifest.v1+json",
						"digest":    rootDigest,
						"size":      len(manifestBytes),
					},
				},
			}
			blobs[cfgDigest] = cfgBytes
			blobs[layerDigest] = layerBytes
			blobs[manifestDigest] = manifestBytes
		}

		outFile, err := os.Create(dest)
		if err != nil {
			fmt.Fprintf(os.Stderr, "create archive %s: %v\n", dest, err)
			os.Exit(1)
		}
		tw := tar.NewWriter(outFile)
		addEntry := func(name string, data []byte) {
			hdr := &tar.Header{
				Name: name,
				Mode: 0o644,
				Size: int64(len(data)),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				fmt.Fprintf(os.Stderr, "tar header %s: %v\n", name, err)
				os.Exit(1)
			}
			if _, err := tw.Write(data); err != nil {
				fmt.Fprintf(os.Stderr, "tar write %s: %v\n", name, err)
				os.Exit(1)
			}
		}
		addEntry("oci-layout", []byte("{\"imageLayoutVersion\":\"1.0.0\"}"))
		addEntry("index.json", mustJSON(topIndex))
		blobKeys := make([]string, 0, len(blobs))
		for k := range blobs {
			blobKeys = append(blobKeys, k)
		}
		slices.Sort(blobKeys)
		for _, d := range blobKeys {
			hexPart := d[len("sha256:"):]
			addEntry("blobs/sha256/"+hexPart, blobs[d])
		}
		if err := tw.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close tar: %v\n", err)
			os.Exit(1)
		}
		if err := outFile.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close archive: %v\n", err)
			os.Exit(1)
		}

		meta := map[string]any{
			target: map[string]any{"containerimage.digest": rootDigest},
		}
		if err := os.WriteFile(metaPath, mustJSON(meta), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write metadata: %v\n", err)
			os.Exit(1)
		}
	}

	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open log: %v\n", err)
		os.Exit(1)
	}
	if _, err := f.Write(append(mustJSON(record), '\n')); err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "write log: %v\n", err)
		os.Exit(1)
	}
	if err := f.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "close log: %v\n", err)
		os.Exit(1)
	}
}
`

var imgEnhCompileFakeBuildx = sync.OnceValue(func() imgEnhBuiltBinary {
	dir, err := os.MkdirTemp("", "keroack-fake-buildx-*")
	if err != nil {
		return imgEnhBuiltBinary{err: fmt.Errorf("mktemp for fake-buildx: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fake_buildx\n\ngo 1.27\n"), 0o644); err != nil {
		return imgEnhBuiltBinary{err: fmt.Errorf("write fake-buildx go.mod: %w", err)}
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(imgEnhFakeBuildxMainSource), 0o644); err != nil {
		return imgEnhBuiltBinary{err: fmt.Errorf("write fake-buildx main.go: %w", err)}
	}
	exeName := "fake-buildx"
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
		return imgEnhBuiltBinary{err: fmt.Errorf("build fake-buildx: %w\n%s", err, string(out))}
	}
	return imgEnhBuiltBinary{path: binPath}
})

func imgEnhFakeBuildxBin(t testing.TB) string {
	t.Helper()
	res := imgEnhCompileFakeBuildx()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.path
}

func imgEnhPrepareScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, ".github", "actions", "images", "prepare.sh")
}

func imgEnhBuildCLI(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "cmd", "images", "build.sh")
}

func imgEnhToolchainBuildxVersion(t testing.TB) string {
	t.Helper()
	doc := infratest.ReadJSONMap(t, infratest.RepoPath(t, "tools", "internal", "images", "toolchain.json"))
	ver, ok := doc["buildx"].(string)
	if !ok || ver == "" {
		t.Fatalf("missing buildx version in toolchain.json")
	}
	return ver
}

func imgEnhNeutralPrepareEnv() map[string]string {
	return map[string]string{
		"ACT":                            "",
		"ACTION_REF":                     "",
		"GITHUB_BEFORE_SHA":              "",
		"GITHUB_EVENT_NAME":              "",
		"GITHUB_HEAD_REF":                "",
		"GITHUB_OUTPUT":                  "",
		"GITHUB_REF":                     "refs/heads/main",
		"GITHUB_STEP_SUMMARY":            "",
		"KEROACK_LOCAL_IMAGE_REPOSITORY": "",
		"TARGETS":                        "",
	}
}

func imgEnhMultiImageRepo(t testing.TB, root string, dual bool) string {
	t.Helper()
	api := map[string]any{
		"repository":  "registry.example.invalid:18443/app/api",
		"build_paths": []string{"services/api", "version.txt"},
	}
	worker := map[string]any{
		"repository":  "registry.example.invalid:18443/app/worker",
		"build_paths": []string{"services/worker", "version.txt"},
	}
	if dual {
		api["platforms"] = []string{"linux/amd64", "linux/arm64"}
		worker["platforms"] = []string{"linux/amd64", "linux/arm64"}
	}
	imagesJSON, err := json.MarshalIndent(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"api":    api,
			"worker": worker,
		},
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal images.json: %v", err)
	}
	bakeJSON, err := json.MarshalIndent(map[string]any{
		"target": map[string]any{
			"api":    map[string]any{"context": ".", "dockerfile": "services/api/Dockerfile"},
			"worker": map[string]any{"context": ".", "dockerfile": "services/worker/Dockerfile"},
		},
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal docker-bake.json: %v", err)
	}
	return infratest.InitGitRepo(t, root, map[string]string{
		".keroack/images.json":       string(imagesJSON) + "\n",
		"docker-bake.json":           string(bakeJSON) + "\n",
		"services/api/Dockerfile":    "FROM scratch\n",
		"services/worker/Dockerfile": "FROM scratch\n",
		"version.txt":                "v0.1.0\n",
		"docs/readme.md":             "hello\n",
	})
}

func imgEnhRunPrepare(t testing.TB, repo, tmpDir string, env map[string]string) (infratest.CmdResult, map[string]string) {
	t.Helper()
	output := filepath.Join(tmpDir, "output")
	infratest.WriteText(t, output, "")
	summary := filepath.Join(tmpDir, "summary")
	infratest.WriteText(t, summary, "")
	prepare := imgEnhPrepareScript(t)
	merged := imgEnhNeutralPrepareEnv()
	merged["GITHUB_ACTION_PATH"] = filepath.Dir(prepare)
	merged["GITHUB_OUTPUT"] = output
	merged["GITHUB_STEP_SUMMARY"] = summary
	maps.Copy(merged, env)
	res := infratest.RunBash(t, infratest.CmdOptions{Dir: repo, Env: merged}, prepare)
	parsed := infratest.ParseGitHubFile(t, output)
	return res, parsed
}

func imgEnhMakeFakeBuildx(t testing.TB, dir, logPath string, dual bool) string {
	t.Helper()
	bin := imgEnhFakeBuildxBin(t)
	ver := imgEnhToolchainBuildxVersion(t)
	dualStr := "false"
	if dual {
		dualStr = "true"
	}
	wrapper := fmt.Sprintf("#!/bin/sh\nexec env FAKE_BUILDX_LOG=%s FAKE_BUILDX_VERSION=%s FAKE_BUILDX_DUAL=%s %s \"$@\"\n",
		infratest.ShellQuote(logPath),
		infratest.ShellQuote(ver),
		dualStr,
		infratest.ShellQuote(infratest.PosixPath(bin)),
	)
	return infratest.WriteStub(t, dir, "fake-buildx", wrapper)
}

type imgEnhBuildxCall struct {
	Argv   []string       `json:"argv"`
	Recipe map[string]any `json:"recipe"`
}

func imgEnhReadBuildxLog(t testing.TB, logPath string) []imgEnhBuildxCall {
	t.Helper()
	raw := infratest.ReadText(t, logPath)
	var calls []imgEnhBuildxCall
	for line := range strings.SplitSeq(strings.TrimRight(raw, "\r\n"), "\n") {
		if line == "" {
			continue
		}
		var call imgEnhBuildxCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatalf("parse buildx log line %q: %v", line, err)
		}
		calls = append(calls, call)
	}
	return calls
}

func imgEnhFileURI(t testing.TB, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("abs %s: %v", path, err)
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	return u.String()
}

func TestHeavyPrepareSkipsMainPushWhenZeroPathsChangedAndBuildsWholeSet(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	before := imgEnhMultiImageRepo(t, repo, false)

	// Docs-only change: 0 targets' build_paths touched -> changed=false, targets="".
	infratest.WriteText(t, filepath.Join(repo, "docs", "readme.md"), "changed docs only\n")
	infratest.GitCommitAll(t, repo, "docs only")
	_, out := imgEnhRunPrepare(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "push",
		"GITHUB_BEFORE_SHA": before,
	})
	if out["present"] != "true" || out["changed"] != "false" || out["targets"] != "" {
		t.Fatalf("docs-only output = %v, want present=true changed=false targets=''", out)
	}

	// One target changed -> build whole declared set so deliver.sh gets an atomic set!
	infratest.WriteText(t, filepath.Join(repo, "services", "api", "Dockerfile"), "FROM scratch\nLABEL v=2\n")
	infratest.GitCommitAll(t, repo, "touch api")
	_, out = imgEnhRunPrepare(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "push",
		"GITHUB_BEFORE_SHA": before,
	})
	if out["present"] != "true" || out["changed"] != "true" || out["targets"] != "api worker" {
		t.Fatalf("api-changed output = %v, want present=true changed=true targets='api worker'", out)
	}

	// workflow_dispatch never skips even if docs-only commit is HEAD.
	infratest.WriteText(t, filepath.Join(repo, "docs", "readme.md"), "more docs\n")
	infratest.GitCommitAll(t, repo, "more docs")
	_, out = imgEnhRunPrepare(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "workflow_dispatch",
		"GITHUB_BEFORE_SHA": before,
	})
	if out["present"] != "true" || out["changed"] != "true" || out["targets"] != "api worker" {
		t.Fatalf("workflow_dispatch output = %v, want present=true changed=true targets='api worker'", out)
	}
}

func TestHeavyBuildCLIWiresCargoBuildJobsAndMTLSRemoteBuildkit(t *testing.T) {
	cases := []struct {
		name         string
		dual         bool
		extraEnv     map[string]string
		expectedJobs string
		expectSet    bool
	}{
		{"single-explicit-jobs", false, map[string]string{"KEROACK_CARGO_BUILD_JOBS": "2"}, "2", true},
		{"dual-default-halved", true, map[string]string{"KEROACK_CARGO_BUILD_JOBS": "2"}, "1", true},
		{"dual-explicit-override", true, map[string]string{"KEROACK_CARGO_BUILD_JOBS": "2", "KEROACK_CARGO_BUILD_JOBS_DUAL": "3"}, "3", true},
		{"single-unset", false, map[string]string{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			repo := filepath.Join(tmpDir, "repo")
			imgEnhMultiImageRepo(t, repo, tc.dual)
			logPath := filepath.Join(tmpDir, "buildx.jsonl")
			fakeBuildx := imgEnhMakeFakeBuildx(t, tmpDir, logPath, tc.dual)
			exports := filepath.Join(tmpDir, "exports")
			if err := os.MkdirAll(exports, 0o755); err != nil {
				t.Fatalf("mkdir exports: %v", err)
			}
			tlsDir := filepath.Join(tmpDir, "tls")
			if err := os.MkdirAll(tlsDir, 0o755); err != nil {
				t.Fatalf("mkdir tls: %v", err)
			}
			for _, name := range []string{"ca.crt", "tls.crt", "tls.key"} {
				infratest.WriteText(t, filepath.Join(tlsDir, name), "dummy\n")
			}
			env := map[string]string{"KEROACK_BUILDKIT_TLS_DIR": tlsDir}
			maps.Copy(env, tc.extraEnv)

			res := infratest.RunBash(t, infratest.CmdOptions{Dir: repo, Env: env},
				imgEnhBuildCLI(t),
				"build",
				"--repository-root", repo,
				"--git-ref", "refs/heads/main",
				"--target", "api",
				"--container-client", "remote",
				"--buildkit-host", "tcp://buildkit.example.invalid:1234",
				"--export-directory", exports,
				"--buildx-binary", fakeBuildx,
			)
			if res.ExitCode != 0 {
				t.Fatalf("build CLI failed (exit %d): %s", res.ExitCode, res.Stderr)
			}

			calls := imgEnhReadBuildxLog(t, logPath)
			var createCall *imgEnhBuildxCall
			var bakeCall *imgEnhBuildxCall
			for i := range calls {
				if createCall == nil && len(calls[i].Argv) > 0 && calls[i].Argv[0] == "create" {
					createCall = &calls[i]
				}
				if bakeCall == nil && calls[i].Recipe != nil {
					bakeCall = &calls[i]
				}
			}
			if createCall == nil {
				t.Fatalf("expected buildx create call in %+v", calls)
			}
			for _, want := range []string{
				"cacert=" + filepath.Join(tlsDir, "ca.crt"),
				"cert=" + filepath.Join(tlsDir, "tls.crt"),
				"key=" + filepath.Join(tlsDir, "tls.key"),
			} {
				if !slices.Contains(createCall.Argv, want) {
					t.Fatalf("create argv %v missing %q", createCall.Argv, want)
				}
			}
			if bakeCall == nil {
				t.Fatalf("expected buildx bake call with recipe in %+v", calls)
			}
			targets := bakeCall.Recipe["target"].(map[string]any)
			apiTarget := targets["api"].(map[string]any)
			argsMap, _ := apiTarget["args"].(map[string]any)
			gotJobs, hasJobs := argsMap["CARGO_BUILD_JOBS"]
			if !tc.expectSet {
				if hasJobs {
					t.Fatalf("expected CARGO_BUILD_JOBS absent, got %v", gotJobs)
				}
			} else if gotJobs != tc.expectedJobs {
				t.Fatalf("CARGO_BUILD_JOBS = %v, want %q", gotJobs, tc.expectedJobs)
			}
		})
	}
}

func TestHeavyPrepareHandlesBloblessCloneRenameOutOfBuildPathsAndNonASCII(t *testing.T) {
	tmpDir := t.TempDir()
	origin := filepath.Join(tmpDir, "origin.git")
	infratest.Git(t, tmpDir, "init", "--bare", "-b", "main", origin)
	infratest.Git(t, origin, "config", "uploadpack.allowFilter", "true")

	seed := filepath.Join(tmpDir, "seed")
	imgEnhMultiImageRepo(t, seed, false)
	infratest.WriteText(t, filepath.Join(seed, "services", "api", "moved.txt"), strings.Repeat("payload\n", 20))
	beforeRename := infratest.GitCommitAll(t, seed, "add file inside api build_paths")
	infratest.Git(t, seed, "mv", "services/api/moved.txt", "docs/moved.txt")
	// Change the moved blob OID so rename detection needs the deleted blob from origin.
	infratest.WriteText(t, filepath.Join(seed, "docs", "moved.txt"), strings.Repeat("payload\n", 20)+"edited\n")
	infratest.GitCommitAll(t, seed, "move file out of api build_paths into docs")
	infratest.Git(t, seed, "remote", "add", "origin", imgEnhFileURI(t, origin))
	infratest.Git(t, seed, "push", "-q", "origin", "main")

	clone := filepath.Join(tmpDir, "clone")
	infratest.Git(t, tmpDir, "clone", "-q", "--filter=blob:none", imgEnhFileURI(t, origin), clone)
	infratest.Git(t, clone, "remote", "set-url", "origin", imgEnhFileURI(t, filepath.Join(tmpDir, "missing.git")))
	// Confirm the fixture actually reproduces the promisor crash without --no-renames.
	if diffRes := infratest.TryGit(t, clone, "diff", "--name-only", beforeRename+"..HEAD"); diffRes.ExitCode == 0 {
		t.Fatalf("expected blobless diff without --no-renames to fail against missing promisor")
	}

	// Without --no-renames, git diff crashes on promisor fetch or drops the old path.
	_, out := imgEnhRunPrepare(t, clone, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "push",
		"GITHUB_BEFORE_SHA": beforeRename,
	})
	if out["present"] != "true" || out["changed"] != "true" || out["targets"] != "api worker" {
		t.Fatalf("blobless rename output = %v, want present=true changed=true targets='api worker'", out)
	}

	// Non-ASCII filename under services/api must still trigger changed=true.
	beforeUnicode := strings.TrimSpace(infratest.Git(t, seed, "rev-parse", "HEAD").Stdout)
	infratest.WriteText(t, filepath.Join(seed, "services", "api", "café.txt"), "hi\n")
	infratest.GitCommitAll(t, seed, "non-ascii file in api")
	_, outU := imgEnhRunPrepare(t, seed, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME": "push",
		"GITHUB_BEFORE_SHA": beforeUnicode,
	})
	if outU["changed"] != "true" {
		t.Fatalf("non-ASCII output = %v, want changed=true", outU)
	}
}

func TestHeavyBuildCLIResolvesRelativeBuildkitTLSDirBeforeCD(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	imgEnhMultiImageRepo(t, repo, false)
	callerCwd := filepath.Join(tmpDir, "caller")
	relTLS := filepath.Join(callerCwd, "rel-tls")
	if err := os.MkdirAll(relTLS, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", relTLS, err)
	}
	for _, name := range []string{"ca.crt", "tls.crt", "tls.key"} {
		infratest.WriteText(t, filepath.Join(relTLS, name), "dummy\n")
	}
	logPath := filepath.Join(tmpDir, "buildx.jsonl")
	fakeBuildx := imgEnhMakeFakeBuildx(t, tmpDir, logPath, false)
	exports := filepath.Join(tmpDir, "exports")
	if err := os.MkdirAll(exports, 0o755); err != nil {
		t.Fatalf("mkdir exports: %v", err)
	}

	res := infratest.RunBash(t, infratest.CmdOptions{
		Dir: callerCwd,
		Env: map[string]string{"KEROACK_BUILDKIT_TLS_DIR": "rel-tls"},
	},
		imgEnhBuildCLI(t),
		"build",
		"--repository-root", repo,
		"--git-ref", "refs/heads/main",
		"--target", "api",
		"--container-client", "remote",
		"--buildkit-host", "tcp://buildkit.example.invalid:1234",
		"--export-directory", exports,
		"--buildx-binary", fakeBuildx,
	)
	if res.ExitCode != 0 {
		t.Fatalf("build CLI failed (exit %d): %s", res.ExitCode, res.Stderr)
	}

	calls := imgEnhReadBuildxLog(t, logPath)
	var createCall *imgEnhBuildxCall
	for i := range calls {
		if len(calls[i].Argv) > 0 && calls[i].Argv[0] == "create" {
			createCall = &calls[i]
			break
		}
	}
	if createCall == nil {
		t.Fatalf("expected buildx create call in %+v", calls)
	}
	for _, want := range []string{
		"cacert=" + filepath.Join(relTLS, "ca.crt"),
		"cert=" + filepath.Join(relTLS, "tls.crt"),
		"key=" + filepath.Join(relTLS, "tls.key"),
	} {
		if !slices.Contains(createCall.Argv, want) {
			t.Fatalf("create argv %v missing %q", createCall.Argv, want)
		}
	}
}

func TestHeavyImagesActionTrustsDifferentOwnerCheckout(t *testing.T) {
	tmpDir := t.TempDir()
	repo := filepath.Join(tmpDir, "repo")
	before := imgEnhMultiImageRepo(t, repo, false)
	infratest.WriteText(t, filepath.Join(repo, "services", "api", "app.txt"), "v2\n")
	head := infratest.GitCommitAll(t, repo, "edit api under different-owner checkout")

	prepare := imgEnhPrepareScript(t)
	syncEnv := imgEnhNeutralPrepareEnv()
	syncEnv["GITHUB_ACTION_PATH"] = filepath.Dir(prepare)
	syncEnv["GITHUB_EVENT_NAME"] = "push"
	syncEnv["GITHUB_BEFORE_SHA"] = before
	syncEnv["GIT_TEST_ASSUME_DIFFERENT_OWNER"] = "1"
	syncRes := infratest.TryBash(t, infratest.CmdOptions{Dir: repo, Env: syncEnv}, prepare, "--sync")
	if syncRes.ExitCode != 0 {
		t.Fatalf("prepare --sync failed (exit %d): %s", syncRes.ExitCode, syncRes.Stderr)
	}

	_, out := imgEnhRunPrepare(t, repo, tmpDir, map[string]string{
		"GITHUB_EVENT_NAME":               "push",
		"GITHUB_BEFORE_SHA":               before,
		"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
	})
	if out["present"] != "true" || out["changed"] != "true" || out["commit_oid"] != head {
		t.Fatalf("different-owner prepare output = %v, want present=true changed=true commit_oid=%q", out, head)
	}

	// Verify .github/actions/images/build.sh also trusts a different-owner workspace in remote mode.
	actionDir := filepath.Join(tmpDir, "action-repo")
	for _, rel := range []string{
		"tools/internal/lib",
		"tools/internal/images",
		"tools/cmd/images",
		".github/actions/images",
	} {
		infratest.CopyTree(t, infratest.RepoPath(t, filepath.FromSlash(rel)), filepath.Join(actionDir, filepath.FromSlash(rel)))
	}
	logPath := filepath.Join(tmpDir, "buildx-owner.jsonl")
	fakeBuildx := imgEnhMakeFakeBuildx(t, tmpDir, logPath, false)
	buildSh := filepath.Join(actionDir, ".github", "actions", "images", "build.sh")
	buildText := infratest.ReadText(t, buildSh)
	patchedBuild := strings.Replace(
		buildText,
		"buildx=/usr/local/lib/docker/cli-plugins/docker-buildx",
		"buildx="+fakeBuildx,
		1,
	)
	if patchedBuild == buildText {
		t.Fatalf("failed to patch buildx path in %s", buildSh)
	}
	infratest.WriteExecutable(t, buildSh, patchedBuild)

	runnerTemp := filepath.Join(tmpDir, "runner-temp")
	if err := os.MkdirAll(runnerTemp, 0o755); err != nil {
		t.Fatalf("mkdir runner-temp: %v", err)
	}
	githubOutput := filepath.Join(tmpDir, "build-output.txt")
	infratest.WriteText(t, githubOutput, "")

	built := infratest.TryBash(t, infratest.CmdOptions{
		Dir: repo,
		Env: map[string]string{
			"ACT":                             "",
			"CLIENT":                          "remote",
			"COMMIT_OID":                      head,
			"GIT_REF":                         "refs/heads/main",
			"GITHUB_ACTION_PATH":              filepath.Join(actionDir, ".github", "actions", "images"),
			"GITHUB_OUTPUT":                   githubOutput,
			"GITHUB_WORKSPACE":                repo,
			"RUNNER_TEMP":                     runnerTemp,
			"BUILDKIT_HOST":                   "tcp://127.0.0.1:1234",
			"TARGETS":                         "api",
			"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
		},
	}, buildSh)
	if built.ExitCode != 0 {
		t.Fatalf("build.sh under different owner failed (exit %d): %s", built.ExitCode, built.Stderr)
	}
	if !strings.Contains(infratest.ReadText(t, githubOutput), "receipt=") {
		t.Fatalf("expected receipt= in github-output.txt, got %q", infratest.ReadText(t, githubOutput))
	}
}

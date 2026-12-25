package imagetest_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

const imgPipeStagePrefix = "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo"

// TestHeavyStagedBuildKeepsTheRegistryCredentialPrivate gives a staged build a relative CA path and ambient
// credentials: the probe and the solve trust the same CA, and no secret reaches Buildx, an argument or a log.
func TestHeavyStagedBuildKeepsTheRegistryCredentialPrivate(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, _, curlLog, args := imgPipeStagedRemoteFixture(t, tmp)
	ca := filepath.Join(tmp, "caller", "CA with spaces.pem")
	infratest.WriteText(t, ca, "synthetic CA")
	env["KEROACK_LAYER_CACHE_CA"] = filepath.Base(ca)
	env["DOCKER_AUTH_CONFIG"] = "fake-auth-config"
	env["SSLKEYLOGFILE"] = filepath.Join(tmp, "tls-keys")
	res := imgPipeInvokeAt(t, imgPipeBuildImagesScript(t), repository, filepath.Dir(ca), env, "build",
		append(args, "--target", "api", "--stage-prefix", imgPipeStagePrefix)...)
	if res.ExitCode != 0 {
		t.Fatalf("build failed: %s", res.Stderr)
	}
	solves := imgPipeMetadataBuilds(imgPipeCalls(t, env))
	if len(solves) != 1 {
		t.Fatalf("solves = %d, want 1", len(solves))
	}
	if got := infratest.PathFromBash(t, solves[0]["ssl_cert_file"].(string), tmp); imgPipeResolvePath(t, got) != imgPipeResolvePath(t, ca) {
		t.Errorf("solve trusts %s, want %s", got, ca)
	}
	if solves[0]["docker_auth_config_present"] != false || solves[0]["ssl_key_log_present"] != false {
		t.Errorf("ambient credentials or TLS keys reached Buildx: %v", solves[0])
	}
	probes := infratest.ReadJSON[[]map[string]any](t, curlLog)
	if len(probes) == 0 {
		t.Fatal("no probe")
	}
	for _, probe := range probes {
		probeArgs := imgPipeRowArgs(probe)
		at := slices.Index(probeArgs, "--cacert")
		if at < 0 || imgPipeResolvePath(t, probeArgs[at+1]) != imgPipeResolvePath(t, ca) {
			t.Errorf("probe does not trust %s: %v", ca, probeArgs)
		}
		if probe["auth_present"] != true || probe["ssl_key_log_present"] != false {
			t.Errorf("probe = %v, want the credential on standard input and no TLS key log", probe)
		}
	}
	seen := res.Stdout + res.Stderr + infratest.ReadText(t, curlLog) + infratest.ReadText(t, env["PIPELINE_DOCKER_LOG"])
	const secret = "stage-robot:fake-canary-secret"
	for _, form := range []string{"fake-canary-secret", base64.StdEncoding.EncodeToString([]byte(secret))} {
		if strings.Contains(seen, form) {
			t.Errorf("the credential leaked as %q", form)
		}
	}
}

func TestHeavyStagingRefusesAnUnusableDestinationBeforeProbing(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	descPath := filepath.Join(repository, ".keroack", "images.json")
	desc := infratest.ReadJSONMap(t, descPath)
	imgPipeMapAt(t, desc, "images", "worker")["repository"] = "registry.example.invalid/stage/api"
	imgPipeMapAt(t, desc, "images", "api")["repository"] = "other.example.invalid:443/stage/api"
	infratest.WriteJSON(t, descPath, desc)
	infratest.GitCommitAll(t, repository, "declare publications")
	env, _, curlLog, args := imgPipeStagedRemoteFixture(t, tmp)
	const invalid, collides = "Invalid --stage-prefix repository prefix.", "collides with declared image repository"
	for prefix, refusal := range map[string]string{
		"https://registry.example.invalid/build-cache/org":                           invalid,
		"user@registry.example.invalid/build-cache/org":                              invalid,
		"registry/build-cache/org":                                                   invalid,
		"index.docker.io/build-cache/org":                                            invalid,
		"docker.io/build-cache/org":                                                  invalid,
		"docker.io:443/build-cache/org":                                              invalid,
		"registry-1.docker.io/build-cache/org":                                       invalid,
		"registry.example.invalid/build-cache/org:tag":                               invalid,
		"registry.example.invalid/build-cache/org@sha256:" + strings.Repeat("a", 64): invalid,
		"registry.example.invalid/build-cache/../org":                                invalid,
		"registry.example.invalid/build-cache/Org":                                   invalid,
		"registry.example.invalid/build-cache/org/":                                  invalid,
		"REGISTRY.example.invalid:443/stage":                                         collides,
		"other.example.invalid/stage":                                                collides,
		"registry.example.invalid:8443/stage":                                        "",
	} {
		res := imgPipeInvoke(t, repository, env, "plan", append(slices.Clone(args), "--target", "api", "--stage-prefix", prefix)...)
		if (res.ExitCode == 0) != (refusal == "") || !strings.Contains(res.Stderr, refusal) {
			t.Errorf("prefix %q: exit %d, want refusal %q: %s", prefix, res.ExitCode, refusal, res.Stderr)
		}
	}

	upper := filepath.Join(tmp, "upper-repo")
	upperDesc, _ := json.Marshal(map[string]any{
		"schema": 1, "bake_file": "docker-bake.json",
		"images": map[string]any{"Api": map[string]any{
			"repository": "registry.example.invalid/org/api", "build_paths": []string{"components/api"},
		}},
	})
	infratest.InitGitRepo(t, upper, map[string]string{
		".keroack/images.json":      string(upperDesc),
		"docker-bake.json":          `{"target":{"Api":{"context":"components/api","dockerfile":"Dockerfile"}}}`,
		"version.txt":               "v1.0.0\n",
		"components/api/Dockerfile": "FROM scratch\n",
	})
	res := imgPipeInvoke(t, upper, env, "plan", append(slices.Clone(args), "--stage-prefix", imgPipeStagePrefix)...)
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "incompatible with --stage-prefix") {
		t.Errorf("a target no repository can be named after: exit %d: %s", res.ExitCode, res.Stderr)
	}
	if imgPipeExists(curlLog) {
		t.Error("a plan asked the registry")
	}
}

func TestHeavyLayerCacheHelperBytesChangeRecipeIdentity(t *testing.T) {
	t.Parallel()
	for _, changedInput := range []string{"helper", "decoder-lock"} {
		t.Run(changedInput, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env, _, args := imgPipeRemoteFixture(t, tmp)
			infra := infratest.ThinImageTools(t)
			script := filepath.Join(infra, "tools", "cmd", "images", "build.sh")
			planArgs := []string{
				"plan",
				"--repository-root", repository,
				"--git-ref", "refs/heads/main",
				"--container-client", "remote",
				"--buildx-binary", args[len(args)-1],
			}
			before := infratest.RunBash(t, infratest.CmdOptions{Dir: tmp, Env: env}, script, planArgs...)
			if changedInput == "helper" {
				helper := filepath.Join(infra, "tools", "internal", "images", "layer-cache.sh")
				infratest.WriteText(t, helper, infratest.ReadText(t, helper)+"\n# Test-only source identity change.\n")
			} else {
				lock := filepath.Join(infra, "tools", "internal", "images", "toolchain.json")
				cfg := infratest.ReadJSONMap(t, lock)
				imgPipeMapAt(t, cfg, "layer_cache_decoder", "platforms", "linux/amd64")["sha256"] = strings.Repeat("0", 64)
				infratest.WriteJSON(t, lock, cfg)
			}
			after := infratest.RunBash(t, infratest.CmdOptions{Dir: tmp, Env: env}, script, planArgs...)
			first := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, before.Stdout), "images", "api")
			second := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, after.Stdout), "images", "api")
			if first["source_tree"] != second["source_tree"] {
				t.Fatalf("source_tree changed unexpectedly")
			}
			if first["recipe_sha256"] == second["recipe_sha256"] {
				t.Fatalf("recipe_sha256 did not change after modifying %s", changedInput)
			}
		})
	}
}

func TestHeavyStagingRequiresAVerifiedDecoderBeforeProbe(t *testing.T) {
	t.Parallel()
	artifacts := []string{"missing", "good", "size", "digest", "stamp", "identity", "symlink", "platform"}
	expectedErrors := map[string]string{
		"missing":  "regular absolute path",
		"size":     "size mismatch",
		"digest":   "digest mismatch",
		"stamp":    "stamp mismatch",
		"identity": "No valid locked layer-cache decoder",
		"symlink":  "regular absolute path",
		"platform": "size mismatch",
	}
	for _, artifact := range artifacts {
		t.Run(artifact, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env, store, curlLog, args := imgPipeStagedRemoteFixture(t, tmp)
			infra := infratest.ThinImageTools(t)
			cacheDecoder := infratest.CacheDecoderArtifact(t)
			var options []string
			var decoder string
			copyLog := filepath.Join(tmp, "decoder-copies")
			if artifact != "missing" {
				decoder = filepath.Join(tmp, "verified local decoder"+filepath.Ext(cacheDecoder))
				switch artifact {
				case "size":
					infratest.WriteFile(t, decoder, []byte("short file"), 0o644)
				case "symlink":
					if err := os.Symlink(cacheDecoder, decoder); err != nil {
						t.Fatalf("symlink decoder: %v", err)
					}
				default:
					data, err := os.ReadFile(cacheDecoder)
					if err != nil {
						t.Fatalf("read cache decoder: %v", err)
					}
					infratest.WriteFile(t, decoder, data, 0o644)
				}
				options = infratest.CacheDecoderOptions(t, decoder)
				if artifact == "good" {
					head, err := exec.LookPath("head")
					if err != nil {
						t.Fatalf("lookpath head: %v", err)
					}
					infratest.WriteStub(t, imgPipePathEntry0(env), "head", fmt.Sprintf(`#!/bin/bash
if [[ "${*: -1}" == %s ]]; then
  printf 'copy\n' >> %s
fi
exec %s "$@"
`, infratest.ShellQuote(options[1]), infratest.ShellQuote(infratest.PosixPath(copyLog)), infratest.ShellQuote(infratest.PosixPath(head))))
				}
			}
			if artifact == "platform" {
				arm64Size := imgPipeToolchain(t).LayerCacheDecoder.Platforms["linux/arm64"].Size
				info, err := os.Stat(decoder)
				if err != nil {
					t.Fatalf("stat decoder: %v", err)
				}
				foreignMachine := "aarch64"
				if info.Size() == arm64Size {
					foreignMachine = "x86_64"
				}
				infratest.WriteStub(t, imgPipePathEntry0(env), "uname", fmt.Sprintf(`#!/bin/bash
case "$1" in
  -s) printf 'Linux\n' ;;
  -m) printf '%s\n' ;;
esac
`, foreignMachine))
			}
			if artifact == "digest" || artifact == "stamp" || artifact == "identity" {
				lock := filepath.Join(infra, "tools", "internal", "images", "toolchain.json")
				cfg := infratest.ReadJSONMap(t, lock)
				record := imgPipeMapAt(t, cfg, "layer_cache_decoder")
				switch artifact {
				case "digest":
					for _, rawPlat := range imgPipeMapAt(t, record, "platforms") {
						rawPlat.(map[string]any)["sha256"] = strings.Repeat("0", 64)
					}
				case "stamp":
					record["version"] = "9.9.9+" + record["producer"].(string)
				case "identity":
					record["producer"] = strings.Repeat("0", 40)
				}
				infratest.WriteJSON(t, lock, cfg)
			}

			cmdArgs := []string{
				"build",
				"--repository-root", repository,
				"--git-ref", "refs/heads/main",
				"--stage-prefix", imgPipeStagePrefix,
			}
			cmdArgs = append(cmdArgs, args...)
			cmdArgs = append(cmdArgs, options...)
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmp, Env: env},
				filepath.Join(infra, "tools", "cmd", "images", "build.sh"), cmdArgs...)
			if artifact == "good" {
				if res.ExitCode != 0 {
					t.Fatalf("good decoder build failed: %s", res.Stderr)
				}
				if staged := infratest.ReadJSON[map[string]string](t, store); len(staged) != 2 {
					t.Fatalf("staged = %v, want two images", staged)
				}
				if got := infratest.ReadText(t, copyLog); got != "copy\n" {
					t.Fatalf("copy_log = %q, want copy\\n", got)
				}
				return
			}
			if res.ExitCode == 0 {
				t.Fatalf("artifact=%s expected refusal", artifact)
			}
			if !strings.Contains(res.Stderr, expectedErrors[artifact]) {
				t.Fatalf("artifact=%s expected %q in stderr, got:\n%s", artifact, expectedErrors[artifact], res.Stderr)
			}
			if imgPipeExists(curlLog) {
				t.Fatalf("artifact=%s expected no curl probes", artifact)
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
				t.Fatalf("artifact=%s expected no bake solves", artifact)
			}
		})
	}
}

func TestHeavyLayerCacheResolveBodyOutWritesVerifiedBodyOnlyOn200(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	env, store, _, _ := imgPipeStagedRemoteFixture(t, tmp)
	manifestBytes, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{
			"mediaType": "application/vnd.oci.image.config.v1+json",
			"digest":    "sha256:" + strings.Repeat("1", 64),
			"size":      10,
		},
		"layers": []any{
			map[string]any{
				"mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
				"digest":    "sha256:" + strings.Repeat("2", 64),
				"size":      20,
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifest := string(manifestBytes)
	ref := "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo/api:build-v2-" + strings.Repeat("a", 64)
	layerCacheScript := infratest.RepoPath(t, "tools", "internal", "images", "layer-cache.sh")

	coldOut := filepath.Join(tmp, "cold-body.json")
	cold := infratest.TryBash(t, infratest.CmdOptions{Dir: tmp, Env: env}, layerCacheScript,
		"resolve", "--body-out", infratest.PosixPath(coldOut), ref)
	if cold.ExitCode != 0 {
		t.Fatalf("cold resolve failed: %s", cold.Stderr)
	}
	if doc := imgPipeUnmarshalJSONMap(t, cold.Stdout); doc["status"] != "cold" {
		t.Fatalf("cold status = %v, want cold", doc["status"])
	}
	if imgPipeExists(coldOut) {
		t.Fatalf("cold-body.json should not exist on 404")
	}

	infratest.WriteJSON(t, store, map[string]string{ref: manifest})
	hitOut := filepath.Join(tmp, "hit-body.json")
	hit := infratest.TryBash(t, infratest.CmdOptions{Dir: tmp, Env: env}, layerCacheScript,
		"resolve", "--body-out", infratest.PosixPath(hitOut), ref)
	if hit.ExitCode != 0 {
		t.Fatalf("hit resolve failed: %s", hit.Stderr)
	}
	parsed := imgPipeUnmarshalJSONMap(t, hit.Stdout)
	if parsed["status"] != "resolved" {
		t.Fatalf("hit status = %v, want resolved", parsed["status"])
	}
	wantDigest := "sha256:" + imgPipeSHA256Hex(manifest)
	if parsed["digest"] != wantDigest {
		t.Fatalf("hit digest = %v, want %s", parsed["digest"], wantDigest)
	}
	if got := infratest.ReadText(t, hitOut); got != manifest {
		t.Fatalf("hit-body.json = %q, want %q", got, manifest)
	}

	sample, fired := filepath.Join(tmp, "manifest"), filepath.Join(tmp, "fired")
	infratest.WriteText(t, sample, manifest)
	for _, fault := range []string{"io", "malformed"} {
		out := filepath.Join(tmp, fault+"-body.json")
		refused := infratest.TryBash(t, infratest.CmdOptions{Dir: tmp, Env: infratest.MergeEnv(env, imgPipeFaultyChecksum(t, tmp, env, sample, fired, "manifest", fault))},
			layerCacheScript, "resolve", "--body-out", infratest.PosixPath(out), ref)
		if refused.ExitCode == 0 || !strings.Contains(refused.Stderr, "checksum") || refused.Stdout != "" || imgPipeExists(out) {
			t.Errorf("a %s checksum fault: exit %d, stdout %q: %s", fault, refused.ExitCode, refused.Stdout, refused.Stderr)
		}
	}
}

func TestHeavyRemoteStagedBuildColdPushThenContentAddressedReuseSkipsBuildx(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		dual bool
	}{
		{name: "single", dual: false},
		{name: "dual", dual: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			if tc.dual {
				descPath := filepath.Join(repository, ".keroack", "images.json")
				desc := infratest.ReadJSONMap(t, descPath)
				imgPipeMapAt(t, desc, "images", "api")["platforms"] = []string{"linux/amd64", "linux/arm64"}
				infratest.WriteJSON(t, descPath, desc)
				infratest.GitCommitAll(t, repository, "declare dual api")
			}
			env, _, curlLog, baseArgs := imgPipeStagedRemoteFixture(t, tmp)
			stagePrefix := imgPipeStagePrefix

			// Changing --stage-prefix must NOT change recipe_sha256.
			p1 := imgPipeInvoke(t, repository, env, "plan", append(slices.Clone(baseArgs), "--stage-prefix", stagePrefix)...)
			p2 := imgPipeInvoke(t, repository, env, "plan", append(slices.Clone(baseArgs), "--stage-prefix", "registry.example.invalid:18443/other-stage/keroack/demo")...)
			if p1.ExitCode != 0 || p2.ExitCode != 0 {
				t.Fatalf("stage plans failed: p1=%s p2=%s", p1.Stderr, p2.Stderr)
			}
			plan1 := imgPipeUnmarshalJSONMap(t, p1.Stdout)
			plan2 := imgPipeUnmarshalJSONMap(t, p2.Stdout)
			wantStageOut := []any{map[string]any{"type": "registry", "oci-mediatypes": "true", "rewrite-timestamp": "true"}}
			for _, name := range []string{"api", "worker"} {
				img1 := imgPipeMapAt(t, plan1, "images", name)
				img2 := imgPipeMapAt(t, plan2, "images", name)
				if img1["recipe_sha256"] != img2["recipe_sha256"] {
					t.Fatalf("%s recipe_sha256 changed when --stage-prefix changed", name)
				}
				if got := imgPipeMapAt(t, img1, "recipe")["output"]; !reflect.DeepEqual(got, wantStageOut) {
					t.Fatalf("%s recipe.output = %#v, want %#v", name, got, wantStageOut)
				}
			}
			_ = os.Remove(env["PIPELINE_DOCKER_LOG"])

			// First run: cold miss on both targets -> builds, pushes, and verifies pushed manifests.
			buildArgs := append(slices.Clone(baseArgs), "--stage-prefix", stagePrefix)
			first := imgPipeInvoke(t, repository, env, "build", buildArgs...)
			if first.ExitCode != 0 {
				t.Fatalf("first staged build failed: %s", first.Stderr)
			}
			receipt1 := imgPipeUnmarshalJSONMap(t, first.Stdout)
			export1 := imgPipeMapAt(t, receipt1, "export")
			if export1["buildkit"] != "v0.34.2" {
				t.Fatalf("export1.buildkit = %v, want v0.34.2", export1["buildkit"])
			}
			if _, hasArchives := export1["archives"]; hasArchives {
				t.Fatalf("staged receipt should not contain export.archives")
			}
			staged1 := imgPipeMapAt(t, export1, "staged")
			if len(staged1) != 2 || staged1["api"] == nil || staged1["worker"] == nil {
				t.Fatalf("unexpected export1.staged: %v", staged1)
			}
			solves1 := imgPipeMetadataBuilds(imgPipeCalls(t, env))
			var solveTargets1 []string
			for _, row := range solves1 {
				a := imgPipeRowArgs(row)
				solveTargets1 = append(solveTargets1, a[len(a)-1])
			}
			if !slices.Equal(solveTargets1, []string{"api", "worker"}) {
				t.Fatalf("solves1 targets = %v, want [api worker]", solveTargets1)
			}
			for _, row := range solves1 {
				a := imgPipeRowArgs(row)
				name := a[len(a)-1]
				img1 := imgPipeMapAt(t, receipt1, "images", name)
				recipeSHA := img1["recipe_sha256"].(string)
				expectedRef := fmt.Sprintf("%s/%s:build-v2-%s", stagePrefix, name, recipeSHA)
				targetSpec := imgPipeMapAt(t, row, "recipe", "target", name)
				if _, hasTags := targetSpec["tags"]; hasTags {
					t.Fatalf("%s staged solve should omit tags", name)
				}
				wantOut := []any{map[string]any{
					"type":              "registry",
					"oci-mediatypes":    "true",
					"rewrite-timestamp": "true",
					"name":              expectedRef,
				}}
				if !reflect.DeepEqual(targetSpec["output"], wantOut) {
					t.Fatalf("%s output = %#v, want %#v", name, targetSpec["output"], wantOut)
				}
				if slices.Contains(a, "--allow") {
					t.Fatalf("%s staged solve should not grant --allow", name)
				}
				if img1["source"] != "built" {
					t.Fatalf("%s source = %v, want built", name, img1["source"])
				}
				stagedEntry := imgPipeMapAt(t, staged1, name)
				if stagedEntry["ref"] != expectedRef {
					t.Fatalf("%s staged ref = %v, want %s", name, stagedEntry["ref"], expectedRef)
				}
				if !strings.HasPrefix(stagedEntry["digest"].(string), "sha256:") {
					t.Fatalf("%s staged digest = %v", name, stagedEntry["digest"])
				}
				if tc.dual && name == "api" {
					children := imgPipeMapAt(t, stagedEntry, "children")
					if len(children) != 2 || children["linux/amd64"] == nil || children["linux/arm64"] == nil {
						t.Fatalf("dual api children = %v", children)
					}
				} else if _, hasChildren := stagedEntry["children"]; hasChildren {
					t.Fatalf("%s should not have children", name)
				}
			}

			// Second run: both targets hit build-v2-<recipe_sha256> -> reused, zero buildx solves/creates, export.buildkit is null.
			if err := os.Remove(env["PIPELINE_DOCKER_LOG"]); err != nil {
				t.Fatalf("remove docker log: %v", err)
			}
			if err := os.Remove(curlLog); err != nil {
				t.Fatalf("remove curl log: %v", err)
			}
			second := imgPipeInvoke(t, repository, env, "build", buildArgs...)
			if second.ExitCode != 0 {
				t.Fatalf("second staged build failed: %s", second.Stderr)
			}
			receipt2 := imgPipeUnmarshalJSONMap(t, second.Stdout)
			export2 := imgPipeMapAt(t, receipt2, "export")
			if export2["buildkit"] != nil {
				t.Fatalf("export2.buildkit = %v, want nil", export2["buildkit"])
			}
			if !reflect.DeepEqual(export2["staged"], staged1) {
				t.Fatalf("export2.staged differed from export1.staged")
			}
			for _, name := range []string{"api", "worker"} {
				img2 := imgPipeMapAt(t, receipt2, "images", name)
				if img2["source"] != "reused" {
					t.Fatalf("%s unexpected reused receipt: %#v", name, img2)
				}
			}
			secondCalls := imgPipeCalls(t, env)
			if len(imgPipeMetadataBuilds(secondCalls)) != 0 {
				t.Fatalf("expected zero solves on second run")
			}
			for _, row := range secondCalls {
				a := imgPipeRowArgs(row)
				if len(a) > 0 && (a[0] == "create" || a[0] == "inspect") {
					t.Fatalf("unexpected create/inspect on second run: %v", a)
				}
			}
			probed := infratest.ReadJSON[[]map[string]any](t, curlLog)
			if len(probed) != 2 {
				t.Fatalf("expected 2 stage probes on second run, got %d", len(probed))
			}
			for _, row := range probed {
				if !strings.Contains(row["ref"].(string), ":build-v2-") {
					t.Fatalf("unexpected probe ref %v", row["ref"])
				}
			}

			// Third run: modify only worker -> api reused, worker rebuilt.
			infratest.WriteText(t, filepath.Join(repository, "components", "worker", "payload.txt"), "worker v2\n")
			infratest.GitCommitAll(t, repository, "update worker only")
			if err := os.Remove(env["PIPELINE_DOCKER_LOG"]); err != nil {
				t.Fatalf("remove docker log: %v", err)
			}
			third := imgPipeInvoke(t, repository, env, "build", buildArgs...)
			if third.ExitCode != 0 {
				t.Fatalf("third staged build failed: %s", third.Stderr)
			}
			receipt3 := imgPipeUnmarshalJSONMap(t, third.Stdout)
			if imgPipeMapAt(t, receipt3, "export")["buildkit"] != "v0.34.2" {
				t.Fatalf("export3.buildkit != v0.34.2")
			}
			if imgPipeMapAt(t, receipt3, "images", "api")["source"] != "reused" {
				t.Fatalf("expected api reused on third run")
			}
			if imgPipeMapAt(t, receipt3, "images", "worker")["source"] != "built" {
				t.Fatalf("expected worker built on third run")
			}
			solves3 := imgPipeMetadataBuilds(imgPipeCalls(t, env))
			var solveTargets3 []string
			for _, row := range solves3 {
				a := imgPipeRowArgs(row)
				solveTargets3 = append(solveTargets3, a[len(a)-1])
			}
			if !slices.Equal(solveTargets3, []string{"worker"}) {
				t.Fatalf("solves3 targets = %v, want [worker]", solveTargets3)
			}
		})
	}
}

// TestHeavyStagedBuildReadsTheLayersOfMainsChecks builds images whose toolchains main's checks left in the
// registry: every check's layers are read, none is written, and the image stays the one it was.
func TestHeavyStagedBuildReadsTheLayersOfMainsChecks(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, store, _, args := imgPipeStagedRemoteFixture(t, tmp)
	const layers = "registry.example.invalid:18443/jaaas-build-cache/keroack/demo/ci"
	args = append(args, "--stage-prefix", imgPipeStagePrefix, "--layers-from", layers)
	read := func() (recipe string, from any) {
		t.Helper()
		_ = os.Remove(env["PIPELINE_DOCKER_LOG"])
		res := imgPipeInvoke(t, repository, env, "build", append(slices.Clone(args), "--target", "api")...)
		if res.ExitCode != 0 {
			t.Fatalf("build failed: %s", res.Stderr)
		}
		solve := imgPipeMapAt(t, imgPipeMetadataBuilds(imgPipeCalls(t, env))[0], "recipe", "target", "api")
		if solve["cache-to"] != nil {
			t.Errorf("writes layers to %v", solve["cache-to"])
		}
		return imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, res.Stdout), "images", "api")["recipe_sha256"].(string), solve["cache-from"]
	}
	before, from := read()
	if from != nil {
		t.Errorf("without a declared check, reads %v", from)
	}
	infratest.WriteJSON(t, filepath.Join(repository, ".keroack", "ci.json"),
		map[string]any{"schema": 1, "checks": map[string]any{"rust-ci": map[string]any{}, "flutter-ci": map[string]any{}}})
	infratest.GitCommitAll(t, repository, "declare checks")
	infratest.WriteText(t, store, "{}")
	after, from := read()
	var want []any
	for _, check := range []string{"flutter-ci", "rust-ci"} {
		want = append(want, map[string]any{"type": "registry", "ref": layers + "/" + check + ":cache-v2-" + imgPipeSHA256Hex(check+":refs/heads/main")})
	}
	if !reflect.DeepEqual(from, any(want)) {
		t.Errorf("reads %v, want %v", from, want)
	}
	if before != after {
		t.Error("where the layers come from changed the image's identity")
	}
}

func TestHeavyRemoteStagedVerifyReproducibilityAndRefusals(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, store, _, baseArgs := imgPipeStagedRemoteFixture(t, tmp)
	stagePrefix := imgPipeStagePrefix

	// --verify-reproducibility passes when rebuild matches containerimage.digest.
	okArgs := append(slices.Clone(baseArgs), "--target", "api", "--stage-prefix", stagePrefix, "--verify-reproducibility")
	ok := imgPipeInvoke(t, repository, env, "build", okArgs...)
	if ok.ExitCode != 0 {
		t.Fatalf("staged verify-reproducibility failed: %s", ok.Stderr)
	}
	solves := imgPipeMetadataBuilds(imgPipeCalls(t, env))
	if len(solves) != 2 {
		t.Fatalf("expected 2 solves, got %d", len(solves))
	}
	rebuildTarget := imgPipeMapAt(t, solves[1], "recipe", "target", "api")
	if !slices.Contains(imgPipeRowArgs(solves[1]), "--no-cache") {
		t.Fatalf("expected --no-cache on rebuild")
	}
	if _, hasTags := rebuildTarget["tags"]; hasTags {
		t.Fatalf("expected no tags on rebuild target")
	}
	wantRebuildOut := []any{map[string]any{
		"type":              "image",
		"push":              "false",
		"oci-mediatypes":    "true",
		"rewrite-timestamp": "true",
	}}
	if !reflect.DeepEqual(rebuildTarget["output"], wantRebuildOut) {
		t.Fatalf("rebuild output = %#v, want %#v", rebuildTarget["output"], wantRebuildOut)
	}

	// Non-reproducible rebuild fails loudly.
	badRepro := imgPipeInvoke(t, repository,
		infratest.MergeEnv(env, map[string]string{"FAKE_REBUILD_DIGEST": "sha256:" + strings.Repeat("0", 64)}),
		"build", okArgs...)
	if badRepro.ExitCode == 0 || !strings.Contains(badRepro.Stderr, "not reproducible") {
		t.Fatalf("expected non-reproducible refusal: exit=%d stderr=%s", badRepro.ExitCode, badRepro.Stderr)
	}

	// Post-push digest mismatch is refused.
	infratest.WriteText(t, store, "{}")
	corruptArgs := append(slices.Clone(baseArgs), "--target", "api", "--stage-prefix", stagePrefix)
	corrupt := imgPipeInvoke(t, repository,
		infratest.MergeEnv(env, map[string]string{"FAKE_STAGE_CORRUPT_PUSH": "api"}),
		"build", corruptArgs...)
	if corrupt.ExitCode == 0 || !strings.Contains(corrupt.Stderr, "does not match Buildx digest") {
		t.Fatalf("expected post-push digest mismatch refusal: exit=%d stderr=%s", corrupt.ExitCode, corrupt.Stderr)
	}

	// Mutual exclusion with --export-directory.
	exports := filepath.Join(tmp, "exports")
	if err := os.MkdirAll(exports, 0o755); err != nil {
		t.Fatalf("mkdir exports: %v", err)
	}
	both := imgPipeInvoke(t, repository, env, "build",
		append(slices.Clone(baseArgs), "--export-directory", infratest.BashPwd(t, exports), "--stage-prefix", stagePrefix)...)
	if both.ExitCode == 0 || !strings.Contains(both.Stderr, "mutually exclusive") {
		t.Fatalf("expected mutual exclusion refusal: exit=%d stderr=%s", both.ExitCode, both.Stderr)
	}

	// Requires refs/heads/main.
	branch := imgPipeInvoke(t, repository, env, "plan",
		append(slices.Clone(baseArgs), "--stage-prefix", stagePrefix, "--git-ref", "refs/heads/feature")...)
	if branch.ExitCode == 0 || !strings.Contains(branch.Stderr, "refs/heads/main") {
		t.Fatalf("expected refs/heads/main refusal: exit=%d stderr=%s", branch.ExitCode, branch.Stderr)
	}
}

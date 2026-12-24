package imagetest_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestHeavyRelativeLayerCacheCAIsSharedByProbeAndStagedSolve(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, _, args := imgPipeRemoteFixture(t, tmp)
	env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	invocation := filepath.Join(tmp, "caller")
	if err := os.MkdirAll(invocation, 0o755); err != nil {
		t.Fatalf("mkdir caller: %v", err)
	}
	ca := filepath.Join(invocation, "CA with spaces.pem")
	infratest.WriteText(t, ca, "synthetic CA")
	env["KEROACK_LAYER_CACHE_CA"] = filepath.Base(ca)
	env["FAKE_CAPTURE_ENV"] = "1"

	callArgs := append(slices.Clone(args), "--target", "api", "--layer-cache", "registry.example.invalid/build-cache/service")
	res := imgPipeInvokeAt(t, imgPipeBuildImagesScript(t), repository, invocation, env, "build", callArgs...)
	if res.ExitCode != 0 {
		t.Fatalf("build failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	probes := infratest.ReadJSON[[]map[string]any](t, curlLog)
	if len(probes) != 1 {
		t.Fatalf("expected 1 curl probe, got %d", len(probes))
	}
	probeArgs := imgPipeRowArgs(probes[0])
	cacertIdx := slices.Index(probeArgs, "--cacert")
	if cacertIdx < 0 || cacertIdx+1 >= len(probeArgs) {
		t.Fatalf("expected --cacert in curl args %v", probeArgs)
	}
	if got := imgPipeResolvePath(t, probeArgs[cacertIdx+1]); got != imgPipeResolvePath(t, ca) {
		t.Fatalf("curl --cacert = %s, want %s", got, imgPipeResolvePath(t, ca))
	}
	solves := imgPipeMetadataBuilds(imgPipeCalls(t, env))
	if len(solves) != 1 {
		t.Fatalf("expected 1 solve, got %d", len(solves))
	}
	sslCert := infratest.PathFromBash(t, solves[0]["ssl_cert_file"].(string), tmp)
	if imgPipeResolvePath(t, sslCert) != imgPipeResolvePath(t, ca) {
		t.Fatalf("solve ssl_cert_file = %s, want %s", sslCert, ca)
	}
}

func TestHeavyUnrecognizedCacheDescriptorRefusesBeforeSolving(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		field   string
		absent  bool
		rawJSON string
	}{
		{name: "mediaType-None", field: "mediaType", absent: true},
		{name: "mediaType-7", field: "mediaType", rawJSON: `7`},
		{name: "mediaType-empty", field: "mediaType", rawJSON: `""`},
		{name: "size-None", field: "size", absent: true},
		{name: "size-12", field: "size", rawJSON: `"12"`},
		{name: "size--1", field: "size", rawJSON: `-1`},
		{name: "size-0.5", field: "size", rawJSON: `0.5`},
		{name: "size-9223372036854775808", field: "size", rawJSON: `9223372036854775808`},
		{name: "size-1.0", field: "size", rawJSON: `1e0`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			rc := imgPipeNewResolvedCache(t, tmp)
			ctrlPath := rc.Env["FAKE_CURL_CONTROL"]
			resp := infratest.ReadJSONMap(t, ctrlPath)
			body := imgPipeUnmarshalJSONMap(t, resp["body"].(string))
			cfg := imgPipeMapAt(t, body, "config")
			if tc.absent {
				delete(cfg, tc.field)
			} else {
				cfg[tc.field] = json.RawMessage(tc.rawJSON)
			}
			wire, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal mutated cache manifest: %v", err)
			}
			resp["body"] = string(wire)
			infratest.WriteJSON(t, ctrlPath, resp)

			callArgs := append(slices.Clone(rc.Args), "--layer-cache", rc.Prefix)
			res := imgPipeInvoke(t, rc.Repository, rc.Env, "build", callArgs...)
			if res.ExitCode == 0 {
				t.Fatalf("expected unrecognized manifest refusal for %s", tc.name)
			}
			if !strings.Contains(res.Stderr, "unrecognized manifest") {
				t.Fatalf("expected 'unrecognized manifest' in stderr, got:\n%s", res.Stderr)
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, rc.Env))) != 0 {
				t.Fatalf("expected no bake solve calls")
			}
			if entries := imgPipeDirEntryNames(t, rc.Exports); len(entries) != 0 {
				t.Fatalf("expected empty exports, got %v", entries)
			}
		})
	}
}

func TestHeavyLayerCacheComparesEffectiveHTTPSPortForAllPublications(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		publicationPort string
		cachePort       string
		collides        bool
	}{
		{name: "default-vs-443", publicationPort: "", cachePort: ":443", collides: true},
		{name: "443-vs-default", publicationPort: ":443", cachePort: "", collides: true},
		{name: "default-vs-8443", publicationPort: "", cachePort: ":8443", collides: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			descPath := filepath.Join(repository, ".keroack", "images.json")
			data := infratest.ReadJSONMap(t, descPath)
			imgPipeMapAt(t, data, "images", "worker")["repository"] = fmt.Sprintf("registry.example.invalid%s/cache/api", tc.publicationPort)
			infratest.WriteJSON(t, descPath, data)
			infratest.GitCommitAll(t, repository, "Declare separate worker publication")

			env, _, args := imgPipeRemoteFixture(t, tmp)
			env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
			})
			callArgs := append(slices.Clone(args), "--target", "api", "--layer-cache", fmt.Sprintf("REGISTRY.example.invalid%s/cache", tc.cachePort))
			res := imgPipeInvoke(t, repository, env, "plan", callArgs...)
			if (res.ExitCode != 0) != tc.collides {
				t.Fatalf("collides=%v exit=%d stderr:\n%s", tc.collides, res.ExitCode, res.Stderr)
			}
			if strings.Contains(res.Stderr, "collides") != tc.collides {
				t.Fatalf("collides=%v stderr:\n%s", tc.collides, res.Stderr)
			}
			if imgPipeExists(curlLog) {
				t.Fatalf("expected no curl calls during plan")
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
				t.Fatalf("expected no solve calls during plan")
			}
		})
	}
}

func TestHeavyRemoteExplicitLayerCacheIsIndependentOfImagePolicy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		thin bool
	}{
		{name: "runner-checkout", thin: false},
		{name: "explicit-artifact", thin: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			script := imgPipeBuildImagesScript(t)
			var decoderOpts []string
			if tc.thin {
				infra := infratest.ThinImageTools(t)
				script = filepath.Join(infra, "tools", "cmd", "images", "build.sh")
				decoderOpts = infratest.CacheDecoderOptions(t, infratest.CacheDecoderArtifact(t))
			}
			repository := imgPipeImageFixture(t, tmp)
			env, exports, args := imgPipeRemoteFixture(t, tmp)
			prefix := "registry.example.invalid/build-cache/org/repo"
			env, curlLog, manifestDigest := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
			})
			env = infratest.JQWindowsStdoutEnv(t, tmp, env)
			callArgs := append(slices.Clone(args),
				"--policy", "local",
				"--publish", "false",
				"--layer-cache", prefix,
			)
			callArgs = append(callArgs, decoderOpts...)
			res := imgPipeInvokeAt(t, script, repository, filepath.Dir(repository), env, "build", callArgs...)
			if runtime.GOOS != "windows" && !imgPipeIsFile(filepath.Join(tmp, "jq text output", "translated")) {
				t.Fatalf("expected jq text output translation marker")
			}
			if res.ExitCode != 0 {
				t.Fatalf("build failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			builds := imgPipeMetadataBuilds(imgPipeCalls(t, env))
			if len(builds) != 2 {
				t.Fatalf("expected 2 solves, got %d", len(builds))
			}
			for i, wantName := range []string{"api", "worker"} {
				a := imgPipeRowArgs(builds[i])
				if a[len(a)-1] != wantName || slices.Contains(a, "--no-cache") {
					t.Fatalf("build[%d] args=%v, want target=%s without --no-cache", i, a, wantName)
				}
			}
			if !imgPipeIsFile(curlLog) {
				t.Fatalf("expected curl log to exist")
			}
			if probes := infratest.ReadJSON[[]map[string]any](t, curlLog); len(probes) != 2 {
				t.Fatalf("expected 2 curl probes, got %d", len(probes))
			}
			receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
			images := imgPipeMapAt(t, receipt, "images")
			for _, row := range builds {
				a := imgPipeRowArgs(row)
				target := a[len(a)-1]
				if !slices.Contains(a, "--progress=plain") {
					t.Fatalf("%s missing --progress=plain", target)
				}
				if row["progress_no_trunc"] != "1" {
					t.Fatalf("%s progress_no_trunc = %v, want 1", target, row["progress_no_trunc"])
				}
				mainHash := imgPipeSHA256Hex(target + ":refs/heads/main")
				expectedTag := fmt.Sprintf("%s/%s:cache-v2-%s", prefix, target, mainHash)
				expectedDigestRef := fmt.Sprintf("%s/%s@%s", prefix, target, manifestDigest)
				targetRecipe := imgPipeMapAt(t, row, "recipe", "target", target)
				wantFrom := []any{map[string]any{"type": "registry", "ref": expectedDigestRef}}
				if !reflect.DeepEqual(targetRecipe["cache-from"], wantFrom) {
					t.Fatalf("%s cache-from = %#v, want %#v", target, targetRecipe["cache-from"], wantFrom)
				}
				wantCacheTo := []any{map[string]any{
					"type":              "registry",
					"ref":               expectedTag,
					"mode":              "max",
					"compression":       "zstd",
					"oci-mediatypes":    "true",
					"force-compression": "true",
				}}
				if !reflect.DeepEqual(targetRecipe["cache-to"], wantCacheTo) {
					t.Fatalf("%s cache-to = %#v, want %#v", target, targetRecipe["cache-to"], wantCacheTo)
				}
				img := imgPipeMapAt(t, images, target)
				if img["published"] != false || img["digest"] != nil || img["reference"] != nil {
					t.Fatalf("%s unexpected publish fields: %v", target, img)
				}
				wantLC := map[string]any{
					"import_ref":       expectedTag,
					"import_digest":    manifestDigest,
					"export_ref":       expectedTag,
					"import_completed": true,
				}
				if !reflect.DeepEqual(img["layer_cache"], wantLC) {
					t.Fatalf("%s layer_cache = %#v, want %#v", target, img["layer_cache"], wantLC)
				}
				if !imgPipeIsFile(filepath.Join(exports, target+".oci.tar")) {
					t.Fatalf("missing exported archive for %s", target)
				}
			}
		})
	}
}

func TestHeavyRemoteExplicitLayerCacheColdMissOmitsCacheFrom(t *testing.T) {
	t.Parallel()
	for _, errCode := range []string{"MANIFEST_UNKNOWN", "NAME_UNKNOWN", "NOT_FOUND"} {
		t.Run(errCode, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env, exports, args := imgPipeRemoteFixture(t, tmp)
			prefix := "registry.example.invalid/build-cache/org/repo"
			body := fmt.Sprintf(`{"errors":[{"code":%q}]}`, errCode)
			env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
				Status:    404,
				Body:      &body,
			})
			env = infratest.JQWindowsStdoutEnv(t, tmp, env)
			callArgs := append(slices.Clone(args),
				"--policy", "local",
				"--publish", "false",
				"--layer-cache", prefix,
			)
			res := imgPipeInvoke(t, repository, env, "build", callArgs...)
			if runtime.GOOS != "windows" && !imgPipeIsFile(filepath.Join(tmp, "jq text output", "translated")) {
				t.Fatalf("expected jq text output translation marker")
			}
			if res.ExitCode != 0 {
				t.Fatalf("cold miss build failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stderr, "layer-cache: cold miss for") {
				t.Fatalf("expected cold miss message in stderr, got:\n%s", res.Stderr)
			}
			if probes := infratest.ReadJSON[[]map[string]any](t, curlLog); len(probes) != 2 {
				t.Fatalf("expected 2 curl probes, got %d", len(probes))
			}
			receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
			images := imgPipeMapAt(t, receipt, "images")
			builds := imgPipeMetadataBuilds(imgPipeCalls(t, env))
			if len(builds) != 2 {
				t.Fatalf("expected 2 solves, got %d", len(builds))
			}
			for _, row := range builds {
				a := imgPipeRowArgs(row)
				target := a[len(a)-1]
				expectedTag := fmt.Sprintf("%s/%s:cache-v2-%s", prefix, target, imgPipeSHA256Hex(target+":refs/heads/main"))
				targetRecipe := imgPipeMapAt(t, row, "recipe", "target", target)
				if _, has := targetRecipe["cache-from"]; has {
					t.Fatalf("%s expected no cache-from on cold miss, got %v", target, targetRecipe["cache-from"])
				}
				wantCacheTo := []any{map[string]any{
					"type":              "registry",
					"ref":               expectedTag,
					"mode":              "max",
					"compression":       "zstd",
					"oci-mediatypes":    "true",
					"force-compression": "true",
				}}
				if !reflect.DeepEqual(targetRecipe["cache-to"], wantCacheTo) {
					t.Fatalf("%s cache-to = %#v, want %#v", target, targetRecipe["cache-to"], wantCacheTo)
				}
				wantLC := map[string]any{
					"import_ref":       expectedTag,
					"import_digest":    nil,
					"export_ref":       expectedTag,
					"import_completed": false,
				}
				if !reflect.DeepEqual(imgPipeMapAt(t, images, target)["layer_cache"], wantLC) {
					t.Fatalf("%s layer_cache = %#v, want %#v", target, imgPipeMapAt(t, images, target)["layer_cache"], wantLC)
				}
				if !imgPipeIsFile(filepath.Join(exports, target+".oci.tar")) {
					t.Fatalf("missing exported archive for %s", target)
				}
			}
		})
	}
}

func TestHeavyRemoteExplicitLayerCacheProbeRefusalStartsNoSolve(t *testing.T) {
	t.Parallel()
	strPtr := func(s string) *string { return &s }
	cases := []struct {
		name string
		opts imgPipeFakeCurlOptions
	}{
		{name: "text-404", opts: imgPipeFakeCurlOptions{Authority: "registry.example.invalid", Status: 404, Body: strPtr("not found")}},
		{name: "http-401", opts: imgPipeFakeCurlOptions{Authority: "registry.example.invalid", Status: 401, Body: strPtr(`{"errors":[{"code":"UNAUTHORIZED"}]}`)}},
		{name: "tls-failure", opts: imgPipeFakeCurlOptions{Authority: "registry.example.invalid", ExitCode: 60, Body: strPtr("")}},
		{name: "partial-response", opts: imgPipeFakeCurlOptions{Authority: "registry.example.invalid", ExitCode: 18}},
		{name: "cred-helper", opts: imgPipeFakeCurlOptions{
			Authority: "registry.example.invalid",
			ConfigData: map[string]any{
				"credHelpers": map[string]any{"registry.example.invalid": "ecr"},
				"auths":       map[string]any{},
			},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			rc := imgPipeNewResolvedCache(t, tmp)
			env, _, _ := imgPipeInstallFakeCurl(t, tmp, rc.Env, tc.opts)
			output := filepath.Join(tmp, "receipt.json")
			callArgs := append(slices.Clone(rc.Args), "--layer-cache", rc.Prefix, "--output", filepath.ToSlash(output))
			res := imgPipeInvoke(t, rc.Repository, env, "build", callArgs...)
			if res.ExitCode == 0 {
				t.Fatalf("%s: expected probe refusal", tc.name)
			}
			if res.Stdout != "" {
				t.Fatalf("%s: expected empty stdout, got %q", tc.name, res.Stdout)
			}
			if imgPipeExists(output) {
				t.Fatalf("%s: receipt should not exist", tc.name)
			}
			if entries := imgPipeDirEntryNames(t, rc.Exports); len(entries) != 0 {
				t.Fatalf("%s: exports should be empty, got %v", tc.name, entries)
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
				t.Fatalf("%s: expected no solve calls", tc.name)
			}
		})
	}
}

func TestHeavyRemoteExplicitLayerCacheD411ImportErrorWithZeroExitRefusesAndWithholdsExports(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	rc := imgPipeNewResolvedCache(t, tmp)
	digestRef := fmt.Sprintf("%s/api@%s", rc.Prefix, rc.Digest)
	rc.Env["FAKE_BAKE_PROGRESS"] = fmt.Sprintf(
		"#4 importing cache manifest from %s\n"+
			"#4 inferred cache manifest type: application/vnd.oci.image.manifest.v1+json done\n"+
			"#4 ERROR: httpReadSeeker: failed open: not found\n"+
			"#8 exporting to oci image format\n#8 DONE 0.1s\n",
		digestRef,
	)
	output := filepath.Join(tmp, "receipt.json")
	callArgs := append(slices.Clone(rc.Args), "--target", "api", "--layer-cache", rc.Prefix, "--output", filepath.ToSlash(output))
	res := imgPipeInvoke(t, rc.Repository, rc.Env, "build", callArgs...)
	if res.ExitCode == 0 {
		t.Fatalf("expected cache-import-error refusal")
	}
	if !strings.Contains(res.Stderr, "Layer cache verification failed for api (cache-import-error).") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	if res.Stdout != "" || imgPipeExists(output) || len(imgPipeDirEntryNames(t, rc.Exports)) != 0 {
		t.Fatalf("expected withheld output and exports")
	}
}

func TestHeavyRemoteExplicitLayerCacheRejectsFaultyProgress(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		template string
	}{
		{name: "truncated-cached", template: "#4 importing cache manifest from __DIGEST_REF__\n#4 CACHED\n"},
		{name: "tag-form-observation", template: "#4 importing cache manifest from __TAG_REF__\n#4 DONE 0.0s\n"},
		{name: "duplicate-import", template: "#4 importing cache manifest from __DIGEST_REF__\n#4 DONE 0.0s\n#5 importing cache manifest from __DIGEST_REF__\n#5 DONE 0.0s\n"},
		{name: "canceled-import", template: "#4 importing cache manifest from __DIGEST_REF__\n#4 CANCELED\n"},
		{name: "sticky-import-error", template: "#4 importing cache manifest from __DIGEST_REF__\n#4 DONE 0.0s\n#4 ERROR: late\n"},
		{name: "unrelated-export-error", template: "#4 importing cache manifest from __DIGEST_REF__\n#4 DONE 0.0s\n#8 ERROR writing layer quota\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			rc := imgPipeNewResolvedCache(t, tmp)
			mainHash := imgPipeSHA256Hex("api:refs/heads/main")
			tagRef := fmt.Sprintf("%s/api:cache-v2-%s", rc.Prefix, mainHash)
			digestRef := fmt.Sprintf("%s/api@%s", rc.Prefix, rc.Digest)
			progress := strings.ReplaceAll(tc.template, "__DIGEST_REF__", digestRef)
			progress = strings.ReplaceAll(progress, "__TAG_REF__", tagRef)
			rc.Env["FAKE_BAKE_PROGRESS"] = progress
			output := filepath.Join(tmp, "receipt.json")
			callArgs := append(slices.Clone(rc.Args), "--target", "api", "--layer-cache", rc.Prefix, "--output", filepath.ToSlash(output))
			res := imgPipeInvoke(t, rc.Repository, rc.Env, "build", callArgs...)
			if res.ExitCode == 0 {
				t.Fatalf("%s: expected faulty progress refusal", tc.name)
			}
			if res.Stdout != "" || imgPipeExists(output) || len(imgPipeDirEntryNames(t, rc.Exports)) != 0 {
				t.Fatalf("%s: expected withheld output and exports", tc.name)
			}
		})
	}
}

func TestHeavyRemoteExplicitLayerCacheExportFailureAfterFirstTargetWithholdsAllArchives(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	rc := imgPipeNewResolvedCache(t, tmp)
	rc.Env["PIPELINE_FAIL_AFTER_ARCHIVE"] = "worker"
	output := filepath.Join(tmp, "receipt.json")
	callArgs := append(slices.Clone(rc.Args), "--layer-cache", rc.Prefix, "--output", filepath.ToSlash(output))
	res := imgPipeInvoke(t, rc.Repository, rc.Env, "build", callArgs...)
	if res.ExitCode != 54 {
		t.Fatalf("exit = %d, want 54\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if res.Stdout != "" || imgPipeExists(output) || len(imgPipeDirEntryNames(t, rc.Exports)) != 0 {
		t.Fatalf("expected withheld output and exports")
	}
}

func TestHeavyExplicitLayerCacheValidatesCLITargetsAndCollisionsBeforeProbe(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, _, args := imgPipeRemoteFixture(t, tmp)
	env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})

	nonMainArgs := append([]string{
		"build",
		"--repository-root", filepath.ToSlash(repository),
		"--git-ref", "refs/heads/feature",
	}, args...)
	nonMainArgs = append(nonMainArgs, "--layer-cache", "registry.example.invalid/build-cache/org/repo")
	nonMain := infratest.TryBash(t, infratest.CmdOptions{Dir: filepath.Dir(repository), Env: env}, imgPipeBuildImagesScript(t), nonMainArgs...)
	if nonMain.ExitCode == 0 || !strings.Contains(nonMain.Stderr, "refs/heads/main") || imgPipeExists(curlLog) {
		t.Fatalf("non-main refusal mismatch: exit=%d stderr=%s", nonMain.ExitCode, nonMain.Stderr)
	}

	preflightDir := filepath.Join(tmp, "preflight")
	if err := os.MkdirAll(preflightDir, 0o755); err != nil {
		t.Fatalf("mkdir preflight: %v", err)
	}
	preflightEnv := imgPipeNerdctlFixture(t, preflightDir, repository)
	preflight := infratest.TryBash(t, infratest.CmdOptions{Dir: filepath.Dir(repository), Env: preflightEnv}, imgPipeBuildImagesScript(t),
		"preflight",
		"--repository-root", filepath.ToSlash(repository),
		"--container-client", "nerdctl",
		"--builder", "fixture-buildkit",
		"--layer-cache", "registry.example.invalid/build-cache/org/repo",
	)
	if preflight.ExitCode == 0 || !strings.Contains(preflight.Stderr, "not supported for preflight") {
		t.Fatalf("preflight refusal mismatch: exit=%d stderr=%s", preflight.ExitCode, preflight.Stderr)
	}

	planArgs := []string{"--container-client", "remote", "--buildx-binary", args[len(args)-1]}
	badPrefixes := []string{
		"https://registry.example.invalid/build-cache/org",
		"user@registry.example.invalid/build-cache/org",
		"registry/build-cache/org",
		"index.docker.io/build-cache/org",
		"docker.io/build-cache/org",
		"docker.io:443/build-cache/org",
		"registry-1.docker.io/build-cache/org",
		"registry.example.invalid/build-cache/org:tag",
		"registry.example.invalid/build-cache/org@sha256:" + strings.Repeat("a", 64),
		"registry.example.invalid/build-cache/../org",
		"registry.example.invalid/build-cache/Org",
		"registry.example.invalid/build-cache/org/",
	}
	for _, badPrefix := range badPrefixes {
		callArgs := append(slices.Clone(planArgs), "--layer-cache", badPrefix)
		bad := imgPipeInvoke(t, repository, env, "plan", callArgs...)
		if bad.ExitCode == 0 || !strings.Contains(bad.Stderr, "Invalid --layer-cache repository prefix.") || imgPipeExists(curlLog) {
			t.Fatalf("bad prefix %q: exit=%d stderr=%s", badPrefix, bad.ExitCode, bad.Stderr)
		}
	}

	for _, collisionPrefix := range []string{"registry.example.invalid/org", "REGISTRY.example.invalid/org"} {
		callArgs := append(slices.Clone(planArgs), "--layer-cache", collisionPrefix)
		colliding := imgPipeInvoke(t, repository, env, "plan", callArgs...)
		if colliding.ExitCode == 0 || !strings.Contains(colliding.Stderr, "collides") {
			t.Fatalf("collision prefix %q: exit=%d stderr=%s", collisionPrefix, colliding.ExitCode, colliding.Stderr)
		}
	}

	upperRepo := filepath.Join(tmp, "upper-repo")
	upperDesc, _ := json.Marshal(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"Api": map[string]any{
				"repository":  "registry.example.invalid/org/api",
				"build_paths": []string{"components/api"},
			},
		},
	})
	upperRecipe, _ := json.Marshal(map[string]any{
		"target": map[string]any{
			"Api": map[string]any{"context": "components/api", "dockerfile": "Dockerfile"},
		},
	})
	infratest.InitGitRepo(t, upperRepo, map[string]string{
		".keroack/images.json":      string(upperDesc),
		"docker-bake.json":          string(upperRecipe),
		"version.txt":               "v1.0.0\n",
		"components/api/Dockerfile": "FROM scratch\n",
	})
	if res := imgPipeInvoke(t, upperRepo, env, "plan", planArgs...); res.ExitCode != 0 {
		t.Fatalf("uppercase target without --layer-cache should succeed: %s", res.Stderr)
	}
	badTargetArgs := append(slices.Clone(planArgs), "--layer-cache", "registry.example.invalid/build-cache/org/repo")
	badTarget := imgPipeInvoke(t, upperRepo, env, "plan", badTargetArgs...)
	if badTarget.ExitCode == 0 || !strings.Contains(badTarget.Stderr, "incompatible with --layer-cache") {
		t.Fatalf("uppercase target with --layer-cache: exit=%d stderr=%s", badTarget.ExitCode, badTarget.Stderr)
	}
}

func TestHeavyExplicitLayerCachePlanIsProbeFreeAndExcludesEnvFromRecipeIdentity(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	baseEnv, _, baseArgs := imgPipeRemoteFixture(t, tmp)
	withCurl := filepath.Join(tmp, "with-curl")
	if err := os.MkdirAll(withCurl, 0o755); err != nil {
		t.Fatalf("mkdir with-curl: %v", err)
	}
	envWithCurl, curlLog, _ := imgPipeInstallFakeCurl(t, withCurl, baseEnv, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	planArgs := []string{"--container-client", "remote", "--buildx-binary", baseArgs[len(baseArgs)-1]}

	noCache := imgPipeInvoke(t, repository, baseEnv, "plan", planArgs...)
	if noCache.ExitCode != 0 {
		t.Fatalf("no_cache plan failed: %s", noCache.Stderr)
	}
	planA := imgPipeInvoke(t, repository, baseEnv, "plan",
		append(slices.Clone(planArgs), "--layer-cache", "registry.example.invalid/build-cache/org/first")...)
	if planA.ExitCode != 0 {
		t.Fatalf("plan_a failed: %s", planA.Stderr)
	}
	plannedOutput := filepath.Join(tmp, "plan.json")
	planBEnv := infratest.MergeEnv(envWithCurl, map[string]string{
		"KEROACK_LAYER_CACHE_CA": filepath.Join(tmp, "ca.crt"),
	})
	planB := imgPipeInvoke(t, repository, planBEnv, "plan",
		append(slices.Clone(planArgs),
			"--layer-cache", "registry.example.invalid/build-cache/org/second",
			"--output", filepath.ToSlash(plannedOutput),
		)...)
	if planB.ExitCode != 0 {
		t.Fatalf("plan_b failed: %s", planB.Stderr)
	}
	if !imgPipeIsFile(plannedOutput) || planB.Stdout != "" || imgPipeExists(curlLog) {
		t.Fatalf("unexpected plan_b output or curl invocation")
	}
	dataNone := imgPipeUnmarshalJSONMap(t, noCache.Stdout)
	dataA := imgPipeUnmarshalJSONMap(t, planA.Stdout)
	dataB := infratest.ReadJSONMap(t, plannedOutput)
	apiNone := imgPipeMapAt(t, dataNone, "images", "api")
	apiA := imgPipeMapAt(t, dataA, "images", "api")
	apiB := imgPipeMapAt(t, dataB, "images", "api")
	if _, has := apiNone["layer_cache"]; has {
		t.Fatalf("expected no layer_cache key without --layer-cache")
	}
	if apiNone["recipe_sha256"] != apiA["recipe_sha256"] || apiA["recipe_sha256"] != apiB["recipe_sha256"] {
		t.Fatalf("recipe_sha256 differed across plans: %v %v %v", apiNone["recipe_sha256"], apiA["recipe_sha256"], apiB["recipe_sha256"])
	}
	mainHash := imgPipeSHA256Hex("api:refs/heads/main")
	wantLC := map[string]any{
		"import_ref":       fmt.Sprintf("registry.example.invalid/build-cache/org/first/api:cache-v2-%s", mainHash),
		"import_digest":    nil,
		"export_ref":       fmt.Sprintf("registry.example.invalid/build-cache/org/first/api:cache-v2-%s", mainHash),
		"import_completed": nil,
	}
	if !reflect.DeepEqual(apiA["layer_cache"], wantLC) {
		t.Fatalf("plan_a layer_cache = %#v, want %#v", apiA["layer_cache"], wantLC)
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

func TestHeavyExplicitLayerCacheRequiresVerifiedDecoderBeforeProbe(t *testing.T) {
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
			env, exports, args := imgPipeRemoteFixture(t, tmp)
			env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
			})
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
				"--layer-cache", "registry.example.invalid/build-cache/service",
			}
			cmdArgs = append(cmdArgs, args...)
			cmdArgs = append(cmdArgs, options...)
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmp, Env: env},
				filepath.Join(infra, "tools", "cmd", "images", "build.sh"), cmdArgs...)
			if artifact == "good" {
				if res.ExitCode != 0 {
					t.Fatalf("good decoder build failed: %s", res.Stderr)
				}
				if probes := infratest.ReadJSON[[]map[string]any](t, curlLog); len(probes) != 2 {
					t.Fatalf("expected 2 curl probes, got %d", len(probes))
				}
				if got := imgPipeDirEntryNames(t, exports); !slices.Equal(got, []string{"api.oci.tar", "worker.oci.tar"}) {
					t.Fatalf("exports = %v", got)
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
			if entries := imgPipeDirEntryNames(t, exports); len(entries) != 0 {
				t.Fatalf("artifact=%s expected empty exports, got %v", artifact, entries)
			}
		})
	}
}

func TestHeavyExplicitLayerCacheChecksNativeTypesBeforeSolving(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"config", "schema"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env, exports, args := imgPipeRemoteFixture(t, tmp)
			env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
			})
			if fault == "config" {
				cfgPath := filepath.Join(env["DOCKER_CONFIG"], "config.json")
				cfg := infratest.ReadJSONMap(t, cfgPath)
				cfg["currentContext"] = 42
				infratest.WriteJSON(t, cfgPath, cfg)
			} else {
				ctrlPath := env["FAKE_CURL_CONTROL"]
				ctrl := infratest.ReadJSONMap(t, ctrlPath)
				origBody := ctrl["body"].(string)
				mutated := strings.Replace(origBody, `"schemaVersion":2`, `"schemaVersion":2.0`, 1)
				if mutated == origBody {
					mutated = strings.Replace(origBody, `"schemaVersion": 2`, `"schemaVersion": 2.0`, 1)
				}
				if mutated == origBody {
					t.Fatalf("failed to mutate schemaVersion in %s", origBody)
				}
				ctrl["body"] = mutated
				infratest.WriteJSON(t, ctrlPath, ctrl)
			}
			receipt := filepath.Join(tmp, "receipt.json")
			callArgs := append([]string{
				"--layer-cache", "registry.example.invalid/cache/project",
				"--output", filepath.ToSlash(receipt),
			}, args...)
			res := imgPipeInvoke(t, repository, env, "build", callArgs...)
			if res.ExitCode == 0 {
				t.Fatalf("fault=%s expected refusal", fault)
			}
			if fault == "config" {
				if !strings.Contains(res.Stderr, "malformed auth") {
					t.Fatalf("expected 'malformed auth', got:\n%s", res.Stderr)
				}
				if imgPipeExists(curlLog) {
					t.Fatalf("expected no curl probes for malformed auth")
				}
			} else {
				if !strings.Contains(res.Stderr, "unrecognized manifest") {
					t.Fatalf("expected 'unrecognized manifest', got:\n%s", res.Stderr)
				}
				if probes := infratest.ReadJSON[[]map[string]any](t, curlLog); len(probes) != 1 {
					t.Fatalf("expected 1 curl probe, got %d", len(probes))
				}
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 || imgPipeExists(receipt) || len(imgPipeDirEntryNames(t, exports)) != 0 {
				t.Fatalf("fault=%s expected no solve, receipt, or exports", fault)
			}
		})
	}
}

func TestHeavyPortableExplicitLayerCacheRefusesConflictingBuildxAuth(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		configScope string
		defaultPath bool
	}{
		{name: "registry-default", configScope: "registry.example.invalid", defaultPath: true},
		{name: "pull-custom", configScope: "registry.example.invalid@pull", defaultPath: false},
		{name: "repo-push-custom", configScope: "registry.example.invalid/build-cache/org/repo/api@push", defaultPath: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
			})
			buildxConfig := filepath.Join(tmp, "builder-selection")
			if tc.defaultPath {
				buildxConfig = filepath.Join(env["DOCKER_CONFIG"], "buildx")
			}
			scopedConfig := filepath.Join(buildxConfig, "config", filepath.FromSlash(tc.configScope), "config.json")
			infratest.WriteText(t, scopedConfig, infratest.ReadText(t, filepath.Join(env["DOCKER_CONFIG"], "config.json")))
			if tc.defaultPath {
				env["BUILDX_CONFIG"] = ""
			} else {
				env["BUILDX_CONFIG"] = buildxConfig
			}
			res := imgPipeInvoke(t, repository, env, "build", "--layer-cache", "registry.example.invalid/build-cache/org/repo")
			if res.ExitCode == 0 {
				t.Fatalf("expected conflicting buildx auth refusal")
			}
			if !strings.Contains(res.Stderr, "Buildx scoped auth") {
				t.Fatalf("expected 'Buildx scoped auth', got:\n%s", res.Stderr)
			}
			if res.Stdout != "" || !imgPipeIsFile(scopedConfig) || imgPipeExists(curlLog) {
				t.Fatalf("unexpected side effects after conflicting buildx auth refusal")
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
				t.Fatalf("expected no bake solve calls")
			}
		})
	}
}

func TestHeavyPortableExplicitLayerCacheKeepsSelectedBuilderAndConfigIdentity(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	env, curlLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	configDir := env["DOCKER_CONFIG"]
	buildxDir := filepath.Join(tmp, "existing-buildx")
	unrelated := filepath.Join(buildxDir, "config", "other.example.invalid", "config.json")
	infratest.WriteText(t, unrelated, "{}")

	logPath := env["PIPELINE_DOCKER_LOG"]
	builderState := strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".builder.json"
	infratest.WriteJSON(t, builderState, map[string]string{
		"name":  "selected",
		"image": imgPipeToolchain(t).Buildkit,
		"owner": "",
	})
	env["DOCKER_CONFIG"] = filepath.Base(configDir)
	env["BUILDX_CONFIG"] = filepath.Base(buildxDir)
	env["DOCKER_AUTH_CONFIG"] = `{"auths":{"ambient":{}}}`
	env["PIPELINE_RECORD_CONFIG"] = "true"

	res := imgPipeInvoke(t, repository, env, "build",
		"--target", "api",
		"--builder", "selected",
		"--layer-cache", "registry.example.invalid/build-cache/org/repo",
	)
	if res.ExitCode != 0 {
		t.Fatalf("build failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	if probes := infratest.ReadJSON[[]map[string]any](t, curlLog); len(probes) != 1 {
		t.Fatalf("expected 1 curl probe, got %d", len(probes))
	}
	rows := imgPipeCalls(t, env)
	for _, row := range rows {
		a := imgPipeRowArgs(row)
		if len(a) >= 2 && a[0] == "buildx" && a[1] == "create" {
			t.Fatalf("expected selected builder to be reused without buildx create")
		}
	}
	solves := imgPipeMetadataBuilds(rows)
	if len(solves) != 1 {
		t.Fatalf("expected 1 solve, got %d", len(solves))
	}
	solve := solves[0]
	sa := imgPipeRowArgs(solve)
	bIdx := slices.Index(sa, "--builder")
	if bIdx < 0 || bIdx+1 >= len(sa) || sa[bIdx+1] != "selected" {
		t.Fatalf("expected --builder selected in %v", sa)
	}
	if solve["docker_config"] != imgPipeResolvePath(t, configDir) {
		t.Fatalf("docker_config = %v, want %s", solve["docker_config"], imgPipeResolvePath(t, configDir))
	}
	if solve["buildx_config"] != imgPipeResolvePath(t, buildxDir) {
		t.Fatalf("buildx_config = %v, want %s", solve["buildx_config"], imgPipeResolvePath(t, buildxDir))
	}
	if solve["docker_auth_override"] != false {
		t.Fatalf("expected DOCKER_AUTH_CONFIG to be stripped from solve")
	}
	if got := infratest.ReadText(t, unrelated); got != "{}" {
		t.Fatalf("unrelated buildx config modified: %q", got)
	}
}

func TestHeavyExplicitLayerCachePolicyIndependenceNativeReuseAndCanaryNonleak(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	prefix := "registry.example.invalid/build-cache/org/repo"

	// 1. Explicit cache overrides registry policy's current/main cache-from/cache-to.
	regDir := filepath.Join(tmp, "reg")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatalf("mkdir reg: %v", err)
	}
	regEnv := imgPipeDockerFixture(t, regDir)
	regEnv, curlLog, manifestDigest := imgPipeInstallFakeCurl(t, regDir, regEnv, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	regEnv["DOCKER_AUTH_CONFIG"] = `{"auths":{"leaked":{}}}`
	regRes := imgPipeInvoke(t, repository, regEnv, "build", "--policy", "registry", "--publish", "true", "--layer-cache", prefix)
	if regRes.ExitCode != 0 {
		t.Fatalf("registry policy explicit cache build failed: %s", regRes.Stderr)
	}
	if probes := infratest.ReadJSON[[]map[string]any](t, curlLog); len(probes) != 2 {
		t.Fatalf("expected 2 curl probes, got %d", len(probes))
	}
	regBuilds := imgPipeMetadataBuilds(imgPipeCalls(t, regEnv))
	apiRegTarget := imgPipeMapAt(t, regBuilds[0], "recipe", "target", "api")
	wantRegFrom := []any{map[string]any{"type": "registry", "ref": fmt.Sprintf("%s/api@%s", prefix, manifestDigest)}}
	if !reflect.DeepEqual(apiRegTarget["cache-from"], wantRegFrom) {
		t.Fatalf("reg cache-from = %#v, want %#v", apiRegTarget["cache-from"], wantRegFrom)
	}
	mainHash := imgPipeSHA256Hex("api:refs/heads/main")
	wantRegTo := []any{map[string]any{
		"type":              "registry",
		"ref":               fmt.Sprintf("%s/api:cache-v2-%s", prefix, mainHash),
		"mode":              "max",
		"compression":       "zstd",
		"oci-mediatypes":    "true",
		"force-compression": "true",
	}}
	if !reflect.DeepEqual(apiRegTarget["cache-to"], wantRegTo) {
		t.Fatalf("reg cache-to = %#v, want %#v", apiRegTarget["cache-to"], wantRegTo)
	}
	if imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, regRes.Stdout), "images", "api")["published"] != true {
		t.Fatalf("expected api published=true")
	}

	// 2. Without --layer-cache, portable registry policy keeps current/main fallback behavior.
	plainRegDir := filepath.Join(tmp, "plain-reg")
	if err := os.MkdirAll(plainRegDir, 0o755); err != nil {
		t.Fatalf("mkdir plain-reg: %v", err)
	}
	plainEnv := infratest.JQWindowsStdoutEnv(t, plainRegDir, imgPipeDockerFixture(t, plainRegDir))
	plainRes := imgPipeInvoke(t, repository, plainEnv, "build", "--policy", "registry", "--publish", "true")
	if plainRes.ExitCode != 0 {
		t.Fatalf("plain registry build failed: %s", plainRes.Stderr)
	}
	plainAPI := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, plainRes.Stdout), "images", "api")
	if plainAPI["reference"] != fmt.Sprintf("registry.example.invalid/org/api@%s", plainAPI["digest"]) {
		t.Fatalf("plain reference = %v", plainAPI["reference"])
	}
	plainBuilds := imgPipeMetadataBuilds(imgPipeCalls(t, plainEnv))
	wantPlainFrom := []any{map[string]any{"type": "registry", "ref": fmt.Sprintf("registry.example.invalid/org/api:cache-v2-%s", mainHash)}}
	if got := imgPipeMapAt(t, plainBuilds[0], "recipe", "target", "api")["cache-from"]; !reflect.DeepEqual(got, wantPlainFrom) {
		t.Fatalf("plain cache-from = %#v, want %#v", got, wantPlainFrom)
	}

	// 3. Reused native images perform no cache probe or Bake solve.
	reuseDir := filepath.Join(tmp, "reuse")
	if err := os.MkdirAll(reuseDir, 0o755); err != nil {
		t.Fatalf("mkdir reuse: %v", err)
	}
	reuseEnv := imgPipeDockerFixture(t, reuseDir)
	reuseEnv, reuseCurlLog, _ := imgPipeInstallFakeCurl(t, reuseDir, reuseEnv, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	reuseEnv["PIPELINE_CACHE_HIT"] = "true"
	reuseRes := imgPipeInvoke(t, repository, reuseEnv, "build",
		"--policy", "local",
		"--layer-cache", prefix,
		"--cache-decoder", filepath.Join(tmp, "unavailable decoder"),
	)
	if reuseRes.ExitCode != 0 {
		t.Fatalf("reused native build failed: %s", reuseRes.Stderr)
	}
	if imgPipeExists(reuseCurlLog) {
		t.Fatalf("reused build should not probe cache")
	}
	if len(imgPipeMetadataBuilds(imgPipeCalls(t, reuseEnv))) != 0 {
		t.Fatalf("reused build should not run bake solve")
	}
	reuseAPI := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, reuseRes.Stdout), "images", "api")
	reuseLC := imgPipeMapAt(t, reuseAPI, "layer_cache")
	if reuseAPI["source"] != "reused" || reuseLC["import_digest"] != nil || reuseLC["import_completed"] != nil {
		t.Fatalf("unexpected reused image receipt: %#v", reuseAPI)
	}

	// 4. Canary non-leak across remote build output, recipe, buildx env, and exports.
	canaryRaw := "cache-robot:fake-canary-secret"
	canaryB64 := base64.StdEncoding.EncodeToString([]byte(canaryRaw))
	remDir := filepath.Join(tmp, "canary-remote")
	if err := os.MkdirAll(remDir, 0o755); err != nil {
		t.Fatalf("mkdir canary-remote: %v", err)
	}
	remEnv, remExports, remArgs := imgPipeRemoteFixture(t, remDir)
	remEnv, remCurlLog, _ := imgPipeInstallFakeCurl(t, remDir, remEnv, imgPipeFakeCurlOptions{
		Authority: "registry.example.invalid",
	})
	ca := filepath.Join(remDir, "ca.crt")
	infratest.WriteText(t, ca, "fake test CA\n")
	relCA, err := filepath.Rel(filepath.Dir(repository), ca)
	if err != nil {
		t.Fatalf("rel ca: %v", err)
	}
	remEnv["DOCKER_AUTH_CONFIG"] = "fake-auth-config"
	remEnv["SSLKEYLOGFILE"] = filepath.Join(remDir, "tls-keys")
	remEnv["KEROACK_LAYER_CACHE_CA"] = filepath.ToSlash(relCA)
	remEnv["FAKE_CAPTURE_ENV"] = "1"
	// Only this synthetic environment reaches the recorder; it contains no live credential.
	remFullArgs := append([]string{
		"build",
		"--repository-root", filepath.ToSlash(repository),
		"--git-ref", "refs/heads/main",
	}, remArgs...)
	remFullArgs = append(remFullArgs, "--layer-cache", prefix)
	remFullArgs = append(remFullArgs, infratest.CacheDecoderOptions(t, "")...)
	remRes := infratest.TryBash(t, infratest.CmdOptions{
		Dir:     filepath.Dir(repository),
		FullEnv: remEnv,
	}, imgPipeBuildImagesScript(t), remFullArgs...)
	if remRes.ExitCode != 0 {
		t.Fatalf("canary remote build failed: %s", remRes.Stderr)
	}
	remRows := imgPipeCalls(t, remEnv)
	remRowsJSON, _ := json.Marshal(remRows)
	for _, secret := range []string{canaryRaw, strings.Split(canaryRaw, ":")[1], canaryB64} {
		if strings.Contains(remRes.Stdout+remRes.Stderr, secret) {
			t.Fatalf("canary secret %q leaked into build output", secret)
		}
		if bytes.Contains(remRowsJSON, []byte(secret)) {
			t.Fatalf("canary secret %q leaked into recorded calls", secret)
		}
		for _, name := range imgPipeDirEntryNames(t, remExports) {
			archiveBytes, err := os.ReadFile(filepath.Join(remExports, name))
			if err != nil {
				t.Fatalf("read archive %s: %v", name, err)
			}
			if bytes.Contains(archiveBytes, []byte(secret)) {
				t.Fatalf("canary secret %q leaked into archive %s", secret, name)
			}
		}
	}
	for _, row := range remRows {
		if row["docker_auth_config_present"] == true {
			t.Fatalf("DOCKER_AUTH_CONFIG leaked to buildx")
		}
		if _, hasRecipe := row["recipe"]; hasRecipe {
			if row["context_has_canary"] != false {
				t.Fatalf("context had canary")
			}
			if syms := imgPipeStringSlice(row["context_symlinks"]); len(syms) != 0 {
				t.Fatalf("unexpected context symlinks: %v", syms)
			}
			if row["run_secret_mount"] != false {
				t.Fatalf("unexpected run secret mount")
			}
			if row["environment"] == nil {
				t.Fatalf("expected captured environment")
			}
			if row["ssl_key_log_present"] != false {
				t.Fatalf("SSLKEYLOGFILE leaked to buildx")
			}
			gotCA := infratest.PathFromBash(t, row["ssl_cert_file"].(string), tmp)
			if imgPipeResolvePath(t, gotCA) != imgPipeResolvePath(t, ca) {
				t.Fatalf("ssl_cert_file = %s, want %s", gotCA, ca)
			}
		}
	}
	for _, rec := range infratest.ReadJSON[[]map[string]any](t, remCurlLog) {
		for _, a := range imgPipeRowArgs(rec) {
			if strings.Contains(a, canaryB64) || strings.Contains(a, canaryRaw) {
				t.Fatalf("canary leaked into curl arg %q", a)
			}
		}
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
			stagePrefix := "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo"
			cachePrefix := "registry.example.invalid:18443/jaaas-build-cache/keroack/demo"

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
			buildArgs := append(slices.Clone(baseArgs), "--stage-prefix", stagePrefix, "--layer-cache", cachePrefix)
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
				if imgPipeMapAt(t, img1, "layer_cache")["import_completed"] != false {
					t.Fatalf("%s expected import_completed=false", name)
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
				lc2 := imgPipeMapAt(t, img2, "layer_cache")
				if img2["source"] != "reused" || lc2["import_digest"] != nil || lc2["import_completed"] != nil {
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
	args = append(args, "--stage-prefix", "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo", "--layers-from", layers)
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
	stagePrefix := "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo"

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

	// Must be disjoint from --layer-cache.
	collide := imgPipeInvoke(t, repository, env, "plan",
		append(slices.Clone(baseArgs), "--layer-cache", stagePrefix, "--stage-prefix", stagePrefix)...)
	if collide.ExitCode == 0 || !strings.Contains(collide.Stderr, "disjoint from --layer-cache") {
		t.Fatalf("expected disjoint refusal: exit=%d stderr=%s", collide.ExitCode, collide.Stderr)
	}

	// Requires refs/heads/main.
	branch := imgPipeInvoke(t, repository, env, "plan",
		append(slices.Clone(baseArgs), "--stage-prefix", stagePrefix, "--git-ref", "refs/heads/feature")...)
	if branch.ExitCode == 0 || !strings.Contains(branch.Stderr, "refs/heads/main") {
		t.Fatalf("expected refs/heads/main refusal: exit=%d stderr=%s", branch.ExitCode, branch.Stderr)
	}
}

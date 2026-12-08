package imagetest_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestHeavyRemoteBuildxPinRequiresASingleVersionString(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		documents string
	}{
		{name: "multiple-documents", documents: "{\"buildx\":\"0.38.\"}\n{\"buildx\":\"1\"}"},
		{name: "non-string", documents: `{"buildx":38}`},
		{name: "trailing-newline", documents: `{"buildx":"0.38.1\n"}`},
		{name: "empty", documents: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			env, _, args := imgPipeRemoteFixture(t, tmp)
			infratest.WriteText(t, filepath.Join(tmp, "toolchain.json"), tc.documents)
			bash := infratest.RequireBash(t)
			runEnv := infratest.MergeEnv(env, map[string]string{
				"IMAGE_CONTAINER_CLIENT": "remote",
				"IMAGE_BUILDX_BINARY":    args[len(args)-1],
			})
			res := infratest.TryCmd(t, infratest.CmdOptions{Dir: tmp, Env: runEnv},
				bash, "-c", `source "$1"; image_backend_frontend_setup "$2"; image_backend_version "$2"`,
				"bash",
				infratest.PosixPath(infratest.RepoPath(t, "tools", "internal", "images", "image-backend.sh")),
				infratest.PosixPath(tmp),
			)
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit code, got 0\nstdout: %s", res.Stdout)
			}
			if !strings.Contains(res.Stderr, "Cannot read pinned Buildx version.") {
				t.Fatalf("expected pinned Buildx version error in stderr, got:\n%s", res.Stderr)
			}
			var gotArgs [][]string
			for _, row := range imgPipeCalls(t, env) {
				gotArgs = append(gotArgs, imgPipeRowArgs(row))
			}
			wantArgs := [][]string{{"version"}}
			if !reflect.DeepEqual(gotArgs, wantArgs) {
				t.Fatalf("calls = %v, want %v", gotArgs, wantArgs)
			}
		})
	}
}

func TestHeavyRemoteBuildExportsOneOCIArchivePerImageAndRecordsItsDaemon(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, exports, args := imgPipeRemoteFixture(t, tmp)
	env = infratest.JQWindowsStdoutEnv(t, tmp, env)
	res := imgPipeInvoke(t, repository, env, "build", args...)
	if runtime.GOOS != "windows" && !imgPipeIsFile(filepath.Join(tmp, "jq text output", "translated")) {
		t.Fatalf("expected jq text output translation marker")
	}
	if res.ExitCode != 0 {
		t.Fatalf("remote build failed (exit %d): %s", res.ExitCode, res.Stderr)
	}
	receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
	for _, name := range []string{"api", "worker"} {
		if !imgPipeIsFile(filepath.Join(exports, name+".oci.tar")) {
			t.Fatalf("missing exported archive %s.oci.tar", name)
		}
	}
	if got := imgPipeDirEntryNames(t, exports); !slices.Equal(got, []string{"api.oci.tar", "worker.oci.tar"}) {
		t.Fatalf("exports entries = %v, want [api.oci.tar worker.oci.tar]", got)
	}
	rows := imgPipeCalls(t, env)
	builds := imgPipeMetadataBuilds(rows)
	type buildSummary struct {
		target  string
		noCache bool
	}
	var gotBuilds []buildSummary
	for _, row := range builds {
		a := imgPipeRowArgs(row)
		gotBuilds = append(gotBuilds, buildSummary{target: a[len(a)-1], noCache: slices.Contains(a, "--no-cache")})
	}
	wantBuilds := []buildSummary{{target: "api", noCache: false}, {target: "worker", noCache: false}}
	if !slices.Equal(gotBuilds, wantBuilds) {
		t.Fatalf("builds = %v, want %v", gotBuilds, wantBuilds)
	}
	images := imgPipeMapAt(t, receipt, "images")
	for _, row := range builds {
		a := imgPipeRowArgs(row)
		name := a[len(a)-1]
		target := imgPipeMapAt(t, row, "recipe", "target", name)
		wantTag := imgPipeMapAt(t, images, name)["build_input"].(string)
		if gotTags := imgPipeStringSlice(target["tags"]); !slices.Equal(gotTags, []string{wantTag}) {
			t.Fatalf("%s tags = %v, want [%s]", name, gotTags, wantTag)
		}
		output, _ := target["output"].([]any)
		if len(output) != 1 {
			t.Fatalf("%s output len = %d, want 1", name, len(output))
		}
		out0 := output[0].(map[string]any)
		staged := infratest.PathFromBash(t, out0["dest"].(string), tmp)
		if mode, ok := row["archive_parent_mode"].(float64); !ok || int(mode) != 0o700 {
			t.Fatalf("%s archive_parent_mode = %v, want 0700", name, row["archive_parent_mode"])
		}
		nonDest := map[string]any{}
		for k, v := range out0 {
			if k != "dest" {
				nonDest[k] = v
			}
		}
		wantNonDest := map[string]any{"type": "oci", "rewrite-timestamp": "true"}
		if !reflect.DeepEqual(nonDest, wantNonDest) {
			t.Fatalf("%s output options = %v, want %v", name, nonDest, wantNonDest)
		}
		if filepath.Base(staged) != name+".oci.tar" {
			t.Fatalf("%s staged name = %s", name, filepath.Base(staged))
		}
		stagedParent := imgPipeResolvePath(t, filepath.Dir(staged))
		if stagedParent == exports {
			t.Fatalf("%s staged parent %s must differ from exports %s", name, stagedParent, exports)
		}
		rel, relErr := filepath.Rel(stagedParent, exports)
		if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("exports %s must not be inside staged parent %s", exports, stagedParent)
		}
		allowed := imgPipePermitted(a)
		if len(allowed) != 1 {
			t.Fatalf("%s --allow flags = %v, want 1", name, allowed)
		}
		perm, dest, ok := strings.Cut(allowed[0], "=")
		if !ok || perm != "fs.write" {
			t.Fatalf("%s unexpected --allow %q", name, allowed[0])
		}
		if gotDest := imgPipeResolvePath(t, infratest.PathFromBash(t, dest, tmp)); gotDest != stagedParent {
			t.Fatalf("%s fs.write dest = %s, want %s", name, gotDest, stagedParent)
		}
	}
	var creates [][]string
	for _, row := range rows {
		a := imgPipeRowArgs(row)
		if len(a) > 0 && a[0] == "create" {
			creates = append(creates, a)
		}
	}
	if len(creates) != 1 {
		t.Fatalf("expected 1 create call, got %d", len(creates))
	}
	create := creates[0]
	driverIdx := slices.Index(create, "--driver")
	if driverIdx < 0 || driverIdx+1 >= len(create) || create[driverIdx+1] != "remote" {
		t.Fatalf("expected --driver remote in %v", create)
	}
	if create[len(create)-1] != "tcp://127.0.0.1:1234" {
		t.Fatalf("create host = %q, want tcp://127.0.0.1:1234", create[len(create)-1])
	}
	forbidden := map[string]bool{"imagetools": true, "load": true, "pull": true, "push": true, "tag": true}
	for _, row := range rows {
		a := imgPipeRowArgs(row)
		if row["client"] != "buildx" || (len(a) > 0 && forbidden[a[0]]) {
			t.Fatalf("forbidden remote call observed: %v", row)
		}
	}
	wantExport := map[string]any{
		"buildkit": "v0.34.2",
		"archives": map[string]any{
			"api": map[string]any{
				"digest": "sha256:" + strings.Repeat("c", 64),
				"sha256": infratest.FileSHA256(t, filepath.Join(exports, "api.oci.tar")),
			},
			"worker": map[string]any{
				"digest": "sha256:" + strings.Repeat("c", 64),
				"sha256": infratest.FileSHA256(t, filepath.Join(exports, "worker.oci.tar")),
			},
		},
	}
	if !reflect.DeepEqual(receipt["export"], wantExport) {
		t.Fatalf("receipt.export = %#v\nwant: %#v", receipt["export"], wantExport)
	}
	for name, rawImg := range images {
		img := rawImg.(map[string]any)
		if img["container_client"] != "remote" {
			t.Fatalf("%s container_client = %v, want remote", name, img["container_client"])
		}
		if img["source"] != "built" || img["published"] != false {
			t.Fatalf("%s source=%v published=%v, want built/false", name, img["source"], img["published"])
		}
		if img["digest"] != nil || img["reference"] != nil {
			t.Fatalf("%s digest=%v reference=%v, want nil/nil", name, img["digest"], img["reference"])
		}
	}
}

func TestHeavyRemoteBuildRejectsDuplicateTargetFlag(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, exports, args := imgPipeRemoteFixture(t, tmp)
	callArgs := append(slices.Clone(args), "--target", "api", "--target", "api")
	res := imgPipeInvoke(t, repository, env, "build", callArgs...)
	if res.ExitCode == 0 {
		t.Fatalf("expected duplicate target refusal, got exit 0")
	}
	if !strings.Contains(res.Stderr, "Duplicate image target") {
		t.Fatalf("expected Duplicate image target in stderr, got:\n%s", res.Stderr)
	}
	if entries := imgPipeDirEntryNames(t, exports); len(entries) != 0 {
		t.Fatalf("expected empty exports dir, got %v", entries)
	}
}

func TestHeavyRemotePlanIsDaemonFreeAndHasItsOwnIdentity(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	bakePath := filepath.Join(repository, "docker-bake.json")
	cfg := infratest.ReadJSONMap(t, bakePath)
	imgPipeMapAt(t, cfg, "target", "api")["contexts"] = map[string]any{"peer": "components/api"}
	infratest.WriteJSON(t, bakePath, cfg)
	infratest.GitCommitAll(t, repository, "Select a named context")

	dockerPlan := imgPipePlan(t, repository, imgPipeDockerFixture(t, tmp))
	env, _, args := imgPipeRemoteFixture(t, tmp)
	res := imgPipeInvoke(t, repository, env, "plan", args...)
	if res.ExitCode != 0 {
		t.Fatalf("remote plan failed: %s", res.Stderr)
	}
	remote := imgPipeUnmarshalJSONMap(t, res.Stdout)
	translated := imgPipeInvoke(t, repository, infratest.JQWindowsStdoutEnv(t, tmp, env), "plan", args...)
	if translated.ExitCode != 0 {
		t.Fatalf("translated remote plan failed: %s", translated.Stderr)
	}
	if !reflect.DeepEqual(imgPipeUnmarshalJSONMap(t, translated.Stdout), remote) {
		t.Fatalf("jq translated plan differed from remote plan")
	}
	for _, row := range imgPipeCalls(t, env) {
		a := imgPipeRowArgs(row)
		if !slices.Equal(a, []string{"version"}) && !slices.Contains(a, "--print") {
			t.Fatalf("unexpected non-plan call during remote plan: %v", a)
		}
	}
	remoteImages := imgPipeMapAt(t, remote, "images")
	dockerImages := imgPipeMapAt(t, dockerPlan, "images")
	wantOutput := []any{map[string]any{"type": "oci", "rewrite-timestamp": "true"}}
	for name, rawImg := range remoteImages {
		img := rawImg.(map[string]any)
		dImg := dockerImages[name].(map[string]any)
		if img["recipe_sha256"] == dImg["recipe_sha256"] {
			t.Fatalf("%s remote recipe_sha256 matched docker recipe_sha256", name)
		}
		if gotOut := imgPipeMapAt(t, img, "recipe")["output"]; !reflect.DeepEqual(gotOut, wantOutput) {
			t.Fatalf("%s recipe.output = %#v, want %#v", name, gotOut, wantOutput)
		}
	}
}

func TestHeavyDualOptInIsExactAndRemoteOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		platforms any
		valid     bool
	}{
		{name: "arm64-amd64", platforms: []string{"linux/arm64", "linux/amd64"}, valid: true},
		{name: "single-amd64", platforms: []string{"linux/amd64"}, valid: false},
		{name: "dup-amd64", platforms: []string{"linux/amd64", "linux/amd64"}, valid: false},
		{name: "windows-arm64", platforms: []string{"linux/amd64", "windows/arm64"}, valid: false},
		{name: "three-platforms", platforms: []string{"linux/amd64", "linux/arm64", "linux/386"}, valid: false},
		{name: "null", platforms: nil, valid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			descPath := filepath.Join(repository, ".keroack", "images.json")
			desc := infratest.ReadJSONMap(t, descPath)
			imgPipeMapAt(t, desc, "images", "api")["platforms"] = tc.platforms
			infratest.WriteJSON(t, descPath, desc)
			infratest.GitCommitAll(t, repository, "declare selected build platforms")

			env, _, args := imgPipeRemoteFixture(t, tmp)
			res := imgPipeInvoke(t, repository, env, "plan", args...)
			if !tc.valid {
				if res.ExitCode == 0 {
					t.Fatalf("expected invalid descriptor failure, got exit 0")
				}
				if !strings.Contains(res.Stderr, "Invalid image descriptor") {
					t.Fatalf("expected Invalid image descriptor in stderr, got:\n%s", res.Stderr)
				}
				if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
					t.Fatalf("expected no docker/buildx calls for invalid descriptor")
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("dual remote plan failed: %s", res.Stderr)
			}
			images := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, res.Stdout), "images")
			api := imgPipeMapAt(t, images, "api")
			wantPlatforms := []string{"linux/amd64", "linux/arm64"}
			if got := imgPipeStringSlice(api["platforms"]); !slices.Equal(got, wantPlatforms) {
				t.Fatalf("api.platforms = %v, want %v", got, wantPlatforms)
			}
			if got := imgPipeStringSlice(imgPipeMapAt(t, api, "recipe")["platforms"]); !slices.Equal(got, wantPlatforms) {
				t.Fatalf("api.recipe.platforms = %v, want %v", got, wantPlatforms)
			}
			worker := imgPipeMapAt(t, images, "worker")
			if worker["platform"] != "linux/amd64" {
				t.Fatalf("worker.platform = %v, want linux/amd64", worker["platform"])
			}
			if _, has := worker["platforms"]; has {
				t.Fatalf("expected worker to omit platforms key, got %v", worker["platforms"])
			}

			local := imgPipeDockerFixture(t, tmp)
			selected := imgPipeInvoke(t, repository, local, "plan", "--target", "worker")
			if selected.ExitCode != 0 {
				t.Fatalf("local plan for worker failed: %s", selected.Stderr)
			}
			selWorker := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, selected.Stdout), "images", "worker")
			if selWorker["platform"] != "linux/amd64" {
				t.Fatalf("local worker.platform = %v, want linux/amd64", selWorker["platform"])
			}
			rejected := imgPipeInvoke(t, repository, local, "plan", "--target", "api")
			if rejected.ExitCode == 0 {
				t.Fatalf("expected local plan for dual api to fail")
			}
			if !strings.Contains(rejected.Stderr, "requires the remote OCI exporter") {
				t.Fatalf("expected remote OCI exporter refusal, got:\n%s", rejected.Stderr)
			}
		})
	}
}

func TestHeavyImageDescriptorRunnerValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		runner any
		valid  bool
	}{
		{name: "default-shape", runner: "ubuntu-24.04-2c-3g", valid: true},
		{name: "large-hardware", runner: "ubuntu-24.04-12c-16g", valid: true},
		{name: "empty", runner: "", valid: false},
		{name: "null", runner: nil, valid: false},
		{name: "non-string", runner: 8, valid: false},
		{name: "regional-small", runner: "keroack-yqb1-ci-small", valid: false},
		{name: "regional-product-large", runner: "keroack-yqb1-jaaas-large", valid: false},
		{name: "small-label", runner: "ubuntu-24.04-small", valid: false},
		{name: "large-label", runner: "ubuntu-24.04-large", valid: false},
		{name: "with-arch", runner: "ubuntu-24.04-2c-3g-amd64", valid: false},
		{name: "leading-zero-cores", runner: "ubuntu-24.04-02c-3g", valid: false},
		{name: "zero-ram", runner: "ubuntu-24.04-2c-0g", valid: false},
		{name: "trailing-newline", runner: "ubuntu-24.04-2c-3g\n", valid: false},
		{name: "unescaped-dot", runner: "ubuntu-24x04-2c-3g", valid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			baseline := imgPipePlan(t, repository, env)
			baselineSHA := imgPipeMapAt(t, imgPipeMapAt(t, baseline, "images"), "api")["recipe_sha256"]

			descPath := filepath.Join(repository, ".keroack", "images.json")
			desc := infratest.ReadJSONMap(t, descPath)
			desc["runner"] = tc.runner
			infratest.WriteJSON(t, descPath, desc)
			infratest.GitCommitAll(t, repository, "set image descriptor runner")

			res := imgPipeInvoke(t, repository, env, "plan")
			if !tc.valid {
				if res.ExitCode == 0 {
					t.Fatalf("expected invalid runner %#v to fail, got exit 0", tc.runner)
				}
				if !strings.Contains(res.Stderr, "Invalid image descriptor") {
					t.Fatalf("stderr = %q, want Invalid image descriptor", res.Stderr)
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("expected valid runner %#v to succeed, stderr:\n%s", tc.runner, res.Stderr)
			}
			gotSHA := imgPipeMapAt(t, imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, res.Stdout), "images"), "api")["recipe_sha256"]
			if gotSHA != baselineSHA {
				t.Fatalf("runner changed recipe_sha256: got %v, want %v", gotSHA, baselineSHA)
			}
		})
	}
}

func TestHeavyAnImageTagsWithItsOwnVersionFileAmongItsBuildPaths(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)

	before := imgPipePlan(t, repository, env)
	beforeImages := imgPipeMapAt(t, before, "images")
	for _, name := range []string{"api", "worker"} {
		got := imgPipeMapAt(t, beforeImages, name, "refs")["version"]
		want := fmt.Sprintf("registry.example.invalid/org/%s:v1.0.0-%s", name, name)
		if got != want {
			t.Fatalf("before %s version ref = %v, want %s", name, got, want)
		}
	}

	descPath := filepath.Join(repository, ".keroack", "images.json")
	desc := infratest.ReadJSONMap(t, descPath)
	imgPipeMapAt(t, desc, "images", "api")["version"] = "components/api/version.txt"
	infratest.WriteJSON(t, descPath, desc)
	infratest.WriteText(t, filepath.Join(repository, "components", "api", "version.txt"), "v2.0.0-rc.1\n")
	infratest.GitCommitAll(t, repository, "version the api image on its own")

	after := imgPipePlan(t, repository, env)
	afterImages := imgPipeMapAt(t, after, "images")
	if got := imgPipeMapAt(t, afterImages, "api", "refs")["version"]; got != "registry.example.invalid/org/api:v2.0.0-rc.1-api" {
		t.Fatalf("after api version ref = %v", got)
	}
	beforeWorkerRefs := imgPipeMapAt(t, beforeImages, "worker", "refs")
	afterWorkerRefs := imgPipeMapAt(t, afterImages, "worker", "refs")
	for key, val := range beforeWorkerRefs {
		if key == "full_commit" {
			continue
		}
		if !reflect.DeepEqual(afterWorkerRefs[key], val) {
			t.Fatalf("worker ref %q changed: got %v, want %v", key, afterWorkerRefs[key], val)
		}
	}

	imgPipeMapAt(t, desc, "images", "api")["version"] = "components/worker/version.txt"
	infratest.WriteJSON(t, descPath, desc)
	infratest.WriteText(t, filepath.Join(repository, "components", "worker", "version.txt"), "v3.0.0\n")
	infratest.GitCommitAll(t, repository, "name a version outside the api image's build paths")
	if err := os.Remove(env["PIPELINE_DOCKER_LOG"]); err != nil {
		t.Fatalf("remove docker log: %v", err)
	}
	refused := imgPipeInvoke(t, repository, env, "plan")
	if refused.ExitCode == 0 {
		t.Fatalf("expected version outside build_paths refusal")
	}
	if !strings.Contains(refused.Stderr, "Invalid image descriptor") {
		t.Fatalf("expected Invalid image descriptor, got:\n%s", refused.Stderr)
	}
	if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
		t.Fatalf("expected no docker calls after descriptor refusal")
	}
}

func TestHeavyImagePlanRefusesNonSemverVersionFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		version string
	}{
		{name: "no-v-prefix", version: "1.0.0\n"},
		{name: "leading-zero-major", version: "v01.0.0\n"},
		{name: "dev-prerelease", version: "v1.0.0-dev.1\n"},
		{name: "leading-zero-rc", version: "v1.0.0-rc.01\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			infratest.WriteText(t, filepath.Join(repository, "version.txt"), tc.version)
			infratest.GitCommitAll(t, repository, "invalid version")
			refused := imgPipeInvoke(t, repository, env, "plan")
			if refused.ExitCode == 0 {
				t.Fatalf("expected non-semver refusal for %q", tc.version)
			}
			if !strings.Contains(refused.Stderr, "Invalid committed version.txt") {
				t.Fatalf("expected Invalid committed version.txt in stderr, got:\n%s", refused.Stderr)
			}
		})
	}
}

func TestHeavyRemoteSettingsAreRefusedBeforeAnyCall(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		reason string
	}{
		{name: "registry policy", reason: imgPipeRemotePolicy},
		{name: "publication", reason: imgPipeRemotePolicy},
		{name: "builder", reason: "The remote client names its daemon with --buildkit-host, not --builder."},
		{name: "nonempty export", reason: imgPipeRemoteExport},
		{name: "missing export", reason: imgPipeRemoteExport},
		{name: "linked export", reason: imgPipeRemoteExport},
		{name: "linked parent", reason: imgPipeRemoteExport},
		{name: "empty address", reason: imgPipeRemoteAddress},
		{name: "http address", reason: imgPipeRemoteAddress},
		{name: "docker address", reason: imgPipeRemoteAlone},
		{name: "docker export", reason: imgPipeRemoteAlone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env, exports, args := imgPipeRemoteFixture(t, tmp)
			replaced := func(flag, val string) []string {
				changed := slices.Clone(args)
				idx := slices.Index(changed, flag)
				changed[idx+1] = val
				return changed
			}
			root := infratest.BashPwd(t, tmp)
			var selected []string
			switch tc.name {
			case "registry policy":
				selected = append(slices.Clone(args), "--policy", "registry")
			case "publication":
				selected = append(slices.Clone(args), "--publish", "true")
			case "builder":
				selected = append(slices.Clone(args), "--builder", "x")
			case "nonempty export":
				infratest.WriteText(t, filepath.Join(exports, "kept"), "")
				selected = args
			case "missing export":
				selected = replaced("--export-directory", root+"/missing")
			case "linked export":
				imgPipeLinkDirectory(t, filepath.Join(tmp, "link"), exports)
				selected = replaced("--export-directory", root+"/link")
			case "linked parent":
				imgPipeLinkDirectory(t, filepath.Join(tmp, "parent link"), tmp)
				selected = replaced("--export-directory", root+"/parent link/"+filepath.Base(exports))
			case "empty address":
				selected = replaced("--buildkit-host", "")
			case "http address":
				selected = replaced("--buildkit-host", "http://x")
			case "docker address":
				selected = []string{"--container-client", "docker", "--buildkit-host", "tcp://h:1"}
			case "docker export":
				selected = []string{"--container-client", "docker", "--export-directory", infratest.BashPwd(t, exports)}
			default:
				t.Fatalf("unexpected case %q", tc.name)
			}
			res := imgPipeInvoke(t, repository, env, "build", selected...)
			if res.ExitCode == 0 {
				t.Fatalf("expected failure for %q", tc.name)
			}
			if !strings.Contains(res.Stderr, "error: "+tc.reason) {
				t.Fatalf("expected %q in stderr, got:\n%s", "error: "+tc.reason, res.Stderr)
			}
			if res.Stdout != "" {
				t.Fatalf("expected empty stdout, got %q", res.Stdout)
			}
			if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
				t.Fatalf("expected no docker/buildx calls")
			}
		})
	}
}

func TestHeavyRemoteArchiveMustHoldTheManifestBuildxReports(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		digests string
	}{
		{name: "another manifest", digests: "sha256:" + strings.Repeat("d", 64)},
		{name: "a second manifest", digests: "sha256:" + strings.Repeat("c", 64) + " sha256:" + strings.Repeat("d", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env, _, args := imgPipeRemoteFixture(t, tmp)
			env["FAKE_ARCHIVE_DIGESTS"] = tc.digests
			output := filepath.Join(tmp, "receipt.json")
			callArgs := append(slices.Clone(args), "--output", filepath.ToSlash(output))
			res := imgPipeInvoke(t, repository, env, "build", callArgs...)
			if res.ExitCode == 0 {
				t.Fatalf("expected manifest mismatch refusal")
			}
			if !strings.Contains(res.Stderr, "Image api archive does not hold the one manifest Buildx reports.") {
				t.Fatalf("unexpected stderr:\n%s", res.Stderr)
			}
			if imgPipeExists(output) {
				t.Fatalf("receipt file %s should not exist", output)
			}
		})
	}
}

func TestHeavyOutputWithMissingParentNeverAttemptsAnAlternateWrite(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"plan", "build"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			attempted := filepath.Join(tmp, "unexpected-writer")
			mktemp := infratest.BashFixtureCommand(t, "mktemp", tmp)
			infratest.WriteStub(t, imgPipePathEntry0(env), "mktemp", fmt.Sprintf(`#!/bin/bash
if [[ "${*: -1}" == /.keroack-receipt.* || "${*: -1}" == //.keroack-receipt.* ]]; then
  touch -- %s
  exit 73
fi
exec %s "$@"
`, infratest.ShellQuote(filepath.ToSlash(attempted)), mktemp))
			res := imgPipeInvoke(t, repository, env, action, "--output", "absent/receipt.json")
			if imgPipeExists(attempted) {
				t.Fatalf("unexpected alternate mktemp write attempted")
			}
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit code for missing parent")
			}
			if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
				t.Fatalf("expected no docker calls for missing output parent")
			}
		})
	}
}

func TestHeavyOutputPreservesLiteralLeafAndResolvesLinkedParent(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"plan", "build"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			ending := "\n"
			if runtime.GOOS == "windows" {
				ending = ""
			}
			physical := filepath.Join(tmp, "receipts !"+ending)
			if err := os.MkdirAll(physical, 0o755); err != nil {
				t.Fatalf("mkdir %q: %v", physical, err)
			}
			link := filepath.Join(tmp, "linked parent")
			imgPipeLinkDirectory(t, link, physical)
			receipt := filepath.Join(physical, "receipt !.json"+ending)
			infratest.WriteFile(t, receipt, []byte("prior receipt"), 0o644)

			res := imgPipeInvoke(t, repository, imgPipeDockerFixture(t, tmp), action, "--output", "linked parent/"+filepath.Base(receipt))
			if res.ExitCode != 0 {
				t.Fatalf("%s failed (exit %d): %s", action, res.ExitCode, res.Stderr)
			}
			data, err := os.ReadFile(receipt)
			if err != nil {
				t.Fatalf("read receipt: %v", err)
			}
			if bytes.Equal(data, []byte("prior receipt")) {
				t.Fatalf("receipt was not replaced")
			}
			doc := imgPipeUnmarshalJSONMap(t, string(data))
			if doc["schema"] != float64(1) {
				t.Fatalf("receipt schema = %v, want 1", doc["schema"])
			}
			if names := imgPipeDirEntryNames(t, physical); !slices.Equal(names, []string{filepath.Base(receipt)}) {
				t.Fatalf("physical dir entries = %v, want [%q]", names, filepath.Base(receipt))
			}
		})
	}
}

func TestHeavySignalAtReceiptRenameKeepsCommittedArchiveAndReplacement(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, exports, args := imgPipeRemoteFixture(t, tmp)
	receipt := filepath.Join(tmp, "receipt.json")
	infratest.WriteFile(t, receipt, []byte("prior receipt"), 0o644)
	output := infratest.BashPwd(t, tmp) + "/" + filepath.Base(receipt)
	imgPipeReceiptMoveFixture(t, imgPipePathEntry0(env), output, false)

	callArgs := append(slices.Clone(args), "--target", "api", "--output", output)
	imgPipeInterruptBash(t, imgPipeBuildImagesScript(t),
		imgPipeImageArguments(t, repository, "build", callArgs...),
		filepath.Dir(repository), env, 0,
		func() {
			matches, _ := filepath.Glob(filepath.Join(tmp, ".keroack-receipt.*"))
			if len(matches) != 0 {
				t.Fatalf("expected no scratch receipts, got %v", matches)
			}
			if doc := infratest.ReadJSONMap(t, receipt); doc["schema"] != float64(1) {
				t.Fatalf("receipt schema during handoff = %v, want 1", doc["schema"])
			}
			if !imgPipeIsFile(filepath.Join(exports, "api.oci.tar")) {
				t.Fatalf("expected api.oci.tar during handoff")
			}
		})
	if doc := infratest.ReadJSONMap(t, receipt); doc["schema"] != float64(1) {
		t.Fatalf("receipt schema after signal = %v, want 1", doc["schema"])
	}
	if !imgPipeIsFile(filepath.Join(exports, "api.oci.tar")) {
		t.Fatalf("expected api.oci.tar after signal")
	}
}

func TestHeavyRemoteDaemonVersionMustBeReadable(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, _, args := imgPipeRemoteFixture(t, tmp)
	env["FAKE_BUILDKIT_VERSION"] = ""
	res := imgPipeInvoke(t, repository, env, "build", args...)
	if res.ExitCode == 0 {
		t.Fatalf("expected failure when BuildKit version is unreadable")
	}
	if !strings.Contains(res.Stderr, "Cannot read the BuildKit version of the remote builder.") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	if len(imgPipeMetadataBuilds(imgPipeCalls(t, env))) != 0 {
		t.Fatalf("expected no bake solve calls when daemon version unreadable")
	}
}

func TestHeavyRemoteReproducibilityChecksBothDualArchivesBeforeHandoff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fault string
	}{
		{name: "reproducible", fault: ""},
		{name: "different index", fault: "different index"},
		{name: "missing layer", fault: "missing layer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			descPath := filepath.Join(repository, ".keroack", "images.json")
			desc := infratest.ReadJSONMap(t, descPath)
			imgPipeMapAt(t, desc, "images", "api")["platforms"] = []string{"linux/amd64", "linux/arm64"}
			infratest.WriteJSON(t, descPath, desc)
			infratest.GitCommitAll(t, repository, "Declare a dual-platform target")

			env, exports, args := imgPipeRemoteFixture(t, tmp)
			env, probeLog, _ := imgPipeInstallFakeCurl(t, tmp, env, imgPipeFakeCurlOptions{
				Authority: "registry.example.invalid",
			})
			original := filepath.Join(tmp, "original.oci.tar")
			digest := imgPipeEstateArchive(t, original, "", nil)
			env["FAKE_OCI_ARCHIVE"] = original
			env["FAKE_IMAGE_DIGEST"] = digest
			if tc.fault != "" {
				rebuilt := filepath.Join(tmp, "rebuilt.oci.tar")
				var rebuiltDigest string
				if tc.fault == "different index" {
					rebuiltDigest = imgPipeEstateArchive(t, rebuilt, "", []byte("different content\n"))
				} else {
					rebuiltDigest = imgPipeEstateArchive(t, rebuilt, tc.fault, nil)
				}
				env["FAKE_REBUILD_ARCHIVE"] = rebuilt
				env["FAKE_REBUILD_DIGEST"] = rebuiltDigest
			}
			output := filepath.Join(tmp, "receipt.json")
			infratest.WriteText(t, output, "prior receipt\n")
			callArgs := append(slices.Clone(args),
				"--target", "api",
				"--layer-cache", "registry.example.invalid/build-cache/org/repo",
				"--verify-reproducibility",
				"--output", infratest.BashPwd(t, tmp)+"/receipt.json",
			)
			res := imgPipeInvoke(t, repository, env, "build", callArgs...)
			if (res.ExitCode == 0) != (tc.fault == "") {
				t.Fatalf("fault=%q exit=%d stderr:\n%s", tc.fault, res.ExitCode, res.Stderr)
			}
			switch tc.fault {
			case "different index":
				if !strings.Contains(res.Stderr, "not reproducible") {
					t.Fatalf("expected 'not reproducible' in stderr, got:\n%s", res.Stderr)
				}
			case "":
			default:
				if !strings.Contains(res.Stderr, "Invalid dual OCI archive") {
					t.Fatalf("expected 'Invalid dual OCI archive' in stderr, got:\n%s", res.Stderr)
				}
			}
			builds := imgPipeMetadataBuilds(imgPipeCalls(t, env))
			if len(builds) != 2 {
				t.Fatalf("expected 2 solves, got %d", len(builds))
			}
			first, second := builds[0], builds[1]
			if slices.Contains(imgPipeRowArgs(first), "--no-cache") {
				t.Fatalf("first solve should not pass --no-cache")
			}
			if !slices.Contains(imgPipeRowArgs(second), "--no-cache") {
				t.Fatalf("second solve should pass --no-cache")
			}
			cached := imgPipeMapAt(t, first, "recipe", "target", "api")
			uncached := imgPipeMapAt(t, second, "recipe", "target", "api")
			if cached["cache-from"] == nil || cached["cache-to"] == nil {
				t.Fatalf("expected cached solve to have cache-from and cache-to")
			}
			delete(cached, "cache-from")
			delete(cached, "cache-to")
			cachedOut := cached["output"].([]any)[0].(map[string]any)
			uncachedOut := uncached["output"].([]any)[0].(map[string]any)
			if cachedOut["dest"] == uncachedOut["dest"] {
				t.Fatalf("expected distinct archive destinations across solves")
			}
			delete(cachedOut, "dest")
			delete(uncachedOut, "dest")
			if !reflect.DeepEqual(cached, uncached) {
				t.Fatalf("cached vs uncached recipe diverged:\ncached: %#v\nuncached: %#v", cached, uncached)
			}
			probes := infratest.ReadJSON[[]map[string]any](t, probeLog)
			if len(probes) != 1 {
				t.Fatalf("expected 1 curl probe, got %d", len(probes))
			}
			if tc.fault != "" {
				if got := infratest.ReadText(t, output); got != "prior receipt\n" {
					t.Fatalf("prior receipt modified on fault: %q", got)
				}
				if entries := imgPipeDirEntryNames(t, exports); len(entries) != 0 {
					t.Fatalf("exports not empty on fault: %v", entries)
				}
			} else {
				if entries := imgPipeDirEntryNames(t, exports); !slices.Equal(entries, []string{"api.oci.tar"}) {
					t.Fatalf("exports = %v, want [api.oci.tar]", entries)
				}
				gotArchive, err := os.ReadFile(filepath.Join(exports, "api.oci.tar"))
				if err != nil {
					t.Fatalf("read exported archive: %v", err)
				}
				wantArchive, err := os.ReadFile(original)
				if err != nil {
					t.Fatalf("read original archive: %v", err)
				}
				if !bytes.Equal(gotArchive, wantArchive) {
					t.Fatalf("exported archive bytes differ from original")
				}
				receipt := infratest.ReadJSONMap(t, output)
				if got := imgPipeMapAt(t, receipt, "export", "archives", "api")["digest"]; got != digest {
					t.Fatalf("receipt archive digest = %v, want %s", got, digest)
				}
			}
		})
	}
}

func TestHeavyChecksumRefusalIsCheckedBeforeAdvancing(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"io", "malformed"} {
		for _, stage := range []string{"manifest", "second-archive"} {
			t.Run(fault+"-"+stage, func(t *testing.T) {
				t.Parallel()
				tmp := t.TempDir()
				rc := imgPipeNewResolvedCache(t, tmp)
				ctrlPath := rc.Env["FAKE_CURL_CONTROL"]
				manifest := infratest.ReadJSONMap(t, ctrlPath)
				manifest["header_digest"] = ""
				infratest.WriteJSON(t, ctrlPath, manifest)

				sample := filepath.Join(tmp, "checksum-input")
				if stage == "manifest" {
					infratest.WriteFile(t, sample, []byte(manifest["body"].(string)), 0o644)
				} else {
					b, err := os.ReadFile(filepath.Join(tmp, "worker-archive-input"))
					if err != nil {
						t.Fatalf("read worker-archive-input: %v", err)
					}
					infratest.WriteFile(t, sample, b, 0o644)
				}
				fired := filepath.Join(tmp, "checksum-fault")
				bash := infratest.RequireBash(t)
				realSHA := strings.TrimSpace(infratest.RunCmd(t, infratest.CmdOptions{Dir: tmp}, bash, "-c", `type -P sha256sum`).Stdout)
				imgPipeWriteStubShim(t, imgPipePathEntry0(rc.Env), "sha256sum", "sha256sum")
				env := infratest.MergeEnv(rc.Env, map[string]string{
					"IMGPIPE_REAL_SHA256SUM": realSHA,
					"IMGPIPE_SHA_SAMPLE":     sample,
					"IMGPIPE_SHA_FIRED":      fired,
					"IMGPIPE_SHA_STAGE":      stage,
					"IMGPIPE_SHA_FAULT":      fault,
				})
				output := filepath.Join(tmp, "receipt.json")
				callArgs := append(slices.Clone(rc.Args), "--layer-cache", rc.Prefix, "--output", filepath.ToSlash(output))
				res := imgPipeInvoke(t, rc.Repository, env, "build", callArgs...)

				var observed []string
				for _, row := range imgPipeMetadataBuilds(imgPipeCalls(t, env)) {
					a := imgPipeRowArgs(row)
					observed = append(observed, a[len(a)-1])
				}
				var wantObserved []string
				if stage != "manifest" {
					wantObserved = []string{"api", "worker"}
				}
				if !slices.Equal(observed, wantObserved) {
					t.Fatalf("observed solves = %v, want %v", observed, wantObserved)
				}
				if res.ExitCode == 0 {
					t.Fatalf("expected checksum refusal failure")
				}
				if !strings.Contains(res.Stderr, "checksum") {
					t.Fatalf("expected 'checksum' in stderr, got:\n%s", res.Stderr)
				}
				if gotFired := infratest.ReadText(t, fired); gotFired != stage {
					t.Fatalf("fired = %q, want %q", gotFired, stage)
				}
				if res.Stdout != "" {
					t.Fatalf("expected empty stdout, got %q", res.Stdout)
				}
				if imgPipeExists(output) {
					t.Fatalf("expected no receipt file")
				}
				if entries := imgPipeDirEntryNames(t, rc.Exports); len(entries) != 0 {
					t.Fatalf("expected empty exports dir, got %v", entries)
				}
			})
		}
	}
}

func TestHeavyRemoteReceiptCannotReplaceASelectedArchive(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env, exports, args := imgPipeRemoteFixture(t, tmp)
	alias := filepath.Join(tmp, "export-alias")
	imgPipeLinkDirectory(t, alias, exports)
	callArgs := append(slices.Clone(args), "--output", filepath.ToSlash(filepath.Join(alias, "api.oci.tar")))
	res := imgPipeInvoke(t, repository, env, "build", callArgs...)
	if res.ExitCode == 0 {
		t.Fatalf("expected overlap refusal, got exit 0")
	}
	if !strings.Contains(res.Stderr, "Output destination overlaps a selected archive") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	if res.Stdout != "" {
		t.Fatalf("expected empty stdout, got %q", res.Stdout)
	}
	if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
		t.Fatalf("expected no bake solves")
	}
	if entries := imgPipeDirEntryNames(t, exports); len(entries) != 0 {
		t.Fatalf("expected empty exports, got %v", entries)
	}
}

func TestHeavyRemoteArchiveExposureRefusalRemovesOnlyAttemptsArchives(t *testing.T) {
	t.Parallel()
	faults := []string{
		"second-move-refused",
		"interrupted-after-first-move",
		"interrupted-cross-filesystem-copy",
		"foreign-archive-destination",
		"directory-archive-destination",
	}
	for _, fault := range faults {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			rc := imgPipeNewResolvedCache(t, tmp)
			move := infratest.BashFixtureCommand(t, "mv", tmp)
			infratest.WriteStub(t, imgPipePathEntry0(rc.Env), "mv", fmt.Sprintf(`#!/bin/bash
set -euo pipefail
source="${@: -2:1}"
destination="${*: -1}"
peer="${destination%%/*}/unrelated.txt"
fault=%s
case "$fault:${source##*/}" in
  directory-archive-destination:worker.oci.tar)
    mkdir -- "$destination"
    printf 'preserve me' > "$peer"
    ;;
  foreign-archive-destination:worker.oci.tar)
    printf 'unrelated archive' > "$destination"
    printf 'preserve me' > "$peer"
    ;;
  second-move-refused:worker.oci.tar)
    printf 'preserve me' > "$peer"
    exit 72
    ;;
  interrupted-after-first-move:api.oci.tar|interrupted-cross-filesystem-copy:api.oci.tar)
    # The export directory models a separate filesystem mount.
    if [[ "$fault" == interrupted-cross-filesystem-copy &&
          "$source" != "${destination%%/*}/"* ]]; then
      printf 'partial cross-filesystem copy' > "$destination"
    else
      %s "$@"
    fi
    printf 'preserve me' > "$peer"
    interrupt_at_handoff
    exit
    ;;
esac
exec %s "$@"
`, infratest.ShellQuote(fault), move, move))

			receipt := filepath.Join(tmp, "receipt.json")
			expectedExit := 143
			switch fault {
			case "foreign-archive-destination", "directory-archive-destination":
				expectedExit = 1
			case "second-move-refused":
				expectedExit = 72
			}
			output := infratest.BashPwd(t, tmp) + "/" + filepath.Base(receipt)
			callArgs := append(slices.Clone(rc.Args), "--layer-cache", rc.Prefix, "--output", output)
			if expectedExit == 143 {
				imgPipeInterruptBash(t, imgPipeBuildImagesScript(t),
					imgPipeImageArguments(t, rc.Repository, "build", callArgs...),
					filepath.Dir(rc.Repository), rc.Env, 143,
					func() {
						staging, _ := filepath.Glob(filepath.Join(rc.Exports, ".keroack-stage.*"))
						if len(staging) != 1 {
							t.Fatalf("expected 1 staging dir, got %v", staging)
						}
						if got := imgPipeDirEntryNames(t, staging[0]); !slices.Equal(got, []string{"worker.oci.tar"}) {
							t.Fatalf("staging entries = %v, want [worker.oci.tar]", got)
						}
						if !imgPipeIsTarArchive(filepath.Join(rc.Exports, "api.oci.tar")) {
							t.Fatalf("expected valid tar archive at api.oci.tar")
						}
						if imgPipeExists(filepath.Join(rc.Exports, "worker.oci.tar")) {
							t.Fatalf("worker.oci.tar should not exist yet")
						}
						if got := infratest.ReadText(t, filepath.Join(rc.Exports, "unrelated.txt")); got != "preserve me" {
							t.Fatalf("unrelated.txt = %q", got)
						}
						if imgPipeExists(receipt) {
							t.Fatalf("receipt should not exist during handoff")
						}
					})
			} else {
				res := imgPipeInvoke(t, rc.Repository, rc.Env, "build", callArgs...)
				if res.ExitCode != expectedExit {
					t.Fatalf("exit = %d, want %d\nstderr:\n%s", res.ExitCode, expectedExit, res.Stderr)
				}
				if res.Stdout != "" {
					t.Fatalf("expected empty stdout, got %q", res.Stdout)
				}
			}
			if imgPipeExists(receipt) {
				t.Fatalf("receipt should not exist after refusal")
			}
			expectedFiles := []string{"unrelated.txt"}
			if fault == "foreign-archive-destination" {
				expectedFiles = append(expectedFiles, "worker.oci.tar")
				workerPath := filepath.Join(rc.Exports, "worker.oci.tar")
				if !imgPipeIsFile(workerPath) || infratest.ReadText(t, workerPath) != "unrelated archive" {
					t.Fatalf("foreign worker.oci.tar was not preserved")
				}
			}
			if fault == "directory-archive-destination" {
				expectedFiles = append(expectedFiles, "worker.oci.tar")
				if got := imgPipeDirEntryNames(t, filepath.Join(rc.Exports, "worker.oci.tar")); len(got) != 0 {
					t.Fatalf("directory worker.oci.tar entries = %v, want empty", got)
				}
			}
			slices.Sort(expectedFiles)
			if got := imgPipeDirEntryNames(t, rc.Exports); !slices.Equal(got, expectedFiles) {
				t.Fatalf("exports = %v, want %v", got, expectedFiles)
			}
			if got := infratest.ReadText(t, filepath.Join(rc.Exports, "unrelated.txt")); got != "preserve me" {
				t.Fatalf("unrelated.txt = %q", got)
			}
		})
	}
}

func TestHeavyRemoteInterruptionRemovesReceiptScratchAndExposedArchives(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"copying-receipt", "after-receipt-rename", "receipt-directory"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			rc := imgPipeNewResolvedCache(t, tmp)
			receipt := filepath.Join(tmp, "receipt.json")
			output := infratest.BashPwd(t, tmp) + "/" + filepath.Base(receipt)
			tools := imgPipePathEntry0(rc.Env)
			if fault == "copying-receipt" {
				infratest.WriteText(t, receipt, "previous receipt")
				cat := infratest.BashFixtureCommand(t, "cat", tmp)
				infratest.WriteStub(t, tools, "cat", fmt.Sprintf(`#!/bin/bash
set -euo pipefail
if [[ "${*: -1}" != */receipt.json ]]; then
  exec %s "$@"
fi
%s "$@"
interrupt_at_handoff
`, cat, cat))
			} else {
				imgPipeReceiptMoveFixture(t, tools, output, fault == "receipt-directory")
			}

			callArgs := append(slices.Clone(rc.Args), "--layer-cache", rc.Prefix, "--output", output)
			if fault == "receipt-directory" {
				res := imgPipeInvoke(t, rc.Repository, rc.Env, "build", callArgs...)
				if res.ExitCode != 1 {
					t.Fatalf("exit = %d, want 1\nstderr:\n%s", res.ExitCode, res.Stderr)
				}
				if res.Stdout != "" {
					t.Fatalf("expected empty stdout, got %q", res.Stdout)
				}
			} else {
				expectedExit := 0
				if fault == "copying-receipt" {
					expectedExit = 143
				}
				imgPipeInterruptBash(t, imgPipeBuildImagesScript(t),
					imgPipeImageArguments(t, rc.Repository, "build", callArgs...),
					filepath.Dir(rc.Repository), rc.Env, expectedExit,
					func() {
						var prepared string
						if fault == "copying-receipt" {
							if got := infratest.ReadText(t, receipt); got != "previous receipt" {
								t.Fatalf("receipt changed prematurely: %q", got)
							}
							matches, _ := filepath.Glob(filepath.Join(tmp, ".keroack-receipt.*"))
							if len(matches) != 1 {
								t.Fatalf("expected 1 scratch receipt, got %v", matches)
							}
							prepared = matches[0]
						} else {
							matches, _ := filepath.Glob(filepath.Join(tmp, ".keroack-receipt.*"))
							if len(matches) != 0 {
								t.Fatalf("expected no scratch receipts, got %v", matches)
							}
							prepared = receipt
						}
						info, err := os.Stat(prepared)
						if err != nil || info.Size() <= 0 {
							t.Fatalf("expected non-empty prepared receipt %s", prepared)
						}
						doc := infratest.ReadJSONMap(t, prepared)
						if doc["schema"] != float64(1) {
							t.Fatalf("prepared schema = %v, want 1", doc["schema"])
						}
						archives := imgPipeMapAt(t, doc, "export", "archives")
						if len(archives) != 2 || archives["api"] == nil || archives["worker"] == nil {
							t.Fatalf("unexpected archives map: %v", archives)
						}
						for _, target := range []string{"api", "worker"} {
							wantSHA := imgPipeMapAt(t, archives, target)["sha256"].(string)
							gotSHA := infratest.FileSHA256(t, filepath.Join(rc.Exports, target+".oci.tar"))
							if gotSHA != wantSHA {
								t.Fatalf("%s archive sha256 = %s, want %s", target, gotSHA, wantSHA)
							}
						}
					})
			}
			if matches, _ := filepath.Glob(filepath.Join(tmp, ".keroack-receipt.*")); len(matches) != 0 {
				t.Fatalf("leftover scratch receipts: %v", matches)
			}
			if fault == "after-receipt-rename" {
				if doc := infratest.ReadJSONMap(t, receipt); doc["schema"] != float64(1) {
					t.Fatalf("final receipt schema = %v, want 1", doc["schema"])
				}
				if got := imgPipeDirEntryNames(t, rc.Exports); !slices.Equal(got, []string{"api.oci.tar", "worker.oci.tar"}) {
					t.Fatalf("final exports = %v", got)
				}
				return
			}
			if got := imgPipeDirEntryNames(t, rc.Exports); len(got) != 0 {
				t.Fatalf("expected empty exports after rollback, got %v", got)
			}
			switch fault {
			case "copying-receipt":
				if got := infratest.ReadText(t, receipt); got != "previous receipt" {
					t.Fatalf("receipt = %q, want previous receipt", got)
				}
			case "receipt-directory":
				entries := imgPipeDirEntryNames(t, receipt)
				if !slices.Equal(entries, []string{"unrelated.txt"}) {
					t.Fatalf("receipt dir entries = %v, want [unrelated.txt]", entries)
				}
				if got := infratest.ReadText(t, filepath.Join(receipt, "unrelated.txt")); got != "preserve me" {
					t.Fatalf("unrelated.txt = %q", got)
				}
			}
		})
	}
}

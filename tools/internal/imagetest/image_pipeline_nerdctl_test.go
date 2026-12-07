package imagetest_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestHeavyNerdctlPlanIsDaemonFreeAndHasDistinctBackendIdentity(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	docker := imgPipePlan(t, repository, imgPipeDockerFixture(t, tmp))
	env := imgPipeNerdctlFixture(t, tmp, repository)

	first := imgPipePlan(t, repository, env)
	firstAPI := imgPipeMapAt(t, first, "images", "api")
	if firstAPI["container_client"] != "nerdctl" {
		t.Fatalf("container_client = %v, want nerdctl", firstAPI["container_client"])
	}
	if firstAPI["recipe_sha256"] == imgPipeMapAt(t, docker, "images", "api")["recipe_sha256"] {
		t.Fatalf("nerdctl recipe_sha256 matched docker recipe_sha256")
	}
	for _, row := range imgPipeCalls(t, env) {
		if row["client"] != "buildx" {
			t.Fatalf("expected only buildx calls during nerdctl plan, got %v", row["client"])
		}
		a := imgPipeRowArgs(row)
		if !slices.Equal(a, []string{"version"}) && !slices.Contains(a, "--print") {
			t.Fatalf("unexpected buildx call during nerdctl plan: %v", a)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(env["IMAGE_BUILDER_STATE_ROOT"], ".keroack-image.*")); len(leftovers) != 0 {
		t.Fatalf("leftover temp dirs in state root: %v", leftovers)
	}
	second := imgPipePlan(t, repository, env)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("nerdctl plan was not deterministic")
	}
}

func TestHeavyNerdctlBuildPreservesContextExportAndPublicationContract(t *testing.T) {
	t.Parallel()
	for _, registry := range []bool{false, true} {
		name := "local"
		if registry {
			name = "registry"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := infratest.JQWindowsStdoutEnv(t, tmp, imgPipeNerdctlFixture(t, tmp, repository))
			args := []string{"--builder", "fixture-buildkit"}
			if registry {
				args = append(args, "--policy", "registry", "--publish", "true")
			}
			res := imgPipeInvoke(t, repository, env, "build", args...)
			if res.ExitCode != 0 {
				t.Fatalf("nerdctl build failed: %s", res.Stderr)
			}
			rows := imgPipeCalls(t, env)
			for _, row := range rows {
				if row["client"] == "docker" {
					t.Fatalf("docker must not be called in nerdctl mode")
				}
			}
			builds := imgPipeMetadataBuilds(rows)
			if len(builds) != 2 {
				t.Fatalf("expected 2 solves, got %d", len(builds))
			}
			for i, wantTarget := range []string{"api", "worker"} {
				a := imgPipeRowArgs(builds[i])
				if a[len(a)-1] != wantTarget || slices.Contains(a, "--no-cache") {
					t.Fatalf("build[%d] args = %v", i, a)
				}
			}
			for _, row := range builds {
				a := imgPipeRowArgs(row)
				targetName := a[len(a)-1]
				target := imgPipeMapAt(t, row, "recipe", "target", targetName)
				out0 := target["output"].([]any)[0].(map[string]any)
				if out0["rewrite-timestamp"] != "true" || out0["type"] != "docker" {
					t.Fatalf("unexpected output spec: %v", out0)
				}
				dest := out0["dest"].(string)
				if !strings.HasPrefix(dest, env["IMAGE_BUILDER_STATE_ROOT"]) {
					t.Fatalf("dest %q does not start with state root %q", dest, env["IMAGE_BUILDER_STATE_ROOT"])
				}
				wantAllow := []string{"fs.write=" + filepath.Dir(dest)}
				if got := imgPipePermitted(a); !slices.Equal(got, wantAllow) {
					t.Fatalf("permitted = %v, want %v", got, wantAllow)
				}
				if imgPipeMapAt(t, target, "args")["SOURCE_DATE_EPOCH"] != "0" {
					t.Fatalf("SOURCE_DATE_EPOCH != 0")
				}
				if got := imgPipeStringSlice(target["platforms"]); !slices.Equal(got, []string{"linux/amd64"}) {
					t.Fatalf("platforms = %v", got)
				}
				if got := imgPipeStringSlice(row["files"]); !slices.Equal(got, []string{"Dockerfile", "payload.txt"}) {
					t.Fatalf("files = %v", got)
				}
				if registry {
					cacheTo := target["cache-to"].([]any)[0].(map[string]any)
					cacheFrom := target["cache-from"].([]any)
					if cacheTo["mode"] != "max" || len(cacheFrom) != 1 {
						t.Fatalf("unexpected registry cache config: to=%v from=%v", cacheTo, cacheFrom)
					}
				} else {
					if _, has := target["cache-from"]; has {
						t.Fatalf("unexpected cache-from in local policy")
					}
					if _, has := target["cache-to"]; has {
						t.Fatalf("unexpected cache-to in local policy")
					}
				}
			}
			createCount := 0
			loadCount := 0
			hasPush := false
			for _, row := range rows {
				a := imgPipeRowArgs(row)
				if len(a) > 0 {
					if a[0] == "create" {
						createCount++
					}
					if a[0] == "prune" || a[0] == "rm" || a[0] == "stop" {
						t.Fatalf("forbidden lifecycle call: %v", a)
					}
				}
				if op := imgPipeRowOp(row); len(op) > 0 {
					if op[0] == "load" {
						loadCount++
					}
					if op[0] == "push" {
						hasPush = true
					}
				}
			}
			if createCount != 1 {
				t.Fatalf("create count = %d, want 1", createCount)
			}
			if loadCount != 2 {
				t.Fatalf("load count = %d, want 2", loadCount)
			}
			if hasPush != registry {
				t.Fatalf("hasPush = %v, want %v", hasPush, registry)
			}
			receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
			for name, rawImg := range imgPipeMapAt(t, receipt, "images") {
				img := rawImg.(map[string]any)
				if img["published"] != registry {
					t.Fatalf("%s published = %v, want %v", name, img["published"], registry)
				}
				if (img["digest"] != nil) != registry {
					t.Fatalf("%s digest = %v, want non-nil=%v", name, img["digest"], registry)
				}
			}
		})
	}
}

func TestHeavyNerdctlRejectsForeignBuilderBeforeMetadataCreation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		field int
		value any
	}{
		{name: "0-moby-buildkit-foreign", field: 0, value: "moby/buildkit:foreign"},
		{name: "1-foreign-owner", field: 1, value: "foreign-owner"},
		{name: "2-false", field: 2, value: false},
		{name: "3-foreign-mount", field: 3, value: map[string]any{"Type": "bind", "RW": true, "Source": "/foreign", "Destination": "/run/buildkit"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeNerdctlFixture(t, tmp, repository)
			metaPath := env["FAKE_BUILDER_METADATA"]
			rawLines := strings.Split(strings.TrimRight(infratest.ReadText(t, metaPath), "\r\n"), "\n")
			entries := make([]any, len(rawLines))
			for i, line := range rawLines {
				if err := json.Unmarshal([]byte(line), &entries[i]); err != nil {
					t.Fatalf("unmarshal metadata line %d: %v", i, err)
				}
			}
			entries[tc.field] = tc.value
			outLines := make([]string, len(entries))
			for i, e := range entries {
				b, _ := json.Marshal(e)
				outLines[i] = string(b)
			}
			infratest.WriteText(t, metaPath, strings.Join(outLines, "\n"))

			res := imgPipeInvoke(t, repository, env, "build", "--builder", "fixture-buildkit")
			if res.ExitCode == 0 {
				t.Fatalf("expected foreign builder rejection")
			}
			if !strings.Contains(res.Stderr, "ownership or socket/cache binding") {
				t.Fatalf("unexpected stderr:\n%s", res.Stderr)
			}
			if res.Stdout != "" {
				t.Fatalf("expected empty stdout, got %q", res.Stdout)
			}
			for _, row := range imgPipeCalls(t, env) {
				a := imgPipeRowArgs(row)
				if (len(a) > 0 && a[0] == "create") || slices.Contains(a, "--metadata-file") {
					t.Fatalf("unexpected create or solve call after foreign builder rejection: %v", a)
				}
			}
		})
	}
}

func TestHeavyNerdctlPreflightOnlyVerifiesExistingResources(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeNerdctlFixture(t, tmp, repository)
	stateRoot := env["IMAGE_BUILDER_STATE_ROOT"]
	listTree := func() []string {
		var rels []string
		_ = filepath.WalkDir(stateRoot, func(p string, _ fs.DirEntry, err error) error {
			if err != nil || p == stateRoot {
				return nil
			}
			rel, _ := filepath.Rel(stateRoot, p)
			rels = append(rels, filepath.ToSlash(rel))
			return nil
		})
		slices.Sort(rels)
		return rels
	}
	before := listTree()
	res := imgPipeInvoke(t, repository, env, "preflight", "--builder", "fixture-buildkit")
	if res.ExitCode != 0 {
		t.Fatalf("nerdctl preflight failed: %s", res.Stderr)
	}
	if after := listTree(); !slices.Equal(after, before) {
		t.Fatalf("preflight modified state root: before=%v after=%v", before, after)
	}
	for _, row := range imgPipeCalls(t, env) {
		a := imgPipeRowArgs(row)
		if len(a) > 0 && (a[0] == "create" || a[0] == "inspect" || a[0] == "bake") {
			t.Fatalf("unexpected preflight call: %v", a)
		}
	}
}

func TestHeavyDockerPreflightIsRejectedWithoutClientCalls(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	res := imgPipeInvoke(t, repository, env, "preflight")
	if res.ExitCode == 0 {
		t.Fatalf("expected docker preflight refusal")
	}
	if !strings.Contains(res.Stderr, "supported only for nerdctl") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
		t.Fatalf("expected no docker calls during refused preflight")
	}
}

func TestHeavyNerdctlFailuresDoNotPublishCompleteReceipts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		failure  string
		expected int
	}{
		{failure: "FAKE_LOAD_FAILURE", expected: 54},
		{failure: "PIPELINE_FAIL_TARGET", expected: 53},
	}
	for _, tc := range cases {
		t.Run(tc.failure, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeNerdctlFixture(t, tmp, repository)
			if tc.failure == "PIPELINE_FAIL_TARGET" {
				env[tc.failure] = "worker"
			} else {
				env[tc.failure] = "true"
			}
			output := filepath.Join(tmp, "receipt.json")
			res := imgPipeInvoke(t, repository, env, "build", "--builder", "fixture-buildkit", "--output", filepath.ToSlash(output))
			if res.ExitCode != tc.expected {
				t.Fatalf("exit = %d, want %d\nstderr:\n%s", res.ExitCode, tc.expected, res.Stderr)
			}
			if imgPipeExists(output) {
				t.Fatalf("receipt should not exist on failure")
			}
			if leftovers, _ := filepath.Glob(filepath.Join(env["IMAGE_BUILDER_STATE_ROOT"], ".keroack-image.*")); len(leftovers) != 0 {
				t.Fatalf("leftover temp dirs: %v", leftovers)
			}
		})
	}
}

func TestHeavyBackendConfigurationRejectedBeforeFrontendOrClientCalls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		key   string
		value string
	}{
		{key: "IMAGE_CONTAINER_CLIENT", value: "podman"},
		{key: "IMAGE_CONTAINERD_NAMESPACE", value: "../foreign"},
		{key: "IMAGE_CONTAINERD_ADDRESS", value: "tcp://host:123"},
		{key: "IMAGE_NERDCTL_SNAPSHOTTER", value: "--other"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"-"+tc.value, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeNerdctlFixture(t, tmp, repository)
			env[tc.key] = tc.value
			res := imgPipeInvoke(t, repository, env, "build", "--builder", "fixture-buildkit")
			if res.ExitCode == 0 {
				t.Fatalf("expected backend config rejection for %s=%s", tc.key, tc.value)
			}
			if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
				t.Fatalf("expected no client calls for invalid %s=%s", tc.key, tc.value)
			}
		})
	}
}

func TestHeavyNerdctlProbeDistinguishesAbsenceFromDamagedOrInaccessibleImages(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		diagnostic string
		missing    bool
	}{
		{
			name:       "absent",
			diagnostic: `time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\nno such image: {image}"`,
			missing:    true,
		},
		{
			name: "missing-content-error-before-fatal",
			diagnostic: `time="2026-09-14T17:00:00Z" level=error msg="failure inspecting image: missing content"` + "\n" +
				`time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\nno such image: {image}"`,
			missing: false,
		},
		{
			name:       "permission-denied",
			diagnostic: `time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\ncontainerd image service failed: permission denied: {image}"`,
			missing:    false,
		},
		{
			name:       "different-image",
			diagnostic: `time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\nno such image: registry.invalid/other:tag"`,
			missing:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeNerdctlFixture(t, tmp, repository)
			reference := "registry.invalid/fixture:tag"
			env["IMAGE"] = reference
			env["MODE"] = "local"
			env["FAKE_INSPECT_FAILURE"] = strings.ReplaceAll(tc.diagnostic, "{image}", reference)
			res := infratest.TryBash(t, infratest.CmdOptions{Dir: repository, Env: env},
				infratest.RepoPath(t, "tools", "internal", "images", "probe-image-availability.sh"))
			wantCode := 1
			wantOut := "status=error\n"
			if tc.missing {
				wantCode = 0
				wantOut = "status=missing\n"
			}
			if res.ExitCode != wantCode {
				t.Fatalf("exit = %d, want %d\nstdout=%q stderr=%q", res.ExitCode, wantCode, res.Stdout, res.Stderr)
			}
			if res.Stdout != wantOut {
				t.Fatalf("stdout = %q, want %q", res.Stdout, wantOut)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(env["IMAGE_BUILDER_STATE_ROOT"], ".keroack-image.*")); len(leftovers) != 0 {
				t.Fatalf("leftover temp dirs: %v", leftovers)
			}
		})
	}
}

func TestHeavyNerdctlMissingMetadataIsNotCreatedDuringPreflight(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeNerdctlFixture(t, tmp, repository)
	metadata := filepath.Join(env["IMAGE_BUILDER_STATE_ROOT"], "nerdctl")
	if err := os.Remove(metadata); err != nil {
		t.Fatalf("rmdir nerdctl metadata: %v", err)
	}
	res := imgPipeInvoke(t, repository, env, "preflight", "--builder", "fixture-buildkit")
	if res.ExitCode == 0 {
		t.Fatalf("expected missing nerdctl metadata refusal")
	}
	if !strings.Contains(res.Stderr, "preprovisioned nerdctl metadata") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	if imgPipeExists(metadata) {
		t.Fatalf("preflight should not create missing nerdctl metadata")
	}
	for _, row := range imgPipeCallsIfExists(t, env) {
		if _, has := row["operation"]; has {
			t.Fatalf("unexpected nerdctl operation when metadata missing: %v", row)
		}
	}
}

func TestHeavyNerdctlSymlinkedStateRootIsRejectedWithoutCalls(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeNerdctlFixture(t, tmp, repository)
	link := filepath.Join(tmp, "state-link")
	imgPipeLinkDirectory(t, link, env["IMAGE_BUILDER_STATE_ROOT"])
	env["IMAGE_BUILDER_STATE_ROOT"] = link
	res := imgPipeInvoke(t, repository, env, "plan")
	if res.ExitCode == 0 {
		t.Fatalf("expected symlinked state root refusal")
	}
	if !strings.Contains(res.Stderr, "symlinks") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
		t.Fatalf("expected no calls when state root is symlinked")
	}
}

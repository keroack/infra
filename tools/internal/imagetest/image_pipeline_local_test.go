package imagetest_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/keroack/infra/internal/infratest"
)

func TestHeavyPlanTracksEachEffectiveRecipeIndependently(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)

	first := imgPipePlan(t, repository, env)
	infratest.WriteText(t, filepath.Join(repository, "README.md"), "Changed docs\n")
	infratest.GitCommitAll(t, repository, "docs")
	docs := imgPipePlan(t, repository, env)
	if first["source_commit"] == docs["source_commit"] {
		t.Fatalf("source_commit did not advance")
	}
	for _, name := range []string{"api", "worker"} {
		if imgPipeMapAt(t, first, "images", name)["recipe_sha256"] != imgPipeMapAt(t, docs, "images", name)["recipe_sha256"] {
			t.Fatalf("%s recipe_sha256 changed on docs edit", name)
		}
	}

	recipePath := filepath.Join(repository, "docker-bake.json")
	recipe := infratest.ReadJSONMap(t, recipePath)
	imgPipeMapAt(t, recipe, "target", "worker", "args")["FLAVOR"] = "changed"
	infratest.WriteJSON(t, recipePath, recipe)
	infratest.GitCommitAll(t, repository, "worker recipe")
	changed := imgPipePlan(t, repository, env)
	if imgPipeMapAt(t, docs, "images", "api")["recipe_sha256"] != imgPipeMapAt(t, changed, "images", "api")["recipe_sha256"] {
		t.Fatalf("api recipe_sha256 changed when only worker recipe changed")
	}
	if imgPipeMapAt(t, docs, "images", "worker")["recipe_sha256"] == imgPipeMapAt(t, changed, "images", "worker")["recipe_sha256"] {
		t.Fatalf("worker recipe_sha256 did not change")
	}
}

func TestHeavyExportedSourceIdentityIsRetainedSeparatelyFromTransport(t *testing.T) {
	t.Parallel()
	for _, registry := range []bool{false, true} {
		for _, client := range []string{"docker", "nerdctl"} {
			name := client + "-local"
			if registry {
				name = client + "-registry"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				tmp := t.TempDir()
				ownerDir := filepath.Join(tmp, "owner")
				if err := os.MkdirAll(ownerDir, 0o755); err != nil {
					t.Fatalf("mkdir owner: %v", err)
				}
				owner := imgPipeImageFixture(t, ownerDir)
				infratest.WriteText(t, filepath.Join(owner, "owner.txt"), "Owning repository only")
				infratest.Git(t, owner, "add", "owner.txt")
				infratest.GitWithEnv(t, owner, map[string]string{
					"GIT_AUTHOR_DATE":    "@1234567890 +0000",
					"GIT_COMMITTER_DATE": "@1234567890 +0000",
				}, "commit", "-qm", "owning source")
				owningCommit := strings.TrimSpace(infratest.Git(t, owner, "rev-parse", "HEAD").Stdout)
				epoch := strings.TrimSpace(infratest.Git(t, owner, "log", "-1", "--format=%ct").Stdout)

				repository := imgPipeImageFixture(t, tmp)
				bakePath := filepath.Join(repository, "docker-bake.json")
				bake := infratest.ReadJSONMap(t, bakePath)
				workerArgs := imgPipeMapAt(t, bake, "target", "worker", "args")
				workerArgs["PROJECT_GIT_OID"] = owningCommit
				workerArgs["SOURCE_DATE_EPOCH"] = epoch
				infratest.WriteJSON(t, bakePath, bake)
				transport := infratest.GitCommitAll(t, repository, "matching source arguments")
				if owningCommit == transport {
					t.Fatalf("owningCommit should differ from transport")
				}
				if epoch == strings.TrimSpace(infratest.Git(t, repository, "log", "-1", "--format=%ct").Stdout) {
					t.Fatalf("epoch should differ from transport commit timestamp")
				}
				if infratest.TryGit(t, repository, "cat-file", "-e", owningCommit).ExitCode == 0 {
					t.Fatalf("transport repo should not contain owning commit")
				}
				if infratest.Git(t, owner, "rev-parse", "HEAD:components").Stdout != infratest.Git(t, repository, "rev-parse", "HEAD:components").Stdout {
					t.Fatalf("components tree mismatch between owner and transport")
				}

				var env map[string]string
				if client == "nerdctl" {
					env = imgPipeNerdctlFixture(t, tmp, repository)
				} else {
					env = imgPipeDockerFixture(t, tmp)
				}
				env["PROJECT_GIT_OID"] = "ambient"
				env["SOURCE_DATE_EPOCH"] = "1"
				identityArgs := []string{"--source-commit", owningCommit, "--source-date-epoch", epoch}
				planned := imgPipeInvoke(t, repository, env, "plan", identityArgs...)
				if planned.ExitCode != 0 {
					t.Fatalf("plan with owning source failed: %s", planned.Stderr)
				}
				expected := imgPipeUnmarshalJSONMap(t, planned.Stdout)
				wantOwning := map[string]any{"commit": owningCommit, "source_date_epoch": epoch}
				if !reflect.DeepEqual(expected["owning_source"], wantOwning) {
					t.Fatalf("owning_source = %#v, want %#v", expected["owning_source"], wantOwning)
				}
				if expected["source_commit"] != transport || expected["git_ref"] != "refs/heads/main" {
					t.Fatalf("unexpected source_commit/git_ref: %v / %v", expected["source_commit"], expected["git_ref"])
				}
				defaultPlan := imgPipePlan(t, repository, env)
				if _, has := defaultPlan["owning_source"]; has {
					t.Fatalf("default plan should not have owning_source")
				}
				for _, targetName := range []string{"api", "worker"} {
					img := imgPipeMapAt(t, expected, "images", targetName)
					defImg := imgPipeMapAt(t, defaultPlan, "images", targetName)
					defArgs := imgPipeMapAt(t, defImg, "recipe", "args")
					wantOID := strings.TrimSpace(infratest.Git(t, repository, "log", "-1", "--format=%h", "--", "components/"+targetName).Stdout)
					if defArgs["PROJECT_GIT_OID"] != wantOID || defArgs["SOURCE_DATE_EPOCH"] != "0" {
						t.Fatalf("default %s args = %v", targetName, defArgs)
					}
					if img["source_tree"] != defImg["source_tree"] {
						t.Fatalf("%s source_tree changed with owning source", targetName)
					}
					imgArgs := imgPipeMapAt(t, img, "recipe", "args")
					if imgArgs["PROJECT_GIT_OID"] != owningCommit || imgArgs["SOURCE_DATE_EPOCH"] != epoch {
						t.Fatalf("%s recipe args = %v", targetName, imgArgs)
					}
					if img["recipe_sha256"] == defImg["recipe_sha256"] {
						t.Fatalf("%s recipe_sha256 did not change with owning source", targetName)
					}
				}

				output := filepath.Join(tmp, "export receipt.json")
				buildArgs := slices.Clone(identityArgs)
				if client == "nerdctl" {
					buildArgs = append(buildArgs, "--builder", "fixture-buildkit")
				}
				buildArgs = append(buildArgs, "--output", filepath.ToSlash(output))
				if registry {
					buildArgs = append(buildArgs, "--policy", "registry", "--publish", "true")
				}
				built := imgPipeInvoke(t, repository, env, "build", buildArgs...)
				if built.ExitCode != 0 {
					t.Fatalf("build failed: %s", built.Stderr)
				}
				receipt := infratest.ReadJSONMap(t, output)
				if !reflect.DeepEqual(receipt["owning_source"], expected["owning_source"]) ||
					receipt["source_commit"] != transport ||
					receipt["git_ref"] != expected["git_ref"] {
					t.Fatalf("receipt identity mismatch: %#v", receipt)
				}
				for _, row := range imgPipeMetadataBuilds(imgPipeCalls(t, env)) {
					a := imgPipeRowArgs(row)
					targetName := a[len(a)-1]
					gotArgs := imgPipeMapAt(t, row, "recipe", "target", targetName)["args"]
					wantArgs := imgPipeMapAt(t, expected, "images", targetName, "recipe")["args"]
					if !reflect.DeepEqual(gotArgs, wantArgs) {
						t.Fatalf("solve %s args = %#v, want %#v", targetName, gotArgs, wantArgs)
					}
				}
				for _, targetName := range []string{"api", "worker"} {
					img := imgPipeMapAt(t, receipt, "images", targetName)
					expImg := imgPipeMapAt(t, expected, "images", targetName)
					if img["recipe_sha256"] != expImg["recipe_sha256"] ||
						img["source_tree"] != expImg["source_tree"] ||
						img["published"] != registry {
						t.Fatalf("receipt %s mismatch: %#v", targetName, img)
					}
				}
			})
		}
	}
}

func TestHeavyExportedRecipeBindsSourceIdentityAndInputs(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"commit", "epoch", "inputs", "transport"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			commit := strings.Repeat("a", 40)
			epoch := "1234567890"
			first := imgPipeInvoke(t, repository, env, "plan", "--source-commit", commit, "--source-date-epoch", epoch)
			if first.ExitCode != 0 {
				t.Fatalf("first plan failed: %s", first.Stderr)
			}
			switch change {
			case "commit":
				commit = strings.Repeat("a", 39) + "b"
			case "epoch":
				epoch = "9999999999"
			default:
				rel := "README.md"
				if change == "inputs" {
					rel = "components/api/payload.txt"
				}
				infratest.WriteText(t, filepath.Join(repository, filepath.FromSlash(rel)), "Changed")
				infratest.GitCommitAll(t, repository, change)
			}
			second := imgPipeInvoke(t, repository, env, "plan", "--source-commit", commit, "--source-date-epoch", epoch)
			if second.ExitCode != 0 {
				t.Fatalf("second plan failed: %s", second.Stderr)
			}
			beforeAPI := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, first.Stdout), "images", "api")
			afterAPI := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, second.Stdout), "images", "api")
			if (beforeAPI["recipe_sha256"] == afterAPI["recipe_sha256"]) != (change == "transport") {
				t.Fatalf("change=%s recipe_sha256 equality mismatch", change)
			}
			if (beforeAPI["source_tree"] == afterAPI["source_tree"]) != (change != "inputs") {
				t.Fatalf("change=%s source_tree equality mismatch", change)
			}
		})
	}
}

func TestHeavyInvalidOwningSourceOperandsFailBeforeFrontendUse(t *testing.T) {
	t.Parallel()
	a40 := strings.Repeat("a", 40)
	cases := []struct {
		name string
		args []string
	}{
		{name: "commit-only", args: []string{"--source-commit", a40}},
		{name: "epoch-only", args: []string{"--source-date-epoch", "1234567890"}},
		{name: "empty-oid", args: []string{"--source-commit", "", "--source-date-epoch", "1234567890"}},
		{name: "short-oid", args: []string{"--source-commit", strings.Repeat("a", 7), "--source-date-epoch", "1234567890"}},
		{name: "nonhex-oid", args: []string{"--source-commit", strings.Repeat("G", 40), "--source-date-epoch", "1234567890"}},
		{name: "zero-oid", args: []string{"--source-commit", strings.Repeat("0", 40), "--source-date-epoch", "1234567890"}},
		{name: "empty-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", ""}},
		{name: "neg-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", "-1"}},
		{name: "float-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", "1.5"}},
		{name: "leading-zero-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", "01"}},
		{name: "sci-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", "1e9"}},
		{name: "overflow-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", "10000000000"}},
		{name: "dup-commit", args: []string{"--source-commit", a40, "--source-commit", strings.Repeat("b", 40), "--source-date-epoch", "1234567890"}},
		{name: "dup-epoch", args: []string{"--source-commit", a40, "--source-date-epoch", "1", "--source-date-epoch", "2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			res := imgPipeInvoke(t, repository, env, "build", tc.args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected failure for %v", tc.args)
			}
			if !strings.Contains(res.Stderr, "owning source") {
				t.Fatalf("expected 'owning source' in stderr, got:\n%s", res.Stderr)
			}
			if res.Stdout != "" || imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
				t.Fatalf("unexpected stdout or docker calls")
			}
		})
	}
}

func TestHeavyOwningSourceOptionsAreDocumentedAndRefusedForPreflight(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	helpRes := infratest.RunBash(t, infratest.CmdOptions{Dir: tmp}, imgPipeBuildImagesScript(t), "--help")
	if !strings.Contains(helpRes.Stdout, "--source-commit FULL_OID --source-date-epoch SECONDS") {
		t.Fatalf("missing owning source docs in --help:\n%s", helpRes.Stdout)
	}
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	res := imgPipeInvoke(t, repository, env, "preflight", "--source-commit", strings.Repeat("a", 40), "--source-date-epoch", "0")
	if res.ExitCode == 0 {
		t.Fatalf("expected preflight refusal with owning source options")
	}
	if !strings.Contains(res.Stderr, "owning source") {
		t.Fatalf("expected 'owning source' in stderr, got:\n%s", res.Stderr)
	}
	if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
		t.Fatalf("expected no docker calls")
	}
}

func TestHeavyExportedIdentityRefusesConflictingBakeArguments(t *testing.T) {
	t.Parallel()
	for _, argument := range []string{"PROJECT_GIT_OID", "SOURCE_DATE_EPOCH"} {
		t.Run(argument, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			recipePath := filepath.Join(repository, "docker-bake.json")
			recipe := infratest.ReadJSONMap(t, recipePath)
			imgPipeMapAt(t, recipe, "target", "api", "args")[argument] = "conflicting"
			infratest.WriteJSON(t, recipePath, recipe)
			infratest.GitCommitAll(t, repository, "conflicting identity")

			env := imgPipeDockerFixture(t, tmp)
			res := imgPipeInvoke(t, repository, env, "build", "--source-commit", strings.Repeat("a", 40), "--source-date-epoch", "0")
			if res.ExitCode == 0 {
				t.Fatalf("expected conflicting bake argument refusal for %s", argument)
			}
			if !strings.Contains(res.Stderr, "owning source conflicts") {
				t.Fatalf("expected 'owning source conflicts' in stderr, got:\n%s", res.Stderr)
			}
			if res.Stdout != "" || len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
				t.Fatalf("unexpected stdout or bake solves")
			}
		})
	}
}

func TestHeavyOutputIsExplicitAndSelectedDirtyInputsFail(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	ambient := filepath.Join(tmp, "github output")
	env["GITHUB_OUTPUT"] = ambient

	expected := imgPipePlan(t, repository, env)
	res := imgPipeInvokeAt(t, imgPipeBuildImagesScript(t), repository, filepath.Join(repository, "components"), env, "plan")
	if res.ExitCode != 0 {
		t.Fatalf("plan from subdir failed: %s", res.Stderr)
	}
	if !reflect.DeepEqual(imgPipeUnmarshalJSONMap(t, res.Stdout), expected) {
		t.Fatalf("plan from subdir differed from expected")
	}
	if imgPipeExists(ambient) {
		t.Fatalf("ambient GITHUB_OUTPUT should not be written")
	}
	routedEnv := infratest.MergeEnv(env, map[string]string{
		"GIT_GLOB_PATHSPECS":              "1",
		"GIT_ICASE_PATHSPECS":             "1",
		"GIT_LITERAL_PATHSPECS":           "1",
		"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
	})
	routed := imgPipeInvoke(t, repository, routedEnv, "plan")
	if routed.ExitCode != 0 {
		t.Fatalf("plan with pathspec env vars failed: %s", routed.Stderr)
	}
	if !reflect.DeepEqual(imgPipeUnmarshalJSONMap(t, routed.Stdout), expected) {
		t.Fatalf("plan with pathspec env vars differed")
	}
	infratest.WriteText(t, filepath.Join(repository, "components", "api", "payload.txt"), "dirty")
	dirty := imgPipeInvoke(t, repository, env, "plan")
	if dirty.ExitCode == 0 {
		t.Fatalf("expected dirty input refusal")
	}
	if !strings.Contains(dirty.Stderr, "dirty") || dirty.Stdout != "" {
		t.Fatalf("unexpected dirty output: stdout=%q stderr=%q", dirty.Stdout, dirty.Stderr)
	}
}

func TestHeavyDescriptorGroupCannotSilentlyBuildADefaultDockerfile(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)

	descPath := filepath.Join(repository, ".keroack", "images.json")
	desc := infratest.ReadJSONMap(t, descPath)
	desc["images"] = map[string]any{
		"combined": map[string]any{
			"repository":  "registry.invalid/combined",
			"build_paths": []string{"Dockerfile"},
		},
	}
	infratest.WriteJSON(t, descPath, desc)

	recipePath := filepath.Join(repository, "docker-bake.json")
	recipe := infratest.ReadJSONMap(t, recipePath)
	recipe["group"] = map[string]any{"combined": map[string]any{"targets": []string{"api", "worker"}}}
	infratest.WriteJSON(t, recipePath, recipe)
	infratest.WriteText(t, filepath.Join(repository, "Dockerfile"), "FROM scratch\n")
	infratest.GitCommitAll(t, repository, "group without a concrete image target")

	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode == 0 {
		t.Fatalf("expected concrete Bake target refusal")
	}
	if !strings.Contains(res.Stderr, "must name a concrete Bake target") || res.Stdout != "" {
		t.Fatalf("unexpected output: stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if imgPipeExists(env["PIPELINE_DOCKER_LOG"]) {
		t.Fatalf("expected no docker calls")
	}
}

func TestHeavyLocalTargetNamesAreValidAndCaseDistinct(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)

	descPath := filepath.Join(repository, ".keroack", "images.json")
	desc := infratest.ReadJSONMap(t, descPath)
	recipePath := filepath.Join(repository, "docker-bake.json")
	recipe := infratest.ReadJSONMap(t, recipePath)
	images := imgPipeMapAt(t, desc, "images")
	targets := imgPipeMapAt(t, recipe, "target")
	for _, name := range []string{"API", "_api"} {
		images[name] = images["api"]
		targets[name] = targets["api"]
	}
	infratest.WriteJSON(t, descPath, desc)
	infratest.WriteJSON(t, recipePath, recipe)
	infratest.GitCommitAll(t, repository, "distinct Bake names")

	res := imgPipePlan(t, repository, env)
	seen := map[string]bool{}
	for _, rawImg := range imgPipeMapAt(t, res, "images") {
		bi := rawImg.(map[string]any)["build_input"].(string)
		repoPart := strings.SplitN(bi, ":", 2)[0]
		idx := strings.LastIndex(repoPart, "/")
		name := repoPart[idx+1:]
		seen[name] = true
		if !strings.HasPrefix(name, "target-") || name != strings.ToLower(name) {
			t.Fatalf("invalid local target name %q", name)
		}
		suffix := strings.TrimPrefix(name, "target-")
		if suffix == "" {
			t.Fatalf("empty suffix in %q", name)
		}
		for _, r := range suffix {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				t.Fatalf("non-alphanumeric char %q in %q", r, name)
			}
		}
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 distinct target names, got %d (%v)", len(seen), seen)
	}
}

func TestHeavyExplicitRootTrustCoversSelectedNestedGitlinks(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)

	leaf := filepath.Join(tmp, "leaf dependency")
	infratest.InitGitRepo(t, leaf, map[string]string{"leaf.txt": "committed leaf\n"})
	dependency := filepath.Join(tmp, "parent dependency")
	infratest.InitGitRepo(t, dependency, map[string]string{"parent.txt": "committed parent\n"})
	infratest.Git(t, dependency, "submodule", "add", "-q", filepath.ToSlash(leaf), "nested")
	infratest.GitCommitAll(t, dependency, "pin nested dependency")
	infratest.Git(t, repository, "submodule", "add", "-q", filepath.ToSlash(dependency), "components/api/vendor")
	infratest.Git(t, repository, "submodule", "update", "--init", "--recursive")
	infratest.GitCommitAll(t, repository, "pin selected dependency")

	expected := imgPipePlan(t, repository, env)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	infratest.WriteStub(t, filepath.Join(tmp, "fake tools"), "git", `#!/bin/bash
set -euo pipefail
if [[ "${*: -2}" == 'rev-parse --show-toplevel' ]]; then
  root="$("$PIPELINE_REAL_GIT" "$@")"
  printf '%s/.\n' "$root"
else
  exec "$PIPELINE_REAL_GIT" "$@"
fi
`)
	actual := imgPipePlan(t, repository, infratest.MergeEnv(env, map[string]string{
		"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
		"PIPELINE_REAL_GIT":               realGit,
	}))
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("plan under different owner diverged:\ngot:  %#v\nwant: %#v", actual, expected)
	}
}

func TestHeavyUnsupportedRecipeCannotStartABuild(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		field string
		value any
	}{
		{name: "output", field: "output", value: []string{"type=registry"}},
		{name: "secret", field: "secret", value: []string{"id=token"}},
		{name: "cache-to", field: "cache-to", value: []string{"type=registry"}},
		{name: "args", field: "args", value: map[string]string{"MUTABLE": "${AMBIENT}"}},
		{name: "context", field: "context", value: "https://example.invalid/source.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			recipePath := filepath.Join(repository, "docker-bake.json")
			recipe := infratest.ReadJSONMap(t, recipePath)
			imgPipeMapAt(t, recipe, "target", "api")[tc.field] = tc.value
			infratest.WriteJSON(t, recipePath, recipe)
			infratest.GitCommitAll(t, repository, "unsupported recipe")

			res := imgPipeInvoke(t, repository, env, "build")
			if res.ExitCode == 0 || res.Stdout != "" {
				t.Fatalf("expected failure for %s: exit=%d stdout=%q", tc.name, res.ExitCode, res.Stdout)
			}
			if len(imgPipeMetadataBuilds(imgPipeCallsIfExists(t, env))) != 0 {
				t.Fatalf("unsupported recipe started a bake solve")
			}
		})
	}
}

func TestHeavyDefaultSourceDateEpochIsZeroWhileGitOIDTracksBuildPaths(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	firstOID := strings.TrimSpace(infratest.Git(t, repository, "log", "-1", "--format=%h").Stdout)
	infratest.WriteText(t, filepath.Join(repository, "components", "worker", "payload.txt"), "worker, changed")
	infratest.Git(t, repository, "add", "-A")
	infratest.GitWithEnv(t, repository, map[string]string{
		"GIT_AUTHOR_DATE":    "@2000000000 +0000",
		"GIT_COMMITTER_DATE": "@2000000000 +0000",
	}, "commit", "-qm", "change the worker")
	secondOID := strings.TrimSpace(infratest.Git(t, repository, "log", "-1", "--format=%h").Stdout)

	env := imgPipeDockerFixture(t, tmp)
	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode != 0 {
		t.Fatalf("build failed: %s", res.Stderr)
	}
	built := map[string]map[string]any{}
	for _, row := range imgPipeMetadataBuilds(imgPipeCalls(t, env)) {
		a := imgPipeRowArgs(row)
		name := a[len(a)-1]
		built[name] = imgPipeMapAt(t, row, "recipe", "target", name, "args")
	}
	for _, name := range []string{"api", "worker"} {
		if built[name]["SOURCE_DATE_EPOCH"] != "0" {
			t.Fatalf("%s SOURCE_DATE_EPOCH = %v, want 0", name, built[name]["SOURCE_DATE_EPOCH"])
		}
	}
	if built["api"]["PROJECT_GIT_OID"] != firstOID || built["worker"]["PROJECT_GIT_OID"] != secondOID {
		t.Fatalf("PROJECT_GIT_OID api=%v (want %s) worker=%v (want %s)",
			built["api"]["PROJECT_GIT_OID"], firstOID, built["worker"]["PROJECT_GIT_OID"], secondOID)
	}
}

func TestHeavyEachMissingImageIsBuiltOnce(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode != 0 {
		t.Fatalf("build failed: %s", res.Stderr)
	}
	builds := imgPipeMetadataBuilds(imgPipeCalls(t, env))
	if len(builds) != 2 {
		t.Fatalf("expected 2 solves, got %d", len(builds))
	}
	for i, wantName := range []string{"api", "worker"} {
		a := imgPipeRowArgs(builds[i])
		if a[len(a)-1] != wantName || slices.Contains(a, "--no-cache") {
			t.Fatalf("build[%d] = %v", i, a)
		}
	}
	receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
	for name, rawImg := range imgPipeMapAt(t, receipt, "images") {
		img := rawImg.(map[string]any)
		if img["source"] != "built" || img["published"] != false || img["digest"] != nil || img["reference"] != nil {
			t.Fatalf("%s unexpected receipt: %#v", name, img)
		}
	}

	oneSolveDir := filepath.Join(tmp, "one-solve")
	if err := os.MkdirAll(oneSolveDir, 0o755); err != nil {
		t.Fatalf("mkdir one-solve: %v", err)
	}
	strictEnv := imgPipeDockerFixture(t, oneSolveDir)
	strictEnv["PIPELINE_REFUSE_SECOND_SOLVE"] = "true"
	strictOut := filepath.Join(tmp, "strict-receipt.json")
	strict := imgPipeInvoke(t, repository, strictEnv, "build", "--output", filepath.ToSlash(strictOut))
	if strict.ExitCode != 0 {
		t.Fatalf("strict single-solve build failed: %s", strict.Stderr)
	}
	if !imgPipeIsFile(strictOut) {
		t.Fatalf("strict receipt missing")
	}
}

func TestHeavyInvalidMetadataDigestIsRefusedWithoutEmittingReceipt(t *testing.T) {
	t.Parallel()
	mustJSON := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(b)
	}
	cases := []struct {
		name string
		text string
	}{
		{name: "absent-file", text: "ABSENT"},
		{name: "empty-file", text: ""},
		{name: "malformed-json", text: "{not-json"},
		{name: "non-object-root", text: "[]"},
		{name: "empty-object", text: "{}"},
		{name: "missing-target", text: mustJSON(map[string]any{"other": map[string]any{"containerimage.digest": "sha256:" + strings.Repeat("a", 64)}})},
		{name: "missing-digest-key", text: mustJSON(map[string]any{"__TARGET__": map[string]any{}})},
		{name: "null-digest", text: mustJSON(map[string]any{"__TARGET__": map[string]any{"containerimage.digest": nil}})},
		{name: "nonstring-digest", text: mustJSON(map[string]any{"__TARGET__": map[string]any{"containerimage.digest": 123}})},
		{name: "uppercase-digest", text: mustJSON(map[string]any{"__TARGET__": map[string]any{"containerimage.digest": "sha256:" + strings.Repeat("A", 64)}})},
		{name: "wrong-algorithm", text: mustJSON(map[string]any{"__TARGET__": map[string]any{"containerimage.digest": "sha512:" + strings.Repeat("a", 64)}})},
		{name: "short-digest", text: mustJSON(map[string]any{"__TARGET__": map[string]any{"containerimage.digest": "sha256:" + strings.Repeat("a", 63)}})},
		{name: "terminal-lf", text: mustJSON(map[string]any{"__TARGET__": map[string]any{"containerimage.digest": "sha256:" + strings.Repeat("a", 64) + "\n"}})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			env["PIPELINE_METADATA_TEXT"] = tc.text
			output := filepath.Join(tmp, "receipt.json")
			res := imgPipeInvoke(t, repository, env, "build", "--output", filepath.ToSlash(output))
			if res.ExitCode == 0 {
				t.Fatalf("expected invalid metadata digest refusal")
			}
			if !strings.Contains(res.Stderr, "did not report a valid containerimage.digest") {
				t.Fatalf("unexpected stderr:\n%s", res.Stderr)
			}
			if res.Stdout != "" || imgPipeExists(output) {
				t.Fatalf("receipt or stdout emitted on invalid metadata digest")
			}
		})
	}
}

func TestHeavyNativeFailureDoesNotEmitCompleteReceipt(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	env["PIPELINE_FAIL_TARGET"] = "worker"
	output := filepath.Join(tmp, "receipt.json")
	res := imgPipeInvoke(t, repository, env, "build", "--output", filepath.ToSlash(output))
	if res.ExitCode != 53 {
		t.Fatalf("exit = %d, want 53\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if res.Stdout != "" || imgPipeExists(output) {
		t.Fatalf("receipt or stdout emitted on native failure")
	}
}

func TestHeavyLocalBuildUsesSeparateCommittedContextsAndLocalOutputs(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	infratest.WriteText(t, filepath.Join(repository, "ambient.txt"), "not selected")

	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode != 0 {
		t.Fatalf("local build failed: %s", res.Stderr)
	}
	receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
	images := imgPipeMapAt(t, receipt, "images")
	if len(images) != 2 || images["api"] == nil || images["worker"] == nil {
		t.Fatalf("unexpected receipt images: %v", images)
	}
	rows := imgPipeCalls(t, env)
	builds := imgPipeMetadataBuilds(rows)
	if len(builds) != 2 {
		t.Fatalf("expected 2 solves, got %d", len(builds))
	}
	for i, wantName := range []string{"api", "worker"} {
		a := imgPipeRowArgs(builds[i])
		if a[len(a)-1] != wantName || slices.Contains(a, "--no-cache") {
			t.Fatalf("build[%d] = %v", i, a)
		}
	}
	wantOut := []any{map[string]any{"type": "docker", "rewrite-timestamp": "true"}}
	for _, row := range builds {
		a := imgPipeRowArgs(row)
		name := a[len(a)-1]
		target := imgPipeMapAt(t, row, "recipe", "target", name)
		if got := imgPipeStringSlice(row["files"]); !slices.Equal(got, []string{"Dockerfile", "payload.txt"}) {
			t.Fatalf("%s files = %v", name, got)
		}
		if row["payload"] != name {
			t.Fatalf("%s payload = %v, want %s", name, row["payload"], name)
		}
		if got := imgPipeStringSlice(target["platforms"]); !slices.Equal(got, []string{"linux/amd64"}) {
			t.Fatalf("%s platforms = %v", name, got)
		}
		tags := imgPipeStringSlice(target["tags"])
		if len(tags) == 0 || !strings.HasPrefix(tags[0], "keroack.invalid/") {
			t.Fatalf("%s tags = %v", name, tags)
		}
		if !reflect.DeepEqual(target["output"], wantOut) {
			t.Fatalf("%s output = %#v, want %#v", name, target["output"], wantOut)
		}
		if imgPipeMapAt(t, target, "args")["SOURCE_DATE_EPOCH"] != "0" {
			t.Fatalf("%s SOURCE_DATE_EPOCH != 0", name)
		}
		if _, has := target["cache-from"]; has {
			t.Fatalf("%s unexpected cache-from", name)
		}
		if _, has := target["cache-to"]; has {
			t.Fatalf("%s unexpected cache-to", name)
		}
		img := imgPipeMapAt(t, images, name)
		if img["published"] != false || img["reference"] != nil {
			t.Fatalf("%s unexpected publish state: %#v", name, img)
		}
	}
	for _, row := range rows {
		a := imgPipeRowArgs(row)
		if len(a) > 0 && (a[0] == "pull" || a[0] == "push") {
			t.Fatalf("unexpected pull/push in local build: %v", a)
		}
	}
}

func TestHeavyPartialPublicationNeverEmitsACompleteReceipt(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	env["PIPELINE_FAIL_TARGET"] = "worker"
	output := filepath.Join(tmp, "receipt.json")
	res := imgPipeInvoke(t, repository, env, "build", "--policy", "registry", "--publish", "true", "--output", filepath.ToSlash(output))
	if res.ExitCode != 53 {
		t.Fatalf("exit = %d, want 53\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if imgPipeExists(output) {
		t.Fatalf("receipt should not exist on partial publication")
	}
	pushed := false
	for _, row := range imgPipeCalls(t, env) {
		if a := imgPipeRowArgs(row); len(a) > 0 && a[0] == "push" {
			pushed = true
		}
	}
	if !pushed {
		t.Fatalf("expected api push before worker failure")
	}
}

func TestHeavyCacheHitDoesNotStartABuilder(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	env["PIPELINE_CACHE_HIT"] = "true"
	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode != 0 {
		t.Fatalf("cache hit build failed: %s", res.Stderr)
	}
	for name, rawImg := range imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, res.Stdout), "images") {
		if rawImg.(map[string]any)["source"] != "reused" {
			t.Fatalf("%s source = %v, want reused", name, rawImg.(map[string]any)["source"])
		}
	}
	rows := imgPipeCalls(t, env)
	for _, row := range rows {
		a := imgPipeRowArgs(row)
		if len(a) >= 2 && a[0] == "buildx" && (a[1] == "create" || a[1] == "inspect") {
			t.Fatalf("builder started on cache hit: %v", a)
		}
	}
	if len(imgPipeMetadataBuilds(rows)) != 0 {
		t.Fatalf("bake solve ran on cache hit")
	}
}

func TestHeavyForeignBuilderIsRejectedBeforeStart(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	env["PIPELINE_FOREIGN_BUILDER"] = "true"
	res := imgPipeInvoke(t, repository, env, "build", "--builder", "foreign")
	if res.ExitCode == 0 {
		t.Fatalf("expected foreign builder refusal")
	}
	if !strings.Contains(res.Stderr, "pinned BuildKit image") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	for _, row := range imgPipeCalls(t, env) {
		if slices.Contains(imgPipeRowArgs(row), "--bootstrap") {
			t.Fatalf("foreign builder was bootstrapped")
		}
	}
	if res.Stdout != "" {
		t.Fatalf("expected empty stdout, got %q", res.Stdout)
	}
}

func TestHeavyEscapingSourceSymlinkCannotReachBuilder(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	if err := os.Symlink(tmp, filepath.Join(repository, "components", "api", "escape")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	infratest.GitCommitAll(t, repository, "escaping source link")
	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode == 0 {
		t.Fatalf("expected escaping symlink refusal")
	}
	if !strings.Contains(res.Stderr, "symlink outside") {
		t.Fatalf("unexpected stderr:\n%s", res.Stderr)
	}
	for _, row := range imgPipeCallsIfExists(t, env) {
		if slices.Contains(imgPipeRowArgs(row), "--bootstrap") {
			t.Fatalf("builder was bootstrapped despite escaping symlink")
		}
	}
}

package imagetest_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestHeavyScopedSiblingPlanHistoryExportAndReuse(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	dependency := filepath.Join(tmp, "sibling")
	first, witnesses := imgPipeScopedImageFixture(t, repository, dependency, false)
	env["PIPELINE_RECORD_SCOPE"] = "true"
	baseline := strings.TrimSpace(infratest.Git(t, repository, "rev-parse", "HEAD").Stdout)

	initial := imgPipeMapAt(t, imgPipePlan(t, repository, env), "images")
	for _, target := range []string{"api", "worker"} {
		wantScoped := []any{map[string]any{
			"gitlink":    imgPipeScopedParent,
			"repository": "acme/sdk",
			"commit":     first,
			"path":       witnesses[target]["path"],
			"tree":       witnesses[target]["tree"],
		}}
		if got := imgPipeMapAt(t, initial, target)["scoped_inputs"]; !reflect.DeepEqual(got, wantScoped) {
			t.Fatalf("%s scoped_inputs = %#v, want %#v", target, got, wantScoped)
		}
	}
	if imgPipeMapAt(t, initial, "api")["source_tree"] == imgPipeMapAt(t, initial, "worker")["source_tree"] {
		t.Fatalf("api and worker source_tree should differ")
	}

	res := imgPipeInvoke(t, repository, env, "build")
	if res.ExitCode != 0 {
		t.Fatalf("scoped build failed: %s", res.Stderr)
	}
	receipt := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, res.Stdout), "images")
	for _, target := range []string{"api", "worker"} {
		img := imgPipeMapAt(t, receipt, target)
		if img["source"] != "built" {
			t.Fatalf("%s source = %v, want built", target, img["source"])
		}
		if !reflect.DeepEqual(img["scoped_inputs"], imgPipeMapAt(t, initial, target)["scoped_inputs"]) {
			t.Fatalf("%s receipt scoped_inputs mismatch", target)
		}
	}
	gotScopedFiles := map[string]any{}
	for _, row := range imgPipeMetadataBuilds(imgPipeCalls(t, env)) {
		a := imgPipeRowArgs(row)
		gotScopedFiles[a[len(a)-1]] = row["scoped_files"]
	}
	wantScopedFiles := map[string]any{
		"api":    map[string]any{imgPipeScopedParent + "/" + imgPipeScopedPackages["api"] + "/.package": "api"},
		"worker": map[string]any{imgPipeScopedParent + "/" + imgPipeScopedPackages["worker"] + "/.package": "worker"},
	}
	if !reflect.DeepEqual(gotScopedFiles, wantScopedFiles) {
		t.Fatalf("scoped_files = %#v, want %#v", gotScopedFiles, wantScopedFiles)
	}

	detached := filepath.Join(tmp, "detached")
	parentPath := filepath.Join(repository, filepath.FromSlash(imgPipeScopedParent))
	if err := os.Rename(parentPath, detached); err != nil {
		t.Fatalf("detach sibling: %v", err)
	}
	if got := imgPipeMapAt(t, imgPipePlan(t, repository, env), "images"); !reflect.DeepEqual(got, initial) {
		t.Fatalf("plan with detached sibling differed from initial")
	}
	env["PIPELINE_CACHE_HIT"] = "true"
	uninit := imgPipeInvoke(t, repository, env, "build")
	if uninit.ExitCode == 0 || !strings.Contains(uninit.Stderr, "uninitialized") || uninit.Stdout != "" {
		t.Fatalf("expected uninitialized refusal: exit=%d stdout=%q stderr=%q", uninit.ExitCode, uninit.Stdout, uninit.Stderr)
	}
	if err := os.Rename(detached, parentPath); err != nil {
		t.Fatalf("reattach sibling: %v", err)
	}
	reused := imgPipeInvoke(t, repository, env, "build")
	if reused.ExitCode != 0 {
		t.Fatalf("reused build failed: %s", reused.Stderr)
	}
	if imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, reused.Stdout), "images", "api")["source"] != "reused" {
		t.Fatalf("expected api source=reused")
	}

	payload := filepath.Join(parentPath, filepath.FromSlash(imgPipeScopedPackages["api"]), ".package")
	infratest.Git(t, parentPath, "update-index", "--assume-unchanged", "--", imgPipeScopedPackages["api"]+"/.package")
	infratest.WriteText(t, payload, "changed")
	dirty := imgPipeInvoke(t, repository, env, "build")
	if dirty.ExitCode == 0 || !strings.Contains(dirty.Stderr, "clean checkout") {
		t.Fatalf("expected clean checkout refusal: exit=%d stderr=%s", dirty.ExitCode, dirty.Stderr)
	}
	infratest.WriteText(t, payload, "api")

	infratest.WriteText(t, filepath.Join(dependency, "excluded"), "changed")
	second := infratest.GitCommitAll(t, dependency, "advance sibling without changing public trees")
	infratest.Git(t, parentPath, "fetch", "--no-tags", infratest.PosixPath(dependency), second)
	infratest.Git(t, parentPath, "checkout", "--quiet", second)
	infratest.Git(t, repository, "add", "--", imgPipeScopedParent)
	infratest.GitWithEnv(t, repository, map[string]string{
		"GIT_COMMITTER_DATE": "1600000000 +0000",
	}, "commit", "-qm", "advance only the gitlink")
	pinUpdate := strings.TrimSpace(infratest.Git(t, repository, "rev-parse", "HEAD").Stdout)

	updated := imgPipeMapAt(t, imgPipePlan(t, repository, env), "images")
	for _, target := range []string{"api", "worker"} {
		img := imgPipeMapAt(t, updated, target)
		si0 := img["scoped_inputs"].([]any)[0].(map[string]any)
		if si0["tree"] != witnesses[target]["tree"] {
			t.Fatalf("%s witness tree changed", target)
		}
		if img["source_tree"] == imgPipeMapAt(t, initial, target)["source_tree"] {
			t.Fatalf("%s source_tree did not change on gitlink advance", target)
		}
		rArgs := imgPipeMapAt(t, img, "recipe", "args")
		if rArgs["PROJECT_GIT_OID"] != pinUpdate[:7] || rArgs["PROJECT_GIT_OID"] == baseline[:7] || rArgs["SOURCE_DATE_EPOCH"] != "0" {
			t.Fatalf("%s unexpected recipe args: %v", target, rArgs)
		}
	}
	infratest.WriteText(t, filepath.Join(repository, "README.md"), "unrelated successor")
	infratest.GitCommitAll(t, repository, "update unrelated document")
	later := imgPipeMapAt(t, imgPipePlan(t, repository, env), "images")
	for _, target := range []string{"api", "worker"} {
		if imgPipeMapAt(t, later, target)["recipe_sha256"] != imgPipeMapAt(t, updated, target)["recipe_sha256"] {
			t.Fatalf("%s recipe_sha256 changed on unrelated doc update", target)
		}
	}
}

func TestHeavyScopedSiblingBuildsUnderDifferentOwnerAndRejectsUnregisteredGitdir(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	dependency := filepath.Join(tmp, "sibling")
	first, witnesses := imgPipeScopedImageFixture(t, repository, dependency, false)
	env["PIPELINE_RECORD_SCOPE"] = "true"
	diffOwner := infratest.MergeEnv(env, map[string]string{
		"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
	})

	built := imgPipeInvoke(t, repository, diffOwner, "build")
	if built.ExitCode != 0 {
		t.Fatalf("different-owner scoped build failed: %s", built.Stderr)
	}
	receipt := imgPipeMapAt(t, imgPipeUnmarshalJSONMap(t, built.Stdout), "images")
	for _, target := range []string{"api", "worker"} {
		img := imgPipeMapAt(t, receipt, target)
		wantScoped := []any{map[string]any{
			"gitlink":    imgPipeScopedParent,
			"repository": "acme/sdk",
			"commit":     first,
			"path":       witnesses[target]["path"],
			"tree":       witnesses[target]["tree"],
		}}
		if img["source"] != "built" || !reflect.DeepEqual(img["scoped_inputs"], wantScoped) {
			t.Fatalf("%s unexpected receipt under different owner: %#v", target, img)
		}
	}
	gotScopedFiles := map[string]any{}
	for _, row := range imgPipeMetadataBuilds(imgPipeCalls(t, diffOwner)) {
		a := imgPipeRowArgs(row)
		gotScopedFiles[a[len(a)-1]] = row["scoped_files"]
	}
	wantScopedFiles := map[string]any{
		"api":    map[string]any{imgPipeScopedParent + "/" + imgPipeScopedPackages["api"] + "/.package": "api"},
		"worker": map[string]any{imgPipeScopedParent + "/" + imgPipeScopedPackages["worker"] + "/.package": "worker"},
	}
	if !reflect.DeepEqual(gotScopedFiles, wantScopedFiles) {
		t.Fatalf("scoped_files = %#v, want %#v", gotScopedFiles, wantScopedFiles)
	}

	outside := filepath.Join(tmp, "outside")
	infratest.InitGitRepo(t, outside, map[string]string{"README.md": "unregistered\n"})
	gitPointer := filepath.Join(repository, filepath.FromSlash(imgPipeScopedParent), ".git")
	origPointer := infratest.ReadText(t, gitPointer)
	infratest.WriteText(t, gitPointer, fmt.Sprintf("gitdir: %s\n", infratest.PosixPath(filepath.Join(outside, ".git"))))
	rejected := imgPipeInvoke(t, repository, diffOwner, "build")
	infratest.WriteText(t, gitPointer, origPointer)
	if rejected.ExitCode == 0 ||
		!strings.Contains(rejected.Stderr, "Expected the registered Git directory") ||
		strings.Contains(rejected.Stderr, "dubious ownership") ||
		rejected.Stdout != "" {
		t.Fatalf("unexpected unregistered gitdir result: exit=%d stdout=%q stderr=%q", rejected.ExitCode, rejected.Stdout, rejected.Stderr)
	}

	// Symlinking an ancestor under .git/modules/ outside the common Git directory must fail
	// before invocation-scoped safe.directory trust is granted, even if the relocated store
	// points core.worktree back to the sibling checkout.
	modulesAncestor := filepath.Join(repository, ".git", "modules", "acme")
	relocatedAncestor := filepath.Join(tmp, "outside-modules-acme")
	if err := os.Rename(modulesAncestor, relocatedAncestor); err != nil {
		t.Fatalf("relocate modules ancestor: %v", err)
	}
	imgPipeLinkDirectory(t, modulesAncestor, relocatedAncestor)
	sdkConfig := filepath.Join(relocatedAncestor, "sdk", "config")
	origSDKConfig := infratest.ReadText(t, sdkConfig)
	infratest.Git(t, repository, "config", "--file", infratest.PosixPath(sdkConfig),
		"core.worktree", infratest.PosixPath(filepath.Join(repository, filepath.FromSlash(imgPipeScopedParent))))
	symlinked := imgPipeInvoke(t, repository, diffOwner, "build")
	infratest.WriteText(t, sdkConfig, origSDKConfig)
	_ = os.Remove(modulesAncestor)
	_ = os.Rename(relocatedAncestor, modulesAncestor)
	if symlinked.ExitCode == 0 ||
		!strings.Contains(symlinked.Stderr, "Expected the registered Git directory") ||
		strings.Contains(symlinked.Stderr, "dubious ownership") ||
		symlinked.Stdout != "" {
		t.Fatalf("unexpected symlinked modules result: exit=%d stdout=%q stderr=%q", symlinked.ExitCode, symlinked.Stdout, symlinked.Stderr)
	}
}

func TestHeavyScopedGitViewRefusesAliasesOverlapsAndPatches(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	imgPipeScopedImageFixture(t, repository, filepath.Join(tmp, "sibling"), false)

	descPath := filepath.Join(repository, ".keroack", "images.json")
	original := infratest.ReadText(t, descPath)
	mutations := []struct {
		name    string
		message string
	}{
		{name: "case", message: "Expected a registered GitHub gitlink"},
		{name: "ordinary", message: "Overlapping build paths"},
		{name: "children", message: "Overlapping child directories"},
	}
	for _, m := range mutations {
		descriptor := imgPipeUnmarshalJSONMap(t, original)
		api := imgPipeMapAt(t, descriptor, "images", "api")
		buildPaths := api["build_paths"].([]any)
		scoped := buildPaths[len(buildPaths)-1].(map[string]any)
		switch m.name {
		case "case":
			scoped["gitlink"] = strings.Replace(imgPipeScopedParent, "acme", "Acme", 1)
		case "ordinary":
			buildPaths = append([]any{"third_party"}, buildPaths...)
			api["build_paths"] = buildPaths
		case "children":
			dirs := scoped["directories"].([]any)
			firstDir := dirs[0].(map[string]any)
			nested := map[string]any{}
			for k, v := range firstDir {
				nested[k] = v
			}
			nested["path"] = firstDir["path"].(string) + "/nested"
			scoped["directories"] = append(dirs, nested)
		}
		infratest.WriteJSON(t, descPath, descriptor)
		infratest.GitCommitAll(t, repository, "declare "+m.name+" input")
		res := imgPipeInvoke(t, repository, env, "plan")
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, m.message) || res.Stdout != "" {
			t.Fatalf("mutation=%s: exit=%d stdout=%q stderr=%q", m.name, res.ExitCode, res.Stdout, res.Stderr)
		}
	}

	infratest.WriteText(t, descPath, original)
	infratest.WriteText(t, filepath.Join(repository, filepath.FromSlash(imgPipeScopedParent+".patch")), "retained patch")
	infratest.GitCommitAll(t, repository, "record a scoped patch")
	res := imgPipeInvoke(t, repository, env, "plan")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "has a committed patch") || res.Stdout != "" {
		t.Fatalf("committed patch: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestHeavyScopedCommittedPatchDirectoryRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		empty bool
	}{
		{name: "with-contents", empty: false},
		{name: "empty-tree", empty: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			repository := imgPipeImageFixture(t, tmp)
			env := imgPipeDockerFixture(t, tmp)
			imgPipeScopedImageFixture(t, repository, filepath.Join(tmp, "sibling"), false)
			if tc.empty {
				// Git's index does not retain empty trees. Construct their native commit records.
				treeWith := func(treeish, name, oid string) string {
					existing := strings.Split(strings.TrimRight(infratest.Git(t, repository, "ls-tree", treeish).Stdout, "\r\n"), "\n")
					var records []string
					for _, r := range existing {
						if r == "" {
							continue
						}
						if _, entryName, ok := strings.Cut(r, "\t"); ok && entryName == name {
							continue
						}
						records = append(records, r)
					}
					records = append(records, fmt.Sprintf("040000 tree %s\t%s", oid, name))
					res := infratest.RunCmd(t, infratest.CmdOptions{
						Dir:   repository,
						Stdin: strings.Join(records, "\n") + "\n",
					}, "git", "mktree")
					return strings.TrimSpace(res.Stdout)
				}
				oid := strings.TrimSpace(infratest.Git(t, repository, "hash-object", "-w", "-t", "tree", os.DevNull).Stdout)
				parts := strings.Split(imgPipeScopedParent, "/")
				parts[len(parts)-1] += ".patch"
				for end := len(parts) - 1; end >= 0; end-- {
					treeish := "HEAD"
					if end > 0 {
						treeish = "HEAD:" + strings.Join(parts[:end], "/")
					}
					oid = treeWith(treeish, parts[end], oid)
				}
				head := strings.TrimSpace(infratest.Git(t, repository, "commit-tree", oid, "-p", "HEAD", "-m", "record an empty patch tree").Stdout)
				infratest.Git(t, repository, "update-ref", "HEAD", head)
			} else {
				patch := filepath.Join(repository, filepath.FromSlash(imgPipeScopedParent+".patch"))
				infratest.WriteText(t, filepath.Join(patch, "fragment"), "invalid patch directory")
				infratest.GitCommitAll(t, repository, "record a directory in the scoped patch slot")
			}
			res := imgPipeInvoke(t, repository, env, "plan")
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, "has an invalid patch entry") || res.Stdout != "" {
				t.Fatalf("empty=%v: exit=%d stdout=%q stderr=%q", tc.empty, res.ExitCode, res.Stdout, res.Stderr)
			}
		})
	}
}

func TestHeavyScopedNamedContextPlansWithTheSiblingAbsent(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	env := imgPipeDockerFixture(t, tmp)
	imgPipeScopedImageFixture(t, repository, filepath.Join(tmp, "sibling"), false)

	bakePath := filepath.Join(repository, "docker-bake.json")
	recipe := infratest.ReadJSONMap(t, bakePath)
	selected := imgPipeScopedParent + "/" + imgPipeScopedPackages["api"]
	imgPipeMapAt(t, recipe, "target", "api")["contexts"] = map[string]any{"sdk": selected}
	infratest.WriteJSON(t, bakePath, recipe)
	infratest.GitCommitAll(t, repository, "name the selected SDK context")

	initialized := imgPipeMapAt(t, imgPipePlan(t, repository, env), "images", "api")
	infratest.Git(t, repository, "submodule", "deinit", "-f", "--", imgPipeScopedParent)
	absent := imgPipeMapAt(t, imgPipePlan(t, repository, env), "images", "api")
	if !reflect.DeepEqual(absent, initialized) {
		t.Fatalf("absent sibling plan differed from initialized")
	}
	wantContexts := map[string]any{"sdk": selected}
	if got := imgPipeMapAt(t, absent, "recipe")["contexts"]; !reflect.DeepEqual(got, wantContexts) {
		t.Fatalf("contexts = %#v, want %#v", got, wantContexts)
	}

	imgPipeMapAt(t, recipe, "target", "api")["contexts"] = map[string]any{"sdk": selected + "/unselected"}
	infratest.WriteJSON(t, bakePath, recipe)
	infratest.GitCommitAll(t, repository, "name a directory without a selected witness")
	res := imgPipeInvoke(t, repository, env, "plan")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "Named context must be a local directory") {
		t.Fatalf("expected unselected named context refusal: exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}
}

func TestHeavyScopedActInitializesParentAndLeavesExcludedGitlink(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repository := imgPipeImageFixture(t, tmp)
	dependency := filepath.Join(tmp, "sibling")
	pin, _ := imgPipeScopedImageFixture(t, repository, dependency, false)
	infratest.Git(t, repository, "submodule", "deinit", "-f", "--", imgPipeScopedParent)
	infratest.Git(t, repository, "config", "submodule.acme/sdk.url", infratest.PosixPath(dependency))

	action := infratest.RepoPath(t, ".github", "actions", "images")
	res := infratest.TryBash(t, infratest.CmdOptions{
		Dir: repository,
		Env: map[string]string{
			"ACT":                "true",
			"GITHUB_ACTION_PATH": infratest.PosixPath(action),
			"GIT_ALLOW_PROTOCOL": "file",
		},
	}, filepath.Join(action, "prepare.sh"), "--sync")
	if res.ExitCode != 0 {
		t.Fatalf("act prepare --sync failed: %s", res.Stderr)
	}
	sibling := filepath.Join(repository, filepath.FromSlash(imgPipeScopedParent))
	if got := strings.TrimSpace(infratest.Git(t, sibling, "rev-parse", "HEAD").Stdout); got != pin {
		t.Fatalf("sibling HEAD = %s, want %s", got, pin)
	}
	if imgPipeExists(filepath.Join(sibling, "excluded-nested", ".git")) {
		t.Fatalf("excluded-nested should not be initialized")
	}
	foundExcluded := false
	for line := range strings.SplitSeq(infratest.Git(t, sibling, "submodule", "status").Stdout, "\n") {
		if strings.HasPrefix(line, "-9999999") && strings.HasSuffix(line, " excluded-nested") {
			foundExcluded = true
			break
		}
	}
	if !foundExcluded {
		t.Fatalf("expected uninitialized excluded-nested in submodule status")
	}
}

func TestHeavyScopedHostedArchiveBindsTheWorkflowBeforeExport(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the hosted action store uses Linux read-only permissions")
	}

	root := t.TempDir()
	isLinuxRoot := runtime.GOOS == "linux" && os.Geteuid() == 0
	if isLinuxRoot {
		// Under act, tests run as UID 0 with TMPDIR inside a 1000:1000 0700 host
		// directory; dropping CAP_DAC_OVERRIDE makes that parent untraversable. Stage this test
		// in a root-owned directory directly beneath /tmp so only the 0555/0444 store denies writes.
		dir, err := os.MkdirTemp("/tmp", "keroack-hosted-*")
		if err != nil {
			t.Fatalf("mktemp under /tmp: %v", err)
		}
		root = imgPipeResolvePath(t, dir)
		if err := os.Chmod(root, 0o755); err != nil {
			t.Fatalf("chmod %s: %v", root, err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
	}

	work := filepath.Join(root, "runner", "_work")
	store := filepath.Join(work, "_actions")
	t.Cleanup(func() {
		if imgPipeExists(store) {
			_ = filepath.WalkDir(store, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = os.Chmod(p, 0o755)
				}
				return nil
			})
		}
	})

	checkout := filepath.Join(work, "consumer", "consumer")
	if err := os.MkdirAll(filepath.Dir(checkout), 0o755); err != nil {
		t.Fatalf("mkdir checkout parent: %v", err)
	}
	if err := os.Rename(imgPipeImageFixture(t, root), checkout); err != nil {
		t.Fatalf("rename checkout: %v", err)
	}
	dependency := filepath.Join(root, "sibling")
	pin, witnesses := imgPipeScopedImageFixture(t, checkout, dependency, true)
	infratest.Git(t, checkout, "submodule", "deinit", "-f", "--", imgPipeScopedParent)
	infraPin := strings.Repeat("b", 40)
	infratest.Git(t, checkout, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,third_party/keroack/infra", infraPin))

	workflowPath := filepath.Join(checkout, filepath.FromSlash(imgPipeScopedWorkflow))
	templateRel := filepath.Join("scaffold", "templates", "toolchain", "images", filepath.FromSlash(imgPipeScopedWorkflow))
	templatePath := infratest.RepoPath(t, templateRel)
	actionName := fmt.Sprintf("acme/sdk/.github/actions/source@%s", pin)
	step := fmt.Sprintf("      - name: Prepare sibling image source\n        uses: %s\n", actionName)
	anchor := "      - name: Build the declared images\n"
	workflow := strings.ReplaceAll(infratest.ReadText(t, templatePath), "__INFRA_COMMIT__", infraPin)
	workflow = strings.ReplaceAll(workflow, "__ARC_RUNNER__", "ubuntu-24.04-2c-3g")
	infratest.WriteText(t, workflowPath, strings.Replace(workflow, anchor, step+anchor, 1))

	bakePath := filepath.Join(checkout, "docker-bake.json")
	recipe := infratest.ReadJSONMap(t, bakePath)
	imgPipeMapAt(t, recipe, "target", "api")["contexts"] = map[string]any{"sdk": imgPipeScopedParent + "/" + imgPipeScopedPackages["api"]}
	infratest.WriteJSON(t, bakePath, recipe)
	infratest.Git(t, checkout, "add", "--", imgPipeScopedWorkflow, "docker-bake.json")
	infratest.Git(t, checkout, "commit", "-qm", "bind the exact admitted workflow")
	commit := strings.TrimSpace(infratest.Git(t, checkout, "rev-parse", "HEAD").Stdout)

	infra := filepath.Join(store, "keroack", "infra", infraPin)
	for _, tree := range []string{"tools/internal/lib", "tools/internal/images", "tools/cmd/images"} {
		infratest.CopyTree(t, infratest.RepoPath(t, filepath.FromSlash(tree)), filepath.Join(infra, filepath.FromSlash(tree)))
	}
	infratest.WriteText(t, filepath.Join(infra, templateRel), infratest.ReadText(t, templatePath))
	action := filepath.Join(infra, ".github", "actions", "images")
	infratest.WriteText(t, filepath.Join(action, "prepare.sh"), infratest.ReadText(t, infratest.RepoPath(t, ".github", "actions", "images", "prepare.sh")))
	infratest.WriteText(t, filepath.Join(action, "action.yaml"), infratest.ReadText(t, infratest.RepoPath(t, ".github", "actions", "images", "action.yaml")))
	wrapper := infratest.ReadText(t, infratest.RepoPath(t, ".github", "actions", "images", "build.sh"))
	env, exports, args := imgPipeRemoteFixture(t, root)
	patchedWrapper := strings.Replace(wrapper,
		"buildx=/usr/local/lib/docker/cli-plugins/docker-buildx",
		"buildx="+infratest.ShellQuote(args[len(args)-1]), 1)
	if patchedWrapper == wrapper {
		t.Fatalf("failed to patch buildx path in action build.sh")
	}
	infratest.WriteText(t, filepath.Join(action, "build.sh"), patchedWrapper)

	sdk := filepath.Join(store, "acme", "sdk", pin)
	manifest := filepath.Join(sdk, ".github", "actions", "source", "action.yaml")
	infratest.WriteText(t, manifest, "name: SDK\nruns:\n  using: composite\n  steps: []\n")
	infratest.CopyTree(t, filepath.Join(dependency, "contracts"), filepath.Join(sdk, "contracts"))

	// Make store read-only bottom-up so directories stay writable until their children are chmodded.
	var storeDirs []string
	if err := filepath.WalkDir(store, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			storeDirs = append(storeDirs, p)
		} else {
			if err := os.Chmod(p, 0o444); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("walk store to lock: %v", err)
	}
	for i := len(storeDirs) - 1; i >= 0; i-- {
		if err := os.Chmod(storeDirs[i], 0o555); err != nil {
			t.Fatalf("chmod 0555 %s: %v", storeDirs[i], err)
		}
	}

	temp := filepath.Join(work, "_temp")
	if err := os.MkdirAll(temp, 0o755); err != nil {
		t.Fatalf("mkdir _temp: %v", err)
	}
	env = infratest.MergeEnv(env, map[string]string{
		"ACT":                      "",
		"ACTION_REF":               infraPin,
		"GITHUB_ACTION_PATH":       infratest.PosixPath(action),
		"GITHUB_ACTION_REPOSITORY": "keroack/infra",
		"GITHUB_EVENT_NAME":        "push",
		"GITHUB_JOB":               "build",
		"GITHUB_OUTPUT":            infratest.PosixPath(filepath.Join(temp, "prepare")),
		"GITHUB_REPOSITORY":        "acme/consumer",
		"GITHUB_REF":               "refs/heads/main",
		"GITHUB_SHA":               commit,
		"GITHUB_WORKFLOW_SHA":      commit,
		"GITHUB_WORKFLOW_REF":      fmt.Sprintf("acme/consumer/%s@refs/heads/main", imgPipeScopedWorkflow),
		"GITHUB_WORKSPACE":         infratest.PosixPath(checkout),
		"RUNNER_TEMP":              infratest.PosixPath(temp),
	})
	if isLinuxRoot {
		scratchTmp := filepath.Join(root, "tmp")
		if err := os.MkdirAll(scratchTmp, 0o700); err != nil {
			t.Fatalf("mkdir scratchTmp: %v", err)
		}
		_ = os.Chmod(scratchTmp, 0o700)
		env["GIT_CONFIG_GLOBAL"] = os.DevNull
		env["TMPDIR"] = infratest.PosixPath(scratchTmp)
		env["TEMP"] = infratest.PosixPath(scratchTmp)
		env["TMP"] = infratest.PosixPath(scratchTmp)
	}

	hostedBash := func(script, cwd string, runEnv map[string]string, scriptArgs ...string) infratest.CmdResult {
		if isLinuxRoot {
			bash := infratest.RequireBash(t)
			cmdArgs := append([]string{
				"--inh-caps=-dac_override",
				"--bounding-set=-dac_override",
				"--",
				bash,
				infratest.PosixPath(script),
			}, scriptArgs...)
			return infratest.TryCmd(t, infratest.CmdOptions{Dir: cwd, Env: runEnv}, "setpriv", cmdArgs...)
		}
		return infratest.TryBash(t, infratest.CmdOptions{Dir: cwd, Env: runEnv}, script, scriptArgs...)
	}

	parseKV := func(path string) map[string]string {
		out := map[string]string{}
		for line := range strings.SplitSeq(strings.TrimRight(infratest.ReadText(t, path), "\r\n"), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	prepared := hostedBash(filepath.Join(action, "prepare.sh"), checkout, env)
	if prepared.ExitCode != 0 {
		t.Fatalf("hosted prepare.sh failed: %s", prepared.Stderr)
	}
	outputs := parseKV(filepath.Join(temp, "prepare"))
	env["KEROACK_IMAGE_ACTION_REF"] = outputs["action_ref"]

	build := func(overrides map[string]string) infratest.CmdResult {
		return hostedBash(
			filepath.Join(infra, "tools", "cmd", "images", "build.sh"),
			checkout,
			infratest.MergeEnv(env, overrides),
			imgPipeImageArguments(t, checkout, "build", args...)...,
		)
	}

	res := build(nil)
	if res.ExitCode != 0 {
		t.Fatalf("hosted build failed: %s", res.Stderr)
	}
	receipt := imgPipeUnmarshalJSONMap(t, res.Stdout)
	wantScoped := []any{
		map[string]any{"gitlink": imgPipeScopedParent, "repository": "acme/sdk", "commit": pin, "path": witnesses["api"]["path"], "tree": witnesses["api"]["tree"]},
		map[string]any{"gitlink": imgPipeScopedParent, "repository": "acme/sdk", "commit": pin, "path": witnesses["worker"]["path"], "tree": witnesses["worker"]["tree"]},
	}
	if got := imgPipeMapAt(t, receipt, "images", "api")["scoped_inputs"]; !reflect.DeepEqual(got, wantScoped) {
		t.Fatalf("hosted scoped_inputs = %#v, want %#v", got, wantScoped)
	}
	solvesList := imgPipeMetadataBuilds(imgPipeCalls(t, env))
	if len(solvesList) != 1 {
		t.Fatalf("expected 1 solve, got %d", len(solvesList))
	}
	if !reflect.DeepEqual(solvesList[0]["named_context_directories"], map[string]any{"sdk": true}) {
		t.Fatalf("named_context_directories = %#v", solvesList[0]["named_context_directories"])
	}
	if err := os.Remove(filepath.Join(exports, "api.oci.tar")); err != nil {
		t.Fatalf("remove api.oci.tar: %v", err)
	}

	wfRun := build(map[string]string{"GITHUB_EVENT_NAME": "workflow_run"})
	if wfRun.ExitCode != 0 {
		t.Fatalf("workflow_run build failed: %s", wfRun.Stderr)
	}
	if err := os.Remove(filepath.Join(exports, "api.oci.tar")); err != nil {
		t.Fatalf("remove api.oci.tar: %v", err)
	}
	solves := 2

	refused := func(message string, overrides map[string]string) {
		t.Helper()
		r := build(overrides)
		if r.ExitCode == 0 {
			t.Fatalf("expected refusal containing %q, got exit 0", message)
		}
		if !strings.Contains(r.Stderr, message) {
			t.Fatalf("expected %q in stderr, got:\n%s", message, r.Stderr)
		}
		if r.Stdout != "" {
			t.Fatalf("expected empty stdout, got %q", r.Stdout)
		}
		if entries := imgPipeDirEntryNames(t, exports); len(entries) != 0 {
			t.Fatalf("expected empty exports, got %v", entries)
		}
		if gotSolves := len(imgPipeMetadataBuilds(imgPipeCalls(t, env))); gotSolves != solves {
			t.Fatalf("solve count = %d, want %d", gotSolves, solves)
		}
	}

	refused("no admitted hosted action", map[string]string{"GITHUB_EVENT_NAME": "pull_request"})
	refused("no admitted hosted action", map[string]string{"GITHUB_WORKFLOW_SHA": strings.Repeat("f", 40)})
	refused("no admitted hosted action", map[string]string{"KEROACK_IMAGE_ACTION_REF": strings.Repeat("f", 40)})
	refused("no admitted hosted action", map[string]string{"GITHUB_ACTION_PATH": infratest.PosixPath(root)})

	stray := filepath.Join(checkout, filepath.FromSlash(imgPipeScopedParent), "stray")
	infratest.WriteText(t, stray, "")
	refused("Invalid initialized scoped checkout", nil)
	_ = os.Remove(stray)

	manifestDir := filepath.Dir(manifest)
	otherManifest := filepath.Join(manifestDir, "other.yaml")
	_ = os.Chmod(manifestDir, 0o755)
	if err := os.Rename(manifest, otherManifest); err != nil {
		t.Fatalf("rename manifest: %v", err)
	}
	_ = os.Chmod(manifestDir, 0o555)
	refused("Expected the pinned sibling action manifest", nil)
	_ = os.Chmod(manifestDir, 0o755)
	if err := os.Rename(otherManifest, manifest); err != nil {
		t.Fatalf("restore manifest: %v", err)
	}
	_ = os.Chmod(manifestDir, 0o555)

	pkgDir := filepath.Join(sdk, filepath.FromSlash(imgPipeScopedPackages["api"]))
	_ = os.Chmod(pkgDir, 0o755)
	refused("writable downloaded-action directory", nil)
	_ = os.Chmod(pkgDir, 0o555)

	member := filepath.Join(pkgDir, ".package")
	_ = os.Chmod(member, 0o555)
	refused("Staged Git tree witness differs", nil)
	_ = os.Chmod(member, 0o644)
	infratest.WriteText(t, member, "substituted bytes")
	_ = os.Chmod(member, 0o444)
	refused("Staged Git tree witness differs", nil)
	_ = os.Chmod(member, 0o644)
	infratest.WriteText(t, member, "api")
	_ = os.Chmod(member, 0o444)

	descPath := filepath.Join(checkout, ".keroack", "images.json")
	committed, err := os.ReadFile(descPath)
	if err != nil {
		t.Fatalf("read descriptor: %v", err)
	}
	conflicting := imgPipeUnmarshalJSONMap(t, string(committed))
	cImages := imgPipeMapAt(t, conflicting, "images")
	cImages["wrong-target"] = cImages["api"]
	delete(cImages, "api")
	cImages["extra"] = cImages["wrong-target"]
	infratest.WriteJSON(t, descPath, conflicting)

	adapter := infratest.MergeEnv(env, map[string]string{
		"GITHUB_OUTPUT": infratest.PosixPath(filepath.Join(temp, "composite-prepare")),
	})
	prep2 := hostedBash(filepath.Join(action, "prepare.sh"), checkout, adapter)
	if prep2.ExitCode != 0 {
		t.Fatalf("composite prepare.sh failed: %s", prep2.Stderr)
	}
	outputs2 := parseKV(filepath.Join(temp, "composite-prepare"))
	adapter = infratest.MergeEnv(adapter, map[string]string{
		"CLIENT":                   outputs2["client"],
		"COMMIT_OID":               outputs2["commit_oid"],
		"GIT_REF":                  outputs2["git_ref"],
		"KEROACK_IMAGE_ACTION_REF": outputs2["action_ref"],
		"LOCAL_REPOSITORY":         outputs2["repository"],
		"GITHUB_OUTPUT":            infratest.PosixPath(filepath.Join(temp, "composite-build")),
		"BUILDKIT_HOST":            args[3],
	})
	dirty := hostedBash(filepath.Join(action, "build.sh"), checkout, adapter)
	if dirty.ExitCode == 0 || !strings.Contains(dirty.Stderr, "Selected image configuration is dirty") || imgPipeExists(filepath.Join(temp, "composite-build")) {
		t.Fatalf("expected dirty descriptor refusal: exit=%d stderr=%s", dirty.ExitCode, dirty.Stderr)
	}
	if err := os.Remove(filepath.Join(temp, "keroack-images")); err != nil {
		t.Fatalf("rmdir keroack-images: %v", err)
	}

	// Deliver the original worktree bytes as the CLI starts. The adapter
	// has already selected its target and receipt contract at this point.
	committedDescPath := filepath.Join(temp, "committed-descriptor")
	infratest.WriteFile(t, committedDescPath, committed, 0o644)
	restore := filepath.Join(root, "restore-before-cli")
	if err := os.MkdirAll(restore, 0o755); err != nil {
		t.Fatalf("mkdir restore: %v", err)
	}
	infratest.WriteStub(t, restore, "bash", `#!/bin/bash
if [[ "$1" == */tools/cmd/images/build.sh ]]; then
  cp -- "$COMMITTED_DESCRIPTOR" "$GITHUB_WORKSPACE/.keroack/images.json"
fi
exec "$REAL_BASH" "$@"
`)
	realBash := infratest.RequireBash(t)
	built := hostedBash(filepath.Join(action, "build.sh"), checkout, infratest.MergeEnv(adapter, map[string]string{
		"PATH":                           restore + string(os.PathListSeparator) + adapter["PATH"],
		"COMMITTED_DESCRIPTOR":           infratest.PosixPath(committedDescPath),
		"REAL_BASH":                      realBash,
		"KEROACK_VERIFY_REPRODUCIBILITY": "true",
	}))
	if built.ExitCode != 0 {
		t.Fatalf("composite build.sh failed: %s", built.Stderr)
	}
	handoff := parseKV(filepath.Join(temp, "composite-build"))
	compositeReceipt := infratest.ReadJSONMap(t, handoff["receipt"])
	if !reflect.DeepEqual(
		imgPipeMapAt(t, compositeReceipt, "images", "api")["scoped_inputs"],
		imgPipeMapAt(t, receipt, "images", "api")["scoped_inputs"],
	) {
		t.Fatalf("composite receipt scoped_inputs mismatch")
	}
	if filepath.Base(handoff["archive"]) != "api.oci.tar" || !imgPipeIsFile(handoff["archive"]) {
		t.Fatalf("unexpected handoff archive %q", handoff["archive"])
	}
	var noCacheFlags []bool
	for _, row := range imgPipeMetadataBuilds(imgPipeCalls(t, env)) {
		noCacheFlags = append(noCacheFlags, slices.Contains(imgPipeRowArgs(row), "--no-cache"))
	}
	if !slices.Equal(noCacheFlags, []bool{false, false, false, true}) {
		t.Fatalf("noCacheFlags = %v, want [false false false true]", noCacheFlags)
	}

	solves += 2
	infratest.WriteText(t, workflowPath, workflow+step)
	infratest.Git(t, checkout, "add", "--", imgPipeScopedWorkflow)
	infratest.Git(t, checkout, "commit", "-qm", "move the dependency step out of place")
	successor := strings.TrimSpace(infratest.Git(t, checkout, "rev-parse", "HEAD").Stdout)
	refused("differs from the exact pinned image workflow", map[string]string{
		"GITHUB_SHA":          successor,
		"GITHUB_WORKFLOW_SHA": successor,
	})
}

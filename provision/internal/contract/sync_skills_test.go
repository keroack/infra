package contract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// syncSkillsRun executes sync_skills.py against an isolated fake repository root so tests never
// touch the real checkout while exercising the real CLI, git cloning, and filesystem sync logic.
func syncSkillsRun(t *testing.T, repoRoot string, args ...string) infratest.CmdResult {
	t.Helper()
	py := psLintPython(t)
	script := infratest.RepoPath(t, ".agents", "skills", "sync-upstream-skills", "scripts", "sync_skills.py")
	harness := `
import importlib.util, pathlib, sys
script_path, repo_root = sys.argv[1], pathlib.Path(sys.argv[2])
spec = importlib.util.spec_from_file_location("sync_skills", script_path)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
mod.REPO_ROOT = repo_root
mod.SKILLS_ROOT = repo_root / "scaffold" / "skills"
sys.argv = [script_path, *sys.argv[3:]]
sys.exit(mod.main())
`
	cmdArgs := append([]string{"-c", harness, script, repoRoot}, args...)
	return infratest.TryCmd(t, infratest.CmdOptions{Dir: repoRoot}, py, cmdArgs...)
}

func syncSkillsInitFakeRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scaffold", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestHeavySyncSkillsClonesDefaultNonMainBranchAndCommitSHA(t *testing.T) {
	t.Parallel()
	upstream := filepath.Join(t.TempDir(), "upstream")
	infratest.Git(t, filepath.Dir(upstream), "init", "-q", "-b", "master", upstream)
	infratest.WriteText(t, filepath.Join(upstream, "skills", "demo-skill", "SKILL.md"),
		"---\nname: demo-skill\ndescription: First revision.\n---\n\n# V1\n")
	infratest.GitCommitAll(t, upstream, "v1")
	v1SHA := strings.TrimSpace(infratest.Git(t, upstream, "rev-parse", "HEAD").Stdout)

	infratest.WriteText(t, filepath.Join(upstream, "skills", "demo-skill", "SKILL.md"),
		"---\nname: demo-skill\ndescription: Second revision.\n---\n\n# V2\n")
	infratest.GitCommitAll(t, upstream, "v2")

	// Omitting --ref must clone upstream's actual default branch (master), not hardcode main.
	fakeRepo := syncSkillsInitFakeRepo(t)
	res := syncSkillsRun(t, fakeRepo, "--source", upstream+".git_missing")
	if res.ExitCode == 0 {
		t.Fatalf("expected missing source to fail")
	}
	fileURL := "file://" + filepath.ToSlash(upstream)
	// Importing a new skill from a non-preset source without --category must fail clearly.
	res = syncSkillsRun(t, fakeRepo, "--source", fileURL, "--skill", "demo-skill")
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "--category") {
		t.Fatalf("expected missing --category to fail, got exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}

	res = syncSkillsRun(t, fakeRepo, "--source", fileURL, "--category", "demo", "--skill", "demo-skill")
	if res.ExitCode != 0 {
		t.Fatalf("default-branch clone failed (exit %d): stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	gotV2 := infratest.ReadText(t, filepath.Join(fakeRepo, "scaffold", "skills", "demo", "demo-skill", "SKILL.md"))
	if !strings.Contains(gotV2, "# V2") {
		t.Fatalf("expected V2 on default master branch, got:\n%s", gotV2)
	}

	// Passing an explicit commit SHA via --ref must check out that exact revision (updating existing category in place).
	res = syncSkillsRun(t, fakeRepo, "--source", fileURL, "--ref", v1SHA, "--skill", "demo-skill")
	if res.ExitCode != 0 {
		t.Fatalf("SHA --ref clone failed (exit %d): stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	gotV1 := infratest.ReadText(t, filepath.Join(fakeRepo, "scaffold", "skills", "demo", "demo-skill", "SKILL.md"))
	if !strings.Contains(gotV1, "# V1") {
		t.Fatalf("expected V1 at commit SHA %s, got:\n%s", v1SHA, gotV1)
	}
}

func TestHeavySyncSkillsPrunesStaleFilesSwapsTypesPreservesNativeGapAndRespectsImplicitPolicy(t *testing.T) {
	t.Parallel()
	fakeRepo := syncSkillsInitFakeRepo(t)
	upstream := filepath.Join(t.TempDir(), "upstream")

	// Pre-populate local skill with a stale file, a file that becomes a directory, a directory that
	// becomes a file, a locally-annotated script with a Native gap header, and a custom openai.yaml.
	localSkill := filepath.Join(fakeRepo, "scaffold", "skills", "demo", "sample-skill")
	infratest.WriteText(t, filepath.Join(localSkill, "SKILL.md"), "---\nname: sample-skill\ndescription: Old.\n---\n")
	infratest.WriteText(t, filepath.Join(localSkill, "stale.md"), "remove me\n")
	infratest.WriteText(t, filepath.Join(localSkill, "swapped-to-dir"), "was a file\n")
	infratest.WriteText(t, filepath.Join(localSkill, "swapped-to-file", "nested.txt"), "was a dir\n")
	infratest.WriteText(t, filepath.Join(localSkill, "scripts", "helper.sh"),
		"#!/usr/bin/env bash\n# Native gap: Keeps helper contract intact across resyncs.\necho old\n")
	infratest.WriteText(t, filepath.Join(localSkill, "agents", "openai.yaml"),
		"interface:\n  display_name: \"Custom Sample\"\n  short_description: \"Custom\"\n  default_prompt: \"Use $sample-skill.\"\npolicy:\n  allow_implicit_invocation: true\n")

	// Upstream has CRLF + BOM + extra frontmatter keys + multiline description, disables model
	// invocation, swaps types, omits stale.md, and ships helper.sh without a Native gap line.
	upSkill := filepath.Join(upstream, "skills", "sample-skill")
	infratest.WriteText(t, filepath.Join(upSkill, "SKILL.md"),
		"\ufeff---\r\nname: sample-skill\r\ndescription: |-\r\n  Updated skill's first line.\r\n  Second line.\r\nlicense: MIT\r\ndisable-model-invocation: true\r\n---\r\n\r\n# Updated   \r\n")
	infratest.WriteText(t, filepath.Join(upSkill, "swapped-to-dir", "child.md"), "now a dir\n")
	infratest.WriteText(t, filepath.Join(upSkill, "swapped-to-file"), "now a file\n")
	infratest.WriteText(t, filepath.Join(upSkill, "scripts", "helper.sh"),
		"#!/usr/bin/env bash\necho new\n")
	// Nested SKILL.md inside fixtures must not be discovered as a separate top-level skill.
	infratest.WriteText(t, filepath.Join(upSkill, "examples", "nested-fixture", "SKILL.md"),
		"---\nname: nested-fixture\ndescription: Nested fixture.\n---\n")

	// Keroack-authored skills under scaffold/skills/keroack/ must never be overwritten by upstream sync.
	infratest.WriteText(t, filepath.Join(fakeRepo, "scaffold", "skills", "keroack", "keroack-owned", "SKILL.md"),
		"---\nname: keroack-owned\ndescription: Local owned.\n---\n")
	infratest.WriteText(t, filepath.Join(upstream, "skills", "keroack-owned", "SKILL.md"),
		"---\nname: keroack-owned\ndescription: Upstream collision.\n---\n")

	res := syncSkillsRun(t, fakeRepo, "--source", upstream, "--category", "demo")
	if res.ExitCode != 0 {
		t.Fatalf("sync failed (exit %d): stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if got := infratest.ReadText(t, filepath.Join(fakeRepo, "scaffold", "skills", "keroack", "keroack-owned", "SKILL.md")); !strings.Contains(got, "Local owned.") {
		t.Errorf("keroack-owned skill was overwritten by upstream sync:\n%s", got)
	}

	// Stale file must be removed; type swaps must succeed.
	if _, err := os.Lstat(filepath.Join(localSkill, "stale.md")); !os.IsNotExist(err) {
		t.Errorf("stale.md survived resync: err=%v", err)
	}
	if got := infratest.ReadText(t, filepath.Join(localSkill, "swapped-to-dir", "child.md")); got != "now a dir\n" {
		t.Errorf("swapped-to-dir/child.md = %q", got)
	}
	if got := infratest.ReadText(t, filepath.Join(localSkill, "swapped-to-file")); got != "now a file\n" {
		t.Errorf("swapped-to-file = %q", got)
	}

	// Native gap line must be preserved right after shebang while body updates.
	helper := infratest.ReadText(t, filepath.Join(localSkill, "scripts", "helper.sh"))
	wantHelper := "#!/usr/bin/env bash\n# Native gap: Keeps helper contract intact across resyncs.\necho new\n"
	if helper != wantHelper {
		t.Errorf("helper.sh =\n%q\nwant:\n%q", helper, wantHelper)
	}

	// CRLF/BOM frontmatter must be sanitized cleanly with readable literal block scalar (no ''
	// escaping or doubled blank lines), no license key, no CRLF, and no trailing spaces.
	skillMD := infratest.ReadText(t, filepath.Join(localSkill, "SKILL.md"))
	if strings.Contains(skillMD, "\r") || strings.Contains(skillMD, "\ufeff") || strings.Contains(skillMD, "license:") ||
		strings.Contains(skillMD, "# Updated   ") || !strings.Contains(skillMD, "description: |-\n  Updated skill's first line.\n  Second line.\n") {
		t.Errorf("SKILL.md not normalized/sanitized cleanly:\n%q", skillMD)
	}

	// Excluded bulk subtrees (such as modern-web-guidance/guides) must not be copied and any
	// stale local copy must be pruned.
	mwgUp := filepath.Join(upstream, "skills", "modern-web-guidance")
	infratest.WriteText(t, filepath.Join(mwgUp, "SKILL.md"),
		"---\nname: modern-web-guidance\ndescription: Don't copy bulk guides.\n---\n")
	infratest.WriteText(t, filepath.Join(mwgUp, "guides", "unused.md"), "bulk\n")
	infratest.WriteText(t, filepath.Join(fakeRepo, "scaffold", "skills", "modern-web", "modern-web-guidance", "guides", "old.md"), "stale\n")
	if mwgRes := syncSkillsRun(t, fakeRepo, "--source", upstream, "--category", "modern-web", "--skill", "modern-web-guidance"); mwgRes.ExitCode != 0 {
		t.Fatalf("modern-web-guidance sync failed (exit %d): %s %s", mwgRes.ExitCode, mwgRes.Stdout, mwgRes.Stderr)
	}
	if _, err := os.Lstat(filepath.Join(fakeRepo, "scaffold", "skills", "modern-web", "modern-web-guidance", "guides")); !os.IsNotExist(err) {
		t.Errorf("excluded modern-web-guidance/guides directory was not pruned/skipped: err=%v", err)
	}
	mwgMD := infratest.ReadText(t, filepath.Join(fakeRepo, "scaffold", "skills", "modern-web", "modern-web-guidance", "SKILL.md"))
	if !strings.Contains(mwgMD, `description: "Don't copy bulk guides."`) {
		t.Errorf("apostrophe description not double-quoted cleanly:\n%q", mwgMD)
	}

	// Nested SKILL.md must NOT be promoted into a separate skill under scaffold/skills/demo/.
	if _, err := os.Lstat(filepath.Join(fakeRepo, "scaffold", "skills", "demo", "nested-fixture")); !os.IsNotExist(err) {
		t.Errorf("nested SKILL.md was erroneously promoted to top-level skill")
	}

	// For a fresh skill with disable-model-invocation: true, generated openai.yaml must set
	// policy.allow_implicit_invocation: false.
	freshRepo := syncSkillsInitFakeRepo(t)
	res = syncSkillsRun(t, freshRepo, "--source", upstream, "--category", "demo", "--skill", "sample-skill")
	if res.ExitCode != 0 {
		t.Fatalf("fresh sync failed (exit %d): stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	meta := infratest.ReadYAML[map[string]any](t, filepath.Join(freshRepo, "scaffold", "skills", "demo", "sample-skill", "agents", "openai.yaml"))
	policy, _ := meta["policy"].(map[string]any)
	if policy["allow_implicit_invocation"] != false {
		t.Errorf("allow_implicit_invocation = %#v, want false for disable-model-invocation: true", policy["allow_implicit_invocation"])
	}
}

func TestHeavySyncSkillsRootLevelSkillRepoAndCLIValidation(t *testing.T) {
	t.Parallel()
	// Single-skill repository with SKILL.md at the root must derive its name from frontmatter
	// (not the temp directory name) and never copy .git/.
	upstream := filepath.Join(t.TempDir(), "single-skill-repo")
	infratest.Git(t, filepath.Dir(upstream), "init", "-q", "-b", "main", upstream)
	infratest.WriteText(t, filepath.Join(upstream, "SKILL.md"),
		"---\nname: root-skill\ndescription: Single skill at repo root.\n---\n\n# Root\n")
	infratest.GitCommitAll(t, upstream, "init root skill")

	fakeRepo := syncSkillsInitFakeRepo(t)
	res := syncSkillsRun(t, fakeRepo, "--source", "file://"+filepath.ToSlash(upstream), "--category", "demo", "--all")
	if res.ExitCode != 0 {
		t.Fatalf("root-level skill sync failed (exit %d): stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	rootSkillDir := filepath.Join(fakeRepo, "scaffold", "skills", "demo", "root-skill")
	if _, err := os.Stat(filepath.Join(rootSkillDir, "SKILL.md")); err != nil {
		t.Fatalf("expected scaffold/skills/demo/root-skill/SKILL.md: %v (stdout=%s)", err, res.Stdout)
	}
	if _, err := os.Lstat(filepath.Join(rootSkillDir, ".git")); !os.IsNotExist(err) {
		t.Errorf(".git was copied into synced skill directory")
	}

	// Missing explicitly requested --skill must fail with non-zero exit status.
	res = syncSkillsRun(t, fakeRepo, "--source", upstream, "--category", "demo", "--skill", "does-not-exist")
	if res.ExitCode == 0 {
		t.Fatalf("expected missing --skill to fail non-zero, got exit 0 (stdout=%s)", res.Stdout)
	}

	// Path-traversal --skill name must be rejected.
	res = syncSkillsRun(t, fakeRepo, "--source", upstream, "--category", "demo", "--skill", "../escape")
	if res.ExitCode == 0 {
		t.Fatalf("expected unsafe --skill name to fail non-zero")
	}

	// Duplicate --skill flags must be deduplicated (processed once).
	res = syncSkillsRun(t, fakeRepo, "--source", upstream, "--category", "demo", "--skill", "root-skill", "--skill", "root-skill")
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "Summary: 1 skill(s) processed.") {
		t.Fatalf("duplicate --skill not deduplicated: exit=%d stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}

	// --source all refuses --ref, --category, --all, and --skill combinations.
	for _, badArgs := range [][]string{{"--source", "all", "--ref", "main"}, {"--source", "all", "--category", "demo"}, {"--source", "all", "--all"}, {"--source", "all", "--skill", "root-skill"}} {
		if bad := syncSkillsRun(t, fakeRepo, badArgs...); bad.ExitCode == 0 {
			t.Fatalf("expected %v to fail non-zero", badArgs)
		}
	}
}

func TestHeavySyncSkillsResolveSourceAndPresets(t *testing.T) {
	t.Parallel()
	py := psLintPython(t)
	script := infratest.RepoPath(t, ".agents", "skills", "sync-upstream-skills", "scripts", "sync_skills.py")
	probe := `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("sync_skills", sys.argv[1])
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
out = {
    "presets": sorted(mod.KNOWN_SOURCES.keys()),
    "tree_subpath": list(mod.resolve_source("https://github.com/org/repo/tree/dev/plugins/foo/skills")),
    "repo_url": list(mod.resolve_source("https://github.com/org/repo")),
}
print(json.dumps(out))
`
	res := infratest.TryCmd(t, infratest.CmdOptions{}, py, "-c", probe, script)
	if res.ExitCode != 0 {
		t.Fatalf("probe failed (exit %d): stderr=%s", res.ExitCode, res.Stderr)
	}
	var got struct {
		Presets     []string `json:"presets"`
		TreeSubpath []any    `json:"tree_subpath"`
		RepoURL     []any    `json:"repo_url"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("unmarshal probe output %q: %v", res.Stdout, err)
	}
	for _, want := range []string{"android", "buf", "chrome-devtools", "cloudflare", "docker", "flutter", "microsoft", "modern-web", "playwright", "stripe", "tailscale", "terraform"} {
		found := false
		for _, p := range got.Presets {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("KNOWN_SOURCES missing preset %q (have %v)", want, got.Presets)
		}
	}
	if len(got.TreeSubpath) != 3 || got.TreeSubpath[0] != "https://github.com/org/repo.git" ||
		got.TreeSubpath[1] != "dev" || got.TreeSubpath[2] != "plugins/foo/skills" {
		t.Errorf("resolve_source(tree URL) = %#v, want full subpath plugins/foo/skills", got.TreeSubpath)
	}
	if len(got.RepoURL) != 3 || got.RepoURL[0] != "https://github.com/org/repo.git" || got.RepoURL[1] != nil {
		t.Errorf("resolve_source(repo URL) = %#v, want inferred_ref=nil so default branch is used", got.RepoURL)
	}
}

func TestHeavySyncSkillsNormalizesUpstreamOpenAIMetadata(t *testing.T) {
	t.Parallel()
	fakeRepo := syncSkillsInitFakeRepo(t)
	upstream := filepath.Join(t.TempDir(), "upstream")
	infratest.WriteText(t, filepath.Join(upstream, "skills", "sample-docker", "SKILL.md"),
		"---\nname: sample-docker\ndescription: Build containers.\ndisable-model-invocation: true\n---\n\n# Docker\n")
	infratest.WriteText(t, filepath.Join(upstream, "skills", "sample-docker", "agents", "openai.yaml"),
		"interface:\n  display_name: Sample Docker\n  short_description: Build containers.\n  default_prompt: Use this skill when building containers.\ndependencies:\n  tools:\n    - type: mcp\n      value: docker-docs\npolicy:\n  allow_implicit_invocation: true\n")

	res := syncSkillsRun(t, fakeRepo, "--source", upstream, "--category", "docker", "--skill", "sample-docker")
	if res.ExitCode != 0 {
		t.Fatalf("sync failed (exit %d): stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	metaPath := filepath.Join(fakeRepo, "scaffold", "skills", "docker", "sample-docker", "agents", "openai.yaml")
	meta := infratest.ReadYAML[map[string]any](t, metaPath)
	iface, _ := meta["interface"].(map[string]any)
	prompt, _ := iface["default_prompt"].(string)
	if !strings.Contains(prompt, "$sample-docker") {
		t.Errorf("normalized default_prompt = %q, want it to contain $sample-docker", prompt)
	}
	policy, _ := meta["policy"].(map[string]any)
	if policy["allow_implicit_invocation"] != false {
		t.Errorf("normalized allow_implicit_invocation = %#v, want false", policy["allow_implicit_invocation"])
	}
	if _, ok := meta["dependencies"]; !ok {
		t.Errorf("normalized openai.yaml dropped upstream dependencies field: %#v", meta)
	}
}

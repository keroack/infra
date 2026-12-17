package cli

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func refreshApply(t *testing.T, infra, root string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	status := RunWith([]string{"project", "refresh", "--root", root}, &out, &stderr, Options{RepositoryRoot: infra})
	return status, out.String(), stderr.String()
}

func TestContractProjectRefreshEnvrcOpeningAndSuffix(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		for _, newline := range []string{"\n", "\r\n"} {
			for _, final := range []bool{false, true} {
				t.Run(fmt.Sprintf("annotated=%t/newline=%q/final=%t", annotated, newline, final), func(t *testing.T) {
					root, _ := refreshConsumer(t)
					suffix := "\n# project-owned é\r\nexport PROJECT_ONLY='  keep  '\r\n\t# tail  "
					if final {
						suffix += newline
					}
					opening := refreshLegacyEnvrc
					if annotated {
						opening = refreshNativeGap + opening
					}
					opening = strings.ReplaceAll(opening, "stub", "stale body")
					// Comparison must retain the suffix even when the managed opening is already canonical.
					refreshWrite(t, root, ".envrc", refreshNativeGap+refreshLegacyEnvrc+suffix)
					if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
						t.Fatalf("canonical annotated opening loses project suffix: %d %s %s", status, out, stderr)
					}
					refreshWrite(t, root, ".envrc", strings.ReplaceAll(opening, "\n", newline)+suffix)
					if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "refreshed .envrc") {
						t.Fatalf("migration: %d %s %s", status, out, stderr)
					}
					got, _ := os.ReadFile(filepath.Join(root, ".envrc"))
					if string(got) != refreshNativeGap+refreshLegacyEnvrc+suffix {
						t.Fatalf("suffix changed: %q", got)
					}
					if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
						t.Fatalf("after migration: %d %s %s", status, out, stderr)
					}
				})
			}
		}
	}
	for _, opening := range []string{"# Keroack's environment is project-owned\n", "# Native gap: unrelated project environment.\n", refreshNativeGap + "# unrelated summary\n", strings.Split(refreshLegacyEnvrc, "\n")[0] + "\n# unrelated summary\n", "export PROJECT_ONLY=1\n"} {
		t.Run(opening, func(t *testing.T) {
			root, _ := refreshConsumer(t)
			refreshWrite(t, root, ".envrc", opening+refreshLegacyEnvrc+"export DO_NOT_RETAIN=1\n")
			if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "note: .envrc opened with no stub block; it is replaced whole") {
				t.Fatalf("unrelated opening: %d %s %s", status, out, stderr)
			}
			got, _ := os.ReadFile(filepath.Join(root, ".envrc"))
			if string(got) != refreshNativeGap+refreshLegacyEnvrc {
				t.Fatalf("unrecognized suffix retained: %q", got)
			}
		})
	}
}

func TestContractProjectRefreshApplyRepairsWithoutInitializingOrStagingFiles(t *testing.T) {
	root, infra := refreshConsumer(t)
	refreshWrite(t, root, "common", "drift")
	refreshWrite(t, root, "application.lock", "project-owned edit")
	refreshWrite(t, root, "unrelated", "staged work")
	refreshGit(t, root, "add", "unrelated")
	// Keep source mode and content bound to the committed tree; ignored files do not reach it.
	store := refreshGit(t, infra, "rev-parse", "--absolute-git-dir")
	refreshWrite(t, store, "info/exclude", "scaffold/templates/base/ignored.txt\n")
	refreshWrite(t, infra, "scaffold/templates/base/ignored.txt", "ignored source")
	if err := os.Chmod(filepath.Join(root, "setup.sh"), 0o640); err != nil {
		t.Fatal(err)
	}
	refreshWrite(t, root, "setup.sh", "drift")
	before, _ := os.Stat(filepath.Join(root, "binary"))
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "refreshed common") {
		t.Fatalf("repair: %d %s %s", status, out, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "setup.sh")); string(got) != "stub\n" {
		t.Fatalf("pinned source: %q", got)
	}
	if info, _ := os.Stat(filepath.Join(root, "setup.sh")); info.Mode().Perm() != 0o751 {
		t.Fatalf("refresh mode: %o", info.Mode().Perm())
	}
	after, _ := os.Stat(filepath.Join(root, "binary"))
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged output replaced")
	}
	if got, _ := os.ReadFile(filepath.Join(root, "application.lock")); string(got) != "project-owned edit" {
		t.Fatal("once-owned edit overwritten")
	}
	if got := refreshGit(t, root, "diff", "--cached", "--name-only"); strings.Contains(got, "common") || strings.Contains(got, "setup.sh") || !strings.Contains(got, "unrelated") {
		t.Fatalf("file refresh staged files: %s", got)
	}
	index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "" {
		t.Fatalf("idempotence: %d %s %s", status, out, stderr)
	}
	afterIndex, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	if !bytes.Equal(index, afterIndex) {
		t.Fatal("idempotent refresh changed index")
	}
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("clean check: %d %s %s", status, out, stderr)
	}
	if err := os.Remove(filepath.Join(root, "application.lock")); err != nil {
		t.Fatal(err)
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("deleted once-owned file: %d %s %s", status, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "application.lock")); !os.IsNotExist(err) {
		t.Fatal("refresh initialized once-owned deletion")
	}
}

func refreshLinkConsumer(t *testing.T) (string, string) {
	t.Helper()
	root, infra := refreshConsumer(t)
	registry := strings.Replace(refreshRegistry, `[toolchains.demo]`, "[links.selected]\nrules = [\"bash\"]\nskills = [\"screenshot\"]\n[links.obsolete]\nrules = [\"dart\"]\nskills = [\"retired\", \"kept\", \"own\"]\n[toolchains.demo]\nlinks = [\"selected\"]", 1)
	refreshWrite(t, infra, "scaffold/templates/registry.toml", registry)
	for _, name := range []string{".agents/rules/bash.md", ".claude/rules/bash.md", ".qwen/rules/bash.md", "scaffold/skills/demo/screenshot/SKILL.md"} {
		refreshWrite(t, infra, name, "source")
	}
	refreshGit(t, infra, "add", ".")
	refreshGit(t, infra, "commit", "-qm", "link catalog")
	pin := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
	return root, infra
}

func refreshRuleLink(t *testing.T, root, name, target string, stage bool) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if stage {
		refreshGit(t, root, "add", "--", name)
	}
}

func TestContractProjectRefreshReconcilesOnlyRecognizedLinks(t *testing.T) {
	root, _ := refreshLinkConsumer(t)
	obsolete := ".agents/rules/dart.md"
	refreshRuleLink(t, root, obsolete, "../../third_party/keroack/infra/.agents/rules/dart.md", true)
	refreshGit(t, root, "commit", "-qm", "previous managed links")
	refreshRuleLink(t, root, ".claude/rules/dart.md", "../../foreign/dart.md", true)
	refreshRuleLink(t, root, ".qwen/rules/dart.md", "../../third_party/keroack/infra/.qwen/rules/dart.md", false)
	refreshWrite(t, root, ".agents/skills/local/SKILL.md", "local")
	refreshWrite(t, root, "common", "drift")
	if status, out, stderr := refreshRun(t, "../../..", root); status != 1 || !strings.Contains(out, ".agents/rules/bash.md") || !strings.Contains(out, obsolete) {
		t.Fatalf("link drift: %d %s %s", status, out, stderr)
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "removed "+obsolete) {
		t.Fatalf("links: %d %s %s", status, out, stderr)
	}
	if _, err := os.Lstat(filepath.Join(root, obsolete)); !os.IsNotExist(err) {
		t.Fatal("obsolete link preserved")
	}
	if got := refreshGit(t, root, "ls-files", "--", obsolete); got != "" {
		t.Fatalf("obsolete index remains: %s", got)
	}
	for _, name := range []string{".agents/rules/bash.md", ".claude/rules/bash.md", ".qwen/rules/bash.md", ".claude/skills/screenshot", ".agents/skills/screenshot"} {
		if _, err := os.Readlink(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
		if got := refreshGit(t, root, "ls-files", "--stage", "--", name); !strings.HasPrefix(got, "120000 ") {
			t.Fatalf("link mode: %s", got)
		}
	}
	for _, name := range []string{".claude/rules/dart.md", ".qwen/rules/dart.md", ".agents/skills/local/SKILL.md"} {
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Fatalf("foreign entry removed: %s: %v", name, err)
		}
	}
	if got := refreshGit(t, root, "diff", "--cached", "--name-only"); strings.Contains(got, "common") {
		t.Fatalf("file refresh staged: %s", got)
	}
	// Foreign links remain visible to drift, but never prevent recognized reconciliation.
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "" {
		t.Fatalf("link idempotence: %d %s %s", status, out, stderr)
	}
}

// A refresh retires the skill links it wrote for a link set the project no longer selects,
// whether or not the worktree still holds them, and --check names each first. What the project
// holds under the same directories stays: a link of that name it points elsewhere, one of the
// engine's form its index does not record, and a directory or a file of that name.
func TestContractProjectRefreshRetiresTheSkillLinksItNoLongerSelects(t *testing.T) {
	root, _ := refreshLinkConsumer(t)
	managed := func(skill string) string { return "../../third_party/keroack/infra/scaffold/skills/demo/" + skill }
	retired := []string{".agents/skills/retired", ".claude/skills/retired"}
	for _, link := range retired {
		refreshRuleLink(t, root, link, managed("retired"), true)
	}
	refreshRuleLink(t, root, ".agents/skills/kept", "../../foreign/kept", true)
	refreshWrite(t, root, ".agents/skills/own/SKILL.md", "own")
	refreshWrite(t, root, ".claude/skills/own", "own")
	refreshGit(t, root, "add", ".agents/skills/own/SKILL.md", ".claude/skills/own")
	refreshGit(t, root, "commit", "-qm", "the links of a set the project selected, and its own")
	refreshRuleLink(t, root, ".claude/skills/kept", managed("kept"), false)
	if err := os.Remove(filepath.Join(root, ".claude/skills/retired")); err != nil {
		t.Fatal(err)
	}
	status, out, stderr := refreshRun(t, "../../..", root)
	for _, link := range retired {
		if status != 1 || !strings.Contains(out, link+" is an obsolete managed link") {
			t.Fatalf("--check names no obsolete %s: %d %s %s", link, status, out, stderr)
		}
	}
	if strings.Contains(out, "kept is an obsolete") || strings.Contains(out, "own is an obsolete") {
		t.Fatalf("--check takes the project's own for obsolete: %s", out)
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "removed "+retired[0]) || !strings.Contains(out, "removed "+retired[1]) {
		t.Fatalf("retiring: %d %s %s", status, out, stderr)
	}
	for _, link := range retired {
		if _, err := os.Lstat(filepath.Join(root, link)); !os.IsNotExist(err) || refreshGit(t, root, "ls-files", "--", link) != "" {
			t.Fatalf("%s outlives the refresh: %v", link, err)
		}
	}
	for link, target := range map[string]string{".agents/skills/kept": "../../foreign/kept", ".claude/skills/kept": managed("kept")} {
		if got, err := os.Readlink(filepath.Join(root, link)); err != nil || got != target {
			t.Fatalf("the project's own %s: %q, %v", link, got, err)
		}
	}
	for _, file := range []string{".agents/skills/own/SKILL.md", ".claude/skills/own"} {
		if got, err := os.ReadFile(filepath.Join(root, file)); err != nil || string(got) != "own" {
			t.Fatalf("the project's own %s: %q, %v", file, got, err)
		}
	}
	if got := refreshGit(t, root, "ls-files", "--", ".agents/skills/kept", ".agents/skills/own/SKILL.md", ".claude/skills/own"); strings.Count(got, "\n") != 2 {
		t.Fatalf("the index lost one of the project's own: %s", got)
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "" {
		t.Fatalf("idempotence: %d %s %s", status, out, stderr)
	}
}

// A refresh retires the links an earlier refresh staged though no commit holds them: a project
// that selected a link set and stops selecting it before its first commit loses the set's links
// from the index and the worktree, the one its worktree had already lost among them.
func TestContractProjectRefreshRetiresTheLinksItStagedBeforeAnyCommit(t *testing.T) {
	root, infra := refreshLinkConsumer(t)
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("linking the selected set: %d %s %s", status, out, stderr)
	}
	// The registry still names the set; the toolchain selects it no longer.
	refreshWrite(t, infra, "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `[toolchains.demo]`, "[links.selected]\nrules = [\"bash\"]\nskills = [\"screenshot\"]\n[toolchains.demo]", 1))
	refreshGit(t, infra, "add", ".")
	refreshGit(t, infra, "commit", "-qm", "the toolchain selects no link set")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+refreshGit(t, infra, "rev-parse", "HEAD")+",third_party/keroack/infra")
	if err := os.Remove(filepath.Join(root, ".claude/skills/screenshot")); err != nil {
		t.Fatal(err)
	}
	status, out, stderr := refreshApply(t, "../../..", root)
	for _, link := range []string{".agents/rules/bash.md", ".claude/rules/bash.md", ".qwen/rules/bash.md", ".claude/skills/screenshot", ".agents/skills/screenshot"} {
		if status != 0 || !strings.Contains(out, "removed "+link) {
			t.Fatalf("retiring %s, staged and never committed: %d %s %s", link, status, out, stderr)
		}
		if _, err := os.Lstat(filepath.Join(root, link)); !os.IsNotExist(err) || refreshGit(t, root, "ls-files", "--", link) != "" {
			t.Fatalf("%s outlives the refresh: %v", link, err)
		}
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "" {
		t.Fatalf("idempotence: %d %s %s", status, out, stderr)
	}
}

// A project that selects an optional link set through project.links in .keroack/project.toml
// receives its managed skill links on refresh and loses them cleanly once it drops the opt-in.
func TestContractProjectRefreshAppliesAndRetiresOptInProjectLinks(t *testing.T) {
	root, infra := refreshConsumer(t)
	registry := strings.Replace(refreshRegistry, `[toolchains.demo]`, "[links.extra]\nskills = [\"cloudflare\"]\n[toolchains.demo]", 1)
	refreshWrite(t, infra, "scaffold/templates/registry.toml", registry)
	refreshWrite(t, infra, "scaffold/skills/cloudflare/cloudflare/SKILL.md", "source")
	refreshGit(t, infra, "add", ".")
	refreshGit(t, infra, "commit", "-qm", "optional link set")
	pin := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")

	marker, err := os.ReadFile(filepath.Join(root, ".keroack/project.toml"))
	if err != nil {
		t.Fatal(err)
	}
	opted := strings.Replace(string(marker), "name = \"demo\"\n", "name = \"demo\"\nlinks = [\"extra\"]\n", 1)
	refreshWrite(t, root, ".keroack/project.toml", opted)

	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("opt-in apply: %d %s %s", status, out, stderr)
	}
	links := []string{".agents/skills/cloudflare", ".claude/skills/cloudflare"}
	for _, link := range links {
		if target, err := os.Readlink(filepath.Join(root, link)); err != nil || target != "../../third_party/keroack/infra/scaffold/skills/cloudflare/cloudflare" {
			t.Fatalf("opt-in link %s = %q, %v", link, target, err)
		}
		if got := refreshGit(t, root, "ls-files", "--stage", "--", link); !strings.HasPrefix(got, "120000 ") {
			t.Fatalf("opt-in link mode %s: %s", link, got)
		}
	}

	refreshWrite(t, root, ".keroack/project.toml", string(marker))
	status, out, stderr := refreshRun(t, "../../..", root)
	for _, link := range links {
		if status != 1 || !strings.Contains(out, link+" is an obsolete managed link") {
			t.Fatalf("opt-out --check missed %s: %d %s %s", link, status, out, stderr)
		}
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "removed "+links[0]) || !strings.Contains(out, "removed "+links[1]) {
		t.Fatalf("opt-out apply: %d %s %s", status, out, stderr)
	}
	for _, link := range links {
		if _, err := os.Lstat(filepath.Join(root, link)); !os.IsNotExist(err) || refreshGit(t, root, "ls-files", "--", link) != "" {
			t.Fatalf("retired opt-in link %s remains: %v", link, err)
		}
	}
}

// A refresh upgrades recognized legacy .agents/skills/<name> and flat scaffold/skills/<name>
// symlinks to scaffold/skills/<category>/<name>, retires obsolete and Infra-only legacy symlinks
// (such as sync-upstream-skills), and still refuses foreign symlinks occupying a managed skill path.
func TestContractProjectRefreshMigratesLegacySkillLinksAndRetiresInfraOnlySkills(t *testing.T) {
	root, infra := refreshConsumer(t)
	registry := strings.Replace(refreshRegistry, `[toolchains.demo]`,
		"[links.selected]\nskills = [\"draft-goal\", \"grilling\"]\n[links.unselected]\nskills = [\"old-tier\"]\n[toolchains.demo]\nlinks = [\"selected\"]", 1)
	refreshWrite(t, infra, "scaffold/templates/registry.toml", registry)
	refreshWrite(t, infra, "scaffold/skills/keroack/draft-goal/SKILL.md", "source")
	refreshWrite(t, infra, "scaffold/skills/keroack/grilling/SKILL.md", "source")
	refreshGit(t, infra, "add", ".")
	refreshGit(t, infra, "commit", "-qm", "categorized scaffold skills layout")
	pin := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")

	legacyAgentsTarget := func(skill string) string { return "../../third_party/keroack/infra/.agents/skills/" + skill }
	legacyFlatTarget := func(skill string) string { return "../../third_party/keroack/infra/scaffold/skills/" + skill }
	categorizedTarget := func(skill string) string { return "../../third_party/keroack/infra/scaffold/skills/keroack/" + skill }

	// Seed legacy .agents/skills/<name> symlinks, a flat scaffold/skills/<name> symlink, an
	// unselected-tier skill, retired sync-upstream-skills, and retired categorized flutter-visual-inspection.
	for _, skill := range []string{"draft-goal", "old-tier", "sync-upstream-skills"} {
		for _, provider := range []string{".agents", ".claude"} {
			refreshRuleLink(t, root, provider+"/skills/"+skill, legacyAgentsTarget(skill), true)
		}
	}
	for _, provider := range []string{".agents", ".claude"} {
		refreshRuleLink(t, root, provider+"/skills/grilling", legacyFlatTarget("grilling"), true)
		refreshRuleLink(t, root, provider+"/skills/flutter-visual-inspection", categorizedTarget("flutter-visual-inspection"), true)
	}
	refreshRuleLink(t, root, ".agents/skills/foreign", "../../foreign/foreign", true)
	refreshGit(t, root, "commit", "-qm", "legacy skill links")

	status, out, stderr := refreshRun(t, "../../..", root)
	if status != 1 ||
		!strings.Contains(out, ".agents/skills/draft-goal is missing or is not the managed Git symlink") ||
		!strings.Contains(out, ".agents/skills/grilling is missing or is not the managed Git symlink") ||
		!strings.Contains(out, ".agents/skills/old-tier is an obsolete managed link") ||
		!strings.Contains(out, ".agents/skills/sync-upstream-skills is an obsolete managed link") ||
		!strings.Contains(out, ".agents/skills/flutter-visual-inspection is an obsolete managed link") {
		t.Fatalf("legacy --check diagnostics: %d\nout=%s\nstderr=%s", status, out, stderr)
	}

	status, out, stderr = refreshApply(t, "../../..", root)
	if status != 0 {
		t.Fatalf("legacy migration apply failed: %d\nout=%s\nstderr=%s", status, out, stderr)
	}
	for _, provider := range []string{".agents", ".claude"} {
		for _, skill := range []string{"draft-goal", "grilling"} {
			link := provider + "/skills/" + skill
			if target, err := os.Readlink(filepath.Join(root, link)); err != nil || target != categorizedTarget(skill) {
				t.Fatalf("migrated %s = %q, %v; want %q", link, target, err, categorizedTarget(skill))
			}
			if got := refreshGit(t, root, "ls-files", "--stage", "--", link); !strings.HasPrefix(got, "120000 ") {
				t.Fatalf("migrated %s index mode: %s", link, got)
			}
		}
		for _, retired := range []string{"old-tier", "sync-upstream-skills", "flutter-visual-inspection"} {
			rLink := provider + "/skills/" + retired
			if _, err := os.Lstat(filepath.Join(root, rLink)); !os.IsNotExist(err) || refreshGit(t, root, "ls-files", "--", rLink) != "" {
				t.Fatalf("retired legacy %s remains: %v", rLink, err)
			}
		}
	}
	if target, err := os.Readlink(filepath.Join(root, ".agents/skills/foreign")); err != nil || target != "../../foreign/foreign" {
		t.Fatalf("foreign link altered: %q, %v", target, err)
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "" {
		t.Fatalf("migration idempotence: %d %s %s", status, out, stderr)
	}

	// Foreign symlink occupying an active skill path must still be refused.
	if err := os.Remove(filepath.Join(root, ".agents/skills/draft-goal")); err != nil {
		t.Fatal(err)
	}
	refreshRuleLink(t, root, ".agents/skills/draft-goal", "../../foreign/draft-goal", true)
	if status, out, stderr := refreshApply(t, "../../..", root); status != 1 || !strings.Contains(out+stderr, "must be a real symlink") {
		t.Fatalf("foreign occupant on managed skill accepted: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshRetriesObsoleteLinkRetirement(t *testing.T) {
	if runtime.GOOS == "linux" && os.Geteuid() == 0 && os.Getenv("REFRESH_RETIREMENT_DAC_CHILD") != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), "setpriv",
			"--bounding-set=-dac_override", "--inh-caps=-dac_override", "--ambient-caps=-dac_override", "--no-new-privs", "--",
			executable, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.v", "-test.short="+fmt.Sprint(testing.Short()))
		command.Env = append(os.Environ(), "REFRESH_RETIREMENT_DAC_CHILD=1")
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("retirement without dac_override: %v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}
	for _, committed := range []bool{true, false} {
		for _, interrupted := range []bool{true, false} {
			t.Run(fmt.Sprintf("committed=%t/interrupted=%t", committed, interrupted), func(t *testing.T) {
				root, _ := refreshLinkConsumer(t)
				if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
					t.Fatalf("selected links: %d %s %s", status, out, stderr)
				}
				refreshGit(t, root, "commit", "-qm", "selected links")
				const link = ".agents/rules/dart.md"
				refreshRuleLink(t, root, link, "../../third_party/keroack/infra/.agents/rules/dart.md", true)
				if committed {
					refreshGit(t, root, "commit", "-qm", "obsolete link")
				}
				refreshRuleLink(t, root, ".qwen/rules/dart.md", "../../third_party/keroack/infra/.qwen/rules/dart.md", false)
				before := refreshTree(t, root)
				index := refreshGit(t, root, "ls-files", "--stage")
				retiredIndex := refreshGit(t, root, "ls-files", "--stage", "--", ".", ":(exclude)"+link)
				parent := filepath.Join(root, filepath.Dir(link))
				if interrupted {
					t.Setenv("REFRESH_RACE_ROOT", root)
					t.Setenv("REFRESH_INTERRUPT_RETIREMENT", "1")
					refreshGitBoundary(t, `case "$*" in *"$REFRESH_RACE_ROOT"*' ls-files --stage -v -z')
  if [ "$REFRESH_INTERRUPT_RETIREMENT" = 1 ] &&
    { [ ! -L "$REFRESH_RACE_ROOT/`+link+`" ] || ! "$REFRESH_REAL_GIT" -C "$REFRESH_RACE_ROOT" ls-files --error-unmatch -- `+link+` >/dev/null 2>&1; }; then
    printf '%s\n' 'interrupted retirement' >&2
    exit 97
  fi
;; esac`)
					delete(before, link)
				} else {
					if err := os.Chmod(parent, 0o555); err != nil {
						t.Fatal(err)
					}
				}
				status, out, stderr := refreshApply(t, "../../..", root)
				if interrupted {
					t.Setenv("REFRESH_INTERRUPT_RETIREMENT", "")
				} else if err := os.Chmod(parent, 0o755); err != nil {
					t.Fatal(err)
				}
				problem := "permission denied"
				if interrupted {
					problem = "interrupted retirement"
				}
				if status == 0 || !strings.Contains(stderr, problem) {
					t.Fatalf("retirement failure: %d %s %s; want %s", status, out, stderr, problem)
				}
				if got := refreshGit(t, root, "ls-files", "--stage"); got != index {
					t.Errorf("failed retirement lost its index entry: %s", got)
				}
				if !maps.Equal(before, refreshTree(t, root)) {
					t.Error("failed retirement changed the worktree beyond its completed unlink")
				}
				if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "removed "+link+"\n" {
					t.Errorf("retirement retry: %d %s %s", status, out, stderr)
				}
				if _, err := os.Lstat(filepath.Join(root, link)); !os.IsNotExist(err) {
					t.Errorf("retirement retry left the obsolete worktree link: %v", err)
				}
				delete(before, link)
				if !maps.Equal(before, refreshTree(t, root)) || refreshGit(t, root, "ls-files", "--stage") != retiredIndex {
					t.Error("retirement retry changed other worktree paths or index entries")
				}
			})
		}
	}
}

// What takes a retired link's place while the index gives its entry up is the project's: the
// refresh leaves it where it stands.
func TestContractProjectRefreshKeepsWhatTakesARetiredLinksPlace(t *testing.T) {
	root, _ := refreshLinkConsumer(t)
	const link = ".agents/rules/dart.md"
	refreshRuleLink(t, root, link, "../../third_party/keroack/infra/.agents/rules/dart.md", true)
	refreshGit(t, root, "commit", "-qm", "a link of a set the project selected")
	t.Setenv("REFRESH_RACE_ROOT", root)
	refreshGitBoundary(t, `case "$*" in *"$REFRESH_RACE_ROOT"*' rm -q '*) rm -f "$REFRESH_RACE_ROOT/`+link+`"; printf foreign > "$REFRESH_RACE_ROOT/`+link+`" ;; esac`)
	status, out, stderr := refreshApply(t, "../../..", root)
	if got, err := os.ReadFile(filepath.Join(root, link)); err != nil || string(got) != "foreign" {
		t.Fatalf("the refresh removed what took the retired link's place: %q, %v (%d %s %s)", got, err, status, out, stderr)
	}
}

func refreshTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" && entry.IsDir() {
			return filepath.SkipDir
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		contents := ""
		if entry.Type()&os.ModeSymlink != 0 {
			contents, err = os.Readlink(path)
		} else if !entry.IsDir() {
			var data []byte
			data, err = os.ReadFile(path)
			contents = string(data)
		}
		if err != nil {
			return err
		}
		files[relative] = fmt.Sprintf("%s %s", info.Mode(), contents)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func refreshUnmerged(t *testing.T, root, name string) {
	t.Helper()
	blob := refreshGit(t, root, "rev-parse", ":.claude/CLAUDE.md")
	command := exec.Command("git", "-C", root, "update-index", "--index-info")
	command.Stdin = strings.NewReader("120000 " + blob + " 1\t" + name + "\n120000 " + blob + " 2\t" + name + "\n")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("unmerged index fixture: %s %v", out, err)
	}
}

func TestContractProjectRefreshApplyPreflightPreservesTreeAndIndex(t *testing.T) {
	for _, test := range []struct {
		name, problem string
		change        func(*testing.T, string, string)
	}{
		{"output symlink", "regular file", func(t *testing.T, root, infra string) {
			os.Remove(filepath.Join(root, "binary"))
			refreshRuleLink(t, root, "binary", "common", false)
		}},
		{"output directory", "regular file", func(t *testing.T, root, infra string) {
			os.Remove(filepath.Join(root, "binary"))
			os.Mkdir(filepath.Join(root, "binary"), 0o755)
		}},
		{"parent symlink", "physical directory", func(t *testing.T, root, infra string) {
			os.Remove(filepath.Join(root, ".claude/CLAUDE.md"))
			os.Remove(filepath.Join(root, ".claude"))
			os.Symlink(t.TempDir(), filepath.Join(root, ".claude"))
		}},
		{"occupied link", "symlink", func(t *testing.T, root, infra string) { refreshWrite(t, root, ".agents/rules/bash.md", "foreign") }},
		{"foreign expected link", "symlink", func(t *testing.T, root, infra string) {
			refreshRuleLink(t, root, ".agents/rules/bash.md", "../../foreign", false)
		}},
		{"symlink support", "core.symlinks=false", func(t *testing.T, root, infra string) { refreshGit(t, root, "config", "core.symlinks", "false") }},
		{"hidden obsolete", "hidden index", func(t *testing.T, root, infra string) {
			refreshRuleLink(t, root, ".agents/rules/dart.md", "../../third_party/keroack/infra/.agents/rules/dart.md", true)
			refreshGit(t, root, "update-index", "--assume-unchanged", ".agents/rules/dart.md")
		}},
		{"skip-worktree obsolete", "hidden index", func(t *testing.T, root, infra string) {
			refreshRuleLink(t, root, ".agents/rules/dart.md", "../../third_party/keroack/infra/.agents/rules/dart.md", true)
			refreshGit(t, root, "update-index", "--skip-worktree", ".agents/rules/dart.md")
		}},
		{"occupied obsolete", "occupied", func(t *testing.T, root, infra string) {
			refreshRuleLink(t, root, ".agents/rules/dart.md", "../../third_party/keroack/infra/.agents/rules/dart.md", true)
			os.Remove(filepath.Join(root, ".agents/rules/dart.md"))
			refreshWrite(t, root, ".agents/rules/dart.md", "foreign")
		}},
		{"occupied obsolete skill", "occupied", func(t *testing.T, root, infra string) {
			refreshRuleLink(t, root, ".agents/skills/retired", "../../third_party/keroack/infra/scaffold/skills/demo/retired", true)
			os.Remove(filepath.Join(root, ".agents/skills/retired"))
			refreshWrite(t, root, ".agents/skills/retired", "foreign")
		}},
		{"incompatible index", "stage-zero Git symlink", func(t *testing.T, root, infra string) {
			refreshWrite(t, root, ".agents/rules/bash.md", "foreign")
			refreshGit(t, root, "add", ".agents/rules/bash.md")
			os.Remove(filepath.Join(root, ".agents/rules/bash.md"))
		}},
		{"unmerged expected link", "stage-zero Git symlink", func(t *testing.T, root, infra string) { refreshUnmerged(t, root, ".agents/rules/bash.md") }},
		{"unmerged obsolete link", "stage-zero tracked path", func(t *testing.T, root, infra string) { refreshUnmerged(t, root, ".agents/rules/dart.md") }},
		{"parent regular file", "physical directory", func(t *testing.T, root, infra string) { refreshWrite(t, root, ".agents", "foreign") }},
		{"hidden expected link", "hidden index", func(t *testing.T, root, infra string) {
			refreshGit(t, root, "update-index", "--assume-unchanged", ".claude/CLAUDE.md")
		}},
		{"indexed link subtree", "incompatible index path", func(t *testing.T, root, infra string) {
			refreshWrite(t, root, ".agents/skills/screenshot/local", "foreign")
			refreshGit(t, root, "add", ".agents/skills/screenshot/local")
			os.RemoveAll(filepath.Join(root, ".agents/skills/screenshot"))
		}},
		{"ignored link", "ignored", func(t *testing.T, root, infra string) {
			refreshWrite(t, root, ".git/info/exclude", ".agents/rules/bash.md\n")
		}},
		{"case conflict", "case-folded", func(t *testing.T, root, infra string) { refreshWrite(t, root, ".agents/rules/Bash.md", "foreign") }},
		{"wrong registration", ".gitmodules", func(t *testing.T, root, infra string) { refreshWrite(t, root, ".gitmodules", "foreign") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, infra := refreshLinkConsumer(t)
			test.change(t, root, infra)
			refreshWrite(t, root, "common", "pending repair")
			index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			before := refreshTree(t, root)
			status, out, stderr := refreshApply(t, "../../..", root)
			if status != 1 || !strings.Contains(out+stderr, test.problem) {
				t.Fatalf("preflight: %d %s %s; want %s", status, out, stderr, test.problem)
			}
			got, _ := os.ReadFile(filepath.Join(root, "common"))
			after, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			if string(got) != "pending repair" || !bytes.Equal(index, after) || !maps.Equal(before, refreshTree(t, root)) {
				t.Fatal("preflight changed files/index")
			}
		})
	}
}

// Git is the existing process boundary between catalog preflight and publication.
// Intercept only that boundary; the engine and all other Git commands run normally.
func refreshGitBoundary(t *testing.T, body string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	refreshWrite(t, directory, "git", "#!/bin/sh\n\"$REFRESH_REAL_GIT\" \"$@\"\nstatus=$?\n[ \"$status\" -eq 0 ] || exit \"$status\"\n"+body+"\nexit \"$status\"\n")
	if err := os.Chmod(filepath.Join(directory, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFRESH_REAL_GIT", git)
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestContractProjectRefreshRefusesPublicationPathRaces(t *testing.T) {
	for _, test := range []struct{ name, mutation string }{
		{"replaced file", `mv "$REFRESH_RACE_ROOT/common" "$REFRESH_RACE_ROOT/previous"; printf foreign > "$REFRESH_RACE_ROOT/common"`},
		{"edited file", `printf foreign > "$REFRESH_RACE_ROOT/common"`},
		{"mode change", `chmod 600 "$REFRESH_RACE_ROOT/common"`},
		{"new file", `printf foreign > "$REFRESH_RACE_ROOT/common"`},
		{"parent symlink", `mv "$REFRESH_RACE_ROOT/generated" "$REFRESH_RACE_ROOT/previous"; ln -s "$REFRESH_RACE_OUTSIDE" "$REFRESH_RACE_ROOT/generated"`},
		{"missing parent symlink", `ln -s "$REFRESH_RACE_OUTSIDE" "$REFRESH_RACE_ROOT/generated"`},
		{"missing parent directory", `mkdir "$REFRESH_RACE_ROOT/generated"`},
		// The probe, in the checkout's scratch, moves back to its own path to finish there.
		{"root replacement", `mv "$REFRESH_RACE_ROOT" "$REFRESH_RACE_ROOT-previous"; mkdir -p "$REFRESH_RACE_ROOT/.cache"; mv "$REFRESH_RACE_ROOT-previous"/.cache/.keroack-symlink-probe-* "$REFRESH_RACE_ROOT/.cache/"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, infra := refreshConsumer(t)
			target := "common"
			refreshWrite(t, root, "common", "pending repair")
			if strings.Contains(test.name, "parent") {
				target = "generated/sub/output"
				registry := strings.Replace(refreshRegistry, `shared = ["common", "binary", ".pre-commit-config.yaml"]`, `shared = ["generated/sub/output", "common", "binary", ".pre-commit-config.yaml"]`, 1)
				refreshWrite(t, infra, "scaffold/templates/registry.toml", registry)
				refreshWrite(t, infra, "scaffold/templates/base/"+target, "managed replacement")
				refreshGit(t, infra, "add", ".")
				refreshGit(t, infra, "commit", "-qm", "nested shared")
				pin := refreshGit(t, infra, "rev-parse", "HEAD")
				refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
				if test.name == "parent symlink" {
					if err := os.Mkdir(filepath.Join(root, "generated"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
			if test.name == "new file" {
				if err := os.Remove(filepath.Join(root, "common")); err != nil {
					t.Fatal(err)
				}
			}
			// Require one missing link so the real-Git capability probe supplies the boundary.
			if err := os.Remove(filepath.Join(root, ".claude/CLAUDE.md")); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			t.Setenv("REFRESH_RACE_ROOT", root)
			t.Setenv("REFRESH_RACE_OUTSIDE", outside)
			index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			refreshGitBoundary(t, "case \"$*\" in *'.keroack-symlink-probe-'*'checkout-index'*) "+test.mutation+" ;; esac")
			status, out, stderr := refreshApply(t, "../../..", root)
			if status != 1 || !strings.Contains(stderr, "publication") {
				t.Fatalf("race accepted: %d %s %s", status, out, stderr)
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) > 0 {
				t.Fatalf("publication escaped: %v %v", entries, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, target)); err == nil && (string(data) == "last\r\nno final newline" || string(data) == "managed replacement") {
				t.Fatal("foreign destination overwritten")
			}
			indexRoot := root
			if test.name == "root replacement" {
				indexRoot += "-previous"
			}
			after, _ := os.ReadFile(filepath.Join(indexRoot, ".git/index"))
			if !bytes.Equal(index, after) {
				t.Fatal("race changed index")
			}
			matches, _ := filepath.Glob(filepath.Join(root, ".keroack-refresh-*"))
			if len(matches) > 0 {
				t.Fatalf("temporary leaked: %v", matches)
			}
		})
	}
}

func TestContractProjectRefreshReportsPartialPublicationAndPreservesForeignLinkRace(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprint(foreign), func(t *testing.T) {
			root, _ := refreshConsumer(t)
			refreshWrite(t, root, "common", "drift")
			// An already correct but unrecorded link needs index reconciliation.
			refreshGit(t, root, "update-index", "--force-remove", ".claude/CLAUDE.md")
			t.Setenv("REFRESH_RACE_ROOT", root)
			if foreign {
				refreshGitBoundary(t, `case "$*" in *"$REFRESH_RACE_ROOT"*'hash-object -w --stdin'*) rm "$REFRESH_RACE_ROOT/.claude/CLAUDE.md"; printf foreign > "$REFRESH_RACE_ROOT/.claude/CLAUDE.md" ;; esac`)
			} else {
				// Refuse the first destination index mutation after managed files have published.
				git, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				refreshWrite(t, dir, "git", "#!/bin/sh\ncase \"$*\" in *.keroack-symlink-probe-*) ;; *\"$REFRESH_RACE_ROOT\"*'update-index --add'*) echo publication-injected-failure >&2; exit 77 ;; esac\nexec \"$REFRESH_REAL_GIT\" \"$@\"\n")
				os.Chmod(filepath.Join(dir, "git"), 0o755)
				t.Setenv("REFRESH_REAL_GIT", git)
				t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
			status, out, stderr := refreshApply(t, "../../..", root)
			if status != 1 || !strings.Contains(out, "refreshed common") || !strings.Contains(stderr, "partial changes may remain") {
				t.Fatalf("partial failure: %d %s %s", status, out, stderr)
			}
			if !foreign && !strings.Contains(stderr, "publication-injected-failure") {
				t.Fatalf("lost original error: %s", stderr)
			}
			if got, _ := os.ReadFile(filepath.Join(root, "common")); string(got) != "last\r\nno final newline" {
				t.Fatalf("claimed rollback: %q", got)
			}
			if foreign {
				if got, err := os.ReadFile(filepath.Join(root, ".claude/CLAUDE.md")); err != nil || string(got) != "foreign" {
					t.Fatalf("foreign raced occupant removed: %q %v", got, err)
				}
			}
			matches, _ := filepath.Glob(filepath.Join(root, ".keroack-refresh-*"))
			if len(matches) > 0 {
				t.Fatalf("temporary leaked: %v", matches)
			}
		})
	}
}

func TestContractProjectRefreshAppliesMarkerOnlyScope(t *testing.T) {
	root, _ := refreshConsumer(t)
	for _, name := range []string{"common", "binary", "explicit", "component", "AGENTS.md", "setup.sh", ".envrc", ".pre-commit-config.yaml", ".keroack/agents.md", "original.txt"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	refreshWrite(t, root, ".keroack/project.toml", "[project]\nschema = 1\nname = \"demo\"\n")
	refreshGit(t, root, "rm", "-qf", "--", "alpha.toml", "zeta.toml")
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("marker-only apply: %d %s %s", status, out, stderr)
	}
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("marker-only clean: %d %s %s", status, out, stderr)
	}
	for _, name := range []string{"application.lock", ".keroack/agents.md", ".codex/config.toml", ".vscode/settings.json"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("initialized once-owned %s", name)
		}
	}
}

func TestProjectRefreshHookHelper(t *testing.T) {
	root := os.Getenv("KEROACK_REFRESH_HOOK_ROOT")
	if root == "" {
		t.Skip("runs inside the consumer's pre-commit hook")
	}
	status, out, stderr := refreshApply(t, os.Getenv("KEROACK_REFRESH_HOOK_INFRA"), root)
	fmt.Fprint(os.Stderr, out, stderr)
	os.Exit(status)
}

func TestContractProjectRefreshStagesIntoItsOwnHooksIndex(t *testing.T) {
	for _, test := range []struct {
		name, index string
		commit      []string
		stage       bool
	}{
		{"plain", `^index$`, []string{"commit", "-qm", "x"}, true},
		{"all", `^index\.lock$`, []string{"commit", "-qam", "x"}, false},
		{"paths", `^next-index-[0-9]+\.lock$`, []string{"commit", "-qm", "x", "--", "original.txt"}, false},
		{"amend", `^index$`, []string{"commit", "--amend", "-qm", "x"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, _ := refreshConsumer(t)
			refreshGit(t, root, "update-index", "--force-remove", ".claude/CLAUDE.md")
			refreshGit(t, root, "commit", "-qm", "base")
			infra, err := filepath.Abs("../../..")
			if err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(t.TempDir(), "hook-index")
			t.Setenv("KEROACK_REFRESH_HOOK_ROOT", root)
			t.Setenv("KEROACK_REFRESH_HOOK_INFRA", infra)
			t.Setenv("KEROACK_REFRESH_HOOK_BINARY", os.Args[0])
			t.Setenv("KEROACK_REFRESH_HOOK_INDEX", record)
			refreshWrite(t, root, ".git/hooks/pre-commit", "#!/bin/sh\nprintf '%s\\n' \"$GIT_INDEX_FILE\" > \"$KEROACK_REFRESH_HOOK_INDEX\"\nexec \"$KEROACK_REFRESH_HOOK_BINARY\" -test.run='^TestProjectRefreshHookHelper$'\n")
			if err := os.Chmod(filepath.Join(root, ".git/hooks/pre-commit"), 0o755); err != nil {
				t.Fatal(err)
			}
			refreshWrite(t, root, "original.txt", "changed")
			if test.stage {
				refreshGit(t, root, "add", "original.txt")
			}
			refreshGit(t, root, test.commit...)
			if got := refreshGit(t, root, "ls-tree", "HEAD", "--", ".claude/CLAUDE.md"); !strings.HasPrefix(got, "120000 blob ") {
				t.Errorf("commit did not include the refreshed link: %q", got)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			index := strings.TrimSpace(string(data))
			if !filepath.IsAbs(index) {
				index = filepath.Join(root, index)
			}
			if filepath.Dir(index) != filepath.Join(root, ".git") || !regexp.MustCompile(test.index).MatchString(filepath.Base(index)) {
				t.Errorf("hook index %q is not the root's %s", index, test.index)
			}
		})
	}
}

func TestContractProjectRefreshUsesOnlyItsRootsRepository(t *testing.T) {
	for _, test := range []struct {
		variables []string
		removePin bool
		linkIndex bool
	}{
		{[]string{"GIT_DIR"}, false, false},
		{[]string{"GIT_WORK_TREE"}, false, false},
		{[]string{"GIT_DIR", "GIT_WORK_TREE"}, false, false},
		{[]string{"GIT_INDEX_FILE"}, false, false},
		{[]string{"GIT_COMMON_DIR"}, false, false},
		{[]string{"GIT_OBJECT_DIRECTORY"}, false, false},
		{[]string{"GIT_INDEX_FILE"}, true, false},
		{[]string{"GIT_INDEX_FILE"}, false, true},
		{nil, false, false},
	} {
		variables := test.variables
		name := strings.Join(variables, "+")
		if test.removePin {
			name += "+without pin"
		}
		if test.linkIndex {
			name += "+symlink"
		}
		if len(variables) == 0 {
			name = "no repository"
		}
		t.Run(name, func(t *testing.T) {
			if len(variables) == 0 {
				root := t.TempDir()
				refreshSources(t, root)
				refreshOutputs(t, root, true)
				if status, out, stderr := refreshApply(t, root, root); status != 0 || out != "" || stderr != "" {
					t.Fatalf("refresh without either Git context: %d %s %s", status, out, stderr)
				}
				return
			}
			t.Setenv("GIT_AUTHOR_DATE", "2000-01-01T00:00:00Z")
			t.Setenv("GIT_COMMITTER_DATE", "2000-01-01T00:00:00Z")
			root, _ := refreshLinkConsumer(t)
			other, _ := refreshLinkConsumer(t)
			const obsolete = ".agents/rules/dart.md"
			const selected = ".agents/rules/bash.md"
			if pin := refreshGit(t, root, "ls-files", "--stage", "--", "third_party/keroack/infra"); pin != refreshGit(t, other, "ls-files", "--stage", "--", "third_party/keroack/infra") {
				t.Fatal("checkouts must have the same pin")
			}
			for _, checkout := range []string{root, other} {
				if status, out, stderr := refreshApply(t, "../../..", checkout); status != 0 {
					t.Fatalf("selected links: %d %s %s", status, out, stderr)
				}
				refreshRuleLink(t, checkout, obsolete, "../../third_party/keroack/infra/.agents/rules/dart.md", true)
			}
			entry := refreshGit(t, root, "ls-files", "--stage", "--", selected)
			blob := strings.Fields(entry)[1]
			target, err := os.Readlink(filepath.Join(root, selected))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(root, selected)); err != nil {
				t.Fatal(err)
			}
			refreshGit(t, root, "rm", "-q", "--cached", "--", selected)
			if err := os.Remove(filepath.Join(root, ".git/objects", blob[:2], blob[2:])); err != nil {
				t.Fatal(err)
			}
			if test.removePin {
				refreshGit(t, other, "update-index", "--force-remove", "third_party/keroack/infra")
			}
			indexPath := filepath.Join(other, ".git/index")
			if test.linkIndex {
				linked := filepath.Join(root, ".git/hook-index")
				if err := os.Symlink(indexPath, linked); err != nil {
					t.Fatal(err)
				}
				indexPath = linked
			}
			tree := refreshTree(t, other)
			index, err := os.ReadFile(filepath.Join(other, ".git/index"))
			if err != nil {
				t.Fatal(err)
			}
			var status int
			var out, stderr string
			t.Run("refresh", func(t *testing.T) {
				for _, variable := range variables {
					value := other
					switch variable {
					case "GIT_DIR", "GIT_COMMON_DIR":
						value = filepath.Join(other, ".git")
					case "GIT_INDEX_FILE":
						value = indexPath
					case "GIT_OBJECT_DIRECTORY":
						value = filepath.Join(other, ".git/objects")
					}
					t.Setenv(variable, value)
				}
				status, out, stderr = refreshApply(t, "../../..", root)
				if len(variables) == 1 && variables[0] == "GIT_INDEX_FILE" && !test.removePin {
					if status, out, stderr := refreshRun(t, "../../..", root); status != 0 || out != "" || stderr != "" {
						t.Errorf("clean check with a foreign index: %d %s %s", status, out, stderr)
					}
				}
			})
			if status != 0 {
				t.Errorf("refresh with a foreign Git environment: %d %s %s", status, out, stderr)
			}
			if _, err := os.Lstat(filepath.Join(root, obsolete)); !os.IsNotExist(err) {
				t.Errorf("root kept its obsolete worktree link: %v", err)
			}
			if got := refreshGit(t, root, "ls-files", "--stage", "--", obsolete); got != "" {
				t.Errorf("root kept its obsolete index entry: %q", got)
			}
			if got, err := os.Readlink(filepath.Join(root, selected)); err != nil || got != target {
				t.Errorf("root did not restore its selected worktree link: %q %v", got, err)
			}
			if got := refreshGit(t, root, "ls-files", "--stage", "--", selected); got != entry {
				t.Errorf("root did not restore its selected index entry: %q, want %q", got, entry)
			}
			command := exec.Command("git", "-C", root, "cat-file", "-e", blob)
			if output, err := command.CombinedOutput(); err != nil {
				t.Errorf("root is missing its selected link's blob: %v %s", err, output)
			}
			after, err := os.ReadFile(filepath.Join(other, ".git/index"))
			if err != nil || !bytes.Equal(index, after) || !maps.Equal(tree, refreshTree(t, other)) {
				t.Errorf("other checkout changed: %v", err)
			}
		})
	}
}

func TestContractProjectRefreshRefusesARootThatIsNotItsRepositorysTopLevel(t *testing.T) {
	for _, name := range []string{"below another repository", "worktree elsewhere"} {
		t.Run(name, func(t *testing.T) {
			root, _ := refreshConsumer(t)
			other := t.TempDir()
			indexRoot := root
			if name == "below another repository" {
				tree := refreshGit(t, root, "write-tree")
				child := filepath.Join(other, "child")
				if err := os.Rename(root, child); err != nil {
					t.Fatal(err)
				}
				root = child
				if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(other, ".git")); err != nil {
					t.Fatal(err)
				}
				indexRoot = other
				refreshGit(t, other, "read-tree", "--empty")
				refreshGit(t, other, "read-tree", "--prefix=child/", tree)
				refreshGit(t, other, "update-index", "--force-remove", "child/.claude/CLAUDE.md")
			} else {
				refreshGit(t, root, "update-index", "--force-remove", ".claude/CLAUDE.md")
				refreshGit(t, root, "config", "core.worktree", other)
			}
			if err := os.Remove(filepath.Join(root, ".claude/CLAUDE.md")); err != nil {
				t.Fatal(err)
			}
			index, err := os.ReadFile(filepath.Join(indexRoot, ".git/index"))
			if err != nil {
				t.Fatal(err)
			}
			tree, otherTree := refreshTree(t, root), refreshTree(t, other)
			status, out, stderr := refreshApply(t, "../../..", root)
			if status != 1 || !strings.Contains(stderr, "must be the top level of its own Git repository") {
				t.Errorf("root's Git top level was not refused: %d %s %s", status, out, stderr)
			}
			after, err := os.ReadFile(filepath.Join(indexRoot, ".git/index"))
			if err != nil || !bytes.Equal(index, after) {
				t.Errorf("refusal changed the index: %v", err)
			}
			if !maps.Equal(tree, refreshTree(t, root)) || !maps.Equal(otherTree, refreshTree(t, other)) {
				t.Error("refusal wrote to a worktree")
			}
			if name == "below another repository" {
				if got := refreshGit(t, other, "ls-files", "--", ".claude/CLAUDE.md"); got != "" {
					t.Errorf("outer index gained the root's managed link: %q", got)
				}
			} else if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
				t.Errorf("other worktree is no longer empty: %v %v", entries, err)
			}
		})
	}
}

func TestContractProjectRefreshReadsRecordedLinksOnlyFromItsRootsRepository(t *testing.T) {
	root, _ := refreshLinkConsumer(t)
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("selected links: %d %s %s", status, out, stderr)
	}
	const obsolete = ".agents/rules/dart.md"
	refreshRuleLink(t, root, obsolete, "../../third_party/keroack/infra/.agents/rules/dart.md", true)
	other := t.TempDir()
	refreshGit(t, other, "init", "-q")
	t.Run("refresh", func(t *testing.T) {
		t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(other, ".git/objects"))
		if status, out, stderr := refreshRun(t, "../../..", root); status != 1 || !strings.Contains(out, obsolete+" is an obsolete managed link") || stderr != "" {
			t.Errorf("recorded-link check read the foreign object store: %d %s %s", status, out, stderr)
		}
		if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
			t.Errorf("recorded-link retirement read the foreign object store: %d %s %s", status, out, stderr)
		}
	})
	if _, err := os.Lstat(filepath.Join(root, obsolete)); !os.IsNotExist(err) {
		t.Errorf("root kept its obsolete worktree link: %v", err)
	}
	if got := refreshGit(t, root, "ls-files", "--stage", "--", obsolete); got != "" {
		t.Errorf("root kept its obsolete index entry: %q", got)
	}
}

func TestContractProjectRefreshDoesNotTakeAGitFailureForAbsence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not a git repository")
	refreshSources(t, root)
	refreshOutputs(t, root, true)
	refreshWrite(t, root, ".git", "garbage")
	if status, out, stderr := refreshRun(t, root, root); status != 1 || !strings.Contains(stderr, "listing the tracked files") {
		t.Fatalf("Git failure was taken for absence: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshTakesAGitDirectoryWithoutHeadForNone(t *testing.T) {
	outer := filepath.Join(t.TempDir(), "outer")
	root := filepath.Join(outer, "root")
	refreshSources(t, root)
	refreshOutputs(t, root, true)
	if err := os.Mkdir(filepath.Join(outer, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if status, out, stderr := refreshRun(t, root, root); status != 0 || out != "" || stderr != "" {
		t.Fatalf("refresh without a Git HEAD: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectCreateReadsItsOwnPinUnderAForeignIndex(t *testing.T) {
	t.Setenv("UV_CACHE_DIR", t.TempDir())
	source := creationSource(t)
	root := t.TempDir()
	refreshGit(t, root, "init", "-q", "-b", "main")
	refreshWrite(t, root, ".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n")
	commit := refreshGit(t, source, "rev-parse", "HEAD")
	refreshGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", "keroack/infra", "--", source, "third_party/keroack/infra")
	refreshWrite(t, root, ".gitmodules", "[submodule \"keroack/infra\"]\npath = \"third_party/keroack/infra\"\nurl = \"https://github.com/keroack/infra.git\"\n")
	refreshGit(t, root, "add", "--", ".keroack/project.toml", ".gitmodules")
	if got := refreshGit(t, root, "rev-parse", ":third_party/keroack/infra"); got != commit {
		t.Fatalf("staged pin: %s want %s", got, commit)
	}
	other := t.TempDir()
	refreshGit(t, other, "init", "-q")
	refreshWrite(t, other, "unrelated.txt", "staged")
	refreshGit(t, other, "add", "unrelated.txt")
	if pin := refreshGit(t, other, "ls-files", "--stage", "--", "third_party/keroack/infra"); pin != "" {
		t.Fatalf("foreign checkout must lack the pin: %s", pin)
	}
	index, err := os.ReadFile(filepath.Join(other, ".git/index"))
	if err != nil {
		t.Fatal(err)
	}
	tree := refreshTree(t, other)
	t.Run("create", func(t *testing.T) {
		t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git/index"))
		if status, out, stderr := creationRun(t, source, root, "demo"); status != 0 {
			t.Errorf("creation read the foreign pin: %d %s %s", status, out, stderr)
		}
	})
	after, err := os.ReadFile(filepath.Join(other, ".git/index"))
	if err != nil || !bytes.Equal(index, after) || !maps.Equal(tree, refreshTree(t, other)) {
		t.Errorf("creation changed the other checkout: %v", err)
	}
	if pin := refreshGit(t, root, "ls-files", "--stage", "--", "third_party/keroack/infra"); pin != "160000 "+commit+" 0\tthird_party/keroack/infra" {
		t.Errorf("creation did not keep its own pin: %s", pin)
	}
	if status, out, stderr := refreshRun(t, source, root); status != 0 {
		t.Errorf("initialized check: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshChecksManagedIndexAndRespectsHookIndex(t *testing.T) {
	root, _ := refreshConsumer(t)
	refreshGit(t, root, "update-index", "--force-remove", ".claude/CLAUDE.md")
	regularIndex, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	alternate := filepath.Join(root, ".git/hook-index")
	if err := os.WriteFile(alternate, regularIndex, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_INDEX_FILE", alternate)
	if status, out, stderr := refreshRun(t, "../../..", root); status != 1 || !strings.Contains(out, ".claude/CLAUDE.md") {
		t.Fatalf("unrecorded managed link check: %d %s %s", status, out, stderr)
	}
	afterCheck, _ := os.ReadFile(alternate)
	if !bytes.Equal(regularIndex, afterCheck) {
		t.Fatal("check changed alternate index")
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("hook-index repair: %d %s %s", status, out, stderr)
	}
	after, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	if !bytes.Equal(regularIndex, after) {
		t.Fatal("repair changed unrelated real index")
	}
	if got := refreshGit(t, root, "ls-files", "--stage", "--", ".claude/CLAUDE.md"); !strings.HasPrefix(got, "120000 ") {
		t.Fatalf("hook index not repaired: %s", got)
	}
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("hook-index clean check: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshPreservesForeignProbeDirectory(t *testing.T) {
	root, _ := refreshConsumer(t)
	if err := os.Remove(filepath.Join(root, ".claude/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "probe-path")
	t.Setenv("REFRESH_PROBE_PATH_LOG", log)
	refreshGitBoundary(t, `case "$*" in *'.keroack-symlink-probe-'*'checkout-index'*)
 printf '%s' "$4" > "$REFRESH_PROBE_PATH_LOG"
 mv "$4" "$4-owned"
 mkdir "$4"
 printf foreign > "$4/foreign"
 ln -s managed-symlink-target "$4/managed-link"
 ;; esac`)
	status, out, stderr := refreshApply(t, "../../..", root)
	if status != 1 || !strings.Contains(stderr, "probe") {
		t.Fatalf("replaced probe accepted: %d %s %s", status, out, stderr)
	}
	probe, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	// Both are test-owned paths; production must preserve the replacement directory.
	t.Cleanup(func() { os.RemoveAll(string(probe)); os.RemoveAll(string(probe) + "-owned") })
	if got, err := os.ReadFile(filepath.Join(string(probe), "foreign")); err != nil || string(got) != "foreign" {
		t.Fatalf("cleanup removed foreign temporary occupant: %q %v", got, err)
	}
}

func TestContractProjectRefreshDropsDeletedObsoleteLinksWithoutRecreatingParents(t *testing.T) {
	root, infra := refreshConsumer(t)
	refreshWrite(t, infra, "scaffold/templates/registry.toml", refreshRegistry+"\n[links.obsolete]\nrules = [\"dart\"]\n")
	refreshGit(t, infra, "add", ".")
	refreshGit(t, infra, "commit", "-qm", "known rule")
	pin := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
	refreshRuleLink(t, root, ".qwen/rules/dart.md", "../../third_party/keroack/infra/.qwen/rules/dart.md", true)
	refreshGit(t, root, "commit", "-qm", "obsolete rule")
	if err := os.RemoveAll(filepath.Join(root, ".qwen")); err != nil {
		t.Fatal(err)
	}
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || !strings.Contains(out, "removed .qwen/rules/dart.md") {
		t.Fatalf("deleted obsolete link: %d %s %s", status, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(root, ".qwen")); !os.IsNotExist(err) {
		t.Fatal("obsolete cleanup recreated absent parent")
	}
	if got := refreshGit(t, root, "ls-files", "--", ".qwen/rules/dart.md"); got != "" {
		t.Fatalf("obsolete index entry remains: %s", got)
	}
}

func TestContractProjectRefreshRematerializesWindowsDirectoryLinksThroughGit(t *testing.T) {
	root, _ := refreshLinkConsumer(t)
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 {
		t.Fatalf("initial links: %d %s %s", status, out, stderr)
	}
	index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	probes := t.TempDir()
	// The existing shell recognizes Git for Windows by cygpath availability.
	refreshWrite(t, probes, "cygpath", "#!/bin/sh\nexit 0\n")
	os.Chmod(filepath.Join(probes, "cygpath"), 0o755)
	t.Setenv("PATH", probes+string(os.PathListSeparator)+os.Getenv("PATH"))
	log := filepath.Join(probes, "materializations")
	t.Setenv("REFRESH_DIRECTORY_LOG", log)
	t.Setenv("REFRESH_RACE_ROOT", root)
	refreshGitBoundary(t, `case "$*" in *"$REFRESH_RACE_ROOT"*'checkout-index -- '*) printf '%s\n' "$*" >> "$REFRESH_DIRECTORY_LOG" ;; esac`)
	if status, out, stderr := refreshApply(t, "../../..", root); status != 0 || out != "" {
		t.Fatalf("directory repair: %d %s %s", status, out, stderr)
	}
	data, err := os.ReadFile(log)
	if err != nil || strings.Count(string(data), "checkout-index") != 2 || !strings.Contains(string(data), ".claude/skills/screenshot") || !strings.Contains(string(data), ".agents/skills/screenshot") {
		t.Fatalf("directory links were not rematerialized through Git: %q %v", data, err)
	}
	after, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	if !bytes.Equal(index, after) {
		t.Fatal("directory rematerialization changed index")
	}
}

func TestContractProjectRefreshRefusesSuffixChangesDuringRendering(t *testing.T) {
	root, infra := refreshConsumer(t)
	refreshWrite(t, root, "common", "pending repair")
	t.Setenv("REFRESH_RACE_ROOT", root)
	t.Setenv("REFRESH_SUFFIX_BLOB", refreshGit(t, infra, "rev-parse", "HEAD:scaffold/agents/base.md"))
	refreshGitBoundary(t, `case "$*" in *"cat-file blob $REFRESH_SUFFIX_BLOB") printf '\nFOREIGN-SUFFIX\n' >> "$REFRESH_RACE_ROOT/.envrc" ;; esac`)
	index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	status, out, stderr := refreshApply(t, "../../..", root)
	if status != 1 || !strings.Contains(stderr, ".envrc") {
		t.Fatalf("raced suffix accepted: %d %s %s", status, out, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, ".envrc")); !bytes.HasSuffix(got, []byte("\nFOREIGN-SUFFIX\n")) {
		t.Fatalf("project suffix was overwritten: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "common")); string(got) != "pending repair" {
		t.Fatal("suffix preflight failure published other files")
	}
	after, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	if !bytes.Equal(index, after) {
		t.Fatal("suffix preflight failure changed index")
	}
}

func TestContractProjectRefreshPreflightsCombinedFileAndLinkCatalog(t *testing.T) {
	for _, name := range []string{"file link collision", "file link prefix", "link case collision", "duplicate links"} {
		t.Run(name, func(t *testing.T) {
			root, infra := refreshLinkConsumer(t)
			registry, err := os.ReadFile(filepath.Join(infra, "scaffold/templates/registry.toml"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(registry)
			switch name {
			case "file link collision":
				text = strings.Replace(text, `shared = ["common",`, `shared = [".claude/CLAUDE.md", "common",`, 1)
				refreshWrite(t, infra, "scaffold/templates/base/.claude/CLAUDE.md", "file")
			case "file link prefix":
				text = strings.Replace(text, `shared = ["common",`, `shared = [".agents/skills/screenshot/local", "common",`, 1)
				refreshWrite(t, infra, "scaffold/templates/base/.agents/skills/screenshot/local", "file")
			case "link case collision":
				text = strings.Replace(text, `rules = ["bash"]`, `rules = ["bash", "Bash"]`, 1)
			case "duplicate links":
				text = strings.Replace(text, `rules = ["bash"]`, `rules = ["bash", "bash"]`, 1)
			}
			refreshWrite(t, infra, "scaffold/templates/registry.toml", text)
			refreshGit(t, infra, "add", ".")
			refreshGit(t, infra, "commit", "-qm", "catalog case")
			pin := refreshGit(t, infra, "rev-parse", "HEAD")
			refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
			refreshWrite(t, root, "common", "pending repair")
			before := refreshTree(t, root)
			index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			status, out, stderr := refreshApply(t, "../../..", root)
			if name == "duplicate links" {
				if status != 0 {
					t.Fatalf("repeated declaration: %d %s %s", status, out, stderr)
				}
				if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
					t.Fatalf("repeated link check: %d %s %s", status, out, stderr)
				}
			} else {
				if status != 1 || !strings.Contains(stderr, "collision") {
					t.Fatalf("catalog collision: %d %s %s", status, out, stderr)
				}
				after, _ := os.ReadFile(filepath.Join(root, ".git/index"))
				if !maps.Equal(before, refreshTree(t, root)) || !bytes.Equal(index, after) {
					t.Fatal("catalog preflight changed tree/index")
				}
			}
		})
	}
}

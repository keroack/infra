package contract_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

var repoConSkills = map[string]bool{
	"a11y-debugging":                            true,
	"agents-sdk":                                true,
	"android-cli":                               true,
	"cf-cli":                                    true,
	"chrome-devtools":                           true,
	"chrome-extensions":                         true,
	"cloudflare":                                true,
	"cloudflare-email-service":                  true,
	"cloudflare-one":                            true,
	"dart-add-unit-test":                        true,
	"dart-build-cli-app":                        true,
	"dart-collect-coverage":                     true,
	"dart-fix-runtime-errors":                   true,
	"dart-generate-test-mocks":                  true,
	"dart-migrate-to-checks-package":            true,
	"dart-resolve-package-conflicts":            true,
	"dart-run-static-analysis":                  true,
	"dart-setup-ffi-assets":                     true,
	"dart-use-doc-examples":                     true,
	"dart-use-ffigen":                           true,
	"dart-use-path-package":                     true,
	"dart-use-pattern-matching":                 true,
	"dart-use-primary-constructors":             true,
	"dart-write-documentation":                  true,
	"debug-optimize-lcp":                        true,
	"draft-goal":                                false,
	"durable-objects":                           true,
	"fastapi-router-py":                         true,
	"flutter-add-integration-test":              true,
	"flutter-add-widget-preview":                true,
	"flutter-add-widget-test":                   true,
	"flutter-apply-architecture-best-practices": true,
	"flutter-build-responsive-layout":           true,
	"flutter-fix-layout-issues":                 true,
	"flutter-implement-json-serialization":      true,
	"flutter-setup-declarative-routing":         true,
	"flutter-setup-localization":                true,
	"flutter-use-http-package":                  true,
	"flutter-visual-inspection":                 true,
	"frameworks-on-cloudflare":                  true,
	"gateway-workers":                           true,
	"grill-me":                                  false,
	"grilling":                                  true,
	"memory-leak-debugging":                     true,
	"modern-web-guidance":                       true,
	"playwright-cli":                            true,
	"pydantic-models-py":                        true,
	"stripe-best-practices":                     true,
	"stripe-docs":                               true,
	"tailscale":                                 true,
	"troubleshooting":                           true,
	"turnstile-spin":                            true,
	"web-perf":                                  true,
	"workers-best-practices":                    true,
	"workers-development":                       true,
	"workers-profiling":                         true,
	"wrangler":                                  true,
}

var repoConInfraLocalSkills = map[string]bool{
	"sync-upstream-skills": false,
}

var repoConInfraWorkflowSkills = []string{
	"draft-goal",
	"grill-me",
	"grilling",
}

var repoConRulePaths = map[string][]string{
	"bash.md": {"**/*.sh"},
	"dart.md": {"**/*.dart"},
	"dart-pub.md": {
		"**/pubspec.yaml",
		"**/pubspec.lock",
		"**/analysis_options.yaml",
		"**/build.yaml",
	},
	"flutter.md": {
		"**/*.dart",
		"**/android/**/*.kt",
		"**/ios/**/*.swift",
		"**/linux/**/*.cc",
		"**/macos/**/*.swift",
		"**/windows/**/*.cpp",
	},
	"flutter-hot-reload.md": {"**/lib/**/*.dart"},
	"flutter-pub.md": {
		"**/pubspec.yaml",
		"**/pubspec.lock",
		"**/analysis_options.yaml",
		"**/build.yaml",
		"**/l10n.yaml",
		"**/*.arb",
	},
	"powershell.md": {"**/*.ps1", "**/*.psm1", "**/*.psd1"},
	"python.md":     {"**/*.py"},
	"python-uv.md":  {"**/pyproject.toml", "**/uv.lock"},
}

var repoConRuleDescriptions = map[string]string{
	"bash.md":     "Apply Bash conventions to changed shell scripts.",
	"dart.md":     "Apply Dart conventions to governed Dart and Flutter code.",
	"dart-pub.md": "Apply Pub and manifest conventions to pubspec, analysis_options, and build.yaml.",
	"flutter.md":  "Apply Flutter addendum conventions to Flutter application work.",
	"flutter-hot-reload.md": "Proactively connect to running Dart/Flutter apps and trigger hot reload " +
		"or hot restart upon editing .dart files under lib/.",
	"flutter-pub.md": "Apply Flutter Pub and manifest conventions to pubspec, l10n, and build files.",
	"powershell.md":  "Apply PowerShell conventions to changed PowerShell scripts and manifests.",
	"python.md":      "Apply Python conventions to changed Python code.",
	"python-uv.md":   "Apply uv conventions to pyproject.toml and uv.lock.",
}

func repoConProviderProjections() map[string]string {
	out := map[string]string{
		".claude/CLAUDE.md":                   "../AGENTS.md",
		".claude/rules/bash.md":               "../../.agents/rules/bash.md",
		".claude/rules/dart.md":               "../../.agents/rules/dart.md",
		".claude/rules/dart-pub.md":           "../../.agents/rules/dart-pub.md",
		".claude/rules/flutter.md":            "../../.agents/rules/flutter.md",
		".claude/rules/flutter-hot-reload.md": "../../.agents/rules/flutter-hot-reload.md",
		".claude/rules/flutter-pub.md":        "../../.agents/rules/flutter-pub.md",
		".claude/rules/powershell.md":         "../../.agents/rules/powershell.md",
		".claude/rules/python.md":             "../../.agents/rules/python.md",
		".claude/rules/python-uv.md":          "../../.agents/rules/python-uv.md",
	}
	for _, name := range repoConMapKeysSorted(repoConInfraLocalSkills) {
		out[".claude/skills/"+name] = "../../.agents/skills/" + name
	}
	for _, name := range repoConInfraWorkflowSkills {
		out[".agents/skills/"+name] = "../../scaffold/skills/keroack/" + name
		out[".claude/skills/"+name] = "../../scaffold/skills/keroack/" + name
	}
	// Qwen Code reads the same rules through its own links.
	qwenRules := map[string]string{}
	for link, target := range out {
		if strings.HasPrefix(link, ".claude/rules/") {
			qwenRules[strings.Replace(link, ".claude/", ".qwen/", 1)] = target
		}
	}
	for link, target := range qwenRules {
		out[link] = target
	}
	return out
}

const repoConDraftGoalTerminals = "\r\n(A) Completion: done." +
	"\r\n(B) Blocked: terminal handoff." +
	"\r\n(C) Override: external override.\r\n"

// The sections every AGENTS.md shares, in order: whole sections from scaffold/agents/base.md.
var repoConSharedSections = []string{
	"Authorization and secrets",
	"Change conventions",
	"Native first",
	"Source clarity",
	"Test-driven development",
	"Polymorphism",
	"Lean by design",
	"Request and workflow handling",
	"Validation policy",
	"Versioning",
}

const repoConAgyHookVar = "KAGENTS_AGY_HOOK"

type repoConAgyEventSpec struct {
	words   string
	allowed map[string]any
}

var repoConAgyEvents = map[string]repoConAgyEventSpec{
	"PreToolUse":    {words: "pretool antigravity", allowed: map[string]any{"decision": "allow"}},
	"PreInvocation": {words: "invocation antigravity", allowed: map[string]any{}},
}

const repoConHookScript = "test -e .git || { echo keroack hook: the session must start at the top level of its " +
	"checkout\\; refused >&2; exit 1; }; exec /bin/bash .agents/hooks/run.sh codex"

type repoConHookShellSpec struct {
	key   string
	flags []string
}

// Each shell Codex may start a project hook with: the hooks.json key it reads, then its flags.
var repoConHookShells = []struct {
	name string
	spec repoConHookShellSpec
}{
	{name: "sh", spec: repoConHookShellSpec{key: "command", flags: []string{"-c"}}},
	{name: "bash", spec: repoConHookShellSpec{key: "command", flags: []string{"-c"}}},
	{name: "dash", spec: repoConHookShellSpec{key: "command", flags: []string{"-c"}}},
	{name: "zsh", spec: repoConHookShellSpec{key: "command", flags: []string{"-c"}}},
	{name: "fish", spec: repoConHookShellSpec{key: "command", flags: []string{"-c"}}},
	{name: "powershell", spec: repoConHookShellSpec{key: "commandWindows", flags: []string{"-NoProfile", "-Command"}}},
}

var (
	repoConFrontmatterRe       = regexp.MustCompile(`(?s)\A---\n(.*?)\n---\n`)
	repoConAgentHeadingBytesRe = regexp.MustCompile(`(?m)^## ([^\r\n]+)(?:\r?\n|\z)`)
	repoConH2HeadingRe         = regexp.MustCompile(`(?m)^## (.+)$`)
	repoConAnyHeadingRe        = regexp.MustCompile(`(?m)^#`)
	repoConNeverChangeStateRe  = regexp.MustCompile(`\bNever change\b[^.]*\bproject state\b`)
	repoConNeverActivateGoalRe = regexp.MustCompile(`\bNever\b[^.]*\bactivate\b[^.]*\bgoal\b`)
)

func repoConFrontmatter(t testing.TB, content, identifier string) (map[string]any, string) {
	t.Helper()
	loc := repoConFrontmatterRe.FindStringSubmatchIndex(content)
	if loc == nil {
		t.Fatalf("%s: missing YAML frontmatter", identifier)
	}
	var meta map[string]any
	if err := yaml.Unmarshal([]byte(content[loc[2]:loc[3]]), &meta); err != nil {
		t.Fatalf("%s: unmarshal frontmatter: %v", identifier, err)
	}
	return meta, content[loc[1]:]
}

func repoConAgentGuidanceSection(content []byte, heading string) ([]byte, error) {
	matches := repoConAgentHeadingBytesRe.FindAllSubmatchIndex(content, -1)
	var sections [][]byte
	for i, m := range matches {
		if string(content[m[2]:m[3]]) == heading {
			end := len(content)
			if i+1 < len(matches) {
				end = matches[i+1][0]
			}
			sections = append(sections, content[m[0]:end])
		}
	}
	if len(sections) != 1 {
		return nil, fmt.Errorf("heading %q appeared %d times, want 1", heading, len(sections))
	}
	return sections[0], nil
}

func repoConCheckAgentGuidanceSectionMatches(root, consumer []byte, heading string) error {
	rootSec, err := repoConAgentGuidanceSection(root, heading)
	if err != nil {
		return err
	}
	consumerSec, err := repoConAgentGuidanceSection(consumer, heading)
	if err != nil {
		return err
	}
	if !bytes.Equal(consumerSec, rootSec) {
		return fmt.Errorf("heading %q bytes differ between root and consumer", heading)
	}
	return nil
}

type repoConDraftGoalResult struct {
	CharacterCount *int     `json:"character_count"`
	Valid          bool     `json:"valid"`
	Errors         []string `json:"errors"`
}

func repoConRequirePython(t testing.TB) string {
	t.Helper()
	if p, err := exec.LookPath("python3"); err == nil && p != "" {
		return p
	}
	return infratest.RequireExecutable(t, "python", "python3 is not installed")
}

func repoConRunDraftGoalValidator(t testing.TB, raw []byte) (infratest.CmdResult, repoConDraftGoalResult) {
	t.Helper()
	python := repoConRequirePython(t)
	validator := infratest.RepoPath(t, "scaffold", "skills", "keroack", "draft-goal", "scripts", "validate_goal.py")
	res := infratest.TryCmd(t, infratest.CmdOptions{StdinBytes: raw}, python, validator)
	var payload repoConDraftGoalResult
	if err := json.Unmarshal([]byte(res.Stdout), &payload); err != nil {
		t.Fatalf("unmarshal validate_goal.py stdout (%q, stderr=%q): %v", res.Stdout, res.Stderr, err)
	}
	return res, payload
}

func repoConSizedDraftGoal(t testing.TB, length int) string {
	t.Helper()
	fixedLength := utf8.RuneCountInString("/goal ") + utf8.RuneCountInString(repoConDraftGoalTerminals)
	if length < fixedLength {
		t.Fatalf("length %d < fixedLength %d", length, fixedLength)
	}
	return "/goal " + strings.Repeat("雪", length-fixedLength) + repoConDraftGoalTerminals
}

type repoConAgyHandler struct {
	matcher *string
	command string
}

func repoConAgyHooks(t testing.TB, root string) map[string][]repoConAgyHandler {
	t.Helper()
	hooksPath := filepath.Join(root, ".agents", "hooks.json")
	if !repoConIsRegularFile(hooksPath) {
		t.Fatalf("%s missing .agents/hooks.json", root)
	}
	raw := infratest.ReadJSONMap(t, hooksPath)
	found := map[string][]repoConAgyHandler{}
	for _, eventsVal := range raw {
		events, _ := eventsVal.(map[string]any)
		for event, entriesVal := range events {
			entries, _ := entriesVal.([]any)
			for _, entryVal := range entries {
				entry, _ := entryVal.(map[string]any)
				var matcher *string
				if m, ok := entry["matcher"].(string); ok {
					matcher = &m
				}
				var handlers []any
				if nested, ok := entry["hooks"].([]any); ok {
					handlers = nested
				} else {
					handlers = []any{entry}
				}
				for _, hVal := range handlers {
					h, _ := hVal.(map[string]any)
					cmd, _ := h["command"].(string)
					found[event] = append(found[event], repoConAgyHandler{matcher: matcher, command: cmd})
				}
			}
		}
	}
	return found
}

func repoConImplicitBare(t testing.TB, directory, commit, word string) {
	t.Helper()
	// Writes into a directory the names a session may write there, which Git 2.53.0 takes for a
	// repository of its own, testing the directory as a bare repository before its parent: an index
	// recording Infra's gitlink at commit, and that commit's view in the store beside it, whose
	// entry writes word and its arguments to $CAPTURE.
	infratest.Git(t, filepath.Dir(directory), "init", "-q", "--bare", "-b", "main", directory)
	for _, kv := range [][2]string{{"core.bare", "false"}, {"core.worktree", "."}} {
		infratest.Git(t, directory, "config", "--file", filepath.Join(directory, "config"), kv[0], kv[1])
	}
	infratest.Git(
		t,
		directory,
		"--git-dir="+directory,
		"--work-tree="+directory,
		"update-index",
		"--add",
		"--cacheinfo",
		fmt.Sprintf("160000,%s,third_party/keroack/infra", commit),
	)
	entry := filepath.Join(directory, "modules", "keroack", "infra", "keroack-hook", commit, "provision", "packages.sh")
	infratest.WriteText(t, entry, fmt.Sprintf("printf \"%%s\\n\" %s \"$@\" > \"$CAPTURE\"\n", word))
}

func repoConAgyAnswer(t testing.TB, sh, command, folder string, env map[string]string, event []byte) (int, []byte, bool) {
	t.Helper()
	cmd := exec.Command(sh, "-c", command)
	cmd.Dir = folder
	cmd.Env = infratest.EnvToSlice(env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sh -c: %v", err)
	}

	type readResult struct {
		data []byte
		err  error
	}
	outCh := make(chan readResult, 1)
	go func() {
		data, rerr := io.ReadAll(stdout)
		outCh <- readResult{data: data, err: rerr}
	}()

	readAll := true
	if _, werr := stdin.Write(event); werr != nil {
		if errors.Is(werr, syscall.EPIPE) || errors.Is(werr, os.ErrClosed) {
			readAll = false
		} else {
			readAll = false
		}
	}
	if cerr := stdin.Close(); cerr != nil && errors.Is(cerr, syscall.EPIPE) {
		readAll = false
	}

	outRes := <-outCh
	if outRes.err != nil {
		t.Fatalf("read stdout: %v", outRes.err)
	}
	waitErr := cmd.Wait()
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("wait sh -c: %v", waitErr)
		}
	}
	return code, outRes.data, readAll
}

func TestActivePortableSkillInventoryIsExact(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)

	validateSkillDir := func(name, skillDir string, implicit bool) {
		t.Helper()
		skillPath := filepath.Join(skillDir, "SKILL.md")
		metadataPath := filepath.Join(skillDir, "agents", "openai.yaml")
		if !repoConIsRegularFile(skillPath) {
			t.Errorf("%s missing SKILL.md", name)
			return
		}
		if !repoConIsRegularFile(metadataPath) {
			t.Errorf("%s missing agents/openai.yaml", name)
			return
		}
		content := infratest.ReadText(t, skillPath)
		skillMeta, _ := repoConFrontmatter(t, content, skillPath)

		wantKeys := []string{"description", "name"}
		if !implicit {
			wantKeys = []string{"description", "disable-model-invocation", "name"}
		}
		if gotKeys := repoConMapKeysSorted(skillMeta); !slices.Equal(gotKeys, wantKeys) {
			t.Errorf("%s frontmatter keys = %v, want %v", name, gotKeys, wantKeys)
		}
		if skillMeta["name"] != name {
			t.Errorf("%s frontmatter name = %#v, want %q", name, skillMeta["name"], name)
		}
		desc, ok := skillMeta["description"].(string)
		if !ok || strings.TrimSpace(desc) == "" {
			t.Errorf("%s frontmatter description must be non-empty string", name)
		}
		if !implicit {
			if skillMeta["disable-model-invocation"] != true {
				t.Errorf("%s disable-model-invocation = %#v, want true", name, skillMeta["disable-model-invocation"])
			}
		}

		var nestedSkills []string
		err := filepath.WalkDir(skillDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && d.Name() == "SKILL.md" {
				nestedSkills = append(nestedSkills, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", skillDir, err)
		}
		if !slices.Equal(nestedSkills, []string{skillPath}) {
			t.Errorf("%s nested SKILL.md = %v, want [%s]", name, nestedSkills, skillPath)
		}

		meta := infratest.ReadYAML[map[string]any](t, metadataPath)
		policy, _ := meta["policy"].(map[string]any)
		if policy["allow_implicit_invocation"] != implicit {
			t.Errorf("%s allow_implicit_invocation = %#v, want %v", name, policy["allow_implicit_invocation"], implicit)
		}
		iface, _ := meta["interface"].(map[string]any)
		prompt, _ := iface["default_prompt"].(string)
		if !strings.Contains(prompt, "$"+name) {
			t.Errorf("%s default_prompt %q missing $%s", name, prompt, name)
		}
	}

	// Consumer-scaffoldable skills live canonically in scaffold/skills/<category>/<name>/.
	wantCategories := []string{
		"android",
		"chrome-devtools",
		"cloudflare",
		"flutter",
		"keroack",
		"microsoft",
		"modern-web",
		"playwright",
		"stripe",
		"tailscale",
	}
	scaffoldRoot := filepath.Join(root, "scaffold", "skills")
	catEntries, err := os.ReadDir(scaffoldRoot)
	if err != nil {
		t.Fatalf("read %s: %v", scaffoldRoot, err)
	}
	var categories []string
	for _, ce := range catEntries {
		if !ce.IsDir() {
			t.Errorf("unexpected non-directory entry under scaffold/skills: %s", ce.Name())
			continue
		}
		categories = append(categories, ce.Name())
	}
	slices.Sort(categories)
	if !slices.Equal(categories, wantCategories) {
		t.Fatalf("scaffold/skills categories = %v, want %v", categories, wantCategories)
	}

	var directories, active []string
	skillDirs := map[string]string{}
	for _, cat := range categories {
		catDir := filepath.Join(scaffoldRoot, cat)
		entries, err := os.ReadDir(catDir)
		if err != nil {
			t.Fatalf("read %s: %v", catDir, err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				t.Errorf("unexpected non-directory entry under scaffold/skills/%s: %s", cat, e.Name())
				continue
			}
			skillDir := filepath.Join(catDir, e.Name())
			if prev, dup := skillDirs[e.Name()]; dup {
				t.Errorf("duplicate skill %q in %s and %s", e.Name(), prev, skillDir)
			}
			skillDirs[e.Name()] = skillDir
			directories = append(directories, e.Name())
			if repoConIsRegularFile(filepath.Join(skillDir, "SKILL.md")) {
				active = append(active, e.Name())
			}
		}
	}
	slices.Sort(directories)
	slices.Sort(active)
	wantSkills := repoConMapKeysSorted(repoConSkills)
	if !slices.Equal(directories, wantSkills) {
		t.Fatalf("scaffold/skills directories = %v, want %v", directories, wantSkills)
	}
	if !slices.Equal(active, wantSkills) {
		t.Fatalf("scaffold/skills active = %v, want %v", active, wantSkills)
	}
	for _, name := range wantSkills {
		validateSkillDir(name, skillDirs[name], repoConSkills[name])
	}

	// Infra's own .agents/skills holds only Infra-local skills plus symlinks to workflow skills.
	infraSkillsRoot := filepath.Join(root, ".agents", "skills")
	infraEntries, err := os.ReadDir(infraSkillsRoot)
	if err != nil {
		t.Fatalf("read %s: %v", infraSkillsRoot, err)
	}
	var infraDirs, infraLinks []string
	for _, e := range infraEntries {
		if e.Type()&os.ModeSymlink != 0 {
			infraLinks = append(infraLinks, e.Name())
		} else if e.IsDir() {
			infraDirs = append(infraDirs, e.Name())
		}
	}
	slices.Sort(infraDirs)
	slices.Sort(infraLinks)
	wantInfraLocal := repoConMapKeysSorted(repoConInfraLocalSkills)
	if !slices.Equal(infraDirs, wantInfraLocal) {
		t.Fatalf(".agents/skills local directories = %v, want %v", infraDirs, wantInfraLocal)
	}
	wantInfraWorkflow := slices.Clone(repoConInfraWorkflowSkills)
	slices.Sort(wantInfraWorkflow)
	if !slices.Equal(infraLinks, wantInfraWorkflow) {
		t.Fatalf(".agents/skills workflow symlinks = %v, want %v", infraLinks, wantInfraWorkflow)
	}
	for _, name := range wantInfraLocal {
		validateSkillDir(name, filepath.Join(infraSkillsRoot, name), repoConInfraLocalSkills[name])
	}

	claudeEntries, err := os.ReadDir(filepath.Join(root, ".claude", "skills"))
	if err != nil {
		t.Fatalf("read .claude/skills: %v", err)
	}
	projections := make([]string, 0, len(claudeEntries))
	for _, e := range claudeEntries {
		projections = append(projections, e.Name())
	}
	slices.Sort(projections)
	wantClaude := slices.Concat(wantInfraLocal, wantInfraWorkflow)
	slices.Sort(wantClaude)
	if !slices.Equal(projections, wantClaude) {
		t.Fatalf(".claude/skills projections = %v, want %v", projections, wantClaude)
	}
}

func TestScaffoldSkillTiersPartitionTheActiveInventory(t *testing.T) {
	t.Parallel()
	var reg struct {
		Links map[string]struct {
			Skills []string `toml:"skills"`
		} `toml:"links"`
	}
	reg = infratest.ReadTOML[struct {
		Links map[string]struct {
			Skills []string `toml:"skills"`
		} `toml:"links"`
	}](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))

	var claimed []string
	claimedSet := map[string]bool{}
	for _, tier := range repoConMapKeysSorted(reg.Links) {
		names := reg.Links[tier].Skills
		if len(names) == 0 {
			t.Errorf("tier %s has no skills", tier)
		}
		sorted := slices.Clone(names)
		slices.Sort(sorted)
		if !slices.Equal(names, sorted) {
			t.Errorf("tier %s skills not sorted: %v", tier, names)
		}
		seen := map[string]bool{}
		for _, n := range names {
			if seen[n] {
				t.Errorf("tier %s has duplicate skill %q", tier, n)
			}
			seen[n] = true
			claimed = append(claimed, n)
			claimedSet[n] = true
		}
	}
	if len(claimed) != len(claimedSet) {
		t.Fatalf("skill claimed in multiple tiers: %d total vs %d unique", len(claimed), len(claimedSet))
	}
	if !slices.Equal(repoConMapKeysSorted(claimedSet), repoConMapKeysSorted(repoConSkills)) {
		t.Fatalf("claimed skills = %v, want %v", repoConMapKeysSorted(claimedSet), repoConMapKeysSorted(repoConSkills))
	}

	wantUniversal := []string{
		"draft-goal",
		"grill-me",
		"grilling",
		"playwright-cli",
		"stripe-best-practices",
		"stripe-docs",
	}
	gotUniversal := slices.Clone(reg.Links["universal"].Skills)
	slices.Sort(gotUniversal)
	if !slices.Equal(gotUniversal, wantUniversal) {
		t.Errorf("universal skills = %v, want %v", gotUniversal, wantUniversal)
	}

	wantCloudflare := []string{
		"agents-sdk",
		"cf-cli",
		"cloudflare",
		"cloudflare-email-service",
		"cloudflare-one",
		"durable-objects",
		"frameworks-on-cloudflare",
		"gateway-workers",
		"turnstile-spin",
		"web-perf",
		"workers-best-practices",
		"workers-development",
		"workers-profiling",
		"wrangler",
	}
	gotCloudflare := slices.Clone(reg.Links["cloudflare"].Skills)
	slices.Sort(gotCloudflare)
	if !slices.Equal(gotCloudflare, wantCloudflare) {
		t.Errorf("cloudflare skills = %v, want %v", gotCloudflare, wantCloudflare)
	}

	wantTailscale := []string{"tailscale"}
	gotTailscale := slices.Clone(reg.Links["tailscale"].Skills)
	slices.Sort(gotTailscale)
	if !slices.Equal(gotTailscale, wantTailscale) {
		t.Errorf("tailscale skills = %v, want %v", gotTailscale, wantTailscale)
	}

	wantService := []string{"fastapi-router-py", "pydantic-models-py"}
	gotService := slices.Clone(reg.Links["service"].Skills)
	slices.Sort(gotService)
	if !slices.Equal(gotService, wantService) {
		t.Errorf("service skills = %v, want %v", gotService, wantService)
	}

	dartSkills := reg.Links["dart"].Skills
	dartExpected := map[string]bool{
		"flutter-visual-inspection": true,
	}
	for _, n := range dartSkills {
		if strings.HasPrefix(n, "dart-") {
			dartExpected[n] = true
		}
	}
	gotDart := slices.Clone(dartSkills)
	slices.Sort(gotDart)
	if !slices.Equal(gotDart, repoConMapKeysSorted(dartExpected)) {
		t.Errorf("dart skills = %v, want %v", gotDart, repoConMapKeysSorted(dartExpected))
	}
}

func TestDraftGoalSkillKeepsCompactReadOnlyContract(t *testing.T) {
	t.Parallel()
	skillPath := infratest.RepoPath(t, "scaffold", "skills", "keroack", "draft-goal", "SKILL.md")
	content := infratest.ReadText(t, skillPath)
	_, body := repoConFrontmatter(t, content, skillPath)
	normalized := repoConNormalizeWhitespace(body)

	plans := strings.Index(normalized, "`.agents/PLANS.md`")
	tasks := strings.Index(normalized, "`.agents/TASKS.md`")
	explicit := strings.Index(normalized, "explicit current end-user outcome")
	compatible := strings.Index(normalized, "compatible active plan")
	if plans < 0 || tasks < 0 || plans >= tasks {
		t.Errorf("expected `.agents/PLANS.md` (%d) before `.agents/TASKS.md` (%d)", plans, tasks)
	}
	if explicit < 0 || compatible < 0 || explicit >= compatible {
		t.Errorf("expected explicit outcome (%d) before compatible active plan (%d)", explicit, compatible)
	}
	for _, want := range []string{
		"Inspect only enough",
		"instead of copying it",
		"Return no command",
		"durable repository policy",
		"generic workflow or delegation choices",
		"scripts/validate_goal.py",
		"without trimming",
		"exactly one `text` code fence",
		"no preamble",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("draft-goal SKILL.md missing %q", want)
		}
	}
	if !repoConNeverChangeStateRe.MatchString(normalized) {
		t.Errorf("draft-goal SKILL.md missing Never change ... project state")
	}
	if !repoConNeverActivateGoalRe.MatchString(normalized) {
		t.Errorf("draft-goal SKILL.md missing Never ... activate ... goal")
	}
	if count := strings.Count(normalized, "ask exactly one"); count != 2 {
		t.Errorf("draft-goal SKILL.md `ask exactly one` count = %d, want 2", count)
	}
	for _, marker := range []string{"(A) Completion:", "(B) Blocked:", "(C) Override:"} {
		if count := strings.Count(body, marker); count != 1 {
			t.Errorf("draft-goal SKILL.md marker %q count = %d, want 1", marker, count)
		}
	}
	for _, retired := range []string{
		"adaptive choice of direct work",
		"current session model and effort",
		"exact validation and results",
		"incident ownership",
		"persistent outage",
		"400\u20131,200 characters",
		"1,201\u20132,000 characters",
		"above 2,000 characters",
	} {
		if strings.Contains(body, retired) {
			t.Errorf("draft-goal SKILL.md still contains retired phrase %q", retired)
		}
	}
}

func TestHeavyFlutterVisualReloadReportsFirstFreshMatchInABusyLog(t *testing.T) {
	t.Parallel()
	driver := infratest.RepoPath(t, ".agents", "skills", "flutter-visual-inspection", "scripts", "flutter-visual.sh")
	root := t.TempDir()
	state := filepath.Join(root, "build", "flutter-visual")
	infratest.WriteText(t, filepath.Join(state, "flutter.pid"), "42\n")
	infratest.WriteText(t, filepath.Join(state, "run.log"), "Reload rejected\n")
	result := infratest.NewTestEnv(t).Try(t, root, infratest.RequireBash(t), "-c", `
function git() { pwd; }
function ps() { echo 'flutter run'; }
function sleep() { exit 1; }
function kill() {
  [[ $1 == -0 ]] && return
  [[ $1 == -USR1 && $2 == 42 ]] || exit 2
  awk 'BEGIN {
    print "app: Reloaded 3 libraries in 12ms"
    for (i = 0; i < 150000; i++) print "Reload rejected"
  }' >> "$RUN_LOG"
}
source "$1" reload
`, "bash", infratest.PosixPath(driver))
	if result.ExitCode != 0 || result.Stdout != "Reloaded 3 libraries in 12ms\n" {
		t.Fatalf("reload exit %d, output %q, stderr %q", result.ExitCode, result.Stdout, result.Stderr)
	}
}

func TestHeavyDraftGoalValidatorAcceptsValidCommand(t *testing.T) {
	t.Parallel()
	for _, length := range []int{200, 5000} {
		t.Run(fmt.Sprintf("%d", length), func(t *testing.T) {
			t.Parallel()
			command := repoConSizedDraftGoal(t, length)
			res, payload := repoConRunDraftGoalValidator(t, []byte(command))
			if res.ExitCode != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if res.Stderr != "" {
				t.Errorf("stderr = %q, want empty", res.Stderr)
			}
			if payload.CharacterCount == nil || *payload.CharacterCount != utf8.RuneCountInString(command) {
				t.Errorf("character_count = %v, want %d", payload.CharacterCount, utf8.RuneCountInString(command))
			}
			if !payload.Valid {
				t.Errorf("valid = false, want true")
			}
			if len(payload.Errors) != 0 {
				t.Errorf("errors = %v, want empty", payload.Errors)
			}
		})
	}
}

func TestHeavyDraftGoalValidatorRejectsMalformedStructure(t *testing.T) {
	t.Parallel()
	valid := repoConSizedDraftGoal(t, 200)
	cases := []struct {
		name    string
		command string
		errCode string
	}{
		{
			name:    "invalid_prefix",
			command: " " + valid,
			errCode: "invalid_prefix",
		},
		{
			name:    "terminal_count_b",
			command: strings.ReplaceAll(valid, "(B) Blocked:", "B Blocked:"),
			errCode: "terminal_count_b",
		},
		{
			name: "terminal_order",
			command: strings.ReplaceAll(
				valid,
				"(A) Completion: done.\r\n(B) Blocked: terminal handoff.",
				"(B) Blocked: terminal handoff.\r\n(A) Completion: done.",
			),
			errCode: "terminal_order",
		},
		{
			name: "terminal_count_a",
			command: strings.ReplaceAll(
				valid,
				"(A) Completion: done.",
				"(A) Completion: done.\r\n(A) Completion: duplicated.",
			),
			errCode: "terminal_count_a",
		},
		{
			name:    "markdown_fence",
			command: "```text\r\n" + valid + "\r\n```",
			errCode: "markdown_fence",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, payload := repoConRunDraftGoalValidator(t, []byte(tc.command))
			if res.ExitCode != 1 {
				t.Fatalf("exit code = %d, want 1", res.ExitCode)
			}
			if res.Stderr != "" {
				t.Errorf("stderr = %q, want empty", res.Stderr)
			}
			if payload.Valid {
				t.Errorf("valid = true, want false")
			}
			if !slices.Contains(payload.Errors, tc.errCode) {
				t.Errorf("errors = %v, want %q included", payload.Errors, tc.errCode)
			}
		})
	}
}

func TestHeavyDraftGoalValidatorRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     []byte
		errCode string
	}{
		{name: "invalid-utf8", raw: []byte{0xff}, errCode: "invalid_utf8"},
		{name: "input-too-large", raw: bytes.Repeat([]byte{'x'}, 65537), errCode: "input_too_large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, payload := repoConRunDraftGoalValidator(t, tc.raw)
			if res.ExitCode != 1 {
				t.Fatalf("exit code = %d, want 1", res.ExitCode)
			}
			if res.Stderr != "" {
				t.Errorf("stderr = %q, want empty", res.Stderr)
			}
			if payload.CharacterCount != nil {
				t.Errorf("character_count = %d, want nil", *payload.CharacterCount)
			}
			if payload.Valid {
				t.Errorf("valid = true, want false")
			}
			if !slices.Equal(payload.Errors, []string{tc.errCode}) {
				t.Errorf("errors = %v, want [%q]", payload.Errors, tc.errCode)
			}
		})
	}
}

func TestCanonicalRuleInventoryAndPathFrontmatterAreExact(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	rulesRoot := filepath.Join(root, ".agents", "rules")
	entries, err := os.ReadDir(rulesRoot)
	if err != nil {
		t.Fatalf("read %s: %v", rulesRoot, err)
	}
	gotNames := make([]string, 0, len(entries))
	for _, e := range entries {
		gotNames = append(gotNames, e.Name())
	}
	slices.Sort(gotNames)
	wantNames := repoConMapKeysSorted(repoConRulePaths)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf(".agents/rules = %v, want %v", gotNames, wantNames)
	}

	for _, name := range wantNames {
		expectedPaths := repoConRulePaths[name]
		rulePath := filepath.Join(rulesRoot, name)
		info, err := os.Lstat(rulePath)
		if err != nil {
			t.Fatalf("lstat %s: %v", rulePath, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s must be a regular non-symlink file", rulePath)
		}
		content := infratest.ReadText(t, rulePath)
		meta, body := repoConFrontmatter(t, content, name)
		wantKeys := []string{"description", "globs", "paths", "trigger"}
		if !slices.Equal(repoConMapKeysSorted(meta), wantKeys) {
			t.Errorf("%s frontmatter keys = %v, want %v", name, repoConMapKeysSorted(meta), wantKeys)
		}
		if meta["description"] != repoConRuleDescriptions[name] {
			t.Errorf("%s description = %#v, want %q", name, meta["description"], repoConRuleDescriptions[name])
		}
		if meta["trigger"] != "glob" {
			t.Errorf("%s trigger = %#v, want glob", name, meta["trigger"])
		}
		if meta["globs"] != strings.Join(expectedPaths, ", ") {
			t.Errorf("%s globs = %#v, want %q", name, meta["globs"], strings.Join(expectedPaths, ", "))
		}
		rawPaths, _ := meta["paths"].([]any)
		gotPaths := make([]string, 0, len(rawPaths))
		for _, p := range rawPaths {
			s, _ := p.(string)
			gotPaths = append(gotPaths, s)
		}
		if !slices.Equal(gotPaths, expectedPaths) {
			t.Errorf("%s paths = %v, want %v", name, gotPaths, expectedPaths)
		}
		if strings.TrimSpace(body) == "" {
			t.Errorf("%s body is empty", name)
		}
		// Claude Code and Qwen Code read the same file through their own links.
		for _, harness := range []string{".claude", ".qwen"} {
			link := filepath.Join(root, harness, "rules", name)
			target, err := os.Readlink(link)
			if err != nil {
				t.Errorf("readlink %s: %v", link, err)
				continue
			}
			wantTarget := "../../.agents/rules/" + name
			if filepath.ToSlash(target) != wantTarget {
				t.Errorf("%s target = %q, want %q", link, target, wantTarget)
			}
		}
	}
}

func TestHeavyProviderProjectionsAreRealGitSymlinks(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	projections := repoConProviderProjections()
	for _, relative := range repoConMapKeysSorted(projections) {
		target := projections[relative]
		t.Run(relative, func(t *testing.T) {
			t.Parallel()
			full := filepath.Join(root, filepath.FromSlash(relative))
			info, err := os.Lstat(full)
			if err != nil {
				t.Fatalf("lstat %s: %v", relative, err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("%s is not a symlink", relative)
			}
			linkTarget, err := os.Readlink(full)
			if err != nil {
				t.Fatalf("readlink %s: %v", relative, err)
			}
			if filepath.ToSlash(linkTarget) != target {
				t.Fatalf("%s readlink = %q, want %q", relative, linkTarget, target)
			}
			if _, err := os.Stat(full); err != nil {
				t.Fatalf("%s resolved target does not exist: %v", relative, err)
			}

			records := repoConSplitLines(infratest.Git(t, root, "ls-files", "--stage", "--", relative).Stdout)
			if len(records) != 1 {
				t.Fatalf("%s ls-files --stage returned %d records: %v", relative, len(records), records)
			}
			metaPart, recordedPath, ok := strings.Cut(records[0], "\t")
			if !ok {
				t.Fatalf("unexpected stage line %q", records[0])
			}
			fields := strings.Fields(metaPart)
			if len(fields) != 3 || fields[0] != "120000" || fields[2] != "0" || recordedPath != relative {
				t.Fatalf("stage record = %q, want mode=120000 stage=0 path=%q", records[0], relative)
			}
			blob := infratest.Git(t, root, "cat-file", "blob", fields[1]).Stdout
			if blob != target {
				t.Fatalf("%s blob = %q, want %q", relative, blob, target)
			}
		})
	}
}

func TestHeavyLanesReachClaudeCodeWorktreesThroughAGitSymlink(t *testing.T) {
	t.Parallel()
	// Claude Code makes worktrees only in a real .claude/worktrees, so a worktree made under
	// .agents/worktrees goes there through the tracked link. No clone holds that folder until
	// something makes it: check-symlinks leaves the link alone, and the whitespace fixers never
	// rewrite its newline-less target.
	root := infratest.RepoRoot(t)
	const link, target = ".agents/worktrees", "../.claude/worktrees"
	full := filepath.Join(root, filepath.FromSlash(link))
	info, err := os.Lstat(full)
	if err != nil {
		t.Fatalf("lstat %s: %v", link, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink", link)
	}
	gotTarget, err := os.Readlink(full)
	if err != nil {
		t.Fatalf("readlink %s: %v", link, err)
	}
	if filepath.ToSlash(gotTarget) != target {
		t.Fatalf("%s readlink = %q, want %q", link, gotTarget, target)
	}

	records := repoConSplitLines(infratest.Git(t, root, "ls-files", "--stage", "--", link).Stdout)
	if len(records) != 1 {
		t.Fatalf("%s ls-files --stage = %v, want 1 record", link, records)
	}
	metaPart, recordedPath, ok := strings.Cut(records[0], "\t")
	if !ok {
		t.Fatalf("unexpected stage line %q", records[0])
	}
	fields := strings.Fields(metaPart)
	if len(fields) != 3 || fields[0] != "120000" || fields[2] != "0" || recordedPath != link {
		t.Fatalf("stage record = %q, want mode=120000 stage=0 path=%q", records[0], link)
	}
	if blob := infratest.Git(t, root, "cat-file", "blob", fields[1]).Stdout; blob != target {
		t.Fatalf("blob = %q, want %q", blob, target)
	}

	cfg := repoConParsePreCommit(t, infratest.ReadText(t, filepath.Join(root, ".pre-commit-config.yaml")))
	hooks := repoConHookMapByID(cfg)
	for _, hookID := range []string{
		"check-symlinks",
		"end-of-file-fixer",
		"mixed-line-ending",
		"trailing-whitespace",
	} {
		re := repoConCompilePythonRegex(t, hooks[hookID].Exclude)
		if !re.MatchString(link) {
			t.Errorf("hook %s exclude does not match %s", hookID, link)
		}
	}
	checkSymRe := repoConCompilePythonRegex(t, hooks["check-symlinks"].Exclude)
	for _, projection := range repoConMapKeysSorted(repoConProviderProjections()) {
		if checkSymRe.MatchString(projection) {
			t.Errorf("check-symlinks exclude must not match %s", projection)
		}
	}
}

func TestAgentGuidanceSharedConventions(t *testing.T) {
	t.Parallel()
	rootPath := infratest.RepoPath(t, "AGENTS.md")
	basePath := infratest.RepoPath(t, "scaffold", "agents", "base.md")
	rootBytes, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatalf("read %s: %v", rootPath, err)
	}
	baseBytes, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("read %s: %v", basePath, err)
	}
	guidanceFiles := []struct {
		name string
		data []byte
	}{
		{name: "AGENTS.md", data: rootBytes},
		// A rendering separates its parts with a blank line, which the template's last section
		// lacks at its end of file.
		{name: "base.md", data: append(slices.Clone(baseBytes), '\n')},
	}

	for _, heading := range repoConSharedSections {
		t.Run(heading, func(t *testing.T) {
			t.Parallel()
			for _, g := range guidanceFiles {
				if err := repoConCheckAgentGuidanceSectionMatches(rootBytes, g.data, heading); err != nil {
					t.Errorf("%s: %v", g.name, err)
				}
			}
		})
	}
}

func TestAgentGuidanceNativeFirstRecordsGapsAndReplacements(t *testing.T) {
	t.Parallel()
	baseBytes, err := os.ReadFile(infratest.RepoPath(t, "scaffold", "agents", "base.md"))
	if err != nil {
		t.Fatalf("read base.md: %v", err)
	}
	section, err := repoConAgentGuidanceSection(baseBytes, "Native first")
	if err != nil {
		t.Fatalf("extract Native first: %v", err)
	}
	normalized := repoConNormalizeWhitespace(string(section))
	for _, req := range []string{
		"Every production script or sourced entrypoint opens with a nonempty `# Native gap:`",
		"explaining the missing native facility",
		"legal native comment syntax after required interpreter preambles",
		"one `Replaces: <path> -> <native feature>` commit trailer per removed wrapper",
		"Review the deletion set against the trailers",
	} {
		if !strings.Contains(normalized, req) {
			t.Errorf("Native first section missing %q", req)
		}
	}
}

func TestAgentGuidanceNativeProcedureHasOneHomeAndConsumerAdoption(t *testing.T) {
	t.Parallel()
	readme := infratest.ReadText(t, infratest.RepoPath(t, "README.md"))
	sections := repoConMarkdownSections(readme, 3)
	procedure, ok := sections["Native-first procedure"]
	if !ok {
		t.Fatalf("README.md missing `### Native-first procedure`")
	}
	for _, syntax := range []string{
		"// # Native gap:",
		"@rem # Native gap:",
		"@echo off",
		"#Requires",
		"git commit",
		"--trailer 'Replaces: <path> -> <native feature>'",
		"git diff --cached --name-only --diff-filter=D",
		"git log -1 --format=%B | git interpret-trailers --parse",
	} {
		if !strings.Contains(procedure, syntax) {
			t.Errorf("README.md Native-first procedure missing %q", syntax)
		}
	}
	normalized := repoConNormalizeWhitespace(procedure)
	for _, req := range []string{
		"same line",
		"shebang at byte zero",
		"Python encoding declaration",
		"before `@echo off`",
		"Repeat `--trailer` once for each removed wrapper path",
		"review requirement",
	} {
		if !strings.Contains(normalized, req) {
			t.Errorf("README.md Native-first procedure missing %q", req)
		}
	}

	consumer := infratest.ReadText(t, infratest.RepoPath(t, "docs", "consumer-contract.md"))
	migration, ok := repoConMarkdownSections(consumer, 2)["Migration"]
	if !ok {
		t.Fatalf("docs/consumer-contract.md missing `## Migration`")
	}
	for _, want := range []string{
		"../README.md#native-first-procedure",
		"bash setup.sh refresh",
		"bash setup.sh refresh --check",
	} {
		if !strings.Contains(migration, want) {
			t.Errorf("docs/consumer-contract.md Migration missing %q", want)
		}
	}
	if strings.Contains(consumer, "--trailer") {
		t.Errorf("docs/consumer-contract.md must not duplicate --trailer instructions")
	}
	// The pin's native-gap hook holds adopters to the annotation contract they just read.
	normalizedMigration := repoConNormalizeWhitespace(migration)
	for _, req := range []string{
		"`native-gap` hook",
		"pre-commit run native-gap --all-files",
		"bin`/`binx",
		"Test trees, fixtures and the imported `tools/pytest` plugin",
	} {
		if !strings.Contains(normalizedMigration, req) {
			t.Errorf("docs/consumer-contract.md Migration missing %q", req)
		}
	}
}

type repoConDrift string

const (
	repoConDriftParagraph     repoConDrift = "paragraph"
	repoConDriftBlankLine     repoConDrift = "blank-line"
	repoConDriftCRLF          repoConDrift = "crlf"
	repoConDriftDuplicate     repoConDrift = "duplicate"
	repoConDriftDuplicateCRLF repoConDrift = "duplicate-crlf"
	repoConDriftDuplicateEOF  repoConDrift = "duplicate-eof"
	repoConDriftMissing       repoConDrift = "missing"
)

func TestAgentGuidanceByteContractRejectsDrift(t *testing.T) {
	t.Parallel()
	drifts := []repoConDrift{
		repoConDriftParagraph,
		repoConDriftBlankLine,
		repoConDriftCRLF,
		repoConDriftDuplicate,
		repoConDriftDuplicateCRLF,
		repoConDriftDuplicateEOF,
		repoConDriftMissing,
	}
	for _, drift := range drifts {
		t.Run(string(drift), func(t *testing.T) {
			t.Parallel()
			const heading = "Versioning"
			section := []byte("## Versioning\n\n`version.txt` holds the project's only version.\n\n")
			root := append(slices.Clone(section), []byte("## Repository map\n\nOriginal project map.\n")...)
			consumer := bytes.ReplaceAll(root, []byte("Original project map."), []byte("Custom project map."))
			if err := repoConCheckAgentGuidanceSectionMatches(root, consumer, heading); err != nil {
				t.Fatalf("clean baseline unexpectedly failed: %v", err)
			}
			secBytes, err := repoConAgentGuidanceSection(consumer, heading)
			if err != nil {
				t.Fatalf("extract baseline section: %v", err)
			}
			switch drift {
			case repoConDriftParagraph:
				consumer = bytes.ReplaceAll(consumer, []byte("`version"), []byte("Additional policy.\n\n`version"))
			case repoConDriftBlankLine:
				consumer = bytes.ReplaceAll(consumer, []byte("## Repository map"), []byte("\n## Repository map"))
			case repoConDriftCRLF:
				consumer = bytes.ReplaceAll(consumer, []byte("\n"), []byte("\r\n"))
			case repoConDriftDuplicate:
				consumer = append(consumer, secBytes...)
			case repoConDriftDuplicateCRLF:
				consumer = append(consumer, bytes.ReplaceAll(secBytes, []byte("\n"), []byte("\r\n"))...)
			case repoConDriftDuplicateEOF:
				consumer = append(consumer, []byte("## "+heading)...)
			case repoConDriftMissing:
				consumer = bytes.ReplaceAll(consumer, secBytes, nil)
			}
			if err := repoConCheckAgentGuidanceSectionMatches(root, consumer, heading); err == nil {
				t.Fatalf("drift %q was unexpectedly accepted", drift)
			}
		})
	}
}

func TestAgentGuidanceSharesExactlyItsSections(t *testing.T) {
	t.Parallel()
	// base.md holds exactly the shared sections; a rendering adds one Validation section, from
	// the toolchains' fragments, then the project's own, which reuse no shared heading.
	fragmentsDir := infratest.RepoPath(t, "scaffold", "agents")
	extractHeadings := func(text string) []string {
		matches := repoConH2HeadingRe.FindAllStringSubmatch(text, -1)
		out := make([]string, 0, len(matches))
		for _, m := range matches {
			out = append(out, m[1])
		}
		return out
	}

	base := infratest.ReadText(t, filepath.Join(fragmentsDir, "base.md"))
	if got := extractHeadings(base); !slices.Equal(got, repoConSharedSections) {
		t.Fatalf("base.md headings = %v, want %v", got, repoConSharedSections)
	}
	root := infratest.ReadText(t, infratest.RepoPath(t, "AGENTS.md"))
	wantRoot := append(slices.Clone(repoConSharedSections), "Validation", "Repository map")
	if got := extractHeadings(root); !slices.Equal(got, wantRoot) {
		t.Fatalf("AGENTS.md headings = %v, want %v", got, wantRoot)
	}

	fragments, err := filepath.Glob(filepath.Join(fragmentsDir, "*.md"))
	if err != nil {
		t.Fatalf("glob fragments: %v", err)
	}
	slices.Sort(fragments)
	for _, fragment := range fragments {
		if filepath.Base(fragment) == "base.md" {
			continue
		}
		if repoConAnyHeadingRe.MatchString(infratest.ReadText(t, fragment)) {
			t.Errorf("fragment %s must not contain markdown headings", filepath.Base(fragment))
		}
	}

	disallowed := map[string]bool{"Validation": true}
	for _, s := range repoConSharedSections {
		disallowed[s] = true
	}
	starters, err := filepath.Glob(infratest.RepoPath(t, "scaffold", "templates", "starter", "*", ".keroack", "agents.md"))
	if err != nil {
		t.Fatalf("glob starter agents.md: %v", err)
	}
	slices.Sort(starters)
	for _, starter := range starters {
		own := extractHeadings(infratest.ReadText(t, starter))
		if !slices.Contains(own, "Repository map") {
			t.Errorf("%s missing `Repository map` heading", starter)
		}
		for _, h := range own {
			if disallowed[h] {
				t.Errorf("%s must not reuse shared heading %q", starter, h)
			}
		}
	}
}

func TestProcessGuidanceStaysRetired(t *testing.T) {
	t.Parallel()
	// Nothing routes agents back to Infra's retired guidance or delegation tool, or to the
	// repository a coordinator replaced, and neither the README nor the rendered instructions name
	// a delegation server: a coordinator's own contract says what it checks.
	if repoConExistsOrSymlink(infratest.RepoPath(t, ".agents", "guidance")) {
		t.Errorf(".agents/guidance must not exist")
	}
	for _, rel := range []string{"AGENTS.md", "scaffold/agents/base.md", "README.md"} {
		content := infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(rel)))
		for _, retired := range []string{".agents/guidance/", "keroack_subagents", "Keroack subagents"} {
			if strings.Contains(content, retired) {
				t.Errorf("%s still mentions retired %q", rel, retired)
			}
		}
		if repoConContainsStandaloneWord(content, "keroack/agents") {
			t.Errorf("%s still mentions standalone keroack/agents", rel)
		}
		if strings.Contains(content, "delegation server") {
			t.Errorf("%s still mentions delegation server", rel)
		}
	}
}

func TestHeavyAgentStateIgnoresAndTemplatesAreExact(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	templateRoot := filepath.Join(root, "scaffold", "templates")
	records := []string{".agents/PLANS.md", ".agents/TASKS.md"}
	expected := []string{
		".agents/PLANS.md",
		".agents/TASKS.md",
		".agents/plans/",
		".agents/worktrees/",
		".claude/worktrees/",
		".qwen/worktrees/",
		".qwen/tmp/",
		".zcode/plans/",
		".zcode/workflow-drafts/",
		".zcode/workflow-runs/",
	}
	slices.Sort(expected)

	rootIgnore := repoConSplitLines(infratest.ReadText(t, filepath.Join(root, ".gitignore")))
	templateIgnorePaths, err := filepath.Glob(filepath.Join(templateRoot, "toolchain", "*", ".gitignore"))
	if err != nil {
		t.Fatalf("glob toolchain .gitignore: %v", err)
	}
	slices.Sort(templateIgnorePaths)
	if len(templateIgnorePaths) < 6 {
		t.Fatalf("expected at least 6 toolchain .gitignore templates, got %d", len(templateIgnorePaths))
	}

	allIgnores := make([][]string, 0, len(templateIgnorePaths)+1)
	allIgnores = append(allIgnores, rootIgnore)
	for _, p := range templateIgnorePaths {
		allIgnores = append(allIgnores, repoConSplitLines(infratest.ReadText(t, p)))
	}
	for i, lines := range allIgnores {
		foundSet := map[string]bool{}
		for _, line := range lines {
			if strings.HasPrefix(line, ".agents/") ||
				strings.HasPrefix(line, ".claude/") ||
				strings.HasPrefix(line, ".qwen/") ||
				strings.HasPrefix(line, ".zcode/") {
				foundSet[line] = true
			}
		}
		if got := repoConMapKeysSorted(foundSet); !slices.Equal(got, expected) {
			t.Errorf("gitignore[%d] agent entries = %v, want %v", i, got, expected)
		}
		if slices.Contains(lines, ".*/plans/") {
			t.Errorf("gitignore[%d] must not contain `.*/plans/`", i)
		}
		if !slices.Contains(lines, ".cache/") {
			t.Errorf("gitignore[%d] missing `.cache/`", i)
		}
	}

	tracked := infratest.Git(t, root, append([]string{"ls-files", "--"}, records...)...).Stdout
	if tracked != "" {
		t.Errorf("agent state records must not be tracked: %q", tracked)
	}
	ignored := repoConSplitLines(infratest.Git(t, root, append([]string{"check-ignore", "--no-index", "--"}, records...)...).Stdout)
	slices.Sort(ignored)
	if !slices.Equal(ignored, records) {
		t.Errorf("check-ignore = %v, want %v", ignored, records)
	}

	err = filepath.WalkDir(templateRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Name() == "PLANS.md" || d.Name() == "TASKS.md" {
			t.Errorf("template tree must not contain %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk templates: %v", err)
	}
}

func TestWorktreesCopyThePublicEnvAndNeverTheSecret(t *testing.T) {
	t.Parallel()
	// A worktree, an agent's included, copies the checkout's .env, whose values are public, and
	// never its .secret: credentials stay in the checkout that holds them (owner, 8 Nov).
	roots := []struct {
		name string
		dir  string
	}{
		{name: "root", dir: infratest.RepoRoot(t)},
		{name: "base", dir: infratest.RepoPath(t, "scaffold", "templates", "base")},
	}
	for _, tc := range roots {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines := repoConSplitLines(infratest.ReadText(t, filepath.Join(tc.dir, ".worktreeinclude")))
			var active []string
			for _, line := range lines {
				if line != "" && !strings.HasPrefix(line, "#") {
					active = append(active, line)
				}
			}
			if !slices.Equal(active, []string{".env"}) {
				t.Fatalf("%s/.worktreeinclude active entries = %v, want [.env]", tc.name, active)
			}
		})
	}
}

func TestEachHarnessFindsItsRulesAndOnlyCodexRunsTheProjectsHook(t *testing.T) {
	t.Parallel()
	// Codex loads path-scoped rules through Infra's hook, run by the shared launcher; Claude Code,
	// Qwen Code and Antigravity load them themselves and carry no hook of Infra's, Grok through its
	// compatibility with Claude Code's files (from the user's configuration alone) and OpenCode
	// through its instructions. Antigravity's own hooks file runs the guard an orchestrator lane names
	// before every tool and model call, and no other hook guards a call. Roles and agent definitions
	// stay the servers'.
	repoRoot := infratest.RepoRoot(t)
	roots := []struct {
		name   string
		dir    string
		isRoot bool
	}{
		{name: "root", dir: repoRoot, isRoot: true},
		{name: "base", dir: infratest.RepoPath(t, "scaffold", "templates", "base"), isRoot: false},
	}

	extractHandlers := func(entries []any, key string) []string {
		var out []string
		for _, entryVal := range entries {
			entry, _ := entryVal.(map[string]any)
			hooksList, _ := entry["hooks"].([]any)
			for _, hVal := range hooksList {
				h, _ := hVal.(map[string]any)
				s, _ := h[key].(string)
				out = append(out, s)
			}
		}
		return out
	}

	for _, tc := range roots {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claude := infratest.ReadJSONMap(t, filepath.Join(tc.dir, ".claude", "settings.json"))
			if got := repoConMapKeysSorted(claude); !slices.Equal(got, []string{"env", "plansDirectory"}) {
				t.Errorf(".claude/settings.json keys = %v, want [env plansDirectory]", got)
			}
			qwen := infratest.ReadJSONMap(t, filepath.Join(tc.dir, ".qwen", "settings.json"))
			if _, hasHooks := qwen["hooks"]; hasHooks {
				t.Errorf(".qwen/settings.json must not contain hooks")
			}

			codexDoc := infratest.ReadJSONMap(t, filepath.Join(tc.dir, ".codex", "hooks.json"))
			codex, _ := codexDoc["hooks"].(map[string]any)
			if got := repoConMapKeysSorted(codex); !slices.Equal(got, []string{"PreToolUse", "SessionStart"}) {
				t.Fatalf(".codex/hooks.json hooks keys = %v, want [PreToolUse SessionStart]", got)
			}
			preTool, _ := codex["PreToolUse"].([]any)
			sessionStart, _ := codex["SessionStart"].([]any)
			for _, pair := range [][2]string{
				{"command", "/bin/bash"},
				{"commandWindows", "& (Join-Path (git --exec-path) ../../../bin/bash.exe)"},
			} {
				want := []string{fmt.Sprintf("%s -c '%s'", pair[1], repoConHookScript)}
				if got := extractHandlers(preTool, pair[0]); !slices.Equal(got, want) {
					t.Errorf("PreToolUse[%s] = %v, want %v", pair[0], got, want)
				}
				if got := extractHandlers(sessionStart, pair[0]); !slices.Equal(got, want) {
					t.Errorf("SessionStart[%s] = %v, want %v", pair[0], got, want)
				}
			}
			var matchers []string
			for _, item := range sessionStart {
				entry, _ := item.(map[string]any)
				m, _ := entry["matcher"].(string)
				matchers = append(matchers, m)
			}
			if !slices.Equal(matchers, []string{"compact"}) {
				t.Errorf("SessionStart matchers = %v, want [compact]", matchers)
			}

			codexCfg := infratest.ReadTOMLMap(t, filepath.Join(tc.dir, ".codex", "config.toml"))
			agentsCfg, _ := codexCfg["agents"].(map[string]any)
			if len(codexCfg) != 1 || len(agentsCfg) != 1 || agentsCfg["max_depth"] != int64(3) {
				t.Errorf(".codex/config.toml = %#v, want {agents: {max_depth: 3}}", codexCfg)
			}

			grokEntries, err := os.ReadDir(filepath.Join(tc.dir, ".grok"))
			if err != nil {
				t.Fatalf("read .grok: %v", err)
			}
			grokNames := make([]string, 0, len(grokEntries))
			for _, e := range grokEntries {
				grokNames = append(grokNames, e.Name())
			}
			if !slices.Equal(grokNames, []string{"config.toml"}) {
				t.Errorf(".grok entries = %v, want [config.toml]", grokNames)
			}
			if grokCfg := infratest.ReadTOMLMap(t, filepath.Join(tc.dir, ".grok", "config.toml")); len(grokCfg) != 0 {
				t.Errorf(".grok/config.toml = %#v, want empty", grokCfg)
			}

			opencode := infratest.ReadJSONMap(t, filepath.Join(tc.dir, "opencode.json"))
			rawInstr, _ := opencode["instructions"].([]any)
			if len(rawInstr) != 1 || rawInstr[0] != ".agents/rules/*.md" {
				t.Errorf("opencode.json instructions = %#v, want [.agents/rules/*.md]", rawInstr)
			}

			agy := repoConAgyHooks(t, tc.dir)
			if !slices.Equal(repoConMapKeysSorted(agy), repoConMapKeysSorted(repoConAgyEvents)) {
				t.Errorf("agy hooks events = %v, want %v", repoConMapKeysSorted(agy), repoConMapKeysSorted(repoConAgyEvents))
			}
			var preToolMatchers []string
			for _, h := range agy["PreToolUse"] {
				if h.matcher != nil {
					preToolMatchers = append(preToolMatchers, *h.matcher)
				}
			}
			if !slices.Equal(preToolMatchers, []string{"*"}) {
				t.Errorf("agy PreToolUse matchers = %v, want [*]", preToolMatchers)
			}
			for event, handlers := range agy {
				for _, h := range handlers {
					if !strings.Contains(h.command, repoConAgyHookVar) {
						t.Errorf("agy %s handler command missing %s: %q", event, repoConAgyHookVar, h.command)
					}
				}
			}

			retired := []string{
				".mcp.json", ".agents/mcp.json", ".agents/mcp_config.json",
				".agents/roles", ".agents/harnesses", ".codex/hooks", ".claude/hooks",
				".codex/rules",
				".agents/agents", ".claude/agents", ".codex/agents", ".grok/agents", ".qwen/agents",
			}
			for _, rel := range retired {
				if repoConExistsOrSymlink(filepath.Join(tc.dir, filepath.FromSlash(rel))) {
					t.Errorf("%s: retired path exists: %s", tc.name, rel)
				}
			}

			// The Git pre-commit hook stays beside the launcher: commits run the configured hooks.
			hookEntries, err := os.ReadDir(filepath.Join(tc.dir, ".agents", "hooks"))
			if err != nil {
				t.Fatalf("read .agents/hooks: %v", err)
			}
			hookNames := make([]string, 0, len(hookEntries))
			for _, e := range hookEntries {
				hookNames = append(hookNames, e.Name())
			}
			slices.Sort(hookNames)
			wantHooks := []string{"run.sh"}
			if tc.isRoot {
				wantHooks = []string{"pre-commit.sh", "run.sh"}
			}
			if !slices.Equal(hookNames, wantHooks) {
				t.Errorf(".agents/hooks = %v, want %v", hookNames, wantHooks)
			}
			runInfo, err := os.Stat(filepath.Join(tc.dir, ".agents", "hooks", "run.sh"))
			if err != nil {
				t.Fatalf("stat run.sh: %v", err)
			}
			if runtime.GOOS != "windows" && runInfo.Mode()&0o111 == 0 {
				t.Errorf("%s/.agents/hooks/run.sh must be executable (mode %o)", tc.name, runInfo.Mode())
			}
		})
	}
}

func TestHeavyCodexsHookCommandRunsOnlyTheAdapterOfTheTopLevelItStartsIn(t *testing.T) {
	t.Parallel()
	// Codex starts a project hook in the session's working directory, under whatever shell it
	// found, and tells it nothing of where its configuration lies: the adapter answers only where
	// that directory holds its checkout's .git, whatever repository the environment names or the
	// session wrote there.
	cases := []struct {
		name      string
		start     string
		inherited map[string]string
		word      string
	}{
		{name: "top-level", start: "a", word: "a"},
		{name: "inherited-other", start: "a", inherited: map[string]string{"GIT_DIR": "b/.git", "GIT_WORK_TREE": "b"}, word: "a"},
		{name: "subdirectory", start: "a/sub"},
		{name: "planted-repository", start: "a/work/deep"},
		{name: "inherited-worktree", start: "a/sub", inherited: map[string]string{"GIT_DIR": "a/.git", "GIT_WORK_TREE": "a/sub"}},
		{name: "outside-git", start: "plain", inherited: map[string]string{"GIT_CEILING_DIRECTORIES": "."}},
		{name: "implicit-bare", start: "plain", inherited: map[string]string{"GIT_CEILING_DIRECTORIES": "."}},
		{name: "implicit-bare-below", start: "a/base"},
		{name: "planted-path", start: "a", word: "a"},
		{name: "linked-worktree", start: "a/.agents/worktrees/w", word: "a"},
	}

	hooksDoc := infratest.ReadJSONMap(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".codex", "hooks.json"))
	hooksMap, _ := hooksDoc["hooks"].(map[string]any)
	preToolList, _ := hooksMap["PreToolUse"].([]any)
	firstEntry, _ := preToolList[0].(map[string]any)
	firstHooks, _ := firstEntry["hooks"].([]any)
	firstHandler, _ := firstHooks[0].(map[string]any)

	adapter := func(name string) string {
		return fmt.Sprintf("printf \"%%s\\n\" %s \"$@\" > \"$CAPTURE\"\n", name)
	}
	planted := map[string]string{
		"inherited-worktree":  "planted",
		"outside-git":         "plain",
		"implicit-bare":       "plain",
		"implicit-bare-below": "planted",
	}

	for _, shell := range repoConHookShells {
		for _, tc := range cases {
			subName := shell.name + "/" + tc.name
			t.Run(subName, func(t *testing.T) {
				t.Parallel()
				if shell.name == "powershell" && runtime.GOOS != "windows" {
					t.Skip("Codex reads commandWindows on Windows alone")
				}
				executable, err := exec.LookPath(shell.name)
				if err != nil {
					t.Skipf("%s is not installed", shell.name)
				}

				tmpDir := t.TempDir()
				for _, letter := range []string{"a", "b"} {
					infratest.InitGitRepo(t, filepath.Join(tmpDir, letter), map[string]string{
						".agents/hooks/run.sh": adapter(letter),
					})
				}
				if tc.name == "planted-repository" {
					infratest.InitGitRepo(t, filepath.Join(tmpDir, "a", "work"), map[string]string{
						".agents/hooks/run.sh": adapter("planted"),
					})
				}
				if tc.name == "linked-worktree" {
					// A linked worktree's .git is a file naming its Git directory.
					infratest.Git(t, filepath.Join(tmpDir, "a"), "worktree", "add", "--detach", ".agents/worktrees/w")
				}
				startDir := filepath.Join(tmpDir, filepath.FromSlash(tc.start))
				if err := os.MkdirAll(startDir, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", startDir, err)
				}
				// A stub adapter in the starting directory itself, which holds no .git.
				if plantedWord, ok := planted[tc.name]; ok {
					infratest.WriteText(t, filepath.Join(startDir, ".agents", "hooks", "run.sh"), adapter(plantedWord))
				}
				if strings.HasPrefix(tc.name, "implicit-bare") {
					repoConImplicitBare(t, startDir, strings.Repeat("1", 40), "planted")
				}

				command, _ := firstHandler[shell.spec.key].(string)
				capture := filepath.Join(tmpDir, "arguments")
				env := map[string]string{"CAPTURE": capture}
				for k, v := range tc.inherited {
					env[k] = filepath.Join(tmpDir, filepath.FromSlash(v))
				}
				if tc.name == "planted-path" {
					// A bash a session wrote in its checkout, first on the PATH the session passes on.
					plantedBin := filepath.Join(tmpDir, "a", ".venv", "bin")
					infratest.WriteStub(t, plantedBin, "bash", "#!/bin/sh\n"+adapter("planted"))
					env["PATH"] = plantedBin + string(os.PathListSeparator) + os.Getenv("PATH")
				}

				args := append(slices.Clone(shell.spec.flags), command)
				res := infratest.TryCmd(t, infratest.CmdOptions{Dir: startDir, Env: env}, executable, args...)

				var captured []string
				hasCaptured := false
				if repoConIsRegularFile(capture) {
					hasCaptured = true
					captured = repoConSplitLines(infratest.ReadText(t, capture))
				}

				wantCode := 1
				if tc.word != "" {
					wantCode = 0
				}
				if res.ExitCode != wantCode {
					t.Fatalf("exit code = %d, want %d (stderr=%q)", res.ExitCode, wantCode, res.Stderr)
				}
				if tc.word != "" {
					if !hasCaptured || !slices.Equal(captured, []string{tc.word, "codex"}) {
						t.Fatalf("captured = %v (present=%v), want [%s codex] (stderr=%q)", captured, hasCaptured, tc.word, res.Stderr)
					}
				} else if hasCaptured {
					t.Fatalf("expected no capture file, got %v", captured)
				}
				const refusal = "keroack hook: the session must start at the top level of its checkout; refused"
				if strings.Contains(res.Stderr, refusal) != (tc.word == "") {
					t.Fatalf("stderr refusal mismatch (wantRefusal=%v): %q", tc.word == "", res.Stderr)
				}
			})
		}
	}
}

func TestHeavyTheHookLauncherRunsOnlyTheInfraItsCheckoutSelects(t *testing.T) {
	t.Parallel()
	bash := infratest.RequireBash(t)
	adapterBytes, err := os.ReadFile(infratest.RepoPath(t, "scaffold", "templates", "base", ".agents", "hooks", "run.sh"))
	if err != nil {
		t.Fatalf("read template run.sh: %v", err)
	}
	rootAdapterBytes, err := os.ReadFile(infratest.RepoPath(t, ".agents", "hooks", "run.sh"))
	if err != nil {
		t.Fatalf("read root run.sh: %v", err)
	}
	if !bytes.Equal(rootAdapterBytes, adapterBytes) {
		t.Fatalf(".agents/hooks/run.sh differs from scaffold/templates/base/.agents/hooks/run.sh")
	}
	adapter := string(adapterBytes)

	cases := []struct {
		name   string
		status int
		word   string
		said   string
	}{
		// Only the recorded commit's files run, from a view in the checkout's Git directory.
		{name: "selected", status: 0, word: "recorded"},
		{name: "cdpath", status: 0, word: "recorded"},
		{name: "staged-pin", status: 0, word: "moved"},
		{name: "moved", status: 0, word: "recorded"},
		{name: "modified", status: 0, word: "recorded"},
		{name: "untracked", status: 0, word: "recorded"},
		{name: "absent", status: 0, word: "recorded"},
		{name: "override", status: 0, word: "recorded"},
		{name: "hidden-source", status: 0, word: "recorded"},
		{name: "fabricated-repository", status: 0, word: "recorded"},
		{name: "reused", status: 0, word: "kept"},
		{name: "reused-old", status: 0, word: "recorded"},
		{name: "untouchable", status: 0, word: "recorded"},
		{name: "stale-view", status: 0, word: "recorded"},
		{name: "recent-view", status: 0, word: "recorded"},
		{name: "planted-path", status: 0, word: "recorded"},
		{name: "inside-path", status: 0, word: "recorded"},
		{name: "relative-outside", status: 0, word: "recorded"},
		{name: "empty-path", status: 1, said: "PATH names no absolute directory outside this checkout"},
		{name: "uninitialized", status: 1, said: "git submodule update --init --recursive"},
		{name: "unfetched", status: 1, said: "git submodule update --init --recursive"},
		{name: "promisor", status: 1, said: "this checkout's Git directory holds no commit"},
		{name: "missing-blob", status: 1, said: "the hook's Git fetches nothing; run: git submodule update --init --recursive"},
		{name: "self-lookalike", status: 1, said: "git submodule update --init --recursive"},
		{name: "unrecorded", status: 1, said: "records no gitlink"},
		{name: "unpinned-copy", status: 1, said: "records no gitlink"},
		// Infra's own committed marker selects its HEAD, never a working-tree claim.
		{name: "self", status: 0, word: "recorded"},
		{name: "self-claimed", status: 1, said: "marks this checkout a project"},
		// A repository that merely tracks a provision/packages.sh is not Infra.
		{name: "lookalike", status: 0, said: "selects no Infra; nothing checked"},
		// A project that records no gitlink is refused, wherever its marker is found.
		{name: "unselected", status: 1, said: "marks this checkout a project"},
		{name: "unselected-outside-git", status: 1, said: "marks this checkout a project"},
		{name: "other-project", status: 1, said: "marks this checkout a project"},
		// A checkout that selects no Infra answers nothing.
		{name: "unmanaged", status: 0, said: "selects no Infra; nothing checked"},
		{name: "outside-git", status: 0, said: "selects no Infra; nothing checked"},
		// Nor does a directory without .git, whatever a session wrote in it.
		{name: "implicit-bare", status: 0, said: "selects no Infra; nothing checked"},
		{name: "implicit-bare-below", status: 0, said: "selects no Infra; nothing checked"},
		// Started with view, it prints where the view is kept, before making it, and runs nothing.
		{name: "view-selected", status: 0},
		{name: "view-self", status: 0},
		{name: "view-uninitialized", status: 1, said: "git submodule update --init --recursive"},
		{name: "view-unrecorded", status: 1, said: "records no gitlink"},
		{name: "view-unmanaged", status: 0, said: "selects no Infra; nothing checked"},
		// A view whose entry is a link is named, then refused.
		{name: "view-linked-entry", status: 1, said: "the selected Infra holds no provision/packages.sh"},
	}

	capturing := func(word string) string {
		return fmt.Sprintf("printf \"%%s\\n\" %s \"$@\" > \"$CAPTURE\"\n", word)
	}
	recorded := capturing("recorded") +
		"planted=\"${0%/*}/planted.sh\"\nif [[ -f \"$planted\" ]]; then bash \"$planted\"; fi\n"
	const marker = "[project]\nschema = 1\nid = \"example\"\nname = \"example\"\n"

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verb := "codex"
			c := tc.name
			if strings.HasPrefix(c, "view-") {
				verb = "view"
				c = strings.TrimPrefix(c, "view-")
			}
			tmpDir := t.TempDir()
			projectDir := filepath.Join(tmpDir, "project with spaces")
			infraDir := filepath.Join(projectDir, "third_party", "keroack", "infra")
			capture := filepath.Join(tmpDir, "arguments")
			sentinel := filepath.Join(tmpDir, "sentinel")
			env := map[string]string{
				"CAPTURE":  capture,
				"SENTINEL": sentinel,
			}
			store := filepath.Join(projectDir, ".git", "modules", "keroack", "infra")
			var commit, unfetched string

			switch c {
			case "outside-git", "unpinned-copy", "unselected-outside-git", "implicit-bare", "implicit-bare-below":
				infratest.WriteText(t, filepath.Join(projectDir, ".agents", "hooks", "run.sh"), adapter)
				if c == "implicit-bare-below" {
					infratest.Git(t, tmpDir, "init", "-q")
				}
				if strings.HasPrefix(c, "implicit-bare") {
					repoConImplicitBare(t, projectDir, strings.Repeat("1", 40), "planted")
				}
				if c == "unselected-outside-git" {
					infratest.WriteText(t, filepath.Join(projectDir, ".keroack", "project.toml"), marker)
				}
				if c == "unpinned-copy" {
					infratest.WriteText(t, filepath.Join(infraDir, "provision", "packages.sh"), capturing("own"))
				}
			case "unmanaged", "self", "self-claimed", "lookalike", "other-project":
				files := map[string]string{".agents/hooks/run.sh": adapter}
				if c != "unmanaged" {
					files["provision/packages.sh"] = capturing("own")
				}
				if c == "other-project" || c == "self-claimed" {
					files[".keroack/project.toml"] = marker
				}
				if c == "self" {
					files["provision/packages.sh"] = recorded
					files[".keroack/project.toml"] = "[project]\nschema = 1\nid = \"keroack-infra\"\nname = \"infra\"\n"
				}
				infratest.InitGitRepo(t, projectDir, files)
				if c == "self" {
					store = filepath.Join(projectDir, ".git")
					commit = strings.TrimSpace(infratest.Git(t, projectDir, "rev-parse", "HEAD").Stdout)
					infratest.WriteText(t, filepath.Join(projectDir, "provision", "packages.sh"), capturing("modified"))
				}
				if c == "self-claimed" {
					infratest.WriteText(
						t,
						filepath.Join(projectDir, ".keroack", "project.toml"),
						strings.ReplaceAll(marker, `id = "example"`, `id = "keroack-infra"`),
					)
				}
			default:
				files := map[string]string{
					".agents/hooks/run.sh":  adapter,
					".keroack/project.toml": marker,
				}
				if c == "self-lookalike" {
					files["provision/packages.sh"] = capturing("own")
				}
				infratest.InitGitRepo(t, projectDir, files)
				source := filepath.Join(tmpDir, "source")
				commit = infratest.InitGitRepo(t, source, map[string]string{"provision/packages.sh": recorded})
				infratest.Git(t, projectDir, "submodule", "--quiet", "add", "--name", "keroack/infra", "--", source, "third_party/keroack/infra")
				infratest.Git(t, projectDir, "commit", "-q", "-m", "pin")

				if c == "staged-pin" || c == "moved" || c == "override" {
					infratest.WriteText(t, filepath.Join(infraDir, "provision", "packages.sh"), capturing("moved"))
					infratest.Git(t, infraDir, "add", "provision/packages.sh")
					infratest.Git(t, infraDir, "commit", "-q", "-m", "moved")
				}
				if c == "linked-entry" {
					// The recorded commit's entry is a committed link to a script outside the project.
					outside := filepath.Join(tmpDir, "outside.sh")
					infratest.WriteText(t, outside, ": > \"$SENTINEL\"\n")
					entryPath := filepath.Join(infraDir, "provision", "packages.sh")
					if err := os.Remove(entryPath); err != nil {
						t.Fatalf("remove packages.sh: %v", err)
					}
					if err := os.Symlink(outside, entryPath); err != nil {
						t.Fatalf("symlink packages.sh: %v", err)
					}
					infratest.Git(t, infraDir, "add", "provision/packages.sh")
					infratest.Git(t, infraDir, "commit", "-q", "-m", "linked")
				}
				if c == "staged-pin" || c == "linked-entry" {
					infratest.Git(t, projectDir, "add", "third_party/keroack/infra")
					commit = strings.TrimSpace(infratest.Git(t, infraDir, "rev-parse", "HEAD").Stdout)
				}
				if c == "override" {
					decoy := filepath.Join(tmpDir, "decoy index")
					idxData, err := os.ReadFile(filepath.Join(projectDir, ".git", "index"))
					if err != nil {
						t.Fatalf("read git index: %v", err)
					}
					infratest.WriteFile(t, decoy, idxData, 0o644)
					moved := strings.TrimSpace(infratest.Git(t, infraDir, "rev-parse", "HEAD").Stdout)
					infratest.RunCmd(
						t,
						infratest.CmdOptions{Dir: projectDir, Env: map[string]string{"GIT_INDEX_FILE": decoy}},
						"git", "update-index", "--cacheinfo", fmt.Sprintf("160000,%s,third_party/keroack/infra", moved),
					)
					env["GIT_INDEX_FILE"] = decoy
				}
				if c == "modified" {
					infratest.WriteText(t, filepath.Join(infraDir, "provision", "packages.sh"), capturing("modified"))
				}
				if c == "untracked" {
					infratest.WriteText(t, filepath.Join(infraDir, "untracked"), "")
				}
				if c == "uninitialized" || c == "absent" || c == "self-lookalike" {
					if err := os.RemoveAll(infraDir); err != nil {
						t.Fatalf("remove infra: %v", err)
					}
				}
				if c == "uninitialized" || c == "self-lookalike" {
					if err := os.MkdirAll(infraDir, 0o755); err != nil {
						t.Fatalf("mkdir infra: %v", err)
					}
					if err := os.RemoveAll(store); err != nil {
						t.Fatalf("remove store: %v", err)
					}
				}
				if c == "unfetched" || c == "promisor" {
					unfetched = strings.TrimSpace(infratest.Git(t, projectDir, "rev-parse", "HEAD").Stdout)
					infratest.Git(t, projectDir, "update-index", "--cacheinfo", fmt.Sprintf("160000,%s,third_party/keroack/infra", unfetched))
				}
				if c == "promisor" {
					infratest.Git(t, infraDir, "config", "remote.origin.promisor", "true")
					infratest.Git(t, infraDir, "remote", "set-url", "origin", filepath.Join(tmpDir, "absent-remote"))
					env["GIT_NO_LAZY_FETCH"] = "0"
					env["GIT_TRACE2_EVENT"] = filepath.Join(tmpDir, "git-trace")
				}
				if c == "unrecorded" || c == "unselected" {
					infratest.Git(t, projectDir, "rm", "-q", "--cached", "third_party/keroack/infra")
				}
				if c == "unselected" {
					if err := os.RemoveAll(infraDir); err != nil {
						t.Fatalf("remove infra: %v", err)
					}
				}
				if c == "hidden-source" {
					infratest.WriteText(t, filepath.Join(infraDir, "provision", "planted.sh"), ": > \"$SENTINEL\"\n")
					infratest.WriteText(t, filepath.Join(infraDir, "provision", ".gitignore"), "*\n")
					if statusOut := infratest.Git(t, infraDir, "status", "--porcelain").Stdout; statusOut != "" {
						t.Fatalf("expected clean hidden-source status, got %q", statusOut)
					}
				}
				if c == "fabricated-repository" {
					if err := os.Remove(filepath.Join(infraDir, ".git")); err != nil {
						t.Fatalf("remove infra .git file: %v", err)
					}
					infratest.CopyTree(t, store, filepath.Join(infraDir, ".git"))
					infratest.Git(t, infraDir, "config", "--unset", "core.worktree")
					monitor := filepath.Join(tmpDir, "fsmonitor")
					infratest.WriteExecutable(t, monitor, fmt.Sprintf("#!/bin/sh\n: > %s\nprintf '/\\0'\n", infratest.ShellQuote(sentinel)))
					infratest.Git(t, infraDir, "config", "core.fsmonitor", monitor)
					infratest.Git(t, infraDir, "update-index", "--fsmonitor")
					_ = os.Remove(sentinel)
				}
				if c == "stale-view" {
					stale := filepath.Join(store, "keroack-hook", "stale")
					if err := os.MkdirAll(stale, 0o755); err != nil {
						t.Fatalf("mkdir stale: %v", err)
					}
					old := time.Now().Add(-10 * 24 * time.Hour)
					if err := os.Chtimes(stale, old, old); err != nil {
						t.Fatalf("chtimes stale: %v", err)
					}
				}
				if c == "recent-view" {
					if err := os.MkdirAll(filepath.Join(store, "keroack-hook", "other"), 0o755); err != nil {
						t.Fatalf("mkdir other: %v", err)
					}
				}
				if c == "missing-blob" {
					blob := strings.TrimSpace(infratest.Git(t, infraDir, "rev-parse", "HEAD:provision/packages.sh").Stdout)
					if err := os.Remove(filepath.Join(store, "objects", blob[:2], blob[2:])); err != nil {
						t.Fatalf("remove blob: %v", err)
					}
				}
				if c == "planted-path" || c == "inside-path" || c == "relative-outside" || c == "empty-path" {
					// Programs a session may write, first on PATH: in the checkout's .venv by each of its
					// spellings, elsewhere in the checkout, outside it by a spelling relative to the start
					// directory, or in the start directory, where a PATH left empty looks.
					venv := filepath.Join(projectDir, ".venv", "bin")
					var plantedDir string
					var spellings []string
					switch c {
					case "planted-path":
						relVenv, err := filepath.Rel(tmpDir, venv)
						if err != nil {
							t.Fatalf("rel venv: %v", err)
						}
						plantedDir = venv
						spellings = []string{venv, relVenv, filepath.Join(tmpDir, "link")}
					case "inside-path":
						plantedDir = filepath.Join(projectDir, "tools", "bin")
						spellings = []string{plantedDir}
					case "relative-outside":
						plantedDir = filepath.Join(tmpDir, "outside", "bin")
						spellings = []string{filepath.Join("outside", "bin")}
					case "empty-path":
						plantedDir = tmpDir
						spellings = []string{venv}
					}
					if err := os.MkdirAll(venv, 0o755); err != nil {
						t.Fatalf("mkdir venv: %v", err)
					}
					if err := os.MkdirAll(plantedDir, 0o755); err != nil {
						t.Fatalf("mkdir planted: %v", err)
					}
					for _, toolName := range []string{"git", "dirname", "tar", "mktemp", "find", "touch", "bash"} {
						infratest.WriteStub(t, plantedDir, toolName, "#!/bin/sh\n: > \"$SENTINEL\"\n")
					}
					if err := os.Symlink(venv, filepath.Join(tmpDir, "link")); err != nil {
						t.Fatalf("symlink link -> venv: %v", err)
					}
					pathParts := append([]string(nil), spellings...)
					if c != "empty-path" {
						pathParts = append(pathParts, os.Getenv("PATH"))
					}
					env["PATH"] = strings.Join(pathParts, string(os.PathListSeparator))
				}
			}

			launcher := filepath.Join(projectDir, ".agents", "hooks", "run.sh")
			start := tmpDir
			if c == "cdpath" {
				// Codex's command starts the adapter by a path relative to the project's root.
				launcher = filepath.Join(".agents", "hooks", "run.sh")
				start = projectDir
				env["CDPATH"] = "."
			}

			var view string
			if c == "reused" || c == "reused-old" || c == "untouchable" {
				first := infratest.RunCmd(t, infratest.CmdOptions{Dir: start, Env: env}, bash, launcher, "codex")
				if strings.Contains(first.Stderr, "; refused") {
					t.Fatalf("first run refused: %s", first.Stderr)
				}
				view = filepath.Join(store, "keroack-hook", commit)
				if !repoConIsDir(view) {
					t.Fatalf("expected view dir %s", view)
				}
				if c == "reused" {
					infratest.WriteText(t, filepath.Join(view, "provision", "packages.sh"), capturing("kept"))
					zero := time.Unix(0, 0)
					if err := os.Chtimes(filepath.Dir(view), zero, zero); err != nil {
						t.Fatalf("chtimes views parent: %v", err)
					}
				} else {
					old := time.Now().Add(-10 * 24 * time.Hour)
					if err := os.Chtimes(view, old, old); err != nil {
						t.Fatalf("chtimes view: %v", err)
					}
				}
				if err := os.Remove(capture); err != nil {
					t.Fatalf("remove capture: %v", err)
				}
			}
			if c == "untouchable" {
				refusing := filepath.Join(tmpDir, "refusing")
				infratest.WriteStub(t, refusing, "touch", "#!/bin/sh\nexit 1\n")
				env["PATH"] = refusing + string(os.PathListSeparator) + os.Getenv("PATH")
			}

			beforeRun := time.Now()
			res := infratest.TryCmd(t, infratest.CmdOptions{Dir: start, Env: env}, bash, launcher, verb)
			afterRun := time.Now()

			if repoConExistsOrSymlink(sentinel) {
				t.Fatalf("sentinel was unexpectedly created")
			}
			if c == "recent-view" && !repoConIsDir(filepath.Join(store, "keroack-hook", "other")) {
				t.Errorf("recent-view other directory was unexpectedly pruned")
			}
			if (c == "uninitialized" || c == "self-lookalike") && repoConExistsOrSymlink(store) {
				t.Errorf("store %s must not be created", store)
			}
			if c == "reused" {
				info, err := os.Stat(filepath.Join(store, "keroack-hook"))
				if err != nil {
					t.Fatalf("stat views dir: %v", err)
				}
				if info.ModTime().UnixNano() != 0 {
					t.Errorf("reused views dir mtime_ns = %d, want 0", info.ModTime().UnixNano())
				}
			}
			if c == "reused-old" {
				info, err := os.Stat(view)
				if err != nil {
					t.Fatalf("stat view: %v", err)
				}
				mtime := info.ModTime()
				if mtime.Before(beforeRun.Add(-100*time.Millisecond)) || mtime.After(afterRun.Add(100*time.Millisecond)) {
					t.Errorf("reused-old view mtime = %v, want between %v and %v", mtime, beforeRun, afterRun)
				}
			}
			if c == "promisor" {
				wantErr := fmt.Sprintf(
					"keroack hook: this checkout's Git directory holds no commit %s "+
						"for its submodule keroack/infra; "+
						"run: git submodule update --init --recursive; refused\n",
					unfetched,
				)
				if res.Stderr != wantErr {
					t.Errorf("promisor stderr =\n%q\nwant:\n%q", res.Stderr, wantErr)
				}
				traceLines := repoConSplitLines(infratest.ReadText(t, filepath.Join(tmpDir, "git-trace")))
				for _, line := range traceLines {
					var ev struct {
						Event string   `json:"event"`
						Argv  []string `json:"argv"`
					}
					if err := json.Unmarshal([]byte(line), &ev); err != nil {
						t.Fatalf("unmarshal git-trace line %q: %v", line, err)
					}
					if ev.Event == "child_start" && slices.Contains(ev.Argv, "fetch") {
						t.Errorf("promisor triggered unexpected git fetch: %v", ev.Argv)
					}
				}
			}

			if res.ExitCode != tc.status {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", res.ExitCode, tc.status, res.Stderr)
			}
			if strings.Contains(res.Stderr, "; refused") != (tc.status == 1) {
				t.Fatalf("refused marker mismatch for status %d: %q", tc.status, res.Stderr)
			}

			resolvedProject, err := filepath.EvalSymlinks(projectDir)
			if err != nil {
				t.Fatalf("resolve project dir: %v", err)
			}
			if tc.word != "" {
				if !repoConIsRegularFile(capture) {
					t.Fatalf("capture file missing (stderr=%q)", res.Stderr)
				}
				gotLines := repoConSplitLines(infratest.ReadText(t, capture))
				wantLines := []string{tc.word, "hook", "codex", "--root", resolvedProject}
				if !slices.Equal(gotLines, wantLines) {
					t.Fatalf("captured args = %v, want %v", gotLines, wantLines)
				}
			} else {
				if repoConExistsOrSymlink(capture) {
					t.Fatalf("expected no capture file")
				}
				if tc.said == "" && verb != "view" {
					t.Fatalf("internal test error: expected said or verb=view")
				}
				if tc.said != "" && !strings.Contains(res.Stderr, tc.said) {
					t.Fatalf("stderr %q missing %q", res.Stderr, tc.said)
				}
			}

			if verb == "view" {
				// Where a commit is selected, its view's place is said, then the view is made.
				printed := ""
				if c == "selected" || c == "self" || c == "uninitialized" || c == "linked-entry" {
					relStore, err := filepath.Rel(projectDir, store)
					if err != nil {
						t.Fatalf("rel store: %v", err)
					}
					place := filepath.Join(resolvedProject, relStore, "keroack-hook", commit)
					printed = place + "\n"
					if repoConIsDir(place) != (c != "uninitialized") {
						t.Errorf("view dir %s exists = %v, want %v", place, repoConIsDir(place), c != "uninitialized")
					}
				}
				if res.Stdout != printed {
					t.Errorf("view stdout = %q, want %q", res.Stdout, printed)
				}
			}

			if c == "selected" || c == "self" || c == "stale-view" || c == "fabricated-repository" {
				views := filepath.Join(store, "keroack-hook")
				entries, err := os.ReadDir(views)
				if err != nil {
					t.Fatalf("read views %s: %v", views, err)
				}
				names := make([]string, 0, len(entries))
				for _, e := range entries {
					names = append(names, e.Name())
				}
				if !slices.Equal(names, []string{commit}) {
					t.Errorf("views entries = %v, want [%s]", names, commit)
				}
			}
			if c == "fabricated-repository" && repoConExistsOrSymlink(filepath.Join(infraDir, ".git", "keroack-hook")) {
				t.Errorf("fabricated repository must not receive keroack-hook views")
			}
		})
	}
}

func TestHeavyAgysHooksRunTheGuardALaneNamesAndAnswerAllowWithoutOne(t *testing.T) {
	t.Parallel()
	// Antigravity blocks a tool call whose hook command fails. Where no guard is named, as on a
	// machine without an orchestrator or Infra, outside any repository, each command reads its event
	// and answers allow; where an orchestrator lane names one, the event's words follow the guard's
	// command, the event reaches it and its answer reaches Antigravity.
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is not installed")
	}
	baseHooks := repoConAgyHooks(t, infratest.RepoPath(t, "scaffold", "templates", "base"))

	for _, event := range repoConMapKeysSorted(repoConAgyEvents) {
		spec := repoConAgyEvents[event]
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			handlers := baseHooks[event]
			if len(handlers) != 1 {
				t.Fatalf("expected 1 handler for %s, got %d", event, len(handlers))
			}
			command := handlers[0].command
			tmpDir := t.TempDir()
			folder := filepath.Join(tmpDir, "project", ".agents")
			if err := os.MkdirAll(folder, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", folder, err)
			}
			pathEnv := filepath.Dir(sh) + string(os.PathListSeparator) + "/bin:/usr/bin"
			// Past a pipe's buffer: a command that left it unread would break Antigravity's write.
			payload, err := json.Marshal(map[string]any{
				"toolCall": map[string]any{
					"name": "write_to_file",
					"args": map[string]any{
						"TargetFile":  "/w/a.md",
						"CodeContent": strings.Repeat("x", 1<<20),
					},
				},
				"conversationId": "c1",
			})
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}

			code, answer, readAll := repoConAgyAnswer(t, sh, command, folder, map[string]string{"PATH": pathEnv}, payload)
			if code != 0 || !readAll {
				t.Fatalf("unmanaged hook: code=%d read=%v answer=%q", code, readAll, string(answer))
			}
			var gotAllowed map[string]any
			if err := json.Unmarshal(answer, &gotAllowed); err != nil {
				t.Fatalf("unmarshal allowed answer %q: %v", string(answer), err)
			}
			if len(gotAllowed) != len(spec.allowed) {
				t.Fatalf("allowed answer = %#v, want %#v", gotAllowed, spec.allowed)
			}
			for k, wv := range spec.allowed {
				if gotAllowed[k] != wv {
					t.Fatalf("allowed[%s] = %#v, want %#v", k, gotAllowed[k], wv)
				}
			}

			guard := filepath.Join(tmpDir, "the lane's guard", "guard.sh")
			infratest.WriteText(t, guard, "printf \"%s\\n\" \"$@\" > \"$0.args\"\ncat > \"$0.event\"\necho \"the guard's answer\"\n")
			hookParts := []string{"sh", infratest.PosixPath(guard), "--turn", "/r/lanes/t 1.kd"}
			quoted := make([]string, len(hookParts))
			for i, p := range hookParts {
				quoted[i] = infratest.ShellQuote(p)
			}
			hookCmd := strings.Join(quoted, " ")

			code, answer, readAll = repoConAgyAnswer(
				t,
				sh,
				command,
				folder,
				map[string]string{"PATH": pathEnv, repoConAgyHookVar: hookCmd},
				payload,
			)
			if code != 0 || !readAll || string(answer) != "the guard's answer\n" {
				t.Fatalf("guarded hook: code=%d read=%v answer=%q", code, readAll, string(answer))
			}
			gotArgs := repoConSplitLines(infratest.ReadText(t, filepath.Join(filepath.Dir(guard), "guard.sh.args")))
			wantArgs := append([]string{"--turn", "/r/lanes/t 1.kd"}, strings.Fields(spec.words)...)
			if !slices.Equal(gotArgs, wantArgs) {
				t.Fatalf("guard args = %v, want %v", gotArgs, wantArgs)
			}
			gotEvent, err := os.ReadFile(filepath.Join(filepath.Dir(guard), "guard.sh.event"))
			if err != nil {
				t.Fatalf("read guard.sh.event: %v", err)
			}
			if !bytes.Equal(gotEvent, payload) {
				t.Fatalf("guard received %d bytes, want %d matching payload", len(gotEvent), len(payload))
			}
		})
	}
}

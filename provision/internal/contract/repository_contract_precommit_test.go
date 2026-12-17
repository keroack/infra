package contract_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

type repoConPreCommitHook struct {
	ID              string    `yaml:"id"`
	Args            *[]string `yaml:"args"`
	Files           string    `yaml:"files"`
	Exclude         string    `yaml:"exclude"`
	LanguageVersion string    `yaml:"language_version"`
	PassFilenames   *bool     `yaml:"pass_filenames"`
	Stages          []string  `yaml:"stages"`
	Types           []string  `yaml:"types"`
	TypesOr         []string  `yaml:"types_or"`
	ExcludeTypes    []string  `yaml:"exclude_types"`
}

type repoConPreCommitRepo struct {
	Repo  string                 `yaml:"repo"`
	Rev   string                 `yaml:"rev"`
	Hooks []repoConPreCommitHook `yaml:"hooks"`
}

type repoConPreCommitConfig struct {
	DefaultStages []string               `yaml:"default_stages"`
	Repos         []repoConPreCommitRepo `yaml:"repos"`
}

type repoConHookPair struct {
	repo string
	id   string
}

var repoConRuffRevLineRe = regexp.MustCompile(`repo: https://github\.com/astral-sh/ruff-pre-commit\n\s+rev: [0-9a-f]{40}  # v(\S+)\n`)

func repoConParsePreCommit(t testing.TB, text string) repoConPreCommitConfig {
	t.Helper()
	var cfg repoConPreCommitConfig
	if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
		t.Fatalf("unmarshal pre-commit config: %v", err)
	}
	return cfg
}

func repoConHookMapByID(cfg repoConPreCommitConfig) map[string]repoConPreCommitHook {
	out := map[string]repoConPreCommitHook{}
	for _, repo := range cfg.Repos {
		for _, hook := range repo.Hooks {
			out[hook.ID] = hook
		}
	}
	return out
}

func repoConHookPairs(cfg repoConPreCommitConfig) []repoConHookPair {
	var pairs []repoConHookPair
	for _, repo := range cfg.Repos {
		for _, hook := range repo.Hooks {
			pairs = append(pairs, repoConHookPair{repo: repo.Repo, id: hook.ID})
		}
	}
	return pairs
}

func repoConProfilePreCommitText(t testing.TB, profile string) string {
	t.Helper()
	if profile == "root" {
		return infratest.ReadText(t, infratest.RepoPath(t, ".pre-commit-config.yaml"))
	}
	return repoConRenderedPreCommit(t, profile)
}

func repoConFilterByIncludeExclude(t testing.TB, filenames []string, include, exclude string) []string {
	t.Helper()
	var incRe, excRe *regexp.Regexp
	if include != "" {
		incRe = repoConCompilePythonRegex(t, include)
	}
	if exclude != "" {
		excRe = repoConCompilePythonRegex(t, exclude)
	}
	var out []string
	for _, name := range filenames {
		if incRe != nil && !incRe.MatchString(name) {
			continue
		}
		if excRe != nil && excRe.MatchString(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

func repoConPathTags(t testing.TB, dir, rel string) map[string]bool {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		t.Fatalf("lstat %s: %v", full, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return map[string]bool{"symlink": true}
	}
	if info.IsDir() {
		return map[string]bool{"directory": true}
	}
	if !info.Mode().IsRegular() {
		return map[string]bool{}
	}
	tags := map[string]bool{"file": true}
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read %s: %v", full, err)
	}
	if !bytes.ContainsRune(data, 0) && utf8.Valid(data) {
		tags["text"] = true
	} else {
		tags["binary"] = true
	}
	return tags
}

func repoConClassifyByTypes(
	t testing.TB,
	dir string,
	filenames []string,
	types, typesOr, excludeTypes []string,
) map[string]bool {
	t.Helper()
	selected := map[string]bool{}
	for _, rel := range filenames {
		tags := repoConPathTags(t, dir, rel)
		ok := true
		for _, want := range types {
			if !tags[want] {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if len(typesOr) > 0 {
			matched := false
			for _, candidate := range typesOr {
				if tags[candidate] {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		excluded := false
		for _, bad := range excludeTypes {
			if tags[bad] {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		selected[rel] = true
	}
	return selected
}

func TestRootWhitespaceExclusionsCoverOnlyProviderSymlinks(t *testing.T) {
	t.Parallel()
	cfg := repoConParsePreCommit(t, infratest.ReadText(t, infratest.RepoPath(t, ".pre-commit-config.yaml")))
	hooks := repoConHookMapByID(cfg)
	projections := repoConProviderProjections()
	projectionKeys := repoConMapKeysSorted(projections)

	for _, hookID := range []string{"end-of-file-fixer", "mixed-line-ending", "trailing-whitespace"} {
		exclude := repoConCompilePythonRegex(t, hooks[hookID].Exclude)
		for _, projection := range projectionKeys {
			if !exclude.MatchString(projection) {
				t.Errorf("%s exclude must match projection %s", hookID, projection)
			}
		}
		for _, projection := range projectionKeys {
			target := projections[projection]
			if !strings.HasPrefix(target, "../../") {
				continue
			}
			canonical := strings.TrimPrefix(target, "../../")
			if strings.Contains(target, "/skills/") {
				canonical += "/SKILL.md"
			}
			if exclude.MatchString(canonical) {
				t.Errorf("%s exclude must not match canonical %s", hookID, canonical)
			}
		}
	}
}

func TestRootAndScaffoldPreCommitConfigsExposeProfileQualityHooks(t *testing.T) {
	t.Parallel()
	rootCfg := repoConParsePreCommit(t, repoConProfilePreCommitText(t, "root"))
	rootHooks := repoConHookPairs(rootCfg)

	goHooks := repoConHookPairs(repoConParsePreCommit(t, repoConProfilePreCommitText(t, "go")))
	if !slices.Equal(rootHooks, goHooks) {
		t.Fatalf("root hooks = %v, want %v", rootHooks, goHooks)
	}

	rootHookMap := repoConHookMapByID(rootCfg)
	actionlintFiles := repoConCompilePythonRegex(t, rootHookMap["actionlint"].Files)
	for _, workflow := range []string{
		".github/workflows/quality.yaml",
		"scaffold/templates/toolchain/bake/.github/workflows/quality.yaml",
		"scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
		"scaffold/templates/starter/dart-tui/.github/workflows/quality.yaml",
		"scaffold/templates/starter/flutter-app/.github/workflows/quality.yaml",
	} {
		if !actionlintFiles.MatchString(workflow) {
			t.Errorf("actionlint files pattern does not match %s", workflow)
		}
	}

	generic := map[string]bool{}
	for _, pair := range rootHooks {
		if pair.id != "gofmt" {
			generic[pair.id] = true
		}
	}

	profileHooks := map[string][]string{
		"dart":    {"dart-pub-get", "dart-format", "dart-analyze"},
		"flutter": {"flutter-pub-get", "flutter-gen-l10n", "dart-format", "flutter-analyze"},
		"go":      {"gofmt"},
		"python":  {"ruff-format", "ruff-check", "mypy"},
		"rust":    {"rustfmt"},
	}
	for _, profile := range repoConMapKeysSorted(profileHooks) {
		observed := map[string]bool{}
		for _, pair := range repoConHookPairs(repoConParsePreCommit(t, repoConProfilePreCommitText(t, profile))) {
			observed[pair.id] = true
		}
		want := map[string]bool{}
		for id := range generic {
			want[id] = true
		}
		for _, id := range profileHooks[profile] {
			want[id] = true
		}
		if !slices.Equal(repoConMapKeysSorted(observed), repoConMapKeysSorted(want)) {
			t.Errorf("profile %s hooks = %v, want %v", profile, repoConMapKeysSorted(observed), repoConMapKeysSorted(want))
		}
	}
}

func TestHeavyMypyHookChecksEveryOwnedPythonSource(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	cfg := repoConParsePreCommit(t, repoConProfilePreCommitText(t, "python"))
	mypy, ok := repoConHookMapByID(cfg)["mypy"]
	if !ok {
		t.Fatalf("missing mypy hook in rendered python pre-commit config")
	}
	// mypy checks what [tool.mypy] names, whichever files a commit touches.
	if mypy.PassFilenames == nil || *mypy.PassFilenames {
		t.Fatalf("mypy pass_filenames = %v, want false", mypy.PassFilenames)
	}

	var pyproject struct {
		Tool struct {
			Mypy struct {
				Files []string `toml:"files"`
			} `toml:"mypy"`
		} `toml:"tool"`
	}
	pyproject = infratest.ReadTOML[struct {
		Tool struct {
			Mypy struct {
				Files []string `toml:"files"`
			} `toml:"mypy"`
		} `toml:"tool"`
	}](t, filepath.Join(root, "tools", "pytest", "pyproject.toml"))
	roots := pyproject.Tool.Mypy.Files

	listed := strings.Split(infratest.Git(t, root, "ls-files", "-z", "--", "*.py", "*.pyi").Stdout, "\x00")
	// Skills carry vendored and synchronized scripts; templates are checked where rendered; the
	// planner's fixtures are data its tests read; standalone stdlib helper scripts live outside
	// the tools/pytest Python component.
	standaloneHelpers := map[string]bool{
		"tools/cmd/project/install-git-hooks.py":             true,
		"tools/native/layer-cache-decoder/prepare-vendor.py": true,
	}
	var pytestOwned []string
	var stray []string
	for _, p := range listed {
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, ".agents/skills/") ||
			strings.HasPrefix(p, "scaffold/skills/") ||
			strings.HasPrefix(p, "scaffold/templates/") ||
			strings.HasPrefix(p, "provision/internal/project/testdata/") {
			continue
		}
		if rel, ok := strings.CutPrefix(p, "tools/pytest/"); ok {
			pytestOwned = append(pytestOwned, rel)
			continue
		}
		if !standaloneHelpers[p] {
			stray = append(stray, p)
		}
	}
	if len(pytestOwned) == 0 {
		t.Fatalf("expected owned Python sources under tools/pytest/")
	}
	if len(stray) != 0 {
		t.Fatalf("unexpected owned Python sources outside tools/pytest/ and known helpers: %v", stray)
	}
	var uncovered []string
	for _, rel := range pytestOwned {
		covered := false
		for _, r := range roots {
			if rel == r || strings.HasPrefix(rel, r+"/") {
				covered = true
				break
			}
		}
		if !covered {
			uncovered = append(uncovered, "tools/pytest/"+rel)
		}
	}
	if len(uncovered) != 0 {
		t.Fatalf("tools/pytest Python files not covered by [tool.mypy].files (%v): %v", roots, uncovered)
	}
}

func TestRuffFormatsBeforeItLints(t *testing.T) {
	t.Parallel()
	cfg := repoConParsePreCommit(t, repoConProfilePreCommitText(t, "python"))
	var ruffRepo *repoConPreCommitRepo
	for i := range cfg.Repos {
		if cfg.Repos[i].Repo == "https://github.com/astral-sh/ruff-pre-commit" {
			ruffRepo = &cfg.Repos[i]
			break
		}
	}
	if ruffRepo == nil {
		t.Fatalf("python profile missing ruff-pre-commit repo")
	}
	ids := make([]string, len(ruffRepo.Hooks))
	for i, h := range ruffRepo.Hooks {
		ids[i] = h.ID
	}
	if !slices.Equal(ids, []string{"ruff-format", "ruff-check"}) {
		t.Fatalf("ruff hooks = %v, want [ruff-format ruff-check]", ids)
	}
	if ruffRepo.Hooks[0].Args != nil {
		t.Errorf("ruff-format args = %v, want nil", *ruffRepo.Hooks[0].Args)
	}
	if ruffRepo.Hooks[1].Args == nil || !slices.Equal(*ruffRepo.Hooks[1].Args, []string{"--fix"}) {
		t.Errorf("ruff-check args = %v, want [--fix]", ruffRepo.Hooks[1].Args)
	}
}

func TestSharedHookRepositoriesPinOneRevisionEverywhere(t *testing.T) {
	t.Parallel()
	revisions := map[string]map[string]bool{}
	for _, profile := range []string{"root", "python", "dart", "flutter", "rust"} {
		text := repoConProfilePreCommitText(t, profile)
		cfg := repoConParsePreCommit(t, text)
		for _, repo := range cfg.Repos {
			if repo.Repo == "local" || repo.Repo == "meta" {
				continue
			}
			if !repoConHex40Re.MatchString(repo.Rev) {
				t.Errorf("%s (%s): rev %q is not a 40-hex commit", profile, repo.Repo, repo.Rev)
			}
			revCommentRe := regexp.MustCompile(`rev: ` + regexp.QuoteMeta(repo.Rev) + `  # v\S+\n`)
			if !revCommentRe.MatchString(text) {
				t.Errorf("%s (%s): rev %s missing `# v<version>` comment", profile, repo.Repo, repo.Rev)
			}
			if revisions[repo.Repo] == nil {
				revisions[repo.Repo] = map[string]bool{}
			}
			revisions[repo.Repo][repo.Rev] = true
		}
	}
	for _, repo := range repoConMapKeysSorted(revisions) {
		if len(revisions[repo]) > 1 {
			t.Errorf("hook repo %s pinned to multiple revisions: %v", repo, repoConMapKeysSorted(revisions[repo]))
		}
	}
}

func TestRuffDependencyMatchesTheRuffHook(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	text := repoConProfilePreCommitText(t, "python")
	m := repoConRuffRevLineRe.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("python: could not match ruff-pre-commit rev comment")
	}
	want := "ruff==" + m[1]
	projects := []string{
		filepath.Join(root, "tools", "pytest", "pyproject.toml"),
		filepath.Join(root, "scaffold", "templates", "starter", "python-library", "pyproject.toml"),
		filepath.Join(root, "scaffold", "templates", "starter", "python-service", "pyproject.toml"),
		filepath.Join(root, "scaffold", "templates", "starter", "python-workspace", "pyproject.toml"),
	}
	for _, projectPath := range projects {
		var doc struct {
			DependencyGroups map[string][]string `toml:"dependency-groups"`
		}
		doc = infratest.ReadTOML[struct {
			DependencyGroups map[string][]string `toml:"dependency-groups"`
		}](t, projectPath)
		if !slices.Contains(doc.DependencyGroups["dev"], want) {
			t.Errorf("%s dev dependencies missing %q: %v", projectPath, want, doc.DependencyGroups["dev"])
		}
	}
}

func TestPrettierRunsTheProvisionedNode(t *testing.T) {
	t.Parallel()
	// pre-commit takes no Node under the home directory for an installed one, and nodeenv's
	// default is Node's newest release, a prerelease included: the hook names the system Node,
	// which every project's development and quality lane provision.
	layer := repoConParsePreCommit(t, infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "pre-commit", "base.yaml")))
	var prettierHooks []repoConPreCommitHook
	for _, repo := range layer.Repos {
		if repo.Repo == "https://github.com/rbubley/mirrors-prettier" {
			prettierHooks = repo.Hooks
			break
		}
	}
	if len(prettierHooks) != 1 {
		t.Fatalf("expected 1 prettier hook, got %d", len(prettierHooks))
	}
	if prettierHooks[0].LanguageVersion != "system" {
		t.Errorf("prettier language_version = %q, want system", prettierHooks[0].LanguageVersion)
	}
	var reg struct {
		Project struct {
			Develop []string `toml:"develop"`
			Quality struct {
				Capabilities []string `toml:"capabilities"`
			} `toml:"quality"`
		} `toml:"project"`
	}
	reg = infratest.ReadTOML[struct {
		Project struct {
			Develop []string `toml:"develop"`
			Quality struct {
				Capabilities []string `toml:"capabilities"`
			} `toml:"quality"`
		} `toml:"project"`
	}](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))

	if !slices.Contains(reg.Project.Develop, "node") {
		t.Errorf("project.develop missing node: %v", reg.Project.Develop)
	}
	if !slices.Contains(reg.Project.Quality.Capabilities, "node") {
		t.Errorf("project.quality.capabilities missing node: %v", reg.Project.Quality.Capabilities)
	}
}

func TestHeavyPrettierSelectsOwnedText(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	baseLayer := repoConParsePreCommit(t, infratest.ReadText(t, filepath.Join(root, "scaffold", "pre-commit", "base.yaml")))
	var basePrettierRev string
	for _, repo := range baseLayer.Repos {
		if repo.Repo == "https://github.com/rbubley/mirrors-prettier" {
			basePrettierRev = repo.Rev
			break
		}
	}

	for _, profile := range []string{"root", "python", "dart", "flutter"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			cfg := repoConParsePreCommit(t, repoConProfilePreCommitText(t, profile))
			var prettierRepo *repoConPreCommitRepo
			for i := range cfg.Repos {
				if cfg.Repos[i].Repo == "https://github.com/rbubley/mirrors-prettier" {
					prettierRepo = &cfg.Repos[i]
					break
				}
			}
			if prettierRepo == nil {
				t.Fatalf("%s missing mirrors-prettier repo", profile)
			}
			if prettierRepo.Rev != basePrettierRev {
				t.Errorf("%s prettier rev = %q, want %q", profile, prettierRepo.Rev, basePrettierRev)
			}
			if len(prettierRepo.Hooks) != 1 {
				t.Fatalf("%s prettier hooks count = %d, want 1", profile, len(prettierRepo.Hooks))
			}
			hook := prettierRepo.Hooks[0]
			if hook.ID != "prettier" {
				t.Errorf("hook id = %q, want prettier", hook.ID)
			}
			if hook.Args == nil || !slices.Equal(*hook.Args, []string{"--ignore-path=.prettierignore"}) {
				t.Errorf("hook args = %v, want [--ignore-path=.prettierignore]", hook.Args)
			}
			stages := hook.Stages
			if len(stages) == 0 {
				stages = cfg.DefaultStages
			}
			if !slices.Equal(stages, []string{"pre-commit"}) {
				t.Errorf("hook stages = %v, want [pre-commit]", stages)
			}

			configRoot := filepath.Join(root, "scaffold", "templates", "base")
			if profile == "root" {
				configRoot = root
			}
			prettier := infratest.ReadJSONMap(t, filepath.Join(configRoot, ".prettierrc.json"))
			wantPrettier := map[string]any{
				"overrides": []any{
					map[string]any{"files": "*.arb", "options": map[string]any{"parser": "json"}},
					map[string]any{"files": "**/SKILL.md", "options": map[string]any{"parser": "markdown"}},
				},
			}
			if !reflect.DeepEqual(prettier, wantPrettier) {
				t.Errorf(".prettierrc.json = %#v, want %#v", prettier, wantPrettier)
			}

			settings := infratest.ReadJSONMap(t, filepath.Join(configRoot, ".vscode", "settings_recommended.json"))
			for _, lang := range []string{"json", "jsonc", "markdown"} {
				langCfg, _ := settings["["+lang+"]"].(map[string]any)
				if langCfg["editor.defaultFormatter"] != "esbenp.prettier-vscode" {
					t.Errorf("[%s] editor.defaultFormatter = %#v, want esbenp.prettier-vscode", lang, langCfg["editor.defaultFormatter"])
				}
			}

			cases := map[string]bool{
				"README.md":                                         true,
				"AGENTS.md":                                         true,
				"docs/table with spaces.markdown":                   true,
				"config.json":                                       true,
				"config.jsonc":                                      true,
				"sample.code-workspace":                             true,
				"lib/l10n/app_en.arb":                               true,
				".vscode/settings_recommended.json":                 true,
				".claude/settings.json":                             true,
				".agents/hooks.json":                                true,
				".agents/PLANS.md":                                  false,
				".agents/TASKS.md":                                  false,
				".agents/plans/notes.md":                            false,
				".agents/worktrees/lane/README.md":                  false,
				".zcode/plans/notes.md":                             false,
				".zcode/workflow-drafts/draft.md":                   false,
				".zcode/workflow-runs/record.json":                  false,
				".claude/worktrees/task/README.md":                  false,
				".qwen/worktrees/task/README.md":                    false,
				".agents/rules/python.md":                           profile == "root",
				".agents/rules/python-uv.md":                        profile == "root",
				".agents/skills/example/SKILL.md":                   false,
				"scaffold/skills/example/SKILL.md":                  false,
				"scaffold/templates/starter/example/README.md":      true,
				"scaffold/templates/starter/example/AGENTS.md":      true,
				"scaffold/templates/starter/example/notes.markdown": true,
				"scaffold/templates/base/.prettierrc.json":          true,
				".claude/CLAUDE.md":                                 false,
				".claude/rules/python.md":                           false,
				".claude/rules/python-uv.md":                        false,
				".claude/skills/example/SKILL.md":                   false,
				"package-lock.json":                                 false,
				"nested/npm-shrinkwrap.json":                        false,
				"app.android-arm64.map.json":                        false,
				"doc/api/index.json":                                true,
				"nested/doc/api/index.md":                           true,
				"tests/config.json":                                 true,
				"src/building/config.json":                          true,
				"docs/third_party.md":                               true,
				"pubspec.yaml":                                      false,
				"pubspec.lock":                                      false,
				"uv.lock":                                           false,
				"source.py":                                         false,
				"source.dart":                                       false,
				"source.js":                                         false,
				"index.html":                                        false,
			}
			for _, dir := range []string{
				"third_party",
				"node_modules",
				".venv",
				".dart_tool",
				".pub",
				".pub-cache",
				"build",
				"dist",
				"coverage",
				"htmlcov",
			} {
				cases[dir+"/config.json"] = false
				cases["nested/"+dir+"/README.md"] = false
			}

			tmpDir := t.TempDir()
			for _, rel := range repoConMapKeysSorted(cases) {
				infratest.WriteText(t, filepath.Join(tmpDir, filepath.FromSlash(rel)), "format me\n")
			}
			if err := os.Symlink(filepath.Join(tmpDir, "README.md"), filepath.Join(tmpDir, "linked.md")); err != nil {
				t.Fatalf("symlink linked.md: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(tmpDir, "submodule.md"), 0o755); err != nil {
				t.Fatalf("mkdir submodule.md: %v", err)
			}
			cases["linked.md"] = false
			cases["submodule.md"] = false

			allNames := repoConMapKeysSorted(cases)
			filtered := repoConFilterByIncludeExclude(t, allNames, hook.Files, hook.Exclude)
			selected := repoConClassifyByTypes(t, tmpDir, filtered, hook.Types, hook.TypesOr, hook.ExcludeTypes)

			var want []string
			for _, rel := range allNames {
				if cases[rel] {
					want = append(want, rel)
				}
			}
			got := repoConMapKeysSorted(selected)
			if !slices.Equal(got, want) {
				t.Fatalf("prettier selected for %s mismatch:\ngot:  %v\nwant: %v", profile, got, want)
			}
		})
	}
}

func TestOnlyTheBundledDecoderIsExemptFromTheLargeFileHook(t *testing.T) {
	t.Parallel()
	cfg := repoConParsePreCommit(t, infratest.ReadText(t, infratest.RepoPath(t, ".pre-commit-config.yaml")))
	hook, ok := repoConHookMapByID(cfg)["check-added-large-files"]
	if !ok {
		t.Fatalf("missing check-added-large-files hook")
	}
	const asset = ".github/actions/images/bin/layer-cache-decoder-linux-amd64"
	ordinary := []string{asset + "\n", asset + ".bak", "nested/" + asset, "tools/ordinary-large.txt"}
	candidates := append([]string{asset}, ordinary...)
	selected := repoConFilterByIncludeExclude(t, candidates, hook.Files, hook.Exclude)
	if !slices.Equal(selected, ordinary) {
		t.Fatalf("check-added-large-files selected = %q, want %q", selected, ordinary)
	}
	if hook.Args == nil || !slices.Equal(*hook.Args, []string{"--maxkb=512"}) {
		t.Errorf("check-added-large-files args = %v, want [--maxkb=512]", hook.Args)
	}
}

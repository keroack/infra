package contract_test

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/keroack/infra/internal/infratest"
	"github.com/keroack/infra/provision/internal/project"
)

var (
	preCommitToolchains      = []string{"cmake", "dart", "flutter", "go", "python", "rust"}
	preCommitWhitespaceHooks = []string{"end-of-file-fixer", "mixed-line-ending", "trailing-whitespace"}
	preCommitVerbatimFiles   = []string{"fixtures/kept original+(1)[x]{2}$^.txt", "fixtures/#tag.txt"}
	preCommitRenderedHeader  = regexp.MustCompile(`^# Infra renders this file from its pre-commit layers \(base, [^)]+\);\n`)
	preCommitRevLineRe       = regexp.MustCompile(`(?m)^\s+rev:\s+([^\s#]+)`)
	preCommitSHA40Re         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	preCommitWorkflowPathRe  = regexp.MustCompile(`(^|/)\.github/workflows/[^/]+\.ya?ml$`)
	preCommitReasonLineRe    = regexp.MustCompile(`(?m)^(@rem |rem |// )?# Native gap:.*(?:\r?\n|$)`)
)

func preCommitNearMisses() []string {
	out := []string{
		"fixtures/keptoriginal+(1)[x]{2}$^.txt",
		"fixtures/kept original(1)[x]{2}$^.txt",
		"fixtures/tag.txt",
	}
	for _, p := range preCommitVerbatimFiles {
		out = append(out, p+".orig")
	}
	for _, p := range preCommitVerbatimFiles {
		out = append(out, "nested/"+p)
	}
	for _, p := range preCommitVerbatimFiles {
		out = append(out, strings.ToUpper(p))
	}
	out = append(out, "ordinary.txt", "patches/context.diff")
	return out
}

type preCommitRegistryResult struct {
	reg *project.Registry
	err error
}

var preCommitLoadRegistryOnce = sync.OnceValue(func() preCommitRegistryResult {
	root, err := infratest.FindRepoRoot()
	if err != nil {
		return preCommitRegistryResult{err: err}
	}
	reg, err := project.LoadRegistry(filepath.Join(root, "scaffold", "templates", "registry.toml"))
	return preCommitRegistryResult{reg: reg, err: err}
})

func preCommitRenderToolchainInProcess(t *testing.T, toolchain string) string {
	t.Helper()
	loaded := preCommitLoadRegistryOnce()
	if loaded.err != nil {
		t.Fatal(loaded.err)
	}
	dir := t.TempDir()
	infratest.WriteText(t, filepath.Join(dir, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"rendered\"\n")
	for rel, content := range infratest.ToolchainFiles(t, toolchain) {
		infratest.WriteText(t, filepath.Join(dir, filepath.FromSlash(rel)), content)
	}
	rendered, err := loaded.reg.PreCommit(dir, infratest.RepoRoot(t))
	if err != nil {
		t.Fatalf("render pre-commit for %s: %v", toolchain, err)
	}
	if !preCommitRenderedHeader.MatchString(rendered) {
		t.Fatalf("rendered %s pre-commit detected no toolchain:\n%s", toolchain, rendered)
	}
	return rendered
}

type preCommitNamedConfig struct {
	name    string
	content string
}

func preCommitAllConfigsInProcess(t *testing.T, includeBase bool) []preCommitNamedConfig {
	t.Helper()
	var out []preCommitNamedConfig
	if includeBase {
		out = append(out, preCommitNamedConfig{
			name:    "base",
			content: infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "pre-commit", "base.yaml")),
		})
	}
	out = append(out, preCommitNamedConfig{
		name:    "infra",
		content: infratest.ReadText(t, infratest.RepoPath(t, ".pre-commit-config.yaml")),
	})
	for _, tc := range preCommitToolchains {
		out = append(out, preCommitNamedConfig{
			name:    tc,
			content: preCommitRenderToolchainInProcess(t, tc),
		})
	}
	return out
}

func preCommitParseYAMLMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("unmarshal YAML: %v", err)
	}
	return doc
}

func preCommitFindHooks(cfg map[string]any, id string) []map[string]any {
	var found []map[string]any
	repos, _ := cfg["repos"].([]any)
	for _, rawRepo := range repos {
		repo, _ := rawRepo.(map[string]any)
		hooks, _ := repo["hooks"].([]any)
		for _, rawHook := range hooks {
			hook, _ := rawHook.(map[string]any)
			if hook["id"] == id {
				found = append(found, hook)
			}
		}
	}
	return found
}

func preCommitSingleHook(t *testing.T, cfg map[string]any, id string) map[string]any {
	t.Helper()
	hooks := preCommitFindHooks(cfg, id)
	if len(hooks) != 1 {
		t.Fatalf("expected 1 hook %q, found %d", id, len(hooks))
	}
	return hooks[0]
}

// preCommitPyRegex compiles Python regexes used in pre-commit configs (including (?x) verbose
// mode, \Z end-of-string, and top-level anchored negative lookaheads ^(?!...)...) into native RE2.
type preCommitPyRegex struct {
	pos  *regexp.Regexp
	negs []*regexp.Regexp
}

func (r *preCommitPyRegex) MatchString(s string) bool {
	for _, neg := range r.negs {
		if neg.MatchString(s) {
			return false
		}
	}
	return r.pos.MatchString(s)
}

func preCommitTranslateVerbose(pattern string) string {
	verbose := false
	if after, ok := strings.CutPrefix(pattern, "(?x)"); ok {
		verbose = true
		pattern = after
	}
	var b strings.Builder
	b.Grow(len(pattern))
	inClass := false
	classFirst := false
	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '\\' && i+1 < len(pattern) {
			next := pattern[i+1]
			i++
			if inClass {
				classFirst = false
				b.WriteByte('\\')
				b.WriteByte(next)
				continue
			}
			if next == 'Z' {
				b.WriteString(`\z`)
				continue
			}
			if verbose && (next == ' ' || next == '#' || next == '\t') {
				b.WriteByte(next)
				continue
			}
			b.WriteByte('\\')
			b.WriteByte(next)
			continue
		}
		if inClass {
			b.WriteByte(ch)
			if ch == ']' && !classFirst {
				inClass = false
			} else if classFirst && ch == '^' {
				// Keep classFirst true so `[^]` treats `]` as literal.
			} else {
				classFirst = false
			}
			continue
		}
		if ch == '[' {
			inClass = true
			classFirst = true
			b.WriteByte(ch)
			continue
		}
		if verbose {
			if ch == '#' {
				for i+1 < len(pattern) && pattern[i+1] != '\n' {
					i++
				}
				continue
			}
			if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' || ch == '\v' {
				continue
			}
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func preCommitFindMatchingParen(s string, openIdx int) (int, error) {
	depth := 0
	inClass := false
	classFirst := false
	for i := openIdx; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) {
			if inClass {
				classFirst = false
			}
			i++
			continue
		}
		if inClass {
			if ch == ']' && !classFirst {
				inClass = false
			} else if !(classFirst && ch == '^') {
				classFirst = false
			}
			continue
		}
		switch ch {
		case '[':
			inClass = true
			classFirst = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return -1, fmt.Errorf("unbalanced '(' in regex %q", s)
}

func preCommitCompilePyRegex(t *testing.T, raw string, multilineDotall bool) *preCommitPyRegex {
	t.Helper()
	translated := preCommitTranslateVerbose(raw)
	prefix := ""
	if multilineDotall {
		prefix = "(?ms)"
	}

	var anchor string
	rest := translated
	if strings.HasPrefix(rest, "^") {
		anchor = "^"
		rest = rest[1:]
	} else if strings.HasPrefix(rest, `\A`) {
		anchor = `\A`
		rest = rest[2:]
	}

	var negs []*regexp.Regexp
	if anchor != "" {
		for strings.HasPrefix(rest, "(?!") {
			endIdx, err := preCommitFindMatchingParen(rest, 0)
			if err != nil {
				t.Fatalf("parse lookahead in %q: %v", raw, err)
			}
			inner := rest[3:endIdx]
			negRe, err := regexp.Compile(prefix + anchor + inner)
			if err != nil {
				t.Fatalf("compile negative lookahead %q from %q: %v", inner, raw, err)
			}
			negs = append(negs, negRe)
			rest = rest[endIdx+1:]
		}
	}
	posRe, err := regexp.Compile(prefix + anchor + rest)
	if err != nil {
		t.Fatalf("compile translated regex %q (from %q): %v", prefix+anchor+rest, raw, err)
	}
	return &preCommitPyRegex{pos: posRe, negs: negs}
}

func preCommitLoadConfigViaPreCommit(t *testing.T, configPath string) map[string]any {
	t.Helper()
	py := psLintPython(t)
	res := infratest.RunCmd(t, infratest.CmdOptions{Dir: filepath.Dir(configPath)}, py, "-c",
		"import json, sys; from pre_commit.clientlib import load_config; print(json.dumps(load_config(sys.argv[1])))",
		configPath)
	var cfg map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &cfg); err != nil {
		t.Fatalf("unmarshal pre_commit.clientlib.load_config output: %v\n%s", err, res.Stdout)
	}
	return cfg
}

func preCommitVerbatimProject(t *testing.T, tmpDir string) (string, map[string]any, map[string]any) {
	t.Helper()
	root := filepath.Join(tmpDir, "verbatim project")
	const marker = "[project]\nschema = 1\nname = \"verbatim\"\n"
	files := map[string]string{
		".keroack/project.toml": marker,
	}
	for rel, content := range infratest.StartedFiles(t, "python-library", "", "") {
		files[rel] = content
	}
	for _, p := range append(slices.Clone(preCommitVerbatimFiles), preCommitNearMisses()...) {
		files[p] = "original  \n"
	}
	infratest.InitGitRepo(t, root, files)

	configPath := filepath.Join(root, ".pre-commit-config.yaml")
	first := infratest.RunEngine(t, nil, root, "project", "pre-commit", "--root", root)
	infratest.WriteText(t, configPath, first.Stdout)
	ordinary := preCommitLoadConfigViaPreCommit(t, configPath)

	verbatimJSON, err := json.Marshal(preCommitVerbatimFiles)
	if err != nil {
		t.Fatalf("marshal verbatim: %v", err)
	}
	infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"), marker+"verbatim = "+string(verbatimJSON)+"\n")
	rendered := infratest.TryEngine(t, nil, root, "project", "pre-commit", "--root", root)
	if rendered.ExitCode != 0 {
		t.Fatalf("pre-commit render failed (exit %d): %s", rendered.ExitCode, rendered.Stderr)
	}
	infratest.WriteText(t, configPath, rendered.Stdout)
	declared := preCommitLoadConfigViaPreCommit(t, configPath)
	return root, ordinary, declared
}

func preCommitHooksByID(cfg map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, rawRepo := range cfg["repos"].([]any) {
		repo := rawRepo.(map[string]any)
		for _, rawHook := range repo["hooks"].([]any) {
			hook := rawHook.(map[string]any)
			out[hook["id"].(string)] = hook
		}
	}
	return out
}

func preCommitYAMLLintMaxLineLength(t *testing.T) int {
	t.Helper()
	doc := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".yamllint.yaml"))
	rules := doc["rules"].(map[string]any)
	ll := rules["line-length"].(map[string]any)
	switch v := ll["max"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	default:
		t.Fatalf("unexpected line-length.max type %T: %#v", v, v)
		return 0
	}
}

func TestHeavyPreCommitVerbatimExclusionsAreLiteralAndOnlyChangeWhitespaceHooks(t *testing.T) {
	tmpDir := t.TempDir()
	root, ordinary, declared := preCommitVerbatimProject(t, tmpDir)
	before := preCommitHooksByID(ordinary)
	after := preCommitHooksByID(declared)
	if len(before) != len(after) {
		t.Fatalf("hook count changed: before=%d after=%d", len(before), len(after))
	}
	for id := range before {
		if _, ok := after[id]; !ok {
			t.Fatalf("hook %q missing after adding verbatim", id)
		}
	}

	nearMisses := preCommitNearMisses()
	for hookID, hook := range after {
		if slices.Contains(preCommitWhitespaceHooks, hookID) {
			excludeRe := preCommitCompilePyRegex(t, hook["exclude"].(string), false)
			mustExclude := append(slices.Clone(preCommitVerbatimFiles),
				".claude/CLAUDE.md",
				".agents/rules/python.md",
				".agents/worktrees",
			)
			for _, p := range mustExclude {
				if !excludeRe.MatchString(p) {
					t.Fatalf("hook %s exclude did not match %q", hookID, p)
				}
			}
			mustNotExclude := append(slices.Clone(nearMisses),
				".agents/worktrees-extra",
				".agents/skills/tool/SKILL.md",
			)
			for _, p := range mustNotExclude {
				if excludeRe.MatchString(p) {
					t.Fatalf("hook %s exclude unexpectedly matched %q", hookID, p)
				}
			}
			restored := make(map[string]any, len(hook))
			for k, v := range hook {
				restored[k] = v
			}
			restored["exclude"] = before[hookID]["exclude"]
			if !reflect.DeepEqual(restored, before[hookID]) {
				t.Fatalf("hook %s changed fields beyond exclude:\ngot:  %#v\nwant: %#v", hookID, restored, before[hookID])
			}
		} else {
			if !reflect.DeepEqual(hook, before[hookID]) {
				t.Fatalf("non-whitespace hook %s changed:\ngot:  %#v\nwant: %#v", hookID, hook, before[hookID])
			}
			excl, _ := hook["exclude"].(string)
			if excl == "" {
				excl = "^$"
			}
			exclRe := preCommitCompilePyRegex(t, excl, false)
			for _, p := range preCommitVerbatimFiles {
				if exclRe.MatchString(p) {
					t.Fatalf("non-whitespace hook %s excluded verbatim file %q", hookID, p)
				}
			}
		}
	}

	declaredSameTop := make(map[string]any, len(declared))
	for k, v := range declared {
		declaredSameTop[k] = v
	}
	declaredSameTop["repos"] = ordinary["repos"]
	if !reflect.DeepEqual(declaredSameTop, ordinary) {
		t.Fatalf("top-level config changed beyond repos:\ngot:  %#v\nwant: %#v", declaredSameTop, ordinary)
	}

	excludes := map[string]bool{}
	for _, id := range preCommitWhitespaceHooks {
		excludes[after[id]["exclude"].(string)] = true
	}
	if len(excludes) != 1 {
		t.Fatalf("whitespace hooks have diverging excludes: %d unique", len(excludes))
	}

	rendered := infratest.ReadText(t, filepath.Join(root, ".pre-commit-config.yaml"))
	limit := preCommitYAMLLintMaxLineLength(t)
	for line := range strings.SplitSeq(strings.ReplaceAll(rendered, "\r\n", "\n"), "\n") {
		if len([]rune(line)) > limit {
			t.Fatalf("rendered line exceeds yamllint limit %d (%d): %q", limit, len([]rune(line)), line)
		}
	}
	if strings.Contains(rendered, "{verbatim}") {
		t.Fatalf("rendered config still contains {verbatim}")
	}
}

func TestHeavyPreCommitVerbatimPathsRouteThroughOfflineLocalHooks(t *testing.T) {
	tmpDir := t.TempDir()
	root, _, configuration := preCommitVerbatimProject(t, tmpDir)
	hooks := preCommitHooksByID(configuration)
	py := psLintPython(t)

	hookIDs := append(slices.Clone(preCommitWhitespaceHooks), "detect-private-key")
	probes := make([]map[string]any, 0, len(hookIDs))
	for _, hookID := range hookIDs {
		hook := hooks[hookID]
		excl, _ := hook["exclude"].(string)
		if excl == "" {
			excl = "^$"
		}
		exclTypes := hook["exclude_types"]
		if exclTypes == nil {
			exclTypes = []any{}
		}
		probes = append(probes, map[string]any{
			"id":             hookID,
			"name":           hookID,
			"entry":          strings.Join([]string{infratest.ShellQuote(py), "-I", "probe.py", hookID}, " "),
			"language":       "system",
			"require_serial": true,
			"exclude":        excl,
			"exclude_types":  exclTypes,
		})
	}
	configuration["repos"] = []map[string]any{{"repo": "local", "hooks": probes}}
	infratest.WriteJSON(t, filepath.Join(root, ".pre-commit-config.yaml"), configuration)
	infratest.WriteText(t, filepath.Join(root, "probe.py"),
		"import json, sys\nfrom pathlib import Path\n"+
			"Path(sys.argv[1] + '.json').write_text(json.dumps(sys.argv[2:]), encoding='utf-8')\n")

	nearMisses := preCommitNearMisses()
	args := []string{"-m", "pre_commit", "run", "--files"}
	args = append(args, preCommitVerbatimFiles...)
	args = append(args, nearMisses...)
	infratest.RunCmd(t, infratest.CmdOptions{
		Dir: root,
		Env: map[string]string{"PRE_COMMIT_HOME": filepath.Join(tmpDir, "hook cache")},
	}, py, args...)

	for _, hookID := range hookIDs {
		observed := infratest.ReadJSON[[]string](t, filepath.Join(root, hookID+".json"))
		obsSet := map[string]bool{}
		for _, p := range observed {
			obsSet[p] = true
		}
		expSet := map[string]bool{}
		for _, p := range nearMisses {
			expSet[p] = true
		}
		if hookID == "trailing-whitespace" {
			delete(expSet, "patches/context.diff")
		}
		if hookID == "detect-private-key" {
			for _, p := range preCommitVerbatimFiles {
				expSet[p] = true
			}
		}
		if !reflect.DeepEqual(obsSet, expSet) {
			t.Fatalf("hook %s observed files mismatch:\ngot:  %v\nwant: %v", hookID, obsSet, expSet)
		}
	}
	for _, p := range preCommitVerbatimFiles {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if !bytes.Equal(data, []byte("original  \n")) {
			t.Fatalf("verbatim file %s was altered: %q", p, string(data))
		}
	}
}

func TestPreCommitRevisionsAreImmutable(t *testing.T) {
	t.Parallel()
	for _, cfg := range preCommitAllConfigsInProcess(t, false) {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()
			matches := preCommitRevLineRe.FindAllStringSubmatch(cfg.content, -1)
			if len(matches) == 0 {
				t.Fatalf("no rev: entries found in %s", cfg.name)
			}
			for _, m := range matches {
				if !preCommitSHA40Re.MatchString(m[1]) {
					t.Fatalf("%s has non-immutable rev %q", cfg.name, m[1])
				}
			}
		})
	}
}

func preCommitFindYAMLAnchors(node *yaml.Node) []string {
	if node == nil {
		return nil
	}
	var found []string
	if node.Anchor != "" {
		found = append(found, "&"+node.Anchor)
	}
	if node.Kind == yaml.AliasNode {
		found = append(found, "*"+node.Value)
	}
	for _, child := range node.Content {
		found = append(found, preCommitFindYAMLAnchors(child)...)
	}
	return found
}

func TestPreCommitConfigurationsHaveNoYAMLAnchorsOrAliases(t *testing.T) {
	t.Parallel()
	for _, cfg := range preCommitAllConfigsInProcess(t, true) {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(cfg.content), &doc); err != nil {
				t.Fatalf("parse YAML %s: %v", cfg.name, err)
			}
			if anchors := preCommitFindYAMLAnchors(&doc); len(anchors) != 0 {
				t.Fatalf("%s contains YAML anchors/aliases: %v", cfg.name, anchors)
			}
		})
	}
}

func TestHeavyPreCommitExcludesCacheEvenWhenExplicitlyTracked(t *testing.T) {
	py := psLintPython(t)
	configs := []struct {
		name string
		path string
	}{
		{"infra", infratest.RepoPath(t, ".pre-commit-config.yaml")},
	}
	for _, tc := range preCommitToolchains {
		configs = append(configs, struct{ name, path string }{tc, infratest.RenderedPreCommit(t, tc)})
	}
	for _, tc := range configs {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			configuration := infratest.ReadYAML[map[string]any](t, tc.path)
			configuration["repos"] = []map[string]any{
				{
					"repo": "local",
					"hooks": []map[string]any{
						{
							"id":             "observe-files",
							"name":           "observe files",
							"entry":          strings.Join([]string{infratest.ShellQuote(py), "-I", "probe.py"}, " "),
							"language":       "system",
							"require_serial": true,
						},
					},
				},
			}
			cached := []string{
				".cache/note.py",
				"nested directory/.cache/note.py",
				"nested directory/.cache/broken.yaml",
				"nested directory/.cache/note.dart",
			}
			ordinary := []string{
				".cache-like/note.py",
				"cache/note.py",
				".cache.py",
				".agents/history/note.py",
				".agents/guidance/note.md",
			}
			cfgBytes, err := json.Marshal(configuration)
			if err != nil {
				t.Fatalf("marshal config: %v", err)
			}
			files := map[string]string{
				".gitignore":              ".cache/\n",
				".pre-commit-config.yaml": string(cfgBytes),
				"probe.py": "import json, sys\nfrom pathlib import Path\n" +
					"Path('invocation.json').write_text(json.dumps(sys.argv[1:]), encoding='utf-8')\n",
			}
			for _, p := range append(slices.Clone(cached), ordinary...) {
				files[p] = "value = 1\n"
			}
			root := filepath.Join(tmpDir, "pre-commit project")
			infratest.InitGitRepo(t, root, files)
			infratest.Git(t, root, append([]string{"add", "--force", "--"}, cached...)...)

			tracked := strings.Split(strings.TrimSuffix(infratest.Git(t, root, append([]string{"ls-files", "--"}, cached...)...).Stdout, "\n"), "\n")
			slices.Sort(tracked)
			wantCached := slices.Clone(cached)
			slices.Sort(wantCached)
			if !reflect.DeepEqual(tracked, wantCached) {
				t.Fatalf("tracked cached files = %v, want %v", tracked, wantCached)
			}

			hookCache := map[string]string{"PRE_COMMIT_HOME": filepath.Join(tmpDir, "hook cache")}
			infratest.RunCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, append([]string{"-m", "pre_commit", "run", "--files"}, cached...)...)
			logPath := filepath.Join(root, "invocation.json")
			if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("cache files unexpectedly invoked hook (stat err=%v)", err)
			}
			allFiles := append(slices.Clone(cached), ordinary...)
			infratest.RunCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, append([]string{"-m", "pre_commit", "run", "--files"}, allFiles...)...)
			observed := infratest.ReadJSON[[]string](t, logPath)
			slices.Sort(observed)
			wantOrd := slices.Clone(ordinary)
			slices.Sort(wantOrd)
			if !reflect.DeepEqual(observed, wantOrd) {
				t.Fatalf("observed files = %v, want %v", observed, wantOrd)
			}
		})
	}
}

func TestPreCommitRenderedConfigurationsMeetTheirOwnYAMLLintLineLength(t *testing.T) {
	t.Parallel()
	limit := preCommitYAMLLintMaxLineLength(t)
	for _, cfg := range preCommitAllConfigsInProcess(t, false) {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()
			var longLines []string
			for line := range strings.SplitSeq(strings.ReplaceAll(cfg.content, "\r\n", "\n"), "\n") {
				if len([]rune(line)) > limit {
					longLines = append(longLines, line)
				}
			}
			if len(longLines) != 0 {
				t.Fatalf("%s has lines exceeding %d chars: %q", cfg.name, limit, longLines)
			}
		})
	}
}

func TestPreCommitMypyCoversProductionCodeAndTests(t *testing.T) {
	t.Parallel()
	cfg := preCommitParseYAMLMap(t, preCommitRenderToolchainInProcess(t, "python"))
	mypy := preCommitSingleHook(t, cfg, "mypy")
	if mypy["pass_filenames"] != false {
		t.Fatalf("mypy pass_filenames = %#v, want false", mypy["pass_filenames"])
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
	}](t, infratest.RepoPath(t, "tools", "pytest", "pyproject.toml"))
	for _, want := range []string{"keroack_pytest_modes.py", "tests"} {
		if !slices.Contains(pyproject.Tool.Mypy.Files, want) {
			t.Fatalf("tools/pytest/pyproject.toml [tool.mypy].files = %v, missing %q", pyproject.Tool.Mypy.Files, want)
		}
	}
}

func TestPreCommitActionlintUsesPinnedConfigFile(t *testing.T) {
	t.Parallel()
	rootCfg := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".pre-commit-config.yaml"))
	rootHook := preCommitSingleHook(t, rootCfg, "actionlint")
	if !reflect.DeepEqual(rootHook["args"], []any{"-config-file", ".github/actionlint.yaml"}) {
		t.Fatalf("root actionlint args = %#v, want [-config-file .github/actionlint.yaml]", rootHook["args"])
	}
	consumerCfg := preCommitParseYAMLMap(t, preCommitRenderToolchainInProcess(t, "python"))
	consumerHook := preCommitSingleHook(t, consumerCfg, "actionlint")
	if !reflect.DeepEqual(consumerHook["args"], []any{"-config-file", "third_party/keroack/infra/.github/actionlint.yaml"}) {
		t.Fatalf("consumer actionlint args = %#v, want [-config-file third_party/keroack/infra/.github/actionlint.yaml]", consumerHook["args"])
	}
	actionlintCfg := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".github", "actionlint.yaml"))
	paths, ok := actionlintCfg["paths"].(map[string]any)
	if !ok || paths[".github/workflows/*.yaml"] == nil || paths["scaffold/templates/toolchain/*/.github/workflows/*.yaml"] == nil {
		t.Fatalf("unexpected .github/actionlint.yaml paths: %#v", actionlintCfg["paths"])
	}
}

func TestHeavyPreCommitActionlintLintsEveryWorkflowScaffoldRenders(t *testing.T) {
	cfg := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".pre-commit-config.yaml"))
	hook := preCommitSingleHook(t, cfg, "actionlint")
	pattern := regexp.MustCompile(hook["files"].(string))

	listed := strings.Split(strings.TrimSuffix(infratest.Git(t, infratest.RepoRoot(t), "ls-files").Stdout, "\n"), "\n")
	var workflows []string
	hasTemplateWorkflow := false
	for _, p := range listed {
		if preCommitWorkflowPathRe.MatchString(p) {
			workflows = append(workflows, p)
			if strings.HasPrefix(p, "scaffold/templates/toolchain/") {
				hasTemplateWorkflow = true
			}
		}
	}
	if !hasTemplateWorkflow {
		t.Fatalf("expected tracked workflows under scaffold/templates/toolchain/, got %v", workflows)
	}
	var missed []string
	for _, wf := range workflows {
		if !pattern.MatchString(wf) {
			missed = append(missed, wf)
		}
	}
	if len(missed) != 0 {
		t.Fatalf("actionlint files regex missed workflows: %v", missed)
	}
}

func TestPreCommitCommitMessagesAreConventional(t *testing.T) {
	t.Parallel()
	cfg := preCommitParseYAMLMap(t, preCommitRenderToolchainInProcess(t, "python"))
	hook := preCommitSingleHook(t, cfg, "conventional-commit")
	if hook["name"] != "Conventional Commits" {
		t.Fatalf("name = %#v, want Conventional Commits", hook["name"])
	}
	if hook["language"] != "pygrep" {
		t.Fatalf("language = %#v, want pygrep", hook["language"])
	}
	if !reflect.DeepEqual(hook["args"], []any{"--multiline", "--negate"}) {
		t.Fatalf("args = %#v, want [--multiline --negate]", hook["args"])
	}
	if !reflect.DeepEqual(hook["stages"], []any{"commit-msg"}) {
		t.Fatalf("stages = %#v, want [commit-msg]", hook["stages"])
	}
	pattern := preCommitCompilePyRegex(t, hook["entry"].(string), true)

	cases := []struct {
		name     string
		message  string
		accepted bool
	}{
		{"feat", "feat: add a thing\n", true},
		{"fix-breaking-body", "fix(scaffold)!: break it\n\nBody.\n", true},
		{"revert", "Revert \"feat: x\"\n\nThis reverts commit abc.\n", true},
		{"merge", "Merge branch 'side'\n", true},
		{"fixup", "fixup! feat: x\n", true},
		{"skip-ci", "feat: still accepts optional [skip ci]\n", true},
		{"non-conventional", "Keep this exact message\n", false},
		{"empty-subject", "feat: \n\nBody.\n", false},
		{"unknown-type", "feature: x\n", false},
		{"missing-space", "feat:x\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pattern.MatchString(tc.message); got != tc.accepted {
				t.Fatalf("conventional-commit match(%q) = %v, want %v", tc.message, got, tc.accepted)
			}
		})
	}
}

func TestPreCommitNoTrackedFileGrantsBillableTestsOrABudget(t *testing.T) {
	t.Parallel()
	cfg := preCommitParseYAMLMap(t, preCommitRenderToolchainInProcess(t, "python"))
	hook := preCommitSingleHook(t, cfg, "billable-opt-in")
	if hook["language"] != "pygrep" {
		t.Fatalf("language = %#v, want pygrep", hook["language"])
	}
	pattern := preCommitCompilePyRegex(t, hook["entry"].(string), false)

	cases := []struct {
		name    string
		line    string
		refused bool
	}{
		{"export-tests-1", "export KEROACK_BILLABLE_TESTS=1", true},
		{"yaml-tests-quoted-1", "KEROACK_BILLABLE_TESTS: '1'", true},
		{"budget-1", "KEROACK_BILLABLE_BUDGET_USD=1", true},
		{"yaml-budget-quoted", `  KEROACK_BILLABLE_BUDGET_USD: "0.5"`, true},
		{"export-budget-dot", "export KEROACK_BILLABLE_BUDGET_USD=.25", true},
		{"comment", "# KEROACK_BILLABLE_TESTS=1 runs them, as KEROACK_BILLABLE_BUDGET_USD=1 does", false},
		{"tests-0", "KEROACK_BILLABLE_TESTS=0", false},
		{"gha-expression", "KEROACK_BILLABLE_BUDGET_USD: ${{ inputs.budget }}", false},
		{"shell-passthrough", `extra+=(--env "KEROACK_BILLABLE_BUDGET_USD=$KEROACK_BILLABLE_BUDGET_USD")`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pattern.MatchString(tc.line); got != tc.refused {
				t.Fatalf("billable-opt-in match(%q) = %v, want %v", tc.line, got, tc.refused)
			}
		})
	}
}

func TestPreCommitNativeGapIsBaseLayersOfflineLocalPygrepHookEverywhere(t *testing.T) {
	t.Parallel()
	baseCfg := preCommitParseYAMLMap(t, infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "pre-commit", "base.yaml")))
	layer := preCommitSingleHook(t, baseCfg, "native-gap")

	for _, cfg := range preCommitAllConfigsInProcess(t, false) {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()
			hook := preCommitSingleHook(t, preCommitParseYAMLMap(t, cfg.content), "native-gap")
			if !reflect.DeepEqual(hook, layer) {
				t.Fatalf("%s native-gap hook differs from base layer:\ngot:  %#v\nwant: %#v", cfg.name, hook, layer)
			}
			if hook["language"] != "pygrep" {
				t.Fatalf("language = %#v, want pygrep", hook["language"])
			}
			if !reflect.DeepEqual(hook["args"], []any{"--multiline", "--negate"}) {
				t.Fatalf("args = %#v, want [--multiline --negate]", hook["args"])
			}
			if !strings.HasPrefix(hook["entry"].(string), `(?x)\A`) {
				t.Fatalf("entry %q does not start with (?x)\\A", hook["entry"])
			}
			if !reflect.DeepEqual(hook["types"], []any{"file", "text"}) {
				t.Fatalf("types = %#v, want [file text]", hook["types"])
			}
			if _, hasExclude := hook["exclude"]; hasExclude {
				t.Fatalf("native-gap hook must not declare exclude: %#v", hook["exclude"])
			}
		})
	}
}

func TestPreCommitNativeGapOpeningContract(t *testing.T) {
	t.Parallel()
	cfg := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".pre-commit-config.yaml"))
	hook := preCommitSingleHook(t, cfg, "native-gap")
	pattern := preCommitCompilePyRegex(t, hook["entry"].(string), true)

	cases := []struct {
		id       string
		content  string
		accepted bool
	}{
		{"plain", "# Native gap: Bash has no native bootstrap.\n", true},
		{"crlf", "# Native gap: Bash has no native bootstrap.\r\n", true},
		{"no final newline", "# Native gap: Bash has no native bootstrap.", true},
		{"shebang", "#!/bin/sh\n# Native gap: Reason text.\n", true},
		{"shebang crlf", "#!/bin/sh\r\n# Native gap: Reason text.\r\n", true},
		{"pep 263 after shebang", "#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\n# Native gap: Reason text.\n", true},
		{"pep 263 opening", "# coding: utf-8\n# Native gap: Reason text.\n", true},
		{"requires", "#Requires -Version 7.6\n# Native gap: Reason text.\n", true},
		{"repeated requires", "#Requires -Version 5.1\r\n#requires -Modules Pester\r\n# Native gap: Reason text.\r\n", true},
		{"node", "// # Native gap: Node has no built-in comparison.\n", true},
		{"batch", "@rem # Native gap: Windows needs Python discovery.\r\n@echo off\r\n", true},
		{"lowercase rem", "rem # Native gap: Batch accepts lowercase rem.\n", true},
		{"before docstring", "# Native gap: Reason text.\n\"\"\"Module docstring.\"\"\"\n", true},
		{"before code", "# Native gap: Reason text.\nset -eu\n", true},
		{"absent", "#!/bin/sh\nset -eu\n", false},
		{"footer", "#!/bin/sh\nset -eu\n# Native gap: At the end.\n", false},
		{"post code", "set -eu\n# Native gap: Reason text.\n", false},
		{"post docstring", "\"\"\"Doc.\"\"\"\n# Native gap: Reason text.\n", false},
		{"empty", "# Native gap:\n", false},
		{"spaces only", "# Native gap:   \n", false},
		{"tab only", "# Native gap:\t\n", false},
		{"after blank line", "#!/bin/sh\n\n# Native gap: Reason text.\n", false},
		{"after a comment", "# A summary.\n# Native gap: Reason text.\n", false},
		{"after a directive", "#!/bin/sh\n# shellcheck disable=SC2086\n# Native gap: Reason text.\n", false},
		{"batch post code", "@echo off\r\n@rem # Native gap: Reason text.\r\n", false},
		{"no space after hash", "#Native gap: Reason text.\n", false},
		{"lowercase marker", "# native gap: Reason text.\n", false},
		{"capitalized gap", "# Native Gap: Reason text.\n", false},
		{"missing colon", "# Native gap reason text.\n", false},
		{"space before colon", "# Native gap : Reason text.\n", false},
		{"doubled hash", "## Native gap: Reason text.\n", false},
		{"node without the marker", "// Native gap: Reason text.\n", false},
		{"empty file", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			if got := pattern.MatchString(tc.content); got != tc.accepted {
				t.Fatalf("native-gap match(%q) = %v, want %v", tc.content, got, tc.accepted)
			}
		})
	}
}

func TestPreCommitNativeGapSelectsCommandEntrypointsAndLeavesTestTreesOut(t *testing.T) {
	t.Parallel()
	cfg := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, ".pre-commit-config.yaml"))
	hook := preCommitSingleHook(t, cfg, "native-gap")
	include := preCommitCompilePyRegex(t, hook["files"].(string), false)

	mustSelect := []string{
		"setup.sh",
		".envrc",
		"scaffold/templates/base/.envrc",
		".agents/hooks/pre-commit.sh",
		"tools/internal/lib/lib.sh",
		".agents/skills/screenshot/binx/agent-shot",
		"bin/tool",
		"tools/cmd/project/install-git-hooks.py",
		".agents/skills/draft-goal/scripts/validate_goal.py",
		".agents/skills/screenshot/lib/agentshot/__main__.py",
		".agents/skills/screenshot/lib/agentshot/helpers/mutter_capture.py",
		".agents/skills/memory-leak-debugging/references/compare_snapshots.js",
		"generate.py",
		"provision/packages.ps1",
		"selftest.sh",
		"third_party/submodules.sh",
	}
	for _, p := range mustSelect {
		if !include.MatchString(p) {
			t.Fatalf("native-gap files selector missed %q", p)
		}
	}
	mustExclude := []string{
		".agents/skills/fastapi-router-py/assets/template.py",
		"scaffold/templates/toolchain/python-package/version.py",
		"scaffold/templates/starter/dart-tui/bin/__PACKAGE_NAME__.dart",
		"scaffold/templates/toolchain/python/tests/conftest.py",
		"tests/fixtures/fake-runtime.sh",
		"provision/internal/project/testdata/python-service/tools/prepare-python-dependencies.sh",
		"test/support/pty_driver.py",
		"fixtures/run.sh",
		"tools/pytest/keroack_pytest_modes.py",
		"third_party/keroack/infra/tools/pytest/keroack_pytest_modes.py",
	}
	for _, p := range mustExclude {
		if include.MatchString(p) {
			t.Fatalf("native-gap files selector unexpectedly matched %q", p)
		}
	}
}

func TestHeavyPreCommitNativeGapRunsThroughPreCommitAndPinsNativeSelection(t *testing.T) {
	tmpDir := t.TempDir()
	py := psLintPython(t)
	renderedCfg := infratest.ReadYAML[map[string]any](t, infratest.RenderedPreCommit(t, "python"))
	hook := preCommitSingleHook(t, renderedCfg, "native-gap")
	root := filepath.Join(tmpDir, "native gap project")

	passing := map[string]string{
		"run.sh":                    "#!/bin/sh\n# Native gap: No native facility yet.\n",
		".envrc":                    "# Native gap: direnv needs a sourceable bridge.\n",
		"binx/tool":                 "# Native gap: An extensionless launcher discovers Python.\n",
		"bin/tool":                  "#!/bin/sh\n# Native gap: A bin launcher does too.\n",
		"tools/install.py":          "# Native gap: No native installer guards hook ownership.\n",
		"scripts/validate.py":       "# Native gap: No native validator answers.\n",
		"helpers/capture.py":        "# Native gap: Capture stays in one process.\n",
		"references/compare.js":     "// # Native gap: Node has no built-in comparison.\n",
		"lib/agentshot/__main__.py": "# Native gap: The module runner needs this entry.\n",
		"generate.py":               "# Native gap: No native generator writes this.\n",
		"selftest.sh":               "#!/bin/bash\n# Native gap: Shipped diagnostics are commands.\n",
		"third_party/submodules.sh": "#!/bin/sh\n# Native gap: Submodule sync needs a script.\n",
	}
	failing := map[string]string{
		"broken.sh":        "#!/bin/sh\n",
		"empty-reason.ps1": "# Native gap:\n",
	}
	outside := map[string]string{
		"tests/fake-runtime.sh":                       "#!/bin/sh\n",
		"provision/internal/project/testdata/prep.sh": "#!/bin/sh\n",
		"fixtures/run.sh":                             "#!/bin/sh\n",
		"tools/pytest/keroack_pytest_modes.py":        "",
	}
	cfgBytes, err := json.Marshal(map[string]any{
		"repos": []map[string]any{{"repo": "local", "hooks": []map[string]any{hook}}},
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	files := map[string]string{".pre-commit-config.yaml": string(cfgBytes)}
	for k, v := range passing {
		files[k] = v
	}
	for k, v := range failing {
		files[k] = v
	}
	for k, v := range outside {
		files[k] = v
	}
	infratest.InitGitRepo(t, root, files)

	infratest.WriteFile(t, filepath.Join(root, "binx", "blob"), []byte("\x00\x01\x02 native gap payload"), 0o644)
	if err := os.Symlink("run.sh", filepath.Join(root, "link.sh")); err != nil {
		t.Fatalf("symlink link.sh: %v", err)
	}
	if err := os.Symlink("no such target.sh", filepath.Join(root, "missing.sh")); err != nil {
		t.Fatalf("symlink missing.sh: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "submod.sh"), 0o755); err != nil {
		t.Fatalf("mkdir submod.sh: %v", err)
	}
	commit := strings.TrimSpace(infratest.Git(t, root, "rev-parse", "HEAD").Stdout)
	infratest.Git(t, root, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,submod.sh", commit))
	infratest.GitCommitAll(t, root, "fixture 2")

	known := map[string]bool{
		"binx/blob":  true,
		"link.sh":    true,
		"missing.sh": true,
		"submod.sh":  true,
	}
	for k := range passing {
		known[k] = true
	}
	for k := range failing {
		known[k] = true
	}
	for k := range outside {
		known[k] = true
	}
	extractKnownLines := func(stdout string) map[string]bool {
		found := map[string]bool{}
		for line := range strings.SplitSeq(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n") {
			if known[line] {
				found[line] = true
			}
		}
		return found
	}

	hookCache := map[string]string{"PRE_COMMIT_HOME": filepath.Join(tmpDir, "hook cache")}
	broken := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, "-m", "pre_commit", "run", "native-gap", "--all-files")
	if broken.ExitCode != 1 {
		t.Fatalf("expected exit 1 on broken files, got %d:\n%s\n%s", broken.ExitCode, broken.Stdout, broken.Stderr)
	}
	wantFailing := map[string]bool{}
	for k := range failing {
		wantFailing[k] = true
	}
	if got := extractKnownLines(broken.Stdout); !reflect.DeepEqual(got, wantFailing) {
		t.Fatalf("broken reported %v, want %v:\n%s", got, wantFailing, broken.Stdout)
	}

	infratest.WriteText(t, filepath.Join(root, "broken.sh"), "#!/bin/sh\n# Native gap: Repaired reason.\n")
	infratest.WriteText(t, filepath.Join(root, "empty-reason.ps1"), "# Native gap: Repaired reason.\n")
	repaired := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, "-m", "pre_commit", "run", "native-gap", "--all-files")
	if repaired.ExitCode != 0 {
		t.Fatalf("expected exit 0 after repair, got %d:\n%s\n%s", repaired.ExitCode, repaired.Stdout, repaired.Stderr)
	}

	// Every selected command fails without its reason, whatever kind of entrypoint it is.
	wantPassing := map[string]bool{}
	for rel := range passing {
		wantPassing[rel] = true
		p := filepath.Join(root, filepath.FromSlash(rel))
		content := infratest.ReadText(t, p)
		loc := preCommitReasonLineRe.FindStringIndex(content)
		if loc == nil {
			t.Fatalf("failed to strip reason line from %s: %q", rel, content)
		}
		infratest.WriteText(t, p, content[:loc[0]]+content[loc[1]:])
	}
	stripped := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, "-m", "pre_commit", "run", "native-gap", "--all-files")
	if stripped.ExitCode != 1 {
		t.Fatalf("expected exit 1 after stripping reasons, got %d:\n%s\n%s", stripped.ExitCode, stripped.Stdout, stripped.Stderr)
	}
	if got := extractKnownLines(stripped.Stdout); !reflect.DeepEqual(got, wantPassing) {
		t.Fatalf("stripped reported %v, want %v:\n%s", got, wantPassing, stripped.Stdout)
	}
}

func TestHeavyPreCommitRustLayerFormatsByRustToolchainsSharedRustfmtToml(t *testing.T) {
	if _, err := exec.LookPath("rustfmt"); err != nil {
		t.Skip("rustfmt is not installed")
	}
	tmpDir := t.TempDir()
	py := psLintPython(t)
	rustCfg := infratest.ReadYAML[map[string]any](t, infratest.RenderedPreCommit(t, "rust"))
	var rustRepo map[string]any
	for _, rawRepo := range rustCfg["repos"].([]any) {
		repo := rawRepo.(map[string]any)
		for _, rawHook := range repo["hooks"].([]any) {
			if rawHook.(map[string]any)["id"] == "rustfmt" {
				rustRepo = repo
				break
			}
		}
		if rustRepo != nil {
			break
		}
	}
	if rustRepo == nil {
		t.Fatalf("rustfmt repo not found in rendered rust pre-commit config")
	}

	var reg struct {
		Toolchains struct {
			Rust struct {
				Shared map[string]string `toml:"shared"`
			} `toml:"rust"`
		} `toml:"toolchains"`
	}
	reg = infratest.ReadTOML[struct {
		Toolchains struct {
			Rust struct {
				Shared map[string]string `toml:"shared"`
			} `toml:"rust"`
		} `toml:"toolchains"`
	}](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	templateRel := reg.Toolchains.Rust.Shared["rustfmt.toml"]
	const source = "pub fn first_even(values: &[i64], limit: i64) -> Option<i64> {\n" +
		"    if let Some(first) = values.first()\n" +
		"        && first % 2 == 0\n" +
		"    {\n" +
		"        return Some(*first);\n" +
		"    }\n" +
		"    values.iter().copied().filter(|value| value % 2 == 0 && *value < limit)" +
		".map(|value| value * 2).find(|value| *value > 0)\n" +
		"}\n"

	cfgBytes, err := json.Marshal(map[string]any{"repos": []map[string]any{rustRepo}})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	root := filepath.Join(tmpDir, "rust project")
	infratest.InitGitRepo(t, root, map[string]string{
		".pre-commit-config.yaml": string(cfgBytes),
		"rustfmt.toml":            infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", filepath.FromSlash(templateRel))),
		"src/lib.rs":              source,
	})
	// Preserve host rustup locations (which BaseEnv strips) while keeping safe git config.
	fullEnv := infratest.MergeEnv(infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ())), map[string]string{
		"PRE_COMMIT_HOME":   filepath.Join(tmpDir, "hook cache"),
		"GIT_CONFIG_GLOBAL": infratest.SafeGitConfig(t),
		"GIT_CONFIG_SYSTEM": os.DevNull,
	})
	res := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, FullEnv: fullEnv}, py, "-m", "pre_commit", "run", "--all-files")
	if res.ExitCode != 0 {
		t.Fatalf("rustfmt hook failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if got := infratest.ReadText(t, filepath.Join(root, "src", "lib.rs")); got != source {
		t.Fatalf("src/lib.rs was unexpectedly reformatted:\ngot:\n%s\nwant:\n%s", got, source)
	}
}

func TestHeavyPreCommitNoSymbolicLinkEntersRepositoryArchive(t *testing.T) {
	py := psLintPython(t)
	configs := []struct {
		name string
		path string
	}{
		{"infra", infratest.RepoPath(t, ".pre-commit-config.yaml")},
	}
	for _, tc := range preCommitToolchains {
		configs = append(configs, struct{ name, path string }{tc, infratest.RenderedPreCommit(t, tc)})
	}
	attributes := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".gitattributes"))

	for _, tc := range configs {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			cfg := infratest.ReadYAML[map[string]any](t, tc.path)
			hooks := preCommitFindHooks(cfg, "archive-links")
			if len(hooks) != 1 {
				t.Fatalf("%s expected 1 archive-links hook, got %d", tc.name, len(hooks))
			}
			cfgBytes, err := json.Marshal(map[string]any{
				"repos": []map[string]any{{"repo": "local", "hooks": hooks}},
			})
			if err != nil {
				t.Fatalf("marshal config: %v", err)
			}
			root := filepath.Join(tmpDir, "archive project")
			infratest.InitGitRepo(t, root, map[string]string{
				".pre-commit-config.yaml": string(cfgBytes),
				".gitattributes":          attributes,
				"AGENTS.md":               "instructions\n",
				"nested/.agents/kept.md":  "kept\n",
			})
			const infraRel = "../../third_party/keroack/infra"
			links := map[string]string{
				".claude/CLAUDE.md":       "../AGENTS.md",
				".agents/rules/python.md": infraRel + "/.agents/rules/python.md",
				".claude/rules/python.md": infraRel + "/.claude/rules/python.md",
				".qwen/rules/python.md":   infraRel + "/.qwen/rules/python.md",
				".agents/skills/grilling": infraRel + "/scaffold/skills/keroack/grilling",
				".claude/skills/grilling": infraRel + "/scaffold/skills/keroack/grilling",
				".agents/worktrees":       "../.claude/worktrees",
			}
			for link, target := range links {
				dst := filepath.Join(root, filepath.FromSlash(link))
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					t.Fatalf("mkdir parent of %s: %v", link, err)
				}
				if err := os.Symlink(target, dst); err != nil {
					t.Fatalf("symlink %s -> %s: %v", link, target, err)
				}
			}
			infratest.GitCommitAll(t, root, "links")

			archivePath := filepath.Join(tmpDir, "archive.tar")
			infratest.Git(t, root, "archive", "--format=tar", "--output", archivePath, "HEAD")
			f, err := os.Open(archivePath)
			if err != nil {
				t.Fatalf("open archive.tar: %v", err)
			}
			tr := tar.NewReader(f)
			var linkMembers []string
			memberNames := map[string]bool{}
			for {
				hdr, err := tr.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					_ = f.Close()
					t.Fatalf("read archive.tar: %v", err)
				}
				memberNames[hdr.Name] = true
				if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
					linkMembers = append(linkMembers, hdr.Name)
				}
			}
			_ = f.Close()
			if len(linkMembers) != 0 {
				t.Fatalf("archive contains links: %v", linkMembers)
			}
			for _, kept := range []string{"AGENTS.md", "nested/.agents/kept.md"} {
				if !memberNames[kept] {
					t.Fatalf("archive missing %q (got %v)", kept, memberNames)
				}
			}

			hookCache := map[string]string{"PRE_COMMIT_HOME": filepath.Join(tmpDir, "hook cache")}
			keptOut := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, "-m", "pre_commit", "run", "archive-links", "--all-files")
			if keptOut.ExitCode != 0 {
				t.Fatalf("archive-links failed on clean repo (exit %d):\n%s\n%s", keptOut.ExitCode, keptOut.Stdout, keptOut.Stderr)
			}

			if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
				t.Fatalf("mkdir docs: %v", err)
			}
			if err := os.Symlink("../AGENTS.md", filepath.Join(root, "docs", "agents.md")); err != nil {
				t.Fatalf("symlink docs/agents.md: %v", err)
			}
			infratest.Git(t, root, "add", "docs/agents.md")
			stray := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, Env: hookCache}, py, "-m", "pre_commit", "run", "archive-links", "--all-files")
			if stray.ExitCode != 1 {
				t.Fatalf("expected exit 1 on stray symlink, got %d:\n%s\n%s", stray.ExitCode, stray.Stdout, stray.Stderr)
			}
			if !strings.Contains(stray.Stdout, "\tdocs/agents.md") {
				t.Fatalf("stray output missing \\tdocs/agents.md:\n%s", stray.Stdout)
			}
		})
	}
}

func TestPreCommitSemverVersionsHookIsPresentEverywhere(t *testing.T) {
	t.Parallel()
	for _, cfg := range preCommitAllConfigsInProcess(t, false) {
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()
			hook := preCommitSingleHook(t, preCommitParseYAMLMap(t, cfg.content), "semver-versions")
			if hook["language"] != "system" {
				t.Fatalf("language = %#v, want system", hook["language"])
			}
			if hook["pass_filenames"] != false {
				t.Fatalf("pass_filenames = %#v, want false", hook["pass_filenames"])
			}
			if hook["always_run"] != true {
				t.Fatalf("always_run = %#v, want true", hook["always_run"])
			}
			entry, _ := hook["entry"].(string)
			if !strings.HasSuffix(entry, "provision/packages.sh project check-versions --root .") {
				t.Fatalf("entry = %q, want suffix provision/packages.sh project check-versions --root .", entry)
			}
		})
	}
}

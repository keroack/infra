package contract_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/keroack/infra/internal/infratest"
	"github.com/keroack/infra/provision/internal/project"
	"go.yaml.in/yaml/v3"
)

var (
	repoConActionPathRe        = regexp.MustCompile(`\.github/actions/([a-z0-9-]+)`)
	repoConActionSiblingRe     = regexp.MustCompile(`\$GITHUB_ACTION_PATH/\.\./([a-z0-9-]+)/`)
	repoConJQBoundVarRe        = regexp.MustCompile(`--(?:arg|argjson|slurpfile|rawfile)\s+(\w+)|\bas\s+\$(\w+)`)
	repoConWorkflowPermRe      = regexp.MustCompile(`(?m)^permissions:\n  contents: read$`)
	repoConWorkflowUsesRe      = regexp.MustCompile(`(?m)^\s*uses:\s*([^\s#]+)`)
	repoConHex40Re             = regexp.MustCompile(`^[0-9a-f]{40}$`)
	repoConScriptStepRunRe     = regexp.MustCompile(`^bash "\$GITHUB_ACTION_PATH/[^"]+"\n?$`)
	repoConInlineEchoOutputRe  = regexp.MustCompile(`echo ([\w-]+)=`)
	repoConStepOutputRefRe     = regexp.MustCompile(`steps\.([\w-]+)\.outputs\.([\w-]+)`)
	repoConRuffPreCommitVerRe  = regexp.MustCompile(`ruff-pre-commit\n\s+rev: [0-9a-f]{40}  # v(\S+)\n`)
	repoConBranchProtectionRe  = regexp.MustCompile(`(?m)^\d+\. ` + "`([^`]+)`$")
	repoConDeprecatedDeviceRe  = regexp.MustCompile(`deprecated[^.]*` + "`-d")
	repoConRenderedPreCommitRe = regexp.MustCompile(`^# Infra renders this file from its pre-commit layers \(base, [^)]+\);\n`)
	repoConPyTestDefRe         = regexp.MustCompile(`^(?:async\s+)?def\s+(test_\w+)\s*\(`)
	repoConPyAssertStmtRe      = regexp.MustCompile(`\bassert\b`)
	repoConPyPytestOracleRe    = regexp.MustCompile(`\bpytest\.(?:raises|fail|warns)\b`)
	repoConPyOracleCallRe      = regexp.MustCompile(`(?:\b|\.)(?:_?(?:assert|verify|check|reject)|fail|validate)\w*\s*\(|\b(?:raises|fail|warns)\s*\(|\.run_failure\s*\(`)
)

// jq 1.6, which images such as the act prerequisites' ship, reads these as keywords, never as a
// variable's name: a program binding one fails to compile there.
var repoConJQKeywords = map[string]bool{
	"__loc__": true,
	"and":     true,
	"as":      true,
	"catch":   true,
	"def":     true,
	"elif":    true,
	"else":    true,
	"end":     true,
	"foreach": true,
	"if":      true,
	"import":  true,
	"include": true,
	"label":   true,
	"module":  true,
	"not":     true,
	"or":      true,
	"reduce":  true,
	"then":    true,
	"try":     true,
}

func repoConNormalizeWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func repoConSplitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func repoConMarkdownSections(content string, level int) map[string]string {
	marker := strings.Repeat("#", level)
	re := regexp.MustCompile(`(?m)^` + marker + ` ([^\n]+)\n`)
	matches := re.FindAllStringSubmatchIndex(content, -1)
	sections := make(map[string]string, len(matches))
	for i, m := range matches {
		title := content[m[2]:m[3]]
		end := len(content)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		sections[title] = content[m[1]:end]
	}
	return sections
}

func repoConCompilePythonRegex(t testing.TB, pattern string) *regexp.Regexp {
	t.Helper()
	verbose := false
	src := pattern
	if strings.HasPrefix(src, "(?x)") {
		verbose = true
		src = src[len("(?x)"):]
	}
	var b strings.Builder
	b.Grow(len(src))
	inClass := false
	classStart := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) {
			next := src[i+1]
			if !inClass && next == 'Z' {
				b.WriteString(`\z`)
			} else {
				b.WriteByte('\\')
				b.WriteByte(next)
			}
			i++
			classStart = false
			continue
		}
		if inClass {
			b.WriteByte(c)
			if c == ']' && !classStart {
				inClass = false
			}
			if !(classStart && c == '^') {
				classStart = false
			}
			continue
		}
		if c == '[' {
			inClass = true
			classStart = true
			b.WriteByte(c)
			continue
		}
		if verbose {
			if c == '#' {
				for i < len(src) && src[i] != '\n' {
					i++
				}
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				continue
			}
		}
		b.WriteByte(c)
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		t.Fatalf("compile python regex %q (translated %q): %v", pattern, b.String(), err)
	}
	return re
}

func repoConRenderedPreCommit(t testing.TB, toolchain string) string {
	t.Helper()
	repoRoot := infratest.RepoRoot(t)
	registry, err := project.LoadRegistry(filepath.Join(repoRoot, "scaffold", "templates", "registry.toml"))
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	dir := t.TempDir()
	infratest.WriteText(t, filepath.Join(dir, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"rendered\"\n")
	for rel, content := range infratest.ToolchainFiles(t, toolchain) {
		infratest.WriteText(t, filepath.Join(dir, filepath.FromSlash(rel)), content)
	}
	rendered, err := registry.PreCommit(dir, repoRoot)
	if err != nil {
		t.Fatalf("render pre-commit for %s: %v", toolchain, err)
	}
	if !repoConRenderedPreCommitRe.MatchString(rendered) {
		t.Fatalf("rendered %s fixture at %s detected no toolchain:\n%s", toolchain, dir, rendered)
	}
	return rendered
}

func repoConPublishableFiles(t testing.TB) map[string]bool {
	t.Helper()
	root := infratest.RepoRoot(t)
	res := infratest.Git(t, root, "ls-files", "--cached", "--others", "--exclude-standard")
	out := map[string]bool{}
	for _, rel := range repoConSplitLines(res.Stdout) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if _, err := os.Lstat(full); err == nil {
			out[rel] = true
		}
	}
	return out
}

func repoConExistsOrSymlink(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func repoConIsRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func repoConIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func repoConOrderedJSONKeys(t testing.TB, data []byte, field string) []string {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}
	raw, ok := top[field]
	if !ok {
		t.Fatalf("missing json field %q", field)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("expected object for %q, got %v (%v)", field, tok, err)
	}
	var keys []string
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			t.Fatalf("read key in %q: %v", field, err)
		}
		key, ok := kTok.(string)
		if !ok {
			t.Fatalf("non-string key %T in %q", kTok, field)
		}
		keys = append(keys, key)
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			t.Fatalf("skip value for %q.%q: %v", field, key, err)
		}
	}
	return keys
}

func repoConValidatedWorkflow(t testing.TB, path string) (string, []string) {
	t.Helper()
	workflow := infratest.ReadText(t, path)
	if !repoConWorkflowPermRe.MatchString(workflow) {
		t.Errorf("%s missing top-level `permissions:\\n  contents: read`", path)
	}
	matches := repoConWorkflowUsesRe.FindAllStringSubmatch(workflow, -1)
	if len(matches) == 0 {
		t.Fatalf("%s has no uses: references", path)
	}
	uses := make([]string, 0, len(matches))
	for _, m := range matches {
		ref := m[1]
		uses = append(uses, ref)
		if !strings.HasPrefix(ref, "./") {
			idx := strings.LastIndex(ref, "@")
			sha := ref
			if idx >= 0 {
				sha = ref[idx+1:]
			}
			if !repoConHex40Re.MatchString(sha) {
				t.Errorf("%s has unpinned external action %q", path, ref)
			}
		}
	}
	return workflow, uses
}

func repoConCollectYAMLUses(v any) []string {
	switch node := v.(type) {
	case map[string]any:
		if uses, ok := node["uses"]; ok {
			if s, ok := uses.(string); ok {
				return []string{s}
			}
			return nil
		}
		var out []string
		for _, child := range node {
			out = append(out, repoConCollectYAMLUses(child)...)
		}
		return out
	case []any:
		var out []string
		for _, child := range node {
			out = append(out, repoConCollectYAMLUses(child)...)
		}
		return out
	default:
		return nil
	}
}

func repoConCollectStepOutputRefs(v any) [][2]string {
	var refs [][2]string
	switch node := v.(type) {
	case string:
		for _, m := range repoConStepOutputRefRe.FindAllStringSubmatch(node, -1) {
			refs = append(refs, [2]string{m[1], m[2]})
		}
	case map[string]any:
		for k, val := range node {
			refs = append(refs, repoConCollectStepOutputRefs(k)...)
			refs = append(refs, repoConCollectStepOutputRefs(val)...)
		}
	case []any:
		for _, item := range node {
			refs = append(refs, repoConCollectStepOutputRefs(item)...)
		}
	}
	return refs
}

func repoConMapKeysSorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func repoConContainsStandaloneWord(content, token string) bool {
	isWordOrDot := func(r rune) bool {
		return r == '.' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	offset := 0
	for {
		idx := strings.Index(content[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		leftOK := true
		if start > 0 {
			r := rune(content[start-1])
			if r >= 0x80 {
				for _, rr := range content[:start] {
					r = rr
				}
			}
			leftOK = !isWordOrDot(r)
		}
		rightOK := true
		if end < len(content) {
			for _, rr := range content[end:] {
				rightOK = !isWordOrDot(rr)
				break
			}
		}
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

func TestEveryActionIsUsedAndEveryUseResolves(t *testing.T) {
	t.Parallel()
	// Workflows and stubs call actions by path; actions reach each other's scripts through
	// their own path.
	root := infratest.RepoRoot(t)
	actionRoot := filepath.Join(root, ".github", "actions")
	entries, err := os.ReadDir(actionRoot)
	if err != nil {
		t.Fatalf("read %s: %v", actionRoot, err)
	}
	actions := map[string]bool{}
	for _, entry := range entries {
		if repoConIsRegularFile(filepath.Join(actionRoot, entry.Name(), "action.yaml")) {
			actions[entry.Name()] = true
		}
	}

	var callers []string
	for _, pattern := range []string{
		filepath.Join(root, ".github", "workflows", "*.yaml"),
		filepath.Join(root, "scaffold", "templates", "*", ".github", "workflows", "*.yaml"),
		filepath.Join(root, "scaffold", "templates", "*", "*", ".github", "workflows", "*.yaml"),
		filepath.Join(actionRoot, "*", "action.yaml"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		callers = append(callers, matches...)
	}

	used := map[string]bool{}
	for _, caller := range callers {
		text := infratest.ReadText(t, caller)
		for _, m := range repoConActionPathRe.FindAllStringSubmatch(text, -1) {
			used[m[1]] = true
		}
		for _, m := range repoConActionSiblingRe.FindAllStringSubmatch(text, -1) {
			used[m[1]] = true
		}
	}

	wantKeys := repoConMapKeysSorted(actions)
	gotKeys := repoConMapKeysSorted(used)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("used actions = %v, want %v", gotKeys, wantKeys)
	}
}

func TestJQProgramsNameNoVariableAfterAJQKeyword(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	suffixes := map[string]bool{".sh": true, ".yaml": true, ".yml": true, ".toml": true, ".jq": true}
	var found []string
	for _, sub := range []string{".github", "provision", "scaffold", "tools"} {
		dir := filepath.Join(root, sub)
		var paths []string
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && suffixes[filepath.Ext(d.Name())] {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
		slices.Sort(paths)
		for _, p := range paths {
			info, err := os.Stat(p)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			text := infratest.ReadText(t, p)
			rel, _ := filepath.Rel(root, p)
			for _, m := range repoConJQBoundVarRe.FindAllStringSubmatch(text, -1) {
				name := m[1]
				if name == "" {
					name = m[2]
				}
				if repoConJQKeywords[name] {
					found = append(found, filepath.ToSlash(rel)+": "+name)
				}
			}
		}
	}
	if len(found) != 0 {
		t.Fatalf("jq programs bind jq keywords as variables: %v", found)
	}
}

func TestHeavyToolsAreRegularFilesThatParse(t *testing.T) {
	t.Parallel()
	// Consumers run regular files under third_party/keroack/infra/tools: none is a symlink,
	// and every shell script parses.
	bash := infratest.RequireBash(t)
	toolsRoot := infratest.RepoPath(t, "tools")
	hasShell := false
	err := filepath.WalkDir(toolsRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == toolsRoot {
			return nil
		}
		if d.IsDir() && slices.Contains([]string{"__pycache__", ".venv", ".pytest_cache", ".mypy_cache", ".ruff_cache"}, d.Name()) {
			return filepath.SkipDir
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("tools entry must not be a symlink: %s", path)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			t.Errorf("tools entry must be regular file or dir: %s", path)
		}
		if filepath.Ext(path) == ".sh" {
			hasShell = true
			res := infratest.TryCmd(t, infratest.CmdOptions{}, bash, "-n", infratest.PosixPath(path))
			if res.ExitCode != 0 {
				t.Errorf("bash -n failed for %s: %s", path, res.Stderr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk tools/: %v", err)
	}
	if !hasShell {
		t.Fatalf("expected at least one .sh script under tools/")
	}
}

func TestHeavyLiveRepositoryContextIdentifiesInfra(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	projectID := strings.TrimSpace(infratest.Git(t, root, "config", "-f", ".keroack/project.toml", "--get", "project.id").Stdout)
	selfGitlink := infratest.Git(t, root, "ls-files", "--stage", "--", "third_party/keroack/infra").Stdout

	if !repoConIsDir(filepath.Join(root, "scaffold", "templates")) {
		t.Fatalf("scaffold/templates directory missing")
	}
	if projectID != "keroack-infra" {
		t.Fatalf("project.id = %q, want keroack-infra", projectID)
	}
	var marker struct {
		Project struct {
			ID string `toml:"id"`
		} `toml:"project"`
	}
	marker = infratest.ReadTOML[struct {
		Project struct {
			ID string `toml:"id"`
		} `toml:"project"`
	}](t, filepath.Join(root, ".keroack", "project.toml"))
	if marker.Project.ID != projectID {
		t.Fatalf("TOML project.id = %q, want %q", marker.Project.ID, projectID)
	}
	if selfGitlink != "" {
		t.Fatalf("Infra must not record a self-gitlink: %q", selfGitlink)
	}
}

func TestInfraActionsAndWorkflowsHaveNoActionsCache(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	var paths []string
	walkYAML := func(dir string, matchName func(name string) bool) {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && matchName(path) {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	isYAML := func(p string) bool {
		return strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")
	}
	walkYAML(filepath.Join(root, ".github", "actions"), func(p string) bool {
		base := filepath.Base(p)
		return base == "action.yaml" || base == "action.yml"
	})
	if entries, err := os.ReadDir(filepath.Join(root, ".github", "workflows")); err == nil {
		for _, e := range entries {
			if !e.IsDir() && isYAML(e.Name()) {
				paths = append(paths, filepath.Join(root, ".github", "workflows", e.Name()))
			}
		}
	}
	walkYAML(filepath.Join(root, "scaffold", "templates"), func(p string) bool {
		slash := filepath.ToSlash(p)
		return strings.Contains(slash, "/.github/workflows/") && isYAML(slash)
	})
	if len(paths) == 0 {
		t.Fatalf("expected action and workflow YAML files")
	}
	for _, p := range paths {
		doc := infratest.ReadYAMLAny(t, p)
		for _, ref := range repoConCollectYAMLUses(doc) {
			repoPart := strings.ToLower(strings.SplitN(ref, "@", 2)[0])
			parts := strings.Split(repoPart, "/")
			if len(parts) >= 2 && parts[0] == "actions" && parts[1] == "cache" {
				t.Errorf("%s uses forbidden actions/cache: %q", p, ref)
			}
		}
	}
}

type repoConActionScriptSpec struct {
	stepID  string
	env     map[string]string
	records []string
}

type repoConActionInterfaceSpec struct {
	inputs  map[string]map[string]any
	outputs map[string][2]string
	scripts map[string]repoConActionScriptSpec
}

func TestPipelineActionInterfacesAreExplicit(t *testing.T) {
	t.Parallel()
	const imageDocker = "steps.prepare.outputs.present == 'true' && steps.prepare.outputs.client == 'docker'"
	// Each script's step id, environment and emitted records tie public aliases and internal
	// consumers to the producer, including names such as commit-oid versus commit_oid.
	interfaces := map[string]repoConActionInterfaceSpec{
		"bake": {
			inputs: map[string]map[string]any{
				"targets": {"required": false, "default": ""},
			},
			outputs: map[string][2]string{
				"selected": {"bake", "selected"},
				"skipped":  {"bake", "skipped"},
			},
			scripts: map[string]repoConActionScriptSpec{
				"bake.sh": {
					stepID: "bake",
					env: map[string]string{
						"ACTION_REF":        "${{ github.action_ref }}",
						"TARGETS":           "${{ inputs.targets }}",
						"GITHUB_BASE_SHA":   "${{ github.event.pull_request.base.sha }}",
						"GITHUB_BEFORE_SHA": "${{ github.event.before }}",
						"GITHUB_TOKEN":      "${{ github.token }}",
					},
					records: []string{"selected", "skipped"},
				},
			},
		},
		"images": {
			inputs: map[string]map[string]any{
				"elevation":              {"required": false, "default": "never"},
				"targets":                {"required": false, "default": ""},
				"verify-reproducibility": {"required": false, "default": "false"},
			},
			outputs: map[string][2]string{
				"present":    {"prepare", "present"},
				"changed":    {"prepare", "changed"},
				"commit-oid": {"prepare", "commit_oid"},
				"receipt":    {"build", "receipt"},
				"archive":    {"build", "archive"},
				"archives":   {"build", "archives"},
			},
			scripts: map[string]repoConActionScriptSpec{
				"prepare.sh": {
					stepID: "prepare",
					env: map[string]string{
						"ACTION_REF":        "${{ github.action_ref }}",
						"TARGETS":           "${{ inputs.targets }}",
						"GITHUB_BEFORE_SHA": "${{ github.event.before }}",
					},
					records: []string{
						"present",
						"changed",
						"commit_oid",
						"git_ref",
						"client",
						"repository",
						"action_ref",
						"targets",
					},
				},
				"resolve-toolchain.sh": {
					stepID:  "toolchain",
					env:     map[string]string{},
					records: []string{"buildx"},
				},
				"build.sh": {
					stepID: "build",
					env: map[string]string{
						"KEROACK_IMAGE_ACTION_REF":       "${{ steps.prepare.outputs.action_ref }}",
						"CLIENT":                         "${{ steps.prepare.outputs.client }}",
						"COMMIT_OID":                     "${{ steps.prepare.outputs.commit_oid }}",
						"GIT_REF":                        "${{ steps.prepare.outputs.git_ref }}",
						"LOCAL_REPOSITORY":               "${{ steps.prepare.outputs.repository }}",
						"TARGETS":                        "${{ steps.prepare.outputs.targets }}",
						"KEROACK_VERIFY_REPRODUCIBILITY": "${{ inputs.verify-reproducibility }}",
					},
					records: []string{"receipt", "archive", "archives"},
				},
			},
		},
	}

	actionsDir := infratest.RepoPath(t, ".github", "actions")
	for _, retired := range []string{
		"lane",
		"plan",
		"provision-tools",
		"pin.sh",
		"cache-project-dependencies/identity.sh",
	} {
		if repoConExistsOrSymlink(filepath.Join(actionsDir, filepath.FromSlash(retired))) {
			t.Errorf("retired action path still exists: %s", retired)
		}
	}

	matches, err := filepath.Glob(filepath.Join(actionsDir, "*", "action.yaml"))
	if err != nil {
		t.Fatalf("glob action.yaml: %v", err)
	}
	foundNames := make([]string, 0, len(matches))
	for _, m := range matches {
		foundNames = append(foundNames, filepath.Base(filepath.Dir(m)))
	}
	slices.Sort(foundNames)
	wantNames := repoConMapKeysSorted(interfaces)
	if !slices.Equal(foundNames, wantNames) {
		t.Fatalf("actions = %v, want %v", foundNames, wantNames)
	}

	for _, name := range wantNames {
		spec := interfaces[name]
		actionDir := filepath.Join(actionsDir, name)
		action := infratest.ReadYAML[map[string]any](t, filepath.Join(actionDir, "action.yaml"))

		// Compare inputs (excluding description).
		rawInputs, _ := action["inputs"].(map[string]any)
		if len(rawInputs) != len(spec.inputs) {
			t.Fatalf("%s: inputs count = %d, want %d", name, len(rawInputs), len(spec.inputs))
		}
		for key, wantFields := range spec.inputs {
			rawItem, ok := rawInputs[key].(map[string]any)
			if !ok {
				t.Fatalf("%s: missing input %q", name, key)
			}
			gotFields := map[string]any{}
			for fk, fv := range rawItem {
				if fk != "description" {
					gotFields[fk] = fv
				}
			}
			if len(gotFields) != len(wantFields) {
				t.Errorf("%s: input %q fields = %#v, want %#v", name, key, gotFields, wantFields)
			}
			for fk, wv := range wantFields {
				if gotFields[fk] != wv {
					t.Errorf("%s: input %q.%s = %#v, want %#v", name, key, fk, gotFields[fk], wv)
				}
			}
		}

		// Compare outputs.
		rawOutputs, _ := action["outputs"].(map[string]any)
		if len(rawOutputs) != len(spec.outputs) {
			t.Fatalf("%s: outputs count = %d, want %d", name, len(rawOutputs), len(spec.outputs))
		}
		for key, target := range spec.outputs {
			rawItem, ok := rawOutputs[key].(map[string]any)
			if !ok {
				t.Fatalf("%s: missing output %q", name, key)
			}
			wantVal := "${{ steps." + target[0] + ".outputs." + target[1] + " }}"
			if rawItem["value"] != wantVal {
				t.Errorf("%s: output %q value = %#v, want %q", name, key, rawItem["value"], wantVal)
			}
		}

		runs, _ := action["runs"].(map[string]any)
		if runs["using"] != "composite" {
			t.Fatalf("%s: runs.using = %#v, want composite", name, runs["using"])
		}
		rawSteps, _ := runs["steps"].([]any)
		steps := make([]map[string]any, 0, len(rawSteps))
		for _, item := range rawSteps {
			step, _ := item.(map[string]any)
			steps = append(steps, step)
			if _, hasRun := step["run"]; hasRun {
				if step["shell"] != "bash" {
					t.Errorf("%s: step %#v shell = %#v, want bash", name, step["name"], step["shell"])
				}
			}
		}

		scripts := map[string]map[string]any{}
		scriptStepCount := 0
		isScriptStep := map[int]bool{}
		for i, step := range steps {
			runStr, _ := step["run"].(string)
			if repoConScriptStepRunRe.MatchString(runStr) {
				scriptStepCount++
				isScriptStep[i] = true
				scriptName := strings.TrimSuffix(strings.TrimPrefix(runStr, `bash "$GITHUB_ACTION_PATH/`), `"`)
				scripts[scriptName] = step
			}
		}
		if len(scripts) != scriptStepCount {
			t.Fatalf("%s: duplicate script step invocations (%d unique vs %d total)", name, len(scripts), scriptStepCount)
		}
		if !slices.Equal(repoConMapKeysSorted(scripts), repoConMapKeysSorted(spec.scripts)) {
			t.Fatalf("%s: scripts = %v, want %v", name, repoConMapKeysSorted(scripts), repoConMapKeysSorted(spec.scripts))
		}

		producers := map[string][]string{}
		for script, scriptSpec := range spec.scripts {
			step := scripts[script]
			if stepID, _ := step["id"].(string); stepID != scriptSpec.stepID {
				t.Errorf("%s/%s: step id = %q, want %q", name, script, stepID, scriptSpec.stepID)
			}
			gotEnv := map[string]string{}
			if rawEnv, ok := step["env"].(map[string]any); ok {
				for k, v := range rawEnv {
					gotEnv[k], _ = v.(string)
				}
			}
			if len(gotEnv) != len(scriptSpec.env) {
				t.Errorf("%s/%s: env = %#v, want %#v", name, script, gotEnv, scriptSpec.env)
			} else {
				for k, wv := range scriptSpec.env {
					if gotEnv[k] != wv {
						t.Errorf("%s/%s: env[%s] = %q, want %q", name, script, k, gotEnv[k], wv)
					}
				}
			}
			if step["shell"] != "bash" {
				t.Errorf("%s/%s: shell = %#v, want bash", name, script, step["shell"])
			}
			wantRun := `bash "$GITHUB_ACTION_PATH/` + script + `"`
			if step["run"] != wantRun {
				t.Errorf("%s/%s: run = %#v, want %q", name, script, step["run"], wantRun)
			}
			source := infratest.ReadText(t, filepath.Join(actionDir, script))
			for _, rec := range scriptSpec.records {
				recRe := regexp.MustCompile(`(?:^|\\n|["'])` + regexp.QuoteMeta(rec) + `=`)
				if !recRe.MatchString(source) {
					t.Errorf("%s/%s: source missing output record %q", name, script, rec)
				}
			}
			if len(scriptSpec.records) > 0 && !strings.Contains(source, "GITHUB_OUTPUT") {
				t.Errorf("%s/%s: source missing GITHUB_OUTPUT", name, script)
			}
			if scriptSpec.stepID != "" {
				producers[scriptSpec.stepID] = scriptSpec.records
			}
		}

		// An inline step names its outputs as it writes them.
		for i, step := range steps {
			stepID, _ := step["id"].(string)
			runStr, _ := step["run"].(string)
			if stepID != "" && strings.Contains(runStr, "GITHUB_OUTPUT") && !isScriptStep[i] {
				var inlineRecs []string
				for _, m := range repoConInlineEchoOutputRe.FindAllStringSubmatch(runStr, -1) {
					inlineRecs = append(inlineRecs, m[1])
				}
				producers[stepID] = inlineRecs
			}
		}

		for _, target := range spec.outputs {
			if !slices.Contains(producers[target[0]], target[1]) {
				t.Errorf("%s: output %s.%s not produced", name, target[0], target[1])
			}
		}
		for _, step := range steps {
			for _, ref := range repoConCollectStepOutputRefs(step) {
				if !slices.Contains(producers[ref[0]], ref[1]) {
					t.Errorf("%s: step references unproduced output steps.%s.outputs.%s", name, ref[0], ref[1])
				}
			}
		}
		if _, hasBuild := scripts["build.sh"]; hasBuild {
			buildSrc := infratest.ReadText(t, filepath.Join(actionDir, "build.sh"))
			if !strings.Contains(buildSrc, "$GITHUB_ACTION_PATH/../../../tools/") {
				t.Errorf("%s/build.sh missing $GITHUB_ACTION_PATH/../../../tools/", name)
			}
		}
	}

	images := infratest.ReadYAML[map[string]any](t, filepath.Join(actionsDir, "images", "action.yaml"))
	imageRuns, _ := images["runs"].(map[string]any)
	imageSteps, _ := imageRuns["steps"].([]any)
	findStep := func(stepName string) map[string]any {
		for _, item := range imageSteps {
			step, _ := item.(map[string]any)
			if step["name"] == stepName {
				return step
			}
		}
		t.Fatalf("images/action.yaml missing step %q", stepName)
		return nil
	}

	provision := findStep("Provision the image tools")
	if provision["if"] != imageDocker {
		t.Errorf("provision if = %#v, want %q", provision["if"], imageDocker)
	}
	if provision["shell"] != "bash" {
		t.Errorf("provision shell = %#v, want bash", provision["shell"])
	}
	provEnv, _ := provision["env"].(map[string]any)
	if len(provEnv) != 1 || provEnv["ELEVATION"] != "${{ inputs.elevation }}" {
		t.Errorf("provision env = %#v, want ELEVATION=${{ inputs.elevation }}", provEnv)
	}
	if runStr, _ := provision["run"].(string); !strings.Contains(runStr, "provision/packages.sh") {
		t.Errorf("provision run missing provision/packages.sh: %q", runStr)
	}

	setup := findStep("Install the pinned Buildx client")
	if uses, _ := setup["uses"].(string); !strings.HasPrefix(uses, "docker/setup-buildx-action@") {
		t.Errorf("setup uses = %q, want prefix docker/setup-buildx-action@", uses)
	}
	if setup["if"] != imageDocker {
		t.Errorf("setup if = %#v, want %q", setup["if"], imageDocker)
	}
	wantWith := map[string]any{
		"version":      "${{ steps.toolchain.outputs.buildx }}",
		"driver":       "docker",
		"use":          false,
		"cleanup":      false,
		"cache-binary": false,
	}
	gotWith, _ := setup["with"].(map[string]any)
	if len(gotWith) != len(wantWith) {
		t.Errorf("setup with = %#v, want %#v", gotWith, wantWith)
	}
	for k, wv := range wantWith {
		if gotWith[k] != wv {
			t.Errorf("setup with[%s] = %#v, want %#v", k, gotWith[k], wv)
		}
	}
}

func TestHeavyLockfileAndRecommendedVSCodeSettingsArePublishable(t *testing.T) {
	t.Parallel()
	publishable := repoConPublishableFiles(t)
	if !publishable["uv.lock"] {
		t.Errorf("uv.lock must be publishable")
	}
	if !publishable["tools/pytest/uv.lock"] {
		t.Errorf("tools/pytest/uv.lock must be publishable")
	}
	if !publishable[".vscode/settings_recommended.json"] {
		t.Errorf(".vscode/settings_recommended.json must be publishable")
	}
	if publishable[".vscode/settings.json"] {
		t.Errorf(".vscode/settings.json must not be publishable")
	}
	if publishable[".vscode/settings.local.json"] {
		t.Errorf(".vscode/settings.local.json must not be publishable")
	}

	settings := infratest.ReadText(t, infratest.RepoPath(t, ".vscode", "settings_recommended.json"))
	if strings.Contains(settings, "Scripts/python.exe") {
		t.Errorf("settings_recommended.json must not contain Scripts/python.exe")
	}
	ignored := infratest.TryGit(t, infratest.RepoRoot(t), "check-ignore", "--quiet", "--no-index", "--", ".vscode/settings.json")
	if ignored.ExitCode != 0 {
		t.Errorf("expected .vscode/settings.json to be gitignored (exit %d): %s", ignored.ExitCode, ignored.Stderr)
	}
}

func TestPythonToolchainDependenciesAreDeclared(t *testing.T) {
	t.Parallel()
	type pyprojectSpec struct {
		Project struct {
			RequiresPython string `toml:"requires-python"`
		} `toml:"project"`
		DependencyGroups map[string][]string `toml:"dependency-groups"`
	}

	rootPyproject := infratest.ReadTOML[pyprojectSpec](t, infratest.RepoPath(t, "pyproject.toml"))
	if rootPyproject.Project.RequiresPython != ">=3.14" {
		t.Errorf("root requires-python = %q, want >=3.14", rootPyproject.Project.RequiresPython)
	}
	if groupNames := repoConMapKeysSorted(rootPyproject.DependencyGroups); !slices.Equal(groupNames, []string{"dev"}) {
		t.Fatalf("root dependency-groups = %v, want [dev]", groupNames)
	}
	if gotRootDev := rootPyproject.DependencyGroups["dev"]; !slices.Equal(gotRootDev, []string{"pre-commit>=4.6.2"}) {
		t.Fatalf("root dev dependencies = %v, want [pre-commit>=4.6.2]", gotRootDev)
	}

	pytestPyproject := infratest.ReadTOML[pyprojectSpec](t, infratest.RepoPath(t, "tools", "pytest", "pyproject.toml"))
	if pytestPyproject.Project.RequiresPython != ">=3.14" {
		t.Errorf("tools/pytest requires-python = %q, want >=3.14", pytestPyproject.Project.RequiresPython)
	}
	pythonLayer := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "pre-commit", "python.yaml"))
	ruffMatch := repoConRuffPreCommitVerRe.FindStringSubmatch(pythonLayer)
	if ruffMatch == nil {
		t.Fatalf("could not parse ruff-pre-commit version from scaffold/pre-commit/python.yaml")
	}
	wantDev := []string{
		"mypy>=2.3.0",
		"pytest>=9.0.0",
		"pytest-rerunfailures>=16.7",
		"pytest-xdist>=3.8.0",
		"pyyaml>=6.0.3",
		"ruff==" + ruffMatch[1],
		"types-pyyaml>=6.0.12.20260724",
		"vcrpy>=8.3.0",
	}
	slices.Sort(wantDev)
	if groupNames := repoConMapKeysSorted(pytestPyproject.DependencyGroups); !slices.Equal(groupNames, []string{"dev"}) {
		t.Fatalf("tools/pytest dependency-groups = %v, want [dev]", groupNames)
	}
	gotDev := slices.Clone(pytestPyproject.DependencyGroups["dev"])
	slices.Sort(gotDev)
	if !slices.Equal(gotDev, wantDev) {
		t.Fatalf("tools/pytest dev dependencies = %v, want %v", gotDev, wantDev)
	}
}

func TestDartFormatterPinsTheRepositoryLineLength(t *testing.T) {
	t.Parallel()
	settings := infratest.ReadYAML[map[string]any](t, infratest.RepoPath(t, "analysis_options.yaml"))
	if len(settings) != 1 {
		t.Fatalf("analysis_options.yaml = %#v, want only formatter", settings)
	}
	formatter, ok := settings["formatter"].(map[string]any)
	if !ok || len(formatter) != 1 || formatter["page_width"] != 100 {
		t.Fatalf("analysis_options.yaml formatter = %#v, want {page_width: 100}", settings["formatter"])
	}
}

func TestRepositoryRootIsTheDeclaredTestImportPath(t *testing.T) {
	t.Parallel()
	// Infra is Go-rooted (root pyproject.toml declares no pytest config), while tools/pytest is a
	// self-contained Python component whose pythonpath places tools/pytest on sys.path for the
	// keroack_pytest_modes plugin.
	type pytestPyproject struct {
		Tool struct {
			Pytest *struct {
				IniOptions map[string]any `toml:"ini_options"`
			} `toml:"pytest"`
		} `toml:"tool"`
	}
	rootDoc := infratest.ReadTOML[pytestPyproject](t, infratest.RepoPath(t, "pyproject.toml"))
	if rootDoc.Tool.Pytest != nil && rootDoc.Tool.Pytest.IniOptions != nil {
		t.Fatalf("root pyproject.toml must not declare tool.pytest.ini_options (Go is the root toolchain)")
	}

	var pluginDoc struct {
		Tool struct {
			Pytest struct {
				IniOptions struct {
					Pythonpath []string `toml:"pythonpath"`
				} `toml:"ini_options"`
			} `toml:"pytest"`
		} `toml:"tool"`
	}
	pluginDoc = infratest.ReadTOML[struct {
		Tool struct {
			Pytest struct {
				IniOptions struct {
					Pythonpath []string `toml:"pythonpath"`
				} `toml:"ini_options"`
			} `toml:"pytest"`
		} `toml:"tool"`
	}](t, infratest.RepoPath(t, "tools", "pytest", "pyproject.toml"))

	wantPath := []string{"."}
	if !slices.Equal(pluginDoc.Tool.Pytest.IniOptions.Pythonpath, wantPath) {
		t.Fatalf("tools/pytest tool.pytest.ini_options.pythonpath = %v, want %v", pluginDoc.Tool.Pytest.IniOptions.Pythonpath, wantPath)
	}
	if !repoConIsRegularFile(infratest.RepoPath(t, "tools", "pytest", "keroack_pytest_modes.py")) {
		t.Errorf("tools/pytest/keroack_pytest_modes.py missing")
	}
	if !repoConIsRegularFile(infratest.RepoPath(t, "tools", "pytest", "tests", "test_pytest_modes.py")) {
		t.Errorf("tools/pytest/tests/test_pytest_modes.py missing")
	}
	testsDir := infratest.RepoPath(t, "tests")
	if info, err := os.Lstat(testsDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			t.Errorf("legacy root tests path must not exist: %s", testsDir)
		} else {
			err = filepath.WalkDir(testsDir, func(path string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if path == testsDir {
					return nil
				}
				if d.IsDir() && (d.Name() == "__pycache__" || d.Name() == ".pytest_cache") {
					return filepath.SkipDir
				}
				if d.Type()&os.ModeSymlink != 0 || !d.IsDir() {
					rel, _ := filepath.Rel(testsDir, path)
					t.Errorf("legacy root tests/ must hold no non-cache entry: %s", filepath.ToSlash(rel))
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk legacy tests/: %v", err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lstat tests/: %v", err)
	}
	if repoConExistsOrSymlink(infratest.RepoPath(t, "provision", "__init__.py")) {
		t.Errorf("provision/__init__.py must not exist")
	}
}

func TestQualityWorkflowAndBakeCIPreserveContracts(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	for _, retired := range []string{
		".github/workflows/ci.yaml",
		".github/workflows/job-image.yaml",
		"ci/Dockerfile",
	} {
		if repoConExistsOrSymlink(filepath.Join(root, filepath.FromSlash(retired))) {
			t.Errorf("retired path still exists: %s", retired)
		}
	}

	qualityPath := filepath.Join(root, ".github", "workflows", "quality.yaml")
	source, _ := repoConValidatedWorkflow(t, qualityPath)

	var docNode yaml.Node
	if err := yaml.Unmarshal([]byte(source), &docNode); err != nil {
		t.Fatalf("unmarshal quality.yaml node: %v", err)
	}
	var jobsNode *yaml.Node
	if len(docNode.Content) == 1 && docNode.Content[0].Kind == yaml.MappingNode {
		m := docNode.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == "jobs" {
				jobsNode = m.Content[i+1]
				break
			}
		}
	}
	if jobsNode == nil || jobsNode.Kind != yaml.MappingNode {
		t.Fatalf("quality.yaml missing jobs mapping")
	}

	var jobNames []string
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		jobKey := jobsNode.Content[i].Value
		var job map[string]any
		if err := jobsNode.Content[i+1].Decode(&job); err != nil {
			t.Fatalf("decode job %s: %v", jobKey, err)
		}
		name, _ := job["name"].(string)
		jobNames = append(jobNames, name)

		steps, _ := job["steps"].([]any)
		var checkoutWiths []map[string]any
		for _, item := range steps {
			step, _ := item.(map[string]any)
			if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "actions/checkout@") {
				w, _ := step["with"].(map[string]any)
				checkoutWiths = append(checkoutWiths, w)
			}
		}
		if jobKey == "quality" {
			if len(checkoutWiths) != 0 {
				t.Errorf("job %s checkout steps = %#v, want none", jobKey, checkoutWiths)
			}
		} else {
			if len(checkoutWiths) != 1 ||
				len(checkoutWiths[0]) != 3 ||
				checkoutWiths[0]["persist-credentials"] != false ||
				checkoutWiths[0]["fetch-depth"] != 0 ||
				checkoutWiths[0]["filter"] != "blob:none" {
				t.Errorf("job %s checkout with = %#v, want single blob:none fetch-depth:0 persist-credentials:false",
					jobKey, checkoutWiths)
			}
		}
	}
	wantJobNames := []string{"Bake checks (ARC)", "Bake checks (hosted)", "Project checks"}
	if !slices.Equal(jobNames, wantJobNames) {
		t.Fatalf("quality.yaml job names = %v, want %v", jobNames, wantJobNames)
	}

	// The repository audit, which scans the working tree and the history, is Infra's planned
	// quality-repository lane.
	var marker struct {
		Components map[string]map[string]any `toml:"components"`
	}
	marker = infratest.ReadTOML[struct {
		Components map[string]map[string]any `toml:"components"`
	}](t, filepath.Join(root, ".keroack", "project.toml"))
	repoComp := marker.Components["repository"]
	if len(repoComp) != 1 || repoComp["path"] != ".gitleaks.toml" {
		t.Fatalf("components.repository = %#v, want {path: .gitleaks.toml}", repoComp)
	}
	if _, legacyEngine := marker.Components["engine"]; legacyEngine {
		t.Fatalf("components.engine must be retired once Go is the root toolchain")
	}
	if pytestComp := marker.Components["pytest-modes"]; pytestComp["path"] != "tools/pytest" {
		t.Fatalf("components.pytest-modes = %#v, want path tools/pytest", pytestComp)
	}

	ciBytes, err := os.ReadFile(filepath.Join(root, ".keroack", "ci.json"))
	if err != nil {
		t.Fatalf("read .keroack/ci.json: %v", err)
	}
	expectedTargets := []string{"provision-ci", "tools-ci", "pytest-ci"}
	ciChecks := repoConOrderedJSONKeys(t, ciBytes, "checks")
	if !slices.Equal(ciChecks, expectedTargets) {
		t.Fatalf(".keroack/ci.json checks keys = %v, want %v", ciChecks, expectedTargets)
	}
	var ciDoc struct {
		Checks map[string]struct {
			Paths []string `json:"paths"`
		} `json:"checks"`
	}
	ciDoc = infratest.ReadJSON[struct {
		Checks map[string]struct {
			Paths []string `json:"paths"`
		} `json:"checks"`
	}](t, filepath.Join(root, ".keroack", "ci.json"))
	if !slices.Contains(ciDoc.Checks["provision-ci"].Paths, "ci/pytest.Dockerfile") {
		t.Error("editing the pytest Dockerfile must run the Python service image pin check")
	}
	wantPytestPaths := []string{"ci/pytest.Dockerfile", "ci/pytest.Dockerfile.dockerignore", "tools/pytest"}
	if !slices.Equal(ciDoc.Checks["pytest-ci"].Paths, wantPytestPaths) {
		t.Fatalf(".keroack/ci.json pytest-ci.paths = %v, want %v", ciDoc.Checks["pytest-ci"].Paths, wantPytestPaths)
	}

	var bake struct {
		Group map[string]struct {
			Targets []string `json:"targets"`
		} `json:"group"`
		Target map[string]struct {
			Dockerfile string `json:"dockerfile"`
		} `json:"target"`
	}
	bake = infratest.ReadJSON[struct {
		Group map[string]struct {
			Targets []string `json:"targets"`
		} `json:"group"`
		Target map[string]struct {
			Dockerfile string `json:"dockerfile"`
		} `json:"target"`
	}](t, filepath.Join(root, "docker-bake.json"))
	if !slices.Equal(bake.Group["checks"].Targets, expectedTargets) {
		t.Fatalf("docker-bake.json checks targets = %v, want %v", bake.Group["checks"].Targets, expectedTargets)
	}
	for _, target := range expectedTargets {
		dockerfile := bake.Target[target].Dockerfile
		if !repoConIsRegularFile(filepath.Join(root, filepath.FromSlash(dockerfile))) {
			t.Errorf("missing dockerfile %s for target %s", dockerfile, target)
		}
		if !repoConIsRegularFile(filepath.Join(root, filepath.FromSlash(dockerfile+".dockerignore"))) {
			t.Errorf("missing dockerignore for %s", dockerfile)
		}
	}
}

func TestRunnerWitnessCIDeclaresAndPreparesItsFlutterToolchain(t *testing.T) {
	t.Parallel()
	var projectMarker struct {
		Project struct {
			Tools map[string]string `toml:"tools"`
		} `toml:"project"`
		Hooks struct {
			PostSync string `toml:"post-sync"`
		} `toml:"hooks"`
	}
	projectMarker = infratest.ReadTOML[struct {
		Project struct {
			Tools map[string]string `toml:"tools"`
		} `toml:"project"`
		Hooks struct {
			PostSync string `toml:"post-sync"`
		} `toml:"hooks"`
	}](t, infratest.RepoPath(t, ".keroack", "project.toml"))

	if !slices.Contains(strings.Fields(projectMarker.Project.Tools["sync"]), "flutter") {
		t.Errorf("project.tools.sync = %q, want flutter included", projectMarker.Project.Tools["sync"])
	}
	if projectMarker.Hooks.PostSync != "flutter --version" {
		t.Errorf("hooks.post-sync = %q, want %q", projectMarker.Hooks.PostSync, "flutter --version")
	}
}

func TestProvisioningSurfaceInvokesNoPythonInterpreter(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	surface := []string{
		filepath.Join(root, "setup.sh"),
		filepath.Join(root, "install.sh"),
		filepath.Join(root, "provision", "packages.sh"),
		filepath.Join(root, ".github", "workflows", "quality.yaml"),
	}
	actionFiles, err := filepath.Glob(filepath.Join(root, ".github", "actions", "*", "action.yaml"))
	if err != nil {
		t.Fatalf("glob actions: %v", err)
	}
	slices.Sort(actionFiles)
	surface = append(surface, actionFiles...)

	forbidden := []string{
		"actions/setup-python",
		"setup-python@",
		"#!/usr/bin/env python",
		"#!/usr/bin/python",
		"python3 -m",
		"python -m",
		"pip install",
		"-m pip",
		"python - <<",
		"KEROACK_INSTALLER_PYTHON",
	}
	for _, p := range surface {
		text := infratest.ReadText(t, p)
		rel, _ := filepath.Rel(root, p)
		for _, token := range forbidden {
			if strings.Contains(text, token) {
				t.Errorf("%s invokes Python: %s", filepath.ToSlash(rel), token)
			}
		}
	}
}

func TestBranchProtectionGuidanceRequiresSingleBakeProjectChecks(t *testing.T) {
	t.Parallel()
	protection := infratest.ReadText(t, infratest.RepoPath(t, "docs", "branch-protection.md"))
	matches := repoConBranchProtectionRe.FindAllStringSubmatch(protection, -1)
	contexts := make([]string, 0, len(matches))
	for _, m := range matches {
		contexts = append(contexts, m[1])
	}
	if !slices.Equal(contexts, []string{"Project checks"}) {
		t.Fatalf("branch-protection required contexts = %v, want [Project checks]", contexts)
	}
	normalized := repoConNormalizeWhitespace(protection)
	for _, retired := range []string{
		"Changed scopes",
		"Catalog Provisioning",
		"Service pipeline",
		"Dart template",
		"Flutter template quality",
		"Flutter template build",
		"sixteen-name ruleset contract",
		"sixteen required names",
	} {
		if strings.Contains(normalized, retired) {
			t.Errorf("docs/branch-protection.md still mentions retired %q", retired)
		}
	}
}

func TestPromotionGuidesStateEstateRenderAndHandoff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id        string
		guide     string
		statement string
	}{
		{
			id:    "lifecycle",
			guide: "cluster-architecture.md",
			statement: "The lifecycle converges Cilium first, then the foundation's components and the" +
				" products' prerequisites, so a recreated cluster converges without manual steps. The" +
				" management cluster's shared Argo CD reconciles workloads on" +
				" registered destinations.",
		},
		{
			id:    "shared-hydrator",
			guide: "cluster-architecture.md",
			statement: "only the hydrator authority for each product platform and branch pair holds its" +
				" installation, with the shared management Argo CD for every environment's branch pair",
		},
		{
			id:        "foundation-ownership",
			guide:     "cluster-architecture.md",
			statement: "the tenants' `AppProject`s, workload `Application`s and Promoter objects",
		},
		{
			id:    "native-prerequisites",
			guide: "cluster-architecture.md",
			statement: "Its CLI renders and applies the foundation's components, each cluster's overlays" +
				" and the products' prerequisites.",
		},
		{
			id:    "operator-applies-prerequisites",
			guide: "cluster-architecture.md",
			statement: "Prerequisites stay in `deploy/overlays/<tier>`. The operator's checkout of" +
				" `keroack/cluster` applies them.",
		},
		{
			id:    "operator-applies-control",
			guide: "cluster-architecture.md",
			statement: "The estate operator applies the rendered `AppProject`s, workload `Application`s" +
				" and Promoter objects on the management cluster.",
		},
		{
			id:        "foundation-renders-application",
			guide:     "cluster-architecture.md",
			statement: "It renders one workload `Application` per product and tier from the estate lock.",
		},
		{
			id:    "service-repository-boundary",
			guide: "cluster-architecture.md",
			statement: "Service repositories build images and hold no deployment. The product platform's" +
				" workload sources name the images each environment runs.",
		},
		{
			id:    "promotion-ownership",
			guide: "service-promotion.md",
			statement: "Its product platform holds each tier's prerequisite and workload sources." +
				" `keroack/cluster` validates the sources, applies the prerequisites and renders the" +
				" tenant's `AppProject`, workload Applications and Promoter objects",
		},
		{
			id:    "promotion-application",
			guide: "service-promotion.md",
			statement: "`keroack/cluster` renders one workload `Application` per product and tier from the" +
				" estate lock.",
		},
		{
			id:    "management-objects",
			guide: "service-promotion.md",
			statement: "([cluster inventory](cluster-architecture.md#cluster-inventory))." +
				" `keroack/cluster` renders each product's Promoter objects:",
		},
		{
			id:        "promotion-resources",
			guide:     "service-promotion.md",
			statement: "- workload Applications and Promoter objects;",
		},
		{
			id:    "first-proposal",
			guide: "service-promotion.md",
			statement: "For a tier's first proposal, the estate lists the active branch, proposal branch" +
				" and Hydrator notes ref once. It refuses admission if any fetched ref differs from" +
				" the listing." +
				" It requires the active head to have the empty tree and no parent, the proposal to" +
				" descend from that head, and the note on the exact proposal commit to name the" +
				" locked Platform commit. The estate records the metadata file for audit only." +
				" Admission binds the repository and the active, proposal and notes OIDs. The" +
				" final write compares that tuple again.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			source := infratest.ReadText(t, infratest.RepoPath(t, "docs", tc.guide))
			if !strings.Contains(repoConNormalizeWhitespace(source), tc.statement) {
				t.Fatalf("docs/%s missing statement: %s", tc.guide, tc.statement)
			}
		})
	}
}

func TestPromotionGuidanceRefusesRetiredDesign(t *testing.T) {
	t.Parallel()
	retired := []string{
		"run their own Argo CD",
		"DRY path on `main`",
		"`argocd-health`",
		"thin bootstrap",
		"control-plane bundle",
		"seed `main` commit",
		"deploy/control-plane",
	}
	for _, rel := range []string{"README.md", "docs/cluster-architecture.md", "docs/service-promotion.md"} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			text := repoConNormalizeWhitespace(infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(rel))))
			for _, token := range retired {
				if strings.Contains(text, token) {
					t.Errorf("%s still contains retired design token %q", rel, token)
				}
			}
		})
	}
}

func TestREADMEDescribesTheEstatePromotionModel(t *testing.T) {
	t.Parallel()
	readme := infratest.ReadText(t, infratest.RepoPath(t, "README.md"))
	_, after, ok := strings.Cut(readme, "\n## Service promotion\n")
	if !ok {
		t.Fatalf("README.md missing `## Service promotion` section")
	}
	section, _, _ := strings.Cut(after, "\n## ")
	want := "Its product platform holds each tier's prerequisites in `deploy/overlays/<tier>` and" +
		" workload sources in `deploy/workloads/<tier>`. `keroack/cluster` validates the sources," +
		" applies the prerequisites and renders the tenant's `AppProject`, one workload" +
		" `Application` per product and tier, and the Promoter objects. The management cluster's" +
		" shared Argo CD reconciles the workloads."
	if !strings.Contains(repoConNormalizeWhitespace(section), want) {
		t.Fatalf("README.md Service promotion section missing expected contract:\nwant: %s", want)
	}
}

func TestClusterGuidanceStatesTheFoundationsOwnershipAndInitialSiteExceptions(t *testing.T) {
	t.Parallel()
	docsDir := infratest.RepoPath(t, "docs")
	names := []string{
		"cluster-architecture.md",
		"service-promotion.md",
		"publication.md",
		"container-builds.md",
		"branch-protection.md",
	}
	text := make(map[string]string, len(names))
	for _, name := range names {
		text[name] = repoConNormalizeWhitespace(infratest.ReadText(t, filepath.Join(docsDir, name)))
	}

	for _, statement := range []string{
		"`keroack/cluster` owns concrete inventory, names, allocation and the network registry," +
			" including its schema",
		"consumes `keroack/cluster` as a Git submodule pinned at a release tag",
		"builds every kubeadm cluster as Incus VMs",
		"OpenTofu owns each host's infrastructure and each cluster's networks, forwards, VMs and" +
			" volumes, through `keroack/cluster`'s modules under `deploy/modules/` (`incus-host` and" +
			" `incus-cluster`)",
		"The operator runs `tofu` on the inputs `keroack/cluster` renders",
		"the foundation owns both the modules and the stacks",
		"Cluster API is not used on owned sites",
		"kubeadm upgrades in place on owned sites",
		"Self-managed Talos control plane and workers in the serving cloud region",
		"The local Incus composition needs no AWS configuration",
		"one control plane and one worker until its site has three machines",
		"The foundation generates each tenant's `AppProject`",
		"preserves 72-hour serving continuity during loss of management",
		"owned-site control plane and remote workers through per-cluster KubeSpan",
		"Service repositories build images and hold no deployment",
		"## Initial owned site",
		"Scope health status keys to the product and tier and ordering keys to the product.",
		"Without paid branch protection, an authorized writer verifies the proposal and its" +
			" trusted health and ordering evidence before requesting Promoter's merge.",
		"Hydration reads `deploy/workloads/<tier>` at the locked Platform commit.",
		"Prerequisites stay in `deploy/overlays/<tier>`.",
		"the product's CI on every pull request to `main`",
	} {
		if !strings.Contains(text["cluster-architecture.md"], statement) {
			t.Errorf("cluster-architecture.md missing %q", statement)
		}
	}
	if strings.Contains(text["cluster-architecture.md"], "its own Argo CD") {
		t.Errorf("cluster-architecture.md must not contain `its own Argo CD`")
	}

	for _, statement := range []string{
		"runs in its product tenant's `AppProject`",
		"A service repository builds its images and holds no deployment",
		"The prerequisite root is `deploy/overlays/<tier>`, and the DRY workload root is" +
			" `deploy/workloads/<tier>`.",
		"Hydration reads the Platform commit recorded in the lock",
		"The management cluster provides shared Argo CD control for development and production.",
		"Promoter reads both environment Application health statuses on the management cluster.",
		"Scope health status keys to the product and tier and ordering keys to the product.",
		"Without paid branch protection, an authorized writer verifies the proposal and its" +
			" trusted health and ordering evidence, then requests Promoter's merge.",
		"Run the product's CI, which validates and renders the declaration with `keroack/cluster`'s" +
			" CLI, on every pull request to `main`.",
		"When branch protection is available, protect the product platform's `environment/*`" +
			" and require that CI.",
	} {
		if !strings.Contains(text["service-promotion.md"], statement) {
			t.Errorf("service-promotion.md missing %q", statement)
		}
	}

	retired := []string{
		"Cluster API controllers",
		"operated exclusively through Cluster API",
		"Cluster API machine remediation",
		"never in place",
		"stable, three nodes",
		"three-node self-hosted management cluster",
		"independent three-node management cluster",
		"service scaffold's three-environment template",
		"A scaffold test enforces this",
		"digest-bot",
		"Verify deployment",
		"verify-deployment",
		"propose-images-pr",
		"the CLI drives it",
		"tofu/modules/",
		"Infra's modules",
		"a module's revision is the consumer's Infra gitlink",
	}
	for _, name := range names {
		for _, token := range retired {
			if strings.Contains(text[name], token) {
				t.Errorf("%s contains retired text %q", name, token)
			}
		}
	}
	if repoConExistsOrSymlink(infratest.RepoPath(t, "tofu")) {
		t.Errorf("retired top-level tofu/ directory must not exist")
	}
}

func TestFlutterBrowserGuidanceDistinguishesBackendFromDeviceSelection(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{
		"scaffold/templates/starter/flutter-app/README.md",
		"scaffold/agents/flutter.md",
	} {
		normalized := repoConNormalizeWhitespace(infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(rel))))
		for _, want := range []string{
			"`--platform chrome` backend",
			"`-d/--device-id chrome` selector",
			"documents the Windows Chrome-test hang",
		} {
			if !strings.Contains(normalized, want) {
				t.Errorf("%s missing %q", rel, want)
			}
		}
		if repoConDeprecatedDeviceRe.MatchString(normalized) {
			t.Errorf("%s must not claim `-d` is deprecated", rel)
		}
	}
}

func TestGitleaksAllowlistsAreLimitedToCatalogDigestsAndOneRetiredRecord(t *testing.T) {
	t.Parallel()
	doc := infratest.ReadTOMLMap(t, infratest.RepoPath(t, ".gitleaks.toml"))
	extend, _ := doc["extend"].(map[string]any)
	if extend["useDefault"] != true {
		t.Fatalf(".gitleaks.toml extend.useDefault = %#v, want true", extend["useDefault"])
	}
	rawAllowlists, ok := doc["allowlists"].([]map[string]any)
	if !ok || len(rawAllowlists) != 2 {
		t.Fatalf(".gitleaks.toml allowlists = %#v, want 2 entries", doc["allowlists"])
	}
	catalogEntry, recordEntry := rawAllowlists[0], rawAllowlists[1]
	if catalogEntry["regexTarget"] != "line" {
		t.Errorf("catalog allowlist regexTarget = %#v, want line", catalogEntry["regexTarget"])
	}
	rawRegexes, _ := catalogEntry["regexes"].([]any)
	wantRegex := `"key_sha256"\s*:\s*"[0-9a-f]{64}"`
	if len(rawRegexes) != 1 || rawRegexes[0] != wantRegex {
		t.Errorf("catalog allowlist regexes = %#v, want [%q]", rawRegexes, wantRegex)
	}
	if _, hasPaths := catalogEntry["paths"]; hasPaths {
		t.Errorf("catalog allowlist must not specify paths")
	}

	recordKeys := repoConMapKeysSorted(recordEntry)
	if !slices.Equal(recordKeys, []string{"commits", "description"}) {
		t.Errorf("record allowlist keys = %v, want [commits description]", recordKeys)
	}
	rawCommits, _ := recordEntry["commits"].([]any)
	if len(rawCommits) != 1 || rawCommits[0] != "bd9c0c6f0893ae6f5cb1d1d9bea4dbbd4404aade" {
		t.Errorf("record allowlist commits = %#v", rawCommits)
	}
}

func TestSecretScanningRunsInTheRepositoryAuditLane(t *testing.T) {
	t.Parallel()
	var reg struct {
		Project struct {
			Quality struct {
				Commands     []string `toml:"commands"`
				Capabilities []string `toml:"capabilities"`
			} `toml:"quality"`
		} `toml:"project"`
		Toolchains map[string]struct {
			Lane struct {
				Capabilities []string `toml:"capabilities"`
			} `toml:"lane"`
		} `toml:"toolchains"`
	}
	reg = infratest.ReadTOML[struct {
		Project struct {
			Quality struct {
				Commands     []string `toml:"commands"`
				Capabilities []string `toml:"capabilities"`
			} `toml:"quality"`
		} `toml:"project"`
		Toolchains map[string]struct {
			Lane struct {
				Capabilities []string `toml:"capabilities"`
			} `toml:"lane"`
		} `toml:"toolchains"`
	}](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))

	if !strings.Contains(strings.Join(reg.Project.Quality.Commands, " "), "pre-commit run") {
		t.Errorf("project.quality.commands missing `pre-commit run`: %v", reg.Project.Quality.Commands)
	}
	if slices.Contains(reg.Project.Quality.Capabilities, "gitleaks") {
		t.Errorf("gitleaks must not be in project.quality.capabilities")
	}
	auditCaps := reg.Toolchains["repository-audit"].Lane.Capabilities
	if !slices.Contains(auditCaps, "gitleaks") {
		t.Errorf("gitleaks must be in toolchains.repository-audit.lane.capabilities: %v", auditCaps)
	}
}

func TestHeavyRepositoryAuditScansTheFilesGitHoldsNotThoseItIgnores(t *testing.T) {
	t.Parallel()
	// The audit scans the working tree as Git holds it, untracked files included, but none Git
	// ignores: under act a job binds the user's checkout, whose ignored caches, run records and
	// .secret are no content of the repository's.
	infratest.RequireExecutable(t, "gitleaks", "gitleaks is not installed")
	bash := infratest.RequireBash(t)
	var reg struct {
		Toolchains map[string]struct {
			Lane struct {
				Commands []string `toml:"commands"`
			} `toml:"lane"`
		} `toml:"toolchains"`
	}
	reg = infratest.ReadTOML[struct {
		Toolchains map[string]struct {
			Lane struct {
				Commands []string `toml:"commands"`
			} `toml:"lane"`
		} `toml:"toolchains"`
	}](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	commands := reg.Toolchains["repository-audit"].Lane.Commands

	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	var tokenBuf strings.Builder
	tokenBuf.WriteString("ghp_")
	for index := range 36 {
		tokenBuf.WriteByte(alphabet[(index*7)%len(alphabet)])
	}
	token := tokenBuf.String()

	root := filepath.Join(t.TempDir(), "audited")
	infratest.InitGitRepo(t, root, map[string]string{
		".gitignore": ".cache/\n",
		"README.md":  "fixture\n",
	})
	infratest.WriteText(t, filepath.Join(root, ".cache", "run.log"), "lane output "+token+"\n")

	audit := func() []int {
		codes := make([]int, len(commands))
		for i, command := range commands {
			res := infratest.TryCmd(t, infratest.CmdOptions{Dir: root}, bash, "-euo", "pipefail", "-c", command)
			codes[i] = res.ExitCode
		}
		return codes
	}

	if got := audit(); !slices.Equal(got, []int{0, 0}) {
		t.Fatalf("audit with only ignored secret exited %v, want [0 0]", got)
	}
	infratest.WriteText(t, filepath.Join(root, "notes.txt"), "lane output "+token+"\n")
	if got := audit(); len(got) == 0 || got[0] == 0 {
		t.Fatalf("audit with unignored secret exited %v, want non-zero first command", got)
	}
}

func TestTestsDirectoryIsNotAPackage(t *testing.T) {
	t.Parallel()
	if repoConExistsOrSymlink(infratest.RepoPath(t, "tests", "__init__.py")) {
		t.Fatalf("tests/__init__.py must not exist")
	}
	if repoConExistsOrSymlink(infratest.RepoPath(t, "tools", "pytest", "tests", "__init__.py")) {
		t.Fatalf("tools/pytest/tests/__init__.py must not exist")
	}
}

func repoConGoFuncHasDirectOracle(fn *ast.FuncDecl) (bool, []string) {
	hasOracle := false
	var callees []string
	oracleMethods := map[string]bool{
		"Error": true, "Errorf": true, "Fatal": true, "Fatalf": true,
		"Fail": true, "FailNow": true,
	}
	oraclePrefixes := []string{
		"assert", "verify", "check", "reject", "fail", "validate", "expect", "require", "must",
	}
	hasOraclePrefix := func(name string) bool {
		lower := strings.ToLower(strings.TrimPrefix(name, "_"))
		for _, p := range oraclePrefixes {
			if strings.HasPrefix(lower, p) {
				return true
			}
		}
		return false
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			sel := fun.Sel.Name
			if oracleMethods[sel] || hasOraclePrefix(sel) {
				hasOracle = true
			}
			if pkgIdent, ok := fun.X.(*ast.Ident); ok && pkgIdent.Name == "os" && sel == "Exit" {
				hasOracle = true
			}
			callees = append(callees, sel)
		case *ast.Ident:
			if hasOraclePrefix(fun.Name) {
				hasOracle = true
			}
			callees = append(callees, fun.Name)
		}
		return true
	})
	return hasOracle, callees
}

func repoConCheckGoDirOracles(t *testing.T, root, dir string, files []string) []string {
	t.Helper()
	fset := token.NewFileSet()
	direct := map[string]bool{}
	callees := map[string][]string{}
	type testEntry struct {
		file string
		name string
	}
	var tests []testEntry

	for _, file := range files {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			okOracle, calls := repoConGoFuncHasDirectOracle(fn)
			name := fn.Name.Name
			if okOracle {
				direct[name] = true
			}
			callees[name] = append(callees[name], calls...)

			if fn.Recv == nil && strings.HasPrefix(name, "Test") && name != "TestMain" {
				// Only inspect real `func Test*(t *testing.T)` declarations.
				if fn.Type.Params != nil && len(fn.Type.Params.List) == 1 {
					if star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr); ok {
						if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "T" {
							rel, _ := filepath.Rel(root, file)
							tests = append(tests, testEntry{file: filepath.ToSlash(rel), name: name})
						}
					}
				}
			}
		}
	}

	// Propagate oracle status across same-directory test helpers.
	hasOracle := make(map[string]bool, len(direct))
	for k, v := range direct {
		hasOracle[k] = v
	}
	for changed := true; changed; {
		changed = false
		for fn, calls := range callees {
			if hasOracle[fn] {
				continue
			}
			for _, callee := range calls {
				if hasOracle[callee] {
					hasOracle[fn] = true
					changed = true
					break
				}
			}
		}
	}

	var missing []string
	for _, entry := range tests {
		if !hasOracle[entry.name] {
			missing = append(missing, entry.file+"::"+entry.name)
		}
	}
	return missing
}

// repoConStripPythonStringsAndComments replaces Python string literal contents and comments
// with spaces (preserving newlines) so top-level def boundaries and oracle checks never
// confuse triple-quoted fixture text with live Python code.
func repoConStripPythonStringsAndComments(src string) string {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	var out strings.Builder
	out.Grow(len(src))
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c == '#' {
			for i < n && src[i] != '\n' {
				out.WriteByte(' ')
				i++
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote := c
			triple := i+2 < n && src[i+1] == quote && src[i+2] == quote
			if triple {
				out.WriteString("   ")
				i += 3
				for i < n {
					if src[i] == '\\' && i+1 < n {
						out.WriteByte(' ')
						if src[i+1] == '\n' {
							out.WriteByte('\n')
						} else {
							out.WriteByte(' ')
						}
						i += 2
						continue
					}
					if i+2 < n && src[i] == quote && src[i+1] == quote && src[i+2] == quote {
						out.WriteString("   ")
						i += 3
						break
					}
					if src[i] == '\n' {
						out.WriteByte('\n')
					} else {
						out.WriteByte(' ')
					}
					i++
				}
				continue
			}
			out.WriteByte(' ')
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					out.WriteByte(' ')
					if src[i+1] == '\n' {
						out.WriteByte('\n')
					} else {
						out.WriteByte(' ')
					}
					i += 2
					continue
				}
				if src[i] == quote {
					out.WriteByte(' ')
					i++
					break
				}
				if src[i] == '\n' {
					out.WriteByte('\n')
					i++
					break
				}
				out.WriteByte(' ')
				i++
			}
			continue
		}
		out.WriteByte(c)
		i++
	}
	return out.String()
}

func repoConCheckPythonFileOracles(t *testing.T, root, path string) []string {
	t.Helper()
	source := repoConStripPythonStringsAndComments(infratest.ReadText(t, path))
	lines := repoConSplitLines(source)
	rel, _ := filepath.Rel(root, path)
	relSlash := filepath.ToSlash(rel)

	var missing []string
	for i := 0; i < len(lines); i++ {
		m := repoConPyTestDefRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		fnName := m[1]
		var body strings.Builder
		body.WriteString(lines[i])
		body.WriteByte('\n')
		for j := i + 1; j < len(lines); j++ {
			line := lines[j]
			if strings.TrimSpace(line) == "" {
				continue
			}
			if line[0] != ' ' && line[0] != '\t' && line[0] != ')' {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		text := body.String()
		if !repoConPyAssertStmtRe.MatchString(text) &&
			!repoConPyPytestOracleRe.MatchString(text) &&
			!repoConPyOracleCallRe.MatchString(text) {
			missing = append(missing, relSlash+"::"+fnName)
		}
	}
	return missing
}

func TestEveryTestFunctionHasAnOracle(t *testing.T) {
	t.Parallel()
	root := infratest.RepoRoot(t)
	goByDir := map[string][]string{}
	goFileCount := 0
	for _, sub := range []string{"internal", "provision", "tools"} {
		base := filepath.Join(root, sub)
		if !repoConIsDir(base) {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), "_test.go") {
				dir := filepath.Dir(path)
				goByDir[dir] = append(goByDir[dir], path)
				goFileCount++
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	if goFileCount == 0 {
		t.Fatalf("expected Go test files to be found")
	}

	var missing []string
	for _, dir := range repoConMapKeysSorted(goByDir) {
		files := goByDir[dir]
		slices.Sort(files)
		missing = append(missing, repoConCheckGoDirOracles(t, root, dir, files)...)
	}

	// Also enforce the oracle invariant across every test_*.py file in tools/pytest/tests.
	testsRoot := filepath.Join(root, "tools", "pytest", "tests")
	if !repoConIsDir(testsRoot) {
		t.Fatalf("expected tools/pytest/tests directory to exist")
	}
	var pyFiles []string
	err := filepath.WalkDir(testsRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), "test_") && strings.HasSuffix(d.Name(), ".py") {
			pyFiles = append(pyFiles, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk tools/pytest/tests/: %v", err)
	}
	if len(pyFiles) == 0 {
		t.Fatalf("expected Python test files under tools/pytest/tests/")
	}
	slices.Sort(pyFiles)
	for _, pyFile := range pyFiles {
		missing = append(missing, repoConCheckPythonFileOracles(t, root, pyFile)...)
	}

	if len(missing) != 0 {
		t.Fatalf("Test functions without oracles: %v", missing)
	}
}

func TestHeavyCommandFixtureIsolatesUVProjectEnvironment(t *testing.T) {
	// Does not call t.Parallel because subtests mutate process environment via t.Setenv.
	bash := infratest.RequireBash(t)
	for _, tc := range []struct {
		name     string
		explicit bool
	}{
		{name: "False", explicit: false},
		{name: "True", explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			ambient := filepath.Join(tmpDir, "coordinator environment")
			isolated := filepath.Join(tmpDir, "fixture environment")
			t.Setenv("UV_PROJECT_ENVIRONMENT", ambient)

			var env map[string]string
			if tc.explicit {
				env = map[string]string{"UV_PROJECT_ENVIRONMENT": isolated}
			}
			res := infratest.RunCmd(
				t,
				infratest.CmdOptions{Dir: tmpDir, Env: env},
				bash, "-c", `printf "%s" "${UV_PROJECT_ENVIRONMENT-}"`,
			)
			want := ""
			if tc.explicit {
				want = isolated
			}
			if strings.TrimSpace(res.Stdout) != want {
				t.Fatalf("UV_PROJECT_ENVIRONMENT = %q, want %q", strings.TrimSpace(res.Stdout), want)
			}
		})
	}
}

func TestHeavyCommandFixtureTrustsTheCheckoutAnotherUserOwns(t *testing.T) {
	t.Parallel()
	// Under act a job's root runs the tests over the user's checkout, which git refuses unless
	// trusted; GIT_TEST_ASSUME_DIFFERENT_OWNER makes this checkout seem another user's.
	res := infratest.TryCmd(
		t,
		infratest.CmdOptions{
			Dir: t.TempDir(),
			Env: map[string]string{"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1"},
		},
		"git", "-C", infratest.RepoRoot(t), "rev-parse", "HEAD",
	)
	if res.ExitCode != 0 {
		t.Fatalf("git rev-parse HEAD failed under different owner (exit %d): %s", res.ExitCode, res.Stderr)
	}
}

func TestHeavyCommandFixtureTrustsWhatItsCommandsReachWithoutTheirOwnConfiguration(t *testing.T) {
	t.Parallel()
	// The engine drops a command's own Git configuration (git rev-parse --local-env-vars names
	// GIT_CONFIG_COUNT) and keeps the global; Flutter's tool runs Git in its SDK, a checkout
	// that under act another user owns too.
	flutterExe := infratest.RequireExecutable(t, "flutter", "Flutter is not installed")
	resolved, err := filepath.EvalSymlinks(flutterExe)
	if err != nil {
		t.Fatalf("resolve flutter symlink %s: %v", flutterExe, err)
	}
	sdk := filepath.Dir(filepath.Dir(resolved))
	tmpDir := t.TempDir()
	for _, repo := range []string{infratest.RepoRoot(t), sdk} {
		res := infratest.TryCmd(
			t,
			infratest.CmdOptions{
				Dir: tmpDir,
				Env: map[string]string{
					"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
					"GIT_CONFIG_COUNT":                "0",
				},
			},
			"git", "-C", repo, "rev-parse", "HEAD",
		)
		if res.ExitCode != 0 {
			t.Fatalf("git rev-parse HEAD failed in %s (exit %d): %s", repo, res.ExitCode, res.Stderr)
		}
	}
}

func TestContractConfinementCallersAndHelpExposeNoCPULimit(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"provision/internal/cli/cli.go", "install.sh"} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			text := infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(rel)))
			if strings.Contains(text, "--cpu") {
				t.Fatalf("%s must not expose --cpu", rel)
			}
		})
	}
}

func TestContractConfinementKeepsNoCPUAccounting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		relative string
		counters []string
	}{
		{relative: "provision/internal/cli/confine_linux.go", counters: []string{"Getrusage"}},
		{relative: "provision/internal/cli/confine_other.go", counters: []string{"UserTime", "SystemTime"}},
	}
	for _, tc := range cases {
		t.Run(tc.relative, func(t *testing.T) {
			t.Parallel()
			source := infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(tc.relative)))
			var found []string
			for _, counter := range tc.counters {
				if strings.Contains(source, counter) {
					found = append(found, counter)
				}
			}
			if len(found) != 0 {
				t.Fatalf("%s contains forbidden CPU accounting symbols: %v", tc.relative, found)
			}
		})
	}
}

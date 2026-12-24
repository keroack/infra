package project_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const (
	scafCanonicalInfraURL = "https://github.com/keroack/infra.git"
	scafInfraSubmodule    = "third_party/keroack/infra"
)

var (
	scafPythonStarters = []string{"python-workspace", "python-library", "python-service"}
	scafAppStarters    = []string{"dart-tui", "flutter-app"}

	scafFragments = map[string][]string{
		"python-workspace": {"python"},
		"python-library":   {"python", "python-package"},
		"python-service":   {"python", "python-package"},
		"dart-tui":         {"dart"},
		"flutter-app":      {"flutter"},
		"go-module":        {"go"},
		"rust-workspace":   {"rust"},
		"cmake-project":    {"cmake"},
	}

	scafSpokenPlatforms = map[string]string{
		"dart-tui":    "Linux, macOS and Windows",
		"flutter-app": "Android, iOS, Linux, macOS, Web and Windows",
	}

	scafCanonicalOutputs = []string{
		".claude/settings.json",
		".codex/config.toml",
		".grok/config.toml",
		".worktreeinclude",
	}

	scafMCPFiles = []string{".mcp.json", ".agents/mcp.json", ".agents/plugins/dart-mcp/mcp_config.json"}

	scafUniversalRuleNames = []string{"bash", "powershell", "python", "python-uv"}
	scafDartRuleNames      = []string{"dart", "dart-pub"}
	scafFlutterRuleNames   = []string{"flutter", "flutter-hot-reload", "flutter-pub"}

	scafUniversalSkillNames = []string{
		"draft-goal",
		"grill-me",
		"grilling",
	}
	scafBufSkillNames        = []string{"protobuf"}
	scafCloudflareSkillNames = []string{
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
	scafDockerSkillNames = []string{
		"docker-build-strategies",
		"docker-compose-patterns",
		"docker-destructive-guardrails",
		"docker-docs",
		"docker-project-foundations",
	}
	scafPlaywrightSkillNames    = []string{"playwright-cli"}
	scafStripeSkillNames        = []string{"stripe-best-practices", "stripe-docs"}
	scafTailscaleSkillNames     = []string{"tailscale"}
	scafTerraformSkillNames     = []string{"refactor-module", "terraform-style-guide", "terraform-test"}
	scafWebSkillNames           = []string{"a11y-debugging", "chrome-devtools", "debug-optimize-lcp", "memory-leak-debugging", "modern-web-guidance", "troubleshooting"}
	scafPythonServiceSkillNames = []string{"fastapi-router-py", "pydantic-models-py"}
	scafDartSkillNames          = []string{
		"dart-add-unit-test",
		"dart-build-cli-app",
		"dart-collect-coverage",
		"dart-fix-runtime-errors",
		"dart-generate-test-mocks",
		"dart-migrate-to-checks-package",
		"dart-resolve-package-conflicts",
		"dart-run-static-analysis",
		"dart-setup-ffi-assets",
		"dart-use-doc-examples",
		"dart-use-ffigen",
		"dart-use-path-package",
		"dart-use-pattern-matching",
		"dart-use-primary-constructors",
		"dart-write-documentation",
	}
	scafFlutterSkillNames = []string{
		"android-cli",
		"flutter-add-integration-test",
		"flutter-add-widget-preview",
		"flutter-add-widget-test",
		"flutter-apply-architecture-best-practices",
		"flutter-build-responsive-layout",
		"flutter-fix-layout-issues",
		"flutter-implement-json-serialization",
		"flutter-setup-declarative-routing",
		"flutter-setup-localization",
		"flutter-use-http-package",
	}

	scafUpperTokenRe = regexp.MustCompile(`__[A-Z_]+__`)
	scafHeadingRe    = regexp.MustCompile(`(?m)^## (.+)$`)
)

func scafAllRuleNames() []string {
	return slices.Concat(scafUniversalRuleNames, scafDartRuleNames, scafFlutterRuleNames)
}

func scafAllSkillNames() []string {
	return slices.Concat(
		scafUniversalSkillNames,
		scafBufSkillNames,
		scafCloudflareSkillNames,
		scafDockerSkillNames,
		scafPlaywrightSkillNames,
		scafStripeSkillNames,
		scafTailscaleSkillNames,
		scafTerraformSkillNames,
		scafWebSkillNames,
		scafPythonServiceSkillNames,
		scafDartSkillNames,
		scafFlutterSkillNames,
	)
}

func scafStarterRuleNames(starter string) []string {
	names := slices.Clone(scafUniversalRuleNames)
	if slices.Contains(scafAppStarters, starter) {
		names = append(names, scafDartRuleNames...)
	}
	if starter == "flutter-app" {
		names = append(names, scafFlutterRuleNames...)
	}
	return names
}

func scafStarterSkillNames(starter string) []string {
	names := slices.Clone(scafUniversalSkillNames)
	if starter == "python-service" {
		names = append(names, scafPythonServiceSkillNames...)
	}
	if slices.Contains(scafAppStarters, starter) {
		names = append(names, scafDartSkillNames...)
	}
	if starter == "flutter-app" {
		names = append(names, scafFlutterSkillNames...)
		names = append(names, scafWebSkillNames...)
	}
	return names
}

var scafSkillRelPaths = sync.OnceValue(func() map[string]string {
	out := map[string]string{}
	matches, _ := filepath.Glob(filepath.Join("..", "..", "..", "scaffold", "skills", "*", "*", "SKILL.md"))
	for _, m := range matches {
		skillDir := filepath.Dir(m)
		category := filepath.Base(filepath.Dir(skillDir))
		name := filepath.Base(skillDir)
		out[name] = category + "/" + name
	}
	return out
})

func scafSkillLinks(names []string) map[string]string {
	relPaths := scafSkillRelPaths()
	out := map[string]string{}
	for _, provider := range []string{"claude", "agents"} {
		for _, name := range names {
			rel := relPaths[name]
			if rel == "" {
				rel = name
			}
			out[fmt.Sprintf(".%s/skills/%s", provider, name)] = fmt.Sprintf("../../%s/scaffold/skills/%s", scafInfraSubmodule, rel)
		}
	}
	return out
}

func scafRuleLinks(names []string) map[string]string {
	out := map[string]string{}
	for _, provider := range []string{"agents", "claude", "qwen"} {
		for _, name := range names {
			out[fmt.Sprintf(".%s/rules/%s.md", provider, name)] = fmt.Sprintf("../../%s/.%s/rules/%s.md", scafInfraSubmodule, provider, name)
		}
	}
	return out
}

func scafManagedLinks(starter string) map[string]string {
	out := map[string]string{".claude/CLAUDE.md": "../AGENTS.md"}
	maps.Copy(out, scafRuleLinks(scafStarterRuleNames(starter)))
	maps.Copy(out, scafSkillLinks(scafStarterSkillNames(starter)))
	return out
}

func scafDescopedLinks(starter string) map[string]string {
	claimedSkills := scafStarterSkillNames(starter)
	claimedRules := scafStarterRuleNames(starter)
	var unSkills, unRules []string
	for _, name := range scafAllSkillNames() {
		if !slices.Contains(claimedSkills, name) {
			unSkills = append(unSkills, name)
		}
	}
	for _, name := range scafAllRuleNames() {
		if !slices.Contains(claimedRules, name) {
			unRules = append(unRules, name)
		}
	}
	out := scafSkillLinks(unSkills)
	maps.Copy(out, scafRuleLinks(unRules))
	return out
}

func scafClone(t *testing.T, parent, source, destination string) {
	t.Helper()
	dst := destination
	if !filepath.IsAbs(dst) {
		dst = filepath.Join(parent, dst)
	}
	infratest.Git(t, parent, "clone", "-q", "--no-local", infratest.PosixPath(source), infratest.PosixPath(dst))
}

func scafTitleFor(projectName string) string {
	parts := strings.Split(projectName, "-")
	for i, seg := range parts {
		if len(seg) > 0 {
			parts[i] = strings.ToUpper(seg[:1]) + seg[1:]
		}
	}
	return strings.Join(parts, " ")
}

func scafPackageFor(projectName string) string {
	return strings.ReplaceAll(projectName, "-", "_")
}

func scafIndexedSymlinks(t *testing.T, project string) map[string]string {
	t.Helper()
	links := map[string]string{}
	out := infratest.Git(t, project, "ls-files", "--stage").Stdout
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		meta, rel, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			continue
		}
		if fields[0] == "120000" {
			if fields[2] != "0" {
				t.Fatalf("symlink %s has non-zero stage %s", rel, fields[2])
			}
			links[rel] = fields[1]
		}
	}
	return links
}

func scafLaneClone(t *testing.T, fleet *infratest.GeneratedFleet, tmpDir, starter string) string {
	t.Helper()
	project := filepath.Join(tmpDir, strings.ReplaceAll(starter, "-", " "))
	source := fleet.Project(t, starter)
	scafClone(t, tmpDir, source, project)
	infratest.Git(t, project,
		"-c", "submodule.keroack/infra.url="+infratest.PosixPath(filepath.Join(source, "third_party", "keroack", "infra")),
		"submodule", "update", "--init", "--", "third_party/keroack/infra",
	)
	return project
}

func scafRunLightLanes(t *testing.T, project string, env map[string]string) {
	t.Helper()
	lanes, planned := infratest.PlannedLanes(t, project, env, infratest.LaneOptions{Act: true})
	var light []string
	for _, lane := range lanes {
		if lane["platform"] == nil && lane["mode"] == "light" {
			if id, ok := lane["id"].(string); ok {
				light = append(light, id)
			}
		}
	}
	if len(light) == 0 {
		t.Fatalf("no light lanes planned:\n%s%s", planned.Stdout, planned.Stderr)
	}
	for _, laneID := range light {
		res := infratest.RunLaneAction(t, project, env, laneID, infratest.LaneOptions{Act: true})
		if res.ExitCode != 0 {
			t.Fatalf("lane %s failed (exit %d):\n%s%s", laneID, res.ExitCode, res.Stdout, res.Stderr)
		}
	}
}

func scafRunLane(t *testing.T, project, lane string) {
	t.Helper()
	res := infratest.RunLaneAction(t, project, map[string]string{}, lane, infratest.LaneOptions{Act: true})
	if res.ExitCode != 0 {
		t.Fatalf("lane %s failed (exit %d):\n%s%s", lane, res.ExitCode, res.Stdout, res.Stderr)
	}
}

func scafLaneVersion(t *testing.T, project string) string {
	t.Helper()
	commit := strings.TrimSpace(infratest.Git(t, project, "rev-parse", "--short", "HEAD").Stdout)
	dirty := ""
	if strings.TrimSpace(infratest.Git(t, project, "status", "--porcelain").Stdout) != "" {
		dirty = ".dirty"
	}
	return "0.1.0+" + commit + dirty
}

func scafAnswersUnixSocket(server string) bool {
	conn, err := net.DialTimeout("unix", server, 2*time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func scafSccacheServer(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sccache-")
	if err != nil {
		t.Fatalf("mktemp sccache: %v", err)
	}
	server := filepath.Join(dir, "server")
	t.Cleanup(func() {
		defer func() { _ = os.RemoveAll(dir) }()
		if _, err := os.Stat(server); err == nil {
			env := map[string]string{"SCCACHE_SERVER_UDS": server}
			infratest.RunCmd(t, infratest.CmdOptions{Dir: dir, Env: env}, "sccache", "--stop-server")
			deadline := time.Now().Add(10 * time.Second)
			for scafAnswersUnixSocket(server) && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
			}
			if scafAnswersUnixSocket(server) {
				t.Errorf("the test's sccache server outlived it")
			}
		}
	})
	return server
}

func scafReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func scafExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func scafLexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

func scafCompilePythonVerboseRegexp(t *testing.T, pattern string) *regexp.Regexp {
	t.Helper()
	if strings.HasPrefix(pattern, "(?x)") {
		src := pattern[len("(?x)"):]
		var b strings.Builder
		escaped := false
		inClass := false
		inComment := false
		for i := 0; i < len(src); i++ {
			c := src[i]
			if inComment {
				if c == '\n' {
					inComment = false
				}
				continue
			}
			if escaped {
				b.WriteByte(c)
				escaped = false
				continue
			}
			if c == '\\' {
				b.WriteByte(c)
				escaped = true
				continue
			}
			if inClass {
				if c == ']' {
					inClass = false
				}
				b.WriteByte(c)
				continue
			}
			switch c {
			case '[':
				inClass = true
				b.WriteByte(c)
			case '#':
				inComment = true
			case ' ', '\t', '\n', '\r', '\f', '\v':
				// Ignored under Python (?x) verbose mode outside character classes.
			default:
				b.WriteByte(c)
			}
		}
		pattern = b.String()
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("compile regex %q: %v", pattern, err)
	}
	return re
}

func scafIdentifyTagsFromFilename(name string) []string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".patch", ".diff":
		return []string{"diff", "text"}
	default:
		return nil
	}
}

func scafRequireTools(t *testing.T, reason string, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(reason)
		}
	}
}

func TestHeavyEachStarterHasOwnedPortableConfiguration(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	templateRoot := infratest.RepoPath(t, "scaffold", "templates")

	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			project := fleet.Project(t, starter)
			projectName := "sample-" + starter
			pyproject := infratest.ReadText(t, filepath.Join(project, "pyproject.toml"))
			agents := infratest.ReadText(t, filepath.Join(project, "AGENTS.md"))

			parts := []string{
				infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "agents", "base.md")),
				"## Validation",
			}
			for _, fragment := range scafFragments[starter] {
				text := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "agents", fragment+".md"))
				text = strings.ReplaceAll(text, "{platforms}", scafSpokenPlatforms[starter])
				parts = append(parts, text)
			}
			parts = append(parts, infratest.ReadText(t, filepath.Join(project, ".keroack", "agents.md")))
			for i := range parts {
				parts[i] = strings.TrimRight(parts[i], "\n")
			}

			header, rendered, ok := strings.Cut(agents, "\n\n")
			if !ok || !strings.HasPrefix(header, "<!-- ") || !strings.Contains(header, ".keroack/agents.md") {
				t.Fatalf("unexpected AGENTS.md header: %q", header)
			}
			wantAgents := strings.Join(parts, "\n\n") + "\n"
			if rendered != wantAgents {
				t.Fatalf("AGENTS.md mismatch for %s", starter)
			}

			markerMap := infratest.ReadTOMLMap(t, filepath.Join(project, ".keroack", "project.toml"))
			wantProject := map[string]any{
				"schema": int64(1),
				"id":     projectName,
				"name":   projectName,
			}
			if starter == "dart-tui" {
				wantProject["modes"] = []any{"heavy"}
			}
			if !reflect.DeepEqual(markerMap["project"], wantProject) {
				t.Fatalf("project.toml [project] = %#v, want %#v", markerMap["project"], wantProject)
			}
			if !strings.Contains(pyproject, `requires-python = ">=3.14"`) {
				t.Fatalf("pyproject.toml missing requires-python >=3.14")
			}

			for _, rel := range scafCanonicalOutputs {
				layer := filepath.Join(templateRoot, "base")
				if slices.Contains(scafAppStarters, starter) && (rel == ".codex/config.toml" || rel == ".grok/config.toml") {
					layer = filepath.Join(templateRoot, "toolchain", "dart")
				}
				got := scafReadBytes(t, filepath.Join(project, filepath.FromSlash(rel)))
				want := scafReadBytes(t, filepath.Join(layer, filepath.FromSlash(rel)))
				if !bytes.Equal(got, want) {
					t.Fatalf("%s drifted from %s", rel, layer)
				}
			}
			if strings.Contains(agents, ".agents/guidance/") || strings.Contains(agents, "delegation server") {
				t.Fatalf("AGENTS.md mentions retired guidance/delegation server")
			}
			if scafLexists(filepath.Join(project, ".agents", "guidance")) {
				t.Fatalf(".agents/guidance should not exist")
			}

			retired := []string{".agents/roles"}
			for _, provider := range []string{"agents", "claude", "codex", "grok", "qwen"} {
				retired = append(retired, fmt.Sprintf(".%s/agents", provider))
			}
			for _, rel := range retired {
				if scafLexists(filepath.Join(project, filepath.FromSlash(rel))) {
					t.Fatalf("retired path %s should not exist", rel)
				}
			}

			for _, rel := range []string{".agents/hooks/run.sh", ".codex/hooks.json", ".agents/hooks.json"} {
				carried := filepath.Join(project, filepath.FromSlash(rel))
				info, err := os.Stat(carried)
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("expected regular file %s, err=%v", rel, err)
				}
				if !bytes.Equal(scafReadBytes(t, carried), scafReadBytes(t, filepath.Join(templateRoot, "base", filepath.FromSlash(rel)))) {
					t.Fatalf("%s drifted from base template", rel)
				}
			}
			if scafLexists(filepath.Join(project, ".codex", "rules")) {
				t.Fatalf(".codex/rules should not exist")
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(filepath.Join(project, ".agents", "hooks", "run.sh"))
				if err != nil || info.Mode().Perm()&0o111 == 0 {
					t.Fatalf(".agents/hooks/run.sh is not executable: %v", err)
				}
			}
			if scafLexists(filepath.Join(project, ".agents", "skills", "risk-based-testing")) {
				t.Fatalf("retired skill risk-based-testing should not exist")
			}

			uvLockPath := filepath.Join(project, "uv.lock")
			if info, err := os.Stat(uvLockPath); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("uv.lock missing: %v", err)
			}
			var lockDoc struct {
				Packages []struct {
					Name string `toml:"name"`
				} `toml:"package"`
			}
			lockDoc = infratest.ReadTOML[struct {
				Packages []struct {
					Name string `toml:"name"`
				} `toml:"package"`
			}](t, uvLockPath)
			lockedPackages := map[string]bool{}
			for _, pkg := range lockDoc.Packages {
				lockedPackages[pkg.Name] = true
			}

			switch {
			case slices.Contains(scafPythonStarters, starter):
				for _, pkg := range []string{"mypy", "pytest", "pytest-xdist", "ruff"} {
					if !lockedPackages[pkg] {
						t.Fatalf("%s uv.lock missing %s", starter, pkg)
					}
				}
				if info, err := os.Stat(filepath.Join(project, "tests", "conftest.py")); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("tests/conftest.py missing")
				}
				if scafLexists(filepath.Join(project, "analysis_options.yaml")) {
					t.Fatalf("analysis_options.yaml should not exist for %s", starter)
				}
				pyDoc := infratest.ReadTOMLMap(t, filepath.Join(project, "pyproject.toml"))
				iniOptions := pyDoc["tool"].(map[string]any)["pytest"].(map[string]any)["ini_options"].(map[string]any)
				if !reflect.DeepEqual(iniOptions["norecursedirs"], []any{"third_party"}) {
					t.Fatalf("norecursedirs = %#v, want [third_party]", iniOptions["norecursedirs"])
				}
				if !reflect.DeepEqual(iniOptions["testpaths"], []any{"tests"}) {
					t.Fatalf("testpaths = %#v, want [tests]", iniOptions["testpaths"])
				}
			case starter == "go-module":
				if !lockedPackages["pre-commit"] {
					t.Fatalf("go-module uv.lock missing pre-commit")
				}
				wantMod := "module " + scafPackageFor(projectName) + "\n"
				if !strings.HasPrefix(infratest.ReadText(t, filepath.Join(project, "go.mod")), wantMod) {
					t.Fatalf("go.mod does not start with %q", wantMod)
				}
				if scafLexists(filepath.Join(project, "analysis_options.yaml")) || scafLexists(filepath.Join(project, "tests", "conftest.py")) {
					t.Fatalf("unexpected analysis_options.yaml or tests/conftest.py")
				}
			case starter == "rust-workspace":
				if !lockedPackages["pre-commit"] {
					t.Fatalf("rust-workspace uv.lock missing pre-commit")
				}
				crateName := scafPackageFor(projectName)
				crateToml := infratest.ReadTOMLMap(t, filepath.Join(project, "crates", crateName, "Cargo.toml"))
				if crateToml["package"].(map[string]any)["name"] != crateName {
					t.Fatalf("crate Cargo.toml name mismatch: %#v", crateToml["package"])
				}
				if scafLexists(filepath.Join(project, "analysis_options.yaml")) || scafLexists(filepath.Join(project, "tests", "conftest.py")) {
					t.Fatalf("unexpected analysis_options.yaml or tests/conftest.py")
				}
			case starter == "cmake-project":
				if !lockedPackages["pre-commit"] {
					t.Fatalf("cmake-project uv.lock missing pre-commit")
				}
				cmake := infratest.ReadText(t, filepath.Join(project, "CMakeLists.txt"))
				target := scafPackageFor(projectName)
				wantProj := fmt.Sprintf("project(%s VERSION ${CMAKE_MATCH_1} LANGUAGES CXX)\n", target)
				if !strings.Contains(cmake, wantProj) {
					t.Fatalf("CMakeLists.txt missing %q", wantProj)
				}
				var presets struct {
					WorkflowPresets []struct {
						Name string `json:"name"`
					} `json:"workflowPresets"`
				}
				presets = infratest.ReadJSON[struct {
					WorkflowPresets []struct {
						Name string `json:"name"`
					} `json:"workflowPresets"`
				}](t, filepath.Join(project, "CMakePresets.json"))
				if len(presets.WorkflowPresets) != 1 || presets.WorkflowPresets[0].Name != "default" {
					t.Fatalf("workflowPresets = %+v, want [default]", presets.WorkflowPresets)
				}
				if scafLexists(filepath.Join(project, "analysis_options.yaml")) || scafLexists(filepath.Join(project, "tests", "conftest.py")) {
					t.Fatalf("unexpected analysis_options.yaml or tests/conftest.py")
				}
			default:
				if !lockedPackages["pre-commit"] {
					t.Fatalf("%s uv.lock missing pre-commit", starter)
				}
				analysisOptions := infratest.ReadYAML[map[string]any](t, filepath.Join(project, "analysis_options.yaml"))
				expectedLints := "package:flutter_lints/flutter.yaml"
				if starter == "dart-tui" {
					expectedLints = "package:lints/recommended.yaml"
				}
				excluded := []any{"third_party/**"}
				if starter == "flutter-app" {
					for _, dir := range []string{"build", "android", "ios", "web", "windows", "macos", "linux"} {
						excluded = append(excluded, dir+"/**")
					}
				}
				wantAnalysis := map[string]any{
					"include":   expectedLints,
					"formatter": map[string]any{"page_width": 100},
					"analyzer": map[string]any{
						"errors":  map[string]any{"no_default_cases": "error"},
						"exclude": excluded,
						"language": map[string]any{
							"strict-casts":     true,
							"strict-inference": true,
							"strict-raw-types": true,
						},
					},
					"linter": map[string]any{"rules": []any{"no_default_cases"}},
				}
				if !reflect.DeepEqual(analysisOptions, wantAnalysis) {
					t.Fatalf("analysis_options.yaml mismatch:\ngot:  %#v\nwant: %#v", analysisOptions, wantAnalysis)
				}
				if scafLexists(filepath.Join(project, "tests", "conftest.py")) {
					t.Fatalf("tests/conftest.py should not exist for %s", starter)
				}
			}

			preCommitPath := filepath.Join(project, ".pre-commit-config.yaml")
			if info, err := os.Stat(preCommitPath); err != nil || !info.Mode().IsRegular() {
				t.Fatalf(".pre-commit-config.yaml missing")
			}
			profileMap := map[string]string{
				"dart-tui":       "dart",
				"flutter-app":    "flutter",
				"go-module":      "go",
				"rust-workspace": "rust",
				"cmake-project":  "cmake",
			}
			profile, ok := profileMap[starter]
			if !ok {
				profile = "python"
			}

			if slices.Contains(scafAppStarters, starter) {
				if !bytes.Equal(
					scafReadBytes(t, filepath.Join(project, "dart_test.yaml")),
					scafReadBytes(t, filepath.Join(templateRoot, "toolchain", "dart", "dart_test.yaml")),
				) {
					t.Fatalf("dart_test.yaml drifted")
				}
				if scafLexists(filepath.Join(project, ".keroack", "test-lanes")) {
					t.Fatalf(".keroack/test-lanes should not exist")
				}
				if !bytes.Equal(
					scafReadBytes(t, filepath.Join(project, "test", "support", "billable.dart")),
					scafReadBytes(t, filepath.Join(templateRoot, "toolchain", profile, "test", "support", "billable.dart")),
				) {
					t.Fatalf("test/support/billable.dart drifted")
				}
			} else if scafLexists(filepath.Join(project, "test", "support", "billable.dart")) {
				t.Fatalf("test/support/billable.dart should not exist for %s", starter)
			}

			if got, want := infratest.ReadText(t, preCommitPath), infratest.ReadText(t, infratest.RenderedPreCommit(t, profile)); got != want {
				t.Fatalf(".pre-commit-config.yaml drifted from rendered %s pre-commit", profile)
			}
			if got, want := infratest.ReadText(t, filepath.Join(project, ".prettierrc.json")), infratest.ReadText(t, filepath.Join(templateRoot, "base", ".prettierrc.json")); got != want {
				t.Fatalf(".prettierrc.json drifted")
			}
			for _, name := range []string{".prettierignore", ".yamllint.yaml", ".github/zizmor.yml"} {
				if scafLexists(filepath.Join(project, filepath.FromSlash(name))) {
					t.Fatalf("%s should not exist in consumer", name)
				}
			}

			readme := infratest.ReadText(t, filepath.Join(project, "README.md"))
			title := projectName
			if slices.Contains(scafAppStarters, starter) {
				title = scafTitleFor(projectName)
			}
			if !strings.Contains(readme, "\n# "+title+"\n") {
				t.Fatalf("README.md missing title %q", title)
			}
			if m := scafUpperTokenRe.FindString(readme); m != "" {
				t.Fatalf("README.md contains unresolved token %q", m)
			}

			envrc := filepath.Join(project, ".envrc")
			if info, err := os.Stat(envrc); err != nil || !info.Mode().IsRegular() {
				t.Fatalf(".envrc missing")
			}
			if infratest.ReadText(t, envrc) != infratest.ReadText(t, filepath.Join(templateRoot, "base", ".envrc")) {
				t.Fatalf(".envrc drifted from base template")
			}
			if got := infratest.ReadText(t, filepath.Join(project, "version.txt")); got != "v0.1.0\n" {
				t.Fatalf("version.txt = %q, want v0.1.0\\n", got)
			}
			if slices.Contains(scafAppStarters, starter) {
				if info, err := os.Stat(filepath.Join(project, "pubspec.lock")); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("pubspec.lock missing")
				}
				if scafLexists(filepath.Join(project, ".dart_tool")) || scafLexists(filepath.Join(project, "build")) {
					t.Fatalf(".dart_tool or build must not exist in scaffolded app")
				}
			}
		})
	}
}

func TestHeavyDartProjectRendersProfileSpecificNamesAndLocks(t *testing.T) {
	dart := infratest.SharedFleet(t).Project(t, "dart-tui")
	pubspec := infratest.ReadYAML[map[string]any](t, filepath.Join(dart, "pubspec.yaml"))
	if pubspec["name"] != "sample_dart_tui" {
		t.Fatalf("pubspec name = %#v, want sample_dart_tui", pubspec["name"])
	}
	if pubspec["description"] != "Sample Dart Tui terminal application." {
		t.Fatalf("pubspec description = %#v", pubspec["description"])
	}
	if info, err := os.Stat(filepath.Join(dart, "bin", "sample_dart_tui.dart")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("bin/sample_dart_tui.dart missing")
	}
	if !strings.Contains(infratest.ReadText(t, filepath.Join(dart, "README.md")), "Sample Dart Tui") {
		t.Fatalf("README.md missing Sample Dart Tui")
	}
	smoke := infratest.ReadText(t, filepath.Join(dart, "docs", "terminal-smoke.md"))
	for _, snippet := range []string{
		"# Terminal lifecycle smoke protocol",
		"Record every row as `not run`",
		"[ConsoleInputModeProbe]::Read()",
		"stty -g",
	} {
		if !strings.Contains(smoke, snippet) {
			t.Fatalf("docs/terminal-smoke.md missing %q", snippet)
		}
	}
}

func TestHeavyFlutterProjectRendersProfileSpecificNamesAndLocks(t *testing.T) {
	flutter := infratest.SharedFleet(t).Project(t, "flutter-app")
	pubspec := infratest.ReadYAML[map[string]any](t, filepath.Join(flutter, "pubspec.yaml"))
	if pubspec["name"] != "sample_flutter_app" || pubspec["description"] != "Sample Flutter App application" {
		t.Fatalf("unexpected pubspec: %#v", pubspec)
	}
	android := infratest.ReadText(t, filepath.Join(flutter, "android", "app", "build.gradle.kts"))
	if !strings.Contains(android, `namespace = "xyz.keroack.sample_flutter_app"`) ||
		!strings.Contains(android, `applicationId = "xyz.keroack.sample_flutter_app"`) {
		t.Fatalf("android build.gradle.kts missing expected namespace/applicationId")
	}
	kotlin := filepath.Join(flutter, "android", "app", "src", "main", "kotlin", "xyz", "keroack", "sample_flutter_app", "MainActivity.kt")
	if info, err := os.Stat(kotlin); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("MainActivity.kt missing at %s", kotlin)
	}
	iosProject := infratest.ReadText(t, filepath.Join(flutter, "ios", "Runner.xcodeproj", "project.pbxproj"))
	if !strings.Contains(iosProject, "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.sampleFlutterApp;") ||
		!strings.Contains(iosProject, "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.sampleFlutterApp.RunnerTests;") {
		t.Fatalf("iOS project.pbxproj missing expected bundle identifiers")
	}
	macosInfo := infratest.ReadText(t, filepath.Join(flutter, "macos", "Runner", "Configs", "AppInfo.xcconfig"))
	if !strings.Contains(macosInfo, "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.sampleFlutterApp") {
		t.Fatalf("macOS AppInfo.xcconfig missing expected bundle identifier")
	}
	for _, platform := range []string{"linux", "windows"} {
		cmake := infratest.ReadText(t, filepath.Join(flutter, platform, "CMakeLists.txt"))
		if !strings.Contains(cmake, `set(BINARY_NAME "sample_flutter_app")`) {
			t.Fatalf("%s/CMakeLists.txt missing BINARY_NAME", platform)
		}
	}
	for _, generated := range []string{
		"linux/flutter/generated_plugin_registrant.cc",
		"linux/flutter/generated_plugin_registrant.h",
		"linux/flutter/generated_plugins.cmake",
		"macos/Flutter/GeneratedPluginRegistrant.swift",
		"windows/flutter/generated_plugin_registrant.cc",
		"windows/flutter/generated_plugin_registrant.h",
		"windows/flutter/generated_plugins.cmake",
	} {
		if scafLexists(filepath.Join(flutter, filepath.FromSlash(generated))) {
			t.Fatalf("generated file %s should not exist", generated)
		}
		infratest.Git(t, flutter, "check-ignore", "--quiet", "--", generated)
	}
	webManifest := infratest.ReadJSONMap(t, filepath.Join(flutter, "web", "manifest.json"))
	if webManifest["name"] != "Sample Flutter App" ||
		webManifest["short_name"] != "Sample Flutter App" ||
		webManifest["description"] != "Sample Flutter App application" {
		t.Fatalf("unexpected web/manifest.json: %#v", webManifest)
	}
	webIndex := infratest.ReadText(t, filepath.Join(flutter, "web", "index.html"))
	if !strings.Contains(webIndex, `name="description" content="Sample Flutter App application"`) {
		t.Fatalf("web/index.html missing expected description")
	}
}

func TestHeavyAppIdentityDerivesReservedDependencyAndDigitNames(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	cases := []struct {
		projectName     string
		expectedPackage string
	}{
		{"class", "project_class"},
		{"7-console", "project_7_console"},
		{"dart-tui", "project_dart_tui"},
	}
	for _, tc := range cases {
		t.Run(tc.projectName, func(t *testing.T) {
			project := filepath.Join(t.TempDir(), tc.projectName)
			infratest.IsolatedCreate(t, fleet.Source(t), project, "dart-tui", infratest.IsolatedCreateOptions{
				Name: tc.projectName,
			})
			pubspec := infratest.ReadYAML[map[string]any](t, filepath.Join(project, "pubspec.yaml"))
			if pubspec["name"] != tc.expectedPackage {
				t.Fatalf("pubspec name = %#v, want %q", pubspec["name"], tc.expectedPackage)
			}
			if !strings.Contains(infratest.ReadText(t, filepath.Join(project, "README.md")), scafTitleFor(tc.projectName)) {
				t.Fatalf("README.md missing title %q", scafTitleFor(tc.projectName))
			}
			if info, err := os.Stat(filepath.Join(project, "bin", tc.expectedPackage+".dart")); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("bin/%s.dart missing", tc.expectedPackage)
			}
		})
	}
}

func TestHeavyATestsSccacheServerStopsWithIt(t *testing.T) {
	scafRequireTools(t, "sccache is not installed", "sccache")
	server := scafSccacheServer(t)
	infratest.RunCmd(t, infratest.CmdOptions{
		Dir: filepath.Dir(server),
		Env: map[string]string{"SCCACHE_SERVER_UDS": server},
	}, "sccache", "--start-server")
	if !scafAnswersUnixSocket(server) {
		t.Fatalf("sccache server at %s did not answer", server)
	}
}

func TestHeavyGoModulePassesItsChecksAndRunsFromItsFirstCommit(t *testing.T) {
	scafRequireTools(t, "Go and golangci-lint, the Go lane's tools, are not installed", "go", "golangci-lint")
	tmpDir := t.TempDir()
	project := scafLaneClone(t, infratest.SharedFleet(t), tmpDir, "go-module")
	scafRunLightLanes(t, project, map[string]string{})
	pkg := scafPackageFor("sample-go-module")
	greeting := infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "go", "run", "./cmd/"+pkg).Stdout
	if greeting != "Hello from Sample Go Module.\n" {
		t.Fatalf("greeting = %q, want Hello from Sample Go Module.\\n", greeting)
	}
	binary := filepath.Join(tmpDir, "go binary")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "go", "build", "-o", binary, "./cmd/"+pkg)
	commit := strings.TrimSpace(infratest.Git(t, project, "rev-parse", "HEAD").Stdout)
	if len(commit) > 12 {
		commit = commit[:12]
	}
	dirty := ""
	if strings.TrimSpace(infratest.Git(t, project, "status", "--porcelain").Stdout) != "" {
		dirty = ".dirty"
	}
	version := infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, binary, "--version").Stdout
	want := fmt.Sprintf("0.1.0+%s%s\n", commit, dirty)
	if version != want {
		t.Fatalf("binary --version = %q, want %q", version, want)
	}
}

func TestHeavyAGoLaneWaitsForAnotherGolangciLintRatherThanFailing(t *testing.T) {
	scafRequireTools(t, "Go and golangci-lint, the Go lane's tools, are not installed", "go", "golangci-lint")
	if runtime.GOOS == "windows" {
		t.Skip("flock is not supported on Windows")
	}
	flockBin, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("flock is not installed")
	}
	tmpDir := t.TempDir()
	project := scafLaneClone(t, infratest.SharedFleet(t), tmpDir, "go-module")
	packages := filepath.Join(project, "third_party", "keroack", "infra", "provision", "packages.sh")
	planRes := infratest.RunBash(t, infratest.CmdOptions{Dir: project}, packages, "project", "plan", "--root", infratest.PosixPath(project), "--execution", "host")
	var planDoc struct {
		Lanes []struct {
			ID       string   `json:"id"`
			Commands []string `json:"commands"`
		} `json:"lanes"`
	}
	if err := json.Unmarshal([]byte(planRes.Stdout), &planDoc); err != nil {
		t.Fatalf("decode plan: %v\n%s", err, planRes.Stdout)
	}
	var lintCmds []string
	for _, lane := range planDoc.Lanes {
		if lane.ID == "quality-go" {
			for _, command := range lane.Commands {
				if strings.HasPrefix(command, "golangci-lint ") {
					lintCmds = append(lintCmds, command)
				}
			}
		}
	}
	if len(lintCmds) != 1 {
		t.Fatalf("expected 1 golangci-lint command in quality-go, got %v", lintCmds)
	}

	temporary := filepath.Join(tmpDir, "temporary")
	if err := os.MkdirAll(temporary, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", temporary, err)
	}
	lockPath := filepath.Join(temporary, "golangci-lint.lock")
	readyPath := filepath.Join(temporary, "lock.ready")
	bash := infratest.RequireBash(t)
	holder := exec.Command(flockBin, "-x", lockPath, bash, "-c", `: > "$1"; sleep 10`, "bash", readyPath)
	if err := holder.Start(); err != nil {
		t.Fatalf("start flock holder: %v", err)
	}
	holderDone := make(chan error, 1)
	go func() { holderDone <- holder.Wait() }()
	t.Cleanup(func() {
		select {
		case <-holderDone:
		default:
			_ = holder.Process.Kill()
			<-holderDone
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for !scafExists(readyPath) {
		select {
		case waitErr := <-holderDone:
			t.Fatalf("flock holder exited before acquiring lock: %v", waitErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for flock holder to acquire lock")
		}
		time.Sleep(25 * time.Millisecond)
	}

	res := infratest.TryCmd(t, infratest.CmdOptions{
		Dir: project,
		Env: map[string]string{"TMPDIR": temporary},
	}, bash, "-c", lintCmds[0])
	if res.ExitCode != 0 {
		t.Fatalf("golangci-lint failed while waiting for lock (exit %d):\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

func TestHeavyRustWorkspacePassesItsChecksAndRunsFromItsFirstCommit(t *testing.T) {
	scafRequireTools(t, "Cargo is not installed", "cargo")
	tmpDir := t.TempDir()
	project := scafLaneClone(t, infratest.SharedFleet(t), tmpDir, "rust-workspace")
	caller := filepath.Join(tmpDir, "caller environment")
	t.Setenv("UV_PROJECT_ENVIRONMENT", caller)
	env := infratest.StripRawCompilers(infratest.OutsideTheRun(infratest.SliceToEnv(os.Environ())))
	delete(env, "UV_PROJECT_ENVIRONMENT")

	scafRunLightLanes(t, project, env)
	if scafLexists(caller) {
		t.Fatalf("the project's sync went into the caller's project environment")
	}
	greeting := infratest.RunCmd(t, infratest.CmdOptions{Dir: project, Env: env}, "cargo", "run", "-q", "--locked").Stdout
	if greeting != "Hello from Sample Rust Workspace.\n" {
		t.Fatalf("greeting = %q", greeting)
	}
	commit := strings.TrimSpace(infratest.Git(t, project, "rev-parse", "--short", "HEAD").Stdout)
	dirty := ""
	if strings.TrimSpace(infratest.Git(t, project, "status", "--porcelain", "--", "crates", "Cargo.toml", "Cargo.lock", "version.txt").Stdout) != "" {
		dirty = ".dirty"
	}
	version := infratest.RunCmd(t, infratest.CmdOptions{Dir: project, Env: env}, "cargo", "run", "-q", "--locked", "--", "--version").Stdout
	want := fmt.Sprintf("0.1.0+%s%s\n", commit, dirty)
	if version != want {
		t.Fatalf("version = %q, want %q", version, want)
	}
}

func TestHeavyCMakeProjectPassesItsChecksAndRunsFromItsFirstCommit(t *testing.T) {
	scafRequireTools(t, "CMake, Ninja and sccache, the CMake lane's launcher, are not installed", "cmake", "ninja", "sccache")
	sccacheSock := scafSccacheServer(t)
	tmpDir := t.TempDir()
	outer := filepath.Join(tmpDir, "outer uv environment")
	t.Setenv("UV_PROJECT_ENVIRONMENT", outer)
	project := scafLaneClone(t, infratest.SharedFleet(t), tmpDir, "cmake-project")

	env := infratest.StripRawCompilers(infratest.OutsideTheRun(infratest.SliceToEnv(os.Environ())))
	delete(env, "UV_PROJECT_ENVIRONMENT")
	env["SCCACHE_SERVER_UDS"] = sccacheSock
	scafRunLightLanes(t, project, env)
	if scafLexists(outer) {
		t.Fatalf("the project's sync went into outer uv environment")
	}

	pkg := scafPackageFor("sample-cmake-project")
	exe := filepath.Join(project, "build", pkg)
	if greeting := infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, exe).Stdout; greeting != fmt.Sprintf("Hello from %s.\n", pkg) {
		t.Fatalf("greeting = %q", greeting)
	}
	commit := strings.TrimSpace(infratest.Git(t, project, "rev-parse", "--short", "HEAD").Stdout)
	dirty := ""
	if strings.TrimSpace(infratest.Git(t, project, "status", "--porcelain").Stdout) != "" {
		dirty = ".dirty"
	}
	want := fmt.Sprintf("0.1.0+%s%s\n", commit, dirty)
	if got := infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, exe, "--version").Stdout; got != want {
		t.Fatalf("version = %q, want %q", got, want)
	}
}

func TestHeavyScaffoldedLibraryRunsPytestInCappedParallelMode(t *testing.T) {
	tmpDir := t.TempDir()
	project := scafLaneClone(t, infratest.SharedFleet(t), tmpDir, "python-library")
	capWorkers := "3"
	infratest.WriteText(t, filepath.Join(project, "tests", "test_parallel.py"), fmt.Sprintf(`import os


def test_runs_on_a_bounded_xdist_worker() -> None:
    assert os.environ["PYTEST_XDIST_WORKER"].startswith("gw")
    assert os.environ["PYTEST_XDIST_WORKER_COUNT"] == %q
`, capWorkers))
	res := infratest.RunCmd(t, infratest.CmdOptions{
		Dir: project,
		Env: map[string]string{"PYTEST_XDIST_AUTO_NUM_WORKERS": capWorkers},
	}, "uv", "run", "--locked", "pytest", "-q")
	if !strings.Contains(res.Stdout, "1 passed") {
		t.Fatalf("expected '1 passed' in pytest output:\n%s\n%s", res.Stdout, res.Stderr)
	}
}

func TestHeavyEachStarterStartsWithARepositoryMapTrueToItsTree(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			project := fleet.Project(t, starter)
			res := infratest.TryEngine(t, nil, project, "project", "map", "--root", project)
			if res.ExitCode != 0 {
				t.Fatalf("project map failed (exit %d):\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			agents := infratest.ReadText(t, filepath.Join(project, "AGENTS.md"))
			matches := scafHeadingRe.FindAllStringSubmatch(agents, -1)
			headings := make([]string, 0, len(matches))
			for _, m := range matches {
				headings = append(headings, m[1])
			}
			valIdx := slices.Index(headings, "Validation")
			if valIdx < 0 || valIdx+1 >= len(headings) || headings[valIdx+1] != "Repository map" {
				t.Fatalf("expected 'Repository map' immediately after 'Validation', got headings %v", headings)
			}
		})
	}
}

type scafDispatch struct {
	path        string
	text        string
	tools       []string
	setup       [][]string
	checkLane   string
	checkCmd    []string
	diagnostics []string
}

func scafDispatches() map[string]scafDispatch {
	pythonDispatch := scafDispatch{
		path: "tests/shade.py",
		text: `from enum import Enum


class Shade(Enum):
    LIGHT = 1
    DARK = 2


def describe(shade: Shade) -> str:
    match shade:
        case Shade.LIGHT:
            return "light"
    return "unknown"
`,
		tools:       []string{"uv"},
		checkCmd:    []string{"uv", "run", "--locked", "mypy"},
		diagnostics: []string{"[exhaustive-match]"},
	}
	dartText := `enum Shade { light, dark }

String describe(Shade shade) {
  switch (shade) {
    case Shade.light:
      return 'light';
    default:
      return 'dark';
  }
}
`
	return map[string]scafDispatch{
		"python-workspace": pythonDispatch,
		"python-library":   pythonDispatch,
		"python-service":   pythonDispatch,
		"dart-tui": {
			path:        "lib/src/shade.dart",
			text:        dartText,
			tools:       []string{"dart"},
			setup:       [][]string{{"dart", "pub", "get", "--enforce-lockfile", "--offline"}},
			checkCmd:    []string{"dart", "analyze"},
			diagnostics: []string{"no_default_cases"},
		},
		"flutter-app": {
			path:  "lib/src/shade.dart",
			text:  dartText,
			tools: []string{"flutter"},
			setup: [][]string{
				{"flutter", "pub", "get", "--enforce-lockfile", "--offline"},
				{"flutter", "gen-l10n"},
			},
			checkCmd:    []string{"flutter", "analyze", "--no-pub"},
			diagnostics: []string{"no_default_cases"},
		},
		"go-module": {
			path: "internal/greeting/shade.go",
			text: `package greeting

// Shade says how a greeting reads.
type Shade int

const (
	Light Shade = iota
	Dark
)

// Describe names the shade.
func Describe(shade Shade) string {
	switch shade {
	case Light:
		return "light"
	default:
		return "dark"
	}
}
`,
			tools:       []string{"go", "golangci-lint"},
			checkLane:   "quality-go",
			diagnostics: []string{"missing cases in expression switch: Dark"},
		},
		"rust-workspace": {
			path: "crates/sample_rust_workspace/src/shade.rs",
			text: `pub enum Shade {
    Light,
    Dim,
    Dark,
}

pub fn describe(shade: Shade) -> &'static str {
    match shade {
        Shade::Light => "light",
        _ => "dark",
    }
}

pub fn lit(shade: Shade) -> bool {
    match shade {
        Shade::Light | Shade::Dim => true,
        _ => false,
    }
}
`,
			tools:       []string{"cargo"},
			checkLane:   "quality-rust",
			diagnostics: []string{"wildcard_enum_match_arm", "match_wildcard_for_single_variants"},
		},
		"cmake-project": {
			path: "src/shade.cpp",
			text: `enum class Shade { light, dark };

int describe(Shade shade) {
  switch (shade) {
    case Shade::light:
      return 1;
    default:
      return 2;
  }
}
`,
			tools:       []string{"cmake", "ninja", "sccache"},
			checkLane:   "quality-cmake",
			diagnostics: []string{"handled in switch"},
		},
	}
}

func TestHeavyEachStarterRejectsADispatchThatMissesAVariant(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	dispatches := scafDispatches()
	sampleIncludes := map[string][2]string{
		"rust-workspace": {"crates/sample_rust_workspace/src/lib.rs", "\npub mod shade;\n"},
		"cmake-project":  {"CMakeLists.txt", "\ntarget_sources(greeting PRIVATE src/shade.cpp)\n"},
	}

	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			dispatch := dispatches[starter]
			var missing []string
			for _, tool := range dispatch.tools {
				if _, err := exec.LookPath(tool); err != nil {
					missing = append(missing, tool)
				}
			}
			if len(missing) > 0 {
				t.Skipf("%s not installed", strings.Join(missing, ", "))
			}

			sccacheSock := scafSccacheServer(t)
			project := scafLaneClone(t, fleet, t.TempDir(), starter)
			infratest.WriteText(t, filepath.Join(project, filepath.FromSlash(dispatch.path)), dispatch.text)
			if inc, ok := sampleIncludes[starter]; ok {
				p := filepath.Join(project, filepath.FromSlash(inc[0]))
				infratest.WriteText(t, p, infratest.ReadText(t, p)+inc[1])
			}

			env := infratest.StripRawCompilers(infratest.OutsideTheRun(infratest.SliceToEnv(os.Environ())))
			delete(env, "UV_PROJECT_ENVIRONMENT")
			env["SCCACHE_SERVER_UDS"] = sccacheSock

			for _, cmd := range dispatch.setup {
				infratest.RunCmd(t, infratest.CmdOptions{Dir: project, Env: env}, cmd[0], cmd[1:]...)
			}
			var res infratest.CmdResult
			if dispatch.checkLane != "" {
				res = infratest.RunLaneAction(t, project, env, dispatch.checkLane, infratest.LaneOptions{Act: true})
			} else {
				res = infratest.TryCmd(t, infratest.CmdOptions{Dir: project, Env: env}, dispatch.checkCmd[0], dispatch.checkCmd[1:]...)
			}
			combined := res.Stdout + res.Stderr
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for non-exhaustive dispatch in %s:\n%s", starter, combined)
			}
			for _, diag := range dispatch.diagnostics {
				if !strings.Contains(combined, diag) {
					t.Fatalf("%s: expected diagnostic %q in output:\n%s", starter, diag, combined)
				}
			}
		})
	}
}

func TestHeavyMCPAdaptersRegisterDartOnlyForApplications(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	dartServer := map[string]any{"command": "dart", "args": []any{"run", "dart_mcp_server@1.2.2"}}
	codexServer := maps.Clone(dartServer)
	codexServer["startup_timeout_sec"] = int64(60)
	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			project := fleet.Project(t, starter)
			isApp := slices.Contains(scafAppStarters, starter)
			wantServers, wantCodex := map[string]any{}, map[string]any{}
			if isApp {
				wantServers["dart-mcp-server"], wantCodex["dart-mcp-server"] = dartServer, codexServer
			}
			for _, rel := range scafMCPFiles {
				p := filepath.Join(project, filepath.FromSlash(rel))
				if isApp {
					got := infratest.ReadJSONMap(t, p)
					want := map[string]any{"mcpServers": wantServers}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("%s %s = %#v, want %#v", starter, rel, got, want)
					}
				} else if scafLexists(p) {
					t.Fatalf("%s %s should not exist", starter, rel)
				}
			}
			grok := infratest.ReadTOMLMap(t, filepath.Join(project, ".grok", "config.toml"))
			codex := infratest.ReadTOMLMap(t, filepath.Join(project, ".codex", "config.toml"))
			qwen := infratest.ReadJSONMap(t, filepath.Join(project, ".qwen", "settings.json"))

			gotGrok, _ := grok["mcp_servers"].(map[string]any)
			if gotGrok == nil {
				gotGrok = map[string]any{}
			}
			if !reflect.DeepEqual(gotGrok, wantServers) {
				t.Fatalf("%s .grok/config.toml mcp_servers = %#v, want %#v", starter, gotGrok, wantServers)
			}
			gotCodex, _ := codex["mcp_servers"].(map[string]any)
			if gotCodex == nil {
				gotCodex = map[string]any{}
			}
			if !reflect.DeepEqual(gotCodex, wantCodex) {
				t.Fatalf("%s .codex/config.toml mcp_servers = %#v, want %#v", starter, gotCodex, wantCodex)
			}
			if _, hasFeatures := codex["features"]; hasFeatures {
				t.Fatalf("%s .codex/config.toml must not contain features", starter)
			}
			gotQwen, _ := qwen["mcpServers"].(map[string]any)
			if gotQwen == nil {
				gotQwen = map[string]any{}
			}
			if !reflect.DeepEqual(gotQwen, wantServers) {
				t.Fatalf("%s .qwen/settings.json mcpServers = %#v, want %#v", starter, gotQwen, wantServers)
			}
		})
	}
}

func TestHeavyManagedSymlinksAreRecordedWithExpectedTargets(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			project := fleet.Project(t, starter)
			indexed := scafIndexedSymlinks(t, project)
			managed := scafManagedLinks(starter)
			if len(indexed) != len(managed) {
				t.Fatalf("%s: indexed symlink count=%d, managed=%d", starter, len(indexed), len(managed))
			}
			for link, target := range managed {
				if _, ok := indexed[link]; !ok {
					t.Fatalf("%s: missing indexed symlink %s", starter, link)
				}
				p := filepath.Join(project, filepath.FromSlash(link))
				info, err := os.Lstat(p)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("%s: %s is not a symlink (err=%v)", starter, link, err)
				}
				gotTarget, err := os.Readlink(p)
				if err != nil {
					t.Fatalf("readlink %s: %v", p, err)
				}
				if filepath.ToSlash(gotTarget) != target {
					t.Fatalf("%s: symlink %s -> %q, want %q", starter, link, gotTarget, target)
				}
			}
			for link := range scafDescopedLinks(starter) {
				p := filepath.Join(project, filepath.FromSlash(link))
				if scafLexists(p) {
					t.Fatalf("%s: descoped link %s exists", starter, link)
				}
				if stage := infratest.Git(t, project, "ls-files", "--stage", "--", link).Stdout; stage != "" {
					t.Fatalf("%s: descoped link %s still staged: %q", starter, link, stage)
				}
			}

			if starter != "python-workspace" {
				return
			}
			resolvedClaude, err := filepath.EvalSymlinks(filepath.Join(project, ".claude", "CLAUDE.md"))
			if err != nil || !scafExists(resolvedClaude) {
				t.Fatalf(".claude/CLAUDE.md failed to resolve: %v", err)
			}
			for link, target := range managed {
				p := filepath.Join(project, filepath.FromSlash(link))
				recorded := infratest.Git(t, project, "cat-file", "blob", indexed[link]).Stdout
				if recorded != target {
					t.Fatalf("blob for %s = %q, want %q", link, recorded, target)
				}
				if _, infraRel, ok := strings.Cut(target, scafInfraSubmodule+"/"); ok {
					if !scafExists(infratest.RepoPath(t, filepath.FromSlash(infraRel))) {
						t.Fatalf("infra source missing for %s (%s)", link, infraRel)
					}
					pinnedSource := filepath.Join(project, filepath.FromSlash(scafInfraSubmodule), filepath.FromSlash(infraRel))
					if !scafLexists(pinnedSource) {
						t.Fatalf("pinned source missing for %s (%s)", link, pinnedSource)
					}
					resolved, err := filepath.EvalSymlinks(p)
					if err != nil || !scafExists(resolved) {
						t.Fatalf("managed link %s failed to resolve: %v", link, err)
					}
				}
			}

			grokPath := filepath.Join(project, ".grok", "config.toml")
			if grokDoc := infratest.ReadTOMLMap(t, grokPath); len(grokDoc) != 0 {
				t.Fatalf(".grok/config.toml = %#v, want empty", grokDoc)
			}
			if scafLexists(filepath.Join(project, ".grok", "hooks")) {
				t.Fatalf(".grok/hooks should not exist")
			}
			grokText := infratest.ReadText(t, grokPath)
			if strings.Contains(grokText, ".agents/PLANS.md") || strings.Contains(grokText, ".agents/TASKS.md") {
				t.Fatalf(".grok/config.toml must not reference .agents/PLANS.md or .agents/TASKS.md")
			}
		})
	}
}

type scafPreCommitConfig struct {
	Repos []struct {
		Hooks []struct {
			ID           string   `yaml:"id"`
			Exclude      string   `yaml:"exclude"`
			ExcludeTypes []string `yaml:"exclude_types"`
		} `yaml:"hooks"`
	} `yaml:"repos"`
}

func TestHeavyTemplateWhitespaceExcludesCoverManagedLinks(t *testing.T) {
	managed := scafManagedLinks("flutter-app")
	for _, profile := range []string{"python", "dart", "flutter"} {
		cfg := infratest.ReadYAML[scafPreCommitConfig](t, infratest.RenderedPreCommit(t, profile))
		excludes := map[string]string{}
		for _, repo := range cfg.Repos {
			for _, hook := range repo.Hooks {
				excludes[hook.ID] = hook.Exclude
			}
		}
		for _, hookID := range []string{"end-of-file-fixer", "mixed-line-ending", "trailing-whitespace"} {
			re := scafCompilePythonVerboseRegexp(t, excludes[hookID])
			for link := range managed {
				if !re.MatchString(link) {
					t.Fatalf("profile=%s hook=%s exclude did not match managed link %q", profile, hookID, link)
				}
			}
		}
	}
}

func TestHeavyTemplateWhitespaceFixerLeavesPatchesAlone(t *testing.T) {
	for _, profile := range []string{"python", "dart", "flutter"} {
		cfg := infratest.ReadYAML[scafPreCommitConfig](t, infratest.RenderedPreCommit(t, profile))
		var skipped []string
		for _, repo := range cfg.Repos {
			for _, hook := range repo.Hooks {
				if hook.ID == "trailing-whitespace" {
					skipped = hook.ExcludeTypes
				}
			}
		}
		for _, name := range []string{"patches/0001-fix.patch", "upstream.diff"} {
			tags := scafIdentifyTagsFromFilename(name)
			matched := false
			for _, tag := range tags {
				if slices.Contains(skipped, tag) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("profile=%s name=%s tags=%v not excluded by %v", profile, name, tags, skipped)
			}
		}
	}
}

func TestHeavyAFreshCloneTakesItsInfraFromGitAlone(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	tmpDir := t.TempDir()
	project := filepath.Join(tmpDir, "missing-infra-bootstrap")
	scafClone(t, tmpDir, fleet.Project(t, "python-workspace"), project)
	if scafLexists(filepath.Join(project, "third_party", "submodules.sh")) {
		t.Fatalf("third_party/submodules.sh should not exist")
	}
	sourceURI := (&url.URL{Scheme: "file", Path: infratest.PosixPath(fleet.Source(t))}).String()
	infratest.Git(t, project, "config", "submodule.keroack/infra.url", sourceURI)
	infratest.Git(t, project, "submodule", "update", "--init", "--recursive")
	stageFields := strings.Fields(infratest.Git(t, project, "ls-files", "--stage", scafInfraSubmodule).Stdout)
	if len(stageFields) < 2 {
		t.Fatalf("unexpected gitlink stage output: %v", stageFields)
	}
	expected := stageFields[1]
	got := strings.TrimSpace(infratest.Git(t, filepath.Join(project, filepath.FromSlash(scafInfraSubmodule)), "rev-parse", "HEAD").Stdout)
	if got != expected {
		t.Fatalf("submodule HEAD = %q, want %q", got, expected)
	}
}

func TestHeavyDartTUITargetBuildsAnExecutableThatReportsTheLanesVersion(t *testing.T) {
	scafRequireTools(t, "Dart is not installed", "dart")
	project := scafLaneClone(t, infratest.SharedFleet(t), t.TempDir(), "dart-tui")
	expected := scafLaneVersion(t, project)
	scafRunLane(t, project, "verify-linux")
	pkg := scafPackageFor("sample-dart-tui")
	version := infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, filepath.Join(project, "build", pkg), "--version").Stdout
	if version != expected+"\n" {
		t.Fatalf("dart binary --version = %q, want %q", version, expected+"\n")
	}
}

func TestHeavyFlutterWebTargetBuildsTheLanesVersionIntoTheApp(t *testing.T) {
	scafRequireTools(t, "Flutter is not installed", "flutter")
	project := scafLaneClone(t, infratest.SharedFleet(t), t.TempDir(), "flutter-app")
	expected := scafLaneVersion(t, project)
	scafRunLane(t, project, "build-web")
	js := infratest.ReadText(t, filepath.Join(project, "build", "web", "main.dart.js"))
	if !strings.Contains(js, expected) {
		t.Fatalf("expected version %q in build/web/main.dart.js", expected)
	}
}

func scafReadZipMembers(t *testing.T, zipPath string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip %s: %v", zipPath, err)
	}
	defer func() { _ = zr.Close() }()
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		out[f.Name] = data
	}
	return out
}

func TestHeavyPythonPackageArtifactsBuildAndImport(t *testing.T) {
	for _, starter := range []string{"python-library", "python-service"} {
		t.Run(starter, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			project := filepath.Join(tmpDir, "parent with spaces", "sample-"+starter)
			infratest.IsolatedCreate(t, source, project, starter, infratest.IsolatedCreateOptions{})
			pkg := "sample_" + strings.ReplaceAll(starter, "-", "_")
			if info, err := os.Stat(filepath.Join(project, filepath.FromSlash(scafInfraSubmodule), "scaffold", "templates")); err != nil || !info.IsDir() {
				t.Fatalf("submodule scaffold/templates missing")
			}
			infratest.GitCommitAll(t, project, "scaffold")

			data := "consumer package data\n"
			infratest.WriteText(t, filepath.Join(project, "src", pkg, "data.txt"), data)
			for _, rel := range []string{
				".env",
				".secret/credentials.json",
				".venv/environment-marker",
				".claude/settings.local.json",
				"local-settings.json",
				"src/unrelated_package/__init__.py",
			} {
				infratest.WriteText(t, filepath.Join(project, filepath.FromSlash(rel)), "synthetic excluded fixture\n")
			}

			output := filepath.Join(project, "wheel output")
			infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "uv", "build", "--directory", project, "--sdist", "--out-dir", output)
			sdists, err := filepath.Glob(filepath.Join(output, "*.tar.gz"))
			if err != nil || len(sdists) == 0 {
				t.Fatalf("no sdist produced in %s (err=%v)", output, err)
			}
			sdist := sdists[0]
			sdistPrefix := strings.TrimSuffix(filepath.Base(sdist), ".tar.gz")

			extractedRoot := filepath.Join(tmpDir, "extracted sdist")
			f, err := os.Open(sdist)
			if err != nil {
				t.Fatalf("open sdist %s: %v", sdist, err)
			}
			gr, err := gzip.NewReader(f)
			if err != nil {
				_ = f.Close()
				t.Fatalf("gzip reader %s: %v", sdist, err)
			}
			tr := tar.NewReader(gr)
			gotMembers := map[string]bool{}
			for {
				hdr, err := tr.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("tar next: %v", err)
				}
				clean := filepath.ToSlash(filepath.Clean(hdr.Name))
				if strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
					t.Fatalf("unsafe tar entry %q", hdr.Name)
				}
				rel, ok := strings.CutPrefix(clean, sdistPrefix+"/")
				if !ok {
					t.Fatalf("unexpected tar entry %q outside %s/", hdr.Name, sdistPrefix)
				}
				gotMembers[rel] = true
				target := filepath.Join(extractedRoot, filepath.FromSlash(clean))
				switch hdr.Typeflag {
				case tar.TypeDir:
					if err := os.MkdirAll(target, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", target, err)
					}
				case tar.TypeReg:
					body, err := io.ReadAll(tr)
					if err != nil {
						t.Fatalf("read tar member %s: %v", hdr.Name, err)
					}
					infratest.WriteFile(t, target, body, 0o644)
				default:
					t.Fatalf("unexpected tar entry type %d for %s", hdr.Typeflag, hdr.Name)
				}
			}
			_ = gr.Close()
			_ = f.Close()

			wantMembers := map[string]bool{
				".gitignore":                    true,
				"LICENSE":                       true,
				"PKG-INFO":                      true,
				"README.md":                     true,
				"pyproject.toml":                true,
				"src/" + pkg + "/__init__.py":   true,
				"src/" + pkg + "/data.txt":      true,
				"tests/conftest.py":             true,
				"tests/keroack_pytest_modes.py": true,
				"version.py":                    true,
				"version.txt":                   true,
			}
			if !maps.Equal(gotMembers, wantMembers) {
				t.Fatalf("sdist members mismatch:\ngot:  %v\nwant: %v", gotMembers, wantMembers)
			}

			extracted := filepath.Join(extractedRoot, sdistPrefix)
			infratest.WriteText(t, filepath.Join(extracted, "tests", "test_modes.py"),
				"from pathlib import Path\n"+
					"import pytest\n"+
					"import keroack_pytest_modes as modes\n\n"+
					"def test_light():\n"+
					"    assert Path(modes.__file__).samefile(\"tests/keroack_pytest_modes.py\")\n\n"+
					"@pytest.mark.heavy\n"+
					"def test_heavy():\n"+
					"    pytest.fail(\"heavy sentinel must be deselected\")\n")

			testEnvDir := filepath.Join(tmpDir, "locked test environment")
			infratest.RunCmd(t, infratest.CmdOptions{
				Dir: tmpDir,
				Env: map[string]string{"UV_PROJECT_ENVIRONMENT": testEnvDir},
			}, "uv", "sync", "--locked", "--project", infratest.RepoPath(t, "tools", "pytest"))

			pythonExe := filepath.Join(testEnvDir, "bin", "python")
			if runtime.GOOS == "windows" {
				pythonExe = filepath.Join(testEnvDir, "Scripts", "python.exe")
			}
			selected := infratest.TryCmd(t, infratest.CmdOptions{
				Dir: extracted,
				Env: map[string]string{
					"PYTHONPATH":                     "",
					"PYTEST_ADDOPTS":                 "",
					"PYTEST_PLUGINS":                 "",
					"PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
				},
			}, pythonExe, "-I", "-m", "pytest", "-p", "xdist.plugin", "-n", "0", "-v", "--confcutdir", extracted)
			if selected.ExitCode != 0 {
				t.Fatalf("sdist pytest failed (exit %d):\n%s%s", selected.ExitCode, selected.Stdout, selected.Stderr)
			}
			if !strings.Contains(selected.Stdout, "test_modes.py::test_light PASSED") ||
				!strings.Contains(selected.Stdout, "1 passed, 1 deselected") {
				t.Fatalf("unexpected sdist pytest output:\n%s", selected.Stdout)
			}

			infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "uv", "build", "--directory", project, "--wheel", "--out-dir", output)
			wheels, err := filepath.Glob(filepath.Join(output, "*.whl"))
			if err != nil || len(wheels) == 0 {
				t.Fatalf("no wheel produced in %s", output)
			}
			wheel := wheels[0]

			rebuiltOut := filepath.Join(tmpDir, "rebuilt wheel")
			infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, "uv", "build", sdist, "--wheel", "--out-dir", rebuiltOut)
			rebuiltWheels, err := filepath.Glob(filepath.Join(rebuiltOut, "*.whl"))
			if err != nil || len(rebuiltWheels) == 0 {
				t.Fatalf("no rebuilt wheel produced in %s", rebuiltOut)
			}
			rebuilt := rebuiltWheels[0]

			directMembers := scafReadZipMembers(t, wheel)
			rebuiltMembers := scafReadZipMembers(t, rebuilt)
			if len(directMembers) != len(rebuiltMembers) {
				t.Fatalf("direct vs rebuilt wheel member count differs: %d vs %d", len(directMembers), len(rebuiltMembers))
			}
			for name, body := range directMembers {
				if !bytes.Equal(rebuiltMembers[name], body) {
					t.Fatalf("wheel member %s differs between direct and sdist rebuild", name)
				}
			}

			commit := strings.TrimSpace(infratest.Git(t, project, "rev-parse", "--short", "HEAD").Stdout)
			dirty := ""
			if strings.TrimSpace(infratest.Git(t, project, "status", "--porcelain").Stdout) != "" {
				dirty = ".dirty"
			}
			if dirty == "" {
				t.Fatalf("expected dirty suffix for untracked fixture files")
			}
			wantWheelPrefix := fmt.Sprintf("%s-0.1.0+%s%s-", pkg, commit, dirty)
			if !strings.HasPrefix(filepath.Base(wheel), wantWheelPrefix) {
				t.Fatalf("wheel name %q does not start with %q", filepath.Base(wheel), wantWheelPrefix)
			}
			metadata := fmt.Sprintf("%s-0.1.0+%s%s.dist-info", pkg, commit, dirty)
			wantWheelSet := map[string]bool{
				pkg + "/__init__.py":           true,
				pkg + "/data.txt":              true,
				metadata + "/METADATA":         true,
				metadata + "/WHEEL":            true,
				metadata + "/RECORD":           true,
				metadata + "/licenses/LICENSE": true,
			}
			gotWheelSet := map[string]bool{}
			for name := range directMembers {
				gotWheelSet[name] = true
			}
			if !maps.Equal(gotWheelSet, wantWheelSet) {
				t.Fatalf("wheel members mismatch:\ngot:  %v\nwant: %v", gotWheelSet, wantWheelSet)
			}
			if string(directMembers[pkg+"/data.txt"]) != data {
				t.Fatalf("wheel data.txt = %q, want %q", string(directMembers[pkg+"/data.txt"]), data)
			}

			imported := infratest.RunCmd(t, infratest.CmdOptions{Dir: project},
				"uv", "run", "--isolated", "--no-project", "--python", "3.14", "--with", rebuilt,
				"python", "-c", fmt.Sprintf("import %s; print(%s.__name__)", pkg, pkg))
			if strings.TrimSpace(imported.Stdout) != pkg {
				t.Fatalf("imported package name = %q, want %q", strings.TrimSpace(imported.Stdout), pkg)
			}
		})
	}
}

func TestHeavyRenderedWorkflowsPassYAMLLint(t *testing.T) {
	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			project := filepath.Join(tmpDir, "parent with spaces", "sample-"+starter)
			infratest.IsolatedCreate(t, source, project, starter, infratest.IsolatedCreateOptions{})
			workflows, err := filepath.Glob(filepath.Join(project, ".github", "workflows", "*.yaml"))
			if err != nil || len(workflows) == 0 {
				t.Fatalf("no workflows found in %s (err=%v)", project, err)
			}
			slices.Sort(workflows)
			oid := strings.TrimSpace(infratest.Git(t, source, "rev-parse", "HEAD").Stdout)
			usesRe := regexp.MustCompile(`^keroack/infra/\.github/workflows/[\w-]+\.yaml@` + regexp.QuoteMeta(oid) + `$`)

			var relWorkflows []string
			for _, wf := range workflows {
				var doc struct {
					Jobs map[string]struct {
						Uses string `yaml:"uses"`
					} `yaml:"jobs"`
				}
				doc = infratest.ReadYAML[struct {
					Jobs map[string]struct {
						Uses string `yaml:"uses"`
					} `yaml:"jobs"`
				}](t, wf)
				for _, job := range doc.Jobs {
					if job.Uses != "" && !usesRe.MatchString(job.Uses) {
						t.Fatalf("%s: unexpected job uses %q (want %s)", wf, job.Uses, usesRe)
					}
				}
				rel, err := filepath.Rel(project, wf)
				if err != nil {
					t.Fatal(err)
				}
				relWorkflows = append(relWorkflows, rel)
			}

			args := append([]string{"run", "--locked", "--project", infratest.RepoRoot(t), "pre-commit", "run", "yamllint", "--files"}, relWorkflows...)
			infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "uv", args...)
		})
	}
}

func TestHeavyDestinationInsideInfraFailsUntouched(t *testing.T) {
	for _, tc := range []string{"subdir", "root", "ancestor"} {
		t.Run(tc, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			var target string
			switch tc {
			case "subdir":
				target = filepath.Join(source, "scratch-scaffold-guard")
				if scafLexists(target) {
					t.Fatalf("subdir target %s already exists", target)
				}
			case "root":
				target = source
			case "ancestor":
				target = filepath.Dir(source)
			default:
				t.Fatalf("unknown case %q", tc)
			}

			res := infratest.IsolatedCreate(t, source, target, "python-workspace", infratest.IsolatedCreateOptions{
				AllowFailure: true,
			})
			if tc == "subdir" {
				polluted := scafLexists(target)
				if polluted {
					_ = os.RemoveAll(target)
					t.Fatalf("subdir target %s was polluted on failure", target)
				}
			}
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for case %s", tc)
			}
			if !strings.Contains(res.Stderr, "must not overlap the infra source tree") {
				t.Fatalf("expected overlap diagnostic in stderr for %s, got:\n%s", tc, res.Stderr)
			}
		})
	}
}

func TestHeavyServiceImagesAreDeclaredByExampleAndDeployNothing(t *testing.T) {
	project := infratest.SharedFleet(t).Project(t, "python-service")
	descriptor := infratest.ReadJSONMap(t, filepath.Join(project, ".keroack", "images.example.json"))
	bakeFile, _ := descriptor["bake_file"].(string)
	recipe := infratest.ReadJSONMap(t, filepath.Join(project, filepath.FromSlash(bakeFile)))
	if scafLexists(filepath.Join(project, ".keroack", "images.json")) {
		t.Fatalf(".keroack/images.json must not exist by default")
	}
	dockerfile := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "python-images", "Dockerfile")
	if infratest.ReadText(t, filepath.Join(project, "Dockerfile")) != infratest.ReadText(t, dockerfile) {
		t.Fatalf("Dockerfile drifted from template")
	}
	targets := recipe["target"].(map[string]any)
	serviceTarget := targets["service"].(map[string]any)
	serviceArgs := serviceTarget["args"].(map[string]any)
	if len(serviceArgs) != 1 || serviceArgs["ENTRYPOINT"] == nil {
		t.Fatalf("recipe target.service.args = %#v, want only ENTRYPOINT", serviceArgs)
	}
	images := descriptor["images"].(map[string]any)
	if len(images) != 1 || images["service"] == nil || len(targets) != 1 {
		t.Fatalf("images=%#v targets=%#v, want only service", images, targets)
	}
	if len(descriptor) != 3 || descriptor["schema"] == nil || descriptor["bake_file"] == nil || descriptor["images"] == nil {
		t.Fatalf("descriptor keys = %#v, want schema, bake_file, images", descriptor)
	}
	serviceImg := images["service"].(map[string]any)
	if len(serviceImg) != 2 || serviceImg["repository"] == nil || serviceImg["build_paths"] == nil {
		t.Fatalf("images.service keys = %#v, want repository, build_paths", serviceImg)
	}
	if scafLexists(filepath.Join(project, "deploy")) {
		t.Fatalf("deploy directory must not exist")
	}
}

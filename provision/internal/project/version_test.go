package project

import (
	"cmp"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSemVerAndVersionBytes(t *testing.T) {
	for _, tc := range []struct {
		raw, release, core  string
		major, minor, patch uint64
		kind                PrereleaseKind
		preNum              uint64
	}{
		{"v0.0.0", "0.0.0", "0.0.0", 0, 0, 0, PrereleaseNone, 0},
		{"v0.1.0", "0.1.0", "0.1.0", 0, 1, 0, PrereleaseNone, 0},
		{"v1.2.3", "1.2.3", "1.2.3", 1, 2, 3, PrereleaseNone, 0},
		{"v10.20.30", "10.20.30", "10.20.30", 10, 20, 30, PrereleaseNone, 0},
		{"v1.2.3-alpha.0", "1.2.3-alpha.0", "1.2.3", 1, 2, 3, PrereleaseAlpha, 0},
		{"v1.2.3-alpha.1", "1.2.3-alpha.1", "1.2.3", 1, 2, 3, PrereleaseAlpha, 1},
		{"v1.2.3-beta.2", "1.2.3-beta.2", "1.2.3", 1, 2, 3, PrereleaseBeta, 2},
		{"v1.2.3-rc.10", "1.2.3-rc.10", "1.2.3", 1, 2, 3, PrereleaseRC, 10},
	} {
		parsed, err := ParseSemVer(tc.raw)
		if err != nil {
			t.Fatalf("ParseSemVer(%q): %v", tc.raw, err)
		}
		if parsed.Raw != tc.raw || parsed.Release() != tc.release || parsed.Core() != tc.core ||
			parsed.Major != tc.major || parsed.Minor != tc.minor || parsed.Patch != tc.patch ||
			parsed.PreKind != tc.kind || parsed.PreNum != tc.preNum || parsed.String() != tc.raw {
			t.Errorf("ParseSemVer(%q) = %+v, want %+v", tc.raw, parsed, tc)
		}
		for _, suffix := range []string{"", "\n"} {
			fromBytes, err := ParseVersionBytes([]byte(tc.raw + suffix))
			if err != nil || fromBytes != parsed {
				t.Errorf("ParseVersionBytes(%q) = (%+v, %v), want (%+v, nil)", tc.raw+suffix, fromBytes, err, parsed)
			}
		}
	}

	for _, invalid := range []string{
		"", "\n", "1.2.3", "v1.2", "v1.2.3.4",
		"v01.2.3", "v1.02.3", "v1.2.03",
		"v1.2.3-dev.1", "v1.2.3-alpha", "v1.2.3-alpha.01", "v1.2.3-alpha.1.2",
		"v1.2.3-RC.1", "v1.2.3-rc.1-extra", "v1.2.3+abc123",
		"v1.2.3\r\n", "v1.2.3\n\n", "v1.2.3\nv1.2.4\n", "v1.2.3\x00\n", " v1.2.3\n", "v1.2.3 \n",
	} {
		if got, err := ParseVersionBytes([]byte(invalid)); err == nil {
			t.Errorf("ParseVersionBytes(%q) = %+v, want error", invalid, got)
		}
		if !strings.HasSuffix(invalid, "\n") {
			if got, err := ParseSemVer(invalid); err == nil {
				t.Errorf("ParseSemVer(%q) = %+v, want error", invalid, got)
			}
		}
	}
}

func TestSemVerComparePrecedence(t *testing.T) {
	ordered := []string{
		"v0.0.0-alpha.0", "v0.0.0-alpha.1", "v0.0.0-alpha.2", "v0.0.0-alpha.10",
		"v0.0.0-beta.0", "v0.0.0-beta.1", "v0.0.0-rc.0", "v0.0.0-rc.1", "v0.0.0-rc.10",
		"v0.0.0", "v0.0.1-alpha.0", "v0.0.1", "v0.1.0-alpha.0", "v0.1.0",
		"v1.0.0-alpha.0", "v1.0.0-rc.1", "v1.0.0", "v1.0.1", "v1.2.0",
		"v2.0.0-alpha.0", "v2.0.0", "v10.0.0",
	}
	parsed := make([]SemVer, len(ordered))
	for i, raw := range ordered {
		v, err := ParseSemVer(raw)
		if err != nil {
			t.Fatalf("ParseSemVer(%q): %v", raw, err)
		}
		parsed[i] = v
	}
	for i := range parsed {
		for j := range parsed {
			want := cmp.Compare(i, j)
			if got := parsed[i].Compare(parsed[j]); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", parsed[i], parsed[j], got, want)
			}
		}
	}
}

func gitRun(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func committedRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "initial")
	return root
}

func TestCheckVersionsFormatGuard(t *testing.T) {
	registry := loadRegistry(t)

	// Single-part project: valid stable and prerelease pass; invalid or missing root fails.
	root := committedRepo(t, map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\n",
		"go.mod":                "module demo\n\ngo 1.27\n",
		"version.txt":           "v0.1.0-rc.1\n",
	})
	if problems, err := registry.CheckVersions(root, VersionCheckOptions{}); err != nil || len(problems) != 0 {
		t.Fatalf("valid single-part project: problems=%v err=%v", problems, err)
	}
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("v0.1.0-dev.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problems, err := registry.CheckVersions(root, VersionCheckOptions{}); err != nil || len(problems) == 0 {
		t.Fatalf("invalid prerelease passed: problems=%v err=%v", problems, err)
	}
	if err := os.Remove(filepath.Join(root, "version.txt")); err != nil {
		t.Fatal(err)
	}
	if problems, err := registry.CheckVersions(root, VersionCheckOptions{}); err != nil || len(problems) == 0 {
		t.Fatalf("missing root version.txt in single-part project passed: problems=%v err=%v", problems, err)
	}

	// Component-only monorepo: no root version.txt, ignores non-component schema version.txt files,
	// validates declared component version.txt and image-referenced version files.
	mono := committedRepo(t, map[string]string{
		".keroack/project.toml":     "[project]\nschema = 1\nname = \"mono\"\n\n[components.core]\npath = \"services/core/Cargo.toml\"\n",
		"pyproject.toml":            "[project]\nname = \"mono\"\nversion = \"0.0.0\"\n[tool.uv]\npackage = false\n",
		"uv.lock":                   "version = 1\n",
		"services/core/Cargo.toml":  "[workspace]\n",
		"services/core/Cargo.lock":  "version = 4\n",
		"services/core/version.txt": "v0.2.0-beta.1\n",
		// Non-component schema version files (e.g. contracts/{internal,product}/version.txt) are ignored.
		"contracts/internal/version.txt": "0.17.0\n",
		"contracts/product/version.txt":  "0.18.0\n",
	})
	if problems, err := registry.CheckVersions(mono, VersionCheckOptions{}); err != nil || len(problems) != 0 {
		t.Fatalf("component-only monorepo failed: problems=%v err=%v", problems, err)
	}
	if !IsComponentOnlyRoot(mono, registryPath) {
		t.Errorf("IsComponentOnlyRoot(mono) = false, want true")
	}

	// Image target naming its own version file passes; one defaulting to missing root version.txt fails.
	imagesWithVersion, _ := json.Marshal(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"core": map[string]any{
				"repository":  "registry.example.invalid/mono/core",
				"version":     "services/core/version.txt",
				"build_paths": []string{"services/core"},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(mono, ".keroack/images.json"), imagesWithVersion, 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, mono, "add", ".keroack/images.json")
	gitRun(t, mono, "commit", "-q", "-m", "add images with explicit version")
	if problems, err := registry.CheckVersions(mono, VersionCheckOptions{}); err != nil || len(problems) != 0 {
		t.Fatalf("component-only monorepo with explicit image version failed: problems=%v err=%v", problems, err)
	}
	if !IsComponentOnlyRoot(mono, registryPath) {
		t.Errorf("IsComponentOnlyRoot(mono with explicit image version) = false, want true")
	}

	imagesDefaultRoot, _ := json.Marshal(map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"core": map[string]any{
				"repository":  "registry.example.invalid/mono/core",
				"build_paths": []string{"services/core"},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(mono, ".keroack/images.json"), imagesDefaultRoot, 0o644); err != nil {
		t.Fatal(err)
	}
	if problems, err := registry.CheckVersions(mono, VersionCheckOptions{}); err != nil || len(problems) == 0 {
		t.Fatalf("image defaulting to missing root version.txt passed: problems=%v err=%v", problems, err)
	}
	if IsComponentOnlyRoot(mono, registryPath) {
		t.Errorf("IsComponentOnlyRoot(mono with image defaulting to root) = true, want false")
	}
}

func TestCheckVersionsMonotonicGuard(t *testing.T) {
	registry := loadRegistry(t)
	root := committedRepo(t, map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\n",
		"go.mod":                "module demo\n\ngo 1.27\n",
		"version.txt":           "v0.5.0-alpha.2\n",
	})
	baseCommit := gitRun(t, root, "rev-parse", "HEAD")

	// Unchanged passes.
	if problems, err := registry.CheckVersions(root, VersionCheckOptions{}); err != nil || len(problems) != 0 {
		t.Fatalf("unchanged version failed: problems=%v err=%v", problems, err)
	}
	// Monotonic advances pass (including numeric prerelease 2 -> 10, alpha -> beta -> rc -> stable).
	for _, next := range []string{"v0.5.0-alpha.10", "v0.5.0-beta.0", "v0.5.0-rc.1", "v0.5.0", "v0.6.0"} {
		if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte(next+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if problems, err := registry.CheckVersions(root, VersionCheckOptions{}); err != nil || len(problems) != 0 {
			t.Fatalf("monotonic advance to %s failed: problems=%v err=%v", next, problems, err)
		}
		gitRun(t, root, "add", "version.txt")
		gitRun(t, root, "commit", "-q", "-m", "bump to "+next)
	}

	// Regressions fail against HEAD and against PRE_COMMIT_FROM_REF / explicit BaseRef.
	for _, bad := range []string{"v0.6.0-rc.1", "v0.5.9", "v0.5.0"} {
		if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte(bad+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		problems, err := registry.CheckVersions(root, VersionCheckOptions{})
		if err != nil || len(problems) == 0 || !strings.Contains(problems[0], "advance monotonically") {
			t.Fatalf("regression to %s: problems=%v err=%v", bad, problems, err)
		}
	}

	// Commit a downgrade and verify explicit BaseRef and PreCommitFromRef catch it even on clean HEAD.
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("v0.5.0-alpha.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "version.txt")
	gitRun(t, root, "commit", "-q", "-m", "accidental downgrade")
	for _, opts := range []VersionCheckOptions{
		{BaseRef: baseCommit},
		{PreCommitFromRef: baseCommit},
	} {
		problems, err := registry.CheckVersions(root, opts)
		if err != nil || len(problems) == 0 || !strings.Contains(problems[0], "advance monotonically") {
			t.Fatalf("downgrade vs base %+v: problems=%v err=%v", opts, problems, err)
		}
	}
}

func TestCheckVersionsReleaseTagParityGuard(t *testing.T) {
	registry := loadRegistry(t)
	mono := committedRepo(t, map[string]string{
		".keroack/project.toml":     "[project]\nschema = 1\nname = \"mono\"\n\n[components.core]\npath = \"services/core/Cargo.toml\"\n",
		"pyproject.toml":            "[project]\nname = \"mono\"\nversion = \"0.0.0\"\n[tool.uv]\npackage = false\n",
		"uv.lock":                   "version = 1\n",
		"services/core/Cargo.toml":  "[workspace]\n",
		"services/core/Cargo.lock":  "version = 4\n",
		"services/core/version.txt": "v0.2.0-rc.1\n",
	})

	// Matching component tag passes via --tag and GITHUB_REF.
	for _, opts := range []VersionCheckOptions{
		{Tag: "core/v0.2.0-rc.1"},
		{Tag: "refs/tags/core/v0.2.0-rc.1"},
		{GitHubRef: "refs/tags/core/v0.2.0-rc.1"},
	} {
		if problems, err := registry.CheckVersions(mono, opts); err != nil || len(problems) != 0 {
			t.Fatalf("matching component tag %+v failed: problems=%v err=%v", opts, problems, err)
		}
	}

	// Mismatched component tag, undeclared component tag, and root tag on component-only repo all fail.
	for _, opts := range []VersionCheckOptions{
		{Tag: "core/v0.2.0"},
		{GitHubRef: "refs/tags/core/v0.2.0"},
		{Tag: "unknown/v0.2.0"},
		{Tag: "v0.2.0-rc.1"},
		{GitHubRef: "refs/tags/v0.2.0-rc.1"},
	} {
		if problems, err := registry.CheckVersions(mono, opts); err != nil || len(problems) == 0 {
			t.Fatalf("invalid tag %+v passed: problems=%v err=%v", opts, problems, err)
		}
	}

	// Non-release tags (deliver/*, activation/*) are ignored.
	gitRun(t, mono, "tag", "deliver/core/2026-12-01")
	gitRun(t, mono, "tag", "activation/prod")
	if problems, err := registry.CheckVersions(mono, VersionCheckOptions{GitHubRef: "refs/tags/deliver/core/2026-12-01"}); err != nil || len(problems) != 0 {
		t.Fatalf("non-release tags failed: problems=%v err=%v", problems, err)
	}

	// Tagging HEAD with matching component tag allows committing the next version bump on top of HEAD.
	gitRun(t, mono, "tag", "core/v0.2.0-rc.1")
	if err := os.WriteFile(filepath.Join(mono, "services/core/version.txt"), []byte("v0.2.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problems, err := registry.CheckVersions(mono, VersionCheckOptions{}); err != nil || len(problems) != 0 {
		t.Fatalf("next bump on top of tagged HEAD failed: problems=%v err=%v", problems, err)
	}

	// Tagging HEAD with a mismatched tag fails.
	gitRun(t, mono, "tag", "core/v0.9.9")
	if problems, err := registry.CheckVersions(mono, VersionCheckOptions{}); err != nil || len(problems) == 0 {
		t.Fatalf("mismatched tag on HEAD passed: problems=%v err=%v", problems, err)
	}
}

func TestCheckVersionsScrubsGitLocalEnvVars(t *testing.T) {
	registry := loadRegistry(t)
	target := committedRepo(t, map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"target\"\n",
		"go.mod":                "module target\n\ngo 1.27\n",
		"version.txt":           "v0.5.0\n",
	})
	other := committedRepo(t, map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"other\"\n",
		"go.mod":                "module other\n\ngo 1.27\n",
		"version.txt":           "v0.1.0\n",
	})
	gitRun(t, other, "tag", "v9.9.9")

	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))

	// Clean target repo must pass despite GIT_DIR pointing at another repo with a mismatched HEAD tag.
	if problems, err := registry.CheckVersions(target, VersionCheckOptions{}); err != nil || len(problems) != 0 {
		t.Fatalf("CheckVersions read ambient GIT_DIR repo instead of target root: problems=%v err=%v", problems, err)
	}

	// Downgrading target version.txt below target's HEAD (v0.5.0 -> v0.4.0) must still fail even though
	// ambient GIT_DIR's repo is at v0.1.0.
	if err := os.WriteFile(filepath.Join(target, "version.txt"), []byte("v0.4.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	problems, err := registry.CheckVersions(target, VersionCheckOptions{})
	if err != nil || len(problems) == 0 || !strings.Contains(problems[0], "advance monotonically") {
		t.Fatalf("downgrade in target repo missed under ambient GIT_DIR: problems=%v err=%v", problems, err)
	}
}

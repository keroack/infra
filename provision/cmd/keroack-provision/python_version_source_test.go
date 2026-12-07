package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

const pyVerReportCode = "import runpy, sys; print(runpy.run_path(sys.argv[1])['__version__'])"

func pyVerPython(t testing.TB) string {
	t.Helper()
	venvRel := filepath.Join(".venv", "bin", "python")
	if runtime.GOOS == "windows" {
		venvRel = filepath.Join(".venv", "Scripts", "python.exe")
	}
	if candidate := infratest.RepoPath(t, venvRel); candidate != "" {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	for _, name := range []string{"python3.14", "python3", "python"} {
		if path, err := exec.LookPath(name); err == nil && path != "" {
			return path
		}
	}
	t.Skip("python3.14 is not installed")
	return ""
}

func pyVerSource(t testing.TB) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "source tree")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	src := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "python-package", "version.py"))
	infratest.WriteText(t, filepath.Join(root, "version.py"), src)
	infratest.WriteText(t, filepath.Join(root, "version.txt"), "v1.2.3\n")
	return root
}

func pyVerRun(t testing.TB, root, projectGitOID string, check bool) infratest.CmdResult {
	t.Helper()
	python := pyVerPython(t)
	opts := infratest.CmdOptions{
		Dir: root,
		Env: map[string]string{
			// Git stops at the fixture's parent, so no surrounding checkout names a commit.
			"GIT_CEILING_DIRECTORIES": filepath.Dir(root),
			"PROJECT_GIT_OID":         projectGitOID,
		},
	}
	if check {
		return infratest.RunCmd(t, opts, python, "-I", "-c", pyVerReportCode, filepath.Join(root, "version.py"))
	}
	return infratest.TryCmd(t, opts, python, "-I", "-c", pyVerReportCode, filepath.Join(root, "version.py"))
}

func TestHeavyPyVerCheckoutReportsReleaseAndDirty(t *testing.T) {
	source := pyVerSource(t)
	infratest.Git(t, source, "init", "-q", "-b", "main")
	infratest.GitCommitAll(t, source, "fixture")
	commit := strings.TrimSpace(infratest.Git(t, source, "rev-parse", "--short", "HEAD").Stdout)

	got := pyVerRun(t, source, "feed123", true).Stdout
	want := fmt.Sprintf("1.2.3+%s\n", commit)
	if got != want {
		t.Fatalf("clean checkout version = %q, want %q", got, want)
	}

	infratest.WriteText(t, filepath.Join(source, "notes.txt"), "uncommitted\n")
	gotDirty := pyVerRun(t, source, "", true).Stdout
	wantDirty := fmt.Sprintf("1.2.3+%s.dirty\n", commit)
	if gotDirty != wantDirty {
		t.Fatalf("dirty checkout version = %q, want %q", gotDirty, wantDirty)
	}
}

func TestHeavyPyVerCheckoutBeforeFirstCommitNamesNoCommit(t *testing.T) {
	source := pyVerSource(t)
	infratest.Git(t, source, "init", "-q", "-b", "main")
	got := pyVerRun(t, source, "feed123", true).Stdout
	if got != "1.2.3+unknown\n" {
		t.Fatalf("unborn checkout version = %q, want %q", got, "1.2.3+unknown\n")
	}
}

func TestHeavyPyVerOutsideCheckoutProjectGitOIDNamesCommit(t *testing.T) {
	source := pyVerSource(t)
	got := pyVerRun(t, source, "feed123", true).Stdout
	if got != "1.2.3+feed123\n" {
		t.Fatalf("PROJECT_GIT_OID version = %q, want %q", got, "1.2.3+feed123\n")
	}
	refused := pyVerRun(t, source, "", false)
	if refused.ExitCode == 0 {
		t.Fatalf("expected failure without checkout or PROJECT_GIT_OID, got exit 0 stdout=%q", refused.Stdout)
	}
	if !strings.Contains(refused.Stderr, "a Git checkout or PROJECT_GIT_OID must name the commit") {
		t.Fatalf("stderr %q missing expected diagnostic", refused.Stderr)
	}
}

func TestHeavyPyVerSourceDistributionKeepsBuiltVersion(t *testing.T) {
	source := pyVerSource(t)
	infratest.WriteText(t, filepath.Join(source, "PKG-INFO"),
		"Metadata-Version: 2.4\nName: sample\nVersion: 1.2.3+abc1234.dirty\n")
	got := pyVerRun(t, source, "", true).Stdout
	if got != "1.2.3+abc1234.dirty\n" {
		t.Fatalf("PKG-INFO version = %q, want %q", got, "1.2.3+abc1234.dirty\n")
	}
}

func TestHeavyPyVerPrereleasesTranslateOneToOneToPEP440(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		pep440 string
	}{
		{"alpha-0", "v1.2.3-alpha.0\n", "1.2.3a0"},
		{"alpha-1", "v1.2.3-alpha.1\n", "1.2.3a1"},
		{"alpha-10", "v1.2.3-alpha.10\n", "1.2.3a10"},
		{"beta-2", "v1.2.3-beta.2\n", "1.2.3b2"},
		{"rc-1", "v1.2.3-rc.1\n", "1.2.3rc1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := pyVerSource(t)
			infratest.WriteText(t, filepath.Join(source, "version.txt"), tc.raw)
			got := pyVerRun(t, source, "feed123", true).Stdout
			want := tc.pep440 + "+feed123\n"
			if got != want {
				t.Fatalf("prerelease %q -> %q, want %q", tc.raw, got, want)
			}
		})
	}
}

func TestHeavyPyVerVersionTxtHoldsOneRelease(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"missing-v", "1.2.3\n"},
		{"leading-zero", "v01.2.3\n"},
		{"two-components", "v1.2\n"},
		{"two-lines", "v1.2.3\nv1.2.4\n"},
		{"dev-prerelease", "v1.2.3-dev.1\n"},
		{"prerelease-leading-zero", "v1.2.3-alpha.01\n"},
		{"prerelease-missing-number", "v1.2.3-alpha\n"},
		{"build-metadata", "v1.2.3+meta\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := pyVerSource(t)
			infratest.WriteText(t, filepath.Join(source, "version.txt"), tc.text)
			refused := pyVerRun(t, source, "feed123", false)
			if refused.ExitCode == 0 {
				t.Fatalf("expected invalid version.txt %q to fail, got stdout=%q", tc.text, refused.Stdout)
			}
			const wantErr = "version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line"
			if !strings.Contains(refused.Stderr, wantErr) {
				t.Fatalf("stderr %q missing %q", refused.Stderr, wantErr)
			}
		})
	}
}

package project_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var semverTplInvalidVersions = []string{
	"1.2.3\n",
	"v01.2.3\n",
	"v1.2.3-dev.1\n",
	"v1.2.3-rc.01\n",
	"v1.2.3-alpha\n",
	"v1.2.3+meta\n",
	"v1.2.3\nv1.2.4\n",
}

func TestHeavyRustStarterBuildRsEnforcesSemver200(t *testing.T) {
	if _, err := exec.LookPath("rustc"); err != nil {
		t.Skip("rustc is not installed")
	}
	rustBuildRS := infratest.RepoPath(t, "scaffold", "templates", "starter", "rust-workspace", "crates", "__PACKAGE_NAME__", "build.rs")
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "rust-project")
	manifestDir := filepath.Join(root, "crates", "demo")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", manifestDir, err)
	}
	binary := filepath.Join(tmpDir, "build_rs_bin")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	rustcEnv := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir, Env: rustcEnv}, "rustc", "--edition=2024", rustBuildRS, "-o", binary)

	runEnv := map[string]string{
		"CARGO_MANIFEST_DIR":      manifestDir,
		"GIT_CEILING_DIRECTORIES": tmpDir,
		"PROJECT_GIT_OID":         "feed123",
	}
	validCases := []struct {
		raw      string
		expected string
	}{
		{"v1.2.3\n", "1.2.3+feed123"},
		{"v1.2.3-rc.1\n", "1.2.3-rc.1+feed123"},
		{"v0.0.0-alpha.0\n", "0.0.0-alpha.0+feed123"},
	}
	for _, tc := range validCases {
		infratest.WriteText(t, filepath.Join(root, "version.txt"), tc.raw)
		completed := infratest.RunCmd(t, infratest.CmdOptions{Dir: root, Env: runEnv}, binary)
		want := "cargo::rustc-env=PROJECT_VERSION=" + tc.expected + "\n"
		if !strings.Contains(completed.Stdout, want) {
			t.Fatalf("expected %q in stdout for %q, got:\n%s", want, tc.raw, completed.Stdout)
		}
	}

	for _, bad := range semverTplInvalidVersions {
		infratest.WriteText(t, filepath.Join(root, "version.txt"), bad)
		refused := infratest.TryCmd(t, infratest.CmdOptions{Dir: root, Env: runEnv}, binary)
		if refused.ExitCode == 0 {
			t.Fatalf("expected non-zero exit for invalid version %q\nstdout:\n%s\nstderr:\n%s", bad, refused.Stdout, refused.Stderr)
		}
		if !strings.Contains(refused.Stderr, "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]") {
			t.Fatalf("expected semver diagnostic in stderr for %q, got:\n%s", bad, refused.Stderr)
		}
	}
}

func TestHeavyGoStarterVersionEnforcesSemver200(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	goVersion := infratest.RepoPath(t, "scaffold", "templates", "starter", "go-module", "version.go")
	goVersionTest := infratest.RepoPath(t, "scaffold", "templates", "starter", "go-module", "version_test.go")

	root := filepath.Join(t.TempDir(), "go-project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	infratest.WriteText(t, filepath.Join(root, "go.mod"), "module demo\n\ngo 1.24\n")
	infratest.WriteText(t, filepath.Join(root, "version.go"), strings.ReplaceAll(infratest.ReadText(t, goVersion), "__PACKAGE_NAME__", "demo"))
	infratest.WriteText(t, filepath.Join(root, "version_test.go"), strings.ReplaceAll(infratest.ReadText(t, goVersionTest), "__PACKAGE_NAME__", "demo"))

	for _, raw := range []string{"v1.2.3\n", "v1.2.3-rc.1\n", "v0.1.0-beta.2\n"} {
		infratest.WriteText(t, filepath.Join(root, "version.txt"), raw)
		infratest.RunCmd(t, infratest.CmdOptions{Dir: root}, "go", "test", "-count=1", ".")
	}

	for _, bad := range []string{"1.2.3\n", "v01.2.3\n", "v1.2.3-dev.1\n", "v1.2.3-rc.01\n"} {
		infratest.WriteText(t, filepath.Join(root, "version.txt"), bad)
		refused := infratest.TryCmd(t, infratest.CmdOptions{Dir: root}, "go", "test", "-count=1", ".")
		if refused.ExitCode == 0 {
			t.Fatalf("expected non-zero exit for invalid version %q\nstdout:\n%s\nstderr:\n%s", bad, refused.Stdout, refused.Stderr)
		}
		combined := refused.Stdout + refused.Stderr
		if !strings.Contains(combined, "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]") {
			t.Fatalf("expected semver diagnostic for %q, got:\n%s", bad, combined)
		}
	}
}

func TestHeavyCMakeStarterSplitsNumericProjectVersionFromFullSemver(t *testing.T) {
	if _, err := exec.LookPath("cmake"); err != nil {
		t.Skip("cmake is not installed")
	}
	cmakeLists := infratest.RepoPath(t, "scaffold", "templates", "starter", "cmake-project", "CMakeLists.txt")
	lines := strings.Split(strings.ReplaceAll(infratest.ReadText(t, cmakeLists), "\r\n", "\n"), "\n")
	start, end := -1, -1
	for i, line := range lines {
		if start < 0 && strings.HasPrefix(line, "file(READ version.txt") {
			start = i
		}
		if end < 0 && strings.HasPrefix(line, "project(") {
			end = i
		}
	}
	if start < 0 || end <= start {
		t.Fatalf("could not locate version.txt read / project() slice in %s (start=%d, end=%d)", cmakeLists, start, end)
	}
	snippet := strings.Join(lines[start:end], "\n") +
		"\nmessage(STATUS \"CORE=${CMAKE_MATCH_1}\")\n" +
		"message(STATUS \"SEMVER=${PROJECT_SEMVER}\")\n"

	root := filepath.Join(t.TempDir(), "cmake-project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	script := filepath.Join(root, "check.cmake")
	infratest.WriteText(t, script, snippet)

	validCases := []struct {
		raw    string
		core   string
		semver string
	}{
		{"v1.2.3\n", "1.2.3", "1.2.3"},
		{"v1.2.3-rc.1\n", "1.2.3", "1.2.3-rc.1"},
		{"v0.0.0-alpha.0\n", "0.0.0", "0.0.0-alpha.0"},
	}
	for _, tc := range validCases {
		infratest.WriteText(t, filepath.Join(root, "version.txt"), tc.raw)
		completed := infratest.RunCmd(t, infratest.CmdOptions{Dir: root}, "cmake", "-P", script)
		if !strings.Contains(completed.Stdout, "-- CORE="+tc.core+"\n") {
			t.Fatalf("expected CORE=%s in stdout for %q, got:\n%s", tc.core, tc.raw, completed.Stdout)
		}
		if !strings.Contains(completed.Stdout, "-- SEMVER="+tc.semver+"\n") {
			t.Fatalf("expected SEMVER=%s in stdout for %q, got:\n%s", tc.semver, tc.raw, completed.Stdout)
		}
	}

	for _, bad := range semverTplInvalidVersions {
		infratest.WriteText(t, filepath.Join(root, "version.txt"), bad)
		refused := infratest.TryCmd(t, infratest.CmdOptions{Dir: root}, "cmake", "-P", script)
		if refused.ExitCode == 0 {
			t.Fatalf("expected non-zero exit for invalid version %q\nstdout:\n%s\nstderr:\n%s", bad, refused.Stdout, refused.Stderr)
		}
		if !strings.Contains(refused.Stderr, "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]") {
			t.Fatalf("expected semver diagnostic in stderr for %q, got:\n%s", bad, refused.Stderr)
		}
	}
}

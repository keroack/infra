package main_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

// What every project develops with, registry.toml's [project] develop.
var platSetupEveryProject = []string{
	"bash", "direnv", "gh", "git", "jq", "node", "pwsh", "python", "ripgrep", "uv",
}

// platSetupSelection formats capabilities as setup passes them: each once, in sorted order.
func platSetupSelection(capabilities ...string) []string {
	unique := slices.Clone(capabilities)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	out := make([]string, 0, len(unique)*2)
	for _, name := range unique {
		out = append(out, "--capability", name)
	}
	return out
}

func platSetupProject(
	t testing.TB,
	tmpDir, starter, platforms, tools string,
) (root string, env map[string]string, capture string) {
	t.Helper()
	root = filepath.Join(tmpDir, "project with spaces")
	infra := filepath.Join(root, "third_party", "keroack", "infra")
	dest := filepath.Join(infra, "tools", "cmd", "project")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dest, err)
	}
	setupSrc := infratest.RepoPath(t, "tools", "cmd", "project", "setup.sh")
	setupData, err := os.ReadFile(setupSrc)
	if err != nil {
		t.Fatalf("read %s: %v", setupSrc, err)
	}
	setupInfo, err := os.Stat(setupSrc)
	if err != nil {
		t.Fatalf("stat %s: %v", setupSrc, err)
	}
	infratest.WriteFile(t, filepath.Join(dest, "setup.sh"), setupData, setupInfo.Mode().Perm())

	// The setup's preflight names the pinned installer and registry; the engine plans from the
	// real registry.
	infratest.WriteText(t, filepath.Join(infra, "scaffold", "templates", "registry.toml"), "fixture\n")
	infratest.WriteText(t, filepath.Join(infra, "install.sh"), "fixture\n")
	if err := os.MkdirAll(filepath.Join(infra, "provision"), 0o755); err != nil {
		t.Fatalf("mkdir provision: %v", err)
	}

	markerText := "[project]\nschema = 1\nname = \"setup-test\"\n"
	if tools != "" {
		markerText += fmt.Sprintf("[project.tools]\nlight = %q\n", tools)
	}
	infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"), markerText)

	for rel, content := range infratest.StartedFiles(t, starter, platforms, "setup_test") {
		infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(rel)), content)
	}

	capture = filepath.Join(tmpDir, "provision arguments")
	// Plans come from the real engine against RepoRoot; every other call is captured.
	engine := infratest.PosixPath(infratest.HostEngineWrapper(t))
	infratest.WriteExecutable(
		t,
		filepath.Join(infra, "provision", "packages.sh"),
		"#!/bin/bash\n"+
			fmt.Sprintf("if [[ \"$1\" == project ]]; then exec %q \"$@\"; fi\n", engine)+
			"printf \"%s\\0\" \"$@\" > \"$CAPTURE_PATH\"\n"+
			"exit \"${INSTALL_STATUS:-0}\"\n",
	)
	return root, map[string]string{"CAPTURE_PATH": capture}, capture
}

func platSetupRun(t testing.TB, root string, arguments []string, env map[string]string) infratest.CmdResult {
	t.Helper()
	runner := filepath.Join(root, "third_party", "keroack", "infra", "tools", "cmd", "project", "setup.sh")
	args := make([]string, 0, len(arguments)+1)
	args = append(args, infratest.PosixPath(root))
	args = append(args, arguments...)
	return infratest.TryBash(t, infratest.CmdOptions{Dir: filepath.Dir(root), Env: env}, runner, args...)
}

func platSetupReadCapture(t testing.TB, capture string) []string {
	t.Helper()
	text := strings.TrimSuffix(infratest.ReadText(t, capture), "\x00")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\x00")
}

func TestHeavyPlatformSetupDefaultPythonAddsDeclaredTools(t *testing.T) {
	t.Parallel()
	root, env, capture := platSetupProject(t, t.TempDir(), "python-workspace", "", "rsync go")
	res := platSetupRun(t, root, []string{"install"}, env)
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	caps := append(slices.Clone(platSetupEveryProject), "go", "rsync")
	want := append([]string{"install"}, platSetupSelection(caps...)...)
	got := platSetupReadCapture(t, capture)
	if !slices.Equal(got, want) {
		t.Fatalf("captured args mismatch:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestHeavyPlatformSetupDefaultComposesOnlySelectedHostCapabilities(t *testing.T) {
	// The engine plans for the host it runs on; these selections are a Linux host's.
	if runtime.GOOS != "linux" {
		t.Skip("Linux host selections")
	}
	t.Parallel()
	cases := []struct {
		name         string
		starter      string
		platforms    string
		capabilities []string
		elsewhere    []string
	}{
		{
			name:      "dart-tui/linux-macos-windows",
			starter:   "dart-tui",
			platforms: "linux macos windows",
			elsewhere: []string{"macos", "windows"},
		},
		{
			name:         "flutter-app/web",
			starter:      "flutter-app",
			platforms:    "web",
			capabilities: []string{"chrome"},
		},
		{
			name:         "flutter-app/android-linux-web-windows",
			starter:      "flutter-app",
			platforms:    "android linux web windows",
			capabilities: []string{"android", "chrome", "flutter-native"},
			elsewhere:    []string{"windows"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, env, capture := platSetupProject(t, t.TempDir(), tc.starter, tc.platforms, "")
			res := platSetupRun(t, root, []string{"install"}, env)
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			sdk := "flutter"
			if tc.starter == "dart-tui" {
				sdk = "dart"
			}
			caps := append(slices.Clone(platSetupEveryProject), sdk)
			caps = append(caps, tc.capabilities...)
			want := append([]string{"install"}, platSetupSelection(caps...)...)
			got := platSetupReadCapture(t, capture)
			if !slices.Equal(got, want) {
				t.Fatalf("captured args mismatch:\ngot:  %v\nwant: %v", got, want)
			}
			for _, platform := range tc.elsewhere {
				wantMsg := fmt.Sprintf("Platform %s requires another native host.", platform)
				if !strings.Contains(res.Stderr, wantMsg) {
					t.Fatalf("expected %q in stderr:\n%s", wantMsg, res.Stderr)
				}
			}
		})
	}
}

func TestHeavyPlatformSetupExplicitSelectionBypassesProjectDefaults(t *testing.T) {
	t.Parallel()
	selections := []struct {
		name string
		args []string
	}{
		{name: "capability-separate", args: []string{"--capability", "chrome"}},
		{name: "capability-equals", args: []string{"--capability=flutter-native"}},
		{name: "flutter", args: []string{"flutter"}},
		{name: "all", args: []string{"all"}},
	}
	for _, tc := range selections {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, env, capture := platSetupProject(t, t.TempDir(), "flutter-app", "web", "")
			args := append([]string{"install"}, tc.args...)
			args = append(args, "--elevation", "never")
			res := platSetupRun(t, root, args, env)
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
			}
			got := platSetupReadCapture(t, capture)
			if !slices.Equal(got, args) {
				t.Fatalf("captured args mismatch:\ngot:  %v\nwant: %v", got, args)
			}
		})
	}
}

func TestHeavyPlatformSetupUnplannableProjectRefusesBeforeProvisioning(t *testing.T) {
	t.Parallel()
	for _, defect := range []string{"missing", "two-toolchains"} {
		t.Run(defect, func(t *testing.T) {
			t.Parallel()
			root, env, capture := platSetupProject(t, t.TempDir(), "flutter-app", "web", "")
			marker := filepath.Join(root, ".keroack", "project.toml")
			if defect == "missing" {
				if err := os.Remove(marker); err != nil {
					t.Fatalf("remove marker: %v", err)
				}
			} else {
				infratest.WriteText(t, filepath.Join(root, "go.mod"), "module setup_test\n")
			}
			before, beforeErr := os.ReadFile(marker)
			res := platSetupRun(t, root, []string{"install"}, env)
			if res.ExitCode == 0 {
				t.Fatalf("expected failure for %s\nstdout:\n%s\nstderr:\n%s", defect, res.Stdout, res.Stderr)
			}
			wantErr := "unable to plan the project"
			if defect == "missing" {
				wantErr = ".keroack/project.toml must be a regular, non-symlinked file"
			}
			if !strings.Contains(res.Stderr, wantErr) {
				t.Fatalf("expected %q in stderr:\n%s", wantErr, res.Stderr)
			}
			if _, err := os.Stat(capture); !os.IsNotExist(err) {
				t.Fatalf("expected no provisioning capture, stat err=%v", err)
			}
			after, afterErr := os.ReadFile(marker)
			if (beforeErr == nil) != (afterErr == nil) || !bytes.Equal(before, after) {
				t.Fatalf("marker file changed during failed install")
			}
		})
	}
}

// Stubs rendered before the consumer contract passed a kind and a profile first.
func TestHeavyPlatformSetupRefusesRetiredKindAndProfileForm(t *testing.T) {
	t.Parallel()
	root, env, capture := platSetupProject(t, t.TempDir(), "flutter-app", "web", "")
	res := platSetupRun(t, root, []string{"flutter-app", "dev-dart", "verify"}, env)
	if res.ExitCode == 0 {
		t.Fatalf("expected failure\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "unknown task: flutter-app") {
		t.Fatalf("expected unknown task diagnostic in stderr:\n%s", res.Stderr)
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Fatalf("expected no capture file, stat err=%v", err)
	}
}

func TestHeavyPlatformSetupInstallPreservesOptionsArgvAndStatus(t *testing.T) {
	t.Parallel()
	argCases := []struct {
		name     string
		args     []string
		linuxX64 bool
	}{
		{name: "elevation-equals", args: []string{"--elevation=never"}},
		{name: "root-spaces-elevation", args: []string{"--root", "jq=/sdk with spaces", "--elevation", "allow"}},
		{name: "jq-root-equals-repair", args: []string{"jq", "--root=jq=/sdk with spaces", "--repair-extraction-metadata"}},
		{name: "flutter-frozen", args: []string{"flutter", "--root", "flutter=/sdk", "--fresh-frozen-flutter", "--elevation=never"}, linuxX64: true},
		{name: "jq-root-quotes-backslash", args: []string{"jq", "--root", `jq=/sdk with spaces/'quote"trailing\`}},
	}
	statuses := []int{0, 7, 194}
	for _, ac := range argCases {
		for _, status := range statuses {
			subName := fmt.Sprintf("%s/status-%d", ac.name, status)
			t.Run(subName, func(t *testing.T) {
				if ac.linuxX64 && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
					t.Skip("Linux x64 frozen install")
				}
				t.Parallel()
				tmpDir := t.TempDir()
				root, env, capture := platSetupProject(t, tmpDir, "python-workspace", "", "")
				sdkPosix := infratest.PosixPath(filepath.Join(tmpDir, "sdk"))
				arguments := make([]string, len(ac.args))
				for i, a := range ac.args {
					arguments[i] = strings.ReplaceAll(a, "/sdk", sdkPosix)
				}
				env["INSTALL_STATUS"] = strconv.Itoa(status)
				res := platSetupRun(t, root, append([]string{"install"}, arguments...), env)
				if res.ExitCode != status {
					t.Fatalf("expected exit %d, got %d\nstderr:\n%s", status, res.ExitCode, res.Stderr)
				}
				want := []string{"install"}
				if strings.HasPrefix(arguments[0], "--") {
					want = append(want, platSetupSelection(platSetupEveryProject...)...)
				}
				want = append(want, arguments...)
				got := platSetupReadCapture(t, capture)
				if !slices.Equal(got, want) {
					t.Fatalf("captured args mismatch:\ngot:  %v\nwant: %v", got, want)
				}
			})
		}
	}
}

func TestHeavyPlatformSetupHelpListsInstallWithoutRetiredProtocol(t *testing.T) {
	t.Parallel()
	root, env, capture := platSetupProject(t, t.TempDir(), "python-workspace", "", "")
	res := platSetupRun(t, root, []string{"help"}, env)
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	foundInstall := false
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "install ") {
			foundInstall = true
			break
		}
	}
	if !foundInstall {
		t.Fatalf("expected install entry in help stdout:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "<task>") {
		t.Fatalf("expected <task> in help stdout:\n%s", res.Stdout)
	}
	for _, retired := range []string{"profile", "KIND"} {
		if strings.Contains(res.Stdout, retired) {
			t.Fatalf("did not expect retired term %q in help stdout:\n%s", retired, res.Stdout)
		}
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Fatalf("expected no capture file for help, stat err=%v", err)
	}
}

func TestHeavyPlatformSetupInstallRequiresTrustedTaskFilesBeforePlanning(t *testing.T) {
	t.Parallel()
	relatives := []string{"install.sh", "provision/packages.sh", "scaffold/templates/registry.toml"}
	defects := []string{"missing", "symlink"}
	for _, defect := range defects {
		for _, relative := range relatives {
			t.Run(defect+"/"+relative, func(t *testing.T) {
				t.Parallel()
				tmpDir := t.TempDir()
				root, env, capture := platSetupProject(t, tmpDir, "python-workspace", "", "")
				targetPath := filepath.Join(root, "third_party", "keroack", "infra", filepath.FromSlash(relative))
				if err := os.Remove(targetPath); err != nil {
					t.Fatalf("remove %s: %v", targetPath, err)
				}
				if defect == "symlink" {
					untrusted := filepath.Join(tmpDir, "untrusted file")
					infratest.WriteText(t, untrusted, "exit 77\n")
					if err := os.Symlink(untrusted, targetPath); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				}
				res := platSetupRun(t, root, []string{"install"}, env)
				if res.ExitCode == 0 {
					t.Fatalf("expected failure for %s %s", defect, relative)
				}
				want := relative + " must be a regular, non-symlinked file"
				if !strings.Contains(res.Stderr, want) {
					t.Fatalf("expected %q in stderr:\n%s", want, res.Stderr)
				}
				if _, err := os.Stat(capture); !os.IsNotExist(err) {
					t.Fatalf("expected no capture file, stat err=%v", err)
				}
			})
		}
	}
}

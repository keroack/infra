package strategy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

type androidSDKCall struct {
	name string
	args []string
	env  []string
}

func TestInstallAndroidSDKComponentsRunsTheManagedAndroidCLI(t *testing.T) {
	platforms := []string{hostPlatform()}
	if !hostIsWindows() {
		platforms = append(platforms, "windows-x64")
	}
	for _, platformID := range platforms {
		t.Run(platformID, func(t *testing.T) {
			production, pkg, roots, sdkRoot, cliRoot := androidSDKFixture(t, platformID)
			var calls []androidSDKCall
			production.Run = func(name string, args []string, env []string) (CommandResult, error) {
				calls = append(calls, androidSDKCall{name: name, args: append([]string{}, args...), env: append([]string{}, env...)})
				writeInstalledAndroidComponents(t, sdkRoot, platformID)
				return CommandResult{}, nil
			}

			if err := production.installAndroidSDKComponents(pkg, platformID, roots, sdkRoot); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 {
				t.Fatalf("got %d Android CLI calls, want 1", len(calls))
			}
			cli := "android-cli"
			if strings.HasPrefix(platformID, "windows-") {
				cli += ".exe"
			}
			call := calls[0]
			if want := filepath.Join(cliRoot, cli); call.name != want {
				t.Fatalf("executes %q, want the managed Android CLI %q", call.name, want)
			}
			wantArgs := []string{"--sdk=" + sdkRoot, "--no-metrics", "sdk", "install",
				"build-tools/36.0.0", "platforms/android-37.2", "ndk/30.0.16248370"}
			if !reflect.DeepEqual(call.args, wantArgs) {
				t.Fatalf("args = %#v, want %#v", call.args, wantArgs)
			}
			home := androidUserHome(t, call.env)
			wantEnvironment := []string{"ANDROID_HOME=" + sdkRoot, "ANDROID_SDK_ROOT=" + sdkRoot, "ANDROID_USER_HOME=" + home}
			if !reflect.DeepEqual(call.env, wantEnvironment) {
				t.Fatalf("environment = %#v, want %#v", call.env, wantEnvironment)
			}
			// The CLI unpacks its runtime and keeps its settings in its user home: a private one
			// goes with the run.
			if _, err := os.Lstat(home); !os.IsNotExist(err) {
				t.Fatalf("the Android CLI's user home stayed: %v", err)
			}
		})
	}
}

func TestInstallAndroidSDKComponentsStopsWhenTheCLIFails(t *testing.T) {
	platformID := hostPlatform()
	production, pkg, roots, sdkRoot, _ := androidSDKFixture(t, platformID)
	var home string
	production.Run = func(_ string, _ []string, env []string) (CommandResult, error) {
		home = androidUserHome(t, env)
		return CommandResult{ExitCode: 7, Stderr: "network unreachable"}, nil
	}

	err := production.installAndroidSDKComponents(pkg, platformID, roots, sdkRoot)
	if err == nil || !strings.Contains(err.Error(), "install Android SDK components: android sdk install failed: network unreachable") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, statErr := os.Lstat(home); !os.IsNotExist(statErr) {
		t.Fatalf("the Android CLI's user home stayed: %v", statErr)
	}
}

func androidUserHome(t *testing.T, env []string) string {
	t.Helper()
	for _, entry := range env {
		if home, ok := strings.CutPrefix(entry, "ANDROID_USER_HOME="); ok && home != "" {
			return home
		}
	}
	t.Fatalf("the Android CLI ran without its own user home: %#v", env)
	return ""
}

func TestAndroidSDKReadyChecksVersionsExecutablesAndPhysicalPaths(t *testing.T) {
	platformID := hostPlatform()
	production, pkg, roots, sdkRoot, _ := androidSDKFixture(t, platformID)
	writeInstalledAndroidComponents(t, sdkRoot, platformID)

	ready, detail := production.androidSDKReady(pkg, platformID, roots, sdkRoot)
	if !ready {
		t.Fatalf("complete SDK was not ready: %s", detail)
	}
	writeAndroidFile(t, filepath.Join(sdkRoot, "build-tools", "36.0.0", "source.properties"), "Pkg.Revision = 35.0.0\n", 0o644)
	ready, detail = production.androidSDKReady(pkg, platformID, roots, sdkRoot)
	if ready || !strings.Contains(detail, "expected Pkg.Revision=36.0.0") {
		t.Fatalf("mismatched build tools returned ready=%t detail=%q", ready, detail)
	}

	writeAndroidFile(t, filepath.Join(sdkRoot, "build-tools", "36.0.0", "source.properties"), "Pkg.Revision = 36.0.0\n", 0o644)
	aapt := filepath.Join(sdkRoot, "build-tools", "36.0.0", "aapt2")
	wantFailure := "not executable"
	if hostIsWindows() {
		aapt += ".exe"
		if err := os.Remove(aapt); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(aapt, 0o755); err != nil {
			t.Fatal(err)
		}
		wantFailure = "unsafe executable file"
	} else if err := os.Chmod(aapt, 0o644); err != nil {
		t.Fatal(err)
	}
	ready, detail = production.androidSDKReady(pkg, platformID, roots, sdkRoot)
	if ready || !strings.Contains(detail, wantFailure) {
		t.Fatalf("non-executable build tool returned ready=%t detail=%q", ready, detail)
	}

	if err := os.Remove(aapt); err != nil {
		t.Fatal(err)
	}
	writeAndroidFile(t, aapt, "aapt", 0o755)
	properties := filepath.Join(sdkRoot, "ndk", "30.0.16248370", "source.properties")
	if err := os.Remove(properties); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sdkRoot, "platform-tools", "source.properties"), properties); err != nil {
		t.Fatal(err)
	}
	ready, detail = production.androidSDKReady(pkg, platformID, roots, sdkRoot)
	if ready || !strings.Contains(detail, "unsafe executable file") {
		t.Fatalf("symlinked properties returned ready=%t detail=%q", ready, detail)
	}
}

func TestAndroidComponentContractBindsArtifactRevisions(t *testing.T) {
	production, pkg, _, _, _ := androidSDKFixture(t, "linux-x64")
	artifact := production.Catalog.Artifacts["android-command-line-tools-linux-x64"]
	artifact.Version = "15859901"
	production.Catalog.Artifacts[artifact.ID] = artifact

	_, err := production.androidComponentContract(pkg, "linux-x64")
	if err == nil || !strings.Contains(err.Error(), "artifacts do not match") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRepositoryAndroidComponentContractIsComplete(t *testing.T) {
	repository, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	production := &Production{Catalog: repository}
	pkg := repository.Packages["android"]
	expected := map[string]string{}
	for _, value := range pkg.Probe.Expected {
		expected[value.Name] = value.Value
	}
	for _, platformID := range []string{"linux-x64", "macos-arm64", "windows-x64"} {
		components, contractErr := production.androidComponentContract(pkg, platformID)
		if contractErr != nil {
			t.Fatalf("%s: %v", platformID, contractErr)
		}
		if components.buildTools != expected["build-tools"] || components.platformAPI != expected["platform-api"] || components.ndk != expected["ndk"] {
			t.Fatalf("%s has unexpected Android component contract: %#v", platformID, components)
		}
	}
}

func androidSDKFixture(t *testing.T, platformID string) (*Production, catalog.Package, map[string]string, string, string) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "managed roots with spaces")
	sdkRoot := filepath.Join(base, "android sdk")
	cliRoot := filepath.Join(base, "android cli")
	commandRoot, platformRoot := "cmdline-tools", "platform-tools"
	commandArtifactID := "android-command-line-tools-" + platformID
	platformArtifactID := "android-platform-tools-" + platformID
	cliArtifactID := "android-cli-" + platformID
	androidRootUnit, cliRootUnit := "android", "android-cli"
	manager, adb, cli := "sdkmanager", "adb", "android-cli"
	if strings.HasPrefix(platformID, "windows-") {
		manager, adb, cli = "sdkmanager.bat", "adb.exe", "android-cli.exe"
	}
	cat := &catalog.Catalog{
		RootUnits: map[string]catalog.RootUnit{
			"android":     {ID: "android", Exception: "android-sdk"},
			"android-cli": {ID: "android-cli"},
		},
		Artifacts: map[string]catalog.Artifact{
			commandArtifactID: {
				ID: commandArtifactID, Platform: platformID, Version: "15859902", ArchiveRootName: &commandRoot,
			},
			platformArtifactID: {
				ID: platformArtifactID, Platform: platformID, Version: "37.0.0", ArchiveRootName: &platformRoot,
			},
			cliArtifactID: {
				ID: cliArtifactID, Platform: platformID, Version: "1.0.16625370", InstalledExecutable: &cli,
			},
		},
		Packages: map[string]catalog.Package{
			"android-cli": {ID: "android-cli", Platforms: []string{platformID}, Pin: ptr("1.0.16625370"), RootUnit: &cliRootUnit, Artifacts: []string{cliArtifactID}},
		},
	}
	pkg := catalog.Package{
		ID:           "android",
		Strategy:     "component-set",
		RootUnit:     &androidRootUnit,
		Artifacts:    []string{commandArtifactID, platformArtifactID},
		Dependencies: []string{"android-cli"},
		Agreements:   []string{"android-sdk-license"},
		Probe: catalog.Probe{
			Kind:       "android-sdk",
			Executable: "cmdline-tools/latest/bin/sdkmanager",
			Expected: []catalog.ProbeExpected{
				{Name: "build-tools", Value: "36.0.0"},
				{Name: "command-line-tools", Value: "22.0"},
				{Name: "command-line-tools-revision", Value: "15859902"},
				{Name: "ndk", Value: "30.0.16248370"},
				{Name: "platform-api", Value: "37.2"},
				{Name: "platform-tools", Value: "37.0.0"},
			},
		},
	}
	pkg.Pin = ptr("30.0.16248370")
	pkg = validTestPackage(pkg, platformID)
	cat.Packages[pkg.ID] = pkg
	writeAndroidFile(t, filepath.Join(sdkRoot, "cmdline-tools", "latest", "bin", manager), "launcher", 0o755)
	writeAndroidFile(t, filepath.Join(sdkRoot, "cmdline-tools", "latest", "source.properties"), "Pkg.Revision = 22.0\n", 0o644)
	writeAndroidFile(t, filepath.Join(sdkRoot, "platform-tools", adb), "adb", 0o755)
	writeAndroidFile(t, filepath.Join(sdkRoot, "platform-tools", "source.properties"), "Pkg.Revision = 37.0.0\n", 0o644)
	writeAndroidFile(t, filepath.Join(cliRoot, cli), "android cli", 0o755)
	return &Production{Catalog: cat, Layout: Layout{PlatformOS: strings.Split(platformID, "-")[0]}}, pkg, map[string]string{
		"android":     sdkRoot,
		"android-cli": cliRoot,
	}, sdkRoot, cliRoot
}

func writeInstalledAndroidComponents(t *testing.T, sdkRoot, platformID string) {
	t.Helper()
	aapt, ndkBuild := "aapt2", "ndk-build"
	if strings.HasPrefix(platformID, "windows-") {
		aapt, ndkBuild = "aapt2.exe", "ndk-build.cmd"
	}
	writeAndroidFile(t, filepath.Join(sdkRoot, "build-tools", "36.0.0", aapt), "aapt", 0o755)
	writeAndroidFile(t, filepath.Join(sdkRoot, "build-tools", "36.0.0", "source.properties"), "Pkg.Revision = 36.0.0\n", 0o644)
	writeAndroidFile(t, filepath.Join(sdkRoot, "platforms", "android-37.2", "android.jar"), "jar", 0o644)
	writeAndroidFile(t, filepath.Join(sdkRoot, "platforms", "android-37.2", "source.properties"), "AndroidVersion.ApiLevel = 37.2\n", 0o644)
	writeAndroidFile(t, filepath.Join(sdkRoot, "ndk", "30.0.16248370", ndkBuild), "ndk", 0o755)
	writeAndroidFile(t, filepath.Join(sdkRoot, "ndk", "30.0.16248370", "source.properties"), "Pkg.Revision = 30.0.16248370\n", 0o644)
}

func writeAndroidFile(t *testing.T, name, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

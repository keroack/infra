package strategy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsFlutterReadinessRequiresRegisteredCompleteToolchain(t *testing.T) {
	directory := t.TempDir()
	installation := filepath.Join(directory, "VS Build Tools")
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &Production{NativeDestination: func(string) (string, error) { return directory, nil }}
	p.LookPath = func(string) (string, error) { return "/unrelated/msbuild", nil }
	complete := false
	p.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded native probe")
		}
		body, err := json.Marshal([]map[string]any{{"installationPath": installation, "isComplete": complete, "isLaunchable": true}})
		return CommandResult{Stdout: string(body)}, err
	}
	if p.windowsFlutterNativeReady("windows-x64") {
		t.Fatal("PATH-only MSBuild was accepted")
	}
	write(filepath.Join(directory, "Microsoft Visual Studio", "Installer", "vswhere.exe"))
	write(filepath.Join(installation, "VC", "Auxiliary", "Build", "Microsoft.VCToolsVersion.default.txt"))
	if err := os.WriteFile(filepath.Join(installation, "VC", "Auxiliary", "Build", "Microsoft.VCToolsVersion.default.txt"), []byte("14.50.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cl.exe", "link.exe"} {
		write(filepath.Join(installation, "VC", "Tools", "MSVC", "14.50.0", "bin", "Hostx64", "x64", name))
	}
	write(filepath.Join(installation, "Common7", "IDE", "CommonExtensions", "Microsoft", "CMake", "CMake", "bin", "cmake.exe"))
	if p.windowsFlutterNativeReady("windows-x64") {
		t.Fatal("incomplete registration was accepted")
	}
	complete = true
	if p.windowsFlutterNativeReady("windows-x64") {
		t.Fatal("missing Windows SDK was accepted")
	}
	for _, path := range []string{"Include/10.0.1/um/Windows.h", "Lib/10.0.1/um/x64/kernel32.lib", "Lib/10.0.1/ucrt/x64/ucrt.lib"} {
		write(filepath.Join(directory, "Windows Kits", "10", filepath.FromSlash(path)))
	}
	if !p.windowsFlutterNativeReady("windows-x64") {
		t.Fatal("complete registered native toolchain was rejected")
	}
}

func TestMacOSFlutterReadinessRequiresUsableXcodeAndSDK(t *testing.T) {
	directory := t.TempDir()
	clang := filepath.Join(directory, "clang")
	if err := os.WriteFile(clang, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	sdk := filepath.Join(directory, "MacOSX.sdk")
	p := &Production{LookPath: func(name string) (string, error) { return name, nil }}
	xcodeUsable := false
	p.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded native probe")
		}
		switch name {
		case "xcodebuild":
			if !xcodeUsable {
				return CommandResult{ExitCode: 1}, nil
			}
			return CommandResult{Stdout: "Xcode 26.0\nBuild version fixture"}, nil
		case "xcrun":
			if args[0] == "--find" {
				return CommandResult{Stdout: clang}, nil
			}
			return CommandResult{Stdout: sdk}, nil
		case "pod":
			return CommandResult{Stdout: "1.16.2\n"}, nil
		}
		return CommandResult{ExitCode: 1}, nil
	}
	if p.macOSFlutterNativeReady() {
		t.Fatal("unusable xcodebuild was accepted")
	}
	xcodeUsable = true
	if p.macOSFlutterNativeReady() {
		t.Fatal("missing SDK was accepted")
	}
	if err := os.Mkdir(sdk, 0o755); err != nil {
		t.Fatal(err)
	}
	if !p.macOSFlutterNativeReady() {
		t.Fatal("usable Xcode toolchain rejected")
	}
}

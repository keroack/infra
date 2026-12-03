package strategy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (p *Production) nativeProbe(executable string, arguments ...string) (string, bool) {
	if p.RunProbe == nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := p.RunProbe(ctx, executable, arguments)
	return strings.TrimSpace(result.Stdout), err == nil && result.ExitCode == 0
}

func (p *Production) macOSFlutterNativeReady() bool {
	xcode, xcodeErr := p.LookPath("xcodebuild")
	xcrun, xcrunErr := p.LookPath("xcrun")
	pod, podErr := p.LookPath("pod")
	if xcodeErr != nil || xcrunErr != nil || podErr != nil {
		return false
	}
	version, ok := p.nativeProbe(xcode, "-version")
	if !ok || !strings.HasPrefix(version, "Xcode ") {
		return false
	}
	compiler, ok := p.nativeProbe(xcrun, "--find", "clang")
	if !ok || !filepath.IsAbs(compiler) || !physicalFile(compiler) {
		return false
	}
	sdk, ok := p.nativeProbe(xcrun, "--sdk", "macosx", "--show-sdk-path")
	if !ok || !filepath.IsAbs(sdk) {
		return false
	}
	if info, err := os.Stat(sdk); err != nil || !info.IsDir() {
		return false
	}
	version, ok = p.nativeProbe(pod, "--version")
	return ok && len(version) > 0 && version[0] >= '0' && version[0] <= '9'
}

func (p *Production) windowsFlutterNativeReady(platformID string) bool {
	if platformID != "windows-x64" || p.NativeDestination == nil {
		return false
	}
	programFiles, err := p.NativeDestination("windows-program-files-x86")
	if err != nil || !filepath.IsAbs(programFiles) {
		return false
	}
	vswhere := filepath.Join(programFiles, "Microsoft Visual Studio", "Installer", "vswhere.exe")
	if !physicalFile(vswhere) {
		return false
	}
	for _, workload := range []string{"Microsoft.VisualStudio.Workload.VCTools", "Microsoft.VisualStudio.Workload.NativeDesktop"} {
		output, ok := p.nativeProbe(vswhere, "-format", "json", "-products", "*", "-utf8", "-latest", "-version", "[17.0,)", "-requires", workload, "Microsoft.VisualStudio.Component.VC.Tools.x86.x64", "Microsoft.VisualStudio.Component.VC.CMake.Project")
		if !ok {
			continue
		}
		var installations []struct {
			Path       string `json:"installationPath"`
			Complete   bool   `json:"isComplete"`
			Launchable bool   `json:"isLaunchable"`
			Reboot     bool   `json:"isRebootRequired"`
		}
		if json.Unmarshal([]byte(output), &installations) != nil || len(installations) != 1 {
			continue
		}
		installation := installations[0]
		if !installation.Complete || !installation.Launchable || installation.Reboot || !filepath.IsAbs(installation.Path) {
			continue
		}
		version, err := readBoundedPhysicalNativeFile(filepath.Join(installation.Path, "VC", "Auxiliary", "Build", "Microsoft.VCToolsVersion.default.txt"), 128)
		toolVersion := strings.TrimSpace(string(version))
		if err != nil || toolVersion == "" || !safeNativeToken(toolVersion) || strings.ContainsAny(toolVersion, `/\`) {
			continue
		}
		compilerRoot := filepath.Join(installation.Path, "VC", "Tools", "MSVC", toolVersion, "bin", "Hostx64", "x64")
		if !physicalFile(filepath.Join(compilerRoot, "cl.exe")) || !physicalFile(filepath.Join(compilerRoot, "link.exe")) || !physicalFile(filepath.Join(installation.Path, "Common7", "IDE", "CommonExtensions", "Microsoft", "CMake", "CMake", "bin", "cmake.exe")) {
			continue
		}
		sdkRoot := filepath.Join(programFiles, "Windows Kits", "10")
		versions, err := os.ReadDir(filepath.Join(sdkRoot, "Include"))
		if err != nil {
			continue
		}
		for _, version := range versions {
			if version.IsDir() && strings.HasPrefix(version.Name(), "10.") && physicalFile(filepath.Join(sdkRoot, "Include", version.Name(), "um", "Windows.h")) && physicalFile(filepath.Join(sdkRoot, "Lib", version.Name(), "um", "x64", "kernel32.lib")) && physicalFile(filepath.Join(sdkRoot, "Lib", version.Name(), "ucrt", "x64", "ucrt.lib")) {
				return true
			}
		}
	}
	return false
}

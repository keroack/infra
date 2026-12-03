package host

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/keroack/infra/provision/internal/platform"
)

const (
	LinuxX64     = "linux-x64"
	LinuxArm64   = "linux-arm64"
	MacosX64     = "macos-x64"
	MacosArm64   = "macos-arm64"
	WindowsX64   = "windows-x64"
	WindowsArm64 = "windows-arm64"
)

func ArtifactName(platformID string) (string, error) {
	os, architecture, _ := strings.Cut(platformID, "-")
	policy, err := platform.ForOS(platform.OS(os))
	if err != nil || !platform.Architecture(architecture).Valid() {
		return "", fmt.Errorf("unsupported trampoline platform: %s", platformID)
	}
	return "keroack-provision-" + platformID + policy.ExecutableSuffix, nil
}

func Detect(goos, goarch string) (string, error) {
	os, validOS := platform.NativeOS(goos)
	architecture, validArchitecture := platform.NativeArchitecture(goarch)
	if !validOS || !validArchitecture {
		return "", fmt.Errorf("unsupported host platform: %s/%s", goos, goarch)
	}
	return string(os) + "-" + string(architecture), nil
}

func Native() (string, error) {
	return Detect(runtime.GOOS, runtime.GOARCH)
}

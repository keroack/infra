package platform

type OS string

const (
	Linux   OS = "linux"
	MacOS   OS = "macos"
	Windows OS = "windows"
)

type Architecture string

const (
	X64   Architecture = "x64"
	ARM64 Architecture = "arm64"
)

func (a Architecture) Valid() bool {
	return a == X64 || a == ARM64
}

func NativeOS(goos string) (OS, bool) {
	os, ok := map[string]OS{"linux": Linux, "darwin": MacOS, "windows": Windows}[goos]
	return os, ok
}

func NativeArchitecture(goarch string) (Architecture, bool) {
	architecture, ok := map[string]Architecture{"amd64": X64, "arm64": ARM64}[goarch]
	return architecture, ok
}

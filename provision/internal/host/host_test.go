package host

import (
	"runtime"
	"testing"
)

func TestDetectSupportedPlatforms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		goos, goarch, want, artifact string
	}{
		{"linux", "amd64", "linux-x64", "keroack-provision-linux-x64"},
		{"linux", "arm64", "linux-arm64", "keroack-provision-linux-arm64"},
		{"darwin", "amd64", "macos-x64", "keroack-provision-macos-x64"},
		{"darwin", "arm64", "macos-arm64", "keroack-provision-macos-arm64"},
		{"windows", "amd64", "windows-x64", "keroack-provision-windows-x64.exe"},
		{"windows", "arm64", "windows-arm64", "keroack-provision-windows-arm64.exe"},
	}
	for i, id := range []string{LinuxX64, LinuxArm64, MacosX64, MacosArm64, WindowsX64, WindowsArm64} {
		if id != cases[i].want {
			t.Fatalf("constant %d: got %q want %q", i, id, cases[i].want)
		}
	}
	for _, test := range cases {
		got, err := Detect(test.goos, test.goarch)
		if err != nil {
			t.Fatalf("%s/%s: %v", test.goos, test.goarch, err)
		}
		if got != test.want {
			t.Fatalf("%s/%s: got %s want %s", test.goos, test.goarch, got, test.want)
		}
		name, err := ArtifactName(got)
		if err != nil {
			t.Fatal(err)
		}
		if name != test.artifact {
			t.Fatalf("%s: got artifact %q want %q", got, name, test.artifact)
		}
	}
}

func TestDetectRejectsUnlisted(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ goos, goarch string }{
		{"linux", "386"}, {"freebsd", "amd64"}, {"macos", "arm64"},
		{"linux", "x64"}, {"Linux", "amd64"}, {"windows", "ARM64"},
		{"", "amd64"}, {"linux", ""}, {"linux/amd64", ""},
	} {
		got, err := Detect(test.goos, test.goarch)
		want := "unsupported host platform: " + test.goos + "/" + test.goarch
		if got != "" || err == nil || err.Error() != want {
			t.Fatalf("Detect(%q, %q) = %q, %v; want empty and %q", test.goos, test.goarch, got, err, want)
		}
	}
}

func TestArtifactNameRejectsUnsupportedIDs(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", "linux", "freebsd-x64", "darwin-arm64", "linux-amd64", "linux-386", "linux-x64-extra", "windows-x64.exe", "Linux-x64", "windows-", "-arm64"} {
		got, err := ArtifactName(id)
		want := "unsupported trampoline platform: " + id
		if got != "" || err == nil || err.Error() != want {
			t.Fatalf("ArtifactName(%q) = %q, %v; want empty and %q", id, got, err, want)
		}
	}
}

func TestNativeDetectsRuntimePlatform(t *testing.T) {
	t.Parallel()
	want, wantErr := Detect(runtime.GOOS, runtime.GOARCH)
	got, err := Native()
	if got != want || (err == nil) != (wantErr == nil) || err != nil && err.Error() != wantErr.Error() {
		t.Fatalf("Native() = %q, %v; want %q, %v", got, err, want, wantErr)
	}
}

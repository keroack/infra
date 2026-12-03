package platform

import "testing"

func TestExecutableSuffixForOS(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		os     OS
		suffix string
	}{
		{Linux, ""}, {MacOS, ""}, {Windows, ".exe"},
	} {
		t.Run(string(test.os), func(t *testing.T) {
			policy, err := ForOS(test.os)
			if err != nil || policy.ExecutableSuffix != test.suffix {
				t.Fatalf("ForOS(%q) = %+v, %v; want suffix %q", test.os, policy, err, test.suffix)
			}
		})
	}
}

func TestForOSRejectsUnknownValues(t *testing.T) {
	t.Parallel()
	for _, os := range []OS{"", "darwin", "freebsd", "Linux", "windows-x64"} {
		policy, err := ForOS(os)
		if policy != (Policy{}) || err == nil {
			t.Fatalf("ForOS(%q) = %+v, %v; want no policy and rejection", os, policy, err)
		}
	}
}

func TestScalarNativeAliases(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		native string
		want   OS
	}{
		{"linux", Linux}, {"darwin", MacOS}, {"windows", Windows},
		{"macos", ""}, {"freebsd", ""}, {"", ""},
	} {
		got, ok := NativeOS(test.native)
		if got != test.want || ok != (test.want != "") {
			t.Fatalf("NativeOS(%q) = %q, %v; want %q", test.native, got, ok, test.want)
		}
	}
	for _, test := range []struct {
		native string
		want   Architecture
	}{
		{"amd64", X64}, {"arm64", ARM64}, {"x64", ""}, {"386", ""}, {"", ""},
	} {
		got, ok := NativeArchitecture(test.native)
		if got != test.want || ok != (test.want != "") || got.Valid() != ok {
			t.Fatalf("NativeArchitecture(%q) = %q, %v; want %q", test.native, got, ok, test.want)
		}
	}
}

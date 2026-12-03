package platform

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTargetLexicalPathsAndNativeRootsRemainDistinct(t *testing.T) {
	for _, row := range []struct {
		os                 OS
		parts              []string
		joined, separator  string
		absolute, relative []string
	}{
		{Linux, []string{"/a/", "..", "b"}, "/b", ":", []string{"/a", "/a\n"}, []string{"a", `C:\a`, `\\server\share`}},
		{MacOS, []string{"/a/", "..", "b"}, "/b", ":", []string{"/a", "/a\n"}, []string{"a", `C:\a`, `\\server\share`}},
		{Windows, []string{`C:/a/`, "..", "b"}, `C:/a/\..\b`, ";", []string{`C:\a`, `C:/a`, `\\server\share`, "C:/a\n"}, []string{"a", "/a", `C:a`, `\a`}},
	} {
		t.Run(string(row.os), func(t *testing.T) {
			policy, err := ForOS(row.os)
			if err != nil {
				t.Fatal(err)
			}
			if got := policy.JoinPath(row.parts...); got != row.joined || policy.PathListSeparator != row.separator {
				t.Fatalf("joined = %q, separator = %q; want %q, %q", got, policy.PathListSeparator, row.joined, row.separator)
			}
			for _, value := range row.absolute {
				if !policy.LexicalAbsolute(value) {
					t.Errorf("not lexically absolute: %q", value)
				}
				if want := !strings.HasSuffix(value, "\n"); policy.AbsolutePath(value) != want {
					t.Errorf("root control-character validation changed: %q", value)
				}
			}
			for _, value := range row.relative {
				if policy.LexicalAbsolute(value) || policy.AbsolutePath(value) {
					t.Errorf("absolute: %q", value)
				}
			}
			native, _ := NativeOS(runtime.GOOS)
			if policy.Native != (row.os == native) {
				t.Fatalf("native = %v on %s", policy.Native, runtime.GOOS)
			}
		})
	}
	policy, _ := ForOS(Windows)
	if got, err := policy.RootPath("python", `C:\a\.\b`); err != nil || got != filepath.Clean(`C:\a\.\b`) {
		t.Fatalf("Windows root native cleaning = %q, %v", got, err)
	}
}

func TestRootSyntaxKeepsUnknownTargetFallback(t *testing.T) {
	for _, target := range []string{"", "plan9-x64", "linux-s390x", "macos-unknown", "windows", "windows-s390x"} {
		policy := RootSyntax(target)
		windows := target == "windows" || target == "windows-s390x"
		if policy.AbsolutePath(`C:\cache`) != windows || policy.AbsolutePath("/cache") == windows {
			t.Fatalf("%q root syntax changed", target)
		}
	}
}

func TestWithinReadsEachTargetsSpelling(t *testing.T) {
	for _, row := range []struct {
		os         OS
		path, root string
		want       bool
	}{
		{Linux, "/a/b", "/a", true},
		{Linux, "/a", "/a/", true},
		{Linux, "/ab", "/a", false},
		{Linux, "/x", "/", true},
		{MacOS, "/a", "/a/b", false},
		{Windows, `c:/A/b`, `C:\a`, true},
		{Windows, `C:\ab`, `C:\a`, false},
		{Windows, `D:\x`, `D:\`, true},
	} {
		policy, err := ForOS(row.os)
		if err != nil {
			t.Fatal(err)
		}
		if got := policy.Within(row.path, row.root); got != row.want {
			t.Errorf("%s: %q within %q = %v, want %v", row.os, row.path, row.root, got, row.want)
		}
	}
}

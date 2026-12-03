package strategy

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPublisherSelectionDoesNotChangeLayout(t *testing.T) {
	home := t.TempDir()
	facts := PathFacts{Home: home, LocalAppData: filepath.Join(home, "local")}
	for _, platform := range []string{"linux-x64", "macos-arm64", "windows-x64"} {
		before, err := ResolveLayout(platform, facts)
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{"", "true"} {
			env := map[string]string{"GITHUB_ENV": filepath.Join(home, "env"), "GITHUB_PATH": filepath.Join(home, "path")}
			want := PublisherUser
			if marker != "" {
				env["GITHUB_ACTIONS"] = marker
				want = PublisherGitHub
			}
			target, err := ResolvePublisher(env, false)
			if err != nil || target != want {
				t.Fatalf("publisher selection: %v %v", target, err)
			}
			t.Setenv("GITHUB_ACTIONS", marker)
			t.Setenv("RUNNER_OS", "irrelevant")
			t.Setenv("RUNNER_TOOL_CACHE", "relative")
			t.Setenv("KEROACK_PROVISION_CONTEXT", "container-linux")
			after, err := ResolveLayout(platform, facts)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("runtime markers changed %s layout: %#v %v", platform, after, err)
			}
		}
	}
}

func TestPublisherRejectsInvalidGitHubConfiguration(t *testing.T) {
	dir := t.TempDir()
	for _, env := range []map[string]string{
		{"GITHUB_ACTIONS": "false"},
		{"GITHUB_ACTIONS": "true"},
		{"GITHUB_ACTIONS": "true", "GITHUB_ENV": "relative", "GITHUB_PATH": filepath.Join(dir, "path")},
		{"GITHUB_ACTIONS": "true", "GITHUB_ENV": dir, "GITHUB_PATH": filepath.Join(dir, "path")},
		{"GITHUB_ACTIONS": "true", "GITHUB_ENV": filepath.Join(dir, "same"), "GITHUB_PATH": filepath.Join(dir, "same")},
	} {
		if _, err := ResolvePublisher(env, false); err == nil {
			t.Fatalf("invalid GitHub configuration accepted: %#v", env)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("publisher preflight changed destinations: %v %v", entries, err)
	}
}

func TestDownloadCacheOverrideAppliesToEveryPlatform(t *testing.T) {
	dir := t.TempDir()
	want := filepath.Join(dir, "shared cache")
	for _, platform := range []string{"linux-x64", "macos-arm64", "windows-x64"} {
		t.Setenv("KEROACK_DOWNLOAD_CACHE", want)
		layout, err := ResolveLayout(platform, PathFacts{Home: dir, LocalAppData: filepath.Join(dir, "local")})
		if err != nil || layout.Cache != want {
			t.Fatalf("%s cache override: %q %v", platform, layout.Cache, err)
		}
		t.Setenv("KEROACK_DOWNLOAD_CACHE", "relative")
		if _, err := ResolveLayout(platform, PathFacts{Home: dir, LocalAppData: filepath.Join(dir, "local")}); err == nil {
			t.Fatalf("%s accepted relative cache override", platform)
		}
	}
}

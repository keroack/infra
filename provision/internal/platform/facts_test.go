package platform

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestFactsFromEnvironmentEchoesEnvironmentLocations(t *testing.T) {
	base := filepath.Join(t.TempDir(), "env facts with spaces")
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(base, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	facts := FactsFromEnvironment()
	if runtime.GOOS != "windows" && facts.Home != filepath.Join(base, "home") {
		t.Fatalf("HOME was not echoed: %q", facts.Home)
	}
	if facts.XDGDataHome != filepath.Join(base, "data") ||
		facts.XDGStateHome != filepath.Join(base, "state") ||
		facts.XDGCacheHome != filepath.Join(base, "cache") ||
		facts.XDGConfigHome != filepath.Join(base, "config") {
		t.Fatalf("environment locations were not echoed: %#v", facts)
	}
	// The collected facts drive layout resolution end to end, spaces included.
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	layout, err := ResolveLayout("linux-x64", facts)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "state", "keroack", "infra"); layout.State != want {
		t.Fatalf("state root from native facts: %q; want %q", layout.State, want)
	}
}

func TestFactsFromEnvironmentFallsBackToTheUserHomeDirectory(t *testing.T) {
	t.Setenv("HOME", "")
	facts := FactsFromEnvironment()
	// On the Windows build the Profile Known Folder already named the home.
	if runtime.GOOS != "windows" && facts.Home != "" {
		t.Fatalf("empty HOME manufactured a home: %#v", facts)
	}
}

func TestFactsFromEnvironmentInventsNoForeignFolders(t *testing.T) {
	// Ambient Windows environment spellings must not stand in for the Windows
	// build's Known Folders: on a Unix host they describe no native folder.
	t.Setenv("USERPROFILE", filepath.Join(t.TempDir(), "profile"))
	t.Setenv("LOCALAPPDATA", filepath.Join(t.TempDir(), "local"))
	t.Setenv("APPDATA", filepath.Join(t.TempDir(), "roaming"))
	t.Setenv("PROGRAMDATA", filepath.Join(t.TempDir(), "program data"))
	facts := FactsFromEnvironment()
	if runtime.GOOS != "windows" &&
		(facts.LocalAppData != "" || facts.AppData != "" || facts.Documents != "" || facts.ProgramData != "") {
		t.Fatalf("ambient environment manufactured native folders: %#v", facts)
	}
}

func TestFactsFromEnvironmentListsOnlyKnownShellsInOrder(t *testing.T) {
	facts := FactsFromEnvironment()
	seen := map[string]bool{}
	for _, shell := range facts.Shells {
		if shell != "bash" && shell != "zsh" {
			t.Fatalf("unknown shell listed: %q", shell)
		}
		if seen[shell] {
			t.Fatalf("shell listed twice: %#v", facts.Shells)
		}
		seen[shell] = true
	}
	if len(facts.Shells) == 2 && facts.Shells[0] != "bash" {
		t.Fatalf("shells are not in discovery order: %#v", facts.Shells)
	}
}

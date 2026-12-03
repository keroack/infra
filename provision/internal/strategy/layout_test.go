package strategy

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolveLayoutRejectsUnknownPlatforms(t *testing.T) {
	t.Parallel()
	for _, platformID := range []string{"", "linux", "linux-", "linux-s390x", "linux-x64-extra", "darwin-arm64", "freebsd-x64", "LINUX-X64", "macos-arm64e", "windows-386"} {
		if _, err := ResolveLayout(platformID, PathFacts{Home: t.TempDir()}); err == nil {
			t.Fatalf("%q was accepted", platformID)
		}
	}
}

func TestResolveLayoutValidatesXDGLocations(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for _, test := range []struct {
		name  string
		facts PathFacts
	}{
		{"XDG_DATA_HOME", PathFacts{Home: home, XDGDataHome: "relative"}},
		{"XDG_STATE_HOME", PathFacts{Home: home, XDGStateHome: "relative"}},
		{"XDG_CACHE_HOME", PathFacts{Home: home, XDGCacheHome: "relative"}},
		{"XDG_CONFIG_HOME", PathFacts{Home: home, XDGConfigHome: "relative"}},
	} {
		if _, err := ResolveLayout("linux-x64", test.facts); err == nil {
			t.Fatalf("linux accepted relative %s", test.name)
		}
	}
	for _, platformID := range []string{"macos-x64", "macos-arm64"} {
		if _, err := ResolveLayout(platformID, PathFacts{Home: home, XDGDataHome: "relative"}); err == nil {
			t.Fatalf("%s accepted relative XDG_DATA_HOME", platformID)
		}
		if _, err := ResolveLayout(platformID, PathFacts{Home: home, XDGConfigHome: "relative"}); err == nil {
			t.Fatalf("%s accepted relative XDG_CONFIG_HOME", platformID)
		}
		// macOS keeps managed state and caches beneath ~/Library, so the XDG
		// state and cache homes are passed through unused.
		layout, err := ResolveLayout(platformID, PathFacts{Home: home, XDGStateHome: "relative", XDGCacheHome: "relative"})
		if err != nil || layout.XDGStateHome != "relative" || layout.XDGCacheHome != "relative" {
			t.Fatalf("%s XDG state/cache handling: %#v %v", platformID, layout, err)
		}
	}
}

func TestResolveLayoutResolvesConfigurationHomeEverywhere(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	home := t.TempDir()
	config := filepath.Join(home, "config home")
	for _, platformID := range []string{"linux-x64", "linux-arm64", "macos-x64", "macos-arm64", "windows-x64", "windows-arm64"} {
		facts := PathFacts{Home: home, LocalAppData: filepath.Join(home, "local")}
		layout, err := ResolveLayout(platformID, facts)
		if err != nil || layout.XDGConfigHome != filepath.Join(home, ".config") {
			t.Fatalf("%s default configuration home: %q %v", platformID, layout.XDGConfigHome, err)
		}
		facts.XDGConfigHome = config
		layout, err = ResolveLayout(platformID, facts)
		if err != nil || layout.XDGConfigHome != config {
			t.Fatalf("%s configured configuration home: %q %v", platformID, layout.XDGConfigHome, err)
		}
	}
}

func TestResolveLayoutSelectsPosixProfilesByInstalledShell(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	// The spaces prove the whole path flows through native filepath semantics.
	home := filepath.Join(t.TempDir(), "home with spaces")
	for _, test := range []struct {
		platformID string
		shells     []string
		want       []ShellProfile
	}{
		{"linux-x64", nil, []ShellProfile{{Path: filepath.Join(home, ".bashrc"), Shell: ShellBash}}},
		{"linux-x64", []string{"bash"}, []ShellProfile{{Path: filepath.Join(home, ".bashrc"), Shell: ShellBash}}},
		{"linux-x64", []string{"fish"}, []ShellProfile{{Path: filepath.Join(home, ".bashrc"), Shell: ShellBash}}},
		{
			"linux-x64", []string{"zsh"},
			[]ShellProfile{{Path: filepath.Join(home, ".bashrc"), Shell: ShellBash}, {Path: filepath.Join(home, ".zshrc"), Shell: ShellZsh}},
		},
		{
			"linux-x64", []string{"bash", "zsh"},
			[]ShellProfile{{Path: filepath.Join(home, ".bashrc"), Shell: ShellBash}, {Path: filepath.Join(home, ".zshrc"), Shell: ShellZsh}},
		},
		{"macos-arm64", nil, []ShellProfile{{Path: filepath.Join(home, ".zshrc"), Shell: ShellZsh}}},
		{"macos-arm64", []string{"zsh"}, []ShellProfile{{Path: filepath.Join(home, ".zshrc"), Shell: ShellZsh}}},
		{
			"macos-arm64", []string{"bash"},
			[]ShellProfile{{Path: filepath.Join(home, ".zshrc"), Shell: ShellZsh}, {Path: filepath.Join(home, ".bash_profile"), Shell: ShellBash}},
		},
	} {
		t.Run(test.platformID+" "+strings.Join(test.shells, ","), func(t *testing.T) {
			layout, err := ResolveLayout(test.platformID, PathFacts{Home: home, Shells: test.shells})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(layout.Profiles, test.want) {
				t.Fatalf("profiles: %#v; want %#v", layout.Profiles, test.want)
			}
		})
	}
}

// windowsTargetFacts builds a Windows target's Known Folder facts from the
// host's temporary directory, which on a POSIX host is exactly the
// POSIX-facts-for-a-Windows-target case: no Windows folder is manufactured.
func windowsTargetFacts(t *testing.T) (home, localAppData, documents string) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "windows facts with spaces")
	return filepath.Join(base, "Profile"), filepath.Join(base, "Local"), filepath.Join(base, "Documents")
}

func TestResolveLayoutWindowsRequiresKnownFolders(t *testing.T) {
	t.Parallel()
	home, localAppData, _ := windowsTargetFacts(t)
	for _, facts := range []PathFacts{
		{LocalAppData: localAppData},
		{Home: home},
		{Home: "relative", LocalAppData: localAppData},
		{Home: home, LocalAppData: "relative"},
	} {
		if _, err := ResolveLayout("windows-x64", facts); err == nil {
			t.Fatalf("windows layout accepted incomplete facts: %#v", facts)
		}
	}
}

func TestResolveLayoutWindowsUsesKnownFolderRootsAndProfiles(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	home, localAppData, documents := windowsTargetFacts(t)
	facts := PathFacts{Home: home, LocalAppData: localAppData, AppData: filepath.Join(home, "Roaming"), Documents: documents}
	layout, err := ResolveLayout("windows-arm64", facts)
	if err != nil {
		t.Fatal(err)
	}
	if layout.PlatformOS != "windows" || layout.Home != home || layout.AppData != facts.AppData || layout.LocalAppData != localAppData {
		t.Fatalf("windows passthrough: %#v", layout)
	}
	if layout.Packages != filepath.Join(localAppData, "Keroack", "Packages") ||
		layout.State != filepath.Join(localAppData, "Keroack", "State") ||
		layout.Cache != filepath.Join(localAppData, "Keroack", "Cache", "infra") {
		t.Fatalf("windows roots: packages=%q state=%q cache=%q", layout.Packages, layout.State, layout.Cache)
	}
	want := []ShellProfile{
		{Path: filepath.Join(home, ".bashrc"), Shell: ShellBash},
		{Path: filepath.Join(documents, "PowerShell", "profile.ps1"), Shell: ShellPowerShell},
		{Path: filepath.Join(documents, "WindowsPowerShell", "profile.ps1"), Shell: ShellPowerShell},
	}
	if !reflect.DeepEqual(layout.Profiles, want) {
		t.Fatalf("windows profiles: %#v; want %#v", layout.Profiles, want)
	}

	// A redirected Documents directory determines both PowerShell editions'
	// profiles, and a missing one omits them both, keeping Git Bash's rc file.
	redirected := facts
	redirected.Documents = filepath.Join(home, "OneDrive Dir", "Documents")
	layout, err = ResolveLayout("windows-x64", redirected)
	if err != nil {
		t.Fatal(err)
	}
	want[1].Path = filepath.Join(redirected.Documents, "PowerShell", "profile.ps1")
	want[2].Path = filepath.Join(redirected.Documents, "WindowsPowerShell", "profile.ps1")
	if !reflect.DeepEqual(layout.Profiles, want) {
		t.Fatalf("redirected documents profiles: %#v; want %#v", layout.Profiles, want)
	}

	missing := facts
	missing.Documents = ""
	layout, err = ResolveLayout("windows-x64", missing)
	if err != nil {
		t.Fatal(err)
	}
	if wantBashOnly := want[:1]; !reflect.DeepEqual(layout.Profiles, wantBashOnly) {
		t.Fatalf("missing documents profiles: %#v; want %#v", layout.Profiles, wantBashOnly)
	}
}

func TestResolveLayoutWindowsEchoesConfigurationHome(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	home, localAppData, _ := windowsTargetFacts(t)
	// A Windows target validates no XDG home; the configuration home is
	// whatever the facts carry, or ~/.config.
	layout, err := ResolveLayout("windows-x64", PathFacts{Home: home, LocalAppData: localAppData, XDGConfigHome: "relative-config"})
	if err != nil || layout.XDGConfigHome != "relative-config" {
		t.Fatalf("windows configured configuration home: %q %v", layout.XDGConfigHome, err)
	}
	layout, err = ResolveLayout("windows-x64", PathFacts{Home: home, LocalAppData: localAppData})
	if err != nil || layout.XDGConfigHome != filepath.Join(home, ".config") {
		t.Fatalf("windows default configuration home: %q %v", layout.XDGConfigHome, err)
	}
}

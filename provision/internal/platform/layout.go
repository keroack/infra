package platform

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Layout names the managed roots and shell profiles one platform's
// provisioning uses.
type Layout struct {
	Home     string
	Packages string
	State    string
	// Placement is the cache placement file config apply writes beneath State.
	Placement     string
	Cache         string
	AppData       string
	LocalAppData  string
	XDGDataHome   string
	XDGStateHome  string
	XDGCacheHome  string
	XDGConfigHome string
	Profiles      []ShellProfile
	PlatformOS    string
}

type ShellKind string

const (
	ShellPOSIX      ShellKind = "posix"
	ShellBash       ShellKind = "bash"
	ShellZsh        ShellKind = "zsh"
	ShellPowerShell ShellKind = "powershell"
)

type ShellProfile struct {
	Path  string
	Shell ShellKind
}

// PathFacts are the native host's path facts: they describe the process host,
// and resolving a foreign platform never manufactures its folders.
type PathFacts struct {
	Home          string
	XDGDataHome   string
	XDGStateHome  string
	XDGCacheHome  string
	XDGConfigHome string
	AppData       string
	LocalAppData  string
	Documents     string
	// ProgramData is the Windows build's shared machine root, collected for the
	// callers that need it; it stays empty elsewhere.
	ProgramData string
	// Shells names the interactive shells found on PATH, so a profile is only
	// published for a shell the host can actually run.
	Shells []string
}

// FactsFromEnvironment collects the native host's path facts: the XDG
// environment everywhere and, on the Windows build, the Known Folders, which
// resolve profile redirection the ambient environment spellings miss.
func FactsFromEnvironment() PathFacts {
	facts := PathFacts{
		Home:          os.Getenv("HOME"),
		XDGDataHome:   os.Getenv("XDG_DATA_HOME"),
		XDGStateHome:  os.Getenv("XDG_STATE_HOME"),
		XDGCacheHome:  os.Getenv("XDG_CACHE_HOME"),
		XDGConfigHome: os.Getenv("XDG_CONFIG_HOME"),
	}
	facts = nativeFolderFacts(facts)
	if facts.Home == "" {
		facts.Home, _ = os.UserHomeDir()
	}
	for _, shell := range []string{"bash", "zsh"} {
		if _, err := exec.LookPath(shell); err == nil {
			facts.Shells = append(facts.Shells, shell)
		}
	}
	return facts
}

// ResolveLayout resolves one platform's managed roots and shell profiles from
// native path facts. Both architectures of an operating system share one
// outcome, and the facts always describe the process host: a Windows target
// resolved on a POSIX host resolves from the facts it is given.
func ResolveLayout(platformID string, facts PathFacts) (Layout, error) {
	osName, archName, _ := strings.Cut(platformID, "-")
	policy, err := ForOS(OS(osName))
	if err != nil || !Architecture(archName).Valid() {
		return Layout{}, fmt.Errorf("unknown platform: %s", platformID)
	}
	layout, err := policy.resolve(facts)
	if err != nil {
		return Layout{}, err
	}
	// The engine downloads where the machine's cache placement keeps downloads, as the bootstrap
	// does, unless KEROACK_DOWNLOAD_CACHE names another folder for the run.
	layout.Placement = filepath.Join(layout.State, "cache-placement.env")
	cache := cmp.Or(os.Getenv("KEROACK_DOWNLOAD_CACHE"), placed(layout.Placement, "KEROACK_CACHE_DOWNLOADS_PATH"))
	if cache != "" {
		if !filepath.IsAbs(cache) || strings.ContainsAny(cache, "\x00\r\n") {
			return Layout{}, fmt.Errorf("the download cache must be an absolute path: %q", cache)
		}
		layout.Cache = filepath.Clean(cache)
	}
	return layout, nil
}

// placed is the value the cache placement file at path gives name, or "" where it gives none.
func placed(path, name string) string {
	data, _ := os.ReadFile(path)
	for line := range strings.Lines(string(data)) {
		if value, found := strings.CutPrefix(strings.TrimSuffix(line, "\n"), name+"="); found {
			return value
		}
	}
	return ""
}

// baseLayout seeds a layout with the facts every platform passes through.
func baseLayout(facts PathFacts) Layout {
	return Layout{Home: facts.Home, AppData: facts.AppData, LocalAppData: facts.LocalAppData, XDGDataHome: facts.XDGDataHome, XDGStateHome: facts.XDGStateHome, XDGCacheHome: facts.XDGCacheHome, XDGConfigHome: facts.XDGConfigHome}
}

// configHome resolves direnv's own configuration root: XDG_CONFIG_HOME when set,
// otherwise ~/.config on every platform, including Windows.
func configHome(facts PathFacts, home string) string {
	if facts.XDGConfigHome != "" {
		return facts.XDGConfigHome
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config")
}

// rejectRelativeXDG refuses relative values among the named XDG variables.
func rejectRelativeXDG(facts PathFacts, names ...string) error {
	values := map[string]string{"XDG_DATA_HOME": facts.XDGDataHome, "XDG_STATE_HOME": facts.XDGStateHome, "XDG_CACHE_HOME": facts.XDGCacheHome, "XDG_CONFIG_HOME": facts.XDGConfigHome}
	for _, name := range names {
		if value := values[name]; value != "" && !filepath.IsAbs(value) {
			return fmt.Errorf("%s must be an absolute path", name)
		}
	}
	return nil
}

// requireHome rejects an empty or relative home for a Unix layout.
func requireHome(os OS, facts PathFacts) (string, error) {
	if facts.Home == "" || !filepath.IsAbs(facts.Home) {
		return "", fmt.Errorf("home must be an absolute %s path", os)
	}
	return facts.Home, nil
}

// posixProfiles keeps the platform's primary profile unconditional and adds the
// secondary one only when its shell is installed, so no stray rc file appears.
func posixProfiles(home string, facts PathFacts, primary string, primaryShell ShellKind, secondaryShell, secondary string, secondaryKind ShellKind) []ShellProfile {
	profiles := []ShellProfile{{Path: filepath.Join(home, primary), Shell: primaryShell}}
	for _, shell := range facts.Shells {
		if shell == secondaryShell {
			profiles = append(profiles, ShellProfile{Path: filepath.Join(home, secondary), Shell: secondaryKind})
			break
		}
	}
	return profiles
}

// windowsProfiles serves Git Bash plus both PowerShell editions. PowerShell 7
// and Windows PowerShell 5.1 read separate profiles and neither reads the other.
func windowsProfiles(facts PathFacts) []ShellProfile {
	profiles := []ShellProfile{{Path: filepath.Join(facts.Home, ".bashrc"), Shell: ShellBash}}
	if facts.Documents == "" {
		return profiles
	}
	return append(profiles,
		ShellProfile{Path: filepath.Join(facts.Documents, "PowerShell", "profile.ps1"), Shell: ShellPowerShell},
		ShellProfile{Path: filepath.Join(facts.Documents, "WindowsPowerShell", "profile.ps1"), Shell: ShellPowerShell},
	)
}

// linuxLayout namespaces every managed root beneath the XDG homes.
type linuxLayout struct{}

func (linuxLayout) resolve(facts PathFacts) (Layout, error) {
	home, err := requireHome(Linux, facts)
	if err != nil {
		return Layout{}, err
	}
	if err := rejectRelativeXDG(facts, "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"); err != nil {
		return Layout{}, err
	}
	layout := baseLayout(facts)
	data := facts.XDGDataHome
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	state := facts.XDGStateHome
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	cache := facts.XDGCacheHome
	if cache == "" {
		cache = filepath.Join(home, ".cache")
	}
	layout.PlatformOS = string(Linux)
	layout.XDGDataHome, layout.XDGStateHome, layout.XDGCacheHome = data, state, cache
	layout.Packages = filepath.Join(data, "keroack", "packages")
	layout.State = filepath.Join(state, "keroack", "infra")
	layout.Cache = filepath.Join(cache, "keroack", "infra")
	layout.XDGConfigHome = configHome(facts, home)
	layout.Profiles = posixProfiles(home, facts, ".bashrc", ShellBash, "zsh", ".zshrc", ShellZsh)
	return layout, nil
}

// macosLayout keeps packages in the XDG data home and managed state and caches
// beneath ~/Library.
type macosLayout struct{}

func (macosLayout) resolve(facts PathFacts) (Layout, error) {
	home, err := requireHome(MacOS, facts)
	if err != nil {
		return Layout{}, err
	}
	if err := rejectRelativeXDG(facts, "XDG_DATA_HOME", "XDG_CONFIG_HOME"); err != nil {
		return Layout{}, err
	}
	layout := baseLayout(facts)
	data := facts.XDGDataHome
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	layout.PlatformOS = string(MacOS)
	layout.XDGDataHome = data
	layout.Packages = filepath.Join(data, "keroack", "packages")
	layout.State = filepath.Join(home, "Library", "Application Support", "xyz.keroack.infra")
	layout.Cache = filepath.Join(home, "Library", "Caches", "xyz.keroack.infra", "infra")
	layout.XDGConfigHome = configHome(facts, home)
	layout.Profiles = posixProfiles(home, facts, ".zshrc", ShellZsh, "bash", ".bash_profile", ShellBash)
	return layout, nil
}

// windowsLayout roots every managed namespace in LocalAppData's Keroack
// directory and requires the Known Folders.
type windowsLayout struct{}

func (windowsLayout) resolve(facts PathFacts) (Layout, error) {
	if facts.Home == "" || facts.LocalAppData == "" || !filepath.IsAbs(facts.Home) || !filepath.IsAbs(facts.LocalAppData) {
		return Layout{}, fmt.Errorf("Windows Known Folders are required")
	}
	layout := baseLayout(facts)
	layout.PlatformOS = string(Windows)
	layout.Packages = filepath.Join(facts.LocalAppData, "Keroack", "Packages")
	layout.State = filepath.Join(facts.LocalAppData, "Keroack", "State")
	layout.Cache = filepath.Join(facts.LocalAppData, "Keroack", "Cache", "infra")
	layout.XDGConfigHome = configHome(facts, facts.Home)
	layout.Profiles = windowsProfiles(facts)
	return layout, nil
}

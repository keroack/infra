package platform

import (
	"fmt"
	"path"
)

func (linuxLayout) ConfigDirectories(f PathFacts) (string, string, error) {
	if !(posixPaths{}).LexicalAbsolute(f.Home) {
		return "", "", fmt.Errorf("home must be an absolute path")
	}
	user, err := configXDGRoot(f.Home, f.XDGConfigHome, ".config", "XDG_CONFIG_HOME")
	return "/etc/keroack", user, err
}

func (macosLayout) ConfigDirectories(f PathFacts) (string, string, error) {
	if !(posixPaths{}).LexicalAbsolute(f.Home) {
		return "", "", fmt.Errorf("home must be an absolute path")
	}
	return "/Library/Application Support/xyz.keroack.infra", path.Join(f.Home, "Library", "Application Support", "xyz.keroack.infra"), nil
}

func (windowsLayout) ConfigDirectories(f PathFacts) (string, string, error) {
	paths := windowsPaths{}
	if !paths.LexicalAbsolute(f.LocalAppData) || !paths.LexicalAbsolute(f.ProgramData) {
		return "", "", fmt.Errorf("Windows Known Folders are required")
	}
	return paths.JoinPath(f.ProgramData, "Keroack"), paths.JoinPath(f.LocalAppData, "Keroack"), nil
}

func (linuxLayout) DefaultCacheRoot(f PathFacts) (string, error) {
	return configXDGRoot(f.Home, f.XDGCacheHome, ".cache", "XDG_CACHE_HOME")
}

func configXDGRoot(home, directory, fallback, variable string) (string, error) {
	paths := posixPaths{}
	if directory == "" {
		if !paths.LexicalAbsolute(home) {
			return "", fmt.Errorf("home must be an absolute path")
		}
		directory = path.Join(home, fallback)
	} else if !paths.LexicalAbsolute(directory) {
		return "", fmt.Errorf("%s must be an absolute path", variable)
	}
	return path.Join(directory, "keroack"), nil
}

func (macosLayout) DefaultCacheRoot(f PathFacts) (string, error) {
	return path.Join(f.Home, "Library", "Caches", "xyz.keroack.infra"), nil
}

func (windowsLayout) DefaultCacheRoot(f PathFacts) (string, error) {
	paths := windowsPaths{}
	if !paths.LexicalAbsolute(f.LocalAppData) {
		return "", fmt.Errorf("Windows Known Folders are required")
	}
	return paths.JoinPath(f.LocalAppData, "Keroack", "Cache"), nil
}

// Bash is the Bash 5 direnv starts, by an absolute path outside any checkout (its bash_path):
// the system's on Linux, Homebrew's on macOS, whose prefix differs by architecture, and on
// Windows that of the Git for Windows that WinGet installs for the user, as setup.ps1 and the
// catalog install it.
func (linuxLayout) Bash(PathFacts, Architecture) (string, error) { return "/bin/bash", nil }

func (macosLayout) Bash(_ PathFacts, architecture Architecture) (string, error) {
	switch architecture {
	case ARM64:
		return "/opt/homebrew/bin/bash", nil
	case X64:
		return "/usr/local/bin/bash", nil
	}
	return "", fmt.Errorf("unknown architecture: %s", architecture)
}

func (windowsLayout) Bash(f PathFacts, _ Architecture) (string, error) {
	paths := windowsPaths{}
	if !paths.LexicalAbsolute(f.LocalAppData) {
		return "", fmt.Errorf("Windows Known Folders are required")
	}
	return paths.JoinPath(f.LocalAppData, "Programs", "Git", "bin", "bash.exe"), nil
}

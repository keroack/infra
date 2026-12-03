package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Policy is one operating system's behavior, selected by ForOS.
type Policy struct {
	Native                bool
	PathListSeparator     string
	ExecutableSuffix      string
	DefaultLauncher       string
	CommandEnvironmentKey string
	ActContainerRoot      string
	ActHostPaths          bool
	// UserSystemd is whether the user's systemd runs the user's units and ages what the user's
	// tmpfiles rules name.
	UserSystemd             bool
	actConfigSubdir         string
	rootForbiddenCharacters string
	pathPolicy
	layoutSpec
}

// layoutSpec resolves one operating system's layout; ForOS selects the
// implementation, so no caller switches on the operating system again.
type layoutSpec interface {
	resolve(PathFacts) (Layout, error)
	ConfigDirectories(PathFacts) (system, user string, err error)
	DefaultCacheRoot(PathFacts) (string, error)
	Bash(PathFacts, Architecture) (string, error)
}

func ForOS(os OS) (Policy, error) {
	native, _ := NativeOS(runtime.GOOS)
	switch os {
	case Linux:
		return Policy{Native: os == native, PathListSeparator: ":", layoutSpec: linuxLayout{}, pathPolicy: posixPaths{}, DefaultLauncher: "sh", ActHostPaths: true, UserSystemd: true, actConfigSubdir: ".config", rootForbiddenCharacters: ":"}, nil
	case MacOS:
		return Policy{Native: os == native, PathListSeparator: ":", layoutSpec: macosLayout{}, pathPolicy: posixPaths{}, DefaultLauncher: "sh", ActHostPaths: true, actConfigSubdir: filepath.Join("Library", "Application Support"), rootForbiddenCharacters: ":"}, nil
	case Windows:
		return Policy{Native: os == native, PathListSeparator: ";", ExecutableSuffix: ".exe", layoutSpec: windowsLayout{}, pathPolicy: windowsPaths{}, DefaultLauncher: "powershell", CommandEnvironmentKey: "SYSTEMROOT", ActContainerRoot: "/var/cache/keroack"}, nil
	}
	return Policy{}, fmt.Errorf("unsupported operating system: %q", os)
}

// ForNativeOS translates Go's host spelling without selecting a target architecture.
func ForNativeOS(goos string) (Policy, error) {
	osName, _ := NativeOS(goos)
	return ForOS(osName)
}

// RootSyntax chooses lexical root grammar, not target availability. Historically
// unknown target spellings use POSIX syntax; even linux-s390x parses before the
// engine checks the catalog. No native filesystem facts are inferred here.
func RootSyntax(target string) Policy {
	osName, _, _ := strings.Cut(target, "-")
	policy, err := ForOS(OS(osName))
	if err != nil {
		policy, _ = ForOS(Linux)
	}
	return policy
}

func (p Policy) AbsolutePath(value string) bool {
	return !strings.ContainsAny(value, "\x00\n\r") && p.LexicalAbsolute(value)
}

// RootPath validates target syntax, retaining native cleaning for Windows roots
// (including a foreign Windows target on a POSIX process).
func (p Policy) RootPath(unit, value string) (string, error) {
	if !p.AbsolutePath(value) {
		return "", fmt.Errorf("the %s root must be absolute: %s", unit, value)
	}
	if strings.Contains(value, "..") {
		return "", fmt.Errorf("the %s root must not contain ..", unit)
	}
	if strings.ContainsAny(value, "\x00\n\r;&|`$<>"+p.rootForbiddenCharacters) {
		return "", fmt.Errorf("the %s root contains unsafe characters", unit)
	}
	if unit == "flutter" && !p.validFlutterRoot(value) {
		return "", fmt.Errorf("the Windows Flutter root must contain only ASCII letters, digits, '.', '_', and '-'")
	}
	return p.cleanRoot(value), nil
}

// ActConfigHome follows act's adrg/xdg discovery, including its ambient Windows
// LOCALAPPDATA rule rather than substituting a Known Folder.
func (p Policy) ActConfigHome() (string, error) {
	if directory := os.Getenv("XDG_CONFIG_HOME"); directory != "" {
		return directory, nil
	}
	if p.actConfigSubdir == "" {
		return os.Getenv("LOCALAPPDATA"), nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, p.actConfigSubdir), err
}

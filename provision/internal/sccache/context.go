// Package sccache plans cache identities and supplies explicitly invoked managed launcher helpers.
package sccache

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type Realm string

const (
	NativeLinux   Realm = "native-linux"
	NativeMacOS   Realm = "native-macos"
	NativeWindows Realm = "native-windows"
	DesktopLinux  Realm = "desktop-linux"
)

// ExecutableIdentity is supplied by the caller after verifying the real executable.
// FileID is the platform adapter's opaque physical file identity, not a PID or pathname.
type ExecutableIdentity struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	FileID string `json:"file_id"`
}

// Context consumes admission results in the current filesystem namespace. All paths,
// including collection targets and roots, must already have physical aliases resolved.
// It neither resolves paths nor selects roots. Zero BudgetBytes leaves the tool's default.
type Context struct {
	PhysicalCache     string
	Version           string
	Executable        ExecutableIdentity
	BudgetBytes       uint64
	Realm             Realm
	Roots             []string
	CollectionTargets []string
}

type Layout struct {
	Payload      string
	Coordination string
	VersionState string
	Port         uint16
	Socket       string
}

// Endpoint constraints belong to the supplied execution realm, not the host GOOS.
// sun_path includes its terminating NUL: Linux has 108 bytes, Darwin 104.
var realms = map[Realm]struct{ socketBytes int }{
	NativeLinux: {107}, NativeMacOS: {103}, NativeWindows: {0}, DesktopLinux: {107},
}

var versionToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
var sha256Digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validText(value string) bool {
	return strings.TrimSpace(value) != "" && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func validPath(path string) bool {
	return validText(path) && filepath.IsAbs(path) && filepath.Clean(path) == path
}

// validRoots admits none at all: an invocation outside every checkout registers no root. A
// record of roots holds a list, empty or not: recorded refuses its absence (JSON null).
func validRoots(roots []string) bool {
	for _, root := range roots {
		if !validPath(root) {
			return false
		}
	}
	return true
}

func recorded(roots []string) bool { return roots != nil && validRoots(roots) }

// CheckoutRoots are the roots a compiler invocation from the physical directory dir registers:
// the nearest Git working tree holding it, as Git itself names its top level, unless that lies
// within one of the excluded folders, such as the cache families, whose dependency checkouts are
// no project's. A checkout nested in another, as a linked worktree or submodule is, registers
// itself, the longest base directory holding its compiles, which sccache picks where it
// normalizes keys (C-family compiles, not Rust's at 0.19). A top level Git
// names that does not hold dir, as core.worktree may, a planted or unrecognized .git and a
// directory in no working tree register none. Cargo compiles each registry dependency from its
// own source directory, which is no root.
func CheckoutRoots(dir string, excluded []string) []string {
	command := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel")
	command.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	output, err := command.Output()
	if err != nil {
		return nil
	}
	top := filepath.Clean(strings.TrimSuffix(string(output), "\n"))
	if !containsPath(top, dir) || slices.ContainsFunc(excluded, func(folder string) bool { return containsPath(folder, top) }) {
		return nil
	}
	return []string{top}
}

func containsPath(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (c Context) Plan() (Layout, error) {
	policy, known := realms[c.Realm]
	if !known || !validPath(c.PhysicalCache) || filepath.Dir(c.PhysicalCache) == c.PhysicalCache || !versionToken.MatchString(c.Version) {
		return Layout{}, fmt.Errorf("sccache requires an admitted physical cache, version token and supported realm")
	}
	if !validPath(c.Executable.Path) || filepath.Dir(c.Executable.Path) == c.Executable.Path || !sha256Digest.MatchString(c.Executable.SHA256) || !validText(c.Executable.FileID) || !validRoots(c.Roots) {
		return Layout{}, fmt.Errorf("sccache requires a verified executable identity and admitted roots")
	}
	layout := Layout{Payload: c.PhysicalCache, Coordination: c.PhysicalCache + ".keroack-sccache"}
	layout.VersionState = filepath.Join(layout.Coordination, c.Version)
	for _, target := range c.CollectionTargets {
		if !validPath(target) {
			return Layout{}, fmt.Errorf("invalid physical native collection target %q", target)
		}
		if containsPath(target, layout.Coordination) || containsPath(layout.Coordination, target) {
			return Layout{}, fmt.Errorf("sccache coordination %q and native collection target %q overlap", layout.Coordination, target)
		}
	}
	if policy.socketBytes != 0 {
		layout.Socket = filepath.Join(layout.VersionState, "server.sock")
		if len(layout.Socket) > policy.socketBytes {
			return Layout{}, fmt.Errorf("sccache socket exceeds %s pathname limit of %d bytes", c.Realm, policy.socketBytes)
		}
	}
	return layout, nil
}

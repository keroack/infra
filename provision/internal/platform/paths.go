package platform

import (
	posixpath "path"
	"path/filepath"
	"regexp"
	"strings"
)

// pathPolicy separates target root syntax and shell spelling from physical
// address normalization. AddressKey receives an already physically resolved path.
// LexicalAbsolute recognizes spelling only; AbsolutePath also rejects control bytes.
type pathPolicy interface {
	LexicalAbsolute(string) bool
	JoinPath(...string) string
	cleanRoot(string) string
	validFlutterRoot(string) bool
	ShellPath(string, bool) string
	AddressKey(string) string
	// Within reports whether path is root or lies beneath it, as the target spells them.
	Within(path, root string) bool
}

type posixPaths struct{}

func (posixPaths) LexicalAbsolute(value string) bool     { return strings.HasPrefix(value, "/") }
func (posixPaths) cleanRoot(value string) string         { return posixpath.Clean(value) }
func (posixPaths) validFlutterRoot(string) bool          { return true }
func (posixPaths) ShellPath(value string, _ bool) string { return value }
func (posixPaths) AddressKey(value string) string        { return value }

func (posixPaths) JoinPath(parts ...string) string { return posixpath.Join(parts...) }

func (posixPaths) Within(path, root string) bool {
	path, root = posixpath.Clean(path), posixpath.Clean(root)
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

type windowsPaths struct{}

func (windowsPaths) JoinPath(parts ...string) string { return strings.Join(parts, `\`) }

func (windowsPaths) LexicalAbsolute(value string) bool {
	return len(value) >= 3 && value[1] == ':' && (value[2] == '\\' || value[2] == '/') || strings.HasPrefix(value, `\\`)
}
func (windowsPaths) cleanRoot(value string) string  { return filepath.Clean(value) }
func (windowsPaths) AddressKey(value string) string { return strings.ToLower(value) }

func (paths windowsPaths) Within(path, root string) bool {
	key := func(value string) string {
		return strings.TrimRight(paths.AddressKey(strings.ReplaceAll(value, "/", `\`)), `\`)
	}
	path, root = key(path), key(root)
	return path == root || strings.HasPrefix(path, root+`\`)
}

func (windowsPaths) validFlutterRoot(value string) bool {
	return len(value) >= 3 && value[1] == ':' && strings.Trim(value[2:], `\/._-0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz`) == ""
}

var windowsShellDrive = regexp.MustCompile(`^([A-Za-z]):[\\/]`)

// ShellPath spells drive and UNC paths for Git Bash: POSIX for PATH and watches,
// mixed for tools. Non-path values and drive-relative spellings stay untouched.
func (windowsPaths) ShellPath(value string, posix bool) string {
	if !windowsShellDrive.MatchString(value) && !strings.HasPrefix(value, `\\`) {
		return value
	}
	value = strings.ReplaceAll(value, `\`, "/")
	if match := windowsShellDrive.FindStringSubmatch(value); posix && match != nil {
		return "/" + strings.ToLower(match[1]) + value[2:]
	}
	return value
}

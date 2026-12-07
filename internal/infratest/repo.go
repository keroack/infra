// Package infratest provides shared test helpers for Go test suites across
// provision/... and tools/..., replacing tests/conftest.py, tests/catalog_json.py,
// and tests/service_image_inputs.py.
package infratest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"
)

type repoRootResult struct {
	root string
	err  error
}

var detectRepoRoot = sync.OnceValue(func() repoRootResult {
	isRepoRoot := func(dir string) bool {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			return false
		}
		if _, err := os.Stat(filepath.Join(dir, "provision", "catalog.json")); err != nil {
			return false
		}
		return true
	}
	walkUp := func(start string) string {
		dir := filepath.Clean(start)
		for range 16 {
			if isRepoRoot(dir) {
				return dir
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
		return ""
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		if found := walkUp(filepath.Dir(file)); found != "" {
			return repoRootResult{root: found}
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if found := walkUp(wd); found != "" {
			return repoRootResult{root: found}
		}
	}
	return repoRootResult{err: errors.New("could not locate keroack/infra repository root (go.mod + provision/catalog.json)")}
})

// FindRepoRoot locates the repository root containing go.mod and provision/catalog.json.
func FindRepoRoot() (string, error) {
	res := detectRepoRoot()
	return res.root, res.err
}

// RepoRoot returns the repository root or fails the test.
func RepoRoot(t testing.TB) string {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// RepoPath joins elem onto RepoRoot(t).
func RepoPath(t testing.TB, elem ...string) string {
	t.Helper()
	parts := make([]string, 0, len(elem)+1)
	parts = append(parts, RepoRoot(t))
	parts = append(parts, elem...)
	return filepath.Join(parts...)
}

// TempDirWithSpaces returns a fresh temporary directory whose path contains spaces.
func TempDirWithSpaces(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "dir with spaces")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	return dir
}

// PosixPath resolves symlinks when possible and returns a slash-separated path
// understood by Bash across platforms.
func PosixPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.ToSlash(resolved)
	}
	return filepath.ToSlash(abs)
}

// ExtendedLengthPath returns the Windows extended-length path form on Windows
// and path unchanged on other platforms.
func ExtendedLengthPath(path string) string {
	if runtime.GOOS != "windows" {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if strings.HasPrefix(abs, `\\?\`) {
		return abs
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

// ReadText reads a UTF-8 file as a string.
func ReadText(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// WriteText writes content to path with UTF-8 encoding and LF line endings,
// creating parent directories as needed.
func WriteText(t testing.TB, path, content string) {
	t.Helper()
	WriteFile(t, path, []byte(content), 0o644)
}

// WriteFile writes data to path with perm, creating parent directories as needed.
func WriteFile(t testing.TB, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ReadJSON reads and unmarshals a JSON file into T.
func ReadJSON[T any](t testing.TB, path string) T {
	t.Helper()
	var out T
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read json %s: %v", path, err)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal json %s: %v", path, err)
	}
	return out
}

// ReadJSONMap reads a JSON object file into map[string]any.
func ReadJSONMap(t testing.TB, path string) map[string]any {
	t.Helper()
	return ReadJSON[map[string]any](t, path)
}

// WriteJSON marshals doc as indented JSON with a trailing newline and writes it to path.
func WriteJSON(t testing.TB, path string, doc any) {
	t.Helper()
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal json for %s: %v", path, err)
	}
	data = append(data, '\n')
	WriteFile(t, path, data, 0o644)
}

// ReadYAML reads and unmarshals a YAML file into T using go.yaml.in/yaml/v3.
func ReadYAML[T any](t testing.TB, path string) T {
	t.Helper()
	var out T
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read yaml %s: %v", path, err)
	}
	if err := yaml.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal yaml %s: %v", path, err)
	}
	return out
}

// ReadYAMLAny reads a YAML file into an untyped value.
func ReadYAMLAny(t testing.TB, path string) any {
	t.Helper()
	return ReadYAML[any](t, path)
}

// ReadTOML reads and decodes a TOML file into T using BurntSushi/toml.
func ReadTOML[T any](t testing.TB, path string) T {
	t.Helper()
	var out T
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read toml %s: %v", path, err)
	}
	if _, err := toml.Decode(string(data), &out); err != nil {
		t.Fatalf("decode toml %s: %v", path, err)
	}
	return out
}

// ReadTOMLMap reads a TOML file into map[string]any.
func ReadTOMLMap(t testing.TB, path string) map[string]any {
	t.Helper()
	return ReadTOML[map[string]any](t, path)
}

// CopyTree recursively copies src to dst, preserving regular file permissions and symlinks.
func CopyTree(t testing.TB, src, dst string) {
	t.Helper()
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("copy tree %s -> %s: %v", src, dst, err)
	}
}

func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyTree(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported file type at %s", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// TreeDigest hashes a filesystem tree using the keroack-tree-digest-v2 framing
// format (matching tests/conftest.py tree_digest) without following symlinks.
func TreeDigest(t testing.TB, path string) string {
	t.Helper()
	sum, err := ComputeTreeDigest(path)
	if err != nil {
		t.Fatalf("tree digest %s: %v", path, err)
	}
	return sum
}

// ComputeTreeDigest hashes path using keroack-tree-digest-v2.
func ComputeTreeDigest(path string) (string, error) {
	return ComputeTreeDigestWith(path, os.ReadDir)
}

// ComputeTreeDigestWith hashes path using keroack-tree-digest-v2 with a custom
// ReadDir function (useful for injecting directory read errors or races in tests).
func ComputeTreeDigestWith(path string, readDir func(string) ([]os.DirEntry, error)) (string, error) {
	if readDir == nil {
		readDir = os.ReadDir
	}
	hash := sha256.New()
	var lenBuf [8]byte
	var modeBuf [4]byte

	record := func(kind, relative string, mode uint32, payload []byte) {
		binary.BigEndian.PutUint32(modeBuf[:], mode)
		fields := [][]byte{[]byte(kind), []byte(relative), modeBuf[:], payload}
		for _, field := range fields {
			binary.BigEndian.PutUint64(lenBuf[:], uint64(len(field)))
			_, _ = hash.Write(lenBuf[:])
			_, _ = hash.Write(field)
		}
	}

	requireSame := func(entryPath string, expected, current os.FileInfo, identityOnly, byHandle bool) error {
		if current == nil {
			var err error
			current, err = os.Lstat(entryPath)
			if err != nil {
				return fmt.Errorf("filesystem entry changed while hashing: %s: %w", entryPath, err)
			}
		}
		expMode := expected.Mode()
		curMode := current.Mode()
		if byHandle && runtime.GOOS == "windows" {
			expMode &^= 0o111
			curMode &^= 0o111
		}
		sameIdentity := os.SameFile(expected, current) && expMode == curMode
		sameState := expected.ModTime().Equal(current.ModTime()) &&
			(!expected.Mode().IsRegular() || expected.Size() == current.Size())
		if !sameIdentity || (!identityOnly && !sameState) {
			return fmt.Errorf("filesystem entry changed while hashing: %s", entryPath)
		}
		return nil
	}

	var visit func(entryPath, relative string, metadata os.FileInfo) error
	visit = func(entryPath, relative string, metadata os.FileInfo) error {
		mode := posixModeBits(metadata.Mode())
		if metadata.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(entryPath)
			if err != nil {
				return err
			}
			if err := requireSame(entryPath, metadata, nil, false, false); err != nil {
				return err
			}
			record("symlink", relative, mode, []byte(target))
			return nil
		}
		if metadata.Mode().IsRegular() {
			file, err := os.Open(entryPath)
			if err != nil {
				return err
			}
			opened, statErr := file.Stat()
			if statErr != nil {
				_ = file.Close()
				return statErr
			}
			if err := requireSame(entryPath, metadata, opened, true, true); err != nil {
				_ = file.Close()
				return err
			}
			if err := requireSame(entryPath, metadata, nil, false, false); err != nil {
				_ = file.Close()
				return err
			}
			payload, readErr := io.ReadAll(file)
			if readErr != nil {
				_ = file.Close()
				return readErr
			}
			after, afterErr := file.Stat()
			_ = file.Close()
			if afterErr != nil {
				return afterErr
			}
			if err := requireSame(entryPath, opened, after, false, false); err != nil {
				return err
			}
			if err := requireSame(entryPath, metadata, nil, false, false); err != nil {
				return err
			}
			record("file", relative, mode, payload)
			return nil
		}
		if !metadata.IsDir() {
			return fmt.Errorf("unsupported filesystem entry type: %s", entryPath)
		}

		record("directory", relative, mode, nil)
		children, err := readDir(entryPath)
		if err != nil {
			return err
		}
		if err := requireSame(entryPath, metadata, nil, false, false); err != nil {
			return err
		}
		slices.SortFunc(children, func(a, b os.DirEntry) int {
			return strings.Compare(a.Name(), b.Name())
		})
		for _, child := range children {
			if err := requireSame(entryPath, metadata, nil, false, false); err != nil {
				return err
			}
			childPath := filepath.Join(entryPath, child.Name())
			childRel := child.Name()
			if relative != "" {
				childRel = relative + "/" + child.Name()
			}
			childMeta, err := os.Lstat(childPath)
			if err != nil {
				return err
			}
			if err := visit(childPath, childRel, childMeta); err != nil {
				return err
			}
			if err := requireSame(entryPath, metadata, nil, false, false); err != nil {
				return err
			}
		}
		return nil
	}

	record("format", "", 0, []byte("keroack-tree-digest-v2"))
	root := ExtendedLengthPath(path)
	metadata, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			record("missing", "", 0, nil)
			return hex.EncodeToString(hash.Sum(nil)), nil
		}
		return "", err
	}
	if err := visit(root, "", metadata); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func posixModeBits(mode os.FileMode) uint32 {
	bits := uint32(mode.Perm())
	if mode&os.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if mode&os.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if mode&os.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

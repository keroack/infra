package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

// flutterToolState lists what the flutter tool writes to its own SDK in ordinary use, each under
// a directory the installed payload already had: its artifact cache, the snapshot build of its
// own package, the pub preload archives it consumes on first run, and the git metadata its
// version checks and upgrades fetch and refresh. The policy keeps its name, so the identity of
// an installed SDK and the ownership records older Infra wrote stay valid.
var flutterToolState = []struct{ namespace, parent string }{
	{"bin/cache", "bin"},
	{"packages/flutter_tools/.dart_tool", "packages/flutter_tools"},
	{".pub-preload-cache", ".pub-preload-cache"},
	{".git", ".git"},
}

func cacheNamespace(name string, owner managedOwner, original map[string]ownedFile) string {
	for _, policy := range owner.GeneratedCaches {
		switch policy {
		case catalog.CacheFlutterBin:
			for _, state := range flutterToolState {
				if item, ok := original[state.parent]; ok && os.FileMode(item.Mode).IsDir() && (name == state.namespace || strings.HasPrefix(name, state.namespace+"/")) {
					return state.namespace
				}
			}
		case catalog.CacheChromeExtensions:
			// Chromium's external extensions directory, which Chrome makes empty beside its
			// executable: only the directory, as what is put in it is someone's.
			if name == "extensions" {
				return name
			}
		case catalog.CachePythonBytecode:
			parts := strings.Split(name, "/")
			if len(parts) < 3 || !strings.HasPrefix(parts[0], "cpython-") || (parts[1] != "lib" && parts[1] != "Lib") {
				continue
			}
			for i := 2; i < len(parts); i++ {
				if parts[i] == "__pycache__" {
					parent := strings.Join(parts[:i], "/")
					if item, ok := original[parent]; ok && os.FileMode(item.Mode).IsDir() {
						return strings.Join(parts[:i+1], "/")
					}
					break
				}
			}
		}
	}
	return ""
}

// A declaration authorizes generated regular files and directories only. An
// archive-seeded link remains owned only while its exact original identity holds.
func validateCacheInventory(owner managedOwner, actual []ownedFile) error {
	if !catalog.ValidGeneratedCaches(owner.Package, owner.Unit, owner.GeneratedCaches) || len(actual) > 250000 || len(owner.Files) > 250000 {
		return fmt.Errorf("unsupported SDK cache ownership declaration; preserving all bytes")
	}
	original := make(map[string]ownedFile, len(owner.Files))
	for _, item := range owner.Files {
		if _, exists := original[item.Path]; exists || !validInventoryPath(item.Path) {
			return fmt.Errorf("invalid original SDK ownership inventory")
		}
		original[item.Path] = item
	}
	seen := make(map[string]bool, len(actual))
	for _, item := range actual {
		if seen[item.Path] || !validInventoryPath(item.Path) {
			return fmt.Errorf("invalid SDK cleanup inventory; preserving all bytes")
		}
		seen[item.Path] = true
		prior, wasOwned := original[item.Path]
		namespace := cacheNamespace(item.Path, owner, original)
		if namespace == "" {
			if !wasOwned || item != prior {
				return fmt.Errorf("changed or unrecognized file outside declared SDK caches: %s; preserving all bytes", item.Path)
			}
			continue
		}
		mode := os.FileMode(item.Mode)
		if item.Path == namespace && mode&os.ModeType != os.ModeDir {
			return fmt.Errorf("SDK cache root is not a physical directory: %s", item.Path)
		}
		switch {
		case mode&os.ModeType == os.ModeDir:
			if item.Digest != "" || item.Target != "" {
				return fmt.Errorf("invalid SDK cache directory: %s", item.Path)
			}
		case mode.IsRegular():
			if !validManagedDigest(item.Digest) || item.Target != "" {
				return fmt.Errorf("invalid SDK cache file: %s", item.Path)
			}
		case mode&os.ModeSymlink != 0 && wasOwned && item == prior:
		default:
			return fmt.Errorf("unrecognized link or special file in SDK cache: %s; preserving all bytes", item.Path)
		}
	}
	for name := range original {
		if !seen[name] && cacheNamespace(name, owner, original) == "" {
			return fmt.Errorf("missing owned file outside declared SDK caches: %s", name)
		}
	}
	return nil
}

func validInventoryPath(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.Contains(name, "\\") && name != managedOwnerFile && name != removalDirectory && !strings.HasPrefix(name, removalDirectory+"/") && path.Clean(name) == name
}

func verifyOwnedSnapshot(rootPath string, owner managedOwner) error {
	actual, err := sdkOwnershipSnapshot(rootPath, owner)
	if err != nil {
		return err
	}
	if err := validateCacheInventory(owner, actual); err != nil {
		return fmt.Errorf("managed root %s contains changed or unrecognized files; preserving all bytes: %w", rootPath, err)
	}
	return nil
}

func sdkOwnershipSnapshot(rootPath string, owner managedOwner) ([]ownedFile, error) {
	actual, err := ownershipSnapshot(rootPath)
	if err != nil || len(owner.GeneratedCaches) == 0 {
		return actual, err
	}
	root, err := physicalDirectory(rootPath, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	original := make(map[string]ownedFile, len(owner.Files))
	for _, item := range owner.Files {
		original[item.Path] = item
	}
	for _, item := range actual {
		if cacheNamespace(item.Path, owner, original) == "" {
			continue
		}
		info, err := root.Lstat(filepath.FromSlash(item.Path))
		if err != nil {
			return nil, err
		}
		if cacheReparsePoint(info) && !(info.Mode()&os.ModeSymlink != 0 && original[item.Path] == item) {
			return nil, fmt.Errorf("unexpected SDK cache reparse point: %s; preserving all bytes", item.Path)
		}
	}
	return actual, nil
}

func ownerBody(owner managedOwner) ([]byte, error) {
	body, err := json.Marshal(owner)
	if err != nil || len(body)+1 > maxOwnershipBytes {
		return nil, fmt.Errorf("SDK ownership inventory exceeds bounded state limit")
	}
	return append(body, '\n'), nil
}

// The removal capsule fixes the expanded cache inventory before the first
// deletion. Recovery reuses it; it must never adopt files added after capture.
func ownedCleanupFiles(rootPath string, owner managedOwner) ([]ownedFile, []byte, error) {
	original := owner
	original.CleanupFiles = nil
	originalBody, err := ownerBody(original)
	if err != nil {
		return nil, nil, err
	}
	if !catalog.ValidGeneratedCaches(owner.Package, owner.Unit, owner.GeneratedCaches) {
		return nil, nil, fmt.Errorf("invalid SDK cache declaration; preserving all bytes")
	}
	if len(owner.GeneratedCaches) == 0 {
		if owner.CleanupFiles != nil {
			return nil, nil, fmt.Errorf("cleanup inventory has no declared SDK cache authority")
		}
		return owner.Files, originalBody, nil
	}
	actual, err := sdkOwnershipSnapshot(rootPath, original)
	if err != nil {
		return nil, nil, err
	}
	capsule := owner
	if capsule.CleanupFiles == nil {
		for _, name := range []string{"owner", removalName(filepath.ToSlash(filepath.Join(removalDirectory, "owner")))} {
			candidate, readErr := readOwnerAt(filepath.Join(rootPath, removalDirectory, name), owner.Package, owner.Unit, owner.Platform)
			if errors.Is(readErr, fs.ErrNotExist) {
				continue
			}
			if readErr != nil {
				return nil, nil, readErr
			}
			capsule = candidate
			break
		}
	}
	if capsule.CleanupFiles != nil {
		base := capsule
		base.CleanupFiles = nil
		baseBody, err := ownerBody(base)
		if err != nil || !bytes.Equal(baseBody, originalBody) {
			return nil, nil, fmt.Errorf("SDK cleanup capsule does not corroborate original owner; preserving all bytes")
		}
		if err := validateCacheInventory(original, capsule.CleanupFiles); err != nil {
			return nil, nil, err
		}
	} else {
		files := make([]ownedFile, 0, len(actual))
		for _, item := range actual {
			if item.Path != removalDirectory && !strings.HasPrefix(item.Path, removalDirectory+"/") {
				files = append(files, item)
			}
		}
		if err := validateCacheInventory(original, files); err != nil {
			return nil, nil, err
		}
		capsule = original
		capsule.CleanupFiles = files
	}
	body, err := ownerBody(capsule)
	return capsule.CleanupFiles, body, err
}

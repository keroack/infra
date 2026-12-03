package strategy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const removalDirectory = ".keroack-removal"

var errUnrecognizedCleanup = errors.New("changed or unrecognized cleanup entry")

func managedFileMode(mode uint32) uint32 {
	if runtime.GOOS == "windows" {
		if os.FileMode(mode).IsDir() {
			return mode&uint32(os.ModeType) | 0o777
		}
		return mode&uint32(os.ModeType) | 0o666
	}
	return mode
}

func ensureRemovalMetadata(root *os.Root, name, contents, digest string) error {
	before, err := snapshotDirectFile(root, name)
	if err != nil {
		return err
	}
	captured, err := snapshotDirectFile(root, removalName(filepath.ToSlash(filepath.Join(removalDirectory, name))))
	if err != nil {
		return err
	}
	if (before.info != nil && before.hash != digest) || (captured.info != nil && captured.hash != digest) || (before.info != nil && captured.info != nil) {
		return fmt.Errorf("foreign cleanup metadata: %s", name)
	}
	if before.info != nil || captured.info != nil {
		return nil
	}
	return replaceDirectFile(root, name, io.NopCloser(strings.NewReader(contents)), digest, int64(len(contents)), 0o600, before)
}

func inspectOwnedEntry(root *os.Root, name, logical string) (ownedFile, os.FileInfo, error) {
	info, err := root.Lstat(filepath.FromSlash(name))
	if err != nil {
		return ownedFile{}, nil, err
	}
	entry := ownedFile{Path: logical, Mode: uint32(info.Mode())}
	switch {
	case info.IsDir():
	case info.Mode().IsRegular():
		file, err := directFile(root, filepath.FromSlash(name))
		if err != nil {
			return entry, nil, err
		}
		entry.Digest, err = directDigest(file)
		actual, statErr := file.Stat()
		file.Close()
		if err != nil {
			return entry, nil, err
		}
		if statErr != nil || !os.SameFile(info, actual) {
			return entry, nil, fmt.Errorf("cleanup file identity changed: %s", name)
		}
	case info.Mode()&os.ModeSymlink != 0:
		entry.Target, err = root.Readlink(filepath.FromSlash(name))
		if err != nil {
			return entry, nil, err
		}
	default:
		return entry, nil, fmt.Errorf("unrecognized cleanup file type: %s", name)
	}
	current, err := root.Lstat(filepath.FromSlash(name))
	if err != nil || !os.SameFile(info, current) {
		return entry, nil, fmt.Errorf("cleanup entry changed: %s", name)
	}
	return entry, info, nil
}

func removalName(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])
}

func removeKnownTree(path string, files []ownedFile, owner *ownedFile, ownerBody []byte, checkpoint func(string, string)) error {
	root, err := physicalDirectory(path, false)
	if err != nil {
		return err
	}
	defer root.Close()
	identity, err := root.Stat(".")
	if err != nil {
		return err
	}
	expected := map[string]ownedFile{}
	for _, file := range files {
		if !filepath.IsLocal(filepath.FromSlash(file.Path)) || filepath.ToSlash(filepath.Clean(filepath.FromSlash(file.Path))) != file.Path || file.Path == "." || strings.HasPrefix(file.Path, removalDirectory+"/") || file.Path == removalDirectory || file.Path == managedOwnerFile {
			return fmt.Errorf("invalid owned cleanup path")
		}
		if _, ok := expected[file.Path]; ok {
			return fmt.Errorf("duplicate owned cleanup path")
		}
		expected[file.Path] = file
	}
	if owner != nil {
		expected[owner.Path] = *owner
	}
	before := map[string]os.FileInfo{}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == "." {
			return nil
		}
		if name == removalDirectory {
			if !entry.IsDir() {
				return fmt.Errorf("cleanup directory is not physical")
			}
			return fs.SkipDir
		}
		actual, info, err := inspectOwnedEntry(root, name, name)
		if err != nil {
			return err
		}
		if want, ok := expected[name]; !ok || want != actual {
			return fmt.Errorf("%w; preserving %s", errUnrecognizedCleanup, filepath.Join(path, name))
		}
		before[name] = info
		return nil
	})
	if err != nil {
		return err
	}
	if checkpoint != nil {
		checkpoint("cleanup-inspected", path)
	}
	if err := directoryPathMatches(path, identity); err != nil {
		return err
	}
	removal, err := directDirectory(root, removalDirectory, true)
	if err != nil {
		return err
	}
	defer removal.Close()
	removalIdentity, err := removal.Stat(".")
	if err != nil {
		return err
	}
	body, _ := json.Marshal(struct {
		Files []ownedFile
		Owner *ownedFile
	}{files, owner})
	sum := sha256.Sum256(body)
	intent := hex.EncodeToString(sum[:]) + "\n"
	digest := sha256.Sum256([]byte(intent))
	if err := ensureRemovalMetadata(removal, "intent", intent, hex.EncodeToString(digest[:])); err != nil {
		return err
	}
	ownerCopy := ownedFile{Path: filepath.ToSlash(filepath.Join(removalDirectory, "owner")), Mode: managedFileMode(0o600)}
	if owner != nil {
		capsuleDigest := sha256.Sum256(ownerBody)
		ownerCopy.Digest = hex.EncodeToString(capsuleDigest[:])
		if err := ensureRemovalMetadata(removal, "owner", string(ownerBody), ownerCopy.Digest); err != nil {
			return err
		}
	}
	captures, err := fsReadDir(removal)
	if err != nil {
		return err
	}
	allowed := map[string]string{}
	for name, item := range expected {
		if os.FileMode(item.Mode)&os.ModeDir == 0 {
			allowed[removalName(name)] = name
		}
	}
	intentEntry := ownedFile{Path: filepath.ToSlash(filepath.Join(removalDirectory, "intent")), Mode: managedFileMode(0o600), Digest: hex.EncodeToString(digest[:])}
	expected[intentEntry.Path] = intentEntry
	allowed[removalName(intentEntry.Path)] = intentEntry.Path
	if owner != nil {
		expected[ownerCopy.Path] = ownerCopy
		allowed[removalName(ownerCopy.Path)] = ownerCopy.Path
	}
	for _, capture := range captures {
		if capture.Name() == "intent" || (owner != nil && capture.Name() == "owner") {
			continue
		}
		logical, ok := allowed[capture.Name()]
		if !ok {
			return fmt.Errorf("foreign cleanup capture; preserving %s", path)
		}
		actual, _, err := inspectOwnedEntry(root, filepath.ToSlash(filepath.Join(removalDirectory, capture.Name())), logical)
		if err != nil || actual != expected[logical] {
			return fmt.Errorf("changed cleanup capture; preserving %s", path)
		}
	}
	removeFile := func(item ownedFile) error {
		if err := directoryPathMatches(path, identity); err != nil {
			return err
		}
		capture := filepath.Join(removalDirectory, removalName(item.Path))
		_, capturedErr := root.Lstat(capture)
		if errors.Is(capturedErr, fs.ErrNotExist) {
			actual, info, err := inspectOwnedEntry(root, item.Path, item.Path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if actual != item {
				return fmt.Errorf("cleanup target changed; preserving %s", item.Path)
			}
			if prior := before[item.Path]; prior != nil && !os.SameFile(prior, info) {
				return fmt.Errorf("cleanup target replaced; preserving %s", item.Path)
			}
			if checkpoint != nil {
				checkpoint("cleanup-before-capture", filepath.Join(path, item.Path))
			}
			if err := directoryPathMatches(path, identity); err != nil {
				return err
			}
			if err := archiveRenameNoReplace(root, filepath.FromSlash(item.Path), capture); err != nil {
				return err
			}
			captured, capturedInfo, err := inspectOwnedEntry(root, filepath.ToSlash(capture), item.Path)
			if err != nil || captured != item || !os.SameFile(info, capturedInfo) {
				restoreErr := archiveRenameNoReplace(root, capture, filepath.FromSlash(item.Path))
				return errors.Join(fmt.Errorf("cleanup captured a replaced file; preserving %s", item.Path), restoreErr)
			}
		} else if capturedErr != nil {
			return capturedErr
		}
		actual, capturedIdentity, err := inspectOwnedEntry(root, filepath.ToSlash(capture), item.Path)
		if err != nil || actual != item {
			return fmt.Errorf("cleanup capture changed; preserving %s", item.Path)
		}
		if checkpoint != nil {
			checkpoint("cleanup-captured", filepath.Join(path, capture))
		}
		current, currentIdentity, err := inspectOwnedEntry(root, filepath.ToSlash(capture), item.Path)
		if err != nil || current != item || !os.SameFile(capturedIdentity, currentIdentity) {
			return fmt.Errorf("cleanup capture changed; preserving %s", item.Path)
		}
		return root.Remove(capture)
	}
	for _, item := range slices.Backward(files) {
		if os.FileMode(item.Mode)&os.ModeDir != 0 {
			continue
		}
		if err := removeFile(item); err != nil {
			return err
		}
	}
	for _, item := range slices.Backward(files) {
		if os.FileMode(item.Mode)&os.ModeDir == 0 {
			continue
		}
		if checkpoint != nil {
			checkpoint("cleanup-directory", filepath.Join(path, item.Path))
		}
		if err := directoryPathMatches(path, identity); err != nil {
			return err
		}
		if _, err := root.Lstat(filepath.FromSlash(item.Path)); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := removeOwnedDirectory(root, filepath.FromSlash(item.Path), before[item.Path]); err != nil {
			return err
		}
	}
	if err := directoryPathMatches(path, identity); err != nil {
		return err
	}
	if owner != nil {
		if err := removeFile(*owner); err != nil {
			return err
		}
	}
	if err := removeFile(intentEntry); err != nil {
		return err
	}
	if owner != nil {
		if err := removeFile(ownerCopy); err != nil {
			return err
		}
	}
	if checkpoint != nil {
		checkpoint("cleanup-metadata-removed", path)
	}
	removal.Close()
	if err := removeOwnedDirectory(root, removalDirectory, removalIdentity); err != nil {
		return err
	}
	if err := directoryPathMatches(path, identity); err != nil {
		return err
	}
	parent, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	current, err := parent.Lstat(filepath.Base(path))
	if err != nil || !os.SameFile(identity, current) {
		return fmt.Errorf("cleanup root changed")
	}
	if runtime.GOOS == "windows" {
		if err := root.Close(); err != nil {
			return err
		}
	}
	return removeOwnedDirectory(parent, filepath.Base(path), identity)
}

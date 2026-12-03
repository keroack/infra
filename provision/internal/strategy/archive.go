package strategy

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ulikunitz/xz"
)

const (
	maxArchiveEntries = 1_000_000
	maxArchiveBytes   = 20 * 1024 * 1024 * 1024
)

func extractArchive(archivePath, format, destination, rootName, rootMode string, subroot *string, flatten, replaceExisting bool) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	return extractArchiveFile(file, format, destination, rootName, rootMode, subroot, flatten, replaceExisting, false, nil)
}

func extractArchiveFile(file *os.File, format, destination, rootName, rootMode string, subroot *string, flatten, replaceExisting, adoptAdditional bool, commit func(*os.Root) error) (err error) {
	if rootName == "" || strings.ContainsAny(rootName, `/\`) || rootName == "." || rootName == ".." {
		return fmt.Errorf("the artifact must declare one safe archive root component")
	}
	parentRoot, err := physicalDirectory(filepath.Dir(destination), true)
	if err != nil {
		return err
	}
	defer parentRoot.Close()
	staging := ".keroack-extract-" + rand.Text()
	if err := parentRoot.Mkdir(staging, 0o700); err != nil {
		return err
	}
	stagingRoot, err := directDirectory(parentRoot, staging, false)
	if err != nil {
		return err
	}
	defer stagingRoot.Close()
	defer func() { err = errors.Join(err, removeArchiveDirectory(parentRoot, staging, stagingRoot)) }()
	switch format {
	case "zip":
		if err := extractZipFile(file, stagingRoot, rootName, rootMode); err != nil {
			return err
		}
	case "tar-gz":
		if err := extractTarFile(file, stagingRoot, rootName, rootMode, gzipReader); err != nil {
			return err
		}
	case "tar-xz":
		if err := extractTarFile(file, stagingRoot, rootName, rootMode, xzReader); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported archive format: %s", format)
	}
	selectedName := rootName
	if subroot != nil && *subroot != "" {
		if !filepath.IsLocal(filepath.FromSlash(*subroot)) {
			return fmt.Errorf("archive subroot escapes the extracted root")
		}
		selectedName = filepath.Join(selectedName, filepath.FromSlash(*subroot))
	}
	selectedRoot, err := directDirectory(stagingRoot, selectedName, false)
	if err != nil {
		return fmt.Errorf("the extracted archive root is not a physical directory: %w", err)
	}
	defer selectedRoot.Close()
	if err := validateArchiveLinks(selectedRoot); err != nil {
		return err
	}
	if err := requirePhysicalDirectory(destination, true); err != nil {
		return err
	}
	if !flatten {
		sourceRoot, err := directDirectory(stagingRoot, filepath.Dir(selectedName), false)
		if err != nil {
			return err
		}
		defer sourceRoot.Close()
		selectedInfo, err := selectedRoot.Stat(".")
		if err != nil {
			return err
		}
		name := filepath.Base(selectedName)
		validateCaptured := func(captured *os.Root) error {
			root, err := directDirectory(captured, name, false)
			if err != nil {
				return err
			}
			defer root.Close()
			info, err := root.Stat(".")
			if err != nil || !os.SameFile(selectedInfo, info) {
				return fmt.Errorf("archive root changed during staging transfer")
			}
			return validateArchiveLinks(root)
		}
		return publishArchiveEntriesWithCommit(sourceRoot, destination, []string{name}, replaceExisting, adoptAdditional, archiveRenameNoReplace, validateCaptured, commit)
	}
	entries, err := fsReadDir(selectedRoot)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("the extracted archive root is empty")
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return publishArchiveEntriesWithCommit(selectedRoot, destination, names, replaceExisting, adoptAdditional, archiveRenameNoReplace, validateArchiveLinks, commit)
}

func removeArchiveDirectory(parent *os.Root, name string, root *os.Root) error {
	expected, err := root.Stat(".")
	if err != nil {
		return err
	}
	check := func() error {
		actual, err := parent.Lstat(name)
		if err != nil || !actual.IsDir() || !os.SameFile(expected, actual) {
			return fmt.Errorf("archive directory changed; replacement and opened staging preserved: %s", name)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	entries, err := fsReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := root.RemoveAll(entry.Name()); err != nil {
			return err
		}
	}
	if err := check(); err != nil {
		return err
	}
	return parent.Remove(name)
}

func validateArchiveLinks(root *os.Root) error {
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		link, err := root.Readlink(name)
		if err != nil {
			return err
		}
		if err := rejectUnsafeLink(".", name, link); err != nil {
			return err
		}
		if _, err := root.Stat(name); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("archive link escapes or cannot resolve within its published root: %s: %w", name, err)
		}
		return nil
	})
}

type archivePublication struct {
	name       string
	hadEarlier bool
	published  os.FileInfo
	digest     string
}

type archiveRename func(*os.Root, string, string) error

func publishArchiveEntries(selected, destination string, names []string, replaceExisting bool) error {
	return publishArchiveEntriesWithRename(selected, destination, names, replaceExisting, archiveRenameNoReplace)
}

func publishArchiveEntriesWithRename(selected, destination string, names []string, replaceExisting bool, rename archiveRename) (err error) {
	selectedRoot, err := physicalDirectory(selected, false)
	if err != nil {
		return err
	}
	defer selectedRoot.Close()
	return publishArchiveEntriesWithCommit(selectedRoot, destination, names, replaceExisting, false, rename, nil, nil)
}

func publishArchiveEntriesWithCommit(selected *os.Root, destination string, names []string, replaceExisting, adoptAdditional bool, rename archiveRename, validateCaptured, commit func(*os.Root) error) (err error) {
	destinationRoot, err := physicalDirectory(destination, false)
	if err != nil {
		return err
	}
	defer destinationRoot.Close()
	destinationInfo, err := destinationRoot.Stat(".")
	if err != nil {
		return err
	}
	transaction := ".keroack-publish-" + rand.Text()
	if err := destinationRoot.Mkdir(transaction, 0o700); err != nil {
		return err
	}
	transactionRoot, err := directDirectory(destinationRoot, transaction, false)
	if err != nil {
		return err
	}
	defer transactionRoot.Close()
	var newRoot, oldRoot *os.Root
	mutated := false
	defer func() {
		for _, root := range []*os.Root{newRoot, oldRoot} {
			if root != nil {
				defer root.Close()
			}
		}
		if err == nil || !mutated {
			cleanupErr := func() error {
				for _, entry := range []struct {
					name string
					root *os.Root
				}{{"new", newRoot}, {"old", oldRoot}} {
					if entry.root != nil {
						if err := removeArchiveDirectory(transactionRoot, entry.name, entry.root); err != nil {
							return err
						}
					}
				}
				expected, statErr := transactionRoot.Stat(".")
				actual, currentErr := destinationRoot.Lstat(transaction)
				if statErr != nil || currentErr != nil || !os.SameFile(expected, actual) {
					return fmt.Errorf("archive transaction directory changed; replacement preserved: %s", transaction)
				}
				return destinationRoot.Remove(transaction)
			}()
			err = errors.Join(err, cleanupErr)
			if cleanupErr == nil {
				return
			}
		}
		err = fmt.Errorf("%w; recovery data retained under the opened destination as %s (original path %s)", err, transaction, destination)
	}()
	if err := transactionRoot.Mkdir("new", 0o700); err != nil {
		return err
	}
	newRoot, err = directDirectory(transactionRoot, "new", false)
	if err != nil {
		return err
	}
	if err := transactionRoot.Mkdir("old", 0o700); err != nil {
		return err
	}
	oldRoot, err = directDirectory(transactionRoot, "old", false)
	if err != nil {
		return err
	}
	fromDirectory, err := selected.Open(".")
	if err != nil {
		return err
	}
	defer fromDirectory.Close()
	toDirectory, err := newRoot.Open(".")
	if err != nil {
		return err
	}
	defer toDirectory.Close()
	parentRoot, err := physicalDirectory(filepath.Dir(destination), false)
	if err != nil {
		return err
	}
	defer parentRoot.Close()
	destinationName := filepath.Base(destination)
	for _, name := range names {
		if filepath.Base(name) != name || name == "." || name == ".." || strings.HasPrefix(name, ".keroack-") || name == "receipt" {
			return fmt.Errorf("unsafe archive publication name: %q", name)
		}
		current, statErr := parentRoot.Lstat(destinationName)
		if statErr != nil || !current.IsDir() || !os.SameFile(destinationInfo, current) {
			return fmt.Errorf("archive destination changed before publication")
		}
		expected, err := selected.Lstat(name)
		if err != nil {
			return err
		}
		if err := renameNoReplace(fromDirectory, name, toDirectory, name); err != nil {
			return err
		}
		mutated = true
		captured, err := newRoot.Lstat(name)
		if err != nil || !os.SameFile(expected, captured) {
			return fmt.Errorf("archive entry changed during staging transfer: %s", name)
		}
	}
	if validateCaptured != nil {
		if err := validateCaptured(newRoot); err != nil {
			return err
		}
	}
	published := make([]archivePublication, 0, len(names))
	defer func() {
		if err == nil {
			return
		}
		var preserved []string
		for index := len(published) - 1; index >= 0; index-- {
			entry := published[index]
			current, currentErr := destinationRoot.Lstat(entry.name)
			unchanged := currentErr == nil && entry.published != nil && os.SameFile(entry.published, current)
			if unchanged {
				digest, digestErr := archiveEntryDigest(destinationRoot, entry.name)
				unchanged = digestErr == nil && digest == entry.digest
			}
			if unchanged {
				currentErr = archiveRenameNoReplace(destinationRoot, entry.name, filepath.Join(transaction, "new", entry.name))
				if currentErr != nil {
					err = errors.Join(err, fmt.Errorf("retain published %s: %w", entry.name, currentErr))
				}
			}
			if entry.hadEarlier && (os.IsNotExist(currentErr) || unchanged && currentErr == nil) {
				if restoreErr := archiveRenameNoReplace(destinationRoot, filepath.Join(transaction, "old", entry.name), entry.name); restoreErr != nil {
					err = errors.Join(err, fmt.Errorf("restore prior %s: %w", entry.name, restoreErr))
				}
			} else if entry.hadEarlier {
				preservedName := ".keroack-preserved-" + rand.Text() + "-" + filepath.Base(entry.name)
				if preserveErr := archiveRenameNoReplace(destinationRoot, filepath.Join(transaction, "old", entry.name), preservedName); preserveErr == nil {
					preserved = append(preserved, preservedName)
				} else {
					err = errors.Join(err, fmt.Errorf("preserve prior %s: %w", entry.name, preserveErr))
				}
			}
		}
		if len(preserved) > 0 {
			err = fmt.Errorf("%w; prior entries preserved at %s", err, strings.Join(preserved, ", "))
		}
	}()
	for _, name := range names {
		if err := directoryPathMatches(destination, destinationInfo); err != nil {
			return err
		}
		from := filepath.Join(transaction, "new", name)
		stagedInfo, statErr := newRoot.Lstat(name)
		if statErr != nil {
			return statErr
		}
		digest, digestErr := archiveEntryDigest(newRoot, name)
		if digestErr != nil {
			return digestErr
		}
		earlier := filepath.Join(transaction, "old", name)
		hadEarlier := false
		if _, statErr := destinationRoot.Lstat(name); statErr == nil {
			if !replaceExisting {
				if adoptAdditional {
					if archiveContainsEntries(newRoot, destinationRoot, name) == nil {
						continue
					}
				} else {
					currentDigest, digestErr := archiveEntryDigest(destinationRoot, name)
					if digestErr == nil && currentDigest == digest {
						continue
					}
				}
				return fmt.Errorf("unowned archive destination collision: %s", name)
			}
			if renameErr := rename(destinationRoot, name, earlier); renameErr != nil {
				return renameErr
			}
			hadEarlier = true
			mutated = true
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
		if renameErr := rename(destinationRoot, from, name); renameErr != nil {
			published = append(published, archivePublication{name: name, hadEarlier: hadEarlier})
			return renameErr
		}
		mutated = true
		publishedInfo, statErr := destinationRoot.Lstat(name)
		if statErr != nil {
			published = append(published, archivePublication{name: name, hadEarlier: hadEarlier})
			return statErr
		}
		published = append(published, archivePublication{name: name, hadEarlier: hadEarlier, published: stagedInfo, digest: digest})
		if !os.SameFile(stagedInfo, publishedInfo) {
			return fmt.Errorf("archive entry changed during publication: %s", name)
		}
	}
	current, statErr := parentRoot.Lstat(destinationName)
	if statErr != nil || !current.IsDir() || !os.SameFile(destinationInfo, current) {
		return fmt.Errorf("archive destination changed during publication")
	}
	if err := directoryPathMatches(destination, destinationInfo); err != nil {
		return err
	}
	if commit != nil {
		if err := commit(destinationRoot); err != nil {
			return err
		}
	}
	if err := directoryPathMatches(destination, destinationInfo); err != nil {
		return err
	}
	return nil
}

func archiveContainsEntries(expectedRoot, actualRoot *os.Root, name string) error {
	return fs.WalkDir(expectedRoot.FS(), filepath.ToSlash(name), func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		want, err := entry.Info()
		if err != nil {
			return err
		}
		got, err := actualRoot.Lstat(current)
		if err != nil {
			return err
		}
		if want.Mode() != got.Mode() {
			return fmt.Errorf("archive entry mode changed: %s", current)
		}
		if want.IsDir() {
			return nil
		}
		wantDigest, err := archiveEntryDigest(expectedRoot, current)
		if err != nil {
			return err
		}
		gotDigest, err := archiveEntryDigest(actualRoot, current)
		if err != nil {
			return err
		}
		if wantDigest != gotDigest {
			return fmt.Errorf("archive entry content changed: %s", current)
		}
		return nil
	})
}

func directoryPathMatches(path string, expected os.FileInfo) error {
	root, err := physicalDirectory(path, false)
	if err != nil {
		return fmt.Errorf("archive destination changed: %w", err)
	}
	defer root.Close()
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		return fmt.Errorf("archive destination changed during publication")
	}
	return nil
}

func archiveEntryDigest(root *os.Root, name string) (string, error) {
	hash := sha256.New()
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		link, err := root.Readlink(name)
		fmt.Fprintf(hash, "%q:%d;%q", ".", info.Mode(), link)
		return hex.EncodeToString(hash.Sum(nil)), err
	}
	err = fs.WalkDir(root.FS(), filepath.ToSlash(name), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(name, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%q:%d;", rel, info.Mode())
		if info.Mode().IsRegular() {
			fmt.Fprintf(hash, "%d;", info.Size())
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			_, err = io.Copy(hash, file)
			return errors.Join(err, file.Close())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := root.Readlink(path)
			fmt.Fprintf(hash, "%q", link)
			return err
		}
		return nil
	})
	return hex.EncodeToString(hash.Sum(nil)), err
}

func archiveRenameNoReplace(root *os.Root, oldName, newName string) error {
	from, err := directDirectory(root, filepath.Dir(oldName), false)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := directDirectory(root, filepath.Dir(newName), false)
	if err != nil {
		return err
	}
	defer to.Close()
	fromDir, err := from.Open(".")
	if err != nil {
		return err
	}
	defer fromDir.Close()
	toDir, err := to.Open(".")
	if err != nil {
		return err
	}
	defer toDir.Close()
	return renameNoReplace(fromDir, filepath.Base(oldName), toDir, filepath.Base(newName))
}

func gzipReader(r io.Reader) (io.ReadCloser, error) {
	return gzip.NewReader(r)
}

func xzReader(r io.Reader) (io.ReadCloser, error) {
	reader, err := xz.NewReader(r)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(reader), nil
}

func extractTarFile(file *os.File, staging *os.Root, rootName, rootMode string, opener func(io.Reader) (io.ReadCloser, error)) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// The xz decoder reads a byte at a time, so an unbuffered file makes every
	// byte a read syscall, which crawls on a container bind mount.
	plain, err := opener(bufio.NewReaderSize(file, 1<<20))
	if err != nil {
		return err
	}
	defer plain.Close()
	reader := tar.NewReader(plain)
	var entries int
	var expanded int64
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		entries++
		if entries > maxArchiveEntries {
			return fmt.Errorf("archive exceeds entry limit")
		}
		if header.Typeflag == tar.TypeXGlobalHeader || header.Typeflag == tar.TypeXHeader {
			continue
		}
		name, err := normalizeMember(header.Name, rootName, rootMode)
		if err != nil {
			return err
		}
		target := filepath.FromSlash(name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := staging.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			expanded += header.Size
			if expanded > maxArchiveBytes {
				return fmt.Errorf("archive exceeds expanded size limit")
			}
			if err := staging.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeFileFrom(staging, target, reader, header.FileInfo().Mode()); err != nil {
				return err
			}
			if err := staging.Chtimes(target, header.ModTime, header.ModTime); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := rejectUnsafeLink(".", target, header.Linkname); err != nil {
				return err
			}
			if err := staging.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := staging.Symlink(header.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			linkTarget, err := normalizeMember(header.Linkname, rootName, rootMode)
			if err != nil {
				return err
			}
			if err := staging.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := staging.Link(filepath.FromSlash(linkTarget), target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported archive member type: %s", name)
		}
	}
}

func extractZipFile(file *os.File, staging *os.Root, rootName, rootMode string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	reader, err := zip.NewReader(file, info.Size())
	if err != nil {
		return err
	}
	if len(reader.File) > maxArchiveEntries {
		return fmt.Errorf("archive exceeds entry limit")
	}
	var expanded int64
	for _, file := range reader.File {
		name, err := normalizeMember(file.Name, rootName, rootMode)
		if err != nil {
			return err
		}
		target := filepath.FromSlash(name)
		if strings.HasSuffix(file.Name, "/") || file.FileInfo().IsDir() {
			if err := staging.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		expanded += int64(file.UncompressedSize64)
		if expanded > maxArchiveBytes {
			return fmt.Errorf("archive exceeds expanded size limit")
		}
		if err := staging.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		source, err := file.Open()
		if err != nil {
			return err
		}
		writeErr := writeFileFrom(staging, target, source, file.Mode())
		_ = source.Close()
		if writeErr != nil {
			return writeErr
		}
		if file.Mode().IsRegular() {
			if err := staging.Chtimes(target, file.Modified, file.Modified); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizeMember(raw, rootName, rootMode string) (string, error) {
	value := strings.ReplaceAll(raw, `\`, "/")
	value = strings.TrimPrefix(value, "./")
	if strings.HasSuffix(value, "/") {
		value = strings.TrimSuffix(value, "/")
	}
	if value == "" {
		return "", fmt.Errorf("archive member path has unsafe components: %q", raw)
	}
	if strings.Contains(value, "\x00") || strings.HasPrefix(value, "/") || strings.Contains(value, ":") && len(value) >= 2 && value[1] == ':' {
		return "", fmt.Errorf("archive member path has unsafe components: %q", raw)
	}
	parts := strings.Split(value, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("archive member path has unsafe components: %q", raw)
		}
	}
	if rootMode == "synthetic" {
		return strings.Join(append([]string{rootName}, parts...), "/"), nil
	}
	if parts[0] != rootName {
		return "", fmt.Errorf("archive has an unexpected top-level entry")
	}
	return strings.Join(parts, "/"), nil
}

func rejectUnsafePath(root, target string) error {
	rel, err := filepath.Rel(root, filepath.Clean(target))
	if err != nil {
		return fmt.Errorf("archive member escapes the destination")
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("archive member escapes the destination")
	}
	return nil
}

func rejectUnsafeLink(staging, memberPath, linkname string) error {
	if linkname == "" || strings.Contains(linkname, "\x00") {
		return fmt.Errorf("archive link target is unsafe")
	}
	normalized := strings.ReplaceAll(linkname, `\`, "/")
	if strings.HasPrefix(normalized, "/") || strings.HasPrefix(normalized, "//") || (len(normalized) >= 2 && normalized[1] == ':') {
		return fmt.Errorf("archive link is absolute")
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(memberPath), filepath.FromSlash(normalized)))
	return rejectUnsafePath(staging, resolved)
}

func writeFileFrom(root *os.Root, destination string, source io.Reader, mode os.FileMode) error {
	out, err := root.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, modePerm(mode))
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, source); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func modePerm(mode os.FileMode) os.FileMode {
	perm := mode.Perm()
	if perm == 0 {
		return 0o644
	}
	return perm
}

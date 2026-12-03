package strategy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

type packagePublication struct {
	release          func() error
	root             *os.Root
	path             string
	identity         os.FileInfo
	marker           string
	markerBefore     directSnapshot
	receipt          string
	contents         string
	receiptBefore    directSnapshot
	receiptPublished bool
	destinations     map[string]os.FileInfo
	resuming         bool
	adoptAdditional  bool
}

func (p *Production) beginPackagePublication(pkg catalog.Package, platformID, path string) (*packagePublication, error) {
	if err := p.preflightPackageMetadata(pkg, platformID, path); err != nil {
		return nil, err
	}
	root, err := physicalDirectory(path, true)
	if err != nil {
		return nil, err
	}
	publication := &packagePublication{root: root, path: path, marker: ".keroack-incomplete-" + pkg.ID,
		receipt: filepath.Join(".keroack-receipts", pkg.ID), contents: p.packageReceiptContents(pkg, platformID), destinations: make(map[string]os.FileInfo)}
	if publication.contents == "" {
		root.Close()
		return nil, fmt.Errorf("package has no receipt identity")
	}
	publication.release, err = acquireArchiveLock(root, path)
	if err != nil {
		root.Close()
		return nil, err
	}
	publication.identity, err = root.Stat(".")
	if err == nil {
		err = p.preflightPackageMetadata(pkg, platformID, path)
	}
	if err == nil {
		var parent *os.Root
		parent, err = directDirectory(root, ".keroack-receipts", true)
		if err == nil {
			parent.Close()
		}
	}
	if err == nil {
		publication.receiptBefore, err = snapshotDirectFile(root, publication.receipt)
		if err == nil {
			sum := sha256.Sum256([]byte(publication.contents))
			if publication.receiptBefore.info != nil && publication.receiptBefore.hash != hex.EncodeToString(sum[:]) {
				err = fmt.Errorf("unsupported package receipt; preserving %s", publication.receipt)
			}
		}
	}
	if err == nil {
		before, beforeErr := snapshotDirectFile(root, publication.marker)
		publication.resuming = before.info != nil
		err = beforeErr
		if err == nil {
			sum := sha256.Sum256([]byte(publication.contents))
			expected := hex.EncodeToString(sum[:])
			if before.info != nil && before.hash != expected {
				err = fmt.Errorf("unrecognized incomplete package publication; preserving recovery state")
			} else {
				err = replaceDirectFile(root, publication.marker, io.NopCloser(strings.NewReader(publication.contents)), expected, int64(len(publication.contents)), 0o600, before)
			}
		}
	}
	if err == nil {
		publication.markerBefore, err = snapshotDirectFile(root, publication.marker)
	}
	if err == nil {
		err = publication.checkPaths()
	}
	if err != nil {
		publication.close()
		return nil, err
	}
	return publication, nil
}

func (p *Production) preflightPackageMetadata(pkg catalog.Package, platformID, path string) error {
	if !p.stagingManaged && pkg.RootUnit != nil {
		if _, err := readOwner(path, pkg.ID, *pkg.RootUnit, platformID); err == nil {
			return nil
		}
	}
	root, err := physicalDirectory(path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	contents := p.packageReceiptContents(pkg, platformID)
	for _, name := range []string{"receipt", filepath.Join(".keroack-receipts", pkg.ID), ".keroack-incomplete-" + pkg.ID} {
		_, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if name == "receipt" || contents == "" || !receiptMatches(filepath.Join(path, name), contents) {
			return fmt.Errorf("unsupported package metadata; preserving %s", filepath.Join(path, name))
		}
	}
	return nil
}

func (publication *packagePublication) close() error {
	var err error
	if publication.release != nil {
		err = publication.release()
		publication.release = nil
	}
	return errors.Join(err, publication.root.Close())
}

func (publication *packagePublication) checkPaths() error {
	if err := directoryPathMatches(publication.path, publication.identity); err != nil {
		return err
	}
	for path, identity := range publication.destinations {
		if err := directoryPathMatches(path, identity); err != nil {
			return err
		}
	}
	return nil
}

func (publication *packagePublication) writeReceipt() error {
	if err := publication.checkPaths(); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(publication.contents))
	if err := replaceDirectFile(publication.root, publication.receipt, io.NopCloser(strings.NewReader(publication.contents)), hex.EncodeToString(sum[:]), int64(len(publication.contents)), 0o644, publication.receiptBefore); err != nil {
		return err
	}
	publication.receiptPublished = true
	return nil
}

func (publication *packagePublication) complete() error {
	if !publication.receiptPublished || !receiptMatches(filepath.Join(publication.path, publication.receipt), publication.contents) {
		return fmt.Errorf("package receipt has not been published")
	}
	if err := publication.checkPaths(); err != nil {
		return err
	}
	for path := range publication.destinations {
		root, err := physicalDirectory(path, false)
		if err != nil {
			return err
		}
		err = retireArchiveRecovery(root)
		root.Close()
		if err != nil {
			return err
		}
	}
	if err := publication.checkPaths(); err != nil {
		return err
	}
	if err := unchangedDirectFile(publication.root, publication.marker, publication.markerBefore); err != nil {
		return err
	}
	if err := publication.root.Remove(publication.marker); err != nil {
		return err
	}
	return publication.checkPaths()
}

func retireArchiveRecovery(root *os.Root) error {
	entries, err := fsReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".keroack-publish-") {
			if err := archiveRenameNoReplace(root, entry.Name(), ".keroack-preserved-transaction-"+rand.Text()); err != nil {
				return err
			}
		}
	}
	return nil
}

func fsReadDir(root *os.Root) ([]os.DirEntry, error) {
	file, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return file.ReadDir(-1)
}

func archivePublicationIncomplete(path string) bool {
	root, err := physicalDirectory(path, false)
	if err != nil {
		return true
	}
	defer root.Close()
	entries, err := fsReadDir(root)
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".keroack-publish-") || strings.HasPrefix(entry.Name(), ".keroack-incomplete-") {
			return true
		}
	}
	return false
}

func (p *Production) downloadArtifact(artifact catalog.Artifact) (*os.File, func(), error) {
	if fresh := p.frozenFlutterFresh; fresh != nil {
		if artifact.ID != fresh.artifact.ID || artifact.SHA256 != fresh.artifact.SHA256 {
			return nil, nil, fmt.Errorf("fresh installation archive association changed")
		}
		file, cleanup, err := p.copyArtifact(artifact, true)
		if err != nil {
			return nil, nil, err
		}
		info, err := file.Stat()
		if err != nil || info.Size() != fresh.bytes {
			cleanup()
			return nil, nil, fmt.Errorf("frozen Flutter cached archive must contain exactly %d bytes", fresh.bytes)
		}
		return file, cleanup, nil
	}
	return p.copyArtifact(artifact, false)
}

func (p *Production) copyArtifact(artifact catalog.Artifact, cachedOnly bool) (*os.File, func(), error) {
	root, err := physicalDirectory(p.Layout.Cache, true)
	if err != nil {
		return nil, nil, err
	}
	name := ".keroack-verified-" + rand.Text()
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	// Read only through this handle: without its name the copy goes with its run, however the
	// run ends (killed ones left 1.5 GB copies); where an open file keeps its name (Windows),
	// cleanup removes it.
	_ = root.Remove(name)
	cleanup := func() { file.Close(); root.Remove(name); root.Close() }
	cacheName := archiveCacheFileName(artifact)
	before, err := snapshotDirectFile(root, cacheName)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	var source io.ReadCloser
	limit := artifactDownloadLimit(artifact)
	if before.hash == artifact.SHA256 {
		source, err = directFile(root, cacheName)
	} else if cachedOnly {
		err = fmt.Errorf("operation requires the verified cached archive %s; cache is missing or corrupt", cacheName)
	} else {
		var response *http.Response
		response, err = p.HTTP.Get(artifact.URL)
		if err == nil {
			source = response.Body
			if response.StatusCode != http.StatusOK || response.ContentLength > limit {
				err = fmt.Errorf("artifact download rejected: HTTP %d, length %d", response.StatusCode, response.ContentLength)
			}
		}
	}
	if err == nil {
		hash := sha256.New()
		var written int64
		written, err = io.Copy(io.MultiWriter(file, hash), io.LimitReader(source, limit+1))
		if err == nil && (written > limit || hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256) {
			err = fmt.Errorf("artifact download checksum or size mismatch")
		}
	}
	if source != nil {
		err = errors.Join(err, source.Close())
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err == nil && before.hash != artifact.SHA256 {
		// Cache publication is optional; extraction keeps the verified private file.
		_ = replaceDirectFile(root, cacheName, io.NopCloser(file), artifact.SHA256, limit, 0o644, before)
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return file, cleanup, nil
}

func archiveCacheFileName(artifact catalog.Artifact) string {
	return cacheFileName(artifact.ID) + "-" + artifact.SHA256
}

func (publication *packagePublication) extract(file *os.File, artifact catalog.Artifact, destination string, flatten, replaceExisting bool, commit func(*os.Root) error) error {
	if err := requirePhysicalDirectory(destination, true); err != nil {
		return err
	}
	info, err := os.Lstat(destination)
	if err != nil {
		return err
	}
	publication.destinations[destination] = info
	return extractArchiveFile(file, *artifact.Archive, destination, *artifact.ArchiveRootName, *artifact.ArchiveRootMode, artifact.ArchiveSubroot, flatten, replaceExisting, publication.adoptAdditional, commit)
}

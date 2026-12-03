package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

type archiveExtractionMetadataRepair struct {
	archive  *os.File
	path     string
	root     *os.Root
	identity os.FileInfo
	owner    directSnapshot
	receipt  directSnapshot
}

// RepairExtractionMetadata republishes the same archive through managed replacement;
// it cannot acquire supply, install prerequisites, or change package identity.
func (p *Production) RepairExtractionMetadata(pkg catalog.Package, platform string, roots map[string]string) engine.InstallResult {
	failed := func(err error) engine.InstallResult {
		return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
	}
	if pkg.Strategy != catalog.StrategyDirectArchive || pkg.RootUnit == nil || len(pkg.CompanionRoots[platform]) != 0 || roots[*pkg.RootUnit] == "" {
		return failed(fmt.Errorf("extraction metadata repair requires one direct-archive package and its explicit root"))
	}
	path, err := p.Layout.packageRoot(p.Catalog, pkg, platform, roots)
	if err != nil {
		return failed(err)
	}
	owner, err := readOwner(path, pkg.ID, *pkg.RootUnit, platform)
	if err != nil {
		return failed(err)
	}
	if owner.Identity != desiredManagedIdentity(p, pkg, platform) || !p.packageReceiptReady(pkg, platform, path) {
		return failed(fmt.Errorf("extraction metadata repair requires unchanged ownership and receipt identity"))
	}
	if err := verifyOwnedSnapshot(path, owner); err != nil {
		return failed(err)
	}
	if probe := p.Probe(pkg, platform, roots); probe.State != engine.ProbeReady {
		return failed(fmt.Errorf("extraction metadata repair requires an already-ready root: %s", probe.Detail))
	}
	artifact, err := p.artifactFor(pkg, platform)
	if err != nil {
		return failed(err)
	}
	if artifact.Archive == nil || artifact.ArchiveRootName == nil || artifact.ArchiveRootMode == nil {
		return failed(fmt.Errorf("the selected archive has no extraction layout"))
	}
	root, err := physicalDirectory(path, false)
	if err != nil {
		return failed(err)
	}
	defer root.Close()
	repair := &archiveExtractionMetadataRepair{path: path, root: root}
	repair.identity, err = root.Stat(".")
	if err != nil {
		return failed(err)
	}
	repair.owner, err = snapshotDirectFile(root, managedOwnerFile)
	if err != nil {
		return failed(err)
	}
	repair.receipt, err = snapshotDirectFile(root, filepath.Join(".keroack-receipts", pkg.ID))
	if err != nil {
		return failed(err)
	}
	archive, cleanup, err := p.copyArtifact(artifact, true)
	if err != nil {
		return failed(err)
	}
	defer cleanup()
	repair.archive = archive
	p.extractionMetadataRepair = repair
	defer func() { p.extractionMetadataRepair = nil }()
	return p.installManagedReplacement(pkg, platform, nil, roots)
}

func (repair *archiveExtractionMetadataRepair) validate(pkg catalog.Package, platform string, staged *os.Root) error {
	if err := directoryPathMatches(repair.path, repair.identity); err != nil {
		return err
	}
	for name, snapshot := range map[string]directSnapshot{managedOwnerFile: repair.owner, filepath.Join(".keroack-receipts", pkg.ID): repair.receipt} {
		if err := unchangedDirectFile(repair.root, name, snapshot); err != nil {
			return err
		}
	}
	if err := verifyOwnedRoot(repair.path, pkg.ID, *pkg.RootUnit, platform); err != nil {
		return err
	}
	entries, err := fsReadDir(staged)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".keroack-") {
			continue
		}
		if err := archiveContainsEntries(staged, repair.root, entry.Name()); err != nil {
			return fmt.Errorf("extraction metadata repair refuses archive content or mode conflict: %w", err)
		}
	}
	return directoryPathMatches(repair.path, repair.identity)
}

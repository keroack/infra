package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/platform"
	"github.com/keroack/infra/provision/internal/sccache"
)

// DescribeSccacheExecutable verifies the selected catalog-managed raw executable.
// roots is the caller's already selected root map, including remembered exact overrides.
// The result is a read-only snapshot, not a lifetime lease or deletion authority.
func (p *Production) DescribeSccacheExecutable(pkg catalog.Package, platformID string, roots map[string]string) (sccache.ExecutableIdentity, error) {
	return p.describeSccacheExecutable(pkg, platformID, roots, directDigest)
}

func (p *Production) describeSccacheExecutable(pkg catalog.Package, platformID string, roots map[string]string, digest func(*os.File) (string, error)) (sccache.ExecutableIdentity, error) {
	var empty sccache.ExecutableIdentity
	osName, _ := platform.NativeOS(runtime.GOOS)
	arch, _ := platform.NativeArchitecture(runtime.GOARCH)
	if platformID != string(osName)+"-"+string(arch) || !pkg.ValidRuntimePolicy(platformID) ||
		(pkg.Strategy != catalog.StrategyDirectArchive && pkg.Strategy != catalog.StrategyDirectExecutable) {
		return empty, fmt.Errorf("raw executable requires a native managed direct selection")
	}
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return empty, err
	}
	matches := 0
	for _, id := range pkg.Artifacts {
		if candidate, ok := p.Catalog.Artifacts[id]; ok && candidate.Platform == platformID {
			matches++
		}
	}
	if matches != 1 || (pkg.Strategy == catalog.StrategyDirectArchive && (artifact.InstalledExecutable == nil || *artifact.InstalledExecutable == "")) {
		return empty, fmt.Errorf("raw executable requires unambiguous artifact and executable evidence")
	}
	name, err := directExecutableName(pkg, artifact, platformID)
	if err != nil {
		return empty, err
	}
	expected := artifact.SHA256
	if pkg.Strategy == catalog.StrategyDirectArchive {
		matches, expected = 0, ""
		for _, critical := range artifact.CriticalFiles {
			if filepath.FromSlash(critical.Path) == name {
				matches++
				expected = critical.SHA256
			}
		}
		if matches != 1 {
			return empty, fmt.Errorf("raw executable requires one pinned installed-file digest")
		}
	}
	path, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return empty, err
	}
	root, err := sccacheDescriptorRoot(path)
	if err != nil {
		return empty, err
	}
	defer root.Close()
	rootInfo, err := root.Stat(".")
	if err != nil {
		return empty, err
	}
	receiptReady := func() bool {
		if pkg.Strategy == catalog.StrategyDirectExecutable {
			ready, err := directReceipt(root, artifact.SHA256)
			return err == nil && ready
		}
		return p.packageReceiptReady(pkg, platformID, path)
	}
	if !receiptReady() {
		return empty, fmt.Errorf("raw executable receipt mismatch")
	}
	file, err := directFile(root, name)
	if err != nil {
		return empty, err
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return empty, err
	}
	fileID, err := sccache.ExecutableFileIdentity(file)
	if err != nil {
		return empty, err
	}
	actual, err := digest(file)
	if err != nil || actual != expected {
		return empty, fmt.Errorf("raw executable checksum mismatch: %v", err)
	}
	selected := filepath.Join(path, name)
	if err := directExecutableAccess(selected); err != nil {
		return empty, err
	}
	if !receiptReady() || (pkg.Strategy == catalog.StrategyDirectArchive && !p.criticalFilesReady(pkg, platformID, path)) {
		return empty, fmt.Errorf("raw executable evidence changed during verification")
	}
	currentDigest, err := directDigest(file)
	if err != nil || currentDigest != expected {
		return empty, fmt.Errorf("raw executable checksum changed during verification: %v", err)
	}
	// Reopen through the physical walk: held handles alone could still name a
	// detached payload after a concurrent replacement of an ancestor or root.
	currentRoot, err := sccacheDescriptorRoot(path)
	if err != nil {
		return empty, err
	}
	defer currentRoot.Close()
	currentRootInfo, err := currentRoot.Stat(".")
	if err != nil || !os.SameFile(rootInfo, currentRootInfo) {
		return empty, fmt.Errorf("raw executable root changed during verification")
	}
	current, err := directFile(currentRoot, name)
	if err != nil {
		return empty, err
	}
	defer current.Close()
	currentID, err := sccache.ExecutableFileIdentity(current)
	after, statErr := current.Stat()
	if err != nil || statErr != nil || currentID != fileID || !os.SameFile(before, after) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || before.Mode() != after.Mode() {
		return empty, fmt.Errorf("raw executable changed during verification")
	}
	return sccache.ExecutableIdentity{Path: selected, SHA256: expected, FileID: fileID}, nil
}

func sccacheDescriptorRoot(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return nil, fmt.Errorf("raw executable requires an exact physical root")
	}
	volume := filepath.VolumeName(path) + string(filepath.Separator)
	base, err := physicalDirectory(volume, false)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	relative, err := filepath.Rel(volume, path)
	if err != nil {
		return nil, err
	}
	return directDirectory(base, relative, false)
}

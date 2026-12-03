package strategy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
)

const maxPackageRetentionBytes = 1 << 20

type packageObservation struct {
	Path  string          `json:"path"`
	Owner PackageIdentity `json:"owner"`
	Since time.Time       `json:"since"`
}

type packageRetentionCheckpoint struct {
	Schema       int                  `json:"schema"`
	Generation   uint64               `json:"generation"`
	Observations []packageObservation `json:"observations"`
}

func (p *Production) packageRetentionPath(platform string) string {
	return filepath.Join(p.Layout.State, "package-retention-"+platform+".json")
}

func (p *Production) readPackageRetention(platform string, now time.Time) (packageRetentionCheckpoint, fileState, error) {
	checkpoint := packageRetentionCheckpoint{Schema: 1, Observations: []packageObservation{}}
	if _, ok := p.Catalog.Platforms[platform]; !ok {
		return checkpoint, fileState{}, fmt.Errorf("unknown package retention platform: %s", platform)
	}
	// Admit the entire state path, including ancestors, before a bounded state read.
	root, err := packageRetentionDirectory(p.Layout.State)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return checkpoint, fileState{}, err
	}
	if err == nil {
		root.Close()
	}
	path := p.packageRetentionPath(platform)
	before, err := readBoundedFileState(path, maxPackageRetentionBytes)
	if err != nil || !before.exists {
		return checkpoint, before, err
	}
	if err := readManagedJSON(path, &checkpoint, maxPackageRetentionBytes); err != nil {
		return checkpoint, before, err
	}
	if checkpoint.Schema != 1 || checkpoint.Generation == 0 || checkpoint.Generation == ^uint64(0) || checkpoint.Observations == nil {
		return checkpoint, before, fmt.Errorf("unsupported package retention checkpoint: %s", path)
	}
	previous := ""
	for _, item := range checkpoint.Observations {
		address, err := rootAddress(item.Path, platform)
		owner := item.Owner
		pkg, ownerErr := p.Catalog.RootOwner(owner.Unit, platform)
		_, managed := managedInstallers[pkg.Strategy]
		if ownerErr != nil || pkg.ID != owner.Package || !managed || !pkg.ValidRuntimePolicy(platform) {
			return checkpoint, before, fmt.Errorf("unsupported package retention ownership at %s", item.Path)
		}
		if err != nil || !filepath.IsAbs(item.Path) || address != item.Path || item.Path <= previous || owner.Platform != platform || !catalog.ValidInstallUnit(owner.Package) || !catalog.ValidInstallUnit(owner.Unit) || !catalog.ValidRootVersion(owner.Version) || !validManagedDigest(owner.Identity) || !validManagedDigest(owner.Owner) || owner.Transaction == "" || item.Since.IsZero() || item.Since.After(now) || item.Since.Location() != time.UTC {
			return checkpoint, before, fmt.Errorf("invalid package retention observation at %s", item.Path)
		}
		previous = item.Path
	}
	return checkpoint, before, nil
}

func (observation packageObservation) expired(maxAge time.Duration, now time.Time) bool {
	return maxAge != 0 && now.Sub(observation.Since) >= maxAge
}

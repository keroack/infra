package strategy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
)

// ErrPackageCacheProtected prohibits generic removal without granting package ownership or retirement authority.
var ErrPackageCacheProtected = errors.New("managed installation state")

// Snapshot projection uses catalog's package types and owner/version resolver; it
// never reloads a holder's mutable working tree in place of the discovered bytes.
func (p *Production) packageRetentionClaims(platform string, snapshots []config.CatalogSnapshot) (map[string]bool, error) {
	live := map[string]bool{}
	for _, snapshot := range snapshots {
		scoped, err := NewPackageRetentionPlanner(snapshot, p.Layout)
		if err != nil {
			return live, err
		}
		cat := scoped.Catalog
		if _, ok := cat.Platforms[platform]; !ok {
			return live, fmt.Errorf("catalog %s lacks platform %s", snapshot.Source, platform)
		}
		overrides, _, err := scoped.readRootBases(platform)
		if err != nil {
			return live, fmt.Errorf("%s: %w", snapshot.Source, err)
		}
		for _, id := range slices.Sorted(maps.Keys(cat.Packages)) {
			pkg := cat.Packages[id]
			if !slices.Contains(pkg.Platforms, platform) {
				continue
			}
			for _, unit := range packageRootUnits(pkg, platform) {
				root, err := p.Layout.defaultRoot(cat, unit, platform)
				if err != nil {
					return live, fmt.Errorf("%s: %w", snapshot.Source, err)
				}
				if override := overrides[unit]; override != "" {
					root = override
				}
				address, err := rootAddress(root, platform)
				if err != nil {
					return live, err
				}
				live[address] = true
			}
		}
	}
	return live, nil
}

// packageRetentionDirectory admits every component without following a link.
func packageRetentionDirectory(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("unsafe package retention directory: %s", path)
	}
	base := filepath.VolumeName(path) + string(filepath.Separator)
	root, err := physicalDirectory(base, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	relative, err := filepath.Rel(base, path)
	if err != nil {
		return nil, err
	}
	return directDirectory(root, relative, false)
}

func (p *Production) packageRetentionOwner(path, packageID, unit, platform string) (PackageIdentity, error) {
	root, err := packageRetentionDirectory(path)
	if err != nil {
		return PackageIdentity{}, err
	}
	root.Close()
	pkg := p.Catalog.Packages[packageID]
	pkg.RootUnit = &unit
	if _, err := p.Layout.packageRoot(p.Catalog, pkg, platform, map[string]string{unit: path}); err != nil {
		return PackageIdentity{}, err
	}
	owner, err := readOwner(path, packageID, unit, platform)
	if err != nil {
		return PackageIdentity{}, err
	}
	if owner.Schema != 2 || !catalog.ValidRootVersion(owner.Version) {
		return PackageIdentity{}, fmt.Errorf("legacy or invalid version ownership at %s", path)
	}
	body, _ := json.Marshal(owner)
	digest := sha256.Sum256(body)
	return PackageIdentity{Package: owner.Package, Unit: owner.Unit, Platform: owner.Platform, Version: owner.Version, Identity: owner.Identity, Transaction: owner.Transaction, Owner: hex.EncodeToString(digest[:])}, nil
}

func (p *Production) packageRetentionRoots(platform string, retiring map[string]bool) ([]PackageRetentionRoot, []string, []string, bool) {
	exclusionsComplete := true
	protected := map[string]bool{}
	roots := map[string]PackageRetentionRoot{}
	failures := []string{}
	add := func(unit, path, version string) {
		address, err := rootAddress(path, platform)
		if err == nil {
			protected[address] = true
		} else {
			protected[path] = true
		}
		if retiring[path] {
			return
		}
		pkg, err := p.Catalog.RootOwner(unit, platform)
		if err != nil {
			return
		}
		if _, managed := managedInstallers[pkg.Strategy]; !managed || !pkg.ValidRuntimePolicy(platform) {
			return
		}
		owner, err := p.packageRetentionOwner(path, pkg.ID, unit, platform)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		address, addressErr := rootAddress(path, platform)
		if addressErr != nil {
			failures = append(failures, addressErr.Error())
			return
		}
		item := PackageRetentionRoot{Path: address, Owner: owner, Status: "keep"}
		if err != nil {
			item.Why = err.Error()
		} else if version != "" && owner.Version != version {
			item.Why = "ownership version differs from managed address"
		}
		if item.Why != "" {
			failures = append(failures, fmt.Sprintf("%s: %s", path, item.Why))
		}
		if previous, ok := roots[address]; ok && (previous.Owner.Package != "" || owner.Package == "" && previous.Why < item.Why) {
			return
		}
		roots[address] = item
	}
	base, err := packageRetentionDirectory(p.Layout.Packages)
	if err == nil {
		defer base.Close()
		for unit := range p.Catalog.RootUnits {
			directory, err := directDirectory(base, unit, false)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				failures = append(failures, err.Error())
				continue
			}
			entries, readErr := fsReadDir(directory)
			directory.Close()
			if readErr != nil {
				failures = append(failures, readErr.Error())
				continue
			}
			// A legacy unit payload is never an inventory of version children.
			legacy := false
			for _, entry := range entries {
				if entry.Name() == managedOwnerFile {
					legacy = true
				}
			}
			if legacy {
				continue
			}
			for _, entry := range entries {
				if catalog.ValidRootVersion(entry.Name()) && (entry.IsDir() || entry.Type()&os.ModeSymlink != 0) {
					add(unit, filepath.Join(p.Layout.Packages, unit, entry.Name()), entry.Name())
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		failures = append(failures, err.Error())
	}
	catalogs, err := packageRetentionDirectory(filepath.Join(p.Layout.State, "catalogs"))
	if err == nil {
		defer catalogs.Close()
		entries, readErr := fsReadDir(catalogs)
		if readErr != nil {
			exclusionsComplete = false
			failures = append(failures, readErr.Error())
		}
		for _, entry := range entries {
			if !validManagedDigest(entry.Name()) {
				continue
			}
			scoped := *p.Catalog
			scoped.Digest = entry.Name()
			reader := Production{Catalog: &scoped, Layout: p.Layout}
			overrides, state, err := reader.readRootBases(platform)
			if err == nil && !state.exists {
				err = fmt.Errorf("missing root override state for %s", platform)
			}
			if err != nil {
				err = fmt.Errorf("discover remembered roots for catalog %s: %w", entry.Name(), err)
				exclusionsComplete = false
				failures = append(failures, err.Error())
				continue
			}
			for unit, path := range overrides {
				add(unit, path, "")
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		exclusionsComplete = false
		failures = append(failures, err.Error())
	}
	result := make([]PackageRetentionRoot, 0, len(roots))
	for _, item := range roots {
		result = append(result, item)
	}
	slices.SortFunc(result, func(a, b PackageRetentionRoot) int { return strings.Compare(a.Path, b.Path) })
	return result, slices.Sorted(maps.Keys(protected)), failures, exclusionsComplete
}

// NewPackageRetentionPlanner projects discovered bytes onto existing catalog root semantics.
// Missing or newer root declarations leave retention incomplete, preserving all packages.
func NewPackageRetentionPlanner(snapshot config.CatalogSnapshot, layout Layout) (*Production, error) {
	var wire struct {
		Schema    int                `json:"schema"`
		Packages  []catalog.Package  `json:"packages"`
		RootUnits []catalog.RootUnit `json:"root_units"`
		Platforms []catalog.Platform `json:"platforms"`
	}
	if len(snapshot.Bytes) > 2<<20 || json.Unmarshal(snapshot.Bytes, &wire) != nil || wire.Schema != catalog.Schema || wire.Packages == nil || wire.RootUnits == nil {
		return nil, fmt.Errorf("cannot resolve managed roots for %s (%s): unsupported catalog snapshot", snapshot.Holder, snapshot.Source)
	}
	if err := retentionSnapshotKeys(snapshot.Bytes); err != nil {
		return nil, fmt.Errorf("%s: %w", snapshot.Source, err)
	}
	cat := &catalog.Catalog{Digest: snapshot.Digest(), Packages: map[string]catalog.Package{}, RootUnits: map[string]catalog.RootUnit{}, Platforms: map[string]catalog.Platform{}}
	for _, pkg := range wire.Packages {
		if _, ok := cat.Packages[pkg.ID]; ok {
			return nil, fmt.Errorf("duplicate retention package in %s", snapshot.Source)
		}
		cat.Packages[pkg.ID] = pkg
	}
	for _, unit := range wire.RootUnits {
		if _, ok := cat.RootUnits[unit.ID]; ok {
			return nil, fmt.Errorf("duplicate retention root unit in %s", snapshot.Source)
		}
		cat.RootUnits[unit.ID] = unit
	}
	for _, target := range wire.Platforms {
		if _, ok := cat.Platforms[target.ID]; ok {
			return nil, fmt.Errorf("duplicate retention platform in %s", snapshot.Source)
		}
		cat.Platforms[target.ID] = target
	}
	return &Production{Catalog: cat, Layout: layout}, nil
}

// encoding/json accepts duplicate names. A root projection must not hide an earlier
// live claim behind a later value; limit nesting while checking names in every object.
func retentionSnapshotKeys(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	type object struct {
		names map[string]bool
		key   bool
	}
	stack := []object{}
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if delimiter, ok := token.(json.Delim); ok && (delimiter == '}' || delimiter == ']') {
			stack = stack[:len(stack)-1]
			continue
		}
		if len(stack) > 0 {
			parent := &stack[len(stack)-1]
			if parent.names != nil && parent.key {
				name, ok := token.(string)
				if !ok || parent.names[name] {
					return fmt.Errorf("duplicate snapshot object key")
				}
				parent.names[name] = true
				parent.key = false
				continue
			}
			parent.key = true
		}
		if delimiter, ok := token.(json.Delim); ok {
			next := object{}
			if delimiter == '{' {
				next = object{names: map[string]bool{}, key: true}
			}
			stack = append(stack, next)
			if len(stack) > 32 {
				return fmt.Errorf("snapshot nesting exceeds 32")
			}
		}
	}
}

// CheckPackageCacheRemoval rejects managed state and inspection uncertainty. It
// does not grant ownership or authority to retire an installation.
func CheckPackageCacheRemoval(path string) error {
	address, err := lockPath(path)
	if err != nil {
		return err
	}
	before, err := os.Lstat(address)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	markers := []string{managedOwnerFile, replacementMarker, removalDirectory}
	for ancestor := filepath.Dir(address); ; ancestor = filepath.Dir(ancestor) {
		for _, marker := range markers {
			name := filepath.Join(ancestor, marker)
			if _, err := os.Lstat(name); err == nil {
				return fmt.Errorf("%w at %s", ErrPackageCacheProtected, name)
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if filepath.Dir(ancestor) == ancestor {
			break
		}
	}
	if err := filepath.WalkDir(address, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if slices.Contains(markers, entry.Name()) {
			return fmt.Errorf("%w at %s", ErrPackageCacheProtected, name)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if cacheReparsePoint(info) && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("unrecognized cache removal reparse point at %s", name)
		}
		return nil
	}); err != nil {
		return err
	}
	after, err := os.Lstat(address)
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) {
		return fmt.Errorf("cache removal target changed at %s", address)
	}
	return nil
}

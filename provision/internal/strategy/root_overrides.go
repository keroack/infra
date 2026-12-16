package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/platform"
)

type rootBase struct {
	Unit string `json:"unit"`
	Base string `json:"base"`
}

type rootBaseState struct {
	Schema int        `json:"schema"`
	Roots  []rootBase `json:"roots"`
}

func packageRootUnits(pkg catalog.Package, platformID string) []string {
	units := append([]string{}, pkg.CompanionRoots[platformID]...)
	if pkg.RootUnit != nil {
		units = append(units, *pkg.RootUnit)
	}
	return units
}

func (p *Production) ResolveRoots(packages []catalog.Package, platformID string, overrides map[string]string) (map[string]string, error) {
	saved, _, err := p.readRootBases(platformID)
	if err != nil {
		return nil, err
	}
	p.rootSnapshot = saved
	resolved := map[string]string{}
	defaults := map[string]string{}
	selected := maps.Clone(saved)
	for unit, base := range overrides {
		if err := p.validateRootBase(unit, base, platformID); err != nil {
			return nil, err
		}
		selected[unit] = base
	}
	p.inheritRootBases(packages, platformID, selected)
	for _, pkg := range packages {
		for _, unit := range packageRootUnits(pkg, platformID) {
			unitPackage := pkg
			unitPackage.RootUnit = &unit
			base, err := p.Layout.packageRoot(p.Catalog, unitPackage, platformID, selected)
			if err != nil {
				return nil, err
			}
			defaults[unit] = p.defaultRootBase(unit, platformID)
			resolved[unit] = base
		}
	}
	for unit, base := range overrides {
		if saved[unit] != "" && saved[unit] != base {
			return nil, fmt.Errorf("managed root %s is already selected at %s; relocation is not supported", unit, saved[unit])
		}
		// A default root is not remembered, so an install already there is what selects it.
		owner, ownerErr := p.Catalog.RootOwner(unit, platformID)
		if saved[unit] == "" && defaults[unit] != "" && defaults[unit] != base && managedRootPresent(defaults[unit]) && ownerErr == nil && p.validateDefaultIdentity(owner, unit, platformID, defaults[unit]) == nil {
			return nil, fmt.Errorf("managed root %s is already selected at %s; relocation is not supported", unit, defaults[unit])
		}
		resolved[unit] = base
	}
	addresses := map[string]string{}
	for unit, root := range resolved {
		address, err := rootAddress(root, platformID)
		if err != nil {
			return nil, err
		}
		for other, previous := range addresses {
			if address == previous || strings.HasPrefix(address, previous+string(filepath.Separator)) || strings.HasPrefix(previous, address+string(filepath.Separator)) {
				return nil, fmt.Errorf("overlapping managed roots: %s and %s", unit, other)
			}
		}
		addresses[unit] = address
	}
	if err := p.installRoots.lock(resolved); err != nil {
		return nil, err
	}
	return resolved, nil
}

func rootAddress(root, platformID string) (string, error) {
	address, err := lockPath(root)
	osName, _, qualified := strings.Cut(platformID, "-")
	if policy, policyErr := platform.ForOS(platform.OS(osName)); qualified && policyErr == nil {
		address = policy.AddressKey(address)
	}
	return address, err
}

func (p *Production) rootBasesPath(platformID string) (string, error) {
	return p.catalogRootBasesPath(p.Catalog.Digest, platformID)
}

func (p *Production) catalogRootBasesPath(digest, platformID string) (string, error) {
	if _, ok := p.Catalog.Platforms[platformID]; !ok {
		return "", fmt.Errorf("unknown root platform: %s", platformID)
	}
	return filepath.Join(p.Layout.State, "catalogs", digest, "root-overrides-"+platformID+".json"), nil
}

// inheritRootBases selects, for a package this catalog has neither remembered nor installed at
// its default, a root another catalog remembered that holds the identity this catalog wants, so a
// pin bump that leaves a package alone keeps finding it. It reads, and remembers nothing.
func (p *Production) inheritRootBases(packages []catalog.Package, platformID string, selected map[string]string) {
	catalogs, _ := os.ReadDir(filepath.Join(p.Layout.State, "catalogs"))
	records := make([]map[string]string, 0, len(catalogs))
	for _, entry := range catalogs {
		bases, _, _ := p.readCatalogRootBases(entry.Name(), platformID)
		records = append(records, bases)
	}
	for _, pkg := range packages {
		units := packageRootUnits(pkg, platformID)
		candidates := slices.DeleteFunc(slices.Clone(records), func(bases map[string]string) bool {
			return slices.ContainsFunc(units, func(unit string) bool { return bases[unit] == "" })
		})
		if len(candidates) == 0 || slices.ContainsFunc(units, func(unit string) bool { return selected[unit] != "" }) {
			continue
		}
		identity := desiredManagedIdentity(p, pkg, platformID)
		holds := func(bases map[string]string) bool {
			for _, unit := range units {
				owner, err := readOwner(bases[unit], pkg.ID, unit, platformID)
				if err != nil || owner.Identity != identity {
					return false
				}
			}
			return true
		}
		defaults := map[string]string{}
		for _, unit := range units {
			defaults[unit] = p.defaultRootBase(unit, platformID)
		}
		if holds(defaults) {
			continue
		}
		for _, bases := range candidates {
			if holds(bases) {
				for _, unit := range units {
					selected[unit] = bases[unit]
				}
			}
		}
	}
}

func (p *Production) validateRootBase(unit, base, platformID string) error {
	if _, known := p.Catalog.RootUnits[unit]; !known {
		return fmt.Errorf("invalid remembered root base: %s", unit)
	}
	return p.validateRememberedRootBase(unit, base, platformID)
}

func (p *Production) validateRememberedRootBase(unit, base, platformID string) error {
	if !catalog.ValidInstallUnit(unit) || !filepath.IsAbs(base) || filepath.Clean(base) != base || strings.ContainsAny(base, "\x00\n\r;&|`$<>") {
		return fmt.Errorf("invalid remembered root base: %s", unit)
	}
	return nil
}

func (p *Production) readRootBases(platformID string) (map[string]string, fileState, error) {
	return p.readCatalogRootBases(p.Catalog.Digest, platformID)
}

func (p *Production) readCatalogRootBases(digest, platformID string) (map[string]string, fileState, error) {
	path, err := p.catalogRootBasesPath(digest, platformID)
	if err != nil {
		return nil, fileState{}, err
	}
	root, err := physicalDirectory(p.Layout.State, false)
	if err == nil {
		defer root.Close()
		root, err = directDirectory(root, filepath.Join("catalogs", digest), false)
		if err == nil {
			defer root.Close()
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, fileState{}, nil
	}
	if err != nil {
		return nil, fileState{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, fileState{}, nil
	}
	if err != nil {
		return nil, fileState{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 65536 {
		return nil, fileState{}, fmt.Errorf("root override state must be a bounded physical file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fileState{}, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, fileState{}, fmt.Errorf("root override state changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 65537))
	if err != nil || len(data) > 65536 {
		return nil, fileState{}, fmt.Errorf("cannot read bounded root override state: %v", err)
	}
	var state rootBaseState
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return nil, fileState{}, fmt.Errorf("invalid root override state: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fileState{}, fmt.Errorf("trailing root override state")
	}
	if state.Schema != 1 {
		return nil, fileState{}, fmt.Errorf("unsupported root override schema; preserving existing state")
	}
	canonical, _ := json.Marshal(state)
	if !bytes.Equal(bytes.TrimSpace(data), canonical) {
		return nil, fileState{}, fmt.Errorf("root override state is not canonical")
	}
	saved := map[string]string{}
	for _, entry := range state.Roots {
		if saved[entry.Unit] != "" {
			return nil, fileState{}, fmt.Errorf("duplicate root override state: %s", entry.Unit)
		}
		// A unit this catalog lacks belongs to another pin's engine: keep its record.
		if err := p.validateRememberedRootBase(entry.Unit, entry.Base, platformID); err != nil {
			return nil, fileState{}, err
		}
		saved[entry.Unit] = entry.Base
	}
	return saved, fileState{exists: true, data: data, mode: info.Mode().Perm(), info: info}, nil
}

// managedRootPresent is whether a root holds a managed installation.
func managedRootPresent(root string) bool {
	_, err := os.Lstat(filepath.Join(root, ".keroack-managed.json"))
	return err == nil
}

// defaultRootBase is where a package's unit lives without an override.
func (p *Production) defaultRootBase(unit, platformID string) string {
	base, _ := p.Layout.defaultRoot(p.Catalog, unit, platformID)
	return base
}

// prepareRootBases remembers the package's root overrides. A root at its default needs no
// memory, and an engine pinned before its unit existed refuses a record of a unit it does not
// know, so a default is never written and an older record of one, for any unit, goes at the
// next write.
func (p *Production) prepareRootBases(pkg catalog.Package, platformID string, roots map[string]string) ([]fileMutation, map[string]string, error) {
	saved, before, err := p.readRootBases(platformID)
	if err != nil {
		return nil, nil, err
	}
	changed := false
	for _, unit := range packageRootUnits(pkg, platformID) {
		base := roots[unit]
		if p.rootSnapshot != nil && saved[unit] != p.rootSnapshot[unit] && saved[unit] != base {
			return nil, nil, fmt.Errorf("root override changed during installation: %s", unit)
		}
		if base == "" {
			continue
		}
		if base == p.defaultRootBase(unit, platformID) {
			if _, recorded := saved[unit]; recorded {
				delete(saved, unit)
				changed = true
			}
		} else if saved[unit] != base {
			saved[unit] = base
			changed = true
		}
	}
	for unit, base := range saved {
		if base == p.defaultRootBase(unit, platformID) {
			delete(saved, unit)
			changed = true
		}
	}
	if !changed {
		return nil, saved, nil
	}
	units := make([]string, 0, len(saved))
	for unit := range saved {
		units = append(units, unit)
	}
	sort.Strings(units)
	entries := make([]rootBase, 0, len(units))
	for _, unit := range units {
		entries = append(entries, rootBase{Unit: unit, Base: saved[unit]})
	}
	data, err := json.Marshal(rootBaseState{Schema: 1, Roots: entries})
	if err != nil {
		return nil, nil, err
	}
	data = append(data, '\n')
	if bytes.Equal(data, before.data) {
		return nil, saved, nil
	}
	path, _ := p.rootBasesPath(platformID)
	return []fileMutation{{path: path, before: before, after: data, mode: 0o600}}, saved, nil
}

func (p *Production) persistRootBases(pkg catalog.Package, platformID string, roots map[string]string) (result error) {
	unlock, err := acquirePublicationLock(p.Layout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, unlock()) }()
	mutations, saved, err := p.prepareRootBases(pkg, platformID, roots)
	if err != nil {
		return err
	}
	if err := (DefaultPublisher{Layout: p.Layout}).publishMutations(mutations, nil); err != nil {
		return err
	}
	if saved != nil {
		p.acceptRootSnapshot(pkg, platformID, saved)
	}
	return nil
}

func (p *Production) acceptRootSnapshot(pkg catalog.Package, platformID string, saved map[string]string) {
	if p.rootSnapshot == nil {
		p.rootSnapshot = make(map[string]string)
	}
	for _, unit := range packageRootUnits(pkg, platformID) {
		if base := saved[unit]; base != "" {
			p.rootSnapshot[unit] = base
		} else {
			delete(p.rootSnapshot, unit)
		}
	}
}

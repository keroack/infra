package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/platform"
)

// The layout vocabulary, its native fact collection and its resolution live
// behind the platform boundary; these declarations keep the strategy-facing API
// and its field names stable. Layout is a defined type because the versioned
// root helpers below are its methods.
type (
	Layout       platform.Layout
	PathFacts    = platform.PathFacts
	ShellKind    = platform.ShellKind
	ShellProfile = platform.ShellProfile
)

const (
	ShellPOSIX      = platform.ShellPOSIX
	ShellBash       = platform.ShellBash
	ShellZsh        = platform.ShellZsh
	ShellPowerShell = platform.ShellPowerShell
)

// FactsFromEnvironment collects the native host's path facts.
func FactsFromEnvironment() PathFacts { return platform.FactsFromEnvironment() }

// ResolveLayout resolves one platform's managed roots and shell profiles from
// native path facts.
func ResolveLayout(platformID string, facts PathFacts) (Layout, error) {
	layout, err := platform.ResolveLayout(platformID, facts)
	return Layout(layout), err
}

func (l Layout) defaultRoot(cat *catalog.Catalog, unit, platformID string) (string, error) {
	owner, err := cat.RootOwner(unit, platformID)
	if err != nil {
		return "", err
	}
	return filepath.Join(l.Packages, unit, owner.EffectiveVersion(platformID)), nil
}

func (l Layout) packageRoot(cat *catalog.Catalog, pkg catalog.Package, platformID string, roots map[string]string) (string, error) {
	if pkg.RootUnit == nil || *pkg.RootUnit == "" {
		return filepath.Join(l.State, pkg.ID), nil
	}
	unit := *pkg.RootUnit
	root, err := l.defaultRoot(cat, unit, platformID)
	if err != nil {
		return "", err
	}
	if override := roots[unit]; override != "" {
		root = override
	}
	if parent, version := filepath.Dir(root), filepath.Base(root); parent != root {
		entries, err := os.ReadDir(parent)
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		for _, entry := range entries {
			if entry.Name() != version && strings.EqualFold(entry.Name(), version) {
				return "", fmt.Errorf("managed version case alias at %s", filepath.Join(parent, entry.Name()))
			}
		}
	}
	for parent := filepath.Dir(root); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		if _, err := os.Lstat(filepath.Join(parent, managedOwnerFile)); !os.IsNotExist(err) {
			return "", fmt.Errorf("legacy or nested managed parent at %s; use a disjoint exact root", parent)
		}
	}
	return root, nil
}

func packageVersion(pkg catalog.Package, platformID string) string {
	if pin := pkg.EffectivePin(platformID); pin != nil {
		return *pin
	}
	if pkg.Baselines != nil {
		if value, ok := pkg.Baselines[platformID]; ok {
			return value
		}
	}
	return ""
}

func ptr(value string) *string { return &value }

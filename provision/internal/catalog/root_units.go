package catalog

import (
	"fmt"
	"slices"
	"strings"
)

func (p Package) EffectiveVersion(platform string) string {
	if pin := p.EffectivePin(platform); pin != nil {
		return *pin
	}
	return p.Baselines[platform]
}

// ValidRootVersion restricts managed addresses to portable filename components.
func ValidRootVersion(version string) bool {
	if !ValidVersionToken(version) || strings.Contains(version, ":") || strings.HasSuffix(version, ".") {
		return false
	}
	name, _, _ := strings.Cut(strings.ToUpper(version), ".")
	return !slices.Contains([]string{"CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9"}, name)
}

func (c *Catalog) RootOwner(unit, platform string) (Package, error) {
	if _, ok := c.RootUnits[unit]; !ok || !ValidInstallUnit(unit) {
		return Package{}, fmt.Errorf("unknown install unit: %s", unit)
	}
	var owner Package
	for _, pkg := range c.Packages {
		if !slices.Contains(pkg.Platforms, platform) {
			continue
		}
		if (pkg.RootUnit == nil || *pkg.RootUnit != unit) && !slices.Contains(pkg.CompanionRoots[platform], unit) {
			continue
		}
		if owner.ID != "" {
			return Package{}, fmt.Errorf("ambiguous install unit ownership: %s on %s", unit, platform)
		}
		owner = pkg
	}
	if owner.ID == "" {
		return Package{}, fmt.Errorf("no owner for install unit: %s on %s", unit, platform)
	}
	if !ValidRootVersion(owner.EffectiveVersion(platform)) {
		return Package{}, fmt.Errorf("nonportable managed version for %s on %s: %q", unit, platform, owner.EffectiveVersion(platform))
	}
	return owner, nil
}

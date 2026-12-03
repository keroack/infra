package catalog

import "slices"

// FrozenFlutterArchiveBytes is an independent supply condition, not catalogue size metadata.
const FrozenFlutterArchiveBytes int64 = 1576174568
const FrozenFlutterCatalogDigest = "ec2ddd0195474ec4ede09d668e8c6d740fb7a5d60162b83912f4e6695c59dbfe"

// LoadForFrozenFlutterFreshInstall accepts only the byte-exact frozen schema4
// catalogue, restricted to explicit cache-only fresh Flutter installation.
func LoadForFrozenFlutterFreshInstall(path string) (*Catalog, error) {
	cat, err := loadCatalog(path, CommandsFrozenFlutterFreshOnly)
	if err != nil {
		return nil, err
	}
	if err := cat.ValidateFrozenFlutterFreshInstall(); err != nil {
		return nil, err
	}
	return cat, nil
}

// ValidateFrozenFlutterFreshInstall binds the command to the original schema4 supply.
// Its independently required length must never enter the artifact/receipt identity.
func (c *Catalog) ValidateFrozenFlutterFreshInstall() error {
	pkg := c.Packages["flutter"]
	artifact := c.Artifacts["flutter-linux-x64"]
	value := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if c.Schema != 4 || c.Digest != FrozenFlutterCatalogDigest || c.CommandRestriction != CommandsFrozenFlutterFreshOnly ||
		pkg.ID != "flutter" || value(pkg.RootUnit) != "flutter" || pkg.Strategy != StrategyDirectArchive || value(pkg.Pin) != "3.47.4" ||
		len(pkg.Dependencies) != 1 || pkg.Dependencies[0] != "git" || len(pkg.CompanionRoots["linux-x64"]) != 0 ||
		pkg.Probe.Kind != ProbeFlutterSDK || pkg.Probe.Executable != "flutter" || len(pkg.Probe.Expected) != 2 ||
		pkg.Probe.Expected[0] != (ProbeExpected{Name: "dart-version", Value: "3.13.3"}) || pkg.Probe.Expected[1] != (ProbeExpected{Name: "flutter-version", Value: "3.47.4"}) ||
		!slices.Contains(pkg.Artifacts, artifact.ID) || artifact.ID != "flutter-linux-x64" || artifact.Platform != "linux-x64" || artifact.Architecture != "x64" || artifact.Version != "3.47.4" || artifact.Kind != "archive" ||
		artifact.SHA256 != "5b45f0ceda99b9bebdc873e7e69f6450aeb4c30f454b505e2e62fc9255a907d3" || artifact.Size != nil ||
		artifact.URL != "https://storage.googleapis.com/flutter_infra_release/releases/stable/linux/flutter_linux_3.47.4-stable.tar.xz" ||
		value(artifact.Archive) != "tar-xz" || value(artifact.ArchiveRootName) != "flutter" || value(artifact.ArchiveRootMode) != "implicit" || artifact.ArchiveSubroot != nil || value(artifact.InstalledExecutable) != "bin/flutter" {
		return Error{Msg: "frozen Flutter fresh installation requires the exact original schema4 catalogue and Flutter/Dart archive association"}
	}
	return c.validateWithMetadata(false)
}

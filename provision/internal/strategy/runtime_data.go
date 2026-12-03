package strategy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/keroack/infra/provision/internal/catalog"
)

// cacheVariable is the cache family's variable name as the machine configuration resolves it,
// which a package publishes rather than a folder of its own; none where it resolves none.
func (p *Production) cacheVariable(name string) [][2]string {
	if value := p.CacheVariables[name]; value != "" {
		return [][2]string{{name, value}}
	}
	return nil
}

func (p *Production) rustToolchainRoot(pkg catalog.Package, platform string, roots map[string]string) (string, error) {
	for _, component := range pkg.PlatformBindings[platform].NativeComponents {
		if component.ID != "rust-toolchain" || component.Executable == nil {
			continue
		}
		unitPackage := pkg
		unitPackage.RootUnit = &component.RootUnit
		root, err := p.Layout.packageRoot(p.Catalog, unitPackage, platform, roots)
		if err != nil {
			return "", err
		}
		expand := strings.NewReplacer("{version}", packageVersion(pkg, platform), "{target}", stringValue(component.ManagerTarget))
		return filepath.Dir(filepath.Dir(filepath.Join(root, filepath.FromSlash(expand.Replace(*component.Executable))))), nil
	}
	return "", fmt.Errorf("Rust activation requires an exact managed toolchain")
}

func requireFreshRustHome(path string, transaction *managedReplacement) error {
	root, err := physicalDirectory(path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fsReadDir(root)
	if err != nil || len(entries) == 0 {
		return err
	}
	if len(entries) == 1 && entries[0].Name() == replacementMarker && transaction != nil &&
		slices.ContainsFunc(transaction.Roots, func(entry replacementRoot) bool { return entry.Stage == path }) &&
		checkStageMarker(root, path, transaction.Token) == nil {
		return nil
	}
	return fmt.Errorf("Rust installation requires a fresh home at %s because rustup can keep an existing toolchain's bytes", path)
}

const rustDistribution = "https://static.rust-lang.org"

type rustChannelComponent struct{ Pkg, Target string }
type rustChannelArchive struct{ url, hash string }

type rustChannelTarget struct {
	Available              bool
	URL, Hash              *string
	XZURL                  *string `toml:"xz_url"`
	XZHash                 *string `toml:"xz_hash"`
	ZstdURL                *string `toml:"zst_url"`
	ZstdHash               *string `toml:"zst_hash"`
	Components, Extensions []rustChannelComponent
}

func (target rustChannelTarget) archives() []rustChannelArchive {
	// Keep complete pairs in rustup's preference order.
	var archives []rustChannelArchive
	for _, pair := range [...]struct{ url, hash *string }{
		{target.ZstdURL, target.ZstdHash},
		{target.XZURL, target.XZHash},
		{target.URL, target.Hash},
	} {
		if pair.url != nil && pair.hash != nil {
			archives = append(archives, rustChannelArchive{*pair.url, *pair.hash})
		}
	}
	return archives
}

type rustChannel struct {
	Profiles map[string][]string
	Renames  map[string]struct{ To string }
	Packages map[string]struct {
		Targets map[string]rustChannelTarget `toml:"target"`
	} `toml:"pkg"`
}

func (channel rustChannel) target(pkg, triple string) rustChannelTarget {
	targets := channel.Packages[pkg].Targets
	if wildcard, ok := targets["*"]; ok && len(targets) == 1 {
		return wildcard
	}
	if triple == "*" {
		return rustChannelTarget{}
	}
	return targets[triple]
}

func (p *Production) populateRustMirror(mirror, published, digest, triple string, bootstrap catalog.NativeBootstrap) error {
	name := filepath.Base(published)
	if err := downloadVerified(p.HTTP, rustDistribution+"/dist/"+name, digest, published, 16<<20); err != nil {
		return fmt.Errorf("Rust channel manifest: %w", err)
	}
	var channel rustChannel
	if _, err := toml.DecodeFile(published, &channel); err != nil {
		return fmt.Errorf("Rust channel manifest: %w", err)
	}
	profile, ok := channel.Profiles[bootstrap.Profile]
	host := channel.target("rust", triple)
	if !ok || !host.Available {
		return fmt.Errorf("Rust channel manifest has no profile %q for %s", bootstrap.Profile, triple)
	}

	// Rustup rewrites its default server only. Every archive URL must be inside this mirror.
	for _, pkg := range channel.Packages {
		for _, target := range pkg.Targets {
			for _, archive := range target.archives() {
				source := archive.url
				relative, local := strings.CutPrefix(source, rustDistribution+"/")
				if !local || !strings.HasPrefix(relative, "dist/") || !fs.ValidPath(relative) || strings.ContainsAny(relative, "\\%?#") {
					return fmt.Errorf("Rust archive URL is outside the distribution: %s", source)
				}
			}
		}
	}

	hostComponents := slices.Concat(host.Components, host.Extensions)
	var selected []rustChannelComponent
	for _, name := range profile {
		for _, component := range hostComponents {
			if component.Pkg == name && (component.Target == triple || component.Target == "*") {
				selected = append(selected, component)
				break
			}
		}
	}
	for _, name := range bootstrap.Components {
		if rename, ok := channel.Renames[name]; ok {
			name = rename.To
		}
		target := triple
		for _, component := range hostComponents {
			if component.Pkg == name {
				if component.Target == "*" {
					target = component.Target
				}
				break
			}
		}
		selected = append(selected, rustChannelComponent{name, target})
	}
	for _, component := range selected {
		target := channel.target(component.Pkg, component.Target)
		if !target.Available {
			return fmt.Errorf("Rust component %s for %s is unavailable", component.Pkg, component.Target)
		}
		archives := target.archives()
		if len(archives) == 0 || !validManagedDigest(archives[0].hash) {
			return fmt.Errorf("Rust component %s for %s lacks an archive with a valid digest", component.Pkg, component.Target)
		}
		archive := archives[0]
		relative, err := filepath.Localize(strings.TrimPrefix(archive.url, rustDistribution+"/"))
		if err != nil {
			return err
		}
		if err := downloadVerified(p.HTTP, archive.url, archive.hash, filepath.Join(mirror, relative), maxArchiveBytes); err != nil {
			return fmt.Errorf("Rust component %s for %s: %w", component.Pkg, component.Target, err)
		}
	}
	return os.WriteFile(published+".sha256", []byte(digest+"  "+name+"\n"), 0o600)
}

package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/strategy"
)

// runRetire prints the provisioner's retirement plan, or with --apply runs it: the managed
// package roots no live pin holds once unreferenced past cache.toolchains.max-age, a
// container's toolchains (<toolchains>/<runner>/<catalog>) of a catalog no live pin uses once
// unused past it, and the folders no tool of theirs collects (unusedFolders). The live pins are
// every catalog its inventory discovers: this engine's, each --repo's and cache.toolchains.repos'
// Infra pins, their Git worktrees and each consumer pin's recorded catalog.
//
// Native gap: only the provisioner can prove which catalog pins hold a managed root.
func runRetire(cfg *config.Config, locations config.Locations, options configOptions, stdout io.Writer, platformID, root string) (int, error) {
	now := time.Now()
	own := ""
	if root != "" {
		own = filepath.Join(root, "provision", "catalog.json")
	}
	repos := slices.Concat(options.repos, cfg.List("cache.toolchains.repos"))
	inventory, err := collectCatalogInventory(own, repos)
	if err != nil {
		return 1, err
	}
	layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment())
	if err != nil {
		return 1, err
	}
	planner, packages, packageErr := packagePlan(cfg, inventory, platformID, now)
	if packageErr != nil {
		packages.Failures = append(packages.Failures, packageErr.Error())
	}
	toolchains, err := containerToolchains(cfg, locations, inventory.snapshots, packages, layout, now)
	if err != nil {
		return 1, err
	}
	folders, err := unusedFolders(cfg, locations, now)
	if err != nil {
		return 1, err
	}
	failures := guardFolders(folders, packages, layout)
	report := map[string]any{"schema": 1, "applied": options.apply, "catalogs": len(inventory.snapshots),
		"repositories": inventory.repositories, "inventory_complete": inventory.complete, "packages": packages, "toolchains": toolchains, "folders": folders}
	if options.apply {
		if packageErr == nil && planner != nil {
			packageErr = planner.ApplyPackageRetirement(packages, func() (*strategy.PackageRetentionPlan, error) {
				refreshed, err := collectCatalogInventory(own, repos)
				if err != nil {
					return nil, err
				}
				_, fresh, err := packagePlan(cfg, refreshed, platformID, now)
				return fresh, err
			})
		}
		if packageErr != nil {
			failures = append(failures, packageErr.Error())
		}
		for _, toolchain := range toolchains {
			if toolchain.Kind == "remove" {
				if err := strategy.RetireContainerToolchain(toolchain.Path); err != nil {
					failures = append(failures, err.Error())
				}
			}
		}
		for _, folder := range folders {
			if folder.Kind != "remove" {
				continue
			}
			if err := os.RemoveAll(folder.Path); err != nil {
				failures = append(failures, err.Error())
			}
		}
		report["failures"] = failures
	}
	switch options.format {
	case "json":
		if err := writeJSON(stdout, report); err != nil {
			return 1, err
		}
	case "", "human":
		writePackagePlan(stdout, packages)
		for _, action := range slices.Concat(toolchains, folders) {
			fmt.Fprintf(stdout, "%s %s %s: %s\n", action.Family, action.Kind, action.Path, action.Why)
		}
	default:
		return 1, Error{Msg: "retire accepts --format human|json"}
	}
	if packageErr != nil {
		return 1, packageErr
	}
	if len(failures) > 0 {
		return 1, Error{Msg: strings.Join(failures, "; ")}
	}
	return 0, nil
}

// An action is one step of retirement's plan: "remove" a whole folder, or "keep" it.
type action struct {
	Family string `json:"family"`
	Kind   string `json:"kind"`
	Path   string `json:"path,omitempty"`
	// Bytes is the folder's size when planned.
	Bytes int64  `json:"bytes"`
	Why   string `json:"why"`
}

// containerToolchains plans retiring each container's toolchains of a catalog no known catalog is
// once unused past cache.toolchains.max-age (empty: at once); with no catalog named, none is
// provably unused. One a host package root lies in or holds stays. A container keeps its
// toolchains under its catalog's key, the first 16 hex digits of the catalog bytes' SHA-256.
func containerToolchains(cfg *config.Config, locations config.Locations, catalogs []config.CatalogSnapshot, packages *strategy.PackageRetentionPlan, layout strategy.Layout, now time.Time) ([]action, error) {
	if len(catalogs) == 0 {
		return []action{{Family: "toolchains", Kind: "keep", Why: "no catalog named: every toolchain is kept"}}, nil
	}
	pinned := map[string]bool{}
	for _, catalog := range catalogs {
		pinned[catalog.Digest()[:16]] = true
	}
	family, err := familyPath(cfg, locations, "toolchains")
	if err != nil {
		return nil, err
	}
	maxAge, err := config.Duration(cfg.String("cache.toolchains.max-age"))
	if err != nil {
		return nil, err
	}
	candidates, _ := filepath.Glob(filepath.Join(family, "*", strings.Repeat("[0-9a-f]", 16)))
	actions := []action{}
	for _, path := range candidates {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || pinned[filepath.Base(path)] {
			continue
		}
		used := lastUsed(path)
		if maxAge > 0 && now.Sub(used) <= maxAge {
			continue
		}
		if why := heldByPackages(path, packages, layout); why != "" {
			actions = append(actions, action{Family: "toolchains", Kind: "keep", Path: path, Why: why})
			continue
		}
		size, _ := sizeOf(path, time.Now().Add(time.Minute))
		actions = append(actions, action{Family: "toolchains", Kind: "remove", Path: path, Bytes: size,
			Why: fmt.Sprintf("no catalog of the %d named is its, unused since %s", len(catalogs), used.UTC().Format("2006-01-02"))})
	}
	return actions, nil
}

// guardFolders keeps each folder the provisioner's installations hold: one a managed package root
// is, holds or lies in, every one while root discovery is incomplete, and one holding the
// provisioner's markers. It returns what it could not inspect, which keeps its folder too.
func guardFolders(folders []action, packages *strategy.PackageRetentionPlan, layout strategy.Layout) []string {
	failures := []string{}
	for i, folder := range folders {
		why := heldByPackages(folder.Path, packages, layout)
		if err := strategy.CheckPackageCacheRemoval(folder.Path); why == "" && err != nil {
			why = err.Error()
			if !errors.Is(err, strategy.ErrPackageCacheProtected) {
				failures = append(failures, why)
			}
		}
		if why != "" {
			folders[i] = action{Family: folder.Family, Kind: "keep", Path: folder.Path, Why: why}
		}
	}
	return failures
}

// familyPath is where the named family lies.
func familyPath(cfg *config.Config, locations config.Locations, name string) (string, error) {
	family, err := cfg.Family(config.Families[slices.IndexFunc(config.Families, func(f config.Family) bool { return f.Name == name })], locations)
	return family.Path, err
}

// unusedFolders plans removing whole the folders no tool of theirs collects: act's state of each
// repository that is gone (each server folder records its repository's Git directory, which its
// action sources share the key of), and each container runtime's pre-commit home
// (<pre-commit>/runtimes/<runner>/<catalog>), which the host's pre-commit gc never sees, once
// unused past cache.pre-commit.max-age (empty: kept).
func unusedFolders(cfg *config.Config, locations config.Locations, now time.Time) ([]action, error) {
	act, err := familyPath(cfg, locations, "act")
	if err != nil {
		return nil, err
	}
	hooks, err := familyPath(cfg, locations, "pre-commit")
	if err != nil {
		return nil, err
	}
	maxAge, err := config.Duration(cfg.String("cache.pre-commit.max-age"))
	if err != nil {
		return nil, err
	}
	actions := []action{}
	remove := func(family, path, why string) {
		size, _ := sizeOf(path, time.Now().Add(time.Minute))
		actions = append(actions, action{Family: family, Kind: "remove", Path: path, Bytes: size, Why: why})
	}
	records, _ := filepath.Glob(filepath.Join(act, "servers", "*", "repository"))
	for _, record := range records {
		recorded, err := os.ReadFile(record)
		repository := strings.TrimSpace(string(recorded))
		if err != nil || !filepath.IsAbs(repository) {
			continue
		}
		if _, err := os.Lstat(repository); !os.IsNotExist(err) {
			continue
		}
		server := filepath.Dir(record)
		for _, path := range []string{server, filepath.Join(act, "actions", filepath.Base(server))} {
			if _, err := os.Lstat(path); err == nil {
				remove("act", path, "its repository is gone: "+repository)
			}
		}
	}
	runtimes, _ := filepath.Glob(filepath.Join(hooks, "runtimes", "*", strings.Repeat("[0-9a-f]", 16)))
	for _, path := range runtimes {
		if info, err := os.Lstat(path); maxAge == 0 || err != nil || !info.IsDir() {
			continue
		}
		if used := lastUsed(path); now.Sub(used) > maxAge {
			remove("pre-commit", path, "a container runtime's hook environments, unused since "+used.UTC().Format("2006-01-02"))
		}
	}
	return actions, nil
}

// lastUsed is when a folder was last used: the newest modification time of it and its children,
// which a tool touches whenever it uses it (listing one refreshes its access time).
func lastUsed(path string) time.Time {
	info, err := os.Lstat(path)
	if err != nil {
		return time.Time{}
	}
	newest := info.ModTime()
	entries, _ := os.ReadDir(path)
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest
}

// sizeOf is the disk space beneath path, walking until deadline; complete says whether the walk
// finished. Symlinks are not followed.
func sizeOf(path string, deadline time.Time) (bytes int64, complete bool) {
	complete = true
	_ = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if time.Now().After(deadline) {
			complete = false
			return filepath.SkipAll
		}
		if info, err := entry.Info(); err == nil {
			bytes += allocated(info)
		}
		return nil
	})
	return bytes, complete
}

// packagePlan is the managed package roots' retention plan from the catalogs inventory discovered.
func packagePlan(cfg *config.Config, inventory catalogInventory, platform string, now time.Time) (*strategy.Production, *strategy.PackageRetentionPlan, error) {
	empty := &strategy.PackageRetentionPlan{Roots: []strategy.PackageRetentionRoot{}, Failures: []string{}}
	if len(inventory.snapshots) == 0 {
		return nil, empty, nil
	}
	layout, err := strategy.ResolveLayout(platform, strategy.FactsFromEnvironment())
	if err != nil {
		return nil, empty, err
	}
	planner, err := strategy.NewPackageRetentionPlanner(inventory.snapshots[0], layout)
	if err != nil {
		return nil, empty, err
	}
	age, err := config.Duration(cfg.String("cache.toolchains.max-age"))
	if err != nil {
		return nil, empty, err
	}
	plan, err := planner.PlanPackageRetention(platform, inventory.snapshots, inventory.repositories, inventory.complete, age, now)
	if err == nil && !plan.ExclusionsComplete {
		err = fmt.Errorf("managed package root discovery is incomplete: %s", strings.Join(plan.Failures, "; "))
	}
	return planner, plan, err
}

func writePackagePlan(stdout io.Writer, plan *strategy.PackageRetentionPlan) {
	for _, root := range plan.Roots {
		fmt.Fprintf(stdout, "package %s %s: %s\n", root.Status, root.Path, root.Why)
	}
	for _, failure := range plan.Failures {
		fmt.Fprintf(stdout, "package retention: %s\n", failure)
	}
}

// heldByPackages says why path is no generic removal's: managed package root discovery is
// incomplete, or path is, holds or lies in the packages' directory or a root the plan protects.
// It is "" otherwise.
func heldByPackages(path string, plan *strategy.PackageRetentionPlan, layout strategy.Layout) string {
	if !plan.ExclusionsComplete {
		return "managed package root discovery is incomplete"
	}
	for _, held := range append([]string{layout.Packages}, plan.ProtectedPaths...) {
		candidate := path
		if canonical, err := filepath.EvalSymlinks(candidate); err == nil {
			candidate = canonical
		}
		if canonical, err := filepath.EvalSymlinks(held); err == nil {
			held = canonical
		}
		if layout.PlatformOS == "windows" {
			candidate = strings.ToLower(candidate)
			held = strings.ToLower(held)
		}
		within, err := filepath.Rel(held, candidate)
		contains, otherErr := filepath.Rel(candidate, held)
		if err == nil && filepath.IsLocal(within) || otherErr == nil && filepath.IsLocal(contains) || strings.HasPrefix(candidate, held+".retired-") {
			return "managed package roots require ownership-aware retirement"
		}
	}
	return ""
}

package strategy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// RetireContainerToolchain removes a container's toolchains, <toolchains>/<runner>/<catalog>,
// whole: the payloads, receipts and managed markers of every installation in it. It holds that
// layout's installation lock, which each container's installation into it takes first.
func RetireContainerToolchain(root string) (result error) {
	release, err := acquireInstallationLock(Layout{PlatformOS: "linux", State: filepath.Join(root, "state", "keroack", "infra")})
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, release()) }()
	return os.RemoveAll(root)
}

// ApplyPackageRetirement refreshes checkout liveness while holding the same locks
// as installation. The standalone observation API deliberately grants no deletion.
func (p *Production) ApplyPackageRetirement(plan *PackageRetentionPlan, refresh func() (*PackageRetentionPlan, error)) (result error) {
	if plan.state != p.Layout.State || plan.packages != p.Layout.Packages || refresh == nil {
		return fmt.Errorf("package retirement layout or inventory authority changed")
	}
	state, err := packageRetentionDirectory(p.Layout.State)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		state.Close()
	}
	release, err := acquireInstallationLock(p.Layout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, release()) }()
	journal, err := p.readPackageRetirement(plan)
	if err != nil {
		return err
	}
	paths := []string{}
	if plan.Complete {
		for _, root := range plan.Roots {
			paths = append(paths, root.Path)
		}
	}
	if journal != nil {
		for _, root := range journal.Roots {
			paths = append(paths, root.Path, root.Sibling)
		}
	}
	releaseRoots, err := acquireRootLocks(paths)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, releaseRoots()) }()
	current, err := readBoundedFileState(p.packageRetentionPath(plan.platform), maxPackageRetentionBytes)
	if err != nil {
		return err
	}
	if !sameFileState(current, plan.before) {
		return fmt.Errorf("package retention checkpoint changed; rediscover live catalogs")
	}
	fresh, err := refresh()
	if err != nil {
		return fmt.Errorf("refresh live catalogs: %w", err)
	}
	if fresh == nil || fresh.state != plan.state || fresh.packages != plan.packages || fresh.platform != plan.platform || !sameFileState(fresh.before, plan.before) {
		return fmt.Errorf("package retirement inventory/checkpoint changed")
	}
	current, err = readBoundedFileState(p.packageRetentionPath(plan.platform), maxPackageRetentionBytes)
	if err != nil {
		return err
	}
	if !sameFileState(current, plan.before) {
		return fmt.Errorf("package retention checkpoint changed during inventory refresh")
	}
	if !plan.Complete && journal == nil {
		if fresh.Complete {
			return fmt.Errorf("package retirement inventory became complete; rediscover roots before locking")
		}
		*plan = *fresh
		if fresh.checkpointable {
			return p.applyPackageRetentionLocked(fresh)
		}
		return nil
	}
	// Never take newly discovered root locks recursively. A later invocation can
	// acquire the new set in the installation order.
	for _, root := range fresh.Roots {
		if !slices.Contains(paths, root.Path) {
			return fmt.Errorf("package retirement roots changed; rediscover live catalogs")
		}
	}
	for _, root := range plan.Roots {
		if journal != nil && slices.ContainsFunc(journal.Roots, func(entry retirementRoot) bool { return entry.Path == root.Path }) {
			continue
		}
		if !slices.ContainsFunc(fresh.Roots, func(next PackageRetentionRoot) bool { return next.Path == root.Path && next.Owner == root.Owner }) {
			return fmt.Errorf("package retirement ownership changed at %s", root.Path)
		}
	}
	handled := map[string]bool{}
	if journal != nil {
		if !fresh.Complete || fresh.age == 0 {
			return fmt.Errorf("package retirement requires a complete explicit repository inventory")
		}
		checkpoint, _, err := p.readPackageRetention(plan.platform, fresh.now)
		if err != nil {
			return err
		}
		for _, root := range journal.Roots {
			if !slices.ContainsFunc(checkpoint.Observations, func(item packageObservation) bool {
				return item.Path == root.Path && item.Owner == root.Owner && item.expired(fresh.age, fresh.now)
			}) {
				return fmt.Errorf("package retirement retention changed at %s", root.Path)
			}
		}
		live, err := p.packageRetentionClaims(plan.platform, fresh.snapshots)
		if err != nil {
			return err
		}
		for _, root := range journal.Roots {
			if live[root.Path] && !root.Detached {
				physical, err := retirementPhysicalIdentity(root.Sibling)
				if err != nil || physical != root.Physical {
					return fmt.Errorf("package retirement root claimed by a live catalog: %s", root.Path)
				}
			}
		}
		if err := p.resumePackageRetirement(journal); err != nil {
			return err
		}
		p.reportRetired(fresh, journal)
		for _, root := range journal.Roots {
			handled[root.Path] = true
		}
	}
	var conflicts []error
	for _, root := range plan.Roots {
		if root.Status == "expired" && !handled[root.Path] && !slices.ContainsFunc(fresh.Roots, func(next PackageRetentionRoot) bool { return next.Path == root.Path && next.Status == "expired" }) {
			conflicts = append(conflicts, fmt.Errorf("package retirement liveness or retention changed at %s", root.Path))
		}
	}
	for _, root := range fresh.Roots {
		if root.Status != "expired" || handled[root.Path] {
			continue
		}
		transaction, err := p.preparePackageRetirement(fresh, root)
		if err == nil {
			for _, entry := range transaction.Roots {
				handled[entry.Path] = true
			}
			err = p.savePackageRetirement(transaction)
			if err == nil {
				p.retirementCheckpoint("retirement-intent", root.Path)
				err = p.resumePackageRetirement(transaction)
			}
		}
		if err != nil {
			// An existing intent owns recovery; do not overwrite it with another candidate.
			conflicts = append(conflicts, err)
			if transaction != nil {
				break
			}
			for i := range fresh.Roots {
				if fresh.Roots[i].Path == root.Path {
					fresh.Roots[i].Status = "keep"
					fresh.Roots[i].Why = err.Error()
				}
			}
			continue
		}
		p.reportRetired(fresh, transaction)
	}
	// An intent retains its original checkpoint authority until recovery completes.
	if pending, err := p.readPackageRetirement(plan); err != nil {
		return errors.Join(errors.Join(conflicts...), err)
	} else if pending != nil {
		*plan = *fresh
		return errors.Join(conflicts...)
	}
	// Validate only remaining active roots before checkpointing; retired roots are gone.
	checkpoint := *fresh
	checkpoint.Roots = slices.DeleteFunc(slices.Clone(fresh.Roots), func(root PackageRetentionRoot) bool { return root.Status == "retired" })
	if checkpoint.checkpointable {
		if err := p.applyPackageRetentionLocked(&checkpoint); err != nil {
			conflicts = append(conflicts, err)
		}
	}
	*plan = *fresh
	return errors.Join(conflicts...)
}

func (p *Production) retirementCheckpoint(point, path string) {
	if p.replacementCheckpoint != nil {
		p.replacementCheckpoint(point, path)
	}
}

func (p *Production) reportRetired(plan *PackageRetentionPlan, transaction *packageRetirement) {
	for _, entry := range transaction.Roots {
		found := false
		for i := range plan.Roots {
			if plan.Roots[i].Path == entry.Path && plan.Roots[i].Owner == entry.Owner {
				plan.Roots[i].Status = "retired"
				plan.Roots[i].Why = "expired unreferenced installation retired"
				found = true
			}
		}
		if !found {
			plan.Roots = append(plan.Roots, PackageRetentionRoot{Path: entry.Path, Owner: entry.Owner, Status: "retired", Why: "resumed detached installation cleanup"})
		}
		plan.next.Observations = slices.DeleteFunc(plan.next.Observations, func(item packageObservation) bool { return item.Path == entry.Path && item.Owner == entry.Owner })
	}
}

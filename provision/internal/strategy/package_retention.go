package strategy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/keroack/infra/provision/internal/config"
)

// PackageIdentity binds observation age to a verified installation, including its owner manifest.
type PackageIdentity struct {
	Package     string `json:"package"`
	Unit        string `json:"unit"`
	Platform    string `json:"platform"`
	Version     string `json:"version"`
	Identity    string `json:"identity"`
	Transaction string `json:"transaction"`
	Owner       string `json:"owner"`
}

type PackageRetentionRoot struct {
	Path              string          `json:"path"`
	Owner             PackageIdentity `json:"owner"`
	Status            string          `json:"status"`
	Why               string          `json:"why"`
	UnreferencedSince *time.Time      `json:"unreferenced_since,omitempty"`
}

// PackageRetentionPlan reports eligibility only. Applying it checkpoints observations;
// retirement must refresh references and validate ownership again under installation/root locks.
type PackageRetentionPlan struct {
	// ExclusionsComplete distinguishes unknown external addresses from liveness or owner conflicts.
	ExclusionsComplete bool `json:"-"`
	// ProtectedPaths also retains absent remembered roots as exclusions from generic cache removal.
	ProtectedPaths []string               `json:"-"`
	Complete       bool                   `json:"complete"`
	Roots          []PackageRetentionRoot `json:"roots"`
	Failures       []string               `json:"failures"`
	before         fileState
	next           packageRetentionCheckpoint
	platform       string
	state          string
	packages       string
	snapshots      []config.CatalogSnapshot
	age            time.Duration
	now            time.Time
	checkpointable bool
}

func (p *Production) PlanPackageRetention(platform string, snapshots []config.CatalogSnapshot, repositories int, complete bool, maxAge time.Duration, now time.Time) (*PackageRetentionPlan, error) {
	plan := &PackageRetentionPlan{Complete: complete && repositories > 0 && len(snapshots) > 0, Roots: []PackageRetentionRoot{}, Failures: []string{}, platform: platform, state: p.Layout.State, packages: p.Layout.Packages, snapshots: snapshots, age: maxAge, now: now.UTC()}
	now = now.UTC()
	checkpoint, before, err := p.readPackageRetention(platform, now)
	if err != nil {
		plan.Complete = false
		plan.Roots, plan.ProtectedPaths, _, plan.ExclusionsComplete = p.packageRetentionRoots(platform, nil)
		return plan, err
	}
	plan.before = before
	journal, err := p.readPackageRetirement(plan)
	if err != nil {
		plan.Complete = false
		plan.Roots, plan.ProtectedPaths, _, plan.ExclusionsComplete = p.packageRetentionRoots(platform, nil)
		return plan, err
	}
	retiring := map[string]bool{}
	if journal != nil {
		for _, root := range journal.Roots {
			retiring[root.Sibling] = true
		}
	}
	live, err := p.packageRetentionClaims(platform, snapshots)
	if err != nil {
		plan.Complete = false
		plan.Failures = append(plan.Failures, err.Error())
	}
	roots, protected, failures, exclusionsComplete := p.packageRetentionRoots(platform, retiring)
	plan.ExclusionsComplete = exclusionsComplete
	plan.ProtectedPaths = protected
	plan.Failures = append(plan.Failures, failures...)
	// Discovery uncertainty cannot justify any new orphan observation.
	plan.Complete = plan.Complete && len(failures) == 0
	plan.next = packageRetentionCheckpoint{Schema: 1, Generation: checkpoint.Generation + 1, Observations: []packageObservation{}}
	previous := map[string]packageObservation{}
	for _, observation := range checkpoint.Observations {
		previous[observation.Path] = observation
	}
	for _, root := range roots {
		root.Status = "keep"
		switch {
		case live[root.Path]:
			root.Why = "claimed by a live catalog"
		case !plan.Complete:
			root.Why = "explicit repository inventory is absent or incomplete"
		default:
			observation := packageObservation{Path: root.Path, Owner: root.Owner, Since: now}
			if old, ok := previous[root.Path]; ok && old.Owner == root.Owner {
				observation.Since = old.Since
				since := old.Since
				root.UnreferencedSince = &since
			}
			plan.next.Observations = append(plan.next.Observations, observation)
			root.Why = "awaiting applied unreferenced observation"
			if root.UnreferencedSince != nil {
				root.Why = "unreferenced observation is within retention"
			}
			if maxAge == 0 {
				root.Why = "toolchain max-age is empty"
			} else if root.UnreferencedSince != nil && observation.expired(maxAge, now) {
				root.Status = "expired"
				root.Why = "applied unreferenced observation exceeds toolchain max-age"
			}
		}
		plan.Roots = append(plan.Roots, root)
	}
	slices.Sort(plan.Failures)
	// An incomplete applied observation cannot extend old age through an uncertain interval.
	plan.checkpointable = plan.Complete || before.exists && len(checkpoint.Observations) > 0
	return plan, nil
}

// ApplyPackageRetention rejects stale plans rather than merging away a concurrent live clear
// or owner change. The caller must discover and plan again after such a conflict.
func (p *Production) ApplyPackageRetention(plan *PackageRetentionPlan) (result error) {
	if !plan.checkpointable {
		return nil
	}
	if plan.state != p.Layout.State || plan.packages != p.Layout.Packages {
		return fmt.Errorf("package retention layout changed")
	}
	stateRoot, err := packageRetentionDirectory(p.Layout.State)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		stateRoot.Close()
	}
	release, err := acquireInstallationLock(p.Layout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, release()) }()
	roots := plan.Roots
	if !plan.Complete {
		roots = nil // An incomplete plan only clears age; it grants no ownership authority.
	}
	paths := make([]string, 0, len(roots))
	for _, root := range roots {
		paths = append(paths, root.Path)
	}
	releaseRoots, err := acquireRootLocks(paths)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, releaseRoots()) }()
	if journal, err := p.readPackageRetirement(plan); err != nil {
		return err
	} else if journal != nil {
		return fmt.Errorf("pending package retirement owns checkpoint authority")
	}
	return p.applyPackageRetentionLocked(plan)
}

func (p *Production) applyPackageRetentionLocked(plan *PackageRetentionPlan) error {
	roots := plan.Roots
	if !plan.Complete {
		roots = nil
	}
	for _, root := range roots {
		owner, err := p.packageRetentionOwner(root.Path, root.Owner.Package, root.Owner.Unit, plan.platform)
		if err != nil || owner != root.Owner {
			return fmt.Errorf("package retention ownership changed at %s: %v", root.Path, err)
		}
	}
	path := p.packageRetentionPath(plan.platform)
	current, err := readBoundedFileState(path, maxPackageRetentionBytes)
	if err != nil {
		return err
	}
	if !sameFileState(current, plan.before) {
		return fmt.Errorf("package retention checkpoint changed; rediscover live catalogs")
	}
	body, err := json.Marshal(plan.next)
	if err != nil {
		return err
	}
	if len(body) > maxPackageRetentionBytes {
		return fmt.Errorf("package retention checkpoint exceeds size limit")
	}
	return (DefaultPublisher{}).publishMutations([]fileMutation{{path: path, before: current, after: append(body, '\n'), mode: 0o600}}, nil)
}

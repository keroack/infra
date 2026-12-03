package strategy

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type retirementRoot struct {
	Path     string             `json:"path"`
	Sibling  string             `json:"sibling"`
	Physical string             `json:"physical"`
	Owner    PackageIdentity    `json:"owner"`
	Manifest managedOwner       `json:"manifest"`
	File     persistedFileState `json:"file"`
	Files    []ownedFile        `json:"files"`
	Capsule  []byte             `json:"capsule"`
	Detached bool               `json:"detached"`
}

type packageRetirement struct {
	before     fileState
	checkpoint fileState
	Schema     int              `json:"schema"`
	Platform   string           `json:"platform"`
	Token      string           `json:"token"`
	Checkpoint string           `json:"checkpoint"`
	Retracted  bool             `json:"retracted"`
	Roots      []retirementRoot `json:"roots"`
}

func (p *Production) packageRetirementPath(platform string) string {
	return filepath.Join(p.Layout.State, "package-retirement-"+platform+".json")
}

func (p *Production) savePackageRetirement(journal *packageRetirement) error {
	if err := p.checkRetirementAuthority(journal); err != nil {
		return err
	}
	body, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	if len(body) > maxPublicationJournalBytes {
		return fmt.Errorf("package retirement journal exceeds size limit")
	}
	path := p.packageRetirementPath(journal.Platform)
	if err := requirePhysicalDirectory(p.Layout.State, true); err != nil {
		return err
	}
	root, err := packageRetentionDirectory(p.Layout.State)
	if err != nil {
		return err
	}
	root.Close()
	if err := (DefaultPublisher{}).publishMutations([]fileMutation{{path: path, before: journal.before, after: append(body, '\n'), mode: 0o600}}, nil); err != nil {
		return err
	}
	journal.before, err = readBoundedFileState(path, maxPublicationJournalBytes)
	return err
}

func (p *Production) readPackageRetirement(plan *PackageRetentionPlan) (*packageRetirement, error) {
	path := p.packageRetirementPath(plan.platform)
	state, err := readBoundedFileState(path, maxPublicationJournalBytes)
	if err != nil {
		return nil, err
	}
	if !state.exists {
		return nil, nil
	}
	journal := new(packageRetirement)
	if err := readManagedJSON(path, journal, maxPublicationJournalBytes); err != nil {
		return nil, err
	}
	if journal.Schema != 1 || journal.Platform != plan.platform || (len(journal.Token) < 20 || len(journal.Token) > 64) || strings.ContainsAny(journal.Token, "/\\.\x00") || len(journal.Roots) == 0 || len(journal.Roots) > 16 {
		return nil, fmt.Errorf("unsupported package retirement journal: %s", path)
	}
	sum := sha256.Sum256(plan.before.data)
	if journal.Checkpoint != hex.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("package retirement checkpoint authority changed")
	}
	var checkpoint packageRetentionCheckpoint
	if json.Unmarshal(plan.before.data, &checkpoint) != nil {
		return nil, fmt.Errorf("package retirement checkpoint authority missing")
	}
	first := journal.Roots[0].Owner
	pkg, ok := p.Catalog.Packages[first.Package]
	if !ok {
		return nil, fmt.Errorf("unknown retirement package")
	}
	units := packageRootUnits(pkg, plan.platform)
	slices.Sort(units)
	if len(units) != len(journal.Roots) {
		return nil, fmt.Errorf("package retirement companion set changed")
	}
	seen := map[string]bool{}
	for i, root := range journal.Roots {
		owner := root.Owner
		manifest := root.Manifest
		body, _ := json.Marshal(manifest)
		sum := sha256.Sum256(body)
		if !root.File.Exists || !bytes.Equal(bytes.TrimSpace(root.File.Data), body) {
			return nil, fmt.Errorf("invalid retirement owner file")
		}
		address, addressErr := rootAddress(root.Path, plan.platform)
		scoped := pkg
		unit := owner.Unit
		scoped.RootUnit = &unit
		_, rootErr := p.Layout.packageRoot(p.Catalog, scoped, plan.platform, map[string]string{unit: root.Path})
		if addressErr != nil || address != root.Path || rootErr != nil || !filepath.IsAbs(root.Path) || seen[root.Path] || root.Sibling != root.Path+".retired-"+journal.Token || root.Physical == "" || owner.Package != first.Package || owner.Version != first.Version || owner.Transaction != first.Transaction || owner.Identity != first.Identity || owner.Platform != plan.platform || owner.Unit != units[i] || manifest.Schema != 2 || manifest.Package != owner.Package || manifest.Unit != owner.Unit || manifest.Platform != owner.Platform || manifest.Version != owner.Version || manifest.Identity != owner.Identity || manifest.Transaction != owner.Transaction || manifest.CleanupFiles != nil || hex.EncodeToString(sum[:]) != owner.Owner || root.File.Mode&^uint32(0o777) != 0 {
			return nil, fmt.Errorf("invalid package retirement root authority at %s", root.Path)
		}
		seen[root.Path] = true
		if !slices.ContainsFunc(checkpoint.Observations, func(item packageObservation) bool { return item.Path == root.Path && item.Owner == owner }) {
			return nil, fmt.Errorf("package retirement checkpoint ownership changed at %s", root.Path)
		}
		if err := validateCacheInventory(manifest, root.Files); err != nil {
			return nil, err
		}
		capsule := manifest
		if len(manifest.GeneratedCaches) > 0 {
			capsule.CleanupFiles = root.Files
		}
		capsuleBody, err := ownerBody(capsule)
		if err != nil || string(capsuleBody) != string(root.Capsule) {
			return nil, fmt.Errorf("package retirement cleanup inventory changed")
		}
	}
	journal.before = state
	journal.checkpoint = plan.before
	return journal, nil
}

func (p *Production) preparePackageRetirement(plan *PackageRetentionPlan, candidate PackageRetentionRoot) (*packageRetirement, error) {
	sum := sha256.Sum256(plan.before.data)
	journal := &packageRetirement{Schema: 1, Platform: plan.platform, Token: rand.Text(), Checkpoint: hex.EncodeToString(sum[:]), Roots: []retirementRoot{}, checkpoint: plan.before}
	pkg := p.Catalog.Packages[candidate.Owner.Package]
	units := packageRootUnits(pkg, plan.platform)
	slices.Sort(units)
	for _, unit := range units {
		matches := []PackageRetentionRoot{}
		for _, root := range plan.Roots {
			if root.Owner.Unit == unit && root.Owner.Package == candidate.Owner.Package && root.Owner.Version == candidate.Owner.Version && root.Owner.Transaction == candidate.Owner.Transaction && root.Owner.Identity == candidate.Owner.Identity {
				matches = append(matches, root)
			}
		}
		if len(matches) != 1 || matches[0].Status != "expired" {
			return nil, fmt.Errorf("package retirement companion %s is live, missing or ambiguous", unit)
		}
		root := matches[0]
		if err := p.retirementPending(root.Owner); err != nil {
			return nil, err
		}
		owner, err := p.packageRetentionOwner(root.Path, root.Owner.Package, unit, plan.platform)
		if err != nil || owner != root.Owner {
			return nil, fmt.Errorf("package retirement ownership changed at %s: %v", root.Path, err)
		}
		manifest, err := readOwner(root.Path, owner.Package, unit, plan.platform)
		if err != nil {
			return nil, err
		}
		if archivePublicationIncomplete(root.Path) {
			return nil, fmt.Errorf("package retirement installation is incomplete at %s", root.Path)
		}
		if err := verifyOwnedSnapshot(root.Path, manifest); err != nil {
			return nil, err
		}
		files, capsule, err := ownedCleanupFiles(root.Path, manifest)
		if err != nil {
			return nil, err
		}
		file, err := readBoundedFileState(filepath.Join(root.Path, managedOwnerFile), maxOwnershipBytes)
		if err != nil {
			return nil, err
		}
		physical, err := retirementPhysicalIdentity(root.Path)
		if err != nil {
			return nil, err
		}
		journal.Roots = append(journal.Roots, retirementRoot{Path: root.Path, Sibling: root.Path + ".retired-" + journal.Token, Physical: physical, Owner: owner, Manifest: manifest, File: savedFileState(file), Files: files, Capsule: capsule})
	}
	return journal, nil
}

func (p *Production) retirementPending(owner PackageIdentity) error {
	pkg := p.Catalog.Packages[owner.Package]
	reboot, err := p.pendingRebootPath(pkg)
	if err != nil {
		return err
	}
	for _, path := range []string{p.replacementPath(owner.Package, owner.Platform), reboot} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("pending or unknown installation/replacement state at %s", path)
		}
	}
	return nil
}

func (p *Production) checkRetirementAuthority(journal *packageRetirement) error {
	for _, item := range []struct {
		path   string
		before fileState
		limit  int64
	}{
		{p.packageRetirementPath(journal.Platform), journal.before, maxPublicationJournalBytes},
		{p.packageRetentionPath(journal.Platform), journal.checkpoint, maxPackageRetentionBytes},
	} {
		current, err := readBoundedFileState(item.path, item.limit)
		if err != nil {
			return err
		}
		if !sameFileState(current, item.before) {
			return fmt.Errorf("package retirement authority changed at %s", item.path)
		}
	}
	return nil
}

package strategy

import (
	"bytes"
	"crypto/rand"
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
	"github.com/keroack/infra/provision/internal/engine"
)

const managedOwnerFile = ".keroack-managed.json"
const replacementMarker = ".keroack-stage"
const maxOwnershipBytes = 32 << 20

func validManagedDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(value) == value
}

type ownedFile struct {
	Path   string `json:"path"`
	Mode   uint32 `json:"mode"`
	Digest string `json:"digest,omitempty"`
	Target string `json:"target,omitempty"`
}

type managedOwner struct {
	Schema          int                            `json:"schema"`
	Package         string                         `json:"package"`
	Unit            string                         `json:"unit"`
	Platform        string                         `json:"platform"`
	Version         string                         `json:"version,omitempty"`
	Identity        string                         `json:"identity"`
	Transaction     string                         `json:"transaction"`
	Files           []ownedFile                    `json:"files"`
	GeneratedCaches []catalog.GeneratedCachePolicy `json:"generated_caches,omitempty"`
	CleanupFiles    []ownedFile                    `json:"cleanup_files,omitempty"`
}

type replacementRoot struct {
	Unit        string `json:"unit"`
	Active      string `json:"active"`
	Stage       string `json:"stage"`
	Previous    string `json:"previous"`
	HadPrevious bool   `json:"had_previous"`
	BeforeOwner string `json:"before_owner,omitempty"`
	Rollback    string `json:"rollback,omitempty"`
}

type managedReplacement struct {
	Schema      int                     `json:"schema"`
	Package     string                  `json:"package"`
	Platform    string                  `json:"platform"`
	Catalog     string                  `json:"catalog,omitempty"`
	Version     string                  `json:"version,omitempty"`
	Token       string                  `json:"token"`
	Phase       string                  `json:"phase"`
	Roots       []replacementRoot       `json:"roots"`
	Publication *replacementPublication `json:"publication,omitempty"`
	Receipt     string                  `json:"receipt,omitempty"`
}

func desiredManagedIdentity(p *Production, pkg catalog.Package, platform string) string {
	artifacts := []catalog.Artifact{}
	for _, id := range pkg.Artifacts {
		if artifact, ok := p.Catalog.Artifacts[id]; ok && artifact.Platform == platform {
			artifacts = append(artifacts, artifact)
		}
	}
	body, _ := json.Marshal(struct {
		Version         string
		Probe           catalog.Probe
		Binding         catalog.PlatformBinding
		Artifacts       []catalog.Artifact
		GeneratedCaches []catalog.GeneratedCachePolicy
	}{packageVersion(pkg, platform), pkg.Probe, pkg.PlatformBindings[platform], artifacts, pkg.GeneratedCaches})
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func (p *Production) validateDefaultIdentity(pkg catalog.Package, unit, platform, root string) error {
	address, err := rootAddress(root, platform)
	if err != nil {
		return err
	}
	base, err := rootAddress(p.defaultRootBase(unit, platform), platform)
	if err != nil {
		return err
	}
	owner, err := readOwner(root, pkg.ID, unit, platform)
	if address != base {
		if err != nil || owner.Schema != 2 {
			return nil
		}
		base, addressErr := rootAddress(filepath.Join(p.Layout.Packages, unit, owner.Version), platform)
		if addressErr != nil {
			return addressErr
		}
		if address != base {
			return nil
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner.Identity != desiredManagedIdentity(p, pkg, platform) || owner.Schema == 2 && owner.Version != packageVersion(pkg, platform) {
		return fmt.Errorf("managed identity conflict at default version address %s; preserving existing installation; use a disjoint exact root", root)
	}
	return nil
}

func readManagedJSON(path string, value any, limit int64) error {
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(path))
	if err != nil {
		return err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(body)) > limit {
		return fmt.Errorf("invalid bounded managed state: %s", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("unsupported managed state at %s: %w", path, err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("trailing managed state: %s", path)
	}
	canonical, _ := json.Marshal(value)
	if !bytes.Equal(bytes.TrimSpace(body), canonical) {
		return fmt.Errorf("noncanonical managed state: %s", path)
	}
	return nil
}

func ownershipSnapshot(path string) ([]ownedFile, error) {
	root, err := physicalDirectory(path, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files := []ownedFile{}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == "." || name == managedOwnerFile {
			return nil
		}
		if len(files) >= 250000 {
			return fmt.Errorf("managed payload has too many files")
		}
		info, err := root.Lstat(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		item := ownedFile{Path: name, Mode: uint32(info.Mode())}
		switch {
		case info.IsDir():
		case info.Mode().IsRegular():
			file, err := directFile(root, filepath.FromSlash(name))
			if err != nil {
				return err
			}
			item.Digest, err = directDigest(file)
			file.Close()
			if err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			item.Target, err = root.Readlink(filepath.FromSlash(name))
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("unrecognized managed payload type: %s", name)
		}
		files = append(files, item)
		return nil
	})
	return files, err
}

func readOwner(path, packageID, unit, platform string) (managedOwner, error) {
	owner, err := readOwnerAt(filepath.Join(path, managedOwnerFile), packageID, unit, platform)
	if err == nil && owner.CleanupFiles != nil {
		return owner, fmt.Errorf("cleanup inventory in active ownership at %s; preserving existing bytes", path)
	}
	return owner, err
}

func readOwnerAt(path, packageID, unit, platform string) (managedOwner, error) {
	owner := managedOwner{}
	if err := readManagedJSON(path, &owner, maxOwnershipBytes); err != nil {
		return owner, err
	}
	if !(owner.Schema == 1 && owner.Version == "" || owner.Schema == 2 && catalog.ValidVersionToken(owner.Version)) || owner.Package != packageID || owner.Unit != unit || owner.Platform != platform || !validManagedDigest(owner.Identity) || owner.Transaction == "" || !catalog.ValidGeneratedCaches(owner.Package, owner.Unit, owner.GeneratedCaches) {
		return owner, fmt.Errorf("unsupported ownership at %s; preserving existing bytes", path)
	}
	return owner, nil
}

func verifyOwnedRoot(path, packageID, unit, platform string) error {
	owner, err := readOwner(path, packageID, unit, platform)
	if err != nil {
		return fmt.Errorf("unowned managed root %s; preserving existing bytes: %w", path, err)
	}
	return verifyOwnedSnapshot(path, owner)
}

func readRemovalOwner(path, packageID, unit, platform string) (managedOwner, error) {
	owner, err := readOwner(path, packageID, unit, platform)
	if errors.Is(err, fs.ErrNotExist) {
		for _, name := range []string{"owner", removalName(filepath.ToSlash(filepath.Join(removalDirectory, "owner")))} {
			owner, err = readOwnerAt(filepath.Join(path, removalDirectory, name), packageID, unit, platform)
			if !errors.Is(err, fs.ErrNotExist) {
				break
			}
		}
	}
	return owner, err
}

func (p *Production) removeOwnedRoot(path, packageID, unit, platform, expectedOwner string) error {
	owner, err := readRemovalOwner(path, packageID, unit, platform)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			root, openErr := physicalDirectory(path, false)
			if openErr != nil {
				return openErr
			}
			entries, readErr := fsReadDir(root)
			if readErr == nil && len(entries) == 1 && entries[0].Name() == removalDirectory && entries[0].IsDir() {
				removalInfo, statErr := root.Lstat(removalDirectory)
				if statErr == nil && removeOwnedDirectory(root, removalDirectory, removalInfo) == nil {
					entries = nil
				}
			}
			info, _ := root.Stat(".")
			root.Close()
			if readErr == nil && len(entries) == 0 {
				if err := directoryPathMatches(path, info); err != nil {
					return err
				}
				return removePhysicalDirectory(path, info)
			}
		}
		return err
	}
	canonicalOwner := owner
	canonicalOwner.CleanupFiles = nil
	body, _ := json.Marshal(canonicalOwner)
	body = append(body, '\n')
	digest := sha256.Sum256(body)
	if expectedOwner != "" && hex.EncodeToString(digest[:]) != expectedOwner {
		return fmt.Errorf("previous ownership changed; preserving %s", path)
	}
	ownerFile := ownedFile{Path: managedOwnerFile, Mode: managedFileMode(0o644), Digest: hex.EncodeToString(digest[:])}
	files, capsuleBody, err := ownedCleanupFiles(path, owner)
	if err != nil {
		return err
	}
	return removeKnownTree(path, files, &ownerFile, capsuleBody, p.replacementCheckpoint)
}

func (p *Production) replacementPath(packageID, platform string) string {
	return filepath.Join(p.Layout.State, "replacements", platform+"-"+packageID+".json")
}

func (p *Production) saveReplacement(transaction *managedReplacement) error {
	body, err := json.Marshal(transaction)
	if err != nil {
		return err
	}
	if len(body) > maxPublicationJournalBytes {
		return fmt.Errorf("replacement journal exceeds size limit")
	}
	path := p.replacementPath(transaction.Package, transaction.Platform)
	if err := requirePhysicalDirectory(filepath.Dir(path), true); err != nil {
		return err
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer root.Close()
	before, err := snapshotDirectFile(root, filepath.Base(path))
	if err != nil {
		return err
	}
	data := append(body, '\n')
	digest := sha256.Sum256(data)
	return replaceDirectFile(root, filepath.Base(path), io.NopCloser(bytes.NewReader(data)), hex.EncodeToString(digest[:]), int64(len(data)), 0o600, before)
}

func renameReplacement(source, destination string) error {
	if filepath.Dir(source) != filepath.Dir(destination) {
		return fmt.Errorf("replacement must remain on one filesystem")
	}
	root, err := physicalDirectory(filepath.Dir(source), false)
	if err != nil {
		return err
	}
	defer root.Close()
	return archiveRenameNoReplace(root, filepath.Base(source), filepath.Base(destination))
}

func (p *Production) discardStage(entry replacementRoot, transaction *managedReplacement) error {
	if _, err := os.Lstat(entry.Stage); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	owner, err := readRemovalOwner(entry.Stage, transaction.Package, entry.Unit, transaction.Platform)
	if err == nil {
		if owner.Transaction != transaction.Token {
			return fmt.Errorf("foreign stage ownership; preserving %s", entry.Stage)
		}
		return p.removeOwnedRoot(entry.Stage, transaction.Package, entry.Unit, transaction.Platform, "")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if entry.HadPrevious && transaction.Package == "rust" && entry.Unit == "rustup" {
		// Only the reserved mirror may be removed from an unsealed replacement stage.
		stage, err := physicalDirectory(entry.Stage, false)
		if err != nil {
			return err
		}
		defer stage.Close()
		if _, err := stage.Lstat(rustMirrorName); err == nil {
			if err := checkStageMarker(stage, entry.Stage, transaction.Token); err != nil {
				return err
			}
			if err := stage.RemoveAll(rustMirrorName); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	allowed := map[string]ownedFile{}
	digest := func(value string) string { sum := sha256.Sum256([]byte(value)); return hex.EncodeToString(sum[:]) }
	allowed[replacementMarker] = ownedFile{Path: replacementMarker, Mode: 0o644, Digest: digest(transaction.Token + "\n")}
	allowed[".keroack-package.lock"] = ownedFile{Path: ".keroack-package.lock", Mode: 0o600, Digest: digest("")}
	allowed[".keroack-receipts"] = ownedFile{Path: ".keroack-receipts", Mode: uint32(os.ModeDir | 0o755)}
	if transaction.Receipt != "" {
		name := ".keroack-incomplete-" + transaction.Package
		allowed[name] = ownedFile{Path: name, Mode: 0o600, Digest: digest(transaction.Receipt)}
	}
	files := make([]ownedFile, 0, len(allowed))
	for _, item := range allowed {
		item.Mode = managedFileMode(item.Mode)
		files = append(files, item)
	}
	slices.SortFunc(files, func(left, right ownedFile) int { return strings.Compare(left.Path, right.Path) })
	err = removeKnownTree(entry.Stage, files, nil, nil, p.replacementCheckpoint)
	if errors.Is(err, errUnrecognizedCleanup) && !entry.HadPrevious {
		// A first install's stage that failed before its ownership manifest never became active:
		// what no list names is that install's own payload.
		return p.removeOwnStage(entry, transaction)
	}
	return err
}

func checkStageMarker(stage *os.Root, path, token string) error {
	marker, err := directFile(stage, replacementMarker)
	if err != nil {
		return fmt.Errorf("%w; preserving %s", errUnrecognizedCleanup, path)
	}
	digest, err := directDigest(marker)
	marker.Close()
	want := sha256.Sum256([]byte(token + "\n"))
	if err != nil || digest != hex.EncodeToString(want[:]) {
		return fmt.Errorf("foreign stage marker; preserving %s", path)
	}
	return nil
}

// removeOwnStage removes a stage that carries the transaction's marker, the marker last, so a run
// cut short leaves it for the next to finish with.
func (p *Production) removeOwnStage(entry replacementRoot, transaction *managedReplacement) error {
	stage, err := physicalDirectory(entry.Stage, false)
	if err != nil {
		return err
	}
	defer stage.Close()
	if err := checkStageMarker(stage, entry.Stage, transaction.Token); err != nil {
		return err
	}
	entries, err := fsReadDir(stage)
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.Name() == replacementMarker {
			continue
		}
		if err := stage.RemoveAll(item.Name()); err != nil {
			return err
		}
		if p.replacementCheckpoint != nil {
			p.replacementCheckpoint("own-stage-entry-removed", filepath.Join(entry.Stage, item.Name()))
		}
	}
	if err := stage.Remove(replacementMarker); err != nil {
		return err
	}
	parent, err := physicalDirectory(filepath.Dir(entry.Stage), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Remove(filepath.Base(entry.Stage))
}

func ownerDigest(path string) (string, error) {
	root, err := physicalDirectory(path, false)
	if err != nil {
		return "", err
	}
	defer root.Close()
	file, err := directFile(root, managedOwnerFile)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return directDigest(file)
}

func (p *Production) restoreReplacementRoot(entry *replacementRoot, transaction *managedReplacement) error {
	_, previousErr := os.Lstat(entry.Previous)
	_, activeErr := os.Lstat(entry.Active)
	if previousErr == nil {
		digest, err := ownerDigest(entry.Previous)
		if err != nil || digest != entry.BeforeOwner {
			return fmt.Errorf("previous ownership changed; preserving %s", entry.Previous)
		}
		if err := verifyOwnedRoot(entry.Previous, transaction.Package, entry.Unit, transaction.Platform); err != nil {
			return err
		}
		if activeErr == nil {
			owner, err := readOwner(entry.Active, transaction.Package, entry.Unit, transaction.Platform)
			if err != nil || owner.Transaction != transaction.Token {
				return fmt.Errorf("replacement destination changed; preserving %s", entry.Active)
			}
			if err := verifyOwnedRoot(entry.Active, transaction.Package, entry.Unit, transaction.Platform); err != nil {
				return err
			}
			if err := renameReplacement(entry.Active, entry.Stage); err != nil {
				return err
			}
		} else if !errors.Is(activeErr, fs.ErrNotExist) {
			return activeErr
		}
		return renameReplacement(entry.Previous, entry.Active)
	}
	if !errors.Is(previousErr, fs.ErrNotExist) {
		return previousErr
	}
	if activeErr == nil {
		if entry.HadPrevious {
			digest, err := ownerDigest(entry.Active)
			if err != nil || digest != entry.BeforeOwner {
				return fmt.Errorf("original runtime is missing; preserving %s", entry.Active)
			}
			return verifyOwnedRoot(entry.Active, transaction.Package, entry.Unit, transaction.Platform)
		}
		owner, err := readOwner(entry.Active, transaction.Package, entry.Unit, transaction.Platform)
		if err != nil || owner.Transaction != transaction.Token {
			return fmt.Errorf("foreign replacement destination; preserving %s", entry.Active)
		}
		if err := verifyOwnedRoot(entry.Active, transaction.Package, entry.Unit, transaction.Platform); err != nil {
			return err
		}
		return renameReplacement(entry.Active, entry.Stage)
	}
	if !errors.Is(activeErr, fs.ErrNotExist) {
		return activeErr
	}
	if entry.HadPrevious {
		return fmt.Errorf("original runtime is missing: %s", entry.Active)
	}
	return nil
}

func (p *Production) finishReplacement(transaction *managedReplacement, success bool) (result error) {
	if transaction.runnerPublicationCommitted() {
		defer func() {
			result = runnerPostPublicationError("private cleanup failed for "+transaction.Package, result)
		}()
	}
	if transaction.Phase == "finished" {
		if err := p.removePublicationAuthority(transaction); err != nil {
			return err
		}
		return os.Remove(p.replacementPath(transaction.Package, transaction.Platform))
	}
	if err := p.validatePublicationAuthority(transaction); err != nil {
		return err
	}
	if success && transaction.Phase != "published" {
		return fmt.Errorf("replacement publication is not durably committed")
	}
	if transaction.Phase == "published" {
		for _, entry := range transaction.Roots {
			if _, err := os.Lstat(entry.Previous); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if !entry.HadPrevious {
				return fmt.Errorf("unexpected previous runtime; preserving %s", entry.Previous)
			}
			if err := p.removeOwnedRoot(entry.Previous, transaction.Package, entry.Unit, transaction.Platform, entry.BeforeOwner); err != nil {
				return err
			}
		}
	} else if transaction.Phase != "rolled-back" {
		if err := p.rollbackReplacementPublication(transaction); err != nil {
			return err
		}
		if transaction.Phase != "staging" {
			transaction.Phase = "rolling-back"
			if err := p.saveReplacement(transaction); err != nil {
				return err
			}
			for i := len(transaction.Roots) - 1; i >= 0; i-- {
				entry := &transaction.Roots[i]
				if err := p.restoreReplacementRoot(entry, transaction); err != nil {
					return err
				}
				if p.replacementCheckpoint != nil {
					p.replacementCheckpoint("rollback-root-restored", entry.Active)
				}
				entry.Rollback = "restored"
				if err := p.saveReplacement(transaction); err != nil {
					return err
				}
			}
		}
		transaction.Phase = "rolled-back"
		if err := p.saveReplacement(transaction); err != nil {
			return err
		}
	}
	var discardErr error
	for _, entry := range transaction.Roots {
		discardErr = errors.Join(discardErr, p.discardStage(entry, transaction))
	}
	if discardErr != nil {
		return discardErr
	}
	transaction.Phase = "finished"
	if err := p.saveReplacement(transaction); err != nil {
		return err
	}
	if err := p.removePublicationAuthority(transaction); err != nil {
		return err
	}
	return os.Remove(p.replacementPath(transaction.Package, transaction.Platform))
}

func (p *Production) CompleteInstall(pkg catalog.Package, platform string, success bool) error {
	if p.pendingReplacement == nil {
		return nil
	}
	transaction := p.pendingReplacement
	if transaction.Package != pkg.ID || transaction.Platform != platform {
		return fmt.Errorf("replacement completion identity mismatch")
	}
	err := p.finishReplacement(transaction, success)
	if err == nil {
		p.pendingReplacement = nil
	}
	return err
}

func (p *Production) installManagedReplacement(pkg catalog.Package, platform string, version *string, roots map[string]string) engine.InstallResult {
	failed := func(err error) engine.InstallResult {
		return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
	}
	if p.pendingReplacement != nil {
		return failed(fmt.Errorf("another managed replacement is awaiting verification"))
	}
	if _, err := os.Lstat(p.replacementPath(pkg.ID, platform)); !errors.Is(err, fs.ErrNotExist) {
		return failed(fmt.Errorf("pending or unknown replacement state; run a serialized installation to recover"))
	}
	transaction := &managedReplacement{Schema: 2, Package: pkg.ID, Platform: platform, Catalog: p.Catalog.Digest, Version: packageVersion(pkg, platform), Token: rand.Text(), Phase: "staging", Roots: []replacementRoot{}, Receipt: p.packageReceiptContents(pkg, platform)}
	stageRoots := maps.Clone(roots)
	if stageRoots == nil {
		stageRoots = map[string]string{}
	}
	units := packageRootUnits(pkg, platform)
	slices.Sort(units)
	for _, unit := range slices.Compact(units) {
		unitPackage := pkg
		unitPackage.RootUnit = &unit
		active, err := p.Layout.packageRoot(p.Catalog, unitPackage, platform, roots)
		if err != nil {
			return failed(err)
		}
		if err := p.validateDefaultIdentity(pkg, unit, platform, active); err != nil {
			return failed(err)
		}
		if err := validatePhysicalAncestors(active); err != nil {
			return failed(err)
		}
		if fresh := p.frozenFlutterFresh; fresh != nil {
			if pkg.ID != "flutter" || platform != "linux-x64" || unit != "flutter" || active != fresh.path {
				return failed(fmt.Errorf("fresh installation root association changed"))
			}
			if err := fresh.checkAbsent(); err != nil {
				return failed(err)
			}
		}
		entry := replacementRoot{Unit: unit, Active: active, Stage: active + ".stage-" + transaction.Token, Previous: active + ".previous-" + transaction.Token}
		if _, err := os.Lstat(active); err == nil {
			if err := verifyOwnedRoot(active, pkg.ID, unit, platform); err != nil {
				return failed(err)
			}
			entry.HadPrevious = true
			entry.BeforeOwner, err = ownerDigest(active)
			if err != nil {
				return failed(err)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return failed(err)
		}
		transaction.Roots = append(transaction.Roots, entry)
		stageRoots[unit] = entry.Stage
	}
	if err := p.saveReplacement(transaction); err != nil {
		return failed(err)
	}
	p.pendingReplacement = transaction
	for _, entry := range transaction.Roots {
		if err := requirePhysicalDirectory(filepath.Dir(entry.Stage), true); err != nil {
			return failed(err)
		}
		if err := os.Mkdir(entry.Stage, 0o700); err != nil {
			return failed(err)
		}
		if err := writeReceipt(filepath.Join(entry.Stage, replacementMarker), transaction.Token+"\n"); err != nil {
			return failed(err)
		}
	}
	if fresh := p.frozenFlutterFresh; fresh != nil {
		if err := fresh.rememberAncestors(); err != nil {
			return failed(err)
		}
	}
	staged := *p
	staged.stagingManaged = true
	result := staged.installPackage(pkg, platform, version, stageRoots)
	if !result.Installed || result.Blocked {
		return result
	}
	for _, entry := range transaction.Roots {
		files, err := ownershipSnapshot(entry.Stage)
		if err != nil {
			return failed(err)
		}
		owner := managedOwner{Schema: 2, Package: pkg.ID, Unit: entry.Unit, Platform: platform, Version: transaction.Version, Identity: desiredManagedIdentity(p, pkg, platform), Transaction: transaction.Token, Files: files, GeneratedCaches: slices.Clone(pkg.GeneratedCaches)}
		body, _ := json.Marshal(owner)
		if len(body) > maxOwnershipBytes {
			return failed(fmt.Errorf("managed ownership manifest exceeds size limit"))
		}
		if err := writeReceipt(filepath.Join(entry.Stage, managedOwnerFile), string(body)+"\n"); err != nil {
			return failed(err)
		}
	}
	probe := staged.Probe(pkg, platform, stageRoots)
	if probe.State != engine.ProbeReady {
		return failed(fmt.Errorf("staged runtime failed verification: %s", probe.Detail))
	}
	for _, entry := range transaction.Roots {
		if err := verifyOwnedRoot(entry.Stage, pkg.ID, entry.Unit, platform); err != nil {
			return failed(err)
		}
	}
	if fresh := p.frozenFlutterFresh; fresh != nil {
		if p.replacementCheckpoint != nil {
			p.replacementCheckpoint("fresh-before-swap", fresh.path)
		}
		if err := fresh.checkAbsent(); err != nil {
			return failed(err)
		}
	}
	transaction.Phase = "swapping"
	if err := p.saveReplacement(transaction); err != nil {
		return failed(err)
	}
	for _, entry := range transaction.Roots {
		if entry.HadPrevious {
			if err := verifyOwnedRoot(entry.Active, pkg.ID, entry.Unit, platform); err != nil {
				return failed(err)
			}
			if err := renameReplacement(entry.Active, entry.Previous); err != nil {
				return failed(err)
			}
		}
		if fresh := p.frozenFlutterFresh; fresh != nil {
			if p.replacementCheckpoint != nil {
				p.replacementCheckpoint("fresh-before-rename", entry.Active)
			}
			if err := fresh.checkAncestors(); err != nil {
				return failed(err)
			}
		}
		if err := renameReplacement(entry.Stage, entry.Active); err != nil {
			return failed(err)
		}
	}
	return engine.InstallResult{PackageID: pkg.ID, Installed: true, Detail: "verified managed replacement"}
}

func (p *Production) refusePendingReplacements() error {
	root, err := physicalDirectory(filepath.Join(p.Layout.State, "replacements"), false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("require-ready cannot inspect replacement state: %w", err)
	}
	defer root.Close()
	entries, err := fsReadDir(root)
	if err != nil {
		return fmt.Errorf("require-ready cannot inspect replacement state: %w", err)
	}
	if len(entries) != 0 {
		return fmt.Errorf("require-ready refuses pending replacement recovery")
	}
	return nil
}

func (p *Production) recoverReplacements() error {
	path := filepath.Join(p.Layout.State, "replacements")
	root, err := physicalDirectory(path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fsReadDir(root)
	if err != nil {
		return err
	}
	if len(entries) > len(p.Catalog.Packages)*len(p.Catalog.Platforms) {
		return fmt.Errorf("unrecognized replacement state")
	}
	for _, entry := range entries {
		transaction := &managedReplacement{}
		if err := readManagedJSON(filepath.Join(path, entry.Name()), transaction, maxPublicationJournalBytes); err != nil {
			return err
		}
		if !(transaction.Schema == 1 && transaction.Catalog == "" && transaction.Version == "" || transaction.Schema == 2) || !slices.Contains([]string{"staging", "swapping", "publishing", appendingRunnerFiles, "published", "rolling-back", "rolled-back", "finished"}, transaction.Phase) || !catalog.ValidInstallUnit(transaction.Package) || len(transaction.Token) != 26 || strings.ContainsAny(transaction.Token, "/\\.") || len(transaction.Roots) == 0 {
			return fmt.Errorf("unsupported replacement state")
		}
		if transaction.Schema == 2 && transaction.Catalog != p.Catalog.Digest {
			return fmt.Errorf("replacement of %s for %s belongs to catalog %s at version %s; preserving it and its publication targets; retry with that catalog or explicitly resolve the preserved transaction", transaction.Package, transaction.Platform, transaction.Catalog, transaction.Version)
		}
		pkg, ok := p.Catalog.Packages[transaction.Package]
		if !ok || filepath.Base(p.replacementPath(transaction.Package, transaction.Platform)) != entry.Name() {
			return fmt.Errorf("unknown replacement package")
		}
		if _, ok := p.Catalog.Platforms[transaction.Platform]; !ok {
			return fmt.Errorf("unknown replacement platform")
		}
		if transaction.Schema == 2 && transaction.Version != packageVersion(pkg, transaction.Platform) {
			return fmt.Errorf("replacement of %s for %s belongs to catalog %s at version %s; current catalog selects version %s; preserving pending transaction", transaction.Package, transaction.Platform, transaction.Catalog, transaction.Version, packageVersion(pkg, transaction.Platform))
		}
		units := packageRootUnits(pkg, transaction.Platform)
		if len(transaction.Roots) != len(units) {
			return fmt.Errorf("replacement root count mismatch")
		}
		seen := map[string]bool{}
		for _, item := range transaction.Roots {
			if !slices.Contains(units, item.Unit) || seen[item.Unit] || !filepath.IsAbs(item.Active) || filepath.Clean(item.Active) != item.Active || item.Stage != item.Active+".stage-"+transaction.Token || item.Previous != item.Active+".previous-"+transaction.Token || filepath.Dir(item.Active) == item.Active {
				return fmt.Errorf("invalid replacement root authority")
			}
			if (item.HadPrevious && !validManagedDigest(item.BeforeOwner)) || (!item.HadPrevious && item.BeforeOwner != "") || (item.Rollback != "" && item.Rollback != "restored") {
				return fmt.Errorf("invalid replacement rollback authority")
			}
			seen[item.Unit] = true
			if err := validatePhysicalAncestors(item.Active); err != nil {
				return err
			}
		}
		if (transaction.Phase == "publishing" || transaction.Phase == "published" || transaction.Phase == appendingRunnerFiles) && transaction.Publication == nil {
			return fmt.Errorf("replacement publication authority is missing")
		}
		if transaction.Phase == appendingRunnerFiles && transaction.Publication.RunnerFiles == nil {
			return fmt.Errorf("runner publication intent is missing")
		}
		if err := validateReplacementPublication(transaction.Publication); err != nil {
			return err
		}
		actives := []string{}
		for _, item := range transaction.Roots {
			actives = append(actives, item.Active)
		}
		release, err := acquireRootLocks(actives)
		if err != nil {
			return err
		}
		if err := errors.Join(p.finishReplacement(transaction, false), release()); err != nil {
			return err
		}
	}
	return nil
}

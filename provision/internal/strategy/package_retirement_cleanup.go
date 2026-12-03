package strategy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

func retirementOwnerFile(root retirementRoot) ownedFile {
	sum := sha256.Sum256(root.File.Data)
	return ownedFile{Path: managedOwnerFile, Mode: root.File.Mode, Digest: hex.EncodeToString(sum[:])}
}

// Inspect the entire frozen group before any retraction, rename or removal.
// Missing entries are allowed only after detachment, when cleanup may have begun.
func inspectRetirementTree(path string, entry retirementRoot) error {
	root, err := packageRetentionDirectory(path)
	if err != nil {
		return err
	}
	defer root.Close()
	owner := retirementOwnerFile(entry)
	expected := map[string]ownedFile{managedOwnerFile: owner}
	for _, file := range entry.Files {
		expected[file.Path] = file
	}
	body, _ := json.Marshal(struct {
		Files []ownedFile
		Owner *ownedFile
	}{entry.Files, &owner})
	sum := sha256.Sum256(body)
	intent := hex.EncodeToString(sum[:]) + "\n"
	digest := sha256.Sum256([]byte(intent))
	expected[removalDirectory+"/intent"] = ownedFile{Path: removalDirectory + "/intent", Mode: managedFileMode(0o600), Digest: hex.EncodeToString(digest[:])}
	digest = sha256.Sum256(entry.Capsule)
	expected[removalDirectory+"/owner"] = ownedFile{Path: removalDirectory + "/owner", Mode: managedFileMode(0o600), Digest: hex.EncodeToString(digest[:])}
	captures := map[string]ownedFile{}
	for name, item := range expected {
		if os.FileMode(item.Mode)&os.ModeDir == 0 {
			captures[removalDirectory+"/"+removalName(name)] = item
		}
	}
	return fs.WalkDir(root.FS(), ".", func(name string, dir fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == "." {
			return nil
		}
		if name == removalDirectory {
			if !dir.IsDir() {
				return fmt.Errorf("retirement cleanup directory is not physical")
			}
			return nil
		}
		logical := name
		want, ok := expected[name]
		if !ok {
			want, ok = captures[name]
			logical = want.Path
			if ok {
				if _, err := root.Lstat(filepath.FromSlash(logical)); !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("duplicate or uncertain retirement cleanup source: %s", logical)
				}
			}
		}
		if !ok {
			return fmt.Errorf("unknown retirement cleanup entry; preserving %s", filepath.Join(path, name))
		}
		actual, info, err := inspectOwnedEntry(root, name, logical)
		if err != nil {
			return err
		}
		if cacheReparsePoint(info) && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("retirement reparse point; preserving %s", name)
		}
		if actual != want {
			return fmt.Errorf("changed retirement cleanup entry; preserving %s", filepath.Join(path, name))
		}
		return nil
	})
}

func (p *Production) inspectPackageRetirement(journal *packageRetirement) ([]string, error) {
	if err := p.checkRetirementAuthority(journal); err != nil {
		return nil, err
	}
	paths := make([]string, len(journal.Roots))
	for i, root := range journal.Roots {
		if err := p.retirementPending(root.Owner); err != nil {
			return nil, err
		}
		path := root.Sibling
		physical, err := retirementPhysicalIdentity(path)
		if errors.Is(err, os.ErrNotExist) {
			if root.Detached {
				continue
			}
			path = root.Path
			physical, err = retirementPhysicalIdentity(path)
			if err != nil {
				return nil, fmt.Errorf("retirement original root is unavailable at %s: %w", path, err)
			}
			owner, err := p.packageRetentionOwner(path, root.Owner.Package, root.Owner.Unit, journal.Platform)
			if err != nil || owner != root.Owner {
				return nil, fmt.Errorf("retirement original ownership changed at %s", path)
			}
			if err := verifyOwnedSnapshot(path, root.Manifest); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else if !journal.Retracted {
			return nil, fmt.Errorf("retirement sibling exists before publication retraction: %s", path)
		}
		if physical != root.Physical {
			return nil, fmt.Errorf("retirement physical root changed at %s", path)
		}
		if err := inspectRetirementTree(path, root); err != nil {
			return nil, err
		}
		paths[i] = path
	}
	return paths, nil
}

func (p *Production) resumePackageRetirement(journal *packageRetirement) error {
	paths, err := p.inspectPackageRetirement(journal)
	if err != nil {
		return err
	}
	// Detached payloads no longer own publication at reusable canonical paths.
	retract := !journal.Retracted
	for i, root := range journal.Roots {
		retract = retract || paths[i] == root.Path
	}
	if retract {
		publisher := p.Publisher
		publisher.Layout = p.Layout
		if err := publisher.retractRetiringInstallation(journal); err != nil {
			return err
		}
	}
	if !journal.Retracted {
		journal.Retracted = true
		if err := p.savePackageRetirement(journal); err != nil {
			return err
		}
		p.retirementCheckpoint("retirement-retracted", journal.Roots[0].Path)
	}
	paths, err = p.inspectPackageRetirement(journal)
	if err != nil {
		return err
	}
	// Finish detaching every companion before deleting any payload.
	for i := range journal.Roots {
		root := &journal.Roots[i]
		if err := p.checkRetirementAuthority(journal); err != nil {
			return err
		}
		if paths[i] == root.Path {
			physical, err := retirementPhysicalIdentity(root.Path)
			if err != nil || physical != root.Physical {
				return fmt.Errorf("retirement root changed before detachment: %s", root.Path)
			}
			if err := renameReplacement(root.Path, root.Sibling); err != nil {
				return err
			}
			physical, err = retirementPhysicalIdentity(root.Sibling)
			if err != nil || physical != root.Physical {
				return fmt.Errorf("retirement root changed during detachment: %s", root.Path)
			}
			p.retirementCheckpoint("retirement-detached", root.Sibling)
		}
		if !root.Detached {
			root.Detached = true
			if err := p.savePackageRetirement(journal); err != nil {
				return err
			}
		}
	}
	if _, err := p.inspectPackageRetirement(journal); err != nil {
		return err
	}
	for _, root := range journal.Roots {
		if err := p.checkRetirementAuthority(journal); err != nil {
			return err
		}
		physical, err := retirementPhysicalIdentity(root.Sibling)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if physical != root.Physical {
			return fmt.Errorf("retirement sibling identity changed: %s", root.Sibling)
		}
		owner := retirementOwnerFile(root)
		if err := removeKnownTree(root.Sibling, root.Files, &owner, root.Capsule, p.replacementCheckpoint); err != nil {
			return err
		}
		p.retirementCheckpoint("retirement-cleaned", root.Sibling)
	}
	if err := p.checkRetirementAuthority(journal); err != nil {
		return err
	}
	path := p.packageRetirementPath(journal.Platform)
	return os.Remove(path)
}

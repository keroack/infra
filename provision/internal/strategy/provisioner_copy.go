package strategy

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// A ProvisionerCopy is an engine and the catalog it serves, published beneath the engine's state
// and keyed by both digests, so that a unit running it outlives the checkout and the cache folder
// they came from, and every checkout of one Infra makes the same copy. The engine runs from it
// with --infra Root.
type ProvisionerCopy struct {
	Root, Engine    string
	engine, catalog ManagedExecutable
}

// NewProvisionerCopy is where engine and catalog are published beneath state.
func NewProvisionerCopy(state, engine, catalog string) (ProvisionerCopy, error) {
	sources := []ManagedExecutable{{Path: engine}, {Path: catalog}}
	for i := range sources {
		file, err := os.Open(sources[i].Path)
		if err != nil {
			return ProvisionerCopy{}, err
		}
		sources[i].SHA256, err = directDigest(file)
		file.Close()
		if err != nil {
			return ProvisionerCopy{}, err
		}
	}
	key := sha256.Sum256([]byte(sources[0].SHA256 + sources[1].SHA256))
	root := filepath.Join(state, "provisioner", hex.EncodeToString(key[:]))
	return ProvisionerCopy{Root: root, Engine: filepath.Join(root, filepath.Base(engine)), engine: sources[0], catalog: sources[1]}, nil
}

// Publish places the copy, each file verified by its digest, unless it is already current.
func (c ProvisionerCopy) Publish() error {
	if err := publishCopy(c.engine.Path, ManagedExecutable{Path: c.Engine, SHA256: c.engine.SHA256}, 0o755); err != nil {
		return err
	}
	return publishCopy(c.catalog.Path, ManagedExecutable{Path: filepath.Join(c.Root, "provision", "catalog.json"), SHA256: c.catalog.SHA256}, 0o644)
}

// RemoveOthers removes the copies other engines or catalogs published.
func (c ProvisionerCopy) RemoveOthers() error {
	entries, err := os.ReadDir(filepath.Dir(c.Root))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(c.Root) {
			if err := os.RemoveAll(filepath.Join(filepath.Dir(c.Root), entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

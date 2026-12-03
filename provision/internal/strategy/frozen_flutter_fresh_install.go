package strategy

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/keroack/infra/provision/internal/catalog"
)

type frozenFlutterFreshInstall struct {
	path      string
	artifact  catalog.Artifact
	bytes     int64
	ancestors map[string]os.FileInfo
}

func (p *Production) beginFrozenFlutterFreshInstall(path string, length int64) error {
	for _, directory := range []string{"replacements", "publication-authority"} {
		root, err := physicalDirectory(filepath.Join(p.Layout.State, directory), false)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		entries, err := fsReadDir(root)
		root.Close()
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("frozen Flutter fresh installation refuses pending transaction state; preserve it for ordinary recovery")
		}
	}
	fresh := &frozenFlutterFreshInstall{path: path, artifact: p.Catalog.Artifacts["flutter-linux-x64"], bytes: length, ancestors: map[string]os.FileInfo{}}
	if err := fresh.checkAbsent(); err != nil {
		return err
	}
	if err := fresh.rememberAncestors(); err != nil {
		return err
	}
	p.frozenFlutterFresh = fresh
	return nil
}

func (fresh *frozenFlutterFreshInstall) rememberAncestors() error {
	for path := filepath.Dir(fresh.path); ; path = filepath.Dir(path) {
		root, err := physicalDirectory(path, false)
		if err == nil {
			info, statErr := root.Stat(".")
			root.Close()
			if statErr != nil {
				return statErr
			}
			if previous, ok := fresh.ancestors[path]; ok && !os.SameFile(previous, info) {
				return fmt.Errorf("fresh installation ancestor changed: %s", path)
			}
			fresh.ancestors[path] = info
		} else if !os.IsNotExist(err) {
			return err
		}
		if filepath.Dir(path) == path {
			return nil
		}
	}
}

func (fresh *frozenFlutterFreshInstall) checkAncestors() error {
	for path, info := range fresh.ancestors {
		if err := directoryPathMatches(path, info); err != nil {
			return err
		}
	}
	return nil
}

func (fresh *frozenFlutterFreshInstall) checkAbsent() error {
	if err := fresh.checkAncestors(); err != nil {
		return err
	}
	if _, err := os.Lstat(fresh.path); !os.IsNotExist(err) {
		return fmt.Errorf("frozen Flutter fresh installation requires literally absent root: %s", fresh.path)
	}
	return nil
}

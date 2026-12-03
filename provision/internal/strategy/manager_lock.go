package strategy

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// lockPath resolves ancestors without following the replaceable payload; missing descendants
// retain their names beneath the nearest existing physical ancestor.
func lockPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, suffix := filepath.Dir(path), filepath.Base(path)
	for {
		canonical, err := filepath.EvalSymlinks(parent)
		if err == nil {
			identity := filepath.Join(canonical, suffix)
			if runtime.GOOS == "windows" {
				identity = strings.ToLower(identity)
			}
			return identity, nil
		}
		if !os.IsNotExist(err) || filepath.Dir(parent) == parent {
			return "", err
		}
		parent, suffix = filepath.Dir(parent), filepath.Join(filepath.Base(parent), suffix)
	}
}

func acquireManagerLocks(paths ...string) (func() error, error) {
	return acquireIdentifiedLocks(paths, lockPath, func(path string) (func() error, error) {
		root, err := physicalDirectory(path, true)
		if err != nil {
			return nil, err
		}
		release, err := acquireArchiveLock(root, path)
		if err != nil {
			return nil, errors.Join(err, root.Close())
		}
		return func() error { return errors.Join(release(), root.Close()) }, nil
	})
}

// acquireLocksInOrder locks each distinct path once, in one order every process shares, and
// releases what it took when one fails.
func acquireLocksInOrder(paths []string, lock func(string) (func() error, error)) (func() error, error) {
	return acquireIdentifiedLocks(paths, rootLockIdentity, lock)
}

func acquireIdentifiedLocks(paths []string, identity func(string) (string, error), lock func(string) (func() error, error)) (func() error, error) {
	paths = slices.Clone(paths)
	identities := map[string]string{}
	for i, path := range paths {
		paths[i] = filepath.Clean(path)
		key, err := identity(paths[i])
		if err != nil {
			return nil, err
		}
		identities[paths[i]] = key
	}
	key := func(path string) string { return identities[path] }
	slices.SortFunc(paths, func(a, b string) int { return strings.Compare(key(a), key(b)) })
	var releases []func() error
	releaseAll := func() error {
		var err error
		for i := len(releases) - 1; i >= 0; i-- {
			err = errors.Join(err, releases[i]())
		}
		return err
	}
	previous := ""
	for _, path := range paths {
		if key(path) == previous {
			continue
		}
		previous = key(path)
		release, err := lock(path)
		if err != nil {
			return nil, errors.Join(err, releaseAll())
		}
		releases = append(releases, release)
	}
	return releaseAll, nil
}

// rootLocks holds an installation session's selected roots until the session ends.
type rootLocks struct {
	held     map[string]bool
	releases []func() error
}

func (locks *rootLocks) lock(roots map[string]string) error {
	if locks == nil {
		return nil
	}
	paths := []string{}
	identities := []string{}
	for _, root := range roots {
		identity, err := rootLockIdentity(root)
		if err != nil {
			return err
		}
		if !locks.held[identity] {
			paths = append(paths, root)
			identities = append(identities, identity)
		}
	}
	release, err := acquireRootLocks(paths)
	if err != nil {
		return err
	}
	for _, identity := range identities {
		locks.held[identity] = true
	}
	locks.releases = append(locks.releases, release)
	return nil
}

func (locks *rootLocks) release() error {
	var err error
	for i := len(locks.releases) - 1; i >= 0; i-- {
		err = errors.Join(err, locks.releases[i]())
	}
	return err
}

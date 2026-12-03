//go:build linux || darwin || windows

package sccache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// RegisterRoots merges admitted roots under short-lived roots.lock exclusion.
// Callers must supply a deadline and hold the existing lifecycle exclusion (an
// in-use reader for register-only attachment, or entry/in-use writers for drain
// and restart). These operations never acquire those locks or manage a server.
// ProjectedRootView requires exact admitted root paths in the current namespace;
// an unprojected root is a preparation prerequisite, never deletion evidence.
func (c Context) RegisterRoots(ctx context.Context, view RootView, projections []string) ([]string, error) {
	return c.rootRegistry(ctx, view, projections, true)
}

// SnapshotRoots reads the authority under the same lifecycle preconditions as
// RegisterRoots. It creates nothing and never prunes or rewrites roots, including
// roots absent from the supplied view. Missing projections report a prerequisite.
func (c Context) SnapshotRoots(ctx context.Context, view RootView, projections []string) ([]string, error) {
	return c.rootRegistry(ctx, view, projections, false)
}

func (c Context) rootRegistry(ctx context.Context, view RootView, projections []string, register bool) ([]string, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return nil, fmt.Errorf("sccache root registry requires a context deadline")
	}
	l, err := c.Plan()
	if err != nil {
		return nil, err
	}
	visible, err := view.visibility(projections)
	if err != nil {
		return nil, err
	}
	paths := []string{l.Coordination, l.VersionState}
	directories := make([]os.FileInfo, len(paths))
	for i, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("invalid sccache authority directory %q", path)
		}
		// Windows resolves Lstat identities lazily; freeze them before waiting.
		if !os.SameFile(info, info) {
			return nil, fmt.Errorf("cannot identify sccache authority directory %q", path)
		}
		directories[i] = info
	}
	lockPath := filepath.Join(l.VersionState, "roots.lock")
	lock, err := lockFile(ctx, lockPath, register, register)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	held, err := rootRegistryLockIdentity(lock)
	if err != nil {
		return nil, err
	}
	// Lifecycle exclusion keeps these stable; recheck after a queued lock wait so
	// replacement cannot redirect a registration into a different authority.
	checkAuthority := func() error {
		for i, path := range paths {
			current, err := os.Lstat(path)
			if err != nil || !os.SameFile(directories[i], current) {
				return fmt.Errorf("sccache root authority replaced: %q", path)
			}
		}
		current, err := fileIdentity(lockPath, 0)
		if err != nil || current != held {
			return fmt.Errorf("sccache root authority replaced: %q", lockPath)
		}
		return nil
	}
	if err := checkAuthority(); err != nil {
		return nil, err
	}
	path := filepath.Join(l.VersionState, "roots.json")
	recordID, err := fileIdentity(path, 0)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !(register && missing) {
		return nil, err
	}
	var roots []string
	if !missing {
		if err := readRecord(path, &roots); err != nil {
			return nil, err
		}
		if !recorded(roots) {
			return nil, fmt.Errorf("invalid registered sccache roots")
		}
	}
	if register {
		roots = append(roots, c.Roots...)
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	surviving := make([]string, 0, len(roots))
	for _, root := range roots {
		if !visible(root) {
			return nil, &ProjectionRequiredError{Root: root}
		}
		if register {
			info, err := os.Lstat(root)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err != nil || !info.IsDir() {
				continue
			}
		}
		surviving = append(surviving, root)
	}
	if register {
		for _, root := range c.Roots {
			if !slices.Contains(surviving, root) {
				return nil, fmt.Errorf("admitted sccache root no longer exists: %q", root)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkAuthority(); err != nil {
		return nil, err
	}
	currentID, err := fileIdentity(path, 0)
	if missing {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("sccache roots record replaced: %q", path)
		}
	} else if err != nil || currentID != recordID {
		return nil, fmt.Errorf("sccache roots record replaced: %q", path)
	}
	if register {
		return surviving, atomicRecord(path, surviving)
	}
	return surviving, nil
}

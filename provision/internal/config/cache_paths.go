package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// AdmitCachePaths applies AdmitPhysicalCachePaths admission without returning paths.
func AdmitCachePaths(paths []string, checkouts ...string) error {
	_, err := AdmitPhysicalCachePaths(paths, checkouts...)
	return err
}

// AdmitPhysicalCachePaths refuses physical overlap with checkouts and Git metadata. It
// discovers repositories through existing candidate ancestors, including paths whose
// remaining suffix does not exist. It does not create directories or modify inputs.
// Each result corresponds to paths at the same index, including repeats and aliases;
// checkouts and discovered Git metadata are excluded. Errors return no partial result.
// Results are caller-owned snapshots, not leases or authority for later mutations;
// every invocation re-admits paths without retaining admission state.
func AdmitPhysicalCachePaths(paths []string, checkouts ...string) ([]string, error) {
	protected := []string{}
	candidates := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for index, spelling := range append(append([]string{}, paths...), checkouts...) {
		if spelling == "" {
			return nil, fmt.Errorf("cannot establish cache placement from an empty path")
		}
		physical, err := physicalCachePath(spelling)
		if err != nil {
			return nil, fmt.Errorf("cannot establish cache placement for %s: %w", spelling, err)
		}
		if index < len(paths) {
			candidates = append(candidates, physical)
		} else {
			protected = append(protected, physical)
		}
		for ancestor := physical; !seen[ancestor]; ancestor = filepath.Dir(ancestor) {
			seen[ancestor] = true
			marker := filepath.Join(ancestor, ".git")
			_, err := os.Lstat(marker)
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			if err == nil {
				protected = append(protected, ancestor)
				// Git skips a .git without HEAD, such as a job's mount above a borrowed object store.
				if _, err := os.Lstat(filepath.Join(marker, "HEAD")); os.IsNotExist(err) {
					continue
				}
			} else {
				// Bare/common Git directories have no .git entry; a linked worktree's
				// metadata has HEAD and commondir instead of its own object store.
				if _, err := os.Lstat(filepath.Join(ancestor, "HEAD")); os.IsNotExist(err) {
					continue
				} else if err != nil {
					return nil, err
				}
				if _, err := os.Lstat(filepath.Join(ancestor, "objects")); os.IsNotExist(err) {
					if _, err := os.Lstat(filepath.Join(ancestor, "commondir")); os.IsNotExist(err) {
						continue
					} else if err != nil {
						return nil, err
					}
				} else if err != nil {
					return nil, err
				}
			}
			command := exec.Command("git", "-C", ancestor, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
			command.Env = slices.DeleteFunc(os.Environ(), func(value string) bool { return strings.HasPrefix(value, "GIT_") })
			output, err := command.Output()
			if err != nil {
				return nil, fmt.Errorf("cannot establish Git metadata at %s: %w", ancestor, err)
			}
			for _, directory := range strings.Split(strings.TrimSpace(string(output)), "\n") {
				directory, err = physicalCachePath(directory)
				if err != nil {
					return nil, err
				}
				protected = append(protected, directory)
			}
		}
	}
	for _, candidate := range candidates {
		for _, boundary := range protected {
			if cacheWithin(candidate, boundary) || cacheWithin(boundary, candidate) {
				return nil, fmt.Errorf("cache path overlaps the checkout or its Git metadata: %s (%s)", candidate, boundary)
			}
		}
	}
	return candidates, nil
}

func cacheWithin(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == "." || filepath.IsLocal(relative))
}

// Resolve components in order: cleaning before resolving a symlink/.. pair can
// select a different directory. Missing components are allowed; broken links and
// existing non-directories are not evidence of a safe future directory.
func physicalCachePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("an absolute host path is required")
	}
	volume := filepath.VolumeName(path)
	current := volume + string(filepath.Separator)
	for _, component := range strings.FieldsFunc(path[len(volume):], func(r rune) bool { return r < 256 && os.IsPathSeparator(uint8(r)) }) {
		switch component {
		case ".":
			continue
		case "..":
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, component)
		info, err := os.Lstat(next)
		if os.IsNotExist(err) {
			current = next
			continue
		}
		if err != nil {
			return "", err
		}
		next, err = filepath.EvalSymlinks(next)
		if err != nil {
			return "", err
		}
		if info, err = os.Stat(next); err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("not a directory: %s", next)
		}
		current = next
	}
	return current, nil
}

func (c *Config) admitCachePaths(paths ...string) error {
	// Facts without host context also support pure foreign-platform rendering.
	if c.Facts.Checkouts == nil {
		return nil
	}
	if c.admissionPaths != nil {
		c.admissionPaths = append(c.admissionPaths, paths...)
		return nil
	}
	return AdmitCachePaths(paths, c.Facts.Checkouts...)
}

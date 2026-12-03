package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/keroack/infra/provision/internal/config"
)

// sdkLinkAdapter is one platform's native directory link: how preparation
// publishes an alias, and what proves an existing alias is that platform's
// supported link.
type sdkLinkAdapter interface {
	// publish aliases the absent leaf to its admitted target.
	publish(leaf, target string) error
	// isLink reports whether an existing leaf could be one of this platform's
	// supported links, earning the proof below; an ordinary occupant refuses
	// without it.
	isLink(info os.FileInfo) bool
	// checkLink proves an existing leaf is one of this platform's supported
	// directory links; anything else names the leaf and refuses.
	checkLink(leaf string) error
}

// symlinkLinks is the POSIX adapter: an alias is a symlink, and a symlink is
// its own proof.
type symlinkLinks struct{}

func (symlinkLinks) publish(leaf, target string) error { return os.Symlink(target, leaf) }

func (symlinkLinks) isLink(info os.FileInfo) bool { return info.Mode()&os.ModeSymlink != 0 }

func (symlinkLinks) checkLink(string) error { return nil }

// sdkCacheAdapters are the platforms whose native directory-link adapter has
// landed: the POSIX hosts, where an alias is a symlink, and Windows, whose
// adapter publishes a directory symbolic link with a local-directory junction
// fallback. Every other platform fails closed below, keeping the SDK's caches
// in the checkout, until its adapter lands and joins this table.
var sdkCacheAdapters = map[string]sdkLinkAdapter{
	"darwin":  symlinkLinks{},
	"linux":   symlinkLinks{},
	"windows": windowsDirectoryLinks{},
}

// sdkCacheAdapter selects a platform's directory-link adapter, or names the
// platform whose adapter has not landed.
func sdkCacheAdapter(platform string) (sdkLinkAdapter, error) {
	links, landed := sdkCacheAdapters[platform]
	if !landed {
		return nil, fmt.Errorf("SDK cache preparation needs %s's directory-link adapter", platform)
	}
	return links, nil
}

// PrepareSDKCaches validates every binding first — each leaf absent or an alias resolving
// to exactly its admitted target, every target a physically external directory by the
// config family admission — refusing before it creates anything. It then creates the
// missing targets and publishes the missing aliases; a concurrent preparer's identical
// alias is accepted, a foreign occupant is refused without overwriting it. A failure
// removes only what this call created, through SDKCacheLock's serialization: aliases as
// links, never their targets' contents, then targets and parents while they are empty.
func PrepareSDKCaches(workspace SDKWorkspace, bindings []SDKCacheBinding) error {
	return prepareSDKCaches(runtime.GOOS, workspace, bindings)
}

// prepareSDKCaches is preparation for one platform, refusing first where its
// directory-link adapter has not landed.
func prepareSDKCaches(platform string, workspace SDKWorkspace, bindings []SDKCacheBinding) error {
	links, err := sdkCacheAdapter(platform)
	if err != nil {
		return err
	}
	dir, leaves, err := sdkBindingRoots(workspace, bindings)
	if err != nil {
		return err
	}
	if err := config.AdmitCachePaths(sdkTargets(bindings), dir); err != nil {
		return err
	}
	missing := []SDKCacheBinding{}
	for _, binding := range bindings {
		if err := sdkTargetDirectory(binding.Target); err != nil {
			return err
		}
		bound, err := sdkBoundState(links, leaves[binding.Leaf], binding.Target)
		if err != nil {
			return err
		}
		if !bound {
			missing = append(missing, binding)
		}
	}
	var published, madeDirs []string
	for _, binding := range missing {
		leaf := leaves[binding.Leaf]
		err := sdkMakeDir(filepath.Dir(leaf), &madeDirs)
		if err == nil {
			err = sdkMakeDir(binding.Target, &madeDirs)
		}
		if err == nil {
			err = sdkPublish(links, leaf, binding.Target)
		}
		if err != nil {
			return sdkRollback(err, published, madeDirs)
		}
		published = append(published, leaf)
	}
	return nil
}

// sdkPublish aliases the absent leaf to target through the platform's
// directory-link adapter. A name that appears meanwhile is re-read once: the
// same alias wins the race and is kept, anything else refuses as a foreign
// occupant.
func sdkPublish(links sdkLinkAdapter, leaf, target string) error {
	for attempt := 0; ; attempt++ {
		err := links.publish(leaf, target)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) || attempt > 0 {
			return fmt.Errorf("cannot publish alias %s: %w", leaf, err)
		}
		bound, state := sdkBoundState(links, leaf, target)
		if state != nil {
			return state
		}
		if bound {
			return nil
		}
	}
}

// sdkMakeDir creates the directory, recording with its missing ancestors, deepest first.
func sdkMakeDir(dir string, made *[]string) error {
	var missing []string
	for current := dir; ; current = filepath.Dir(current) {
		_, err := os.Lstat(current)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		if current == filepath.Dir(current) {
			return fmt.Errorf("cannot create the directory: %s", dir)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	*made = append(*made, missing...)
	return nil
}

// sdkRollback reports failure and removes what the call created: the aliases it published,
// as links, so removal never reaches a target's contents, then the directories it made,
// deepest first, while they are empty, so content that raced in survives. Directory
// removal is best-effort; an alias that stays is reported.
func sdkRollback(failure error, published, made []string) error {
	errs := []error{failure}
	for index := len(published) - 1; index >= 0; index-- {
		if err := os.Remove(published[index]); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	slices.SortFunc(made, func(a, b string) int { return len(b) - len(a) })
	for _, dir := range slices.Compact(made) {
		_ = os.Remove(dir)
	}
	return errors.Join(errs...)
}

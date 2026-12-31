//go:build unix

package strategy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/keroack/infra/provision/internal/posixlock"
	"golang.org/x/sys/unix"
)

var publicationProcessLocks sync.Map

func publicationLockDirectory(layout Layout) string {
	// XDG_STATE_HOME can change while the same home profiles remain shared.
	if layout.PlatformOS == "linux" && layout.Home != "" {
		return filepath.Join(layout.Home, ".local", "state", "keroack", "infra")
	}
	return layout.State
}

func acquirePublicationLock(layout Layout) (func() error, error) {
	return acquireUserLock(layout, "environment-publication")
}

// An installation's state is its layout's, which act's lane containers of one catalog share
// while each has a home of its own: a second installation into it waits for the first, whose
// replacements of the same roots it would break.
var installationWait = 30 * time.Minute

func acquireInstallationLock(layout Layout) (func() error, error) {
	return waitLock(layout.State, "package-installation", layout.State)
}

// acquireRootLocks locks each root through a sibling file in its parent, outside its payload, so
// installations from any state layout into one physical root wait for each other.
func acquireRootLocks(roots []string) (func() error, error) {
	return acquireLocksInOrder(roots, func(root string) (func() error, error) {
		identity, err := lockPath(root)
		if err != nil {
			return nil, err
		}
		return waitLock(filepath.Dir(identity), "."+filepath.Base(identity)+".keroack-root", root)
	})
}

// waitLock waits up to installationWait for purpose's lock in directory, which guards target.
func waitLock(directory, purpose, target string) (func() error, error) {
	deadline := time.Now().Add(installationWait)
	for {
		release, err := takeLock(directory, purpose)
		if !errors.Is(err, errLockHeld) && !errors.Is(err, errLockChanged) {
			return release, err
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("another installation into %s ran past %s", target, installationWait)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func acquireUserLock(layout Layout, purpose string) (func() error, error) {
	release, err := takeLock(publicationLockDirectory(layout), purpose)
	if errors.Is(err, errLockHeld) {
		return nil, fmt.Errorf("environment publication is already running")
	}
	return release, err
}

var (
	errLockHeld         = errors.New("the lock is held")
	errLockChanged      = errors.New("lock changed during acquisition")
	lockFilePreparation sync.Mutex
	heldLockFiles       = make(map[string][]*os.File)
)

// takeLock takes purpose's lock in directory without waiting.
func takeLock(directory, purpose string) (func() error, error) {
	root, err := physicalDirectory(directory, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lockFilePreparation.Lock()
	defer lockFilePreparation.Unlock()
	name := purpose + ".lock"
	file, info, err := prepareLockFile(root, name)
	if err != nil {
		return nil, err
	}
	if file == nil {
		return nil, errLockHeld
	}
	if err := posixlock.Exclusive(file); err != nil {
		file.Close()
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
			return nil, errLockHeld
		}
		return nil, err
	}
	if err := checkLockPath(root, name, info); err != nil {
		file.Close()
		return nil, err
	}
	key := physicalLockIdentity(info)
	heldLockFiles[key] = []*os.File{file}
	return func() error {
		lockFilePreparation.Lock()
		defer lockFilePreparation.Unlock()
		err := posixlock.Unlock(file)
		for _, f := range heldLockFiles[key] {
			err = errors.Join(err, f.Close())
		}
		delete(heldLockFiles, key)
		return err
	}, nil
}

func rootLockIdentity(path string) (string, error) {
	path, err := lockPath(path)
	if err != nil {
		return "", err
	}
	root, err := physicalDirectory(filepath.Dir(path), true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	lockFilePreparation.Lock()
	defer lockFilePreparation.Unlock()
	file, info, err := prepareLockFile(root, "."+filepath.Base(path)+".keroack-root.lock")
	if file != nil {
		err = file.Close()
	}
	if err != nil {
		return "", err
	}
	return physicalLockIdentity(info), nil
}

func physicalLockIdentity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

// Root.OpenFile resolves in-root symlinks even with O_NOFOLLOW. Open the single
// lock name directly relative to the pinned directory.
var openLockFile = func(root *os.Root, name string) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

// With lockFilePreparation held, return a nil file for an inode we already hold.
// Closing any descriptor for it would drop this process's fcntl lock.
func prepareLockFile(root *os.Root, name string) (*os.File, os.FileInfo, error) {
	if filepath.Base(name) != name {
		return nil, nil, fmt.Errorf("invalid lock name %q", name)
	}
	info, err := root.Lstat(name)
	if err == nil {
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("lock %s is not a physical file", name)
		}
		if heldLockFiles[physicalLockIdentity(info)] != nil {
			return nil, info, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	// A writable open can copy an overlayfs lower file up to a new inode.
	file, err := openLockFile(root, name)
	if err != nil {
		return nil, nil, err
	}
	actual, err := file.Stat()
	if err != nil || !actual.Mode().IsRegular() {
		file.Close()
		return nil, nil, fmt.Errorf("lock %s is not a physical file", name)
	}
	if key := physicalLockIdentity(actual); heldLockFiles[key] != nil {
		// A raced alias must stay open until its owner releases the lock.
		heldLockFiles[key] = append(heldLockFiles[key], file)
		return nil, actual, checkLockPath(root, name, actual)
	}
	if err := checkLockPath(root, name, actual); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, actual, nil
}

func checkLockPath(root *os.Root, name string, info os.FileInfo) error {
	current, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err != nil || !os.SameFile(info, current) {
		return fmt.Errorf("%s: %w", name, errLockChanged)
	}
	return nil
}

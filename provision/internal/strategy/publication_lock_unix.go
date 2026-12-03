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
		if !errors.Is(err, errLockHeld) {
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

var errLockHeld = errors.New("the lock is held")

// takeLock takes purpose's lock in directory without waiting: errLockHeld while this process or
// another holds it.
func takeLock(directory, purpose string) (func() error, error) {
	root, err := physicalDirectory(directory, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := purpose + ".lock"
	info, err := prepareLockFile(root, name)
	if err != nil {
		return nil, err
	}
	value, _ := publicationProcessLocks.LoadOrStore(physicalLockIdentity(info), &sync.Mutex{})
	processLock := value.(*sync.Mutex)
	if !processLock.TryLock() {
		return nil, errLockHeld
	}
	owned := false
	defer func() {
		if !owned {
			processLock.Unlock()
		}
	}()
	file, err := root.OpenFile(name, os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	actual, err := file.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		file.Close()
		return nil, fmt.Errorf("lock %s is not a physical file", name)
	}
	if err := posixlock.Exclusive(file); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
			return nil, errLockHeld
		}
		return nil, err
	}
	current, err := root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		file.Close()
		return nil, fmt.Errorf("lock %s changed during acquisition", name)
	}
	owned = true
	return func() error {
		defer processLock.Unlock()
		unlockErr := posixlock.Unlock(file)
		closeErr := file.Close()
		if unlockErr != nil {
			return unlockErr
		}
		return closeErr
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
	info, err := prepareLockFile(root, "."+filepath.Base(path)+".keroack-root.lock")
	if err != nil {
		return "", err
	}
	return physicalLockIdentity(info), nil
}

func physicalLockIdentity(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

var lockFilePreparation sync.Mutex

// Never open an existing lock here: closing any descriptor for its inode releases this
// process's fcntl lock. Serialize creation with other preparations before they can take it.
func prepareLockFile(root *os.Root, name string) (os.FileInfo, error) {
	lockFilePreparation.Lock()
	defer lockFilePreparation.Unlock()
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err == nil {
		err = file.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("lock %s is not a physical file", name)
	}
	return info, nil
}

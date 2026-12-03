//go:build unix

package strategy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/keroack/infra/provision/internal/posixlock"
	"golang.org/x/sys/unix"
)

func acquireArchiveLock(root *os.Root, path string) (func() error, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	const name = ".keroack-package.lock"
	value, _ := publicationProcessLocks.LoadOrStore(filepath.Join(canonical, name), &sync.Mutex{})
	local := value.(*sync.Mutex)
	if !local.TryLock() {
		return nil, fmt.Errorf("package publication is already running")
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		local.Unlock()
		return nil, err
	}
	cleanup := func() error { defer local.Unlock(); return errors.Join(posixlock.Unlock(file), file.Close()) }
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		cleanup()
		return nil, fmt.Errorf("package publication lock is not a physical file")
	}
	if err := posixlock.Exclusive(file); err != nil {
		cleanup()
		return nil, fmt.Errorf("package publication is already running: %w", err)
	}
	current, err := root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		cleanup()
		return nil, fmt.Errorf("package publication lock changed")
	}
	return cleanup, nil
}

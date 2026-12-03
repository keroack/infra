//go:build unix

package config

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/keroack/infra/provision/internal/posixlock"
	"golang.org/x/sys/unix"
)

// fcntl locks belong to a process, so writers within one process also take a mutex per path.
var processLocks sync.Map

func acquireFileLock(path string, wait time.Duration) (func(), error) {
	value, _ := processLocks.LoadOrStore(path, &sync.Mutex{})
	local := value.(*sync.Mutex)
	local.Lock()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		local.Unlock()
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		local.Unlock()
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	deadline := time.Now().Add(wait)
	for {
		err := posixlock.Exclusive(file)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			file.Close()
			local.Unlock()
			return nil, fmt.Errorf("another writer holds %s", path)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return func() {
		_ = posixlock.Unlock(file)
		_ = file.Close()
		local.Unlock()
	}, nil
}

func syncDirectory(path string) {
	if directory, err := os.Open(path); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
}

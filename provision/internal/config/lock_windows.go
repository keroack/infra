//go:build windows

package config

import (
	"time"

	"github.com/keroack/infra/provision/internal/win32"
)

// A named mutex per user and file; Windows releases it if the process dies holding it.
func acquireFileLock(path string, wait time.Duration) (func(), error) {
	mutex, err := win32.AcquireUserMutex(path, wait)
	if err != nil {
		return nil, err
	}
	return func() { _ = mutex.Release() }, nil
}

func syncDirectory(string) {}

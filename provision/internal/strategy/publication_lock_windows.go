//go:build windows

package strategy

import (
	"time"

	"github.com/keroack/infra/provision/internal/win32"
)

func acquirePublicationLock(layout Layout) (func() error, error) {
	return acquireUserLock(layout, "environment-publication")
}

func acquireInstallationLock(layout Layout) (func() error, error) {
	return acquireUserLock(layout, "package-installation")
}

// The installation lock already serializes every installation of the user, whose root locks it
// would only repeat.
func acquireRootLocks([]string) (func() error, error) {
	return func() error { return nil }, nil
}

func acquireUserLock(layout Layout, purpose string) (func() error, error) {
	mutex, err := win32.AcquireUserMutex(purpose, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return mutex.Release, nil
}

func rootLockIdentity(path string) (string, error) {
	return lockPath(path)
}

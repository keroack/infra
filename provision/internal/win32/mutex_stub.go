//go:build !windows

package win32

import (
	"fmt"
	"time"
)

type Mutex struct{}

func AcquireUserMutex(directory string, timeout time.Duration) (*Mutex, error) {
	return nil, fmt.Errorf("user mutex requires Windows")
}

func (m *Mutex) Release() error {
	return fmt.Errorf("user mutex requires Windows")
}

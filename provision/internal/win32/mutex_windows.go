//go:build windows

package win32

import (
	"fmt"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

type Mutex struct {
	handle      windows.Handle
	ownerThread uint32
}

// AcquireUserMutex and Release must run on the same goroutine. Ownership pins
// that goroutine to the Windows thread until Release completes.
func AcquireUserMutex(directory string, timeout time.Duration) (*Mutex, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return nil, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(MutexName(user.User.Sid.String(), directory))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return nil, err
	}
	runtime.LockOSThread()
	wait := uint32(timeout / time.Millisecond)
	result, waitErr := windows.WaitForSingleObject(handle, wait)
	if waitErr != nil {
		_ = windows.CloseHandle(handle)
		runtime.UnlockOSThread()
		return nil, waitErr
	}
	if result != windows.WAIT_OBJECT_0 && result != windows.WAIT_ABANDONED {
		_ = windows.CloseHandle(handle)
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("timed out waiting for environment publication lock")
	}
	return &Mutex{handle: handle, ownerThread: windows.GetCurrentThreadId()}, nil
}

func (m *Mutex) Release() error {
	if m == nil || m.handle == 0 {
		return fmt.Errorf("mutex is not held")
	}
	if windows.GetCurrentThreadId() != m.ownerThread {
		return fmt.Errorf("mutex must be released by the acquiring goroutine")
	}
	defer runtime.UnlockOSThread()
	releaseErr := windows.ReleaseMutex(m.handle)
	closeErr := windows.CloseHandle(m.handle)
	m.handle = 0
	if releaseErr != nil {
		return releaseErr
	}
	return closeErr
}

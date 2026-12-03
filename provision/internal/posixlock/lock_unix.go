//go:build unix

package posixlock

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func Exclusive(file *os.File) error {
	if file == nil {
		return fmt.Errorf("lock file is required")
	}
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	return unix.FcntlFlock(file.Fd(), unix.F_SETLK, &lock)
}

func Unlock(file *os.File) error {
	if file == nil {
		return fmt.Errorf("lock file is required")
	}
	lock := unix.Flock_t{Type: unix.F_UNLCK, Whence: 0, Start: 0, Len: 0}
	return unix.FcntlFlock(file.Fd(), unix.F_SETLK, &lock)
}

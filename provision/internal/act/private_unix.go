//go:build unix

package act

import (
	"errors"
	"os"
	"syscall"
)

// narrow makes dir 0700 where this user owns it, through a handle that a link in its place
// cannot redirect.
func narrow(dir string) error {
	handle, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.Close(handle) }()
	var stat syscall.Stat_t
	if err := syscall.Fstat(handle, &stat); err != nil {
		return err
	}
	if int(stat.Uid) != os.Geteuid() {
		return errors.New("another user owns it")
	}
	return syscall.Fchmod(handle, 0o700)
}

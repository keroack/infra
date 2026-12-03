package strategy

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func directExecutableAccess(path string) error {
	err := unix.Faccessat2(unix.AT_FDCWD, path, unix.X_OK, unix.AT_EACCESS)
	if (errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM)) &&
		os.Getuid() == os.Geteuid() && os.Getgid() == os.Getegid() {
		return unix.Access(path, unix.X_OK)
	}
	return err
}

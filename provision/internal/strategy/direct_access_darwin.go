package strategy

import "golang.org/x/sys/unix"

func directExecutableAccess(path string) error {
	return unix.Faccessat(unix.AT_FDCWD, path, unix.X_OK, unix.AT_EACCESS)
}

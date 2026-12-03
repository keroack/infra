//go:build linux || darwin

package strategy

import (
	"os"

	"golang.org/x/sys/unix"
)

func removeDirectoryAt(parent *os.File, name string, _ os.FileInfo) error {
	return unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
}

package strategy

import (
	"os"

	"golang.org/x/sys/unix"
)

func renameNoReplace(from *os.File, oldName string, to *os.File, newName string) error {
	return unix.Renameat2(int(from.Fd()), oldName, int(to.Fd()), newName, unix.RENAME_NOREPLACE)
}

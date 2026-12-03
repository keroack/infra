//go:build windows

package cli

import (
	"errors"
	"os"
)

// diskFree is not reported on Windows yet: cache status leaves out the floor there.
func diskFree(string) (int64, string, error) {
	return 0, "", errors.New("free space is not reported on Windows")
}

// allocated is the disk space a file takes; Windows reports its size.
func allocated(info os.FileInfo) int64 {
	return info.Size()
}

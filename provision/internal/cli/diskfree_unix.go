//go:build unix

package cli

import (
	"fmt"
	"os"
	"syscall"
)

// diskFree is the space an unprivileged user may still take on path's filesystem, and the
// device that names the filesystem.
func diskFree(path string) (int64, string, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return 0, "", err
	}
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		return 0, "", err
	}
	return int64(fs.Bavail) * int64(fs.Bsize), fmt.Sprint(stat.Dev), nil
}

// allocated is the disk space a file takes: its blocks where the system reports them.
func allocated(info os.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Blocks * 512
	}
	return info.Size()
}

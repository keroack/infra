//go:build linux || darwin

package strategy

import (
	"fmt"
	"golang.org/x/sys/unix"
)

func destinationCapacity(directory string) (volumeCapacity, error) {
	existing, err := existingDestination(directory)
	if err != nil {
		return volumeCapacity{}, err
	}
	var filesystem unix.Statfs_t
	if err := unix.Statfs(existing, &filesystem); err != nil {
		return volumeCapacity{}, err
	}
	var file unix.Stat_t
	if err := unix.Stat(existing, &file); err != nil {
		return volumeCapacity{}, err
	}
	if filesystem.Bsize <= 0 {
		return volumeCapacity{}, fmt.Errorf("invalid filesystem block size")
	}
	return volumeCapacity{ID: fmt.Sprintf("device:%d", file.Dev), Available: filesystem.Bavail * uint64(filesystem.Bsize)}, nil
}

func requireAdministrator() error {
	return fmt.Errorf("administrator authority requires native Windows")
}
func nativeDestination(name string) (string, error) {
	return "", fmt.Errorf("native Windows destination unavailable: %s", name)
}

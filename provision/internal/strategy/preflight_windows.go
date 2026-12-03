//go:build windows

package strategy

import (
	"fmt"
	"golang.org/x/sys/windows"
)

func destinationCapacity(directory string) (volumeCapacity, error) {
	existing, err := existingDestination(directory)
	if err != nil {
		return volumeCapacity{}, err
	}
	name, err := windows.UTF16PtrFromString(existing)
	if err != nil {
		return volumeCapacity{}, err
	}
	var available, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(name, &available, &total, &free); err != nil {
		return volumeCapacity{}, err
	}
	mount := make([]uint16, 32768)
	if err := windows.GetVolumePathName(name, &mount[0], uint32(len(mount))); err != nil {
		return volumeCapacity{}, err
	}
	volume := make([]uint16, 32768)
	if err := windows.GetVolumeNameForVolumeMountPoint(&mount[0], &volume[0], uint32(len(volume))); err != nil {
		return volumeCapacity{}, err
	}
	return volumeCapacity{ID: windows.UTF16ToString(volume), Available: available}, nil
}

func requireAdministrator() error {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	if !token.IsElevated() {
		return fmt.Errorf("administrator authority is required")
	}
	return nil
}

func nativeDestination(name string) (string, error) {
	var folder *windows.KNOWNFOLDERID
	switch name {
	case "windows-program-data":
		folder = windows.FOLDERID_ProgramData
	case "windows-program-files":
		folder = windows.FOLDERID_ProgramFiles
	case "windows-program-files-x86":
		folder = windows.FOLDERID_ProgramFilesX86
	default:
		return "", fmt.Errorf("unknown native destination: %s", name)
	}
	return windows.KnownFolderPath(folder, 0)
}

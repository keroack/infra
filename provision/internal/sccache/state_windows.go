//go:build windows

package sccache

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Native gap: sccache has no drain or lifetime protocol. CreateFile sharing
// restrictions follow inherited handles until the last process closes them.
func openAuthority(path string, create bool, access, share uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	disposition := uint32(windows.OPEN_EXISTING)
	if create {
		disposition = windows.OPEN_ALWAYS
	}
	handle, err := windows.CreateFile(name, access, share, nil, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "CreateFile", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(handle), path)
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(handle, &info)
	if err != nil || info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		_ = file.Close()
		return nil, fmt.Errorf("sccache requires an unaliased regular authority file %q: %v", path, err)
	}
	return file, nil
}

func regular(path string, create bool) (*os.File, error) {
	return openAuthority(path, create, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
}

func handleIdentity(file *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func fileIdentity(path string, mode os.FileMode) (string, error) {
	if mode != 0 {
		return "", fmt.Errorf("unsupported Windows authority file type")
	}
	file, err := openAuthority(path, false, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return handleIdentity(file)
}

func lockFile(ctx context.Context, path string, create, exclusive bool) (*os.File, error) {
	access, share := uint32(windows.GENERIC_READ), uint32(windows.FILE_SHARE_READ)
	if exclusive {
		access, share = windows.GENERIC_WRITE, 0
	}
	var file *os.File
	err := until(ctx, func() (bool, error) {
		var err error
		file, err = openAuthority(path, create, access, share)
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return nil, fmt.Errorf("sccache sharing lease %q: %w", path, err)
	}
	return file, nil
}

func leaseEvidence(path string) (string, bool, error) {
	id, err := fileIdentity(path, 0)
	if err != nil {
		return "", false, err
	}
	file, err := openAuthority(path, false, windows.GENERIC_WRITE, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return id, true, nil
	}
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	return id, false, nil
}

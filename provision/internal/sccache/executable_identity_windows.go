//go:build windows

package sccache

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// ExecutableFileIdentity returns the protocol identity of a held, unaliased
// regular executable file. It does not verify bytes, access or the current path.
func ExecutableFileIdentity(file *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		return "", fmt.Errorf("sccache requires an unaliased regular executable")
	}
	return handleIdentity(file)
}

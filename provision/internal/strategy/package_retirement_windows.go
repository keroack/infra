package strategy

import (
	"fmt"
	"golang.org/x/sys/windows"
)

func retirementPhysicalIdentity(path string) (string, error) {
	root, err := packageRetentionDirectory(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer file.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", fmt.Errorf("retirement root is a reparse point")
	}
	return fmt.Sprintf("%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

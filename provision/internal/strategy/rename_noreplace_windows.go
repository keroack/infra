package strategy

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func renameNoReplace(from *os.File, oldName string, to *os.File, newName string) error {
	name, err := windows.NewNTUnicodeString(oldName)
	if err != nil {
		return err
	}
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(from.Fd()), ObjectName: name}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var handle windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&handle, windows.DELETE|windows.SYNCHRONIZE, &attrs, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	encoded, err := windows.UTF16FromString(newName)
	if err != nil {
		return err
	}
	var layout struct {
		Flags  uint32
		Root   windows.Handle
		Length uint32
		Name   [1]uint16
	}
	length := (len(encoded) - 1) * 2
	buffer := make([]byte, int(unsafe.Offsetof(layout.Name))+length)
	info := (*struct {
		Flags  uint32
		Root   windows.Handle
		Length uint32
		Name   [1]uint16
	})(unsafe.Pointer(&buffer[0]))
	info.Root, info.Length = windows.Handle(to.Fd()), uint32(length)
	copy(unsafe.Slice(&info.Name[0], len(encoded)-1), encoded[:len(encoded)-1])
	return windows.NtSetInformationFile(handle, &status, &buffer[0], uint32(len(buffer)), windows.FileRenameInformation)
}

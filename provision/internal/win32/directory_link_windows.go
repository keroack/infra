//go:build windows

package win32

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// nativeLinks binds the directory-link surface to Windows: the symbolic link
// Go's os.Symlink creates — it already asks for the unprivileged creation
// developer mode grants — and the reparse-point access junctions need.
func nativeLinks() directoryLinkIO { return windowsLinks{} }

type windowsLinks struct{}

// symlink creates the directory symbolic link. The target directory must
// exist: Go's os.Symlink decides the link's kind from the target, and a
// missing one would make a file link.
func (windowsLinks) symlink(alias, target string) error {
	if info, err := os.Lstat(target); err != nil || !info.IsDir() {
		return fmt.Errorf("the directory link %s needs its existing target directory %s", alias, target)
	}
	return os.Symlink(target, alias)
}

// setReparse binds data as the empty directory path's reparse point.
func (windowsLinks) setReparse(path string, data []byte) error {
	handle, err := openReparsePoint(path, windows.GENERIC_WRITE)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var returned uint32
	return windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &returned, nil)
}

// reparsePoint reads the path's own reparse data, never following it.
func (windowsLinks) reparsePoint(path string) ([]byte, error) {
	handle, err := openReparsePoint(path, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(handle)
	data := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var size uint32
	if err := windows.DeviceIoControl(handle, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &data[0], uint32(len(data)), &size, nil); err != nil {
		return nil, err
	}
	return data[:size], nil
}

// openReparsePoint opens the path's own reparse point, never following it to
// its target, with whichever access its caller needs.
func openReparsePoint(path string, access uint32) (windows.Handle, error) {
	encoded, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(encoded, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

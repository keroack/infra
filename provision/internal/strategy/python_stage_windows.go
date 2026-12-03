package strategy

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func normalizePythonStage(path, python, version string) error {
	target := filepath.Dir(python)
	name := filepath.Base(target)
	parts := strings.Split(version, ".")
	prefix := "cpython-" + version + "-windows-"
	suffix := strings.TrimPrefix(name, prefix)
	if len(parts) != 3 || !strings.HasPrefix(name, prefix) || filepath.Dir(target) != filepath.Clean(path) || (suffix != "x86_64-none" && suffix != "aarch64-none") {
		return fmt.Errorf("unrecognized staged Python installation: %s", python)
	}
	alias := "cpython-" + strings.Join(parts[:2], ".") + "-windows-" + suffix
	root, err := physicalDirectory(path, false)
	if err != nil {
		return err
	}
	defer root.Close()
	expected, err := root.Lstat(alias)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	file, err := capturePythonMinorAlias(root, alias, target, expected)
	if err != nil {
		return fmt.Errorf("preserving unexpected staged Python alias %s: %w", alias, err)
	}
	defer file.Close()
	return removeCapturedPythonMinorAlias(file, target)
}

func removeCapturedPythonMinorAlias(file *os.File, target string) error {
	// Reparse attributes remain mutable even when write sharing is denied.
	if err := verifyPythonMinorAliasTarget(file, target); err != nil {
		return err
	}
	var status windows.IO_STATUS_BLOCK
	disposition := byte(1)
	return windows.NtSetInformationFile(windows.Handle(file.Fd()), &status, &disposition, 1, windows.FileDispositionInformation)
}

func capturePythonMinorAlias(root *os.Root, name, target string, expected os.FileInfo) (*os.File, error) {
	parent, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	encoded, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.Fd()), ObjectName: encoded}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var handle windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&handle, windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, &attrs, &status, nil, 0,
		windows.FILE_SHARE_READ, windows.FILE_OPEN,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), name)
	info, err := file.Stat()
	if err == nil && !os.SameFile(expected, info) {
		err = fmt.Errorf("alias identity changed")
	}
	if err == nil {
		err = verifyPythonMinorAliasTarget(file, target)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func verifyPythonMinorAliasTarget(file *os.File, target string) error {
	actual, err := pythonJunctionTarget(file)
	if err != nil {
		return err
	}
	want := `\??\` + filepath.Clean(target)
	if strings.HasPrefix(target, `\\`) {
		want = `\??\UNC\` + strings.TrimPrefix(filepath.Clean(target), `\\`)
	}
	if actual != want {
		return fmt.Errorf("alias target differs from the pinned installation")
	}
	return nil
}

func pythonJunctionTarget(file *os.File) (string, error) {
	data := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var size uint32
	err := windows.DeviceIoControl(windows.Handle(file.Fd()), windows.FSCTL_GET_REPARSE_POINT, nil, 0, &data[0], uint32(len(data)), &size, nil)
	if err != nil {
		return "", err
	}
	if size < 16 || size > uint32(len(data)) || binary.LittleEndian.Uint32(data[:4]) != windows.IO_REPARSE_TAG_MOUNT_POINT || int(binary.LittleEndian.Uint16(data[4:6]))+8 != int(size) {
		return "", fmt.Errorf("alias is not a recognized directory junction")
	}
	start := 16 + int(binary.LittleEndian.Uint16(data[8:10]))
	length := int(binary.LittleEndian.Uint16(data[10:12]))
	if start%2 != 0 || length == 0 || length%2 != 0 || start+length > int(size) {
		return "", fmt.Errorf("alias junction target is malformed")
	}
	encoded := make([]uint16, length/2)
	for i := range encoded {
		encoded[i] = binary.LittleEndian.Uint16(data[start+2*i:])
	}
	return string(utf16.Decode(encoded)), nil
}

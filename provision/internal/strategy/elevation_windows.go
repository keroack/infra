//go:build windows

package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type shellExecuteInfo struct {
	Size       uint32
	Mask       uint32
	Window     windows.Handle
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	Instance   windows.Handle
	IDList     uintptr
	Class      *uint16
	ClassKey   windows.Handle
	HotKey     uint32
	Icon       windows.Handle
	Process    windows.Handle
}

func runElevatedWindows(executable string, args []string) (CommandResult, error) {
	failure := CommandResult{ExitCode: -1}
	if !filepath.IsAbs(executable) || !strings.EqualFold(filepath.Ext(executable), ".exe") {
		return failure, hostOperationNotStarted(fmt.Errorf("elevated host operation requires an absolute executable path"))
	}
	physical, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return failure, hostOperationNotStarted(err)
	}
	info, err := os.Lstat(physical)
	if err != nil || !info.Mode().IsRegular() {
		return failure, hostOperationNotStarted(fmt.Errorf("elevated executable is not a physical regular file"))
	}
	file, err := windows.UTF16PtrFromString(physical)
	if err != nil {
		return failure, hostOperationNotStarted(err)
	}
	quoted := make([]string, len(args))
	for i, arg := range args {
		if strings.ContainsRune(arg, '\x00') {
			return failure, hostOperationNotStarted(fmt.Errorf("elevated argument contains NUL"))
		}
		quoted[i] = syscall.EscapeArg(arg)
	}
	parameters, err := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	if err != nil {
		return failure, hostOperationNotStarted(err)
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	directory, err := windows.UTF16PtrFromString(filepath.Dir(physical))
	if err != nil {
		return failure, hostOperationNotStarted(err)
	}
	request := shellExecuteInfo{Mask: 0x40 | 0x100 | 0x400, Verb: verb, File: file, Parameters: parameters, Directory: directory, Show: 1}
	request.Size = uint32(unsafe.Sizeof(request))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err != nil && err != syscall.Errno(1) {
		return failure, hostOperationNotStarted(fmt.Errorf("initialize host elevation: %w", err))
	}
	defer windows.CoUninitialize()
	result, _, callErr := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&request)))
	runtime.KeepAlive(request)
	if result == 0 {
		return failure, fmt.Errorf("host elevation cancelled or failed: %w", callErr)
	}
	if request.Process == 0 {
		return failure, fmt.Errorf("elevated host operation returned no process handle")
	}
	defer windows.CloseHandle(request.Process)
	// Do not abandon a running installer and release the originating user's install lock.
	if _, err := windows.WaitForSingleObject(request.Process, windows.INFINITE); err != nil {
		return failure, err
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(request.Process, &exitCode); err != nil {
		return failure, err
	}
	return CommandResult{ExitCode: int(exitCode)}, nil
}

func dockerWindowsHostSupported() error {
	version := windows.RtlGetVersion()
	if version.ProductType != 1 || version.MajorVersion < 10 || version.BuildNumber < 22631 {
		return fmt.Errorf("Docker Desktop requires a supported Windows 11 workstation; Windows Server is unsupported")
	}
	return nil
}

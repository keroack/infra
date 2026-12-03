//go:build windows

package sccache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func (l Launcher) plan(_ bool) (Layout, error) {
	layout, err := l.Context.Plan()
	if err != nil {
		return Layout{}, err
	}
	if l.Context.Realm != NativeWindows || l.Timeout <= 0 {
		return Layout{}, fmt.Errorf("sccache requires the native Windows realm and positive lifecycle timeout")
	}
	return layout, nil
}

func startInherited(command *exec.Cmd, lease *os.File) error {
	handle := windows.Handle(lease.Fd())
	if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		return err
	}
	// Go builds an explicit PROC_THREAD_ATTRIBUTE_HANDLE_LIST: only this lease and
	// the command's standard streams cross the process boundary.
	command.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(handle)}}
	err := command.Start()
	if err != nil {
		_ = windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0)
		return err
	}
	// The child now owns the restriction. Do not retain a launcher-owned lease.
	_ = lease.Close()
	return nil
}

func commandStatus(err error) (int, error) {
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return exited.ExitCode(), nil
	}
	return 0, err
}

func runClient(ctx context.Context, path string, in Invocation, s *session) (int, error) {
	command := exec.CommandContext(ctx, path, in.Args...)
	command.Env = s.env
	command.Stdin, command.Stdout, command.Stderr = in.Stdin, in.Stdout, in.Stderr
	if err := startInherited(command, s.use); err != nil {
		return 0, err
	}
	return commandStatus(command.Wait())
}

// ExecServer supports the dedicated helper contract when explicitly invoked with
// an already-held sharing lease on stdin. Normal Windows starts spawn directly.
func ExecServer(path string) error {
	if !validPath(path) || os.Getenv("SCCACHE_START_SERVER") != "1" || os.Getenv("SCCACHE_NO_DAEMON") != "1" || os.Getenv("SCCACHE_IDLE_TIMEOUT") != "0" {
		return fmt.Errorf("invalid sccache server helper invocation")
	}
	for _, key := range []string{"SCCACHE_STARTUP_NOTIFY", "SCCACHE_ERROR_LOG", "SCCACHE_CLIENT_SIDE", "KEROACK_SCCACHE_ACTIVE"} {
		if _, ok := os.LookupEnv(key); ok {
			return fmt.Errorf("guarded environment in authorized sccache helper")
		}
	}
	info, err := os.Stdin.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("sccache helper requires inherited lifetime file")
	}

	config := os.Getenv("SCCACHE_CONF")
	if !validPath(config) {
		return fmt.Errorf("sccache helper requires managed configuration")
	}
	lifetime := filepath.Join(filepath.Dir(config), "lifetime")
	expected, err := fileIdentity(lifetime, 0)
	if err != nil {
		return err
	}
	inherited, err := handleIdentity(os.Stdin)
	if err != nil || inherited != expected {
		return fmt.Errorf("sccache helper lifetime identity mismatch")
	}
	probe, err := openAuthority(lifetime, false, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if probe != nil {
		_ = probe.Close()
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return fmt.Errorf("sccache helper requires an inherited exclusive sharing lease")
	}
	command := exec.Command(path)
	command.Env = os.Environ()
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := startInherited(command, os.Stdin); err != nil {
		return err
	}
	code, err := commandStatus(command.Wait())
	if err != nil {
		return err
	}
	os.Exit(code)
	return nil
}

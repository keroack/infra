//go:build linux || darwin

package sccache

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

func (l Launcher) plan(guest bool) (Layout, error) {
	layout, err := l.Context.Plan()
	if err != nil {
		return Layout{}, err
	}
	hosts := map[Realm]string{NativeLinux: "linux", DesktopLinux: "linux", NativeMacOS: "darwin"}
	if hosts[l.Context.Realm] != runtime.GOOS || l.Timeout <= 0 {
		return Layout{}, fmt.Errorf("sccache requires a matching POSIX realm and positive lifecycle timeout")
	}
	if !guest && (!validPath(l.Helper.Path) || (l.Helper.Path == l.Context.Executable.Path && len(l.Helper.Args) == 0)) {
		return Layout{}, fmt.Errorf("sccache requires a dedicated server helper")
	}
	return layout, nil
}

func liveEvidence(ctx context.Context, l Layout) (Evidence, error) {
	var e Evidence
	id, held, err := leaseEvidence(filepath.Join(l.VersionState, "lifetime"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return e, err
	}
	e.LeaseIdentity = id
	e.LifetimeLeaseHeld = held
	id, err = fileIdentity(l.Socket, os.ModeSocket)
	if errors.Is(err, os.ErrNotExist) {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	e.EndpointIdentity = id
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", l.Socket)
	if err == nil {
		_ = connection.Close()
		e.Connected = true
	}
	return e, nil
}

func runClient(ctx context.Context, path string, in Invocation, s *session) (int, error) {
	command := exec.CommandContext(ctx, path, in.Args...)
	command.Env = s.env
	command.Stdin = in.Stdin
	command.Stdout = in.Stdout
	command.Stderr = in.Stderr
	// flock follows this open description into the client even if its launcher dies.
	command.ExtraFiles = []*os.File{s.use}
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return 128 + int(status.Signal()), nil
			}
			return exit.ExitCode(), nil
		}
		return 0, err
	}
	return 0, nil
}

func endpointLayout(l Layout) (Layout, error) { return l, nil }

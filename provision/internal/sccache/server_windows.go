//go:build windows

package sccache

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
)

func serverLayout(ctx context.Context, l Layout) (Layout, error) {
	root, err := endpointAuthority()
	if err != nil {
		return l, err
	}
	l, _, err = reserveEndpoint(ctx, l, root)
	if err != nil {
		return l, err
	}
	// This is a conflict check, not readiness. A bind race after Close is caught by
	// foreground-process exit and TCP owner verification before publication.
	listener, err := net.Listen("tcp4", endpointAddress(l))
	if err != nil {
		return l, fmt.Errorf("reserved sccache loopback endpoint is occupied: %w", err)
	}
	return l, listener.Close()
}

func serverLease(ctx context.Context, l Layout) (*os.File, error) {
	return lockFile(ctx, filepath.Join(l.VersionState, "lifetime"), false, true)
}

func (l Launcher) startServer(c Context, lease, log *os.File, env []string) (*exec.Cmd, error) {
	// --start-server uses a non-inheriting CreateProcess hop on Windows. Invoke
	// InternalStartServer in the actual process using the managed environment.
	command := exec.Command(c.Executable.Path)
	command.Env = env
	command.Stdout, command.Stderr = log, log
	return command, startInherited(command, lease)
}

func recordServer(l Layout, command *exec.Cmd) error {
	var r endpointRecord
	if err := readRecord(filepath.Join(l.VersionState, "endpoint.json"), &r); err != nil {
		return err
	}
	r.PID = uint32(command.Process.Pid)
	created, image, err := processStamp(r.PID)
	if err != nil {
		return err
	}
	expected, err := fileIdentity(command.Path, 0)
	if err != nil {
		return err
	}
	if image != expected {
		return fmt.Errorf("foreground sccache process image does not match verified executable")
	}
	r.Created, r.Image = created, image
	return atomicRecord(filepath.Join(l.VersionState, "endpoint.json"), r)
}

func serverEndpoint(l Layout) Endpoint { return Endpoint{Network: "tcp", Address: endpointAddress(l)} }

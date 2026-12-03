//go:build linux || darwin

package sccache

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/keroack/infra/provision/internal/posixlock"
	"golang.org/x/sys/unix"
)

// ExecServer is a single-purpose helper entrypoint for a fresh process whose only copy
// of the lifetime file is fd 0. Callers must exit on error. It never returns on success.
// Native gap: Go's subprocess hooks cannot acquire a child-owned POSIX record lock before exec.
func ExecServer(path string) error {
	if !validPath(path) || os.Stdin.Fd() != 0 || os.Getenv("SCCACHE_START_SERVER") != "1" || os.Getenv("SCCACHE_NO_DAEMON") != "1" || os.Getenv("SCCACHE_IDLE_TIMEOUT") != "0" {
		return fmt.Errorf("invalid sccache server helper invocation")
	}
	for _, key := range []string{"SCCACHE_STARTUP_NOTIFY", "SCCACHE_ERROR_LOG", "SCCACHE_CLIENT_SIDE", "KEROACK_SCCACHE_ACTIVE"} {
		if _, ok := os.LookupEnv(key); ok {
			return fmt.Errorf("guarded environment in authorized sccache helper")
		}
	}
	info, err := os.Stdin.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("sccache helper requires lifetime file on fd 0")
	}
	if err := posixlock.Exclusive(os.Stdin); err != nil {
		return fmt.Errorf("sccache server lifetime exclusion: %w", err)
	}
	// Never reopen, duplicate or close this inode after taking its process-owned lock.
	flags, err := unix.FcntlInt(0, unix.F_GETFD, 0)
	if err != nil {
		return err
	}
	if _, err := unix.FcntlInt(0, unix.F_SETFD, flags & ^unix.FD_CLOEXEC); err != nil {
		return err
	}
	return unix.Exec(path, []string{path}, os.Environ())
}

func serverLayout(_ context.Context, l Layout) (Layout, error) { return l, nil }
func serverLease(_ context.Context, l Layout) (*os.File, error) {
	return regular(filepath.Join(l.VersionState, "lifetime"), false)
}
func recordServer(_ Layout, _ *exec.Cmd) error { return nil }
func serverEndpoint(l Layout) Endpoint         { return Endpoint{Network: "unix", Address: l.Socket} }
func (l Launcher) startServer(c Context, lease, log *os.File, env []string) (*exec.Cmd, error) {
	command := exec.Command(l.Helper.Path, append(append([]string{}, l.Helper.Args...), c.Executable.Path)...)
	command.Env = env
	command.Stdin = lease
	command.Stdout, command.Stderr = log, log
	command.SysProcAttr = &unix.SysProcAttr{Setsid: true}
	return command, command.Start()
}

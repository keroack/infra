//go:build unix

package cli

import (
	"os/exec"
	"syscall"
)

// laneProcesses starts each of a lane's processes as a process group of its own, which its
// cancellation ends whole.
type laneProcesses struct{}

func newLaneProcesses() (*laneProcesses, error) { return &laneProcesses{}, nil }

func (*laneProcesses) start(child *exec.Cmd) error {
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.Cancel = func() error { return syscall.Kill(-child.Process.Pid, syscall.SIGKILL) }
	return child.Start()
}

func (*laneProcesses) end() {}

package strategy

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

var errHostOperationNotStarted = errors.New("host operation did not start")

func hostOperationNotStarted(err error) error {
	return fmt.Errorf("%w: %w", errHostOperationNotStarted, err)
}

func windowsHostOperationSettled(err error) bool {
	const errorCancelled syscall.Errno = 1223
	return err == nil || errors.Is(err, errHostOperationNotStarted) || errors.Is(err, errorCancelled)
}

func authorizeSudo(executable string) error {
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("interactive authorization requires a terminal")
	}
	command := exec.Command(executable, "-v")
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

func (p *Production) runWindowsHostOperation(executable string, args []string) (CommandResult, error) {
	if err := p.checkPrivilege("administrator"); err != nil {
		return CommandResult{ExitCode: -1}, hostOperationNotStarted(err)
	}
	if p.isAdministrator() {
		return p.Run(executable, args, nil)
	}
	if p.RunElevated != nil {
		return p.RunElevated(executable, args, nil)
	}
	return runElevatedWindows(executable, args)
}

func (p *Production) isAdministrator() bool {
	if p.IsAdministrator != nil {
		return p.IsAdministrator()
	}
	return requireAdministrator() == nil
}

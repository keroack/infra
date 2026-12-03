//go:build linux || darwin

package strategy

import "fmt"

func runElevatedWindows(_ string, _ []string) (CommandResult, error) {
	return CommandResult{ExitCode: -1}, fmt.Errorf("Windows host elevation requires native Windows")
}

func dockerWindowsHostSupported() error { return nil }

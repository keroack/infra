//go:build linux || darwin

package sccache

import (
	"fmt"
	"os"
	"syscall"
)

// ExecutableFileIdentity returns the protocol identity of a held, unaliased
// regular executable file. It does not verify bytes, access or the current path.
func ExecutableFileIdentity(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", fmt.Errorf("sccache requires an unaliased regular executable")
	}
	return identity(info), nil
}

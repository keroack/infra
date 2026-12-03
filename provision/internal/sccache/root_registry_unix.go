//go:build linux || darwin

package sccache

import "os"

func rootRegistryLockIdentity(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	return identity(info), nil
}

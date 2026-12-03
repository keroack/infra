package sccache

import "os"

func rootRegistryLockIdentity(file *os.File) (string, error) {
	return handleIdentity(file)
}

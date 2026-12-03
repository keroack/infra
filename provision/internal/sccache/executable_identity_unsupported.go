//go:build !linux && !darwin && !windows

package sccache

import "os"

func ExecutableFileIdentity(*os.File) (string, error) {
	return "", errUnqualified
}

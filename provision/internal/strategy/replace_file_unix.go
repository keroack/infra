//go:build unix

package strategy

import "os"

func replaceFile(source, destination string) error {
	return os.Rename(source, destination)
}

//go:build !unix

package posixlock

import (
	"fmt"
	"os"
)

func Exclusive(file *os.File) error {
	return fmt.Errorf("fcntl locks require a POSIX host")
}

func Unlock(file *os.File) error {
	return fmt.Errorf("fcntl locks require a POSIX host")
}

package posixlock

import "fmt"

type Kind string

const (
	Fcntl Kind = "fcntl"
)

func Describe(kind Kind) (string, error) {
	if kind != Fcntl {
		return "", fmt.Errorf("unsupported posix lock: %s", kind)
	}
	return "POSIX fcntl advisory lock", nil
}

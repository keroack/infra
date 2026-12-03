//go:build !windows

package strategy

import "fmt"

func executableFileVersion(string) (string, error) {
	return "", fmt.Errorf("Windows executable version resources require Windows")
}

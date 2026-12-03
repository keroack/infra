//go:build linux || darwin

package strategy

import "os"

func runningAsRoot() bool { return os.Geteuid() == 0 }

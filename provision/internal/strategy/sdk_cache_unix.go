//go:build !windows

package strategy

import "os"

func cacheReparsePoint(os.FileInfo) bool { return false }

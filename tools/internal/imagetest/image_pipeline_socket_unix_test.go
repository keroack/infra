//go:build unix

package imagetest_test

import (
	"net"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func imgPipeCreateUnixSocket(t testing.TB, path string) {
	t.Helper()
	if err := unix.Mknod(path, unix.S_IFSOCK|0o600, 0); err == nil {
		return
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("create unix socket %s: %v", path, err)
	}
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close unix socket %s: %v", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod unix socket %s: %v", path, err)
	}
}

//go:build !unix

package imagetest_test

import "testing"

func imgPipeCreateUnixSocket(t testing.TB, _ string) {
	t.Helper()
	t.Skip("Unix socket fixtures require POSIX")
}

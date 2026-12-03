//go:build unix

package posixlock

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExclusiveFcntlLockAndUnlock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if err := Exclusive(file); err != nil {
		t.Fatalf("exclusive: %v", err)
	}
	if err := Unlock(file); err != nil {
		t.Fatalf("unlock: %v", err)
	}
}

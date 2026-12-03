//go:build linux || darwin

package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestHeavyExecutableIdentityUsesSccacheNativeProtocol(t *testing.T) {
	p, pkg, artifact, root := descriptorFixture(t, "sccache", false)
	got, err := requireSccacheDescriber(t, p).DescribeSccacheExecutable(pkg, descriptorPlatform(), nil)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, *artifact.InstalledExecutable))
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if want := fmt.Sprintf("%d:%d", stat.Dev, stat.Ino); got.FileID != want {
		t.Fatalf("FileID = %q, native protocol = %q", got.FileID, want)
	}
}

func TestHeavyExecutableIdentityRejectsSpecialFiles(t *testing.T) {
	p, pkg, artifact, root := descriptorFixture(t, "sccache", false)
	describer := requireSccacheDescriber(t, p)
	path := filepath.Join(root, *artifact.InstalledExecutable)
	mustRemove(t, path)
	if err := unix.Mkfifo(path, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := describer.DescribeSccacheExecutable(pkg, descriptorPlatform(), nil)
	if err == nil || got.Path != "" || got.SHA256 != "" || got.FileID != "" {
		t.Fatalf("FIFO exposed usable descriptor: %+v, %v", got, err)
	}
}

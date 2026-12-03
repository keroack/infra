//go:build windows

package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestHeavyExecutableIdentityUsesSccacheNativeProtocol(t *testing.T) {
	p, pkg, artifact, root := descriptorFixture(t, "sccache", false)
	got, err := requireSccacheDescriber(t, p).DescribeSccacheExecutable(pkg, descriptorPlatform(), nil)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(root, *artifact.InstalledExecutable))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow); got.FileID != want {
		t.Fatalf("FileID = %q, native protocol = %q", got.FileID, want)
	}
}

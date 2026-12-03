//go:build windows

package win32

import (
	"path/filepath"
	"testing"
)

func TestLocalAppDataKnownFolderIsAbsolute(t *testing.T) {
	t.Parallel()
	path, err := LocalAppData()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("not absolute: %s", path)
	}
}

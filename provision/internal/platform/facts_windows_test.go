//go:build windows

package platform

import (
	"path/filepath"
	"testing"

	"github.com/keroack/infra/provision/internal/win32"
)

// These assertions read the real Known Folders without writing into them; they
// qualify only on Windows hosts, which the Linux lanes never imply.
func TestFactsFromEnvironmentCollectsKnownFolders(t *testing.T) {
	t.Setenv("HOME", filepath.Join(t.TempDir(), "ambient home"))
	profile, err := win32.Profile()
	if err != nil {
		t.Fatal(err)
	}
	facts := FactsFromEnvironment()
	if facts.Home != profile {
		t.Fatalf("home %q did not use Profile Known Folder %q", facts.Home, profile)
	}
	for name, folder := range map[string]string{
		"Profile":      facts.Home,
		"LocalAppData": facts.LocalAppData,
		"ProgramData":  facts.ProgramData,
	} {
		if folder == "" || !filepath.IsAbs(folder) {
			t.Fatalf("%s Known Folder was not collected: %q", name, folder)
		}
	}
	if facts.Documents != "" && !filepath.IsAbs(facts.Documents) {
		t.Fatalf("Documents Known Folder is not absolute: %q", facts.Documents)
	}
}

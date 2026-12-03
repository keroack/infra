// Windows-host layout qualification: this file builds only on Windows, where
// the native facts come from the real Known Folders. Linux lanes cross-compile
// it without running it, so it implies no native Windows qualification there.

package strategy

import (
	"path/filepath"
	"testing"
)

func TestWindowsHostLayoutResolvesFromKnownFolders(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	facts := FactsFromEnvironment()
	if facts.Home == "" || !filepath.IsAbs(facts.Home) {
		t.Fatalf("profile Known Folder was not collected: %#v", facts)
	}
	if facts.LocalAppData == "" || !filepath.IsAbs(facts.LocalAppData) {
		t.Fatalf("LocalAppData Known Folder was not collected: %#v", facts)
	}
	for _, platformID := range []string{"windows-x64", "windows-arm64"} {
		layout, err := ResolveLayout(platformID, facts)
		if err != nil {
			t.Fatal(err)
		}
		if layout.Packages != filepath.Join(facts.LocalAppData, "Keroack", "Packages") {
			t.Fatalf("%s packages root: %q", platformID, layout.Packages)
		}
		wantProfiles := 1
		if facts.Documents != "" {
			wantProfiles = 3
		}
		if len(layout.Profiles) != wantProfiles {
			t.Fatalf("%s profiles: %#v", platformID, layout.Profiles)
		}
	}
}

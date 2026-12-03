package cli

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/platform"
)

func TestHeavyConfigFactsKeepTheNativeHostForForeignTargets(t *testing.T) {
	home := configHome(t)
	t.Chdir(home)
	for _, name := range []string{"LOCALAPPDATA", "APPDATA", "PROGRAMDATA"} {
		t.Setenv(name, filepath.Join(home, "foreign", name))
	}
	native := platform.FactsFromEnvironment()
	for _, target := range []string{"linux-s390x", "windows-x64", "macos-arm64"} {
		facts := ConfigFacts(target, "", filepath.Join(home, "checkout"))
		if facts.Platform != target || facts.Home != native.Home || facts.LocalAppData != native.LocalAppData || facts.ProgramData != native.ProgramData || facts.XDGConfigHome != native.XDGConfigHome || facts.XDGCacheHome != native.XDGCacheHome {
			t.Fatalf("target %s changed native facts: %+v; native %+v", target, facts, native)
		}
		if err := config.AdmitCachePaths([]string{filepath.Join(home, "cache")}, facts.Checkouts...); err != nil {
			t.Fatalf("target %s rejected an external host cache: %v", target, err)
		}
		if err := config.AdmitCachePaths([]string{filepath.Join(home, "checkout", "cache")}, facts.Checkouts...); err == nil {
			t.Fatalf("target %s lost the explicit host checkout", target)
		}
	}
	if runtime.GOOS != "windows" {
		if _, err := CacheLocations("windows-x64"); err == nil {
			t.Fatal("foreign target manufactured Known Folders")
		}
	}
}

package platform

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResolveLayoutRejectsUnknownPlatforms(t *testing.T) {
	t.Parallel()
	for _, platformID := range []string{"", "linux", "linux-", "linux-s390x", "linux-x64-extra", "darwin-arm64", "freebsd-x64", "LINUX-X64", "macos-arm64e", "windows-386"} {
		layout, err := ResolveLayout(platformID, PathFacts{Home: t.TempDir()})
		if !reflect.DeepEqual(layout, Layout{}) || err == nil || err.Error() != "unknown platform: "+platformID {
			t.Fatalf("ResolveLayout(%q) = %#v, %v; want the only six catalog platform IDs accepted", platformID, layout, err)
		}
	}
}

func TestResolveLayoutTreatsArchitecturesAlike(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	base := filepath.Join(t.TempDir(), "facts with spaces")
	facts := PathFacts{
		Home:          filepath.Join(base, "home"),
		XDGDataHome:   filepath.Join(base, "data"),
		XDGStateHome:  filepath.Join(base, "state"),
		XDGCacheHome:  filepath.Join(base, "cache"),
		XDGConfigHome: filepath.Join(base, "config"),
		AppData:       filepath.Join(base, "roaming"),
		LocalAppData:  filepath.Join(base, "local"),
		Documents:     filepath.Join(base, "documents"),
		Shells:        []string{"bash", "zsh"},
	}
	for _, osName := range []string{"linux", "macos", "windows"} {
		x64, err := ResolveLayout(osName+"-x64", facts)
		if err != nil {
			t.Fatal(err)
		}
		arm64, err := ResolveLayout(osName+"-arm64", facts)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(x64, arm64) {
			t.Fatalf("%s layouts differ by architecture: %#v vs %#v", osName, x64, arm64)
		}
	}
}

func TestResolveLayoutAppliesDownloadCacheOverride(t *testing.T) {
	home := t.TempDir()
	facts := PathFacts{Home: home, LocalAppData: filepath.Join(home, "local")}
	for _, test := range []struct{ override, want string }{
		{filepath.Join(home, "shared cache"), filepath.Join(home, "shared cache")},
		{filepath.Join(home, "cleaned") + string(filepath.Separator), filepath.Join(home, "cleaned")},
	} {
		t.Setenv("KEROACK_DOWNLOAD_CACHE", test.override)
		for _, platformID := range []string{"linux-x64", "macos-arm64", "windows-x64"} {
			layout, err := ResolveLayout(platformID, facts)
			if err != nil || layout.Cache != test.want {
				t.Fatalf("%s override %q: cache %q, %v; want %q", platformID, test.override, layout.Cache, err, test.want)
			}
		}
	}
	for _, override := range []string{"relative", filepath.Join(home, "line\nbreak"), filepath.Join(home, "carriage\rreturn")} {
		t.Setenv("KEROACK_DOWNLOAD_CACHE", override)
		for _, platformID := range []string{"linux-x64", "macos-arm64", "windows-x64"} {
			if _, err := ResolveLayout(platformID, facts); err == nil {
				t.Fatalf("%s accepted invalid cache override %q", platformID, override)
			}
		}
	}
}

// The engine downloads where the cache placement config apply wrote beneath its state keeps the
// downloads, as the bootstrap does; KEROACK_DOWNLOAD_CACHE still names another folder for a run.
func TestResolveLayoutDownloadsWhereTheCachePlacementKeepsThem(t *testing.T) {
	home := t.TempDir()
	facts := PathFacts{Home: home, LocalAppData: filepath.Join(home, "local")}
	for platformID, placement := range map[string]string{
		"linux-x64":   filepath.Join(home, ".local", "state", "keroack", "infra", "cache-placement.env"),
		"macos-arm64": filepath.Join(home, "Library", "Application Support", "xyz.keroack.infra", "cache-placement.env"),
		"windows-x64": filepath.Join(home, "local", "Keroack", "State", "cache-placement.env"),
	} {
		t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
		placed := filepath.Join(home, platformID, "placed downloads")
		if err := os.MkdirAll(filepath.Dir(placement), 0o755); err != nil {
			t.Fatal(err)
		}
		text := "# comment\nKEROACK_CACHE_ROOT=" + home + "\nKEROACK_CACHE_DOWNLOADS_PATH=" + placed + "\nKEROACK_ENGINE_CACHE=" + home + "/engine\n"
		if err := os.WriteFile(placement, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		layout, err := ResolveLayout(platformID, facts)
		if err != nil || layout.Placement != placement || layout.Cache != placed {
			t.Errorf("%s reads %q and downloads into %q (%v), want %q and %q", platformID, layout.Placement, layout.Cache, err, placement, placed)
		}
		named := filepath.Join(home, "named")
		t.Setenv("KEROACK_DOWNLOAD_CACHE", named)
		if layout, err := ResolveLayout(platformID, facts); err != nil || layout.Cache != named {
			t.Errorf("%s downloads into %q (%v) when KEROACK_DOWNLOAD_CACHE names %q", platformID, layout.Cache, err, named)
		}
	}
}

// Every platform keeps its downloads in the cache root's infra, so no other cache family's
// folder lies inside the download cache.
func TestResolveLayoutKeepsDownloadsInTheCacheRootsInfra(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	home := t.TempDir()
	facts := PathFacts{Home: home, LocalAppData: filepath.Join(home, "local")}
	for platformID, root := range map[string]string{
		"linux-x64":   filepath.Join(home, ".cache", "keroack"),
		"macos-arm64": filepath.Join(home, "Library", "Caches", "xyz.keroack.infra"),
		"windows-x64": filepath.Join(home, "local", "Keroack", "Cache"),
	} {
		layout, err := ResolveLayout(platformID, facts)
		if want := filepath.Join(root, "infra"); err != nil || layout.Cache != want {
			t.Errorf("%s keeps its downloads in %q (%v), want %q", platformID, layout.Cache, err, want)
		}
	}
}

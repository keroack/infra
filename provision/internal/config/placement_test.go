package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The bootstrap reads the cache placement before any engine can read the configuration: the
// root, each family's folder and the engines', one KEY=VALUE line each under the variable that
// sets it, written again only when the placement changes.
func TestApplyPlacementWritesTheRootEachFamilysFolderAndTheEngines(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache with spaces")
	state := t.TempDir()
	facts := Facts{Platform: "linux-x64", Home: t.TempDir(), XDGConfigHome: t.TempDir(), Checkouts: []string{}, Getenv: func(string) string { return "" }}
	cfg, err := Load(facts, []string{"cache.root=" + root, "cache.go-mod.path=" + root + "/modules"})
	if err != nil {
		t.Fatal(err)
	}
	locations := Locations{CargoHome: state + "/cargo", Placement: state + "/cache-placement.env"}
	path, err := cfg.ApplyPlacement(locations)
	if err != nil || path != locations.Placement {
		t.Fatalf("wrote %q: %v", path, err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "placement/configured.env", string(written), map[string]string{"$ROOT": root, "$STATE": state})
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := cfg.ApplyPlacement(locations); err != nil || again != "" {
		t.Fatalf("an unchanged placement was written again: %q %v", again, err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("an unchanged placement was replaced: %v", err)
	}
}

// A folder whose name holds a line break would end its line early and place the rest as
// another key, so the placement refuses it and writes nothing.
func TestApplyPlacementRefusesAFolderOneLineCannotHold(t *testing.T) {
	state := t.TempDir()
	facts := Facts{Platform: "linux-x64", Home: t.TempDir(), XDGConfigHome: t.TempDir(), Checkouts: []string{}, Getenv: func(string) string { return "" }}
	cfg, err := Load(facts, []string{"cache.root=" + filepath.Join(t.TempDir(), "line\nKEROACK_ENGINE_CACHE=/elsewhere")})
	if err != nil {
		t.Fatal(err)
	}
	placement := filepath.Join(state, "cache-placement.env")
	if path, err := cfg.ApplyPlacement(Locations{Placement: placement}); err == nil {
		t.Fatalf("placed a folder across two lines in %q", path)
	}
	if _, err := os.Lstat(placement); !os.IsNotExist(err) {
		t.Fatalf("the refused placement was written: %v", err)
	}
}

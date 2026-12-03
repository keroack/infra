package sccache_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/sccache"
)

// Native sccache plans its coordination beside its cache on each platform's default layout:
// no other family's folder, the download cache included, holds it.
func TestDefaultPlacementAdmitsNativeCoordination(t *testing.T) {
	for _, test := range []struct {
		facts config.Facts
		realm sccache.Realm
	}{
		{config.Facts{Platform: "linux-x64", Home: "/home/u", XDGConfigHome: "/home/u/.config", Checkouts: []string{}}, sccache.NativeLinux},
		{config.Facts{Platform: "macos-arm64", Home: "/Users/u"}, sccache.NativeMacOS},
		{config.Facts{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`}, sccache.NativeWindows},
	} {
		cfg, err := config.Load(test.facts, nil)
		if err != nil {
			t.Fatal(err)
		}
		env, err := cfg.Env("host", config.Locations{}, config.Runtime{})
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(env.Root) {
			continue
		}
		context := sccache.Context{Version: "0.19.0", Realm: test.realm, Roots: []string{env.Root},
			Executable: sccache.ExecutableIdentity{Path: filepath.Join(env.Root, "sccache-raw"), SHA256: strings.Repeat("a", 64), FileID: "file"}}
		for _, family := range env.Families {
			context.CollectionTargets = append(context.CollectionTargets, family.Path)
			if family.Name == "sccache" {
				context.PhysicalCache = family.Path
			}
		}
		if _, err := context.Plan(); err != nil {
			t.Errorf("%s: %v", test.facts.Platform, err)
		}
	}
}

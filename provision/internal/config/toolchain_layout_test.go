package config

import "testing"

func TestContainerToolchainLayoutMountTranslation(t *testing.T) {
	for _, facts := range []Facts{
		{Platform: "linux-x64", Home: "/home/u"},
		{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`},
	} {
		t.Run(facts.Platform, func(t *testing.T) {
			family := join(facts.Platform, facts.Home, "configured-toolchains")
			cfg, err := Load(facts, []string{"cache.toolchains.path=" + family})
			if err != nil {
				t.Fatal(err)
			}
			for _, root := range []string{"", "/var/cache/keroack"} {
				env, err := cfg.Env("container", Locations{}, Runtime{Runner: "runner", Catalog: "catalog", Root: root})
				if err != nil {
					t.Fatal(err)
				}
				source := join(facts.Platform, family, "runner", "catalog")
				target := source
				if root != "" {
					target = root + "/toolchains"
				}
				found := false
				for _, mount := range env.Mounts {
					if mount.Source == source {
						found = true
						if mount.Target != target {
							t.Errorf("mount = %+v; want target %s", mount, target)
						}
					}
				}
				if !found {
					t.Fatalf("catalog mount missing: %+v", env.Mounts)
				}
				for name, leaf := range map[string]string{"XDG_DATA_HOME": "data-versioned", "XDG_STATE_HOME": "state"} {
					want := join(facts.Platform, source, leaf)
					if root != "" {
						want = target + "/" + leaf
					}
					if got := env.Variables[name]; got != want {
						t.Errorf("%s = %s; want %s", name, got, want)
					}
				}
			}
		})
	}
}

package catalog

import "testing"

func TestCatalogRejectsNonportableManagedVersionsAndAmbiguousOwners(t *testing.T) {
	for name, mutate := range map[string]func(*Catalog){
		"pin": func(c *Catalog) { p := c.Packages["jq"]; v := "1:ads"; p.Pin = &v; c.Packages[p.ID] = p },
		"baseline": func(c *Catalog) {
			p := c.Packages["jq"]
			p.Pin = nil
			p.VersionPolicy = "observational"
			p.Upstream = nil
			p.Baselines = map[string]string{"linux-x64": "CON"}
			c.Packages[p.ID] = p
		},
		"companion owner": func(c *Catalog) {
			p := c.Packages["jq"]
			p.CompanionRoots = map[string][]string{"linux-x64": {"rustup"}}
			c.Packages[p.ID] = p
		},
		"primary owner": func(c *Catalog) { p := c.Packages["jq"]; p.RootUnit = c.Packages["uv"].RootUnit; c.Packages[p.ID] = p },
	} {
		t.Run(name, func(t *testing.T) {
			cat, err := Load(repoCatalogPath(t))
			if err != nil {
				t.Fatal(err)
			}
			mutate(cat)
			if err := cat.validate(); err == nil {
				t.Fatal("unsafe root catalog accepted")
			}
		})
	}
}

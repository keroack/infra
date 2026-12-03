package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedCommandActivationPolicy(t *testing.T) {
	if !ValidActivation("managed-command") {
		t.Fatal("managed-command is not a recognized inactive activation")
	}
	cat := loadRepoCatalog(t)
	for _, id := range []string{"sccache", "act"} {
		t.Run(id, func(t *testing.T) {
			pkg := cat.Packages[id]
			for platformID, binding := range pkg.PlatformBindings {
				live := ActivationNone
				if id == "sccache" {
					live = ActivationRustcWrapper
				}
				if binding.EnvironmentActivation != live || !pkg.ValidRuntimePolicy(platformID) {
					t.Fatalf("live %s binding changed: %#v", platformID, binding)
				}
				binding.EnvironmentActivation = "managed-command"
				pkg.PlatformBindings[platformID] = binding
				if !pkg.ValidRuntimePolicy(platformID) {
					t.Fatalf("inactive %s binding rejected", platformID)
				}
			}
			for name, mutate := range map[string]func(*Package){
				"unknown package":   func(p *Package) { p.ID = "jq" },
				"native strategy":   func(p *Package) { p.Strategy = StrategyPackageManager },
				"direct executable": func(p *Package) { p.Strategy = StrategyDirectExecutable },
				"other probe": func(p *Package) {
					p.Probe.Kind = ProbeCommandVersion
					if id == "act" {
						p.Probe.Kind = ProbeFileIdentity
					}
				},
				"no root":    func(p *Package) { p.RootUnit = nil },
				"other root": func(p *Package) { root := "jq"; p.RootUnit = &root },
			} {
				t.Run(name, func(t *testing.T) {
					invalid := pkg
					mutate(&invalid)
					if invalid.ValidRuntimePolicy("linux-x64") {
						t.Fatal("unsupported managed-command policy accepted")
					}
				})
			}
		})
	}
	for _, activation := range []ActivationID{ActivationDirenvShellHooks, ActivationMacOSGNUToolchain, ActivationNodeDirect, ActivationNone, ActivationRustcWrapper, ActivationUVPythonInterpreter} {
		if !ValidActivation(activation) {
			t.Fatalf("live activation rejected: %s", activation)
		}
	}
	for _, activation := range []ActivationID{"", "magic", "uv-verified-python-interpreter"} {
		if ValidActivation(activation) {
			t.Fatalf("unsupported activation accepted: %s", activation)
		}
	}
}

func TestManagedCommandActivationLoadsWithoutChangingWireSchema(t *testing.T) {
	body, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"sccache", "act", "jq"} {
		t.Run(id, func(t *testing.T) {
			var document map[string]any
			if err := json.Unmarshal(body, &document); err != nil {
				t.Fatal(err)
			}
			for _, entry := range document["packages"].([]any) {
				pkg := entry.(map[string]any)
				if pkg["id"] != id {
					continue
				}
				for _, binding := range pkg["platform_bindings"].(map[string]any) {
					binding.(map[string]any)["environment_activation"] = "managed-command"
				}
			}
			encoded, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			cat, err := Load(path)
			if id == "jq" {
				if err == nil {
					t.Fatal("unsupported package loaded with managed-command activation")
				}
				return
			}
			if err != nil {
				t.Fatalf("inactive activation refused by loader: %v", err)
			}
			if cat.Schema != Schema {
				t.Fatalf("schema changed: %d", cat.Schema)
			}
			for platformID := range cat.Packages[id].PlatformBindings {
				if !cat.Packages[id].ValidRuntimePolicy(platformID) {
					t.Fatalf("loader/runtime policy disagreement: %s", platformID)
				}
			}
		})
	}
}

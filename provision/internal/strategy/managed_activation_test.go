package strategy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

const inactiveManagedDiagnostic = "managed-command activation is inactive"

// A bounded catalog with no downloads or real executables, shared by admission tests.
func inactiveManagedFixture(t *testing.T, id string) (*Production, catalog.Package) {
	t.Helper()
	probe := catalog.ProbeFileIdentity
	if id == "act" {
		probe = catalog.ProbeCommandVersion
	}
	pkg := validTestPackage(catalog.Package{
		ID: id, InstallUnit: id, Strategy: catalog.StrategyDirectArchive,
		Pin: ptr("1.2.3"), RootUnit: ptr(id), Artifacts: []string{id},
		Requirements: map[string]catalog.Requirement{"linux-x64": {Privilege: "none"}},
		Probe:        catalog.Probe{Kind: probe, Executable: id},
	}, "linux-x64")
	binding := pkg.PlatformBindings["linux-x64"]
	binding.EnvironmentActivation = "managed-command"
	pkg.PlatformBindings["linux-x64"] = binding
	cat := &catalog.Catalog{Digest: "fixture", Platforms: map[string]catalog.Platform{"linux-x64": {ID: "linux-x64", OS: "linux", Architecture: "x64"}}, Packages: map[string]catalog.Package{id: pkg},
		RootUnits: map[string]catalog.RootUnit{id: {ID: id, Override: true, Exception: "none"}},
		Artifacts: map[string]catalog.Artifact{id: {ID: id, Platform: "linux-x64", InstalledExecutable: ptr(id), SHA256: sha256Hex([]byte("test executable"))}}}
	p := newTestProduction(cat, testLayout(t))
	p.LookPath = func(name string) (string, error) {
		t.Errorf("unexpected PATH lookup: %s", name)
		return "", fmt.Errorf("forbidden")
	}
	p.Run = func(name string, _, _ []string) (CommandResult, error) {
		t.Errorf("unexpected runner: %s", name)
		return CommandResult{}, fmt.Errorf("forbidden")
	}
	p.RunElevated = p.Run
	p.RunInput = func(name string, args, env []string, _ io.Reader) (CommandResult, error) {
		return p.Run(name, args, env)
	}
	p.RunProbe = func(_ context.Context, name string, args []string) (CommandResult, error) {
		return p.Run(name, args, nil)
	}
	p.RunEnvironment = func(_ context.Context, name string, args, env []string) (CommandResult, error) {
		return p.Run(name, args, env)
	}
	p.HTTP = &http.Client{Transport: refusalTransport{t}}
	return p, pkg
}

type refusalTransport struct{ t *testing.T }

func (r refusalTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.t.Errorf("unexpected download: %s", request.URL)
	return nil, fmt.Errorf("forbidden")
}

func TestManagedCommandRuntimeAdmissionBeforeEffects(t *testing.T) {
	for _, id := range []string{"sccache", "act"} {
		for _, boundary := range []string{"Probe", "probePackage", "Install", "installPackage", "PublishEnv", "environmentFor"} {
			t.Run(id+"/"+boundary, func(t *testing.T) {
				p, pkg := inactiveManagedFixture(t, id)
				// An unowned root makes the public Probe's pre-admission filesystem path observable.
				root := mustEnvironmentRoot(t, p, pkg, "linux-x64", nil)
				if err := os.MkdirAll(root, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, id), []byte("preserve"), 0o755); err != nil {
					t.Fatal(err)
				}
				before := environmentTreeSnapshot(t, p.Layout.Home)
				detail := ""
				switch boundary {
				case "Probe", "probePackage":
					probe := p.Probe
					if boundary == "probePackage" {
						probe = p.probePackage
					}
					result := probe(pkg, "linux-x64", nil)
					if result.PackageID != id || result.State != engine.ProbeBlocked {
						t.Fatalf("probe did not refuse: %#v", result)
					}
					detail = result.Detail
				case "Install", "installPackage":
					install := p.Install
					if boundary == "installPackage" {
						install = p.installPackage
					}
					result := install(pkg, "linux-x64", nil, nil)
					if result.PackageID != id || !result.Blocked || result.Installed {
						t.Fatalf("install did not refuse: %#v", result)
					}
					detail = result.Detail
				case "PublishEnv":
					if err := p.PublishEnv(pkg, "linux-x64", nil); err != nil {
						detail = err.Error()
					}
				case "environmentFor":
					variables, paths, hook, err := p.environmentFor(pkg, "linux-x64", nil, root)
					if len(variables) != 0 || len(paths) != 0 || hook != (Hook{}) {
						t.Fatalf("raw activation fallback: %v %v %#v", variables, paths, hook)
					}
					if err != nil {
						detail = err.Error()
					}
				}
				if detail != inactiveManagedDiagnostic {
					t.Fatalf("admission diagnostic %q; want %q", detail, inactiveManagedDiagnostic)
				}
				if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
					t.Fatalf("refusal mutated owned fixture: before=%v after=%v", before, after)
				}
			})
		}
	}
}

func TestManagedCommandPassiveEnvironmentHasNoRawFallback(t *testing.T) {
	for _, id := range []string{"sccache", "act"} {
		t.Run(id, func(t *testing.T) {
			p, pkg := inactiveManagedFixture(t, id)
			prepareEnvironmentPackage(t, p, pkg, "linux-x64", nil)
			root := mustEnvironmentRoot(t, p, pkg, "linux-x64", nil)
			before := environmentTreeSnapshot(t, p.Layout.Home)
			got, err := p.Environment([]catalog.Package{pkg}, "linux-x64", nil)
			if err != nil || len(got.Paths) != 0 || len(got.Variables) != 0 || got.Error != "" {
				t.Fatalf("inactive passive activation: %#v, %v", got, err)
			}
			// Skip before package inspection, preserving passive unsupported-policy semantics.
			if len(got.WatchFiles) != 1 {
				t.Fatalf("inactive package was inspected: %#v", got)
			}
			if paths := p.environmentWatchPaths(pkg, "linux-x64", nil, root); len(paths) != 0 {
				t.Fatalf("raw executable watches escaped inactive activation: %v", paths)
			}
			if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
				t.Fatal("passive refusal mutated state")
			}

			binding := pkg.PlatformBindings["linux-x64"]
			binding.EnvironmentActivation = catalog.ActivationNone
			if id == "sccache" {
				binding.EnvironmentActivation = catalog.ActivationRustcWrapper
			}
			pkg.PlatformBindings["linux-x64"] = binding
			p.Catalog.Packages[id] = pkg
			prepareEnvironmentPackage(t, p, pkg, "linux-x64", nil)
			before = environmentTreeSnapshot(t, p.Layout.Home)
			got, err = p.Environment([]catalog.Package{pkg}, "linux-x64", nil)
			if err != nil || !reflect.DeepEqual(got.Paths, []string{root}) {
				t.Fatalf("live activation changed: %#v, %v", got, err)
			}
			if id == "sccache" && got.Variables["RUSTC_WRAPPER"] != filepath.Join(root, id) {
				t.Fatalf("live wrapper changed: %#v", got)
			}
			if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
				t.Fatal("live passive activation mutated state")
			}
		})
	}
}

func TestManagedCommandNativeProbeRefusesPATHFallback(t *testing.T) {
	for _, id := range []string{"sccache", "act", "cpp"} {
		t.Run(id, func(t *testing.T) {
			p, pkg := inactiveManagedFixture(t, id)
			binding := pkg.PlatformBindings["linux-x64"]
			binding.CommandProbes = []catalog.CommandProbe{{Executable: "bash", Invocation: "version-flag", Parser: "bash-version"}}
			pkg.PlatformBindings["linux-x64"] = binding
			ready, err := p.nativeCommandsReady(pkg, "linux-x64")
			if ready || err == nil || err.Error() != inactiveManagedDiagnostic {
				t.Fatalf("native fallback was not refused: ready=%t err=%v", ready, err)
			}
		})
	}
}

func TestManagedCommandEngineAdmissionBeforeSessionAndRoots(t *testing.T) {
	for _, id := range []string{"sccache", "act"} {
		t.Run(id+"/live-other-platform", func(t *testing.T) {
			p, pkg := inactiveManagedFixture(t, id)
			platformID := "windows-x64"
			p.Catalog.Platforms[platformID] = catalog.Platform{ID: platformID, OS: "windows", Architecture: "x64"}
			pkg.Platforms = append(pkg.Platforms, platformID)
			binding := pkg.PlatformBindings["linux-x64"]
			binding.EnvironmentActivation = catalog.ActivationNone
			if id == "sccache" {
				binding.EnvironmentActivation = catalog.ActivationRustcWrapper
			}
			pkg.PlatformBindings[platformID] = binding
			pkg.Requirements[platformID] = catalog.Requirement{Privilege: "none"}
			p.Catalog.Packages[id] = pkg
			// A separate inactive package must not poison a narrower live selection.
			unselected := validTestPackage(catalog.Package{ID: "unselected", Strategy: catalog.StrategyDirectArchive}, platformID)
			unselectedBinding := unselected.PlatformBindings[platformID]
			unselectedBinding.EnvironmentActivation = "managed-command"
			unselected.PlatformBindings[platformID] = unselectedBinding
			p.Catalog.Packages[unselected.ID] = unselected
			before := environmentTreeSnapshot(t, p.Layout.Home)
			e := engine.Engine{Catalog: p.Catalog, Platform: platformID, Runtime: p}
			request := engine.Request{Action: engine.ActionVerify, SelectionKind: engine.SelectionPackageID, Selection: id}
			summary, err := e.Execute(request)
			if err != nil || len(summary.Probed) != 1 || summary.Probed[0].State != engine.ProbeAbsent {
				t.Fatalf("inactive bindings outside the selection blocked live verification: %#v %v", summary, err)
			}
			request.Action = engine.ActionPlan
			plan, err := e.Plan(request)
			if err != nil || plan.Blocked || len(plan.Packages) != 1 || plan.Packages[0].State != engine.ProbeAbsent {
				t.Fatalf("inactive bindings outside the selection blocked live planning: %#v %v", plan, err)
			}
			if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
				t.Fatal("live verification/planning mutated state")
			}
		})
		for _, selection := range []string{"direct", "dependency", "capability", "all"} {
			for _, action := range []engine.Action{engine.ActionInstall, engine.ActionVerify, engine.ActionPlan} {
				t.Run(id+"/"+selection+"/"+string(action), func(t *testing.T) {
					p, pkg := inactiveManagedFixture(t, id)
					request := engine.Request{Action: action, SelectionKind: engine.SelectionPackageID, Selection: id}
					switch selection {
					case "dependency":
						consumer := validTestPackage(catalog.Package{ID: "consumer", Strategy: catalog.StrategyDirectArchive, Pin: ptr("1.2.3"), RootUnit: ptr("consumer"), Dependencies: []string{id}}, "linux-x64")
						p.Catalog.Packages[consumer.ID] = consumer
						p.Catalog.RootUnits[consumer.ID] = catalog.RootUnit{ID: consumer.ID, Override: true, Exception: "none"}
						request.Selection = consumer.ID
					case "capability":
						p.Catalog.Capabilities = map[string]catalog.Capability{id: {ID: id, Supplier: id}}
						request.SelectionKind, request.Selection, request.Capabilities = engine.SelectionCapabilities, "", []string{id}
					case "all":
						request.SelectionKind, request.Selection = engine.SelectionAll, "all"
					}
					before := environmentTreeSnapshot(t, p.Layout.Home)
					var diagnostics strings.Builder
					e := engine.Engine{Catalog: p.Catalog, Platform: "linux-x64", Runtime: p, Stderr: &diagnostics}
					var err error
					if action == engine.ActionPlan {
						_, err = e.Plan(request)
					} else {
						_, err = e.Execute(request)
					}
					if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
						t.Fatalf("inactive %s request created session/root state: before=%v after=%v; err=%v diagnostics=%s", pkg.ID, before, after, err, diagnostics.String())
					}
					if err == nil || !strings.Contains(err.Error(), inactiveManagedDiagnostic) {
						t.Fatalf("request did not fail admission: err=%v diagnostics=%s", err, diagnostics.String())
					}
					if p.installRoots != nil || p.pendingReplacement != nil {
						t.Fatal("rejected request prepared an installation")
					}
				})
			}
		}
	}
}

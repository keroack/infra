package strategy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

func TestArchivePreflightUsesOnlyMissingSystemPrerequisites(t *testing.T) {
	for _, id := range []string{"powershell", "chrome"} {
		for _, scenario := range []string{"ready", "repair", "denied", "unknown", "unsupported-release"} {
			t.Run(id+"/"+scenario, func(t *testing.T) {
				cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
				if err != nil {
					t.Fatal(err)
				}
				pkg := cat.Packages[id]
				p := newTestProduction(cat, testLayout(t))
				p.ReadFile = func(path string, limit int64) ([]byte, error) {
					if path != "/etc/os-release" || limit != maxOSReleaseBytes {
						t.Fatalf("unexpected read %s", path)
					}
					release := "noble"
					if scenario == "unsupported-release" {
						release = "plucky"
					}
					return []byte("ID=ubuntu\nVERSION_CODENAME=" + release + "\n"), nil
				}
				p.LookPath = func(name string) (string, error) {
					if name != "dpkg-query" {
						t.Fatalf("unexpected lookup %s", name)
					}
					return "/fake/dpkg-query", nil
				}
				p.Run = func(string, []string, []string) (CommandResult, error) {
					t.Fatal("preflight invoked an installation command")
					return CommandResult{}, nil
				}
				p.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
					if _, bounded := ctx.Deadline(); !bounded || name != "/fake/dpkg-query" || len(args) != 3 || args[0] != "-W" || args[1] != "-f=${db:Status-Abbrev}" {
						t.Fatalf("unexpected prerequisite probe %s %v", name, args)
					}
					if scenario == "unknown" {
						return CommandResult{}, fmt.Errorf("probe unavailable")
					}
					if (scenario == "repair" || scenario == "denied") && args[2] == "libc6" {
						return CommandResult{ExitCode: 1}, nil
					}
					return CommandResult{Stdout: "ii "}, nil
				}
				var destinations, privileges []string
				capacity := func(path string) (volumeCapacity, error) {
					destinations = append(destinations, path)
					return volumeCapacity{ID: path, Available: 1 << 40}, nil
				}
				privilege := func(requirement string) error {
					privileges = append(privileges, requirement)
					if scenario == "denied" {
						return fmt.Errorf("privilege-required")
					}
					return nil
				}
				err = p.preflight([]catalog.Package{pkg}, "linux-x64", nil, capacity, privilege)
				switch scenario {
				case "ready", "repair":
					wantPrivilege, wantDestinations := "none", 1
					if scenario == "repair" {
						wantPrivilege, wantDestinations = "user-elevation", 4
					}
					if err != nil || !slices.Equal(privileges, []string{wantPrivilege}) || len(destinations) != wantDestinations {
						t.Fatalf("preflight: %v, privileges=%v destinations=%v", err, privileges, destinations)
					}
				case "denied":
					if err == nil || !strings.Contains(err.Error(), "privilege-required") || len(destinations) != 0 || !slices.Equal(privileges, []string{"user-elevation"}) {
						t.Fatalf("elevation failure did not stop preflight: %v %v %v", err, privileges, destinations)
					}
				default:
					if err == nil || len(privileges) != 0 || len(destinations) != 0 {
						t.Fatalf("unknown prerequisites did not stop preflight: %v %v %v", err, privileges, destinations)
					}
				}
				if !slices.Equal(pkg.PlatformBindings["linux-x64"].DiskDestinations, []string{"linux-apt", "managed-root"}) || pkg.Requirements["linux-x64"].Privilege != "user-elevation" {
					t.Fatal("preflight mutated the catalog")
				}
			})
		}
	}
}

func TestPreflightAggregatesDestinationVolumes(t *testing.T) {
	t.Parallel()
	cat := &catalog.Catalog{Agreements: map[string]catalog.Agreement{}}
	p := newTestProduction(cat, Layout{State: t.TempDir()})
	packages := []catalog.Package{
		{ID: "one", Requirements: map[string]catalog.Requirement{"linux-x64": {DiskBytes: 60, Privilege: "none"}}, PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {DiskDestinations: []string{"linux-apt"}}}},
		{ID: "two", Requirements: map[string]catalog.Requirement{"linux-x64": {DiskBytes: 60, Privilege: "none"}}, PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {DiskDestinations: []string{"managed-root"}}}},
	}
	noPrivilege := func(string) error { return nil }
	sameVolume := func(string) (volumeCapacity, error) { return volumeCapacity{ID: "shared", Available: 100}, nil }
	err := p.preflight(packages, "linux-x64", nil, sameVolume, noPrivilege)
	if err == nil || !strings.Contains(err.Error(), "need 120 bytes") {
		t.Fatalf("shared-volume demand not aggregated: %v", err)
	}
	enough := func(string) (volumeCapacity, error) { return volumeCapacity{ID: "shared", Available: 120}, nil }
	if err := p.preflight(packages, "linux-x64", nil, enough, noPrivilege); err != nil {
		t.Fatalf("same package counted repeatedly on one volume: %v", err)
	}
	unavailable := func(string) (volumeCapacity, error) { return volumeCapacity{}, fmt.Errorf("unknown mount") }
	if err := p.preflight(packages, "linux-x64", nil, unavailable, noPrivilege); err == nil {
		t.Fatal("unknown volume accepted")
	}
}

func TestPreflightRejectsUnsupportedAgreementBeforeDiskProbe(t *testing.T) {
	t.Parallel()
	cat := &catalog.Catalog{Agreements: map[string]catalog.Agreement{"terms": {Mechanisms: map[string]string{"linux-x64": "interactive-only"}}}}
	p := newTestProduction(cat, Layout{State: t.TempDir()})
	pkg := catalog.Package{ID: "vendor", Agreements: []string{"terms"}, Requirements: map[string]catalog.Requirement{"linux-x64": {DiskBytes: 1, Privilege: "none"}}}
	capacity := func(string) (volumeCapacity, error) {
		t.Fatal("queried disk after unsupported agreement")
		return volumeCapacity{}, nil
	}
	err := p.preflight([]catalog.Package{pkg}, "linux-x64", nil, capacity, func(string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "unsupported-agreement") {
		t.Fatalf("unsupported agreement: %v", err)
	}
}

func TestEveryAgreementMechanismTheCatalogNamesIsSupported(t *testing.T) {
	t.Parallel()
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	for id, agreement := range cat.Agreements {
		for platform, mechanism := range agreement.Mechanisms {
			if !slices.Contains(agreementMechanisms, mechanism) {
				t.Errorf("%s on %s: preflight refuses its mechanism %s", id, platform, mechanism)
			}
		}
	}
}

func TestCapacityUsesExistingAncestorWithoutCreatingDestination(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "missing directory", "child")
	volume, err := destinationCapacity(target)
	if err != nil || volume.ID == "" {
		t.Fatalf("volume probe failed: %#v %v", volume, err)
	}
	if _, err := os.Lstat(filepath.Dir(target)); !os.IsNotExist(err) {
		t.Fatalf("disk probe created destination: %v", err)
	}
	if _, err := destinationCapacity("relative/path"); err == nil {
		t.Fatal("relative disk destination accepted")
	}
}

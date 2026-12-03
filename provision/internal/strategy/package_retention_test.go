package strategy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
)

func retentionProduction(t *testing.T) (*Production, []byte) {
	t.Helper()
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return newTestProduction(cat, testLayout(t)), data
}

func retentionOwner(t *testing.T, p *Production, unit, version, root string) {
	t.Helper()
	pkg, err := p.Catalog.RootOwner(unit, hostPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	owner := managedOwner{Schema: 2, Package: pkg.ID, Unit: unit, Platform: hostPlatform(), Version: version, Identity: strings.Repeat("a", 64), Transaction: "installation", Files: []ownedFile{}}
	body, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, managedOwnerFile), body, 0o600); err != nil {
		t.Fatal(err)
	}
	// Payload timestamps cannot prove a checkout dead.
	old := time.Unix(1, 0)
	if err := os.Chtimes(root, old, old); err != nil {
		t.Fatal(err)
	}
}

func retentionSnapshots(body []byte) []config.CatalogSnapshot {
	return []config.CatalogSnapshot{{Holder: "checkout with spaces", Source: "recorded:provision/catalog.json", Bytes: body}}
}

func retentionPlan(t *testing.T, p *Production, body []byte, repositories int, complete bool, age time.Duration, now time.Time) *PackageRetentionPlan {
	t.Helper()
	plan, err := p.PlanPackageRetention(hostPlatform(), retentionSnapshots(body), repositories, complete, age, now)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func retentionRoot(t *testing.T, plan *PackageRetentionPlan, root string) PackageRetentionRoot {
	t.Helper()
	address, err := rootAddress(root, hostPlatform())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range plan.Roots {
		if item.Path == address {
			return item
		}
	}
	t.Fatalf("root %s missing from plan: %+v", root, plan)
	return PackageRetentionRoot{}
}

func applyRetention(t *testing.T, p *Production, plan *PackageRetentionPlan) {
	t.Helper()
	if err := p.ApplyPackageRetention(plan); err != nil {
		t.Fatal(err)
	}
}

func TestPackageRetentionObservationLifecycle(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retentionOwner(t, p, "jq", "0.0.1", root)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	first := retentionPlan(t, p, body, 1, true, time.Hour, now)
	if got := retentionRoot(t, first, root); got.Status != "keep" || got.UnreferencedSince != nil {
		t.Fatalf("dry first observation manufactured age: %+v", got)
	}
	if _, err := os.Stat(p.Layout.State); !os.IsNotExist(err) {
		t.Fatalf("dry run created state: %v", err)
	}
	applyRetention(t, p, first)
	expired := retentionPlan(t, p, body, 1, true, time.Hour, now.Add(2*time.Hour))
	got := retentionRoot(t, expired, root)
	if got.Status != "expired" || got.UnreferencedSince == nil || !got.UnreferencedSince.Equal(now) {
		t.Fatalf("applied age did not expire: %+v", got)
	}
	// An active pin claims its address even when the installed identity conflicts.
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	for _, raw := range wire["packages"].([]any) {
		pkg := raw.(map[string]any)
		if pkg["id"] == "jq" {
			pkg["pin"] = "0.0.1"
		}
	}
	live, _ := json.Marshal(wire)
	reappeared := retentionPlan(t, p, live, 1, true, time.Hour, now.Add(3*time.Hour))
	if got := retentionRoot(t, reappeared, root); got.Status != "keep" || got.UnreferencedSince != nil {
		t.Fatalf("live root not cleared: %+v", got)
	}
	applyRetention(t, p, reappeared)
	// An old dry plan must not overwrite the live clear.
	if err := p.ApplyPackageRetention(expired); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("stale checkpoint applied: %v", err)
	}
	again := retentionPlan(t, p, body, 1, true, time.Hour, now.Add(4*time.Hour))
	if got := retentionRoot(t, again, root); got.Status != "keep" || got.UnreferencedSince != nil {
		t.Fatalf("reappearance did not reset age: %+v", got)
	}
	applyRetention(t, p, again)
	// The installation transaction is part of observation identity.
	ownerPath := filepath.Join(root, managedOwnerFile)
	owner, err := readOwner(root, "jq", "jq", hostPlatform())
	if err != nil {
		t.Fatal(err)
	}
	owner.Transaction = "replacement"
	changed, _ := json.Marshal(owner)
	if err := os.WriteFile(ownerPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	reset := retentionPlan(t, p, body, 1, true, time.Hour, now.Add(6*time.Hour))
	if got := retentionRoot(t, reset, root); got.Status != "keep" || got.UnreferencedSince != nil {
		t.Fatalf("new installation inherited age: %+v", got)
	}
	if err := p.ApplyPackageRetention(again); err == nil {
		t.Fatal("ownership change silently accepted")
	}
	applyRetention(t, p, reset)
	if got := retentionRoot(t, retentionPlan(t, p, body, 1, true, 0, now.Add(9*time.Hour)), root); got.Status != "keep" {
		t.Fatalf("empty max age expired packages: %+v", got)
	}
	if _, err := os.Stat(ownerPath); err != nil {
		t.Fatal("planning/checkpoint retired payload", err)
	}
}

func TestPackageRetentionProtectsAllCatalogRoots(t *testing.T) {
	p, body := retentionProduction(t)
	for _, unit := range []string{"python", "uv", "android", "android-cli", "cargo", "rustup", "jq"} {
		pkg, err := p.Catalog.RootOwner(unit, hostPlatform())
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(p.Layout.Packages, unit, pkg.EffectiveVersion(hostPlatform()))
		retentionOwner(t, p, unit, pkg.EffectiveVersion(hostPlatform()), root)
	}
	// The catalog-scoped selection is exact, including spaces.
	override := filepath.Join(t.TempDir(), "exact root with spaces")
	pkg := p.Catalog.Packages["jq"]
	retentionOwner(t, p, "jq", pkg.EffectiveVersion(hostPlatform()), override)
	selection, _ := p.rootBasesPath(hostPlatform())
	writeRetentionJSON(t, selection, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: override}}})
	plan := retentionPlan(t, p, body, 1, true, time.Nanosecond, time.Now())
	applyRetention(t, p, plan)
	later := retentionPlan(t, p, body, 1, true, time.Nanosecond, time.Now().Add(time.Hour))
	for _, unit := range []string{"python", "uv", "android", "android-cli", "cargo", "rustup"} {
		owner, _ := p.Catalog.RootOwner(unit, hostPlatform())
		if got := retentionRoot(t, later, filepath.Join(p.Layout.Packages, unit, owner.EffectiveVersion(hostPlatform()))); got.Status != "keep" || got.UnreferencedSince != nil {
			t.Fatalf("live %s: %+v", unit, got)
		}
	}
	if got := retentionRoot(t, later, override); got.Status != "keep" {
		t.Fatalf("exact selection lost: %+v", got)
	}
	// Only the exact override is admitted; nearby ownership is not enrollment.
	neighbor := filepath.Join(filepath.Dir(override), "neighbor")
	retentionOwner(t, p, "jq", "0.0.1", neighbor)
	plan = retentionPlan(t, p, body, 1, true, time.Hour, time.Now())
	for _, item := range plan.Roots {
		if item.Path == neighbor {
			t.Fatal("globbed an external override")
		}
	}
}

func writeRetentionJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPackageRetentionIncompleteInventoryCannotStartAge(t *testing.T) {
	for _, mode := range []struct {
		name     string
		repos    int
		complete bool
	}{{"absent", 0, true}, {"incomplete", 1, false}} {
		t.Run(mode.name, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retentionOwner(t, p, "jq", "0.0.1", root)
			now := time.Now().UTC()
			plan := retentionPlan(t, p, body, mode.repos, mode.complete, time.Hour, now)
			if got := retentionRoot(t, plan, root); got.Status != "keep" {
				t.Fatalf("unproven orphan: %+v", got)
			}
			applyRetention(t, p, plan)
			if _, err := os.Stat(p.Layout.State); !os.IsNotExist(err) {
				t.Fatalf("incomplete observation wrote state: %v", err)
			}
			if got := retentionRoot(t, retentionPlan(t, p, body, 1, true, time.Hour, now.Add(5*time.Hour)), root); got.Status != "keep" || got.UnreferencedSince != nil {
				t.Fatalf("incomplete pass started age: %+v", got)
			}
		})
	}
}

func TestPackageRetentionIncompleteObservationClearsExistingAge(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retentionOwner(t, p, "jq", "0.0.1", root)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
	incomplete := retentionPlan(t, p, body, 1, false, time.Hour, now.Add(3*time.Hour))
	if got := retentionRoot(t, incomplete, root); got.Status != "keep" {
		t.Fatalf("incomplete inventory expired a root: %+v", got)
	}
	applyRetention(t, p, incomplete)
	complete := retentionPlan(t, p, body, 1, true, time.Hour, now.Add(4*time.Hour))
	if got := retentionRoot(t, complete, root); got.Status != "keep" || got.UnreferencedSince != nil {
		t.Fatalf("uncertain interval established elapsed age: %+v", got)
	}
}

func TestPackageRetentionRetainedOverrideAndMultiplePins(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(t.TempDir(), "external root with spaces")
	retentionOwner(t, p, "jq", "0.0.1", root)
	old := *p.Catalog
	old.Digest = strings.Repeat("b", 64)
	reader := Production{Catalog: &old, Layout: p.Layout}
	path, _ := reader.rootBasesPath(hostPlatform())
	writeRetentionJSON(t, path, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: root}}})
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
	if got := retentionRoot(t, retentionPlan(t, p, body, 1, true, time.Hour, now.Add(2*time.Hour)), root); got.Status != "expired" {
		t.Fatalf("retained exact root was not discovered: %+v", got)
	}
	// Different raw bytes select a different remembered address, even at the same version.
	other := append(append([]byte{}, body...), '\n')
	scoped, _ := NewPackageRetentionPlanner(config.CatalogSnapshot{Bytes: other}, p.Layout)
	otherPath, _ := scoped.rootBasesPath(hostPlatform())
	writeRetentionJSON(t, otherPath, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: root}}})
	snapshots := append(retentionSnapshots(body), config.CatalogSnapshot{Holder: "second holder", Source: "dirty catalog", Bytes: other})
	plan, err := p.PlanPackageRetention(hostPlatform(), snapshots, 2, true, time.Hour, now.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := retentionRoot(t, plan, root); got.Status != "keep" || got.UnreferencedSince != nil {
		t.Fatalf("another live pin's physical claim lost: %+v", got)
	}
	applyRetention(t, p, plan)
}

func TestPackageRetentionPreservesUnprovenRoots(t *testing.T) {
	for _, mode := range []string{"legacy", "unknown-owner", "foreign-platform", "wrong-unit", "wrong-version", "invalid-version", "invalid-identity", "unknown-fields", "noncanonical", "payload-link", "ancestor-link", "legacy-parent", "unknown-unit", "external-unrecorded", "native-application", "unsupported-policy", "nested-override"} {
		t.Run(mode, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retentionOwner(t, p, "jq", "0.0.1", root)
			path := filepath.Join(root, managedOwnerFile)
			owner, err := readOwner(root, "jq", "jq", hostPlatform())
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "legacy":
				owner.Schema = 1
				owner.Version = ""
			case "unknown-owner":
				owner.Schema = 99
			case "foreign-platform":
				owner.Platform = "foreign-x64"
			case "wrong-unit":
				owner.Unit = "uv"
			case "wrong-version":
				owner.Version = "0.0.2"
			case "invalid-version":
				owner.Version = "CON"
			case "invalid-identity":
				owner.Identity = "unverified"
			case "unknown-fields":
				bytes, _ := os.ReadFile(path)
				bytes = append(bytes[:len(bytes)-1], []byte(`,"extra":true}`)...)
				if err := os.WriteFile(path, bytes, 0o600); err != nil {
					t.Fatal(err)
				}
			case "noncanonical":
				bytes, _ := json.MarshalIndent(owner, "", " ")
				if err := os.WriteFile(path, bytes, 0o600); err != nil {
					t.Fatal(err)
				}
			case "payload-link", "ancestor-link":
				moving := root
				if mode == "ancestor-link" {
					moving = filepath.Dir(root)
				}
				destination := filepath.Join(t.TempDir(), "physical")
				if err := os.Rename(moving, destination); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(destination, moving); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			case "legacy-parent":
				writeRetentionJSON(t, filepath.Join(filepath.Dir(root), managedOwnerFile), owner)
			case "unknown-unit":
				newRoot := filepath.Join(p.Layout.Packages, "future-unit", "0.0.1")
				if err := os.MkdirAll(filepath.Dir(newRoot), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(root, newRoot); err != nil {
					t.Fatal(err)
				}
				root = newRoot
			case "external-unrecorded":
				newRoot := filepath.Join(t.TempDir(), "unrecorded")
				if err := os.Rename(root, newRoot); err != nil {
					t.Fatal(err)
				}
				root = newRoot
			case "nested-override":
				parent := filepath.Join(t.TempDir(), "managed parent")
				if err := os.MkdirAll(parent, 0o755); err != nil {
					t.Fatal(err)
				}
				nested := filepath.Join(parent, "child")
				if err := os.Rename(root, nested); err != nil {
					t.Fatal(err)
				}
				root = nested
				legacy := owner
				legacy.Schema = 1
				legacy.Version = ""
				writeRetentionJSON(t, filepath.Join(parent, managedOwnerFile), legacy)
				retained := *p.Catalog
				retained.Digest = strings.Repeat("b", 64)
				reader := Production{Catalog: &retained, Layout: p.Layout}
				selection, _ := reader.rootBasesPath(hostPlatform())
				writeRetentionJSON(t, selection, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: root}}})
			case "unsupported-policy":
				pkg := p.Catalog.Packages["jq"]
				pkg.PlatformBindings = nil
				p.Catalog.Packages["jq"] = pkg
			case "native-application":
				pkg := p.Catalog.Packages["jq"]
				pkg.Strategy = catalog.StrategyPackageManager
				p.Catalog.Packages["jq"] = pkg
			}
			if slices.Contains([]string{"legacy", "unknown-owner", "foreign-platform", "wrong-unit", "wrong-version", "invalid-version", "invalid-identity"}, mode) {
				writeRetentionJSON(t, path, owner)
			}
			control := filepath.Join(p.Layout.Packages, "uv", "0.0.1")
			retentionOwner(t, p, "uv", "0.0.1", control)
			ownerBefore, err := os.ReadFile(filepath.Join(root, managedOwnerFile))
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			plan := retentionPlan(t, p, body, 1, true, time.Nanosecond, now)
			retentionRoot(t, plan, control)
			if err := p.ApplyPackageRetention(plan); err != nil {
				t.Fatal(err)
			}
			later := retentionPlan(t, p, body, 1, true, time.Nanosecond, now.Add(time.Hour))
			for _, item := range later.Roots {
				if item.Path == root && item.Status == "expired" {
					t.Fatalf("unproven root eligible: %+v", item)
				}
			}
			after, err := os.ReadFile(filepath.Join(root, managedOwnerFile))
			if err != nil || string(after) != string(ownerBefore) {
				t.Fatal("unproven payload changed")
			}
			// No fixture ever grants payload mutation authority.
			if _, err := os.Lstat(root); err != nil {
				t.Fatalf("root disappeared: %v", err)
			}
		})
	}
}

func TestPackageRetentionRejectsUnsafeCheckpoints(t *testing.T) {
	for _, mode := range []string{"schema", "unknown-field", "noncanonical", "oversized", "duplicate", "future", "relative", "invalid-owner", "unknown-owner", "unknown-unit", "foreign-platform", "symlink", "state-ancestor-link"} {
		t.Run(mode, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retentionOwner(t, p, "jq", "0.0.1", root)
			now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
			applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
			path := p.packageRetentionPath(hostPlatform())
			bytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var checkpoint packageRetentionCheckpoint
			if err := json.Unmarshal(bytes, &checkpoint); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "schema":
				checkpoint.Schema = 2
			case "unknown-field":
				bytes = append(bytes[:len(bytes)-2], []byte(`,"unknown":1}`)...)
			case "noncanonical":
				bytes, _ = json.MarshalIndent(checkpoint, "", " ")
			case "oversized":
				bytes = []byte(strings.Repeat(" ", maxPackageRetentionBytes+1))
			case "duplicate":
				checkpoint.Observations = append(checkpoint.Observations, checkpoint.Observations[0])
			case "future":
				checkpoint.Observations[0].Since = now.Add(10 * time.Hour)
			case "relative":
				checkpoint.Observations[0].Path = "relative"
			case "invalid-owner":
				checkpoint.Observations[0].Owner.Owner = "invalid"
			case "unknown-owner":
				checkpoint.Observations[0].Owner.Package = "future-package"
			case "unknown-unit":
				checkpoint.Observations[0].Owner.Unit = "future-unit"
			case "foreign-platform":
				checkpoint.Observations[0].Owner.Platform = "foreign-x64"
			case "symlink":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Skip(err)
				}
			case "state-ancestor-link":
				destination := filepath.Join(t.TempDir(), "physical state")
				if err := os.Rename(p.Layout.State, destination); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(destination, p.Layout.State); err != nil {
					t.Skip(err)
				}
			}
			switch mode {
			case "schema", "duplicate", "future", "relative", "invalid-owner", "unknown-owner", "unknown-unit", "foreign-platform":
				writeRetentionJSON(t, path, checkpoint)
			case "unknown-field", "noncanonical", "oversized":
				if err := os.WriteFile(path, bytes, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := p.PlanPackageRetention(hostPlatform(), retentionSnapshots(body), 1, true, time.Hour, now.Add(2*time.Hour))
			if err == nil {
				t.Fatalf("unsafe checkpoint accepted: %+v", plan.Roots)
			}
			if plan.Complete {
				t.Fatalf("failed plan still claimed complete: %+v", plan)
			}
			if _, err := os.Lstat(root); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPackageRetentionApplyRejectsChangedStateAndRoot(t *testing.T) {
	for _, mode := range []string{"checkpoint-edit", "owner-edit", "owner-file-link", "state-link", "root-link", "state-ancestor-link", "layout"} {
		t.Run(mode, func(t *testing.T) {
			p, body := retentionProduction(t)
			if mode == "state-ancestor-link" {
				p.Layout.State = filepath.Join(t.TempDir(), "parent", "state")
			}
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retentionOwner(t, p, "jq", "0.0.1", root)
			now := time.Now().UTC()
			applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
			plan := retentionPlan(t, p, body, 1, true, time.Hour, now.Add(2*time.Hour))
			switch mode {
			case "checkpoint-edit":
				writeRetentionJSON(t, p.packageRetentionPath(hostPlatform()), map[string]any{"unknown": true})
			case "owner-edit":
				owner, _ := readOwner(root, "jq", "jq", hostPlatform())
				owner.Identity = strings.Repeat("b", 64)
				writeRetentionJSON(t, filepath.Join(root, managedOwnerFile), owner)
			case "owner-file-link":
				path := filepath.Join(root, managedOwnerFile)
				if err := os.Rename(path, path+".copy"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".copy", path); err != nil {
					t.Skip(err)
				}
			case "state-link", "root-link", "state-ancestor-link":
				path := root
				if mode == "state-ancestor-link" {
					path = filepath.Dir(p.Layout.State)
				}
				if mode == "state-link" {
					path = p.Layout.State
				}
				moved := filepath.Join(t.TempDir(), "physical")
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, path); err != nil {
					t.Skip(err)
				}
			case "layout":
				p.Layout.State = filepath.Join(t.TempDir(), "changed state")
			}
			if err := p.ApplyPackageRetention(plan); err == nil {
				t.Fatal("changed state or ownership applied silently")
			}
			if _, err := os.Stat(root); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPackageRetentionMalformedCatalogAndSelectionStayConservative(t *testing.T) {
	for _, mode := range []string{"new-schema", "missing-platform", "unknown-unit", "duplicate-package", "bad-override", "linked-override", "duplicate-key"} {
		t.Run(mode, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retentionOwner(t, p, "jq", "0.0.1", root)
			var wire map[string]any
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "new-schema":
				wire["schema"] = 999
			case "missing-platform":
				wire["platforms"] = []any{}
			case "unknown-unit":
				for _, raw := range wire["packages"].([]any) {
					pkg := raw.(map[string]any)
					if pkg["id"] == "jq" {
						pkg["root_unit"] = "future-unit"
					}
				}
			case "duplicate-package":
				packages := wire["packages"].([]any)
				wire["packages"] = append(packages, packages[0])
			case "bad-override", "linked-override":
				path, _ := p.rootBasesPath(hostPlatform())
				writeRetentionJSON(t, path, rootBaseState{Schema: 99, Roots: []rootBase{}})
				if mode == "linked-override" {
					if err := os.Rename(path, path+".copy"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(path+".copy", path); err != nil {
						t.Skip(err)
					}
				}
			}
			if mode == "duplicate-key" {
				body = append([]byte(`{"packages":[],`), body[1:]...)
			}
			if mode != "duplicate-key" && mode != "bad-override" && mode != "linked-override" {
				body, _ = json.Marshal(wire)
			}
			plan := retentionPlan(t, p, body, 1, true, time.Nanosecond, time.Now())
			if plan.Complete || len(plan.Failures) == 0 {
				t.Fatalf("unresolvable catalog/selection accepted: %+v", plan)
			}
			applyRetention(t, p, plan)
			later := retentionPlan(t, p, body, 1, true, time.Nanosecond, time.Now().Add(time.Hour))
			if got := retentionRoot(t, later, root); got.Status != "keep" || got.UnreferencedSince != nil {
				t.Fatalf("uncertainty aged root: %+v", got)
			}
		})
	}
}

func TestPackageRetentionConcurrentAppliedObservations(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retentionOwner(t, p, "jq", "0.0.1", root)
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	for _, raw := range wire["packages"].([]any) {
		pkg := raw.(map[string]any)
		if pkg["id"] == "jq" {
			pkg["pin"] = "0.0.1"
		}
	}
	live, _ := json.Marshal(wire)
	plans := []*PackageRetentionPlan{retentionPlan(t, p, live, 1, true, time.Hour, now.Add(2*time.Hour)), retentionPlan(t, p, body, 1, true, time.Hour, now.Add(2*time.Hour))}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, plan := range plans {
		go func() { <-start; results <- p.ApplyPackageRetention(plan) }()
	}
	close(start)
	successes := 0
	for range plans {
		err := <-results
		if err == nil {
			successes++
		} else if !strings.Contains(err.Error(), "checkpoint changed") {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent plans silently overwrote each other: %d successes", successes)
	}
	applyRetention(t, p, retentionPlan(t, p, live, 1, true, time.Hour, now.Add(3*time.Hour)))
	if got := retentionRoot(t, retentionPlan(t, p, body, 1, true, time.Hour, now.Add(4*time.Hour)), root); got.UnreferencedSince != nil || got.Status != "keep" {
		t.Fatalf("live clear was lost: %+v", got)
	}
}

func TestPackageRetentionLiveClearSurvivesDiscoveryFailure(t *testing.T) {
	for _, failure := range []string{"catalog", "owner"} {
		t.Run(failure, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retentionOwner(t, p, "jq", "0.0.1", root)
			now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
			applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
			selection, _ := p.rootBasesPath(hostPlatform())
			writeRetentionJSON(t, selection, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: root}}})
			snapshots := retentionSnapshots(body)
			badOwner := filepath.Join(p.Layout.Packages, "uv", "0.0.1", managedOwnerFile)
			if failure == "catalog" {
				snapshots = append(snapshots, config.CatalogSnapshot{Bytes: []byte(`{"schema":999}`)})
			} else {
				writeRetentionJSON(t, badOwner, map[string]any{"schema": 999})
			}
			plan, err := p.PlanPackageRetention(hostPlatform(), snapshots, 1, true, time.Hour, now.Add(2*time.Hour))
			if err != nil || plan.Complete || len(plan.Failures) == 0 || retentionRoot(t, plan, root).Why != "claimed by a live catalog" {
				t.Fatalf("expected live root with unrelated discovery failure: %+v %v", plan, err)
			}
			applyRetention(t, p, plan)
			for _, path := range []string{selection, badOwner} {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			if got := retentionRoot(t, retentionPlan(t, p, body, 1, true, time.Hour, now.Add(3*time.Hour)), root); got.Status != "keep" || got.UnreferencedSince != nil {
				t.Fatalf("discovery failure lost live clear: %+v", got)
			}
		})
	}
}

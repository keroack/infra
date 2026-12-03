package strategy

import (
	"encoding/json"
	"errors"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/win32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The fallback keeps the regression executable against the observation-only engine.
func applyRetirement(p *Production, plan *PackageRetentionPlan, refresh func() (*PackageRetentionPlan, error)) error {
	if retire, ok := any(p).(interface {
		ApplyPackageRetirement(*PackageRetentionPlan, func() (*PackageRetentionPlan, error)) error
	}); ok {
		return retire.ApplyPackageRetirement(plan, refresh)
	}
	return p.ApplyPackageRetention(plan)
}

func TestPackageRetirementExpiredInstallations(t *testing.T) {
	for _, exact := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "exact"}[exact], func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			if exact {
				root = filepath.Join(t.TempDir(), "exact old installation")
				old := *p.Catalog
				old.Digest = strings.Repeat("b", 64)
				scoped := Production{Catalog: &old, Layout: p.Layout}
				selection, _ := scoped.rootBasesPath(hostPlatform())
				writeRetentionJSON(t, selection, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: root}}})
			}
			retirementPayload(t, p, "jq", root)
			now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
			applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
			plan := retentionPlan(t, p, body, 1, true, time.Hour, now.Add(2*time.Hour))
			if got := retentionRoot(t, plan, root); got.Why != "applied unreferenced observation exceeds toolchain max-age" {
				t.Fatalf("retirement still reported as deferred: %+v", got)
			}
			refreshed := false
			err := applyRetirement(p, plan, func() (*PackageRetentionPlan, error) {
				refreshed = true
				return retentionPlan(t, p, body, 1, true, time.Hour, now.Add(2*time.Hour)), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expired installation was not retired: %v (refreshed=%v)", err, refreshed)
			}
			if !refreshed || retentionRoot(t, plan, root).Status != "retired" {
				t.Fatalf("retirement report/fresh inventory missing: %+v", plan)
			}
		})
	}
}

func retirementPayload(t *testing.T, p *Production, unit, root string) {
	t.Helper()
	retentionOwner(t, p, unit, "0.0.1", root)
	if err := os.WriteFile(filepath.Join(root, "payload"), []byte("owned bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	owner, err := readOwner(root, p.Catalog.Packages[unit].ID, unit, hostPlatform())
	if unit == "cargo" || unit == "rustup" {
		owner, err = readOwner(root, "rust", unit, hostPlatform())
	}
	if err != nil {
		t.Fatal(err)
	}
	owner.Files, err = ownershipSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := ownerBody(owner)
	if err := os.WriteFile(filepath.Join(root, managedOwnerFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, managedOwnerFile), 0o644); err != nil {
		t.Fatal(err)
	}
}

func expiredRetirement(t *testing.T, p *Production, body []byte) (*PackageRetentionPlan, func() (*PackageRetentionPlan, error)) {
	t.Helper()
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	applyRetention(t, p, retentionPlan(t, p, body, 1, true, time.Hour, now))
	refresh := func() (*PackageRetentionPlan, error) {
		return p.PlanPackageRetention(hostPlatform(), retentionSnapshots(body), 1, true, time.Hour, now.Add(2*time.Hour))
	}
	plan, err := refresh()
	if err != nil {
		t.Fatal(err)
	}
	return plan, refresh
}

func retirementPin(t *testing.T, body []byte, pkgID, version string) []byte {
	t.Helper()
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	for _, raw := range wire["packages"].([]any) {
		pkg := raw.(map[string]any)
		if pkg["id"] == pkgID {
			pkg["pin"] = version
		}
	}
	data, _ := json.Marshal(wire)
	return data
}

func TestPackageRetirementRefreshPreservesReappearingPinsAndUncertainty(t *testing.T) {
	for _, mode := range []string{"live", "incomplete", "invalid-catalog", "empty-age"} {
		t.Run(mode, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retirementPayload(t, p, "jq", root)
			plan, _ := expiredRetirement(t, p, body)
			calls := 0
			err := applyRetirement(p, plan, func() (*PackageRetentionPlan, error) {
				calls++
				data := body
				complete := true
				age := time.Hour
				switch mode {
				case "live":
					data = retirementPin(t, body, "jq", "0.0.1")
				case "incomplete":
					complete = false
				case "invalid-catalog":
					data = []byte(`{}`)
				case "empty-age":
					age = 0
				}
				return p.PlanPackageRetention(hostPlatform(), retentionSnapshots(data), 1, complete, age, time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC))
			})
			if calls != 1 || err == nil {
				t.Fatalf("fresh inventory conflict omitted (%d): %v", calls, err)
			}
			if _, err := os.Stat(filepath.Join(root, "payload")); err != nil {
				t.Fatal("freshly protected root changed", err)
			}
		})
	}
}

func TestPackageRetirementResumesWithoutTouchingNewCanonical(t *testing.T) {
	for _, point := range []string{"retirement-intent", "retirement-retracted", "retirement-detached", "cleanup-captured", "cleanup-metadata-removed", "retirement-cleaned"} {
		t.Run(point, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retirementPayload(t, p, "jq", root)
			plan, refresh := expiredRetirement(t, p, body)
			interrupted := false
			p.replacementCheckpoint = func(stage, _ string) {
				if stage == point && !interrupted {
					interrupted = true
					panic("interrupted")
				}
			}
			func() { defer func() { _ = recover() }(); _ = applyRetirement(p, plan, refresh) }()
			if !interrupted {
				t.Fatal("retirement interruption checkpoint was not reached")
			}
			p.replacementCheckpoint = nil
			detached := point != "retirement-intent" && point != "retirement-retracted"
			if detached {
				retirementPayload(t, p, "jq", root)
				owner, err := readOwner(root, "jq", "jq", hostPlatform())
				if err != nil {
					t.Fatal(err)
				}
				owner.Transaction = "new-installation"
				writeRetentionJSON(t, filepath.Join(root, managedOwnerFile), owner)
				if err := p.Publisher.Publish(PublicationRequest{Owner: "jq", Identity: PublicationIdentity{Catalog: p.Catalog.Digest, Platform: hostPlatform(), Version: "0.0.1", Roots: map[string]string{"jq": root}}, PathEntries: []string{root}}); err != nil {
					t.Fatal(err)
				}
				live := retirementPin(t, body, "jq", "0.0.1")
				refresh = func() (*PackageRetentionPlan, error) {
					return p.PlanPackageRetention(hostPlatform(), retentionSnapshots(live), 1, true, time.Hour, time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC))
				}
				if err := os.WriteFile(filepath.Join(root, "new-installation"), []byte("must survive"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			plan, _ = refresh()
			if err := applyRetirement(p, plan, refresh); err != nil {
				t.Fatal("recovery failed", err)
			}
			if detached {
				if data, err := os.ReadFile(p.Layout.Profiles[0].Path); err != nil || !strings.Contains(string(data), root) {
					t.Fatal("new installation publication was retracted", err)
				}
				if got, err := os.ReadFile(filepath.Join(root, "new-installation")); err != nil || string(got) != "must survive" {
					t.Fatal("new canonical installation changed", err)
				}
			} else if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatal("original root survived resumed retirement", err)
			}
			siblings, err := filepath.Glob(root + ".retired-*")
			if err != nil || len(siblings) != 0 {
				t.Fatalf("recorded sibling not cleaned: %v %v", siblings, err)
			}
		})
	}
}

func TestPackageRetirementCompanionsValidateBeforeMutation(t *testing.T) {
	for _, fault := range []string{"foreign-file", "foreign-link", "missing", "live", "owner", "replacement"} {
		t.Run(fault, func(t *testing.T) {
			p, body := retentionProduction(t)
			cargo := filepath.Join(p.Layout.Packages, "cargo", "0.0.1")
			rustup := filepath.Join(p.Layout.Packages, "rustup", "0.0.1")
			retirementPayload(t, p, "cargo", cargo)
			retirementPayload(t, p, "rustup", rustup)
			plan, refresh := expiredRetirement(t, p, body)
			switch fault {
			case "foreign-file":
				if err := os.WriteFile(filepath.Join(rustup, "user"), []byte("foreign"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "foreign-link":
				if err := os.Symlink(t.TempDir(), filepath.Join(rustup, "link")); err != nil {
					t.Skip(err)
				}
			case "missing":
				if err := os.Rename(rustup, rustup+".held"); err != nil {
					t.Fatal(err)
				}
			case "live":
				body = retirementPin(t, body, "rust", "0.0.1")
				refresh = func() (*PackageRetentionPlan, error) {
					return retentionPlan(t, p, body, 1, true, time.Hour, time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC)), nil
				}
			case "owner":
				owner, err := readOwner(rustup, "rust", "rustup", hostPlatform())
				if err != nil {
					t.Fatal(err)
				}
				owner.Transaction = "changed"
				writeRetentionJSON(t, filepath.Join(rustup, managedOwnerFile), owner)
			case "replacement":
				writeRetentionJSON(t, p.replacementPath("rust", hostPlatform()), map[string]int{"schema": 99})
			}
			refreshed := false
			next := refresh
			err := applyRetirement(p, plan, func() (*PackageRetentionPlan, error) { refreshed = true; return next() })
			if err == nil || !refreshed {
				t.Fatalf("companion uncertainty did not use fresh inventory: %v %v", refreshed, err)
			}
			if got, err := os.ReadFile(filepath.Join(cargo, "payload")); err != nil || string(got) != "owned bytes" {
				t.Fatal("companion validation mutated first root", err)
			}
		})
	}
	// The same complete group must retire when every root is obsolete and owned.
	p, body := retentionProduction(t)
	for _, unit := range []string{"cargo", "rustup"} {
		retirementPayload(t, p, unit, filepath.Join(p.Layout.Packages, unit, "0.0.1"))
	}
	plan, refresh := expiredRetirement(t, p, body)
	if err := applyRetirement(p, plan, refresh); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"cargo", "rustup"} {
		if _, err := os.Lstat(filepath.Join(p.Layout.Packages, unit, "0.0.1")); !os.IsNotExist(err) {
			t.Fatal("companion group was not retired", err)
		}
	}
}

func TestPackageRetirementPublicationAuthority(t *testing.T) {
	for _, mode := range []string{"owned", "newer", "profile-edit", "missing-authority", "unproven-identity", "preexisting-path", "rollback", "github"} {
		t.Run(mode, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retirementPayload(t, p, "jq", root)
			p.Layout.PlatformOS = "windows"
			p.Publisher.Layout = p.Layout
			p.Layout.Profiles[0].Shell = ShellPowerShell
			p.Publisher.Layout = p.Layout
			baseline := win32.EnvironmentValue{Value: `C:\UserBaseline`, Kind: win32.RegistryExpandString, Exists: true}
			if mode == "preexisting-path" {
				baseline.Value = root
			}
			store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{"Path": baseline})
			p.Publisher.userEnvironment = store
			request := PublicationRequest{Owner: "jq", Identity: PublicationIdentity{Catalog: p.Catalog.Digest, Platform: hostPlatform(), Version: "0.0.1", Roots: map[string]string{"jq": root}}, Variables: [][2]string{{"JAVA_HOME", root}}, PathEntries: []string{root}}
			if mode == "newer" {
				request.Identity.Version = "0.0.1.2"
				request.Identity.Roots["jq"] = filepath.Join(p.Layout.Packages, "jq", "0.0.1.2")
				request.PathEntries = []string{request.Identity.Roots["jq"]}
				request.Variables = [][2]string{{"JAVA_HOME", request.Identity.Roots["jq"]}}
			}
			if err := p.Publisher.Publish(request); err != nil {
				t.Fatal(err)
			}
			receipt, _ := p.Publisher.publicationOwnershipPath("jq")
			if mode == "profile-edit" {
				file := p.Layout.Profiles[0].Path
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, append(data, []byte("# unrelated user suffix\n")...), 0o600); err != nil {
					t.Fatal(err)
				}
				data, err = os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				data = []byte(strings.Replace(string(data), "JAVA_HOME", "USER_EDIT", 1))
				if err := os.WriteFile(file, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "missing-authority" {
				if err := os.Remove(receipt); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "unproven-identity" {
				record, _, _, err := p.Publisher.readPublicationOwnership("jq")
				if err != nil {
					t.Fatal(err)
				}
				record.Identity.Catalog = ""
				writeRetentionJSON(t, receipt, record)
			}
			if mode == "rollback" {
				p.Publisher.beforeCommit = func(kind, _ string, _ int) error {
					if kind == "registry" {
						return errors.New("retraction failure")
					}
					return nil
				}
			}
			if mode == "github" {
				p.Publisher.Target = PublisherGitHub
			}
			before, err := os.ReadFile(p.Layout.Profiles[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			plan, refresh := expiredRetirement(t, p, body)
			refreshed := false
			err = applyRetirement(p, plan, func() (*PackageRetentionPlan, error) { refreshed = true; return refresh() })
			// An edit inside Infra's own block is Infra's to re-own; the user's suffix stays.
			safe := mode == "owned" || mode == "newer" || mode == "profile-edit"
			if !refreshed {
				t.Fatal("retirement skipped fresh inventory")
			}
			if safe {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(root); !os.IsNotExist(err) {
					t.Fatal("proven obsolete root not retired", err)
				}
				if mode == "newer" {
					after, err := os.ReadFile(p.Layout.Profiles[0].Path)
					if err != nil || string(after) != string(before) {
						t.Fatal("newer publication changed", err)
					}
					assertEnvironmentValue(t, store, "JAVA_HOME", win32.EnvironmentValue{Value: request.Variables[0][1], Kind: win32.RegistryString, Exists: true})
				} else {
					assertEnvironmentValue(t, store, "JAVA_HOME", win32.EnvironmentValue{})
					assertEnvironmentValue(t, store, "Path", baseline)
				}
				if mode == "profile-edit" {
					after, err := os.ReadFile(p.Layout.Profiles[0].Path)
					if err != nil || strings.Contains(string(after), "USER_EDIT") || !strings.Contains(string(after), "# unrelated user suffix\n") {
						t.Fatalf("retirement did not re-own the edited block alone: %q %v", after, err)
					}
				}
			} else {
				if err == nil {
					t.Fatal("unproven publication authorized retirement")
				}
				if got, err := os.ReadFile(filepath.Join(root, "payload")); err != nil || string(got) != "owned bytes" {
					t.Fatal("publication conflict changed payload", err)
				}
				after, err := os.ReadFile(p.Layout.Profiles[0].Path)
				if err != nil || string(after) != string(before) {
					t.Fatal("failed retraction changed publication", err)
				}
				if mode == "rollback" {
					p.Publisher.beforeCommit = nil
					plan, _ = refresh()
					if err := applyRetirement(p, plan, refresh); err != nil {
						t.Fatal("rolled back retirement could not resume", err)
					}
				}
			}
		})
	}
}

func TestPackageRetirementRejectsChangedRecoveryAuthority(t *testing.T) {
	for _, fault := range []string{"schema", "unknown-field", "noncanonical", "oversized", "physical", "owner", "companion", "sibling", "files", "capsule", "owner-file", "checkpoint", "checkpoint-generation", "state-link", "sibling-link", "foreign-file", "journal-edit"} {
		t.Run(fault, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retirementPayload(t, p, "jq", root)
			plan, refresh := expiredRetirement(t, p, body)
			var sibling string
			p.replacementCheckpoint = func(point, path string) {
				if point == "retirement-detached" {
					sibling = path
					panic("interrupted")
				}
			}
			func() { defer func() { _ = recover() }(); _ = applyRetirement(p, plan, refresh) }()
			if sibling == "" {
				t.Fatal("retirement did not detach with durable intent")
			}
			p.replacementCheckpoint = nil
			path := filepath.Join(p.Layout.State, "package-retirement-"+hostPlatform()+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var journal retirementJournalFixture
			if err := json.Unmarshal(data, &journal); err != nil {
				t.Fatal(err)
			}
			entry := &journal.Roots[0]
			switch fault {
			case "schema":
				journal.Schema = 99
			case "unknown-field":
				data = append(append([]byte{}, data[:len(data)-2]...), []byte(`,"future":true}`)...)
			case "noncanonical":
				data, err = json.MarshalIndent(journal, "", "  ")
			case "oversized":
				data = []byte(strings.Repeat(" ", maxPublicationJournalBytes+1))
			case "physical":
				entry.Physical = "foreign"
			case "owner":
				entry.Owner.Owner = strings.Repeat("c", 64)
			case "companion":
				journal.Roots = []retirementRootFixture{}
			case "sibling":
				entry.Sibling = root
			case "files":
				entry.Files = []ownedFile{}
			case "capsule":
				entry.Capsule = []byte("tampered")
			case "owner-file":
				entry.File.Data = append(append([]byte{}, entry.File.Data[:len(entry.File.Data)-2]...), []byte(`,"foreign":true}`)...)
				if err := os.WriteFile(filepath.Join(sibling, managedOwnerFile), entry.File.Data, os.FileMode(entry.File.Mode)); err != nil {
					t.Fatal(err)
				}
			case "checkpoint":
				writeRetentionJSON(t, p.packageRetentionPath(hostPlatform()), packageRetentionCheckpoint{Schema: 1, Generation: 2, Observations: []packageObservation{}})
			case "checkpoint-generation":
				checkpoint, _, err := p.readPackageRetention(hostPlatform(), time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC))
				if err != nil {
					t.Fatal(err)
				}
				checkpoint.Generation++
				writeRetentionJSON(t, p.packageRetentionPath(hostPlatform()), checkpoint)
			case "state-link":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Skip(err)
				}
			case "sibling-link":
				if err := os.Rename(sibling, sibling+".physical"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(sibling+".physical", sibling); err != nil {
					t.Skip(err)
				}
			case "foreign-file":
				if err := os.WriteFile(filepath.Join(sibling, "foreign"), []byte("preserve"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "journal-edit":
			}
			if slices.Contains([]string{"unknown-field", "noncanonical", "oversized"}, fault) {
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if slices.Contains([]string{"schema", "physical", "owner", "companion", "sibling", "files", "capsule", "owner-file"}, fault) {
				writeRetentionJSON(t, path, journal)
			}
			fresh, err := refresh()
			if fault == "journal-edit" && err == nil {
				// Change the authority after discovery but before application.
				writeRetentionJSON(t, path, map[string]int{"schema": 99})
			}
			if err == nil {
				err = applyRetirement(p, fresh, refresh)
			}
			if err == nil {
				t.Fatal("tampered recovery authority accepted")
			}
			if got, err := os.ReadFile(filepath.Join(sibling, "payload")); err != nil || string(got) != "owned bytes" {
				t.Fatal("tampered recovery lost bytes", err)
			}
		})
	}
}

func TestPackageRetirementRevalidatesAuthorityBeforeDetachment(t *testing.T) {
	for _, fault := range []string{"checkpoint-after-refresh", "checkpoint-after-intent", "journal-after-intent"} {
		t.Run(fault, func(t *testing.T) {
			p, body := retentionProduction(t)
			root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
			retirementPayload(t, p, "jq", root)
			plan, refresh := expiredRetirement(t, p, body)
			mutate := func() {
				if fault == "journal-after-intent" {
					writeRetentionJSON(t, filepath.Join(p.Layout.State, "package-retirement-"+hostPlatform()+".json"), map[string]int{"schema": 99})
				} else {
					writeRetentionJSON(t, p.packageRetentionPath(hostPlatform()), packageRetentionCheckpoint{Schema: 1, Generation: 99, Observations: []packageObservation{}})
				}
			}
			if fault != "checkpoint-after-refresh" {
				p.replacementCheckpoint = func(point, _ string) {
					if point == "retirement-intent" {
						mutate()
					}
				}
			}
			err := applyRetirement(p, plan, func() (*PackageRetentionPlan, error) {
				fresh, err := refresh()
				if fault == "checkpoint-after-refresh" {
					mutate()
				}
				return fresh, err
			})
			if err == nil {
				t.Fatal("changed authority accepted")
			}
			if got, err := os.ReadFile(filepath.Join(root, "payload")); err != nil || string(got) != "owned bytes" {
				t.Fatal("authority changed before detachment but bytes were lost", err)
			}
		})
	}
}

func TestPackageRetentionObservationCannotOverwriteRetirementIntent(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retirementPayload(t, p, "jq", root)
	plan, refresh := expiredRetirement(t, p, body)
	p.replacementCheckpoint = func(point, _ string) {
		if point == "retirement-detached" {
			panic("interrupted")
		}
	}
	func() { defer func() { _ = recover() }(); _ = applyRetirement(p, plan, refresh) }()
	p.replacementCheckpoint = nil
	fresh, err := refresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyPackageRetention(fresh); err == nil {
		t.Fatal("observation overwrote pending retirement checkpoint authority")
	}
	if err := applyRetirement(p, fresh, refresh); err != nil {
		t.Fatal("pending retirement was not resumable", err)
	}
}

func TestPackageRetirementRecoveryHonorsChangedRetention(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retirementPayload(t, p, "jq", root)
	plan, refresh := expiredRetirement(t, p, body)
	p.replacementCheckpoint = func(point, _ string) {
		if point == "retirement-intent" {
			panic("interrupted")
		}
	}
	func() { defer func() { _ = recover() }(); _ = applyRetirement(p, plan, refresh) }()
	p.replacementCheckpoint = nil
	fresh := func() (*PackageRetentionPlan, error) {
		return p.PlanPackageRetention(hostPlatform(), retentionSnapshots(body), 1, true, 24*time.Hour, time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC))
	}
	plan, err := fresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyRetirement(p, plan, fresh); err == nil {
		t.Fatal("longer retention did not preserve pending retirement")
	}
	if _, err := os.Stat(filepath.Join(root, "payload")); err != nil {
		t.Fatal("changed retention lost payload", err)
	}
}

// Exact wire shapes let the assertions also run on the observation-only base.
type retirementJournalFixture struct {
	Schema    int                     `json:"schema"`
	Platform  string                  `json:"platform"`
	Token     string                  `json:"token"`
	Authority string                  `json:"checkpoint"`
	Retracted bool                    `json:"retracted"`
	Roots     []retirementRootFixture `json:"roots"`
}
type retirementRootFixture struct {
	Path     string             `json:"path"`
	Sibling  string             `json:"sibling"`
	Physical string             `json:"physical"`
	Owner    PackageIdentity    `json:"owner"`
	Manifest managedOwner       `json:"manifest"`
	File     persistedFileState `json:"file"`
	Files    []ownedFile        `json:"files"`
	Capsule  []byte             `json:"capsule"`
	Detached bool               `json:"detached"`
}

func TestPackageRetirementPreservesWholeGroupWhenCompanionChanges(t *testing.T) {
	for _, point := range []string{"retirement-retracted", "retirement-detached"} {
		t.Run(point, func(t *testing.T) {
			p, body := retentionProduction(t)
			cargo := filepath.Join(p.Layout.Packages, "cargo", "0.0.1")
			rustup := filepath.Join(p.Layout.Packages, "rustup", "0.0.1")
			retirementPayload(t, p, "cargo", cargo)
			retirementPayload(t, p, "rustup", rustup)
			plan, refresh := expiredRetirement(t, p, body)
			changed := false
			p.replacementCheckpoint = func(stage, _ string) {
				if stage == point && !changed {
					changed = true
					if err := os.WriteFile(filepath.Join(rustup, "foreign"), []byte("preserve"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := applyRetirement(p, plan, refresh); err == nil {
				t.Fatal("companion changed while retracting but retirement continued")
			}
			if !changed {
				t.Fatal("checkpoint not reached")
			}
			for _, root := range []string{cargo, rustup} {
				paths := []string{root}
				siblings, err := filepath.Glob(root + ".retired-*")
				if err != nil {
					t.Fatal(err)
				}
				paths = append(paths, siblings...)
				found := false
				for _, path := range paths {
					if data, err := os.ReadFile(filepath.Join(path, "payload")); err == nil && string(data) == "owned bytes" {
						found = true
					}
				}
				if !found {
					t.Fatalf("companion uncertainty lost owned bytes at %s", root)
				}
				if point == "retirement-retracted" {
					if _, err := os.Stat(filepath.Join(root, "payload")); err != nil {
						t.Fatal("changed companion was detached", err)
					}
				}
			}
		})
	}
}

func TestPackageRetirementRejectsDuplicateCleanupCapture(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retirementPayload(t, p, "jq", root)
	plan, refresh := expiredRetirement(t, p, body)
	capture := ""
	p.replacementCheckpoint = func(point, path string) {
		if point == "cleanup-captured" {
			capture = path
			panic("interrupted")
		}
	}
	func() { defer func() { _ = recover() }(); _ = applyRetirement(p, plan, refresh) }()
	p.replacementCheckpoint = nil
	if capture == "" {
		t.Fatal("cleanup did not reach a captured payload")
	}
	sibling := filepath.Dir(filepath.Dir(capture))
	if err := os.WriteFile(filepath.Join(sibling, "payload"), []byte("owned bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := refresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyRetirement(p, plan, refresh); err == nil {
		t.Fatal("duplicate cleanup source accepted")
	}
	if got, err := os.ReadFile(capture); err != nil || string(got) != "owned bytes" {
		t.Fatal("duplicate cleanup source lost frozen capture", err)
	}
}

func TestPackageRetirementFreezesGeneratedSDKFilesAcrossRecovery(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "flutter", "0.0.1")
	retirementPayload(t, p, "flutter", root)
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	owner, err := readOwner(root, "flutter", "flutter", hostPlatform())
	if err != nil {
		t.Fatal(err)
	}
	owner.GeneratedCaches = []catalog.GeneratedCachePolicy{catalog.CacheFlutterBin}
	owner.Files, err = ownershipSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	data, err := ownerBody(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, managedOwnerFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(root, "bin", "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "artifact"), []byte("generated before retirement"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, refresh := expiredRetirement(t, p, body)
	sibling := ""
	p.replacementCheckpoint = func(point, path string) {
		if point == "cleanup-captured" {
			sibling = filepath.Dir(filepath.Dir(path))
			panic("interrupted")
		}
	}
	func() { defer func() { _ = recover() }(); _ = applyRetirement(p, plan, refresh) }()
	p.replacementCheckpoint = nil
	if sibling == "" {
		t.Fatal("generated SDK retirement did not reach frozen cleanup")
	}
	foreign := filepath.Join(sibling, "bin", "cache", "after-intent")
	if err := os.WriteFile(foreign, []byte("preserve new bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err = refresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyRetirement(p, plan, refresh); err == nil {
		t.Fatal("recovery adopted new generated SDK bytes")
	}
	if got, err := os.ReadFile(foreign); err != nil || string(got) != "preserve new bytes" {
		t.Fatal("new generated file lost", err)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	plan, err = refresh()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyRetirement(p, plan, refresh); err != nil {
		t.Fatal("frozen SDK cleanup failed to resume", err)
	}
	if _, err := os.Lstat(sibling); !os.IsNotExist(err) {
		t.Fatal("frozen SDK sibling survived cleanup", err)
	}
}

func TestPackageRetirementIncompleteInventoryDoesNotLockUnprovenPayloads(t *testing.T) {
	p, body := retentionProduction(t)
	parent := filepath.Join(t.TempDir(), "managed parent")
	root := filepath.Join(parent, "child")
	retirementPayload(t, p, "jq", root)
	retentionOwner(t, p, "jq", "0.0.1", parent)
	old := *p.Catalog
	old.Digest = strings.Repeat("b", 64)
	scoped := Production{Catalog: &old, Layout: p.Layout}
	selection, _ := scoped.rootBasesPath(hostPlatform())
	writeRetentionJSON(t, selection, rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jq", Base: root}}})
	plan := retentionPlan(t, p, body, 1, true, time.Hour, time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC))
	refreshed := false
	_ = applyRetirement(p, plan, func() (*PackageRetentionPlan, error) {
		refreshed = true
		return p.PlanPackageRetention(hostPlatform(), retentionSnapshots(body), 1, true, time.Hour, time.Date(2026, 10, 26, 14, 0, 0, 0, time.UTC))
	})
	if !refreshed {
		t.Fatal("incomplete inventory was not refreshed")
	}
	if _, err := os.Lstat(filepath.Join(parent, ".child.keroack-root.lock")); !os.IsNotExist(err) {
		t.Fatal("incomplete inventory wrote a lock inside an unproven payload", err)
	}
}

func TestPackageRetirementConcurrentApplyRejectsStaleAuthority(t *testing.T) {
	p, body := retentionProduction(t)
	root := filepath.Join(p.Layout.Packages, "jq", "0.0.1")
	retirementPayload(t, p, "jq", root)
	first, refresh := expiredRetirement(t, p, body)
	second, err := refresh()
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, plan := range []*PackageRetentionPlan{first, second} {
		go func() { results <- applyRetirement(p, plan, refresh) }()
	}
	succeeded := 0
	conflicted := 0
	for range 2 {
		err := <-results
		if err == nil {
			succeeded++
		} else if strings.Contains(err.Error(), "changed") {
			conflicted++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent retirement authority: success=%d conflict=%d", succeeded, conflicted)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("serialized retirement left expired root", err)
	}
}

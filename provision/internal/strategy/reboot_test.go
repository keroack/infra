package strategy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestPendingRebootFailurePreventsNativeInstallation(t *testing.T) {
	for _, failure := range []string{"boot identity", "state path"} {
		t.Run(failure, func(t *testing.T) {
			cat, pkg := rebootTestCatalog()
			layout := testLayout(t)
			production := rebootProduction(cat, layout, bootIdentity{Marker: "boot", StartedAtUnixNano: 1}, false)
			if failure == "boot identity" {
				production.CurrentBoot = func() (bootIdentity, error) {
					return bootIdentity{}, errors.New("boot identity unavailable")
				}
			} else {
				if err := os.MkdirAll(layout.State, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(layout.State, "pending-reboot"), []byte("user data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			installs := 0
			production.Run = func(string, []string, []string) (CommandResult, error) {
				installs++
				return CommandResult{ExitCode: 3010}, nil
			}
			result := production.Install(pkg, "windows-x64", nil, nil)
			if !result.Blocked || installs != 0 {
				t.Fatalf("native installer ran without a saved handoff: installs=%d result=%#v", installs, result)
			}
			if failure == "state path" {
				body, err := os.ReadFile(filepath.Join(layout.State, "pending-reboot"))
				if err != nil || string(body) != "user data" {
					t.Fatalf("rejected state path changed: %q %v", body, err)
				}
			}
		})
	}
}

type rebootTestRuntime struct {
	*Production
}

func (r *rebootTestRuntime) Preflight([]catalog.Package, string, map[string]string) error {
	return nil
}

func TestPendingRebootSurvivesProductionProcessesAndVerifyDoesNotWrite(t *testing.T) {
	cat, pkg := rebootTestCatalog()
	layout := testLayout(t)
	roots := map[string]string{"flutter": filepath.Join(layout.Home, "flutter root")}
	beforeBoot := bootIdentity{Marker: "boot-a", StartedAtUnixNano: time.Now().Add(-time.Hour).UnixNano(), UptimeMillis: 3_600_000}
	afterBoot := bootIdentity{Marker: "boot-b", StartedAtUnixNano: time.Now().UnixNano(), UptimeMillis: 7_200_000}

	first := rebootProduction(cat, layout, beforeBoot, false)
	first.Run = func(string, []string, []string) (CommandResult, error) {
		first.CurrentBoot = func() (bootIdentity, error) {
			return bootIdentity{}, errors.New("boot query became unavailable during installation")
		}
		return CommandResult{ExitCode: 3010}, nil
	}
	firstEngine := engine.Engine{Catalog: cat, Platform: "windows-x64", Runtime: &rebootTestRuntime{Production: first}}
	firstSummary, err := firstEngine.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: pkg.ID, Roots: roots})
	if err != nil || firstSummary.Failures != 0 || !firstSummary.RebootRequired {
		t.Fatalf("initial reboot handoff failed: %#v %v", firstSummary, err)
	}
	statePath, err := first.pendingRebootPath(pkg)
	if err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	stateInfo, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !stateInfo.Mode().IsRegular() {
		t.Fatalf("pending state is not a regular file: %v", stateInfo.Mode())
	}
	if !hostIsWindows() && stateInfo.Mode().Perm() != 0o600 {
		t.Fatalf("pending state mode=%#o want 0600", stateInfo.Mode().Perm())
	}

	sameBoot := rebootProduction(cat, layout, beforeBoot, true)
	sameEngine := engine.Engine{Catalog: cat, Platform: "windows-x64", Runtime: &rebootTestRuntime{Production: sameBoot}}
	sameSummary, err := sameEngine.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: pkg.ID, Roots: roots})
	if err != nil || sameSummary.Failures != 1 || sameSummary.Probed[0].State != engine.ProbeBlocked || sameSummary.Probed[0].Detail != "reboot-required" {
		t.Fatalf("same-boot rerun was not blocked: %#v %v", sameSummary, err)
	}

	laterSameBoot := beforeBoot
	laterSameBoot.UptimeMillis += 7_200_000
	laterProduction := rebootProduction(cat, layout, laterSameBoot, true)
	laterResult := laterProduction.Probe(pkg, "windows-x64", roots)
	if laterResult.State != engine.ProbeBlocked || laterResult.Detail != "reboot-required" {
		t.Fatalf("elapsed time was mistaken for a reboot: %#v", laterResult)
	}

	changedBoot := rebootProduction(cat, layout, afterBoot, true)
	changedEngine := engine.Engine{Catalog: cat, Platform: "windows-x64", Runtime: &rebootTestRuntime{Production: changedBoot}}
	verifySummary, err := changedEngine.Execute(engine.Request{Action: "verify", SelectionKind: engine.SelectionPackageID, Selection: pkg.ID, Roots: roots})
	if err != nil || verifySummary.Failures != 0 {
		t.Fatalf("changed-boot verify did not become ready: %#v %v", verifySummary, err)
	}
	stateAfterVerify, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	stateInfoAfterVerify, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(stateAfterVerify) != string(stateBefore) || !stateInfoAfterVerify.ModTime().Equal(stateInfo.ModTime()) {
		t.Fatal("verify modified satisfied pending reboot state")
	}

	installSummary, err := changedEngine.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: pkg.ID, Roots: roots})
	if err != nil || installSummary.Failures != 0 || len(installSummary.Published) != 1 {
		t.Fatalf("changed-boot install did not publish: %#v %v", installSummary, err)
	}
	if _, err := os.Lstat(statePath); !os.IsNotExist(err) {
		t.Fatalf("satisfied pending state was retained after install publication: %v", err)
	}
}

func TestNativeInstallationWithoutRebootClearsItsPendingRecord(t *testing.T) {
	for _, exitCode := range []int{0, 42} {
		t.Run(fmt.Sprint(exitCode), func(t *testing.T) {
			cat, pkg := rebootTestCatalog()
			production := rebootProduction(cat, testLayout(t), bootIdentity{Marker: "boot", StartedAtUnixNano: 1}, false)
			statePath, err := production.pendingRebootPath(pkg)
			if err != nil {
				t.Fatal(err)
			}
			production.Run = func(string, []string, []string) (CommandResult, error) {
				if _, err := os.Stat(statePath); err != nil {
					t.Fatalf("native mutation started before handoff reservation: %v", err)
				}
				return CommandResult{ExitCode: exitCode}, nil
			}
			result := production.Install(pkg, "windows-x64", nil, nil)
			if result.Installed != (exitCode == 0) || result.RebootRequired {
				t.Fatalf("native outcome changed: %#v", result)
			}
			if _, err := os.Lstat(statePath); !os.IsNotExist(err) {
				t.Fatalf("completed non-reboot result retained pending state: %v", err)
			}
		})
	}

	t.Run("preflight failure", func(t *testing.T) {
		cat, pkg := rebootTestCatalog()
		production := rebootProduction(cat, testLayout(t), bootIdentity{Marker: "boot", StartedAtUnixNano: 1}, false)
		statePath, err := production.pendingRebootPath(pkg)
		if err != nil {
			t.Fatal(err)
		}
		production.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
		production.Run = func(string, []string, []string) (CommandResult, error) {
			t.Fatal("vendor installer ran after preflight failure")
			return CommandResult{}, nil
		}
		result := production.Install(pkg, "windows-x64", nil, nil)
		if !result.Blocked || result.RebootRequired {
			t.Fatalf("preflight failure claimed a reboot: %#v", result)
		}
		if _, err := os.Lstat(statePath); !os.IsNotExist(err) {
			t.Fatalf("preflight failure retained pending state: %v", err)
		}
	})
}

func TestInterruptedWindowsNativeInstallationKeepsPendingReboot(t *testing.T) {
	cases := []struct {
		name       string
		result     CommandResult
		err        error
		wantDetail string
	}{
		{name: "deadline", err: context.DeadlineExceeded, wantDetail: "context deadline exceeded"},
		{name: "signal", result: CommandResult{ExitCode: -1}, wantDetail: "exited -1"},
		{name: "windows deadline", result: CommandResult{ExitCode: 1}, err: context.DeadlineExceeded, wantDetail: "context deadline exceeded"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			cat, pkg := rebootTestCatalog()
			layout := testLayout(t)
			beforeBoot := bootIdentity{Marker: "boot-a", StartedAtUnixNano: time.Now().Add(-time.Hour).UnixNano()}
			afterBoot := bootIdentity{Marker: "boot-b", StartedAtUnixNano: time.Now().UnixNano()}
			first := rebootProduction(cat, layout, beforeBoot, false)
			statePath, err := first.pendingRebootPath(pkg)
			if err != nil {
				t.Fatal(err)
			}
			first.Run = func(string, []string, []string) (CommandResult, error) {
				if _, err := os.Lstat(statePath); err != nil {
					t.Fatalf("native mutation started before handoff reservation: %v", err)
				}
				return test.result, test.err
			}
			result := first.Install(pkg, "windows-x64", nil, nil)
			if !result.Blocked || result.Installed || result.RebootRequired || !strings.Contains(result.Detail, test.wantDetail) {
				t.Fatalf("interrupted native outcome: %#v", result)
			}
			if _, err := os.Lstat(statePath); err != nil {
				t.Fatalf("interrupted native installation lost pending state: %v", err)
			}

			sameBoot := rebootProduction(cat, layout, beforeBoot, true)
			sameEngine := engine.Engine{Catalog: cat, Platform: "windows-x64", Runtime: &rebootTestRuntime{Production: sameBoot}}
			sameSummary, err := sameEngine.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: pkg.ID})
			if err != nil || sameSummary.Failures != 1 || len(sameSummary.Published) != 0 || sameSummary.Probed[0].Detail != "reboot-required" {
				t.Fatalf("same-boot rerun was not blocked: %#v %v", sameSummary, err)
			}

			changedBoot := rebootProduction(cat, layout, afterBoot, true)
			changedEngine := engine.Engine{Catalog: cat, Platform: "windows-x64", Runtime: &rebootTestRuntime{Production: changedBoot}}
			changedSummary, err := changedEngine.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: pkg.ID})
			if err != nil || changedSummary.Failures != 0 || len(changedSummary.Published) != 1 {
				t.Fatalf("changed-boot rerun did not publish: %#v %v", changedSummary, err)
			}
			if _, err := os.Lstat(statePath); !os.IsNotExist(err) {
				t.Fatalf("satisfied pending state was retained: %v", err)
			}
		})
	}
}

func TestPendingRebootMalformedAndMismatchedStateBlock(t *testing.T) {
	cat, pkg := rebootTestCatalog()
	layout := testLayout(t)
	boot := bootIdentity{Marker: "boot-a", StartedAtUnixNano: time.Now().Add(-time.Hour).UnixNano(), UptimeMillis: 3_600_000}
	production := rebootProduction(cat, layout, boot, true)
	if _, err := production.writePendingReboot(pkg, "windows-x64", nil); err != nil {
		t.Fatal(err)
	}
	statePath, err := production.pendingRebootPath(pkg)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("mismatched user", func(t *testing.T) {
		original := production.CurrentUser
		production.CurrentUser = func() (string, error) { return "another-user", nil }
		defer func() { production.CurrentUser = original }()
		result := production.Probe(pkg, "windows-x64", nil)
		if result.State != engine.ProbeBlocked || !strings.Contains(result.Detail, "does not match") {
			t.Fatalf("mismatched state result: %#v", result)
		}
	})

	t.Run("malformed", func(t *testing.T) {
		if err := os.WriteFile(statePath, []byte("{\"schema\":1}\ntrailing"), 0o600); err != nil {
			t.Fatal(err)
		}
		result := production.Probe(pkg, "windows-x64", nil)
		if result.State != engine.ProbeBlocked || !strings.Contains(result.Detail, "malformed") {
			t.Fatalf("malformed state result: %#v", result)
		}
	})
}

func TestPendingRebootRejectsNonPhysicalState(t *testing.T) {
	cat, pkg := rebootTestCatalog()
	layout := testLayout(t)
	production := rebootProduction(cat, layout, bootIdentity{Marker: "boot-a", StartedAtUnixNano: time.Now().UnixNano()}, true)
	statePath, err := production.pendingRebootPath(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(layout.State, "user-owned.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, statePath); err != nil {
		t.Fatal(err)
	}
	result := production.Probe(pkg, "windows-x64", nil)
	if result.State != engine.ProbeBlocked || !strings.Contains(result.Detail, "unreadable") {
		t.Fatalf("non-physical state result: %#v", result)
	}
}

func rebootTestCatalog() (*catalog.Catalog, catalog.Package) {
	pkg := catalog.Package{
		ID:             "flutter-native",
		Strategy:       "package-manager",
		Probe:          catalog.Probe{Kind: catalog.ProbeNativePrerequisites, Executable: "cl"},
		Platforms:      []string{"windows-x64"},
		CompanionRoots: map[string][]string{"windows-x64": {"flutter"}},
		PlatformBindings: map[string]catalog.PlatformBinding{
			"windows-x64": {Backend: "winget", InstallIDs: []string{"Microsoft.VisualStudio.2022.BuildTools"}},
		},
	}
	pkg = validTestPackage(pkg, "windows-x64")
	pkg.Baselines = map[string]string{"windows-x64": "1.0.0"}
	cat := &catalog.Catalog{
		Packages: map[string]catalog.Package{pkg.ID: pkg},
		Platforms: map[string]catalog.Platform{
			"windows-x64": {ID: "windows-x64"},
		},
		RootUnits: map[string]catalog.RootUnit{
			"flutter": {ID: "flutter", Override: true},
		},
	}
	return cat, pkg
}

func rebootProduction(cat *catalog.Catalog, layout Layout, boot bootIdentity, installed bool) *Production {
	production := newTestProduction(cat, layout)
	production.CurrentUser = func() (string, error) { return "DOMAIN\\alice", nil }
	production.CurrentBoot = func() (bootIdentity, error) { return boot, nil }
	production.LookPath = func(name string) (string, error) {
		if name == "winget" || (installed && name == "cl") {
			return filepath.Join("C:", name+".exe"), nil
		}
		return "", os.ErrNotExist
	}
	return production
}

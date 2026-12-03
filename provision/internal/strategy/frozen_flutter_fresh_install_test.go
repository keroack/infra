package strategy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func frozenFlutterProduction(t *testing.T) (*Production, engine.Request) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("frozen Flutter fresh installation requires Linux")
	}
	return frozenFlutterProductionForPlatform(t, "linux")
}

func frozenFlutterProductionForPlatform(t *testing.T, platform string) (*Production, engine.Request) {
	t.Helper()
	cat, err := catalog.LoadForFrozenFlutterFreshInstall("../catalog/testdata/frozen_flutter_catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	layout.PlatformOS = platform
	layout.Packages = filepath.Join(t.TempDir(), "fresh packages with spaces")
	p := newTestProduction(cat, layout)
	return p, engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackage, Selection: "flutter", Roots: map[string]string{"flutter": filepath.Join(t.TempDir(), "fresh SDK parent", "flutter")}, Elevation: "never", FreshFrozenFlutter: true}
}
func TestFrozenFlutterFreshInstallSessionRefusesOccupiedRootBeforeRecovery(t *testing.T) {
	for _, kind := range []string{"directory", "file", "link", "dangling link", "ready"} {
		t.Run(kind, func(t *testing.T) {
			p, request := frozenFlutterProduction(t)
			root := request.Roots["flutter"]
			if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "file":
				if err := os.WriteFile(root, []byte("foreign"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "link", "dangling link":
				target := filepath.Join(t.TempDir(), "target")
				if kind == "link" {
					if err := os.Mkdir(target, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, root); err != nil {
					t.Skip(err)
				}
			case "directory", "ready":
				if err := os.Mkdir(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if kind == "ready" {
					if err := writeReceipt(filepath.Join(root, managedOwnerFile), "foreign owner\n"); err != nil {
						t.Fatal(err)
					}
				}
			}
			before, err := os.Lstat(root)
			if err != nil {
				t.Fatal(err)
			}
			release, err := p.BeginInstall(request)
			if err == nil {
				release()
				t.Fatal("fresh session accepted occupied root")
			}
			after, err := os.Lstat(root)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("occupied root changed: %v", err)
			}
		})
	}
}
func TestFrozenFlutterFreshInstallSessionRefusesPendingState(t *testing.T) {
	for _, directory := range []string{"replacements", "publication-authority"} {
		t.Run(directory, func(t *testing.T) {
			p, request := frozenFlutterProduction(t)
			path := filepath.Join(p.Layout.State, directory, "linux-x64-flutter.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			body := []byte("unexpected pending state\n")
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			release, err := p.BeginInstall(request)
			if err == nil {
				release()
				t.Fatal("fresh session accepted pending state")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(body, after) {
				t.Fatalf("pending state changed: %v", err)
			}
		})
	}
}
func TestFrozenFlutterFreshInstallSessionRejectsInvalidRequestBeforeLock(t *testing.T) {
	p, request := frozenFlutterProduction(t)
	request.Elevation = "allow"
	release, err := p.BeginInstall(request)
	if err == nil {
		release()
		t.Fatal("invalid fresh request accepted")
	}
	if _, err := os.Lstat(p.Layout.State); !os.IsNotExist(err) {
		t.Fatalf("invalid fresh request accessed lock state: %v", err)
	}
}

// Small archives exercise the private transaction seam; public entry points always
// require the exact frozen catalogue and its independent 1,576,174,568-byte supply.
func syntheticFreshFlutter(t *testing.T) (*Production, catalog.Package, string, []byte, map[string]string) {
	t.Helper()
	p, request := frozenFlutterProduction(t)
	payload, _ := metadataArchive(t, "tar-gz", false)
	pkg := p.Catalog.Packages["flutter"]
	pkg.Probe = catalog.Probe{Kind: catalog.ProbeFileIdentity, Executable: "bin/cache/tool snapshot"}
	pkg.Requirements["linux-x64"] = catalog.Requirement{Privilege: "none"}
	p.Catalog.Packages[pkg.ID] = pkg
	artifact := catalog.Artifact{ID: "flutter-linux-x64", Version: "3.47.4", Platform: "linux-x64", Architecture: "x64", Kind: "archive", URL: "https://must-not-contact.invalid/sdk", SHA256: sha256Hex(payload), Archive: ptr("tar-gz"), ArchiveRootName: ptr("sdk"), ArchiveRootMode: ptr("implicit"), InstalledExecutable: ptr("bin/cache/tool snapshot")}
	p.Catalog.Artifacts[artifact.ID] = artifact
	if err := os.MkdirAll(p.Layout.Cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		t.Error("fresh installation attempted HTTP")
		return nil, fmt.Errorf("network disabled")
	})}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Error("fresh installation launched SDK or installer")
		return CommandResult{}, fmt.Errorf("no process allowed")
	}
	p.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		t.Error("fresh installation launched a probe process")
		return CommandResult{}, fmt.Errorf("no process allowed")
	}
	p.RunEnvironment = func(context.Context, string, []string, []string) (CommandResult, error) {
		t.Error("fresh installation launched an environment process")
		return CommandResult{}, fmt.Errorf("no process allowed")
	}
	p.RunInput = func(string, []string, []string, io.Reader) (CommandResult, error) {
		t.Error("fresh installation launched a process with input")
		return CommandResult{}, fmt.Errorf("no process allowed")
	}
	return p, pkg, request.Roots["flutter"], payload, request.Roots
}

func beginSyntheticFresh(t *testing.T, p *Production, root string, length int64) {
	t.Helper()
	if err := p.beginFrozenFlutterFreshInstall(root, length); err != nil {
		t.Fatal(err)
	}
}
func TestFrozenFlutterFreshInstallTransactionPreservesFreshnessAndIdentity(t *testing.T) {
	p, pkg, root, payload, roots := syntheticFreshFlutter(t)
	beforeIdentity := desiredManagedIdentity(p, pkg, "linux-x64")
	beforeReceipt := p.packageReceiptContents(pkg, "linux-x64")
	beginSyntheticFresh(t, p, root, int64(len(payload)))
	swapped := false
	p.replacementCheckpoint = func(event, path string) {
		if event != "fresh-before-swap" {
			return
		}
		swapped = true
		if path != root {
			t.Fatalf("wrong swap root %s", path)
		}
		transaction := p.pendingReplacement
		if transaction.Token == "" || len(transaction.Roots) != 1 || transaction.Roots[0].HadPrevious || transaction.Receipt != beforeReceipt {
			t.Fatalf("fresh transaction identity: %#v", transaction)
		}
		stage := transaction.Roots[0].Stage
		info, err := os.Stat(stage)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("stage is not private: %v %v", info, err)
		}
		owner, err := readOwner(stage, pkg.ID, "flutter", "linux-x64")
		if err != nil || owner.Identity != beforeIdentity || owner.Transaction != transaction.Token {
			t.Fatalf("stage owner: %#v %v", owner, err)
		}
	}
	result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
	if !result.Installed || result.Blocked {
		t.Fatalf("fresh install: %#v", result)
	}
	if !swapped {
		t.Fatal("fresh transaction bypassed guarded swap")
	}
	if probe := p.Probe(pkg, "linux-x64", roots); probe.State != engine.ProbeReady {
		t.Fatalf("fresh root not ready: %#v", probe)
	}
	if err := p.PublishEnv(pkg, "linux-x64", roots); err != nil {
		t.Fatal(err)
	}
	if err := p.CompleteInstall(pkg, "linux-x64", true); err != nil {
		t.Fatal(err)
	}
	_, times := metadataArchive(t, "tar-gz", false)
	for name, want := range times {
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil || !info.ModTime().Equal(want) {
			t.Fatalf("genuine freshness %s: %v %v", name, info, err)
		}
	}
	if desiredManagedIdentity(p, pkg, "linux-x64") != beforeIdentity || p.packageReceiptContents(pkg, "linux-x64") != beforeReceipt || p.Catalog.Artifacts["flutter-linux-x64"].Size != nil {
		t.Fatal("independent length changed catalogue/owner/receipt identity")
	}
	if _, err := os.Lstat(p.replacementPath(pkg.ID, "linux-x64")); !os.IsNotExist(err) || p.pendingReplacement != nil {
		t.Fatalf("completed transaction retained: %v", err)
	}
	saved, _, err := p.readRootBases("linux-x64")
	if err != nil || saved["flutter"] != root {
		t.Fatalf("root not published: %v %v", saved, err)
	}
}
func TestFrozenFlutterFreshInstallCacheFailuresNeverAcquireOrRun(t *testing.T) {
	for _, kind := range []string{"missing", "corrupt", "wrong length", "invalid archive"} {
		t.Run(kind, func(t *testing.T) {
			p, pkg, root, payload, roots := syntheticFreshFlutter(t)
			artifact := p.Catalog.Artifacts["flutter-linux-x64"]
			cache := filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact))
			length := int64(len(payload))
			switch kind {
			case "missing":
				if err := os.Remove(cache); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(cache, []byte("corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "wrong length":
				length++
			case "invalid archive":
				payload = []byte("invalid archive")
				length = int64(len(payload))
				artifact.SHA256 = sha256Hex(payload)
				p.Catalog.Artifacts[artifact.ID] = artifact
				if err := os.WriteFile(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)), payload, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			beginSyntheticFresh(t, p, root, length)
			result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
			if result.Installed || !result.Blocked {
				t.Fatalf("invalid supply installed: %#v", result)
			}
			if err := p.CompleteInstall(pkg, "linux-x64", false); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatalf("failed fresh root retained: %v", err)
			}
			if _, err := os.Lstat(p.replacementPath(pkg.ID, "linux-x64")); !os.IsNotExist(err) {
				t.Fatalf("failed transaction retained: %v", err)
			}
		})
	}
}
func TestFrozenFlutterFreshInstallRefusesChangedAncestorsAndLateCollisions(t *testing.T) {
	for _, kind := range []string{"changed ancestor", "occupied after session", "late file", "late owned root"} {
		t.Run(kind, func(t *testing.T) {
			p, pkg, root, payload, roots := syntheticFreshFlutter(t)
			if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
				t.Fatal(err)
			}
			beginSyntheticFresh(t, p, root, int64(len(payload)))
			foreign := []byte("preserve foreign bytes")
			sentinel := root
			switch kind {
			case "changed ancestor":
				parent := filepath.Dir(root)
				if err := os.Rename(parent, parent+" original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				sentinel = filepath.Join(parent, "foreign")
				if err := os.WriteFile(sentinel, foreign, 0o600); err != nil {
					t.Fatal(err)
				}
			case "occupied after session":
				if err := os.WriteFile(root, foreign, 0o600); err != nil {
					t.Fatal(err)
				}
			case "late file", "late owned root":
				if kind == "late owned root" {
					sentinel = filepath.Join(root, "foreign")
				}
				p.replacementCheckpoint = func(event, _ string) {
					if event != "fresh-before-swap" {
						return
					}
					if kind == "late owned root" {
						if err := os.Mkdir(root, 0o700); err != nil {
							t.Fatal(err)
						}
						if err := writeReceipt(filepath.Join(root, managedOwnerFile), "foreign owner\n"); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.WriteFile(sentinel, foreign, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
			if result.Installed || !result.Blocked {
				t.Fatalf("conflict installed: %#v", result)
			}
			_ = p.CompleteInstall(pkg, "linux-x64", false)
			after, err := os.ReadFile(sentinel)
			if err != nil || !bytes.Equal(after, foreign) {
				t.Fatalf("foreign bytes changed: %q %v", after, err)
			}
		})
	}
}
func TestFrozenFlutterFreshInstallPublicationFailureRollsBackAbsentRoot(t *testing.T) {
	p, pkg, root, payload, roots := syntheticFreshFlutter(t)
	beginSyntheticFresh(t, p, root, int64(len(payload)))
	result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
	if !result.Installed || result.Blocked {
		t.Fatalf("fresh install: %#v", result)
	}
	profile := p.Layout.Profiles[0].Path
	foreign := []byte("foreign profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(profile, "foreign")
	if err := os.WriteFile(sentinel, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.PublishEnv(pkg, "linux-x64", roots); err == nil {
		t.Fatal("publication collision accepted")
	}
	if err := p.CompleteInstall(pkg, "linux-x64", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("fresh rollback retained root: %v", err)
	}
	after, err := os.ReadFile(sentinel)
	if err != nil || !bytes.Equal(after, foreign) {
		t.Fatal("publication rollback changed foreign bytes")
	}
}
func TestFrozenFlutterFreshInstallInterruptedTransactionRequiresOrdinaryRecovery(t *testing.T) {
	p, pkg, root, payload, roots := syntheticFreshFlutter(t)
	beginSyntheticFresh(t, p, root, int64(len(payload)))
	result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
	if !result.Installed || result.Blocked {
		t.Fatalf("fresh install: %#v", result)
	}
	journal, err := os.ReadFile(p.replacementPath(pkg.ID, "linux-x64"))
	if err != nil {
		t.Fatal(err)
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	if err := resumed.beginFrozenFlutterFreshInstall(root, int64(len(payload))); err == nil {
		t.Fatal("interrupted transaction accepted as fresh")
	}
	after, err := os.ReadFile(p.replacementPath(pkg.ID, "linux-x64"))
	if err != nil || !bytes.Equal(journal, after) {
		t.Fatal("fresh retry recovered pending transaction")
	}
	// The existing recovery path, with its original publication context, owns recovery.
	if err := resumed.recoverReplacements(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("ordinary recovery retained fresh root: %v", err)
	}
}

func TestFrozenFlutterFreshInstallSessionScopesContext(t *testing.T) {
	p, request := frozenFlutterProduction(t)
	release, err := p.BeginInstall(request)
	if err != nil {
		t.Fatal(err)
	}
	fresh := p.frozenFlutterFresh
	if fresh == nil || fresh.path != request.Roots["flutter"] || fresh.bytes != catalog.FrozenFlutterArchiveBytes {
		release()
		t.Fatal("fresh session context missing")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if p.frozenFlutterFresh != nil {
		t.Fatal("fresh context survived its session")
	}
}
func TestFrozenFlutterFreshInstallSessionRejectsOtherRuntimePlatformsBeforeLock(t *testing.T) {
	for _, platform := range []string{"macos", "windows"} {
		p, request := frozenFlutterProductionForPlatform(t, platform)
		release, err := p.BeginInstall(request)
		if err == nil {
			release()
			t.Fatalf("fresh session accepted runtime platform %s", platform)
		}
		if _, err := os.Lstat(p.Layout.State); !os.IsNotExist(err) {
			t.Fatalf("unsupported runtime platform accessed state: %v", err)
		}
	}
}

func TestFrozenFlutterFreshInstallRefusesRecoverableStageBeforeRecovery(t *testing.T) {
	p, request := frozenFlutterProduction(t)
	root := request.Roots["flutter"]
	token := "abcdefghijklmnopqrstuvwxyz"
	stage := root + ".stage-" + token
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(stage, replacementMarker)
	if err := writeReceipt(marker, token+"\n"); err != nil {
		t.Fatal(err)
	}
	transaction := &managedReplacement{Schema: 1, Package: "flutter", Platform: "linux-x64", Token: token, Phase: "staging", Receipt: p.packageReceiptContents(p.Catalog.Packages["flutter"], "linux-x64"), Roots: []replacementRoot{{Unit: "flutter", Active: root, Stage: stage, Previous: root + ".previous-" + token}}}
	if err := p.saveReplacement(transaction); err != nil {
		t.Fatal(err)
	}
	journal := p.replacementPath("flutter", "linux-x64")
	before, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	release, err := p.BeginInstall(request)
	if err == nil {
		release()
		t.Fatal("fresh session recovered an absent-root pending stage")
	}
	after, err := os.ReadFile(journal)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("fresh session changed recoverable journal")
	}
	body, err := os.ReadFile(marker)
	if err != nil || string(body) != token+"\n" {
		t.Fatal("fresh session changed recoverable stage")
	}
}

func TestFrozenFlutterFreshInstallOwnershipAndReceiptFailuresPreserveConflict(t *testing.T) {
	for _, name := range []string{managedOwnerFile, filepath.Join(".keroack-receipts", "flutter")} {
		t.Run(name, func(t *testing.T) {
			p, pkg, root, payload, roots := syntheticFreshFlutter(t)
			beginSyntheticFresh(t, p, root, int64(len(payload)))
			result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
			if !result.Installed || result.Blocked {
				t.Fatalf("fresh install: %#v", result)
			}
			path := filepath.Join(root, name)
			foreign := []byte("changed metadata\n")
			if err := os.WriteFile(path, foreign, 0o600); err != nil {
				t.Fatal(err)
			}
			if probe := p.Probe(pkg, "linux-x64", roots); probe.State == engine.ProbeReady {
				t.Fatal("changed owner/receipt reported ready")
			}
			if err := p.CompleteInstall(pkg, "linux-x64", false); err == nil {
				t.Fatal("rollback deleted conflicted root")
			}
			body, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(body, foreign) {
				t.Fatal("rollback changed foreign metadata")
			}
			if _, err := os.Stat(p.replacementPath(pkg.ID, "linux-x64")); err != nil {
				t.Fatal("rollback lost conflict journal")
			}
		})
	}
}

func TestFrozenFlutterFreshInstallNoReplacePreservesLastMomentCollision(t *testing.T) {
	p, pkg, root, payload, roots := syntheticFreshFlutter(t)
	beginSyntheticFresh(t, p, root, int64(len(payload)))
	foreign := []byte("last moment collision")
	reached := false
	p.replacementCheckpoint = func(event, _ string) {
		if event != "fresh-before-rename" {
			return
		}
		reached = true
		if err := os.WriteFile(root, foreign, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
	if !reached || result.Installed || !result.Blocked {
		t.Fatalf("rename collision accepted: reached=%t %#v", reached, result)
	}
	if err := p.CompleteInstall(pkg, "linux-x64", false); err == nil {
		t.Fatal("conflicting transaction silently rolled back")
	}
	after, err := os.ReadFile(root)
	if err != nil || !bytes.Equal(after, foreign) {
		t.Fatal("no-replace/rollback changed collision bytes")
	}
	if _, err := os.Stat(p.replacementPath(pkg.ID, "linux-x64")); err != nil {
		t.Fatal("collision lost pending transaction")
	}
}

func TestFrozenFlutterFreshInstallRefusesAncestorChangedAtRename(t *testing.T) {
	p, pkg, root, payload, roots := syntheticFreshFlutter(t)
	beginSyntheticFresh(t, p, root, int64(len(payload)))
	foreign := []byte("foreign stage under changed ancestor")
	sentinel := ""
	p.replacementCheckpoint = func(event, _ string) {
		if event != "fresh-before-rename" {
			return
		}
		parent := filepath.Dir(root)
		if err := os.Rename(parent, parent+" original"); err != nil {
			t.Fatal(err)
		}
		stage := p.pendingReplacement.Roots[0].Stage
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		sentinel = filepath.Join(stage, "foreign")
		if err := os.WriteFile(sentinel, foreign, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result := p.installManagedReplacement(pkg, "linux-x64", nil, roots)
	if result.Installed || !result.Blocked {
		t.Fatalf("changed ancestor installed foreign stage: %#v", result)
	}
	_ = p.CompleteInstall(pkg, "linux-x64", false)
	body, err := os.ReadFile(sentinel)
	if err != nil || !bytes.Equal(body, foreign) {
		t.Fatal("changed-ancestor refusal moved or changed foreign stage")
	}
}

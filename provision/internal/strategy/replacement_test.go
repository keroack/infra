package strategy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/win32"
)

func TestRequireReadyPreservesPendingRecoveryAndPublication(t *testing.T) {
	for _, state := range []string{"recoverable", "foreign", "corrupt", "unsafe directory"} {
		t.Run(state, func(t *testing.T) {
			p, _, request, root := replacementFixture(t)
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			if result := p.Install(p.Catalog.Packages["jq"], hostPlatform(), nil, request.Roots); !result.Installed {
				t.Fatalf("pending recovery fixture: %+v", result)
			}
			journal := p.replacementPath("jq", hostPlatform())
			if state == "unsafe directory" {
				directory := filepath.Dir(journal)
				if err := os.Rename(directory, directory+".preserved"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(directory, []byte("foreign replacement entry\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if state != "recoverable" {
				body, err := os.ReadFile(journal)
				if err != nil {
					t.Fatal(err)
				}
				if state == "foreign" {
					var record managedReplacement
					if err := json.Unmarshal(body, &record); err != nil {
						t.Fatal(err)
					}
					record.Catalog = strings.Repeat("f", 64)
					body, _ = json.Marshal(record)
				} else {
					body = []byte("invalid pending recovery\n")
				}
				if err := os.WriteFile(journal, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := directTree(t, p.Layout.Home)
			resumed := newTestProduction(p.Catalog, p.Layout)
			var downloads atomic.Int64
			resumed.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
				downloads.Add(1)
				return nil, errors.New("ready-only request must not download")
			})}
			request.RequireReady = true
			e := engine.Engine{Catalog: p.Catalog, Platform: hostPlatform(), Runtime: resumed, Stderr: &bytes.Buffer{}}
			result, err := e.Execute(request)
			if err == nil || !strings.Contains(err.Error(), "require-ready") || len(result.Installed) != 0 || len(result.Published) != 0 || downloads.Load() != 0 {
				t.Errorf("pending recovery was not refused: summary=%+v error=%v downloads=%d SDK=%s", result, err, downloads.Load(), root)
			}
			if after := directTree(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
				t.Error("ready-only admission changed SDK, recovery, cache or publication bytes")
			}
		})
	}
}

func replacementFixture(t *testing.T) (*Production, *engine.Engine, engine.Request, string) {
	t.Helper()
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	setReplacementArtifact(t, p, "old payload", "1.0.0")
	e := &engine.Engine{Catalog: cat, Platform: hostPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
	request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "jq", Roots: map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}}
	result, err := e.Execute(request)
	if err != nil || result.Failures != 0 {
		t.Fatalf("initial install: %#v %v %s", result, err, e.Stderr)
	}
	root, _ := p.Layout.packageRoot(cat, cat.Packages["jq"], hostPlatform(), request.Roots)
	return p, e, request, root
}

func setReplacementArtifact(t *testing.T, p *Production, payload, version string) {
	t.Helper()
	artifact, server := serveBytes(t, []byte(payload))
	artifact.ID = "jq-" + hostPlatform()
	p.Catalog.Artifacts[artifact.ID] = artifact
	pkg := p.Catalog.Packages["jq"]
	pkg.Pin = &version
	p.Catalog.Packages["jq"] = pkg
	p.HTTP = server.Client()
}

func TestManagedExactRootReplacementChangesPinAndRemovesPreviousPayload(t *testing.T) {
	p, e, request, root := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	environment, err := p.Environment([]catalog.Package{pkg}, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")})
	if err != nil || len(environment.Paths) != 0 {
		t.Fatalf("mismatched runtime exposed: %#v %v", environment, err)
	}
	result, err := e.Execute(request)
	if err != nil || result.Failures != 0 || len(result.Installed) != 1 {
		t.Fatalf("replacement: %#v %v %s", result, err, e.Stderr)
	}
	artifact, _ := p.artifactFor(pkg, hostPlatform())
	body, err := os.ReadFile(filepath.Join(root, *artifact.InstalledExecutable))
	if err != nil || string(body) != "new payload" {
		t.Fatalf("active payload: %q %v", body, err)
	}
	entries, err := os.ReadDir(filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".stage-") || strings.Contains(entry.Name(), ".previous-") {
			t.Fatalf("replacement retained %s", entry.Name())
		}
	}
	if _, err := os.Lstat(p.replacementPath("jq", hostPlatform())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal remained: %v", err)
	}
}

func TestManagedReplacementPreservesForeignFiles(t *testing.T) {
	p, e, request, root := replacementFixture(t)
	foreign := filepath.Join(root, "personal notes.txt")
	if err := os.WriteFile(foreign, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := environmentTreeSnapshot(t, root)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	result, err := e.Execute(request)
	if err != nil || result.Failures != 1 || !strings.Contains(e.Stderr.(*bytes.Buffer).String(), "unrecognized files") {
		t.Fatalf("foreign data accepted: %#v %v %s", result, err, e.Stderr)
	}
	after := environmentTreeSnapshot(t, root)
	if len(before) != len(after) {
		t.Fatal("foreign root changed")
	}
	for name, want := range before {
		if after[name] != want {
			t.Fatalf("changed %s", name)
		}
	}
}

func TestManagedReplacementRollsBackPublicationFailure(t *testing.T) {
	p, e, request, root := replacementFixture(t)
	before := environmentTreeSnapshot(t, root)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	blocked := filepath.Join(p.Layout.Home, "profile-is-directory")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	p.Publisher.Layout.Profiles = []ShellProfile{{Path: blocked, Shell: ShellPOSIX}}
	result, err := e.Execute(request)
	if err != nil || result.Failures == 0 {
		t.Fatalf("publication fault ignored: %#v %v", result, err)
	}
	after := environmentTreeSnapshot(t, root)
	if len(before) != len(after) {
		t.Fatalf("old runtime not restored: %v %v", before, after)
	}
	for name, want := range before {
		if after[name] != want {
			t.Fatalf("rollback changed %s", name)
		}
	}
}

func TestManagedReplacementRecoversFailedSDKVerification(t *testing.T) {
	for _, previous := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "replacement"}[previous], func(t *testing.T) {
			cat, err := catalog.Load("../../catalog.json")
			if err != nil {
				t.Fatal(err)
			}
			p := newTestProduction(cat, testLayout(t))
			platform := hostPlatform()
			e := &engine.Engine{Catalog: cat, Platform: platform, Runtime: p, Stderr: &bytes.Buffer{}}
			request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "jdk", Roots: map[string]string{"jdk": filepath.Join(p.Layout.Home, "exact-jdk")}}
			setArchive := func(version, actual string) catalog.Package {
				pkg := cat.Packages["jdk"]
				pkg.Pin = &version
				pkg.Probe.Expected = []catalog.ProbeExpected{{Name: "jdk-version", Value: version}, {Name: "java-specification", Value: "17"}}
				cat.Packages[pkg.ID] = pkg
				executable := "bin/java"
				if hostIsWindows() {
					executable += ".exe"
				}
				payload := zipBytes(t, map[string][]byte{
					"jdk/" + executable: []byte("java"),
					"jdk/release":       []byte("JAVA_VERSION=\"17\"\nJAVA_RUNTIME_VERSION=\"" + actual + "\"\n"),
				}, 0o755)
				artifact, server := serveBytes(t, payload)
				artifact.ID, artifact.Kind, artifact.Version = "jdk-"+platform, "archive", version
				artifact.InstalledExecutable = &executable
				artifact.Archive, artifact.ArchiveRootName, artifact.ArchiveRootMode = ptr("zip"), ptr("jdk"), ptr("implicit")
				cat.Artifacts[artifact.ID] = artifact
				p.HTTP = server.Client()
				return pkg
			}
			if previous {
				setArchive("17.0.19+7", "17.0.19+7")
				if result, err := e.Execute(request); err != nil || result.Failures != 0 {
					t.Fatalf("initial SDK: %#v %v %s", result, err, e.Stderr)
				}
			}
			pkg := setArchive("17.0.20.1+1", "17.0.20+7")
			root, err := p.Layout.packageRoot(cat, pkg, platform, request.Roots)
			if err != nil {
				t.Fatal(err)
			}
			var before map[string]environmentSnapshot
			if previous {
				before = environmentTreeSnapshot(t, root)
			}
			result := p.Install(pkg, platform, nil, request.Roots)
			if !result.Blocked || !strings.Contains(result.Detail, "staged runtime failed verification") {
				t.Fatalf("wrong SDK accepted: %#v", result)
			}
			resumed := newTestProduction(cat, p.Layout)
			release, err := resumed.BeginInstall(engine.Request{})
			if err != nil {
				t.Fatalf("failed verification blocked recovery: %v", err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			if previous {
				if after := environmentTreeSnapshot(t, root); !reflect.DeepEqual(after, before) {
					t.Fatal("failed verification changed active SDK")
				}
			} else if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed SDK became active: %v", err)
			}
			if _, err := os.Lstat(p.pendingReplacement.Roots[0].Stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed stage retained: %v", err)
			}
			if _, err := os.Lstat(p.replacementPath(pkg.ID, platform)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed transaction retained: %v", err)
			}
			setArchive("17.0.20.1+1", "17.0.20.1+1")
			resumed.HTTP = p.HTTP
			e.Runtime = resumed
			if result, err := e.Execute(request); err != nil || result.Failures != 0 || len(result.Installed) != 1 {
				t.Fatalf("SDK retry: %#v %v %s", result, err, e.Stderr)
			}
		})
	}
}

func TestManagedReplacementPreservesStageChangedByProbe(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	platform := hostPlatform()
	pkg := cat.Packages["powershell"]
	binding := pkg.PlatformBindings[platform]
	binding.InstallIDs, binding.ReleaseOverrides = nil, nil
	pkg.PlatformBindings[platform] = binding
	cat.Packages[pkg.ID] = pkg
	executable := "pwsh"
	if hostIsWindows() {
		executable += ".exe"
	}
	payload := zipBytes(t, map[string][]byte{"powershell/" + executable: []byte("powershell")}, 0o755)
	artifact, server := serveBytes(t, payload)
	artifact.ID, artifact.Kind = "powershell-"+platform, "archive"
	artifact.InstalledExecutable = &executable
	artifact.Archive, artifact.ArchiveRootName, artifact.ArchiveRootMode = ptr("zip"), ptr("powershell"), ptr("implicit")
	cat.Artifacts[artifact.ID] = artifact
	p.HTTP = server.Client()
	var foreign string
	p.RunProbe = func(_ context.Context, executable string, _ []string) (CommandResult, error) {
		relative, err := filepath.Rel(p.Layout.Packages, executable)
		if err != nil || !filepath.IsLocal(relative) {
			t.Fatalf("probe escaped disposable packages: %s", executable)
		}
		foreign = filepath.Join(filepath.Dir(executable), "personal notes.txt")
		if err := os.WriteFile(foreign, []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
		return CommandResult{Stdout: "PowerShell " + packageVersion(pkg, platform) + "\n"}, nil
	}
	result := p.Install(pkg, platform, nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "unrecognized files") {
		t.Fatalf("probe changes were published: %#v", result)
	}
	if err := p.CompleteInstall(pkg, platform, false); err == nil {
		t.Fatal("probe changes were deleted during rollback")
	}
	if body, err := os.ReadFile(foreign); err != nil || string(body) != "preserve" {
		t.Fatalf("probe changes lost: %q %v", body, err)
	}
	root, err := p.Layout.packageRoot(cat, pkg, platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("changed stage became active: %v", err)
	}
}

func TestManagedReplacementRecoversInterruptedSwap(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	before := environmentTreeSnapshot(t, root)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")})
	if !result.Installed {
		t.Fatalf("stage: %#v", result)
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	release, err := resumed.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	after := environmentTreeSnapshot(t, root)
	if len(before) != len(after) {
		t.Fatal("recovery failed to restore old runtime")
	}
	for name, want := range before {
		if after[name] != want {
			t.Fatalf("recovery changed %s", name)
		}
	}
}

func TestManagedReplacementCrashAfterPublicationRestoresEnvironment(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	before := environmentTreeSnapshot(t, root)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	extraProfile := filepath.Join(p.Layout.Home, "new profile.sh")
	p.Publisher.Layout.Profiles = append(p.Publisher.Layout.Profiles, ShellProfile{Path: extraProfile, Shell: ShellPOSIX})
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	p.Publisher.afterFileReplace = func(path string) error {
		if path == extraProfile {
			panic("simulated process exit")
		}
		return nil
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("crash checkpoint was not reached")
			}
		}()
		_ = p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")})
	}()
	if _, err := os.Stat(extraProfile); err != nil {
		t.Fatal("checkpoint did not publish profile")
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	resumed.Publisher.Layout.Profiles = p.Publisher.Layout.Profiles
	release, err := resumed.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(extraProfile); !os.IsNotExist(err) {
		t.Fatalf("recovery retained new environment: %v", err)
	}
	after := environmentTreeSnapshot(t, root)
	for name, want := range before {
		if after[name] != want {
			t.Fatalf("rollback changed %s", name)
		}
	}
}

func TestManagedReplacementPreservesUnsealedStage(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	token := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	stage := root + ".stage-" + token
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt(filepath.Join(stage, replacementMarker), token+"\n"); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(stage, "unrecognized.txt")
	if err := os.WriteFile(foreign, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	transaction := &managedReplacement{Schema: 1, Package: "jq", Platform: hostPlatform(), Token: token, Phase: "staging", Roots: []replacementRoot{{Unit: "jq", Active: root, Stage: stage, Previous: root + ".previous-" + token, HadPrevious: true}}}
	if err := p.saveReplacement(transaction); err != nil {
		t.Fatal(err)
	}
	if err := p.finishReplacement(transaction, false); err == nil {
		t.Fatal("unsealed stage cleanup was authorized")
	}
	if body, err := os.ReadFile(foreign); err != nil || string(body) != "preserve" {
		t.Fatalf("foreign stage bytes lost: %q %v", body, err)
	}
}

func TestManagedReplacementRollbackCleanupReplay(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	transaction := p.pendingReplacement
	if err := p.finishReplacement(transaction, false); err != nil {
		t.Fatal(err)
	}
	if err := p.saveReplacement(transaction); err != nil {
		t.Fatal(err)
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	for i := 0; i < 2; i++ {
		release, err := resumed.BeginInstall(engine.Request{})
		if err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
}

func TestManagedCleanupPreservesSubstitutedObjects(t *testing.T) {
	for _, point := range []string{"cleanup-inspected", "cleanup-before-capture", "cleanup-captured", "cleanup-captured-same-bytes"} {
		t.Run(point, func(t *testing.T) {
			p, _, _, root := replacementFixture(t)
			artifact, _ := p.artifactFor(p.Catalog.Packages["jq"], hostPlatform())
			executable := filepath.Join(root, *artifact.InstalledExecutable)
			displaced := filepath.Join(p.Layout.Home, "displaced")
			foreign := ""
			foreignContents := "foreign bytes"
			rootPinned := false
			checkpoint := strings.TrimSuffix(point, "-same-bytes")
			p.replacementCheckpoint = func(stage, target string) {
				if stage != checkpoint || foreign != "" {
					return
				}
				if checkpoint == "cleanup-before-capture" && target != executable {
					return
				}
				if checkpoint == "cleanup-captured" && filepath.Base(target) != removalName(*artifact.InstalledExecutable) {
					return
				}
				mode := os.FileMode(0o600)
				if point != checkpoint {
					foreignContents = readText(t, target)
					info, err := os.Stat(target)
					if err != nil {
						t.Fatal(err)
					}
					mode = info.Mode().Perm()
				}
				if hostIsWindows() && checkpoint == "cleanup-inspected" {
					const windowsSharingViolation = syscall.Errno(32)
					before, err := os.Stat(target)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(target, displaced); !errors.Is(err, windowsSharingViolation) {
						t.Fatalf("open Windows cleanup root was not pinned: %v", err)
					}
					after, err := os.Stat(target)
					if err != nil || !os.SameFile(before, after) {
						t.Fatalf("pinned root identity changed: %v", err)
					}
					rootPinned = true
				} else if err := os.Rename(target, displaced); err != nil {
					t.Fatal(err)
				}
				if checkpoint == "cleanup-inspected" && !rootPinned {
					if err := os.Mkdir(target, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if checkpoint == "cleanup-inspected" {
					target = filepath.Join(target, "foreign.txt")
				}
				if err := os.WriteFile(target, []byte(foreignContents), mode); err != nil {
					t.Fatal(err)
				}
				foreign = target
			}
			if err := p.removeOwnedRoot(root, "jq", "jq", hostPlatform(), ""); err == nil {
				t.Fatal("substitution was not blocked")
			}
			if foreign == "" {
				t.Fatal("substitution checkpoint was not reached")
			}
			if body, err := os.ReadFile(foreign); err != nil || string(body) != foreignContents {
				t.Fatalf("foreign bytes lost: %q %v", body, err)
			}
			if rootPinned {
				if _, err := os.Stat(displaced); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("pinned cleanup root moved: %v", err)
				}
			} else if _, err := os.Stat(displaced); err != nil {
				t.Fatalf("displaced owned object lost: %v", err)
			}
		})
	}
}

func TestManagedCleanupPreservesDirectorySubstitutions(t *testing.T) {
	for _, point := range []string{"cleanup-directory", "cleanup-metadata-removed"} {
		for _, replacement := range []string{"file", "directory"} {
			t.Run(point+"/"+replacement, func(t *testing.T) {
				base := t.TempDir()
				root := filepath.Join(base, "owned root")
				directory := filepath.Join(root, "owned directory")
				if err := os.MkdirAll(directory, 0o755); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(directory)
				if err != nil {
					t.Fatal(err)
				}
				foreign := ""
				err = removeKnownTree(root, []ownedFile{{Path: "owned directory", Mode: uint32(info.Mode())}}, nil, nil, func(stage, target string) {
					if stage != point {
						return
					}
					if stage == "cleanup-metadata-removed" {
						target = filepath.Join(root, removalDirectory)
					}
					if err := os.Rename(target, filepath.Join(base, "displaced directory")); err != nil {
						t.Fatal(err)
					}
					foreign = target
					if replacement == "directory" {
						if err := os.Mkdir(target, 0o755); err != nil {
							t.Fatal(err)
						}
					} else if err := os.WriteFile(target, []byte("unrelated user content"), 0o600); err != nil {
						t.Fatal(err)
					}
				})
				if err == nil || foreign == "" {
					t.Fatalf("directory substitution accepted: %v", err)
				}
				if replacement == "file" {
					if body, err := os.ReadFile(foreign); err != nil || string(body) != "unrelated user content" {
						t.Fatalf("foreign file lost: %q %v", body, err)
					}
				} else if info, err := os.Lstat(foreign); err != nil || !info.IsDir() {
					t.Fatalf("foreign directory lost: %v", err)
				}
			})
		}
	}
}

func TestManagedPublishedCleanupRejectsDifferentPreviousOwner(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "recovery"}[resume], func(t *testing.T) {
			p, _, _, _ := replacementFixture(t)
			_, _, _, foreign := replacementFixture(t)
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			pkg := p.Catalog.Packages["jq"]
			if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
				t.Fatalf("install: %#v", result)
			}
			if err := p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); err != nil {
				t.Fatal(err)
			}
			previous := p.pendingReplacement.Roots[0].Previous
			if err := os.Rename(previous, filepath.Join(t.TempDir(), "actual previous root")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(foreign, previous); err != nil {
				t.Fatal(err)
			}
			before, err := ownershipSnapshot(previous)
			if err != nil {
				t.Fatal(err)
			}
			if resume {
				resumed := newTestProduction(p.Catalog, p.Layout)
				var release func() error
				release, err = resumed.BeginInstall(engine.Request{})
				if release != nil {
					if closeErr := release(); closeErr != nil {
						t.Fatal(closeErr)
					}
				}
			} else {
				err = p.CompleteInstall(pkg, hostPlatform(), true)
			}
			if err == nil || !strings.Contains(err.Error(), "previous ownership changed") {
				t.Fatalf("previous-owner substitution accepted: %v", err)
			}
			if strings.Contains(err.Error(), "runner appends completed") {
				t.Fatalf("task-owned cleanup reported runner appends: %v", err)
			}
			after, err := ownershipSnapshot(previous)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("foreign runtime changed: %v", err)
			}
		})
	}
}

func TestManagedReplacementResumesInterruptedOwnedCleanup(t *testing.T) {
	for _, commit := range []bool{false, true} {
		for _, point := range []string{"payload", managedOwnerFile, removalDirectory + "/intent", removalDirectory + "/owner", "metadata-removed"} {
			t.Run(map[bool]string{false: "rollback", true: "commit"}[commit]+"/"+point, func(t *testing.T) {
				testManagedReplacementResumesInterruptedOwnedCleanup(t, point, commit)
			})
		}
	}
}

func testManagedReplacementResumesInterruptedOwnedCleanup(t *testing.T, point string, commit bool) {
	p, _, _, root := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	if commit {
		if err := p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); err != nil {
			t.Fatal(err)
		}
	}
	p.replacementCheckpoint = func(stage, path string) {
		if (stage == "cleanup-captured" && (point == "payload" || filepath.Base(path) == removalName(point))) || (stage == "cleanup-metadata-removed" && point == "metadata-removed") {
			panic("simulated process exit")
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("cleanup checkpoint not reached")
			}
		}()
		_ = p.CompleteInstall(pkg, hostPlatform(), commit)
	}()
	resumed := newTestProduction(p.Catalog, p.Layout)
	for i := 0; i < 2; i++ {
		release, err := resumed.BeginInstall(engine.Request{})
		if err != nil {
			t.Fatalf("recovery %d: %v", i, err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	artifact, _ := p.artifactFor(pkg, hostPlatform())
	want := map[bool]string{false: "old payload", true: "new payload"}[commit]
	if body, err := os.ReadFile(filepath.Join(root, *artifact.InstalledExecutable)); err != nil || string(body) != want {
		t.Fatalf("selected runtime changed: %q %v", body, err)
	}
}

func TestManagedReplacementRecoversFreshInstallRollbackTwice(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	if err := p.removeOwnedRoot(root, "jq", "jq", hostPlatform(), ""); err != nil {
		t.Fatal(err)
	}
	setReplacementArtifact(t, p, "fresh payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("fresh install: %#v", result)
	}
	transaction := p.pendingReplacement
	if transaction.Roots[0].HadPrevious {
		t.Fatal("fresh installation recorded an old payload")
	}
	if err := p.finishReplacement(transaction, false); err != nil {
		t.Fatal(err)
	}
	if err := p.saveReplacement(transaction); err != nil {
		t.Fatal(err)
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	for attempt := 0; attempt < 2; attempt++ {
		release, err := resumed.BeginInstall(engine.Request{})
		if err != nil {
			t.Fatal(err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("fresh installation was not rolled back: %v", err)
	}
}

func TestManagedExactRootReplacementDowngradesVersion(t *testing.T) {
	p, e, request, root := replacementFixture(t)
	setReplacementArtifact(t, p, "lower version payload", "0.9.0")
	result, err := e.Execute(request)
	if err != nil || result.Failures != 0 || len(result.Installed) != 1 {
		t.Fatalf("downgrade: %#v %v %s", result, err, e.Stderr)
	}
	pkg := p.Catalog.Packages["jq"]
	owner, err := readOwner(root, "jq", "jq", hostPlatform())
	if err != nil || owner.Identity != desiredManagedIdentity(p, pkg, hostPlatform()) {
		t.Fatalf("downgrade ownership: %#v %v", owner, err)
	}
	artifact, _ := p.artifactFor(pkg, hostPlatform())
	if body, err := os.ReadFile(filepath.Join(root, *artifact.InstalledExecutable)); err != nil || string(body) != "lower version payload" {
		t.Fatalf("downgrade payload: %q %v", body, err)
	}
}

func TestManagedReplacementRecoversMultipleRootsAfterPartialRollback(t *testing.T) {
	p, e, request, root := replacementFixture(t)
	pkg := p.Catalog.Packages["jq"]
	delete(p.Catalog.Packages, "rust")
	pkg.CompanionRoots = map[string][]string{hostPlatform(): {"rustup"}}
	request.Roots["rustup"] = filepath.Join(p.Layout.Home, "exact-rustup")
	p.Catalog.Packages[pkg.ID] = pkg
	setReplacementArtifact(t, p, "two-root payload", "2.0.0")
	if result, err := e.Execute(request); err != nil || result.Failures != 0 {
		t.Fatalf("two-root install: %#v %v %s", result, err, e.Stderr)
	}
	companion := request.Roots["rustup"]
	before := map[string]map[string]environmentSnapshot{root: environmentTreeSnapshot(t, root), companion: environmentTreeSnapshot(t, companion)}
	setReplacementArtifact(t, p, "rollback payload", "3.0.0")
	pkg = p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, request.Roots); !result.Installed {
		t.Fatalf("new multi-root install: %#v", result)
	}
	p.replacementCheckpoint = func(point, target string) {
		if point == "rollback-root-restored" {
			panic("interrupted between restored roots")
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("rollback checkpoint not reached")
			}
		}()
		_ = p.CompleteInstall(pkg, hostPlatform(), false)
	}()
	resumed := newTestProduction(p.Catalog, p.Layout)
	for attempt := 0; attempt < 2; attempt++ {
		release, err := resumed.BeginInstall(engine.Request{})
		if err != nil {
			t.Fatal(err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	for path, files := range before {
		after := environmentTreeSnapshot(t, path)
		if len(files) != len(after) {
			t.Fatalf("root contents changed: %s", path)
		}
		for name, want := range files {
			if after[name] != want {
				t.Fatalf("rollback changed %s/%s", path, name)
			}
		}
	}
}

func TestManagedReplacementRecoversExactEnvironmentAndPreservesConcurrentEdits(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "recover", true: "preserve-concurrent-edit"}[foreign], func(t *testing.T) {
			p, _, _, root := replacementFixture(t)
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			pkg := p.Catalog.Packages["jq"]
			if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
				t.Fatalf("install: %#v", result)
			}
			profile := filepath.Join(p.Layout.Home, "python environment.ps1")
			old := filepath.Join(root, "cpython-1", "python.exe")
			updated := filepath.Join(root, "cpython-2", "python.exe")
			if err := os.WriteFile(profile, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			oldValue := win32.EnvironmentValue{Value: old, Kind: win32.RegistryString, Exists: true}
			newValue := win32.EnvironmentValue{Value: updated, Kind: win32.RegistryString, Exists: true}
			store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{"UV_PYTHON": oldValue})
			publisher := p.Publisher
			publisher.Layout.PlatformOS = "windows"
			publisher.Layout.Profiles = append(publisher.Layout.Profiles, ShellProfile{Path: profile, Shell: ShellPowerShell})
			publisher.userEnvironment = store
			p.Publisher = publisher
			request := PublicationRequest{Owner: "jq", Variables: [][2]string{{"UV_PYTHON", updated}}}
			request, files, registry := preparedUserPublication(t, p, publisher, request)
			publisher.beforeMutations = func(files []fileMutation, registry []registryMutation) error {
				return p.prepareReplacementPublication(request, nil, files, registry)
			}
			if err := publisher.publishMutations(files, registry); err != nil {
				t.Fatal(err)
			}
			if foreign {
				if err := os.WriteFile(profile, []byte("concurrent user edit"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			resumed := newTestProduction(p.Catalog, p.Layout)
			resumed.Publisher = p.Publisher
			release, err := resumed.BeginInstall(engine.Request{})
			if foreign {
				if err == nil || !strings.Contains(err.Error(), "preserved concurrent file edit") {
					t.Fatalf("concurrent edit recovery: %v", err)
				}
				if got := readText(t, profile); got != "concurrent user edit" {
					t.Fatalf("foreign content changed: %q", got)
				}
				assertEnvironmentValue(t, store, "UV_PYTHON", newValue)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			assertEnvironmentValue(t, store, "UV_PYTHON", oldValue)
			if got := readText(t, profile); got != old {
				t.Fatalf("exact interpreter environment not recovered: %q", got)
			}
		})
	}
}

func TestManagedReplacementPreservesExternalRuntimeDataAndCaches(t *testing.T) {
	p, e, request, _ := replacementFixture(t)
	directories := []string{p.npmGlobalPrefix(), filepath.Join(p.Layout.State, "user-data", "cargo"), filepath.Join(p.Layout.Cache, "python-bytecode"), filepath.Join(p.Layout.Cache, "downloads")}
	for _, directory := range directories {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "useful user data"), []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setReplacementArtifact(t, p, "replacement payload", "2.0.0")
	if result, err := e.Execute(request); err != nil || result.Failures != 0 {
		t.Fatalf("replacement: %#v %v %s", result, err, e.Stderr)
	}
	for _, directory := range directories {
		if got := readText(t, filepath.Join(directory, "useful user data")); got != "preserve" {
			t.Fatalf("runtime user data changed: %s", directory)
		}
	}
}

func TestManagedReplacementRecoversInterruptedKnownStageCleanup(t *testing.T) {
	for _, point := range []string{replacementMarker, removalDirectory + "/intent", "metadata-removed"} {
		t.Run(point, func(t *testing.T) {
			p, _, _, root := replacementFixture(t)
			token := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			stage := root + ".stage-" + token
			if err := os.Mkdir(stage, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := writeReceipt(filepath.Join(stage, replacementMarker), token+"\n"); err != nil {
				t.Fatal(err)
			}
			transaction := &managedReplacement{Schema: 1, Package: "jq", Platform: hostPlatform(), Token: token, Phase: "staging", Roots: []replacementRoot{{Unit: "jq", Active: root, Stage: stage, Previous: root + ".previous-" + token}}}
			if err := p.saveReplacement(transaction); err != nil {
				t.Fatal(err)
			}
			p.replacementCheckpoint = func(checkpoint, target string) {
				if (checkpoint == "cleanup-captured" && filepath.Base(target) == removalName(point)) || (checkpoint == "cleanup-metadata-removed" && point == "metadata-removed") {
					panic("simulated process exit")
				}
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("known-stage checkpoint not reached")
					}
				}()
				_ = p.finishReplacement(transaction, false)
			}()
			resumed := newTestProduction(p.Catalog, p.Layout)
			release, err := resumed.BeginInstall(engine.Request{})
			if err != nil {
				t.Fatal(err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(stage); !os.IsNotExist(err) {
				t.Fatalf("stage cleanup did not finish: %v", err)
			}
		})
	}
}

// A first install that failed once its payload landed, before its ownership manifest, left a stage
// no cleanup list names, and every later install into the layout refused: an act toolchain
// layout's failed Android install stopped every lane of its catalog.
func failedFirstInstallStage(t *testing.T) (*Production, *managedReplacement, string) {
	t.Helper()
	p, _, _, root := replacementFixture(t)
	if err := p.removeOwnedRoot(root, "jq", "jq", hostPlatform(), ""); err != nil {
		t.Fatal(err)
	}
	token := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	stage := root + ".stage-" + token
	if err := os.MkdirAll(filepath.Join(stage, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt(filepath.Join(stage, replacementMarker), token+"\n"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bin/jq", "share.txt"} {
		if err := os.WriteFile(filepath.Join(stage, name), []byte("partial payload"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	transaction := &managedReplacement{Schema: 1, Package: "jq", Platform: hostPlatform(), Token: token, Phase: "staging", Roots: []replacementRoot{{Unit: "jq", Active: root, Stage: stage, Previous: root + ".previous-" + token}}}
	if err := p.saveReplacement(transaction); err != nil {
		t.Fatal(err)
	}
	return p, transaction, stage
}

func TestAFailedFirstInstallRemovesItsOwnStage(t *testing.T) {
	p, _, stage := failedFirstInstallStage(t)
	release, err := newTestProduction(p.Catalog, p.Layout).BeginInstall(engine.Request{})
	if err != nil {
		t.Fatalf("the next install into the layout: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Fatalf("the failed install's stage stayed: %v", err)
	}
}

func TestAFailedFirstInstallsStageRemovalCutShortFinishesNextTime(t *testing.T) {
	p, transaction, stage := failedFirstInstallStage(t)
	// Its marker goes last, so a run that stops after any other entry leaves it to the next.
	p.replacementCheckpoint = func(checkpoint, _ string) {
		if checkpoint == "own-stage-entry-removed" {
			panic("simulated process exit")
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the stage's removal never began")
			}
		}()
		_ = p.finishReplacement(transaction, false)
	}()
	release, err := newTestProduction(p.Catalog, p.Layout).BeginInstall(engine.Request{})
	if err != nil {
		t.Fatalf("the next install into the layout: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stage); !os.IsNotExist(err) {
		t.Fatalf("the failed install's stage stayed: %v", err)
	}
}

func TestAFirstInstallsStageWithoutItsMarkerIsPreserved(t *testing.T) {
	for name, marker := range map[string]string{"another transaction's": "ZYXWVUTSRQPONMLKJIHGFEDCBA\n", "none": ""} {
		t.Run(name, func(t *testing.T) {
			p, transaction, stage := failedFirstInstallStage(t)
			path := filepath.Join(stage, replacementMarker)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if marker != "" {
				if err := writeReceipt(path, marker); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.finishReplacement(transaction, false); err == nil {
				t.Fatal("a stage this transaction cannot prove its own was removed")
			}
			if body, err := os.ReadFile(filepath.Join(stage, "bin", "jq")); err != nil || string(body) != "partial payload" {
				t.Fatalf("the stage's bytes were lost: %q %v", body, err)
			}
		})
	}
}

func TestManagedReplacementRejectsUnrelatedPublicationAuthority(t *testing.T) {
	for _, existsBefore := range []bool{false, true} {
		t.Run(map[bool]string{false: "delete", true: "overwrite"}[existsBefore], func(t *testing.T) {
			p, _, _, _ := replacementFixture(t)
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			if result := p.Install(p.Catalog.Packages["jq"], hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
				t.Fatalf("install: %#v", result)
			}
			victim := filepath.Join(t.TempDir(), "unrelated personal notes.txt")
			original := []byte("unrelated user data\n")
			if err := os.WriteFile(victim, original, 0o600); err != nil {
				t.Fatal(err)
			}
			before := persistedFileState{}
			if existsBefore {
				before = persistedFileState{Exists: true, Data: []byte("journal-selected replacement\n"), Mode: managedFileMode(0o600)}
			}
			transaction := p.pendingReplacement
			transaction.Phase = "publishing"
			transaction.Publication = &replacementPublication{Files: []publicationFile{{Path: victim, Before: before, After: persistedFileState{Exists: true, Data: original, Mode: managedFileMode(0o600)}}}, Registry: []publicationValue{}}
			if err := p.saveReplacement(transaction); err != nil {
				t.Fatal(err)
			}
			resumed := newTestProduction(p.Catalog, p.Layout)
			release, recoverErr := resumed.BeginInstall(engine.Request{})
			if release != nil {
				if err := release(); err != nil {
					t.Fatal(err)
				}
			}
			body, err := os.ReadFile(victim)
			if err != nil || !bytes.Equal(body, original) {
				t.Fatalf("recovery mutated unrelated bytes: body=%q read=%v recovery=%v", body, err, recoverErr)
			}
			if recoverErr == nil {
				t.Fatal("uncorroborated publication authority was accepted")
			}
		})
	}
}

func TestManagedReplacementRejectsTamperedCorroboratedPublication(t *testing.T) {
	for _, change := range []string{"profile-before", "published-profile-before", "registry-before", "root-value", "root-authority", "missing-receipt"} {
		t.Run(change, func(t *testing.T) {
			p, _, _, root := replacementFixture(t)
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			pkg := p.Catalog.Packages["jq"]
			p.Publisher.Layout.PlatformOS = "windows"
			store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{"Path": {Value: "personal path", Kind: win32.RegistryString, Exists: true}})
			p.Publisher.userEnvironment = store
			if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
				t.Fatalf("install: %#v", result)
			}
			if err := p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); err != nil {
				t.Fatal(err)
			}
			transaction := p.pendingReplacement
			ownership := filepath.Join(p.Layout.Home, ".local", "state", "keroack", "infra", "publication-ownership", pkg.ID+".json")
			if transaction.Publication.Files[0].Path != ownership {
				t.Fatal("publication journal omitted durable ownership")
			}
			beforeRoot := environmentTreeSnapshot(t, root)
			beforeRegistry, _ := store.Get("Path")
			if change != "published-profile-before" {
				transaction.Phase = "publishing"
			}
			switch change {
			case "profile-before", "published-profile-before":
				for i := range transaction.Publication.Files {
					if transaction.Publication.Files[i].Path == p.Layout.Profiles[0].Path {
						transaction.Publication.Files[i].Before.Data = []byte("journal-selected shell commands\n")
					}
				}
			case "registry-before":
				transaction.Publication.Registry[0].Before.Value = "journal-selected registry data"
			case "root-value":
				path, _ := p.rootBasesPath(hostPlatform())
				state, err := readFileState(path)
				if err != nil {
					t.Fatal(err)
				}
				transaction.Publication.Files = append(transaction.Publication.Files, publicationFile{Path: path, Before: persistedFileState{Exists: true, Data: []byte("journal-selected roots"), Mode: uint32(state.mode)}, After: savedFileState(state)})
			case "root-authority":
				transaction.Roots[0].BeforeOwner = strings.Repeat("a", 64)
			case "missing-receipt":
				if err := os.Remove(p.publicationAuthorityPath(transaction)); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.saveReplacement(transaction); err != nil {
				t.Fatal(err)
			}
			beforeHome := environmentTreeSnapshot(t, p.Layout.Home)
			resumed := newTestProduction(p.Catalog, p.Layout)
			resumed.Publisher = p.Publisher
			release, err := resumed.BeginInstall(engine.Request{})
			if release != nil {
				_ = release()
			}
			if err == nil {
				t.Fatal("tampered publication authority was accepted")
			}
			assertEnvironmentValue(t, store, "Path", beforeRegistry)
			for path, snapshot := range map[string]map[string]environmentSnapshot{root: beforeRoot, p.Layout.Home: beforeHome} {
				after := environmentTreeSnapshot(t, path)
				for name, want := range snapshot {
					if after[name] != want {
						t.Fatalf("rejected authority changed %s/%s", path, name)
					}
				}
			}
		})
	}
}

func TestManagedReplacementDefersPreviousGitHubPublicationContext(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	oldEnv := filepath.Join(t.TempDir(), "old github env")
	oldPath := filepath.Join(t.TempDir(), "old github path")
	for _, path := range []string{oldEnv, oldPath} {
		if err := os.WriteFile(path, []byte("original event data\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GITHUB_ENV", oldEnv)
	t.Setenv("GITHUB_PATH", oldPath)
	p.Publisher.Target = PublisherGitHub
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	if err := p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); err != nil {
		t.Fatal(err)
	}
	p.pendingReplacement.Phase = "publishing"
	if err := p.saveReplacement(p.pendingReplacement); err != nil {
		t.Fatal(err)
	}
	beforePath := readText(t, oldPath)
	beforeRoot := environmentTreeSnapshot(t, root)
	t.Setenv("GITHUB_ENV", filepath.Join(t.TempDir(), "new github env"))
	t.Setenv("GITHUB_PATH", filepath.Join(t.TempDir(), "new github path"))
	resumed := newTestProduction(p.Catalog, p.Layout)
	resumed.Publisher.Target = PublisherGitHub
	if release, err := resumed.BeginInstall(engine.Request{}); err == nil {
		_ = release()
		t.Fatal("previous GitHub context was accepted")
	}
	if got := readText(t, oldPath); got != beforePath {
		t.Fatal("previous event file was modified")
	}
	for name, want := range beforeRoot {
		if environmentTreeSnapshot(t, root)[name] != want {
			t.Fatalf("runtime changed while recovery was deferred: %s", name)
		}
	}
	t.Setenv("GITHUB_ENV", oldEnv)
	t.Setenv("GITHUB_PATH", oldPath)
	release, err := resumed.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, oldPath); got != "original event data\n" {
		t.Fatalf("original-context recovery: %q", got)
	}
}

func TestPreparedPublicationRejectsUnrelatedMutations(t *testing.T) {
	for _, change := range []string{"profile-before", "profile-after", "registry-name", "registry-before", "root-value"} {
		t.Run(change, func(t *testing.T) {
			p, _, _, root := replacementFixture(t)
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			pkg := p.Catalog.Packages["jq"]
			if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
				t.Fatalf("install: %#v", result)
			}
			p.Publisher.Layout.PlatformOS = "windows"
			p.Publisher.userEnvironment = newFakeUserEnvironment(map[string]win32.EnvironmentValue{"Path": {Value: "unchanged ambient path", Kind: win32.RegistryString, Exists: true}})
			request := PublicationRequest{Owner: pkg.ID, PathEntries: []string{root}}
			request, files, registry := preparedUserPublication(t, p, p.Publisher, request)
			var rootFiles []fileMutation
			switch change {
			case "profile-before":
				for i := range files {
					if files[i].path == p.Layout.Profiles[0].Path {
						files[i].before.data = []byte("not the current profile")
					}
				}
			case "profile-after":
				for i := range files {
					if files[i].path == p.Layout.Profiles[0].Path {
						files[i].after = []byte("not the owned block transformation")
					}
				}
			case "registry-name":
				registry[0].name = "UV_PYTHON"
			case "registry-before":
				registry[0].before.Value = "not the current registry value"
			case "root-value":
				path, _ := p.rootBasesPath(hostPlatform())
				before, _ := readFileState(path)
				rootFiles = []fileMutation{{path: path, before: before, after: []byte("not an authorized root mapping"), mode: 0o600}}
				files = append(files, rootFiles...)
			}
			if err := p.prepareReplacementPublication(request, rootFiles, files, registry); err == nil {
				t.Fatal("unrelated mutation authority was sealed")
			}
			if _, err := os.Lstat(p.publicationAuthorityPath(p.pendingReplacement)); !os.IsNotExist(err) {
				t.Fatalf("invalid publication left authority: %v", err)
			}
		})
	}
}

func TestManagedReplacementRecoversAuthorityBeforeJournalPublication(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	beforeRoot := environmentTreeSnapshot(t, root)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	request := PublicationRequest{Owner: pkg.ID, PathEntries: []string{root}}
	request, files, registry := preparedUserPublication(t, p, p.Publisher, request)
	if err := p.prepareReplacementPublication(request, nil, files, registry); err != nil {
		t.Fatal(err)
	}
	transaction := p.pendingReplacement
	transaction.Publication = nil
	transaction.Phase = "swapping"
	if err := p.saveReplacement(transaction); err != nil {
		t.Fatal(err)
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	release, err := resumed.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	afterRoot := environmentTreeSnapshot(t, root)
	for name, want := range beforeRoot {
		if afterRoot[name] != want {
			t.Fatalf("authority-first recovery changed %s", name)
		}
	}
	if _, err := os.Lstat(p.publicationAuthorityPath(transaction)); !os.IsNotExist(err) {
		t.Fatalf("completed recovery retained authority: %v", err)
	}
}

func assertTreeUnchanged(t *testing.T, root string, before map[string]environmentSnapshot) {
	t.Helper()
	after := environmentTreeSnapshot(t, root)
	if !reflect.DeepEqual(before, after) {
		for name, want := range before {
			if after[name] != want {
				t.Fatalf("preserved state changed: %s", name)
			}
		}
		t.Fatalf("preserved state gained entries: %v", after)
	}
}

func TestManagedOwnershipRecordsItsEffectiveVersion(t *testing.T) {
	_, _, _, root := replacementFixture(t)
	var owner map[string]any
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(root, managedOwnerFile))), &owner); err != nil {
		t.Fatal(err)
	}
	if owner["schema"] != float64(2) || owner["version"] != "1.0.0" {
		t.Fatalf("ownership does not record the effective version: schema=%v version=%v", owner["schema"], owner["version"])
	}
}

// interruptedPublishedReplacement leaves jq's replacement by version 2.0.0 published but not
// finished, as a run cut short after publication leaves it.
func interruptedPublishedReplacement(t *testing.T) (*Production, string) {
	t.Helper()
	p, _, _, root := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	if err := p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); err != nil {
		t.Fatal(err)
	}
	return p, root
}

func TestReplacementFromAnotherCatalogIsPreservedNamingItsCatalog(t *testing.T) {
	p, root := interruptedPublishedReplacement(t)
	journal := p.replacementPath("jq", hostPlatform())
	authority := p.publicationAuthorityPath(p.pendingReplacement)
	before := environmentTreeSnapshot(t, p.Layout.Home)
	other := *p.Catalog
	other.Digest = strings.Repeat("b", 64)
	resumed := newTestProduction(&other, p.Layout)
	resumed.Publisher = p.Publisher
	recover := func(production *Production) error {
		release, err := production.BeginInstall(engine.Request{})
		if release != nil {
			err = errors.Join(err, release())
		}
		return err
	}
	if err := recover(resumed); err == nil || !strings.Contains(err.Error(), "catalog "+p.Catalog.Digest+" at version 2.0.0") {
		t.Fatalf("another catalog's recovery did not name the original context: %v", err)
	}
	assertTreeUnchanged(t, p.Layout.Home, before)
	body := []byte(readText(t, journal))
	claimed := bytes.ReplaceAll(body, []byte(`"catalog":"`+p.Catalog.Digest+`"`), []byte(`"catalog":"`+other.Digest+`"`))
	if err := os.WriteFile(journal, claimed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recover(resumed); err == nil || !strings.Contains(err.Error(), "authority mismatch") || strings.Contains(err.Error(), "durably committed") {
		t.Fatalf("publication authority did not corroborate the journal's catalog: %v", err)
	}
	if err := os.WriteFile(journal, body, 0o600); err != nil {
		t.Fatal(err)
	}
	original := newTestProduction(p.Catalog, p.Layout)
	original.Publisher = p.Publisher
	if err := recover(original); err != nil {
		t.Fatalf("original-catalog recovery: %v", err)
	}
	for _, path := range []string{journal, authority} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("recovery retained %s: %v", path, err)
		}
	}
	artifact, _ := p.artifactFor(p.Catalog.Packages["jq"], hostPlatform())
	if got := readText(t, filepath.Join(root, *artifact.InstalledExecutable)); got != "new payload" {
		t.Fatalf("recovery did not finish the published runtime: %q", got)
	}
}

func TestTaskOwnedFinishedReplacementRetainsNativeCleanupError(t *testing.T) {
	p, e, request := runnerReplacementFixture(t)
	paths, _ := fakeRunnerStep(t)
	t.Setenv("GITHUB_ACTIONS", "true")
	target, err := ResolvePublisher(nil, false)
	if err != nil || target != PublisherGitHub {
		t.Fatalf("expected the task-owned GitHub publisher: target %v, error %v", target, err)
	}
	p.Publisher.Target = target
	pkg := p.Catalog.Packages["node"]
	if result := p.Install(pkg, e.Platform, nil, request.Roots); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	if err := p.PublishEnv(pkg, e.Platform, request.Roots); err != nil {
		t.Fatal(err)
	}
	root := request.Roots["node"]
	suffix := nodeRunnerSuffix(p, root)
	want := actionsRecords{stepPrefixes[0] + suffix[0], stepPrefixes[1] + suffix[1]}
	files := [2]os.FileInfo{runnerFileInfo(t, paths[0]), runnerFileInfo(t, paths[1])}
	assertRunnerFiles(t, paths, files, want)
	transaction := p.pendingReplacement
	authority := p.publicationAuthorityPath(transaction)
	var published publicationAuthority
	if err := readManagedJSON(authority, &published, maxPublicationJournalBytes); err != nil || published.Target != PublisherGitHub {
		t.Fatalf("expected task-owned GitHub publication authority: target %v, error %v", published.Target, err)
	}
	p.replacementCheckpoint = func(point, _ string) {
		if point == "cleanup-metadata-removed" {
			if err := os.WriteFile(authority, []byte(fixtureAuthorityEdit), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	const cause = "publication authority changed; preserving record"
	if err := p.CompleteInstall(pkg, e.Platform, true); err == nil || err.Error() != cause {
		t.Fatalf("task-owned cleanup must report only its native cause: %v", err)
	}
	assertRunnerFiles(t, paths, files, want)
	journal := p.replacementPath(transaction.Package, transaction.Platform)
	var saved managedReplacement
	if err := readManagedJSON(journal, &saved, maxPublicationJournalBytes); err != nil || saved.Phase != "finished" || saved.Publication == nil || saved.Publication.RunnerFiles != nil || len(saved.Roots) != 1 || saved.Roots[0].Rollback != "" {
		t.Fatalf("expected a task-owned finished journal without a rollback marker: %v %#v", err, saved)
	}
	beforeJournal := readText(t, journal)
	resumed := newTestProduction(p.Catalog, p.Layout)
	resumed.Publisher.Target = target
	if end, err := resumed.BeginInstall(engine.Request{}); end != nil || err == nil || err.Error() != cause {
		t.Fatalf("task-owned restart must report only the cleanup cause: %v", err)
	}
	if readText(t, journal) != beforeJournal || readText(t, authority) != fixtureAuthorityEdit {
		t.Fatal("task-owned restart changed journal or conflicting authority")
	}
	assertRunnerFiles(t, paths, files, want)
}

func TestOlderJournalPublishingTheGlobalRootStateIsPreserved(t *testing.T) {
	p, _ := interruptedPublishedReplacement(t)
	legacy := filepath.Join(p.Layout.State, "root-overrides-"+hostPlatform()+".json")
	if err := os.WriteFile(legacy, []byte(`{"schema":1,"roots":[]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transaction := p.pendingReplacement
	transaction.Publication.Files = append(transaction.Publication.Files, publicationFile{Path: legacy, Before: persistedFileState{}, After: persistedFileState{Exists: true, Data: []byte(`{"schema":1,"roots":[]}` + "\n"), Mode: managedFileMode(0o600)}})
	// An older engine wrote schema 1, without a catalog context.
	body, err := json.Marshal(transaction)
	if err != nil {
		t.Fatal(err)
	}
	body = regexp.MustCompile(`"schema":2,(.*?)"catalog":"[0-9a-f]+","version":"[^"]*",`).ReplaceAll(body, []byte(`"schema":1,$1`))
	journal := p.replacementPath("jq", hostPlatform())
	if err := os.WriteFile(journal, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	older := &managedReplacement{}
	if err := readManagedJSON(journal, older, maxPublicationJournalBytes); err != nil || older.Schema != 1 {
		t.Fatalf("older journal: %v %d", err, older.Schema)
	}
	if err := os.Remove(p.publicationAuthorityPath(older)); err != nil {
		t.Fatal(err)
	}
	if err := p.writePublicationAuthority(older, older.Publication); err != nil {
		t.Fatal(err)
	}
	before := environmentTreeSnapshot(t, p.Layout.Home)
	resumed := newTestProduction(p.Catalog, p.Layout)
	resumed.Publisher = p.Publisher
	release, err := resumed.BeginInstall(engine.Request{})
	if release != nil {
		_ = release()
	}
	if err == nil || !strings.Contains(err.Error(), "publication context changed from") || !strings.Contains(err.Error(), legacy) {
		t.Fatalf("older journal's global root state was not named: %v", err)
	}
	assertTreeUnchanged(t, p.Layout.Home, before)
}

func TestReplacementWithAnotherEffectiveVersionIsPreserved(t *testing.T) {
	p, _, _, _ := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	if result := p.Install(p.Catalog.Packages["jq"], hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	p.pendingReplacement.Version = "3.0.0"
	if err := p.saveReplacement(p.pendingReplacement); err != nil {
		t.Fatal(err)
	}
	before := environmentTreeSnapshot(t, p.Layout.Home)
	resumed := newTestProduction(p.Catalog, p.Layout)
	release, err := resumed.BeginInstall(engine.Request{})
	if release != nil {
		err = errors.Join(err, release())
	}
	if err == nil || !strings.Contains(err.Error(), "at version 3.0.0") {
		t.Fatalf("different effective version was recovered: %v", err)
	}
	assertTreeUnchanged(t, p.Layout.Home, before)
}

func TestManagedReplacementOwnershipCommitsAndRecovers(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprint(crash), func(t *testing.T) {
			p, e, request, root := replacementFixture(t)
			ownership := filepath.Join(p.Layout.Home, ".local", "state", "keroack", "infra", "publication-ownership", "jq.json")
			original, err := os.ReadFile(ownership)
			if err != nil {
				t.Fatalf("successful installation lost publication ownership: %v", err)
			}
			var record map[string]any
			if err := json.Unmarshal(original, &record); err != nil {
				t.Fatal(err)
			}
			identity := record["identity"].(map[string]any)
			if identity["version"] != "1.0.0" || identity["catalog"] != p.Catalog.Digest || identity["platform"] != hostPlatform() || identity["roots"].(map[string]any)["jq"] != root {
				t.Fatalf("publication does not identify its payload: %#v", identity)
			}
			setReplacementArtifact(t, p, "new payload", "2.0.0")
			if crash {
				pkg := p.Catalog.Packages["jq"]
				if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
					t.Fatalf("install: %#v", result)
				}
				p.Publisher.afterFileReplace = func(string) error { panic("simulated interruption") }
				func() {
					defer func() {
						if recover() == nil {
							t.Error("crash checkpoint not reached")
						}
					}()
					_ = p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")})
				}()
				resumed := newTestProduction(p.Catalog, p.Layout)
				release, err := resumed.BeginInstall(engine.Request{})
				if err != nil {
					t.Fatal(err)
				}
				if err := release(); err != nil {
					t.Fatal(err)
				}
				if got := readText(t, ownership); got != string(original) {
					t.Fatal("recovery did not restore publication ownership")
				}
			} else {
				result, err := e.Execute(request)
				if err != nil || result.Failures != 0 {
					t.Fatalf("replacement: %#v %v", result, err)
				}
				if err := json.Unmarshal([]byte(readText(t, ownership)), &record); err != nil {
					t.Fatal(err)
				}
				if record["identity"].(map[string]any)["version"] != "2.0.0" {
					t.Fatal("replacement did not commit ownership")
				}
			}
		})
	}
}

func TestManagedReplacementRejectsWrongPublicationIdentity(t *testing.T) {
	p, _, _, _ := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg := p.Catalog.Packages["jq"]
	if result := p.Install(pkg, hostPlatform(), nil, map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	before := environmentTreeSnapshot(t, p.Layout.Home)
	p.pendingReplacement.Version = "3.0.0"
	if err := p.PublishEnv(pkg, hostPlatform(), map[string]string{"jq": filepath.Join(p.Layout.Home, "exact-jq")}); err == nil {
		t.Fatal("publication accepted a different payload version")
	}
	if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(after, before) {
		t.Fatal("mismatched publication identity changed the home")
	}
}

func preparedUserPublication(t *testing.T, p *Production, publisher DefaultPublisher, request PublicationRequest) (PublicationRequest, []fileMutation, []registryMutation) {
	t.Helper()
	transaction := p.pendingReplacement
	roots := map[string]string{}
	for _, root := range transaction.Roots {
		roots[root.Unit] = root.Active
	}
	context, err := json.Marshal(map[string]any{"Identity": map[string]any{"catalog": transaction.Catalog, "platform": transaction.Platform, "version": transaction.Version, "roots": roots}})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(context, &request); err != nil {
		t.Fatal(err)
	}
	var files []fileMutation
	var registry []registryMutation
	prepared := errors.New("prepared publication")
	publisher.beforeMutations = func(f []fileMutation, r []registryMutation) error {
		files, registry = f, r
		return prepared
	}
	if err := publisher.publishLocked(request, nil); !errors.Is(err, prepared) {
		t.Fatalf("prepare publication: %v", err)
	}
	ownership := filepath.Join(p.Layout.Home, ".local", "state", "keroack", "infra", "publication-ownership", request.Owner+".json")
	found := false
	for _, file := range files {
		if file.path == ownership {
			found = true
		}
	}
	if !found {
		t.Fatal("publication transaction omitted durable ownership")
	}
	return request, files, registry
}

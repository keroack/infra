package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

// Each owned SDK's cache policy and installed payload.
var cacheOwnerFixtures = map[string]struct {
	policy catalog.GeneratedCachePolicy
	files  []string
}{
	"flutter": {catalog.CacheFlutterBin, []string{"bin/flutter", "bin/cache/seeded", "LICENSE"}},
	"python":  {catalog.CachePythonBytecode, []string{"cpython-3.14.6-linux-x86_64-gnu/bin/python3", "cpython-3.14.6-linux-x86_64-gnu/lib/python3.14/os.py", "cpython-3.14.6-linux-x86_64-gnu/Lib/os.py"}},
	"chrome":  {catalog.CacheChromeExtensions, []string{"chrome", "chrome_100_percent.pak", "locales/en-US.pak"}},
}

func cacheOwnerFixture(t *testing.T, packageID string) (string, managedOwner) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "owned SDK with spaces")
	policy, files := cacheOwnerFixtures[packageID].policy, cacheOwnerFixtures[packageID].files
	for _, name := range files {
		writeManagedProbeFile(t, root, name)
	}
	filesSnapshot, err := ownershipSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	owner := managedOwner{Schema: 1, Package: packageID, Unit: packageID, Platform: hostPlatform(), Identity: strings.Repeat("1", 64), Transaction: "owned-test", Files: filesSnapshot, GeneratedCaches: []catalog.GeneratedCachePolicy{policy}}
	body, err := ownerBody(owner)
	if err != nil || os.WriteFile(filepath.Join(root, managedOwnerFile), body, 0o644) != nil {
		t.Fatalf("seal cache fixture: %v", err)
	}
	return root, owner
}

func TestSDKCacheBoundariesPreserveUnknownFilesAndLinks(t *testing.T) {
	for _, tc := range []struct {
		pkg, added string
		allowed    bool
	}{
		{"flutter", "bin/cache/artifacts/engine/generated", true},
		{"flutter", "bin/cache/seeded", true},
		{"flutter", "bin/personal.txt", false},
		{"flutter", "project/source.dart", false},
		{"python", "cpython-3.14.6-linux-x86_64-gnu/lib/python3.14/__pycache__/os.cpython-314.pyc", true},
		{"python", "cpython-3.14.6-linux-x86_64-gnu/Lib/__pycache__/os.cpython-314.pyc", true},
		{"python", "cpython-3.14.6-linux-x86_64-gnu/lib/python3.14/personal.py", false},
		{"python", "cpython-3.14.6-linux-x86_64-gnu/lib/project/__pycache__/mine.pyc", false},
		{"python", "project/__pycache__/mine.pyc", false},
	} {
		t.Run(tc.pkg+"/"+tc.added, func(t *testing.T) {
			root, owner := cacheOwnerFixture(t, tc.pkg)
			writeManagedProbeFile(t, root, tc.added)
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(tc.added)), []byte("post-use cache or user bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := verifyOwnedRoot(root, owner.Package, owner.Unit, owner.Platform)
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v got %v", tc.allowed, err)
			}
			if body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tc.added))); err != nil || string(body) != "post-use cache or user bytes" {
				t.Fatalf("verification changed bytes: %q %v", body, err)
			}
		})
	}
	for _, name := range []string{"bin/cache/link", "bin/cache"} {
		t.Run("unexpected-link/"+name, func(t *testing.T) {
			root, owner := cacheOwnerFixture(t, "flutter")
			external := t.TempDir()
			writeManagedProbeFile(t, external, "user-data")
			if name == "bin/cache" {
				if err := os.Rename(filepath.Join(root, "bin/cache"), filepath.Join(t.TempDir(), "original-cache")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(external, filepath.Join(root, filepath.FromSlash(name))); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if err := verifyOwnedSnapshot(root, owner); err == nil {
				t.Fatal("new cache link accepted")
			}
			if _, err := os.Stat(filepath.Join(external, "user-data")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// What the flutter tool does to its own SDK in ordinary use: it fetches for its version check,
// refreshes git's index, builds its snapshot under packages/flutter_tools/.dart_tool and
// consumes the pub preload archives on first run. None of it is a user's work.
func TestFlutterToolStateCountsAsItsCache(t *testing.T) {
	seal := func(t *testing.T) (string, managedOwner) {
		t.Helper()
		root := filepath.Join(t.TempDir(), "flutter")
		for _, name := range []string{"bin/flutter", "bin/cache/seeded", "LICENSE", ".git/HEAD", ".git/index", ".pub-preload-cache/args-2.7.0.tar.gz", "packages/flutter_tools/pubspec.yaml", "packages/flutter_tools/lib/executable.dart", "packages/flutter/pubspec.yaml"} {
			writeManagedProbeFile(t, root, name)
		}
		files, err := ownershipSnapshot(root)
		if err != nil {
			t.Fatal(err)
		}
		return root, managedOwner{Schema: 1, Package: "flutter", Unit: "flutter", Platform: hostPlatform(), Identity: strings.Repeat("1", 64), Transaction: "owned-test", Files: files, GeneratedCaches: []catalog.GeneratedCachePolicy{catalog.CacheFlutterBin}}
	}
	use := func(t *testing.T, root string) {
		t.Helper()
		for _, name := range []string{".git/FETCH_HEAD", ".git/refs/remotes/origin/stable", ".git/objects/pack/pack-1.pack", "packages/flutter_tools/.dart_tool/package_config.json"} {
			writeManagedProbeFile(t, root, name)
		}
		if err := os.WriteFile(filepath.Join(root, ".git", "index"), []byte("refreshed index"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(root, ".pub-preload-cache")); err != nil {
			t.Fatal(err)
		}
	}
	root, owner := seal(t)
	use(t, root)
	if err := verifyOwnedSnapshot(root, owner); err != nil {
		t.Fatalf("flutter tool state refused: %v", err)
	}
	for _, name := range []string{"packages/flutter_tools/lib/mine.dart", "packages/flutter/.dart_tool/package_config.json", ".github/workflow.yml"} {
		t.Run("user/"+name, func(t *testing.T) {
			root, owner := seal(t)
			use(t, root)
			writeManagedProbeFile(t, root, name)
			if err := verifyOwnedSnapshot(root, owner); err == nil {
				t.Fatal("user bytes accepted as flutter tool state")
			}
		})
	}
	t.Run("edited source", func(t *testing.T) {
		root, owner := seal(t)
		if err := os.WriteFile(filepath.Join(root, "packages", "flutter_tools", "lib", "executable.dart"), []byte("edited"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := verifyOwnedSnapshot(root, owner); err == nil {
			t.Fatal("edited SDK source accepted")
		}
	})
	t.Run("git added later", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "flutter")
		writeManagedProbeFile(t, root, "bin/flutter")
		files, err := ownershipSnapshot(root)
		if err != nil {
			t.Fatal(err)
		}
		owner := managedOwner{Schema: 1, Package: "flutter", Unit: "flutter", Platform: hostPlatform(), Identity: strings.Repeat("1", 64), Transaction: "owned-test", Files: files, GeneratedCaches: []catalog.GeneratedCachePolicy{catalog.CacheFlutterBin}}
		writeManagedProbeFile(t, root, ".git/HEAD")
		if err := verifyOwnedSnapshot(root, owner); err == nil {
			t.Fatal("git metadata the install did not have accepted")
		}
	})
}

// Chrome makes its external extensions directory beside its executable, empty, whenever it
// starts with extensions on: a Chrome a tool had driven could not be replaced ("changed or
// unrecognized file outside declared SDK caches: extensions"). What is put in it is someone's.
func TestChromeExternalExtensionsDirectoryCountsAsItsState(t *testing.T) {
	used := func(t *testing.T) (string, managedOwner) {
		t.Helper()
		root, owner := cacheOwnerFixture(t, "chrome")
		if err := os.Mkdir(filepath.Join(root, "extensions"), 0o700); err != nil {
			t.Fatal(err)
		}
		return root, owner
	}
	root, owner := used(t)
	if err := verifyOwnedRoot(root, owner.Package, owner.Unit, owner.Platform); err != nil {
		t.Fatalf("chrome's own directory refused: %v", err)
	}
	expected, err := ownerDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Production{}).removeOwnedRoot(root, owner.Package, owner.Unit, owner.Platform, expected); err != nil {
		t.Fatalf("used Chrome not removed: %v", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("used Chrome retained: %v", err)
	}
	t.Run("an extension someone placed", func(t *testing.T) {
		root, owner := used(t)
		writeManagedProbeFile(t, root, "extensions/placed-extension.json")
		if err := verifyOwnedRoot(root, owner.Package, owner.Unit, owner.Platform); err == nil {
			t.Fatal("a placed extension accepted as Chrome's state")
		}
	})
}

func TestSDKCacheCleanupCapsuleIsReplayableAndBounded(t *testing.T) {
	for _, interrupt := range []string{"bin/cache/generated", managedOwnerFile, removalDirectory + "/intent", removalDirectory + "/owner"} {
		t.Run(interrupt, func(t *testing.T) {
			root, owner := cacheOwnerFixture(t, "flutter")
			writeManagedProbeFile(t, root, "bin/cache/generated")
			if err := os.WriteFile(filepath.Join(root, "bin/cache/seeded"), []byte("changed cache"), 0o600); err != nil {
				t.Fatal(err)
			}
			expected, err := ownerDigest(root)
			if err != nil {
				t.Fatal(err)
			}
			p := &Production{replacementCheckpoint: func(point, name string) {
				if point == "cleanup-captured" && filepath.Base(name) == removalName(interrupt) {
					panic("interrupted cache cleanup")
				}
			}}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("checkpoint not reached")
					}
				}()
				if err := p.removeOwnedRoot(root, owner.Package, owner.Unit, owner.Platform, expected); err != nil {
					t.Errorf("cleanup: %v", err)
				}
			}()
			p.replacementCheckpoint = nil
			if err := p.removeOwnedRoot(root, owner.Package, owner.Unit, owner.Platform, expected); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old SDK retained: %v", err)
			}
		})
	}
	root, owner := cacheOwnerFixture(t, "flutter")
	writeManagedProbeFile(t, root, "bin/cache/generated")
	files, body, err := ownedCleanupFiles(root, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) <= len(owner.Files) {
		t.Fatal("post-use cache missing from cleanup authority")
	}
	var capsule managedOwner
	if err := json.Unmarshal(body, &capsule); err != nil {
		t.Fatal(err)
	}
	writeManagedProbeFile(t, root, "user-project.txt")
	actual, err := ownershipSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	capsule.CleanupFiles = actual
	if _, _, err := ownedCleanupFiles(root, capsule); err == nil {
		t.Fatal("capsule adopted outside-cache bytes")
	}
	capsule = owner
	capsule.GeneratedCaches = nil
	capsule.CleanupFiles = files
	if _, _, err := ownedCleanupFiles(root, capsule); err == nil {
		t.Fatal("undeclared cache cleanup accepted")
	}
}

func TestSDKCacheCleanupRejectsPostCaptureAdditions(t *testing.T) {
	root, owner := cacheOwnerFixture(t, "flutter")
	writeManagedProbeFile(t, root, "bin/cache/generated")
	expected, err := ownerDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	p := &Production{replacementCheckpoint: func(point, name string) {
		if point == "cleanup-captured" {
			panic("interrupt")
		}
	}}
	func() {
		defer func() { _ = recover() }()
		_ = p.removeOwnedRoot(root, owner.Package, owner.Unit, owner.Platform, expected)
	}()
	writeManagedProbeFile(t, root, "bin/cache/after-capture")
	p.replacementCheckpoint = nil
	if err := p.removeOwnedRoot(root, owner.Package, owner.Unit, owner.Platform, expected); err == nil {
		t.Fatal("cleanup widened frozen inventory")
	}
	if _, err := os.Stat(filepath.Join(root, "bin/cache/after-capture")); err != nil {
		t.Fatal(err)
	}
}

func TestSDKCacheArchiveSeededLinksRequireExactOriginalTarget(t *testing.T) {
	root, owner := cacheOwnerFixture(t, "flutter")
	link := filepath.Join(root, "bin/cache/seeded-link")
	if err := os.Symlink("seeded", link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	files, err := ownershipSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	owner.Files = files
	if err := verifyOwnedSnapshot(root, owner); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../LICENSE", link); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedSnapshot(root, owner); err == nil {
		t.Fatal("changed archive-seeded link accepted")
	}
	owner.GeneratedCaches = nil
	writeManagedProbeFile(t, root, "bin/cache/additional")
	if err := verifyOwnedSnapshot(root, owner); err == nil {
		t.Fatal("cache exemption inferred without declaration")
	}
}

func TestSDKCacheRejectsInvalidCanonicalOwnerAndCapsule(t *testing.T) {
	for _, kind := range []string{"active-cleanup-inventory", "wrong-package-policy", "duplicate-policy", "unknown-policy", "duplicate-inventory", "escaping-inventory", "outside-cache-inventory", "different-original-owner"} {
		t.Run(kind, func(t *testing.T) {
			root, owner := cacheOwnerFixture(t, "flutter")
			writeManagedProbeFile(t, root, "bin/cache/generated")
			files, _, err := ownedCleanupFiles(root, owner)
			if err != nil {
				t.Fatal(err)
			}
			capsule := owner
			capsule.CleanupFiles = files
			switch kind {
			case "active-cleanup-inventory":
				body, err := ownerBody(capsule)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, managedOwnerFile), body, 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := readOwner(root, owner.Package, owner.Unit, owner.Platform); err == nil {
					t.Fatal("active owner granted cleanup authority")
				}
				return
			case "wrong-package-policy":
				capsule.Package, capsule.Unit = "rust", "rustup"
			case "duplicate-policy":
				capsule.GeneratedCaches = append(capsule.GeneratedCaches, catalog.CacheFlutterBin)
			case "unknown-policy":
				capsule.GeneratedCaches = []catalog.GeneratedCachePolicy{"all-files"}
			case "duplicate-inventory":
				capsule.CleanupFiles = append(capsule.CleanupFiles, files[0])
			case "escaping-inventory":
				capsule.CleanupFiles = append(capsule.CleanupFiles, ownedFile{Path: "../user-data", Mode: 0o600, Digest: strings.Repeat("1", 64)})
			case "outside-cache-inventory":
				capsule.CleanupFiles = append(capsule.CleanupFiles, ownedFile{Path: "user-data", Mode: 0o600, Digest: strings.Repeat("1", 64)})
			case "different-original-owner":
				capsule.Transaction = "other-transaction"
			}
			body, err := ownerBody(capsule)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, removalDirectory), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, removalDirectory, "owner"), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := ownedCleanupFiles(root, owner); err == nil {
				t.Fatal("invalid cleanup capsule accepted")
			}
			if _, err := os.Stat(filepath.Join(root, "LICENSE")); err != nil {
				t.Fatal("owner bytes changed", err)
			}
		})
	}
}

func TestPythonBytecodeCleanupPreservesExternalData(t *testing.T) {
	root, owner := cacheOwnerFixture(t, "python")
	for _, name := range []string{"cpython-3.14.6-linux-x86_64-gnu/lib/python3.14/__pycache__/os.cpython-314.pyc", "cpython-3.14.6-linux-x86_64-gnu/Lib/__pycache__/os.cpython-314.pyc"} {
		writeManagedProbeFile(t, root, name)
	}
	external := t.TempDir()
	for _, name := range []string{"npm/bin/my-tool", "cargo/bin/my-tool", "project/main.py"} {
		writeManagedProbeFile(t, external, name)
	}
	expected, err := ownerDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	p := &Production{}
	if err := p.removeOwnedRoot(root, owner.Package, owner.Unit, owner.Platform, expected); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old Python payload retained: %v", err)
	}
	for _, name := range []string{"npm/bin/my-tool", "cargo/bin/my-tool", "project/main.py"} {
		if body, err := os.ReadFile(filepath.Join(external, filepath.FromSlash(name))); err != nil || string(body) != "stub" {
			t.Fatalf("external data changed: %s %q %v", name, body, err)
		}
	}
}

func TestFlutterReplacementAfterCacheUseUpgradesAndDowngrades(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	platform := hostPlatform()
	pkg := cat.Packages["flutter"]
	if _, ok := pkg.PlatformBindings[platform]; !ok {
		t.Skip("Flutter unavailable on this native target")
	}
	requirement := pkg.Requirements[platform]
	requirement.DiskBytes = 1 // the fake's, not the SDK's
	pkg.Requirements[platform] = requirement
	stderr := &bytes.Buffer{}
	e := &engine.Engine{Catalog: cat, Platform: platform, Runtime: p, Stderr: stderr}
	request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "flutter", Roots: map[string]string{"flutter": filepath.Join(p.Layout.Home, "exact-flutter")}}
	for _, version := range []string{"3.47.4", "3.48.0", "3.47.4"} {
		pkg.Pin = &version
		pkg.Probe.Expected = []catalog.ProbeExpected{{Name: "flutter-version", Value: version}, {Name: "dart-version", Value: "3.13.3"}}
		cat.Packages["flutter"] = pkg
		executable, dart := "bin/flutter", "bin/cache/dart-sdk/bin/dart"
		if hostIsWindows() {
			executable += ".bat"
			dart += ".exe"
		}
		payload := zipBytes(t, map[string][]byte{"flutter/" + executable: []byte("flutter"), "flutter/" + dart: []byte("dart"), "flutter/bin/cache/dart-sdk/version": []byte("3.13.3"), "flutter/bin/cache/flutter.version.json": []byte(`{"frameworkVersion":"` + version + `","dartSdkVersion":"3.13.3"}`), "flutter/.git/HEAD": []byte("ref: refs/heads/stable"), "flutter/.git/index": []byte("index"), "flutter/.pub-preload-cache/args-2.7.0.tar.gz": []byte("archive"), "flutter/packages/flutter_tools/pubspec.yaml": []byte("name: flutter_tools")}, 0o755)
		artifact, server := serveBytes(t, payload)
		artifact.ID, artifact.Kind, artifact.Version = "flutter-"+platform, "archive", version
		artifact.InstalledExecutable = &executable
		archiveRoot := "flutter"
		format, rootMode := "zip", "implicit"
		artifact.Archive, artifact.ArchiveRootName, artifact.ArchiveRootMode = &format, &archiveRoot, &rootMode
		cat.Artifacts[artifact.ID] = artifact
		p.HTTP = server.Client()
		result, err := e.Execute(request)
		if err != nil || result.Failures != 0 || len(result.Installed) != 1 {
			t.Fatalf("%s: %#v %v %s", version, result, err, stderr)
		}
		root, err := p.Layout.packageRoot(cat, pkg, platform, request.Roots)
		if err != nil {
			t.Fatal(err)
		}
		writeManagedProbeFile(t, root, "bin/cache/artifacts/new-engine/generated")
		for _, name := range []string{".git/FETCH_HEAD", ".git/objects/pack/pack-1.pack", "packages/flutter_tools/.dart_tool/package_config.json"} {
			writeManagedProbeFile(t, root, name)
		}
		if os.WriteFile(filepath.Join(root, ".git", "index"), []byte("refreshed index"), 0o644) != nil || os.RemoveAll(filepath.Join(root, ".pub-preload-cache")) != nil {
			t.Fatal("simulate flutter tool use")
		}
		if err := os.WriteFile(filepath.Join(root, "bin/cache/dart-sdk/bin/dart"+map[bool]string{true: ".exe", false: ""}[hostIsWindows()]), []byte("runtime generated dart payload"), 0o755); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Dir(root))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.Contains(entry.Name(), ".previous-") {
				t.Fatalf("old payload retained: %s", entry.Name())
			}
		}
	}
	before := desiredManagedIdentity(p, pkg, platform)
	pkg.GeneratedCaches = nil
	if before == desiredManagedIdentity(p, pkg, platform) {
		t.Fatal("cache policy omitted from desired identity")
	}
}

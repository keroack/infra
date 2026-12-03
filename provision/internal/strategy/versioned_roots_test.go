package strategy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestRootUnitsResolveCatalogOwners(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	for platform := range cat.Platforms {
		for _, pair := range [][2]string{{"python", "python"}, {"uv", "uv"}, {"android", "android"}, {"android-cli", "android-cli"}, {"cargo", "rust"}, {"rustup", "rust"}} {
			unit, id := pair[0], pair[1]
			if !slices.Contains(cat.Packages[id].Platforms, platform) {
				continue
			}
			root, err := layout.packageRoot(cat, catalog.Package{RootUnit: &unit}, platform, nil)
			want := filepath.Join(layout.Packages, unit, packageVersion(cat.Packages[id], platform))
			if err != nil || root != want {
				t.Fatalf("%s/%s: got %q %v; want %q", platform, unit, root, err, want)
			}
		}
	}
	pkg := cat.Packages["python"]
	pkg.Pin = nil
	pkg.Pins = map[string]string{}
	for platform := range cat.Platforms {
		version := "3.99-" + platform
		pkg.Pins[platform] = version
		cat.Packages[pkg.ID] = pkg
		root, err := layout.packageRoot(cat, catalog.Package{RootUnit: pkg.RootUnit, Pin: ptr("wrong")}, platform, nil)
		if err != nil || root != filepath.Join(layout.Packages, "python", version) {
			t.Fatalf("platform pin root: %q %v", root, err)
		}
	}
	pkg.Pin, pkg.Pins = nil, nil
	pkg.Baselines = map[string]string{"linux-x64": "3.99.1"}
	cat.Packages[pkg.ID] = pkg
	root, err := layout.packageRoot(cat, pkg, "linux-x64", nil)
	if err != nil || root != filepath.Join(layout.Packages, "python", "3.99.1") {
		t.Fatalf("baseline root: %q %v", root, err)
	}
}

func TestDefaultVersionsCoexistAndReselectVerifiedEnvironment(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	e := engine.Engine{Catalog: cat, Platform: hostPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
	request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "jq"}
	type installed struct {
		digest   string
		pkg      catalog.Package
		artifact catalog.Artifact
		root     string
		tree     map[string]environmentSnapshot
	}
	var versions []installed
	for _, version := range []string{"2.0.0", "1.0.0"} {
		setReplacementArtifact(t, p, version, version)
		cat.Digest = sha256Hex([]byte(version))
		pkg := cat.Packages["jq"]
		if len(versions) > 0 {
			redirected := request
			redirected.Roots = map[string]string{"jq": versions[0].root}
			if result, err := e.Execute(redirected); err == nil && result.Failures == 0 {
				t.Fatal("new pin replaced an older default address through an exact override")
			}
		}
		if result, err := e.Execute(request); err != nil || result.Failures != 0 {
			t.Fatalf("install %s: %#v %v %s", version, result, err, e.Stderr)
		}
		root, err := p.Layout.packageRoot(cat, pkg, hostPlatform(), nil)
		if err != nil {
			t.Fatal(err)
		}
		artifact, _ := p.artifactFor(pkg, hostPlatform())
		versions = append(versions, installed{cat.Digest, pkg, artifact, root, environmentTreeSnapshot(t, root)})
	}
	if versions[0].root == versions[1].root {
		t.Fatal("pins replaced the same payload root")
	}
	for _, v := range versions {
		cat.Digest = v.digest
		cat.Packages["jq"], cat.Artifacts[v.artifact.ID] = v.pkg, v.artifact
		if got := p.Probe(v.pkg, hostPlatform(), nil); got.State != engine.ProbeReady {
			t.Fatalf("retained pin: %#v", got)
		}
		env, err := p.Environment([]catalog.Package{v.pkg}, hostPlatform(), nil)
		if err != nil || len(env.Paths) != 1 || env.Paths[0] != v.root {
			t.Fatalf("pin environment: %#v %v", env, err)
		}
		if !reflect.DeepEqual(v.tree, environmentTreeSnapshot(t, v.root)) {
			t.Fatal("other pin changed payload")
		}
		if result := p.Install(v.pkg, hostPlatform(), nil, nil); !result.Installed || !p.pendingReplacement.Roots[0].HadPrevious {
			t.Fatalf("same-identity repair unavailable: %#v", result)
		}
		if err := p.PublishEnv(v.pkg, hostPlatform(), nil); err != nil {
			t.Fatal(err)
		}
		if err := p.CompleteInstall(v.pkg, hostPlatform(), true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDefaultVersionIdentityConflictPreservesPayloadBeforeMutation(t *testing.T) {
	for _, companion := range []bool{false, true} {
		t.Run(map[bool]string{false: "primary", true: "companion"}[companion], func(t *testing.T) {
			cat, err := catalog.Load("../../catalog.json")
			if err != nil {
				t.Fatal(err)
			}
			p := newTestProduction(cat, testLayout(t))
			setReplacementArtifact(t, p, "original", "1.0.0")
			pkg := cat.Packages["jq"]
			if companion {
				delete(cat.Packages, "rust")
				pkg.CompanionRoots = map[string][]string{hostPlatform(): {"rustup"}}
				cat.Packages[pkg.ID] = pkg
			}
			e := engine.Engine{Catalog: cat, Platform: hostPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
			request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "jq"}
			if result, err := e.Execute(request); err != nil || result.Failures != 0 {
				t.Fatalf("initial: %#v %v %s", result, err, e.Stderr)
			}
			root, _ := p.Layout.packageRoot(cat, pkg, hostPlatform(), nil)
			if companion {
				root = p.defaultRootBase("rustup", hostPlatform())
				owner, err := readOwner(root, pkg.ID, "rustup", hostPlatform())
				if err != nil {
					t.Fatal(err)
				}
				owner.Identity = strings.Repeat("f", 64)
				body, err := json.Marshal(owner)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, managedOwnerFile), body, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				setReplacementArtifact(t, p, "incompatible", "1.0.0")
				cat.Digest = sha256Hex([]byte("different catalog"))
				pkg = cat.Packages["jq"]
			}
			before := environmentTreeSnapshot(t, p.Layout.Home)
			result := p.Install(pkg, hostPlatform(), nil, nil)
			if !result.Blocked || !strings.Contains(result.Detail, "identity") {
				t.Fatalf("occupied default replaced: %#v", result)
			}
			if !reflect.DeepEqual(before, environmentTreeSnapshot(t, p.Layout.Home)) {
				t.Fatal("identity conflict mutated installation state")
			}
			if got := p.Probe(pkg, hostPlatform(), nil); got.State != engine.ProbeBlocked {
				t.Fatalf("identity conflict was not blocked before installation: %#v", got)
			}
			if !companion {
				custom := filepath.Join(p.Layout.Home, "different-catalog")
				request.Roots = map[string]string{"jq": custom}
				if result, err := e.Execute(request); err != nil || result.Failures != 0 {
					t.Fatalf("conflicting catalog's disjoint override: %#v %v %s", result, err, e.Stderr)
				}
			}
		})
	}
}

func TestVersionedRootRejectsUnsafeComponentsAndAliases(t *testing.T) {
	for _, version := range []string{"", "..", "../other", `1\other`, "1:ads", "1.", "CON", "nul.txt", "COM1", "LPT9", "1 "} {
		t.Run(version, func(t *testing.T) {
			cat, err := catalog.Load("../../catalog.json")
			if err != nil {
				t.Fatal(err)
			}
			pkg := cat.Packages["jq"]
			pkg.Pin = &version
			cat.Packages[pkg.ID] = pkg
			if root, err := testLayout(t).packageRoot(cat, pkg, "linux-x64", nil); err == nil {
				t.Fatalf("unsafe version selected %q", root)
			}
		})
	}
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	pkg := cat.Packages["jq"]
	pkg.Pin = ptr("1.0-RC1")
	cat.Packages[pkg.ID] = pkg
	layout := testLayout(t)
	alias := filepath.Join(layout.Packages, "jq", "1.0-rc1")
	if err := os.MkdirAll(alias, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := layout.packageRoot(cat, pkg, "linux-x64", nil); err == nil {
		t.Fatal("case alias accepted")
	}
	root, _ := layout.defaultRoot(cat, "jq", "linux-x64")
	if _, err := layout.packageRoot(cat, pkg, "linux-x64", map[string]string{"jq": root}); err == nil {
		t.Fatal("exact default override bypassed case alias rejection")
	}
	if _, err := layout.packageRoot(cat, pkg, "linux-x64", map[string]string{"jq": strings.Replace(root, "RC1", "rC1", 1)}); err == nil {
		t.Fatal("explicit case alias bypassed rejection")
	}
}

func TestLegacyOwnedParentRequiresDisjointOverride(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	setReplacementArtifact(t, p, "legacy payload", "1.0.0")
	pkg := cat.Packages["jq"]
	legacy := filepath.Join(p.Layout.Packages, "jq")
	e := engine.Engine{Catalog: cat, Platform: hostPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
	request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "jq", Roots: map[string]string{"jq": legacy}}
	if result, err := e.Execute(request); err != nil || result.Failures != 0 {
		t.Fatalf("legacy installation: %#v %v %s", result, err, e.Stderr)
	}
	before := environmentTreeSnapshot(t, legacy)
	state, _ := p.rootBasesPath(hostPlatform())
	saved, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	cat.Digest = sha256Hex([]byte("new catalog"))
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	pkg = cat.Packages["jq"]
	if _, err := p.ResolveRoots([]catalog.Package{pkg}, hostPlatform(), nil); err == nil || !strings.Contains(err.Error(), "legacy") {
		t.Fatalf("legacy parent accepted: %v", err)
	}
	if result := p.Install(pkg, hostPlatform(), nil, nil); !result.Blocked || !strings.Contains(result.Detail, "legacy") {
		t.Fatalf("direct installation accepted legacy parent: %#v", result)
	}
	custom := filepath.Join(p.Layout.Home, "disjoint")
	roots, err := p.ResolveRoots([]catalog.Package{pkg}, hostPlatform(), map[string]string{"jq": custom})
	if err != nil || roots["jq"] != custom {
		t.Fatalf("disjoint override: %v %v", roots, err)
	}
	if after := environmentTreeSnapshot(t, legacy); !reflect.DeepEqual(before, after) {
		t.Fatal("legacy payload changed")
	}
	if after, err := os.ReadFile(state); err != nil || !bytes.Equal(saved, after) {
		t.Fatal("legacy catalog override changed")
	}
}

func TestSelectedRootsRejectOverlapAndWindowsCaseAliases(t *testing.T) {
	for _, kind := range []string{"equal", "nested", "windows-case", "physical-alias"} {
		t.Run(kind, func(t *testing.T) {
			cat, err := catalog.Load("../../catalog.json")
			if err != nil {
				t.Fatal(err)
			}
			p := newTestProduction(cat, testLayout(t))
			platform := "linux-x64"
			first := filepath.Join(p.Layout.Home, "SDK")
			second := first
			if kind == "nested" {
				second = filepath.Join(first, "child")
			}
			if kind == "windows-case" {
				platform = "windows-x64"
				second = filepath.Join(p.Layout.Home, "sdk")
			}
			if kind == "physical-alias" {
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(p.Layout.Home, alias); err != nil {
					t.Skip("symlinks unavailable")
				}
				second = filepath.Join(alias, "SDK")
			}
			if _, err := p.ResolveRoots([]catalog.Package{cat.Packages["jq"], cat.Packages["uv"]}, platform, map[string]string{"jq": first, "uv": second}); err == nil {
				t.Fatal("overlapping unit roots accepted")
			}
			if _, err := os.Lstat(first); !os.IsNotExist(err) {
				t.Fatalf("overlap validation mutated root: %v", err)
			}
		})
	}
}

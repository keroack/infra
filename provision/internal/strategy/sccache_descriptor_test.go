package strategy

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/platform"
	"github.com/keroack/infra/provision/internal/sccache"
)

type sccacheDescriber interface {
	DescribeSccacheExecutable(catalog.Package, string, map[string]string) (sccache.ExecutableIdentity, error)
}

type sccacheDigestDescriber interface {
	describeSccacheExecutable(catalog.Package, string, map[string]string, func(*os.File) (string, error)) (sccache.ExecutableIdentity, error)
}

func requireSccacheDescriber(t *testing.T, p *Production) sccacheDescriber {
	t.Helper()
	describer, ok := any(p).(sccacheDescriber)
	if !ok {
		t.Fatal("Production lacks the read-only selected executable descriptor")
	}
	return describer
}

func descriptorPlatform() string {
	osName, _ := platform.NativeOS(runtime.GOOS)
	arch, _ := platform.NativeArchitecture(runtime.GOARCH)
	return string(osName) + "-" + string(arch)
}

func descriptorFixture(t *testing.T, id string, direct bool) (*Production, catalog.Package, catalog.Artifact, string) {
	t.Helper()
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	pkg := cat.Packages[id]
	p := newTestProduction(cat, testLayout(t))
	artifact, err := p.artifactFor(pkg, descriptorPlatform())
	if err != nil {
		t.Fatal(err)
	}
	// No fixture installation, process or network is needed to establish receipts.
	if direct {
		pkg.Strategy = catalog.StrategyDirectExecutable
		pkg.Probe.Kind = catalog.ProbeCommandVersion
		artifact.SHA256 = sha256Hex([]byte("test executable"))
		artifact.CriticalFiles = nil
	} else {
		artifact.CriticalFiles = []catalog.CriticalFile{{Path: *artifact.InstalledExecutable, SHA256: sha256Hex([]byte("test executable"))}}
	}
	cat.Packages[id], cat.Artifacts[artifact.ID] = pkg, artifact
	root := mustEnvironmentRoot(t, p, pkg, descriptorPlatform(), nil)
	prepareEnvironmentPackage(t, p, pkg, descriptorPlatform(), nil)
	if direct {
		writeDirectTest(t, filepath.Join(root, "receipt"), artifact.SHA256+"\n")
	}
	p.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		t.Fatal("descriptor executed a tool")
		return CommandResult{}, nil
	}
	p.LookPath = func(string) (string, error) {
		t.Fatal("descriptor searched PATH")
		return "", nil
	}
	return p, pkg, artifact, root
}

func TestHeavySccacheDescriptorSelectedVersionsAndExactRoots(t *testing.T) {
	for _, id := range []string{"act", "sccache"} {
		for _, direct := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/direct=%t", id, direct), func(t *testing.T) {
				p, pkg, artifact, root := descriptorFixture(t, id, direct)
				describer := requireSccacheDescriber(t, p)
				check := func(roots map[string]string, wantRoot string) sccache.ExecutableIdentity {
					t.Helper()
					before := directTree(t, p.Layout.Home)
					got, err := describer.DescribeSccacheExecutable(pkg, descriptorPlatform(), roots)
					if err != nil || got.Path != filepath.Join(wantRoot, *artifact.InstalledExecutable) || got.SHA256 != sha256Hex([]byte("test executable")) || got.FileID == "" {
						t.Fatalf("descriptor = %+v, %v; root %s", got, err, wantRoot)
					}
					if after := directTree(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
						t.Fatalf("descriptor mutated state: before=%v after=%v", before, after)
					}
					return got
				}
				first := check(nil, root)
				otherCatalog := *p.Catalog
				otherCatalog.Packages = maps.Clone(p.Catalog.Packages)
				otherCatalog.Digest = strings.Repeat("f", 64)
				pkg.Pin = nil
				pkg.Pins = map[string]string{descriptorPlatform(): "99.0.0"}
				otherCatalog.Packages[id] = pkg
				p.Catalog = &otherCatalog
				other := mustEnvironmentRoot(t, p, pkg, descriptorPlatform(), nil)
				prepareEnvironmentPackage(t, p, pkg, descriptorPlatform(), nil)
				if direct {
					writeDirectTest(t, filepath.Join(other, "receipt"), artifact.SHA256+"\n")
				}
				if got := check(nil, other); got.Path == first.Path || got.FileID == first.FileID {
					t.Fatal("catalog versions did not select distinct physical executables")
				}
				exact := filepath.Join(p.Layout.Home, "remembered tools ü 日本語")
				if err := os.Rename(other, exact); err != nil {
					t.Fatal(err)
				}
				statePath, err := p.rootBasesPath(descriptorPlatform())
				if err != nil {
					t.Fatal(err)
				}
				if err := writeReceipt(statePath, fmt.Sprintf("{\"schema\":1,\"roots\":[{\"unit\":%q,\"base\":%q}]}\n", id, exact)); err != nil {
					t.Fatal(err)
				}
				selected, _, err := p.readRootBases(descriptorPlatform())
				if err != nil {
					t.Fatal(err)
				}
				check(selected, exact)
			})
		}
	}
}

func TestHeavySccacheDescriptorRefusesUnverifiedEvidence(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, change := range []string{"missing receipt", "corrupt receipt", "missing executable", "tampered executable", "directory executable", "symlink executable", "hardlink executable", "symlink root", "symlink ancestor", "symlink executable parent", "non executable", "foreign platform", "foreign architecture", "unsupported strategy", "missing executable evidence", "ambiguous artifact", "missing digest", "wrong digest", "ambiguous digest", "wrong size", "incomplete publication", "missing root"} {
			t.Run(fmt.Sprintf("direct=%t/%s", direct, change), func(t *testing.T) {
				p, pkg, artifact, root := descriptorFixture(t, "sccache", direct)
				describer := requireSccacheDescriber(t, p)
				path := filepath.Join(root, *artifact.InstalledExecutable)
				receipt := p.packageReceiptPath(root, pkg.ID)
				if direct {
					receipt = filepath.Join(root, "receipt")
				}
				platformID := descriptorPlatform()
				switch change {
				case "missing receipt":
					mustRemove(t, receipt)
				case "corrupt receipt":
					writeDirectTest(t, receipt, "corrupt\n")
				case "missing executable":
					mustRemove(t, path)
				case "tampered executable":
					writeDirectTest(t, path, "tampered executable")
				case "directory executable":
					mustRemove(t, path)
					if err := os.Mkdir(path, 0o755); err != nil {
						t.Fatal(err)
					}
				case "symlink executable", "symlink root", "symlink ancestor":
					linked := path
					if change == "symlink root" {
						linked = root
					}
					if change == "symlink ancestor" {
						linked = p.Layout.Packages
					}
					moved := linked + "-physical"
					if err := os.Rename(linked, moved); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(moved, linked); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				case "hardlink executable":
					if err := os.Link(path, path+"-alias"); err != nil {
						t.Fatal(err)
					}
				case "symlink executable parent":
					if err := os.Mkdir(filepath.Join(root, "physical"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(path, filepath.Join(root, "physical", filepath.Base(path))); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(root, "physical"), filepath.Join(root, "alias")); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
					artifact.InstalledExecutable = ptr("alias/" + filepath.Base(path))
					artifact.CriticalFiles = []catalog.CriticalFile{{Path: *artifact.InstalledExecutable, SHA256: sha256Hex([]byte("test executable"))}}
				case "non executable":
					if runtime.GOOS == "windows" {
						t.Skip("POSIX permissions; Windows execute ACL requires native qualification")
					}
					if err := os.Chmod(path, 0o644); err != nil {
						t.Fatal(err)
					}
				case "foreign platform":
					platformID = "windows-x64"
					if runtime.GOOS == "windows" {
						platformID = "linux-x64"
					}
				case "foreign architecture":
					platformID = strings.Replace(platformID, "x64", "arm64", 1)
					if runtime.GOARCH == "arm64" {
						platformID = strings.Replace(platformID, "arm64", "x64", 1)
					}
				case "unsupported strategy":
					pkg.Strategy = catalog.StrategyManagedRuntime
				case "missing executable evidence":
					if direct {
						t.Skip("direct bytes have the native package executable name")
					}
					artifact.InstalledExecutable = nil
				case "ambiguous artifact":
					pkg.Artifacts = append(pkg.Artifacts, artifact.ID)
				case "missing digest", "wrong digest", "ambiguous digest", "wrong size":
					if direct {
						t.Skip("archive installed-file evidence")
					}
					switch change {
					case "missing digest":
						artifact.CriticalFiles = nil
					case "wrong digest":
						artifact.CriticalFiles[0].SHA256 = strings.Repeat("0", 64)
					case "ambiguous digest":
						artifact.CriticalFiles = append(artifact.CriticalFiles, artifact.CriticalFiles[0])
					case "wrong size":
						size := int64(1)
						artifact.CriticalFiles[0].Size = &size
					}
				case "incomplete publication":
					if direct {
						t.Skip("archive publication marker")
					}
					writeDirectTest(t, filepath.Join(root, ".keroack-incomplete-fixture"), "incomplete")
				case "missing root":
					if err := os.Rename(root, root+"-away"); err != nil {
						t.Fatal(err)
					}
				}
				p.Catalog.Artifacts[artifact.ID] = artifact
				before := directTree(t, p.Layout.Home)
				got, err := describer.DescribeSccacheExecutable(pkg, platformID, nil)
				if err == nil || got != (sccache.ExecutableIdentity{}) {
					t.Fatalf("%s exposed usable descriptor: %+v, %v", change, got, err)
				}
				if !reflect.DeepEqual(before, directTree(t, p.Layout.Home)) {
					t.Fatal("refusal mutated state")
				}
			})
		}
	}
}

func TestHeavySccacheDescriptorReplacementDuringVerification(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for _, change := range []string{"file", "root", "ancestor", "receipt", "bytes", "preserved metadata", "hardlink"} {
			t.Run(fmt.Sprintf("direct=%t/%s", direct, change), func(t *testing.T) {
				p, pkg, artifact, root := descriptorFixture(t, "sccache", direct)
				describer, ok := any(p).(sccacheDigestDescriber)
				if !ok {
					t.Fatal("descriptor lacks a held-file verification boundary")
				}
				got, err := describer.describeSccacheExecutable(pkg, descriptorPlatform(), nil, func(file *os.File) (string, error) {
					digest, err := directDigest(file)
					path := filepath.Join(root, *artifact.InstalledExecutable)
					switch change {
					case "file":
						if err := os.Rename(path, path+"-held"); err != nil {
							t.Fatal(err)
						}
						writeEnvironmentExecutable(t, path)
					case "root", "ancestor":
						moved := root
						if change == "ancestor" {
							moved = p.Layout.Packages
						}
						if err := os.Rename(moved, moved+"-held"); err != nil {
							t.Fatal(err)
						}
						prepareEnvironmentPackage(t, p, pkg, descriptorPlatform(), nil)
					case "receipt":
						receipt := p.packageReceiptPath(root, pkg.ID)
						if direct {
							receipt = filepath.Join(root, "receipt")
						}
						writeDirectTest(t, receipt, "changed receipt\n")
					case "bytes":
						writeDirectTest(t, path, "changed after hash")
					case "preserved metadata":
						info, err := file.Stat()
						if err != nil {
							t.Fatal(err)
						}
						writeDirectTest(t, path, strings.Repeat("x", int(info.Size())))
						if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
							t.Fatal(err)
						}
					case "hardlink":
						if err := os.Link(path, path+"-alias"); err != nil {
							t.Fatal(err)
						}
					}
					return digest, err
				})
				if err == nil || got != (sccache.ExecutableIdentity{}) {
					t.Fatalf("replacement accepted: %+v, %v", got, err)
				}
			})
		}
	}
}

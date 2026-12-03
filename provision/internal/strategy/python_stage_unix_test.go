//go:build !windows

package strategy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

// uv names a staged installation in its minor-version link by the stage's absolute path, which
// the stage's rename into place left dangling on this host (2026-10-22).
func TestPythonStageRemovesOnlyItsOwnMinorLink(t *testing.T) {
	for _, kind := range []string{"absolute", "relative", "foreign", "dangling", "directory", "unstaged"} {
		t.Run(kind, func(t *testing.T) {
			p, pkg, root, installation, alias := stagedPython(t, kind != "unstaged")
			outside := filepath.Join(t.TempDir(), "user Python")
			writeEnvironmentExecutableBytes(t, filepath.Join(outside, "personal.txt"), []byte("user data"))
			inner := p.Run
			p.Run = func(name string, args, env []string) (CommandResult, error) {
				result, err := inner(name, args, env)
				if containsArg(args, "install") {
					switch kind {
					case "relative":
						err = os.Symlink(filepath.Base(installation), alias)
					case "foreign":
						err = os.Symlink(outside, alias)
					case "dangling":
						err = os.Symlink(filepath.Join(outside, "missing"), alias)
					case "directory":
						writeEnvironmentExecutableBytes(t, filepath.Join(alias, "personal.txt"), []byte("user alias data"))
					default:
						err = os.Symlink(installation, alias)
					}
				}
				return result, err
			}
			err := p.installPython(pkg, "linux-x64", nil)
			switch kind {
			case "absolute", "relative":
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(alias); !os.IsNotExist(err) {
					t.Fatalf("minor link survived staged normalization: %v", err)
				}
				if _, err := ownershipSnapshot(root); err != nil {
					t.Fatalf("normalized Python stage cannot be owned: %v", err)
				}
			case "unstaged":
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(alias); err != nil {
					t.Fatalf("an unstaged install's link was removed: %v", err)
				}
			default:
				if err == nil {
					t.Fatal("unexpected minor link was accepted")
				}
				if _, err := os.Lstat(alias); err != nil {
					t.Fatalf("unexpected minor link was removed: %v", err)
				}
			}
			if body, err := os.ReadFile(filepath.Join(outside, "personal.txt")); err != nil || string(body) != "user data" {
				t.Fatalf("outside data changed: %q, %v", body, err)
			}
		})
	}
}

// A root installed before the stage dropped the link keeps it dangling; installing it again is
// what repairs it, while a link that still reaches the installation, as an unstaged install
// leaves one, is fine.
func TestPythonRootWithABrokenMinorLinkIsNotReady(t *testing.T) {
	p, pkg, root, installation, alias := stagedPython(t, false)
	if err := p.installPython(pkg, "linux-x64", nil); err != nil {
		t.Fatal(err)
	}
	for state, ready := range map[string]bool{"absent": true, "reaching": true, "dangling": false} {
		if err := os.RemoveAll(alias); err != nil {
			t.Fatal(err)
		}
		switch state {
		case "reaching":
			if err := os.Symlink(installation, alias); err != nil {
				t.Fatal(err)
			}
		case "dangling":
			if err := os.Symlink(filepath.Join(root+".stage-gone", filepath.Base(installation)), alias); err != nil {
				t.Fatal(err)
			}
		}
		if got := p.pythonReady(pkg, "linux-x64", nil, root); got != ready {
			t.Errorf("a %s link: ready %v", state, got)
		}
	}
}

// stagedPython is a Production whose uv installs the catalog's Python into its root: the root,
// the installation and uv's minor-version link beside it.
func stagedPython(t *testing.T, staging bool) (*Production, catalog.Package, string, string, string) {
	t.Helper()
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	p.stagingManaged = staging
	pkg := cat.Packages["python"]
	root := mustEnvironmentRoot(t, p, pkg, "linux-x64", nil)
	version := packageVersion(pkg, "linux-x64")
	installation := filepath.Join(root, "cpython-"+version+"-linux-x86_64-gnu")
	python := filepath.Join(installation, "bin", "python3.14")
	minor := strings.Join(strings.Split(version, ".")[:2], ".")
	alias := filepath.Join(root, "cpython-"+minor+"-linux-x86_64-gnu")
	uv := mustEnvironmentRoot(t, p, cat.Packages["uv"], "linux-x64", nil)
	writeEnvironmentExecutable(t, filepath.Join(uv, "uv"))
	p.Run = func(_ string, args, _ []string) (CommandResult, error) {
		if containsArg(args, "install") {
			writeEnvironmentExecutableBytes(t, python, []byte("pinned interpreter"))
			return CommandResult{}, nil
		}
		body, err := json.Marshal([]map[string]string{{"version": version, "implementation": "cpython", "path": python}})
		return CommandResult{Stdout: string(body)}, err
	}
	return p, pkg, root, installation, alias
}

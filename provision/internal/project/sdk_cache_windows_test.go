//go:build windows

package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/keroack/infra/provision/internal/win32"
)

// assertWindowsBound proves a published leaf by its own reparse point and its
// resolved physical target.
func assertWindowsBound(t *testing.T, leaf, target string) {
	t.Helper()
	tag, _, err := win32.ReadDirectoryLink(leaf)
	if err != nil {
		t.Fatalf("leaf %s: %v", leaf, err)
	}
	if tag != win32.TagMountPoint && tag != win32.TagSymlink {
		t.Fatalf("leaf %s holds reparse tag %#x", leaf, tag)
	}
	sdkBound(t, leaf, target)
}

func plantWindowsJunction(t *testing.T, alias, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", alias, target).CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J %s %s: %v: %s", alias, target, err, strings.TrimSpace(string(output)))
	}
}

func TestWindowsPreparationBindsAndValidatesEveryLeaf(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	workspace := SDKWorkspace{Dir: fixture.workspace}
	if err := PrepareSDKCaches(workspace, bindings); err != nil {
		t.Fatal(err)
	}
	for _, binding := range bindings {
		assertWindowsBound(t, filepath.Join(fixture.workspace, filepath.FromSlash(binding.Leaf)), binding.Target)
		info, err := os.Lstat(binding.Target)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("target %s is not a real directory (%v)", binding.Target, err)
		}
	}
	if err := PrepareSDKCaches(workspace, bindings); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSDKCaches(workspace, bindings); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsPreparationRefusesForeignAndDanglingJunctions(t *testing.T) {
	for name, plant := range map[string]func(*sdkFixture){
		"a foreign junction": func(f *sdkFixture) {
			elsewhere := filepath.Join(t.TempDir(), "elsewhere")
			os.MkdirAll(elsewhere, 0o755)
			os.WriteFile(filepath.Join(elsewhere, "kept"), []byte("foreign"), 0o644)
			plantWindowsJunction(t, filepath.Join(f.workspace, ".dart_tool", "test"), elsewhere)
		},
		"a dangling junction": func(f *sdkFixture) {
			plantWindowsJunction(t, filepath.Join(f.workspace, ".dart_tool", "test"), filepath.Join(t.TempDir(), "absent"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newSDKFixture(t)
			plant(&fixture)
			bindings, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace}, fixture.runtime, "")
			if err != nil {
				t.Fatal(err)
			}
			workspace := SDKWorkspace{Dir: fixture.workspace}
			conflict := filepath.Join(fixture.workspace, ".dart_tool", "test")
			// Both operations refuse the occupant, naming it, and disturb
			// neither it nor its target.
			if err := PrepareSDKCaches(workspace, bindings); err == nil || !strings.Contains(err.Error(), conflict) {
				t.Fatalf("preparation accepts %s: %v", name, err)
			}
			if err := ValidateSDKCaches(workspace, bindings); err == nil || !strings.Contains(err.Error(), conflict) {
				t.Fatalf("validation accepts %s: %v", name, err)
			}
			if _, statErr := os.Lstat(conflict); statErr != nil {
				t.Fatalf("the occupied junction was disturbed: %v", statErr)
			}
			if _, statErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool", "hooks_runner")); !os.IsNotExist(statErr) {
				t.Error("a refused workspace still gained aliases")
			}
			if _, statErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(statErr) {
				t.Error("a refused preparation created external targets")
			}
		})
	}
}

func TestWindowsFailedPreparationRemovesOnlyItsOwnAliases(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	// A foreign file occupies the build tree's name: the last leaf cannot
	// publish, after the earlier ones did.
	foreign := filepath.Join(fixture.workspace, "build")
	if err := os.WriteFile(foreign, []byte("foreign"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings)
	if err == nil {
		t.Fatal("preparation succeeds where it cannot publish an alias")
	}
	if _, statErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool")); !os.IsNotExist(statErr) {
		t.Error("the workspace keeps aliases a failed preparation published")
	}
	if data, readErr := os.ReadFile(foreign); readErr != nil || string(data) != "foreign" {
		t.Errorf("the foreign occupant was disturbed: %q %v", data, readErr)
	}
	if _, statErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(statErr) {
		t.Error("a failed preparation leaves external targets behind")
	}
}

func TestWindowsConcurrentPreparationPublishesOneAliasSet(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	workspace := SDKWorkspace{Dir: fixture.workspace}
	var group sync.WaitGroup
	failures := make([]error, 8)
	for index := range failures {
		group.Add(1)
		go func() {
			defer group.Done()
			failures[index] = PrepareSDKCaches(workspace, bindings)
		}()
	}
	group.Wait()
	for index, err := range failures {
		if err != nil {
			t.Errorf("preparation %d failed: %v", index, err)
		}
	}
	for _, binding := range bindings {
		assertWindowsBound(t, filepath.Join(fixture.workspace, filepath.FromSlash(binding.Leaf)), binding.Target)
	}
}

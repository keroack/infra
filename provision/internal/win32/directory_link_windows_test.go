//go:build windows

package win32

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func linkTarget(t *testing.T) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "kernel.dill"), []byte("compiled"), 0o644); err != nil {
		t.Fatal(err)
	}
	return target
}

func sameDirectory(t *testing.T, path, target string) {
	t.Helper()
	resolved, err := os.Stat(path)
	if err != nil || !resolved.IsDir() {
		t.Fatalf("%s does not resolve to a directory (%v)", path, err)
	}
	aim, err := os.Stat(target)
	if err != nil || !aim.IsDir() || !os.SameFile(resolved, aim) {
		t.Fatalf("%s does not resolve to its target %s", path, target)
	}
}

// plantPlatformJunction binds a junction with the platform's own linker, the
// occupant a foreign preparer or an older tool leaves behind.
func plantPlatformJunction(t *testing.T, alias, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", alias, target).CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J %s %s: %v: %s", alias, target, err, strings.TrimSpace(string(output)))
	}
}

func TestLinkDirectoryResolvesToItsTarget(t *testing.T) {
	target := linkTarget(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := LinkDirectory(alias, target); err != nil {
		t.Fatal(err)
	}
	tag, _, err := ReadDirectoryLink(alias)
	if err != nil {
		t.Fatal(err)
	}
	if tag != TagMountPoint && tag != TagSymlink {
		t.Fatalf("alias holds reparse tag %#x", tag)
	}
	sameDirectory(t, alias, target)
}

func TestLinkDirectoryRefusesOccupiedAndMissingNames(t *testing.T) {
	target := linkTarget(t)
	parent := t.TempDir()
	occupied := filepath.Join(parent, "occupied")
	if err := os.WriteFile(occupied, []byte("foreign"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := LinkDirectory(occupied, target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("an occupied alias name is not refused as existing: %v", err)
	}
	absent := filepath.Join(t.TempDir(), "absent-target")
	if err := LinkDirectory(filepath.Join(parent, "dangling"), absent); err == nil || !strings.Contains(err.Error(), absent) {
		t.Fatalf("a missing target directory is not named: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(parent, "dangling")); !os.IsNotExist(statErr) {
		t.Error("a refused link still created the alias")
	}
}

func TestJunctionBindsAndRemovesWithoutTouchingItsTarget(t *testing.T) {
	target := linkTarget(t)
	alias := filepath.Join(t.TempDir(), "junction")
	if err := createJunction(alias, target, nativeLinks()); err != nil {
		t.Fatal(err)
	}
	tag, substitute, err := ReadDirectoryLink(alias)
	if err != nil {
		t.Fatal(err)
	}
	want, substituteErr := junctionSubstitute(target)
	if substituteErr != nil {
		t.Fatal(substituteErr)
	}
	if tag != TagMountPoint || substitute != want {
		t.Fatalf("junction holds tag %#x substitute %q, want mount point %q", tag, substitute, want)
	}
	sameDirectory(t, alias, target)
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if data, readErr := os.ReadFile(filepath.Join(target, "kernel.dill")); readErr != nil || string(data) != "compiled" {
		t.Fatalf("removing the junction traversed into its target: %q %v", data, readErr)
	}
}

func TestReadDirectoryLinkReadsPlatformJunctions(t *testing.T) {
	target := linkTarget(t)
	alias := filepath.Join(t.TempDir(), "platform")
	plantPlatformJunction(t, alias, target)
	tag, substitute, err := ReadDirectoryLink(alias)
	if err != nil {
		t.Fatal(err)
	}
	want, substituteErr := junctionSubstitute(target)
	if substituteErr != nil {
		t.Fatal(substituteErr)
	}
	if tag != TagMountPoint || substitute != want {
		t.Fatalf("platform junction reads tag %#x substitute %q, want mount point %q", tag, substitute, want)
	}
}

func TestLinkDirectoryNamesTheAliasItCannotCreate(t *testing.T) {
	target := linkTarget(t)
	parent := t.TempDir()
	user, err := exec.Command("whoami").Output()
	if err != nil {
		t.Skipf("cannot name the account for the denial fixture: %v", err)
	}
	account := strings.TrimSpace(string(user))
	output, err := exec.Command("icacls", parent, "/deny", account+":(WD,AD)").CombinedOutput()
	if err != nil {
		t.Skipf("cannot deny link creation for the fixture: %v: %s", err, strings.TrimSpace(string(output)))
	}
	t.Cleanup(func() {
		_, _ = exec.Command("icacls", parent, "/remove:d", account).CombinedOutput()
	})
	alias := filepath.Join(parent, "alias")
	if err := LinkDirectory(alias, target); err == nil || !strings.Contains(err.Error(), alias) {
		t.Fatalf("a denied alias name is not refused with its path: %v", err)
	}
	if _, statErr := os.Lstat(alias); !os.IsNotExist(statErr) {
		t.Error("a refused link still created the alias")
	}
}

func TestConcurrentLinkDirectoryLeavesOneResolvableLink(t *testing.T) {
	target := linkTarget(t)
	alias := filepath.Join(t.TempDir(), "alias")
	var group sync.WaitGroup
	failures := make([]error, 8)
	for index := range failures {
		group.Add(1)
		go func() {
			defer group.Done()
			failures[index] = LinkDirectory(alias, target)
		}()
	}
	group.Wait()
	for index, err := range failures {
		if err != nil && !errors.Is(err, os.ErrExist) {
			t.Errorf("link %d failed: %v", index, err)
		}
	}
	sameDirectory(t, alias, target)
}

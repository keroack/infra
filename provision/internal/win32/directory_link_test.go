package win32

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeLinks answers the native directory-link surface from canned results and
// records what the policy drove, so the link policy runs off Windows too.
type fakeLinks struct {
	symlinkErr error
	setErr     error
	getData    []byte
	getErr     error
	symlinked  []string
	junctions  map[string][]byte
}

func (f *fakeLinks) symlink(alias, target string) error {
	f.symlinked = append(f.symlinked, alias)
	return f.symlinkErr
}

func (f *fakeLinks) setReparse(path string, data []byte) error {
	if f.junctions == nil {
		f.junctions = map[string][]byte{}
	}
	f.junctions[path] = data
	return f.setErr
}

func (f *fakeLinks) reparsePoint(path string) ([]byte, error) {
	return f.getData, f.getErr
}

func TestLinkDirectoryKeepsTheSymbolicLinkItCanCreate(t *testing.T) {
	t.Parallel()
	links := &fakeLinks{}
	if err := linkDirectory(filepath.Join(t.TempDir(), "alias"), `C:\gen\cache`, links); err != nil {
		t.Fatal(err)
	}
	if len(links.symlinked) != 1 || len(links.junctions) != 0 {
		t.Fatalf("the symbolic link alone was not used: symlinked %v junctions %v", links.symlinked, links.junctions)
	}
}

func TestLinkDirectoryReturnsAnOccupiedAliasNameAsItIs(t *testing.T) {
	t.Parallel()
	occupied := fmt.Errorf("occupied: %w", os.ErrExist)
	links := &fakeLinks{symlinkErr: occupied}
	alias := filepath.Join(t.TempDir(), "alias")
	err := linkDirectory(alias, `C:\gen\cache`, links)
	if err != occupied || !errors.Is(err, os.ErrExist) {
		t.Fatalf("an occupied alias name is not returned as it is: %v", err)
	}
	if len(links.junctions) != 0 {
		t.Error("the junction was attempted for an occupied name")
	}
	if _, statErr := os.Lstat(alias); !os.IsNotExist(statErr) {
		t.Error("an occupied alias name gained a junction directory")
	}
}

func TestLinkDirectoryFallsBackToTheLocalJunction(t *testing.T) {
	t.Parallel()
	links := &fakeLinks{symlinkErr: fmt.Errorf("no privilege: %w", os.ErrPermission)}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := linkDirectory(alias, `C:\gen\cache`, links); err != nil {
		t.Fatal(err)
	}
	data, junctioned := links.junctions[alias]
	if !junctioned {
		t.Fatal("the junction fallback was not attempted at the alias")
	}
	want, err := encodeJunction(`C:\gen\cache`)
	if err != nil || string(data) != string(want) {
		t.Fatalf("the junction binds %x, want %x (%v)", data, want, err)
	}
	if info, statErr := os.Lstat(alias); statErr != nil || !info.IsDir() {
		t.Fatalf("the junction's empty directory was not created: %v", statErr)
	}
}

func TestALinkTheJunctionCannotBackKeepsTheSymlinkRefusal(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("no privilege: %w", os.ErrPermission)
	links := &fakeLinks{symlinkErr: denied}
	err := linkDirectory(filepath.Join(t.TempDir(), "alias"), `\\srv\share\cache`, links)
	if err != denied {
		t.Fatalf("the symbolic link's refusal did not stand by itself: %v", err)
	}
	if len(links.junctions) != 0 {
		t.Error("a remote target received a junction fallback")
	}
}

func TestAFailedJunctionLeavesNoAliasAndReportsBothCauses(t *testing.T) {
	t.Parallel()
	links := &fakeLinks{symlinkErr: fmt.Errorf("no privilege: %w", os.ErrPermission), setErr: errors.New("volume refuses")}
	alias := filepath.Join(t.TempDir(), "alias")
	err := linkDirectory(alias, `C:\gen\cache`, links)
	if err == nil || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "volume refuses") {
		t.Fatalf("a failed junction hid its causes: %v", err)
	}
	if !strings.Contains(err.Error(), alias) {
		t.Fatalf("a failed junction does not name its alias: %v", err)
	}
	if _, statErr := os.Lstat(alias); !os.IsNotExist(statErr) {
		t.Error("a failed junction left its empty directory behind")
	}
}

func TestCreateJunctionRefusesAnUnsupportedTargetBeforeCreating(t *testing.T) {
	t.Parallel()
	links := &fakeLinks{}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := createJunction(alias, `\\srv\share\cache`, links); err == nil {
		t.Fatal("an unsupported target is junctioned")
	}
	if _, statErr := os.Lstat(alias); !os.IsNotExist(statErr) {
		t.Error("a refused junction created its directory")
	}
	if len(links.junctions) != 0 {
		t.Error("a refused junction wrote its reparse point")
	}
}

func TestCreateJunctionRefusesAnOccupiedAliasName(t *testing.T) {
	t.Parallel()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.WriteFile(alias, []byte("foreign"), 0o644); err != nil {
		t.Fatal(err)
	}
	links := &fakeLinks{}
	if err := createJunction(alias, `C:\gen\cache`, links); !errors.Is(err, os.ErrExist) {
		t.Fatalf("an occupied alias name is not refused as existing: %v", err)
	}
	if len(links.junctions) != 0 {
		t.Error("the reparse point was written for an occupied name")
	}
}

func TestReadDirectoryLinkDecodesWhatThePlatformReturnsAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	buffer, err := encodeJunction(`C:\gen\cache`)
	if err != nil {
		t.Fatal(err)
	}
	tag, substitute, err := readDirectoryLink(`C:\ws\alias`, &fakeLinks{getData: buffer})
	if err != nil || tag != TagMountPoint || substitute != `\??\C:\gen\cache` {
		t.Fatalf("read returned tag %#x target %q (%v)", tag, substitute, err)
	}
	if _, _, err := readDirectoryLink(`C:\ws\alias`, &fakeLinks{getData: buffer[:12]}); err == nil ||
		!strings.Contains(err.Error(), `C:\ws\alias`) {
		t.Fatalf("an undecodable link is not refused by name: %v", err)
	}
	if _, _, err := readDirectoryLink(`C:\ws\alias`, &fakeLinks{getErr: errors.New("unreadable")}); err == nil {
		t.Fatal("an unreadable link is accepted")
	}
}

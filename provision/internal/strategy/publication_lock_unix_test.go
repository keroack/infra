//go:build unix

package strategy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/engine"
	"golang.org/x/sys/unix"
)

// Intercept one writable open in a non-parallel test.
func onLockOpen(t *testing.T, before func(string), after func(*os.File)) {
	open := openLockFile
	t.Cleanup(func() { openLockFile = open })
	openLockFile = func(root *os.Root, name string) (*os.File, error) {
		openLockFile = open
		if before != nil {
			before(filepath.Join(root.Name(), name))
		}
		file, err := open(root, name)
		if err == nil && after != nil {
			after(file)
		}
		return file, err
	}
}

func copyUpLock(t *testing.T, path string) {
	// Keep the lower inode alive so the new file cannot reuse it.
	if err := os.Rename(path, path+".lower"); err != nil {
		t.Fatal(err)
	}
	writeDirectTest(t, path, "")
}

func TestRootLockIdentityAfterCopyUp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".sdk.keroack-root.lock")
	writeDirectTest(t, path, "")
	onLockOpen(t, func(path string) { copyUpLock(t, path) }, nil)
	key, err := rootLockIdentity(filepath.Join(dir, "sdk"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || key != physicalLockIdentity(info) {
		t.Fatalf("root order uses the wrong inode: %v", err)
	}
	if _, err := os.Stat(path + ".lower"); err != nil {
		t.Fatalf("root identity was read before writable open: %v", err)
	}
}

func TestLockCopyUp(t *testing.T) {
	dir := t.TempDir()
	const purpose = "package-installation"
	path := filepath.Join(dir, purpose+".lock")
	writeDirectTest(t, path, "")
	lower, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	var opened *os.File
	onLockOpen(t, func(path string) { copyUpLock(t, path) }, func(f *os.File) { opened = f })
	release, err := takeLock(dir, purpose)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	actual, err := opened.Stat()
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.Lstat(path)
	if err != nil || os.SameFile(lower, actual) || !os.SameFile(actual, current) {
		t.Fatalf("lock does not hold the copied-up file: %v", err)
	}
	// Race a second name onto the held inode between Lstat and open.
	writeDirectTest(t, filepath.Join(dir, "environment-publication.lock"), "")
	onLockOpen(t, func(alias string) {
		mustRemove(t, alias)
		if err := os.Link(path, alias); err != nil {
			t.Fatal(err)
		}
	}, nil)
	for _, name := range []string{"environment-publication", purpose} {
		if end, err := takeLock(dir, name); !errors.Is(err, errLockHeld) {
			if end != nil {
				end()
			}
			t.Fatalf("local contender %s after copy-up: %v", name, err)
		}
	}
	checkPublisher(t, "", dir, "blocked")
}

func TestLockRefusesSymlinkParent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(".", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if end, err := takeLock(dir, "alias/test"); err == nil {
		end()
		t.Fatal("followed a symlink to create a lock")
	}
}

func TestLockRefusesRacedSpecialFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(string) error
	}{
		{"symlink", func(path string) error { return os.Symlink("target", path) }},
		{"fifo", func(path string) error { return unix.Mkfifo(path, 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeDirectTest(t, filepath.Join(dir, "test.lock"), "")
			writeDirectTest(t, filepath.Join(dir, "target"), "")
			onLockOpen(t, func(path string) {
				mustRemove(t, path)
				if err := tc.create(path); err != nil {
					t.Fatal(err)
				}
			}, func(file *os.File) {
				if info, err := file.Stat(); err != nil || info.Mode().IsRegular() {
					t.Fatalf("opened a symlink target: %v", err)
				}
			})
			if end, err := takeLock(dir, "test"); err == nil {
				end()
				t.Fatal("acquired a non-regular lock")
			}
		})
	}
}

func TestLockRetriesChangedPath(t *testing.T) {
	for _, name := range []string{"unlink", "replacement"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.lock")
			writeDirectTest(t, path, "")
			var stale *os.File
			onLockOpen(t, nil, func(file *os.File) {
				stale = file
				mustRemove(t, path)
				if name == "replacement" {
					writeDirectTest(t, path, "")
				}
			})
			end, err := waitLock(dir, "test", dir)
			if err != nil {
				t.Fatal(err)
			}
			defer end()
			if _, err := stale.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("kept a stale descriptor: %v", err)
			}
			if release, err := takeLock(dir, "test"); !errors.Is(err, errLockHeld) {
				if release != nil {
					release()
				}
				t.Fatalf("replacement is not locked: %v", err)
			}
		})
	}
}

func TestPublicationLockExcludesProcessesWithDifferentStateRoots(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	first := Layout{PlatformOS: "linux", Home: home, State: filepath.Join(home, "state one")}
	secondState := filepath.Join(home, "state two")
	unlock, err := acquirePublicationLock(first)
	if err != nil {
		t.Fatal(err)
	}
	held := true
	defer func() {
		if held {
			_ = unlock()
		}
	}()
	if release, err := acquirePublicationLock(Layout{PlatformOS: "linux", Home: home, State: secondState}); err == nil {
		_ = release()
		t.Fatal("same-process publisher bypassed the lock")
	}
	checkPublisher(t, home, secondState, "blocked")
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	held = false
	checkPublisher(t, home, secondState, "acquired")
}

func checkPublisher(t *testing.T, home, secondState, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestPublicationLockProcess$", "--", home, secondState)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), want) {
		t.Fatalf("contender wanted %s: %v %s", want, err, output)
	}
}

func TestPublicationLockProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "--" {
		return
	}
	unlock, err := acquirePublicationLock(Layout{
		PlatformOS: "linux", Home: os.Args[len(os.Args)-2], State: os.Args[len(os.Args)-1],
	})
	if err != nil {
		if err.Error() != "environment publication is already running" {
			t.Fatal(err)
		}
		t.Log("blocked")
		return
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	t.Log("acquired")
}

func TestInstallationsIntoOneStateRootWaitForEachOther(t *testing.T) {
	t.Parallel()
	// act's lane containers of one catalog share its mounted state root, each with a home of its
	// own: three lanes' first installs of one toolchain ran at once and broke each other.
	state := t.TempDir()
	first := &Production{Layout: Layout{PlatformOS: "linux", Home: t.TempDir(), State: state}}
	release, err := first.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	second := &Production{Layout: Layout{PlatformOS: "linux", Home: t.TempDir(), State: state}}
	began := make(chan error, 1)
	go func() {
		end, err := second.BeginInstall(engine.Request{})
		if err == nil {
			err = end()
		}
		began <- err
	}()
	select {
	case err := <-began:
		t.Fatalf("a second installation into the state root began beside the first: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-began:
		if err != nil {
			t.Fatalf("the second installation, once the first ended: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second installation never began")
	}
}

func TestAnInstallationInAnotherProcessWaitsItsTurnOrGivesUp(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	release, err := (&Production{Layout: Layout{PlatformOS: "linux", Home: t.TempDir(), State: state}}).BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	held := true
	defer func() {
		if held {
			_ = release()
		}
	}()
	run := func(want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestInstallationLockProcess$", "--", t.TempDir(), state)
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(output), want) {
			t.Fatalf("contender wanted %s: %v %s", want, err, output)
		}
	}
	// Its wait, short here, runs out while the first installation holds the state root.
	run("gave up: another installation into " + state)
	if err := release(); err != nil {
		t.Fatal(err)
	}
	held = false
	run("began")
}

func TestInstallationLockProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "--" {
		return
	}
	installationWait = 300 * time.Millisecond
	end, err := (&Production{Layout: Layout{
		PlatformOS: "linux", Home: os.Args[len(os.Args)-2], State: os.Args[len(os.Args)-1],
	}}).BeginInstall(engine.Request{})
	if err != nil {
		t.Log("gave up: " + err.Error())
		return
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	t.Log("began")
}

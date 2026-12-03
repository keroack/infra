//go:build unix

package strategy

import (
	"context"
	"github.com/keroack/infra/provision/internal/engine"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
	run := func(want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestPublicationLockProcess$", "--", home, secondState)
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(output), want) {
			t.Fatalf("contender wanted %s: %v %s", want, err, output)
		}
	}
	run("blocked")
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	held = false
	run("acquired")
}

func TestPublicationLockProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "--" {
		return
	}
	unlock, err := acquirePublicationLock(Layout{
		PlatformOS: "linux", Home: os.Args[len(os.Args)-2], State: os.Args[len(os.Args)-1],
	})
	if err != nil {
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

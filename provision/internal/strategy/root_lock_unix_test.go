//go:build unix

package strategy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestRequireReadyRootChangesWhileWaitingForGuard(t *testing.T) {
	for _, state := range []string{"missing", "foreign"} {
		t.Run(state, func(t *testing.T) {
			p, pkg, _, root := descriptorFixture(t, "sccache", false)
			if probe := p.Probe(pkg, descriptorPlatform(), nil); probe.State != engine.ProbeReady {
				t.Fatalf("ready fixture: %+v", probe)
			}
			end, err := p.BeginInstall(engine.Request{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.ResolveRoots([]catalog.Package{pkg}, descriptorPlatform(), nil); err != nil {
				t.Fatal(err)
			}
			if err := end(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRequireReadyRootGuardProcess$", "--", root)
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			output, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var childErrors bytes.Buffer
			cmd.Stderr = &childErrors
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = input.Close(); _ = cmd.Wait() }()
			if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "locked\n" {
				t.Fatalf("root guard holder: %q %v", line, err)
			}
			var downloads atomic.Int64
			p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
				downloads.Add(1)
				return nil, errors.New("must not fetch SDK")
			})}
			p.LookPath = func(name string) (string, error) { return filepath.Join("/usr/bin", name), nil }
			var stderr bytes.Buffer
			e := engine.Engine{Catalog: p.Catalog, Platform: descriptorPlatform(), Runtime: p, Stderr: &stderr}
			type result struct {
				summary engine.Summary
				err     error
			}
			done := make(chan result, 1)
			go func() {
				summary, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "sccache", RequireReady: true})
				done <- result{summary, err}
			}()
			select {
			case got := <-done:
				t.Fatalf("publication escaped held native root guard: %+v %v", got.summary, got.err)
			case <-time.After(100 * time.Millisecond):
			}
			if err := os.Rename(root, root+".preserved"); err != nil {
				t.Fatal(err)
			}
			if state == "foreign" {
				if err := os.Mkdir(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "foreign"), []byte("preserve foreign root\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := directTree(t, p.Layout.Home)
			if err := input.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.err != nil || got.summary.Failures != 1 || len(got.summary.Installed) != 0 || len(got.summary.Published) != 0 || downloads.Load() != 0 || !strings.Contains(stderr.String(), "require-ready") {
					t.Errorf("changed SDK was not refused without effects: summary=%+v error=%v downloads=%d stderr=%s", got.summary, got.err, downloads.Load(), &stderr)
				}
			case <-ctx.Done():
				t.Fatal("ready-only request did not finish after SDK guard released")
			}
			if !reflect.DeepEqual(before, directTree(t, p.Layout.Home)) {
				t.Error("refused changed root altered SDK, profile, frontend or cache bytes")
			}
		})
	}
}

func TestRequireReadyRootGuardProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	end, err := acquireRootLocks([]string{os.Args[len(os.Args)-1]})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stdout, "locked")
	_, _ = os.Stdin.Read(make([]byte, 1))
	if err := end(); err != nil {
		t.Fatal(err)
	}
}

func TestRootLocksFollowFilesystemCaseIdentity(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "roots")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "ROOTS")
	other, err := os.Stat(alias)
	if os.IsNotExist(err) || err == nil && !os.SameFile(info, other) {
		t.Skip("temporary filesystem is case-sensitive")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "Missing/Parents"} {
		t.Run(suffix, func(t *testing.T) {
			assertPhysicalRootLockAliases(t, [][]string{
				{filepath.Join(parent, suffix, "B"), filepath.Join(parent, suffix, "a")},
				{filepath.Join(alias, strings.ToLower(suffix), "b"), filepath.Join(alias, strings.ToLower(suffix), "A")},
			})
		})
	}
}

func TestRootLocksUsePhysicalLockFileIdentity(t *testing.T) {
	dir := t.TempDir()
	for original, alias := range map[string]string{"B": "b", "a": "A"} {
		path := filepath.Join(dir, "."+original+".keroack-root.lock")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// Hard links reproduce shared lock inodes even on a case-sensitive filesystem.
		aliasPath := filepath.Join(dir, "."+alias+".keroack-root.lock")
		if err := os.Link(path, aliasPath); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
		left, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		right, err := os.Stat(aliasPath)
		if err != nil || !os.SameFile(left, right) {
			t.Fatalf("lock aliases do not share an inode: %v", err)
		}
	}
	assertPhysicalRootLockAliases(t, [][]string{
		{filepath.Join(dir, "B"), filepath.Join(dir, "a")},
		{filepath.Join(dir, "b"), filepath.Join(dir, "A")},
	})
}

func assertPhysicalRootLockAliases(t *testing.T, roots [][]string) {
	t.Helper()
	wait := installationWait
	installationWait = 100 * time.Millisecond
	t.Cleanup(func() { installationWait = wait })
	var orders [][]string
	for _, paths := range [][]string{roots[0], roots[1], append(slices.Clone(roots[0]), roots[1]...)} {
		var order []string
		release, err := acquireLocksInOrder(paths, func(path string) (func() error, error) {
			order = append(order, strings.ToLower(filepath.Base(path)))
			return func() error { return nil }, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		orders = append(orders, order)
	}
	if !slices.Equal(orders[0], orders[1]) || !slices.Equal(orders[0], orders[2]) {
		t.Errorf("physical root aliases changed order or were locked twice: %v", orders)
	}
	locks := &rootLocks{held: map[string]bool{}}
	defer locks.release()
	for _, paths := range roots {
		if err := locks.lock(map[string]string{"first": paths[0], "second": paths[1]}); err != nil {
			t.Fatalf("session waited for its own root alias: %v", err)
		}
	}
	// Re-reading identities while locked must not open/close the held fcntl inode.
	release, err := acquireLocksInOrder(roots[1], func(string) (func() error, error) {
		return func() error { return nil }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if release, err := acquireRootLocks(roots[1]); err == nil {
		release()
		t.Error("another session acquired physical root aliases already held by the first")
	} else if !strings.Contains(err.Error(), "another installation into") {
		t.Fatal(err)
	}
	parent := filepath.Dir(roots[0][0])
	if err := os.Link(filepath.Join(parent, "."+filepath.Base(roots[0][0])+".keroack-root.lock"), filepath.Join(parent, "environment-publication.lock")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestPublicationLockProcess$", "--", "", parent)
	if output, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(output), "blocked") {
		t.Fatalf("identity lookup or alias contention released the kernel lock: %v %s", err, output)
	}
	for _, paths := range roots {
		for _, path := range paths {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("root locking entered the payload: %s: %v", path, err)
			}
		}
	}
}

func TestRootLocksOrderPhysicalRootsAcrossAliases(t *testing.T) {
	wait := installationWait
	installationWait = 100 * time.Millisecond
	t.Cleanup(func() { installationWait = wait })
	dir := t.TempDir()
	a := filepath.Join(dir, "a", "sdk", "a")
	b := filepath.Join(dir, "b", "sdk", "b")
	for _, path := range []string{a, b} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for alias, target := range map[string]string{"z": "a", "c": "b"} {
		if err := os.Symlink(filepath.Join(dir, target), filepath.Join(dir, alias)); err != nil {
			t.Fatal(err)
		}
	}
	attempts := make(chan string, 2)
	first := make(chan string, 2)
	resume := make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	done := make(chan error, 2)
	awaitRoot := func(events <-chan string) string {
		t.Helper()
		select {
		case root := <-events:
			return root
		case <-time.After(5 * time.Second):
			t.Fatal("root locking did not reach the acquisition barrier")
			return ""
		}
	}
	for _, paths := range [][]string{{a, b}, {filepath.Join(dir, "z", "sdk", "a"), filepath.Join(dir, "c", "sdk", "b")}} {
		go func() {
			count := 0
			release, err := acquireLocksInOrder(paths, func(root string) (func() error, error) {
				if count == 0 {
					attempts <- filepath.Base(root)
				}
				unlock, err := waitLock(filepath.Dir(root), "."+filepath.Base(root)+".keroack-root", root)
				if err == nil && count == 0 {
					count++
					first <- root
					<-resume
				}
				return unlock, err
			})
			if release != nil {
				err = errors.Join(err, release())
			}
			done <- err
		}()
	}
	left, right := awaitRoot(attempts), awaitRoot(attempts)
	awaitRoot(first)
	if left != right {
		// Opposite first roots reproduce the wait cycle before either can take its second lock.
		awaitRoot(first)
		t.Errorf("aliases reversed physical lock order: %s and %s", left, right)
	}
	close(resume)
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("installations sharing roots could not serialize: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("installations sharing roots did not finish")
		}
	}
}

func TestRootLocksDeduplicatePhysicalAliases(t *testing.T) {
	wait := installationWait
	installationWait = 100 * time.Millisecond
	t.Cleanup(func() { installationWait = wait })
	for _, suffix := range []string{"sdk/jq", "missing/parents/jq"} {
		t.Run(suffix, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "real", "sdk"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "alias")); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(dir, "real", suffix)
			alias := filepath.Join(dir, "alias", suffix)
			release, err := acquireRootLocks([]string{alias, root, alias})
			if err != nil {
				t.Errorf("one acquisition waits for its own aliased root: %v", err)
			} else if err := release(); err != nil {
				t.Fatal(err)
			}
			locks := &rootLocks{held: map[string]bool{}}
			defer locks.release()
			if err := locks.lock(map[string]string{"jq": root}); err != nil {
				t.Fatal(err)
			}
			if err := locks.lock(map[string]string{"jq": alias}); err != nil {
				t.Errorf("session waits for its own physical root through an alias: %v", err)
			}
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatalf("locking created or entered the payload root: %v", err)
			}
		})
	}
}

func TestInstallationsFromSeparateStatesSerializeOnOnePhysicalRoot(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	wait := installationWait
	installationWait = 300 * time.Millisecond
	t.Cleanup(func() { installationWait = wait })
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared")
	alias := filepath.Join(dir, "alias")
	if err := os.MkdirAll(filepath.Join(shared, "sdk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, alias); err != nil {
		t.Fatal(err)
	}
	jq := []catalog.Package{cat.Packages["jq"]}
	first := newTestProduction(cat, testLayout(t))
	endFirst, err := first.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.ResolveRoots(jq, hostPlatform(), map[string]string{"jq": filepath.Join(shared, "sdk", "jq")}); err != nil {
		t.Fatal(err)
	}
	second := newTestProduction(cat, testLayout(t))
	endSecond, err := second.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	defer endSecond()
	aliased := filepath.Join(alias, "sdk", "jq")
	if _, err := second.ResolveRoots(jq, hostPlatform(), map[string]string{"jq": aliased}); err == nil || !strings.Contains(err.Error(), "another installation into "+aliased) {
		t.Fatalf("another state's installation into the same physical root: %v", err)
	}
	if _, err := second.ResolveRoots(jq, hostPlatform(), map[string]string{"jq": filepath.Join(dir, "unrelated", "jq")}); err != nil {
		t.Fatalf("an unrelated root waited for another state's installation: %v", err)
	}
	if err := endFirst(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ResolveRoots(jq, hostPlatform(), map[string]string{"jq": aliased}); err != nil {
		t.Fatalf("the root once the first installation ended: %v", err)
	}
}

func TestRecoveryWaitsForAnotherStatesInstallationIntoItsRoot(t *testing.T) {
	p, _, _, root := replacementFixture(t)
	setReplacementArtifact(t, p, "new payload", "2.0.0")
	jq := p.Catalog.Packages["jq"]
	if result := p.Install(jq, hostPlatform(), nil, map[string]string{"jq": root}); !result.Installed {
		t.Fatalf("install: %#v", result)
	}
	other := newTestProduction(p.Catalog, testLayout(t))
	endOther, err := other.BeginInstall(engine.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.ResolveRoots([]catalog.Package{jq}, hostPlatform(), map[string]string{"jq": root}); err != nil {
		t.Fatal(err)
	}
	resumed := newTestProduction(p.Catalog, p.Layout)
	began := make(chan error, 1)
	go func() {
		end, err := resumed.BeginInstall(engine.Request{})
		if err == nil {
			err = end()
		}
		began <- err
	}()
	select {
	case err := <-began:
		t.Fatalf("recovery replaced a root another state was installing into: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	journal := p.replacementPath("jq", hostPlatform())
	if _, err := os.Lstat(journal); err != nil {
		t.Fatalf("the waiting recovery lost its journal: %v", err)
	}
	if err := endOther(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-began:
		if err != nil {
			t.Fatalf("recovery once the other installation ended: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("recovery never began")
	}
	if _, err := os.Lstat(journal); !os.IsNotExist(err) {
		t.Fatalf("recovery retained its journal: %v", err)
	}
}

// A container's toolchains go only while no installation into them runs: retirement takes the
// installation lock of the layout the container installs through.
func TestRetireContainerToolchainWaitsForItsInstallation(t *testing.T) {
	wait := installationWait
	installationWait = 100 * time.Millisecond
	t.Cleanup(func() { installationWait = wait })
	root := filepath.Join(t.TempDir(), "runner", strings.Repeat("a", 16))
	payload := filepath.Join(root, "data-versioned", "keroack", "packages", "jq", "0.0.1", "jq")
	if err := os.MkdirAll(filepath.Dir(payload), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(payload, []byte("installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	release, err := acquireInstallationLock(Layout{PlatformOS: "linux", State: filepath.Join(root, "state", "keroack", "infra")})
	if err != nil {
		t.Fatal(err)
	}
	if err := RetireContainerToolchain(root); err == nil {
		t.Error("retirement ran beside an installation")
	}
	if _, err := os.Stat(payload); err != nil {
		t.Fatalf("an installation's payload went: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := RetireContainerToolchain(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("the container's toolchains stayed: %v", err)
	}
}

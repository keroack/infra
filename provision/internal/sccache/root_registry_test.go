//go:build linux || darwin || windows

package sccache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func registryFixture(t *testing.T) (Context, Layout) {
	t.Helper()
	// Keep Unix socket planning below the native pathname bound.
	dir, err := os.MkdirTemp("", "roots-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	c := cacheContext()
	c.PhysicalCache = filepath.Join(dir, "cache")
	c.CollectionTargets = nil
	c.Roots = []string{filepath.Join(dir, "repo")}
	if err := os.Mkdir(c.Roots[0], 0700); err != nil {
		t.Fatal(err)
	}
	l, err := c.Plan()
	if err != nil {
		t.Fatal(err)
	}
	if err := prepare(l); err != nil {
		t.Fatal(err)
	}
	return c, l
}

func registryContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// Discover the typed policy through the operation signature so the base fails on
// a capability assertion rather than referring to symbols it does not yet have.
func registryCall(t *testing.T, c Context, operation string, ctx context.Context, projected bool, projection []string) ([]string, error) {
	t.Helper()
	method := reflect.ValueOf(c).MethodByName(operation)
	if !method.IsValid() {
		t.Fatalf("Context lacks protected %s", operation)
	}
	policy := reflect.New(method.Type().In(1)).Elem()
	if projected {
		policy.SetUint(1)
	}
	result := method.Call([]reflect.Value{reflect.ValueOf(ctx), policy, reflect.ValueOf(projection)})
	roots := result[0].Interface().([]string)
	var err error
	if !result[1].IsNil() {
		err = result[1].Interface().(error)
	}
	return roots, err
}

func registryBytes(t *testing.T, l Layout) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(l.VersionState, "roots.json"))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// Cargo runs the compiler wrapper for each registry dependency from that crate's own source
// directory. Hundreds of dependencies, in a checkout's own Cargo home or in one outside any
// checkout, leave the checkout as the only root, and the bounded roots record refuses none.
func TestHeavyDependencySourceDirectoriesLeaveTheirCheckoutAsTheOnlyRoot(t *testing.T) {
	c, l := registryFixture(t)
	checkout := c.Roots[0]
	if output, err := exec.Command("git", "-c", "init.templateDir=", "init", "-q", checkout).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	for _, home := range []string{filepath.Join(checkout, ".cache", "cargo"), filepath.Join(filepath.Dir(checkout), "cargo")} {
		for index := range 400 {
			crate := filepath.Join(home, "registry", "src", "index.crates.io-1949cf8c6b5b557f", fmt.Sprintf("crate-%04d-%s-1.0.%d", index, strings.Repeat("x", 12), index))
			if err := os.MkdirAll(crate, 0o700); err != nil {
				t.Fatal(err)
			}
			c.Roots = CheckoutRoots(crate, nil)
			if _, err := c.RegisterRoots(registryContext(t), NativeRootView, nil); err != nil {
				t.Fatalf("registering from dependency %s refuses: %v", crate, err)
			}
		}
	}
	var roots []string
	if err := json.Unmarshal(registryBytes(t, l), &roots); err != nil || !slices.Equal(roots, []string{checkout}) {
		t.Fatalf("the roots record holds %d roots, want only %s: %v", len(roots), checkout, err)
	}
}

// A root is the nearest Git working tree that Git itself names, holding the directory: a
// checkout nested in another, such as a linked worktree beneath .agents/worktrees, registers
// itself; a planted .git file, a .git directory Git does not recognize, a directory in no working
// tree, one outside the working tree core.worktree names and a checkout within an excluded cache
// folder register none; a name ending in a space keeps it. Each lookup ends.
func TestHeavyCheckoutRootsAreGitsNearestWorkingTrees(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if output, err := exec.Command("git", append([]string{"-c", "init.templateDir=", "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	project, cache := filepath.Join(dir, "project"), filepath.Join(dir, "cache", "cargo")
	vendored := filepath.Join(project, ".cache", "cargo", "git", "checkouts", "dependency-1a2b", "0f1e2d3")
	cached := filepath.Join(cache, "git", "checkouts", "dependency-1a2b", "0f1e2d3")
	planted, broken, nowhere := filepath.Join(dir, "planted"), filepath.Join(dir, "broken"), filepath.Join(dir, "nowhere")
	worktree := filepath.Join(project, ".agents", "worktrees", "purpose")
	outer := filepath.Join(dir, "outer")
	tree, beside := filepath.Join(outer, "tree"), filepath.Join(outer, "beside")
	for _, path := range []string{filepath.Join(project, "src"), vendored, cached, planted, filepath.Join(broken, ".git"), nowhere, filepath.Join(tree, "src"), beside} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", project)
	git("-C", project, "commit", "-q", "--allow-empty", "-m", "first")
	git("-C", project, "worktree", "add", "-q", "--detach", worktree)
	git("init", "-q", vendored)
	git("init", "-q", cached)
	git("init", "-q", outer)
	git("-C", outer, "config", "core.worktree", tree)
	if err := os.WriteFile(filepath.Join(planted, ".git"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		from string
		want []string
	}{
		{filepath.Join(project, "src"), []string{project}},
		{vendored, []string{vendored}},
		{worktree, []string{worktree}},
		{filepath.Join(tree, "src"), []string{tree}},
		{beside, nil},
		{cached, nil},
		{planted, nil},
		{broken, nil},
		{nowhere, nil},
	}
	// Windows drops a trailing space from a file name.
	if runtime.GOOS != "windows" {
		spaced := filepath.Join(dir, "spaced ")
		if err := os.MkdirAll(filepath.Join(spaced, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		git("init", "-q", spaced)
		tests = append(tests, struct {
			from string
			want []string
		}{filepath.Join(spaced, "src"), []string{spaced}})
	}
	for _, test := range tests {
		found := make(chan []string, 1)
		go func() { found <- CheckoutRoots(test.from, []string{cache}) }()
		select {
		case got := <-found:
			if !slices.Equal(got, test.want) {
				t.Errorf("from %s the roots are %v, want %v", test.from, got, test.want)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("from %s the lookup did not end", test.from)
		}
	}
}

func TestHeavyRootRegistryRejectsUnadmittedAuthority(t *testing.T) {
	for _, field := range []string{"Coordination", "VersionState", "Payload"} {
		t.Run(field, func(t *testing.T) {
			c, l := registryFixture(t)
			foreign := l
			reflect.ValueOf(&foreign).Elem().FieldByName(field).SetString(t.TempDir())
			if _, err := registerRoots(registryContext(t), c, foreign); err == nil {
				t.Fatal("registration accepted an authority outside Context.Plan")
			}
		})
	}
	c, l := registryFixture(t)
	c.Version = "../invalid"
	if _, err := registerRoots(registryContext(t), c, l); err == nil {
		t.Fatal("bridge bypassed Context.Plan admission")
	}
}

func TestHeavyRootRegistrySnapshotIsReadOnly(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	before, err := os.ReadDir(l.VersionState)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registryCall(t, c, "SnapshotRoots", ctx, false, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing snapshot: %v", err)
	}
	after, err := os.ReadDir(l.VersionState)
	if err != nil || len(before) != len(after) {
		t.Fatalf("snapshot created authority: %v, %v", after, err)
	}
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatal(err)
	}
	body := registryBytes(t, l)
	lockInfo, err := os.Lstat(filepath.Join(l.VersionState, "roots.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c.Roots[0]); err != nil {
		t.Fatal(err)
	}
	roots, err := registryCall(t, c, "SnapshotRoots", ctx, false, nil)
	if err != nil || !slices.Equal(roots, c.Roots) {
		t.Fatalf("snapshot pruned roots: %v, %v", roots, err)
	}
	if string(body) != string(registryBytes(t, l)) {
		t.Fatal("snapshot rewrote record")
	}
	current, err := os.Lstat(filepath.Join(l.VersionState, "roots.lock"))
	if err != nil || !os.SameFile(lockInfo, current) {
		t.Fatalf("snapshot replaced lock: %v", err)
	}
	missing := c
	missing.PhysicalCache = filepath.Join(filepath.Dir(c.PhysicalCache), "missing")
	ml, err := missing.Plan()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registryCall(t, missing, "SnapshotRoots", ctx, false, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing authority: %v", err)
	}
	if _, err := os.Lstat(ml.Coordination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot prepared missing authority: %v", err)
	}
}

func TestHeavyRootRegistryProjectedAbsencePreservesQueuedRoots(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	old := c.Roots[0]
	queued := filepath.Join(filepath.Dir(old), "queued")
	if err := os.Mkdir(queued, 0700); err != nil {
		t.Fatal(err)
	}
	c.Roots = []string{queued, old, queued}
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatal(err)
	}
	before := registryBytes(t, l)
	// An absent mount is not evidence of host deletion.
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	c.Roots = []string{queued}
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		if _, err := registryCall(t, c, operation, ctx, true, []string{queued}); err == nil || !strings.Contains(err.Error(), "projection required") || !strings.Contains(err.Error(), old) {
			t.Fatalf("%s lost unprojected prerequisite: %v", operation, err)
		}
		if string(before) != string(registryBytes(t, l)) {
			t.Fatal("unprojected root mutated authority")
		}
	}
	// With both projections admitted, absence is evidence and registration prunes.
	roots, err := registryCall(t, c, "RegisterRoots", ctx, true, []string{old, queued})
	if err != nil || !slices.Equal(roots, []string{queued}) {
		t.Fatalf("projected absent root: %v, %v", roots, err)
	}
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	c.Roots = []string{old}
	roots, err = registerRoots(ctx, c, l)
	want := []string{old, queued}
	slices.Sort(want)
	if err != nil || !slices.Equal(roots, want) {
		t.Fatalf("queued registration lost: %v, %v", roots, err)
	}
	if err := os.Remove(queued); err != nil {
		t.Fatal(err)
	}
	roots, err = registerRoots(ctx, c, l)
	if err != nil || !slices.Equal(roots, c.Roots) {
		t.Fatalf("native pruning changed: %v, %v", roots, err)
	}
	before = registryBytes(t, l)
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if _, err := registerRoots(ctx, c, l); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("missing admitted root: %v", err)
	}
	if string(before) != string(registryBytes(t, l)) {
		t.Fatal("failed registration changed authority")
	}
}

type registryBarrier struct {
	context.Context
	reached chan struct{}
	release chan struct{}
	once    sync.Once
	skip    int
}

func (b *registryBarrier) Err() error {
	if b.skip > 0 {
		b.skip--
		return b.Context.Err()
	}
	b.once.Do(func() { close(b.reached); <-b.release })
	return b.Context.Err()
}

func registryBarrierContext(t *testing.T) *registryBarrier {
	t.Helper()
	return &registryBarrier{Context: registryContext(t), reached: make(chan struct{}), release: make(chan struct{})}
}

func registryAwait(t *testing.T, ctx context.Context, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal("registry barrier timed out")
	}
}

func TestHeavyRootRegistryConcurrentMergesAndSnapshot(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatal(err)
	}
	held, err := lockFile(ctx, filepath.Join(l.VersionState, "roots.lock"), false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	first, second, snapshot := registryBarrierContext(t), registryBarrierContext(t), registryBarrierContext(t)
	type result struct {
		roots []string
		err   error
	}
	merged := make(chan result, 2)
	read := make(chan result, 1)
	for i, barrier := range []*registryBarrier{first, second} {
		next := c
		next.Roots = []string{filepath.Join(filepath.Dir(c.Roots[0]), []string{"a", "b"}[i])}
		if err := os.Mkdir(next.Roots[0], 0700); err != nil {
			t.Fatal(err)
		}
		go func() { roots, err := registerRoots(barrier, next, l); merged <- result{roots, err} }()
	}
	go func() {
		roots, err := registryCall(t, c, "SnapshotRoots", snapshot, false, nil)
		read <- result{roots, err}
	}()
	for _, b := range []*registryBarrier{first, second, snapshot} {
		registryAwait(t, ctx, b.reached)
		close(b.release)
	}
	// While the native lock is held, no merge or snapshot may finish.
	select {
	case r := <-merged:
		t.Fatalf("merge bypassed exclusion: %+v", r)
	case r := <-read:
		t.Fatalf("snapshot bypassed exclusion: %+v", r)
	default:
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case r := <-merged:
			if r.err != nil {
				t.Fatal(r.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case r := <-read:
		if r.err != nil || !slices.Contains(r.roots, c.Roots[0]) {
			t.Fatalf("snapshot: %+v", r)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	roots, err := registryCall(t, c, "SnapshotRoots", ctx, false, nil)
	want := []string{filepath.Join(filepath.Dir(c.Roots[0]), "a"), filepath.Join(filepath.Dir(c.Roots[0]), "b"), c.Roots[0]}
	slices.Sort(want)
	if err != nil || !slices.Equal(roots, want) {
		t.Fatalf("queued merges overwritten: %v, %v", roots, err)
	}
}

func TestHeavyRootRegistryCancellationReleasesExclusion(t *testing.T) {
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		t.Run(operation, func(t *testing.T) {
			c, l := registryFixture(t)
			ctx := registryContext(t)
			if _, err := registerRoots(ctx, c, l); err != nil {
				t.Fatal(err)
			}
			held, err := lockFile(ctx, filepath.Join(l.VersionState, "roots.lock"), false, true)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			parent, cancel := context.WithCancel(ctx)
			defer cancel()
			barrier := &registryBarrier{Context: parent, reached: make(chan struct{}), release: make(chan struct{})}
			done := make(chan error, 1)
			go func() { _, err := registryCall(t, c, operation, barrier, false, nil); done <- err }()
			registryAwait(t, ctx, barrier.reached)
			cancel()
			close(barrier.release)
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation: %v", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			_ = held.Close()
			if _, err := registryCall(t, c, operation, ctx, false, nil); err != nil {
				t.Fatalf("canceled operation retained exclusion: %v", err)
			}
		})
	}
}

func TestHeavyRootRegistryInvalidRecordsAreNotRewritten(t *testing.T) {
	for _, test := range []struct{ name, body, diagnostic string }{
		{"malformed", "invalid", "malformed"},
		// A present, empty list records no root; null records nothing at all.
		{"null", "null", "invalid registered"},
		{"relative", `["relative"]`, "invalid registered"},
		{"oversized", strings.Repeat(" ", maxRecordBytes+1), "oversized"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, l := registryFixture(t)
			path := filepath.Join(l.VersionState, "roots.json")
			if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
				t.Fatal(err)
			}
			for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
				// Give snapshot an existing lock without requiring a successful registration.
				lock, err := regular(filepath.Join(l.VersionState, "roots.lock"), true)
				if err != nil {
					t.Fatal(err)
				}
				_ = lock.Close()
				if _, err := registryCall(t, c, operation, registryContext(t), false, nil); err == nil || !strings.Contains(err.Error(), test.diagnostic) {
					t.Fatalf("%s accepted %s: %v", operation, test.name, err)
				}
				if string(registryBytes(t, l)) != test.body {
					t.Fatal("failed validation rewrote record")
				}
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := registerRoots(registryContext(t), c, l); err != nil {
				t.Fatalf("validation error retained exclusion: %v", err)
			}
		})
	}
}

func TestHeavyRootRegistryRejectsLinkedAuthority(t *testing.T) {
	for _, name := range []string{"roots.lock", "roots.json", "coordination", "version"} {
		t.Run(name, func(t *testing.T) {
			c, l := registryFixture(t)
			ctx := registryContext(t)
			if _, err := registerRoots(ctx, c, l); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(l.VersionState, name)
			switch name {
			case "coordination":
				path = l.Coordination
			case "version":
				path = l.VersionState
			}
			target := path + "-target"
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			defer os.Remove(path)
			for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
				if _, err := registryCall(t, c, operation, ctx, false, nil); err == nil {
					t.Fatalf("%s followed linked %s", operation, name)
				}
			}
		})
	}
	for _, name := range []string{"roots.lock", "roots.json"} {
		t.Run("hardlink-"+name, func(t *testing.T) {
			c, l := registryFixture(t)
			ctx := registryContext(t)
			if _, err := registerRoots(ctx, c, l); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(l.VersionState, name)
			if err := os.Link(path, path+"-alias"); err != nil {
				t.Fatal(err)
			}
			for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
				if _, err := registryCall(t, c, operation, ctx, false, nil); err == nil || !strings.Contains(err.Error(), "regular authority") {
					t.Fatalf("%s accepted aliased %s: %v", operation, name, err)
				}
			}
		})
	}
}

func TestHeavyRootRegistryDetectsDirectoryReplacementWhileQueued(t *testing.T) {
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		t.Run(operation, func(t *testing.T) {
			c, l := registryFixture(t)
			ctx := registryContext(t)
			if _, err := registerRoots(ctx, c, l); err != nil {
				t.Fatal(err)
			}
			before := registryBytes(t, l)
			barrier := registryBarrierContext(t)
			done := make(chan error, 1)
			go func() { _, err := registryCall(t, c, operation, barrier, false, nil); done <- err }()
			registryAwait(t, ctx, barrier.reached)
			moved := l.VersionState + "-old"
			if err := os.Rename(l.VersionState, moved); err != nil {
				close(barrier.release)
				t.Skipf("open authority cannot be renamed: %v", err)
			}
			if err := os.Mkdir(l.VersionState, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"roots.lock", "roots.json"} {
				if err := os.WriteFile(filepath.Join(l.VersionState, name), before, 0600); err != nil {
					t.Fatal(err)
				}
			}
			close(barrier.release)
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "replaced") {
					t.Fatalf("replacement accepted: %v", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			body, err := os.ReadFile(filepath.Join(moved, "roots.json"))
			if err != nil || string(body) != string(before) {
				t.Fatalf("old authority mutated: %s, %v", body, err)
			}
			entries, err := os.ReadDir(l.VersionState)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != "roots.lock" && entry.Name() != "roots.json" {
					t.Fatalf("replacement published %s", entry.Name())
				}
			}
		})
	}
}

func TestHeavyRootRegistryRejectsUnboundedAndInvalidAdmission(t *testing.T) {
	c, l := registryFixture(t)
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		if _, err := registryCall(t, c, operation, context.Background(), false, nil); err == nil || !strings.Contains(err.Error(), "deadline") {
			t.Fatalf("unbounded %s: %v", operation, err)
		}
		if _, err := registryCall(t, c, operation, registryContext(t), false, c.Roots); err == nil || !strings.Contains(err.Error(), "projections") {
			t.Fatalf("native view accepted projections: %v", err)
		}
		if _, err := registryCall(t, c, operation, registryContext(t), true, []string{"relative"}); err == nil || !strings.Contains(err.Error(), "projection") {
			t.Fatalf("invalid projection: %v", err)
		}
		bad := c
		bad.Realm = Realm("unsupported")
		if _, err := registryCall(t, bad, operation, registryContext(t), false, nil); err == nil {
			t.Fatal("unsupported authority accepted")
		}
		method := reflect.ValueOf(c).MethodByName(operation)
		policy := reflect.New(method.Type().In(1)).Elem()
		policy.SetUint(255)
		result := method.Call([]reflect.Value{reflect.ValueOf(registryContext(t)), policy, reflect.ValueOf([]string(nil))})
		if result[1].IsNil() {
			t.Fatal("unknown root view accepted")
		}
	}
	entries, err := os.ReadDir(l.VersionState)
	if err != nil || len(entries) != 0 {
		t.Fatalf("invalid admission created authority: %v, %v", entries, err)
	}
}

func TestHeavyRootRegistryDetectsRecordReplacementBeforeCommit(t *testing.T) {
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		t.Run(operation, func(t *testing.T) {
			c, l := registryFixture(t)
			ctx := registryContext(t)
			if _, err := registerRoots(ctx, c, l); err != nil {
				t.Fatal(err)
			}
			before := registryBytes(t, l)
			barrier := registryBarrierContext(t)
			barrier.skip = 1 // Lock acquisition completes; pause at the pre-commit context check.
			done := make(chan error, 1)
			go func() { _, err := registryCall(t, c, operation, barrier, false, nil); done <- err }()
			registryAwait(t, ctx, barrier.reached)
			if err := atomicRecord(filepath.Join(l.VersionState, "roots.json"), c.Roots); err != nil {
				t.Fatal(err)
			}
			close(barrier.release)
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "record replaced") {
					t.Fatalf("replacement accepted: %v", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if string(before) != string(registryBytes(t, l)) {
				t.Fatal("replacement changed roots")
			}
			if _, err := registryCall(t, c, operation, ctx, false, nil); err != nil {
				t.Fatalf("replacement error retained exclusion: %v", err)
			}
		})
	}
}

func TestHeavyRootRegistrySnapshotNormalizesWithoutPublishing(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(c.Roots[0]), "a")
	if err := atomicRecord(filepath.Join(l.VersionState, "roots.json"), []string{c.Roots[0], other, c.Roots[0]}); err != nil {
		t.Fatal(err)
	}
	before := registryBytes(t, l)
	roots, err := registryCall(t, c, "SnapshotRoots", ctx, false, nil)
	want := []string{other, c.Roots[0]}
	slices.Sort(want)
	if err != nil || !slices.Equal(roots, want) {
		t.Fatalf("snapshot normalization: %v, %v", roots, err)
	}
	if string(before) != string(registryBytes(t, l)) {
		t.Fatal("snapshot published normalized roots")
	}
	if _, err := registryCall(t, c, "SnapshotRoots", ctx, true, nil); err == nil || !strings.Contains(err.Error(), "projection required") {
		t.Fatalf("empty projection proved deletion: %v", err)
	}
}

func TestHeavyRootRegistryCancellationBeforeCommitIsReadOnly(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatal(err)
	}
	before := registryBytes(t, l)
	parent, cancel := context.WithCancel(ctx)
	defer cancel()
	barrier := &registryBarrier{Context: parent, reached: make(chan struct{}), release: make(chan struct{}), skip: 1}
	done := make(chan error, 1)
	go func() { _, err := registryCall(t, c, "RegisterRoots", barrier, false, nil); done <- err }()
	registryAwait(t, ctx, barrier.reached)
	cancel()
	close(barrier.release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-commit cancellation: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if string(before) != string(registryBytes(t, l)) {
		t.Fatal("canceled registration published roots")
	}
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatalf("cancellation retained exclusion: %v", err)
	}
}

func TestHeavyRootRegistryUsesCallerLifecycleExclusion(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	for _, name := range []string{"entry", "in-use"} {
		lock, err := lockFile(ctx, filepath.Join(l.VersionState, name), true, true)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
	}
	// Invalid lifecycle records and a nonexistent raw executable must be irrelevant.
	for _, name := range []string{"ready.json", "publication.json"} {
		if err := os.WriteFile(filepath.Join(l.VersionState, name), []byte("untouched"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registryCall(t, c, "RegisterRoots", ctx, false, nil); err != nil {
		t.Fatalf("register-only operation reacquired lifecycle exclusion: %v", err)
	}
	if _, err := registryCall(t, c, "SnapshotRoots", ctx, false, nil); err != nil {
		t.Fatalf("snapshot reacquired lifecycle exclusion: %v", err)
	}
	entries, err := os.ReadDir(l.VersionState)
	if err != nil || len(entries) != 6 {
		t.Fatalf("registry created lifecycle authority: %v, %v", entries, err)
	}
	for _, name := range []string{"ready.json", "publication.json"} {
		body, err := os.ReadFile(filepath.Join(l.VersionState, name))
		if err != nil || string(body) != "untouched" {
			t.Fatalf("registry mutated %s: %s, %v", name, body, err)
		}
	}
}

func TestHeavyRootRegistryUncertainRootFailureDoesNotPrune(t *testing.T) {
	c, l := registryFixture(t)
	ctx := registryContext(t)
	parent := filepath.Join(filepath.Dir(c.Roots[0]), "ancestor")
	queued := filepath.Join(parent, "queued")
	if err := os.MkdirAll(queued, 0700); err != nil {
		t.Fatal(err)
	}
	admitted := c.Roots[0]
	c.Roots = []string{admitted, queued}
	if _, err := registerRoots(ctx, c, l); err != nil {
		t.Fatal(err)
	}
	before := registryBytes(t, l)
	if err := os.Remove(queued); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, probeErr := os.Lstat(queued)
	if errors.Is(probeErr, os.ErrNotExist) {
		t.Skip("native filesystem reports the changed ancestor as missing")
	}
	if probeErr == nil {
		t.Fatal("fixture did not produce an uncertain lookup failure")
	}
	c.Roots = []string{admitted}
	if _, err := registerRoots(ctx, c, l); err == nil {
		t.Fatal("root lookup failure was silently pruned")
	}
	if string(before) != string(registryBytes(t, l)) {
		t.Fatal("uncertain root failure changed authority")
	}
}

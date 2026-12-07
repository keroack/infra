package project_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

type genFleetFailSentinel struct {
	msg string
}

type genFleetFailCapture struct {
	testing.TB
}

func (c *genFleetFailCapture) Fatal(args ...any) {
	panic(genFleetFailSentinel{msg: fmt.Sprint(args...)})
}

func (c *genFleetFailCapture) Fatalf(format string, args ...any) {
	panic(genFleetFailSentinel{msg: fmt.Sprintf(format, args...)})
}

func genFleetExpectFatal(t *testing.T, wantSubstr string, fn func(tb testing.TB)) {
	t.Helper()
	var caught *genFleetFailSentinel
	func() {
		defer func() {
			if r := recover(); r != nil {
				if s, ok := r.(genFleetFailSentinel); ok {
					caught = &s
					return
				}
				panic(r)
			}
		}()
		fn(&genFleetFailCapture{TB: t})
	}()
	if caught == nil {
		t.Fatalf("expected fatal containing %q, but call succeeded", wantSubstr)
	}
	if !strings.Contains(caught.msg, wantSubstr) {
		t.Fatalf("fatal message = %q, want substring %q", caught.msg, wantSubstr)
	}
}

func genFleetReadReady(t *testing.T, root, name string) string {
	t.Helper()
	return strings.TrimSpace(infratest.ReadText(t, filepath.Join(root, "ready", name+".ok")))
}

func TestHeavyGeneratedFleetCreatesEveryKindWithoutTheShellRenderer(t *testing.T) {
	tmpDir := t.TempDir()
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	sentinel := filepath.Join(source, "scaffold", "templates", "base", "captured.txt")
	infratest.WriteText(t, sentinel, "uncommitted template captured by the fleet\n")

	root := filepath.Join(tmpDir, "shared fleet")
	fleet := infratest.NewGeneratedFleetWithOptions(root, infratest.FleetOptions{
		SourceRepo: source,
	})
	snapshot := fleet.Source(t)
	if got, want := genFleetReadReady(t, root, "isolated-source"), infratest.TreeDigest(t, snapshot); got != want {
		t.Fatalf("isolated-source ready digest = %q, want %q", got, want)
	}
	if got := infratest.Git(t, snapshot, "show", "HEAD:scaffold/templates/base/captured.txt").Stdout; got != "uncommitted template captured by the fleet\n" {
		t.Fatalf("snapshot captured.txt = %q", got)
	}

	infratest.WriteText(t, sentinel, "later source edits must not reach the fleet\n")
	for _, starter := range infratest.GeneratedStarters {
		project := fleet.Project(t, starter)
		wantPath := filepath.Join(root, "projects", starter, "parent with spaces", "sample-"+starter)
		if project != wantPath {
			t.Fatalf("fleet.Project(%s) = %q, want %q", starter, project, wantPath)
		}
		markerMap := infratest.ReadTOMLMap(t, filepath.Join(project, ".keroack", "project.toml"))
		wantMarker := map[string]any{
			"schema": int64(1),
			"id":     "sample-" + starter,
			"name":   "sample-" + starter,
		}
		if starter == "dart-tui" {
			wantMarker["modes"] = []any{"heavy"}
		}
		if !reflect.DeepEqual(markerMap["project"], wantMarker) {
			t.Fatalf("%s marker = %#v, want %#v", starter, markerMap["project"], wantMarker)
		}
		if got := infratest.ReadText(t, filepath.Join(project, "captured.txt")); got != "uncommitted template captured by the fleet\n" {
			t.Fatalf("%s captured.txt = %q", starter, got)
		}
		if got, want := genFleetReadReady(t, root, starter), infratest.TreeDigest(t, project); got != want {
			t.Fatalf("%s ready digest = %q, want %q", starter, got, want)
		}
		if _, err := os.Stat(filepath.Join(root, "staging", starter)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s staging dir should be absent, err=%v", starter, err)
		}
		if status := infratest.Git(t, project, "status", "--porcelain").Stdout; status != "" {
			t.Fatalf("%s worktree not clean:\n%s", starter, status)
		}
		if got := infratest.NewGeneratedFleet(root).Project(t, starter); got != project {
			t.Fatalf("fresh fleet view returned %q, want %q", got, project)
		}
	}
}

func TestHeavyGeneratedFleetPreservesAStalledBuilder(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "shared fleet")
	lockDir := filepath.Join(root, "locks", "python-workspace")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", lockDir, err)
	}
	heartbeat := filepath.Join(lockDir, "heartbeat")
	infratest.WriteText(t, heartbeat, "999999\n")
	staleTime := time.Now().Add(-60 * time.Second)
	if err := os.Chtimes(heartbeat, staleTime, staleTime); err != nil {
		t.Fatalf("chtimes %s: %v", heartbeat, err)
	}
	for _, rel := range []string{"staging/python-workspace/partial.txt", "projects/python-workspace/partial.txt"} {
		infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(rel)), "preserve partial build\n")
	}
	before := infratest.TreeDigest(t, root)
	zero := time.Duration(0)
	fleet := infratest.NewGeneratedFleetWithOptions(root, infratest.FleetOptions{
		Timeout: &zero,
		BuildStarter: func(tb testing.TB, _ string) string {
			tb.Fatalf("a waiter reclaimed an existing builder lock")
			return ""
		},
	})

	genFleetExpectFatal(t, "preserved builder state", func(tb testing.TB) {
		fleet.Project(tb, "python-workspace")
	})

	if got := infratest.TreeDigest(t, root); got != before {
		t.Fatalf("stalled builder state mutated: %s != %s", got, before)
	}
}

func TestHeavyGeneratedFleetWaitersShareOnePublication(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "shared fleet")
	started := make(chan struct{})
	waiting := make(chan struct{})
	release := make(chan struct{})

	var mu sync.Mutex
	var builds []string
	var startedOnce, waitingOnce sync.Once

	opts := infratest.FleetOptions{
		BuildStarter: func(tb testing.TB, starter string) string {
			mu.Lock()
			builds = append(builds, starter)
			mu.Unlock()
			startedOnce.Do(func() { close(started) })
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				tb.Fatalf("timed out waiting for release in build")
			}
			project := filepath.Join(root, "projects", starter, "parent with spaces", "sample-"+starter)
			infratest.WriteText(tb, filepath.Join(project, "fixture.txt"), "published\n")
			return project
		},
		Sleep: func(time.Duration) {
			waitingOnce.Do(func() { close(waiting) })
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				t.Errorf("timed out waiting for release in sleep")
			}
		},
	}

	firstCh := make(chan string, 1)
	secondCh := make(chan string, 1)
	go func() {
		firstCh <- infratest.NewGeneratedFleetWithOptions(root, opts).Project(t, "python-workspace")
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for first builder to start")
	}

	go func() {
		secondCh <- infratest.NewGeneratedFleetWithOptions(root, opts).Project(t, "python-workspace")
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for second waiter to block")
	}

	close(release)

	var first, second string
	select {
	case first = <-firstCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for first worker")
	}
	select {
	case second = <-secondCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for second worker")
	}

	if first != second {
		t.Fatalf("waiters received different paths: %q vs %q", first, second)
	}
	mu.Lock()
	gotBuilds := slices.Clone(builds)
	mu.Unlock()
	if !slices.Equal(gotBuilds, []string{"python-workspace"}) {
		t.Fatalf("builds = %v, want [python-workspace]", gotBuilds)
	}
	if got, want := genFleetReadReady(t, root, "python-workspace"), infratest.TreeDigest(t, first); got != want {
		t.Fatalf("ready digest = %q, want %q", got, want)
	}
	if info, err := os.Stat(filepath.Join(root, "locks", "python-workspace")); err != nil || !info.IsDir() {
		t.Fatalf("lock dir missing: %v", err)
	}
}

func TestHeavyGeneratedFleetRejectsAnUnauthenticatedReadyMarker(t *testing.T) {
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "shared fleet")
	project := filepath.Join(root, "projects", "python-workspace", "parent with spaces", "sample-python-workspace")
	infratest.WriteText(t, filepath.Join(project, "fixture.txt"), "built\n")
	infratest.WriteText(t, filepath.Join(root, "ready", "python-workspace.ok"), "")

	genFleetExpectFatal(t, "invalid ready marker", func(tb testing.TB) {
		infratest.NewGeneratedFleet(root).Project(tb, "python-workspace")
	})
}

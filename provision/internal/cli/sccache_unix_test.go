//go:build linux || darwin

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/sccache"
)

func frontendFixture(t *testing.T) (sccache.Launcher, sccache.Layout) {
	t.Helper()
	// Authority paths must fit the realm's Unix socket limit.
	dir, err := os.MkdirTemp("", "sf-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	realm := sccache.NativeLinux
	if runtime.GOOS == "darwin" {
		realm = sccache.NativeMacOS
	}
	l := sccache.Launcher{
		Context: sccache.Context{
			PhysicalCache: filepath.Join(dir, "cache"), Version: "0.19.0", Realm: realm,
			Roots:      []string{dir},
			Executable: sccache.ExecutableIdentity{Path: filepath.Join(dir, "raw"), SHA256: strings.Repeat("a", 64), FileID: "fixture"},
		},
		Helper: sccache.HelperCommand{Path: filepath.Join(dir, "missing-helper")}, Timeout: time.Second,
	}
	layout, err := l.Context.Plan()
	if err != nil {
		t.Fatal(err)
	}
	return l, layout
}

func TestHeavySccacheFrontendColdPassiveAndGuestNeverPrepare(t *testing.T) {
	l, layout := frontendFixture(t)
	for _, test := range []struct {
		args  []string
		guest bool
	}{
		{[]string{"--show-stats"}, false},
		{[]string{"--help"}, false},
		{[]string{"cc"}, true},
		{[]string{"--start-server"}, true},
		{[]string{"--stop-server"}, true},
	} {
		status, err := runSccache(context.Background(), l, test.guest, sccache.Invocation{Args: test.args})
		if status != 1 || err == nil {
			t.Fatalf("cold %q guest=%v: status=%d err=%v", test.args, test.guest, status, err)
		}
		if _, err := os.Lstat(layout.Coordination); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cold passive/guest created authority: %v", err)
		}
	}
}

func TestHeavySccacheFrontendEnsureFailureAndManagedStop(t *testing.T) {
	for _, args := range [][]string{{"--start-server"}, {"cc", "--start-server"}} {
		l, layout := frontendFixture(t)
		var stdout, stderr bytes.Buffer
		status, err := runSccache(context.Background(), l, false, sccache.Invocation{Args: args, Stdout: &stdout, Stderr: &stderr})
		var pathErr *os.PathError
		if status != 1 || !errors.As(err, &pathErr) || pathErr.Path != l.Helper.Path || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q did not use managed preparation: status=%d err=%v", args, status, err)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("startup failure ran a compiler: stdout=%q stderr=%q", &stdout, &stderr)
		}
		if _, err := os.Stat(filepath.Join(layout.VersionState, "publication.json")); err != nil {
			t.Fatalf("managed ensure did not reach publication: %v", err)
		}
		// No server was started. The managed Stop must succeed without executing
		// the nonexistent raw binary, preparing a replacement or falling back.
		status, err = runSccache(context.Background(), l, false, sccache.Invocation{Args: []string{"--stop-server"}})
		if status != 0 || err != nil {
			t.Fatalf("managed stop: status=%d err=%v", status, err)
		}
		if _, err := os.Lstat(filepath.Join(layout.VersionState, "ready.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed start/stop published readiness: %v", err)
		}
	}
}

func TestHeavySccacheFrontendRetainsLauncherEnvironmentProtection(t *testing.T) {
	l, layout := frontendFixture(t)
	for _, args := range [][]string{{"cc"}, {"--start-server"}, {"--stop-server"}} {
		for _, env := range [][]string{{"SCCACHE_LOG=debug"}, {"KEROACK_SCCACHE_ACTIVE=1"}} {
			status, err := runSccache(context.Background(), l, false, sccache.Invocation{Args: args, Env: env})
			if status != 1 || err == nil || (!strings.Contains(err.Error(), "client-side") && !strings.Contains(err.Error(), "recursive")) {
				t.Fatalf("%q lost protected environment refusal: status=%d err=%v", args, status, err)
			}
			if _, err := os.Lstat(layout.Coordination); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused environment caused preparation: %v", err)
			}
		}
	}
}

func TestHeavySccacheFrontendRealLauncherCancellation(t *testing.T) {
	l, _ := frontendFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, args := range [][]string{{"cc"}, {"--start-server"}, {"--stop-server"}} {
		status, err := runSccache(ctx, l, false, sccache.Invocation{Args: args})
		if status != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("%q lost cancellation: status=%d err=%v", args, status, err)
		}
	}
}

//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A lane's end terminates what its commands left running, a child whose parent exited first and
// that holds its output redirected included: Windows ends a process without its children, which
// the lane's job object holds.
func TestProjectRunEndsWhatALanesCommandsLeftRunning(t *testing.T) {
	project, infra := runProjectFixture(t)
	marker := filepath.Join(t.TempDir(), "left")
	if err := os.WriteFile(filepath.Join(project, "finish"), []byte("(sleep 3; touch '"+filepath.ToSlash(marker)+"') > left.log 2>&1 & exit 0"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := runFixtureLane(t, project, infra, "quality"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a child the lane's command left ran past the lane's end")
	}
}

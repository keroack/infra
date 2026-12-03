//go:build unix

package cli

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// A signal that interrupts project create ends it with the signal's status, its temporary
// candidate removed and the destination as it found it.
func TestHeavyProjectCreateInterruptedLeavesTheDestination(t *testing.T) {
	for signal, status := range map[string]int{"INT": 130, "TERM": 143} {
		t.Run(signal, func(t *testing.T) {
			source, root, temporary, bin := creationSource(t), t.TempDir(), t.TempDir(), t.TempDir()
			refreshGit(t, root, "init", "-q", "-b", "original")
			// The template lock's check, inside the creation, is where the signal arrives.
			if err := os.WriteFile(filepath.Join(bin, "uv"), []byte("#!/bin/sh\nkill -s "+signal+" \"$PPID\"\nexec sleep 30\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("TMPDIR", temporary)
			before := refreshTree(t, root)
			got, out, stderr := creationRun(t, source, root, "demo", "--name", "demo")
			if got != status {
				t.Fatalf("status %d, want %d: %s %s", got, status, out, stderr)
			}
			if after := refreshTree(t, root); !maps.Equal(before, after) {
				t.Errorf("the interrupted creation changed the destination: %v -> %v", before, after)
			}
			if left, _ := filepath.Glob(filepath.Join(temporary, "keroack-initialization-*")); len(left) > 0 {
				t.Errorf("the interrupted creation left %v", left)
			}
		})
	}
}

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A lane's run ends within its timeout even where a child that left its process group holds its
// output open, or its report's conversion outlasts it.
func TestProjectRunBoundsWhatOutlastsItsTimeout(t *testing.T) {
	defer func(saved time.Duration) { laneMinute = saved }(laneMinute)
	laneMinute = time.Second
	slow := t.TempDir()
	if err := os.WriteFile(filepath.Join(slow, "jq"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, setup := range map[string]func(project string){
		"an escaped child": func(project string) {
			if err := os.WriteFile(filepath.Join(project, "finish"), []byte("setsid sleep 12 & sleep 30"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a slow report": func(string) { t.Setenv("PATH", slow+":"+os.Getenv("PATH")) },
	} {
		t.Run(name, func(t *testing.T) {
			project, infra := runProjectFixture(t)
			setup(project)
			started := time.Now()
			status, _, stderr := runFixtureLane(t, project, infra, "quality-demo")
			if elapsed := time.Since(started); status == 0 || elapsed > 15*time.Second {
				t.Errorf("status %d after %s: %s", status, elapsed, strings.TrimSpace(stderr))
			}
		})
	}
}

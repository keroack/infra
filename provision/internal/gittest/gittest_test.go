package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A fixture repository's commit starts no Git maintenance in a test that imports this package.
func TestFixtureGitStartsNoMaintenance(t *testing.T) {
	root, trace := t.TempDir(), filepath.Join(t.TempDir(), "trace")
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "fixture"}} {
		command := exec.Command("git", append([]string{"-C", root}, args...)...)
		command.Env = append(os.Environ(), "GIT_TRACE="+trace, "GIT_CONFIG_GLOBAL="+os.DevNull)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "run_command:") && (strings.Contains(line, " maintenance ") || strings.Contains(line, " gc ")) {
			t.Errorf("the fixture started %s", line)
		}
	}
}

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/act"
)

// The plan's artifact_server field tells a caller whether this Infra's git act passes a nonempty
// KEROACK_ARTIFACT_SERVER_PATH to act as --artifact-server-path; it must say what git act does.
func TestThePlanDeclaresTheArtifactServerItsGitActHonors(t *testing.T) {
	status, out, stderr := runProjectVerb(t, "plan", "--root", "../project/testdata/python-service",
		"--execution", "act", "--host", "linux")
	if status != 0 {
		t.Fatalf("plan: %d %s", status, stderr)
	}
	var plan map[string]any
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatal(err)
	}

	root, _ := filepath.EvalSymlinks(t.TempDir())
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@invalid", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, output)
		}
	}
	checkout, err := act.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkout.Configure(""); err != nil {
		t.Fatal(err)
	}
	bin, dump := t.TempDir(), filepath.Join(t.TempDir(), "argv")
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+dump+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_ARTIFACT_SERVER_PATH", filepath.Join(t.TempDir(), "artifacts"))
	if output, err := exec.Command("git", "-C", root, "act", "workflow_dispatch").CombinedOutput(); err != nil {
		t.Fatalf("git act: %v: %s", err, output)
	}
	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	honored := slices.Contains(strings.Split(string(data), "\n"), "--artifact-server-path")
	if declared, present := plan["artifact_server"].(bool); !present || declared != honored {
		t.Errorf("plan artifact_server = %v (present %v), git act passes --artifact-server-path: %v",
			plan["artifact_server"], present, honored)
	}
}

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/platform"
)

// Characterize ordinary invocation before changing the main handoff, including
// an argv[0] that impersonates a frontend.
func TestHeavyOrdinaryEngineInvocation(t *testing.T) {
	if os.Getenv("KEROACK_ENGINE_MAIN_WITNESS") == "1" {
		os.Args = []string{"sccache.exe"}
		main()
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := platform.ForNativeOS(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(t.TempDir(), "keroack-provision"+policy.ExecutableSuffix)
	if err := os.WriteFile(sourcePath, body, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(sourcePath), ".keroack-managed-commands.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(sourcePath, "-test.run=^TestHeavyOrdinaryEngineInvocation$")
	command.Env = append(os.Environ(), "KEROACK_ENGINE_MAIN_WITNESS=1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	if err == nil || command.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != "error: an action is required\n" {
		t.Fatalf("ordinary engine changed: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
}

func TestHeavyNativeEntrypointRequiresRecord(t *testing.T) {
	if os.Getenv("KEROACK_NATIVE_MAIN_WITNESS") == "1" {
		os.Args = []string{"keroack-provision"}
		main()
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sccache.exe", "renamed.exe", "keroack-provision-renamed.exe"} {
		t.Run(name, func(t *testing.T) {
			copyPath := filepath.Join(t.TempDir(), name)
			if err := os.WriteFile(copyPath, body, 0o755); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(copyPath, "-test.run=^TestHeavyNativeEntrypointRequiresRecord$")
			command.Env = append(os.Environ(), "KEROACK_NATIVE_MAIN_WITNESS=1")
			var stderr bytes.Buffer
			command.Stderr = &stderr
			err = command.Run()
			if err == nil || command.ProcessState.ExitCode() != 1 || !strings.Contains(stderr.String(), "no verified dispatch record") {
				t.Fatalf("actual executable did not select frontend: %v stderr=%q", err, stderr.String())
			}
		})
	}
}

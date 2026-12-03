//go:build linux || darwin || windows

package sccache

import (
	"os"
	"os/exec"
	"reflect"
	"testing"
)

func TestHeavyRootRegistryWindowsBuildContract(t *testing.T) {
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		if !reflect.ValueOf(Context{}).MethodByName(operation).IsValid() {
			t.Fatalf("Context lacks protected %s", operation)
		}
	}
	TestHeavyWindowsAdapterBuildsNativeWitnesses(t)
}

func TestHeavyRootRegistryUnsupportedOperationsOnHost(t *testing.T) {
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		if !reflect.ValueOf(Context{}).MethodByName(operation).IsValid() {
			t.Fatalf("Context lacks protected %s", operation)
		}
	}
	files := []string{"context.go", "launcher.go", "launcher_unsupported.go", "root_registry.go", "root_registry_unsupported.go", "root_registry_unsupported_test.go", "context_test.go"}
	for _, file := range files {
		if _, err := os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
	// Named files exercise unsupported source behavior, not native OS qualification.
	command := exec.CommandContext(t.Context(), "go", append([]string{"test", "-count=1", "-run", "^TestHeavyRootRegistryUnsupportedOperations$"}, files...)...)
	if diagnostic, err := command.CombinedOutput(); err != nil {
		t.Fatalf("unsupported root registry must refuse: %v\n%s", err, diagnostic)
	}
}

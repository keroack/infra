package sccache

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Compilation keeps the native adapter connected to Launcher and its subprocess
// witnesses on hosts that cannot execute them. It does not qualify Windows.
func TestHeavyWindowsAdapterBuildsNativeWitnesses(t *testing.T) {
	// The compiler subprocess's reads are invisible to Go's test-result cache.
	// Read the package inputs here so changed Windows-only sources invalidate it.
	sources, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if strings.HasSuffix(source.Name(), ".go") {
			if _, err := os.ReadFile(source.Name()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, architecture := range []string{"amd64", "arm64"} {
		t.Run(architecture, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			output := filepath.Join(t.TempDir(), "sccache.test.exe")
			command := exec.CommandContext(ctx, "go", "test", "-c", "-o", output, ".")
			command.Env = append(os.Environ(), "GOOS=windows", "GOARCH="+architecture, "CGO_ENABLED=0")
			if diagnostic, err := command.CombinedOutput(); err != nil {
				t.Fatalf("Windows %s adapter and native witnesses must compile: %v\n%s", architecture, err, diagnostic)
			}
		})
	}
}

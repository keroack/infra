package strategy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Compilation connects the common descriptor to both Windows adapters; it does
// not qualify Windows file identity or alias rejection at runtime.
func TestHeavySccacheDescriptorWindowsBuildContract(t *testing.T) {
	requireSccacheDescriber(t, new(Production))
	for _, directory := range []string{".", "../sccache"} {
		sources, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range sources {
			if strings.HasSuffix(source.Name(), ".go") {
				if _, err := os.ReadFile(filepath.Join(directory, source.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, architecture := range []string{"amd64", "arm64"} {
		t.Run(architecture, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			command := exec.CommandContext(ctx, "go", "test", "-c", "-o", filepath.Join(t.TempDir(), "strategy.test.exe"), ".")
			command.Env = append(os.Environ(), "GOOS=windows", "GOARCH="+architecture, "CGO_ENABLED=0")
			if diagnostic, err := command.CombinedOutput(); err != nil {
				t.Fatalf("Windows %s selected descriptor must compile: %v\n%s", architecture, err, diagnostic)
			}
		})
	}
}

func TestHeavySccacheDescriptorUnsupportedIdentity(t *testing.T) {
	requireSccacheDescriber(t, new(Production))
	files := []string{"context.go", "launcher.go", "launcher_unsupported.go", "executable_identity_unsupported.go", "executable_identity_unsupported_test.go"}
	for _, file := range files {
		if _, err := os.ReadFile(filepath.Join("../sccache", file)); err != nil {
			t.Fatal(err)
		}
	}
	// Named files execute the real unsupported implementation on this host.
	command := exec.CommandContext(t.Context(), "go", append([]string{"test", "-count=1", "-run", "^TestExecutableIdentityUnsupported$"}, files...)...)
	command.Dir = "../sccache"
	if diagnostic, err := command.CombinedOutput(); err != nil {
		t.Fatalf("unsupported executable identity must refuse: %v\n%s", err, diagnostic)
	}
}

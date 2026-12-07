package project

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInfraWitnessCapabilities(t *testing.T) {
	root, err := filepath.Abs(infraRoot)
	if err != nil {
		t.Fatal(err)
	}
	registry := loadRegistry(t)
	for _, test := range []struct {
		execution, host string
		strace          bool
	}{
		{"host", "linux", true},
		{"host", "macos", false},
		{"host", "windows", false},
		{"hosted", "linux", true},
		{"hosted", "windows", true},
		{"act", "linux", true},
		{"act", "macos", true},
		{"estate", "windows", true},
	} {
		t.Run(test.execution+"/"+test.host, func(t *testing.T) {
			plan, err := registry.Plan(root, root, test.execution, test.host)
			if err != nil {
				t.Fatal(err)
			}
			for _, witness := range []struct{ lane, tool string }{
				{"test-go-heavy", "rust"},
				{"test-go-heavy", "uv"},
				{"test-pytest-modes-heavy", "go"},
			} {
				t.Run(witness.lane, func(t *testing.T) {
					heavy := lane(plan, witness.lane)
					if heavy == nil {
						t.Fatalf("Infra's witnesses need a %s lane", witness.lane)
					}
					if !slices.Contains(heavy.Capabilities, witness.tool) {
						t.Fatalf("Infra's %s witnesses require %s provisioning; capabilities: %v", witness.lane, witness.tool, heavy.Capabilities)
					}
				})
			}
			for _, entry := range plan.Lanes {
				if got, want := slices.Contains(entry.Capabilities, "strace"), test.strace && entry.ID == "test-go-heavy"; got != want {
					t.Errorf("%s provisions strace=%t, want %t", entry.ID, got, want)
				}
				if slices.Contains(entry.Capabilities, "cloud-init") {
					t.Errorf("%s provisions cloud-init", entry.ID)
				}
			}
		})
	}
}

// Infra's own plan holds its repository audit, which scans the working tree and the history for
// secrets, so a coordinator that runs the plan's lanes runs it as the workflow does.
func TestInfraPlansItsRepositoryAudit(t *testing.T) {
	root, err := filepath.Abs(infraRoot)
	if err != nil {
		t.Fatal(err)
	}
	registry := loadRegistry(t)
	plan, err := registry.Plan(root, root, "act", "linux")
	if err != nil {
		t.Fatal(err)
	}
	audit := lane(plan, "quality-repository")
	if audit == nil || audit.Mode != "light" || !slices.Contains(audit.Triggers, "candidate") ||
		!slices.ContainsFunc(audit.Commands, func(command string) bool {
			return strings.HasSuffix(command, `gitleaks dir --redact --no-banner "$tree"`)
		}) ||
		!slices.Contains(audit.Commands, "gitleaks git --redact --no-banner .") || !slices.Contains(audit.Capabilities, "gitleaks") {
		t.Fatalf("Infra's plan holds no repository audit: %+v", audit)
	}
}

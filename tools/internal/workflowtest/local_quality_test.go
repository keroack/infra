package workflowtest_test

import (
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestQualityRunsBakeOnBoundCheckoutUnderAct(t *testing.T) {
	t.Parallel()
	path := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "bake", ".github", "workflows", "quality.yaml")
	workflow := infratest.ReadYAML[map[string]any](t, path)
	job := workflow["jobs"].(map[string]any)["checks-hosted"].(map[string]any)
	hosted, local, _ := strings.Cut(job["if"].(string), " || ")
	if hosted != "vars.ACT != 'true' && (!github.event.repository.private && github.ref != 'refs/heads/main')" ||
		job["runs-on"] != "ubuntu-24.04" || job["container"] != nil {
		t.Fatalf("expected act and GitHub's public non-main checks on ubuntu-24.04, got %v", job)
	}
	steps := job["steps"].([]any)
	checkout, bake := steps[0].(map[string]any), steps[1].(map[string]any)
	if bake["if"] != "vars.ACT != 'true' || hashFiles('.keroack/ci.json') != ''" {
		t.Errorf("only act may skip Bake without a CI descriptor, got condition %v", bake["if"])
	}
	for _, tc := range []struct {
		name, act, repoID string
		local, checkout   bool
	}{
		{"act", "true", "", true, false},
		{"github", "", "123", false, true},
		{"github-with-act-variable", "true", "123", false, false},
		{"missing-repository-id", "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			context := map[string]any{
				"vars":   map[string]any{"ACT": tc.act},
				"github": map[string]any{"repository_id": tc.repoID},
			}
			if (local != "" && sharedAutoHolds(t, local, context)) != tc.local {
				t.Errorf("local selection = %q, want %t", local, tc.local)
			}
			guard, _ := checkout["if"].(string)
			if sharedAutoHolds(t, guard, context) != tc.checkout {
				t.Errorf("checkout condition = %q, want %t", guard, tc.checkout)
			}
		})
	}
}

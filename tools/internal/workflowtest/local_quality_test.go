package workflowtest_test

import (
	"fmt"
	"go/build/constraint"
	"regexp"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var qualityConditionTerm = regexp.MustCompile(`[\w.-]+(?: (?:==|!=) '[^']*')?`)

// Go build constraints evaluate the same boolean operators and grouping as these job guards.
func qualityJobSelected(t *testing.T, job map[string]any, context map[string]any) bool {
	t.Helper()
	terms := map[string]bool{}
	condition := qualityConditionTerm.ReplaceAllStringFunc(job["if"].(string), func(term string) string {
		tag := fmt.Sprintf("term%d", len(terms))
		if strings.Contains(term, " ") {
			terms[tag] = sharedAutoHolds(t, term, context)
		} else {
			terms[tag], _ = sharedAutoEvaluated(t, term, context).(bool)
		}
		return tag
	})
	expr, err := constraint.Parse("//go:build " + condition)
	if err != nil {
		t.Fatalf("invalid job condition %q: %v", job["if"], err)
	}
	return expr.Eval(func(tag string) bool { return terms[tag] })
}

func TestQualitySelectsHostedForOptedInPrivatePushesAndDispatches(t *testing.T) {
	t.Parallel()
	path := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "bake", ".github", "workflows", "quality.yaml")
	workflow := infratest.ReadYAML[map[string]any](t, path)
	jobs := workflow["jobs"].(map[string]any)
	arc := jobs["checks-arc"].(map[string]any)
	hosted := jobs["checks-hosted"].(map[string]any)
	const main = "refs/heads/main"
	const topic = "refs/heads/topic"
	const pr = "refs/pull/1/merge"
	for _, tc := range []struct {
		name, event, ref, arc, hosted, act, repoID string
		private, fork                              bool
		want                                       string
	}{
		{name: "private default", event: "push", ref: main, private: true},
		{name: "private ARC", event: "push", ref: main, arc: "true", private: true, want: "arc"},
		{name: "private ARC pull request", event: "pull_request", ref: pr, arc: "true", private: true, want: "arc"},
		{name: "private ARC explicitly off", event: "push", ref: main, arc: "false", private: true},
		{name: "private hosted push", event: "push", ref: main, arc: "false", hosted: "true", private: true, want: "hosted"},
		{name: "private hosted dispatch", event: "workflow_dispatch", ref: topic, arc: "false", hosted: "true", private: true, want: "hosted"},
		{name: "private hosted unset ARC", event: "push", ref: main, hosted: "true", private: true},
		{name: "private hosted invalid ARC", event: "push", ref: main, arc: "off", hosted: "true", private: true},
		{name: "private hosted invalid opt-in", event: "push", ref: main, arc: "false", hosted: "on", private: true},
		{name: "private conflicting runners", event: "push", ref: main, arc: "true", hosted: "true", private: true},
		{name: "private hosted pull request", event: "pull_request", ref: pr, arc: "false", hosted: "true", private: true},
		{name: "private hosted fork pull request", event: "pull_request", ref: pr, arc: "false", hosted: "true", private: true, fork: true},
		{name: "public main ARC", event: "push", ref: main, arc: "true", hosted: "true", want: "arc"},
		{name: "public main without ARC", event: "push", ref: main, arc: "false", hosted: "true"},
		{name: "public fork pull request", event: "pull_request", ref: pr, arc: "true", fork: true, want: "hosted"},
		{name: "public branch dispatch", event: "workflow_dispatch", ref: topic, want: "hosted"},
		{name: "local act", event: "workflow_dispatch", ref: main, arc: "true", hosted: "true", act: "true", private: true, want: "hosted"},
		{name: "GitHub with act variable", event: "push", ref: main, repoID: "123", arc: "false", hosted: "true", act: "true", private: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			context := map[string]any{
				"vars": map[string]any{"ACT": tc.act, "KEROACK_ARC_ENABLED": tc.arc, "KEROACK_HOSTED_QUALITY_ENABLED": tc.hosted},
				"github": map[string]any{
					"event_name": tc.event, "ref": tc.ref, "repository_id": tc.repoID,
					"event": map[string]any{
						"repository":   map[string]any{"private": tc.private},
						"pull_request": map[string]any{"head": map[string]any{"repo": map[string]any{"fork": tc.fork}}},
					},
				},
			}
			if selected, want := qualityJobSelected(t, arc, context), tc.want == "arc"; selected != want {
				t.Errorf("ARC selected = %t, want %t", selected, want)
			}
			if selected, want := qualityJobSelected(t, hosted, context), tc.want == "hosted"; selected != want {
				t.Errorf("hosted selected = %t, want %t", selected, want)
			}
		})
	}
	permissions := hosted["permissions"]
	if permissions == nil {
		permissions = workflow["permissions"]
	}
	sharedAutoAssertJSONValueEqual(t, permissions, `{"contents": "read"}`)
}

func TestQualityRunsBakeOnBoundCheckoutUnderAct(t *testing.T) {
	t.Parallel()
	path := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "bake", ".github", "workflows", "quality.yaml")
	workflow := infratest.ReadYAML[map[string]any](t, path)
	job := workflow["jobs"].(map[string]any)["checks-hosted"].(map[string]any)
	if job["runs-on"] != "ubuntu-24.04" || job["container"] != nil {
		t.Fatalf("expected hosted and act checks on ubuntu-24.04 without a job container, got %v", job)
	}
	steps := job["steps"].([]any)
	checkout, bake := steps[0].(map[string]any), steps[1].(map[string]any)
	if bake["if"] != "vars.ACT != 'true' || hashFiles('.keroack/ci.json') != ''" {
		t.Errorf("only act may skip Bake without a CI descriptor, got condition %v", bake["if"])
	}
	for _, tc := range []struct {
		name, act string
		checkout  bool
	}{
		{"act", "true", false},
		{"github", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			context := map[string]any{
				"vars": map[string]any{"ACT": tc.act},
			}
			guard, _ := checkout["if"].(string)
			if sharedAutoHolds(t, guard, context) != tc.checkout {
				t.Errorf("checkout condition = %q, want %t", guard, tc.checkout)
			}
		})
	}
}

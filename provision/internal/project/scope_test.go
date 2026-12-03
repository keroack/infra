package project

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// componentsPlan is the python-components fixture's hosted plan, every lane planned.
func componentsPlan(t *testing.T, registry *Registry) (string, *Plan) {
	t.Helper()
	root, _ := filepath.Abs("testdata/python-components")
	plan, err := registry.Plan(root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	return root, plan
}

func laneIDs(plan *Plan) []string {
	ids := []string{}
	for _, lane := range plan.Lanes {
		ids = append(ids, lane.ID)
	}
	return ids
}

func budgets(plan *Plan) map[string]string {
	spent := map[string]string{}
	for _, lane := range plan.Lanes {
		if budget, given := lane.Env["KEROACK_BILLABLE_BUDGET_USD"]; given {
			spent[lane.ID] = budget
		}
	}
	return spent
}

// A run's trigger selects the lanes whose mode the registry's modes table schedules at it;
// without the user's grant, no billable lane runs, and the plan names each as grant only.
func TestARunPlansTheLanesItsTriggerSelects(t *testing.T) {
	registry := loadRegistry(t)
	light := []string{"quality-python", "quality", "quality-client", "quality-contracts", "quality-tooling", "test-python-contract", "test-client-contract", "test-contracts-contract"}
	landed := []string{"test-python-heavy", "test-contracts-heavy", "test-python-host", "test-client-host",
		"test-contracts-host", "test-tooling-host"}
	for _, test := range []struct {
		trigger   string
		lanes     []string
		budgets   map[string]string
		grantOnly []string
	}{
		{"candidate", append(slices.Clone(light), landed...), map[string]string{}, nil},
		{"landing", append(slices.Clone(light), landed...), map[string]string{}, nil},
		// This fixture declares no native tests, so release keeps its candidate lanes.
		{"release", append(slices.Clone(light), landed...),
			map[string]string{}, []string{"test-python-billable", "test-client-billable"}},
	} {
		t.Run(test.trigger, func(t *testing.T) {
			root, plan := componentsPlan(t, registry)
			if err := registry.Scope(root, plan, Run{Trigger: test.trigger}); err != nil {
				t.Fatal(err)
			}
			if got := laneIDs(plan); !slices.Equal(got, test.lanes) {
				t.Errorf("lanes %v, want %v", got, test.lanes)
			}
			if got := budgets(plan); len(got) != len(test.budgets) || got["test-python-billable"] != test.budgets["test-python-billable"] {
				t.Errorf("budgets %v, want %v", got, test.budgets)
			}
			if !slices.Equal(plan.GrantOnly, test.grantOnly) {
				t.Errorf("grant only %v, want %v", plan.GrantOnly, test.grantOnly)
			}
		})
	}
}

// The user's grant runs every lane the grant selects, billable ones among them, within a
// caller's budget where it gives one; a budget without the grant runs no billable lane.
func TestOnlyTheGrantRunsBillableLanesWithinACallersBudget(t *testing.T) {
	registry := loadRegistry(t)
	root, plan := componentsPlan(t, registry)
	if err := registry.Scope(root, plan, Run{Trigger: "candidate", Granted: true}); err != nil {
		t.Fatal(err)
	}
	if ids := laneIDs(plan); !slices.Contains(ids, "test-python-billable") || !slices.Contains(ids, "test-client-billable") ||
		len(budgets(plan)) != 0 || plan.GrantOnly != nil {
		t.Errorf("granted: lanes %v, budgets %v, grant only %v", ids, budgets(plan), plan.GrantOnly)
	}
	root, plan = componentsPlan(t, registry)
	if err := registry.Scope(root, plan, Run{Trigger: "release", Budget: "0.5"}); err != nil {
		t.Fatal(err)
	}
	if ids := laneIDs(plan); slices.Contains(ids, "test-python-billable") || len(budgets(plan)) != 0 {
		t.Errorf("budget without the grant: lanes %v, budgets %v", ids, budgets(plan))
	}
	root, plan = componentsPlan(t, registry)
	if err := registry.Scope(root, plan, Run{Trigger: "release", Granted: true, Budget: "0.5"}); err != nil {
		t.Fatal(err)
	}
	if got := budgets(plan); len(got) != 2 || got["test-python-billable"] != "0.5" || got["test-client-billable"] != "0.5" {
		t.Errorf("granted within a budget: %v", got)
	}
}

// Whether a mode's lanes need the user's grant is the modes table's to say, whatever the mode's
// name: heavy, asked to, runs only with the grant.
func TestAModeTheModesTableGrantsRunsOnlyWithTheGrant(t *testing.T) {
	text := string(must(os.ReadFile(registryPath)))
	input := strings.Replace(text, "label = \"Heavy tests\"\n", "label = \"Heavy tests\"\ngrant = true\n", 1)
	if input == text {
		t.Fatal("the heavy row did not change")
	}
	registry, err := ReadRegistry(strings.NewReader(input))
	if err != nil {
		t.Fatalf("a mode may ask for the grant: %v", err)
	}
	root, plan := componentsPlan(t, registry)
	if err := registry.Scope(root, plan, Run{Trigger: "landing"}); err != nil {
		t.Fatal(err)
	}
	if ids := laneIDs(plan); slices.Contains(ids, "test-python-heavy") || !slices.Contains(plan.GrantOnly, "test-python-heavy") || !slices.Contains(plan.GrantOnly, "test-contracts-heavy") {
		t.Errorf("lanes %v, grant only %v", ids, plan.GrantOnly)
	}
}

// A lane named runs alone, whatever the trigger; a trigger or lane the plan does not know fails.
func TestARunNamesOneLaneOrAKnownTrigger(t *testing.T) {
	registry := loadRegistry(t)
	root, plan := componentsPlan(t, registry)
	if err := registry.Scope(root, plan, Run{Trigger: "candidate", Lane: "test-python-heavy"}); err != nil {
		t.Fatal(err)
	}
	if got := laneIDs(plan); !slices.Equal(got, []string{"test-python-heavy"}) {
		t.Errorf("lanes %v", got)
	}
	for run, want := range map[Run]string{
		{Trigger: "candidate", Lane: "nope"}:            "no lane nope is planned here",
		{Trigger: "nightly"}:                            "unknown trigger: nightly",
		{Trigger: "nightly", Lane: "test-python-heavy"}: "unknown trigger: nightly",
	} {
		root, plan := componentsPlan(t, registry)
		if err := registry.Scope(root, plan, run); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", run, err, want)
		}
	}
}

// Given a base, a lane that only syncs and tests runs where the change reaches its part; a base
// Git cannot read here, as in a shallow checkout, reaches every part. A candidate and a landing
// keep every lane whose tests its map records, which the map selects and which collects their
// tests, and a full stage keeps every lane whatever its base.
func TestARunFromABaseRunsAPartsTestLanesWhereTheChangeReachesIt(t *testing.T) {
	registry := loadRegistry(t)
	p := newImpactProject(t)
	p.write("engine_test.go", "package demo\n\nimport \"testing\"\n\nfunc TestContractEngine(t *testing.T) {}\n")
	p.commit()
	p.write("engine.go", "package demo\n\nconst x = 1\n")
	p.commit()
	planned := func(trigger, base string) []string {
		plan, err := registry.Plan(p.root, infraRoot, "hosted", "linux")
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.Scope(p.root, plan, Run{Trigger: trigger, Base: base}); err != nil {
			t.Fatal(err)
		}
		return laneIDs(plan)
	}
	for _, trigger := range []string{"candidate", "landing", "weekly"} {
		every := planned(trigger, "")
		reached := planned(trigger, "HEAD~1")
		if !slices.Contains(reached, "test-python-contract") || !slices.Contains(every, "test-python-contract") {
			t.Errorf("%s: from HEAD~1 %v, from none %v", trigger, reached, every)
		}
		if trigger == "weekly" && !slices.Equal(reached, every) {
			t.Errorf("a full stage from HEAD~1 runs %v, want %v", reached, every)
		}
		if got := planned(trigger, "0123456789012345678901234567890123456789"); !slices.Equal(got, every) {
			t.Errorf("%s: an unreadable base runs %v, want %v", trigger, got, every)
		}
	}
	p.write("src/a.py", "x = 1\n")
	p.commit()
	if got := planned("candidate", "HEAD~1"); slices.Contains(got, "test-engine-contract") || !slices.Contains(planned("candidate", ""), "test-engine-contract") {
		t.Errorf("a candidate keeps the unrecorded lanes its change does not reach: %v", got)
	}
}

// A move of the Infra pin reaches the parts its Infra diff reaches: one of plan reach plans
// no lane that only syncs and tests and records no map, as the Go engine's, one of suites reach
// plans them all.
func TestARunFromABasePlansAPinMoveByItsReach(t *testing.T) {
	registry := loadRegistry(t)
	for _, test := range []struct {
		changed string
		planned bool
	}{
		{"docs/caching.md", false},
		{"provision/internal/cli/cli.go", true},
	} {
		t.Run(test.changed, func(t *testing.T) {
			p := pinnedProject(t, test.changed)
			p.write("engine_test.go", "package demo\n\nimport \"testing\"\n\nfunc TestContractEngine(t *testing.T) {}\n")
			p.commit()
			p.movePin(test.changed)
			plan, err := registry.Plan(p.root, p.engine(), "hosted", "linux")
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.Scope(p.root, plan, Run{Trigger: "landing", Base: "HEAD~1"}); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(laneIDs(plan), "test-engine-contract"); got != test.planned {
				t.Errorf("test-engine-contract planned %v, want %v: %v", got, test.planned, laneIDs(plan))
			}
		})
	}
}

// Each lane a run keeps names the run's trigger and base, from which it selects its own tests.
func TestEachLaneARunKeepsNamesItsTriggerAndBase(t *testing.T) {
	registry := loadRegistry(t)
	root, plan := componentsPlan(t, registry)
	if err := registry.Scope(root, plan, Run{Trigger: "landing", Base: "HEAD~1"}); err != nil {
		t.Fatal(err)
	}
	for _, lane := range plan.Lanes {
		if lane.Trigger != "landing" || lane.Base != "HEAD~1" {
			t.Errorf("%s names trigger %q and base %q", lane.ID, lane.Trigger, lane.Base)
		}
	}
}

func TestScopePrunesAnUnreachedPartsModeProof(t *testing.T) {
	p := newImpactProject(t)
	marker := string(must(os.ReadFile(filepath.Join(p.root, ".keroack/project.toml"))))
	p.write(".keroack/project.toml", strings.Replace(marker, "modes = [\"contract\", \"heavy\", \"host\", \"e2e\", \"billable\", \"quarantine\"]\n", "", 1))
	p.commit()
	p.write("src/a.py", "x = 1\n")
	p.commit()
	plan, err := p.registry.Plan(p.root, infraRoot, "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	proved := func(id string) bool {
		proof, _ := registryFields(t, lane(plan, id))["mode_check"].(string)
		return proof != ""
	}
	if !proved("quality-engine") || !proved("quality-python") {
		t.Fatal("the whole plan did not prove both parts")
	}
	// Scope prunes a test-only entry; hooks and other commands independently retain one.
	lane(plan, "quality-engine").Commands = slices.Clone(lane(plan, "quality-engine").Sync)
	if err := p.registry.Scope(p.root, plan, Run{Trigger: "candidate", Base: "HEAD~1"}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(laneIDs(plan), "quality-engine") || !proved("quality-python") {
		t.Fatalf("an unreached proof survived, or the reached proof vanished: %v", laneIDs(plan))
	}
}

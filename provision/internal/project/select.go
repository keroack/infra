package project

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Stage is the tests a run's lanes run, by its trigger: a candidate's and a landing's, those
// their change reaches; a full suite's, every test.
type Stage string

const (
	StageMapped Stage = "mapped"
	StageFull   Stage = "full"
)

// policy reports whether the stage runs every test of a lane its plan keeps.
func (stage Stage) policy() (every bool, err error) {
	switch stage {
	case StageMapped:
		return false, nil
	case StageFull:
		return true, nil
	}
	return false, fmt.Errorf("stage %q is none of mapped and full", stage)
}

// LaneSelection is what a lane runs of its tests: Run, its test files from its path, nil for
// every test and empty for none; Record, the directory its recorder writes into where the
// family lacks the candidate tree's map, in the recording context Context; and Hooks, the
// pre-commit arguments naming the files its hooks run on.
type LaneSelection struct {
	Run             []string
	Record, Context string
	Hooks           []string
}

// None distinguishes a resolved empty selection from nil, which runs every test.
func (s *LaneSelection) None() bool {
	return s.Run != nil && len(s.Run) == 0
}

// CollectLane is the environment in which lane's test commands, every test file selected, list
// its test files natively into an emptied directory before it selects them at trigger: its
// toolchain's collection variable and the collection's directory, root, context, part and mode.
// It is none where the lane records no impact.
func (r *Registry) CollectLane(root string, lane Planned, trigger string) ([]string, error) {
	recorded, err := r.recorded(root, lane)
	if err != nil || recorded == nil {
		return nil, err
	}
	context, _, err := candidateContext(root)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(collectionDir(root, context), (&laneScope{component: lane.Component, mode: lane.Mode}).dir())
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return []string{recorded.rule.Collect, "KEROACK_IMPACT_COLLECTION_RECORD=" + dir, "KEROACK_IMPACT_ROOT=" + root,
		"KEROACK_IMPACT_CONTEXT=" + context, "KEROACK_IMPACT_COMPONENT=" + lane.Component, "KEROACK_IMPACT_MODE=" + lane.Mode}, nil
}

// recorded is lane's part where it records its impact in its mode, else nil.
func (r *Registry) recorded(root string, lane Planned) (*part, error) {
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(parts, func(part part) bool { return part.component == lane.Component })
	if len(lane.Tests) == 0 || index < 0 || !parts[index].rule.RecordsImpact || !slices.Contains(r.recordedModes(), lane.Mode) {
		return nil, nil
	}
	return &parts[index], nil
}

// Granted refuses a lane of a mode that asks for the grant without the user's.
func (r *Registry) Granted(lane Planned) error {
	if r.rule(lane.Mode).Grant && os.Getenv("KEROACK_BILLABLE_TESTS") != "1" {
		return fmt.Errorf("%s runs billable tests only with the user's grant (KEROACK_BILLABLE_TESTS is 1)", lane.ID)
	}
	return nil
}

// SelectLane selects lane's tests at trigger, from base: a stage that runs every test runs all
// of them, recording them as a run without a base does; else the lane runs what the change
// reaches, the test files its collection lists by a map covering its mode or the reached parts
// whole, or all of them without a base, and records where the family lacks the candidate tree's
// map. It reports the selection on stderr. A lane of a mode that asks for the grant runs only
// with the user's.
func (r *Registry) SelectLane(root, family string, lane Planned, trigger, base string, stderr io.Writer) (*LaneSelection, error) {
	if err := r.Granted(lane); err != nil {
		return nil, err
	}
	every, err := r.Stages[trigger].policy()
	if err != nil {
		return nil, err
	}
	// A full run runs every test as a run without a base does, which records the tree's full map.
	if every {
		base = ""
	}
	context, _, err := candidateContext(root)
	if err != nil {
		return nil, err
	}
	scope := &laneScope{lane.Component, lane.Mode}
	recorded, err := r.recorded(root, lane)
	if err != nil {
		return nil, err
	}
	selected := &LaneSelection{Context: context, Hooks: []string{"--from-ref", base, "--to-ref", "HEAD"}}
	if recorded != nil {
		planned, err := r.PlanImpact(root, family, every)
		if err != nil {
			return nil, err
		}
		// A run without a base runs every test, which records a full map too; a worktree other
		// than HEAD's records none, and says why.
		if !planned.Present && (!planned.Full || base == "") {
			differing, err := uncommitted(root)
			if err != nil {
				return nil, err
			}
			if len(differing) > 0 {
				fmt.Fprintf(stderr, "map not recorded (the worktree differs from HEAD: %s)\n", strings.Join(differing[:min(10, len(differing))], " "))
			} else {
				selected.Record = filepath.Join(root, ".cache", "impact", "record", context, scope.dir())
				if err := os.RemoveAll(selected.Record); err != nil {
					return nil, err
				}
			}
		}
	}
	if base == "" {
		selected.Hooks = []string{"--all-files"}
		return selected, nil
	}
	changes, err := Changes(root, base)
	if err != nil {
		return nil, err
	}
	_, selection, err := r.Select(root, base, changes, family, os.Getenv("KEROACK_IMPACT_MAP"), scope)
	if err != nil {
		return nil, err
	}
	chosen := selection.Parts[lane.Component]
	selected.Run = chosen.Units
	if recorded != nil && chosen.Units != nil {
		selected.Run = append([]string{}, chosen.Modes[lane.Mode]...)
	}
	// From the lane's path, slash-separated as the plan spells its entries' shares on every platform.
	for at, file := range selected.Run {
		selected.Run[at], _ = part{path: lane.Path}.within(file)
	}
	report := reported(selection)
	if selected.None() {
		report["empty_selection"] = map[string]string{"lane": lane.ID, "context": selected.Context}
	}
	summary, _ := json.Marshal(report)
	fmt.Fprintf(stderr, "selection %s\n", summary)
	return selected, nil
}

// dir is the scope's directory among its candidate's lanes', the project's own part's named _.
func (scope *laneScope) dir() string {
	return filepath.Join(strings.ReplaceAll("_"+scope.component, "/", "_"), scope.mode)
}

// reported is a selection as a quick check reports it, which a coordinator counts: its scope,
// counts, units and reason, the map it read (its tree's first 12 characters) and how far, its
// uncounted parts and new units, the files a map selected, and the pin move it saw.
func reported(selection *Selection) map[string]any {
	report := map[string]any{"scope": "mapped_tests", "selected": selection.Selected, "total": selection.Total,
		"units": selection.Units, "why": selection.Why, "map": nil, "drift": nil, "uncounted": selection.Uncounted,
		"new": selection.New}
	if selection.Map != nil {
		report["map"], report["drift"] = selection.Map.Tree[:min(12, len(selection.Map.Tree))], selection.Map.Drift
	}
	if selection.Why == "map" {
		files := []string{}
		for _, part := range slices.Sorted(maps.Keys(selection.Parts)) {
			files = append(files, selection.Parts[part].Units...)
		}
		report["files"] = files
	}
	if selection.Pin != nil {
		report["pin"] = selection.Pin
	}
	return report
}

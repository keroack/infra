package project

import (
	"fmt"
	"maps"
	"slices"
)

// Run is what a run asks of its plan: the trigger it runs at, the base its change starts from,
// a lane it runs alone, the user's grant and the caller's budget for what the grant runs.
type Run struct {
	Trigger, Base, Lane string
	Granted             bool
	Budget              string
}

// Scope keeps the lanes run runs of plan: the lane it names alone; else those whose mode the
// modes table schedules at its trigger, or at the user's grant, each lane that only syncs and
// tests where the change since its base reaches its part (every part when Git cannot read the
// base, and at a full stage), or whose tests its map selects and records, and,
// without the grant, no lane of a mode that asks for it, which plan names as grant only. Such a
// lane spends within the caller's budget.
func (r *Registry) Scope(root string, plan *Plan, run Run) error {
	if run.Trigger == "grant" || !slices.ContainsFunc(r.Modes, func(mode ModeRule) bool { return slices.Contains(mode.Triggers, run.Trigger) }) {
		return fmt.Errorf("unknown trigger: %s", run.Trigger)
	}
	if run.Lane != "" {
		plan.Lanes = slices.DeleteFunc(plan.Lanes, func(lane Planned) bool { return lane.ID != run.Lane })
		if len(plan.Lanes) == 0 {
			return fmt.Errorf("no lane %s is planned here", run.Lane)
		}
	} else {
		plan.Lanes = slices.DeleteFunc(plan.Lanes, func(lane Planned) bool {
			return !slices.Contains(lane.Triggers, run.Trigger) && !(run.Granted && slices.Contains(lane.Triggers, "grant"))
		})
		if reached, ok := r.reachedFrom(root, run.Base); ok && r.Stages[run.Trigger] != StageFull {
			plan.Lanes = slices.DeleteFunc(plan.Lanes, func(lane Planned) bool {
				mapped := lane.toolchain.Tests != nil && lane.toolchain.Tests.RecordsImpact && slices.Contains(r.recordedModes(), lane.Mode)
				return slices.Equal(lane.Commands, lane.Sync) && !mapped && !slices.Contains(reached, lane.Component)
			})
		}
		if !run.Granted {
			for _, lane := range plan.Lanes {
				if r.rule(lane.Mode).Grant {
					plan.GrantOnly = append(plan.GrantOnly, lane.ID)
				}
			}
			plan.Lanes = slices.DeleteFunc(plan.Lanes, func(lane Planned) bool { return r.rule(lane.Mode).Grant })
		}
	}
	for index, lane := range plan.Lanes {
		plan.Lanes[index].Trigger, plan.Lanes[index].Base = run.Trigger, run.Base
		if plan.Execution != "" {
			plan.Lanes[index].Execution = plan.Execution
		}
		if r.rule(lane.Mode).Grant && run.Budget != "" {
			plan.Lanes[index].Env = maps.Clone(lane.Env)
			if plan.Lanes[index].Env == nil {
				plan.Lanes[index].Env = map[string]string{}
			}
			plan.Lanes[index].Env["KEROACK_BILLABLE_BUDGET_USD"] = run.Budget
		}
	}
	return nil
}

// reachedFrom names the parts the change since base reaches, as a selection does, and whether
// Git could read base.
func (r *Registry) reachedFrom(root, base string) ([]string, bool) {
	if base == "" {
		return nil, false
	}
	changes, err := Changes(root, base)
	if err != nil {
		return nil, false
	}
	_, _, reached, err := r.reaching(root, changes, r.recordedModes())
	return reached, err == nil
}

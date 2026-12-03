package engine

import (
	"fmt"

	"github.com/keroack/infra/provision/internal/catalog"
)

type PlannedPackage struct {
	PackageID     string              `json:"package"`
	Version       string              `json:"version"`
	State         ProbeState          `json:"state"`
	Detail        string              `json:"detail,omitempty"`
	Mutation      bool                `json:"mutation"`
	Root          string              `json:"root,omitempty"`
	Requirements  catalog.Requirement `json:"requirements"`
	Prerequisites []string            `json:"prerequisites"`
}

type Plan struct {
	Schema            int              `json:"schema"`
	CatalogSHA256     string           `json:"catalog_sha256"`
	Platform          string           `json:"platform"`
	Capabilities      []string         `json:"capabilities"`
	SelectionIdentity string           `json:"selection_identity"`
	Selection         string           `json:"selection"`
	Packages          []PlannedPackage `json:"packages"`
	Blocked           bool             `json:"blocked"`
}

type PlanningRuntime interface {
	PlanPackage(catalog.Package, string, map[string]string, ProbeResult) (PlannedPackage, error)
}

func (e *Engine) Plan(command Request) (Plan, error) {
	if command.Action != ActionPlan {
		return Plan{}, fmt.Errorf("plan requires the plan action")
	}
	selection, err := e.ResolveSelection(command)
	if err != nil {
		return Plan{}, err
	}
	if err := e.admitPackages(selection.Packages); err != nil {
		return Plan{}, err
	}
	roots, err := e.Runtime.ResolveRoots(selection.Packages, e.Platform, command.Roots)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Schema: 2, CatalogSHA256: e.Catalog.Digest, Platform: e.Platform, Selection: command.Selection, Capabilities: selection.Capabilities, SelectionIdentity: selection.Identity, Packages: []PlannedPackage{}}
	for _, pkg := range selection.Packages {
		probe := e.Runtime.Probe(pkg, e.Platform, roots)
		item := PlannedPackage{PackageID: pkg.ID, State: probe.State, Detail: probe.Detail, Requirements: pkg.Requirements[e.Platform], Prerequisites: []string{}}
		if provider, ok := e.Runtime.(PlanningRuntime); ok {
			item, err = provider.PlanPackage(pkg, e.Platform, roots, probe)
			if err != nil {
				return Plan{}, fmt.Errorf("%s: %w", pkg.ID, err)
			}
		}
		if pin := pkg.EffectivePin(e.Platform); pin != nil {
			item.Version = *pin
		} else {
			item.Version = pkg.Baselines[e.Platform]
		}
		item.Mutation = probe.State != ProbeReady || (command.RequestedVersion != nil && pkg.ID == selection.SelectedPackageID && pkg.VersionArguments[e.Platform] == "observational-request")
		if !item.Mutation {
			item.Requirements = catalog.Requirement{Privilege: "none"}
			item.Prerequisites = []string{}
		}
		if probe.State == ProbeBlocked {
			plan.Blocked = true
		}
		plan.Packages = append(plan.Packages, item)
	}
	return plan, nil
}

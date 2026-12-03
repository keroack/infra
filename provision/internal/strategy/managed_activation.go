package strategy

import (
	"fmt"

	"github.com/keroack/infra/provision/internal/catalog"
)

func runtimeAdmission(pkg catalog.Package, platformID, policy string) error {
	if !pkg.ValidRuntimePolicy(platformID) {
		return fmt.Errorf("unsupported catalog %s policy", policy)
	}
	return activationRuntimeError(pkg.PlatformBindings[platformID].EnvironmentActivation)
}

// Catalog recognition does not authorize managed-command execution or publication.
func activationRuntimeError(activation catalog.ActivationID) error {
	if activation == catalog.ActivationManagedCommand {
		return fmt.Errorf("managed-command activation is inactive")
	}
	return nil
}

func (p *Production) AdmitPackages(packages []catalog.Package, platformID string) error {
	for _, pkg := range packages {
		if err := runtimeAdmission(pkg, platformID, "runtime"); err != nil {
			return fmt.Errorf("%s: %w", pkg.ID, err)
		}
	}
	return nil
}

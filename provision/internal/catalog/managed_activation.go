package catalog

var managedCommandProbes = map[string]ProbeKind{
	"sccache": ProbeFileIdentity,
	"act":     ProbeCommandVersion,
}

func (p Package) validActivationPolicy(binding PlatformBinding) bool {
	if !validActivation(binding.EnvironmentActivation) {
		return false
	}
	if binding.EnvironmentActivation != ActivationManagedCommand {
		return true
	}
	probe, ok := managedCommandProbes[p.ID]
	return ok && p.Strategy == StrategyDirectArchive && p.Probe.Kind == probe &&
		binding.Backend == BackendManagedDirect && p.RootUnit != nil && *p.RootUnit == p.ID
}

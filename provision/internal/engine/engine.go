package engine

import (
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

type ProbeState string

const (
	ProbeReady    ProbeState = "ready"
	ProbeAbsent   ProbeState = "absent"
	ProbeMismatch ProbeState = "mismatch"
	ProbeBlocked  ProbeState = "blocked"
)

type ProbeResult struct {
	PackageID string
	State     ProbeState
	Detail    string
}

type InstallResult struct {
	PackageID              string
	Installed              bool
	Blocked                bool
	Detail                 string
	RebootRequired         bool
	SessionRefreshRequired bool
}

type Runtime interface {
	ResolveRoots(packages []catalog.Package, platformID string, roots map[string]string) (map[string]string, error)
	Preflight(packages []catalog.Package, platformID string, roots map[string]string) error
	Probe(pkg catalog.Package, platformID string, roots map[string]string) ProbeResult
	Install(pkg catalog.Package, platformID string, requestedVersion *string, roots map[string]string) InstallResult
	PublishEnv(pkg catalog.Package, platformID string, roots map[string]string) error
}

type Summary struct {
	Failures               int
	RebootRequired         bool
	SessionRefreshRequired bool
	Probed                 []ProbeResult
	Installed              []string
	Published              []string
}

type Action string

const (
	ActionInstall Action = "install"
	ActionVerify  Action = "verify"
	ActionEnv     Action = "env"
	ActionPlan    Action = "plan"
)

type Environment struct {
	Variables      map[string]string `json:"variables"`
	Paths          []string          `json:"paths"`
	WatchFiles     []string          `json:"watch_files"`
	Error          string            `json:"error,omitempty"`
	ManagedSccache *ManagedSccache   `json:"managed_sccache,omitempty"`
}

type SccacheState string

const (
	ManagedSccacheSchema        = 1
	SccacheAttachOnlyVariable   = "KEROACK_SCCACHE_ATTACH_ONLY"
	SccachePrepareGuardedOption = "--prepare-guarded"
)

const (
	SccacheNone    SccacheState = "none"
	SccacheManaged SccacheState = "managed"
)

// A nil report is unsupported or unknown; none is an explicit native admission.
// The managed report is captured with activation, before any guarded preparation.
type ManagedSccache struct {
	Schema              int               `json:"schema"`
	State               SccacheState      `json:"state"`
	Ensure              []string          `json:"ensure,omitempty"`
	CompilerEnvironment [][2]string       `json:"compiler_environment,omitempty"`
	Bindings            map[string]string `json:"bindings,omitempty"`
	Path                string            `json:"path,omitempty"`
}

type EnvironmentRuntime interface {
	Environment(packages []catalog.Package, platformID string, roots map[string]string) (Environment, error)
	EnvironmentFailure(platformID string, cause error) (Environment, error)
}

type SelectionKind string

const (
	SelectionPackage      SelectionKind = "package"
	SelectionPackageID    SelectionKind = "package-id"
	SelectionCapabilities SelectionKind = "capabilities"
	SelectionAll          SelectionKind = "all"
)

type Request struct {
	Action        Action
	SelectionKind SelectionKind
	Selection     string
	Capabilities  []string
	// Provided are the capabilities the machine provides itself, whose suppliers all leaves
	// out (the machine configuration's provision.host).
	Provided                 []string
	RequestedVersion         *string
	Roots                    map[string]string
	Format                   string
	Elevation                string
	RepairExtractionMetadata bool
	FreshFrozenFlutter       bool
	RequireReady             bool
	RunnerCommandFiles       bool
}

// Environment is the activation of the platform's packages the capabilities select, every one's
// where they name none.
func (e *Engine) Environment(capabilities ...string) (Environment, error) {
	if e.Catalog.CommandRestriction != catalog.CommandsOrdinary {
		return Environment{}, fmt.Errorf("catalogue is restricted to %s", e.Catalog.CommandRestriction)
	}
	provider, ok := e.Runtime.(EnvironmentRuntime)
	if !ok {
		return Environment{}, fmt.Errorf("runtime does not support environment output")
	}
	var packages []catalog.Package
	if len(capabilities) > 0 {
		selection, err := e.ResolveSelection(Request{Action: ActionPlan, SelectionKind: SelectionCapabilities, Capabilities: capabilities})
		if err != nil {
			return Environment{}, err
		}
		packages = selection.Packages
	} else {
		ids := make([]string, 0, len(e.Catalog.Packages))
		for id, pkg := range e.Catalog.Packages {
			if _, supported := pkg.PlatformBindings[e.Platform]; supported {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			packages = append(packages, e.Catalog.Packages[id])
		}
	}
	roots, err := e.Runtime.ResolveRoots(packages, e.Platform, nil)
	if err != nil {
		return provider.EnvironmentFailure(e.Platform, err)
	}
	return provider.Environment(packages, e.Platform, roots)
}

type ResolvedSelection struct {
	Packages          []catalog.Package
	SelectedPackageID string
	Capabilities      []string
	Identity          string
}

type Engine struct {
	Catalog  *catalog.Catalog
	Platform string
	Runtime  Runtime
	Stderr   io.Writer
}

// AdmissionRuntime refuses unsupported selections without host work or mutation.
type AdmissionRuntime interface {
	AdmitPackages([]catalog.Package, string) error
}

func (e *Engine) admitPackages(packages []catalog.Package) error {
	if runtime, ok := e.Runtime.(AdmissionRuntime); ok {
		return runtime.AdmitPackages(packages, e.Platform)
	}
	return nil
}

type InstallSessionRuntime interface {
	BeginInstall(Request) (func() error, error)
}

type InstallCompletionRuntime interface {
	CompleteInstall(catalog.Package, string, bool) error
}

// CommittedRunnerPublicationError adds the shared publication outcome to a later failure.
type CommittedRunnerPublicationError struct{ Cause error }

func (e *CommittedRunnerPublicationError) Error() string {
	return "package publication durably committed and all requested runner appends completed. " + e.Cause.Error()
}

func (e *CommittedRunnerPublicationError) Unwrap() error { return e.Cause }

type ExtractionMetadataRuntime interface {
	RepairExtractionMetadata(catalog.Package, string, map[string]string) InstallResult
}

func (e *Engine) completeInstall(pkg catalog.Package, success bool, publicationErr error, summary *Summary) {
	if runtime, ok := e.Runtime.(InstallCompletionRuntime); ok {
		if err := runtime.CompleteInstall(pkg, e.Platform, success); err != nil {
			if cleanup, ok := err.(*CommittedRunnerPublicationError); ok {
				if _, reported := errors.AsType[*CommittedRunnerPublicationError](publicationErr); reported {
					err = cleanup.Cause
				}
			}
			summary.Failures++
			e.write(fmt.Sprintf("replacement: %s %v\n", pkg.ID, err))
		}
	}
}

func (e *Engine) Execute(command Request) (Summary, error) {
	selection, err := e.ResolveSelection(command)
	if err != nil {
		return Summary{}, err
	}
	if err := e.admitPackages(selection.Packages); err != nil {
		return Summary{}, err
	}
	if command.Action == ActionInstall {
		if runtime, ok := e.Runtime.(InstallSessionRuntime); ok {
			release, err := runtime.BeginInstall(command)
			if err != nil {
				return Summary{}, err
			}
			summary, err := e.execute(command)
			return summary, errors.Join(err, release())
		}
	}
	if command.RequireReady {
		return Summary{}, fmt.Errorf("require-ready installation requires an installation session runtime")
	}
	if command.FreshFrozenFlutter {
		return Summary{}, fmt.Errorf("frozen Flutter fresh installation requires an installation session runtime")
	}
	return e.execute(command)
}

func (e *Engine) execute(command Request) (Summary, error) {
	if command.Action != ActionInstall && command.Action != ActionVerify {
		return Summary{}, fmt.Errorf("action %s cannot execute installations", command.Action)
	}
	selection, err := e.ResolveSelection(command)
	if err != nil {
		return Summary{}, err
	}
	packages := selection.Packages
	command.Roots, err = e.Runtime.ResolveRoots(packages, e.Platform, command.Roots)
	if err != nil {
		return Summary{}, err
	}
	summary := Summary{}
	for _, pkg := range packages {
		probe := e.Runtime.Probe(pkg, e.Platform, command.Roots)
		summary.Probed = append(summary.Probed, probe)
		if command.Action == ActionVerify {
			if probe.State != ProbeReady {
				summary.Failures++
				e.write(fmt.Sprintf("verify-failed: %s %s\n", pkg.ID, probe.Detail))
			}
			continue
		}
		if command.RequireReady && probe.State != ProbeReady {
			summary.Failures++
			e.write(fmt.Sprintf("blocked: require-ready needs ready package %s: %s\n", pkg.ID, probe.Detail))
		} else if probe.State == ProbeBlocked {
			summary.Failures++
			e.write(fmt.Sprintf("blocked: %s %s\n", pkg.ID, probe.Detail))
		} else if command.FreshFrozenFlutter && ((pkg.ID != selection.SelectedPackageID && probe.State != ProbeReady) || (pkg.ID == selection.SelectedPackageID && probe.State != ProbeAbsent)) {
			summary.Failures++
			e.write(fmt.Sprintf("blocked: frozen Flutter fresh installation requires absent Flutter and ready dependencies: %s\n", pkg.ID))
		} else if command.RepairExtractionMetadata && probe.State != ProbeReady {
			summary.Failures++
			e.write(fmt.Sprintf("blocked: extraction metadata repair requires ready package %s\n", pkg.ID))
		}
	}
	if command.Action == ActionVerify || summary.Failures != 0 {
		return summary, nil
	}
	needsInstall := func(pkg catalog.Package, probe ProbeResult) bool {
		return command.RepairExtractionMetadata && pkg.ID == selection.SelectedPackageID || probe.State != ProbeReady || (command.RequestedVersion != nil && pkg.ID == selection.SelectedPackageID && pkg.VersionArguments[e.Platform] == "observational-request")
	}
	var mutations []catalog.Package
	for index, pkg := range packages {
		if needsInstall(pkg, summary.Probed[index]) {
			mutations = append(mutations, pkg)
		}
	}
	if len(mutations) > 0 {
		if err := e.Runtime.Preflight(mutations, e.Platform, command.Roots); err != nil {
			summary.Failures++
			e.write(fmt.Sprintf("blocked: preflight %v\n", err))
			return summary, nil
		}
	}
	for index, pkg := range packages {
		if (command.RepairExtractionMetadata || command.FreshFrozenFlutter) && pkg.ID != selection.SelectedPackageID {
			continue
		}
		if !needsInstall(pkg, summary.Probed[index]) {
			e.publish(pkg, command, &summary)
			if summary.Failures != 0 {
				return summary, nil
			}
			continue
		}
		var requestedVersion *string
		if pkg.ID == selection.SelectedPackageID {
			requestedVersion = command.RequestedVersion
		}
		var result InstallResult
		if command.RepairExtractionMetadata {
			provider, ok := e.Runtime.(ExtractionMetadataRuntime)
			if !ok {
				return summary, fmt.Errorf("runtime does not support extraction metadata repair")
			}
			result = provider.RepairExtractionMetadata(pkg, e.Platform, command.Roots)
		} else {
			result = e.Runtime.Install(pkg, e.Platform, requestedVersion, command.Roots)
		}
		if result.RebootRequired {
			summary.RebootRequired = true
		}
		if result.SessionRefreshRequired {
			summary.SessionRefreshRequired = true
		}
		if result.Blocked || !result.Installed {
			summary.Failures++
			e.write(fmt.Sprintf("blocked: %s %s\n", pkg.ID, result.Detail))
			e.completeInstall(pkg, false, nil, &summary)
			return summary, nil
		}
		summary.Installed = append(summary.Installed, pkg.ID)
		if result.RebootRequired || result.SessionRefreshRequired {
			if result.Detail != "" {
				detail := result.Detail
				if len(detail) > 4096 {
					detail = strings.ToValidUTF8(detail[:4096], "") + " [truncated]"
				}
				e.write(fmt.Sprintf("handoff: %s %s\n", pkg.ID, detail))
			}
			return summary, nil
		}
		after := e.Runtime.Probe(pkg, e.Platform, command.Roots)
		summary.Probed = append(summary.Probed, after)
		if after.State != ProbeReady {
			summary.Failures++
			e.write(fmt.Sprintf("verify-failed: %s after install %s\n", pkg.ID, after.Detail))
			e.completeInstall(pkg, false, nil, &summary)
			return summary, nil
		}
		publicationErr := e.publish(pkg, command, &summary)
		e.completeInstall(pkg, summary.Failures == 0, publicationErr, &summary)
		if summary.Failures != 0 {
			return summary, nil
		}
	}
	return summary, nil
}

func (e *Engine) publish(pkg catalog.Package, command Request, summary *Summary) error {
	if err := e.Runtime.PublishEnv(pkg, e.Platform, command.Roots); err != nil {
		summary.Failures++
		e.write(fmt.Sprintf("environment: %s %v\n", pkg.ID, err))
		return err
	}
	summary.Published = append(summary.Published, pkg.ID)
	return nil
}

func (e *Engine) ResolveSelection(command Request) (ResolvedSelection, error) {
	if command.RequireReady && (command.Action != ActionInstall || command.RequestedVersion != nil || command.RepairExtractionMetadata || command.FreshFrozenFlutter) {
		return ResolvedSelection{}, fmt.Errorf("require-ready requires install without a version, repair, or fresh installation")
	}
	switch e.Catalog.CommandRestriction {
	case catalog.CommandsOrdinary:
	case catalog.CommandsExtractionRepairOnly:
		if !command.RepairExtractionMetadata {
			return ResolvedSelection{}, fmt.Errorf("catalogue is restricted to extraction metadata repair")
		}
	case catalog.CommandsFrozenFlutterFreshOnly:
		if !command.FreshFrozenFlutter {
			return ResolvedSelection{}, fmt.Errorf("catalogue is restricted to frozen Flutter fresh installation")
		}
	default:
		return ResolvedSelection{}, fmt.Errorf("unknown catalogue command restriction")
	}
	if command.FreshFrozenFlutter {
		root := command.Roots["flutter"]
		if e.Platform != "linux-x64" || command.Action != ActionInstall || command.SelectionKind != SelectionPackage || command.Selection != "flutter" || command.RequestedVersion != nil || len(command.Capabilities) != 0 || len(command.Provided) != 0 || command.RepairExtractionMetadata || command.Elevation != "never" || command.Format != "" || len(command.Roots) != 1 || !path.IsAbs(root) || path.Clean(root) != root || root == "/" || strings.Contains(root, "..") || strings.ContainsAny(root, "\x00\n\r;&|`$<>:") {
			return ResolvedSelection{}, fmt.Errorf("frozen Flutter fresh installation requires install flutter --root flutter=ABSOLUTE_PATH --elevation never on linux-x64")
		}
		if err := e.Catalog.ValidateFrozenFlutterFreshInstall(); err != nil {
			return ResolvedSelection{}, err
		}
	}
	if command.RepairExtractionMetadata && (command.Action != ActionInstall || command.SelectionKind != SelectionPackage || command.RequestedVersion != nil) {
		return ResolvedSelection{}, fmt.Errorf("extraction metadata repair requires install with one explicit package and no version")
	}
	if command.Action != ActionInstall && command.Action != ActionVerify && command.Action != ActionPlan {
		return ResolvedSelection{}, fmt.Errorf("unknown action: %s", command.Action)
	}
	if _, ok := e.Catalog.Platforms[e.Platform]; !ok {
		return ResolvedSelection{}, fmt.Errorf("unknown platform: %s", e.Platform)
	}
	if command.Selection == "" && command.SelectionKind != SelectionCapabilities {
		return ResolvedSelection{}, fmt.Errorf("selection is required")
	}
	if len(command.Capabilities) != 0 && command.SelectionKind != SelectionCapabilities {
		return ResolvedSelection{}, fmt.Errorf("capabilities cannot be combined with a package, version, or all")
	}
	var ids []string
	capabilities := []string{}
	identity := string(command.SelectionKind) + ":" + command.Selection
	selectedPackageID := ""
	switch command.SelectionKind {
	case SelectionAll:
		if command.Selection != "all" {
			return ResolvedSelection{}, fmt.Errorf("unknown all selection: %s", command.Selection)
		}
		if command.RequestedVersion != nil {
			return ResolvedSelection{}, fmt.Errorf("a version applies to a single package: %s", *command.RequestedVersion)
		}
		// Every package the platform has, but the suppliers of what the machine provides itself.
		provided := map[string]bool{}
		for _, capabilityID := range command.Provided {
			capability, ok := e.Catalog.Capabilities[capabilityID]
			if !ok {
				return ResolvedSelection{}, fmt.Errorf("unknown capability the machine provides: %s", capabilityID)
			}
			provided[capability.Supplier] = true
		}
		for id, pkg := range e.Catalog.Packages {
			if slices.Contains(pkg.Platforms, e.Platform) && !provided[id] {
				ids = append(ids, id)
			}
		}
		if len(command.Provided) != 0 {
			identity += ";provided:" + strings.Join(canonicalCapabilities(command.Provided), ",")
		}
	case SelectionCapabilities:
		if command.RequestedVersion != nil {
			return ResolvedSelection{}, fmt.Errorf("a version applies to a single package: %s", *command.RequestedVersion)
		}
		if command.Selection != "" {
			return ResolvedSelection{}, fmt.Errorf("capabilities cannot be combined with a package or all")
		}
		capabilities = canonicalCapabilities(command.Capabilities)
		for _, capabilityID := range capabilities {
			capability, ok := e.Catalog.Capabilities[capabilityID]
			if !ok {
				return ResolvedSelection{}, fmt.Errorf("unknown capability: %s", capabilityID)
			}
			supplier, ok := e.Catalog.Packages[capability.Supplier]
			if !ok {
				return ResolvedSelection{}, fmt.Errorf("unknown capability supplier: %s", capability.Supplier)
			}
			if !slices.Contains(supplier.Platforms, e.Platform) {
				return ResolvedSelection{}, fmt.Errorf("capability %s requires package %s, which is unavailable on %s", capabilityID, supplier.ID, e.Platform)
			}
			ids = append(ids, supplier.ID)
		}
		identity = "capabilities:" + strings.Join(capabilities, ",")
	case SelectionPackage:
		pkg, resolveErr := e.Catalog.ResolveSelectionName(command.Selection, e.Platform)
		if resolveErr != nil {
			return ResolvedSelection{}, fmt.Errorf("unknown package: %s", command.Selection)
		}
		argument, argumentErr := pkg.EffectiveVersionArgument(e.Platform)
		if argumentErr != nil {
			return ResolvedSelection{}, argumentErr
		}
		if command.RequestedVersion != nil {
			if command.Action == ActionVerify {
				return ResolvedSelection{}, fmt.Errorf("unexpected argument: %s", *command.RequestedVersion)
			}
			if !catalog.ValidVersionToken(*command.RequestedVersion) {
				return ResolvedSelection{}, fmt.Errorf("invalid version: %s", *command.RequestedVersion)
			}
			if argument == "none" {
				return ResolvedSelection{}, fmt.Errorf("%s takes no version", command.Selection)
			}
			if argument == "exact-pin" && (pkg.EffectivePin(e.Platform) == nil || *command.RequestedVersion != *pkg.EffectivePin(e.Platform)) {
				expected := "no cataloged version"
				if pin := pkg.EffectivePin(e.Platform); pin != nil {
					expected = *pin
				}
				return ResolvedSelection{}, fmt.Errorf("%s accepts only the catalog version: %s", command.Selection, expected)
			}
		}
		selectedPackageID = pkg.ID
		ids = append(ids, pkg.ID)
	case SelectionPackageID:
		if command.RequestedVersion != nil {
			return ResolvedSelection{}, fmt.Errorf("a version requires a direct package selection")
		}
		pkg, ok := e.Catalog.Packages[command.Selection]
		if !ok {
			return ResolvedSelection{}, fmt.Errorf("unknown package: %s", command.Selection)
		}
		selectedPackageID = pkg.ID
		ids = append(ids, pkg.ID)
	default:
		return ResolvedSelection{}, fmt.Errorf("unknown selection kind: %s", command.SelectionKind)
	}
	if len(ids) == 0 {
		return ResolvedSelection{}, fmt.Errorf("selection packages must be non-empty")
	}
	if command.RepairExtractionMetadata {
		pkg := e.Catalog.Packages[selectedPackageID]
		if command.Selection != pkg.ID || pkg.Strategy != catalog.StrategyDirectArchive || pkg.RootUnit == nil || len(pkg.CompanionRoots[e.Platform]) != 0 || len(command.Roots) != 1 || command.Roots[*pkg.RootUnit] == "" {
			return ResolvedSelection{}, fmt.Errorf("extraction metadata repair requires one direct-archive package and its explicit --root")
		}
	}
	sort.Strings(ids)
	packages, err := e.Catalog.TopologicalPackages(ids)
	if err != nil {
		return ResolvedSelection{}, err
	}
	units := map[string]bool{}
	for _, pkg := range packages {
		if !slices.Contains(pkg.Platforms, e.Platform) {
			return ResolvedSelection{}, fmt.Errorf("package %s is unavailable on %s", pkg.ID, e.Platform)
		}
		if pkg.RootUnit != nil {
			units[*pkg.RootUnit] = true
		}
		for _, unit := range pkg.CompanionRoots[e.Platform] {
			units[unit] = true
		}
	}
	for unit := range command.Roots {
		spec, known := e.Catalog.RootUnits[unit]
		if !known || !spec.Override {
			return ResolvedSelection{}, fmt.Errorf("unknown install unit: %s", unit)
		}
		if !units[unit] {
			return ResolvedSelection{}, fmt.Errorf("root override is outside the selected packages: %s", unit)
		}
	}
	return ResolvedSelection{Packages: packages, SelectedPackageID: selectedPackageID, Capabilities: capabilities, Identity: identity}, nil
}

func canonicalCapabilities(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func (e *Engine) write(text string) {
	if e.Stderr == nil {
		return
	}
	_, _ = io.WriteString(e.Stderr, text)
}

type RecordingRuntime struct {
	Probes          []string
	Installs        []string
	Publications    []string
	SeenRoots       []map[string]string
	ProbeStates     map[string]ProbeState
	InstallBlocked  map[string]bool
	EnvironmentOut  Environment
	EnvironmentErr  error
	EnvironmentIDs  []string
	ResolveRootsErr error
	FailureOut      Environment
	FailureErr      error
}

func (r *RecordingRuntime) EnvironmentFailure(_ string, cause error) (Environment, error) {
	if r.FailureOut.Error == "" {
		r.FailureOut.Error = cause.Error()
	}
	return r.FailureOut, r.FailureErr
}

func (r *RecordingRuntime) Environment(packages []catalog.Package, _ string, _ map[string]string) (Environment, error) {
	for _, pkg := range packages {
		r.EnvironmentIDs = append(r.EnvironmentIDs, pkg.ID)
	}
	return r.EnvironmentOut, r.EnvironmentErr
}

func NewRecordingRuntime() *RecordingRuntime {
	return &RecordingRuntime{
		ProbeStates:    map[string]ProbeState{},
		InstallBlocked: map[string]bool{},
	}
}

func (r *RecordingRuntime) Probe(pkg catalog.Package, platformID string, roots map[string]string) ProbeResult {
	r.Probes = append(r.Probes, pkg.ID)
	state := r.ProbeStates[pkg.ID]
	if state == "" {
		state = ProbeAbsent
	}
	return ProbeResult{PackageID: pkg.ID, State: state, Detail: string(state)}
}

func (r *RecordingRuntime) Install(pkg catalog.Package, platformID string, requestedVersion *string, roots map[string]string) InstallResult {
	r.Installs = append(r.Installs, pkg.ID)
	r.SeenRoots = append(r.SeenRoots, copyRoots(roots))
	if r.InstallBlocked[pkg.ID] {
		return InstallResult{PackageID: pkg.ID, Blocked: true, Detail: "blocked"}
	}
	r.ProbeStates[pkg.ID] = ProbeReady
	return InstallResult{PackageID: pkg.ID, Installed: true, Detail: "installed"}
}

func (r *RecordingRuntime) PublishEnv(pkg catalog.Package, platformID string, roots map[string]string) error {
	r.Publications = append(r.Publications, pkg.ID)
	return nil
}

func copyRoots(roots map[string]string) map[string]string {
	if len(roots) == 0 {
		return nil
	}
	out := make(map[string]string, len(roots))
	for key, value := range roots {
		out[key] = value
	}
	return out
}

func (r *RecordingRuntime) Preflight(packages []catalog.Package, platformID string, roots map[string]string) error {
	return nil
}

func (r *RecordingRuntime) ResolveRoots(_ []catalog.Package, _ string, roots map[string]string) (map[string]string, error) {
	if r.ResolveRootsErr != nil {
		return nil, r.ResolveRootsErr
	}
	return copyRoots(roots), nil
}

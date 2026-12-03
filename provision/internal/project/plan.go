package project

import (
	"bytes"
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
)

//go:embed plan.schema.json
var planSchema []byte

func PlanSchema() []byte { return planSchema }

// Plan is everything a repository's development, local CI and hosted CI run, for one
// execution scope: hosted runners, act on this machine, this host, or an estate runner set.
type Plan struct {
	Schema int `json:"schema"`
	// Preview marks a plan without a pin, outside a Git checkout or without a gitlink: no job runs
	// its lanes.
	Preview       bool              `json:"preview,omitempty"`
	Name          string            `json:"name"`
	Execution     string            `json:"execution"`
	Host          string            `json:"host"`
	Stubs         []string          `json:"stubs"`
	Shared        []string          `json:"shared"`
	Templates     map[string]string `json:"templates"`
	Commands      Commands          `json:"commands"`
	Requires      []string          `json:"requires"`
	Platforms     []string          `json:"platforms"`
	Development   Development       `json:"development"`
	Sync          []string          `json:"sync"`
	Warm          []Step            `json:"warm"`
	Doctor        []Step            `json:"doctor"`
	Lanes         []Planned         `json:"lanes"`
	Deferred      []string          `json:"deferred"`
	ExpectedLanes int               `json:"expected_lanes"`
	MaxParallel   int               `json:"max_parallel"`
	TestFirst     *TestFirst        `json:"test_first,omitempty"`
	RecordsImpact bool              `json:"records_impact"`
	// ArtifactServer: this Infra's git act passes a nonempty KEROACK_ARTIFACT_SERVER_PATH to act as
	// --artifact-server-path. A plan without it comes from an Infra whose act runs record none.
	ArtifactServer bool     `json:"artifact_server"`
	GrantOnly      []string `json:"grant_only,omitempty"`
}

// TestFirst names, from the root, a change's tests and its code, for a coordinator that classes
// a change's paths itself: each part's globs, the deepest part's first.
type TestFirst struct {
	Tests []string `json:"tests"`
	Code  []string `json:"code"`
}

// sameDirectory reports whether two paths name one directory.
func sameDirectory(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// Commands are what a coordinator runs for the project, its own policy deciding when: the fix,
// given test files (named after the command), and local CI, which gates a candidate and records
// its impact map. Each lane names its own.
type Commands struct {
	Fix  string `json:"fix"`
	Test string `json:"test"`
	CI   string `json:"ci"`
	// Jobs are local CI by workflow job, each job its lanes run through act in.
	Jobs map[string]string `json:"jobs"`
}

type Development struct {
	Capabilities []string `json:"capabilities"`
	Notes        []string `json:"notes"`
}

type Step struct {
	Path string `json:"path"`
	What string `json:"what,omitempty"`
	Run  string `json:"run"`
}

// Planned is one lane: its commands, which start with its part's sync, then its tests in its
// mode. Light tests run with the network off; each other mode's run in
// lanes of their own. The
// mode's triggers select the lane, and a lane that does not block fails without failing the
// checks. Run runs it through act, as CI runs the lane, or natively where act cannot.
type Planned struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Runner       string            `json:"runner"`
	Timeout      int               `json:"timeout"`
	Capabilities []string          `json:"capabilities"`
	Platform     string            `json:"platform,omitempty"`
	Component    string            `json:"component,omitempty"`
	Path         string            `json:"path"`
	Env          map[string]string `json:"env,omitempty"`
	Mode         string            `json:"mode"`
	Sync         []string          `json:"sync"`
	Triggers     []string          `json:"triggers"`
	Blocking     bool              `json:"blocking"`
	Run          string            `json:"run"`
	Commands     []string          `json:"commands"`
	Tests        []string          `json:"tests"`
	ModeCheck    string            `json:"mode_check,omitempty"`
	Report       string            `json:"report,omitempty"`
	NoTestsExit  int               `json:"no_tests_exit,omitempty"`
	Confine      *Confinement      `json:"confine,omitempty"`
	Trigger      string            `json:"trigger,omitempty"`
	Base         string            `json:"base,omitempty"`
	Execution    string            `json:"execution,omitempty"`
	Placement    string            `json:"placement,omitempty"`
	Job          string            `json:"job"`
	Pin          string            `json:"pin"`
	// Scope is the lane's part: root, the project's own, or its component's name.
	Scope     string `json:"scope"`
	host      string
	hosts     []string
	toolchain *Toolchain
	// scope names the lane's part in its id: its component, or a project lane beside quality.
	scope string
	base  []string
	// checks are the selected targets' entries beside the lane, of its mode.
	checks []platformChecks
	// deal binds a check entry's file share ahead of its command after runner exclusions land.
	deal string
}

type platformChecks struct {
	platform string
	*Checks
}

// selectedChecks are the checks of the toolchain's targets for platforms, in their order.
func (t *Toolchain) selectedChecks(platforms []string) []platformChecks {
	var selected []platformChecks
	for _, platform := range platforms {
		if checks := t.Targets[platform].Checks; checks != nil {
			selected = append(selected, platformChecks{platform, checks})
		}
	}
	return selected
}

// Confinement is how a lane's tests run, as its mode says: offline, with neither the network nor
// the local Docker daemon; read-only, writing beneath the toolchain's scratch alone (bash words, from
// the lane's path) and fresh temporary directories, which the variables name.
type Confinement struct {
	Offline   bool     `json:"offline,omitempty"`
	ReadOnly  bool     `json:"read_only,omitempty"`
	Writable  []string `json:"writable,omitempty"`
	Temporary []string `json:"temporary,omitempty"`
}

const defaultPreSync = "tools/prepare-python-dependencies.sh"

var packagePattern = regexp.MustCompile(`(?m)^name:[ \t]*([a-z_][a-z0-9_]*)[ \t]*\r?$`)

// executionScope is where an execution scope runs lanes and what capabilities, confinement and mode
// set it carries: hosted runners run every platform's, each in its own host's environment; act and
// estate run in Linux containers, one matrix child at a time.
type executionScope struct {
	hosted, container, selfHosted, offline, allowDeferredTests bool
	omitModeCheck, excludeDeferredModes, deferWithoutExclude   bool
	absentCapabilities, deferModes                             []string
	targetHosts                                                func(own string, builders []string) []string
}

var executionScopes = map[string]executionScope{
	"hosted": {hosted: true, selfHosted: true, offline: true, targetHosts: func(string, []string) []string { return nil }},
	"act":    {container: true, selfHosted: true, offline: true, targetHosts: func(own string, _ []string) []string { return []string{own} }},
	"host":   {selfHosted: true, offline: true, targetHosts: func(_ string, builders []string) []string { return builders }},
	"estate": {container: true, allowDeferredTests: true, omitModeCheck: true, excludeDeferredModes: true, deferWithoutExclude: true, absentCapabilities: []string{"docker"}, deferModes: []string{"e2e", "billable", "quarantine"}, targetHosts: func(own string, _ []string) []string { return []string{own} }},
}

// Plan reads root's marker and plans it for execution (hosted, act, host or estate) on host, by
// the Infra checkout at infra: root itself in Infra's own checkout.
func (r *Registry) Plan(root, infra, execution, host string) (*Plan, error) {
	scoped, ok := executionScopes[execution]
	if !ok {
		return nil, fmt.Errorf("invalid execution scope %q: want one of %s", execution, strings.Join(slices.Sorted(maps.Keys(executionScopes)), ", "))
	}
	return r.plan(root, infra, execution, host, scoped)
}

// ActImagePlan supplies the Linux container lanes for image preparation. A checkout
// can configure act for its other workflows while its testing targets are deferred.
func (r *Registry) ActImagePlan(root, infra string) (*Plan, error) {
	scoped := executionScopes["act"]
	scoped.allowDeferredTests = true
	return r.plan(root, infra, "act", "linux", scoped)
}

func (r *Registry) plan(root, infra, execution, host string, scoped executionScope) (*Plan, error) {
	if _, ok := r.Env[host]; !ok {
		return nil, fmt.Errorf("unsupported host: %s", host)
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("repository root must be a physical directory")
	}
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	toolchain := r.toolchain(marker.detected.toolchain)
	inputs := r.rendering(marker)
	selected := marker.detected.platforms
	sync, err := hooked(root, append(slices.Clone(r.Project.Sync), toolchain.Sync...), marker)
	if err != nil {
		return nil, err
	}
	// {infra}/ is the pinned Infra's path, none in Infra's own checkout.
	own := sameDirectory(root, infra)
	pinned := strings.NewReplacer("{infra}/", "third_party/keroack/infra/", "{pinned}", r.Project.Commands.Pinned)
	if own {
		pinned = strings.NewReplacer("{infra}/", "", "{pinned}", "")
	}
	pin := ""
	if !r.Overridden {
		if pin, err = SelectedPin(root, infra); err != nil {
			return nil, err
		}
	}
	commands := Commands{Fix: pinned.Replace(r.Project.Commands.Fix), Test: pinned.Replace(r.Project.Commands.Test),
		CI: pinned.Replace(r.Project.Commands.CI), Jobs: map[string]string{}}
	laneCommand, jobCommand := r.Project.Commands.Lane, r.Project.Commands.Job
	if own {
		commands.CI, laneCommand, jobCommand = r.Project.Commands.OwnCI, r.Project.Commands.OwnLane, r.Project.Commands.OwnJob
	}
	plan := &Plan{Schema: 11, ArtifactServer: true, Preview: pin == "", Name: marker.Project.Name, Execution: execution,
		Host: host, Stubs: inputs.stubs, Shared: inputs.shared, Templates: inputs.templates, Commands: commands,
		Requires:  append(slices.Clone(r.Project.Requires), toolchain.Requires...),
		Platforms: selected, Development: Development{Notes: []string{}}, Sync: sync,
		Warm:   steps(".", slices.Concat(r.Project.Warm, toolchain.Warm, marker.Project.Warm)),
		Doctor: checks(".", slices.Concat(r.Project.Doctor, toolchain.Doctor, marker.Project.Doctor)), Lanes: []Planned{},
		Deferred: []string{}}
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	first := TestFirst{}
	for _, part := range parts {
		if part.rule == nil {
			continue
		}
		plan.RecordsImpact = plan.RecordsImpact || part.rule.RecordsImpact
		prefix := ""
		if part.path != "." {
			prefix = part.path + "/"
		}
		for _, glob := range part.rule.Tests {
			first.Tests = append(first.Tests, prefix+glob)
		}
		for _, glob := range part.rule.Code {
			first.Code = append(first.Code, prefix+glob)
		}
	}
	if len(first.Tests) > 0 && len(first.Code) > 0 {
		plan.TestFirst = &first
	}
	development := slices.Concat(r.Project.Develop, toolchain.Capabilities, marker.tools("", "", host))
	for _, option := range marker.detected.options {
		development = append(development, option.Capabilities...)
	}
	if len(toolchain.Hosts) > 0 && !slices.Contains(toolchain.Hosts, host) {
		plan.Development.Notes = append(plan.Development.Notes,
			fmt.Sprintf("A %s project develops on %s.", marker.detected.toolchain, strings.Join(toolchain.Hosts, " or ")))
	}
	// Every lane of the project runs its sync, so it provisions what the sync needs.
	carried := slices.Concat(r.Project.Capabilities, marker.tools("", "sync", host))
	var lanes []Planned
	quality := r.planned("quality", r.quality(toolchain), toolchain, ".", sync)
	for _, name := range inputs.components {
		quality.Capabilities = append(quality.Capabilities, r.Toolchains[marker.Components[name].toolchain].Quality.Capabilities...)
	}
	lanes = append(lanes, quality)
	// The project's own part's lane beside its quality lane is named for its toolchain.
	if toolchain.Lane != nil {
		lane := r.planned(laneID("quality", marker.detected.toolchain), *toolchain.Lane, toolchain, ".", sync)
		lane.scope = marker.detected.toolchain
		lane.checks = marker.checks
		lanes = append(lanes, lane)
	}
	// They run in their keys' order, the quality lane's "quality".
	slices.SortStableFunc(lanes, func(a, b Planned) int { return strings.Compare(cmp.Or(a.scope, "quality"), cmp.Or(b.scope, "quality")) })
	for index := range lanes {
		lanes[index].base = slices.Concat(lanes[index].Capabilities, carried)
		lanes[index].Capabilities = slices.Clone(lanes[index].base)
		if len(lanes[index].Tests) > 0 {
			lanes[index].Capabilities = append(lanes[index].Capabilities, marker.tools("", "light", host)...)
		}
	}
	// targets are a part's lanes that build each platform it selects from its path, after its
	// sync, and test it there where its target has tests.
	targets := func(toolchain *Toolchain, platforms []string, component, path string, sync, carried []string) []Planned {
		var built []Planned
		for _, platform := range platforms {
			target, where := toolchain.Targets[platform], r.Platforms[platform]
			buildHosts := target.Hosts
			if len(buildHosts) == 0 {
				buildHosts = []string{where.Host}
			}
			if note := fmt.Sprintf("Platform %s requires another native host.", platform); slices.Contains(buildHosts, host) {
				development = append(development, target.Develop...)
			} else if !slices.Contains(plan.Development.Notes, note) {
				plan.Development.Notes = append(plan.Development.Notes, note)
			}
			purpose := "build"
			if len(target.Tests) > 0 {
				purpose = "verify"
			}
			lane := Planned{ID: laneID(purpose, component, platform), Name: "Build (" + where.Label + ")", Runner: where.Runner,
				Timeout: where.Timeout, Capabilities: slices.Concat(target.Capabilities, carried), Platform: platform,
				Component: component, Path: path, Mode: "light", Commands: append(slices.Clone(sync), target.Commands...),
				Tests: append([]string{}, target.Tests...), host: where.Host, toolchain: toolchain, Sync: sync, scope: component}
			lane.hosts = scoped.targetHosts(where.Host, buildHosts)
			lane.base = slices.Clone(lane.Capabilities)
			if len(lane.Tests) > 0 {
				lane.Capabilities = append(lane.Capabilities, marker.tools(component, "light", host)...)
			}
			built = append(built, lane)
		}
		return built
	}
	lanes = append(lanes, targets(toolchain, selected, "", ".", sync, carried)...)
	for _, name := range inputs.components {
		component, found := marker.Components[name], marker.detected.components[name]
		componentToolchain := r.Toolchains[component.toolchain]
		development = append(development, componentToolchain.Capabilities...)
		development = append(development, marker.tools(name, "", host)...)
		plan.Warm = append(plan.Warm, steps(component.Path, componentToolchain.Warm)...)
		plan.Doctor = append(plan.Doctor, checks(component.Path, componentToolchain.Doctor)...)
		componentSync, err := componentHooked(root, name, component, componentToolchain.Sync)
		if err != nil {
			return nil, err
		}
		lane := r.planned(laneID("quality", name), *componentToolchain.Lane, componentToolchain, component.Path, componentSync)
		lane.Commands = append(lane.Commands, componentToolchain.Quality.Commands...)
		for _, option := range found.options {
			lane.Commands = append(lane.Commands, option.Commands...)
		}
		lane.base = slices.Concat(lane.Capabilities, marker.tools(name, "sync", host))
		lane.Capabilities = slices.Concat(lane.base, marker.tools(name, "light", host))
		lane.Name += " (" + name + ")"
		lane.Component, lane.scope = name, name
		lane.checks = component.checks
		lanes = append(lanes, lane)
		for _, built := range targets(componentToolchain, found.platforms, name, component.Path, componentSync, marker.tools(name, "sync", host)) {
			built.Name += " (" + name + ")"
			lanes = append(lanes, built)
		}
	}
	if !scoped.omitModeCheck {
		for index := range lanes {
			lanes[index].ModeCheck = r.modeCheck(lanes[index], marker)
		}
	}
	moded, err := r.modeLanes(root, lanes)
	if err != nil {
		return nil, err
	}
	if lanes, err = r.checked(root, marker, append(lanes, moded...)); err != nil {
		return nil, err
	}
	plan.Development.Capabilities = sorted(development)
	runsOn := host
	if scoped.container {
		runsOn = "linux"
	}
	var pkg string
	plannedTests, deferredTests := map[string]bool{}, map[string]bool{}
	for _, lane := range lanes {
		rule := r.rule(lane.Mode)
		lane.Triggers, lane.Blocking = slices.Clone(rule.Triggers), rule.Blocking
		lane.Placement, lane.Runner, lane.Job = rule.Placement, cmp.Or(rule.Runner, lane.Runner), cmp.Or(rule.Job, "lane")
		lane.Run = pinned.Replace(strings.NewReplacer("{lane}", lane.ID, "{job}", lane.Job).Replace(laneCommand))
		lane.Pin, lane.Scope = pin, cmp.Or(lane.Component, "root")
		if lane.Mode != "light" {
			toolHost := lane.host
			if !scoped.hosted && !scoped.container {
				toolHost = host
			}
			lane.Capabilities = append(lane.Capabilities, marker.tools(lane.Component, lane.Mode, toolHost)...)
		}
		reruns, record := "", ""
		if rule.Reruns {
			reruns = lane.toolchain.Tests.Reruns
		}
		if len(lane.Tests) > 0 && lane.toolchain.Tests != nil && lane.toolchain.Tests.Report != "" {
			report, ok := r.Reports[lane.toolchain.Tests.Report]
			if !ok {
				return nil, fmt.Errorf("%s names no report %s", lane.ID, lane.toolchain.Tests.Report)
			}
			record, lane.Report, lane.NoTestsExit = report.Record, report.Filter, report.NoTestsExit
			lane.Capabilities = append(lane.Capabilities, report.Capabilities...)
		}
		lane.Capabilities = sorted(lane.Capabilities)
		offline := rule.Offline && scoped.offline
		if len(lane.Tests) > 0 && (offline || rule.ReadOnly) {
			lane.Confine = &Confinement{Offline: offline, ReadOnly: rule.ReadOnly}
			if rule.ReadOnly {
				lane.Confine.Writable, lane.Confine.Temporary = slices.Clone(lane.toolchain.Scratch), slices.Clone(lane.toolchain.Temporary)
			}
		}
		// A lane runs where it is built, or, without builders, on Linux or its own host, unless
		// its placement, mode or required capabilities are absent from the execution scope.
		eligible := slices.Contains(lane.hosts, runsOn) || lane.hosts == nil && (lane.host == "linux" || lane.host == runsOn)
		hasAbsent := slices.ContainsFunc(lane.Capabilities, func(capability string) bool {
			return slices.Contains(scoped.absentCapabilities, capability)
		})
		withoutExclude := scoped.deferWithoutExclude && len(lane.Tests) > 0 && len(lane.toolchain.ExcludeDeferred) == 0
		unsupported := (!scoped.hosted && !eligible) ||
			(!scoped.selfHosted && lane.Placement == "self-hosted") ||
			slices.Contains(scoped.deferModes, lane.Mode) ||
			hasAbsent ||
			withoutExclude
		if unsupported {
			if len(lane.Tests) > 0 {
				deferredTests[lane.Component] = true
			}
			plan.Deferred = append(plan.Deferred, lane.ID)
			continue
		}
		if len(lane.Tests) > 0 {
			plannedTests[lane.Component] = true
		}
		// act runs Linux lanes in its containers; this host runs its own platform's natively.
		if !scoped.hosted && lane.host != "linux" {
			lane.Run = pinned.Replace(strings.ReplaceAll(r.Project.Commands.NativeLane, "{lane}", lane.ID))
		}
		plan.Commands.Jobs[lane.Job] = pinned.Replace(strings.ReplaceAll(jobCommand, "{job}", lane.Job))
		// Lanes share a part's sync: each gets its own copy, whose placeholders it fills.
		lane.Sync = append([]string{}, lane.Sync...)
		expand := func(command string) (string, error) {
			if strings.Contains(command, "{package}") && pkg == "" {
				if pkg, err = dartPackage(root); err != nil {
					return "", err
				}
			}
			return strings.NewReplacer("{root}", root, "{package}", pkg, "{reruns}", reruns, "{report}", record).Replace(command), nil
		}
		for index, test := range lane.Tests {
			if scoped.excludeDeferredModes {
				if err := plainCommand(test, lane.toolchain.TestSuffix, true); err != nil {
					return nil, fmt.Errorf("%s: %w", lane.ID, err)
				}
			}
			test = strings.ReplaceAll(test, "{select}", lane.toolchain.Modes[lane.Mode].Select)
			if scoped.excludeDeferredModes {
				if test, err = lane.toolchain.excluding(test, scoped.deferModes); err != nil {
					return nil, fmt.Errorf("%s: %w", lane.ID, err)
				}
				// Expand arguments between declared report slots; argument values cannot
				// introduce report machinery after the grammar check.
				parts := strings.Split(test, "{report}")
				for i, part := range parts {
					if parts[i], err = expand(part); err != nil {
						return nil, err
					}
				}
				if err := plainCommand(strings.Join(parts, "{report}"), lane.toolchain.TestSuffix, true); err != nil {
					return nil, fmt.Errorf("%s: %w", lane.ID, err)
				}
				test = strings.Join(parts, record)
			}
			if operator := marker.goOperatorE2E(lane.Component); lane.Mode == "e2e" && len(operator) > 0 {
				if test, err = operator.command(test, record, lane.toolchain.Modes["e2e"].Select); err != nil {
					return nil, fmt.Errorf("%s: %w", lane.ID, err)
				}
			}
			lane.Tests[index] = lane.toolchain.Tests.selecting(lane.deal+test, false)
		}
		sets := [][]string{lane.Commands, lane.Sync}
		if !scoped.excludeDeferredModes {
			sets = slices.Insert(sets, 1, lane.Tests)
		}
		for _, commands := range sets {
			for index, command := range commands {
				if commands[index], err = expand(command); err != nil {
					return nil, err
				}
			}
		}

		// The registry's environment lies beneath the lane's own; hosted defaults
		// come from its declared host.
		system := runsOn
		if scoped.hosted {
			system = lane.host
		}
		env := maps.Clone(r.Env[system])
		if env == nil {
			env = map[string]string{}
		}
		for key, value := range lane.Env {
			env[key] = strings.ReplaceAll(value, "{root}", root)
		}
		if len(lane.Tests) > 0 {
			report, _ := filepath.Rel(lane.Path, filepath.Join(".cache", "lanes", lane.ID+".json"))
			env["KEROACK_REPORT"] = filepath.ToSlash(report)
			// A runner refuses a test of a mode its part does not declare.
			maps.Copy(env, marker.testModes(lane.Component))
		}
		lane.Env = env
		plan.Lanes = append(plan.Lanes, lane)
	}
	project, err := projectFiles(root)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		if plannedTests[part.component] || (scoped.allowDeferredTests && deferredTests[part.component]) {
			continue
		}
		for _, file := range project.names() {
			if class, _ := part.classify(file); class == "test" {
				return nil, fmt.Errorf("%s holds tests and no lane runs them: name a platform one of its testing targets builds for", cmp.Or(part.component, "root"))
			}
		}
	}
	ids := slices.Clone(plan.Deferred)
	for _, lane := range plan.Lanes {
		ids = append(ids, lane.ID)
	}
	slices.Sort(ids)
	for index := 1; index < len(ids); index++ {
		if ids[index] == ids[index-1] {
			return nil, fmt.Errorf("two lanes are planned as %s: rename the component that shares its name with the project's lane", ids[index])
		}
	}
	plan.ExpectedLanes = len(plan.Lanes)
	plan.MaxParallel = plan.ExpectedLanes
	if scoped.container {
		plan.MaxParallel = 1
	}
	return plan, nil
}

// laneID joins an id's nonempty words by the lane grammar: quality[-<component>],
// test[-<component>]-<mode>[-<runtime>][-shard-<n>], build[-<component>]-<platform> and
// verify[-<component>]-<platform>.
func laneID(words ...string) string {
	return strings.Join(slices.DeleteFunc(words, func(word string) bool { return word == "" }), "-")
}

// SelectedPin is the Infra commit a checkout selects, which plans name in each lane for its lane
// action to check: the gitlink the consumer's index records, which must be the running Infra's
// own commit, unchanged, or Infra's own HEAD; none outside a Git checkout or without a gitlink,
// whose lanes no job runs. The caller's Git context, such as a hook's, names no other repository.
func SelectedPin(root, infra string) (string, error) {
	if inside, err := sourceGit(root, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(string(inside)) != "true" {
		return "", nil
	}
	if sameDirectory(root, infra) {
		pin, err := sourceGit(root, "rev-parse", "--verify", "-q", "HEAD")
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("reading the Infra pin: %w", err)
		}
		return strings.TrimSpace(string(pin)), nil
	}
	if top, err := sourceGit(root, "rev-parse", "--show-toplevel"); err != nil || !sameDirectory(strings.TrimSpace(string(top)), root) {
		return "", nil
	}
	environment, err := rootGitEnvironment(root)
	if err != nil {
		return "", fmt.Errorf("reading the Infra pin: %w", err)
	}
	pin, present, err := consumerGitlink(root, environment)
	if err != nil {
		return "", err
	}
	if !present {
		if _, statErr := os.Lstat(filepath.Join(root, filepath.FromSlash(infraPath))); !os.IsNotExist(statErr) {
			return "", fmt.Errorf("%s requires a recorded stage-zero gitlink", infraPath)
		}
		return "", nil
	}
	producer, err := sourceGit(infra, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(producer)) != pin {
		return "", fmt.Errorf("the Infra at %s is not the pinned Infra %s: run the consumer's own engine", infra, pin)
	}
	if sameDirectory(infra, filepath.Join(root, filepath.FromSlash(infraPath))) {
		resolved, err := physicalRoot(root)
		if err != nil {
			return "", err
		}
		if _, err := physicalConsumerDirectories(resolved); err != nil {
			return "", err
		}
	}
	if err := cleanStatus(infra); err != nil {
		return "", err
	}
	return pin, nil
}

func (r *Registry) planned(id string, lane Lane, toolchain *Toolchain, path string, sync []string) Planned {
	env := map[string]string{}
	for key, value := range lane.Env {
		env[key] = value
	}
	return Planned{ID: id, Name: lane.Name, Runner: lane.Runner, Timeout: lane.Timeout,
		Capabilities: slices.Clone(lane.Capabilities), Path: path, Env: env, Mode: "light",
		Commands: append(slices.Clone(sync), lane.Commands...), Tests: append([]string{}, lane.Tests...), host: lane.Host, toolchain: toolchain, Sync: sync}
}

// modeLanes expands eligible light test lanes in the registry's mode order: each mode its part
// declares runs beside each platform's
// lane, or once beside a part's first eligible lane. Each mode lane runs its sync and the mode's tests.
func (r *Registry) modeLanes(root string, light []Planned) ([]Planned, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	var moded []Planned
	for _, rule := range r.Modes {
		ran := map[string]bool{}
		for _, lane := range light {
			definition, defined := lane.toolchain.Modes[rule.Name]
			declared := marker.modes(lane.Component)
			if !defined || len(lane.Tests) == 0 || !slices.Contains(declared, rule.Name) {
				continue
			}
			if len(rule.Hosts) > 0 && !slices.Contains(rule.Hosts, lane.host) || rule.Once && ran[lane.Component] {
				continue
			}
			ran[lane.Component] = true
			moded = append(moded, Planned{ID: laneID("test", lane.scope, rule.Name, lane.Platform), scope: lane.scope, Name: r.modeName(lane, rule),
				Runner: lane.Runner, Timeout: definition.Timeout,
				Capabilities: slices.Clone(lane.base), Platform: lane.Platform, Component: lane.Component,
				Path: lane.Path, Env: maps.Clone(lane.Env), Mode: rule.Name, Commands: append([]string{}, lane.Sync...),
				Tests: slices.Clone(definition.Tests), host: lane.host, hosts: lane.hosts, toolchain: lane.toolchain, Sync: lane.Sync, checks: lane.checks})
		}
	}
	return moded, nil
}

func (r *Registry) modeCheck(lane Planned, marker *Marker) string {
	t := lane.toolchain
	if lane.Mode != "light" || len(lane.Tests) == 0 || t.ModeCheck == "" {
		return ""
	}
	declared, operator := marker.modes(lane.Component), marker.goOperatorE2E(lane.Component)
	var modes, selectors []string
	for _, rule := range r.Modes {
		if row, ok := t.Modes[rule.Name]; ok && !slices.Contains(declared, rule.Name) && (rule.Name != "e2e" || len(operator) == 0) {
			modes = append(modes, rule.Name)
			selectors = append(selectors, row.Select)
		}
	}
	if len(modes) == 0 && len(operator) == 0 {
		return ""
	}
	out := "# Native gap: test runners do not enforce a part's declared modes.\n" +
		"unset KEROACK_REPORT KEROACK_BILLABLE_TESTS KEROACK_BILLABLE_BUDGET_USD KEROACK_BILLABLE_LEDGER\n" +
		"unset KEROACK_IMPACT_RECORD KEROACK_IMPACT_COLLECTION_RECORD KEROACK_IMPACT_CONTEXT KEROACK_IMPACT_COMMAND\n"
	single := !strings.Contains(t.ModeCheck, "{select}")
	joined := t.ModeJoin != ""
	if single {
		selectors, modes = []string{""}, []string{""}
	} else if joined {
		for i := range selectors {
			selectors[i] = "(" + selectors[i] + ")"
		}
		selectors = []string{strings.Join(selectors, t.ModeJoin)}
		modes = []string{strings.Join(modes, ", ")}
	}
	out += "failed=0\n"
	if len(operator) != 0 {
		finding := ""
		if !slices.Contains(declared, "e2e") {
			finding = modeFinding(lane, "e2e")
		}
		out += operator.proof(t.Modes["e2e"].Select, finding)
	}
	for i, selection := range selectors {
		command := strings.NewReplacer("{select}", selection, "{mode}", modes[i]).Replace(t.ModeCheck)
		message := modeFinding(lane, modes[i])
		format := "%s\n%s\n"
		if single {
			message = fmt.Sprintf("%s holds a test of a mode it does not declare", cmp.Or(lane.Component, "root"))
		} else if joined {
			message = fmt.Sprintf("%s holds tests of a mode it does not declare, one of %s",
				cmp.Or(lane.Component, "root"), modes[i])
			format = "%s: %s: add that mode to its modes\n"
		}
		out += "found=$(bash -euo pipefail -c " + config.ShellQuote(command) +
			") || { code=$?; printf '%s\\n' \"$found\" >&2; exit \"$code\"; }\n"
		out += "if [[ -n \"$found\" ]]; then printf " + config.ShellQuote(format) + " " +
			config.ShellQuote(message) + " \"$found\" >&2; failed=1; fi\n"
	}
	return out + "exit \"$failed\"\n"
}

func modeFinding(lane Planned, mode string) string {
	return fmt.Sprintf("%s holds a %s test and does not declare that mode: add it to its modes", cmp.Or(lane.Component, "root"), mode)
}

// checked follows each lane by its selected targets' entries of its mode, each running the lane's
// sync, then the mode's tests on its share of the files, where the target's tests run.
func (r *Registry) checked(root string, marker *Marker, lanes []Planned) ([]Planned, error) {
	var out []Planned
	for _, lane := range lanes {
		out = append(out, lane)
		byTarget := marker.Project.TargetTestModes
		if lane.Component != "" {
			byTarget = marker.Components[lane.Component].TargetTestModes
		}
		for _, checks := range lane.checks {
			modes, selected := byTarget[checks.platform]
			explicit := selected && lane.Mode != "light"
			if explicit && !slices.Contains(modes, lane.Mode) {
				continue
			}
			tests, ok := checks.Modes[lane.Mode]
			if !ok {
				continue
			}
			dir := filepath.Join(root, filepath.FromSlash(lane.Path))
			files, err := matching(dir, checks.Files)
			if err != nil {
				return nil, err
			}
			// A mode's entries deal only the files that may hold its tests, unless a helper beside them
			// may give any of them its tests.
			if definition, moded := lane.toolchain.Modes[lane.Mode]; moded {
				find, rule := regexp.MustCompile(definition.Find), lane.toolchain.Tests
				lacks := func(file string) bool {
					data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
					return err == nil && !rule.declares(data, find)
				}
				helped := false
				for _, glob := range rule.Support {
					helpers, err := matching(dir, glob)
					if err != nil {
						return nil, err
					}
					helped = helped || slices.ContainsFunc(helpers, func(file string) bool {
						return !slices.ContainsFunc(rule.Tests, func(glob string) bool { return globPattern(glob).MatchString(file) }) && !lacks(file)
					})
				}
				if !helped {
					files = slices.DeleteFunc(files, lacks)
				}
			}
			if len(files) == 0 && explicit {
				if rule := r.rule(lane.Mode); rule.Blocking && !rule.Grant {
					return nil, fmt.Errorf("target %s mode %s has no candidate test files", checks.platform, lane.Mode)
				}
			}
			// A share spells its files into its command, which later passes expand.
			if file := slices.IndexFunc(files, placeholder.MatchString); file >= 0 {
				return nil, fmt.Errorf("test file %s holds a placeholder a lane's command would expand: rename it", files[file])
			}
			count := (len(files) + checks.PerEntry - 1) / checks.PerEntry
			// A run told how many executors it has deals no more entries than run at once.
			if executors, err := strconv.Atoi(os.Getenv("KEROACK_EXECUTORS")); err == nil && executors > 0 {
				count = min(count, executors)
			}
			for index := range count {
				var share []string
				for position := index; position < len(files); position += count {
					share = append(share, config.ShellQuote(files[position]))
				}
				entry := lane
				entry.ModeCheck = ""
				entry.ID = laneID("test", lane.scope, lane.Mode, checks.platform, "shard", strconv.Itoa(index+1))
				entry.Name = fmt.Sprintf("%s (%s %d/%d)", lane.Name, r.Platforms[checks.platform].Label, index+1, count)
				entry.Platform, entry.host, entry.hosts = checks.platform, r.Platforms[checks.platform].Host, checks.Hosts
				entry.Capabilities = slices.Concat(lane.Capabilities, checks.Capabilities)
				// An entry runs the files of its share its lane's selection names, its whole share
				// where the lane runs every test, and nothing where it names none of them.
				deal := "share=(" + strings.Join(share, " ") + "); declare -A chosen=(); for file in {selected}; do chosen[$file]=1; done; " +
					`if (( ${#chosen[@]} )); then kept=(); for file in "${share[@]}"; do [[ -z ${chosen[$file]:-} ]] || kept+=("$file"); done; ` +
					`(( ${#kept[@]} )) || exit 0; share=("${kept[@]}"); fi; `
				entry.Commands, entry.Tests, entry.deal = slices.Clone(lane.Sync), nil, deal
				for _, test := range tests {
					entry.Tests = append(entry.Tests, strings.ReplaceAll(test, "{files}", `"${share[@]}"`))
				}
				out = append(out, entry)
			}
		}
	}
	return out, nil
}

// placeholder matches a placeholder that a pass after a share joins its command expands.
var placeholder = regexp.MustCompile(`\{(?:root|package|reruns|report|selected|select)\}`)

// matching are the files under dir that glob names, as sorted slash-separated paths from it.
func matching(dir, glob string) ([]string, error) {
	pattern := globPattern(glob)
	wild := strings.IndexAny(glob+"*", "*?")
	start := filepath.Join(dir, filepath.FromSlash(glob[:strings.LastIndex(glob[:wild], "/")+1]))
	var files []string
	err := filepath.WalkDir(start, func(file string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && file == start {
			return nil
		}
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(dir, file)
		if relative = filepath.ToSlash(relative); !entry.IsDir() && pattern.MatchString(relative) {
			files = append(files, relative)
		}
		return nil
	})
	slices.Sort(files)
	return files, err
}

// rule is the modes table's row for mode, which the registry's check guarantees.
func (r *Registry) rule(mode string) ModeRule {
	return r.Modes[slices.IndexFunc(r.Modes, func(rule ModeRule) bool { return rule.Name == mode })]
}

// modeName names a mode's lane by its label and where it runs: Heavy tests, Heavy tests
// (engine), Heavy tests (Linux).
func (r *Registry) modeName(lane Planned, rule ModeRule) string {
	name := rule.Label
	switch {
	case lane.Component != "":
		return name + " (" + lane.Component + ")"
	case lane.Platform != "":
		return name + " (" + r.Platforms[lane.Platform].Label + ")"
	}
	return name
}

// trackedFiles lists Git's files relative to root; without a .git file or directory with HEAD
// at root or a physical ancestor, none. Any Git failure is an error.
func trackedFiles(root string) ([]string, error) {
	physical, err := filepath.Abs(root)
	if err == nil {
		physical, err = filepath.EvalSymlinks(physical)
	}
	if err != nil {
		return nil, err
	}
	for ancestor := physical; ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Lstat(filepath.Join(ancestor, ".git"))
		if err == nil && info.IsDir() {
			_, err = os.Lstat(filepath.Join(ancestor, ".git", "HEAD"))
		}
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
		if filepath.Dir(ancestor) == ancestor {
			return nil, nil
		}
	}
	var stderr bytes.Buffer
	command := exec.Command("git", "-C", root, "ls-files", "-z")
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			command.Env = append(command.Env, variable)
		}
	}
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("listing the tracked files: %w: %s", err, stderr.String())
	}
	return strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00"), nil
}

// declares reports whether a file may hold a shard's tests, including indirect tags.
func (rule *TestRule) declares(data []byte, find *regexp.Regexp) bool {
	return find.Match(data) || rule.Indirect != "" && regexp.MustCompile(rule.Indirect).Match(data)
}

// hooked wraps sync in the project's hooks: the pre-sync file (or the conventional one, when
// it exists) is sourced before the first command, in the same shell but as its own command, so
// errexit still holds inside it; the post-sync command runs after the last.
func hooked(root string, sync []string, marker *Marker) ([]string, error) {
	sync = slices.Clone(sync)
	pre := marker.Hooks.PreSync
	if pre == "" {
		if _, err := os.Lstat(filepath.Join(root, defaultPreSync)); err == nil {
			pre = defaultPreSync
		}
	}
	if pre != "" {
		if !pathPattern.MatchString(pre) || slices.Contains(strings.Split(pre, "/"), "..") {
			return nil, fmt.Errorf("hooks.pre-sync needs a path inside the repository")
		}
		if _, err := PhysicalFile(root, pre); err != nil {
			return nil, fmt.Errorf("hooks.pre-sync: %w", err)
		}
		if len(sync) == 0 {
			return nil, fmt.Errorf("hooks.pre-sync needs a toolchain with sync commands")
		}
		sync[0] = ". ./" + pre + "; " + sync[0]
	}
	if marker.Hooks.PostSync != "" {
		sync = append(sync, marker.Hooks.PostSync)
	}
	return sync, nil
}

// componentHooked sources a component's pre-sync file, named from the repository root, before its
// first sync command, which runs from the component's path.
func componentHooked(root, name string, component Component, sync []string) ([]string, error) {
	pre := component.PreSync
	if pre == "" {
		return sync, nil
	}
	if !pathPattern.MatchString(pre) || slices.Contains(strings.Split(pre, "/"), "..") {
		return nil, fmt.Errorf("components.%s.pre-sync needs a path inside the repository", name)
	}
	if _, err := PhysicalFile(root, pre); err != nil {
		return nil, fmt.Errorf("components.%s.pre-sync: %w", name, err)
	}
	if len(sync) == 0 {
		return nil, fmt.Errorf("components.%s.pre-sync needs a toolchain with sync commands", name)
	}
	relative, err := filepath.Rel(filepath.FromSlash(component.Path), filepath.FromSlash(pre))
	if err != nil {
		return nil, fmt.Errorf("components.%s.pre-sync: %w", name, err)
	}
	relative = filepath.ToSlash(relative)
	if !strings.HasPrefix(relative, "../") {
		relative = "./" + relative
	}
	sync = slices.Clone(sync)
	sync[0] = ". " + relative + "; " + sync[0]
	return sync, nil
}

func dartPackage(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "pubspec.yaml"))
	if err != nil {
		return "", fmt.Errorf("pubspec.yaml requires one valid package name")
	}
	matches := packagePattern.FindAllSubmatch(data, -1)
	if len(matches) != 1 {
		return "", fmt.Errorf("pubspec.yaml requires one valid package name")
	}
	return string(matches[0][1]), nil
}

func steps(path string, commands []string) []Step {
	out := []Step{}
	for _, command := range commands {
		out = append(out, Step{Path: path, Run: command})
	}
	return out
}

func checks(path string, doctor []Check) []Step {
	out := []Step{}
	for _, check := range doctor {
		out = append(out, Step{Path: path, What: check.What, Run: check.Run})
	}
	return out
}

func sorted(values []string) []string {
	out := []string{}
	for _, value := range values {
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

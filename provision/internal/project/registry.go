// Package project reads the registry and a repository's .keroack/project.toml, detects each of
// its parts' toolchains, and plans what development, local CI and hosted CI run for it.
package project

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Registry is scaffold/templates/registry.toml.
type Registry struct {
	Shared     []string                     `toml:"shared"`
	Modes      []ModeRule                   `toml:"modes"`
	Project    ProjectRole                  `toml:"project"`
	Env        map[string]map[string]string `toml:"env"`
	Toolchains map[string]*Toolchain        `toml:"toolchains"`
	Starters   map[string]*Starter          `toml:"starters"`
	Links      map[string]LinkSet           `toml:"links"`
	Platforms  map[string]Platform          `toml:"platforms"`
	PinReach   []PinReach                   `toml:"pin-reach"`
	Stages     map[string]Stage             `toml:"stages"`
	Reports    map[string]Report            `toml:"reports"`
	// Overridden marks a registry other than the planning Infra's committed one, whose plans
	// are previews: their lanes name no pin, so no job runs what the pin does not hold.
	Overridden bool `toml:"-"`
}

// Report is how a runner's test commands record each test, filling their {report}, in the lane's
// report's .raw beside it, and the jq filter that turns that record's lines into the report.
type Report struct {
	Capabilities []string `toml:"capabilities"`
	Record       string   `toml:"record"`
	NoTestsExit  int      `toml:"no-tests-exit"`
	Filter       string   `toml:"filter"`
}

// ProjectRole is what every project holds and runs before its toolchain's, whatever it is: its
// template layers, stubs and link sets, the capabilities every lane of the project provisions
// for it and those every project develops with, the manifests, from the root, a change to which
// runs every test, and its quality lane; a component
// runs its own toolchain's alone.
type ProjectRole struct {
	Layers       []string       `toml:"layers"`
	Stubs        []string       `toml:"stubs"`
	Links        []string       `toml:"links"`
	Manifests    []string       `toml:"manifests"`
	Lock         string         `toml:"lock"`
	Requires     []string       `toml:"requires"`
	Capabilities []string       `toml:"capabilities"`
	Develop      []string       `toml:"develop"`
	Sync         []string       `toml:"sync"`
	Warm         []string       `toml:"warm"`
	Doctor       []Check        `toml:"doctor"`
	Quality      ProjectQuality `toml:"quality"`
	// CI is what a project that tracks .keroack/ci.json carries, whatever its parts are.
	CI *Option `toml:"ci"`
	// Images is what a project that tracks its image descriptor carries, whatever its parts are:
	// an option that names neither markers nor link sets.
	Images   *Option         `toml:"images"`
	Commands ProjectCommands `toml:"commands"`
}

// ProjectQuality runs the project's hooks and declared quality commands, without tests.
type ProjectQuality struct {
	Host         string            `toml:"host"`
	Name         string            `toml:"name"`
	Runner       string            `toml:"runner"`
	Timeout      int               `toml:"timeout"`
	Capabilities []string          `toml:"capabilities"`
	Env          map[string]string `toml:"env"`
	Commands     []string          `toml:"commands"`
}

// Quality adds a toolchain's capabilities to the hooks' lane, and its commands to its part's:
// the hooks' lane for the project's own part, a component's own lane for a component.
type Quality struct {
	Capabilities []string `toml:"capabilities"`
	Commands     []string `toml:"commands"`
}

// ProjectCommands are what a coordinator runs for every project: {lane} in Lane, which runs a
// lane through act, is the lane's id; {infra}/ is the pinned Infra's path, {pinned} Pinned, the
// check that it is its gitlink's, Job one workflow job ({job}) of local CI, and Infra's own
// checkout runs OwnCI as its local CI, OwnJob as its job and OwnLane as a lane.
type ProjectCommands struct {
	Pinned  string `toml:"pinned"`
	Fix     string `toml:"fix"`
	Lane    string `toml:"lane"`
	OwnLane string `toml:"own-lane"`
	Job     string `toml:"job"`
	OwnJob  string `toml:"own-job"`
	// NativeLane runs a lane act cannot, natively on its own host.
	NativeLane string `toml:"native-lane"`
	Test       string `toml:"test"`
	CI         string `toml:"ci"`
	OwnCI      string `toml:"own-ci"`
}

// LinkSet names the rules and skills a project links to in the pinned Infra.
type LinkSet struct {
	Rules  []string `toml:"rules"`
	Skills []string `toml:"skills"`
}

// Starter is what project create starts a project from, and nothing after it reads: the toolchain
// its files mark, the layers it renders after the toolchain's, its options' and its own, and its
// templates' dependencies, which the project's package name must not take.
type Starter struct {
	Toolchain string   `toml:"toolchain"`
	Layers    []string `toml:"layers"`
	Modes     []string `toml:"modes"`
	Reserved  []string `toml:"reserved"`
}

// Toolchain is what a part is checked with, which its markers detect. One with template layers can
// be a project's own part, one with a lane a component.
type Toolchain struct {
	Markers      []Mark   `toml:"markers"`
	Validation   []string `toml:"validation"`
	Layers       []string `toml:"layers"`
	Capabilities []string `toml:"capabilities"`
	Hosts        []string `toml:"hosts"`
	Links        []string `toml:"links"`
	// Trees is whether the part builds for each target whose tree at its path holds a file; else
	// PlatformsFile's platforms field names them, every one where it names none. A component form
	// that names either builds its source's targets.
	Trees           bool              `toml:"trees"`
	PlatformsFile   string            `toml:"platforms-file"`
	Requires        []string          `toml:"requires"`
	Shared          map[string]string `toml:"shared"`
	PreCommit       []string          `toml:"pre-commit"`
	Tests           *TestRule         `toml:"tests"`
	Modes           map[string]Mode   `toml:"modes"`
	ModeCheck       string            `toml:"mode-check"`
	ModeJoin        string            `toml:"mode-join"`
	ExcludeDeferred []ExcludeRule     `toml:"exclude-deferred"`
	TestSuffix      string            `toml:"test-suffix"`
	ComponentOf     string            `toml:"component-of"`
	componentForm   string            `toml:"-"`
	Scratch         []string          `toml:"scratch"`
	Temporary       []string          `toml:"temporary"`
	Sync            []string          `toml:"sync"`
	Warm            []string          `toml:"warm"`
	Doctor          []Check           `toml:"doctor"`
	Quality         Quality           `toml:"quality"`
	Lane            *Lane             `toml:"lane"`
	Targets         map[string]Target `toml:"targets"`
	// Package and Images are a Python part's options, Package a Python component's too.
	Package *Option `toml:"package"`
	Images  *Option `toml:"images"`
}

// ExcludeRule replaces Prefix with With, preserving Runner and adding native exclusions.
type ExcludeRule struct {
	Runner string            `toml:"runner"`
	Prefix string            `toml:"prefix"`
	With   string            `toml:"with"`
	Join   string            `toml:"join"`
	Terms  map[string]string `toml:"terms"`
}

// plainCommand accepts plain words and balanced single- or double-quoted spans, without
// backslashes, ANSI-C quotes, #, newlines or dollars that are not variable references or precede
// expansion slots. Estate identity slots stay unquoted. The exact trailing suffix is exempt.
func plainCommand(command, suffix string, unquotedSelected bool) error {
	command = strings.TrimSuffix(command, suffix)
	var quote byte
	for i := 0; i < len(command); i++ {
		c := command[i]
		if unquotedSelected && quote != 0 && strings.HasPrefix(command[i:], "{selected}") {
			return fmt.Errorf("exclude-deferred refuses quoted slot %q", "{selected}")
		}
		invalidDollar := false
		if c == '$' {
			next := command[i+1:]
			invalidDollar = next == "" || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_{", rune(next[0]))
			if slot := placeholder.FindStringIndex(next); slot != nil && slot[0] == 0 || strings.HasPrefix(next, "{modes}") {
				invalidDollar = true
			}
		}
		if strings.ContainsRune("\\#\n", rune(c)) || strings.HasPrefix(command[i:], "$'") ||
			invalidDollar || quote != '\'' && c == '`' {
			character := string(c)
			if c == '$' {
				character = command[i:min(i+2, len(command))]
			}
			return fmt.Errorf("exclude-deferred refuses character %q", character)
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
		} else if strings.ContainsRune(";&|<>", rune(c)) {
			return fmt.Errorf("exclude-deferred refuses character %q", string(c))
		}
	}
	if quote != 0 {
		return fmt.Errorf("exclude-deferred refuses unfinished quote (character %q)", string(quote))
	}
	return nil
}

func (r ExcludeRule) replacement(deferred []string, suffix string, unquotedSelected bool) (string, error) {
	if r.Runner == "" || !strings.HasPrefix(r.Prefix, r.Runner) || !strings.HasPrefix(r.With, r.Runner) {
		return "", fmt.Errorf("exclude-deferred prefix and with must begin with the same declared runner prefix")
	}
	if err := plainCommand(r.With, suffix, unquotedSelected); err != nil {
		return "", err
	}
	terms := make([]string, len(deferred))
	for index, mode := range deferred {
		terms[index] = cmp.Or(r.Terms[mode], mode)
	}
	replacement := strings.ReplaceAll(r.With, "{modes}", strings.Join(terms, r.Join))
	return replacement, plainCommand(replacement, suffix, unquotedSelected)
}

func (t *Toolchain) excluding(command string, deferred []string) (string, error) {
	if err := plainCommand(command, t.TestSuffix, true); err != nil {
		return "", err
	}
	for _, rule := range t.ExcludeDeferred {
		if !strings.HasPrefix(command, rule.Prefix) {
			continue
		}
		replacement, err := rule.replacement(deferred, t.TestSuffix, true)
		if err != nil {
			return "", err
		}
		command = replacement + strings.TrimPrefix(command, rule.Prefix)
		return command, plainCommand(command, t.TestSuffix, true)
	}
	return "", fmt.Errorf("exclude-deferred requires command %q to begin with a declared runner prefix", command)
}

// Option is what a project carries where it is marked: an own part of its toolchain by the
// option's markers, any project by its tracked image descriptor. Its instructions, layers,
// stubs, capabilities and link sets. A component's toolchain's option, marked at the
// component's path, adds its commands to the component's lane.
type Option struct {
	Markers      []Mark   `toml:"markers"`
	Validation   []string `toml:"validation"`
	Layers       []string `toml:"layers"`
	Stubs        []string `toml:"stubs"`
	Capabilities []string `toml:"capabilities"`
	Links        []string `toml:"links"`
	Commands     []string `toml:"commands"`
}

// options are the toolchain's options, in the order their layers render.
func (t *Toolchain) options() []*Option {
	return slices.DeleteFunc([]*Option{t.Package, t.Images}, func(option *Option) bool { return option == nil })
}

type Lane struct {
	Host         string            `toml:"host"`
	Name         string            `toml:"name"`
	Runner       string            `toml:"runner"`
	Timeout      int               `toml:"timeout"`
	Capabilities []string          `toml:"capabilities"`
	Env          map[string]string `toml:"env"`
	Commands     []string          `toml:"commands"`
	Tests        []string          `toml:"tests"`
}

type Target struct {
	Capabilities []string `toml:"capabilities"`
	Hosts        []string `toml:"hosts"`
	Develop      []string `toml:"develop"`
	Checks       *Checks  `toml:"checks"`
	Commands     []string `toml:"commands"`
	Tests        []string `toml:"tests"`
}

// Checks are a selected target's tests, which run beside the own part's lane, each lane of
// its components of the toolchains components names, and each of those lanes' mode lanes, by the
// commands its modes name, in entries of their own: each runs its lane's sync, then its tests on a
// share of the files under the lane's path that files names, at most per-entry, dealt round-robin
// in their sorted order into no more entries than the run's KEROACK_EXECUTORS, where it names them; {files} spells a share's files. The entries run
// where hosts say, with capabilities beyond their lane's.
type Checks struct {
	Components   []string            `toml:"components"`
	Hosts        []string            `toml:"hosts"`
	Capabilities []string            `toml:"capabilities"`
	Files        string              `toml:"files"`
	PerEntry     int                 `toml:"per-entry"`
	Modes        map[string][]string `toml:"modes"`
}

// Mode selects a non-light lane's tests. Find selects files for target shards.
type Mode struct {
	Find    string   `toml:"find"`
	Select  string   `toml:"select"`
	Timeout int      `toml:"timeout"`
	Tests   []string `toml:"tests"`
}

// ModeRule is when a test mode's lanes run, in the order the plan adds them: the triggers that
// select them, whether a part runs one alone, beside its first eligible lane, and whether a lane
// that fails fails the checks. Label names the lanes of a mode a toolchain runs in lanes of its own.
// Its tests run offline, with neither the network nor the local Docker daemon, read-only, but
// for their toolchain's scratch and temporary directories, as it says.
// A lane of a mode that reruns retries a failed test by its toolchain's runner, as its tests
// rule says, and one that then passes is flaky. A lane of a mode that asks for the grant runs
// only with the user's.
type ModeRule struct {
	Hosts     []string `toml:"hosts"`
	Name      string   `toml:"name"`
	Label     string   `toml:"label"`
	Triggers  []string `toml:"triggers"`
	Once      bool     `toml:"once"`
	Blocking  bool     `toml:"blocking"`
	Offline   bool     `toml:"offline"`
	ReadOnly  bool     `toml:"read-only"`
	Reruns    bool     `toml:"reruns"`
	Grant     bool     `toml:"grant"`
	Placement string   `toml:"placement"`
	Runner    string   `toml:"runner"`
	Job       string   `toml:"job"`
}

// SelfHosted are the runners of the modes placed self-hosted, whose lanes run on the machine.
func (r *Registry) SelfHosted() []string {
	var runners []string
	for _, rule := range r.Modes {
		if rule.Placement == "self-hosted" {
			runners = append(runners, rule.Runner)
		}
	}
	return runners
}

// triggers are the runs that select lanes: a change before it lands, its landing, the weekly
// full suite, a release, and any run the user grants billable tests.
var triggers = []string{"candidate", "landing", "weekly", "release", "grant"}

type Platform struct {
	Label   string `toml:"label"`
	Runner  string `toml:"runner"`
	Host    string `toml:"host"`
	Timeout int    `toml:"timeout"`
}

type Check struct {
	What string `toml:"what" json:"what"`
	Run  string `toml:"run" json:"run"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// LoadRegistry reads and checks the registry file; any key it does not model fails.
func LoadRegistry(path string) (*Registry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	defer file.Close()
	return ReadRegistry(file)
}

// ReadRegistry reads and checks a registry, such as a committed blob on standard input.
func ReadRegistry(input io.Reader) (*Registry, error) {
	var registry Registry
	meta, err := toml.NewDecoder(input).Decode(&registry)
	if err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("registry: unknown key %s", undecoded[0])
	}
	if err := lowercase(meta, "env"); err != nil {
		return nil, fmt.Errorf("registry: %w", err)
	}
	for key, command := range map[string]string{"job": registry.Project.Commands.Job, "own-job": registry.Project.Commands.OwnJob} {
		if meta.IsDefined("project", "commands") && command == "" {
			return nil, fmt.Errorf("registry: [project.commands] names no %s", key)
		}
	}
	// A project's descriptor marks it, and what it then carries links nothing.
	for _, entry := range []struct {
		name   string
		option *Option
	}{{"ci", registry.Project.CI}, {"images", registry.Project.Images}} {
		for _, key := range []string{"markers", "links"} {
			if meta.IsDefined("project", entry.name, key) {
				return nil, fmt.Errorf("registry: [project.%s] names no %s", entry.name, key)
			}
		}
		// What it provisions is named as the registry's names are.
		if entry.option != nil && slices.ContainsFunc(entry.option.Capabilities, func(name string) bool { return !namePattern.MatchString(name) }) {
			return nil, fmt.Errorf("registry: [project.%s] names an invalid capability: %q", entry.name, entry.option.Capabilities)
		}
	}
	for name, toolchain := range registry.Toolchains {
		if toolchain.ComponentOf == "" {
			continue
		}
		source, ok := registry.Toolchains[toolchain.ComponentOf]
		if !ok || source.ComponentOf != "" || toolchain.Modes != nil {
			return nil, fmt.Errorf("registry: %s takes the modes of %s, a toolchain with modes of its own, and keeps none", name, toolchain.ComponentOf)
		}
		source.componentForm = name
		toolchain.Modes = source.Modes
		if meta.IsDefined("toolchains", name, "mode-check") || meta.IsDefined("toolchains", name, "mode-join") {
			return nil, fmt.Errorf("registry: %s inherits mode-check and mode-join from %s", name, toolchain.ComponentOf)
		}
		for _, key := range []string{"exclude-deferred", "test-suffix", "targets", "links", "shared"} {
			if meta.IsDefined("toolchains", name, key) {
				return nil, fmt.Errorf("registry: %s inherits %s from %s", name, key, toolchain.ComponentOf)
			}
		}
		toolchain.ModeCheck, toolchain.ModeJoin = source.ModeCheck, source.ModeJoin
		toolchain.ExcludeDeferred = slices.Clone(source.ExcludeDeferred)
		toolchain.TestSuffix = source.TestSuffix
		toolchain.Links = slices.Clone(source.Links)
		toolchain.Shared = source.Shared
		if toolchain.Trees || toolchain.PlatformsFile != "" {
			toolchain.Targets = source.Targets
		}
		if toolchain.Tests != nil && source.Tests != nil {
			toolchain.Tests.Indirect = cmp.Or(toolchain.Tests.Indirect, source.Tests.Indirect)
		}
	}
	return &registry, registry.check()
}

// lowercase fails on a key spelled in any other case, up to a free-form table's keys: the
// decoder matches fields regardless of case, which would let "Platforms" stand for "platforms".
func lowercase(meta toml.MetaData, free string) error {
	for _, key := range meta.Keys() {
		for _, part := range key {
			if part == free {
				break
			}
			if part != strings.ToLower(part) {
				return fmt.Errorf("key %s must be lowercase", key)
			}
		}
	}
	return nil
}

func (r *Registry) check() error {
	for name, report := range r.Reports {
		if report.NoTestsExit < 0 || report.NoTestsExit >= 128 {
			return fmt.Errorf("registry: report %s no-tests-exit must be between 1 and 127", name)
		}
	}
	for _, trigger := range triggers {
		if _, err := r.Stages[trigger].policy(); err != nil {
			return fmt.Errorf("registry: stage of %s: %w", trigger, err)
		}
	}
	for _, row := range r.PinReach {
		if _, _, err := row.Reach.scope(); err != nil {
			return fmt.Errorf("registry: %w", err)
		}
	}
	if last := r.PinReach[max(len(r.PinReach)-1, 0):]; !slices.ContainsFunc(last, func(row PinReach) bool { return slices.Contains(row.Paths, "**") }) {
		return fmt.Errorf("registry: the last pin-reach row reaches every path (\"**\")")
	}
	for system := range r.Env {
		if !namePattern.MatchString(system) {
			return fmt.Errorf("registry: invalid environment host %q", system)
		}
	}
	rules := map[string]ModeRule{}
	for _, rule := range r.Modes {
		// A mode that blocks nothing may be scheduled nowhere: its lanes run when asked by name.
		if _, twice := rules[rule.Name]; twice || !namePattern.MatchString(rule.Name) || len(rule.Triggers) == 0 && rule.Blocking {
			return fmt.Errorf("registry: mode %q needs a name of its own and triggers", rule.Name)
		}
		for _, trigger := range rule.Triggers {
			if !slices.Contains(triggers, trigger) {
				return fmt.Errorf("registry: mode %s names an unknown trigger %q", rule.Name, trigger)
			}
		}
		for _, host := range rule.Hosts {
			if _, ok := r.Env[host]; !ok {
				return fmt.Errorf("registry: mode %s names an unknown host %q", rule.Name, host)
			}
		}
		rules[rule.Name] = rule
	}
	if _, ok := rules["light"]; !ok {
		return fmt.Errorf("registry: modes needs light, the mode of a toolchain's own lanes")
	}
	for _, row := range r.PinReach {
		if _, every, _ := row.Reach.scope(); every != (len(row.Modes) > 0) ||
			slices.ContainsFunc(row.Modes, func(mode string) bool { _, known := rules[mode]; return !known }) {
			return fmt.Errorf("registry: a suites pin-reach row names the modes it reaches, another none: %s %v", row.Reach, row.Modes)
		}
	}
	for name, platform := range r.Platforms {
		_, knownHost := r.Env[platform.Host]
		if !namePattern.MatchString(name) || platform.Label == "" || platform.Runner == "" ||
			!knownHost || platform.Timeout < 1 {
			return fmt.Errorf("registry: platform %s needs a label, a runner, a host and a timeout", name)
		}
	}
	if err := r.checkLane("quality", "the project", r.quality(&Toolchain{})); err != nil {
		return err
	}
	for name, starter := range r.Starters {
		toolchain, ok := r.Toolchains[starter.Toolchain]
		if !ok || len(toolchain.Layers) == 0 {
			return fmt.Errorf("registry: starter %s needs a toolchain of a project's own part: %q", name, starter.Toolchain)
		}
		if err := toolchain.checkModes(starter.Modes, "starter "+name); err != nil {
			return fmt.Errorf("registry: %w", err)
		}
	}
	for name, toolchain := range r.Toolchains {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("registry: invalid toolchain name %q", name)
		}
		// Detection reads a toolchain's markers, and its options': each has one.
		for _, marks := range slices.Concat([][]Mark{toolchain.Markers}, optionMarks(toolchain)) {
			if len(marks) == 0 {
				return fmt.Errorf("registry: %s and each of its options needs markers", name)
			}
			for _, mark := range marks {
				if _, err := mark.sign(); err != nil {
					return fmt.Errorf("registry: %s: %w", name, err)
				}
			}
		}
		// A toolchain whose lane runs no tests, such as a repository's audit, needs no tests rule.
		tested := len(toolchain.Modes) > 0 || toolchain.Lane != nil && len(toolchain.Lane.Tests) > 0
		if toolchain.Tests == nil && tested || toolchain.Tests != nil && (len(toolchain.Tests.Tests) == 0 || len(toolchain.Tests.Code) == 0 || toolchain.Tests.Run == "") {
			return fmt.Errorf("registry: %s needs a tests rule naming tests, code and run", name)
		}
		if len(toolchain.Modes) > 0 {
			if toolchain.Lane != nil && len(toolchain.Lane.Tests) == 0 {
				return fmt.Errorf("registry: %s defines modes but its lane runs no tests: give it light tests or remove its modes", name)
			}
			if toolchain.Lane == nil && (len(toolchain.Layers) == 0 || !slices.ContainsFunc(slices.Collect(maps.Values(toolchain.Targets)), func(target Target) bool { return len(target.Tests) > 0 })) {
				return fmt.Errorf("registry: %s defines modes but has no light testing entry", name)
			}
			if toolchain.ModeCheck == "" {
				return fmt.Errorf("registry: %s defines modes but names no mode-check", name)
			}
		}
		if toolchain.ModeJoin != "" && !strings.Contains(toolchain.ModeCheck, "{select}") {
			return fmt.Errorf("registry: %s names mode-join without a mode-check using {select}", name)
		}
		if err := r.checkExcludeDeferred(name, toolchain); err != nil {
			return err
		}
		links := slices.Concat(r.Project.Links, toolchain.Links)
		for _, option := range toolchain.options() {
			links = append(links, option.Links...)
		}
		for _, set := range links {
			if _, ok := r.Links[set]; !ok {
				return fmt.Errorf("registry: %s names an unknown link set %s", name, set)
			}
		}
		for _, host := range toolchain.Hosts {
			if _, ok := r.Env[host]; !ok {
				return fmt.Errorf("registry: %s develops on an unknown host %q", name, host)
			}
		}
		if toolchain.Lane != nil {
			if err := r.checkLane(name, name, *toolchain.Lane); err != nil {
				return err
			}
		}
		for mode, definition := range toolchain.Modes {
			if rule, ok := rules[mode]; !ok || mode == "light" || rule.Label == "" || definition.Timeout < 1 || len(definition.Tests) == 0 {
				return fmt.Errorf("registry: mode %s of %s must be a labeled mode of the modes table but light, with a timeout and tests", mode, name)
			}
			if _, err := regexp.Compile(definition.Find); err != nil {
				return fmt.Errorf("registry: mode %s of %s needs a find pattern: %v", mode, name, err)
			}
			if strings.Contains(toolchain.ModeCheck, "{select}") && (definition.Select == "" || !strings.Contains(definition.Tests[0], "{select}")) {
				return fmt.Errorf("registry: mode %s of %s needs select and a test command using {select}", mode, name)
			}
		}
		if toolchain.Tests != nil && toolchain.Tests.RecordsImpact {
			var selecting []string
			if toolchain.Lane != nil {
				selecting = append(selecting, toolchain.Lane.Tests...)
			}
			for mode, definition := range toolchain.Modes {
				if slices.Contains(rules[mode].Triggers, "candidate") {
					selecting = append(selecting, definition.Tests...)
				}
			}
			if slices.ContainsFunc(selecting, func(test string) bool { return !strings.Contains(test, "{selected}") }) {
				return fmt.Errorf("registry: %s records impact, so each test command a candidate runs selects by its {selected}", name)
			}
		}
		if len(toolchain.Targets) > 0 && toolchain.Trees == (toolchain.PlatformsFile != "") {
			return fmt.Errorf("registry: %s builds targets for the platforms either its trees or its platforms file names", name)
		}
		for platform, target := range toolchain.Targets {
			if _, ok := r.Platforms[platform]; !ok || len(target.Commands) == 0 {
				return fmt.Errorf("registry: target %s of %s needs a known platform and commands", platform, name)
			}
			if err := target.Checks.check(r, toolchain); err != nil {
				return fmt.Errorf("registry: checks of target %s of %s %w", platform, name, err)
			}
			for _, host := range target.Hosts {
				if _, ok := r.Env[host]; !ok {
					return fmt.Errorf("registry: target %s of %s names an unknown host %q", platform, name, host)
				}
			}
		}
		for _, check := range append(slices.Clone(r.Project.Doctor), toolchain.Doctor...) {
			if check.What == "" || check.Run == "" {
				return fmt.Errorf("registry: a doctor check of %s needs what and run", name)
			}
		}
	}
	return nil
}

// optionMarks are the markers of each of the toolchain's options.
func optionMarks(toolchain *Toolchain) [][]Mark {
	var marks [][]Mark
	for _, option := range toolchain.options() {
		marks = append(marks, option.Markers)
	}
	return marks
}

// check fails checks whose entries would not each run a share of the files, of one of the modes,
// light's included, of their toolchain and each component toolchain they name, on known hosts.
func (c *Checks) check(r *Registry, toolchain *Toolchain) error {
	if c == nil {
		return nil
	}
	if toolchain.Lane == nil {
		return fmt.Errorf("its checks run beside its own part's lane")
	}
	toolchains := []*Toolchain{toolchain}
	for _, name := range c.Components {
		component, known := r.Toolchains[name]
		if !known || !component.runsAsComponent() {
			return fmt.Errorf("name a toolchain a component runs: %q", name)
		}
		toolchains = append(toolchains, component)
	}
	for mode, tests := range c.Modes {
		undefined := slices.ContainsFunc(toolchains, func(toolchain *Toolchain) bool {
			row, defined := toolchain.Modes[mode]
			return !defined || row.Find == ""
		})
		if c.PerEntry < 1 || mode != "light" && undefined ||
			slices.ContainsFunc(tests, func(test string) bool { return !strings.Contains(test, "{files}") }) {
			return fmt.Errorf("run a share of at least one file in a mode of the toolchain, by its {files}: %s", mode)
		}
	}
	for _, host := range c.Hosts {
		if _, ok := r.Env[host]; !ok {
			return fmt.Errorf("name an unknown host %q", host)
		}
	}
	return nil
}

// checkLane fails a lane without a known host, a name, a runner, a timeout, and commands or tests.
func (r *Registry) checkLane(id, owner string, lane Lane) error {
	if _, ok := r.Env[lane.Host]; !ok {
		return fmt.Errorf("registry: lane %s of %s needs a known host: %q", id, owner, lane.Host)
	}
	if !namePattern.MatchString(id) || lane.Name == "" || lane.Runner == "" || lane.Timeout < 1 ||
		len(lane.Commands)+len(lane.Tests) == 0 {
		return fmt.Errorf("registry: lane %s of %s needs a name, a runner, a timeout and commands or tests", id, owner)
	}
	return nil
}

// runsAsComponent reports whether a component runs this toolchain's lane directly, rather than
// through its component form.
func (t *Toolchain) runsAsComponent() bool { return t.Lane != nil && t.componentForm == "" }

// toolchain is the named toolchain, an empty one for a project without its own part.
func (r *Registry) toolchain(name string) *Toolchain {
	if toolchain, ok := r.Toolchains[name]; ok {
		return toolchain
	}
	return &Toolchain{}
}

// quality is the project's quality lane where toolchain's part is the project's own: the
// registry's, then the toolchain's capabilities and commands.
func (r *Registry) quality(toolchain *Toolchain) Lane {
	quality := r.Project.Quality
	return Lane{Host: quality.Host, Name: quality.Name, Runner: quality.Runner, Timeout: quality.Timeout,
		Capabilities: slices.Concat(quality.Capabilities, toolchain.Quality.Capabilities), Env: quality.Env,
		Commands: slices.Concat(quality.Commands, toolchain.Quality.Commands)}
}

// targets are the toolchain's platforms in a fixed order.
func (t *Toolchain) targets() []string {
	return slices.Sorted(maps.Keys(t.Targets))
}

// Description is what scaffolding needs of a starter before a project exists, or of a managed
// project's marker when it reruns: its name and the platforms it builds for. Rules and skills are
// the project's link sets; known rules and skills are every set's, which a rerun drops where the
// project claims none.
type Description struct {
	Schema      int      `json:"schema"`
	Toolchain   string   `json:"toolchain"`
	Name        string   `json:"name,omitempty"`
	Layers      []string `json:"layers"`
	Platforms   []string `json:"platforms"`
	Selected    []string `json:"selected"`
	Rules       []string `json:"rules"`
	Skills      []string `json:"skills"`
	KnownRules  []string `json:"known_rules"`
	KnownSkills []string `json:"known_skills"`
	Reserved    []string `json:"reserved"`
}

// Describe names what project create renders from a starter: its toolchain's layers, then its own,
// its toolchain's platforms, with the selection that platforms (a comma-separated list, or all)
// makes, and its reserved names.
func (r *Registry) Describe(name, platforms string) (*Description, error) {
	starter, ok := r.Starters[name]
	if !ok {
		return nil, fmt.Errorf("unsupported starter: %s", name)
	}
	// The starter carries each option whose layers it renders.
	var options []*Option
	toolchain := r.toolchain(starter.Toolchain)
	for _, option := range toolchain.options() {
		if !slices.ContainsFunc(option.Layers, func(layer string) bool { return !slices.Contains(starter.Layers, layer) }) {
			options = append(options, option)
		}
	}
	out := r.describe(starter.Toolchain, options, nil)
	out.Layers = slices.Concat(r.Project.Layers, toolchain.Layers, starter.Layers)
	out.Reserved = sorted(starter.Reserved)
	if platforms == "" {
		return out, nil
	}
	if platforms == "all" {
		out.Selected = out.Platforms
		return out, nil
	}
	selected, err := r.Toolchains[starter.Toolchain].selection(strings.Split(platforms, ","), "--platforms")
	out.Selected = selected
	return out, err
}

// describe names what a project whose own part is the named toolchain, with options and any
// opt-in project link sets, renders: its layers, platforms and link sets.
func (r *Registry) describe(name string, options []*Option, extraLinks []string) *Description {
	toolchain := r.toolchain(name)
	out := &Description{Schema: 2, Toolchain: name, Layers: append(append([]string{}, r.Project.Layers...), toolchain.Layers...),
		Platforms: toolchain.targets(), Selected: []string{}, Rules: []string{}, Skills: []string{},
		KnownRules: []string{}, Reserved: []string{}}
	links := slices.Concat(r.Project.Links, toolchain.Links)
	for _, option := range options {
		out.Layers, links = append(out.Layers, option.Layers...), append(links, option.Links...)
	}
	links = append(links, extraLinks...)
	seen := map[string]bool{}
	for _, set := range links {
		if seen[set] {
			continue
		}
		seen[set] = true
		out.Rules = append(out.Rules, r.Links[set].Rules...)
		out.Skills = append(out.Skills, r.Links[set].Skills...)
	}
	for _, set := range r.Links {
		out.KnownRules, out.KnownSkills = append(out.KnownRules, set.Rules...), append(out.KnownSkills, set.Skills...)
	}
	out.KnownRules, out.KnownSkills = sorted(out.KnownRules), sorted(out.KnownSkills)
	return out
}

func (r *Registry) checkExcludeDeferred(name string, toolchain *Toolchain) error {
	if len(toolchain.ExcludeDeferred) == 0 {
		return nil
	}
	for index, rule := range toolchain.ExcludeDeferred {
		if rule.Prefix == "" {
			return fmt.Errorf("registry: exclude-deferred[%d] of %s needs prefix", index, name)
		}
		if !strings.Contains(rule.With, "{modes}") {
			return fmt.Errorf("registry: exclude-deferred[%d] of %s names no {modes} in with", index, name)
		}
		if rule.Join == "" {
			return fmt.Errorf("registry: exclude-deferred[%d] of %s needs join", index, name)
		}
	}
	for _, scoped := range executionScopes {
		if !scoped.excludeDeferredModes {
			continue
		}
		for index, rule := range toolchain.ExcludeDeferred {
			if _, err := rule.replacement(scoped.deferModes, toolchain.TestSuffix, false); err != nil {
				return fmt.Errorf("registry: exclude-deferred[%d] of %s: %w", index, name, err)
			}
		}
		retained := func(mode string) bool {
			return !slices.Contains(scoped.deferModes, mode) && (scoped.selfHosted || r.rule(mode).Placement != "self-hosted")
		}
		var commands []string
		if toolchain.Lane != nil {
			commands = append(commands, toolchain.Lane.Tests...)
		}
		for _, target := range toolchain.Targets {
			commands = append(commands, target.Tests...)
			if target.Checks == nil {
				continue
			}
			for mode, list := range target.Checks.Modes {
				if retained(mode) {
					for _, cmd := range list {
						commands = append(commands, strings.ReplaceAll(cmd, "{select}", toolchain.Modes[mode].Select))
					}
				}
			}
		}
		for mode, definition := range toolchain.Modes {
			if retained(mode) {
				for _, cmd := range definition.Tests {
					commands = append(commands, strings.ReplaceAll(cmd, "{select}", definition.Select))
				}
			}
		}
		for _, cmd := range commands {
			if !slices.ContainsFunc(toolchain.ExcludeDeferred, func(rule ExcludeRule) bool { return strings.HasPrefix(cmd, rule.Prefix) }) {
				return fmt.Errorf("registry: %s: exclude-deferred requires command %q to begin with a declared runner prefix", name, cmd)
			}
		}
	}
	return nil
}

// describeMarker names what a detected project renders, uniting its own part's, its components'
// and any explicit project.links link sets.
func (r *Registry) describeMarker(marker *Marker) *Description {
	var extra []string
	for _, name := range slices.Sorted(maps.Keys(marker.Components)) {
		found := marker.detected.components[name]
		if toolchain := r.Toolchains[found.toolchain]; toolchain != nil {
			extra = append(extra, toolchain.Links...)
		}
		for _, option := range found.options {
			extra = append(extra, option.Links...)
		}
	}
	extra = append(extra, marker.Project.Links...)
	return r.describe(marker.detected.toolchain, marker.detected.options, extra)
}

// DescribeProject describes what root renders as its parts' toolchains are detected: its own
// part's, its marker's name and the platforms it builds for, without planning its lanes.
func (r *Registry) DescribeProject(root string) (*Description, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	description := r.describeMarker(marker)
	description.Name, description.Selected = marker.Project.Name, marker.detected.platforms
	return description, nil
}

// selection orders the requested platforms as the toolchain lists them.
func (t *Toolchain) selection(requested []string, field string) ([]string, error) {
	if len(t.Targets) == 0 {
		return nil, fmt.Errorf("%s requires a toolchain with platforms", field)
	}
	seen := map[string]bool{}
	for _, item := range requested {
		if _, ok := t.Targets[item]; !ok {
			return nil, fmt.Errorf("unsupported platform %q", item)
		}
		if seen[item] {
			return nil, fmt.Errorf("duplicate platform: %s", item)
		}
		seen[item] = true
	}
	selected := []string{}
	for _, name := range t.targets() {
		if seen[name] {
			selected = append(selected, name)
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("%s must not be empty", field)
	}
	return selected, nil
}

type rendering struct {
	layers, stubs, shared             []string
	components, validation, preCommit []string
	templates                         map[string]string
	// sources name the layers' template of each stub a component's option keeps at its path.
	sources map[string]string
	// platforms label the platforms the project builds for.
	platforms []string
}

// rendering selects declarations only: the project's own part first, its options after it, then
// components by name. Components contribute shared templates, instructions and hooks, and their
// options' stubs at their own paths, whose layers supply them; they add no root stub.
func (r *Registry) rendering(marker *Marker) rendering {
	own := r.toolchain(marker.detected.toolchain)
	out := rendering{
		layers: append(append([]string{}, r.Project.Layers...), own.Layers...),
		stubs:  append([]string{}, r.Project.Stubs...), shared: slices.Clone(r.Shared), templates: map[string]string{}, sources: map[string]string{},
		components: slices.Sorted(maps.Keys(marker.Components)),
		preCommit:  slices.Clone(own.PreCommit),
	}
	for _, platform := range marker.detected.platforms {
		out.platforms = append(out.platforms, r.Platforms[platform].Label)
	}
	validations := [][]string{own.Validation}
	for _, option := range marker.detected.options {
		out.layers, out.stubs = append(out.layers, option.Layers...), append(out.stubs, option.Stubs...)
		validations = append(validations, option.Validation)
	}
	toolchains := []*Toolchain{own}
	for _, name := range out.components {
		found := marker.detected.components[name]
		toolchain := r.Toolchains[found.toolchain]
		toolchains, validations = append(toolchains, toolchain), append(validations, toolchain.Validation)
		for _, option := range found.options {
			out.layers = append(out.layers, option.Layers...)
			for _, stub := range option.Stubs {
				target := path.Join(found.path, stub)
				out.stubs, out.sources[target] = append(out.stubs, target), stub
			}
		}
	}
	for _, path := range slices.Concat(validations...) {
		if !slices.Contains(out.validation, path) {
			out.validation = append(out.validation, path)
		}
	}
	for _, toolchain := range toolchains {
		for _, file := range slices.Sorted(maps.Keys(toolchain.Shared)) {
			if _, held := out.templates[file]; !held {
				if !slices.Contains(out.shared, file) {
					out.shared = append(out.shared, file)
				}
				out.templates[file] = toolchain.Shared[file]
			}
		}
		for _, layer := range toolchain.PreCommit {
			if !slices.Contains(out.preCommit, layer) {
				out.preCommit = append(out.preCommit, layer)
			}
		}
	}
	return out
}

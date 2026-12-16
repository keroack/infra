package project

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
)

// TestRule is a toolchain's test-first rule: globs under the part's path for a change's tests, their
// support and its code, and the command that runs given test files fail-fast after the sync;
// the manifests a change to which runs every test, and whether a recorder maps its tests' impact.
type TestRule struct {
	Tests         []string `toml:"tests"`
	Support       []string `toml:"support"`
	Code          []string `toml:"code"`
	Run           string   `toml:"run"`
	Reruns        string   `toml:"reruns"`
	Report        string   `toml:"report"`
	Collect       string   `toml:"collect"`
	Manifests     []string `toml:"manifests"`
	RecordsImpact bool     `toml:"records-impact"`
	// Indirect matches tags the shard's find pattern cannot read, such as a name.
	Indirect string `toml:"indirect"`
	// Select is bash whose positional parameters are the selected test files, from the part's
	// path, and which prints, each NUL-terminated, the arguments its runner takes for them.
	Select string `toml:"select"`
}

// selecting is command, which takes the selected test files by its {selected}, taking instead
// the arguments the rule's Select prints for them, once a group where an empty argument ends
// each; a Select that fails, run with the command's options, fails the command. Arguments that
// spell, each quoted, past the bound a selection's files keep to fail the command where it
// refuses them, reporting its refusal, and otherwise take what Select prints for no file, the
// mode's every test.
func (t *TestRule) selecting(command string, refuse bool) string {
	if t == nil || t.Select == "" || !strings.Contains(command, "{selected}") {
		return command
	}
	selection := func(files string) string {
		return "(set -- " + files + "; " + t.Select + ") | mapfile -d '' -t selected; "
	}
	limit := strconv.Itoa(spelledLimit)
	past := selection("")
	if refuse {
		past = "printf '%s' '" + RefusedSize.Report() + "' > \"$KEROACK_REPORT\"; echo 'the arguments for the requested test files spell past the " + limit + " characters a command line holds: request fewer' >&2; exit 2; "
	}
	return "shopt -s lastpipe; " + selection("{selected}") + `spelled="${selected[*]}"; (( ${#spelled} + 3 * ${#selected[@]} <= ` + limit + " )) || { " +
		past + `}; group=() ran=0; for argument in "${selected[@]}" ''; do if [[ -n $argument ]]; then group+=("$argument"); ` +
		`elif (( ${#group[@]} || ! ran )); then ` + strings.ReplaceAll(command, "{selected}", `"${group[@]}"`) + "; group=() ran=1; fi; done"
}

// Classified is a path's class in the part of the repository that claims it: test, support,
// code or other, which no part claims.
type Classified struct {
	Path      string `json:"path"`
	Component string `json:"component,omitempty"`
	Class     string `json:"class"`
}

// TestRun is one part's share of a test run: its sync, then its rule's command on its files,
// from its path, which records its runner's account for Report, its report's filter, with the
// capabilities its toolchain names, with its options' and the project's for its own part, and
// every tool its part declares, and the variables that tell its runner the modes it declares.
type TestRun struct {
	Component    string            `json:"component,omitempty"`
	Path         string            `json:"path"`
	Commands     []string          `json:"commands"`
	Report       string            `json:"report,omitempty"`
	Capabilities []string          `json:"capabilities"`
	Env          map[string]string `json:"env,omitempty"`
}

// Refusal is why a test run refused to run its tests, which its report names.
type Refusal string

const (
	// RefusedSize is a request whose files or runner arguments spell past what a command line holds.
	RefusedSize Refusal = "size"
	// RefusedTools is a run whose provisioned tools are not ready.
	RefusedTools Refusal = "tools"
	// RefusedUnclaimed is a request naming a file no part claims as a test.
	RefusedUnclaimed Refusal = "unclaimed"
)

// Report is the report of a run refused for r: incomplete, having run no test.
func (r Refusal) Report() string {
	return `{"complete":false,"refused":"` + string(r) + `","flaky":[],"tests":[]}`
}

// Refused is the error that refused a run, for its Reason.
type Refused struct {
	Reason Refusal
	Msg    string
}

func (r Refused) Error() string { return r.Msg }

// RanNone reports whether a whole run of lane, of a mode its part declares, that blocks and needs
// no grant, ran none of its tests: its report, report's JSON, names none that passed or failed,
// and one it cannot read fails.
func (r *Registry) RanNone(root string, lane Planned, report []byte) (bool, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return false, err
	}
	if rule := r.rule(lane.Mode); !slices.Contains(marker.modes(lane.Component), lane.Mode) || rule.Grant || !rule.Blocking {
		return false, nil
	}
	var ran struct{ Tests []struct{ Outcome string } }
	if err := json.Unmarshal(report, &ran); err != nil {
		return false, fmt.Errorf("lane %s's report: %w", lane.ID, err)
	}
	return !slices.ContainsFunc(ran.Tests, func(test struct{ Outcome string }) bool { return test.Outcome == "passed" || test.Outcome == "failed" }), nil
}

// part is the project's own or one of its components, with its toolchain, its toolchain's rule
// and sync, and the capabilities its tests run with.
type part struct {
	component, path, toolchain string
	rule                       *TestRule
	sync, reads, capabilities  []string
}

// parts are root's own part and components that test, the deepest path first and the project's
// before a component at its own path, so the most specific claim wins.
func (r *Registry) parts(root string) ([]part, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	var parts []part
	if own := r.toolchain(marker.detected.toolchain); own.Tests != nil {
		sync, err := hooked(root, append(slices.Clone(r.Project.Sync), own.Sync...), marker)
		if err != nil {
			return nil, err
		}
		capabilities := slices.Clone(own.Capabilities)
		for _, option := range marker.detected.options {
			capabilities = append(capabilities, option.Capabilities...)
		}
		capabilities = append(capabilities, r.Project.Capabilities...)
		parts = append(parts, part{"", ".", marker.detected.toolchain, own.Tests, sync, nil, capabilities})
	}
	for _, name := range slices.Sorted(maps.Keys(marker.Components)) {
		component := marker.Components[name]
		toolchain := r.Toolchains[component.toolchain]
		if toolchain.Tests == nil {
			continue
		}
		sync, err := componentHooked(root, name, component, toolchain.Sync)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part{name, component.Path, component.toolchain, toolchain.Tests, sync, component.Reads, toolchain.Capabilities})
	}
	depth := func(dir string) int {
		if dir == "." {
			return 0
		}
		return strings.Count(dir, "/") + 1
	}
	slices.SortStableFunc(parts, func(a, b part) int { return depth(b.path) - depth(a.path) })
	return parts, nil
}

// within is file's path, from the repository root, from the part's, when the part holds it.
func (p part) within(file string) (string, bool) {
	relative := path.Clean(file)
	if p.path == "." {
		return relative, relative != ".." && !strings.HasPrefix(relative, "../")
	}
	return strings.CutPrefix(relative, p.path+"/")
}

// classify is file's class in the part, from the repository root, and its path from the part's.
func (p part) classify(file string) (string, string) {
	relative, within := p.within(file)
	if p.rule != nil && within {
		for _, class := range []struct {
			name  string
			globs []string
		}{{"test", p.rule.Tests}, {"support", p.rule.Support}, {"code", p.rule.Code}} {
			for _, glob := range class.globs {
				if globPattern(glob).MatchString(relative) {
					return class.name, relative
				}
			}
		}
	}
	return "other", relative
}

// Classify sorts paths, relative to root, into test, support, code or other, each in the most
// specific part whose rule claims it.
func (r *Registry) Classify(root string, paths []string) ([]Classified, error) {
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	out := []Classified{}
	for _, file := range paths {
		entry := Classified{Path: file, Class: "other"}
		for _, part := range parts {
			if class, _ := part.classify(file); class != "other" {
				entry.Component, entry.Class = part.component, class
				break
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// Affected names the parts changed paths, relative to root, reach, the project's ("") first and
// then its components' by name: a path reaches the most specific part whose tests rule claims
// it, and a path no rule claims, such as a manifest, a script or the Infra pin, every part,
// whose tests may read it.
func (r *Registry) Affected(root string, changed []string) ([]string, error) {
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	reached := map[string]bool{}
	for _, file := range changed {
		claimed := false
		for _, part := range parts {
			if class, _ := part.classify(file); class != "other" {
				reached[part.component], claimed = true, true
				break
			}
		}
		if !claimed {
			for _, part := range parts {
				reached[part.component] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(reached)), nil
}

// Test plans a fail-fast run of test files, relative to root: for each part claiming some as
// tests, in the order the files name them, its sync and then its rule's command on them, from
// its path. A file no part claims as a test fails the plan, and so do a part's files that spell
// past the bound a selection keeps to, which its runner, run whole, would outgrow.
func (r *Registry) Test(root, host string, files []string) ([]TestRun, error) {
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	owned := map[int][]string{}
	var order []int
	for _, file := range files {
		owner := -1
		for index, part := range parts {
			if class, relative := part.classify(file); class == "test" {
				owner = index
				if owned[index] == nil {
					order = append(order, index)
				}
				owned[index] = append(owned[index], relative)
				break
			}
		}
		if owner < 0 {
			return nil, Refused{RefusedUnclaimed, fmt.Sprintf("no part of the project claims %s as a test", file)}
		}
	}
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	runs := []TestRun{}
	for _, index := range order {
		var quoted []string
		for _, file := range owned[index] {
			quoted = append(quoted, config.ShellQuote(file))
		}
		part := parts[index]
		report := r.Reports[part.rule.Report]
		selected := strings.Join(quoted, " ")
		if len(selected) > spelledLimit {
			return nil, Refused{RefusedSize, fmt.Sprintf("the %d test files requested of part %q spell %d characters, past the %d a command line holds: request fewer",
				len(quoted), part.component, len(selected), spelledLimit)}
		}
		commands := slices.Clone(part.sync)
		for position, command := range commands {
			commands[position] = strings.ReplaceAll(command, "{root}", root)
		}
		command := part.rule.Run
		if operator := marker.goOperatorE2E(part.component); len(operator) > 0 {
			if command, err = operator.command(command, report.Record, r.toolchain(part.toolchain).Modes["e2e"].Select); err != nil {
				return nil, err
			}
		}
		commands = append(commands, strings.NewReplacer("{selected}", selected, "{report}", report.Record, "{engine}", `"$KEROACK_ENGINE"`,
			"{root}", root).Replace(part.rule.selecting(command, true)))
		capabilities := sorted(slices.Concat(part.capabilities, marker.tools(part.component, "", host), report.Capabilities))
		runs = append(runs, TestRun{Component: part.component, Path: part.path, Commands: commands, Report: report.Filter, Capabilities: capabilities,
			Env: marker.testModes(part.component)})
	}
	return runs, nil
}

// globPattern reads a glob over slash-separated paths: ** spans directories, * and ? stay
// within one, and everything else is literal.
func globPattern(glob string) *regexp.Regexp {
	var pattern strings.Builder
	pattern.WriteString("^")
	for index := 0; index < len(glob); index++ {
		switch rest := glob[index:]; {
		case strings.HasPrefix(rest, "**/"):
			pattern.WriteString("(?:.*/)?")
			index += 2
		case strings.HasPrefix(rest, "**"):
			pattern.WriteString(".*")
			index++
		case rest[0] == '*':
			pattern.WriteString("[^/]*")
		case rest[0] == '?':
			pattern.WriteString("[^/]")
		default:
			pattern.WriteString(regexp.QuoteMeta(rest[:1]))
		}
	}
	return regexp.MustCompile(pattern.String() + "$")
}

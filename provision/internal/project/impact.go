package project

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/config"
)

// Recorder is the version of what the recorders record; a map of another version selects nothing.
const Recorder = 4

// MapSchema is the impact map's schema, which names its file in the family, so a map of another
// schema at the same tree, an older pin's, neither reads as this one nor keeps it from being
// recorded: schema 2 maps cover the modes they name.
const MapSchema = 2

var mapFile = fmt.Sprintf("map-%d.json", MapSchema)

// ImpactMap is a project's test-impact map at one tree (schema 2): the modes it covers, per
// recorded part its test files (units) with their test counts by mode, and the repository files
// each path depends on, paths interned once, each unit among them, edges[i] naming the paths paths[i]
// depends on. A directory node ends in a slash, the root's is "./"; every path is relative to the
// repository root.
type ImpactMap struct {
	Schema   int                `json:"schema"`
	Recorder int                `json:"recorder"`
	Project  string             `json:"project"`
	Tree     string             `json:"tree"`
	Built    string             `json:"built"`
	From     *string            `json:"from"`
	Full     string             `json:"full"`
	Modes    []string           `json:"modes,omitempty"`
	Parts    map[string]MapPart `json:"parts"`
	Paths    []string           `json:"paths"`
	Edges    [][]int            `json:"edges"`
}

// uncovered is why a lane whose map does not cover its mode runs the parts its change reaches whole.
const uncovered = "mode uncovered"

// MapPart is a recorded part: its path and its units' test counts by mode.
type MapPart struct {
	Path  string                    `json:"path"`
	Units map[string]map[string]int `json:"units"`
}

// Change is a path a change adds (A), deletes (D) or otherwise changes, whether either side is a
// gitlink, and the objects it changes from and to.
type Change struct {
	Path     string
	Status   byte
	Gitlink  bool
	From, To string
}

// Reach is what moving the Infra pin reaches in a consumer, by the Infra paths the move changes.
type Reach string

const (
	// ReachPlan reaches nothing beyond the gate's plan and its pre-commit.
	ReachPlan Reach = "plan"
	// ReachRendered reaches what the consumer's re-rendered files reach, as any change of theirs.
	ReachRendered Reach = "rendered"
	// ReachSuites reaches every test of its row's modes.
	ReachSuites Reach = "suites"
)

// PinReach is a row of the registry's pin-reach table: the reach of the Infra paths its globs
// match, from Infra's root, and the modes whose every test a suites row reaches.
type PinReach struct {
	Reach Reach    `toml:"reach"`
	Modes []string `toml:"modes"`
	Paths []string `toml:"paths"`
}

// scope is a reach's width, a wider one reaching more, and whether it runs every test.
func (reach Reach) scope() (int, bool, error) {
	switch reach {
	case ReachPlan:
		return 0, false, nil
	case ReachRendered:
		return 1, false, nil
	case ReachSuites:
		return 2, true, nil
	}
	return 0, false, fmt.Errorf("pin reach %q is none of plan, rendered and suites", reach)
}

// PinMove is what a move of the Infra pin reaches, in which modes, and the Infra path that
// decides it or why none does.
type PinMove struct {
	Reach Reach    `json:"reach"`
	Modes []string `json:"-"`
	By    string   `json:"by,omitempty"`
}

// Selection is the tests a change runs: per part its units, null for the whole part, with each
// recorded mode's share, and why; the counts are the nearest map's.
type Selection struct {
	Why        string                   `json:"why"`
	Pin        *PinMove                 `json:"pin,omitempty"`
	Map        *SelectedMap             `json:"map,omitempty"`
	Parts      map[string]PartSelection `json:"parts"`
	Selected   *int                     `json:"selected"`
	Total      *int                     `json:"total"`
	Units      []int                    `json:"units"`
	New        []string                 `json:"new"`
	Uncounted  []string                 `json:"uncounted"`
	Collection *CollectionRequest       `json:"collection,omitempty"`
}

// SelectedMap is the map a selection read, and its first-parent distance from the base, -1 for
// a named map off the base's chain.
type SelectedMap struct {
	Tree  string `json:"tree"`
	Drift int    `json:"drift"`
}

// PartSelection is a part's units, nil running it whole, and each recorded mode's.
type PartSelection struct {
	Units []string            `json:"units"`
	Modes map[string][]string `json:"modes,omitempty"`
}

// Changes are what the commits since base change, relative to root.
func Changes(root, base string) ([]Change, error) {
	return diff(root, base+"...HEAD", "--")
}

// diff reads git diff's raw form: per entry, its modes, status and path.
func diff(root string, args ...string) ([]Change, error) {
	var stderr strings.Builder
	command := exec.Command("git", append([]string{"-C", root, "diff", "--raw", "-z", "--no-renames", "--no-abbrev"}, args...)...)
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("listing the changed paths: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	fields := strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00")
	changes := []Change{}
	for index := 0; index+1 < len(fields); index += 2 {
		meta := strings.Fields(fields[index])
		changes = append(changes, Change{Path: fields[index+1], Status: meta[4][0],
			Gitlink: meta[0] == ":160000" || meta[1] == "160000", From: meta[2], To: meta[3]})
	}
	return changes, nil
}

// recent is how many first-parent commits from the base the nearest map is looked for in, and
// spelledLimit how long a part's selection may spell, its test command keeping within the
// strictest platform's command line, Windows' 32,767 characters.
const (
	recent       = 100
	spelledLimit = 24 * 1024
)

// Select names the parts changes reach in root, as Affected does, and chooses the tests they
// run: every part whole when they touch a manifest or a gitlink the project itself holds, a move
// of the Infra pin only when its Infra diff reaches every test; else, from the impact map
// nearest base on its first-parent chain, found in the impact family's
// directory or named, each recorded part's test files whose files the changes, or the drift since
// the map, reach, and each other part whole where the changes reach it; without a usable map, or
// when that runs more tests, the parts the changes reach whole, by ownership or by the map. A lane's scope keeps the
// collection to its part and mode, and the counts it reports to both.
func (r *Registry) Select(root, base string, changes []Change, family, named string, scope *laneScope) ([]string, *Selection, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, nil, err
	}
	parts, err := r.parts(root)
	if err != nil {
		return nil, nil, err
	}
	modes := r.recordedModes()
	if scope != nil {
		modes = []string{scope.mode}
	}
	changes, pin, reached, err := r.reaching(root, changes, modes)
	if err != nil {
		return nil, nil, err
	}
	trees, file, place := nearestMap(root, base, filepath.Join(family, marker.Project.ID), "")
	if named != "" {
		file, place = named, ""
	}
	var every []string
	for _, part := range parts {
		every = append(every, part.component)
	}
	selection := &Selection{Why: "no map", Pin: pin, Parts: whole(parts, reached)}
	var impact *ImpactMap
	if file != "" {
		impact, selection.Why = readMap(file, place, parts)
	}
	// A map selects for the modes it names: a lane of another mode runs the reached parts whole.
	if selection.Why == "map" && scope != nil && !slices.Contains(impact.Modes, scope.mode) {
		selection.Why = uncovered
	}
	if impact != nil {
		selection.Map = &SelectedMap{Tree: impact.Tree, Drift: slices.Index(trees, impact.Tree)}
	}
	// A lock's, a gitlink's or a read file's change reaches the components that run whole.
	locked, handled := r.componentReach(root, parts, changes)
	unhandled := slices.DeleteFunc(slices.Clone(changes), func(change Change) bool { return slices.Contains(handled, change.Path) })
	global := slices.IndexFunc(unhandled, func(change Change) bool { return r.global(root, changes, change) })
	if global >= 0 {
		selection.Why, selection.Parts = "global: "+unhandled[global].Path, whole(parts, every)
	}
	selection.count(impact, parts, modes)
	// A lane reports its own part's counts, which a coordinator sums over the run's lanes; the
	// choice between the map and whole parts weighs the project's.
	own := func(selection *Selection) *Selection {
		if scope != nil {
			selection.count(impact, slices.DeleteFunc(slices.Clone(parts), func(part part) bool { return part.component != scope.component }), modes)
		}
		return selection
	}
	// Without a usable collection, the map cannot say which recorded part's tests a change reaches,
	// nor a lane which changed test files are its own: each recorded part runs whole.
	unusable := func(request *CollectionRequest, why string) ([]string, *Selection, error) {
		selection.Collection, selection.Why = request, why
		recorded := slices.Clone(reached)
		for _, part := range parts {
			if part.rule.RecordsImpact {
				recorded = append(recorded, part.component)
			}
		}
		selection.Parts = whole(parts, recorded)
		selection.count(impact, parts, modes)
		return reached, own(selection), nil
	}
	if selection.Why != "map" {
		return reached, own(selection), nil
	}
	units, request, why, err := r.collection(root, parts, scope)
	if err != nil {
		return nil, nil, err
	}
	if why != "" {
		return unusable(request, why)
	}
	drift, err := diff(root, impact.Tree, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	// The change since the map holds the change's own; what its manifests reach the map's
	// recording may not have observed.
	drift, _ = r.unpinned(root, drift, modes)
	wide, drift := r.rerun(root, parts, drift)
	byMap := *selection
	byMap.Parts = owned(parts, unhandled, impact.choose(parts, reached, changes, drift, modes, units))
	for _, component := range append(wide, locked...) {
		byMap.Parts[component] = PartSelection{}
	}
	byMap.count(impact, parts, modes)
	// Whole parts stand in for a map selection the drift grows only where they cover every part
	// the change itself reaches by the map, and every part the drift invalidates.
	covered := slices.Concat(reached, wide)
	for component, chosen := range impact.choose(parts, reached, changes, nil, modes, units) {
		if chosen.Units == nil || len(chosen.Units) > 0 {
			covered = append(covered, component)
		}
	}
	selection.Parts = whole(parts, covered)
	selection.count(impact, parts, modes)
	if *byMap.Selected > *selection.Selected {
		selection.Why = "drift"
		return reached, own(selection), nil
	}
	return reached, own(&byMap), nil
}

// reaching is changes but a move of the Infra pin that reaches no test of modes beyond the
// consumer's own changed files, what such a move of the pin reaches, and the parts the changes
// kept reach: those of a lock, a component's gitlink or a file a component reads, by
// componentReach, and those of every other change, by ownership.
func (r *Registry) reaching(root string, changes []Change, modes []string) ([]Change, *PinMove, []string, error) {
	changes, pin := r.unpinned(root, changes, modes)
	parts, err := r.parts(root)
	if err != nil {
		return nil, nil, nil, err
	}
	reached, handled := r.componentReach(root, parts, changes)
	paths := []string{}
	for _, change := range changes {
		if !slices.Contains(handled, change.Path) {
			paths = append(paths, change.Path)
		}
	}
	owners, err := r.Affected(root, paths)
	return changes, pin, slices.Compact(slices.Sorted(slices.Values(append(reached, owners...)))), err
}

// unpinned is changes but a move of the Infra pin that reaches no test of modes beyond the
// consumer's own changed files, and what such a move reaches.
func (r *Registry) unpinned(root string, changes []Change, modes []string) ([]Change, *PinMove) {
	var pin *PinMove
	return slices.DeleteFunc(changes, func(change Change) bool {
		if change.Path != infraPath {
			return false
		}
		pin = r.pinMove(root, change)
		_, every, _ := pin.Reach.scope()
		return !every || !slices.ContainsFunc(modes, func(mode string) bool { return slices.Contains(pin.Modes, mode) })
	}), pin
}

// rerun are the parts changes run, and re-record, whole, the edges they record depending on
// what the changes install: each componentReach reaches, each whose own manifest changes,
// and every part where a project manifest, a lock it cannot read or a gitlink the project itself
// holds changes; and the changes but those of every part.
func (r *Registry) rerun(root string, parts []part, changes []Change) ([]string, []Change) {
	whole, handled := r.componentReach(root, parts, changes)
	unhandled := slices.DeleteFunc(slices.Clone(changes), func(change Change) bool { return slices.Contains(handled, change.Path) })
	whole = slices.AppendSeq(whole, maps.Keys(owned(parts, unhandled, map[string]PartSelection{})))
	rest := slices.DeleteFunc(slices.Clone(changes), func(change Change) bool {
		return !slices.Contains(handled, change.Path) && r.global(root, changes, change)
	})
	if len(rest) < len(changes) {
		for _, part := range parts {
			whole = append(whole, part.component)
		}
	}
	return whole, rest
}

// pinMove is what a move of the Infra pin reaches: the widest reach of the Infra paths it
// changes, each by the registry's first row matching it, in the modes of every such row; every
// test when the pins' diff is unknown, such as where the older pin's commit is missing.
func (r *Registry) pinMove(root string, change Change) *PinMove {
	listing, err := exec.Command("git", "-C", filepath.Join(root, infraPath), "diff", "--name-only", "-z", "--no-renames",
		change.From, change.To).Output()
	if err != nil {
		return &PinMove{Reach: ReachSuites, Modes: r.recordedModes(), By: "no diff between the pins"}
	}
	move, width := &PinMove{Reach: ReachPlan}, -1
	for _, file := range strings.FieldsFunc(string(listing), func(c rune) bool { return c == 0 }) {
		for _, row := range r.PinReach {
			if !slices.ContainsFunc(row.Paths, func(glob string) bool { return globPattern(glob).MatchString(file) }) {
				continue
			}
			if wide, _, _ := row.Reach.scope(); wide > width {
				move, width = &PinMove{Reach: row.Reach, Modes: slices.Clone(row.Modes), By: file}, wide
			} else if wide == width {
				move.Modes = append(move.Modes, row.Modes...)
			}
			break
		}
	}
	slices.Sort(move.Modes)
	move.Modes = slices.Compact(move.Modes)
	return move
}

// nearestMap lists ref's first-parent trees within recent, and names the file dir holds in the
// place of the nearest of them but skip, with that tree.
func nearestMap(root, ref, dir, skip string) ([]string, string, string) {
	// A repository without commits has no chain, nor a map.
	chain, _ := exec.Command("git", "-C", root, "log", "--first-parent", "-n", strconv.Itoa(recent), "--format=%T", ref).Output()
	trees := strings.Fields(string(chain))
	for _, tree := range trees {
		file := filepath.Join(dir, tree, mapFile)
		if _, err := os.Stat(file); tree != skip && err == nil {
			return trees, file, tree
		}
	}
	return trees, "", ""
}

// recordedModes are the modes a candidate's tests run in, which maps count.
func (r *Registry) recordedModes() []string {
	var modes []string
	for _, rule := range r.Modes {
		if slices.Contains(rule.Triggers, "candidate") {
			modes = append(modes, rule.Name)
		}
	}
	return modes
}

// covered are the modes a map updated from base covers: those base covers, of the modes a
// candidate runs. A full map covers every one.
func (r *Registry) covered(base *ImpactMap) []string {
	return slices.DeleteFunc(r.recordedModes(), func(mode string) bool {
		return base != nil && !slices.Contains(base.Modes, mode)
	})
}

// part is the map's record of component, where it has one.
func (impact *ImpactMap) part(component string) (MapPart, bool) {
	if impact == nil {
		return MapPart{}, false
	}
	recorded, ok := impact.Parts[component]
	return recorded, ok
}

// readMap reads a map, marking it used, and why it is usable or not: it must be one graph and
// name tree, whose place in the family it stands in, its recorder the engine's and its parts the
// project's recorded parts. A named map stands in no place: tree is empty, and it names its own.
func readMap(file, tree string, parts []part) (*ImpactMap, string) {
	now := time.Now()
	_ = os.Chtimes(filepath.Dir(file), now, now)
	var impact ImpactMap
	data, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(data, &impact) != nil || impact.Schema != MapSchema || !impact.graph() || tree != "" && impact.Tree != tree {
		return nil, "map unreadable"
	}
	return &impact, impact.compatibility(parts)
}

func (impact *ImpactMap) compatibility(parts []part) string {
	if impact.Recorder != Recorder {
		return "recorder changed"
	}
	recorded := map[string]MapPart{}
	for _, part := range parts {
		if part.rule.RecordsImpact {
			recorded[part.component] = MapPart{Path: part.path}
		}
	}
	if !maps.EqualFunc(recorded, impact.Parts, func(a, b MapPart) bool { return a.Path == b.Path }) {
		return "parts changed"
	}
	return "map"
}

// graph reports whether the map is one graph: its paths distinct, one row of edges for each,
// each edge the index of one of them, and each unit of its parts one of its paths, as a merge
// records it. Selecting by any other would index past it or lose what a change reaches.
func (impact *ImpactMap) graph() bool {
	nodes := map[string]bool{}
	for _, file := range impact.Paths {
		nodes[file] = true
	}
	for _, part := range impact.Parts {
		for unit := range part.Units {
			if !nodes[unit] {
				return false
			}
		}
	}
	return len(nodes) == len(impact.Paths) && len(impact.Edges) == len(impact.Paths) && !slices.ContainsFunc(impact.Edges, func(row []int) bool {
		return slices.ContainsFunc(row, func(target int) bool { return target < 0 || target >= len(impact.Paths) })
	})
}

// nested reports whether file is within a project of its own below root: a directory holding
// the project's lock at HEAD or among changes.
func (r *Registry) nested(root string, changes []Change, file string) bool {
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		lock := dir + "/" + r.Project.Lock
		if slices.ContainsFunc(changes, func(change Change) bool { return change.Path == lock }) ||
			exec.Command("git", "-C", root, "cat-file", "-e", "HEAD:"+lock).Run() == nil {
			return true
		}
	}
	return false
}

// global reports whether a change among changes reaches every test: a gitlink, such as the Infra
// pin, or a manifest of the project, outside its nested projects.
func (r *Registry) global(root string, changes []Change, change Change) bool {
	return change.Gitlink || matches(r.Project.Manifests, change.Path) && !r.nested(root, changes, change.Path)
}

// componentReach is what changes reach of components, whole: a lock's change what lockReach
// says; a gitlink's every part at or beneath the deepest part holding it but the project itself,
// which holds the Infra pin; and any change a component reads that component. It names the locks and
// gitlinks it handles, which reach nothing else.
func (r *Registry) componentReach(root string, parts []part, changes []Change) (reached, handled []string) {
	reached, handled = r.lockReach(root, parts, changes)
	for _, change := range changes {
		// A project without a part of its own holds the paths of none at its root.
		holder := part{path: "."}
		if index := slices.IndexFunc(parts, func(each part) bool { _, within := each.within(change.Path); return within }); index >= 0 {
			holder = parts[index]
		}
		if change.Gitlink && holder.path != "." {
			handled = append(handled, change.Path)
			for _, each := range parts {
				if _, beneath := holder.within(each.path); beneath || each.path == holder.path {
					reached = append(reached, each.component)
				}
			}
		}
		for _, each := range parts {
			if matches(each.reads, change.Path) {
				reached = append(reached, each.component)
			}
		}
	}
	return reached, handled
}

// lockReach is what changes of locks reach, read from both blobs of each lock they modify: the
// parts whose workspace member, the lock's package at the part's path, depends on a package the
// change adds, removes or changes, or is one, a part at the lock's own directory holding no member
// reached too; and the locks it read. A lock it cannot read, or one a change adds or deletes,
// stays a manifest.
func (r *Registry) lockReach(root string, parts []part, changes []Change) (reached, handled []string) {
	for _, change := range changes {
		if path.Base(change.Path) != r.Project.Lock {
			continue
		}
		packages, members, err := lockChange(root, change)
		if err != nil {
			continue
		}
		handled = append(handled, change.Path)
		dir := path.Dir(change.Path)
		for _, each := range parts {
			relative, within := ".", each.path == dir
			if !within {
				relative, within = part{path: dir}.within(each.path)
			}
			name, member := members[relative]
			if within && (packages[name] || !member && relative == ".") {
				reached = append(reached, each.component)
			}
		}
	}
	return reached, handled
}

// owned runs whole, in selected, each part one of whose own manifests, globs from its path,
// changes reach: what they hold reaches that part's tests alone.
func owned(parts []part, changes []Change, selected map[string]PartSelection) map[string]PartSelection {
	for _, part := range parts {
		if slices.ContainsFunc(changes, func(change Change) bool {
			relative, within := part.within(change.Path)
			return within && matches(part.rule.Manifests, relative)
		}) {
			selected[part.component] = PartSelection{}
		}
	}
	return selected
}

// matches reports whether file matches one of globs.
func matches(globs []string, file string) bool {
	return slices.ContainsFunc(globs, func(glob string) bool { return globPattern(glob).MatchString(file) })
}

// whole runs each part the components name whole, and none of the others.
func whole(parts []part, components []string) map[string]PartSelection {
	selected := map[string]PartSelection{}
	for _, part := range parts {
		selected[part.component] = PartSelection{Units: []string{}}
		if slices.Contains(components, part.component) {
			selected[part.component] = PartSelection{}
		}
	}
	return selected
}

// choose selects test files using prepared units, changes and map reachability.
// Other reached parts run whole.
func (m *ImpactMap) choose(parts []part, reached []string, changes, drift []Change, modes []string, units map[string]PartSelection) map[string]PartSelection {
	index := map[string]int{}
	dependents := make([][]int, len(m.Paths))
	for node, file := range m.Paths {
		index[file] = node
		for _, target := range m.Edges[node] {
			dependents[target] = append(dependents[target], node)
		}
	}
	// A listing changes when the change adds or deletes a file in its directory.
	changed, touched := map[string]bool{}, map[int]bool{}
	var queue []int
	for _, change := range append(slices.Clone(changes), drift...) {
		files := []string{change.Path}
		if change.Status == 'A' || change.Status == 'D' {
			files = append(files, path.Dir(change.Path)+"/")
		}
		for _, file := range files {
			if node, known := index[file]; known && !touched[node] {
				touched[node] = true
				queue = append(queue, node)
			}
		}
	}
	for _, change := range changes {
		changed[change.Path] = true
	}
	for len(queue) > 0 {
		for _, dependent := range dependents[queue[0]] {
			if !touched[dependent] {
				touched[dependent] = true
				queue = append(queue, dependent)
			}
		}
		queue = queue[1:]
	}
	selected := whole(parts, reached)
	for _, part := range parts {
		if !part.rule.RecordsImpact {
			continue
		}
		chosen := PartSelection{Units: []string{}, Modes: map[string][]string{}}
		eligible := map[string]map[string]bool{}
		for _, mode := range modes {
			chosen.Modes[mode] = []string{}
			eligible[mode] = map[string]bool{}
			for _, unit := range units[part.component].Modes[mode] {
				eligible[mode][unit] = true
			}
		}
		for _, unit := range units[part.component].Units {
			_, known := m.Parts[part.component].Units[unit]
			node, mapped := index[unit]
			in := false
			for _, mode := range modes {
				if eligible[mode][unit] &&
					(changed[unit] || !known || mapped && touched[node]) {
					chosen.Modes[mode], in = append(chosen.Modes[mode], unit), true
				}
			}
			if in {
				chosen.Units = append(chosen.Units, unit)
			}
		}
		if spelled(part, chosen.Units) > spelledLimit {
			chosen = PartSelection{}
		}
		selected[part.component] = chosen
	}
	return selected
}

// spelled is how long units spell as the shell words of their part's selection.
func spelled(part part, units []string) int {
	length := 0
	for _, unit := range units {
		relative, _ := part.within(unit)
		length += len(config.ShellQuote(relative)) + 1
	}
	return length
}

// count sums the map's test counts of the recorded modes, and its units, over the parts it
// records: those the selection runs and all of them, and names the selected units it does not
// know and the parts it does not record.
func (s *Selection) count(impact *ImpactMap, parts []part, modes []string) {
	s.New, s.Uncounted = []string{}, []string{}
	if impact == nil {
		for _, part := range parts {
			s.Uncounted = append(s.Uncounted, part.component)
		}
		return
	}
	selected, total, units := 0, 0, []int{0, 0}
	for _, part := range parts {
		recorded, ok := impact.Parts[part.component]
		if !ok {
			s.Uncounted = append(s.Uncounted, part.component)
			continue
		}
		chosen := s.Parts[part.component]
		for unit, counts := range recorded.Units {
			units[1]++
			if chosen.Units == nil || slices.Contains(chosen.Units, unit) {
				units[0]++
			}
			for _, mode := range modes {
				total += counts[mode]
				if chosen.Units == nil || slices.Contains(chosen.Modes[mode], unit) {
					selected += counts[mode]
				}
			}
		}
		for _, unit := range chosen.Units {
			if _, known := recorded.Units[unit]; !known {
				s.New = append(s.New, unit)
			}
		}
	}
	s.Selected, s.Total, s.Units = &selected, &total, units
}

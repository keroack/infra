package project

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// refresh is how much older than HEAD's commit a lineage's last full build may be before HEAD's
// map is recorded in full again: an update keeps an unchanged file's edges and adds new ones,
// which only a full build sheds.
const refresh = 7 * 24 * time.Hour

// ImpactPlan is what recording HEAD's map runs: nothing when the family holds it; else per
// recorded part its units, nil for all of them as in a full build, and each mode's, updating the
// map of the tree it is from.
type ImpactPlan struct {
	Tree       string                   `json:"tree"`
	Present    bool                     `json:"present"`
	Full       bool                     `json:"full"`
	From       *string                  `json:"from"`
	Parts      map[string]PartSelection `json:"parts"`
	CanImport  bool                     `json:"can_import"`
	Collection *CollectionRequest       `json:"collection,omitempty"`
	Reason     string                   `json:"reason,omitempty"`
	project    string
	file       string
	base       *ImpactMap
	changes    []Change
	collection map[string]PartSelection
	commands   *CollectionRequest
}

// Recorded is what a merge wrote: HEAD's tree, whether in full or from which tree, and the map's
// units, edges and size.
type Recorded struct {
	Tree  string  `json:"tree"`
	Full  bool    `json:"full"`
	From  *string `json:"from"`
	Units int     `json:"units"`
	Edges int     `json:"edges"`
	Bytes int     `json:"bytes"`
}

// recording is what one recording process leaves: its mode's test counts per unit and the edges
// it saw, every path relative to the repository root.
type recording struct {
	Recorder           int                 `json:"recorder"`
	Component          string              `json:"component"`
	Mode               string              `json:"mode"`
	Context            string              `json:"context"`
	Command            *int                `json:"command"`
	Worker             *bool               `json:"worker"`
	CollectionComplete bool                `json:"collection_complete"`
	Units              map[string]int      `json:"units"`
	Edges              map[string][]string `json:"edges"`
}

// PlanImpact plans recording HEAD's map in the impact family: nothing when the family holds it,
// at a full stage a full map unless that one is full. The family holds the map a selection would
// read as one: any other file at the tree's place is recorded over, as at a tree with none.
func (r *Registry) PlanImpact(root, family string, full bool) (*ImpactPlan, error) {
	plan, err := r.planImpact(root, family, full)
	if err != nil {
		return nil, err
	}
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	if held, why := readMap(plan.file, plan.Tree, parts); why == "map" && (!full || held.From == nil) {
		return &ImpactPlan{Tree: plan.Tree, Present: true, CanImport: true}, nil
	}
	plan.CanImport = true
	return plan, nil
}

// planImpact plans HEAD's map from the nearest other map on its first-parent chain, re-running
// the units the change since reaches, global paths aside, and whole the components a lock's change,
// a component's gitlink or a file a component reads reaches, as a selection would; in full at a full
// stage, without a usable map or when its lineage's last full build is older than refresh. HEAD's commit time,
// not the clock, dates it, so a merge plans what its recording ran.
func (r *Registry) planImpact(root, family string, full bool) (*ImpactPlan, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	head, err := exec.Command("git", "-C", root, "show", "-s", "--format=%T %ct", "HEAD").Output()
	if err != nil {
		return nil, fmt.Errorf("reading HEAD: %w", err)
	}
	tree, seconds, _ := strings.Cut(strings.TrimSpace(string(head)), " ")
	committed, _ := strconv.ParseInt(seconds, 10, 64)
	dir := filepath.Join(family, marker.Project.ID)
	plan := &ImpactPlan{Tree: tree, Full: true, Parts: map[string]PartSelection{}, project: marker.Project.ID,
		file: filepath.Join(dir, tree, mapFile)}
	_, file, place := nearestMap(root, "HEAD", dir, tree)
	// A selection's named map, which a runner is handed, is the one its recording updates.
	if named := os.Getenv("KEROACK_IMPACT_MAP"); named != "" {
		file, place = named, ""
	}
	if file != "" && !full {
		if base, why := readMap(file, place, parts); why == "map" {
			full, err := time.Parse(time.RFC3339, base.Full)
			if err == nil && time.Unix(committed, 0).Sub(full) <= refresh {
				plan.Full, plan.base, plan.From = false, base, &base.Tree
			}
		}
	}
	var units map[string]PartSelection
	plan.collection, plan.commands, plan.Reason, err = r.collection(root, parts, nil)
	if err != nil {
		return nil, err
	}
	selected := whole(parts, nil)
	if plan.Reason != "" {
		plan.Collection = plan.commands
		var every []string
		for _, part := range parts {
			every = append(every, part.component)
		}
		selected = whole(parts, every)
	} else if !plan.Full {
		changes, err := diff(root, plan.base.Tree, "HEAD")
		if err != nil {
			return nil, err
		}
		changes, _ = r.unpinned(root, changes, r.covered(plan.base))
		var wide []string
		wide, plan.changes = r.rerun(root, parts, changes)
		units = plan.collection
		selected = plan.base.choose(parts, nil, plan.changes, nil, r.covered(plan.base), units)
		for _, component := range wide {
			selected[component] = PartSelection{}
		}
	}
	for _, part := range parts {
		if part.rule.RecordsImpact {
			plan.Parts[part.component] = selected[part.component]
			if plan.Full {
				plan.Parts[part.component] = PartSelection{}
			}
		}
	}
	return plan, nil
}

// uncommitted names what in root's worktree differs from HEAD's tree, the only tree a map may
// record: a tracked file, the index or a pinned submodule changed, or a file Git neither tracks
// nor ignores, which a test may read, as an untracked conftest.py does.
func uncommitted(root string) ([]string, error) {
	status, err := exec.Command("git", "-C", root, "status", "--porcelain", "-z", "--untracked-files=all",
		"--ignore-submodules=none").Output()
	if err != nil {
		return nil, fmt.Errorf("reading the worktree's status: %w", err)
	}
	paths := []string{}
	for _, entry := range strings.Split(strings.TrimSuffix(string(status), "\x00"), "\x00") {
		if len(entry) > 3 {
			paths = append(paths, entry[3:])
		}
	}
	return paths, nil
}

func blobFiles(listing []byte) []string {
	files := []string{}
	for _, entry := range strings.Split(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		meta, file, _ := strings.Cut(entry, "\t")
		if strings.Fields(meta)[1] == "blob" {
			files = append(files, file)
		}
	}
	return files
}

// MergeImpact writes HEAD's map into the impact family from the recordings in record.
// An incremental map replaces changed files' edges and retains other prior edges.
// Nodes are HEAD's tracked files and their directories, excluding untracked paths and gitlinks; each unit is one, whatever it was seen to read.
func (r *Registry) MergeImpact(root, family, record string, full bool) (*Recorded, error) {
	if differing, err := uncommitted(root); err != nil || len(differing) > 0 {
		return nil, fmt.Errorf("a map records a clean committed tree: the worktree differs from HEAD: %s %v",
			strings.Join(differing[:min(10, len(differing))], " "), err)
	}
	plan, err := r.planImpact(root, family, full)
	if err != nil {
		return nil, err
	}
	if plan.collection == nil {
		return nil, fmt.Errorf("merging impact requires complete native collection: %s", plan.Reason)
	}
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	// Each lane records beneath record in a directory of its own.
	var files []string
	if err := filepath.WalkDir(record, func(file string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, file)
		}
		return err
	}); err != nil {
		return nil, err
	}
	edges := map[string]map[string]bool{}
	link := func(source string, targets ...string) {
		if edges[source] == nil {
			edges[source] = map[string]bool{}
		}
		for _, target := range targets {
			edges[source][target] = true
		}
	}
	built := time.Now().UTC().Format(time.RFC3339)
	impact := &ImpactMap{Schema: MapSchema, Recorder: Recorder, Project: plan.project, Tree: plan.Tree, Built: built,
		From: plan.From, Full: built, Modes: r.covered(plan.base), Parts: map[string]MapPart{}}
	if plan.base != nil {
		impact.Full = plan.base.Full
		for node, targets := range plan.base.Edges {
			link(plan.base.Paths[node])
			for _, target := range targets {
				link(plan.base.Paths[node], plan.base.Paths[target])
			}
		}
		for _, change := range plan.changes {
			delete(edges, change.Path)
		}
	}
	type command struct {
		component, mode string
		index           int
	}
	commands := map[command]bool{}
	controllers := map[command]bool{}
	counts, seen := map[string]map[string]int{}, map[string]bool{}
	for _, file := range files {
		var recorded recording
		data, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(data, &recorded)
		}
		if err != nil {
			return nil, fmt.Errorf("reading the recording %s: %w", filepath.Base(file), err)
		}
		if recorded.Recorder != Recorder {
			return nil, fmt.Errorf("recording %s is recorder %d's, not %d's", filepath.Base(file), recorded.Recorder, Recorder)
		}
		if recorded.Context != plan.commands.Context || recorded.Command == nil || *recorded.Command < 0 ||
			*recorded.Command >= plan.commands.Parts[recorded.Component][recorded.Mode] {
			return nil, fmt.Errorf("recording %s does not identify a current native command", filepath.Base(file))
		}
		key := command{recorded.Component, recorded.Mode, *recorded.Command}
		complete, present := commands[key]
		commands[key] = recorded.CollectionComplete && (!present || complete)
		controllers[key] = controllers[key] || recorded.Worker != nil && !*recorded.Worker
		seen[recorded.Component] = true
		for source, targets := range recorded.Edges {
			link(source, targets...)
		}
		for unit, count := range recorded.Units {
			if counts[unit] == nil {
				counts[unit] = map[string]int{}
			}
			counts[unit][recorded.Mode] = count
		}
	}
	listing, err := exec.Command("git", "-C", root, "ls-tree", "-r", "-z", "HEAD").Output()
	if err != nil {
		return nil, fmt.Errorf("listing HEAD's files: %w", err)
	}
	tracked := map[string]bool{"./": true}
	for _, file := range blobFiles(listing) {
		tracked[file] = true
		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			tracked[dir+"/"] = true
		}
	}
	units := map[string][]string{}
	for _, part := range parts {
		units[part.component] = plan.collection[part.component].Units
	}
	recordedUnits := 0
	for _, part := range parts {
		ran := plan.Parts[part.component].Units
		for mode, total := range plan.commands.Parts[part.component] {
			if !slices.Contains(impact.Modes, mode) {
				continue
			}
			if ran != nil && len(plan.Parts[part.component].Modes[mode]) == 0 {
				continue
			}
			for index := range total {
				key := command{part.component, mode, index}
				if !commands[key] || !controllers[key] {
					return nil, fmt.Errorf("recording native command %d for %s in mode %s did not complete collection", index, part.component, mode)
				}
			}
		}
		for mode, eligible := range plan.collection[part.component].Modes {
			if !slices.Contains(impact.Modes, mode) {
				continue
			}
			for _, unit := range eligible {
				if ran != nil && !slices.Contains(plan.Parts[part.component].Modes[mode], unit) {
					continue
				}
				if _, complete := counts[unit][mode]; !complete {
					return nil, fmt.Errorf("recording %s in mode %s did not complete", unit, mode)
				}
			}
		}
		named := seen[part.component]
		if !named && !(ran != nil && len(ran) == 0 && plan.base != nil) {
			continue
		}
		recordedPart := MapPart{Path: part.path, Units: map[string]map[string]int{}}
		for _, unit := range units[part.component] {
			// Each unit is one of its map's paths, whatever its recordings saw it read.
			link(unit)
			unitCounts := map[string]int{}
			if plan.base != nil {
				maps.Copy(unitCounts, plan.base.Parts[part.component].Units[unit])
			}
			for mode, count := range counts[unit] {
				unitCounts[mode] = count
				if count == 0 {
					delete(unitCounts, mode)
				}
			}
			recordedPart.Units[unit] = unitCounts
		}
		impact.Parts[part.component], recordedUnits = recordedPart, recordedUnits+len(recordedPart.Units)
	}
	nodes := map[string]bool{}
	for source, targets := range edges {
		for target := range targets {
			if tracked[target] {
				nodes[target] = true
			}
		}
		if tracked[source] {
			nodes[source] = true
		}
	}
	impact.Paths = slices.Sorted(maps.Keys(nodes))
	index := map[string]int{}
	for node, file := range impact.Paths {
		index[file] = node
	}
	impact.Edges = make([][]int, len(impact.Paths))
	recordedEdges := 0
	for node, file := range impact.Paths {
		impact.Edges[node] = []int{}
		for target := range edges[file] {
			if tracked[target] {
				impact.Edges[node] = append(impact.Edges[node], index[target])
			}
		}
		slices.Sort(impact.Edges[node])
		recordedEdges += len(impact.Edges[node])
	}
	data, err := json.Marshal(impact)
	if err != nil {
		return nil, err
	}
	// Whole or not at all: a selection meanwhile reads the map this one replaces, or none.
	temporary := fmt.Sprintf("%s.%d", plan.file, os.Getpid())
	if err := os.MkdirAll(filepath.Dir(plan.file), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(temporary, plan.file); err != nil {
		return nil, err
	}
	return &Recorded{Tree: plan.Tree, Full: plan.Full, From: plan.From, Units: recordedUnits, Edges: recordedEdges,
		Bytes: len(data)}, nil
}

// ImportImpact publishes a complete returned map for the current committed
// project/tree. Its recorded lineage is retained without merging a host ancestor.
func (r *Registry) ImportImpact(root, family, file string) (*Recorded, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var impact ImpactMap
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&impact); err != nil {
		return nil, fmt.Errorf("reading returned impact map: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF || impact.Schema != MapSchema {
		return nil, fmt.Errorf("returned impact map requires one schema %d object", MapSchema)
	}
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	selected, err := captureSource(root, "HEAD")
	if err != nil {
		return nil, err
	}
	committed, err := selected.read(".keroack/project.toml")
	if err != nil {
		return nil, err
	}
	current, err := (worktreeSource{root}).read(".keroack/project.toml")
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(current.data, committed.data) {
		return nil, fmt.Errorf("impact import requires the current committed project selection")
	}
	tree, err := sourceGit(root, "rev-parse", selected.commit+"^{tree}")
	if err != nil {
		return nil, err
	}
	if !namePattern.MatchString(marker.Project.ID) || impact.Project != marker.Project.ID || impact.Tree != strings.TrimSpace(string(tree)) {
		return nil, fmt.Errorf("returned impact map does not match the current project and tree")
	}
	parts, err := r.parts(root)
	if err != nil {
		return nil, err
	}
	if why := impact.compatibility(parts); why != "map" {
		return nil, fmt.Errorf("returned impact map: %s", why)
	}
	listing, err := sourceGit(root, "ls-tree", "-r", "-z", selected.commit)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{"./": true}
	for _, file := range blobFiles(listing) {
		tracked[file] = true
		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			tracked[dir+"/"] = true
		}
	}
	recordedUnits, err := r.importedUnits(&impact, parts, tracked)
	if err != nil {
		return nil, err
	}
	if !impact.graph() {
		return nil, fmt.Errorf("returned impact map must be one graph: distinct paths, a row of valid edges for each, each unit among them")
	}
	recordedEdges := 0
	for node, file := range impact.Paths {
		if !tracked[file] || node > 0 && impact.Paths[node-1] >= file {
			return nil, fmt.Errorf("returned impact map paths must be unique sorted committed paths")
		}
		for index, target := range impact.Edges[node] {
			if index > 0 && impact.Edges[node][index-1] >= target {
				return nil, fmt.Errorf("returned impact map edges must be unique and sorted")
			}
		}
		recordedEdges += len(impact.Edges[node])
	}
	dir := filepath.Join(family, impact.Project, impact.Tree)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	temporary, err := os.CreateTemp(dir, ".map-*")
	if err != nil {
		return nil, err
	}
	defer temporary.Close()
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(data); err != nil {
		return nil, err
	}
	if err := temporary.Chmod(0o644); err != nil {
		return nil, err
	}
	if err := temporary.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(temporary.Name(), filepath.Join(dir, mapFile)); err != nil {
		return nil, err
	}
	return &Recorded{Tree: impact.Tree, Full: impact.From == nil, From: impact.From, Units: recordedUnits, Edges: recordedEdges, Bytes: len(data)}, nil
}

// NearestMap is the map in the impact family a selection from ref reads, or none.
func (r *Registry) NearestMap(root, ref, family string) (string, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return "", err
	}
	_, file, _ := nearestMap(root, ref, filepath.Join(family, marker.Project.ID), "")
	return file, nil
}

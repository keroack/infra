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
	"strings"
)

// CollectionRequest binds native file discovery to the candidate and every command of each
// recorded part's candidate modes. Discovery runs in prepared lanes, never in these data APIs.
type CollectionRequest struct {
	Context string                    `json:"context"`
	Parts   map[string]map[string]int `json:"parts"`
}

// Collection is a prepared native file inventory. Commands counts completed discovery reports,
// including commands whose default collection is empty.
type Collection struct {
	Schema   int                            `json:"schema"`
	Context  string                         `json:"context"`
	Parts    map[string]map[string][]string `json:"parts"`
	Commands map[string]map[string]int      `json:"commands"`
}

// laneScope is a lane's part and mode, to which its own collection and selection keep.
type laneScope struct {
	component, mode string
}

// candidateContext is HEAD's tree, which a collection and its recordings belong to, and lists
// its files.
func candidateContext(root string) (string, []byte, error) {
	listed, err := exec.Command("git", "-C", root, "ls-tree", "-r", "-z", "HEAD").Output()
	if err != nil {
		return "", nil, fmt.Errorf("listing the collection's candidate: %w", err)
	}
	tree, err := exec.Command("git", "-C", root, "rev-parse", "HEAD^{tree}").Output()
	if err != nil {
		return "", nil, fmt.Errorf("naming the collection's candidate: %w", err)
	}
	return strings.TrimSpace(string(tree)), listed, nil
}

// collection is the native file inventory of each recorded part's candidate modes, or of scope
// alone: the caller's KEROACK_IMPACT_COLLECTION, else what the lanes collected into the
// checkout's .cache/impact/collection/<context>.
func (r *Registry) collection(root string, parts []part, scope *laneScope) (map[string]PartSelection, *CollectionRequest, string, error) {
	context, listed, err := candidateContext(root)
	if err != nil {
		return nil, nil, "", err
	}
	request := &CollectionRequest{Context: context, Parts: map[string]map[string]int{}}
	tracked := map[string]bool{}
	for _, entry := range strings.Split(string(listed), "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		if strings.HasPrefix(meta, "100644 ") || strings.HasPrefix(meta, "100755 ") {
			tracked[name] = true
		}
	}
	var light []Planned
	for _, part := range parts {
		if !part.rule.RecordsImpact || scope != nil && part.component != scope.component {
			continue
		}
		request.Parts[part.component] = map[string]int{}
		toolchain := r.Toolchains[part.toolchain]
		definitions := []Lane{}
		if part.component == "" {
			definitions = append(definitions, r.quality(toolchain))
		}
		if toolchain.Lane != nil {
			definitions = append(definitions, *toolchain.Lane)
		}
		for _, definition := range definitions {
			lane := r.planned("", definition, toolchain, part.path, part.sync)
			lane.Component = part.component
			light = append(light, lane)
		}
	}
	moded, err := r.modeLanes(root, light)
	if err != nil {
		return nil, nil, "", err
	}
	for _, lane := range append(light, moded...) {
		if slices.Contains(r.rule(lane.Mode).Triggers, "candidate") && len(lane.Tests) > 0 && (scope == nil || lane.Mode == scope.mode) {
			request.Parts[lane.Component][lane.Mode] += len(lane.Tests)
		}
	}
	var collection Collection
	if file := os.Getenv("KEROACK_IMPACT_COLLECTION"); file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, request, "collection unavailable", nil
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&collection) != nil || decoder.Decode(new(any)) != io.EOF {
			return nil, request, "collection invalid", nil
		}
	} else if collection, err = collected(collectionDir(root, context), request); err != nil {
		return nil, request, "collection unavailable", nil
	} else if waiting := uncollected(collection, request); len(waiting) > 0 {
		return nil, request, "waiting for " + strings.Join(waiting, ", "), nil
	}
	if collection.Schema != 1 || collection.Context != request.Context || len(collection.Parts) != len(request.Parts) ||
		!maps.EqualFunc(collection.Commands, request.Parts, maps.Equal[map[string]int]) {
		return nil, request, "collection invalid", nil
	}
	for component, modes := range request.Parts {
		if len(collection.Parts[component]) != len(modes) {
			return nil, request, "collection incomplete", nil
		}
		for mode := range modes {
			units, present := collection.Parts[component][mode]
			seen := map[string]bool{}
			if !present || units == nil {
				return nil, request, "collection incomplete", nil
			}
			for _, unit := range units {
				if seen[unit] || !tracked[unit] || unit != path.Clean(unit) || owner(parts, unit) != component {
					return nil, request, "collection invalid", nil
				}
				seen[unit] = true
			}
		}
	}
	return collection.selection(), request, "", nil
}

// owner is the most specific part claiming a native collector's file, independently of the
// test-first class: pytest's own python_files and plugins decide which files are collectors.
func owner(parts []part, file string) string {
	for _, part := range parts {
		if class, _ := part.classify(file); class != "other" {
			return part.component
		}
	}
	return "\x00"
}

func (c *Collection) units(component string) []string {
	units := map[string]bool{}
	for _, files := range c.Parts[component] {
		for _, file := range files {
			units[file] = true
		}
	}
	return slices.Sorted(maps.Keys(units))
}

func (c *Collection) selection() map[string]PartSelection {
	parts := map[string]PartSelection{}
	for component, modes := range c.Parts {
		parts[component] = PartSelection{Units: c.units(component), Modes: modes}
	}
	return parts
}

func (r *Registry) importedUnits(impact *ImpactMap, parts []part, tracked map[string]bool) (int, error) {
	recordedUnits := 0
	for name, part := range impact.Parts {
		for unit, counts := range part.Units {
			if !tracked[unit] || unit != path.Clean(unit) || owner(parts, unit) != name {
				return 0, fmt.Errorf("returned impact map has an unowned unit %s", unit)
			}
			for mode, count := range counts {
				if count < 0 || !slices.ContainsFunc(r.Modes, func(rule ModeRule) bool { return rule.Name == mode }) {
					return 0, fmt.Errorf("returned impact map has invalid counts for %s", unit)
				}
			}
		}
		recordedUnits += len(part.Units)
	}
	return recordedUnits, nil
}

// collectionDir is where a candidate's lanes collect their test files, each lane beneath it in
// a directory of its own.
func collectionDir(root, context string) string {
	return filepath.Join(root, ".cache", "impact", "collection", context)
}

// collected is the inventory the collection reports beneath dir hold of request's parts and
// modes: each mode's files, and how many of its commands completed their collection.
func collected(dir string, request *CollectionRequest) (Collection, error) {
	collection := Collection{Schema: 1, Context: request.Context, Parts: map[string]map[string][]string{},
		Commands: map[string]map[string]int{}}
	err := filepath.WalkDir(dir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		var report struct {
			Schema                   int
			Context, Component, Mode string
			Units                    []string
		}
		data, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(data, &report)
		}
		if _, requested := request.Parts[report.Component][report.Mode]; err != nil || !requested {
			return err
		}
		if report.Schema != 1 || report.Context != request.Context {
			collection.Context = report.Context
		}
		if collection.Parts[report.Component] == nil {
			collection.Parts[report.Component], collection.Commands[report.Component] = map[string][]string{}, map[string]int{}
		}
		units := append(append([]string{}, collection.Parts[report.Component][report.Mode]...), report.Units...)
		slices.Sort(units)
		collection.Parts[report.Component][report.Mode] = slices.Compact(units)
		collection.Commands[report.Component][report.Mode]++
		return nil
	})
	return collection, err
}

// uncollected names each part:mode of request no lane collected yet.
func uncollected(collection Collection, request *CollectionRequest) []string {
	var waiting []string
	for component, modes := range request.Parts {
		for mode := range modes {
			if _, collected := collection.Parts[component][mode]; !collected {
				waiting = append(waiting, component+":"+mode)
			}
		}
	}
	slices.Sort(waiting)
	return waiting
}

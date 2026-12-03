package project

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CheckMap reports where root's AGENTS.md map has drifted from the tree. Each item of its
// `## Repository map` opens with a backticked path, which must exist, and every top-level
// directory the repository tracks must open some item's path; hidden directories are Infra's
// wiring, which the consumer contract maps.
func CheckMap(root string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		return nil, err
	}
	entries, found := mapEntries(string(data))
	if !found {
		return []string{"AGENTS.md has no ## Repository map"}, nil
	}
	var problems []string
	named := map[string]bool{}
	for _, entry := range entries {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(entry))); err != nil {
			problems = append(problems, fmt.Sprintf("the map names %s, which does not exist", entry))
		}
		first, _, _ := strings.Cut(entry, "/")
		named[first] = true
	}
	tracked, err := trackedFiles(root)
	if err != nil {
		return nil, err
	}
	var unnamed []string
	for _, file := range tracked {
		first, _, nested := strings.Cut(file, "/")
		if nested && !strings.HasPrefix(first, ".") && !named[first] && !slices.Contains(unnamed, first) {
			unnamed = append(unnamed, first)
		}
	}
	slices.Sort(unnamed)
	for _, directory := range unnamed {
		problems = append(problems, fmt.Sprintf("the map names nothing under %s/", directory))
	}
	return problems, nil
}

// mapEntries are the paths that open the items of the Repository map section.
func mapEntries(text string) ([]string, bool) {
	var entries []string
	inMap, found := false, false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, "## ") {
			inMap = line == "## Repository map"
			found = found || inMap
			continue
		}
		if inMap && strings.HasPrefix(line, "- `") {
			if entry, _, closed := strings.Cut(line[3:], "`"); closed {
				entries = append(entries, strings.TrimSuffix(strings.TrimPrefix(entry, "./"), "/"))
			}
		}
	}
	return entries, found
}

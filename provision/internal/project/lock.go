package project

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"

	"github.com/BurntSushi/toml"
)

// lockedPackages are a uv.lock's package records by name, every variant of a name joined: each
// record in a canonical form, the names its dependencies, extras and groups name, and the path of
// the workspace member it is, from the lock's directory, if it is one.
type lockedPackages map[string]struct {
	records []string
	depends []string
	member  string
}

// readLock reads a uv.lock's blob, of the version uv writes.
func readLock(root, blob string) (lockedPackages, error) {
	data, err := exec.Command("git", "-C", root, "cat-file", "blob", blob).Output()
	if err != nil {
		return nil, fmt.Errorf("reading lock %s: %w", blob, err)
	}
	var lock struct {
		Version int              `toml:"version"`
		Package []map[string]any `toml:"package"`
	}
	if _, err := toml.Decode(string(data), &lock); err != nil || lock.Version != 1 {
		return nil, fmt.Errorf("lock %s is no uv.lock of version 1: %v", blob, err)
	}
	packages := lockedPackages{}
	for _, record := range lock.Package {
		name, _ := record["name"].(string)
		canonical, err := json.Marshal(record)
		if err != nil {
			return nil, err
		}
		entry := packages[name]
		entry.records = append(entry.records, string(canonical))
		for _, field := range []string{"dependencies", "optional-dependencies", "dev-dependencies"} {
			entry.depends = append(entry.depends, dependencyNames(record[field])...)
		}
		source, _ := record["source"].(map[string]any)
		for _, kind := range []string{"editable", "virtual"} {
			if member, ok := source[kind].(string); ok {
				entry.member = member
			}
		}
		slices.Sort(entry.records)
		packages[name] = entry
	}
	return packages, nil
}

// dependencyNames are the names a record's dependency field gives, in a list or in lists by
// extra or group.
func dependencyNames(field any) []string {
	var names []string
	switch value := field.(type) {
	case []map[string]any:
		for _, dependency := range value {
			names = append(names, dependencyNames(dependency)...)
		}
	case []any:
		for _, dependency := range value {
			names = append(names, dependencyNames(dependency)...)
		}
	case map[string]any:
		if name, ok := value["name"].(string); ok {
			return []string{name}
		}
		for _, dependencies := range value {
			names = append(names, dependencyNames(dependencies)...)
		}
	}
	return names
}

// lockChange is what a change of a uv.lock reaches, read from both its blobs: each package whose
// records it adds, removes or changes, and every package depending on one in either lock; and the
// lock's workspace members by their paths.
func lockChange(root string, change Change) (reached map[string]bool, members map[string]string, err error) {
	before, err := readLock(root, change.From)
	if err != nil {
		return nil, nil, err
	}
	after, err := readLock(root, change.To)
	if err != nil {
		return nil, nil, err
	}
	dependents, members := map[string][]string{}, map[string]string{}
	for _, lock := range []lockedPackages{before, after} {
		for name, entry := range lock {
			for _, dependency := range entry.depends {
				dependents[dependency] = append(dependents[dependency], name)
			}
			if entry.member != "" {
				members[entry.member] = name
			}
		}
	}
	reached = map[string]bool{}
	var queue []string
	for name := range before {
		after[name] = after[name] // a package the change removes keeps no record
	}
	for name, entry := range after {
		if !slices.Equal(before[name].records, entry.records) {
			reached[name], queue = true, append(queue, name)
		}
	}
	for ; len(queue) > 0; queue = queue[1:] {
		for _, dependent := range dependents[queue[0]] {
			if !reached[dependent] {
				reached[dependent], queue = true, append(queue, dependent)
			}
		}
	}
	return reached, members, nil
}

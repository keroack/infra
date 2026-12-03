package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// agentsHeader opens every rendering, so whoever edits AGENTS.md learns where its parts live.
const agentsHeader = "<!-- Rendered by Infra. Put project instructions in .keroack/agents.md, " +
	"then run `bash setup.sh refresh`. -->"

// Agents renders root's AGENTS.md: infra's scaffold/agents instructions for every project,
// then one Validation section holding those for its own part's toolchain and options and its
// components' toolchains, each {platforms} the ones it builds for, then the project's own in
// .keroack/agents.md when it holds them. Codex reads only a real file, so the project carries
// the rendering rather than a link.
func (r *Registry) Agents(root, infra string) (string, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return "", err
	}
	return renderAgents(root, worktreeSource{infra}, r.rendering(marker))
}

func renderAgents(root string, selected source, inputs rendering) (string, error) {
	return composeAgents(root, selected, inputs, nil)
}

func composeAgents(root string, selected source, inputs rendering, starter *sourceFile) (string, error) {
	read := func(path string) (string, error) {
		file, err := selected.read(path)
		if err != nil {
			return "", fmt.Errorf("agent instructions %s: %w", path, err)
		}
		return strings.TrimRight(string(file.data), "\n"), nil
	}
	base, err := read("scaffold/agents/base.md")
	if err != nil {
		return "", err
	}
	validation := []string{"## Validation"}
	for _, path := range inputs.validation {
		text, err := read(path)
		if err != nil {
			return "", err
		}
		validation = append(validation, strings.ReplaceAll(text, "{platforms}", spoken(inputs.platforms)))
	}
	parts := []string{agentsHeader, base, strings.Join(validation, "\n\n")}
	if starter != nil {
		parts = append(parts, strings.TrimRight(string(starter.data), "\n"))
	} else if _, err := os.Lstat(filepath.Join(root, ".keroack", "agents.md")); err == nil {
		path, err := PhysicalFile(root, ".keroack/agents.md")
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		parts = append(parts, strings.TrimRight(string(data), "\n"))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return strings.Join(parts, "\n\n") + "\n", nil
}

// spoken lists names as a sentence does: "Linux, macOS and Windows", or "no platform" for none.
func spoken(names []string) string {
	switch len(names) {
	case 0:
		return "no platform"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

package project

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// PreCommit renders root's pre-commit configuration from the layers in infra's
// scaffold/pre-commit: the base, then the layers its own part's toolchain names and those each
// component's does, each once. {infra}/ spells the pinned Infra's path from the project root (none in
// Infra's own checkout) and {links} the instruction files that are links into it, which a
// checkout without symlinks holds as newline-less text the whitespace fixers must not touch.
// {verbatim} expands to literal paths of the project's originals kept byte for byte.
func (r *Registry) PreCommit(root, infra string) (string, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return "", err
	}
	same, _ := filepath.EvalSymlinks(root)
	return renderPreCommit(worktreeSource{infra}, marker, r.rendering(marker), same == infra)
}

func renderPreCommit(selected source, marker *Marker, inputs rendering, own bool) (string, error) {
	layers := append([]string{"base"}, inputs.preCommit...)
	var rendered strings.Builder
	fmt.Fprintf(&rendered, "# Infra renders this file from its pre-commit layers (%s);\n"+
		"# `bash setup.sh refresh` rewrites it, so changes belong in Infra.\n",
		strings.Join(layers, ", "))
	for index, layer := range layers {
		file, err := selected.read("scaffold/pre-commit/" + layer + ".yaml")
		if err != nil {
			return "", fmt.Errorf("pre-commit layer %s: %w", layer, err)
		}
		text := string(file.data)
		if index > 0 {
			// A layer is a document of its own; its repositories join the base's list.
			_, repos, found := strings.Cut(text, "\nrepos:\n")
			if !found {
				return "", fmt.Errorf("pre-commit layer %s has no repos list", layer)
			}
			text = "\n" + repos
		}
		rendered.WriteString(text)
	}
	prefix, links := "third_party/keroack/infra/", `\.claude/CLAUDE\.md|\.(claude|agents|qwen)/(rules/[^/]+\.md|skills/[^/]+)`
	decoderExclusion := ""
	if own {
		// Infra's own .agents/rules and .agents/skills/sync-upstream-skills are canonical; its
		// provider links and workflow skill symlinks point to them or scaffold/skills/.
		prefix, links = "", `\.claude/CLAUDE\.md|\.(claude|agents)/skills/[^/]+|\.(claude|qwen)/rules/[^/]+\.md`
		decoderExclusion = "        exclude: " + `^\.github/actions/images/bin/layer-cache-decoder-linux-amd64\Z` + "\n"
	}
	var verbatim strings.Builder
	for _, path := range marker.Project.Verbatim {
		escaped := strings.NewReplacer("#", `\#`, " ", `\ `).Replace(regexp.QuoteMeta(path))
		fmt.Fprintf(&verbatim, "            %s|\n", escaped)
	}
	return strings.NewReplacer(
		"{infra}/", prefix,
		"{links}", links,
		"            {verbatim}\n", verbatim.String(),
		"        # {infra-decoder-exclusion}\n", decoderExclusion,
	).Replace(rendered.String()), nil
}

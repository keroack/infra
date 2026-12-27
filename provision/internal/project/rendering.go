package project

import (
	"bytes"
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type managedOutput struct {
	path string
	sourceFile
	suffix []byte
}

func renderingPath(name string) error {
	if !fs.ValidPath(name) || name == "." || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:\x00\r\n\t") || strings.EqualFold(strings.Split(name, "/")[0], ".git") {
		return fmt.Errorf("unsafe rendering path %q", name)
	}
	return nil
}

// Layer overlays and explicit shared mappings resolve once, before specialized composers
// produce the same catalog used by comparison and publication.
func managedCatalog(root string, selected source, registry *Registry, marker *Marker, own bool) ([]managedOutput, error) {
	return resolvedCatalog(root, selected, registry, marker, own, nil)
}

// creation is what create renders a new project from: its starter, and the platforms it selects.
type creation struct {
	starter   *Starter
	platforms []string
}

// resolvedCatalog is what refresh renders, and, given a new project's creation, what create
// renders: every template of its starter's toolchain's layers and its own, whose files then mark
// the project's parts as they will on refresh.
func resolvedCatalog(root string, selected source, registry *Registry, marker *Marker, own bool, create *creation) ([]managedOutput, error) {
	initial := create != nil
	var reserved, platforms []string
	var templates map[string]sourceFile
	var err error
	if initial {
		toolchain := registry.toolchain(create.starter.Toolchain)
		reserved, platforms = create.starter.Reserved, create.platforms
		layers := slices.Concat(registry.Project.Layers, toolchain.Layers, create.starter.Layers)
		if templates, err = layerTemplates(selected, layers, marker, reserved, toolchain, platforms, nil); err != nil {
			return nil, err
		}
		if marker.detected, err = registry.detect(renderedFiles(templates), marker); err != nil {
			return nil, err
		}
	}
	inputs := registry.rendering(marker)
	toolchain := registry.toolchain(marker.detected.toolchain)
	if !initial {
		var exclude []string
		if own {
			exclude = inputs.stubs
		}
		if templates, err = layerTemplates(selected, inputs.layers, nil, nil, toolchain, nil, exclude); err != nil {
			return nil, err
		}
	}
	ownBake := own && registry.Project.CI != nil && slices.Contains(marker.detected.options, registry.Project.CI)
	paths := slices.Clone(inputs.shared)
	if own {
		paths = append(paths, "AGENTS.md")
		if ownBake {
			paths = append(paths, qualityWorkflow)
		}
	} else {
		paths = append(paths, inputs.stubs...)
	}
	if initial {
		paths = append(slices.Sorted(maps.Keys(templates)), paths...)
	}
	seen := map[string]bool{}
	var out []managedOutput
	for _, target := range paths {
		if seen[target] {
			continue
		}
		seen[target] = true
		if err := templatePath(target, initial); err != nil {
			return nil, err
		}
		file := sourceFile{mode: 0o644}
		var err error
		switch {
		case target == "AGENTS.md":
			var text string
			if initial {
				starter := templates[".keroack/agents.md"]
				text, err = composeAgents(root, selected, inputs, &starter)
			} else {
				text, err = renderAgents(root, selected, inputs)
			}
			file.data = []byte(text)
		case target == ".pre-commit-config.yaml":
			var text string
			text, err = renderPreCommit(selected, marker, inputs, own)
			file.data = []byte(text)
		case target == qualityWorkflow && ownBake:
			file, err = selected.read("scaffold/templates/toolchain/bake/" + qualityWorkflow)
			if err == nil {
				consumerStep := []byte("        uses: keroack/infra/.github/actions/bake@__INFRA_COMMIT__\n        with:\n          targets: ${{ inputs.targets }}")
				ownStep := []byte("        shell: bash\n        env:\n          TARGETS: ${{ inputs.targets }}\n          GITHUB_BASE_SHA: ${{ github.event.pull_request.base.sha }}\n          GITHUB_BEFORE_SHA: ${{ github.event.before }}\n          GITHUB_TOKEN: ${{ github.token }}\n        run: bash .github/actions/bake/bake.sh")
				if bytes.Count(file.data, consumerStep) != 2 {
					return nil, fmt.Errorf("unexpected Bake step shape in scaffold/templates/toolchain/bake/%s", qualityWorkflow)
				}
				file.data = bytes.ReplaceAll(file.data, consumerStep, ownStep)
				// Infra records no pin of itself: it releases with the script of the pushed commit.
				file.data = bytes.ReplaceAll(file.data, []byte("tarball/__INFRA_COMMIT__"), []byte("tarball/$GITHUB_SHA"))
			}
		default:
			var exists bool
			file, exists = templates[cmp.Or(inputs.sources[target], target)]
			if explicit, ok := inputs.templates[target]; ok {
				if err := renderingPath(explicit); err != nil {
					return nil, err
				}
				file, err = readTemplate(selected, "scaffold/templates/"+explicit)
				exists = true
				if err == nil && initial {
					file.data, err = renderTemplate(file.data, identityTokens(marker, reserved, false, platforms), toolchain, platforms, false)
				}
			}
			if !exists {
				return nil, fmt.Errorf("the selected templates have no %s", target)
			}
		}
		if err != nil {
			return nil, err
		}
		if target == imageWorkflow && marker.imageWorkflow != nil {
			file.data = marker.imageWorkflow
		}
		if descriptor, ok := workflowRunnerDescriptors[target]; ok && !initial && !(target == imageWorkflow && marker.imageWorkflow != nil) {
			runner, err := readDescriptorRunner(root, descriptor)
			if err != nil {
				return nil, err
			}
			file.data, err = renderARCRunner(file.data, runner)
			if err != nil {
				return nil, err
			}
		}
		var suffix []byte
		if target == ".envrc" {
			if path, err := PhysicalFile(root, target); err == nil {
				current, err := os.ReadFile(path)
				if err != nil {
					return nil, err
				}
				suffix = envrcSuffix(current)
				file.data = append(file.data, suffix...)
			}
		}
		out = append(out, managedOutput{target, file, suffix})
	}
	return out, nil
}

const envrcNativeGap = "# Native gap: direnv needs a sourceable bridge to the engine's environment and watch records."

// Only the two managed openings own the block through unset keroack. Everything
// after that line remains byte-for-byte project content.
func envrcSuffix(data []byte) []byte {
	lines := bytes.SplitAfter(data, []byte("\n"))
	text := func(line []byte) string {
		return string(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r")))
	}
	start := 0
	if text(lines[0]) == envrcNativeGap {
		start = 1
	}
	if len(lines) < start+2 || text(lines[start]) != "# Keroack's environment, from the pinned Infra's direnv library (Infra's" || text(lines[start+1]) != "# docs/consumer-contract.md); project lines may follow this block." {
		return nil
	}
	offset := 0
	for _, line := range lines {
		offset += len(line)
		if text(line) == "unset keroack" {
			return data[offset:]
		}
	}
	return nil
}

func validateCatalogPaths(catalog []managedOutput, links []managedLink) error {
	var paths []string
	for _, file := range catalog {
		paths = append(paths, file.path)
	}
	for _, link := range links {
		paths = append(paths, link.path)
	}
	for i, name := range paths {
		lower := strings.ToLower(name)
		for _, previous := range paths[:i] {
			other := strings.ToLower(previous)
			if lower == other || strings.HasPrefix(lower, other+"/") || strings.HasPrefix(other, lower+"/") {
				return fmt.Errorf("managed output collision: %s and %s", previous, name)
			}
		}
	}
	return nil
}

package project

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type refreshInputs struct {
	root, infra        string
	own                bool
	catalog            []managedOutput
	links              []managedLink
	obsolete           []managedLink
	ignored            []string
	git                []string
	imageWorkflowDrift bool
	// kept are the component stubs a component holds of its own, which refresh leaves.
	kept []string
	// unversioned are the component stubs of Infra's that would read a version.txt beside them
	// which the component lacks: refresh writes none of them, and its check fails on each.
	unversioned []string
}

// infraRendering marks the docstring line of a stub Infra renders, which every revision of the
// stub keeps, by which refresh knows a component's stub for Infra's rendering, an earlier one's
// included.
const infraRendering = "Infra renders this file"

// infraRendered reports whether a component's stub holds Infra's rendering line, template's, where
// template holds it: a module that mentions the words elsewhere is its own.
func infraRendered(data, template []byte) bool {
	ours, theirs := bytes.Split(template, []byte("\n")), bytes.Split(data, []byte("\n"))
	index := slices.IndexFunc(ours, func(line []byte) bool { return bytes.Contains(line, []byte(infraRendering)) })
	return index >= 0 && index < len(theirs) && bytes.Equal(theirs[index], ours[index])
}

func resolveRefresh(root, infra string) (*refreshInputs, error) {
	root, err := physicalRoot(root)
	if err != nil {
		return nil, err
	}
	infra, err = physicalRoot(infra)
	if err != nil {
		return nil, err
	}
	var selected source
	own := sameDirectory(root, infra)
	var git []string
	if !own {
		git, err = rootGitEnvironment(root)
		if err != nil {
			return nil, err
		}
	}
	if !own && initializationState(root) {
		if _, statErr := os.Lstat(filepath.Join(root, infraPath)); os.IsNotExist(statErr) {
			selected, err = captureSource(infra, "HEAD")
		} else {
			selected, own, err = refreshSource(root, infra, git)
		}
	} else {
		selected, own, err = refreshSource(root, infra, git)
	}
	if err != nil {
		return nil, err
	}
	registry, err := renderingRegistry(selected)
	if err != nil {
		return nil, err
	}
	marker, err := registry.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	var imageWorkflowDrift bool
	if !own && registry.Project.Images != nil {
		marker.imageWorkflow, imageWorkflowDrift, err = scopedImageWorkflow(root, git, selected)
		if err != nil {
			return nil, err
		}
		if marker.imageWorkflow != nil && !slices.Contains(marker.detected.options, registry.Project.Images) {
			marker.detected.options = append(marker.detected.options, registry.Project.Images)
		}
	}
	catalog, err := managedCatalog(root, selected, registry, marker, own)
	if err != nil {
		return nil, err
	}
	links, obsolete, err := refreshLinks(selected, registry, marker, own)
	if err != nil {
		return nil, err
	}
	if err := validateCatalogPaths(catalog, links); err != nil {
		return nil, err
	}
	// A component's stub is Infra's to write where the component holds none, or holds Infra's
	// rendering, and holds the version.txt it reads, through a link as its lane reads it too; a
	// file of the component's own is the component's.
	sources := registry.rendering(marker).sources
	var kept, unversioned []string
	catalog = slices.DeleteFunc(catalog, func(output managedOutput) bool {
		if _, stub := sources[output.path]; !stub {
			return false
		}
		if file, err := PhysicalFile(root, output.path); err == nil {
			if data, err := os.ReadFile(file); err == nil && !infraRendered(data, output.data) {
				kept = append(kept, output.path)
				return true
			}
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path.Dir(output.path)), "version.txt")); err != nil || !info.Mode().IsRegular() {
			unversioned = append(unversioned, output.path)
			return true
		}
		return false
	})
	return &refreshInputs{root, infra, own, catalog, links, obsolete, marker.ignored, git, imageWorkflowDrift, kept, unversioned}, nil
}

func (inputs *refreshInputs) unversionedProblems() []string {
	var problems []string
	for _, stub := range inputs.unversioned {
		problems = append(problems, fmt.Sprintf("%s has no version.txt for Infra's %s to read", path.Dir(stub), path.Base(stub)))
	}
	return problems
}

// CheckRefresh compares one source-bound catalog without writing or planning lanes, and names
// the retired marker lines it ignores and the component stubs it leaves to their components.
func CheckRefresh(root, infra string) (problems, ignored, kept []string, err error) {
	inputs, err := resolveRefresh(root, infra)
	if err != nil {
		return nil, nil, nil, err
	}
	problems, err = inputs.check()
	return problems, inputs.ignored, inputs.kept, err
}

func (inputs *refreshInputs) check() ([]string, error) {
	root, infra, own := inputs.root, inputs.infra, inputs.own
	var problems []string
	if inputs.imageWorkflowDrift {
		problems = append(problems, "stage-zero "+imageWorkflow+" bytes or mode differ from the selected Infra rendering")
	}
	for _, file := range inputs.catalog {
		path, err := PhysicalFile(root, file.path)
		if err != nil {
			problems = append(problems, file.path+" is missing or is not a physical regular file")
			continue
		}
		actual, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(actual, file.data) {
			problems = append(problems, file.path+" differs from the selected Infra rendering")
		}
	}
	problems = append(problems, inputs.unversionedProblems()...)
	problems = append(problems, inputs.registrationProblems()...)
	if !own {
		tree, err := newPublicationTree(root)
		if err != nil {
			return nil, err
		}
		tree.gitEnvironment = inputs.git
		index, err := tree.index()
		if err != nil {
			return nil, err
		}
		for _, link := range inputs.links {
			_, physicalErr := tree.inspect(link.path)
			target, readErr := os.Readlink(filepath.Join(root, link.path))
			recorded, err := recordedLink(tree, link, index[link.path], true)
			if err != nil {
				return nil, err
			}
			if physicalErr != nil || readErr != nil || target != link.target || !recorded || index[link.path][0].flag != "H" {
				problems = append(problems, link.path+" is missing or is not the managed Git symlink")
			}
		}
		for _, link := range inputs.obsolete {
			recognized, err := recordedLink(tree, link, index[link.path], false)
			if err != nil {
				return nil, err
			}
			if recognized {
				problems = append(problems, link.path+" is an obsolete managed link")
			}
		}
	}

	// Preserve drift diagnostics for present foreign rule and skill links.
	for _, provider := range []string{".agents", ".claude", ".qwen"} {
		for _, directory := range []string{"rules", "skills"} {
			relative := provider + "/" + directory
			entries, err := os.ReadDir(filepath.Join(root, relative))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if entry.Type()&os.ModeSymlink == 0 {
					continue
				}
				name := relative + "/" + entry.Name()
				target, err := filepath.EvalSymlinks(filepath.Join(root, name))
				sourceRoot := infra
				if !own {
					sourceRoot = filepath.Join(root, filepath.FromSlash(infraPath))
				}
				if err != nil || !strings.HasPrefix(target, sourceRoot+string(filepath.Separator)) {
					problems = append(problems, fmt.Sprintf("%s does not resolve into Infra", name))
				}
			}
		}
	}
	return problems, nil
}

func (inputs *refreshInputs) registrationProblems() []string {
	root, own := inputs.root, inputs.own
	var problems []string
	if !own {
		if _, err := PhysicalFile(root, ".gitmodules"); err != nil {
			problems = append(problems, ".gitmodules does not register the canonical Infra submodule")
		} else {
			for _, field := range []struct{ key, want string }{{"path", infraPath}, {"url", infraURL}} {
				value, err := sourceGit(root, "config", "-f", ".gitmodules", "--get-all", "submodule.keroack/infra."+field.key)
				if err != nil || strings.TrimSuffix(string(value), "\n") != field.want {
					problems = append(problems, ".gitmodules does not register the canonical Infra submodule "+field.key)
				}
			}
		}
	}
	return problems
}

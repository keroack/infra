package project

import (
	"bytes"
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// Marker is a repository's .keroack/project.toml.
type Marker struct {
	imageWorkflow []byte
	checks        []platformChecks
	Project       struct {
		Schema   int               `toml:"schema"`
		ID       string            `toml:"id"`
		Name     string            `toml:"name"`
		Tools    map[string]string `toml:"tools"`
		Verbatim []string          `toml:"verbatim"`
		// Links are optional registry link sets the project selects beyond its default and toolchain sets.
		Links []string `toml:"links"`
		// Modes are the modes beyond light the project's tests take, nil where it declares none.
		Modes           []string            `toml:"modes"`
		TargetTestModes map[string][]string `toml:"target-test-modes"`
		GoOperatorE2E   goOperatorTests     `toml:"go-operator-e2e"`
		// Warm and Doctor are the project's own warm steps and offline checks, in the registry's
		// forms, which its plan runs from its root after its toolchain's.
		Warm   []string `toml:"warm"`
		Doctor []Check  `toml:"doctor"`
	} `toml:"project"`
	Hooks struct {
		PreSync  string `toml:"pre-sync"`
		PostSync string `toml:"post-sync"`
	} `toml:"hooks"`
	Components map[string]Component `toml:"components"`
	Artifacts  []Artifact           `toml:"artifacts"`
	// ignored are the retired lines the marker holds, which nothing reads: a part's kind and the
	// project's platforms, which detection decides.
	ignored  []string
	detected detection
}

type Component struct {
	// Path is the component's directory from the repository root, or one marker file in it, which
	// selects its toolchain where the directory marks several; it is the directory once detected.
	Path string `toml:"path"`
	// PreSync is a file, named from the repository root, sourced before the component's sync.
	PreSync string `toml:"pre-sync"`
	// Modes are the modes beyond light the component's tests take, nil where it declares none.
	Modes           []string            `toml:"modes"`
	TargetTestModes map[string][]string `toml:"target-test-modes"`
	Tools           map[string]string   `toml:"tools"`
	// Reads are globs, from the repository root, of the files beyond its own the component's tests
	// run, which reach it whole.
	Reads     []string `toml:"reads"`
	toolchain string
	checks    []platformChecks
}

// Artifact is a download the project declares: fetched into the downloads family as
// <name>-<sha256> and verified on every use.
type Artifact struct {
	Name   string `toml:"name"`
	URL    string `toml:"url"`
	SHA256 string `toml:"sha256"`
	Size   int64  `toml:"size"`
}

var (
	toolPattern      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	pathPattern      = regexp.MustCompile(`^(\.|[A-Za-z0-9_-]+(/[A-Za-z0-9_.-]+)*)$`)
	componentPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
	// The downloads family's names, which its collector reads: <name>-<sha256>.
	artifactPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,99}$`)
	digestPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// PhysicalFile fails unless relative is a regular file under root reached through real
// directories only.
func PhysicalFile(root, relative string) (string, error) {
	path := root
	parts := strings.Split(relative, "/")
	for index, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return "", fmt.Errorf("%s is missing", relative)
		}
		if index < len(parts)-1 && !info.IsDir() || index == len(parts)-1 && !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s must be a regular file reached through real directories", relative)
		}
	}
	return path, nil
}

// ReadMarker reads root's marker, detects each of its parts' toolchains among root's files, and
// checks both against the registry.
func (r *Registry) ReadMarker(root string) (*Marker, error) {
	project, err := projectFiles(root)
	if err != nil {
		return nil, err
	}
	return r.readMarker(root, project, "")
}

// retired reports whether key is a line markers once held and the engine now ignores.
func retired(key toml.Key) bool {
	return len(key) == 2 && key[0] == "project" && (key[1] == "kind" || key[1] == "platforms") ||
		len(key) == 3 && key[0] == "components" && key[2] == "kind"
}

// readMarker reads root's marker, detecting its parts among its tree's files. A new project's
// starter supplies its own toolchain before its files have been rendered.
func (r *Registry) readMarker(root string, tree files, starterToolchain string) (*Marker, error) {
	path, err := PhysicalFile(root, ".keroack/project.toml")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) > 64*1024 {
		return nil, fmt.Errorf("project marker exceeds 64 KiB")
	}
	var marker Marker
	meta, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&marker)
	if err != nil {
		return nil, fmt.Errorf("project marker: %w", err)
	}
	// Remove this check when BurntSushi/toml#531's fix rejects non-tables natively.
	for _, key := range meta.Keys() {
		last := key[len(key)-1]
		partTable := last == "tools" || last == "target-test-modes"
		table := len(key) == 1 && key[0] == "components" ||
			len(key) == 2 && key[0] == "project" && partTable ||
			len(key) == 3 && key[0] == "components" && partTable
		if kind := meta.Type(key...); table && kind != "Hash" {
			return nil, fmt.Errorf("project marker: %s must be a table, got %s", key, kind)
		}
	}
	for _, key := range meta.Undecoded() {
		if !retired(key) {
			return nil, fmt.Errorf("unsupported project marker field: %s", key)
		}
		marker.ignored = append(marker.ignored, key.String())
	}
	if err := lowercase(meta, ""); err != nil {
		return nil, fmt.Errorf("project marker: %w", err)
	}
	project := marker.Project
	if project.Schema != 1 {
		return nil, fmt.Errorf("unsupported project schema")
	}
	if !namePattern.MatchString(project.Name) {
		return nil, fmt.Errorf("invalid project.name")
	}
	for index, path := range project.Verbatim {
		if !fs.ValidPath(path) || path == "." || !filepath.IsLocal(path) {
			return nil, fmt.Errorf("project.verbatim needs canonical repository-relative file paths: %q", path)
		}
		if strings.IndexFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return nil, fmt.Errorf("project.verbatim paths must be printable: %q", path)
		}
		if slices.Contains(project.Verbatim[:index], path) {
			return nil, fmt.Errorf("duplicate verbatim path: %s", path)
		}
		if _, err := PhysicalFile(root, path); err != nil {
			return nil, fmt.Errorf("project.verbatim: %w", err)
		}
	}
	for index, set := range project.Links {
		if _, ok := r.Links[set]; !ok {
			return nil, fmt.Errorf("project.links names unknown link set %q", set)
		}
		if slices.Contains(project.Links[:index], set) {
			return nil, fmt.Errorf("duplicate project.links entry: %s", set)
		}
	}
	for name, component := range marker.Components {
		if component.Path == "" {
			component.Path = "."
			marker.Components[name] = component
		}
		if name == "deliver" {
			return nil, fmt.Errorf("component %s needs another name: its release tags would ask for deliveries", name)
		}
		if !namePattern.MatchString(name) || component.Path != "." && (!fs.ValidPath(component.Path) || !componentPattern.MatchString(component.Path)) {
			return nil, fmt.Errorf("component %s needs a name and a path inside the repository", name)
		}
		for _, glob := range component.Reads {
			if !fs.ValidPath(glob) || glob == "." {
				return nil, fmt.Errorf("component %s reads globs from the repository root, inside it: %q", name, glob)
			}
		}
	}
	if marker.detected, err = r.detect(tree, &marker); err != nil {
		return nil, err
	}
	if meta.IsDefined("project", "go-operator-e2e") && marker.detected.toolchain != "go" {
		return nil, fmt.Errorf("project.go-operator-e2e requires a detected root Go project")
	}
	if err := project.GoOperatorE2E.validate(); err != nil {
		return nil, err
	}
	toolchain := r.toolchain(cmp.Or(marker.detected.toolchain, starterToolchain))
	if len(project.GoOperatorE2E) > 0 {
		selector := toolchain.Modes["e2e"].Select
		if _, err := regexp.Compile(selector); err != nil || strings.TrimSpace(selector) == "" || strings.TrimSpace(toolchain.ModeCheck) == "" {
			return nil, fmt.Errorf("go-operator-e2e requires a Go mode proof and a nonempty valid E2E discovery selector")
		}
	}
	if err := toolchain.checkModes(project.Modes, "project"); err != nil {
		return nil, err
	}
	marker.checks = toolchain.selectedChecks(marker.detected.platforms)
	if err := checkTargetTestModes(marker.checks, project.Modes, project.TargetTestModes, "project"); err != nil {
		return nil, err
	}
	if err := checkTools(project.Tools, project.Modes, "project"); err != nil {
		return nil, err
	}
	for name, component := range marker.Components {
		found := marker.detected.components[name]
		component.Path, component.toolchain = found.path, found.toolchain
		toolchain := r.Toolchains[component.toolchain]
		if err := toolchain.checkModes(component.Modes, "component "+name); err != nil {
			return nil, err
		}
		for _, checks := range slices.Concat(marker.checks, toolchain.selectedChecks(found.platforms)) {
			if slices.Contains(checks.Components, component.toolchain) &&
				!slices.ContainsFunc(component.checks, func(held platformChecks) bool { return held.platform == checks.platform }) {
				component.checks = append(component.checks, checks)
			}
		}
		marker.Components[name] = component
		if err := checkTargetTestModes(component.checks, component.Modes, component.TargetTestModes, "components."+name); err != nil {
			return nil, err
		}
		if err := checkTools(component.Tools, component.Modes, "component "+name); err != nil {
			return nil, err
		}
		for _, required := range toolchain.Requires {
			if _, err := PhysicalFile(root, filepath.ToSlash(filepath.Join(component.Path, required))); err != nil {
				return nil, fmt.Errorf("component %s: %w", name, err)
			}
		}
	}
	for index, artifact := range marker.Artifacts {
		location, err := url.Parse(artifact.URL)
		if !artifactPattern.MatchString(artifact.Name) || err != nil || location.Scheme != "https" ||
			location.Host == "" || !digestPattern.MatchString(artifact.SHA256) || artifact.Size <= 0 {
			return nil, fmt.Errorf("artifact %d needs a lowercase name, an https url, a sha256 and a size", index+1)
		}
		if slices.ContainsFunc(marker.Artifacts[:index], func(other Artifact) bool { return other.Name == artifact.Name }) {
			return nil, fmt.Errorf("duplicate artifact: %s", artifact.Name)
		}
	}
	return &marker, nil
}

// checkModes checks the modes a part declares: each once, one its toolchain defines beyond light.
func (t *Toolchain) checkModes(modes []string, part string) error {
	for index, mode := range modes {
		if _, defined := t.Modes[mode]; !defined || slices.Contains(modes[:index], mode) {
			return fmt.Errorf("%s declares modes once each, and only those its toolchain defines beyond light: its toolchain does not define %q, or it declares it twice", part, mode)
		}
	}
	return nil
}

func checkTargetTestModes(available []platformChecks, declared []string, table map[string][]string, part string) error {
	for _, target := range slices.Sorted(maps.Keys(table)) {
		index := slices.IndexFunc(available, func(checks platformChecks) bool { return checks.platform == target })
		if index < 0 {
			return fmt.Errorf("%s.target-test-modes.%s requires a detected target with checks", part, target)
		}
		modes := table[target]
		for i, mode := range modes {
			if !slices.Contains(declared, mode) || len(available[index].Modes[mode]) == 0 || slices.Contains(modes[:i], mode) {
				return fmt.Errorf("%s.target-test-modes.%s: %q must be declared beyond light, checked by the target, and listed once", part, target, mode)
			}
		}
	}
	return nil
}

// Ignored are the retired lines the marker holds, which nothing reads.
func (m *Marker) Ignored() []string { return m.ignored }

// modes are the modes the part of component declares, nil where it declares none.
func (m *Marker) modes(component string) []string {
	if component == "" {
		return m.Project.Modes
	}
	return m.Components[component].Modes
}

// testModes are the variables that tell the runner of component's part the modes it declares,
// light among them.
func (m *Marker) testModes(component string) map[string]string {
	declared := m.modes(component)
	return map[string]string{"KEROACK_TEST_MODES": strings.Join(append([]string{"light"}, declared...), " "),
		"KEROACK_TEST_SCOPE": cmp.Or(component, "root")}
}

func checkTools(table map[string]string, modes []string, part string) error {
	for _, key := range slices.Sorted(maps.Keys(table)) {
		phase := key
		if key == "heavy-linux" {
			phase = "heavy"
		}
		if phase != "sync" && phase != "light" && !slices.Contains(modes, phase) {
			return fmt.Errorf("%s.tools key %q must be sync, light, a declared mode, or heavy-linux when heavy is declared", part, key)
		}
		tools := strings.Split(table[key], " ")
		for index, tool := range tools {
			if !toolPattern.MatchString(tool) || slices.Contains(tools[:index], tool) {
				return fmt.Errorf("%s.tools.%s must list space-separated capability names once each: %q", part, key, table[key])
			}
		}
	}
	return nil
}

// tools are a part's capabilities for phase on host, every phase's where phase is empty.
func (m *Marker) tools(component, phase, host string) []string {
	table := m.Project.Tools
	if component != "" {
		table = m.Components[component].Tools
	}
	var tools []string
	for _, key := range slices.Sorted(maps.Keys(table)) {
		mode := key
		if key == "heavy-linux" {
			if host != "linux" {
				continue
			}
			mode = "heavy"
		}
		if phase == "" || phase == mode {
			tools = append(tools, strings.Fields(table[key])...)
		}
	}
	return tools
}

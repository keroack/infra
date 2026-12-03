package project

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Mark is a file a toolchain's own tool reads, which marks a part as the toolchain's: there, holding
// a TOML key (with its value), holding or lacking text a pattern matches, or a bake target building
// a Dockerfile from the file's directory.
type Mark struct {
	File    string `toml:"file"`
	Key     string `toml:"key"`
	Value   string `toml:"value"`
	Pattern string `toml:"pattern"`
	Lacks   string `toml:"lacks"`
	Bake    string `toml:"bake"`
}

// markForm is which of its forms a mark takes.
type markForm int

const (
	formFile markForm = iota
	formKey
	formText
	formBake
)

// sign reports whether a project's file marks it, as the mark's form says.
type sign interface {
	marks(project files, name string) (bool, error)
}

// present is a file that marks by being there, unread: one the project tracks, which must then
// be a regular file.
type present struct{}

func (present) marks(project files, name string) (bool, error) { return project.tracks(name) }

// content is a file that marks by what it holds, which the mark's form reads.
type content func(data []byte) bool

func (reads content) marks(project files, name string) (bool, error) {
	data, held, err := project.read(name)
	return held && reads(data), err
}

// tomlKey is a dotted key the TOML file defines, holding value where one is named.
type tomlKey struct{ key, value string }

func (s tomlKey) marks(data []byte) bool {
	var found any
	if _, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&found); err != nil {
		return false
	}
	for _, key := range strings.Split(s.key, ".") {
		table, ok := found.(map[string]any)
		if found, ok = table[key]; !ok {
			return false
		}
	}
	return s.value == "" || found == s.value
}

// text is a pattern the file's text holds, or lacks.
type text struct {
	pattern *regexp.Regexp
	holds   bool
}

func (s text) marks(data []byte) bool { return s.pattern.Match(data) == s.holds }

// bakeTarget is a target of a bake file that builds dockerfile from the file's own directory, bake's
// defaults or the same spelled out.
type bakeTarget struct{ dockerfile string }

func (s bakeTarget) marks(data []byte) bool {
	var bake struct {
		Target map[string]struct{ Context, Dockerfile string }
	}
	if json.Unmarshal(data, &bake) != nil {
		return false
	}
	for _, target := range bake.Target {
		if path.Clean(cmp.Or(target.Context, ".")) == "." && path.Clean(cmp.Or(target.Dockerfile, "Dockerfile")) == s.dockerfile {
			return true
		}
	}
	return false
}

// form is the one form a mark's fields name: a file alone, or one of a key, a pattern and a bake
// target beside it.
func (m Mark) form() (markForm, error) {
	form, named := formFile, 0
	if m.Key != "" {
		form, named = formKey, named+1
	}
	if m.Pattern != "" || m.Lacks != "" {
		form, named = formText, named+1
	}
	if m.Bake != "" {
		form, named = formBake, named+1
	}
	if !fs.ValidPath(m.File) || m.File == "." || strings.Contains(m.File, "/") || named > 1 || m.Pattern != "" && m.Lacks != "" ||
		m.Value != "" && m.Key == "" {
		return form, fmt.Errorf("a mark names one file and at most one of a key (with a value), a pattern it holds or lacks, or a bake target: %+v", m)
	}
	return form, nil
}

// sign is how the mark asks of its file: its presence, or what it holds.
func (m Mark) sign() (sign, error) {
	form, err := m.form()
	if err != nil {
		return nil, err
	}
	switch form {
	case formFile:
		return present{}, nil
	case formKey:
		return content(tomlKey{m.Key, m.Value}.marks), nil
	case formText:
		pattern, err := regexp.Compile(m.Pattern + m.Lacks)
		return content(text{pattern, m.Pattern != ""}.marks), err
	case formBake:
		return content(bakeTarget{path.Clean(m.Bake)}.marks), nil
	}
	return nil, fmt.Errorf("a mark of no form: %+v", m)
}

// ciDescriptor is the file by which a project declares BuildKit Bake checks.
const ciDescriptor = ".keroack/ci.json"

// imageDescriptor is the file by which a project declares the images it builds, which the
// images pipeline reads and admits (tools/cmd/images).
const imageDescriptor = ".keroack/images.json"

// files are what detection reads of a project: slash-separated paths from its root, their
// contents, whether it holds one, and whether it tracks one, which must then be a regular file;
// neither of the last two opens anything.
type files interface {
	read(name string) ([]byte, bool, error)
	holds(name string) bool
	tracks(name string) (bool, error)
	names() []string
}

// checkout is a project's files on disk that Git tracks, or every one outside a Git checkout.
type checkout struct {
	root    string
	tracked map[string]bool
}

func (c checkout) read(name string) ([]byte, bool, error) {
	if !c.tracked[name] {
		return nil, false, nil
	}
	data, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(name)))
	return data, true, err
}

// holds reports whether Git tracks name and the worktree holds it as a regular file reached
// through real directories.
func (c checkout) holds(name string) bool {
	held, _ := c.tracks(name)
	return held
}

// tracks reports whether Git tracks name, and fails unless the worktree then holds it as a
// regular file reached through real directories: it opens nothing.
func (c checkout) tracks(name string) (bool, error) {
	if !c.tracked[name] {
		return false, nil
	}
	_, err := PhysicalFile(c.root, name)
	return err == nil, err
}

func (c checkout) names() []string { return slices.Collect(maps.Keys(c.tracked)) }

// renderedFiles are the files create renders for a new project.
type renderedFiles map[string]sourceFile

func (r renderedFiles) read(name string) ([]byte, bool, error) {
	file, ok := r[name]
	return file.data, ok, nil
}

func (r renderedFiles) holds(name string) bool {
	_, ok := r[name]
	return ok
}

func (r renderedFiles) tracks(name string) (bool, error) { return r.holds(name), nil }

func (r renderedFiles) names() []string { return slices.Collect(maps.Keys(r)) }

// projectFiles are root's files: those Git tracks, or the worktree's outside a Git checkout.
func projectFiles(root string) (files, error) {
	tracked, err := trackedFiles(root)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, name := range tracked {
		names[name] = true
	}
	if tracked == nil {
		err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				relative, _ := filepath.Rel(root, file)
				names[filepath.ToSlash(relative)] = true
			}
			return err
		})
	}
	return checkout{root, names}, err
}

// detection is what a project's files say of its parts: its own part's toolchain, none where its
// root holds none that no component claims, the options marking it and the platforms it builds
// for, and each component's toolchain, directory, and the options marking it and the platforms
// it builds for there.
type detection struct {
	toolchain  string
	options    []*Option
	platforms  []string
	components map[string]detected
}

type detected struct {
	toolchain, path string
	options         []*Option
	platforms       []string
}

// marked are the files at dir that marks mark.
func marked(project files, dir string, marks []Mark) ([]string, error) {
	var found []string
	for _, mark := range marks {
		name := path.Join(dir, mark.File)
		reader, err := mark.sign()
		if err != nil {
			return nil, err
		}
		marking, err := reader.marks(project, name)
		if err != nil {
			return nil, err
		}
		if marking && !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	return found, nil
}

// detect reads which toolchain each of the marker's parts is. Each component's comes first: the
// one toolchain a component runs marked at its path, a directory or one of its marker files. The
// project's own is then the one toolchain with template layers marked at the root by a file no
// component names, with the options marking it and the platforms its targets build for.
// A project whose files hold its image descriptor carries the registry's images option, with
// or without a part of its own.
func (r *Registry) detect(project files, marker *Marker) (detection, error) {
	out := detection{platforms: []string{}, components: map[string]detected{}}
	claimed := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(marker.Components)) {
		where := marker.Components[name].Path
		// The path names a marker file where the project holds one there, which opens nothing.
		dir, file := where, project.holds(where)
		if file {
			dir = path.Dir(where)
		}
		var toolchains, found []string
		for _, toolchain := range slices.Sorted(maps.Keys(r.Toolchains)) {
			if !r.Toolchains[toolchain].runsAsComponent() {
				continue
			}
			files, err := marked(project, dir, r.Toolchains[toolchain].Markers)
			if err != nil {
				return out, err
			}
			if file {
				files = slices.DeleteFunc(files, func(marking string) bool { return marking != where })
			}
			if len(files) > 0 {
				toolchains, found = append(toolchains, toolchain), append(found, files...)
			}
		}
		if len(toolchains) != 1 {
			return out, fmt.Errorf("component %s needs one toolchain a component runs marked at %s, and finds %d (%s): name one marker file in its path",
				name, where, len(toolchains), strings.Join(found, ", "))
		}
		toolchain := r.Toolchains[toolchains[0]]
		options, err := toolchain.marking(project, dir)
		if err != nil {
			return out, err
		}
		platforms, err := toolchain.platforms(project, dir)
		if err != nil {
			return out, err
		}
		out.components[name] = detected{toolchains[0], dir, options, platforms}
		for _, marking := range found {
			claimed[marking] = true
		}
	}
	var own, found []string
	for _, toolchain := range slices.Sorted(maps.Keys(r.Toolchains)) {
		if len(r.Toolchains[toolchain].Layers) == 0 {
			continue
		}
		files, err := marked(project, ".", r.Toolchains[toolchain].Markers)
		if err != nil {
			return out, err
		}
		if files = slices.DeleteFunc(files, func(marking string) bool { return claimed[marking] }); len(files) > 0 {
			own, found = append(own, toolchain), append(found, files...)
		}
	}
	if len(own) > 1 {
		return out, fmt.Errorf("the root holds %s, marking %s, which no component names: name all but one in a component's path",
			strings.Join(found, " and "), strings.Join(own, " and "))
	}
	if len(own) == 1 {
		out.toolchain = own[0]
		toolchain := r.Toolchains[out.toolchain]
		var err error
		if out.options, err = toolchain.marking(project, "."); err != nil {
			return out, err
		}
		if out.platforms, err = toolchain.platforms(project, "."); err != nil {
			return out, err
		}
	}
	if r.Project.CI != nil && project.holds(ciDescriptor) {
		out.options = append(out.options, r.Project.CI)
	}
	// A project whose files hold its image descriptor declares images, whatever its parts are.
	// Presence declares images; content markers can also read the descriptor through an alias.
	if r.Project.Images != nil && project.holds(imageDescriptor) {
		out.options = append(out.options, r.Project.Images)
	}
	return out, nil
}

// marking are the toolchain's options their markers mark at dir.
func (t *Toolchain) marking(project files, dir string) ([]*Option, error) {
	var options []*Option
	for _, option := range t.options() {
		files, err := marked(project, dir, option.Markers)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			options = append(options, option)
		}
	}
	return options, nil
}

// platformsField matches a pubspec's platforms field and the lines indented beneath it, whose keys
// name its platforms.
var (
	platformsField = regexp.MustCompile(`(?m)^platforms:[ \t]*\r?\n((?:[ \t]+[^\n]*(?:\n|$))*)`)
	platformKey    = regexp.MustCompile(`(?m)^[ \t]+([a-z]+)[ \t]*:`)
)

// platforms are the targets the toolchain's part at dir builds for, in its targets' order: those
// whose tree there holds a file, where its targets have trees, else those its platforms file's
// platforms field names, every one where it names none.
func (t *Toolchain) platforms(project files, dir string) ([]string, error) {
	selected := []string{}
	if len(t.Targets) == 0 {
		return selected, nil
	}
	var listed []string
	if !t.Trees {
		data, _, err := project.read(path.Join(dir, t.PlatformsFile))
		if err != nil {
			return nil, err
		}
		if field := platformsField.FindSubmatch(data); field != nil {
			for _, key := range platformKey.FindAllSubmatch(field[1], -1) {
				listed = append(listed, string(key[1]))
			}
		}
	}
	names := project.names()
	for _, platform := range t.targets() {
		tree := slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, path.Join(dir, platform)+"/") })
		if t.Trees && tree || !t.Trees && (listed == nil || slices.Contains(listed, platform)) {
			selected = append(selected, platform)
		}
	}
	return selected, nil
}

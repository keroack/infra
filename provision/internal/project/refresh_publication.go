package project

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type publicationTree struct {
	root           string
	directories    map[string]fs.FileInfo
	gitEnvironment []string
}

type filePublication struct {
	managedOutput
	before   fs.FileInfo
	original []byte
}

func newPublicationTree(root string) (*publicationTree, error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("repository root must be a physical directory")
	}
	return &publicationTree{root: root, directories: map[string]fs.FileInfo{".": info}}, nil
}

// Inspect every existing segment, including case aliases, before making directories.
func (tree *publicationTree) inspect(name string) (fs.FileInfo, error) {
	if err := renderingPath(name); err != nil {
		return nil, err
	}
	cursor := "."
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parent := filepath.Join(tree.root, filepath.FromSlash(cursor))
		entries, err := os.ReadDir(parent)
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), part) && entry.Name() != part {
				return nil, fmt.Errorf("%s has a case-folded conflict with %s", name, entry.Name())
			}
		}
		cursor = filepath.ToSlash(filepath.Join(cursor, part))
		info, err := os.Lstat(filepath.Join(tree.root, filepath.FromSlash(cursor)))
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if i == len(parts)-1 {
			return info, nil
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s parent %s must be a physical directory", name, cursor)
		}
		if previous := tree.directories[cursor]; previous != nil && !os.SameFile(previous, info) {
			return nil, fmt.Errorf("%s parent changed during refresh", name)
		}
		tree.directories[cursor] = info
	}
	return nil, nil
}

func (tree *publicationTree) prepareParents(name string, create bool) error {
	check := func(relative string) error {
		info, err := os.Lstat(filepath.Join(tree.root, filepath.FromSlash(relative)))
		if err != nil || !info.IsDir() || !os.SameFile(tree.directories[relative], info) {
			return fmt.Errorf("%s publication parent %s changed", name, relative)
		}
		return nil
	}
	if err := check("."); err != nil {
		return err
	}
	cursor := "."
	for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(name)), "/") {
		if part == "." {
			continue
		}
		cursor = filepath.ToSlash(filepath.Join(cursor, part))
		path := filepath.Join(tree.root, filepath.FromSlash(cursor))
		if tree.directories[cursor] == nil {
			if !create {
				if _, err := os.Lstat(path); os.IsNotExist(err) {
					return nil
				}
				return fmt.Errorf("%s publication parent %s changed", name, cursor)
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				return fmt.Errorf("publication parent %s changed or cannot be created: %w", cursor, err)
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			tree.directories[cursor] = info
		}
		if err := check(cursor); err != nil {
			return err
		}
	}
	return nil
}

func (tree *publicationTree) file(output managedOutput) (filePublication, error) {
	info, err := tree.inspect(output.path)
	if err != nil {
		return filePublication{}, err
	}
	item := filePublication{managedOutput: output, before: info}
	if info != nil {
		if !info.Mode().IsRegular() {
			return item, fmt.Errorf("%s must be a physical regular file", output.path)
		}
		item.original, err = os.ReadFile(filepath.Join(tree.root, output.path))
	}
	return item, err
}

func (tree *publicationTree) revalidate(item filePublication) error {
	if err := tree.prepareParents(item.path, true); err != nil {
		return err
	}
	current, err := tree.file(item.managedOutput)
	if err != nil {
		return err
	}
	if item.before == nil && current.before != nil || item.before != nil && (current.before == nil || !os.SameFile(item.before, current.before) || item.before.Mode() != current.before.Mode() || !bytes.Equal(item.original, current.original)) {
		return fmt.Errorf("%s changed during refresh publication", item.path)
	}
	return nil
}

func (tree *publicationTree) publish(item filePublication) (err error) {
	if err = tree.revalidate(item); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Join(tree.root, filepath.Dir(item.path)), ".keroack-refresh-*")
	if err != nil {
		return err
	}
	owned, err := temporary.Stat()
	if err != nil {
		temporary.Close()
		return err
	}
	defer func() {
		temporary.Close()
		if info, statErr := os.Lstat(temporary.Name()); statErr == nil && os.SameFile(info, owned) {
			if cleanupErr := os.Remove(temporary.Name()); err == nil {
				err = cleanupErr
			}
		}
	}()
	mode := fs.FileMode(0o644)
	if item.before != nil {
		mode = item.before.Mode().Perm()
	}
	mode |= item.mode.Perm() & 0o111
	if _, err = temporary.Write(item.sourceFile.data); err != nil {
		return err
	}
	if err = temporary.Chmod(mode); err != nil {
		return err
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	info, err := os.Lstat(temporary.Name())
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, owned) {
		return fmt.Errorf("%s temporary publication file changed", item.path)
	}
	data, err := os.ReadFile(temporary.Name())
	if err != nil {
		return err
	}
	if !bytes.Equal(data, item.sourceFile.data) {
		return fmt.Errorf("%s temporary publication bytes changed", item.path)
	}
	if err = tree.revalidate(item); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), filepath.Join(tree.root, filepath.FromSlash(item.path)))
}

// Refresh validates the complete candidate before serial publication, and names the component
// stubs it leaves to their components. It is not a repository transaction: failures after
// publication starts report partial progress.
func Refresh(root, infra string) (messages, kept []string, err error) {
	physical, physicalErr := physicalRoot(root)
	if physicalErr == nil && !sameDirectory(physical, infra) && initializationState(physical) {
		return nil, nil, fmt.Errorf("%s holds a marker alone, which names no starter: start it with project create --root %s --starter STARTER", root, root)
	}
	inputs, err := resolveRefresh(root, infra)
	if err != nil {
		return nil, nil, err
	}
	if problems := inputs.registrationProblems(); len(problems) > 0 {
		return nil, nil, fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	tree, err := newPublicationTree(inputs.root)
	if err != nil {
		return nil, nil, err
	}
	tree.gitEnvironment = inputs.git
	var files []filePublication
	for _, output := range inputs.catalog {
		item, err := tree.file(output)
		if err != nil {
			return nil, nil, err
		}
		if output.path == ".envrc" && !bytes.Equal(output.suffix, envrcSuffix(item.original)) {
			return nil, nil, fmt.Errorf(".envrc project suffix changed during rendering")
		}
		if item.before == nil || !bytes.Equal(item.original, output.data) {
			files = append(files, item)
		}
	}
	links, err := inputs.preflightLinks(tree)
	if err != nil {
		return nil, nil, err
	}
	messages, err = inputs.publish(tree, files, links)
	return append(messages, inputs.unversionedProblems()...), inputs.kept, err
}

func (inputs *refreshInputs) publish(tree *publicationTree, files []filePublication, links []linkPublication) (messages []string, err error) {
	started := false
	defer func() {
		if err != nil && started {
			err = fmt.Errorf("refresh publication failed; partial changes may remain: %w", err)
		}
	}()
	for _, item := range files {
		started = true
		if err = tree.publish(item); err != nil {
			return messages, err
		}
		if item.path == ".envrc" && item.before != nil && envrcSuffix(item.original) == nil {
			messages = append(messages, "note: .envrc opened with no stub block; it is replaced whole")
		}
		messages = append(messages, "refreshed "+item.path)
	}
	for _, link := range links {
		started = true
		if err = link.apply(tree); err != nil {
			return messages, err
		}
		if link.repair {
			continue
		}
		action := "refreshed "
		if link.remove {
			action = "removed "
		}
		messages = append(messages, action+link.path)
	}
	return messages, nil
}

func (tree *publicationTree) git(input string, args ...string) ([]byte, error) {
	return linkGitWith(tree.root, input, tree.gitEnvironment, args...)
}
func (tree *publicationTree) index() (map[string][]linkIndexEntry, error) {
	return readLinkIndexWith(tree.root, tree.gitEnvironment)
}

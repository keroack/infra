package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// An unborn repository is eligible only while it contains bootstrap inputs.
// Application outputs, even uncommitted ones, prevent a second initialization.
func initializationState(root string) bool {
	top, err := sourceGit(root, "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	physical, err := filepath.EvalSymlinks(strings.TrimSpace(string(top)))
	if err != nil || physical != root {
		return false
	}
	if _, err := sourceGit(root, "rev-parse", "--verify", "HEAD"); err == nil {
		return false
	}
	marker := false
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		name := filepath.ToSlash(relative)
		switch name {
		case ".":
			return nil
		case ".git":
			if entry.IsDir() {
				return filepath.SkipDir
			}
			if entry.Type().IsRegular() {
				return nil
			}
		case infraPath:
			if entry.IsDir() {
				return filepath.SkipDir
			}
		case ".keroack", "third_party", "third_party/keroack":
			if entry.IsDir() {
				return nil
			}
		case ".keroack/project.toml":
			if entry.Type().IsRegular() {
				marker = true
				return nil
			}
		case ".gitmodules":
			if entry.Type().IsRegular() {
				return nil
			}
		}
		return fmt.Errorf("non-bootstrap path %s", name)
	})
	return err == nil && marker
}

func creationDestination(root string) (string, *publicationTree, error) {
	if root == "" || strings.ContainsAny(root, "\\\r\n") || strings.Contains(root, "//") {
		return "", nil, fmt.Errorf("destination contains an unsafe path spelling")
	}
	if len(root) >= 2 && root[1] == ':' && (len(root) < 3 || root[2] != '/') {
		return "", nil, fmt.Errorf("destination must not use a drive-relative path")
	}
	// Reject traversal before filepath.Abs cleans it away.
	for _, part := range strings.Split(filepath.ToSlash(root), "/") {
		if part == ".." || part == "." {
			return "", nil, fmt.Errorf("unsafe destination path")
		}
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", nil, err
	}
	ancestor := absolute
	for {
		info, err := os.Lstat(ancestor)
		if err == nil {
			if !info.IsDir() {
				return "", nil, fmt.Errorf("destination ancestor must be a physical directory")
			}
			break
		}
		if !os.IsNotExist(err) {
			return "", nil, err
		}
		ancestor = filepath.Dir(ancestor)
	}
	physical, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", nil, err
	}
	if physical != ancestor {
		return "", nil, fmt.Errorf("destination ancestors must be physical directories")
	}
	tree, err := newPublicationTree(ancestor)
	if err != nil {
		return "", nil, err
	}
	relative, _ := filepath.Rel(ancestor, absolute)
	if relative != "." {
		if _, err := tree.inspect(filepath.ToSlash(relative)); err != nil {
			return "", nil, err
		}
	}
	return absolute, tree, nil
}

func emptyCreationDestination(root string, markerAllowed bool) error {
	top, err := sourceGit(root, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("existing destination must be an empty initialized repository")
	}
	physical, err := filepath.EvalSymlinks(strings.TrimSpace(string(top)))
	if err != nil || physical != root {
		return fmt.Errorf("destination must be the repository root")
	}
	if _, err := sourceGit(root, "rev-parse", "--verify", "HEAD"); err == nil {
		return fmt.Errorf("destination must be an unborn repository")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".git" {
			continue
		}
		if markerAllowed && initializationState(root) {
			break
		}
		return fmt.Errorf("destination must be empty; found %s", entry.Name())
	}
	environment, err := gitEnvironment()
	if err != nil {
		return err
	}
	index, err := readLinkIndexWith(root, environment)
	if err != nil {
		return err
	}
	for name, entries := range index {
		if !markerAllowed || name != ".keroack/project.toml" && name != ".gitmodules" && name != infraPath {
			return fmt.Errorf("incompatible destination index path %s", name)
		}
		mode := "100644"
		if name == infraPath {
			mode = "160000"
		}
		if len(entries) != 1 || entries[0].stage != "0" || entries[0].mode != mode || entries[0].flag != "H" {
			return fmt.Errorf("incompatible destination index entry %s", name)
		}
	}
	return nil
}

func validateCandidate(ctx context.Context, root string, catalog []managedOutput, links []managedLink) error {
	for _, output := range catalog {
		path := filepath.Join(root, filepath.FromSlash(output.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, output.data, output.mode.Perm()); err != nil {
			return err
		}
	}
	if _, err := sourceGitContext(ctx, root, "init", "-q", "-b", "main"); err != nil {
		return err
	}
	var paths []string
	for _, file := range catalog {
		if file.path != ".vscode/settings.json" {
			paths = append(paths, file.path)
		}
	}
	for _, link := range links {
		paths = append(paths, link.path)
	}
	paths = append(paths, ".gitmodules", infraPath)
	environment, err := gitEnvironment()
	if err != nil {
		return err
	}
	ignored, err := linkGitWith(root, strings.Join(paths, "\x00")+"\x00", environment, "check-ignore", "--no-index", "-z", "--stdin")
	if err == nil {
		return fmt.Errorf("template target '%s' is ignored", strings.TrimSuffix(string(ignored), "\x00"))
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return err
	}
	for _, name := range []string{".gitignore", "pyproject.toml", "uv.lock"} {
		if _, err := PhysicalFile(root, name); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, "uv", "lock", "--directory", root, "--check")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("template uv.lock is inconsistent with pyproject.toml: %w: %s", err, output)
	}
	return nil
}

// initializeProject starts a project at root from the starter create names, building for
// platforms, with markerData its marker, or the one root holds beside its registration and pin.
func initializeProject(root, infra string, markerData []byte, selected *commitSource, starter string, platforms []string) (messages []string, err error) {
	markerInput := markerData == nil
	var markerBefore filePublication
	ctx, stop := initializationContext()
	defer stop()
	defer func() {
		if cause := context.Cause(ctx); cause != nil {
			err = errors.Join(err, cause)
		}
	}()
	infra, err = physicalRoot(infra)
	if err != nil {
		return nil, err
	}
	root, ancestry, err := creationDestination(root)
	if err != nil {
		return nil, err
	}
	if root == infra || strings.HasPrefix(root, infra+string(filepath.Separator)) || strings.HasPrefix(infra, root+string(filepath.Separator)) {
		return nil, fmt.Errorf("destination must not overlap the infra source tree")
	}
	exists := ancestry.root == root
	environment, err := gitEnvironment()
	if err != nil {
		return nil, err
	}
	var initialGitState []byte
	// ownedIndex names every index entry initialization itself admits or stages, with
	// the exact staged entry when its blob is known; any other entry is foreign and
	// survives a refusal instead of being staged over.
	ownedIndex := map[string]linkIndexEntry{}
	if exists {
		if err := emptyCreationDestination(root, markerInput); err != nil {
			return nil, err
		}
		admitted, err := readLinkIndexWith(root, environment)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{".keroack/project.toml", ".gitmodules", infraPath} {
			if entries := admitted[name]; len(entries) > 0 {
				ownedIndex[name] = entries[0]
			}
		}
		initialGitState, err = bootstrapGitState(root)
		if err != nil {
			return nil, err
		}
	}
	if selected == nil {
		selected, err = captureSource(infra, "HEAD")
		if err != nil {
			return nil, err
		}
	}
	if exists {
		if _, err := os.Lstat(filepath.Join(root, infraPath)); err == nil {
			pinned, _, err := refreshSource(root, infra, environment)
			if err != nil {
				return nil, err
			}
			selected = pinned.(*commitSource)
		}
	}
	registry, err := renderingRegistry(selected)
	if err != nil {
		return nil, err
	}
	if exists {
		if _, statErr := os.Lstat(filepath.Join(root, ".gitmodules")); statErr == nil {
			inputs := &refreshInputs{root: root}
			if problems := inputs.registrationProblems(); len(problems) > 0 {
				return nil, fmt.Errorf("%s", strings.Join(problems, "; "))
			}
		}
	}
	if markerData == nil {
		markerBefore, err = ancestry.file(managedOutput{path: ".keroack/project.toml"})
		if err != nil {
			return nil, err
		}
		if markerBefore.before == nil {
			return nil, fmt.Errorf("project marker is missing")
		}
		markerData = markerBefore.original
	}
	candidate, err := os.MkdirTemp("", "keroack-initialization-*")
	if err != nil {
		return nil, err
	}
	owned, err := os.Lstat(candidate)
	if err != nil {
		return nil, err
	}
	defer func() {
		if info, statErr := os.Lstat(candidate); statErr == nil && os.SameFile(info, owned) {
			if cleanupErr := os.RemoveAll(candidate); err == nil {
				err = cleanupErr
			}
		}
	}()
	if err := os.Mkdir(filepath.Join(candidate, ".keroack"), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(candidate, ".keroack/project.toml"), markerData, 0o644); err != nil {
		return nil, err
	}
	start, ok := registry.Starters[starter]
	if !ok {
		return nil, fmt.Errorf("unsupported starter: %s", starter)
	}
	marker, err := registry.readMarker(candidate, renderedFiles{}, start.Toolchain)
	if err != nil {
		return nil, err
	}
	if err := validateIdentity(marker); err != nil {
		return nil, err
	}
	catalog, err := resolvedCatalog(candidate, selected, registry, marker, false, &creation{start, platforms})
	if err != nil {
		return nil, err
	}
	links, obsolete, err := refreshLinks(selected, registry, marker, false)
	if err != nil {
		return nil, err
	}
	if err := validateCatalogPaths(catalog, links); err != nil {
		return nil, err
	}
	reserved := []string{".gitmodules", infraPath, ".vscode/settings.json"}
	for _, link := range links {
		reserved = append(reserved, link.path)
	}
	for _, file := range catalog {
		for _, name := range reserved {
			a, b := strings.ToLower(file.path), strings.ToLower(name)
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				return nil, fmt.Errorf("template target '%s' collides with managed path '%s'", file.path, name)
			}
		}
	}
	// The input marker, unlike a starter template, is authoritative.
	catalog = slices.DeleteFunc(catalog, func(file managedOutput) bool { return file.path == ".keroack/project.toml" })
	catalog = append(catalog, managedOutput{path: ".keroack/project.toml", sourceFile: sourceFile{markerData, 0o644}})
	for _, file := range catalog {
		if file.path == ".vscode/settings_recommended.json" {
			catalog = append(catalog, managedOutput{path: ".vscode/settings.json", sourceFile: file.sourceFile})
			break
		}
	}
	if err := preflightSymlinksWith(ancestry.root, environment); err != nil {
		return nil, err
	}
	if exists {
		var paths []string
		for _, file := range catalog {
			if file.path != ".vscode/settings.json" {
				paths = append(paths, file.path)
			}
		}
		for _, link := range links {
			paths = append(paths, link.path)
		}
		paths = append(paths, ".gitmodules", infraPath)
		ignored, ignoreErr := linkGitWith(root, strings.Join(paths, "\x00")+"\x00", environment, "check-ignore", "--no-index", "-z", "--stdin")
		if ignoreErr == nil {
			return nil, fmt.Errorf("destination output is ignored: %q", ignored)
		}
		var exit *exec.ExitError
		if !errors.As(ignoreErr, &exit) || exit.ExitCode() != 1 {
			return nil, ignoreErr
		}
	}
	if err := validateCandidate(ctx, candidate, catalog, links); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if markerInput {
		if err := ancestry.revalidate(markerBefore); err != nil {
			return nil, err
		}
	}
	if err := ancestry.prepareParents("placeholder", false); err != nil {
		return nil, err
	}
	if !exists {
		relative, _ := filepath.Rel(ancestry.root, root)
		// Preparing a synthetic child creates and records each formerly absent directory.
		if err := ancestry.prepareParents(filepath.ToSlash(relative)+"/placeholder", true); err != nil {
			return nil, err
		}
	} else {
		state, err := bootstrapGitState(root)
		if err != nil || !bytes.Equal(initialGitState, state) {
			return nil, fmt.Errorf("destination Git state changed during initialization")
		}
		if err := emptyCreationDestination(root, markerInput); err != nil {
			return nil, err
		}
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("initialization publication failed; partial changes may remain: %w", err)
		}
	}()
	tree, err := newPublicationTree(root)
	if err != nil {
		return nil, err
	}
	tree.gitEnvironment = environment
	inputs := &refreshInputs{root: root, infra: infra, catalog: catalog, links: links, obsolete: obsolete}
	files := []filePublication{}
	for _, file := range catalog {
		item, err := tree.file(file)
		if err != nil {
			return nil, err
		}
		if item.before != nil && file.path != ".keroack/project.toml" {
			return nil, fmt.Errorf("initialization target %s is occupied", file.path)
		}
		if markerInput && file.path == ".keroack/project.toml" {
			markerBefore.managedOutput = file
			item = markerBefore
		}
		files = append(files, item)
	}
	registration, err := tree.file(managedOutput{path: ".gitmodules"})
	if err != nil {
		return nil, err
	}
	if _, err := tree.inspect(infraPath); err != nil {
		return nil, err
	}
	if !exists {
		if _, err := sourceGitContext(ctx, root, "init", "-q", "-b", "main"); err != nil {
			return nil, err
		}
	}
	if _, err := sourceGitContext(ctx, root, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		return nil, err
	}
	pending, err := inputs.preflightLinks(tree)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(root, infraPath)); os.IsNotExist(err) {
		if err := registerInfra(ctx, tree, registration, selected); err != nil {
			return nil, err
		}
		// The registration's own bytes identify the entry staging may keep: the
		// canonical fields registrationProblems checks, hashed once, never readopted
		// from whatever a later race leaves staged.
		registered, readErr := os.ReadFile(filepath.Join(root, ".gitmodules"))
		if readErr != nil {
			return nil, readErr
		}
		blob, hashErr := tree.git(string(registered), "hash-object", "--stdin")
		if hashErr != nil {
			return nil, hashErr
		}
		ownedIndex[".gitmodules"] = linkIndexEntry{flag: "H", mode: "100644", blob: strings.TrimSpace(string(blob)), stage: "0"}
		ownedIndex[infraPath] = linkIndexEntry{flag: "H", mode: "160000", blob: selected.commit, stage: "0"}
	}
	// The Infra registration is the widest window a destination race has: revalidate the
	// index ownership before publication writes anything over it.
	if err := ownedIndexState(root, environment, ownedIndex); err != nil {
		return nil, err
	}
	if problems := inputs.registrationProblems(); len(problems) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	messages, err = inputs.publish(tree, files, pending)
	if err != nil {
		return messages, err
	}
	var stage, executable, regular []string
	for _, file := range catalog {
		if file.path == ".vscode/settings.json" {
			continue
		}
		path, err := PhysicalFile(root, file.path)
		if err != nil {
			return messages, err
		}
		current, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(current, file.data) {
			return messages, fmt.Errorf("%s changed before staging", file.path)
		}
		stage = append(stage, file.path)
		if file.mode&0o111 != 0 {
			executable = append(executable, file.path)
		} else {
			regular = append(regular, file.path)
		}
	}
	for _, link := range pending {
		if !link.remove {
			blob, err := tree.git(link.target, "hash-object", "--stdin")
			if err != nil {
				return messages, err
			}
			ownedIndex[link.path] = linkIndexEntry{flag: "H", mode: "120000", blob: strings.TrimSpace(string(blob)), stage: "0"}
		}
	}
	// Staging replaces index content unconditionally, so the ownership that admission
	// and publication established must still hold at this effect's boundary.
	if err := ownedIndexState(root, environment, ownedIndex); err != nil {
		return messages, err
	}
	if _, err := sourceGitContext(ctx, root, append([]string{"add", "--"}, stage...)...); err != nil {
		return messages, err
	}
	for _, group := range []struct {
		flag  string
		paths []string
	}{{"--chmod=+x", executable}, {"--chmod=-x", regular}} {
		if len(group.paths) == 0 {
			continue
		}
		if _, err := sourceGitContext(ctx, root, append([]string{"update-index", group.flag, "--"}, group.paths...)...); err != nil {
			return messages, err
		}
	}

	return messages, nil
}

// ownedIndexState fails when the destination index holds an entry initialization did
// not admit or stage itself: staged outputs, a raced marker or unrelated foreign entries
// refuse the run, and their content survives for the caller to inspect. Each expected
// entry carries the exact blob admitted or determined from the engine's canonical input.
func ownedIndexState(root string, environment []string, expected map[string]linkIndexEntry) error {
	index, err := readLinkIndexWith(root, environment)
	if err != nil {
		return err
	}
	for name, entries := range index {
		want, ok := expected[name]
		if !ok {
			return fmt.Errorf("destination index path %s is foreign to initialization", name)
		}
		owned := len(entries) == 1 && entries[0].flag == want.flag && entries[0].mode == want.mode && entries[0].stage == want.stage
		if want.blob != "" {
			owned = owned && entries[0].blob == want.blob
		}
		if !owned {
			return fmt.Errorf("destination index entry %s changed during initialization", name)
		}
	}
	for name := range expected {
		if _, ok := index[name]; !ok {
			return fmt.Errorf("destination index entry %s missing during initialization", name)
		}
	}
	return nil
}

func registerInfra(ctx context.Context, tree *publicationTree, registration filePublication, selected *commitSource) error {
	root := tree.root
	if err := tree.revalidate(registration); err != nil {
		return err
	}
	if _, err := sourceGitContext(ctx, root, "-c", "protocol.file.allow=always", "clone", "-q", "--no-local", "--depth", "1", "--no-checkout", "--", selected.root, infraPath); err != nil {
		return err
	}
	checkout := filepath.Join(root, infraPath)
	for _, args := range [][]string{
		{"-c", "protocol.file.allow=always", "fetch", "-q", "--no-tags", "--depth", "1", "--", selected.root, selected.commit},
		{"checkout", "-q", "--detach", selected.commit},
		{"remote", "set-url", "origin", infraURL},
	} {
		if _, err := sourceGitContext(ctx, checkout, args...); err != nil {
			return err
		}
	}
	if err := tree.revalidate(registration); err != nil {
		return err
	}
	if _, err := sourceGitContext(ctx, root, "-c", "protocol.file.allow=always", "submodule", "add", "--force", "--name", "keroack/infra", "--", infraURL, infraPath); err != nil {
		return err
	}
	_, err := sourceGitContext(ctx, root, "submodule", "absorbgitdirs", "--", infraPath)
	return err
}

func bootstrapGitState(root string) ([]byte, error) {
	branch, err := sourceGit(root, "symbolic-ref", "HEAD")
	if err != nil {
		return nil, err
	}
	index, err := sourceGit(root, "ls-files", "--stage", "-v", "-z")
	return append(append(branch, 0), index...), err
}

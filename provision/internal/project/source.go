package project

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const infraPath = "third_party/keroack/infra"
const infraURL = "https://github.com/keroack/infra.git"

type sourceFile struct {
	data []byte
	mode fs.FileMode
}

// A source supplies every rendering input, including modes, from one selected view, and the full
// commit it was captured at, which a worktree has not.
type source interface {
	read(string) (sourceFile, error)
	files(string) ([]string, error)
	revision() string
}

type worktreeSource struct{ root string }

func (worktreeSource) revision() string { return "" }

func (s worktreeSource) read(name string) (sourceFile, error) {
	if err := renderingPath(name); err != nil {
		return sourceFile{}, err
	}
	path, err := PhysicalFile(s.root, name)
	if err != nil {
		return sourceFile{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return sourceFile{}, err
	}
	data, err := os.ReadFile(path)
	return sourceFile{data, info.Mode()}, err
}

func (s worktreeSource) files(directory string) ([]string, error) {
	var names []string
	err := fs.WalkDir(os.DirFS(s.root), directory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("source %s must be a regular file", name)
		}
		names = append(names, name)
		return nil
	})
	return names, err
}

type treeEntry struct {
	blob string
	mode fs.FileMode
}
type commitSource struct {
	root, commit string
	entries      map[string]treeEntry
}

// captureSource resolves a revision once. Subsequent reads never consult the index or tree
// on disk; creation can use the same captured view as consumer drift checks.
func captureSource(root, revision string) (*commitSource, error) {
	commit, err := sourceGit(root, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil {
		return nil, err
	}
	inventory, err := sourceGit(root, "ls-tree", "-r", "-z", "--full-tree", strings.TrimSpace(string(commit)))
	if err != nil {
		return nil, err
	}
	out := &commitSource{root: root, commit: strings.TrimSpace(string(commit)), entries: map[string]treeEntry{}}
	for _, record := range strings.Split(string(inventory), "\x00") {
		if record == "" {
			continue
		}
		metadata, name, _ := strings.Cut(record, "\t")
		fields := strings.Fields(metadata)
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid committed source entry: %q", record)
		}
		mode := fs.FileMode(0)
		switch fields[0] {
		case "100644":
			mode = 0o644
		case "100755":
			mode = 0o755
		}
		out.entries[name] = treeEntry{fields[2], mode}
	}
	return out, nil
}

func (s *commitSource) revision() string { return s.commit }

func (s *commitSource) read(name string) (sourceFile, error) {
	if err := renderingPath(name); err != nil {
		return sourceFile{}, err
	}
	entry, ok := s.entries[name]
	if !ok {
		return sourceFile{}, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	if entry.mode == 0 {
		return sourceFile{}, fmt.Errorf("committed source %s must be a regular file", name)
	}
	data, err := sourceGit(s.root, "cat-file", "blob", entry.blob)
	return sourceFile{data, entry.mode}, err
}

func (s *commitSource) files(directory string) ([]string, error) {
	var names []string
	for name, entry := range s.entries {
		if strings.HasPrefix(name, directory+"/") {
			if entry.mode == 0 {
				return nil, fmt.Errorf("committed source %s must be a regular file", name)
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("source layer %s is missing: %w", directory, fs.ErrNotExist)
	}
	slices.Sort(names)
	return names, nil
}

// Commands address their explicit root, independent of an invoking hook's Git context.
func sourceGit(root string, args ...string) ([]byte, error) {
	return sourceGitContext(context.Background(), root, args...)
}

func sourceGitContext(ctx context.Context, root string, args ...string) ([]byte, error) {
	environment, err := gitEnvironment()
	if err != nil {
		return nil, err
	}
	return readGitContext(ctx, root, environment, args...)
}

func gitEnvironment() ([]string, error) {
	local, err := exec.Command("git", "rev-parse", "--local-env-vars").Output()
	if err != nil {
		return nil, err
	}
	names := strings.Fields(string(local))
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(names, name)
	}), nil
}

// rootGitEnvironment binds Git to root's own repository and refuses a worktree elsewhere.
// Git supplies the repository-local variables to remove; only an index inside that
// repository's Git directory is inherited, as Git gives its own hooks.
func rootGitEnvironment(root string) ([]string, error) {
	environment, err := gitEnvironment()
	if err != nil {
		return nil, err
	}
	paths, err := readGit(root, environment, "rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	top, gitDirectory, _ := strings.Cut(strings.TrimSuffix(string(paths), "\n"), "\n")
	if !sameDirectory(top, root) {
		return nil, fmt.Errorf("%s must be the top level of its own Git repository: Git's worktree there is %s", root, top)
	}
	if index, inherited := os.LookupEnv("GIT_INDEX_FILE"); inherited {
		if !filepath.IsAbs(index) {
			index = filepath.Join(root, index)
		}
		if index, err := filepath.EvalSymlinks(index); err == nil && sameDirectory(filepath.Dir(index), gitDirectory) {
			environment = append(environment, "GIT_INDEX_FILE="+index)
		}
	}
	return environment, nil
}

func readGit(root string, environment []string, args ...string) ([]byte, error) {
	return readGitContext(context.Background(), root, environment, args...)
}

func readGitContext(ctx context.Context, root string, environment []string, args ...string) ([]byte, error) {
	// No auto maintenance: a detached one outlives the command, repacking objects where its
	// caller reads or removes them.
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--no-optional-locks", "-C", root,
		"-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Env = environment
	var stderr strings.Builder
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading source with git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return data, nil
}

func physicalRoot(root string) (string, error) {
	path, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("repository root must be a physical directory")
	}
	return filepath.EvalSymlinks(path)
}

func isCommitOID(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 40 && err == nil && value == strings.ToLower(value)
}

func cleanStatus(checkout string) error {
	changes, err := sourceGit(checkout, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		return fmt.Errorf("the pinned Infra at %s holds changes its commit does not: run it from its commit", checkout)
	}
	return nil
}

func consumerGitlink(root string, environment []string) (string, bool, error) {
	recorded, err := readGit(root, environment, "ls-files", "--stage", "-z", "--", infraPath)
	if err != nil {
		return "", false, err
	}
	trimmed := strings.TrimSuffix(string(recorded), "\x00")
	if trimmed == "" {
		return "", false, nil
	}
	if fields := strings.Fields(trimmed); !strings.ContainsRune(trimmed, 0) && len(fields) == 4 && fields[0] == "160000" && isCommitOID(fields[1]) && fields[2] == "0" && fields[3] == infraPath {
		return fields[1], true, nil
	}
	return "", true, fmt.Errorf("%s requires a recorded stage-zero gitlink", infraPath)
}

func physicalConsumerDirectories(root string) (string, error) {
	// Do not let Git discover the outer repository through an absent or linked checkout.
	for _, directory := range []string{"third_party", "third_party/keroack", infraPath} {
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(directory))); err != nil || !info.IsDir() {
			return "", fmt.Errorf("%s must be a physical directory", directory)
		}
	}
	return filepath.Join(root, filepath.FromSlash(infraPath)), nil
}

func validateConsumerCheckout(root string, environment []string) (string, string, error) {
	checkout, err := physicalConsumerDirectories(root)
	if err != nil {
		return "", "", err
	}
	pin, present, err := consumerGitlink(root, environment)
	if err != nil {
		return "", "", err
	}
	if !present {
		return "", "", fmt.Errorf("%s requires a recorded stage-zero gitlink", infraPath)
	}
	top, err := sourceGit(checkout, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", err
	}
	if actualRoot, evalErr := filepath.EvalSymlinks(strings.TrimSpace(string(top))); evalErr != nil || actualRoot != checkout {
		return "", "", fmt.Errorf("%s must be its own repository", infraPath)
	}
	storeMsg := fmt.Errorf("%s must use the registered keroack/infra submodule Git directory", infraPath)
	dotGit, err := os.Lstat(filepath.Join(checkout, ".git"))
	actualStore, storeErr := sourceGit(checkout, "rev-parse", "--path-format=absolute", "--git-dir")
	expectedStore, expErr := readGit(root, environment, "rev-parse", "--path-format=absolute", "--git-path", "modules/keroack/infra")
	if err != nil || !dotGit.Mode().IsRegular() || storeErr != nil || expErr != nil {
		return "", "", storeMsg
	}
	expectedPath := strings.TrimSpace(string(expectedStore))
	if !sameDirectory(strings.TrimSpace(string(actualStore)), expectedPath) {
		return "", "", storeMsg
	}
	if _, err := readGit(root, environment, "--git-dir="+expectedPath, "--work-tree="+expectedPath, "cat-file", "-e", pin+"^{commit}"); err != nil {
		return "", "", fmt.Errorf("this checkout's Git directory holds no commit %s for its submodule keroack/infra; run: git submodule update --init --recursive", pin)
	}
	head, err := sourceGit(checkout, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != pin {
		return "", "", fmt.Errorf("%s is not checked out at its recorded gitlink", infraPath)
	}
	return pin, checkout, cleanStatus(checkout)
}

func refreshSource(root, infra string, environment []string) (source, bool, error) {
	if sameDirectory(root, infra) {
		return worktreeSource{infra}, true, nil
	}
	pin, checkout, err := validateConsumerCheckout(root, environment)
	if err != nil {
		return nil, false, err
	}
	selected, err := captureSource(checkout, pin)
	return selected, false, err
}

// ValidateConsumerInfra verifies an existing consumer checkout's canonical Infra submodule
// before act runs, returning the pinned commit and physical checkout path.
func ValidateConsumerInfra(root, infra string) (string, string, error) {
	resolved, err := physicalRoot(root)
	if err != nil {
		return "", "", err
	}
	if infra != "" && sameDirectory(resolved, infra) {
		return "", "", nil
	}
	environment, err := rootGitEnvironment(resolved)
	if err != nil {
		return "", "", err
	}
	_, gitlink, err := consumerGitlink(resolved, environment)
	if err != nil {
		return "", "", err
	}
	_, infraErr := os.Lstat(filepath.Join(resolved, filepath.FromSlash(infraPath)))
	_, markerErr := os.Lstat(filepath.Join(resolved, ".keroack", "project.toml"))
	_, registeredErr := readGit(resolved, environment, "config", "--file", ".gitmodules", "--get", "submodule.keroack/infra.path")
	_, ownRepoErr := os.Lstat(filepath.Join(resolved, "scaffold", "templates", "registry.toml"))
	if !gitlink && os.IsNotExist(infraErr) && registeredErr != nil && (os.IsNotExist(markerErr) || !os.IsNotExist(ownRepoErr)) {
		return "", "", nil
	}
	return validateConsumerCheckout(resolved, environment)
}

func renderingRegistry(selected source) (*Registry, error) {
	file, err := selected.read("scaffold/templates/registry.toml")
	if err != nil {
		return nil, err
	}
	if file.mode.Perm()&0o111 != 0 {
		return nil, fmt.Errorf("registry must have mode 100644")
	}
	return ReadRegistry(bytes.NewReader(file.data))
}

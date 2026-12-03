package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
)

// Where a consumer pins Infra, and the catalog's path inside an Infra tree: at
// a checkout's root for Infra itself, beneath the submodule for a consumer.
const (
	infraSubmodule  = "third_party/keroack/infra"
	infraCatalogRef = "provision/catalog.json"
)

// A catalogInventory is every Infra catalog the collector could reach: its own
// checkout's, each --repo input's (patterns expand anew on each run, since
// lanes and clones come and go), every worktree Git reports for those
// repositories, and each consumer HEAD's gitlink catalog read from the exact
// Infra commit it records, stale submodule working trees included. The
// snapshots keep their raw bytes and both identities, so a later retention pass
// can resolve catalog-scoped roots and overrides against the checkout that
// holds each catalog; holders are those checkouts, whose declared artifacts stay
// beside their catalog's. repositories counts the distinct roots the explicit
// inputs resolved to, so zero means no explicit inventory named anything at all
// — not the same as the collector's own catalog being the only one. complete
// says every catalog the inventory could name it also read: what it could not
// resolve (a missing Git object, unreadable Git state, a locked worktree whose
// directory is gone) keeps the inventory honest rather than guessing, and with
// it nothing can prove a host package unused. Discovery only reads: no fetch,
// initialization, checkout, repair or other change of Git state.
type catalogInventory struct {
	snapshots    []config.CatalogSnapshot
	holders      []string
	repositories int
	complete     bool
}

// collectCatalogInventory discovers the live catalogs. own is this engine's
// catalog, its Infra checkout's, which must read; repos are the --repo inputs,
// each a directory or a glob pattern a run expands anew. A pattern match
// without a catalog is skipped, while a named input without one anywhere in
// its repository fails the run. A repository whose Git state cannot be read
// keeps its materialized catalogs and leaves the inventory incomplete.
func collectCatalogInventory(own string, repos []string) (catalogInventory, error) {
	inventory := catalogInventory{complete: true}
	seen := map[string]bool{}
	add := func(holder, source string, data []byte) {
		key := holder + "\x00" + source
		if seen[key] {
			return
		}
		seen[key] = true
		inventory.snapshots = append(inventory.snapshots,
			config.CatalogSnapshot{Holder: holder, Source: source, Bytes: data})
		if !slices.Contains(inventory.holders, holder) {
			inventory.holders = append(inventory.holders, holder)
		}
	}
	// One enumeration per Git repository — the collector's own checkout's
	// included — remembers whether its worktrees held a catalog.
	scanned := map[string]bool{}
	if own != "" {
		data, err := os.ReadFile(own)
		if err != nil {
			return inventory, err
		}
		root := absolute(filepath.Dir(filepath.Dir(own)))
		add(root, absolute(own), data)
		// The collector's own checkout's worktrees are the direct Infra checkouts
		// this host still runs, named or not; they are no explicit inventory.
		identity, git, err := repositoryIdentity(root)
		if err != nil {
			inventory.complete = false
		} else if git {
			holds, err := scanWorktrees(root, identity, add, &inventory.complete)
			if err != nil {
				return inventory, err
			}
			scanned[identity] = holds
		}
	}
	type input struct {
		path    string
		pattern bool
	}
	var inputs []input
	for _, repo := range repos {
		if !strings.ContainsAny(repo, "*?[") {
			inputs = append(inputs, input{path: repo})
			continue
		}
		matches, err := repositoryMatches(repo)
		if err != nil {
			return inventory, fmt.Errorf("--repo pattern %q: %w", repo, err)
		}
		for _, match := range matches {
			info, err := os.Stat(match)
			if err != nil {
				return inventory, fmt.Errorf("--repo pattern %q: %w", repo, err)
			}
			if info.IsDir() {
				inputs = append(inputs, input{path: match, pattern: true})
			}
		}
	}
	// One scan per input root, aliased spellings sharing it.
	type scan struct {
		named bool
		holds bool
	}
	scans := map[string]*scan{}
	byIdentity := map[string]*scan{}
	for _, entry := range inputs {
		root := absolute(entry.path)
		current := scans[root]
		if current == nil {
			current = &scan{}
			scans[root] = current
		}
		current.named = current.named || !entry.pattern
		if catalog := pinnedCatalog(entry.path); catalog != "" {
			data, err := os.ReadFile(catalog)
			if err != nil {
				return inventory, err
			}
			add(root, absolute(catalog), data)
			current.holds = true
		}
		identity, git, err := repositoryIdentity(entry.path)
		if err != nil {
			identity, git = root, false // Git state that cannot be read at all
			inventory.complete = false
		} else if !git {
			identity = root
		}
		if prior := byIdentity[identity]; prior == nil {
			if !scanned[identity] && git {
				holds, err := scanWorktrees(entry.path, identity, add, &inventory.complete)
				if err != nil {
					return inventory, err
				}
				scanned[identity], current.holds = true, current.holds || holds
			} else {
				current.holds = current.holds || scanned[identity]
			}
			byIdentity[identity] = current
		} else if prior != current {
			current.holds = current.holds || prior.holds
		}
		if current.named && !current.holds {
			return inventory, Error{Msg: "no pinned catalog in " + entry.path}
		}
	}
	inventory.repositories = len(byIdentity)
	return inventory, nil
}

// repositoryMatches uses filepath's pattern syntax but propagates filesystem
// errors: Glob suppresses unreadable branches, which cannot certify liveness.
func repositoryMatches(pattern string) ([]string, error) {
	if _, err := filepath.Match(pattern, ""); err != nil {
		return nil, err
	}
	if !strings.ContainsAny(pattern, "*?[") {
		if _, err := os.Lstat(pattern); err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
		return []string{pattern}, nil
	}
	directory, name := filepath.Split(filepath.Clean(pattern))
	parents, err := repositoryMatches(filepath.Clean(directory))
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, parent := range parents {
		info, err := os.Stat(parent)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(parent)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if matched, _ := filepath.Match(name, entry.Name()); matched {
				matches = append(matches, filepath.Join(parent, entry.Name()))
			}
		}
	}
	return matches, nil
}

// scanWorktrees reads every worktree Git reports for the repository at input:
// each one's materialized catalog, and each consumer HEAD's gitlink catalog
// from the exact Infra commit it records. common is the repository's common Git
// directory, where a missing submodule working tree still keeps its pinned
// objects. What a worktree cannot resolve marks the inventory incomplete rather
// than guessed at; bytes a worktree does hold must read, or the collector stops.
func scanWorktrees(input, common string, add func(holder, source string, data []byte), complete *bool) (bool, error) {
	output, err := runGit(input, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		*complete = false // the repository's worktrees cannot be listed
		return false, nil
	}
	holds := false
	main := filepath.Dir(common) // a relative worktree path is relative to the main one
	for _, worktree := range parseWorktrees(output) {
		path := worktree.path
		if !filepath.IsAbs(path) {
			path = filepath.Join(main, path)
		}
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			// Git never prunes a locked worktree: its contents are somebody's,
			// present or not, so it cannot be verified. An unlocked one Git
			// still lists after its directory is gone is demonstrably gone.
			if worktree.locked {
				*complete = false
			}
			continue
		}
		if !worktree.bare {
			if catalog := pinnedCatalog(path); catalog != "" {
				data, err := os.ReadFile(catalog)
				if err != nil {
					return false, err
				}
				add(path, catalog, data)
				holds = true
			}
		}
		commit, err := pinnedSubmodule(path)
		if err != nil {
			*complete = false // HEAD's tree cannot be read
			continue
		}
		if commit == "" {
			continue
		}
		data, err := recordedCatalog(path, common, commit)
		if err != nil {
			*complete = false // the pinned Infra commit's objects cannot be read
			continue
		}
		add(path, commit+":"+infraCatalogRef, data)
		holds = true
	}
	return holds, nil
}

// pinnedSubmodule is the Infra commit a worktree's HEAD records, from its
// gitlink entry; empty when HEAD pins no Infra submodule.
func pinnedSubmodule(worktree string) (string, error) {
	output, err := runGit(worktree, "ls-tree", "-z", "HEAD", infraSubmodule)
	if err != nil {
		return "", err
	}
	for _, entry := range bytes.Split(output, []byte{0}) {
		attributes := strings.Fields(string(bytes.SplitN(entry, []byte("\t"), 2)[0]))
		if len(attributes) == 3 && attributes[0] == "160000" && attributes[1] == "commit" {
			return attributes[2], nil
		}
	}
	return "", nil
}

// recordedCatalog reads the catalog from the exact Infra commit a gitlink
// names, even when the submodule's working tree is stale or gone: its Git
// directory under the repository's still holds the pinned objects. No object is
// fetched or created to satisfy the read.
func recordedCatalog(worktree, common, commit string) ([]byte, error) {
	reference := commit + ":" + infraCatalogRef
	submodule := filepath.Join(worktree, filepath.FromSlash(infraSubmodule))
	if _, err := os.Lstat(filepath.Join(submodule, ".git")); err == nil {
		return runGit(submodule, "cat-file", "blob", reference)
	}
	output, err := runGit(worktree, "rev-parse", "--path-format=absolute", "--git-path", "modules/"+infraSubmodule)
	if err != nil {
		return nil, err
	}
	gitdir := strings.TrimSpace(string(output))
	if data, err := runGit(worktree, "--git-dir", gitdir, "--work-tree", worktree, "cat-file", "blob", reference); err == nil {
		return data, nil
	}
	// An uninitialized linked worktree can still use the main checkout's objects.
	gitdir = filepath.Join(common, "modules", filepath.FromSlash(infraSubmodule))
	return runGit(gitdir, "--git-dir", gitdir, "--work-tree", worktree, "cat-file", "blob", reference)
}

// repositoryIdentity is the repository a path holds — its common Git
// directory, which aliases and worktrees share — and whether the path holds
// Git metadata of its own at all.
func repositoryIdentity(path string) (string, bool, error) {
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		return "", false, nil
	}
	output, err := runGit(path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", true, err
	}
	return strings.TrimSpace(string(output)), true, nil
}

// A worktreeEntry is one working tree of a repository as Git's porcelain
// reports it. locked matters because Git never prunes a locked worktree: its
// contents are somebody's, present or not.
type worktreeEntry struct {
	path   string
	bare   bool
	locked bool
}

// parseWorktrees reads `git worktree list --porcelain -z`: records of attribute
// lines NUL-terminated, an empty line ending each record. With -z nothing is
// quoted or escaped, so paths keep their spaces and Unicode; attributes
// discovery uses nothing from (HEAD, branch, detached) are ignored. Entries
// sort by path, keeping the inventory's order stable.
func parseWorktrees(output []byte) []worktreeEntry {
	var entries []worktreeEntry
	for _, field := range bytes.Split(output, []byte{0}) {
		attribute, value, _ := bytes.Cut(field, []byte(" "))
		switch string(attribute) {
		case "worktree":
			entries = append(entries, worktreeEntry{path: string(value)})
		case "bare":
			if len(entries) > 0 {
				entries[len(entries)-1].bare = true
			}
		case "locked":
			if len(entries) > 0 {
				entries[len(entries)-1].locked = true
			}
		}
	}
	slices.SortFunc(entries, func(left, right worktreeEntry) int {
		return strings.Compare(left.path, right.path)
	})
	return entries
}

// runGit runs one read-only Git command in a checkout or Git directory. All
// ambient Git variables are dropped and configuration neutralized, so hooks,
// rerouting configuration or a lazy fetch cannot move discovery: a missing
// object stays missing, and repository resolution follows the checkout alone.
// core.fsmonitor off keeps the read from touching an index a monitor writes.
func runGit(directory string, arguments ...string) ([]byte, error) {
	command := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-C", directory}, arguments...)...)
	command.Env = gitEnvironment()
	return command.Output()
}

func gitEnvironment() []string {
	environment := slices.DeleteFunc(os.Environ(), func(value string) bool {
		name, _, _ := strings.Cut(value, "=")
		return strings.HasPrefix(name, "GIT_")
	})
	environment = append(environment,
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if runtime.GOOS == "windows" {
		environment = append(environment, "SYSTEMROOT="+os.Getenv("SYSTEMROOT"))
	}
	return environment
}

// pinnedCatalog is the catalog a checkout holds in its working tree: Infra's
// own beneath provision/, a consumer's beneath its Infra submodule.
func pinnedCatalog(repo string) string {
	for _, candidate := range []string{
		filepath.Join(repo, "third_party", "keroack", "infra", "provision", "catalog.json"),
		filepath.Join(repo, "provision", "catalog.json"),
	} {
		if _, err := os.Lstat(candidate); err == nil || !os.IsNotExist(err) {
			return candidate
		}
	}
	return ""
}

// absolute is a path made absolute and clean: the identity holders, sources
// and inputs are keyed by, whatever the input spelled.
func absolute(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return absolute
}

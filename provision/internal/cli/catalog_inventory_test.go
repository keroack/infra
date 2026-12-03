package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
)

// A --repo with glob characters is a pattern matched anew on each run, because
// lanes and clones come and go: a match without a pinned catalog is skipped,
// while a named repository without one fails the run. The collector's own
// catalog is kept beside whatever the inputs name, and its checkout counts
// among the holders whose declared artifacts stay.
func TestCatalogInventoryReExpandsRepositoryPatterns(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"consumer/third_party/keroack/infra/provision", "infra/provision", "plain"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	consumer := filepath.Join(root, "consumer/third_party/keroack/infra/provision/catalog.json")
	infra := filepath.Join(root, "infra/provision/catalog.json")
	for _, path := range []string{consumer, infra} {
		if err := os.WriteFile(path, []byte(`{"artifacts":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The engine's own catalog: its Infra checkout's, which no pattern here reaches.
	ownRoot := t.TempDir()
	own := filepath.Join(ownRoot, "provision", "catalog.json")
	writeFixture(t, own, []byte(`{"artifacts":[]}`))
	inventory, err := collectCatalogInventory(own, []string{filepath.Join(root, "*")})
	if err != nil {
		t.Fatal(err)
	}
	if sources := snapshotSources(inventory); !slices.Equal(sources, []string{own, consumer, infra}) {
		t.Errorf("a pattern found %v", sources)
	}
	if !slices.Equal(inventory.holders, []string{ownRoot, filepath.Join(root, "consumer"), filepath.Join(root, "infra")}) {
		t.Errorf("the checkouts holding a catalog were %v", inventory.holders)
	}
	if inventory.repositories != 3 || !inventory.complete {
		t.Errorf("repositories %d, complete %t", inventory.repositories, inventory.complete)
	}
	if _, err := collectCatalogInventory(own, []string{filepath.Join(root, "plain")}); err == nil ||
		!strings.Contains(err.Error(), "no pinned catalog in") {
		t.Errorf("a named repository without a pinned catalog gave %v", err)
	}
	inventory, err = collectCatalogInventory(own, []string{filepath.Join(root, "gone-*")})
	if err != nil {
		t.Fatal(err)
	}
	if sources := snapshotSources(inventory); !slices.Equal(sources, []string{own}) || inventory.repositories != 0 {
		t.Errorf("a pattern matching nothing gave %v, %d repositories", sources, inventory.repositories)
	}
}

func TestCatalogInventorySkipsFilePatternMatches(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, filepath.Join(root, "plain.txt"), []byte("ordinary file"))
	inventory, err := collectCatalogInventory("", []string{filepath.Join(root, "*")})
	if err != nil || inventory.repositories != 0 {
		t.Fatalf("file matches must be skipped: repositories=%d, error=%v", inventory.repositories, err)
	}
}

// Inputs that name one repository twice, or through spellings that clean to the
// same directory, or once directly and once through a pattern, are one
// repository with one catalog.
func TestCatalogInventoryDeduplicatesAliasInputs(t *testing.T) {
	repository := filepath.Join(t.TempDir(), "repository")
	if err := os.MkdirAll(filepath.Join(repository, "provision"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"artifacts":[{"id":"tool","sha256":"` + strings.Repeat("a", 64) + `"}]}`)
	if err := os.WriteFile(filepath.Join(repository, "provision", "catalog.json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(repository)
	inventory, err := collectCatalogInventory("", []string{repository, filepath.Join(repository, "."),
		repository, filepath.Join(parent, "re*")})
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.snapshots) != 1 || inventory.repositories != 1 ||
		!slices.Equal(inventory.holders, []string{repository}) {
		t.Errorf("aliases gave %d snapshots, %d repositories, holders %v",
			len(inventory.snapshots), inventory.repositories, inventory.holders)
	}
	if len(inventory.snapshots) != 1 {
		t.Errorf("a catalog counted %d times", len(inventory.snapshots))
	}
	t.Run("symbolic alias", func(t *testing.T) {
		alias := filepath.Join(parent, "alias")
		if err := os.Symlink(repository, alias); err != nil {
			t.Skip(err)
		}
		inventory, err := collectCatalogInventory("", []string{repository, alias})
		if err != nil {
			t.Fatal(err)
		}
		if len(inventory.snapshots) != 1 || inventory.repositories != 1 {
			t.Errorf("symbolic aliases gave %d snapshots, %d repositories", len(inventory.snapshots), inventory.repositories)
		}
	})
}

// The porcelain records Git prints are NUL-terminated attribute lines, an empty
// line ending each record; with -z nothing is quoted or escaped, so a path
// keeps its spaces and Unicode, and only the attributes discovery uses matter.
func TestParseWorktreePorcelainKeepsUnusualPaths(t *testing.T) {
	output := "worktree /src/la tête\x00HEAD abcdef\x00branch refs/heads/main\x00\x00" +
		"worktree /src/bare\x00bare\x00\x00" +
		"worktree /src/verrouillé\x00HEAD fedcba\x00detached\x00locked because it is busy\x00\x00"
	entries := parseWorktrees([]byte(output))
	paths := make([]string, len(entries))
	for index, entry := range entries {
		paths[index] = entry.path
	}
	if !slices.Equal(paths, []string{"/src/bare", "/src/la tête", "/src/verrouillé"}) {
		t.Errorf("worktree paths = %v", paths)
	}
	if want := (worktreeEntry{path: "/src/bare", bare: true}); entries[0] != want {
		t.Errorf("the bare worktree = %+v, want %+v", entries[0], want)
	}
	if want := (worktreeEntry{path: "/src/la tête"}); entries[1] != want {
		t.Errorf("the plain worktree = %+v, want %+v", entries[1], want)
	}
	if want := (worktreeEntry{path: "/src/verrouillé", locked: true}); entries[2] != want {
		t.Errorf("the locked worktree = %+v, want %+v", entries[2], want)
	}
}

// A catalog a checkout holds but the collector cannot read stops it: bytes it
// cannot read it can neither protect nor plan around.
func TestCatalogInventoryFailsClosedOnAnUnreadableCatalog(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file permissions do not stop the reader")
	}
	repository := filepath.Join(t.TempDir(), "repository")
	if err := os.MkdirAll(filepath.Join(repository, "provision"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repository, "provision", "catalog.json")
	if err := os.WriteFile(path, []byte(`{"artifacts":[]}`), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := collectCatalogInventory("", []string{repository}); err == nil {
		t.Error("an unreadable catalog was skipped silently")
	}
}

func snapshotSources(inventory catalogInventory) []string {
	sources := make([]string, len(inventory.snapshots))
	for index, snapshot := range inventory.snapshots {
		sources[index] = snapshot.Source
	}
	return sources
}

// gitFixture runs one Git command that builds a fixture, with the identity a
// commit needs; discovery itself never runs through it.
func gitFixture(t *testing.T, directory string, arguments ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, arguments...)...)
	command.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v: %v: %s", directory, arguments, err, output)
	}
	return string(output)
}

func writeFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixtureInfra is an Infra repository whose history holds two catalogs, older
// then newer, returning the repository, the commit that pins newer and both
// catalogs' bytes.
func fixtureInfra(t *testing.T, base string) (string, string, []byte, []byte) {
	t.Helper()
	older := []byte(`{"artifacts":[{"id":"older","sha256":"` + strings.Repeat("0", 64) + `"}]}`)
	newer := []byte(`{"artifacts":[{"id":"newer","sha256":"` + strings.Repeat("1", 64) + `"}]}`)
	infra := filepath.Join(base, "infra")
	gitFixture(t, base, "init", "-q", "-b", "main", "infra")
	writeFixture(t, filepath.Join(infra, "provision", "catalog.json"), older)
	gitFixture(t, infra, "add", ".")
	gitFixture(t, infra, "-c", "commit.gpgsign=false", "commit", "-qm", "older")
	writeFixture(t, filepath.Join(infra, "provision", "catalog.json"), newer)
	gitFixture(t, infra, "-c", "commit.gpgsign=false", "commit", "-qam", "newer")
	return infra, strings.TrimSpace(gitFixture(t, infra, "rev-parse", "HEAD")), older, newer
}

// fixtureConsumer is a consumer repository pinning Infra at the tip of its
// history, with the submodule's working tree held a commit behind: what
// activation loads is the stale materialized catalog while the pin records the
// newer one.
func fixtureConsumer(t *testing.T, base, name, infra string) string {
	t.Helper()
	consumer := filepath.Join(base, name)
	gitFixture(t, base, "init", "-q", "-b", "main", name)
	gitFixture(t, consumer, "-c", "protocol.file.allow=always", "submodule", "add", "-q",
		filepath.Join("..", filepath.Base(infra)), "third_party/keroack/infra")
	gitFixture(t, consumer, "-c", "commit.gpgsign=false", "commit", "-qm", "pin")
	gitFixture(t, filepath.Join(consumer, "third_party", "keroack", "infra"), "reset", "-q", "--hard", "HEAD~1")
	return consumer
}

// Discovery must find every catalog a host still loads: each repository --repo
// names or a pattern reaches, every worktree Git reports for it (linked,
// detached, however its path is spelled), the collector's own checkout and its
// worktrees, and each consumer pin's catalog read from the exact Infra commit
// its HEAD gitlink records, so a stale submodule working tree protects both
// what it materializes and what it records. Ambient Git routing never moves it.
func TestHeavyCatalogInventoryDiscoversWorktreesAndRecordedPins(t *testing.T) {
	base := t.TempDir()
	infra, pinned, older, newer := fixtureInfra(t, base)
	consumer := fixtureConsumer(t, base, "consumer", infra)
	linked := filepath.Join(base, "wörk tree")
	gitFixture(t, consumer, "worktree", "add", "-q", "--detach", linked)
	// The collector's own checkout, an Infra clone no input names, whose lane
	// worktree holds dirty catalog bytes: only enumerating its own checkout's
	// worktrees can find either.
	outside := t.TempDir()
	own := filepath.Join(outside, "own")
	gitFixture(t, outside, "clone", "-q", infra, "own")
	lane := filepath.Join(outside, "own lane")
	gitFixture(t, own, "worktree", "add", "-q", "-b", "lane", lane)
	dirty := []byte(`{"artifacts":[{"id":"dirty","sha256":"` + strings.Repeat("2", 64) + `"}]}`)
	writeFixture(t, filepath.Join(lane, "provision", "catalog.json"), dirty)

	// Ambient Git variables must not reroute discovery: they are dropped.
	t.Setenv("GIT_DIR", filepath.Join(base, "absent"))
	t.Setenv("GIT_WORK_TREE", base)
	inventory, err := collectCatalogInventory(filepath.Join(own, "provision", "catalog.json"),
		[]string{filepath.Join(base, "*"), consumer, linked})
	if err != nil {
		t.Fatal(err)
	}
	digests, recorded := map[string]bool{}, map[string]bool{}
	for _, snapshot := range inventory.snapshots {
		if snapshot.Digest() != digestHex(t, snapshot.Bytes) {
			t.Errorf("a snapshot's digest does not cover its bytes: %s", snapshot.Source)
		}
		digests[snapshot.Digest()] = true
		if snapshot.Source == pinned+":provision/catalog.json" {
			recorded[snapshot.Holder] = true
		}
	}
	for _, want := range []string{digestHex(t, older), digestHex(t, newer), digestHex(t, dirty)} {
		if !digests[want] {
			t.Errorf("no snapshot holds %s: %v", want, inventory.snapshots)
		}
	}
	// The consumer's pin is read from its gitlink's commit in every worktree, main or linked.
	if !slices.Equal(slices.Sorted(maps.Keys(recorded)), []string{consumer, linked}) {
		t.Errorf("the recorded pin was read for %v", recorded)
	}
	for _, holder := range []string{own, lane, infra, consumer, linked} {
		if !slices.Contains(inventory.holders, holder) {
			t.Errorf("%s holds no catalog: %v", holder, inventory.holders)
		}
	}
	// Two repositories named — Infra's own and the consumer's — while the
	// engine's clone of Infra, reached only through its own checkout, holds
	// catalogs without counting as an explicit inventory.
	if inventory.repositories != 2 || !inventory.complete {
		t.Errorf("repositories %d, complete %t", inventory.repositories, inventory.complete)
	}
	for _, artifact := range []string{
		"older-" + strings.Repeat("0", 64), "newer-" + strings.Repeat("1", 64), "dirty-" + strings.Repeat("2", 64),
	} {
		id, digest, _ := strings.Cut(artifact, "-")
		if !slices.ContainsFunc(inventory.snapshots, func(snapshot config.CatalogSnapshot) bool {
			return strings.Contains(string(snapshot.Bytes), `"id":"`+id+`"`) && strings.Contains(string(snapshot.Bytes), digest)
		}) {
			t.Errorf("%s is not known to the plan", artifact)
		}
	}
}

// What discovery cannot resolve it must not guess: a worktree Git still lists
// though its directory is gone cannot be verified if it is locked, a pin whose
// Infra commit no repository on the host holds cannot be read, and both leave
// the inventory incomplete while the catalogs that did resolve still protect
// theirs. A gone unlocked worktree is demonstrably gone and resolves nothing.
func TestHeavyCatalogInventoryKeepsUnresolvableStateIncomplete(t *testing.T) {
	base := t.TempDir()
	infra, pinned, older, _ := fixtureInfra(t, base)
	materialized := filepath.Join("third_party", "keroack", "infra", "provision", "catalog.json")

	locked := fixtureConsumer(t, base, "locked", infra)
	held := filepath.Join(base, "held")
	gitFixture(t, locked, "worktree", "add", "-q", "--detach", held)
	gitFixture(t, locked, "worktree", "lock", held)
	if err := os.RemoveAll(held); err != nil {
		t.Fatal(err)
	}
	inventory, err := collectCatalogInventory("", []string{locked})
	if err != nil {
		t.Fatal(err)
	}
	if inventory.complete {
		t.Errorf("a locked worktree whose directory is gone left the inventory complete: %v", inventory.snapshots)
	}
	if !slices.Contains(snapshotSources(inventory), filepath.Join(locked, materialized)) {
		t.Errorf("the locked repository's materialized catalog was not kept: %v", inventory.snapshots)
	}

	prunable := fixtureConsumer(t, base, "prunable", infra)
	dropped := filepath.Join(base, "dropped")
	gitFixture(t, prunable, "worktree", "add", "-q", "--detach", dropped)
	if err := os.RemoveAll(dropped); err != nil {
		t.Fatal(err)
	}
	inventory, err = collectCatalogInventory("", []string{prunable})
	if err != nil {
		t.Fatal(err)
	}
	if !inventory.complete {
		t.Errorf("a gone unlocked worktree left the inventory incomplete: %v", inventory.snapshots)
	}
	if sources := snapshotSources(inventory); !slices.Equal(sources,
		[]string{filepath.Join(prunable, materialized), pinned + ":provision/catalog.json"}) {
		t.Errorf("a prunable worktree's catalogs were %v", sources)
	}

	// A pin whose Infra commit exists nowhere on this host.
	absent := fixtureConsumer(t, base, "absent", infra)
	foreign := filepath.Join(base, "foreign")
	gitFixture(t, base, "init", "-q", "-b", "main", "foreign")
	writeFixture(t, filepath.Join(foreign, "provision", "catalog.json"),
		[]byte(`{"artifacts":[{"id":"foreign","sha256":"`+strings.Repeat("3", 64)+`"}]}`))
	gitFixture(t, foreign, "add", ".")
	gitFixture(t, foreign, "-c", "commit.gpgsign=false", "commit", "-qm", "only")
	commit := strings.TrimSpace(gitFixture(t, foreign, "rev-parse", "HEAD"))
	gitFixture(t, absent, "update-index", "--add", "--cacheinfo", "160000,"+commit+",third_party/keroack/infra")
	gitFixture(t, absent, "-c", "commit.gpgsign=false", "commit", "-qm", "repinned")
	inventory, err = collectCatalogInventory("", []string{absent})
	if err != nil {
		t.Fatal(err)
	}
	if inventory.complete {
		t.Errorf("a pin whose objects are missing left the inventory complete: %v", inventory.snapshots)
	}
	if slices.Contains(snapshotSources(inventory), commit+":provision/catalog.json") {
		t.Errorf("a missing commit's catalog was invented: %v", inventory.snapshots)
	}
	if !slices.ContainsFunc(inventory.snapshots, func(snapshot config.CatalogSnapshot) bool { return snapshot.Digest() == digestHex(t, older) }) {
		t.Errorf("the resolvable pin stopped protecting its catalog: %v", snapshotSources(inventory))
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		directory := filepath.Join(prunable, "third_party")
		if err := os.Chmod(directory, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(directory, 0o755) })
		if _, err := collectCatalogInventory("", []string{prunable}); err == nil {
			t.Error("an inaccessible materialized catalog was hidden by its readable recorded pin")
		}
	}
}

// The collector's report says what its inventory found: how many catalogs it
// keeps, how many repositories the explicit inputs resolved to — none, when no
// --repo named anything, which is not the same as the collector's own catalog
// being the only one — and whether it could read everything it named.
func digestHex(t *testing.T, data []byte) string {
	t.Helper()
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestHeavyCatalogInventoryRejectsUnreadablePatternBranches(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions without root bypass")
	}
	base := t.TempDir()
	infra, _, _, _ := fixtureInfra(t, base)
	for _, name := range []string{"readable", "inaccessible"} {
		parent := filepath.Join(base, name)
		if err := os.Mkdir(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		gitFixture(t, parent, "clone", "-q", infra, "repo")
	}
	pattern := filepath.Join(base, "*", "repo")
	inventory, err := collectCatalogInventory("", []string{pattern})
	if err != nil || !inventory.complete || inventory.repositories != 2 {
		t.Fatalf("readable clone pattern: %+v, %v", inventory, err)
	}
	inaccessible := filepath.Join(base, "inaccessible")
	if err := os.Chmod(inaccessible, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inaccessible, 0o755) })
	_, err = collectCatalogInventory("", []string{pattern})
	if err == nil || !strings.Contains(err.Error(), pattern) || !strings.Contains(err.Error(), inaccessible) {
		t.Errorf("an unreadable pattern branch must stop discovery and name its input and path: %v", err)
	}
	configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	code, out, diagnostic := run(t, options, "cache", "retire", "--format", "json", "--repo", pattern)
	if code == 0 || !strings.Contains(diagnostic, inaccessible) {
		t.Errorf("retirement certified an unreadable clone pattern: %d %s %s", code, out, diagnostic)
	}
}

func TestHeavyCatalogInventoryReadsLinkedSubmoduleObjectsWithoutWorkingTree(t *testing.T) {
	base := t.TempDir()
	infra, _, _, _ := fixtureInfra(t, base)
	consumer := fixtureConsumer(t, base, "consumer", infra)
	linked := filepath.Join(base, "linked tree")
	gitFixture(t, consumer, "worktree", "add", "-q", "--detach", linked)
	// Only the linked worktree's submodule database will hold this new pin.
	body := []byte(`{"artifacts":[{"id":"linked","sha256":"` + strings.Repeat("4", 64) + `"}]}`)
	writeFixture(t, filepath.Join(infra, "provision", "catalog.json"), body)
	gitFixture(t, infra, "-c", "commit.gpgsign=false", "commit", "-qam", "linked pin")
	commit := strings.TrimSpace(gitFixture(t, infra, "rev-parse", "HEAD"))
	gitFixture(t, linked, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	submodule := filepath.Join(linked, filepath.FromSlash(infraSubmodule))
	gitFixture(t, submodule, "checkout", "-q", "--detach", commit)
	gitFixture(t, linked, "add", infraSubmodule)
	gitFixture(t, linked, "-c", "commit.gpgsign=false", "commit", "-qm", "linked pin")
	gitdir := strings.TrimSpace(gitFixture(t, submodule, "rev-parse", "--absolute-git-dir"))
	if err := os.RemoveAll(submodule); err != nil {
		t.Fatal(err)
	}
	// The required object remains available without restoring the working tree.
	if got := gitFixture(t, linked, "--git-dir", gitdir, "--work-tree", linked, "cat-file", "blob", commit+":"+infraCatalogRef); got != string(body) {
		t.Fatalf("recorded catalog fixture = %q", got)
	}
	inventory, err := collectCatalogInventory("", []string{consumer})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, snapshot := range inventory.snapshots {
		if snapshot.Holder == linked && snapshot.Source == commit+":"+infraCatalogRef && string(snapshot.Bytes) == string(body) {
			found = true
		}
	}
	if !found || !inventory.complete {
		t.Errorf("linked-worktree object database lost its recorded catalog: %+v", inventory)
	}
	if !slices.ContainsFunc(inventory.snapshots, func(snapshot config.CatalogSnapshot) bool { return snapshot.Digest() == digestHex(t, body) }) {
		t.Errorf("linked-worktree recorded catalog lost retention protection: %v", snapshotSources(inventory))
	}
	if _, err := os.Lstat(submodule); !os.IsNotExist(err) {
		t.Errorf("discovery restored the removed submodule working tree: %v", err)
	}
}

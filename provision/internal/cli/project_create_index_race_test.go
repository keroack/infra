package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// foreignIndexBarrier runs CREATION_BARRIER_GIT exactly once, at one deterministic Git
// boundary the engine already crosses, and stages foreign blobs into the destination
// index without touching its worktree. The engine must refuse to replace them.
func foreignIndexBarrier(t *testing.T, root, boundary, paths, content string) {
	t.Helper()
	fake := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREATION_REAL_GIT", realGit)
	t.Setenv("CREATION_DESTINATION", root)
	t.Setenv("CREATION_BARRIER_GIT", boundary)
	t.Setenv("CREATION_BARRIER_PATHS", paths)
	t.Setenv("CREATION_BARRIER_CONTENT", content)
	refreshWrite(t, fake, "git", `#!/bin/sh
case " $* " in
 *" "$CREATION_BARRIER_GIT" "*)
  if [ "$CREATION_BARRIER_AFTER" = 1 ]; then
    "$CREATION_REAL_GIT" "$@" || exit
  fi
  if [ ! -e "$CREATION_BARRIER_DONE" ]; then
    : > "$CREATION_BARRIER_DONE"
    for name in $CREATION_BARRIER_PATHS; do
      printf '%s\n' "$CREATION_BARRIER_CONTENT" | "$CREATION_REAL_GIT" -C "$CREATION_DESTINATION" hash-object -w --stdin > "$CREATION_BARRIER_DONE.blob" || exit
      "$CREATION_REAL_GIT" -C "$CREATION_DESTINATION" update-index --add --cacheinfo "${CREATION_BARRIER_MODE:-100644},$(cat "$CREATION_BARRIER_DONE.blob"),$name" || exit
    done
    rm -f "$CREATION_BARRIER_DONE.blob"
    for name in $CREATION_BARRIER_GITLINKS; do
      "$CREATION_REAL_GIT" -C "$CREATION_DESTINATION" update-index --add --cacheinfo "160000,$CREATION_BARRIER_COMMIT,$name" || exit
    done
    for name in $CREATION_BARRIER_REMOVALS; do
      "$CREATION_REAL_GIT" -C "$CREATION_DESTINATION" update-index --force-remove -- "$name" || exit
    done
  fi
  if [ "$CREATION_BARRIER_AFTER" = 1 ]; then exit 0; fi ;;
esac
exec "$CREATION_REAL_GIT" "$@"
`)
	if err := os.Chmod(filepath.Join(fake, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREATION_BARRIER_DONE", filepath.Join(t.TempDir(), "done"))
	t.Setenv("CREATION_BARRIER_GITLINKS", "")
	t.Setenv("CREATION_BARRIER_REMOVALS", "")
	t.Setenv("CREATION_BARRIER_AFTER", "")
	t.Setenv("CREATION_BARRIER_MODE", "100644")
	t.Setenv("CREATION_BARRIER_COMMIT", "1111111111111111111111111111111111111111")
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The Infra clone is the widest window between the destination's admission and its
// staging: foreign staged content there must survive, refusing creation, instead of
// being replaced by once-owned staging after a worktree-only check.
func TestHeavyProjectCreatePreservesForeignStagedIndexFromClone(t *testing.T) {
	source := creationSource(t)
	root := filepath.Join(t.TempDir(), "project")
	foreignIndexBarrier(t, root, "checkout -q --detach", "pyproject.toml unrelated.txt", "foreign staged output")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "foreign to initialization") {
		t.Fatalf("creation replaced foreign staged content: %d %s", status, stderr)
	}
	if !strings.Contains(stderr, "partial changes may remain") {
		t.Fatalf("partial publication not reported: %s", stderr)
	}
	for _, name := range []string{"pyproject.toml", "unrelated.txt"} {
		if got := refreshGit(t, root, "show", ":"+name); got != "foreign staged output" {
			t.Fatalf("%s staged content replaced: %q", name, got)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "common")); !os.IsNotExist(err) {
		t.Fatal("application content published over a foreign index")
	}
	if _, err := os.Stat(filepath.Join(root, "third_party/keroack/infra/.git")); err != nil {
		t.Fatalf("partial registration erased: %v", err)
	}
}

// The same ownership holds at the staging effect itself: foreign blobs staged while
// publication writes worktree files are refused rather than replaced by git add.
func TestHeavyProjectCreatePreservesForeignStagedIndexAtPublication(t *testing.T) {
	source := creationSource(t)
	root := filepath.Join(t.TempDir(), "project")
	foreignIndexBarrier(t, root, "hash-object -w --stdin", "pyproject.toml unrelated.txt", "foreign staged output")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "foreign to initialization") {
		t.Fatalf("staging replaced foreign staged content: %d %s", status, stderr)
	}
	for _, name := range []string{"pyproject.toml", "unrelated.txt"} {
		if got := refreshGit(t, root, "show", ":"+name); got != "foreign staged output" {
			t.Fatalf("%s staged content replaced: %q", name, got)
		}
	}
	if got := refreshGit(t, root, "ls-files"); strings.Contains(got, "common") {
		t.Fatalf("worktree outputs staged over foreign index: %s", got)
	}
}

// A foreign blob restaged over the admitted marker during the Infra checkout keeps its
// path, mode and flags while replacing its content: ownership compares the exact
// admitted entry, so the raced blob survives and create refuses instead of staging the
// worktree marker over it.
func TestHeavyProjectCreatePreservesForeignRestagedMarkerBlob(t *testing.T) {
	source := creationSource(t)
	root := t.TempDir()
	marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"
	refreshGit(t, root, "init", "-q", "-b", "main")
	refreshWrite(t, root, ".keroack/project.toml", marker)
	refreshGit(t, root, "add", "--", ".keroack/project.toml")
	foreignIndexBarrier(t, root, "checkout -q --detach", ".keroack/project.toml", "foreign staged marker")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "changed during initialization") {
		t.Fatalf("marker blob race accepted: %d %s", status, stderr)
	}
	if !strings.Contains(stderr, "partial changes may remain") {
		t.Fatalf("partial publication not reported: %s", stderr)
	}
	if got := refreshGit(t, root, "show", ":.keroack/project.toml"); got != "foreign staged marker" {
		t.Fatalf("foreign staged marker replaced: %q", got)
	}
	if got := string(fileContent(t, filepath.Join(root, ".keroack/project.toml"))); got != marker {
		t.Fatalf("worktree marker rewritten: %q", got)
	}
}

// A foreign blob restaged over the registration's .gitmodules during publication must
// refuse creation: ownership expects the exact content the engine registered, so the
// raced registration survives for inspection instead of entering the next commit.
func TestHeavyProjectCreatePreservesForeignRestagedRegistration(t *testing.T) {
	source := creationSource(t)
	root := filepath.Join(t.TempDir(), "project")
	foreignIndexBarrier(t, root, "hash-object -w --stdin", ".gitmodules", "foreign staged registration")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "changed during initialization") {
		t.Fatalf("foreign staged registration accepted: %d %s", status, stderr)
	}
	if !strings.Contains(stderr, "partial changes may remain") {
		t.Fatalf("partial publication not reported: %s", stderr)
	}
	if got := refreshGit(t, root, "show", ":.gitmodules"); got != "foreign staged registration" {
		t.Fatalf("foreign staged registration replaced: %q", got)
	}
	if got := refreshGit(t, root, "ls-files", "--stage", "third_party/keroack/infra"); !strings.HasPrefix(got, "160000 ") {
		t.Fatalf("partial registration erased: %s", got)
	}
}

func TestHeavyProjectCreatePreservesForeignRestagedLink(t *testing.T) {
	source := creationSource(t)
	root := filepath.Join(t.TempDir(), "project")
	const path = ".claude/CLAUDE.md"
	foreignIndexBarrier(t, root, "checkout-index -- "+path, path, "foreign-link-target")
	t.Setenv("CREATION_BARRIER_AFTER", "1")
	t.Setenv("CREATION_BARRIER_MODE", "120000")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "destination index entry "+path+" changed during initialization") {
		t.Fatalf("foreign staged link accepted: %d %s", status, stderr)
	}
	if !strings.Contains(stderr, "partial changes may remain") {
		t.Fatalf("partial publication not reported: %s", stderr)
	}
	if got := refreshGit(t, root, "show", ":"+path); got != "foreign-link-target" {
		t.Fatalf("foreign staged link replaced: %q", got)
	}
	if got := refreshGit(t, root, "ls-files", "--stage", path); !strings.HasPrefix(got, "120000 ") {
		t.Fatalf("foreign staged link mode replaced: %s", got)
	}
	if got, err := os.Readlink(filepath.Join(root, path)); err != nil || got != "../AGENTS.md" {
		t.Fatalf("published worktree link changed: %q %v", got, err)
	}
}

func TestHeavyProjectCreatePreservesForeignIndexLinkDeletion(t *testing.T) {
	source := creationSource(t)
	root := filepath.Join(t.TempDir(), "project")
	const path = ".claude/CLAUDE.md"
	foreignIndexBarrier(t, root, "checkout-index -- "+path, "", "")
	t.Setenv("CREATION_BARRIER_AFTER", "1")
	t.Setenv("CREATION_BARRIER_REMOVALS", path)
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "destination index entry "+path+" missing during initialization") {
		t.Fatalf("index link deletion accepted: %d %s", status, stderr)
	}
	if !strings.Contains(stderr, "partial changes may remain") {
		t.Fatalf("partial publication not reported: %s", stderr)
	}
	if got := refreshGit(t, root, "ls-files", "--stage", path); got != "" {
		t.Fatalf("raced index deletion replaced: %s", got)
	}
	if got, err := os.Readlink(filepath.Join(root, path)); err != nil || got != "../AGENTS.md" {
		t.Fatalf("published worktree link changed: %q %v", got, err)
	}
}

// A foreign gitlink restaged over the registration during publication must refuse
// creation: ownership expects the exact registered commit, so the raced pin survives
// for inspection instead of silently directing the project at it.
func TestHeavyProjectCreatePreservesForeignRestagedGitlink(t *testing.T) {
	source := creationSource(t)
	root := filepath.Join(t.TempDir(), "project")
	foreignIndexBarrier(t, root, "hash-object -w --stdin", "", "")
	t.Setenv("CREATION_BARRIER_GITLINKS", "third_party/keroack/infra")
	status, _, stderr := creationRun(t, source, root, "demo")
	if status == 0 || !strings.Contains(stderr, "changed during initialization") {
		t.Fatalf("foreign gitlink accepted: %d %s", status, stderr)
	}
	if got := refreshGit(t, root, "ls-files", "--stage", "third_party/keroack/infra"); !strings.HasPrefix(got, "160000 1111111111111111111111111111111111111111 ") {
		t.Fatalf("foreign gitlink replaced: %s", got)
	}
}

// An empty initialized repository whose Infra pin the operator registered by hand is
// created through the same path: the admission's marker and registration entries are
// exactly what staging owns at both boundaries.
func TestHeavyProjectCreateInitializesPinnedMarkerRepository(t *testing.T) {
	source := creationSource(t)
	root := t.TempDir()
	refreshGit(t, root, "init", "-q", "-b", "main")
	refreshWrite(t, root, ".keroack/project.toml", "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n")
	commit := refreshGit(t, source, "rev-parse", "HEAD")
	refreshGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", "keroack/infra", "--", source, "third_party/keroack/infra")
	refreshWrite(t, root, ".gitmodules", "[submodule \"keroack/infra\"]\npath = \"third_party/keroack/infra\"\nurl = \"https://github.com/keroack/infra.git\"\n")
	refreshGit(t, root, "add", "--", ".keroack/project.toml", ".gitmodules")
	if got := refreshGit(t, root, "rev-parse", ":third_party/keroack/infra"); got != commit {
		t.Fatalf("staged pin: %s want %s", got, commit)
	}
	status, _, stderr := creationRun(t, source, root, "demo")
	if status != 0 {
		t.Fatalf("pinned marker initialization: %d %s", status, stderr)
	}
	if got := refreshGit(t, root, "ls-files"); !strings.Contains(got, "common") || !strings.Contains(got, ".claude/CLAUDE.md") {
		t.Fatalf("initialization staged nothing: %s", got)
	}
	if status, _, stderr := refreshRun(t, source, root); status != 0 {
		t.Fatalf("initialized check: %d %s", status, stderr)
	}
}

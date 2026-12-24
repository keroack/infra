package workflowtest_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

func TestCompiledDatesOnlyChangedPackagesNew(t *testing.T) {
	const a, b, nested, outside = "crates/a/src/lib.rs", "crates/b/src/lib.rs", "crates/a/inner/src/lib.rs", "proto/one.proto"
	for name, row := range map[string]struct {
		change func(t *testing.T, root string)
		new    []string
	}{
		"nothing": {func(*testing.T, string) {}, nil},
		"a file of one package": {func(t *testing.T, root string) {
			infratest.WriteFile(t, filepath.Join(root, a), []byte("changed"), 0o644)
		}, []string{"crates/a/Cargo.toml", a}},
		"a file of a package inside another": {func(t *testing.T, root string) {
			infratest.WriteFile(t, filepath.Join(root, nested), []byte("changed"), 0o644)
		}, []string{"crates/a/inner/Cargo.toml", nested}},
		"a file added": {func(t *testing.T, root string) {
			infratest.WriteFile(t, filepath.Join(root, "crates/b/migrations/2 two.sql"), []byte("new"), 0o644)
		}, []string{"crates/b/Cargo.toml", "crates/b/migrations/2 two.sql", b}},
		"a file removed": {func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, b)); err != nil {
				t.Fatal(err)
			}
		}, []string{"crates/b/Cargo.toml"}},
		"a file outside every package": {func(t *testing.T, root string) {
			infratest.WriteFile(t, filepath.Join(root, outside), []byte("changed"), 0o644)
		}, []string{outside}},
		// Clippy reads one in a folder above its package, and no compiled file of before knows it.
		"a file of Clippy's outside every package added": {func(t *testing.T, root string) {
			infratest.WriteFile(t, filepath.Join(root, "crates/clippy.toml"), []byte("msrv = '1.0'"), 0o644)
		}, []string{"Cargo.toml", "crates/a/Cargo.toml", "crates/a/inner/Cargo.toml", nested, a, "crates/b/Cargo.toml", b, "crates/clippy.toml", outside}},
		"a file outside every package removed": {func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, outside)); err != nil {
				t.Fatal(err)
			}
		}, []string{"Cargo.toml", "crates/a/Cargo.toml", "crates/a/inner/Cargo.toml", nested, a, "crates/b/Cargo.toml", b}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for _, path := range []string{"crates/a/Cargo.toml", a, "crates/a/inner/Cargo.toml", nested, "crates/b/Cargo.toml", b, outside, "crates/target/out"} {
				infratest.WriteFile(t, filepath.Join(root, path), []byte("[package] # "+path), 0o644)
			}
			infratest.WriteFile(t, filepath.Join(root, "Cargo.toml"), []byte("[workspace]"), 0o644)
			kept, target := t.TempDir(), filepath.Join(root, "crates/target")
			compiled(t, kept, "load", "a/check", target, root)
			if first := dated(t, root, time.Unix(0, 0)); len(first) != 8 {
				t.Fatalf("with nothing kept, new = %v, want every source", first)
			}
			compiled(t, kept, "save", "a/check", target)
			row.change(t, root)
			since := time.Now()
			compiled(t, kept, "load", "a/check", target, root)
			got := dated(t, root, since)
			slices.Sort(row.new)
			if !slices.Equal(got, row.new) {
				t.Errorf("new = %v, want %v", got, row.new)
			}
		})
	}
}

// Cargo keeps what it compiled for earlier dependencies and flags, and takes it up again when they
// return: a source changed since then is newer than that, and one changed before is not.
func TestCompiledDatesASourceWhenItsContentWasFirstSeen(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target, source := filepath.Join(root, "target"), filepath.Join(root, "src/lib.rs")
	infratest.WriteText(t, filepath.Join(root, "Cargo.toml"), "[package]")
	var compiledAt []time.Time
	for _, content := range []string{"one", "two", "two", "one"} {
		infratest.WriteText(t, source, content)
		compiled(t, kept, "load", "a/check", target, root)
		compiledAt = append(compiledAt, time.Now())
		compiled(t, kept, "save", "a/check", target)
	}
	infratest.WriteText(t, source, "one")
	compiled(t, kept, "load", "a/check", target, root)
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if seen := info.ModTime(); !seen.After(compiledAt[2]) || !seen.Before(compiledAt[3]) {
		t.Errorf("the source is dated %v, want between the third check at %v and the fourth at %v", seen, compiledAt[2], compiledAt[3])
	}
}

// Cargo does not see that a program a build script runs has changed, nor that another of its name comes first.
func TestCompiledStartsFromNothingAfterAProgramChanged(t *testing.T) {
	root, kept, programs, more := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	target, output := filepath.Join(root, "target"), filepath.Join(root, "target", "out")
	infratest.WriteText(t, filepath.Join(root, "src/lib.rs"), "one")
	infratest.WriteFile(t, filepath.Join(more, "generator"), []byte("2.0"), 0o755)
	tools := smallPath(t, filepath.Join(t.TempDir(), "tools"))
	first, last := "PATH="+programs+":"+more+":"+tools, "PATH="+more+":"+programs+":"+tools
	// Infra's own frontend to the compile cache, whose folder has another name with each Infra.
	frontend := filepath.Join(t.TempDir(), "keroack/infra/managed-commands/5f3a")
	infratest.WriteFile(t, filepath.Join(frontend, "sccache"), []byte("next Infra"), 0o755)
	infra := strings.Replace(first, more, frontend+":"+more, 1)
	for _, step := range []struct {
		generator, path string
		starts          bool
	}{{"1.0", first, false}, {"1.0", first, true}, {"1.1", first, false}, {"1.1", first, true}, {"1.1", infra, true}, {"1.1", last, false}} {
		path := step.path
		infratest.WriteFile(t, filepath.Join(programs, "generator"), []byte(step.generator), 0o755)
		compiled(t, kept, "load", "a/check", target, root, path)
		if _, err := os.Stat(output); (err == nil) != step.starts {
			t.Errorf("with generator %s in %s a check starts from kept files: %v, want %v", step.generator, path, err == nil, step.starts)
		}
		infratest.WriteText(t, output, "compiled")
		compiled(t, kept, "save", "a/check", target, path)
	}
}

// A source changed after the builder's clock went back would be older than what was compiled before.
func TestCompiledStartsFromNothingAfterTheClockWentBack(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target, output := filepath.Join(root, "target"), filepath.Join(root, "target", "out")
	infratest.WriteText(t, filepath.Join(root, "src/lib.rs"), "one")
	for _, later := range []time.Duration{0, time.Hour} {
		compiled(t, kept, "load", "a/check", target, root)
		infratest.WriteText(t, output, "compiled")
		compiled(t, kept, "save", "a/check", target)
		runs, err := filepath.Glob(filepath.Join(kept, "a/check/[0-9]*"))
		if err != nil || len(runs) == 0 {
			t.Fatalf("kept %v, %v", runs, err)
		}
		if err := os.Rename(runs[len(runs)-1], filepath.Join(kept, "a/check", strconv.FormatInt(time.Now().Add(later).UnixNano(), 10))); err != nil {
			t.Fatal(err)
		}
		compiled(t, kept, "load", "a/check", target, root)
		if _, err := os.Stat(output); (err == nil) != (later == 0) {
			t.Errorf("after a run %v ahead a check starts from its files: %v", later, err == nil)
		}
	}
}

// A folder made by mistake where a run's list belongs is no run.
func TestCompiledTakesNoFolderForARun(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target, output := filepath.Join(root, "target"), filepath.Join(root, "target", "out")
	infratest.WriteText(t, filepath.Join(root, "src/lib.rs"), "one")
	compiled(t, kept, "load", "a/check", target, root)
	infratest.WriteText(t, output, "compiled")
	compiled(t, kept, "save", "a/check", target)
	if err := os.MkdirAll(filepath.Join(kept, "a/check/9999999999999999999/sources"), 0o755); err != nil {
		t.Fatal(err)
	}
	compiled(t, kept, "load", "a/check", target, root)
	if _, err := os.Stat(output); err != nil {
		t.Errorf("a check starts from nothing: %v", err)
	}
}

// Without its dates a changed source could pass for the one compiled before.
func TestCompiledFailsACheckWhoseSourcesItCannotDate(t *testing.T) {
	for name, row := range map[string]struct{ source, broken, says string }{
		"a name it cannot read back": {`src/a\b.rs`, "", "backslash"},
		"a program that fails":       {"src/lib.rs", "cut", ""},
	} {
		t.Run(name, func(t *testing.T) {
			root, tools := t.TempDir(), smallPath(t, filepath.Join(t.TempDir(), "tools"))
			infratest.WriteText(t, filepath.Join(root, row.source), "one")
			if row.broken != "" {
				if err := os.Remove(filepath.Join(tools, row.broken)); err != nil {
					t.Fatal(err)
				}
				infratest.WriteFile(t, filepath.Join(tools, row.broken), []byte("#!/bin/sh\nexit 1\n"), 0o755)
			}
			script := filepath.Join(infratest.RepoRoot(t), ".github/actions/bake/compiled.sh")
			command := exec.CommandContext(t.Context(), "timeout", "20", "bash", script, "load", "a/check", filepath.Join(root, "target"), root)
			command.Env = append(os.Environ(), "KEROACK_KEPT="+t.TempDir(), "PATH="+tools+":/usr/bin")
			if out, err := command.CombinedOutput(); err == nil || !strings.Contains(string(out), row.says) || command.ProcessState.ExitCode() == 124 {
				t.Errorf("the check says %q, %v", out, err)
			}
		})
	}
}

func TestCompiledNeverFailsAPassedCheck(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target := filepath.Join(root, "target")
	infratest.WriteText(t, filepath.Join(target, "out"), "compiled")
	// The kept folder of this check cannot be made: a file has its name, as nothing can be made in a deleted one.
	infratest.WriteText(t, filepath.Join(kept, "a"), "")
	if out := compiled(t, kept, "save", "a/check", target); !strings.Contains(out, "could not keep") {
		t.Errorf("the check says %q", out)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Errorf("the builder still holds %v", entries)
	}
}

func TestCompiledKeepsForLaterChecksOnlyWhatMainPassed(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target, output := filepath.Join(root, "target"), filepath.Join(root, "target", "debug", "out")
	source := filepath.Join(root, "src", "lib.rs")
	infratest.WriteText(t, source, "one")
	infratest.WriteText(t, output, "left by a failed check")
	runs := func() int {
		entries, _ := os.ReadDir(filepath.Join(kept, "a", "check"))
		return len(entries)
	}
	during := 0
	// check is a check that compiles to content and, where it passes, keeps it.
	check := func(content string, passes bool, env ...string) (start string) {
		compiled(t, kept, "load", "a/check", target, append(env, root)...)
		during = runs()
		raw, _ := os.ReadFile(output)
		infratest.WriteText(t, output, content)
		if passes {
			compiled(t, kept, "save", "a/check", target, env...)
		}
		return string(raw)
	}

	if start := check("1", true); start != "" {
		t.Errorf("the first check starts from %q, want nothing", start)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Errorf("the builder still holds %v, which it would count as its own cache", entries)
	}
	if start := check("2", false); start != "1" {
		t.Errorf("a check starts from %q, want what the last one kept", start)
	}
	for _, content := range []string{"3", "4"} {
		if start := check(content, true); start == "2" {
			t.Error("a check starts from what a failed one compiled")
		}
	}
	// A name no check gave, such as a mount's own folder, is no run.
	if err := os.Mkdir(filepath.Join(kept, "a/check/9999999999999999999"), 0o755); err != nil {
		t.Fatal(err)
	}
	if start := check("4", true); start != "4" {
		t.Errorf("a check starts from %q beside an empty folder, want what the last one kept", start)
	}
	if err := os.Remove(filepath.Join(kept, "a/check/9999999999999999999")); err != nil {
		t.Fatal(err)
	}
	if runs() != 1 {
		t.Errorf("%d runs kept, want the newest alone: another costs the disk as much as the builder's own cache", runs())
	}
	if start := check("5", false, "KEROACK_FRESH=7"); start != "" {
		t.Errorf("a fresh check starts from %q, want nothing", start)
	}
	if check("5", true); during != 1 {
		t.Errorf("main's check compiles beside %d runs, want the last one alone: the disk needs the room", during)
	}

	// A pull request's builder offers the folder read-only, and a workstation's offers none.
	if err := os.Chmod(filepath.Join(kept, "a", "check"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(kept, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(kept, 0o755); _ = os.Chmod(filepath.Join(kept, "a", "check"), 0o755) })
	if start := check("6", true); start != "5" || runs() != 1 {
		t.Errorf("a reader starts from %q and leaves %d runs, want 5 and 1", start, runs())
	}
	absent := filepath.Join(root, "absent")
	compiled(t, absent, "load", "a/check", target, root)
	compiled(t, absent, "save", "a/check", target)
	if _, err := os.Stat(absent); err == nil {
		t.Error("a check made the folder its builder does not offer")
	}
}

func TestCompiledStartsFromAWholeRunWhileMainKeepsTheNext(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target, next := filepath.Join(root, "target"), filepath.Join(root, "next")
	tools := smallPath(t, kept+"-tools")
	copier, armed := filepath.Join(tools, "cp"), filepath.Join(tools, "armed")
	program, err := os.Readlink(copier)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(copier); err != nil {
		t.Fatal(err)
	}
	// Once armed, main's check keeps its run after half of the last one is copied: the rest is gone, and cp says nothing.
	script := filepath.Join(infratest.RepoRoot(t), ".github/actions/bake/compiled.sh")
	infratest.WriteText(t, copier, `#!/bin/bash
if mv "`+armed+`" "`+armed+`.used" 2> /dev/null; then
  bash "`+script+`" save a/check "`+next+`"
  echo old | tee "${@: -1}/first" > "${@: -1}/only-old"
  exit "$(cat "`+tools+`/result")"
fi
exec "`+program+`" "$@"
`)
	if err := os.Chmod(copier, 0o755); err != nil {
		t.Fatal(err)
	}
	compiled(t, kept, "load", "a/check", target, root)
	raw, err := os.ReadFile(filepath.Join(target, "system"))
	if err != nil {
		t.Fatal(err)
	}
	system := string(raw)
	infratest.WriteText(t, filepath.Join(target, "first"), "old")
	infratest.WriteText(t, filepath.Join(target, "second"), "old")
	compiled(t, kept, "save", "a/check", target)
	// cp may miss a file it had listed, or find a folder empty and say nothing.
	for _, result := range []string{"1", "0"} {
		infratest.WriteText(t, filepath.Join(tools, "result"), result)
		infratest.WriteText(t, armed, "")
		infratest.WriteText(t, filepath.Join(next, "first"), "new "+result)
		infratest.WriteText(t, filepath.Join(next, "second"), "new "+result)
		infratest.WriteText(t, filepath.Join(next, "system"), system)
		infratest.WriteText(t, filepath.Join(next, "sources"), "")
		compiled(t, kept, "load", "a/check", target, root)
		for _, name := range []string{"first", "second"} {
			if raw, _ := os.ReadFile(filepath.Join(target, name)); string(raw) != "new "+result {
				t.Errorf("%s holds %q, want the new run whole", name, raw)
			}
		}
		if _, err := os.Stat(filepath.Join(target, "only-old")); err == nil {
			t.Error("a file of the removed run is left among the new one's")
		}
	}
}

func TestCompiledHidesARunBeforeItsFilesGo(t *testing.T) {
	root, kept := t.TempDir(), t.TempDir()
	target := filepath.Join(root, "target")
	check := func() (runs []string) {
		infratest.WriteText(t, filepath.Join(target, "folder", "out"), "compiled")
		compiled(t, kept, "save", "a/check", target)
		runs, _ = filepath.Glob(filepath.Join(kept, "a/check/[0-9]*"))
		return runs
	}
	for _, run := range check() {
		infratest.WriteText(t, filepath.Join(run, "sources"), "")
		// Nothing deletes what this folder holds, as if the deletion took long.
		if err := os.Chmod(filepath.Join(run, "folder"), 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		left, _ := filepath.Glob(filepath.Join(kept, "a/check/*/folder"))
		for _, folder := range left {
			_ = os.Chmod(folder, 0o755)
		}
	})
	infratest.WriteText(t, filepath.Join(target, "sources"), "")
	if runs := check(); len(runs) != 1 {
		t.Errorf("checks still find %v, want the newest alone", runs)
	}
}

// compiled runs the script with the kept files in the folder kept.
func compiled(t *testing.T, kept, step, name, target string, more ...string) string {
	t.Helper()
	command := exec.Command("bash", filepath.Join(infratest.RepoRoot(t), ".github/actions/bake/compiled.sh"), step, name, target)
	command.Env = append(os.Environ(), "KEROACK_KEPT="+kept, "PATH="+smallPath(t, kept+"-tools"))
	for _, extra := range more {
		if strings.Contains(extra, "=") {
			command.Env = append(command.Env, extra)
		} else {
			command.Args = append(command.Args, extra)
		}
	}
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("compiled %s: %v\n%s", step, err, out)
	}
	return string(out)
}

// smallPath makes folder the one of the programs the script runs, since it reads every program on PATH.
func smallPath(t *testing.T, folder string) string {
	t.Helper()
	if os.Mkdir(folder, 0o755) != nil {
		return folder
	}
	for _, name := range strings.Fields("awk bash cat cp cut date find head mkdir mktemp mv rm sed sha256sum sort sync tail tee touch uniq xargs") {
		program, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(program, filepath.Join(folder, name)); err != nil {
			t.Fatal(err)
		}
	}
	return folder
}

// dated returns the sources under root dated after since.
func dated(t *testing.T, root string, since time.Time) (paths []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == "target" {
			return filepath.SkipDir
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().After(since) {
			rel, _ := filepath.Rel(root, path)
			paths = append(paths, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(paths)
	return paths
}

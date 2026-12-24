package workflowtest_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestMarkChangedDatesOnlyChangedPackagesNew(t *testing.T) {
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
		"a file outside every package removed": {func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, outside)); err != nil {
				t.Fatal(err)
			}
		}, []string{"Cargo.toml", "crates/a/Cargo.toml", "crates/a/inner/Cargo.toml", nested, a, "crates/b/Cargo.toml", b}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			kept := filepath.Join(root, "crates/target/kept")
			for _, path := range []string{"crates/a/Cargo.toml", a, "crates/a/inner/Cargo.toml", nested, "crates/b/Cargo.toml", b, outside, "crates/target/out"} {
				infratest.WriteFile(t, filepath.Join(root, path), []byte("[package] # "+path), 0o644)
			}
			infratest.WriteFile(t, filepath.Join(root, "Cargo.toml"), []byte("[workspace]"), 0o644)
			if first := markChanged(t, root, kept); len(first) != 8 {
				t.Fatalf("with nothing kept, new = %v, want every source", first)
			}
			row.change(t, root)
			got := markChanged(t, root, kept)
			slices.Sort(row.new)
			if !slices.Equal(got, row.new) {
				t.Errorf("new = %v, want %v", got, row.new)
			}
		})
	}
}

// markChanged runs the script and returns the sources it dated new.
func markChanged(t *testing.T, root, kept string) (paths []string) {
	t.Helper()
	script := filepath.Join(infratest.RepoRoot(t), ".github/actions/bake/mark-changed.sh")
	if out, err := exec.Command("sh", script, root, kept).CombinedOutput(); err != nil {
		t.Fatalf("mark-changed: %v\n%s", err, out)
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			if err == nil && entry.Name() == "target" {
				return filepath.SkipDir
			}
			return err
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().Unix() != 0 {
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

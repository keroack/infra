package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The symlink probe runs inside the checkout's scratch, on its filesystem, so a checkout whose
// parent is read-only passes it; it leaves no probe, removes a scratch directory it made, keeps
// one the checkout holds, and changes nothing Git sees.
func TestTheSymlinkProbeStaysInsideTheCheckout(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the superuser writes a read-only parent")
	}
	environment, err := gitEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	for name, held := range map[string]bool{"without scratch": false, "with scratch": true} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "checkout")
			if output, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			want := []string{".git"}
			if held {
				if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".cache/\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(root, ".cache", "kept"), 0o755); err != nil {
					t.Fatal(err)
				}
				if output, err := exec.Command("git", "-C", root, "add", ".gitignore").CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, output)
				}
				want = []string{".cache", ".git", ".gitignore"}
			}
			if err := os.Chmod(parent, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
			if err := preflightSymlinksWith(root, environment); err != nil {
				t.Fatalf("the probe refuses a checkout under a read-only parent: %v", err)
			}
			var names []string
			for _, dir := range []string{parent, root, filepath.Join(root, ".cache")} {
				entries, _ := os.ReadDir(dir)
				for _, entry := range entries {
					names = append(names, entry.Name())
				}
			}
			if held {
				want = append(want, "kept")
			}
			if want = append([]string{"checkout"}, want...); !slices.Equal(names, want) {
				t.Errorf("the probe leaves %v, want %v", names, want)
			}
			if status, err := exec.Command("git", "-C", root, "status", "--porcelain").CombinedOutput(); err != nil || len(status) > 0 && !held ||
				held && string(status) != "A  .gitignore\n" {
				t.Errorf("git status after the probe: %q, %v", status, err)
			}
		})
	}
}

// The probe refuses a .cache that is a link, which would carry it out of the checkout and onto
// another filesystem, and writes nothing where it leads.
func TestTheSymlinkProbeRefusesALinkedScratch(t *testing.T) {
	environment, err := gitEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, outside := filepath.Join(dir, "checkout"), filepath.Join(dir, "outside")
	if output, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".cache")); err != nil {
		t.Fatal(err)
	}
	if err := preflightSymlinksWith(root, environment); err == nil || !strings.Contains(err.Error(), ".cache") {
		t.Errorf("the probe accepts a linked scratch: %v", err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) > 0 {
		t.Errorf("the probe wrote where the link leads: %v %v", entries, err)
	}
	if target, err := os.Readlink(filepath.Join(root, ".cache")); err != nil || target != outside {
		t.Errorf("the probe changed the link: %q %v", target, err)
	}
}

// A .cache the probe made and another writer replaced while it ran is the other writer's: the
// probe leaves it in place.
func TestTheSymlinkProbeKeepsAScratchReplacedWhileItRan(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, tools := filepath.Join(dir, "checkout"), filepath.Join(dir, "tools")
	if output, err := exec.Command(git, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	// The other writer moves the probe's .cache aside and puts an empty one of its own there.
	script := "#!/bin/sh\n\"$PROBE_REAL_GIT\" \"$@\"\nstatus=$?\n" +
		"case \"$*\" in *checkout-index*) mv \"$PROBE_ROOT/.cache\" \"$PROBE_ROOT/.cache-moved\" && mkdir \"$PROBE_ROOT/.cache\" ;; esac\n" +
		"exit \"$status\"\n"
	if err := os.WriteFile(filepath.Join(tools, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROBE_REAL_GIT", git)
	t.Setenv("PROBE_ROOT", root)
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	environment, err := gitEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if err := preflightSymlinksWith(root, environment); err == nil {
		t.Error("the probe passed though its scratch was replaced")
	}
	if info, err := os.Lstat(filepath.Join(root, ".cache")); err != nil || !info.IsDir() {
		t.Errorf("the probe removed the other writer's .cache: %v", err)
	}
}

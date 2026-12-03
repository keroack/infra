package config

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares got, with the test's directories spelled as placeholders, to testdata/name.
func golden(t *testing.T, name, got string, placeholders map[string]string) {
	t.Helper()
	for placeholder, path := range placeholders {
		got = strings.ReplaceAll(got, path, placeholder)
	}
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil || string(want) != got {
		t.Fatalf("%s differs; rerun with -update and review the diff:\n%s", file, got)
	}
}

// Each entry that stands alone (an archive, a bytecode file, an impact map, a ruff entry, an
// engine build) ages out by access time past its family's max-age where the user's
// systemd-tmpfiles runs; nothing that only works whole (hook environments, toolchain or package
// roots, act's folders, an extracted Go) has a rule.
func TestApplyTmpfilesAgesWhatStandsAlone(t *testing.T) {
	for _, row := range []struct{ name, target, golden string }{
		{"defaults", "linux-x64", "tmpfiles/defaults.conf"},
		{"configured", "linux-arm64", "tmpfiles/configured.conf"},
		{"macos", "macos-arm64", ""},
		{"windows", "windows-x64", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			cache := filepath.Join(t.TempDir(), "cache with spaces")
			engines := filepath.Join(t.TempDir(), "engines")
			facts := Facts{Platform: row.target, Home: t.TempDir(), XDGConfigHome: t.TempDir(), LocalAppData: `C:\local`, ProgramData: `C:\program`, Checkouts: []string{},
				Getenv: func(name string) string { return map[string]string{"KEROACK_ENGINE_CACHE": engines}[name] }}
			sets := []string{"cache.root=" + cache}
			if row.name == "configured" {
				sets = append(sets, "cache.ruff.max-age=", "cache.impact.max-age=3d", "cache.downloads.path="+cache+"/archives")
			}
			if row.golden == "" {
				sets = nil
			}
			cfg, err := Load(facts, sets)
			if err != nil {
				t.Fatal(err)
			}
			path, err := cfg.ApplyTmpfiles(Locations{})
			if err != nil {
				t.Fatal(err)
			}
			if row.golden == "" {
				if path != "" {
					t.Fatalf("wrote %s", path)
				}
				return
			}
			data, err := os.ReadFile(path)
			if err != nil || path != filepath.Join(facts.XDGConfigHome, "user-tmpfiles.d", "keroack-cache.conf") {
				t.Fatalf("tmpfiles = %q, %v", path, err)
			}
			golden(t, row.golden, string(data), map[string]string{"$CACHE": cache, "$ENGINES": engines})
		})
	}
}

// systemd-tmpfiles itself reads the rules: a clean removes the stand-alone entries past their age
// and leaves what only works whole, an extracted Go beside the engines included.
func TestHostSystemdTmpfilesCleansOnlyWhatStandsAlone(t *testing.T) {
	tmpfiles, err := exec.LookPath("systemd-tmpfiles")
	if err != nil {
		t.Skip("no systemd-tmpfiles")
	}
	if help, _ := exec.Command(tmpfiles, "--help").Output(); !strings.Contains(string(help), "--dry-run") {
		t.Skip("systemd-tmpfiles has no --dry-run")
	}
	home := t.TempDir()
	cache := filepath.Join(home, "cache")
	cfg, err := Load(Facts{Platform: "linux-x64", Home: home, XDGConfigHome: filepath.Join(home, "config"), Checkouts: []string{}}, []string{"cache.root=" + cache})
	if err != nil {
		t.Fatal(err)
	}
	aged := []string{"infra/go-linux-x64-" + strings.Repeat("a", 64), "infra/apt-archives/tool.deb", "infra/python-bytecode/3.14.9/srv/m.cpython-314.pyc",
		"ruff/0.17.2/123", "impact/demo/" + strings.Repeat("b", 40) + "/map-2.json", "generated/python-bytecode/srv/m.cpython-314.pyc",
		"cargo-build/ab/cdef/debug/lib.rlib", "engine/" + strings.Repeat("c", 64) + "/keroack-provision"}
	kept := []string{"engine/go-" + strings.Repeat("d", 64) + "/go/bin/go", "pre-commit/repo123/setup.py", "toolchains/runner/" + strings.Repeat("e", 16) + "/state/receipt",
		"act/servers/k1/repository", "uv/wheels-v6/w", "go-mod/cache/download/x"}
	for _, entry := range slices.Concat(aged, kept) {
		write(t, filepath.Join(cache, entry), "x")
	}
	path, err := cfg.ApplyTmpfiles(Locations{})
	if err != nil {
		t.Fatal(err)
	}
	// Entries are as old as their status change, which a test cannot backdate: every rule's age
	// becomes 0 (clean whatever is there), so the rules' paths alone select what goes.
	rules, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	unaged := regexp.MustCompile(`(?m) [0-9]+[smhd]$`).ReplaceAll(rules, []byte(" 0"))
	if err := os.WriteFile(path, unaged, 0o644); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(tmpfiles, "--user", "--clean", "--dry-run", path)
	command.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_CACHE_HOME="+cache,
		"XDG_STATE_HOME="+filepath.Join(home, "state"), "XDG_RUNTIME_DIR="+filepath.Join(home, "run"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("systemd-tmpfiles: %v\n%s", err, output)
	}
	stays := slices.DeleteFunc(slices.Clone(aged), func(entry string) bool {
		return strings.Contains(string(output), `Would remove "`+filepath.Join(cache, entry)+`"`)
	})
	goes := slices.DeleteFunc(slices.Clone(kept), func(entry string) bool { return !strings.Contains(string(output), filepath.Join(cache, entry)) })
	if len(stays)+len(goes) > 0 {
		t.Errorf("stays %v; goes %v:\n%s", stays, goes, output)
	}
}

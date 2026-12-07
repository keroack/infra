package main_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

const (
	prepPyNoTests = " || [ $? -eq 5 ]"
	prepPyFile    = "tests/test_a.py"
	prepPyModule  = `import json, os, sys


def edge():
    pass


def pytest():
    with open(os.environ["PREPARED_PYTEST_CALLS"], "a", encoding="utf-8") as calls:
        calls.write(json.dumps(sys.argv[1:]) + "\n")
    sys.exit(int(os.environ["PREPARED_PYTEST_STATUS"]))
`
)

type prepPyCommand struct {
	id        string
	toolchain string
	mode      string
	command   string
}

type prepPyRegistry struct {
	Toolchains map[string]struct {
		Tests struct {
			Run    string `toml:"run"`
			Reruns string `toml:"reruns"`
		} `toml:"tests"`
		Quality struct {
			Tests []string `toml:"tests"`
		} `toml:"quality"`
		Lane struct {
			Tests []string `toml:"tests"`
		} `toml:"lane"`
		Modes map[string]struct {
			Tests []string `toml:"tests"`
		} `toml:"modes"`
	} `toml:"toolchains"`
}

func prepPyCommands(t testing.TB) []prepPyCommand {
	t.Helper()
	reg := infratest.ReadTOML[prepPyRegistry](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	names := make([]string, 0, len(reg.Toolchains))
	for name := range reg.Toolchains {
		names = append(names, name)
	}
	slices.Sort(names)

	var commands []prepPyCommand
	for _, name := range names {
		tc := reg.Toolchains[name]
		if !strings.HasPrefix(tc.Tests.Run, "uv run") {
			continue
		}
		commands = append(commands, prepPyCommand{
			id:        name + "-run",
			toolchain: name,
			mode:      "",
			command:   strings.ReplaceAll(tc.Tests.Run, "{files}", prepPyFile),
		})
		type tableSpec struct {
			table string
			mode  string
			tests []string
		}
		tables := []tableSpec{
			{table: "quality", mode: "light", tests: tc.Quality.Tests},
			{table: "lane", mode: "light", tests: tc.Lane.Tests},
		}
		modeNames := make([]string, 0, len(tc.Modes))
		for m := range tc.Modes {
			modeNames = append(modeNames, m)
		}
		slices.Sort(modeNames)
		for _, m := range modeNames {
			tables = append(tables, tableSpec{
				table: "modes." + m,
				mode:  m,
				tests: tc.Modes[m].Tests,
			})
		}
		for _, tbl := range tables {
			for _, testCmd := range tbl.tests {
				expanded := strings.ReplaceAll(strings.ReplaceAll(testCmd, "{selected}", ""), "{reruns}", tc.Tests.Reruns)
				commands = append(commands, prepPyCommand{
					id:        name + "-" + tbl.table,
					toolchain: name,
					mode:      tbl.mode,
					command:   expanded,
				})
			}
		}
	}
	return commands
}

func prepPyPython(t testing.TB) string {
	t.Helper()
	for _, name := range []string{"python3.14", "python3", "python"} {
		if path, err := exec.LookPath(name); err == nil && path != "" {
			return path
		}
	}
	t.Skip("python is not installed")
	return ""
}

func prepPyBuildWheel(t testing.TB, dir string) string {
	t.Helper()
	files := []struct {
		name string
		text string
	}{
		{"prepared_tools.py", prepPyModule},
		{"prepared_tools-0.1.0.dist-info/METADATA", "Metadata-Version: 2.1\nName: prepared-tools\nVersion: 0.1.0\n"},
		{"prepared_tools-0.1.0.dist-info/WHEEL", "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n"},
		{"prepared_tools-0.1.0.dist-info/entry_points.txt", "[console_scripts]\nedge = prepared_tools:edge\npytest = prepared_tools:pytest\n"},
	}
	var record []string
	entries := make([]infratest.ArchiveEntry, 0, len(files)+1)
	for _, f := range files {
		sum := sha256.Sum256([]byte(f.text))
		digest := base64.RawURLEncoding.EncodeToString(sum[:])
		record = append(record, fmt.Sprintf("%s,sha256=%s,%d", f.name, digest, len(f.text)))
		entries = append(entries, infratest.ArchiveEntry{Name: f.name, Content: f.text})
	}
	record = append(record, "prepared_tools-0.1.0.dist-info/RECORD,,")
	entries = append(entries, infratest.ArchiveEntry{
		Name:    "prepared_tools-0.1.0.dist-info/RECORD",
		Content: strings.Join(record, "\n") + "\n",
	})
	wheel := filepath.Join(dir, "prepared_tools-0.1.0-py3-none-any.whl")
	infratest.WriteZip(t, wheel, entries...)
	return wheel
}

func prepPyFileURI(path string) string {
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func prepPySnapshot(t testing.TB, environment string) map[string]os.FileInfo {
	t.Helper()
	snap := map[string]os.FileInfo{}
	err := filepath.WalkDir(environment, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == environment {
			return nil
		}
		rel, err := filepath.Rel(environment, p)
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		snap[filepath.ToSlash(rel)] = info
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", environment, err)
	}
	return snap
}

func prepPyAssertSnapshotsEqual(t testing.TB, before, after map[string]os.FileInfo) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("environment entry count changed: before=%d after=%d", len(before), len(after))
	}
	for rel, bInfo := range before {
		aInfo, ok := after[rel]
		if !ok {
			t.Fatalf("environment path removed: %s", rel)
		}
		if !os.SameFile(bInfo, aInfo) || !bInfo.ModTime().Equal(aInfo.ModTime()) || bInfo.Size() != aInfo.Size() {
			t.Fatalf("environment path modified: %s (before mtime=%v size=%d; after mtime=%v size=%d)",
				rel, bInfo.ModTime(), bInfo.Size(), aInfo.ModTime(), aInfo.Size())
		}
	}
}

func TestHeavyPrepPyTestCommandRunsPreparedEnvironmentWithoutReinstalling(t *testing.T) {
	bash := infratest.RequireBash(t)
	if _, err := exec.LookPath("uv"); err != nil {
		t.Skip("needs Bash and uv")
	}
	python := prepPyPython(t)
	commands := prepPyCommands(t)
	if len(commands) == 0 {
		t.Fatalf("expected Python test commands from registry.toml")
	}

	for _, tc := range commands {
		t.Run(tc.id, func(t *testing.T) {
			tmpDir := t.TempDir()
			project := filepath.Join(tmpDir, "project")
			environment := filepath.Join(tmpDir, "environment")
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", project, err)
			}
			wheel := prepPyBuildWheel(t, tmpDir)
			pyproject := fmt.Sprintf(
				"[project]\nname = \"prepared\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12\"\n"+
					"dependencies = [\"prepared-tools @ %s\"]\n"+
					"[tool.uv]\npackage = false\nreinstall-package = [\"prepared-tools\"]\n",
				prepPyFileURI(wheel),
			)
			infratest.WriteText(t, filepath.Join(project, "pyproject.toml"), pyproject)

			variables := map[string]string{}
			for k, v := range infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ())) {
				if strings.HasPrefix(k, "UV_") || strings.HasPrefix(k, "VIRTUAL_ENV") ||
					strings.HasPrefix(k, "KEROACK_") || strings.HasPrefix(k, "PYTEST_") {
					continue
				}
				variables[k] = v
			}
			if cache := os.Getenv("UV_CACHE_DIR"); cache != "" {
				variables["UV_CACHE_DIR"] = cache
			}
			callsDir := filepath.Join(tmpDir, "calls")
			if err := os.MkdirAll(callsDir, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", callsDir, err)
			}
			calls := filepath.Join(callsDir, "calls.jsonl")
			status := "0"
			if strings.HasSuffix(tc.command, prepPyNoTests) {
				status = "5"
			}
			variables["UV_PROJECT_ENVIRONMENT"] = environment
			variables["UV_PYTHON"] = python
			variables["UV_PYTHON_DOWNLOADS"] = "never"
			// A confined lane's environment is read-only, where Python writes no bytecode either.
			variables["PYTHONDONTWRITEBYTECODE"] = "1"
			variables["PREPARED_PYTEST_CALLS"] = calls
			variables["PREPARED_PYTEST_STATUS"] = status

			for _, prepArgs := range [][]string{
				{"lock", "--offline"},
				{"sync", "--locked", "--offline"},
			} {
				infratest.RunCmd(t, infratest.CmdOptions{Dir: project, FullEnv: variables}, "uv", prepArgs...)
			}

			prepared := prepPySnapshot(t, environment)
			hasEdge := false
			for rel := range prepared {
				base := filepath.Base(rel)
				stem := strings.TrimSuffix(base, filepath.Ext(base))
				if runtime.GOOS == "windows" {
					stem = strings.ToLower(stem)
				}
				if stem == "edge" {
					hasEdge = true
					break
				}
			}
			if !hasEdge {
				t.Fatalf("expected 'edge' console script in prepared environment")
			}

			var argv []string
			if tc.mode != "" {
				argv = append(argv, infratest.LaneConfinement(t, tc.toolchain, tc.mode, project, variables, callsDir)...)
			}
			argv = append(argv, bash, "-euo", "pipefail", "-c", tc.command)
			result := infratest.TryCmd(t, infratest.CmdOptions{Dir: project, FullEnv: variables}, argv[0], argv[1:]...)
			if result.ExitCode != 0 {
				t.Fatalf("command %q failed (exit %d):\nstdout:\n%s\nstderr:\n%s", tc.command, result.ExitCode, result.Stdout, result.Stderr)
			}
			if strings.Contains(result.Stderr, "Uninstalled") {
				t.Fatalf("unexpected reinstall (Uninstalled) in stderr:\n%s", result.Stderr)
			}
			if strings.Contains(result.Stderr, "Installed") {
				t.Fatalf("unexpected reinstall (Installed) in stderr:\n%s", result.Stderr)
			}
			prepPyAssertSnapshotsEqual(t, prepared, prepPySnapshot(t, environment))

			lines := strings.Split(strings.TrimRight(infratest.ReadText(t, calls), "\r\n"), "\n")
			if len(lines) != 1 {
				t.Fatalf("expected 1 pytest invocation, got %d: %v", len(lines), lines)
			}
			var arguments []string
			if err := json.Unmarshal([]byte(lines[0]), &arguments); err != nil {
				t.Fatalf("parse pytest args %q: %v", lines[0], err)
			}
			if !slices.Contains(arguments, "no:cacheprovider") {
				t.Fatalf("expected 'no:cacheprovider' in pytest arguments %v", arguments)
			}
		})
	}
}

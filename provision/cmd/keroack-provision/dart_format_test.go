package main_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func dartFmtPreCommit(t testing.TB) string {
	t.Helper()
	venvRel := filepath.Join(".venv", "bin", "pre-commit")
	if runtime.GOOS == "windows" {
		venvRel = filepath.Join(".venv", "Scripts", "pre-commit.exe")
	}
	if candidate := infratest.RepoPath(t, venvRel); candidate != "" {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if path, err := exec.LookPath("pre-commit"); err == nil && path != "" {
		return path
	}
	return infratest.RequireExecutable(t, "pre-commit", "pre-commit is not installed")
}

func dartFmtFormatHook(t testing.TB, toolchain string) string {
	t.Helper()
	source := infratest.ReadText(t, infratest.RenderedPreCommit(t, toolchain))
	const needle = "      - id: dart-format\n"
	start := strings.Index(source, needle)
	if start < 0 {
		t.Fatalf("rendered %s pre-commit missing dart-format hook", toolchain)
	}
	rest := source[start+1:]
	relEnd := strings.Index(rest, "      - id: ")
	if relEnd < 0 {
		t.Fatalf("rendered %s pre-commit missing hook following dart-format", toolchain)
	}
	return source[start : start+1+relEnd]
}

type dartFmtRepo struct {
	root       string
	capture    string
	env        map[string]string
	ownedNames []string
}

func dartFmtSetupRepo(t testing.TB, toolchain string, owned bool) dartFmtRepo {
	t.Helper()
	jqPath := infratest.RequireExecutable(t, "jq", "jq is required for dart format fake stub")
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "formatter project with spaces")
	files := map[string]string{
		".pre-commit-config.yaml":                 "repos:\n  - repo: local\n    hooks:\n" + dartFmtFormatHook(t, toolchain),
		"README.md":                               "Fixture.\n",
		"third_party/root.dart":                   "UNFORMATTED upstream\n",
		"packages/nested/third_party/vendor.dart": "UNFORMATTED nested upstream\n",
	}
	var ownedNames []string
	if owned {
		ownedNames = []string{
			"lib/owned file.dart",
			"packages/app/lib/owned.dart",
			"third_partyish/owned.dart",
		}
		for _, name := range ownedNames {
			files[name] = "void main() {}\n"
		}
	}
	files["third_party/keroack/infra/tools/cmd/project/run-sdk.sh"] = infratest.ReadText(
		t, infratest.RepoPath(t, "tools", "cmd", "project", "run-sdk.sh"),
	)
	infratest.InitGitRepo(t, root, files)

	dependency := filepath.Join(tmpDir, "dependency source")
	infratest.InitGitRepo(t, dependency, map[string]string{
		"upstream.dart": "UNFORMATTED submodule upstream\n",
	})
	infratest.Git(t, root, "submodule", "add", dependency, "third_party/initialized module")
	if runtime.GOOS != "windows" {
		if err := os.Symlink("third_party/root.dart", filepath.Join(root, "linked.dart")); err != nil {
			t.Fatalf("symlink linked.dart: %v", err)
		}
		infratest.Git(t, root, "add", "linked.dart")
	}
	infratest.WriteText(t, filepath.Join(root, "untracked.dart"), "UNFORMATTED untracked\n")

	binaries := filepath.Join(tmpDir, "fake dart tools")
	if err := os.MkdirAll(binaries, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", binaries, err)
	}
	capture := filepath.Join(tmpDir, "dart invocation.jsonl")
	stubScript := fmt.Sprintf(`#!/bin/bash
set -euo pipefail
%s -nc '$ARGS.positional' --args -- "$@" >> "$DART_CAPTURE"
if [[ "${1:-}" != "format" || "${2:-}" != "--output=none" || "${3:-}" != "--set-exit-if-changed" ]]; then
  exit 91
fi
shift 3
has_dot=0
for name in "$@"; do
  if [[ "$name" == "." ]]; then
    has_dot=1
    break
  fi
done
if [[ "$has_dot" -eq 1 ]]; then
  if find . -name '*.dart' -type f -exec grep -q "UNFORMATTED" {} + 2>/dev/null; then
    exit 1
  fi
  exit 0
fi
for name in "$@"; do
  if grep -q "UNFORMATTED" -- "$name"; then
    exit 1
  fi
done
exit 0
`, infratest.ShellQuote(jqPath))
	infratest.WriteStub(t, binaries, "dart", stubScript)

	env := map[string]string{
		"PATH":            binaries + string(os.PathListSeparator) + os.Getenv("PATH"),
		"PRE_COMMIT_HOME": filepath.Join(tmpDir, "precommit home"),
		"DART_CAPTURE":    capture,
	}
	return dartFmtRepo{
		root:       root,
		capture:    capture,
		env:        env,
		ownedNames: ownedNames,
	}
}

func dartFmtRunHook(t testing.TB, root string, env map[string]string) infratest.CmdResult {
	t.Helper()
	preCommit := dartFmtPreCommit(t)
	return infratest.TryCmd(t, infratest.CmdOptions{
		Dir: root,
		Env: env,
	}, preCommit, "run", "dart-format", "--all-files")
}

func TestHeavyDartFmtPassesOnlyOwnedTrackedFilesAndPreservesFailure(t *testing.T) {
	for _, toolchain := range []string{"dart", "flutter"} {
		t.Run(toolchain, func(t *testing.T) {
			repo := dartFmtSetupRepo(t, toolchain, true)
			upstreamPaths := []string{
				filepath.Join(repo.root, "third_party", "root.dart"),
				filepath.Join(repo.root, "packages", "nested", "third_party", "vendor.dart"),
				filepath.Join(repo.root, "third_party", "initialized module", "upstream.dart"),
			}
			upstream := make(map[string][]byte, len(upstreamPaths))
			for _, p := range upstreamPaths {
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("read upstream %s: %v", p, err)
				}
				upstream[p] = data
			}

			result := dartFmtRunHook(t, repo.root, repo.env)
			if result.ExitCode != 0 {
				t.Fatalf("expected dart-format pass, got exit %d:\n%s%s", result.ExitCode, result.Stdout, result.Stderr)
			}

			lines := strings.Split(strings.TrimRight(infratest.ReadText(t, repo.capture), "\r\n"), "\n")
			var calls [][]string
			var filenames []string
			wantPrefix := []string{"format", "--output=none", "--set-exit-if-changed"}
			for _, line := range lines {
				if strings.TrimSpace(line) == "" {
					continue
				}
				var call []string
				if err := json.Unmarshal([]byte(line), &call); err != nil {
					t.Fatalf("parse captured dart call %q: %v", line, err)
				}
				calls = append(calls, call)
				if len(call) < 3 || !slices.Equal(call[:3], wantPrefix) {
					t.Fatalf("unexpected dart call prefix: %v", call)
				}
				filenames = append(filenames, call[3:]...)
			}
			if len(calls) == 0 {
				t.Fatalf("expected at least one dart format invocation")
			}
			slices.Sort(filenames)
			wantOwned := slices.Clone(repo.ownedNames)
			slices.Sort(wantOwned)
			if !slices.Equal(filenames, wantOwned) {
				t.Fatalf("formatted filenames = %v, want %v", filenames, wantOwned)
			}
			for p, wantBytes := range upstream {
				gotBytes, err := os.ReadFile(p)
				if err != nil || !bytes.Equal(gotBytes, wantBytes) {
					t.Fatalf("upstream file %s was modified (err=%v)", p, err)
				}
			}

			badFile := filepath.Join(repo.root, filepath.FromSlash(repo.ownedNames[0]))
			infratest.WriteText(t, badFile, "UNFORMATTED owned\n")
			failed := dartFmtRunHook(t, repo.root, repo.env)
			if failed.ExitCode != 1 {
				t.Fatalf("expected exit 1 on unformatted owned file, got %d:\n%s%s", failed.ExitCode, failed.Stdout, failed.Stderr)
			}
			if !strings.Contains(failed.Stdout, "Failed") {
				t.Fatalf("expected 'Failed' in stdout:\n%s", failed.Stdout)
			}
			if got := infratest.ReadText(t, badFile); got != "UNFORMATTED owned\n" {
				t.Fatalf("badFile was rewritten: %q", got)
			}
			for p, wantBytes := range upstream {
				gotBytes, err := os.ReadFile(p)
				if err != nil || !bytes.Equal(gotBytes, wantBytes) {
					t.Fatalf("upstream file %s was modified after failure (err=%v)", p, err)
				}
			}
		})
	}
}

func TestHeavyDartFmtSkipsWhenOnlyUpstreamDartIsTracked(t *testing.T) {
	for _, toolchain := range []string{"dart", "flutter"} {
		t.Run(toolchain, func(t *testing.T) {
			repo := dartFmtSetupRepo(t, toolchain, false)
			result := dartFmtRunHook(t, repo.root, repo.env)
			if result.ExitCode != 0 {
				t.Fatalf("expected skip with exit 0, got %d:\n%s%s", result.ExitCode, result.Stdout, result.Stderr)
			}
			if !strings.Contains(result.Stdout, "(no files to check)") {
				t.Fatalf("expected '(no files to check)' in stdout:\n%s", result.Stdout)
			}
			if _, err := os.Stat(repo.capture); !os.IsNotExist(err) {
				t.Fatalf("expected fake dart not to be invoked, but %s exists (err=%v)", repo.capture, err)
			}
		})
	}
}

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const refreshNativeGap = "# Native gap: direnv needs a sourceable bridge to the engine's environment and watch records.\n"
const refreshLegacyEnvrc = "# Keroack's environment, from the pinned Infra's direnv library (Infra's\n# docs/consumer-contract.md); project lines may follow this block.\nstub\nunset keroack\n"

const refreshRegistry = `shared = ["common", "binary", ".pre-commit-config.yaml"]
[stages]
candidate = "mapped"
landing = "mapped"
weekly = "full"
release = "full"
grant = "full"
[[pin-reach]]
reach = "suites"
modes = ["light"]
paths = ["**"]
[env.linux]
[project]
layers = ["base"]
stubs = ["setup.sh", ".envrc", "AGENTS.md"]
[project.quality]
host = "linux"
name = "Quality"
runner = "ubuntu-24.04"
timeout = 1
commands = ["false"]
[[modes]]
name = "light"
triggers = ["candidate"]
blocking = true
[toolchains.demo]
markers = [{ file = "demo.toml" }]
validation = ["scaffold/agents/demo.md"]
layers = ["toolchain/demo"]
pre-commit = ["python"]
shared = { "explicit" = "root/explicit" }
requires = ["application.lock"]
[toolchains.demo.tests]
tests = ["tests/*"]
code = ["src/*"]
run = "false"
[starters.demo]
toolchain = "demo"
layers = ["starter/demo"]
[toolchains.alpha]
markers = [{ file = "alpha.toml" }]
validation = ["scaffold/agents/alpha.md"]
layers = ["toolchain/alpha"]
shared = { "explicit" = "alpha/explicit", "component" = "alpha/component" }
pre-commit = ["go"]
[toolchains.alpha.lane]
host = "linux"
name = "Quality"
runner = "ubuntu-24.04"
timeout = 1
commands = ["false"]
[toolchains.zeta]
markers = [{ file = "zeta.toml" }]
validation = ["scaffold/agents/zeta.md"]
layers = ["toolchain/zeta"]
shared = { "component" = "zeta/component" }
pre-commit = ["python", "rust"]
[toolchains.zeta.lane]
host = "linux"
name = "Quality"
runner = "ubuntu-24.04"
timeout = 1
commands = ["false"]
`

func refreshWrite(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func refreshGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.test"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func refreshRun(t *testing.T, infra, root string, extra ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	args := append([]string{"project", "refresh", "--root", root, "--check"}, extra...)
	status := RunWith(args, &out, &stderr, Options{RepositoryRoot: infra})
	return status, out.String(), stderr.String()
}

func refreshSources(t *testing.T, infra string) {
	t.Helper()
	for name, text := range map[string]string{
		"scaffold/templates/registry.toml":                   refreshRegistry,
		"scaffold/templates/base/binary":                     "\x00\xff\r\n",
		"scaffold/templates/toolchain/alpha/common":          "component layers must not overlay root\n",
		"scaffold/templates/toolchain/zeta/common":           "component layers must not overlay root\n",
		"scaffold/templates/base/common":                     "base\n",
		"scaffold/templates/toolchain/demo/common":           "last\r\nno final newline",
		"scaffold/templates/base/setup.sh":                   "stub\n",
		"scaffold/templates/base/.envrc":                     refreshNativeGap + refreshLegacyEnvrc,
		"scaffold/templates/root/explicit":                   "root explicit\n",
		"scaffold/templates/alpha/explicit":                  "wrong explicit\n",
		"scaffold/templates/alpha/component":                 "first component\n",
		"scaffold/templates/zeta/component":                  "wrong component\n",
		"scaffold/templates/toolchain/demo/application.lock": "once owned\n",
		"scaffold/agents/base.md":                            "base\n\n",
		"scaffold/agents/demo.md":                            "demo\n",
		"scaffold/agents/alpha.md":                           "alpha\n",
		"scaffold/agents/zeta.md":                            "zeta\n",
		"scaffold/pre-commit/base.yaml":                      "repos:\n  - repo: {infra}/base\n    exclude: '{links}'\n            {verbatim}\n",
		"scaffold/pre-commit/python.yaml":                    "# python\nrepos:\n  - repo: {infra}/python\n",
		"scaffold/pre-commit/go.yaml":                        "# go\nrepos:\n  - repo: {infra}/go\n",
		"scaffold/pre-commit/rust.yaml":                      "# rust\nrepos:\n  - repo: {infra}/rust\n",
	} {
		refreshWrite(t, infra, name, text)
	}
}

func refreshOutputs(t *testing.T, root string, own bool) {
	t.Helper()
	prefix, links := "third_party/keroack/infra/", `\.claude/CLAUDE\.md|\.(claude|agents|qwen)/(rules/[^/]+\.md|skills/[^/]+)`
	if own {
		prefix, links = "", `\.claude/CLAUDE\.md|\.(claude|agents)/skills/[^/]+|\.(claude|qwen)/rules/[^/]+\.md`
	}
	for name, text := range map[string]string{
		".keroack/project.toml": "[project]\nschema = 1\nname = \"demo\"\nverbatim = [\"original.txt\"]\n[components.z]\npath = \"zeta.toml\"\n[components.a]\npath = \"alpha.toml\"\n",
		"demo.toml":             "", "alpha.toml": "", "zeta.toml": "",
		".keroack/agents.md":      "## Project\n\nOwn instructions.\n",
		"original.txt":            "untouched",
		"binary":                  "\x00\xff\r\n",
		"common":                  "last\r\nno final newline",
		"explicit":                "root explicit\n",
		"component":               "first component\n",
		"AGENTS.md":               "<!-- Rendered by Infra. Put project instructions in .keroack/agents.md, then run `bash setup.sh refresh`. -->\n\nbase\n\n## Validation\n\ndemo\n\nalpha\n\nzeta\n\n## Project\n\nOwn instructions.\n",
		".pre-commit-config.yaml": "# Infra renders this file from its pre-commit layers (base, python, go, rust);\n# `bash setup.sh refresh` rewrites it, so changes belong in Infra.\nrepos:\n  - repo: " + prefix + "base\n    exclude: '" + links + "'\n            original\\.txt|\n\n  - repo: " + prefix + "python\n\n  - repo: " + prefix + "go\n\n  - repo: " + prefix + "rust\n",
	} {
		refreshWrite(t, root, name, text)
	}
	if !own {
		refreshWrite(t, root, "setup.sh", "stub\n")
		refreshWrite(t, root, ".envrc", refreshNativeGap+refreshLegacyEnvrc+"\nproject suffix\r\n")
	}
}

func refreshConsumer(t *testing.T) (string, string) {
	t.Helper()
	upstream := t.TempDir()
	refreshSources(t, upstream)
	refreshGit(t, upstream, "init", "-q")
	refreshGit(t, upstream, "add", ".")
	refreshGit(t, upstream, "update-index", "--chmod=+x", "scaffold/templates/base/setup.sh")
	refreshGit(t, upstream, "commit", "-qm", "source")
	root := t.TempDir()
	refreshOutputs(t, root, false)
	refreshGit(t, root, "init", "-q")
	refreshGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", "keroack/infra", "--", upstream, "third_party/keroack/infra")
	infra := filepath.Join(root, "third_party/keroack/infra")
	refreshWrite(t, root, ".gitmodules", "[submodule \"keroack/infra\"]\npath = third_party/keroack/infra\nurl = https://github.com/keroack/infra.git\n")
	refreshGit(t, root, "add", ".keroack", ".gitmodules", "original.txt", "demo.toml", "alpha.toml", "zeta.toml")

	if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../AGENTS.md", filepath.Join(root, ".claude/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	refreshGit(t, root, "add", ".claude/CLAUDE.md")
	return root, infra
}

func TestContractProjectRefreshChecksOnePinnedCatalogWithoutPlanningOrWriting(t *testing.T) {
	root, infra := refreshConsumer(t)
	store := refreshGit(t, infra, "rev-parse", "--absolute-git-dir")
	index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 || out != "" || stderr != "" {
		t.Fatalf("clean pinned catalog: %d %s %s", status, out, stderr)
	}
	// All input classes are selected from the recorded commit while dirty source files fail check.
	refreshWrite(t, infra, "scaffold/templates/registry.toml", "corrupt registry")
	override := t.TempDir()
	refreshWrite(t, override, "registry.toml", refreshRegistry)
	for operation, name := range map[string]string{"agents": "AGENTS.md", "pre-commit": ".pre-commit-config.yaml"} {
		var out, stderr bytes.Buffer
		status := RunWith([]string{"project", operation, "--root", root, "--registry", filepath.Join(override, "registry.toml")}, &out, &stderr, Options{RepositoryRoot: infra})
		want, err := os.ReadFile(filepath.Join(root, name))
		if status != 0 || err != nil || !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("raw %s registry override: %d %q %s, %v", operation, status, out.String(), stderr.String(), err)
		}
	}
	refreshGit(t, infra, "checkout", "--", "scaffold/templates/registry.toml")
	// Ignored files in the submodule remain allowed and do not override committed templates.
	refreshWrite(t, store, "info/exclude", "scaffold/templates/toolchain/demo/setup.sh\n")
	refreshWrite(t, infra, "scaffold/templates/toolchain/demo/setup.sh", "ignored override")
	sourceIndex, _ := os.ReadFile(filepath.Join(store, "index"))
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("committed source isolation with ignored file: %d %s %s", status, out, stderr)
	}
	refreshWrite(t, root, "common", "drift")
	refreshWrite(t, root, "AGENTS.md", "drift")
	refreshWrite(t, root, ".envrc", "no stub\nproject suffix\n")
	wantDrift := "drift: common differs from the selected Infra rendering\n" +
		"drift: .envrc differs from the selected Infra rendering\n" +
		"drift: AGENTS.md differs from the selected Infra rendering\n"
	if status, out, stderr := refreshRun(t, "../../..", root); status != 1 || out != wantDrift || stderr != "" {
		t.Fatalf("managed drift: %d %s %s; want %s", status, out, stderr, wantDrift)
	}
	after, _ := os.ReadFile(filepath.Join(root, ".git/index"))
	sourceAfter, _ := os.ReadFile(filepath.Join(store, "index"))
	if !bytes.Equal(index, after) || !bytes.Equal(sourceIndex, sourceAfter) {
		t.Fatal("check mutated an index")
	}
	for name, want := range map[string]string{"common": "drift", "AGENTS.md": "drift", ".envrc": "no stub\nproject suffix\n"} {
		if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
			t.Fatalf("check changed %s: %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "application.lock")); !os.IsNotExist(err) {
		t.Fatal("check initialized application content")
	}
}

func TestContractProjectRefreshRefusesDirtyOrUntrackedConsumerSource(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*testing.T, string, string)
	}{
		{"untracked file", func(t *testing.T, root, infra string) {
			refreshWrite(t, infra, "untracked.txt", "untracked")
		}},
		{"untracked file despite showUntrackedFiles=no", func(t *testing.T, root, infra string) {
			refreshGit(t, infra, "config", "status.showUntrackedFiles", "no")
			refreshWrite(t, infra, "hidden-untracked.txt", "untracked")
		}},
		{"tracked unstaged modification", func(t *testing.T, root, infra string) {
			refreshWrite(t, infra, "scaffold/agents/demo.md", "dirty instructions")
		}},
		{"tracked staged modification", func(t *testing.T, root, infra string) {
			refreshWrite(t, infra, "scaffold/pre-commit/go.yaml", "staged hooks")
			refreshGit(t, infra, "add", "scaffold/pre-commit/go.yaml")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, infra := refreshConsumer(t)
			store := refreshGit(t, infra, "rev-parse", "--absolute-git-dir")
			test.change(t, root, infra)
			index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			sourceIndex, _ := os.ReadFile(filepath.Join(store, "index"))
			beforeHead := refreshGit(t, infra, "rev-parse", "HEAD")
			status, out, stderr := refreshRun(t, "../../..", root)
			if status != 1 || !strings.Contains(stderr, "holds changes its commit does not: run it from its commit") || out != "" {
				t.Fatalf("dirty consumer source accepted: status=%d out=%q stderr=%q", status, out, stderr)
			}
			afterIndex, _ := os.ReadFile(filepath.Join(root, ".git/index"))
			afterSourceIndex, _ := os.ReadFile(filepath.Join(store, "index"))
			if !bytes.Equal(index, afterIndex) || !bytes.Equal(sourceIndex, afterSourceIndex) || beforeHead != refreshGit(t, infra, "rev-parse", "HEAD") {
				t.Fatal("refusal mutated index or HEAD")
			}
		})
	}
}

func TestContractProjectRefreshRefusesNonCanonicalSubmoduleLayout(t *testing.T) {
	t.Run("standalone nested git directory", func(t *testing.T) {
		root := t.TempDir()
		infra := filepath.Join(root, "third_party/keroack/infra")
		refreshSources(t, infra)
		refreshGit(t, infra, "init", "-q")
		refreshGit(t, infra, "add", ".")
		refreshGit(t, infra, "update-index", "--chmod=+x", "scaffold/templates/base/setup.sh")
		refreshGit(t, infra, "commit", "-qm", "standalone source")
		pin := refreshGit(t, infra, "rev-parse", "HEAD")
		refreshOutputs(t, root, false)
		refreshWrite(t, root, ".gitmodules", "[submodule \"keroack/infra\"]\npath = third_party/keroack/infra\nurl = https://github.com/keroack/infra.git\n")
		refreshGit(t, root, "init", "-q")
		refreshGit(t, root, "add", ".keroack", ".gitmodules", "original.txt", "demo.toml", "alpha.toml", "zeta.toml")
		refreshGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
		if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../AGENTS.md", filepath.Join(root, ".claude/CLAUDE.md")); err != nil {
			t.Fatal(err)
		}
		refreshGit(t, root, "add", ".claude/CLAUDE.md")
		index, _ := os.ReadFile(filepath.Join(root, ".git/index"))
		beforeHead := refreshGit(t, infra, "rev-parse", "HEAD")
		status, out, stderr := refreshRun(t, "../../..", root)
		if status != 1 || !strings.Contains(stderr, "third_party/keroack/infra must use the registered keroack/infra submodule Git directory") {
			t.Fatalf("standalone nested checkout accepted: status=%d out=%q stderr=%q", status, out, stderr)
		}
		afterIndex, _ := os.ReadFile(filepath.Join(root, ".git/index"))
		if !bytes.Equal(index, afterIndex) || beforeHead != refreshGit(t, infra, "rev-parse", "HEAD") {
			t.Fatal("layout refusal mutated index or HEAD")
		}
	})
	t.Run("wrong submodule store", func(t *testing.T) {
		root, infra := refreshConsumer(t)
		other := filepath.Join(root, ".git/modules/keroack/other")
		if err := os.Rename(filepath.Join(root, ".git/modules/keroack/infra"), other); err != nil {
			t.Fatal(err)
		}
		refreshWrite(t, infra, ".git", "gitdir: ../../../.git/modules/keroack/other\n")
		status, _, stderr := refreshRun(t, "../../..", root)
		if status != 1 || !strings.Contains(stderr, "third_party/keroack/infra must use the registered keroack/infra submodule Git directory") {
			t.Fatalf("wrong store accepted: status=%d stderr=%q", status, stderr)
		}
	})
	t.Run("missing selected commit in store", func(t *testing.T) {
		root, infra := refreshConsumer(t)
		missing := strings.Repeat("a", 40)
		refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+missing+",third_party/keroack/infra")
		status, _, stderr := refreshRun(t, "../../..", root)
		if status != 1 || !strings.Contains(stderr, "this checkout's Git directory holds no commit "+missing+" for its submodule keroack/infra") {
			t.Fatalf("missing commit in store did not retain hook explanation: status=%d stderr=%q (before HEAD=%s)", status, stderr, refreshGit(t, infra, "rev-parse", "HEAD"))
		}
	})
}

// A marker's retired kind and platforms lines pass a check, which names each on its error stream
// for the project to delete: nothing reads them.
func TestContractProjectRefreshCheckNamesTheMarkersIgnoredLines(t *testing.T) {
	root, _ := refreshConsumer(t)
	marker := string(fileContent(t, filepath.Join(root, ".keroack/project.toml")))
	marker = strings.Replace(marker, "verbatim", "kind = \"python-workspace\"\nplatforms = \"linux\"\nverbatim", 1)
	refreshWrite(t, root, ".keroack/project.toml", strings.Replace(marker, "[components.a]\n", "[components.a]\nkind = \"go-module\"\n", 1))
	status, out, stderr := refreshRun(t, "../../..", root)
	if status != 0 || out != "" || !strings.HasPrefix(stderr, "notice: .keroack/project.toml's ") || strings.Count(stderr, "\n") != 1 ||
		!strings.Contains(stderr, "project.kind") || !strings.Contains(stderr, "project.platforms") || !strings.Contains(stderr, "components.a.kind") {
		t.Fatalf("a check of a marker's ignored lines: %d %q %q", status, out, stderr)
	}
}

func TestContractProjectRefreshUsesPhysicalInfraWithRootScope(t *testing.T) {
	root := t.TempDir()
	refreshSources(t, root)
	refreshOutputs(t, root, true)
	if status, out, stderr := refreshRun(t, root, root); status != 0 {
		t.Fatalf("root scope includes consumer stubs or pin: %d %s %s", status, out, stderr)
	}
	refreshWrite(t, root, "scaffold/templates/toolchain/demo/common", "physical edit\n")
	if status, out, stderr := refreshRun(t, root, root); status != 1 || !strings.Contains(out, "drift: common") || stderr != "" {
		t.Fatalf("physical source edit: %d %s %s", status, out, stderr)
	}
	if status, out, stderr := refreshApply(t, root, root); status != 0 || !strings.Contains(out, "refreshed common") {
		t.Fatalf("root repair: %d %s %s", status, out, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "common")); string(got) != "physical edit\n" {
		t.Fatalf("root did not use physical sources: %q", got)
	}
	for _, name := range []string{".git", "setup.sh", ".envrc", "application.lock"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("root initialized %s", name)
		}
	}
	if status, out, stderr := refreshRun(t, root, root); status != 0 {
		t.Fatalf("updated root output: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshChecksMarkerOnlyWhilePlanStaysStrict(t *testing.T) {
	root := t.TempDir()
	probes := t.TempDir()
	probeLog := filepath.Join(probes, "invoked")
	t.Setenv("REFRESH_PROBE_LOG", probeLog)
	for _, name := range []string{"dart", "flutter", "uv", "npm", "cargo", "cmake"} {
		refreshWrite(t, probes, name, "#!/bin/sh\nprintf '%s\\n' \"$0\" >> \"$REFRESH_PROBE_LOG\"\nexit 92\n")
		if err := os.Chmod(filepath.Join(probes, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", probes+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.CopyFS(filepath.Join(root, "scaffold"), os.DirFS("../../../scaffold")); err != nil {
		t.Fatal(err)
	}
	refreshWrite(t, root, ".keroack/project.toml", "[project]\nschema = 1\nname = \"demo\"\n")
	refreshWrite(t, root, "pubspec.yaml", "description: a package without a name\n")
	if status, _, _ := runProjectVerb(t, "plan", "--root", root); status == 0 {
		t.Fatal("plan accepted a Dart project whose pubspec.yaml names no package")
	}
	if status, out, stderr := refreshRun(t, root, root); status != 1 || !strings.Contains(out, "drift: AGENTS.md") || !strings.Contains(out, "drift: .pre-commit-config.yaml") || stderr != "" {
		t.Fatalf("marker-only check required a plan: %d %s %s", status, out, stderr)
	}
	if got, err := os.ReadFile(probeLog); !os.IsNotExist(err) {
		t.Fatalf("check invoked an application/dependency tool: %q, %v", got, err)
	}
	for _, name := range []string{".git", "pubspec.lock", "AGENTS.md", "setup.sh"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("check initialized %s", name)
		}
	}
	if status, out, stderr := refreshApply(t, root, root); status != 0 {
		t.Fatalf("marker-only apply invoked planning: %d %s %s", status, out, stderr)
	}
	if got, err := os.ReadFile(probeLog); !os.IsNotExist(err) {
		t.Fatalf("apply invoked application/dependency tool: %q, %v", got, err)
	}
	for _, name := range []string{".git", "pubspec.lock", "setup.sh", ".vscode/settings.json"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("apply initialized %s", name)
		}
	}
}

func TestContractProjectRefreshRefusalsPreserveConsumerAndSource(t *testing.T) {
	for _, test := range []struct {
		name, problem string
		change        func(*testing.T, string, string)
	}{
		{"checkout differs from gitlink", "recorded gitlink", func(t *testing.T, root, infra string) {
			refreshWrite(t, infra, "extra", "another commit")
			refreshGit(t, infra, "add", "extra")
			refreshGit(t, infra, "commit", "-qm", "advance checkout")
		}},
		{"missing registration", ".gitmodules", func(t *testing.T, root, infra string) {
			if err := os.Remove(filepath.Join(root, ".gitmodules")); err != nil {
				t.Fatal(err)
			}
		}},
		{"wrong registration", ".gitmodules", func(t *testing.T, root, infra string) {
			refreshWrite(t, root, ".gitmodules", "[submodule \"keroack/infra\"]\npath = elsewhere\nurl = https://example.test/foreign.git\n")
		}},
		{"unrecorded source", "stage-zero gitlink", func(t *testing.T, root, infra string) {
			refreshGit(t, root, "update-index", "--force-remove", "third_party/keroack/infra")
		}},
		{"linked source directory", "physical directory", func(t *testing.T, root, infra string) {
			target := filepath.Join(t.TempDir(), "source")
			if err := os.Rename(infra, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, infra); err != nil {
				t.Fatal(err)
			}
		}},
		{"linked output directory", "drift: AGENTS.md", func(t *testing.T, root, infra string) {
			if err := os.Remove(filepath.Join(root, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "common"), filepath.Join(root, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"foreign rule link", "does not resolve into Infra", func(t *testing.T, root, infra string) {
			if err := os.MkdirAll(filepath.Join(root, ".agents/rules"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "common"), filepath.Join(root, ".agents/rules/foreign.md")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, infra := refreshConsumer(t)
			store := refreshGit(t, infra, "rev-parse", "--absolute-git-dir")
			test.change(t, root, infra)
			before := refreshGit(t, store, "rev-parse", "HEAD")
			index, err := os.ReadFile(filepath.Join(root, ".git/index"))
			if err != nil {
				t.Fatal(err)
			}
			status, out, stderr := refreshRun(t, "../../..", root)
			if status != 1 || !strings.Contains(out+stderr, test.problem) {
				t.Fatalf("refusal: %d %s %s; want %s", status, out, stderr, test.problem)
			}
			after, err := os.ReadFile(filepath.Join(root, ".git/index"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(index, after) || before != refreshGit(t, store, "rev-parse", "HEAD") {
				t.Fatal("failure changed index or pin")
			}
			if got, _ := os.ReadFile(filepath.Join(root, "common")); string(got) != "last\r\nno final newline" {
				t.Fatal("failure changed consumer bytes")
			}
		})
	}
}

func TestContractProjectRefreshHonorsTheIndexPinBeforeCommit(t *testing.T) {
	root, infra := refreshConsumer(t)
	refreshGit(t, root, "commit", "-qm", "consumer")
	refreshWrite(t, infra, "scaffold/templates/toolchain/demo/common", "new pin\n")
	refreshGit(t, infra, "add", "scaffold/templates/toolchain/demo/common")
	refreshGit(t, infra, "commit", "-qm", "new source")
	pin := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
	refreshWrite(t, root, "common", "new pin\n")
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("staged pin: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshRejectsSourceCollisionsAndUnsafeMappings(t *testing.T) {
	for _, test := range []struct{ name, path, contents, problem string }{
		{"case fold", "scaffold/templates/base/Common", "conflict", "case-folded template collision"},
		{"prefix", "scaffold/templates/toolchain/demo/setup.sh/nested", "conflict", "file/directory collision"},
		{"unsafe hook layer", "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `pre-commit = ["python"]`, `pre-commit = ["../outside"]`, 1), "unsafe rendering path"},
		{"unsafe layer", "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `layers = ["toolchain/demo"]`, `layers = ["../outside"]`, 1), "unsafe rendering path"},
		{"unsafe target", "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `stubs = ["setup.sh", ".envrc", "AGENTS.md"]`, `stubs = ["../outside"]`, 1), "unsafe rendering path"},
		{"unsafe explicit source", "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `"root/explicit"`, `"../outside"`, 1), "unsafe rendering path"},
		{"missing template", "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `"root/explicit"`, `"missing/explicit"`, 1), "missing/explicit"},
		{"missing layer", "scaffold/templates/registry.toml", strings.Replace(refreshRegistry, `"toolchain/demo"`, `"missing/layer"`, 1), "missing/layer"},
		{"invalid hook layer", "scaffold/pre-commit/python.yaml", "no repositories\n", "has no repos list"},
	} {
		for _, view := range []string{"worktree", "commit"} {
			t.Run(test.name+"/"+view, func(t *testing.T) {
				root := t.TempDir()
				infra, serving := root, root
				if view == "commit" {
					root, infra = refreshConsumer(t)
					serving = "../../.."
				} else {
					refreshSources(t, root)
					refreshOutputs(t, root, true)
				}
				refreshWrite(t, infra, test.path, test.contents)
				if test.name == "unsafe target" && view == "worktree" {
					refreshWrite(t, infra, "scaffold/templates/registry.toml", strings.Replace(test.contents, `shared = ["common", "binary", ".pre-commit-config.yaml"]`, `shared = ["../outside"]`, 1))
				}
				if view == "commit" {
					refreshGit(t, infra, "add", ".")
					refreshGit(t, infra, "commit", "-qm", "invalid source")
					pin := refreshGit(t, infra, "rev-parse", "HEAD")
					refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
				}
				status, out, stderr := refreshRun(t, serving, root)
				if status != 1 || !strings.Contains(out+stderr, test.problem) {
					t.Fatalf("source preflight: %d %s %s; want %s", status, out, stderr, test.problem)
				}
			})
		}
	}
}

func TestContractProjectRefreshKeepsHookIndexContextOutOfSourceReads(t *testing.T) {
	root, _ := refreshConsumer(t)
	// A staged pin is authoritative even when the invoking hook uses a temporary index.
	index := filepath.Join(root, ".git/index")
	saved, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	alternate := filepath.Join(root, ".git/hook-index")
	if err := os.WriteFile(alternate, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	refreshGit(t, root, "update-index", "--force-remove", "third_party/keroack/infra")
	t.Setenv("GIT_INDEX_FILE", alternate)
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("hook index/source isolation: %d %s %s", status, out, stderr)
	}
	after, err := os.ReadFile(alternate)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved, after) {
		t.Fatal("check changed the hook index")
	}
}

func TestProjectRefreshRequiresAnExplicitRoot(t *testing.T) {
	for _, args := range [][]string{
		{"refresh"}, {"refresh", "--check"},
		{"refresh", "--root", ".", "--check", "--check"},
		{"refresh", "--root", ".", "--root", ".", "--check"},
		{"refresh", "--root", ".", "--check", "--registry", "missing"},
	} {
		if status, out, stderr := runProjectVerb(t, args...); status != 1 || out != "" || !strings.Contains(stderr, "refresh") {
			t.Fatalf("invalid refresh %v: %d %s %s", args, status, out, stderr)
		}
	}
}

func TestContractProjectRefreshRejectsNonregularCommittedTemplates(t *testing.T) {
	root, infra := refreshConsumer(t)
	path := filepath.Join(infra, "scaffold/templates/toolchain/demo/application.lock")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("common", path); err != nil {
		t.Fatal(err)
	}
	refreshGit(t, infra, "add", "scaffold/templates/toolchain/demo/application.lock")
	refreshGit(t, infra, "commit", "-qm", "nonregular template")
	pin := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, root, "update-index", "--cacheinfo", "160000,"+pin+",third_party/keroack/infra")
	if status, out, stderr := refreshRun(t, "../../..", root); status != 1 || !strings.Contains(out+stderr, "must be a regular file") {
		t.Fatalf("nonregular committed source: %d %s %s", status, out, stderr)
	}
}

func TestContractProjectRefreshIgnoresLocalReplacementObjects(t *testing.T) {
	root, infra := refreshConsumer(t)
	recorded := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshWrite(t, infra, "scaffold/templates/toolchain/demo/common", "local replacement\n")
	refreshGit(t, infra, "add", "scaffold/templates/toolchain/demo/common")
	refreshGit(t, infra, "commit", "-qm", "replacement source")
	replacement := refreshGit(t, infra, "rev-parse", "HEAD")
	refreshGit(t, infra, "reset", "-q", "--hard", recorded)
	refreshGit(t, infra, "replace", recorded, replacement)
	if status, out, stderr := refreshRun(t, "../../..", root); status != 0 {
		t.Fatalf("local replacement changed the recorded source: %d %s %s", status, out, stderr)
	}
}

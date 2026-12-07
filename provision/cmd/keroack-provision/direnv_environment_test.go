package main_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const direnvLibraryRel = "tools/cmd/project/use-keroack.sh"

const direnvStdlib = `
watch_file() { :; }
log_status() { printf 'status=%s\n' "$*"; }
PATH_add() { local i; for ((i = $#; i > 0; i--)); do PATH="${!i}:$PATH"; done; export PATH; }
source_env() { pushd "${1%/*}" > /dev/null && . "./${1##*/}"; popd > /dev/null; }
use() { "use_$1" "${@:2}"; }
`

func direnvSplitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func direnvInfra(t testing.TB, root, version string) string {
	t.Helper()
	if version == "" {
		version = "v1.2.3\n"
	}
	infratest.InitGitRepo(t, root, map[string]string{
		".envrc":                infratest.ReadText(t, infratest.RepoPath(t, ".envrc")),
		".agents/hooks/run.sh":  infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".agents", "hooks", "run.sh")),
		".keroack/project.toml": "[project]\nid = \"keroack-infra\"\n",
		direnvLibraryRel:        infratest.ReadText(t, infratest.RepoPath(t, "tools", "cmd", "project", "use-keroack.sh")),
		"version.txt":           version,
	})
	direnvPackageFixture(t, root, "")
	infratest.GitCommitAll(t, root, "engine fixture")
	return root
}

func direnvProject(t testing.TB, tmpDir string, venv bool) string {
	t.Helper()
	project := direnvInfra(t, filepath.Join(tmpDir, "direnv project with spaces"), "v1.2.3\n")
	if venv {
		infratest.WriteText(t, filepath.Join(project, ".git", "info", "exclude"), ".venv/\n")
		infratest.WriteExecutable(t, filepath.Join(project, ".venv", "bin", "python"), "#!/bin/bash\nexit 0\n")
	}
	return project
}

func direnvEnsureLibrary(t testing.TB, root string) {
	t.Helper()
	target := filepath.Join(root, filepath.FromSlash(direnvLibraryRel))
	if _, err := os.Stat(target); err == nil {
		return
	}
	src := infratest.RepoPath(t, "tools", "cmd", "project", "use-keroack.sh")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	infratest.WriteFile(t, target, data, info.Mode().Perm())
}

func direnvPackageFixture(t testing.TB, root, packages string) string {
	t.Helper()
	direnvEnsureLibrary(t, root)
	provision := filepath.Join(root, "provision")
	infratest.WriteText(t, filepath.Join(provision, "catalog.json"), "{}\n")
	infratest.WriteText(t, filepath.Join(root, "install.sh"), "fixture\n")
	payload := filepath.Join(provision, "packages.direnv")
	infratest.WriteText(t, payload, packages)
	engine := infratest.ShellQuote(infratest.PosixPath(infratest.HostEngineWrapper(t)))
	infratest.WriteText(t, filepath.Join(provision, "packages.sh"),
		"#!/bin/bash\n"+
			`[[ $# == 6 && "$1 $2 $3 $4 $5" == "env --format direnv --cache --root" ]] || exit 90`+"\n"+
			`[[ -z "${PACKAGE_CALLS-}" ]] || printf "%s\n" "$*" >> "$PACKAGE_CALLS"`+"\n"+
			`[[ "${PACKAGE_STATUS:-0}" == 0 ]] || exit "$PACKAGE_STATUS"`+"\n"+
			`payload="$6/packages.direnv"`+"\n"+
			`[[ -f "$payload" ]] || payload="${BASH_SOURCE[0]%/*}/packages.direnv"`+"\n"+
			`cat -- "$payload"`+"\n"+
			"exec env -u XDG_STATE_HOME -u XDG_DATA_HOME -u XDG_CACHE_HOME -u XDG_CONFIG_HOME "+
			fmt.Sprintf(`HOME="${EMPTY_HOME:?}" %s env --format direnv --root "$6"`, engine)+"\n",
	)
	return payload
}

func direnvJava(managed string) string {
	quoted := infratest.ShellQuote(infratest.PosixPath(managed))
	return fmt.Sprintf("export JAVA_HOME=%s\nPATH_add %s\n", quoted, quoted)
}

type direnvStateOpts struct {
	before string
	after  string
	status string
	calls  string
}

func direnvPackageState(t testing.TB, project string, opts direnvStateOpts) map[string]string {
	t.Helper()
	status := opts.status
	if status == "" {
		status = "0"
	}
	driver := direnvStdlib + "unset JAVA_HOME PROJECT_VERSION\n" + opts.before + "\n. ./.envrc\n" + opts.after + `
printf 'java=%s\n' "${JAVA_HOME-unset}"
printf 'version=%s\n' "${PROJECT_VERSION-unset}"
printf 'virtual_env=%s\n' "${VIRTUAL_ENV-unset}"
printf 'root=%s\n' "$PWD"
printf 'path=%s\n' "$PATH"
`
	empty := filepath.Join(filepath.Dir(project), "empty home")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", empty, err)
	}
	bash := infratest.RequireBash(t)
	res := infratest.RunCmd(t, infratest.CmdOptions{
		Dir: project,
		Env: map[string]string{
			"PACKAGE_STATUS": status,
			"VIRTUAL_ENV":    "",
			"PACKAGE_CALLS":  opts.calls,
			"EMPTY_HOME":     infratest.PosixPath(empty),
		},
	}, bash, "--noprofile", "--norc", "-c", driver)
	state := map[string]string{}
	for _, line := range direnvSplitLines(res.Stdout) {
		if k, v, ok := strings.Cut(line, "="); ok {
			state[k] = v
		}
	}
	state["stderr"] = res.Stderr
	return state
}

func direnvConsumerProject(t testing.TB, tmpDir string) (string, string) {
	t.Helper()
	source := filepath.Join(tmpDir, "infra source")
	infratest.InitGitRepo(t, source, nil)
	managed := filepath.Join(tmpDir, "installed jdk")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", managed, err)
	}
	direnvPackageFixture(t, source, direnvJava(managed))
	infratest.GitCommitAll(t, source, "fixture package environment")

	project := filepath.Join(tmpDir, "direnv project with spaces")
	infratest.InitGitRepo(t, project, map[string]string{
		".envrc":               infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".envrc")),
		".agents/hooks/run.sh": infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".agents", "hooks", "run.sh")),
		"version.txt":          "v1.2.3\n",
	})
	infratest.Git(t, project, "submodule", "add", "--name", "keroack/infra", infratest.PosixPath(source), "third_party/keroack/infra")
	infratest.Git(t, project, "config", "-f", ".gitmodules", "submodule.keroack/infra.url", "https://github.com/keroack/infra.git")
	infratest.GitCommitAll(t, project, "fixture pinned infra")
	return project, managed
}

func direnvTreeDigestWithoutGit(t testing.TB, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.Name() == ".git" {
			continue
		}
		out[entry.Name()] = infratest.TreeDigest(t, filepath.Join(dir, entry.Name()))
	}
	return out
}

func TestDirenvRootAndTemplateAreStubsOfOneLibrary(t *testing.T) {
	t.Parallel()
	root := infratest.ReadText(t, infratest.RepoPath(t, ".envrc"))
	template := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".envrc"))
	code := []string{
		"if keroack=\"$(BASH_ENV='' /bin/bash .agents/hooks/run.sh view)\" && [[ -n $keroack ]]; then\n",
		"  source_env \"$keroack/tools/cmd/project/use-keroack.sh\" && use keroack\n",
	}
	for _, stub := range []string{root, template} {
		for _, line := range code {
			if !strings.Contains(stub, line) {
				t.Fatalf("stub missing %q:\n%s", line, stub)
			}
		}
		if strings.Contains(stub, "third_party") {
			t.Fatalf("stub should not contain third_party:\n%s", stub)
		}
		nonComments := 0
		for _, line := range direnvSplitLines(stub) {
			if !strings.HasPrefix(line, "#") {
				nonComments++
			}
		}
		if nonComments > 8 {
			t.Fatalf("stub has %d non-comment lines, want <= 8", nonComments)
		}
	}
}

func TestDirenvEnvironmentAndSetupOpenWithNativeGapReasons(t *testing.T) {
	t.Parallel()
	const direnvGap = "# Native gap: direnv needs a sourceable bridge to the engine's environment and watch records.\n"
	cases := []struct {
		id       string
		relative string
		opening  string
	}{
		{"root-direnv", ".envrc", direnvGap},
		{"consumer-direnv", "scaffold/templates/base/.envrc", direnvGap},
		{"direnv-bridge", direnvLibraryRel, direnvGap + "# shellcheck shell=bash\n"},
		{
			"shared-setup",
			"tools/cmd/project/setup.sh",
			"#!/bin/bash\n# Native gap: the engine does not orchestrate project provisioning, dependency sync and hook installation.\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			text := infratest.ReadText(t, infratest.RepoPath(t, filepath.FromSlash(tc.relative)))
			if !strings.HasPrefix(text, tc.opening) {
				t.Fatalf("%s does not start with %q", tc.relative, tc.opening)
			}
		})
	}
}

func TestDirenvLibraryIsStdlibCallsAroundOneEngineScript(t *testing.T) {
	t.Parallel()
	library := infratest.ReadText(t, infratest.RepoPath(t, "tools", "cmd", "project", "use-keroack.sh"))
	if lines := direnvSplitLines(library); len(lines) > 30 {
		t.Fatalf("library has %d lines, want <= 30", len(lines))
	}
	if count := strings.Count(library, "env --format direnv --cache --root"); count != 1 {
		t.Fatalf("library has %d engine script calls, want 1", count)
	}
	for _, removed := range []string{"cygpath", "shims", "mapfile", "pip", "third_party", "watch_file", "-L"} {
		if strings.Contains(library, removed) {
			t.Fatalf("library should not contain %q", removed)
		}
	}
}

func TestHeavyDirenvLibraryEvaluatesEngineScriptFromProjectRoot(t *testing.T) {
	infratest.RequireBash(t)
	tmpDir := t.TempDir()
	project := direnvProject(t, tmpDir, true)
	managed := filepath.Join(project, "packages with spaces")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", managed, err)
	}
	direnvPackageFixture(t, project, direnvJava(managed))
	infratest.GitCommitAll(t, project, "packages")
	calls := filepath.Join(tmpDir, "engine calls.txt")

	state := direnvPackageState(t, project, direnvStateOpts{calls: infratest.PosixPath(calls)})
	wantCalls := []string{fmt.Sprintf("env --format direnv --cache --root %s", state["root"])}
	if got := direnvSplitLines(infratest.ReadText(t, calls)); !slices.Equal(got, wantCalls) {
		t.Fatalf("calls = %v, want %v", got, wantCalls)
	}
	if state["java"] != infratest.PosixPath(managed) {
		t.Fatalf("java = %q, want %q", state["java"], infratest.PosixPath(managed))
	}
	if state["version"] != "v1.2.3" {
		t.Fatalf("version = %q, want v1.2.3", state["version"])
	}
	if state["virtual_env"] != state["root"]+"/.venv" {
		t.Fatalf("virtual_env = %q, want %q", state["virtual_env"], state["root"]+"/.venv")
	}
	pathParts := strings.Split(state["path"], ":")
	if len(pathParts) < 2 || pathParts[0] != state["root"]+"/.venv/bin" || pathParts[1] != infratest.PosixPath(managed) {
		t.Fatalf("PATH prefix = %v, want [%s %s]", pathParts[:min(2, len(pathParts))], state["root"]+"/.venv/bin", infratest.PosixPath(managed))
	}

	state = direnvPackageState(t, project, direnvStateOpts{after: `export JAVA_HOME=consumer; PATH_add "$PWD/consumer"` + "\n"})
	if state["java"] != "consumer" {
		t.Fatalf("after java = %q, want consumer", state["java"])
	}
	if !strings.HasPrefix(state["path"], state["root"]+"/consumer:") {
		t.Fatalf("after path %q does not start with %q", state["path"], state["root"]+"/consumer:")
	}
}

func TestHeavyDirenvFailedEngineReportsWhatToRunAndExportsNothing(t *testing.T) {
	infratest.RequireBash(t)
	project := direnvProject(t, t.TempDir(), true)
	managed := filepath.Join(project, "managed")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", managed, err)
	}
	direnvPackageFixture(t, project, direnvJava(managed))
	infratest.GitCommitAll(t, project, "packages")

	state := direnvPackageState(t, project, direnvStateOpts{status: "7"})
	if !strings.Contains(state["status"], "package defaults unavailable") {
		t.Fatalf("status = %q, want package defaults unavailable", state["status"])
	}
	if state["java"] != "unset" || state["version"] != "unset" || state["virtual_env"] != "" {
		t.Fatalf("unexpected exports on failure: java=%q version=%q virtual_env=%q", state["java"], state["version"], state["virtual_env"])
	}
	if slices.Contains(strings.Split(state["path"], ":"), infratest.PosixPath(managed)) {
		t.Fatalf("PATH should not contain managed dir on failure: %q", state["path"])
	}
}

func TestHeavyDirenvEngineRunsWithoutStartupOrExtraEnvFiles(t *testing.T) {
	infratest.RequireBash(t)
	project := direnvProject(t, t.TempDir(), false)
	for _, name := range []string{".env", ".envrc.local"} {
		infratest.WriteText(t, filepath.Join(project, name), "touch extra-file-loaded\n")
	}
	startup := filepath.Join(project, "shell-startup.sh")
	infratest.WriteText(t, startup, "touch startup-loaded\n")

	state := direnvPackageState(t, project, direnvStateOpts{
		before: fmt.Sprintf("export BASH_ENV=%s", infratest.ShellQuote(infratest.PosixPath(startup))),
	})
	if state["version"] != "v1.2.3" {
		t.Fatalf("version = %q, want v1.2.3", state["version"])
	}
	for _, forbidden := range []string{"extra-file-loaded", "startup-loaded"} {
		if _, err := os.Stat(filepath.Join(project, forbidden)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should not exist", forbidden)
		}
	}
}

func TestHeavyDirenvWorkingTreeOfInfraIsNeverLoaded(t *testing.T) {
	infratest.RequireBash(t)
	for _, change := range []string{"library", "launcher", "provision", "edited-library", "edited-engine"} {
		t.Run(change, func(t *testing.T) {
			tmpDir := t.TempDir()
			project := direnvProject(t, tmpDir, false)
			managed := filepath.Join(project, "managed")
			if err := os.MkdirAll(managed, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", managed, err)
			}
			direnvPackageFixture(t, project, direnvJava(managed))
			infratest.GitCommitAll(t, project, "packages")

			library := filepath.Join(project, filepath.FromSlash(direnvLibraryRel))
			launcher := filepath.Join(project, "provision", "packages.sh")
			libraryRan := filepath.Join(tmpDir, "library ran")
			engineRan := filepath.Join(tmpDir, "engine ran")

			planted := func(path, sentinel string) string {
				first, rest, _ := strings.Cut(infratest.ReadText(t, path), "\n")
				return fmt.Sprintf("%s\ntouch %s\n%s", first, infratest.ShellQuote(infratest.PosixPath(sentinel)), rest)
			}
			switch change {
			case "library":
				target := filepath.Join(filepath.Dir(library), "unsafe.sh")
				if err := os.Rename(library, target); err != nil {
					t.Fatalf("rename library: %v", err)
				}
				infratest.WriteText(t, target, fmt.Sprintf("touch %s\n", infratest.ShellQuote(infratest.PosixPath(libraryRan))))
				if err := os.Symlink(filepath.Base(target), library); err != nil {
					t.Fatalf("symlink library: %v", err)
				}
			case "launcher":
				target := filepath.Join(filepath.Dir(launcher), "real packages.sh")
				if err := os.Rename(launcher, target); err != nil {
					t.Fatalf("rename launcher: %v", err)
				}
				if err := os.Symlink("real packages.sh", launcher); err != nil {
					t.Fatalf("symlink launcher: %v", err)
				}
			case "provision":
				provision := filepath.Join(project, "provision")
				if err := os.Rename(provision, filepath.Join(project, "real provision")); err != nil {
					t.Fatalf("rename provision: %v", err)
				}
				if err := os.Symlink("real provision", provision); err != nil {
					t.Fatalf("symlink provision: %v", err)
				}
			case "edited-library":
				infratest.WriteText(t, library, planted(library, libraryRan))
			case "edited-engine":
				infratest.WriteText(t, launcher, planted(launcher, engineRan))
			default:
				t.Fatalf("unknown change %q", change)
			}

			state := direnvPackageState(t, project, direnvStateOpts{})
			if state["java"] != infratest.PosixPath(managed) || state["version"] != "v1.2.3" {
				t.Fatalf("state = (java=%q, version=%q), want (%q, v1.2.3)", state["java"], state["version"], infratest.PosixPath(managed))
			}
			for _, sentinel := range []string{libraryRan, engineRan} {
				if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("sentinel %s should not exist", sentinel)
				}
			}
		})
	}
}

func TestHeavyDirenvConsumerLoadsInfraPackagesWithoutChangingCheckout(t *testing.T) {
	infratest.RequireBash(t)
	conditions := []string{
		"clean",
		"moved-checkout",
		"staged-pin",
		"modified",
		"edited-library",
		"symlink",
		"missing",
		"absent",
		"linked-entry",
	}
	for _, condition := range conditions {
		t.Run(condition, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, managed := direnvConsumerProject(t, tmpDir)
			infra := filepath.Join(project, "third_party", "keroack", "infra")
			helper := filepath.Join(infra, filepath.FromSlash(direnvLibraryRel))
			payload := filepath.Join(infra, "provision", "packages.direnv")
			unsafeMarker := filepath.Join(tmpDir, "unsafe-loader-ran")
			unsafe := fmt.Sprintf("touch %s\n", infratest.ShellQuote(infratest.PosixPath(unsafeMarker)))
			other := filepath.Join(tmpDir, "other jdk")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", other, err)
			}

			if condition == "moved-checkout" || condition == "staged-pin" {
				infratest.WriteText(t, payload, direnvJava(other))
				infratest.GitCommitAll(t, infra, "another payload")
			}
			switch condition {
			case "clean", "moved-checkout":
			case "staged-pin":
				infratest.Git(t, project, "add", "third_party/keroack/infra")
			case "modified":
				infratest.WriteText(t, payload, direnvJava(other))
			case "edited-library":
				infratest.WriteText(t, helper, unsafe+infratest.ReadText(t, helper))
			case "symlink":
				target := filepath.Join(filepath.Dir(helper), "unsafe.sh")
				if err := os.Rename(helper, target); err != nil {
					t.Fatalf("rename helper: %v", err)
				}
				infratest.WriteText(t, target, unsafe+infratest.ReadText(t, target))
				if err := os.Symlink(filepath.Base(target), helper); err != nil {
					t.Fatalf("symlink helper: %v", err)
				}
			case "missing":
				if err := os.Remove(helper); err != nil {
					t.Fatalf("remove helper: %v", err)
				}
			case "absent":
				if err := os.RemoveAll(infra); err != nil {
					t.Fatalf("remove infra: %v", err)
				}
			case "linked-entry":
				outside := filepath.Join(tmpDir, "outside packages.sh")
				infratest.WriteText(t, outside, "#!/bin/bash\n"+unsafe)
				entry := filepath.Join(infra, "provision", "packages.sh")
				if err := os.Remove(entry); err != nil {
					t.Fatalf("remove entry: %v", err)
				}
				if err := os.Symlink(outside, entry); err != nil {
					t.Fatalf("symlink entry: %v", err)
				}
				infratest.GitCommitAll(t, infra, "a linked entry")
				infratest.Git(t, project, "add", "third_party/keroack/infra")
			default:
				t.Fatalf("unknown condition %q", condition)
			}

			before := direnvTreeDigestWithoutGit(t, project)
			state := direnvPackageState(t, project, direnvStateOpts{})
			if condition == "linked-entry" {
				if state["java"] != "unset" || state["version"] != "unset" {
					t.Fatalf("linked-entry loaded state: java=%q version=%q", state["java"], state["version"])
				}
				if !strings.Contains(state["stderr"], "holds no provision/packages.sh") {
					t.Fatalf("stderr %q missing expected diagnostic", state["stderr"])
				}
			} else {
				wantManaged := managed
				if condition == "staged-pin" {
					wantManaged = other
				}
				if state["java"] != infratest.PosixPath(wantManaged) {
					t.Fatalf("java = %q, want %q", state["java"], infratest.PosixPath(wantManaged))
				}
				if state["version"] != "v1.2.3" {
					t.Fatalf("version = %q, want v1.2.3", state["version"])
				}
			}
			if _, err := os.Stat(unsafeMarker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unsafe loader ran")
			}
			after := direnvTreeDigestWithoutGit(t, project)
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("project tree changed:\nbefore=%#v\nafter=%#v", before, after)
			}
		})
	}
}

func TestHeavyDirenvStubReportsUntilSubmoduleAppearsThenLoads(t *testing.T) {
	infratest.RequireBash(t)
	for _, pin := range []string{"fresh-clone", "deinitialized"} {
		t.Run(pin, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, managed := direnvConsumerProject(t, tmpDir)
			if pin == "deinitialized" {
				infratest.Git(t, project, "submodule", "deinit", "-q", "--force", "third_party/keroack/infra")
				if _, err := os.Stat(filepath.Join(project, "third_party", "keroack", "infra", filepath.FromSlash(direnvLibraryRel))); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected library absent after deinit")
				}
				state := direnvPackageState(t, project, direnvStateOpts{})
				if state["java"] != infratest.PosixPath(managed) || state["version"] != "v1.2.3" {
					t.Fatalf("deinitialized state = (%q, %q)", state["java"], state["version"])
				}
				return
			}
			clone := filepath.Join(tmpDir, "fresh clone")
			infratest.Git(t, tmpDir, "clone", "-q", infratest.PosixPath(project), infratest.PosixPath(clone))

			state := direnvPackageState(t, clone, direnvStateOpts{})
			if !strings.Contains(state["status"], "run 'git submodule update --init --recursive'") {
				t.Fatalf("fresh-clone status = %q", state["status"])
			}
			if state["java"] != "unset" || state["version"] != "unset" {
				t.Fatalf("fresh-clone state = (%q, %q)", state["java"], state["version"])
			}
			if _, err := os.Stat(filepath.Join(clone, ".git", "modules")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf(".git/modules should not exist yet")
			}

			source := filepath.Join(tmpDir, "infra source")
			infratest.Git(t, clone,
				"-c", fmt.Sprintf("url.%s.insteadOf=https://github.com/keroack/infra.git", infratest.PosixPath(source)),
				"-c", "protocol.file.allow=always",
				"submodule", "update", "--init", "-q",
			)
			state = direnvPackageState(t, clone, direnvStateOpts{})
			if state["java"] != infratest.PosixPath(managed) || state["version"] != "v1.2.3" {
				t.Fatalf("post-init state = (%q, %q)", state["java"], state["version"])
			}
		})
	}
}

func direnvVerifiedExecutable(t testing.TB) string {
	t.Helper()
	cat := infratest.LoadCatalog(t)
	wantVersion := cat.Package(t, "direnv").EffectivePin("linux-x64")
	executable, err := exec.LookPath("direnv")
	if err != nil {
		t.Fatalf("direnv %s is required: %v", wantVersion, err)
	}
	res := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     infratest.RepoRoot(t),
		Timeout: 10 * time.Second,
	}, executable, "version")
	if res.ExitCode != 0 {
		t.Fatalf("direnv version failed (%d): %s", res.ExitCode, res.Stderr)
	}
	if strings.TrimSpace(res.Stdout) != wantVersion {
		t.Fatalf("direnv version = %q, want %q", strings.TrimSpace(res.Stdout), wantVersion)
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return executable
	}
	return resolved
}

func direnvAdvanceWatch(t testing.TB, path string, previousNS int64) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	watchedNS := max(previousNS, info.ModTime().UnixNano(), time.Now().UnixNano()) + 2_000_000_000
	ts := time.Unix(0, watchedNS)
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func direnvWriteWatchedVersion(t testing.TB, path, value string) {
	t.Helper()
	var prevNS int64
	if info, err := os.Stat(path); err == nil {
		prevNS = info.ModTime().UnixNano()
	}
	infratest.WriteText(t, path, value)
	direnvAdvanceWatch(t, path, prevNS)
}

type direnvPersistentShell struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan string
	done  chan error
}

func direnvStartShell(t testing.TB, cwd string, env map[string]string) *direnvPersistentShell {
	t.Helper()
	bash := infratest.RequireBash(t)
	cmd := exec.Command(bash, "--noprofile", "--norc")
	cmd.Dir = cwd
	cmd.Env = infratest.EnvToSlice(env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		t.Fatalf("start persistent bash: %v", err)
	}
	_ = pw.Close()
	lines := make(chan string, 1024)
	go func() {
		defer close(lines)
		defer pr.Close()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			lines <- strings.TrimRight(scanner.Text(), "\r")
		}
	}()
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	return &direnvPersistentShell{cmd: cmd, stdin: stdin, lines: lines, done: done}
}

func (s *direnvPersistentShell) send(t testing.TB, command string) {
	t.Helper()
	select {
	case err := <-s.done:
		t.Fatalf("persistent direnv shell exited early: %v", err)
	default:
	}
	if _, err := io.WriteString(s.stdin, command+"\n"); err != nil {
		t.Fatalf("write to persistent direnv shell: %v", err)
	}
}

func (s *direnvPersistentShell) readState(t testing.TB, label string) (string, string, []string) {
	t.Helper()
	var output []string
	prefix := fmt.Sprintf("STATE|%s|", label)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		timer.Reset(10 * time.Second)
		select {
		case line, ok := <-s.lines:
			if !ok {
				t.Fatalf("persistent direnv shell exited before %s: %v", label, output)
			}
			output = append(output, line)
			if strings.HasPrefix(line, prefix) {
				rest := strings.TrimPrefix(line, prefix)
				first, second, ok := strings.Cut(rest, "|")
				if !ok {
					t.Fatalf("malformed state line %q", line)
				}
				return first, second, output
			}
		case <-timer.C:
			t.Fatalf("persistent direnv shell timed out before %s: %v", label, output)
		}
	}
}

func (s *direnvPersistentShell) requestState(t testing.TB, label string) (string, string, []string) {
	t.Helper()
	s.send(t, fmt.Sprintf(`printf 'STATE|%s|%%s|%%s\n' "${PROJECT_VERSION-}" "${VIRTUAL_ENV-}"`, label))
	return s.readState(t, label)
}

func (s *direnvPersistentShell) requestPackageState(t testing.TB, label string) (string, string, []string) {
	t.Helper()
	s.send(t, fmt.Sprintf(`printf 'STATE|%s|%%s|%%s\n' "${JAVA_HOME-unset}" "$PATH"`, label))
	return s.readState(t, label)
}

func (s *direnvPersistentShell) closeAndWait(t testing.TB) int {
	t.Helper()
	_, _ = io.WriteString(s.stdin, "exit\n")
	_ = s.stdin.Close()
	var waitErr error
	select {
	case waitErr = <-s.done:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		waitErr = <-s.done
	}
	if waitErr == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	t.Fatalf("wait persistent shell: %v", waitErr)
	return -1
}

type direnvHeadFileSnapshot struct {
	data    []byte
	mtimeNS int64
}

func direnvReadHeadSnapshots(t testing.TB, paths []string) []direnvHeadFileSnapshot {
	t.Helper()
	out := make([]direnvHeadFileSnapshot, len(paths))
	for i, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		out[i] = direnvHeadFileSnapshot{data: data, mtimeNS: info.ModTime().UnixNano()}
	}
	return out
}

func TestHeavyDirenvRealDirenvReloadsVersionsAcrossLinkedWorktrees(t *testing.T) {
	infratest.RequireBash(t)
	direnvBin := direnvVerifiedExecutable(t)
	tmpDir := t.TempDir()
	mainCheckout := filepath.Join(tmpDir, "main checkout with spaces")
	sibling := filepath.Join(tmpDir, "sibling checkout with spaces")
	submodule := filepath.Join(sibling, "third_party", "project submodule with spaces")

	primaryConsumer, consumerManaged := direnvConsumerProject(t, filepath.Join(tmpDir, "keroack-hook", "verified consumer"))
	consumer := filepath.Join(tmpDir, "linked consumer with spaces")
	infratest.Git(t, primaryConsumer, "worktree", "add", "--detach", infratest.PosixPath(consumer), "HEAD")
	initialConsumer := infratest.TreeDigest(t, consumer)
	state := direnvPackageState(t, consumer, direnvStateOpts{})
	if state["java"] != "unset" || state["version"] != "unset" {
		t.Fatalf("initial consumer state = (%q, %q)", state["java"], state["version"])
	}
	if !strings.Contains(state["status"], "run 'git submodule update --init --recursive'") {
		t.Fatalf("initial consumer status = %q", state["status"])
	}
	if infratest.TreeDigest(t, consumer) != initialConsumer {
		t.Fatalf("consumer tree changed while checking uninitialized submodule")
	}
	source := filepath.Join(filepath.Dir(primaryConsumer), "infra source")

	direnvInfra(t, mainCheckout, "v1.2.3\n")
	infratest.Git(t, mainCheckout, "worktree", "add", "--detach", infratest.PosixPath(sibling), "HEAD")
	infratest.WriteText(t, filepath.Join(sibling, "version.txt"), "v2.3.4\n")
	managed := filepath.Join(mainCheckout, "installed package")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", managed, err)
	}
	payload := filepath.Join(mainCheckout, "packages.direnv")
	watched := fmt.Sprintf("watch_file %s\n", infratest.ShellQuote(infratest.PosixPath(payload)))
	infratest.WriteText(t, payload, watched+direnvJava(managed))
	submoduleSource := direnvInfra(t, filepath.Join(tmpDir, "submodule source with spaces"), "v3.4.5\n")
	infratest.Git(t, sibling, "submodule", "add", "-q", infratest.PosixPath(submoduleSource), "third_party/project submodule with spaces")

	if runtime.GOOS == "windows" {
		infratest.WriteExecutable(t, filepath.Join(sibling, ".venv", "Scripts", "python.exe"), "#!/bin/bash\nexit 0\n")
	} else {
		for _, name := range []string{"python", "python3"} {
			infratest.WriteExecutable(t, filepath.Join(sibling, ".venv", "bin", name), "#!/bin/bash\nexit 0\n")
		}
	}
	siblingVenv := infratest.PosixPath(filepath.Join(sibling, ".venv"))
	infratest.WriteText(t, filepath.Join(sibling, ".venv", "pyvenv.cfg"), "version_info = 3.14\n")

	home := filepath.Join(tmpDir, "disposable home with spaces")
	if err := os.MkdirAll(filepath.Join(home, "nothing installed"), 0o755); err != nil {
		t.Fatalf("mkdir empty home: %v", err)
	}
	env := map[string]string{}
	for _, name := range []string{"PATH", "PATHEXT", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "WINDIR"} {
		if val, ok := os.LookupEnv(name); ok {
			env[name] = val
		}
	}
	env["DIRENV_BIN"] = infratest.PosixPath(direnvBin)
	env["DIRENV_LOG_FORMAT"] = "%s"
	env["HOME"] = infratest.PosixPath(home)
	env["EMPTY_HOME"] = infratest.PosixPath(filepath.Join(home, "nothing installed"))
	env["NO_COLOR"] = "1"
	env["XDG_CACHE_HOME"] = infratest.PosixPath(filepath.Join(home, "cache"))
	env["XDG_CONFIG_HOME"] = infratest.PosixPath(filepath.Join(home, "config"))
	env["XDG_DATA_HOME"] = infratest.PosixPath(filepath.Join(home, "data"))
	env["XDG_STATE_HOME"] = infratest.PosixPath(filepath.Join(home, "state"))

	shell := direnvStartShell(t, tmpDir, env)
	var observedOutput []string
	var returnCode int
	func() {
		defer func() { returnCode = shell.closeAndWait(t) }()

		shell.send(t, `eval "$("$DIRENV_BIN" hook bash)"`)

		shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(mainCheckout))))
		shell.send(t, `"$DIRENV_BIN" allow .`)
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output := shell.requestState(t, "main")
		observedOutput = append(observedOutput, output...)
		if version != "v1.2.3" || virtualEnv != "" {
			t.Fatalf("main state = (%q, %q), want (v1.2.3, \"\")", version, virtualEnv)
		}

		java, pkgPath, output := shell.requestPackageState(t, "packages")
		observedOutput = append(observedOutput, output...)
		if java != infratest.PosixPath(managed) {
			t.Fatalf("packages java = %q, want %q", java, infratest.PosixPath(managed))
		}
		if firstPath := strings.Split(strings.ReplaceAll(pkgPath, "\\", "/"), string(os.PathListSeparator))[0]; firstPath != infratest.PosixPath(managed) {
			t.Fatalf("packages PATH[0] = %q, want %q", firstPath, infratest.PosixPath(managed))
		}

		direnvWriteWatchedVersion(t, payload, watched)
		shell.send(t, "_direnv_hook")
		java, pkgPath, output = shell.requestPackageState(t, "removed-package")
		observedOutput = append(observedOutput, output...)
		if java != "unset" {
			t.Fatalf("removed-package java = %q, want unset", java)
		}
		if slices.Contains(strings.Split(strings.ReplaceAll(pkgPath, "\\", "/"), string(os.PathListSeparator)), infratest.PosixPath(managed)) {
			t.Fatalf("removed-package PATH still contains managed")
		}

		direnvWriteWatchedVersion(t, payload, watched+"log_status 'package defaults unavailable'\n")
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "rejected-state")
		observedOutput = append(observedOutput, output...)
		if java != "unset" {
			t.Fatalf("rejected-state java = %q, want unset", java)
		}

		direnvWriteWatchedVersion(t, payload, watched+direnvJava(managed))
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "reinstalled-package")
		observedOutput = append(observedOutput, output...)
		if java != infratest.PosixPath(managed) {
			t.Fatalf("reinstalled-package java = %q, want %q", java, infratest.PosixPath(managed))
		}

		direnvWriteWatchedVersion(t, filepath.Join(mainCheckout, "version.txt"), "v1.2.30\n")
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "reload")
		observedOutput = append(observedOutput, output...)
		if version != "v1.2.30" || virtualEnv != "" {
			t.Fatalf("reload state = (%q, %q)", version, virtualEnv)
		}

		direnvWriteWatchedVersion(t, filepath.Join(mainCheckout, "version.txt"), "1.2.30\n")
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "invalid")
		observedOutput = append(observedOutput, output...)
		if version != "" || virtualEnv != "" {
			t.Fatalf("invalid state = (%q, %q)", version, virtualEnv)
		}

		direnvWriteWatchedVersion(t, filepath.Join(mainCheckout, "version.txt"), "v1.2.3\x00\n")
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "nul")
		observedOutput = append(observedOutput, output...)
		if version != "" || virtualEnv != "" {
			t.Fatalf("nul state = (%q, %q)", version, virtualEnv)
		}

		if err := os.Remove(filepath.Join(mainCheckout, "version.txt")); err != nil {
			t.Fatalf("remove version.txt: %v", err)
		}
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "missing")
		observedOutput = append(observedOutput, output...)
		if version != "" || virtualEnv != "" {
			t.Fatalf("missing state = (%q, %q)", version, virtualEnv)
		}

		shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(sibling))))
		shell.send(t, `"$DIRENV_BIN" allow .`)
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "sibling")
		observedOutput = append(observedOutput, output...)
		if version != "v2.3.4" || virtualEnv != siblingVenv {
			t.Fatalf("sibling state = (%q, %q), want (v2.3.4, %q)", version, virtualEnv, siblingVenv)
		}
		java, pkgPath, output = shell.requestPackageState(t, "sibling-packages")
		observedOutput = append(observedOutput, output...)
		if java != "unset" || slices.Contains(strings.Split(strings.ReplaceAll(pkgPath, "\\", "/"), string(os.PathListSeparator)), infratest.PosixPath(managed)) {
			t.Fatalf("sibling-packages leaked main managed: java=%q path=%q", java, pkgPath)
		}

		direnvWriteWatchedVersion(t, filepath.Join(sibling, "version.txt"), "invalid\n")
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "invalid-venv")
		observedOutput = append(observedOutput, output...)
		if version != "" || virtualEnv != siblingVenv {
			t.Fatalf("invalid-venv state = (%q, %q)", version, virtualEnv)
		}

		shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(submodule))))
		shell.send(t, `"$DIRENV_BIN" allow .`)
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "submodule")
		observedOutput = append(observedOutput, output...)
		if version != "v3.4.5" || virtualEnv != "" {
			t.Fatalf("submodule state = (%q, %q)", version, virtualEnv)
		}

		shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(consumer))))
		shell.send(t, `"$DIRENV_BIN" allow .`)
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "fresh-worktree")
		observedOutput = append(observedOutput, output...)
		if java != "unset" {
			t.Fatalf("fresh-worktree java = %q, want unset", java)
		}
		if !slices.ContainsFunc(output, func(l string) bool { return strings.Contains(l, "run 'git submodule update --init --recursive'") }) {
			t.Fatalf("fresh-worktree output missing submodule hint: %v", output)
		}
		infratest.Git(t, consumer,
			"-c", fmt.Sprintf("url.%s.insteadOf=https://github.com/keroack/infra.git", infratest.PosixPath(source)),
			"submodule", "update", "--init",
		)
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "verified-consumer")
		observedOutput = append(observedOutput, output...)
		if java != infratest.PosixPath(consumerManaged) {
			t.Fatalf("verified-consumer java = %q, want %q", java, infratest.PosixPath(consumerManaged))
		}

		infraPath := "third_party/keroack/infra"
		infra := filepath.Join(consumer, filepath.FromSlash(infraPath))
		recorded := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout)
		store := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "--absolute-git-dir").Stdout)
		movedManaged := filepath.Join(tmpDir, "moved package")
		if err := os.MkdirAll(movedManaged, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", movedManaged, err)
		}
		infratest.WriteText(t, filepath.Join(source, "provision", "packages.direnv"), direnvJava(movedManaged))
		moved := infratest.GitCommitAll(t, source, "another payload")
		headInfo, err := os.Stat(filepath.Join(store, "HEAD"))
		if err != nil {
			t.Fatalf("stat HEAD: %v", err)
		}
		headTime := headInfo.ModTime().UnixNano()
		infratest.Git(t, infra, "fetch", "-q", infratest.PosixPath(source), moved)
		infratest.Git(t, infra, "checkout", "-q", "--detach", moved)
		infratest.Git(t, consumer, "add", infraPath)
		direnvAdvanceWatch(t, filepath.Join(store, "HEAD"), headTime)
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "pin-move")
		observedOutput = append(observedOutput, output...)
		if java != infratest.PosixPath(movedManaged) {
			t.Fatalf("pin-move java = %q, want %q", java, infratest.PosixPath(movedManaged))
		}

		library := filepath.Join(infra, filepath.FromSlash(direnvLibraryRel))
		direnvWriteWatchedVersion(t, library, infratest.ReadText(t, library)+"# edited\n")
		direnvWriteWatchedVersion(t, filepath.Join(infra, "provision", "packages.direnv"), direnvJava(filepath.Join(tmpDir, "edited")))
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "edited-pin")
		observedOutput = append(observedOutput, output...)
		if slices.ContainsFunc(output, func(l string) bool { return strings.Contains(l, "loading ") }) {
			t.Fatalf("edited-pin unexpectedly reloaded: %v", output)
		}
		if java != infratest.PosixPath(movedManaged) {
			t.Fatalf("edited-pin java = %q, want %q", java, infratest.PosixPath(movedManaged))
		}

		if err := os.Remove(library); err != nil {
			t.Fatalf("remove library: %v", err)
		}
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "removed-library")
		observedOutput = append(observedOutput, output...)
		if java != infratest.PosixPath(movedManaged) {
			t.Fatalf("removed-library java = %q, want %q", java, infratest.PosixPath(movedManaged))
		}

		infratest.Git(t, filepath.Join(primaryConsumer, filepath.FromSlash(infraPath)), "fetch", "-q", infratest.PosixPath(source), moved)
		for _, tc := range []struct {
			checkout   string
			storeHead  string
			oldPackage string
			selected   string
			newPackage string
		}{
			{consumer, moved, movedManaged, recorded, consumerManaged},
			{primaryConsumer, recorded, consumerManaged, moved, movedManaged},
		} {
			shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(tc.checkout))))
			shell.send(t, `"$DIRENV_BIN" allow .`)
			shell.send(t, "_direnv_hook")
			java, _, output = shell.requestPackageState(t, "before-staging")
			observedOutput = append(observedOutput, output...)
			if java != infratest.PosixPath(tc.oldPackage) {
				t.Fatalf("before-staging java = %q, want %q", java, infratest.PosixPath(tc.oldPackage))
			}

			gitPaths := direnvSplitLines(infratest.Git(t, tc.checkout,
				"rev-parse", "--path-format=absolute", "--git-path", "index", "--git-path", "modules/keroack/infra",
			).Stdout)
			if len(gitPaths) != 2 {
				t.Fatalf("unexpected git-path output: %v", gitPaths)
			}
			indexPath, modStore := gitPaths[0], gitPaths[1]
			headFiles := []string{filepath.Join(modStore, "HEAD"), filepath.Join(modStore, "logs", "HEAD")}
			headState := direnvReadHeadSnapshots(t, headFiles)

			missingPin := strings.Repeat("1", len(recorded))
			for _, pin := range []string{tc.selected, missingPin, tc.selected} {
				idxInfo, err := os.Stat(indexPath)
				if err != nil {
					t.Fatalf("stat index: %v", err)
				}
				infratest.Git(t, tc.checkout, "update-index", "--cacheinfo", fmt.Sprintf("160000,%s,%s", pin, infraPath))
				direnvAdvanceWatch(t, indexPath, idxInfo.ModTime().UnixNano())
				shell.send(t, "_direnv_hook")
				java, _, output = shell.requestPackageState(t, "staged-gitlink")
				observedOutput = append(observedOutput, output...)
				afterHeads := direnvReadHeadSnapshots(t, headFiles)
				for i := range headFiles {
					if !bytes.Equal(afterHeads[i].data, headState[i].data) || afterHeads[i].mtimeNS != headState[i].mtimeNS {
						t.Fatalf("head file %s changed during staged-gitlink", headFiles[i])
					}
				}
				if gotPin := strings.TrimSpace(infratest.Git(t, tc.checkout, "rev-parse", ":"+infraPath).Stdout); gotPin != pin {
					t.Fatalf("index pin = %q, want %q", gotPin, pin)
				}
				if gotHead := strings.TrimSpace(infratest.Git(t, filepath.Join(tc.checkout, filepath.FromSlash(infraPath)), "rev-parse", "HEAD").Stdout); gotHead != tc.storeHead {
					t.Fatalf("submodule HEAD = %q, want %q", gotHead, tc.storeHead)
				}
				wantJava := "unset"
				if pin == tc.selected {
					wantJava = infratest.PosixPath(tc.newPackage)
				}
				if java != wantJava {
					t.Fatalf("staged-gitlink pin=%s java=%q, want %q", pin, java, wantJava)
				}
				if pin != tc.selected {
					wantDiag := fmt.Sprintf("holds no commit %s", pin)
					if !slices.ContainsFunc(output, func(l string) bool { return strings.Contains(l, wantDiag) }) {
						t.Fatalf("missing diagnostic %q in %v", wantDiag, output)
					}
				}
			}
		}

		shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(mainCheckout))))
		if err := os.Remove(payload); err != nil {
			t.Fatalf("remove payload: %v", err)
		}
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "committed-payload")
		observedOutput = append(observedOutput, output...)
		if java != "unset" {
			t.Fatalf("committed-payload java = %q, want unset", java)
		}
		infratest.WriteText(t, filepath.Join(mainCheckout, "provision", "packages.direnv"), direnvJava(managed))
		logPath := filepath.Join(mainCheckout, ".git", "logs", "HEAD")
		logInfo, err := os.Stat(logPath)
		if err != nil {
			t.Fatalf("stat HEAD log: %v", err)
		}
		indexPath := filepath.Join(mainCheckout, ".git", "index")
		idxInfo, err := os.Stat(indexPath)
		if err != nil {
			t.Fatalf("stat main index: %v", err)
		}
		infratest.Git(t, mainCheckout, "add", "provision/packages.direnv")
		direnvAdvanceWatch(t, indexPath, idxInfo.ModTime().UnixNano())
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "own-index")
		observedOutput = append(observedOutput, output...)
		if slices.ContainsFunc(output, func(l string) bool { return strings.Contains(l, "loading ") }) {
			t.Fatalf("own-index unexpectedly reloaded: %v", output)
		}
		if java != "unset" {
			t.Fatalf("own-index java = %q, want unset", java)
		}
		infratest.Git(t, mainCheckout, "commit", "-qm", "another committed payload")
		direnvAdvanceWatch(t, logPath, logInfo.ModTime().UnixNano())
		shell.send(t, "_direnv_hook")
		java, _, output = shell.requestPackageState(t, "own-commit")
		observedOutput = append(observedOutput, output...)
		if java != infratest.PosixPath(managed) {
			t.Fatalf("own-commit java = %q, want %q", java, infratest.PosixPath(managed))
		}

		shell.send(t, fmt.Sprintf("cd -- %s", infratest.ShellQuote(infratest.PosixPath(tmpDir))))
		shell.send(t, "_direnv_hook")
		version, virtualEnv, output = shell.requestState(t, "outside")
		observedOutput = append(observedOutput, output...)
		if version != "" || virtualEnv != "" {
			t.Fatalf("outside state = (%q, %q)", version, virtualEnv)
		}
	}()

	if returnCode != 0 {
		t.Fatalf("persistent shell exited %d", returnCode)
	}
	diagnostic := "version.txt must contain exactly one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] version"
	diagCount := 0
	for _, line := range observedOutput {
		if strings.Contains(line, diagnostic) {
			diagCount++
		}
	}
	if diagCount < 3 {
		t.Fatalf("expected >= 3 occurrences of %q, got %d in %v", diagnostic, diagCount, observedOutput)
	}
}

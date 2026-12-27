package main_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

var (
	appSetupProfiles        = []string{"python", "dart", "flutter"}
	appSetupProfileStarters = map[string]string{
		"python":  "python-workspace",
		"dart":    "dart-tui",
		"flutter": "flutter-app",
	}
	// The fixtures select Linux for the terminal and Web for the Flutter application, whose
	// development on Linux adds Chrome; each starter's development selection is the registry's.
	appSetupFixturePlatforms = map[string]string{
		"dart-tui":    "linux",
		"flutter-app": "web",
	}
	appSetupEveryProject = []string{"bash", "direnv", "gh", "git", "jq", "node", "pwsh", "python", "ripgrep", "uv"}
	appSetupDevelopment  = map[string][]string{
		"python-workspace": appSetupEveryProject,
		"python-library":   appSetupEveryProject,
		"python-service":   appSetupEveryProject,
		"dart-tui":         append(slices.Clone(appSetupEveryProject), "dart"),
		"flutter-app":      append(slices.Clone(appSetupEveryProject), "flutter", "chrome"),
	}
	appSetupCommonProfileFiles = []string{
		"pyproject.toml",
		"uv.lock",
		"pubspec.yaml",
		"pubspec.lock",
		"analysis_options.yaml",
	}
	appSetupProfileFiles = map[string][]string{
		"python":  {"pyproject.toml", "uv.lock", ".pre-commit-config.yaml"},
		"dart":    append(slices.Clone(appSetupCommonProfileFiles), ".pre-commit-config.yaml"),
		"flutter": append(slices.Clone(appSetupCommonProfileFiles), "l10n.yaml", "lib/l10n/app_en.arb", ".metadata", ".pre-commit-config.yaml"),
	}
	appSetupProfileTools = map[string][]string{
		"python":  {"bash", "git"},
		"dart":    {"bash", "git"},
		"flutter": {"bash", "git"},
	}
)

func appSetupSelection(capabilities []string) []string {
	unique := make([]string, 0, len(capabilities))
	seen := map[string]struct{}{}
	for _, capName := range capabilities {
		if _, ok := seen[capName]; !ok {
			seen[capName] = struct{}{}
			unique = append(unique, capName)
		}
	}
	slices.Sort(unique)
	args := make([]string, 0, len(unique)*2)
	for _, name := range unique {
		args = append(args, "--capability", name)
	}
	return args
}

func appSetupBaseSetupPath(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "scaffold", "templates", "base", "setup.sh")
}

func appSetupSharedSetupPath(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "cmd", "project", "setup.sh")
}

func appSetupCopyFile(t testing.TB, src, dst string) {
	t.Helper()
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir parent of %s: %v", dst, err)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
}

func appSetupCopyRenderedSetup(
	t testing.TB,
	source, destination, profile, starter, tools string,
	extra map[string]string,
) {
	t.Helper()
	appSetupCopyFile(t, source, destination)
	text := "[project]\nschema = 1\nname = \"fixture\"\n"
	if tools != "" {
		text += fmt.Sprintf("[project.tools]\nlight = %q\n", tools)
	}
	infratest.WriteText(t, filepath.Join(filepath.Dir(destination), ".keroack", "project.toml"), text)
	if starter == "" {
		starter = appSetupProfileStarters[profile]
	}
	files := infratest.StartedFiles(t, starter, appSetupFixturePlatforms[starter], "fixture")
	maps.Copy(files, extra)
	for rel, content := range files {
		infratest.WriteText(t, filepath.Join(filepath.Dir(destination), filepath.FromSlash(rel)), content)
	}
}

func appSetupEngineRoute(t testing.TB) string {
	t.Helper()
	return fmt.Sprintf(
		"if [[ \"${0##*/}\" == packages.sh && \"${1:-}\" == project ]]; then\n"+
			"  exec \"%s\" \"$@\"\n"+
			"fi\n",
		infratest.PosixPath(infratest.HostEngineWrapper(t)),
	)
}

func appSetupWriteSetupFake(t testing.TB, path string) {
	t.Helper()
	infratest.WriteExecutable(t, path, "#!/bin/bash\nset -euo pipefail\n"+
		appSetupEngineRoute(t)+
		`command="${0##*/}"
case "$command" in
  dirname)
    case "$1" in
      */*) printf '%s\n' "${1%/*}" ;;
      *) printf '.\n' ;;
    esac
    exit 0 ;;
  bash) exec /bin/bash "$@" ;;
  git)
    if [[ " $* " == *" submodule "* ]]; then
      { printf 'git'; printf '\t%s' "$@"; printf '\n'; } >> "$SETUP_LOG"
    fi
    # The fixture is no checkout, as Git says to the engine listing its files.
    if [[ " $* " == *" ls-files "* ]]; then
      echo 'fatal: not a git repository (or any of the parent directories): .git' >&2
      exit 128
    fi
    exit 0 ;;
  uname) printf 'Linux\n'; exit 0 ;;
esac
{
  printf '%s' "${command%.sh}"
  printf '\t%s' "$@"
  if [[ "$command" == uv && -n "${UV_PROJECT_ENVIRONMENT:-}" ]]; then
    printf '\tUV_PROJECT_ENVIRONMENT=%s' "$UV_PROJECT_ENVIRONMENT"
  fi
  if [[ "$command" == uv && "${1:-}" == sync ]]; then
    printf '\tUV_PYTHON=%s' "${UV_PYTHON:-}"
  fi
  printf '\n'
} >> "$SETUP_LOG"
if [[ "$command" == packages.sh ]]; then
  if [[ "${SETUP_FAIL_STAGE:-}" == provision ]]; then exit 73; fi
  if [[ "${1:-}" == env ]]; then
    printf 'export UV_PYTHON=%q\nexport PATH=%q"${PATH:+:$PATH}"\n' \
      "$FAKE_MANAGED_BIN/python" "$FAKE_MANAGED_BIN"
  elif [[ "${1:-}" == cache ]]; then
    if [[ "$SETUP_OFFLINE" == 1 ]]; then
      printf '%s\0' KEROACK_OFFLINE 1
    fi
    printf '%s\0' DONE ''
  fi
elif [[ "$command" == uv && "${SETUP_FAIL_STAGE:-}" == uv-lock && "${1:-}" == sync ]]; then
  exit 71
elif [[ "$command" == dart ]]; then
  if [[ "${1:-}" == "--version" ]]; then
    printf 'Dart SDK version: %s (stable) on "fake"\n' "$FAKE_DART_VERSION" >&2
  elif [[ "${SETUP_FAIL_STAGE:-}" == pub-lock && "${1:-}" == pub ]]; then
    exit 72
  fi
elif [[ "$command" == flutter && "${1:-}" == "--version" ]]; then
  printf '{"frameworkVersion":"%s","dartSdkVersion":"%s"}\n' \
    "$FAKE_FLUTTER_VERSION" "$FAKE_MACHINE_DART_VERSION"
elif [[ "$command" == flutter && "${SETUP_FAIL_STAGE:-}" == pub-lock && "${1:-}" == pub ]]; then
  exit 72
fi
`)
}

func appSetupAddRegistryFixture(t testing.TB, projectDir string) {
	t.Helper()
	infratest.WriteText(t, filepath.Join(projectDir, "third_party", "keroack", "infra", "scaffold", "templates", "registry.toml"), "fixture\n")
}

func appSetupMakeSetupProject(
	t testing.TB,
	tmpDir, profile, starter, tools string,
	extra map[string]string,
) string {
	t.Helper()
	proj := filepath.Join(tmpDir, profile+" project with spaces")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", proj, err)
	}
	sharedSetup := filepath.Join(proj, "third_party", "keroack", "infra", "tools", "cmd", "project", "setup.sh")
	appSetupCopyFile(t, appSetupSharedSetupPath(t), sharedSetup)
	appSetupAddRegistryFixture(t, proj)
	infratest.WriteText(t, filepath.Join(filepath.Dir(sharedSetup), "install-git-hooks.py"), "fixture\n")
	launcher := filepath.Join(proj, "third_party", "keroack", "infra", "provision", "packages.sh")
	appSetupWriteSetupFake(t, launcher)
	infratest.WriteText(t, filepath.Join(proj, "third_party", "keroack", "infra", "install.sh"), "fixture\n")
	for _, rel := range appSetupProfileFiles[profile] {
		infratest.WriteText(t, filepath.Join(proj, filepath.FromSlash(rel)), rel+"\n")
	}
	// The files that say what the project is replace the profile's.
	appSetupCopyRenderedSetup(t, appSetupBaseSetupPath(t), filepath.Join(proj, "setup.sh"), profile, starter, tools, extra)
	return proj
}

func appSetupMakeSetupFakes(t testing.TB, fakeBin string) {
	t.Helper()
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", fakeBin, err)
	}
	for _, cmd := range []string{"dirname", "bash", "git", "uname", "uv", "dart", "flutter", "python"} {
		appSetupWriteSetupFake(t, filepath.Join(fakeBin, cmd))
	}
	for _, cmd := range []string{"mktemp", "cat", "rm", "grep", "mkdir", "sleep", "link", "jq"} {
		executable, err := exec.LookPath(cmd)
		if err != nil || executable == "" {
			t.Skipf("%s is unavailable", cmd)
		}
		appSetupCopyFile(t, executable, filepath.Join(fakeBin, cmd))
	}
}

type appSetupCaseOpts struct {
	missingTool string
	missingFile string
	starter     string
	tools       string
	extra       map[string]string
	offline     bool
	overrides   map[string]string
}

func appSetupRunCase(t testing.TB, tmpDir, profile string, opts appSetupCaseOpts) (infratest.CmdResult, string) {
	t.Helper()
	bash := infratest.RequireBash(t)
	proj := appSetupMakeSetupProject(t, tmpDir, profile, opts.starter, opts.tools, opts.extra)
	if opts.missingFile != "" {
		if err := os.Remove(filepath.Join(proj, filepath.FromSlash(opts.missingFile))); err != nil {
			t.Fatalf("remove missingFile %s: %v", opts.missingFile, err)
		}
	}
	fakeBin := filepath.Join(tmpDir, "fake tools")
	appSetupMakeSetupFakes(t, fakeBin)
	logPath := filepath.Join(tmpDir, "setup.log")
	if opts.missingTool != "" {
		if err := os.Remove(filepath.Join(fakeBin, opts.missingTool)); err != nil {
			t.Fatalf("remove missingTool %s: %v", opts.missingTool, err)
		}
	}
	cat := infratest.LoadCatalog(t)
	flutterProbe := cat.Package(t, "flutter").ProbeExpected()
	dartProbe := cat.Package(t, "dart").ProbeExpected()
	dartVersion := flutterProbe["dart-version"]
	if profile == "dart" {
		dartVersion = dartProbe["version"]
	}
	offlineVal := ""
	if opts.offline {
		offlineVal = "1"
	}
	env := map[string]string{
		"FAKE_DART_VERSION":         dartVersion,
		"FAKE_FLUTTER_VERSION":      flutterProbe["flutter-version"],
		"FAKE_MACHINE_DART_VERSION": dartVersion,
		"SETUP_LOG":                 infratest.PosixPath(logPath),
		"SETUP_OFFLINE":             offlineVal,
		"KEROACK_OFFLINE":           "",
		"FAKE_MANAGED_BIN":          infratest.PosixPath(fakeBin),
		"HOME":                      infratest.PosixPath(filepath.Join(tmpDir, "home")),
		"UV_PYTHON":                 "/stale/interpreter",
		"UV_PROJECT_ENVIRONMENT":    "",
	}
	maps.Copy(env, opts.overrides)
	env["PATH"] = fakeBin
	res := infratest.TryCmd(t, infratest.CmdOptions{Dir: proj, Env: env}, bash, infratest.PosixPath(filepath.Join(proj, "setup.sh")), "development")
	return res, logPath
}

func appSetupReadLogEvents(t testing.TB, logPath string) [][]string {
	t.Helper()
	text := infratest.ReadText(t, logPath)
	var events [][]string
	for line := range strings.SplitSeq(strings.TrimRight(text, "\r\n"), "\n") {
		if line == "" {
			continue
		}
		events = append(events, strings.Split(line, "\t"))
	}
	return events
}

func appSetupWriteRoutingHelper(t testing.TB, path, label string) {
	t.Helper()
	infratest.WriteExecutable(t, path, "#!/bin/bash\nset -euo pipefail\n"+
		appSetupEngineRoute(t)+
		fmt.Sprintf(`printf '%s' >> "$SETUP_ROUTING_LOG"
printf '\t%%s' "$@" >> "$SETUP_ROUTING_LOG"
printf '\n' >> "$SETUP_ROUTING_LOG"
if [[ "${SETUP_FAIL_LABEL:-}" == '%s' ]]; then
  exit "${SETUP_FAIL_STATUS:-1}"
fi
`, label, label))
}

func appSetupWriteRoutingInfra(t testing.TB, projectDir string) {
	t.Helper()
	sharedSetup := filepath.Join(projectDir, "third_party", "keroack", "infra", "tools", "cmd", "project", "setup.sh")
	appSetupCopyFile(t, appSetupSharedSetupPath(t), sharedSetup)
	appSetupAddRegistryFixture(t, projectDir)
	appSetupWriteRoutingHelper(t, filepath.Join(projectDir, "third_party", "keroack", "infra", "provision", "packages.sh"), "packages")
	appSetupWriteRoutingHelper(t, filepath.Join(projectDir, "third_party", "keroack", "infra", "install.sh"), "installer")
}

func appSetupCommitPinnedProject(t testing.TB, projectDir string) {
	t.Helper()
	infra := filepath.Join(projectDir, "third_party", "keroack", "infra")
	infratest.Git(t, infra, "init", "-q", "-b", "main")
	infratest.GitCommitAll(t, infra, "fixture infra")
	infratest.Git(t, projectDir, "init", "-q", "-b", "main")
	infratest.GitCommitAll(t, projectDir, "fixture consumer")
}

func appSetupCommitInfraChange(t testing.TB, projectDir string) {
	t.Helper()
	infra := filepath.Join(projectDir, "third_party", "keroack", "infra")
	infratest.GitCommitAll(t, infra, "fixture change")
	infratest.Git(t, projectDir, "add", "third_party/keroack/infra")
	infratest.Git(t, projectDir, "commit", "-q", "-m", "fixture pin")
}

func appSetupMakeRoutingProject(t testing.TB, tmpDir, profile, name string) string {
	t.Helper()
	proj := filepath.Join(tmpDir, fmt.Sprintf("%s %s with spaces", profile, name))
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", proj, err)
	}
	appSetupCopyRenderedSetup(t, appSetupBaseSetupPath(t), filepath.Join(proj, "setup.sh"), profile, "", "", nil)
	appSetupWriteRoutingInfra(t, proj)
	appSetupCommitPinnedProject(t, proj)
	return proj
}

func TestAppSetupEachSdkSuppliesItsOwnTemplates(t *testing.T) {
	t.Parallel()
	cat := infratest.LoadCatalog(t)
	for _, capability := range []string{"dart", "flutter"} {
		capEntry := cat.Capability(t, capability)
		if capEntry.Supplier != capability {
			t.Fatalf("capability %q supplier = %q, want %q", capability, capEntry.Supplier, capability)
		}
	}
}

func TestAppSetupApplicationTemplateLocksMatchDirectDependencies(t *testing.T) {
	t.Parallel()
	for _, starter := range []string{"dart-tui", "flutter-app"} {
		t.Run(starter, func(t *testing.T) {
			t.Parallel()
			tplDir := infratest.RepoPath(t, "scaffold", "templates", "starter", starter)
			manifest := infratest.ReadYAML[map[string]any](t, filepath.Join(tplDir, "pubspec.yaml"))
			lockDoc := infratest.ReadYAML[struct {
				Packages map[string]struct {
					Dependency  string `yaml:"dependency"`
					Source      string `yaml:"source"`
					Description any    `yaml:"description"`
					Version     string `yaml:"version"`
				} `yaml:"packages"`
			}](t, filepath.Join(tplDir, "pubspec.lock"))

			declared := map[string]string{}
			for _, sec := range []struct {
				section string
				role    string
			}{
				{"dependencies", "direct main"},
				{"dev_dependencies", "direct dev"},
			} {
				sectionMap, ok := manifest[sec.section].(map[string]any)
				if !ok {
					t.Fatalf("%s: missing %s map in pubspec.yaml", starter, sec.section)
				}
				for name, requirement := range sectionMap {
					declared[name] = sec.role
					locked, exists := lockDoc.Packages[name]
					if !exists {
						t.Fatalf("%s: %s is missing from the lock", starter, name)
					}
					if locked.Dependency != sec.role {
						t.Fatalf("%s: %s has dependency %q, want %q", starter, name, locked.Dependency, sec.role)
					}
					if reqMap, isMap := requirement.(map[string]any); isMap {
						if locked.Source != "sdk" {
							t.Fatalf("%s: %s source = %q, want sdk", starter, name, locked.Source)
						}
						if locked.Description != reqMap["sdk"] {
							t.Fatalf("%s: %s description = %v, want %v", starter, name, locked.Description, reqMap["sdk"])
						}
					} else {
						if locked.Source != "hosted" {
							t.Fatalf("%s: %s source = %q, want hosted", starter, name, locked.Source)
						}
						descMap, _ := locked.Description.(map[string]any)
						if descMap["name"] != name {
							t.Fatalf("%s: %s description.name = %v, want %q", starter, name, descMap["name"], name)
						}
						if locked.Version != requirement {
							t.Fatalf("%s: %s version = %q, want %v", starter, name, locked.Version, requirement)
						}
					}
				}
			}

			lockedDirect := map[string]string{}
			for name, locked := range lockDoc.Packages {
				if strings.HasPrefix(locked.Dependency, "direct ") {
					lockedDirect[name] = locked.Dependency
				}
			}
			if !maps.Equal(lockedDirect, declared) {
				t.Fatalf("%s: locked direct deps %v != declared %v", starter, lockedDirect, declared)
			}
		})
	}
}

func TestHeavyAppSetupRejectsMissingPrerequisiteBeforeSubmoduleMutation(t *testing.T) {
	type prereqCase struct {
		profile      string
		kind         string
		prerequisite string
	}
	var cases []prereqCase
	for _, profile := range appSetupProfiles {
		for _, tool := range appSetupProfileTools[profile] {
			cases = append(cases, prereqCase{profile, "tool", tool})
		}
	}
	for _, profile := range appSetupProfiles {
		started := infratest.StartedFiles(t, appSetupProfileStarters[profile], "", "")
		for _, rel := range appSetupProfileFiles[profile] {
			if _, isStarterFile := started[rel]; !isStarterFile {
				cases = append(cases, prereqCase{profile, "file", rel})
			}
		}
	}

	rootTmp := t.TempDir()
	for idx, tc := range cases {
		caseDir := filepath.Join(rootTmp, fmt.Sprintf("%d", idx))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", caseDir, err)
		}
		opts := appSetupCaseOpts{}
		if tc.kind == "tool" {
			opts.missingTool = tc.prerequisite
		} else {
			opts.missingFile = tc.prerequisite
		}
		res, logPath := appSetupRunCase(t, caseDir, tc.profile, opts)
		if res.ExitCode == 0 {
			t.Fatalf("case (%s, %s, %s) unexpectedly succeeded", tc.profile, tc.kind, tc.prerequisite)
		}
		if !strings.Contains(res.Stderr, tc.prerequisite) {
			t.Fatalf("case (%s, %s, %s) stderr %q missing prerequisite", tc.profile, tc.kind, tc.prerequisite, res.Stderr)
		}
		if _, err := os.Stat(logPath); err == nil {
			if strings.Contains(infratest.ReadText(t, logPath), "\tsubmodule\t") {
				t.Fatalf("case (%s, %s, %s) mutated submodule before rejecting prerequisite", tc.profile, tc.kind, tc.prerequisite)
			}
		}
	}
}

func TestHeavyAppSetupProvisionFailurePreventsDependencyMutation(t *testing.T) {
	for _, profile := range appSetupProfiles {
		t.Run(profile, func(t *testing.T) {
			res, logPath := appSetupRunCase(t, t.TempDir(), profile, appSetupCaseOpts{
				overrides: map[string]string{"SETUP_FAIL_STAGE": "provision"},
			})
			if res.ExitCode != 73 {
				t.Fatalf("exit code = %d, want 73 (stderr=%s)", res.ExitCode, res.Stderr)
			}
			events := appSetupReadLogEvents(t, logPath)
			sawInstall := false
			for _, ev := range events {
				if len(ev) >= 2 && ev[0] == "packages" && ev[1] == "install" {
					sawInstall = true
				}
				if len(ev) > 0 && (ev[0] == "uv" || ev[0] == "dart" || ev[0] == "flutter") {
					t.Fatalf("dependency tool ran after provision failure: %v", ev)
				}
			}
			if !sawInstall {
				t.Fatalf("expected packages install in log events: %v", events)
			}
		})
	}
}

func TestHeavyAppSetupProvisionsThenRunsLockedDevelopmentSteps(t *testing.T) {
	cases := []struct {
		profile string
		starter string
	}{
		{"dart", "dart-tui"},
		{"flutter", "flutter-app"},
		{"python", "python-workspace"},
		{"python", "python-library"},
		{"python", "python-service"},
	}
	for _, tc := range cases {
		t.Run(tc.profile+"-"+tc.starter, func(t *testing.T) {
			offlineModes := []bool{false, true}
			if tc.profile == "python" {
				offlineModes = []bool{false}
			}
			for _, offline := range offlineModes {
				subDirName := "online"
				if offline {
					subDirName = "offline"
				}
				caseDir := filepath.Join(t.TempDir(), subDirName)
				if err := os.MkdirAll(caseDir, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", caseDir, err)
				}
				res, logPath := appSetupRunCase(t, caseDir, tc.profile, appSetupCaseOpts{
					starter: tc.starter,
					offline: offline,
				})
				if res.ExitCode != 0 {
					t.Fatalf("%s/%s (%s) failed (exit %d): %s", tc.profile, tc.starter, subDirName, res.ExitCode, res.Stderr)
				}
				events := appSetupReadLogEvents(t, logPath)
				if len(events) < 6 {
					t.Fatalf("too few setup events: %v", events)
				}
				// Git's own command checks every submodule out at its gitlink, at every depth.
				if events[0][0] != "git" || len(events[0]) < 5 || !slices.Equal(events[0][len(events[0])-4:], []string{"submodule", "update", "--init", "--recursive"}) {
					t.Fatalf("events[0] = %v, want git ... submodule update --init --recursive", events[0])
				}
				wantInstall := append([]string{"packages", "install"}, appSetupSelection(appSetupDevelopment[tc.starter])...)
				wantInstall = append(wantInstall, "--elevation", "ask")
				if !slices.Equal(events[1], wantInstall) {
					t.Fatalf("events[1] = %v, want %v", events[1], wantInstall)
				}
				if !slices.Equal(events[2], []string{"packages", "env", "--format", "sh"}) {
					t.Fatalf("events[2] = %v", events[2])
				}
				if !slices.Equal(events[3], []string{"packages", "cache", "env", "--format", "nul"}) {
					t.Fatalf("events[3] = %v", events[3])
				}
				// uv syncs with the provisioner's exact interpreter, never the caller's stale one.
				wantSync := []string{"uv", "sync", "--locked", "UV_PYTHON=" + infratest.PosixPath(filepath.Join(caseDir, "fake tools", "python"))}
				if !slices.Equal(events[4], wantSync) {
					t.Fatalf("events[4] = %v, want %v", events[4], wantSync)
				}

				root := ""
				for _, ev := range events {
					if len(ev) >= 4 && ev[0] == "uv" && ev[1] == "run" {
						root = ev[3]
						break
					}
				}
				if root == "" {
					t.Fatalf("uv run event missing from %v", events)
				}
				var expected [][]string
				if tc.profile != "python" {
					pub := []string{tc.profile, "pub", "get", "--enforce-lockfile"}
					if offline {
						pub = append(pub, "--offline")
					}
					expected = append(expected, pub)
				}
				if tc.profile == "flutter" {
					expected = append(expected, []string{"flutter", "gen-l10n"})
				}
				infra := root + "/third_party/keroack/infra"
				expected = append(expected, []string{
					"uv", "run", "--directory", root, "--locked", "python",
					infra + "/tools/cmd/project/install-git-hooks.py", root, infra,
				})
				if slices.Contains(appSetupDevelopment[tc.starter], "act") {
					expected = append(expected,
						[]string{"packages", "act", "config", "--write"},
						[]string{"packages", "act", "config", "--root", root, "--write"},
					)
				}
				// config apply, which writes direnv's configuration, runs last.
				expected = append(expected, []string{"packages", "config", "apply"})
				gotTail := events[5:]
				if len(gotTail) != len(expected) {
					t.Fatalf("events[5:] = %v, want %v", gotTail, expected)
				}
				for i := range expected {
					if !slices.Equal(gotTail[i], expected[i]) {
						t.Fatalf("events[%d] = %v, want %v", 5+i, gotTail[i], expected[i])
					}
				}
			}
		})
	}
}

func TestHeavyAppSetupAddsProjectToolsToProfile(t *testing.T) {
	cases := []struct {
		profile string
		starter string
	}{
		{"python", "python-workspace"},
		{"dart", "dart-tui"},
	}
	for _, tc := range cases {
		t.Run(tc.profile+"-"+tc.starter, func(t *testing.T) {
			res, logPath := appSetupRunCase(t, t.TempDir(), tc.profile, appSetupCaseOpts{
				starter: tc.starter,
				tools:   "rsync go",
			})
			if res.ExitCode != 0 {
				t.Fatalf("exit %d: %s", res.ExitCode, res.Stderr)
			}
			events := appSetupReadLogEvents(t, logPath)
			caps := append(slices.Clone(appSetupDevelopment[tc.starter]), "go", "rsync")
			wantInstall := append([]string{"packages", "install"}, appSetupSelection(caps)...)
			wantInstall = append(wantInstall, "--elevation", "ask")
			if len(events) < 2 || !slices.Equal(events[1], wantInstall) {
				t.Fatalf("events[1] = %v, want %v", events[1], wantInstall)
			}
		})
	}
}

func TestHeavyAppSetupRootOfTwoToolchainsFailsBeforeDevelopmentMutation(t *testing.T) {
	res, logPath := appSetupRunCase(t, t.TempDir(), "python", appSetupCaseOpts{
		extra: map[string]string{"go.mod": "module fixture\n"},
	})
	if res.ExitCode == 0 {
		t.Fatalf("expected failure for ambiguous root toolchains")
	}
	if !strings.Contains(res.Stderr, "which no component names") {
		t.Fatalf("stderr %q missing 'which no component names'", res.Stderr)
	}
	if _, err := os.Stat(logPath); err == nil {
		if events := appSetupReadLogEvents(t, logPath); len(events) != 0 {
			t.Fatalf("expected no log events, got %v", events)
		}
	}
}

func TestHeavyAppSetupLockFailuresPreventHooksAndGeneration(t *testing.T) {
	for _, failure := range []string{"uv-lock", "pub-lock"} {
		for _, profile := range []string{"dart", "flutter"} {
			t.Run(failure+"-"+profile, func(t *testing.T) {
				for _, offline := range []bool{false, true} {
					subDir := "online"
					if offline {
						subDir = "offline"
					}
					caseDir := filepath.Join(t.TempDir(), subDir)
					if err := os.MkdirAll(caseDir, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", caseDir, err)
					}
					res, logPath := appSetupRunCase(t, caseDir, profile, appSetupCaseOpts{
						offline:   offline,
						overrides: map[string]string{"SETUP_FAIL_STAGE": failure},
					})
					wantCode := 72
					if failure == "uv-lock" {
						wantCode = 71
					}
					if res.ExitCode != wantCode {
						t.Fatalf("exit code = %d, want %d (stderr=%s)", res.ExitCode, wantCode, res.Stderr)
					}
					events := appSetupReadLogEvents(t, logPath)
					if len(events) == 0 {
						t.Fatalf("expected setup log events")
					}
					last := events[len(events)-1]
					if failure == "pub-lock" {
						wantPub := []string{profile, "pub", "get", "--enforce-lockfile"}
						if offline {
							wantPub = append(wantPub, "--offline")
						}
						if !slices.Equal(last, wantPub) {
							t.Fatalf("last event = %v, want %v", last, wantPub)
						}
					} else {
						if len(last) < 3 || !slices.Equal(last[:3], []string{"uv", "sync", "--locked"}) {
							t.Fatalf("last event = %v, want uv sync --locked ...", last)
						}
					}
					for _, ev := range events {
						if len(ev) >= 2 && ((ev[0] == "uv" && ev[1] == "run") || (ev[0] == "flutter" && ev[1] == "gen-l10n")) {
							t.Fatalf("unexpected post-lock step ran: %v", ev)
						}
					}
				}
			})
		}
	}
}

func TestHeavyAppSetupRequiresEachActionInfraFileBeforeDelegation(t *testing.T) {
	actionFiles := []struct {
		action   string
		relative string
	}{
		{"development", "install.sh"},
		{"development", "provision/packages.sh"},
		{"development", "tools/cmd/project/setup.sh"},
	}
	for _, af := range actionFiles {
		for _, profile := range appSetupProfiles {
			t.Run(fmt.Sprintf("%s-%s-%s", af.action, af.relative, profile), func(t *testing.T) {
				tmpDir := t.TempDir()
				proj := appSetupMakeRoutingProject(t, tmpDir, profile, af.action+" "+strings.ReplaceAll(af.relative, "/", " "))
				if err := os.Remove(filepath.Join(proj, "third_party", "keroack", "infra", filepath.FromSlash(af.relative))); err != nil {
					t.Fatalf("remove %s: %v", af.relative, err)
				}
				appSetupCommitInfraChange(t, proj)
				logPath := filepath.Join(tmpDir, fmt.Sprintf("%s missing %s.log", profile, strings.ReplaceAll(af.relative, "/", "_")))

				res := infratest.TryBash(t, infratest.CmdOptions{
					Dir: tmpDir,
					Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
				}, filepath.Join(proj, "setup.sh"), af.action)

				if res.ExitCode == 0 {
					t.Fatalf("expected failure when %s is missing", af.relative)
				}
				wantMsg := af.relative + " must be a regular, non-symlinked file"
				if !strings.Contains(res.Stderr, wantMsg) {
					t.Fatalf("stderr %q missing %q", res.Stderr, wantMsg)
				}
				if _, err := os.Stat(logPath); !os.IsNotExist(err) {
					t.Fatalf("delegation log unexpectedly created at %s", logPath)
				}
			})
		}
	}
}

func TestHeavyAppSetupRequiresAppPlatformFilesBeforeDelegation(t *testing.T) {
	const relative = "scaffold/templates/registry.toml"
	for _, profile := range []string{"dart", "flutter", "python"} {
		t.Run(relative+"-"+profile, func(t *testing.T) {
			tmpDir := t.TempDir()
			proj := appSetupMakeRoutingProject(t, tmpDir, profile, "platform "+strings.ReplaceAll(relative, "/", " "))
			if err := os.Remove(filepath.Join(proj, "third_party", "keroack", "infra", filepath.FromSlash(relative))); err != nil {
				t.Fatalf("remove %s: %v", relative, err)
			}
			appSetupCommitInfraChange(t, proj)
			logPath := filepath.Join(tmpDir, profile+" missing registry.log")

			res := infratest.TryBash(t, infratest.CmdOptions{
				Dir: tmpDir,
				Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
			}, filepath.Join(proj, "setup.sh"), "development")

			if res.ExitCode == 0 {
				t.Fatalf("expected failure when %s is missing", relative)
			}
			wantMsg := relative + " must be a regular, non-symlinked file"
			if !strings.Contains(res.Stderr, wantMsg) {
				t.Fatalf("stderr %q missing %q", res.Stderr, wantMsg)
			}
			if _, err := os.Stat(logPath); !os.IsNotExist(err) {
				t.Fatalf("delegation log unexpectedly created at %s", logPath)
			}
		})
	}
}

func TestHeavyAppSetupRejectsSymlinkedDelegationPathBeforeExecution(t *testing.T) {
	for _, link := range []string{"third-party", "runner", "runner-parent"} {
		for _, profile := range appSetupProfiles {
			t.Run(link+"-"+profile, func(t *testing.T) {
				tmpDir := t.TempDir()
				proj := filepath.Join(tmpDir, profile+" setup project with spaces")
				if err := os.MkdirAll(proj, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", proj, err)
				}
				setup := filepath.Join(proj, "setup.sh")
				appSetupCopyRenderedSetup(t, appSetupBaseSetupPath(t), setup, profile, "", "", nil)
				logPath := filepath.Join(tmpDir, profile+" unsafe wrapper.log")
				unsafe := filepath.Join(tmpDir, profile+" unsafe wrapper.sh")
				appSetupWriteRoutingHelper(t, unsafe, "unsafe-wrapper")
				runner := filepath.Join(proj, "third_party", "keroack", "infra", "tools", "cmd", "project", "setup.sh")

				var target, linkPath, diagnostic string
				switch link {
				case "third-party":
					outside := filepath.Join(tmpDir, profile+" unsafe third party")
					if err := os.MkdirAll(outside, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", outside, err)
					}
					target = outside
					linkPath = filepath.Join(proj, "third_party")
					diagnostic = "third_party must be a regular, non-symlinked directory"
				case "runner":
					if err := os.MkdirAll(filepath.Dir(runner), 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", filepath.Dir(runner), err)
					}
					target = unsafe
					linkPath = runner
					diagnostic = "third_party/keroack/infra/tools/cmd/project/setup.sh must be a regular, non-symlinked file"
				case "runner-parent":
					outside := filepath.Join(tmpDir, profile+" unsafe tools")
					if err := os.MkdirAll(outside, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", outside, err)
					}
					appSetupCopyFile(t, unsafe, filepath.Join(outside, "setup.sh"))
					if err := os.MkdirAll(filepath.Dir(filepath.Dir(runner)), 0o755); err != nil {
						t.Fatalf("mkdir parent: %v", err)
					}
					target = outside
					linkPath = filepath.Dir(runner)
					diagnostic = "third_party/keroack/infra/tools/cmd/project must be a regular, non-symlinked directory"
				default:
					t.Fatalf("unexpected link kind %q", link)
				}
				if err := os.Symlink(target, linkPath); err != nil {
					t.Skipf("symlinks are unavailable: %v", err)
				}

				res := infratest.TryBash(t, infratest.CmdOptions{
					Dir: tmpDir,
					Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
				}, setup, "install", "all")

				if res.ExitCode == 0 {
					t.Fatalf("expected symlinked %s to fail", link)
				}
				if !strings.Contains(res.Stderr, diagnostic) {
					t.Fatalf("stderr %q missing %q", res.Stderr, diagnostic)
				}
				if _, err := os.Stat(logPath); !os.IsNotExist(err) {
					t.Fatalf("unsafe wrapper executed and wrote %s", logPath)
				}
			})
		}
	}
}

func TestHeavyAppSetupRejectsSymlinkedInfraExecutableParent(t *testing.T) {
	cases := []struct {
		name     string
		action   []string
		parent   string
		leaf     string
		sentinel string
	}{
		{"install-provision-packages", []string{"install", "all"}, "provision", "packages.sh", "outside-packages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			parentSlug := strings.ReplaceAll(tc.parent, "/", "-")
			proj := filepath.Join(tmpDir, "symlinked "+parentSlug+" project")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", proj, err)
			}
			setup := filepath.Join(proj, "setup.sh")
			appSetupCopyRenderedSetup(t, appSetupBaseSetupPath(t), setup, "python", "", "", nil)
			infra := filepath.Join(proj, "third_party", "keroack", "infra")
			setupDir := filepath.Join(infra, "tools", "cmd", "project")
			appSetupCopyFile(t, appSetupSharedSetupPath(t), filepath.Join(setupDir, "setup.sh"))
			appSetupWriteRoutingHelper(t, filepath.Join(infra, "install.sh"), "installer")
			outside := filepath.Join(tmpDir, "outside "+parentSlug)
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", outside, err)
			}
			appSetupWriteRoutingHelper(t, filepath.Join(outside, tc.leaf), tc.sentinel)
			if err := os.Symlink(outside, filepath.Join(infra, filepath.FromSlash(tc.parent))); err != nil {
				t.Skipf("symlinks are unavailable: %v", err)
			}
			// The stub trusts only a clean checkout at its gitlink: the symlink is committed there.
			appSetupCommitPinnedProject(t, proj)
			logPath := filepath.Join(tmpDir, "symlinked "+parentSlug+".log")

			res := infratest.TryBash(t, infratest.CmdOptions{
				Dir: tmpDir,
				Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
			}, setup, tc.action...)

			if res.ExitCode == 0 {
				t.Fatalf("expected symlinked %s parent to fail", tc.parent)
			}
			if !strings.Contains(res.Stderr, "third_party/keroack/infra/"+tc.parent) {
				t.Fatalf("stderr %q missing third_party/keroack/infra/%s", res.Stderr, tc.parent)
			}
			if _, err := os.Stat(logPath); err == nil {
				if strings.Contains(infratest.ReadText(t, logPath), tc.sentinel) {
					t.Fatalf("sentinel %q executed through symlinked parent", tc.sentinel)
				}
			}
		})
	}
}

func TestHeavyAppSetupHelpAvailableWithoutInitializedInfra(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"empty", nil},
		{"help-ignored", []string{"help", "ignored"}},
		{"short-h", []string{"-h"}},
		{"long-help-empty", []string{"--help", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			proj := filepath.Join(tmpDir, "offline help project")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", proj, err)
			}
			setup := filepath.Join(proj, "setup.sh")
			appSetupCopyRenderedSetup(t, appSetupBaseSetupPath(t), setup, "python", "", "", nil)

			res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir}, setup, tc.args...)
			if res.ExitCode != 0 {
				t.Fatalf("help exit code = %d (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stdout, "Project setup tasks") {
				t.Fatalf("stdout missing 'Project setup tasks':\n%s", res.Stdout)
			}
			// Git's own command initializes Infra; no wrapper of the project's does.
			if !strings.Contains(res.Stdout, "git submodule update --init --recursive") {
				t.Fatalf("stdout missing submodule init command:\n%s", res.Stdout)
			}
			if res.Stderr != "" {
				t.Fatalf("expected empty stderr, got %q", res.Stderr)
			}
		})
	}
}

func TestHeavyAppSetupRejectsMissingSharedRunnerBeforeVerification(t *testing.T) {
	tmpDir := t.TempDir()
	proj := filepath.Join(tmpDir, "missing runner project")
	if err := os.MkdirAll(filepath.Join(proj, "third_party", "keroack", "infra", "tools", "cmd", "project"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	setup := filepath.Join(proj, "setup.sh")
	appSetupCopyRenderedSetup(t, appSetupBaseSetupPath(t), setup, "python", "", "", nil)
	logPath := filepath.Join(tmpDir, "missing runner.log")

	res := infratest.TryBash(t, infratest.CmdOptions{
		Dir: tmpDir,
		Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
	}, setup, "verify")

	if res.ExitCode == 0 {
		t.Fatalf("expected missing runner to fail")
	}
	if !strings.Contains(res.Stderr, "third_party/keroack/infra/tools/cmd/project/setup.sh") {
		t.Fatalf("stderr %q missing shared runner path", res.Stderr)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("unexpected log file %s", logPath)
	}
}

func TestHeavyAppSetupPlainGitPreflightRejectsMutableInfraCheckout(t *testing.T) {
	cases := []struct {
		state      string
		diagnostic string
	}{
		{"wrong-gitlink", "is not checked out at its recorded gitlink"},
		{"dirty", "worktree is not clean"},
	}
	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			tmpDir := t.TempDir()
			proj := appSetupMakeRoutingProject(t, tmpDir, "python", tc.state+" infra")
			infra := filepath.Join(proj, "third_party", "keroack", "infra")
			if tc.state == "wrong-gitlink" {
				infratest.Git(t, infra, "commit", "-q", "--allow-empty", "-m", "unrecorded checkout commit")
			} else {
				infratest.WriteText(t, filepath.Join(infra, "provision", "packages.sh"), "consumer edit\n")
			}
			logPath := filepath.Join(tmpDir, tc.state+" infra.log")

			res := infratest.TryBash(t, infratest.CmdOptions{
				Dir: tmpDir,
				Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
			}, filepath.Join(proj, "setup.sh"), "refresh")

			if res.ExitCode == 0 {
				t.Fatalf("expected mutable infra (%s) to fail", tc.state)
			}
			if !strings.Contains(res.Stderr, tc.diagnostic) {
				t.Fatalf("stderr %q missing %q", res.Stderr, tc.diagnostic)
			}
			if tc.state == "wrong-gitlink" && !strings.Contains(res.Stderr, "run: git submodule update --init --recursive") {
				t.Fatalf("stderr %q missing submodule recovery hint", res.Stderr)
			}
			if _, err := os.Stat(logPath); !os.IsNotExist(err) {
				t.Fatalf("delegation log unexpectedly written at %s", logPath)
			}
		})
	}
}

func TestHeavyAppSetupRejectsRunnerOwnedActionExtrasBeforeSynchronization(t *testing.T) {
	for _, action := range []string{"development"} {
		t.Run(action, func(t *testing.T) {
			tmpDir := t.TempDir()
			proj := appSetupMakeRoutingProject(t, tmpDir, "python", action+" extra")
			logPath := filepath.Join(tmpDir, action+" extra.log")

			res := infratest.TryBash(t, infratest.CmdOptions{
				Dir: tmpDir,
				Env: map[string]string{"SETUP_ROUTING_LOG": infratest.PosixPath(logPath)},
			}, filepath.Join(proj, "setup.sh"), action, "unexpected")

			if res.ExitCode == 0 {
				t.Fatalf("expected unexpected argument to fail")
			}
			if _, err := os.Stat(logPath); err == nil {
				if events := appSetupReadLogEvents(t, logPath); len(events) != 0 {
					t.Fatalf("expected empty log, got %v", events)
				}
			}
		})
	}
}

func appSetupWorkflowLoad(t testing.TB, path string) (map[string]any, map[string]map[string]any, []string) {
	t.Helper()
	raw := infratest.ReadText(t, path)
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("unmarshal workflow %s: %v", path, err)
	}
	var rootNode yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &rootNode); err != nil {
		t.Fatalf("unmarshal workflow node %s: %v", path, err)
	}
	var jobOrder []string
	if len(rootNode.Content) > 0 && rootNode.Content[0].Kind == yaml.MappingNode {
		mapping := rootNode.Content[0].Content
		for i := 0; i+1 < len(mapping); i += 2 {
			if mapping[i].Value == "jobs" && mapping[i+1].Kind == yaml.MappingNode {
				jobsMapping := mapping[i+1].Content
				for j := 0; j+1 < len(jobsMapping); j += 2 {
					jobOrder = append(jobOrder, jobsMapping[j].Value)
				}
			}
		}
	}
	jobsRaw, ok := doc["jobs"].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing jobs mapping", path)
	}
	jobs := make(map[string]map[string]any, len(jobsRaw))
	for name, val := range jobsRaw {
		jobMap, ok := val.(map[string]any)
		if !ok {
			t.Fatalf("%s: job %q is not a mapping", path, name)
		}
		jobs[name] = jobMap
	}
	return doc, jobs, jobOrder
}

func appSetupWorkflowSteps(t testing.TB, job map[string]any) []map[string]any {
	t.Helper()
	rawSteps, ok := job["steps"].([]any)
	if !ok {
		t.Fatalf("job missing steps list: %v", job)
	}
	steps := make([]map[string]any, len(rawSteps))
	for i, s := range rawSteps {
		m, ok := s.(map[string]any)
		if !ok {
			t.Fatalf("step %d is not a mapping: %v", i, s)
		}
		steps[i] = m
	}
	return steps
}

func appSetupNamedSteps(t testing.TB, job map[string]any) map[string]map[string]any {
	t.Helper()
	steps := appSetupWorkflowSteps(t, job)
	named := make(map[string]map[string]any, len(steps))
	for _, s := range steps {
		name, ok := s["name"].(string)
		if !ok {
			t.Fatalf("step missing string name: %v", s)
		}
		if _, dup := named[name]; dup {
			t.Fatalf("duplicate step name %q", name)
		}
		named[name] = s
	}
	return named
}

func TestAppSetupFlutterWidgetTemplateExpectsWebRuntimeFlag(t *testing.T) {
	t.Parallel()
	// The Chrome lane's arguments (--platform chrome --no-pub --dart-define=...) are asserted by
	// running the lane in sdk_git_context_test.go; the template must read the define it gets.
	widget := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "starter", "flutter-app", "test", "app_test.dart"))
	_, afterPump, ok := strings.Cut(widget, "Future<void> _pumpApp(")
	if !ok {
		t.Fatalf("app_test.dart missing _pumpApp")
	}
	pump, _, ok := strings.Cut(afterPump, "Future<void> _setSurfaceSize")
	if !ok {
		t.Fatalf("app_test.dart missing _setSurfaceSize")
	}
	if !strings.Contains(pump, "expect(kIsWeb, _expectWebTestRuntime);") {
		t.Fatalf("_pumpApp missing expect(kIsWeb, _expectWebTestRuntime):\n%s", pump)
	}
}

func TestAppSetupApplicationWorkflowContractsAreStructural(t *testing.T) {
	t.Parallel()
	scaffold := infratest.RepoPath(t, "scaffold", "templates")
	stub := filepath.Join(scaffold, "toolchain", "bake", ".github", "workflows", "quality.yaml")
	source := infratest.ReadText(t, stub)
	if got := strings.Count(source, "@__INFRA_COMMIT__"); got != 2 {
		t.Fatalf("stub @__INFRA_COMMIT__ count = %d, want 2", got)
	}
	if _, err := os.Stat(filepath.Join(scaffold, "base", ".github", "workflows", "quality.yaml")); !os.IsNotExist(err) {
		t.Fatalf("base/.github/workflows/quality.yaml must not exist")
	}
	starterWorkflows, err := filepath.Glob(filepath.Join(scaffold, "starter", "*", ".github", "workflows", "quality.yaml"))
	if err != nil {
		t.Fatalf("glob starter quality workflows: %v", err)
	}
	if len(starterWorkflows) != 0 {
		t.Fatalf("starter quality workflows must not exist, found %v", starterWorkflows)
	}

	doc, jobs, jobOrder := appSetupWorkflowLoad(t, stub)
	onMap, ok := doc["on"].(map[string]any)
	if !ok {
		t.Fatalf("stub missing 'on' mapping: %v", doc)
	}
	dispatch, ok := onMap["workflow_dispatch"].(map[string]any)
	if !ok {
		t.Fatalf("stub missing workflow_dispatch mapping: %v", onMap)
	}
	inputs, _ := dispatch["inputs"].(map[string]any)
	targets, _ := inputs["targets"].(map[string]any)
	if targets["required"] != false || targets["type"] != "string" {
		t.Fatalf("unexpected workflow_dispatch.inputs.targets: %v", targets)
	}
	wantOrder := []string{"checks-arc", "checks-hosted", "quality"}
	if !slices.Equal(jobOrder, wantOrder) {
		t.Fatalf("stub job order = %v, want %v", jobOrder, wantOrder)
	}
	wantCheckoutWith := map[string]any{
		"persist-credentials": false,
		"fetch-depth":         0,
		"filter":              "blob:none",
	}
	for _, name := range []string{"checks-arc", "checks-hosted"} {
		if got := jobs[name]["timeout-minutes"]; got != "${{ fromJSON(vars.KEROACK_QUALITY_TIMEOUT_MINUTES || '45') }}" {
			t.Errorf("%s: expected a configurable 45-minute default, got %v", name, got)
		}
		steps := appSetupWorkflowSteps(t, jobs[name])
		if len(steps) != 2 {
			t.Fatalf("%s: expected 2 steps, got %d", name, len(steps))
		}
		checkout, bake := steps[0], steps[1]
		uses, _ := checkout["uses"].(string)
		if !strings.HasPrefix(uses, "actions/checkout@") {
			t.Fatalf("%s: checkout uses = %q", name, uses)
		}
		if !reflect.DeepEqual(checkout["with"], wantCheckoutWith) {
			t.Fatalf("%s: checkout with = %v, want %v", name, checkout["with"], wantCheckoutWith)
		}
		if bake["uses"] != "keroack/infra/.github/actions/bake@__INFRA_COMMIT__" {
			t.Fatalf("%s: bake uses = %v", name, bake["uses"])
		}
		wantBakeWith := map[string]any{"targets": "${{ inputs.targets }}"}
		if !reflect.DeepEqual(bake["with"], wantBakeWith) {
			t.Fatalf("%s: bake with = %v, want %v", name, bake["with"], wantBakeWith)
		}
	}
	if jobs["quality"]["name"] != "Project checks" {
		t.Fatalf("quality name = %v", jobs["quality"]["name"])
	}
	if !reflect.DeepEqual(jobs["quality"]["needs"], []any{"checks-arc", "checks-hosted"}) {
		t.Fatalf("quality needs = %v", jobs["quality"]["needs"])
	}
	if jobs["quality"]["if"] != "always() && vars.ACT != 'true'" {
		t.Fatalf("quality if = %v", jobs["quality"]["if"])
	}
	if appSetupNamedSteps(t, jobs["quality"])["Require selected Bake checks"]["shell"] != "bash" {
		t.Fatalf("quality step shell != bash")
	}

	rootDoc, rootJobs, rootOrder := appSetupWorkflowLoad(t, infratest.RepoPath(t, ".github", "workflows", "quality.yaml"))
	rootOn, _ := rootDoc["on"].(map[string]any)
	if !reflect.DeepEqual(rootOn["workflow_dispatch"], dispatch) {
		t.Fatalf("root workflow_dispatch != stub workflow_dispatch")
	}
	if !slices.Equal(rootOrder, wantOrder) {
		t.Fatalf("root job order = %v, want %v", rootOrder, wantOrder)
	}
	for _, name := range []string{"checks-arc", "checks-hosted"} {
		steps := appSetupWorkflowSteps(t, rootJobs[name])
		if len(steps) != 2 {
			t.Fatalf("root %s: expected 2 steps, got %d", name, len(steps))
		}
		checkout, bake := steps[0], steps[1]
		if !reflect.DeepEqual(checkout["with"], wantCheckoutWith) {
			t.Fatalf("root %s: checkout with = %v, want %v", name, checkout["with"], wantCheckoutWith)
		}
		if bake["run"] != "bash .github/actions/bake/bake.sh" {
			t.Fatalf("root %s: bake run = %v", name, bake["run"])
		}
	}
	// Infra releases with the script of the pushed commit, a consumer with that of its pin.
	release := appSetupNamedSteps(t, jobs["quality"])["Release new versions"]
	release["run"] = strings.Replace(release["run"].(string), "__INFRA_COMMIT__", "$GITHUB_SHA", 1)
	if !reflect.DeepEqual(rootJobs["quality"], jobs["quality"]) {
		t.Fatalf("root quality job != stub quality job")
	}
}

func TestHeavyAppSetupImageActionReadsDescriptorMappingNoDeployment(t *testing.T) {
	bash := infratest.RequireBash(t)
	cases := []struct {
		name    string
		mapping string
	}{
		{"none", ""},
		{"deployments", "deployments"},
		{"render_paths", "render_paths"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			proj := filepath.Join(tmpDir, "consumer")
			image := map[string]any{
				"repository":  "registry.example.invalid/team/application",
				"build_paths": []string{"Dockerfile"},
			}
			descriptor := map[string]any{
				"schema":    1,
				"bake_file": "docker-bake.json",
				"images":    map[string]any{"application": image},
			}
			switch tc.mapping {
			case "deployments":
				image["deployments"] = []map[string]any{
					{
						"file":       "deploy/base/deployment.yaml",
						"apiVersion": "apps/v1",
						"kind":       "Deployment",
						"name":       "application",
						"container":  "application",
					},
				}
			case "render_paths":
				descriptor["render_paths"] = []string{"deploy/overlays/development"}
			}
			infratest.WriteJSON(t, filepath.Join(proj, ".keroack", "images.json"), descriptor)
			infratest.Git(t, proj, "init", "-q", "-b", "main")
			infratest.Git(t, proj, "add", ".keroack/images.json")
			infratest.Git(t, proj, "commit", "-qm", "descriptor")

			infra := filepath.Join(tmpDir, "infra")
			for _, rel := range []string{
				".github/actions/images/prepare.sh",
				"tools/cmd/images/descriptor.jq",
				"tools/internal/images/scoped.sh",
				"tools/internal/lib/lib.sh",
				"tools/internal/lib/temporary.sh",
			} {
				appSetupCopyFile(t, infratest.RepoPath(t, filepath.FromSlash(rel)), filepath.Join(infra, filepath.FromSlash(rel)))
			}
			outputPath := filepath.Join(tmpDir, "github-output")

			res := infratest.TryCmd(t, infratest.CmdOptions{
				Dir: proj,
				// A run under local CI must not take the local CI branch.
				Env: map[string]string{
					"ACT":                            "",
					"KEROACK_LOCAL_IMAGE_REPOSITORY": "",
					"GITHUB_OUTPUT":                  outputPath,
					"GITHUB_ACTION_PATH":             filepath.Join(infra, ".github", "actions", "images"),
					"GITHUB_EVENT_NAME":              "pull_request",
					"GITHUB_HEAD_REF":                "feature",
				},
			}, bash, "--noprofile", "--norc", filepath.Join(infra, ".github", "actions", "images", "prepare.sh"))

			if tc.mapping != "" {
				if res.ExitCode == 0 {
					t.Fatalf("expected unsupported field %q to fail", tc.mapping)
				}
				if !strings.Contains(res.Stderr, "unsupported field") {
					t.Fatalf("stderr %q missing 'unsupported field'", res.Stderr)
				}
				return
			}
			if res.ExitCode != 0 {
				t.Fatalf("prepare.sh failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			if res.Stderr != "" {
				t.Fatalf("expected empty stderr, got %q", res.Stderr)
			}
			outputs := infratest.ParseGitHubFile(t, outputPath)
			if outputs["present"] != "true" {
				t.Fatalf("present = %q, want true", outputs["present"])
			}
			if _, hasDeployed := outputs["deployed"]; hasDeployed {
				t.Fatalf("deployed must not be in outputs: %v", outputs)
			}
			if outputs["client"] != "remote" {
				t.Fatalf("client = %q, want remote", outputs["client"])
			}
			if outputs["git_ref"] != "refs/heads/feature" {
				t.Fatalf("git_ref = %q, want refs/heads/feature", outputs["git_ref"])
			}
		})
	}
}

func TestAppSetupPackagedPythonTemplatesReinstallOwnDistribution(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"python-library", "python-service"} {
		cfg := infratest.ReadTOMLMap(t, infratest.RepoPath(t, "scaffold", "templates", "starter", kind, "pyproject.toml"))
		tool, _ := cfg["tool"].(map[string]any)
		uvCfg, _ := tool["uv"].(map[string]any)
		want := map[string]any{
			"reinstall-package": []any{"__PYTHON_DISTRIBUTION_NAME__"},
		}
		if !reflect.DeepEqual(uvCfg, want) {
			t.Fatalf("%s tool.uv = %#v, want %#v", kind, uvCfg, want)
		}
	}
}

func TestHeavyAppSetupLockedUvRefreshesPackagedSourceWithoutReinstallingDependencies(t *testing.T) {
	if _, err := exec.LookPath("uv"); err != nil {
		t.Skip("uv is not installed")
	}
	template := infratest.ReadTOML[struct {
		Tool struct {
			UV struct {
				ReinstallPackage []string `toml:"reinstall-package"`
			} `toml:"uv"`
		} `toml:"tool"`
	}](t, infratest.RepoPath(t, "scaffold", "templates", "starter", "python-library", "pyproject.toml"))
	reinstall := strings.ReplaceAll(template.Tool.UV.ReinstallPackage[0], "__PYTHON_DISTRIBUTION_NAME__", "own-package")

	tmpDir := t.TempDir()
	proj := filepath.Join(tmpDir, "packaged project")
	pkgDir := filepath.Join(proj, "src", "own_package")
	sourcePath := filepath.Join(pkgDir, "__init__.py")
	dataPath := filepath.Join(pkgDir, "data.txt")
	infratest.WriteText(t, sourcePath, "VALUE = \"one\"\n")
	infratest.WriteText(t, dataPath, "one\n")

	dependency := filepath.Join(tmpDir, "third_party-1.0-py3-none-any.whl")
	infratest.WriteZip(t, dependency,
		infratest.ArchiveEntry{Name: "third_party/__init__.py", Content: "VALUE = \"third-party\"\n"},
		infratest.ArchiveEntry{Name: "third_party-1.0.dist-info/METADATA", Content: "Metadata-Version: 2.1\nName: third-party\nVersion: 1.0\n"},
		infratest.ArchiveEntry{Name: "third_party-1.0.dist-info/WHEEL", Content: "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n"},
		infratest.ArchiveEntry{Name: "third_party-1.0.dist-info/RECORD", Content: ""},
	)

	pyproject := fmt.Sprintf(`[project]
name = "own-package"
version = "0.1.0"
requires-python = ">=3.14"
dependencies = ["third-party==1.0"]

[build-system]
requires = []
build-backend = "backend"
backend-path = ["."]

[tool.uv]
reinstall-package = [%q]

[tool.uv.sources]
third-party = { path = %q }
`, reinstall, filepath.ToSlash(dependency))
	infratest.WriteText(t, filepath.Join(proj, "pyproject.toml"), pyproject)
	infratest.WriteText(t, filepath.Join(proj, "backend.py"), `from pathlib import Path
from zipfile import ZipFile


def build_wheel(wheel_directory, config_settings=None, metadata_directory=None):
    del config_settings, metadata_directory
    destination = Path(wheel_directory) / "own_package-0.1.0-py3-none-any.whl"
    root = Path(__file__).parent
    records = (
        "own_package/__init__.py,,\n"
        "own_package/data.txt,,\n"
        "own_package-0.1.0.dist-info/METADATA,,\n"
        "own_package-0.1.0.dist-info/WHEEL,,\n"
        "own_package-0.1.0.dist-info/RECORD,,\n"
    )
    with ZipFile(destination, "w") as wheel:
        wheel.write(root / "src/own_package/__init__.py", "own_package/__init__.py")
        wheel.write(root / "src/own_package/data.txt", "own_package/data.txt")
        wheel.writestr(
            "own_package-0.1.0.dist-info/METADATA",
            "Metadata-Version: 2.1\nName: own-package\nVersion: 0.1.0\n",
        )
        wheel.writestr(
            "own_package-0.1.0.dist-info/WHEEL",
            "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
        )
        wheel.writestr("own_package-0.1.0.dist-info/RECORD", records)
    return destination.name
`)

	envRoot := filepath.Join(tmpDir, "project environment")
	uvEnv := map[string]string{
		"UV_CACHE_DIR":           filepath.Join(tmpDir, "uv cache"),
		"UV_PROJECT_ENVIRONMENT": envRoot,
		"UV_PYTHON":              pyVerPython(t),
		"UV_PYTHON_DOWNLOADS":    "never",
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: proj, Env: uvEnv}, "uv", "lock", "--offline")
	infratest.RunCmd(t, infratest.CmdOptions{Dir: proj, Env: uvEnv}, "uv", "sync", "--locked", "--offline", "--no-editable")

	sourceStat, err := os.Stat(sourcePath)
	if err != nil {
		t.Fatalf("stat source: %v", err)
	}
	dataStat, err := os.Stat(dataPath)
	if err != nil {
		t.Fatalf("stat data: %v", err)
	}
	infratest.WriteText(t, sourcePath, "VALUE = \"two\"\n")
	infratest.WriteText(t, dataPath, "two\n")
	if err := os.Chtimes(sourcePath, sourceStat.ModTime(), sourceStat.ModTime()); err != nil {
		t.Fatalf("chtimes source: %v", err)
	}
	if err := os.Chtimes(dataPath, dataStat.ModTime(), dataStat.ModTime()); err != nil {
		t.Fatalf("chtimes data: %v", err)
	}

	second := infratest.RunCmd(t, infratest.CmdOptions{Dir: proj, Env: uvEnv}, "uv", "sync", "--locked", "--offline", "--no-editable")
	activity := second.Stdout + "\n" + second.Stderr
	if !strings.Contains(activity, "own-package") {
		t.Fatalf("expected own-package reinstall activity:\n%s", activity)
	}
	if strings.Contains(activity, "third-party") {
		t.Fatalf("unexpected third-party reinstall activity:\n%s", activity)
	}

	pythonExe := filepath.Join(envRoot, "bin", "python")
	if runtime.GOOS == "windows" {
		pythonExe = filepath.Join(envRoot, "Scripts", "python.exe")
	}
	inspected := infratest.RunCmd(t, infratest.CmdOptions{Dir: proj}, pythonExe, "-c",
		"import importlib.resources, json, own_package, third_party; "+
			"print(json.dumps([own_package.VALUE, "+
			"importlib.resources.files(own_package).joinpath('data.txt').read_text(), "+
			"third_party.VALUE]))")
	var got []string
	if err := json.Unmarshal([]byte(inspected.Stdout), &got); err != nil {
		t.Fatalf("parse inspected JSON %q: %v", inspected.Stdout, err)
	}
	want := []string{"two", "two\n", "third-party"}
	if !slices.Equal(got, want) {
		t.Fatalf("inspected = %v, want %v", got, want)
	}
}

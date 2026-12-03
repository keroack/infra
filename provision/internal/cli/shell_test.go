package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/engine"
)

// shell runs a script the way direnv evaluates one, with its stdlib's functions recording what
// they are asked, and prints what the shell ends with.
func shell(t *testing.T, script, before string) string {
	t.Helper()
	driver := `watch_file() { printf 'watch=%s\n' "$@"; }
log_status() { printf 'status=%s\n' "$*"; }
PATH_add() { local i; for ((i = $#; i > 0; i--)); do PATH="${!i}:$PATH"; done; export PATH; }
` + before + "\n" + script + `
printf 'path=%s\n' "$PATH"
env | grep -E '^(UV_CACHE_DIR|SIZE|PROJECT_VERSION|VIRTUAL_ENV|KEROACK_BILLABLE_TESTS)=' | sort
`
	command := exec.Command("bash", "--noprofile", "--norc", "-c", driver)
	command.Env = []string{"PATH=/usr/bin:/bin"}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	return string(output)
}

func render(t *testing.T, environment engine.Environment, format, root string) (string, error) {
	t.Helper()
	var output strings.Builder
	err := writeShell(&output, environment, format, root, filepath.Join("..", "..", ".."))
	return output.String(), err
}

func TestDirenvReplacesTheShellsValuesAndPutsPackagesFirst(t *testing.T) {
	environment := engine.Environment{
		Variables:  map[string]string{"UV_CACHE_DIR": "/cache with spaces/uv", "SIZE": "10G"},
		Paths:      []string{"/packages/b", "/packages/a", "/packages/b"},
		WatchFiles: []string{"/state/receipt's"},
	}
	script, err := render(t, environment, "direnv", "")
	if err != nil {
		t.Fatal(err)
	}
	got := shell(t, script, "export SIZE=5G")
	for _, want := range []string{"watch=/state/receipt's", "path=/packages/b:/packages/a:/usr/bin:/bin",
		"UV_CACHE_DIR=/cache with spaces/uv", "SIZE=10G"} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestShellReplacesAndFailsWithTheEnvironment(t *testing.T) {
	script, err := render(t, engine.Environment{Variables: map[string]string{"SIZE": "10G"}, Paths: []string{"/packages"}}, "sh", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := shell(t, script, "export SIZE=5G"); !strings.Contains(got, "SIZE=10G\n") || !strings.Contains(got, "path=/packages:/usr/bin:/bin\n") {
		t.Errorf("a plain shell takes the packages' values:\n%s", got)
	}
	if _, err := render(t, engine.Environment{Error: "broken state", WatchFiles: []string{"/state"}}, "sh", ""); err == nil {
		t.Error("a failed activation fails a plain shell")
	}
	script, err = render(t, engine.Environment{Error: "broken state", WatchFiles: []string{"/state"}}, "direnv", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := shell(t, script, ""); !strings.Contains(got, "watch=/state\n") || !strings.Contains(got, "status=package defaults unavailable (broken state)") {
		t.Errorf("direnv still watches a failed activation and says what to run:\n%s", got)
	}
}

func TestEitherShellDropsAHeldBillableOptIn(t *testing.T) {
	for _, format := range []string{"direnv", "sh"} {
		script, err := render(t, engine.Environment{Variables: map[string]string{"SIZE": "10G"}}, format, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := shell(t, script, "export KEROACK_BILLABLE_TESTS=1"); strings.Contains(got, "KEROACK_BILLABLE_TESTS") {
			t.Errorf("%s keeps the shell's opt-in:\n%s", format, got)
		}
	}
}

func TestShellRefusesNamesAndValuesAShellMustNotTake(t *testing.T) {
	for _, environment := range []engine.Environment{
		{Variables: map[string]string{"LD_PRELOAD": "/x"}},
		{Variables: map[string]string{"BASH_ENV": "/x"}},
		{Variables: map[string]string{"DIRENV_DIR": "/x"}},
		{Variables: map[string]string{"bad name": "/x"}},
		{Variables: map[string]string{"GOOD": "line\nbreak"}},
		{Paths: []string{"relative/bin"}},
		{Paths: []string{"/a:/b"}},
	} {
		if _, err := render(t, environment, "direnv", ""); err == nil {
			t.Errorf("rendered %+v", environment)
		}
	}
}

func TestDirenvAddsTheProjectsVersionAndVirtualEnvironment(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("v1.2.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := render(t, engine.Environment{}, "direnv", root)
	if err != nil {
		t.Fatal(err)
	}
	if got := shell(t, script, ""); !strings.Contains(got, "PROJECT_VERSION=v1.2.3\n") || !strings.Contains(got, "status=no .venv yet") {
		t.Errorf("a project without a venv:\n%s", got)
	}
	python := filepath.Join(root, ".venv", "bin", "python")
	if err := os.MkdirAll(filepath.Dir(python), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(python, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("1.2.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err = render(t, engine.Environment{Paths: []string{"/packages"}}, "direnv", root)
	if err != nil {
		t.Fatal(err)
	}
	got := shell(t, script, "export PROJECT_VERSION=v0.0.1")
	for _, want := range []string{"VIRTUAL_ENV=" + filepath.Join(root, ".venv"), "path=" + filepath.Join(root, ".venv", "bin") + ":/packages:/usr/bin:/bin",
		"watch=" + filepath.Join(root, "version.txt"), "status=version.txt must contain exactly one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] version"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "PROJECT_VERSION=") {
		t.Errorf("an invalid version.txt unsets PROJECT_VERSION:\n%s", got)
	}
}

func TestDirenvExportsPrereleaseAndStaysQuietInComponentOnlyMonorepo(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("v1.2.3-rc.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := render(t, engine.Environment{}, "direnv", root)
	if err != nil {
		t.Fatal(err)
	}
	if got := shell(t, script, ""); !strings.Contains(got, "PROJECT_VERSION=v1.2.3-rc.1\n") {
		t.Errorf("prerelease version.txt not exported:\n%s", got)
	}
	for _, bad := range []string{"v1.2.3-dev.1\n", "v01.2.3\n", "v1.2.3-rc.01\n"} {
		if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		script, err = render(t, engine.Environment{}, "direnv", root)
		if err != nil {
			t.Fatal(err)
		}
		got := shell(t, script, "export PROJECT_VERSION=v0.0.1")
		if strings.Contains(got, "PROJECT_VERSION=") || !strings.Contains(got, "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]") {
			t.Errorf("invalid %q did not unset with diagnostic:\n%s", bad, got)
		}
	}

	// Component-only monorepo without root version.txt unsets PROJECT_VERSION silently.
	mono := t.TempDir()
	for rel, body := range map[string]string{
		".keroack/project.toml":     "[project]\nschema = 1\nname = \"mono\"\n\n[components.core]\npath = \"services/core/Cargo.toml\"\n",
		"pyproject.toml":            "[project]\nname = \"mono\"\nversion = \"0.0.0\"\n[tool.uv]\npackage = false\n",
		"uv.lock":                   "version = 1\n",
		"services/core/Cargo.toml":  "[workspace]\n",
		"services/core/Cargo.lock":  "version = 4\n",
		"services/core/version.txt": "v0.1.0\n",
	} {
		full := filepath.Join(mono, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script, err = render(t, engine.Environment{}, "direnv", mono)
	if err != nil {
		t.Fatal(err)
	}
	got := shell(t, script, "export PROJECT_VERSION=v0.0.1")
	if strings.Contains(got, "PROJECT_VERSION=") {
		t.Errorf("component-only monorepo kept PROJECT_VERSION:\n%s", got)
	}
	if strings.Contains(got, "version.txt must contain") {
		t.Errorf("component-only monorepo emitted missing-version diagnostic:\n%s", got)
	}
}

// A commit moves the index and the branch, which the environment never reads, so it costs no
// reload; a checkout of another commit still reloads it through HEAD.
func TestDirenvWatchesTheCheckoutsHeadButNotItsIndexOrBranch(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "first"}} {
		command := exec.Command("git", append([]string{"-C", root}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	script, err := render(t, engine.Environment{}, "direnv", root)
	if err != nil {
		t.Fatal(err)
	}
	got := shell(t, script, "")
	metadata := filepath.Join(root, ".git")
	if !strings.Contains(got, "watch="+filepath.Join(metadata, "HEAD")+"\n") {
		t.Errorf("HEAD is not watched:\n%s", got)
	}
	for _, unwatched := range []string{filepath.Join(metadata, "index"), filepath.Join(metadata, "refs", "heads", "main")} {
		if strings.Contains(got, "watch="+unwatched+"\n") {
			t.Errorf("%s is watched:\n%s", unwatched, got)
		}
	}
}

// The engine an Infra checkout serves watches the project's Git, not that checkout's: the stub
// watches the store that holds the view the engine runs from.
func TestDirenvWatchesNoGitOfTheInfraCheckoutTheEngineRunsFrom(t *testing.T) {
	var infra, project string
	for _, directory := range []*string{&infra, &project} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		command := exec.Command("git", "-C", root, "init", "-q")
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, output)
		}
		*directory = root
	}
	options := testOptions(t, engine.NewRecordingRuntime())
	options.RepositoryRoot = infra
	code, out, diagnostic := run(t, options, "env", "--format", "direnv", "--root", project)
	if code != 0 {
		t.Fatalf("env failed: %d %s", code, diagnostic)
	}
	if !strings.Contains(out, "'"+filepath.Join(project, ".git", "HEAD")+"'") {
		t.Errorf("the project's HEAD is not watched:\n%s", out)
	}
	if strings.Contains(out, filepath.Join(infra, ".git", "HEAD")) {
		t.Errorf("the Infra checkout's HEAD is watched:\n%s", out)
	}
}

func TestTheHostPathSpellsWindowsPathsAsGitBashTakesThem(t *testing.T) {
	for _, row := range []struct {
		value string
		posix bool
		want  string
	}{
		{`C:\Users\dev\packages`, true, "/c/Users/dev/packages"},
		{`C:\Users\dev\cache`, false, "C:/Users/dev/cache"},
		{`\\server\share\x`, false, "//server/share/x"},
		{"10G", false, "10G"},
		{"1 day", true, "1 day"},
	} {
		if got := hostPathOn("windows", row.value, row.posix); got != row.want {
			t.Errorf("%q posix=%v: %q, want %q", row.value, row.posix, got, row.want)
		}
	}
	if got := hostPathOn("linux", `C:\x`, true); got != `C:\x` {
		t.Errorf("elsewhere values stay: %q", got)
	}
}

func TestTheHostPathConversionUsesNativeAliasesOnly(t *testing.T) {
	for _, row := range []struct {
		host, value, want string
		posix             bool
	}{
		{"windows", `Z:/Mixed\SDK`, "/z/Mixed/SDK", true},
		{"windows", `\\server\share\SDK`, "//server/share/SDK", true},
		{"windows", `C:relative\SDK`, `C:relative\SDK`, true},
		{"windows", `1:\SDK`, `1:\SDK`, true},
		{"windows", `/already/posix`, `/already/posix`, false},
		{"darwin", `C:\SDK`, `C:\SDK`, true},
		{"freebsd", `C:\SDK`, `C:\SDK`, true},
		{"windows-x64", `C:\SDK`, `C:\SDK`, true},
	} {
		if got := hostPathOn(row.host, row.value, row.posix); got != row.want {
			t.Errorf("host=%s value=%q: %q want %q", row.host, row.value, got, row.want)
		}
	}
}

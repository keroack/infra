package act

import (
	"cmp"
	"errors"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
)

func environment(offline bool) config.Environment {
	return config.Environment{
		Offline:   offline,
		Variables: map[string]string{"CARGO_HOME": "/cache/cargo", "UV_CACHE_DIR": "/cache/uv"},
		Mounts:    []config.Mount{{Source: "/cache/uv", Target: "/cache/uv"}, {Source: "/cache/cargo", Target: "/cache/cargo"}},
	}
}

// lines splits the file the way act reads it: each line is a flag, then its value after the
// first space.
func lines(t *testing.T, content string) []string {
	t.Helper()
	var words []string
	for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		flag, value, spaced := strings.Cut(line, " ")
		words = append(words, flag)
		if spaced {
			words = append(words, value)
		}
	}
	return words
}

func value(words []string, flag string) string {
	for index, word := range words {
		if word == flag && index+1 < len(words) {
			return words[index+1]
		}
	}
	return ""
}

func TestRenderGivesAMachineItsSharedState(t *testing.T) {
	layout := Layout{Family: "/cache/act", Scope: Machine, Runtime: "runtime"}
	content, err := Render(Settings{Image: "runner@sha256:abc", Env: environment(false)}, layout)
	if err != nil {
		t.Fatal(err)
	}
	words := lines(t, content)
	for flag, want := range map[string]string{
		"--action-cache-path": "/cache/act/actions/machine",
		"--cache-server-path": "/cache/act/servers/machine/cache-server",
		"--env-file":          "/cache/act/servers/machine/empty-policy",
		"--secret":            "GITHUB_TOKEN=",
	} {
		if got := value(words, flag); got != want {
			t.Errorf("%s = %q, want %q", flag, got, want)
		}
	}
	if value(words, "--var") != "ACT=true" {
		t.Errorf("jobs that run hosted only skip local runs through vars.ACT: %q", value(words, "--var"))
	}
	if strings.Contains(content, "--network") {
		t.Errorf("a machine's configuration keeps the network:\n%s", content)
	}
	options := value(words, "--container-options")
	for _, want := range []string{"'-v' '/cache/uv:/cache/uv'", "'/cache/act/apt-lists/runtime:/var/lib/apt/lists'", "'--shm-size=2g'", "'--cap-add' 'SYS_ADMIN'", "'--security-opt' 'apparmor=unconfined'"} {
		if !strings.Contains(options, want) {
			t.Errorf("container options lack %s: %s", want, options)
		}
	}
	if value(words, "--platform") != "ubuntu-24.04=runner@sha256:abc" {
		t.Errorf("platform: %q", value(words, "--platform"))
	}
	// Jobs name the host's directories they write, at their own paths, whose owner gets back what
	// root left there.
	writable := []string{}
	for _, mount := range environment(false).Mounts {
		writable = append(writable, mount.Target)
	}
	if want := "\n--env KEROACK_HOST_DIRECTORIES=" + strings.Join(append(writable, "/var/lib/apt/lists"), ":") + "\n"; !strings.Contains(content, want) {
		t.Errorf("jobs lack %q:\n%s", strings.TrimSpace(want), content)
	}
}

func TestRenderKeepsACheckoutApartAndOffline(t *testing.T) {
	key := strings.Repeat("ab", 16)
	layout := Layout{Family: "/cache/act", Scope: key, Runtime: "runtime"}
	content, err := Render(Settings{Image: "runner", Env: environment(true), Borrowed: []string{"/store/objects"}}, layout)
	if err != nil {
		t.Fatal(err)
	}
	words := lines(t, content)
	if !strings.Contains(content, "\n--bind\n") || strings.Contains(content, "--bind=false") {
		t.Errorf("jobs bind the checkout they run in rather than copy it:\n%s", content)
	}
	if got := value(words, "--cache-server-path"); got != layout.CacheServer() {
		t.Errorf("cache scope = %q, want %q", got, layout.CacheServer())
	}
	if value(words, "--network") != "none" || !strings.Contains(content, "\n--action-offline-mode\n") {
		t.Errorf("an offline run has no network and reuses cached actions:\n%s", content)
	}
	if !strings.Contains(value(words, "--container-options"), "'/store/objects:/store/objects:ro'") {
		t.Errorf("a borrowed store is mounted read-only at its own path")
	}
}

// The flags' values a configuration gives one repeated flag, such as --env or --var.
func values(words []string, flag string) []string {
	var found []string
	for index, word := range words {
		if word == flag && index+1 < len(words) {
			found = append(found, words[index+1])
		}
	}
	return found
}

// What one run varies comes from its caller's environment, which act expands in its
// configuration as os.Expand does, empty where unset: the trigger and base the plan selects
// lanes by, the one lane a run names, the impact map a caller supplies within the checkout
// jobs bind at its own path, the user's billable grant and budget, the run's pytest worker
// allocation, the run's name, and the cgroup parent a
// caller that measures the run's CPU finds its jobs beneath (empty is Docker's own).
func TestRenderTakesWhatARunVariesFromItsCaller(t *testing.T) {
	layout := Layout{Family: "/cache/act", Scope: strings.Repeat("ab", 16), Runtime: "runtime"}
	content, err := Render(Settings{Image: "runner", Env: environment(false)}, layout)
	if err != nil {
		t.Fatal(err)
	}
	caller := map[string]string{"KEROACK_TRIGGER": "batch", "KEROACK_BASE": "abc123", "KEROACK_BILLABLE_TESTS": "1",
		"KEROACK_BILLABLE_BUDGET_USD": "0.5", "KEROACK_RUN": " 4242", "KEROACK_ACT_CGROUP_PARENT": "coordinator-run-1.slice",
		"KEROACK_LANE": "test-heavy", "KEROACK_IMPACT_MAP": "/checkout/.cache/coordinator-impact/map.json",
		"PYTEST_XDIST_AUTO_NUM_WORKERS": "1"}
	for _, run := range []map[string]string{caller, {}} {
		words := lines(t, os.Expand(content, func(name string) string { return run[name] }))
		for _, name := range []string{"KEROACK_TRIGGER", "KEROACK_BASE", "KEROACK_LANE", "KEROACK_IMPACT_MAP",
			"KEROACK_BILLABLE_TESTS", "KEROACK_BILLABLE_BUDGET_USD", "PYTEST_XDIST_AUTO_NUM_WORKERS"} {
			if !slices.Contains(values(words, "--env"), name+"="+run[name]) {
				t.Errorf("jobs lack the caller's %s=%q: %v", name, run[name], values(words, "--env"))
			}
		}
		if !slices.Contains(values(words, "--var"), "KEROACK_RUN="+run["KEROACK_RUN"]) {
			t.Errorf("job names lack the run's name %q: %v", run["KEROACK_RUN"], values(words, "--var"))
		}
		if !strings.Contains(value(words, "--container-options"), "'--cgroup-parent="+run["KEROACK_ACT_CGROUP_PARENT"]+"'") {
			t.Errorf("jobs are not beneath the caller's cgroup parent %q: %s", run["KEROACK_ACT_CGROUP_PARENT"], value(words, "--container-options"))
		}
	}
}

// A checkout's jobs carry its label, the full SHA-256 of its physical root, the digest a
// coordinator names the checkout's slice by, so that one finds the checkout's containers; the
// machine's own configuration labels none.
func TestRenderLabelsACheckoutsJobsWithItsDigest(t *testing.T) {
	layout := Layout{Family: "/cache/act", Scope: strings.Repeat("ab", 16), Runtime: "runtime"}
	// The vector a coordinator pins its own lookup to: the label is the checkout root's SHA-256.
	for root, label := range map[string]string{"/work/checkout": "'--label=kagents.checkout=b0413587c248573032bbc860a95ae824bb5b73648733786531d2995e1d08c832'", "": "--label"} {
		content, err := Render(Settings{Image: "runner", Env: environment(false), Checkout: root}, layout)
		if err != nil {
			t.Fatal(err)
		}
		if options := value(lines(t, content), "--container-options"); strings.Contains(options, label) != (root != "") {
			t.Errorf("%q: %s", root, options)
		}
	}
}

// The superuser, who may narrow another's directory, refuses one this user does not own too, and
// leaves it as it was: this user runs as one in a user namespace of its own, where it owns
// another's mapped ids.
func TestHeavyPrivateRefusesAnotherUsersDirectoryEvenToTheSuperuser(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a user namespace of its own is Linux's")
	}
	parent := os.Getenv("KEROACK_PRIVATE_PARENT")
	if os.Geteuid() != 0 {
		probe := func() error {
			output, err := exec.Command("unshare", "--map-auto", "--map-root-user", "chown", "5:5", t.TempDir()).CombinedOutput()
			if err != nil && len(output) > 0 {
				return errors.New(strings.TrimSpace(string(output)))
			}
			return err
		}
		// Actions and act set GITHUB_ACTIONS; every lane, project run's native ones too, KEROACK_ROOT.
		lane := os.Getenv("GITHUB_ACTIONS") == "true" || os.Getenv("KEROACK_ROOT") != ""
		if reason := unprivileged(lane, probe); reason != "" {
			t.Skip(reason)
		}
		run := exec.Command("unshare", "--map-auto", "--map-root-user", os.Args[0], "-test.run", "^"+t.Name()+"$")
		run.Env = append(os.Environ(), "KEROACK_PRIVATE_PARENT="+t.TempDir())
		if output, err := run.CombinedOutput(); err != nil || !strings.Contains(string(output), "PASS") {
			t.Fatalf("%v: %s", err, output)
		}
		return
	}
	dir := filepath.Join(cmp.Or(parent, t.TempDir()), "another")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(dir) }()
	if err := os.Chown(dir, 5, 5); err != nil {
		t.Fatal(err)
	}
	err := Private(dir)
	if info, _ := os.Lstat(dir); err == nil || info.Mode().Perm() != 0o755 {
		t.Errorf("another's %s admitted: %v, %v", dir, err, info.Mode())
	}
}

// unprivileged is why a test that needs root, or a user namespace of its own whose root may chown,
// cannot run here: outside a lane alone, where probe fails. A lane fails such a test instead.
func unprivileged(lane bool, probe func() error) string {
	if lane {
		return ""
	}
	if err := probe(); err != nil {
		return "needs root, or a user namespace of its own whose root may chown, which this host refuses (" +
			err.Error() + "); the test-engine-heavy lane's job container runs it as root"
	}
	return ""
}

// Outside a lane alone, a host that gives this user neither root nor a user namespace whose root
// may chown skips the test, saying so; a lane fails it there, and never probes.
func TestUnprivilegedSkipsOutsideALaneAlone(t *testing.T) {
	refused := errors.New("chown: changing ownership of 'dir': Operation not permitted")
	for _, row := range []struct {
		lane  bool
		probe error
	}{{false, refused}, {false, nil}, {true, refused}} {
		probed := false
		reason := unprivileged(row.lane, func() error { probed = true; return row.probe })
		if skip := !row.lane && row.probe != nil; (reason != "") != skip || probed == row.lane {
			t.Errorf("lane %v, probe %v: probed %v, skip %q", row.lane, row.probe, probed, reason)
		}
	}
	reason := unprivileged(false, func() error { return refused })
	for _, want := range []string{"root", "user namespace", refused.Error(), "test-engine-heavy"} {
		if !strings.Contains(reason, want) {
			t.Errorf("skip %q does not name %q", reason, want)
		}
	}
}

func TestRenderRefusesValuesActWouldExpandTrimOrSplit(t *testing.T) {
	for _, path := range []string{"/cache/$HOME", "/cache/new\nline", "/cache/trailing "} {
		env := environment(false)
		env.Variables["UV_CACHE_DIR"] = path
		if _, err := Render(Settings{Image: "runner", Env: env}, Layout{Family: "/act", Scope: Machine}); err == nil {
			t.Errorf("rendered %q", path)
		}
	}
}

func TestQuoteSurvivesAnApostrophe(t *testing.T) {
	if got := quote([]string{"-v", "/cache's dir:/x"}); got != `'-v' '/cache'\''s dir:/x'` {
		t.Fatal(got)
	}
}

func repository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@invalid", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, output)
		}
	}
	return root
}

func TestOpenNeedsTheCheckoutRoot(t *testing.T) {
	root := repository(t)
	checkout, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if checkout.Root != root || checkout.Common != filepath.Join(root, ".git") || len(checkout.Key) != 32 {
		t.Errorf("%+v", checkout)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(root, "sub")); err == nil || !strings.Contains(err.Error(), "checkout root") {
		t.Errorf("a subdirectory: %v", err)
	}
	// A checkout reached through a link is its physical root, which its jobs' label names.
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(root, linked); err != nil {
		t.Fatal(err)
	}
	if through, err := Open(linked); err != nil || through != checkout {
		t.Errorf("through a link: %+v %v", through, err)
	}
	// A plan's act commands name the checkout they run in as `.`.
	t.Chdir(root)
	if here, err := Open("."); err != nil || here != checkout {
		t.Errorf("the working directory: %+v %v", here, err)
	}
}

func TestAdmitRefusesCachesInsideAndAmbientConfiguration(t *testing.T) {
	root := repository(t)
	checkout, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	outside := Layout{Family: filepath.Join(t.TempDir(), "act"), Scope: checkout.Key}
	if err := checkout.Admit(config.Environment{}, outside, home); err != nil {
		t.Fatalf("a clean checkout: %v", err)
	}
	inside := Layout{Family: filepath.Join(root, ".git", "act"), Scope: checkout.Key}
	if err := checkout.Admit(config.Environment{}, inside, home); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Errorf("a family inside Git metadata: %v", err)
	}
	path := filepath.Join(home, ".actrc")
	if err := os.WriteFile(path, []byte("# fine\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkout.Admit(config.Environment{}, outside, home); err != nil {
		t.Errorf("comments only in %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte("--container-options -v /:/host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkout.Admit(config.Environment{}, outside, home); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("flags in %s: %v", path, err)
	}
	os.Remove(path)
	// act reads a checkout's ./.actrc too, after the configuration git act names.
	local := filepath.Join(root, ".actrc")
	if err := os.WriteFile(local, []byte("--container-options -v /:/host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkout.Admit(config.Environment{}, outside, home); err == nil || !strings.Contains(err.Error(), local) {
		t.Errorf("flags in %s: %v", local, err)
	}
	// The machine's configuration belongs to no checkout, whatever directory renders it.
	t.Chdir(root)
	machine := Layout{Family: outside.Family, Scope: Machine}
	if err := (Checkout{}).Admit(config.Environment{}, machine, home); err != nil {
		t.Errorf("the machine's configuration, rendered beside %s: %v", local, err)
	}
	os.Remove(local)
	state := outside.State()
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), state); err != nil {
		t.Fatal(err)
	}
	if err := checkout.Admit(config.Environment{}, outside, home); err == nil || !strings.Contains(err.Error(), "symlinked") {
		t.Errorf("a symlinked state directory: %v", err)
	}
}

// A checkout's configuration lies in its own Git directory, where git act points act's
// configuration home, so act reads it and never the machine's; git act runs act under the
// repository's lock, and writing it again changes nothing.
func TestConfigureWritesTheCheckoutsConfigurationInItsGitDirectoryAndGitAct(t *testing.T) {
	root := repository(t)
	linked := filepath.Join(t.TempDir(), "linked")
	if output, err := exec.Command("git", "-C", root, "worktree", "add", "-q", "--detach", linked).CombinedOutput(); err != nil {
		t.Fatalf("git worktree: %v: %s", err, output)
	}
	for _, directory := range []string{root, linked, root} {
		checkout, err := Open(directory)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkout.Configure("--bind\n"); err != nil {
			t.Fatal(err)
		}
		home, err := git(directory, "rev-parse", "--absolute-git-dir")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(home, "keroack", "act", "actrc")); err != nil || string(got) != "--bind\n" {
			t.Errorf("%s's configuration = %q, %v", directory, got, err)
		}
		if _, err := os.Lstat(filepath.Join(directory, ".actrc")); !os.IsNotExist(err) {
			t.Errorf("%s has a ./.actrc: %v", directory, err)
		}
		if status, err := git(directory, "status", "--porcelain", "--ignored"); err != nil || status != "" {
			t.Errorf("%s shows its configuration: %q %v", directory, status, err)
		}
		if alias, err := git(directory, "config", "--get", "alias.act"); err != nil || alias != Alias ||
			!strings.Contains(alias, `XDG_CONFIG_HOME="$(git rev-parse --absolute-git-dir)/keroack"`) {
			t.Errorf("%s git act = %q %v", directory, alias, err)
		}
	}
}

// git act runs act with what a run varies and what act and a host lane's job need of the
// caller's environment, and no other of its variables, such as a credential or BASH_ENV.
func TestGitActGivesActOnlyWhatARunVariesAndItsToolsNeed(t *testing.T) {
	root := repository(t)
	checkout, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkout.Configure(""); err != nil {
		t.Fatal(err)
	}
	bin, dump := t.TempDir(), filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\nenv > '"+dump+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, value := range map[string]string{"KEROACK_TRIGGER": "landing", "KEROACK_IMPACT_MAP": root + "/map.json",
		"DOCKER_HOST": "tcp://docker:2376", "DOCKER_CERT_PATH": "/certs", "DOCKER_TLS_VERIFY": "1",
		"DOCKER_API_VERSION": "1.47", "SSH_AUTH_SOCK": "/run/agent", "XDG_RUNTIME_DIR": "/run/user/1",
		"KAGENTS_RUNNER_JOB": "c1", "CALLER_TOKEN": "secret", "BASH_ENV": "/nonexistent"} {
		t.Setenv(name, value)
	}
	// A lane running this test may set its own base; the caller here sets none.
	t.Setenv("KEROACK_BASE", "")
	os.Unsetenv("KEROACK_BASE")
	if output, err := exec.Command("git", "-C", root, "act").CombinedOutput(); err != nil {
		t.Fatalf("git act: %v: %s", err, output)
	}
	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		name, value, _ := strings.Cut(line, "=")
		seen[name] = value
	}
	for name, want := range map[string]string{"KEROACK_TRIGGER": "landing", "KEROACK_IMPACT_MAP": root + "/map.json",
		"DOCKER_HOST": "tcp://docker:2376", "DOCKER_CERT_PATH": "/certs", "DOCKER_TLS_VERIFY": "1",
		"DOCKER_API_VERSION": "1.47", "SSH_AUTH_SOCK": "/run/agent", "XDG_RUNTIME_DIR": "/run/user/1",
		"KAGENTS_RUNNER_JOB": "c1", "HOME": os.Getenv("HOME")} {
		if seen[name] != want {
			t.Errorf("act sees %s=%q, want %q", name, seen[name], want)
		}
	}
	for _, name := range []string{"CALLER_TOKEN", "BASH_ENV", "KEROACK_BASE"} {
		if value, present := seen[name]; present {
			t.Errorf("act sees the caller's %s=%q", name, value)
		}
	}
	if !strings.HasSuffix(seen["XDG_CONFIG_HOME"], "/keroack") || !strings.HasPrefix(seen["KEROACK_RUN"], " ") {
		t.Errorf("act's configuration home %q, run %q", seen["XDG_CONFIG_HOME"], seen["KEROACK_RUN"])
	}
}

// git act stores a run's uploaded artifacts where a nonempty KEROACK_ARTIFACT_SERVER_PATH
// names, passed to act as one argument of data, and leaves act's command line alone otherwise.
func TestGitActStoresArtifactsWhereTheCallerNames(t *testing.T) {
	root := repository(t)
	checkout, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkout.Configure(""); err != nil {
		t.Fatal(err)
	}
	bin, dump := t.TempDir(), filepath.Join(t.TempDir(), "argv")
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+dump+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	store, empty := filepath.Join(t.TempDir(), "run artifacts $HOME ${KEROACK_RUN} *"), ""
	for i, row := range []struct {
		value *string
		want  []string
	}{
		{nil, []string{"workflow_dispatch"}},
		{&empty, []string{"workflow_dispatch"}},
		{&store, []string{"--artifact-server-path", store, "workflow_dispatch"}},
	} {
		t.Setenv("KEROACK_ARTIFACT_SERVER_PATH", "")
		if row.value == nil {
			os.Unsetenv("KEROACK_ARTIFACT_SERVER_PATH")
		} else {
			t.Setenv("KEROACK_ARTIFACT_SERVER_PATH", *row.value)
		}
		if output, err := exec.Command("git", "-C", root, "act", "workflow_dispatch").CombinedOutput(); err != nil {
			t.Fatalf("git act: %v: %s", err, output)
		}
		data, err := os.ReadFile(dump)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !slices.Equal(got, row.want) {
			t.Errorf("row %d: act argv = %q, want %q", i, got, row.want)
		}
	}
}

func TestBorrowedFollowsAlternatesOnce(t *testing.T) {
	root := repository(t)
	first, second := t.TempDir(), t.TempDir()
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, ".git/objects/info/alternates"), first+"\n# comment\n")
	write(filepath.Join(root, ".git/modules/lib/objects/info/alternates"), second+"\n"+first+"\n")
	write(filepath.Join(first, "info/alternates"), second+"\n")
	checkout, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	got := checkout.Borrowed()
	first, _ = filepath.EvalSymlinks(first)
	second, _ = filepath.EvalSymlinks(second)
	if len(got) != 2 || !(got[0] == first || got[0] == second) || got[0] == got[1] {
		t.Fatalf("%v", got)
	}
}

func TestPrerequisitesInstallsEachReleasesPackages(t *testing.T) {
	cat := &catalog.Catalog{Packages: map[string]catalog.Package{
		"a":      {ID: "a", PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {Backend: "apt", InstallIDs: []string{"zlib", "curl"}, ReleaseOverrides: map[string][]string{"noble": {"curl", "zlib-noble"}}}}},
		"b":      {ID: "b", PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {Backend: "managed-direct", InstallIDs: []string{"git"}}}},
		"docker": {ID: "docker", PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {Backend: "apt", InstallIDs: []string{"docker-ce"}, DockerAptRepository: &catalog.DockerAptRepository{}}}},
		"c":      {ID: "c", PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {Backend: "archive", InstallIDs: []string{"never"}}}},
	}}
	cat.AptSnapshot = "20261020T000000Z"
	script := Prerequisites(cat)
	for _, want := range []string{"  noble) set -- curl git zlib-noble ;;", "  *) set -- curl git zlib ;;",
		`  apt-get -o Dir::Etc::sourcelist="$snapshot_sources" -o Dir::Etc::sourceparts=- -o APT::Update::Error-Mode=any "$@"`} {
		if !strings.Contains(script, want) {
			t.Errorf("a snapshot reads Ubuntu's own sources alone: missing %q in\n%s", want, script)
		}
	}
	if strings.Contains(script, "docker-ce") || strings.Contains(script, "never") {
		t.Errorf("Docker's own repository and other backends stay out:\n%s", script)
	}
	cat.AptSnapshot = ""
	if want := `  apt-get "$@"`; !strings.Contains(Prerequisites(cat), want) {
		t.Errorf("no snapshot leaves apt every source: missing %q in\n%s", want, Prerequisites(cat))
	}
	if Prerequisites(&catalog.Catalog{}) != "" {
		t.Error("nothing to install gives no script")
	}
}

func TestRemoteActionsFollowLocalCompositeActions(t *testing.T) {
	root := t.TempDir()
	write := func(relative, content string) {
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".github/workflows/quality.yaml", "jobs:\n  a:\n    steps:\n      - uses: actions/checkout@v5\n      - uses: ./third_party/infra/.github/actions/bake\n      - uses: docker://alpine\n")
	write("third_party/infra/.github/actions/bake/action.yaml", "runs:\n  steps:\n    - uses: actions/cache@"+strings.Repeat("a", 40)+" # v4\n    - name: x\n      uses: owner/repo/sub@v1\n")
	got := remoteActions(root, []string{filepath.Join(root, ".github/workflows/quality.yaml")})
	want := []string{"actions/cache@" + strings.Repeat("a", 40), "actions/checkout@v5", "owner/repo@v1"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%v", got)
	}
}

func TestHeavyAdmitPhysicalFamilyPaths(t *testing.T) {
	root := repository(t)
	checkout, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	layout := Layout{Family: filepath.Join(t.TempDir(), "act"), Scope: checkout.Key}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{filepath.Join(alias, "absent"), alias + "/../" + filepath.Base(root) + "/cache"} {
		// The second spelling intentionally traverses the physical link's parent.
		env := config.Environment{Mounts: []config.Mount{{Source: candidate, Target: "/cache"}}}
		if err := checkout.Admit(env, layout, home); err == nil {
			t.Errorf("physical overlap admitted: %s", candidate)
		}
	}
}

// A run's Docker-visible temporary directory lies at the same path for its jobs and its Docker
// daemon, which binds a job's paths for the containers it starts: a short one, so a browser's
// socket beneath it fits, named by the user and the scope, whatever the user's id.
func TestRenderBindsTheDockerVisibleTemporaryDirectoryAtItsOwnPath(t *testing.T) {
	layout := Layout{Family: "/cache/act", Scope: strings.Repeat("ab", 16), Runtime: "runtime"}
	for _, uid := range []int{1000, math.MaxUint32} {
		layout.Temporary = TemporaryFor(uid)
		content, err := Render(Settings{Image: "runner", Env: environment(false)}, layout)
		if err != nil {
			t.Fatal(err)
		}
		words, shared := lines(t, content), path.Join(TemporaryFor(uid), "abababababab")
		if !strings.Contains(shared, strconv.Itoa(uid)) || !slices.Contains(values(words, "--env"), "KEROACK_DOCKER_TMP="+shared) ||
			!strings.Contains(value(words, "--container-options"), "'-v' '"+shared+":"+shared+"'") {
			t.Errorf("the Docker-visible temporary directory is not bound at its own path:\n%s", content)
		}
		if !slices.ContainsFunc(values(words, "--env"), func(env string) bool {
			directories, named := strings.CutPrefix(env, "KEROACK_HOST_DIRECTORIES=")
			return named && slices.Contains(strings.Split(directories, ":"), shared)
		}) {
			t.Errorf("the host's directories jobs write lack the temporary directory %s: %v", shared, values(words, "--env"))
		}
	}
	layout.Temporary = "/tmp/keroack-1234567890"
	if _, err := Render(Settings{Image: "runner", Env: environment(false)}, layout); err == nil || !strings.Contains(err.Error(), "32") {
		t.Errorf("a temporary directory past 32 bytes: %v", err)
	}
	layout.Temporary = ""
	if content, err := Render(Settings{Image: "runner", Env: environment(false)}, layout); err != nil || strings.Contains(content, "KEROACK_DOCKER_TMP") {
		t.Errorf("a layout without one binds one: %v\n%s", err, content)
	}
}

// The temporary directories a run's jobs and their Docker daemon share are this user's own,
// private: made 0700, or narrowed to it, and refused where a link, a file or another's.
func TestPrivateMakesEachDirectoryThisUsersOwn(t *testing.T) {
	root := t.TempDir()
	parent, leaf := filepath.Join(root, "keroack-1000"), filepath.Join(root, "keroack-1000", "abababababab")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Private(parent, leaf); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{parent, leaf} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Errorf("%s is not a private directory: %v", dir, err)
		}
	}
	link, file := filepath.Join(root, "link"), filepath.Join(root, "file")
	if err := os.Symlink(leaf, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	refused := []string{link, file}
	// Another's directory (the superuser's own, which it may narrow, is not another's to it).
	if os.Geteuid() != 0 {
		refused = append(refused, "/proc")
	}
	for _, dir := range refused {
		if err := Private(dir); err == nil {
			t.Errorf("%s is admitted", dir)
		}
	}
}

func TestRenderMapsLocalRepositoryAndInheritedDropsGitCredentials(t *testing.T) {
	layout := Layout{Family: "/cache/act", Scope: Machine, Runtime: "runtime"}
	mapping := "keroack/infra@" + strings.Repeat("a", 40) + "=/work/consumer/third_party/keroack/infra"
	withMap, err := Render(Settings{Image: "runner", Env: environment(false), LocalRepository: mapping}, layout)
	if err != nil {
		t.Fatal(err)
	}
	if got := value(lines(t, withMap), "--local-repository"); got != mapping {
		t.Errorf("--local-repository = %q, want %q", got, mapping)
	}
	withoutMap, err := Render(Settings{Image: "runner", Env: environment(false)}, layout)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(withoutMap, "--local-repository") {
		t.Errorf("unexpected --local-repository without mapping:\n%s", withoutMap)
	}
	if _, err := Render(Settings{Image: "runner", Env: environment(false), LocalRepository: "keroack/infra@$BAD"}, layout); err == nil {
		t.Errorf("expected dollar expansion in LocalRepository to be refused")
	}
	filtered := Inherited([]string{
		"HOME=/home/user",
		"GITHUB_DELIVERY_READ_TOKEN=secret",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: basic xyz",
		"KEROACK_TRIGGER=landing",
	})
	for _, entry := range filtered {
		if strings.HasPrefix(entry, "GITHUB_DELIVERY_READ_TOKEN=") || strings.HasPrefix(entry, "GIT_CONFIG_") {
			t.Errorf("leaked credential/git config to inherited host/act environment: %s", entry)
		}
	}
	if !slices.Contains(filtered, "KEROACK_TRIGGER=landing") || !slices.Contains(filtered, "HOME=/home/user") {
		t.Errorf("unexpected filtered env: %v", filtered)
	}
}

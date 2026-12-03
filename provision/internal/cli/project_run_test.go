package cli

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/host"
	"github.com/keroack/infra/provision/internal/project"
)

// runRegistry is a registry whose demo toolchain's lane writes each phase it runs into ran.log, from
// the lane's path, with the planned environment, then runs the project's finish file, else exits 4;
// tests/bill.sh holds a billable test.
const runRegistry = "[env.linux]\nLANE_VAR = \"planned\"\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n" +
	"[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n" +
	"[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
	"[[modes]]\nname = \"billable\"\nlabel = \"Billable tests\"\ntriggers = [\"grant\"]\nblocking = true\ngrant = true\n" +
	"[toolchains.demo]\nmode-check = \"true\"\nmarkers = [{ file = \"demo.toml\" }]\nlayers = [\"base\"]\ncapabilities = [\"uv\"]\nsync = [\"echo sync >> ran.log\"]\n" +
	"[reports.lines]\ncapabilities = [\"jq\"]\nrecord = \"\"\nfilter = \"{tests: [inputs | {id: ., outcome: \\\"failed\\\", python: $ENV.UV_PYTHON}], flaky: []}\"\n" +
	"[toolchains.demo.tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\nrun = \"echo ${UV_PYTHON:-none} >> \\\"$KEROACK_REPORT.raw\\\"\"\nreport = \"lines\"\n" +
	"[toolchains.demo.modes.billable]\nfind = \"billable\"\ntimeout = 1\ntests = [\"echo billable >> ran.log\"]\n" +
	"[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ncapabilities = [\"git\"]\n" +
	"commands = [\"echo \\\"command {hooks}\\\" >> ran.log\"]\n" +
	"[toolchains.demo.lane]\nhost = \"linux\"\nname = \"Demo\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\ncapabilities = [\"git\"]\ncommands = [\"echo \\\"command {hooks}\\\" >> ran.log\"]\n" +
	"tests = [\"echo \\\"test [{selected}] $LANE_VAR $KEROACK_REPORT $KEROACK_VERSION ${SOME_TOKEN:-none} ${PYTEST_ADDOPTS:-none} ${UV_CACHE_DIR:+cached}\\\" >> ran.log; " +
	"echo a::b >> \\\"$KEROACK_REPORT.raw\\\"; eval \\\"$(cat finish 2>/dev/null || echo exit 4)\\\"\"]\n"

// runProjectFixture commits a demo project, its version v1.2.3, which pins an Infra holding the
// run registry; it returns the project and the pinned Infra.
func runProjectFixture(t *testing.T) (string, string) {
	t.Helper()
	project := t.TempDir()
	infra := filepath.Join(project, "third_party", "keroack", "infra")
	for name, text := range map[string]string{
		"third_party/keroack/infra/scaffold/templates/registry.toml": runRegistry,
		".keroack/project.toml": "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"billable\"]\n", "demo.toml": "",
		"version.txt": "v1.2.3\n", ".gitignore": "ran.log\n.cache/\n", "tests/bill.sh": "# billable\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(project, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"-C", infra, "init", "-q"}, {"-C", infra, "add", "-A"}, {"-C", infra, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "pin"},
		{"-C", project, "init", "-q"}, {"-C", project, "add", "-A"}, {"-C", project, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "demo"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	return project, infra
}

// runFixture runs the engine by the fixture's pinned Infra, whose packages provisioning activates
// as runtime says.
func runFixture(t *testing.T, infra string, runtime *engine.RecordingRuntime, args ...string) (int, string, string) {
	t.Helper()
	catalog, err := filepath.Abs("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	status := RunWith(args, &stdout, &stderr, Options{RepositoryRoot: infra, CatalogPath: catalog, Runtime: runtime})
	return status, stdout.String(), stderr.String()
}

// readyRuntime is a runtime whose every catalog package is ready, activating nothing.
func readyRuntime(t *testing.T) *engine.RecordingRuntime {
	t.Helper()
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	runtime := engine.NewRecordingRuntime()
	for id := range cat.Packages {
		runtime.ProbeStates[id] = engine.ProbeReady
	}
	return runtime
}

// A lane exports the release from version.txt at its own path, a component's own, and the root's
// where its path holds none, as the lane action does.
func TestALaneTakesItsOwnPartsVersion(t *testing.T) {
	root, _ := runProjectFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "component"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "component", "version.txt"), []byte("v2.0.0-rc.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	platformID, err := host.Native()
	if err != nil {
		t.Fatal(err)
	}
	none := func(...string) (engine.Environment, error) { return engine.Environment{}, nil }
	for path, want := range map[string]string{"component": "2.0.0-rc.1", "other": "1.2.3", ".": "1.2.3", "": "1.2.3"} {
		env, err := laneEnvironment(root, platformID, project.Planned{Path: path}, none, nil)
		if err != nil || !slices.Contains(env, "KEROACK_RELEASE="+want) {
			t.Errorf("a lane at %q stamps %v, want release %s: %v", path, slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return !strings.HasPrefix(entry, "KEROACK_RELEASE=") }), want, err)
		}
	}
	// Invalid SemVer prereleases fail the lane.
	if err := os.MkdirAll(filepath.Join(root, "badpre"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "badpre", "version.txt"), []byte("v2.0.0-dev.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := laneEnvironment(root, platformID, project.Planned{Path: "badpre"}, none, nil); err == nil || !strings.Contains(err.Error(), "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]") {
		t.Errorf("a lane with invalid prerelease succeeded or had wrong error: %v", err)
	}
	// A version.txt the lane's path holds that is no readable regular file fails the lane.
	if err := os.MkdirAll(filepath.Join(root, "directory", "version.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(root, "unreadable", "version.txt")
	if err := os.MkdirAll(filepath.Dir(unreadable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unreadable, []byte("v3.0.0\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	denied := filepath.Join(root, "denied")
	if err := os.MkdirAll(denied, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := []string{"directory"}
	if os.Geteuid() != 0 {
		// A path whose directory cannot be searched says nothing of its version.txt.
		if err := os.Chmod(denied, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(denied, 0o755) })
		paths = append(paths, "unreadable", "denied")
	}
	for _, path := range paths {
		if env, err := laneEnvironment(root, platformID, project.Planned{Path: path}, none, nil); err == nil || !strings.Contains(err.Error(), path+"/version.txt") {
			t.Errorf("a lane at %s with a version.txt it cannot read stamps %v: %v", path, slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return !strings.HasPrefix(entry, "KEROACK_RELEASE=") }), err)
		}
	}
}

func TestProjectRunChecksModesAfterItsTests(t *testing.T) {
	for _, row := range []struct{ ordinary, proof, want int }{{0, 0, 0}, {0, 79, 79}, {79, 0, 0}, {17, 0, 17}, {17, 79, 17}, {0, 29, 29}} {
		t.Run(fmt.Sprintf("ordinary-%d-proof-%d", row.ordinary, row.proof), func(t *testing.T) {
			root, infra := runProjectFixture(t)
			text := strings.Replace(runRegistry, `mode-check = "true"`, "mode-check = '''[[ $LANE_VAR == planned && $KEROACK_TEST_SCOPE == root && $KEROACK_TEST_MODES == light && -z ${KEROACK_REPORT+x} ]]; printf '%s\\n' proof-tail >&2; exit "+fmt.Sprint(row.proof)+"'''\n", 1)
			text = strings.Replace(text, "[reports.lines]\n", "[reports.lines]\nno-tests-exit = 79\n", 1)
			marker := filepath.Join(root, ".keroack/project.toml")
			data, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			for name, source := range map[string]string{
				filepath.Join(infra, "scaffold/templates/registry.toml"): text,
				marker:                        strings.Replace(string(data), "modes = [\"billable\"]\n", "", 1),
				filepath.Join(root, "finish"): fmt.Sprintf("exit %d\n", row.ordinary),
			} {
				if err := os.WriteFile(name, []byte(source), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range []string{infra, root} {
				for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "fixture"}} {
					if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
						t.Fatalf("git: %v %s", err, output)
					}
				}
			}
			status, _, stderr := runFixtureLane(t, root, infra, "quality-demo")
			if status != row.want || !strings.Contains(stderr, "proof-tail") {
				t.Fatalf("proof did not run after tests: want %d, got %d: %s", row.want, status, stderr)
			}
			var report struct {
				Tests     []struct{ ID string }
				TestExits []int `json:"test_exits"`
			}
			encoded, err := os.ReadFile(filepath.Join(root, ".cache/lanes/quality-demo.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &report); err != nil || !slices.Equal(report.TestExits, []int{row.ordinary}) || len(report.Tests) != 1 || report.Tests[0].ID != "a::b" {
				t.Fatalf("proof changed the ordinary report: %v %s", err, encoded)
			}
		})
	}
}

// The superuser's refusal test may skip outside every lane alone: run, by its own binary, as a user
// whose namespace is refused, it skips by hand, naming what it needs, and fails in a native lane,
// whose environment holds none of GitHub's variables. Root needs no namespace, and passes in both.
func TestHeavyTheSuperusersRefusalSkipsOutsideEveryLaneAlone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a user namespace of its own is Linux's")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "act.test")
	if output, err := exec.Command("go", "test", "-c", "-o", binary, "../act").CombinedOutput(); err != nil {
		t.Fatalf("building act's tests: %v %s", err, output)
	}
	refusal := "#!/bin/sh\necho 'unshare: write failed /proc/self/uid_map: Operation not permitted' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "unshare"), []byte(refusal), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const name = "TestHeavyPrivateRefusesAnotherUsersDirectoryEvenToTheSuperuser"
	heavy := []string{binary, "-test.run", "^" + name + "$", "-test.v"}
	// As a user, a named skip and a zero exit by hand, a named failure and a lane that fails in a
	// native lane; as root, a pass in both.
	byHand, inLane, laneFails := "--- SKIP: "+name, "--- FAIL: "+name, true
	if os.Geteuid() == 0 {
		byHand, inLane, laneFails = "--- PASS: "+name, "--- PASS: "+name, false
	}
	run := exec.Command(heavy[0], heavy[1:]...)
	run.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "GITHUB_ACTIONS=") || strings.HasPrefix(entry, "KEROACK_ROOT=")
	})
	output, err := run.CombinedOutput()
	if err != nil || !strings.Contains(string(output), byHand) || laneFails && !strings.Contains(string(output), "needs root, or a user namespace") {
		t.Errorf("by hand, outside every lane: %v\n%s", err, output)
	}
	project, infra := runProjectFixture(t)
	for index, word := range heavy {
		heavy[index] = config.ShellQuote(word)
	}
	if err := os.WriteFile(filepath.Join(project, "finish"), []byte(strings.Join(heavy, " ")+" > heavy.log 2>&1"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, _, stderr := runFixtureLane(t, project, infra, "quality-demo")
	if log, _ := os.ReadFile(filepath.Join(project, "heavy.log")); (status != 0) != laneFails || !strings.Contains(string(log), inLane) {
		t.Errorf("in a native lane, status %d: %s\n%s", status, stderr, log)
	}
}

// runFixtureLane runs `project run` on the fixture's lane, whose tools are ready.
func runFixtureLane(t *testing.T, project, infra, lane string) (int, string, string) {
	t.Helper()
	return runFixture(t, infra, readyRuntime(t), "project", "run", "--root", project, "--lane", lane)
}

// A lane runs natively in what provisioning activates for its capabilities and its report's
// helper, jq, their variables and the PATH entries they lead with, over git act's filtered
// environment; its report's conversion runs in that environment too, the activated jq.
func TestProjectRunActivatesTheLanesProvisionedTools(t *testing.T) {
	project, infra := runProjectFixture(t)
	t.Setenv("UV_PYTHON", "caller")
	bin := t.TempDir()
	runtime := readyRuntime(t)
	runtime.EnvironmentOut = engine.Environment{Variables: map[string]string{"UV_PYTHON": "/provisioned/python"}, Paths: []string{bin}}
	if err := os.WriteFile(filepath.Join(project, "finish"), []byte(`echo "${UV_PYTHON:-none} ${PATH%%:*}" > activated; exit 0`), 0o644); err != nil {
		t.Fatal(err)
	}
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "jq"), []byte("#!/bin/bash\n"+jq+" \"$@\" | "+jq+" '.tests[].activated = true'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := runFixture(t, infra, runtime, "project", "run", "--root", project, "--lane", "quality-demo"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if activated, _ := os.ReadFile(filepath.Join(project, "activated")); string(activated) != "/provisioned/python "+bin+"\n" {
		t.Errorf("the lane ran activated as %q", activated)
	}
	if !slices.Contains(runtime.EnvironmentIDs, "git") || !slices.Contains(runtime.EnvironmentIDs, "jq") || slices.Contains(runtime.EnvironmentIDs, "flutter") {
		t.Errorf("the lane activated %v, not its capabilities' packages and its report's helper", runtime.EnvironmentIDs)
	}
	var report struct {
		Tests []struct {
			Python    string
			Activated bool
		}
	}
	data, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "quality-demo.json"))
	if err := json.Unmarshal(data, &report); err != nil || len(report.Tests) != 1 || report.Tests[0].Python != "/provisioned/python" || !report.Tests[0].Activated {
		t.Errorf("the report's conversion ran outside the lane's environment: %s", data)
	}
}

func TestExecutionActivatesOnlyTheSuppliedCapabilities(t *testing.T) {
	root, infra := runProjectFixture(t)
	registry, err := project.LoadRegistry(filepath.Join(infra, "scaffold/templates/registry.toml"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := registry.Plan(root, infra, "host", "linux")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := registry.Test(root, "linux", []string{"tests/bill.sh"})
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"run", "test"} {
		t.Run(verb, func(t *testing.T) {
			want := runs[0].Capabilities
			if verb == "run" {
				index := slices.IndexFunc(plan.Lanes, func(lane project.Planned) bool { return lane.ID == "quality-demo" })
				want = plan.Lanes[index].Capabilities
			}
			var got []string
			activate := func(capabilities ...string) (engine.Environment, error) {
				got = slices.Clone(capabilities)
				return engine.Environment{}, errors.New("activation witness")
			}
			if verb == "run" {
				_, _ = runLane(registry, root, infra, "linux-x64", map[string]string{"--host": "linux", "--lane": "quality-demo"}, activate, io.Discard, io.Discard)
			} else {
				_, _ = runTests(root, "linux-x64", runs, nil, activate, io.Discard, io.Discard)
			}
			if !slices.Equal(got, want) {
				t.Errorf("project %s activated %v, supplied capabilities are %v", verb, got, want)
			}
		})
	}
}

// The estate's cache families keep their places over what activation gives the same variables, as
// a package activation's do: Rust's Cargo home and Python's bytecode stay in the configured caches.
func TestProjectRunKeepsTheCacheFamiliesOverActivation(t *testing.T) {
	project, infra := runProjectFixture(t)
	runtime := readyRuntime(t)
	runtime.EnvironmentOut = engine.Environment{Variables: map[string]string{"CARGO_HOME": "/activated/cargo", "PYTHONPYCACHEPREFIX": "/activated/bytecode"}}
	if err := os.WriteFile(filepath.Join(project, "finish"), []byte(`echo "$CARGO_HOME $PYTHONPYCACHEPREFIX" > activated; exit 0`), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := runFixture(t, infra, runtime, "project", "run", "--root", project, "--lane", "quality-demo"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	activated, _ := os.ReadFile(filepath.Join(project, "activated"))
	if cargo, bytecode, _ := strings.Cut(strings.TrimSpace(string(activated)), " "); cargo == "" || bytecode == "" || strings.Contains(string(activated), "/activated/") {
		t.Errorf("the lane's caches are %q", activated)
	}
}

// project run runs one planned lane natively, from its path, with its planned environment and
// version, the estate's caches and none of the caller's other variables, as git act passes them: its sync once, its other commands with every file's hooks, then its tests, every test
// selected, keeping their exit status and naming its report's tests from the repository.
func TestProjectRunRunsOnePlannedLaneNatively(t *testing.T) {
	project, infra := runProjectFixture(t)
	bashEnv := filepath.Join(t.TempDir(), "bash_env")
	if err := os.WriteFile(bashEnv, []byte("echo sourced >> ran.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOME_TOKEN", "secret")
	t.Setenv("PYTEST_ADDOPTS", "--collect-only")
	t.Setenv("BASH_ENV", bashEnv)
	status, out, stderr := runFixtureLane(t, project, infra, "quality-demo")
	ran, _ := os.ReadFile(filepath.Join(project, "ran.log"))
	short, err := exec.Command("git", "-C", project, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	oid := strings.TrimSpace(string(short))
	want := "sync\ncommand --all-files\ntest [] planned .cache/lanes/quality-demo.json 1.2.3+" + oid + " none none cached\n"
	if status != 4 || string(ran) != want {
		t.Fatalf("status %d, ran %q, want %q: %s %s", status, ran, want, out, stderr)
	}
	report, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "quality-demo.json"))
	if _, raw := os.Stat(filepath.Join(project, ".cache", "lanes", "quality-demo.json.raw")); !strings.Contains(string(report), `"a::b"`) || raw == nil {
		t.Errorf("the lane reports %s", report)
	}
	if status, _, stderr := runFixtureLane(t, project, infra, "missing"); status == 0 ||
		!strings.Contains(stderr, "no lane missing") {
		t.Errorf("an unplanned lane: %d %s", status, stderr)
	}
}

func TestProjectRunRunsQualityCommandsWithoutTests(t *testing.T) {
	root, infra := runProjectFixture(t)
	status, _, stderr := runFixtureLane(t, root, infra, "quality")
	ran, _ := os.ReadFile(filepath.Join(root, "ran.log"))
	if status != 0 || string(ran) != "sync\ncommand --all-files\n" {
		t.Fatalf("quality status %d, ran %q: %s", status, ran, stderr)
	}
}

func TestProjectRunActivatesLinuxHeavyToolsOnTheNativeHost(t *testing.T) {
	root, infra := runProjectFixture(t)
	configHome(t)
	registry := strings.ReplaceAll(runRegistry, "billable", "heavy")
	registry = strings.Replace(registry, "grant = true\n", "", 1)
	registry = strings.Replace(registry, `triggers = ["grant"]`, `triggers = ["candidate"]`, 1)
	registry = strings.Replace(registry, `tests = ["echo heavy >> ran.log"]`,
		`tests = ['printf "%s\n" "$KEROACK_TEST_SCOPE" | tee "$KEROACK_REPORT.raw"']`, 1)
	registry += "\n[env.macos]\n[env.windows]\n"
	if err := os.MkdirAll(filepath.Join(root, "part"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"third_party/keroack/infra/scaffold/templates/registry.toml": registry,
		".keroack/project.toml": `[project]
schema = 1
name = "demo"
modes = ["heavy"]
[project.tools]
heavy-linux = "strace"
[components.part]
path = "part"
modes = ["heavy"]
[components.part.tools]
heavy-linux = "cloud-init"
`,
		"part/demo.toml": "",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{infra, root} {
		for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "declare heavy tools"}} {
			if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git: %v %s", err, output)
			}
		}
	}
	loaded, err := project.LoadRegistry(filepath.Join(infra, "scaffold/templates/registry.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cat := loadCatalog(t)
	cachePlatform, err := host.Detect(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux-x64", "macos-x64", "windows-x64"} {
		for _, part := range []struct{ scope, lane, tool string }{
			{"root", "test-demo-heavy", "strace"},
			{"part", "test-part-heavy", "cloud-init"},
		} {
			t.Run(platform+"/"+part.scope, func(t *testing.T) {
				// Plan and resolve for the target host while the fake runner uses this machine's caches.
				provisioner := engine.Engine{Catalog: cat, Platform: platform}
				var selected []string
				activate := func(capabilities ...string) (engine.Environment, error) {
					resolved, err := provisioner.ResolveSelection(engine.Request{
						Action: engine.ActionVerify, SelectionKind: engine.SelectionCapabilities, Capabilities: capabilities,
					})
					for _, pkg := range resolved.Packages {
						selected = append(selected, pkg.ID)
					}
					return engine.Environment{}, err
				}
				target, _, _ := strings.Cut(platform, "-")
				var stdout, stderr strings.Builder
				status, err := runLane(loaded, root, infra, cachePlatform, map[string]string{"--host": target, "--lane": part.lane}, activate, &stdout, &stderr)
				if status != 0 || err != nil || stdout.String() != part.scope+"\n" {
					t.Fatalf("native runner did not reach %s: status=%d error=%v stdout=%q stderr=%q", part.scope, status, err, stdout.String(), stderr.String())
				}
				for _, tool := range []string{"strace", "cloud-init"} {
					if got, want := slices.Contains(selected, tool), target == "linux" && tool == part.tool; got != want {
						t.Errorf("%s activates %s=%t, want %t", part.lane, tool, got, want)
					}
				}
			})
		}
	}
}

// project test runs its parts with their tools activated, and so converts their reports: the
// capabilities of its parts' toolchains, the project's, and its declared tools, no other package.
func TestProjectTestActivatesItsPartsTools(t *testing.T) {
	project, infra := runProjectFixture(t)
	t.Setenv("UV_PYTHON", "caller")
	runtime := readyRuntime(t)
	runtime.EnvironmentOut = engine.Environment{Variables: map[string]string{"UV_PYTHON": "/provisioned/python"}}
	if status, _, stderr := runFixture(t, infra, runtime, "project", "test", "--root", project, "--", "tests/bill.sh"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	var report struct{ Tests []struct{ ID, Python string } }
	data, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "test.json"))
	if err := json.Unmarshal(data, &report); err != nil || len(report.Tests) != 1 || report.Tests[0] != (struct{ ID, Python string }{"/provisioned/python", "/provisioned/python"}) {
		t.Errorf("project test ran outside the provisioned tools' activation: %s", data)
	}
	if !slices.Contains(runtime.EnvironmentIDs, "uv") || !slices.Contains(runtime.EnvironmentIDs, "jq") || slices.Contains(runtime.EnvironmentIDs, "flutter") {
		t.Errorf("project test activated %v, not its part's tools and its report's helper", runtime.EnvironmentIDs)
	}
}

// project test tells each part's runner the modes that part declares, light among them, as its
// lanes do, and a part that declares none light alone, though one run holds both.
func TestProjectTestTellsEachPartItsOwnDeclaredModes(t *testing.T) {
	project, infra := runProjectFixture(t)
	registry := runRegistry
	registry = strings.Replace(registry, `run = "echo ${UV_PYTHON:-none}`, `run = "echo ${KEROACK_TEST_MODES:-none}`, 1)
	for name, text := range map[string]string{
		filepath.Join(infra, "scaffold", "templates", "registry.toml"): registry,
		filepath.Join(project, ".keroack", "project.toml"): "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\nmodes = [\"billable\"]\n" +
			"[components.part]\npath = \"part\"\n",
		filepath.Join(project, "part", "tests", "p.sh"): "", filepath.Join(project, "part", "demo.toml"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := exec.Command("git", "-C", project, "add", "part").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, output)
	}
	if status, _, stderr := runFixture(t, infra, readyRuntime(t), "project", "test", "--root", project, "--", "tests/bill.sh", "part/tests/p.sh"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	var report struct{ Tests []struct{ ID string } }
	data, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", "test.json"))
	if err := json.Unmarshal(data, &report); err != nil || len(report.Tests) != 2 || report.Tests[0].ID != "light billable" || report.Tests[1].ID != "part/light" {
		t.Errorf("the parts' runners were told %s", data)
	}
}

// A run whose tools are not ready, as their probe says, reports that it refused for them, so its
// caller tells an unready machine from its tests' failure: project run's lane report and project
// test's alike.
func TestARunRefusedForItsToolsReportsWhy(t *testing.T) {
	project, infra := runProjectFixture(t)
	runtime := readyRuntime(t)
	runtime.ProbeStates["jq"] = engine.ProbeAbsent
	for _, test := range []struct{ name, report string }{{"run", "quality-demo.json"}, {"test", "test.json"}} {
		args := map[string][]string{"run": {"--lane", "quality-demo"}, "test": {"--", "tests/bill.sh"}}[test.name]
		status, _, stderr := runFixture(t, infra, runtime, append([]string{"project", test.name, "--root", project}, args...)...)
		data, _ := os.ReadFile(filepath.Join(project, ".cache", "lanes", test.report))
		if status != 1 || string(data) != `{"complete":false,"refused":"tools","flaky":[],"tests":[]}` {
			t.Errorf("project %s refused for its tools reported %q: %d %s", test.name, data, status, stderr)
		}
	}
}

// A lane whose tools are missing or stale, as their probe says, runs nothing, but where the
// machine provides them itself (its configuration's provision.host).
func TestProjectRunRefusesALaneWhoseToolsAreNotReady(t *testing.T) {
	project, infra := runProjectFixture(t)
	home := configHome(t)
	runtime := readyRuntime(t)
	runtime.ProbeStates["jq"] = engine.ProbeAbsent
	status, _, stderr := runFixture(t, infra, runtime, "project", "run", "--root", project, "--lane", "quality-demo")
	if _, err := os.Stat(filepath.Join(project, "ran.log")); status == 0 || err == nil || !strings.Contains(stderr, "jq") {
		t.Errorf("a lane ran without its tools ready: %d %s", status, stderr)
	}
	if err := os.MkdirAll(filepath.Join(home, "config", "keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config", "keroack", "config.toml"), []byte("schema = 1\n[provision]\nhost = \"jq\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := runFixture(t, infra, runtime, "project", "run", "--root", project, "--lane", "quality-demo"); status != 4 {
		t.Errorf("a lane the machine provides the tools of ran %d: %s", status, stderr)
	}
}

// A lane whose tools' activation is unavailable runs nothing.
func TestProjectRunRefusesALaneWithoutItsToolsActivation(t *testing.T) {
	project, infra := runProjectFixture(t)
	runtime := engine.NewRecordingRuntime()
	runtime.ResolveRootsErr = errors.New("roots unreadable")
	status, _, stderr := runFixture(t, infra, runtime, "project", "run", "--root", project, "--lane", "quality-demo")
	if _, err := os.Stat(filepath.Join(project, "ran.log")); status == 0 || err == nil || !strings.Contains(stderr, "roots unreadable") {
		t.Errorf("a lane ran without its tools' activation: %d %s", status, stderr)
	}
}

// A lane removes an earlier run's report before it starts, so a reused checkout's old report is
// never taken for a run that failed before its tests.
func TestProjectRunRemovesAnEarlierReportBeforeItStarts(t *testing.T) {
	project, infra := runProjectFixture(t)
	report := filepath.Join(project, ".cache", "lanes", "quality-demo.json")
	if err := os.MkdirAll(filepath.Join(project, "ran.log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(`{"tests": [], "flaky": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := runFixtureLane(t, project, infra, "quality-demo"); status == 0 {
		t.Fatalf("a lane whose sync fails passed: %s", stderr)
	}
	if _, err := os.Stat(report); err == nil {
		t.Error("an earlier run's report outlived the lane's start")
	}
}

// A lane removes an earlier run's report before any preparation that may fail, its tools'
// activation included, and writes there its incomplete report, refused for its tools.
func TestAnEarlierReportGoesBeforeActivation(t *testing.T) {
	project, infra := runProjectFixture(t)
	for _, test := range []struct{ name, report string }{{"run", "quality-demo.json"}, {"test", "test.json"}} {
		report := filepath.Join(project, ".cache", "lanes", test.report)
		if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(report, []byte(`{"tests": [{"id": "old", "outcome": "passed"}], "flaky": []}`), 0o644); err != nil {
			t.Fatal(err)
		}
		runtime := readyRuntime(t)
		runtime.ResolveRootsErr = errors.New("roots unreadable")
		args := map[string][]string{"run": {"--lane", "quality-demo"}, "test": {"--", "tests/bill.sh"}}[test.name]
		status, _, stderr := runFixture(t, infra, runtime, append([]string{"project", test.name, "--root", project}, args...)...)
		data, _ := os.ReadFile(report)
		if status == 0 || string(data) != `{"complete":false,"refused":"tools","flaky":[],"tests":[]}` {
			t.Errorf("project %s left %q: %d %s", test.name, data, status, stderr)
		}
	}
}

// A lane's run ends within its timeout, and leaves none of its commands' children running.
func TestProjectRunEndsALaneAtItsTimeout(t *testing.T) {
	project, infra := runProjectFixture(t)
	marker := filepath.Join(t.TempDir(), "left")
	if err := os.WriteFile(filepath.Join(project, "finish"), []byte("(sleep 3; touch "+marker+") & sleep 30"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func(saved time.Duration) { laneMinute = saved }(laneMinute)
	laneMinute = time.Second
	started := time.Now()
	if status, _, stderr := runFixtureLane(t, project, infra, "quality-demo"); status == 0 ||
		time.Since(started) > 10*time.Second || !strings.Contains(stderr, "timed out") {
		t.Fatalf("status %d after %s: %s", status, time.Since(started), stderr)
	}
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a child outlived its lane's run")
	}
}

func TestProjectRunEndsAModeProofAtItsLanesTimeout(t *testing.T) {
	root, infra := runProjectFixture(t)
	left := filepath.Join(t.TempDir(), "left")
	text := strings.Replace(runRegistry, `mode-check = "true"`, `mode-check = '''(sleep 3; touch `+left+`) & sleep 30'''`, 1)
	text = text[:strings.LastIndex(text, "\ntests = [")] + "\ntests = [\"true\"]\n"
	marker := filepath.Join(root, ".keroack/project.toml")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(infra, "scaffold/templates/registry.toml"), []byte(text), 0o644),
		os.WriteFile(marker, []byte(strings.Replace(string(data), "modes = [\"billable\"]\n", "", 1)), 0o644)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{infra, root} {
		for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "fixture"}} {
			if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git: %v %s", err, output)
			}
		}
	}
	defer func(saved time.Duration) { laneMinute = saved }(laneMinute)
	laneMinute = time.Second
	started := time.Now()
	if status, _, stderr := runFixtureLane(t, root, infra, "quality-demo"); status == 0 || time.Since(started) > 10*time.Second || !strings.Contains(stderr, "timed out") {
		t.Fatalf("proof status %d after %s: %s", status, time.Since(started), stderr)
	}
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(left); err == nil {
		t.Error("a proof child outlived the lane")
	}
}

// A lane's tests run confined as its plan says: read-only but for its report's directory, its
// toolchain's scratch, expanded by bash in the lane's directory and environment as CI expands it,
// and fresh temporary directories, and offline.
func TestALanesConfinementIsItsPlansWords(t *testing.T) {
	registry, err := project.LoadRegistry("../../../scaffold/templates/registry.toml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	scratch := slices.Concat(registry.Toolchains["python"].Scratch, registry.Toolchains["rust"].Scratch, []string{"$(pwd)/own", "$UNSET"})
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=/home/lane", "XDG_CACHE_HOME=/cache", "CARGO_BUILD_BUILD_DIR=/build/{workspace-path-hash}"}
	lane := project.Planned{Env: map[string]string{"KEROACK_REPORT": ".cache/lanes/x.json"},
		Confine: &project.Confinement{Offline: true, ReadOnly: true, Writable: scratch, Temporary: []string{"TMPDIR"}}}
	want := []string{"--read-only", "--writable", ".cache/lanes", "--writable", "/cache/uv", "--writable", "target", "--writable", "/build/",
		"--writable", dir + "/own", "--temporary", "TMPDIR", "--network", "off"}
	if got, err := confinement(context.Background(), laneProcessesFor(t), lane, dir, env); err != nil || !slices.Equal(got, want) {
		t.Errorf("confined by %v, %v; want %v", got, err, want)
	}
	if got, err := confinement(context.Background(), laneProcessesFor(t), project.Planned{}, dir, env); err != nil || len(got) != 0 {
		t.Errorf("an unconfined lane runs confined by %v, %v", got, err)
	}
}

// A lane's scratch expands within its run's time: a word that stalls ends with the run.
func TestALanesScratchExpandsWithinItsTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	lane := project.Planned{Env: map[string]string{"KEROACK_REPORT": ".cache/lanes/x.json"},
		Confine: &project.Confinement{ReadOnly: true, Writable: []string{"$(sleep 30)"}}}
	started := time.Now()
	if _, err := confinement(ctx, laneProcessesFor(t), lane, t.TempDir(), []string{"PATH=" + os.Getenv("PATH")}); err == nil || time.Since(started) > 4*time.Second {
		t.Errorf("a stalled scratch expanded after %s: %v", time.Since(started), err)
	}
}

// A lane's scratch expands within its output's drain: a descendant that left the expansion's
// group holding its output open keeps it waiting no longer than a command's does.
func TestALanesScratchExpansionDrainsItsOutput(t *testing.T) {
	drain := outputDrain
	outputDrain = 200 * time.Millisecond
	defer func() { outputDrain = drain }()
	lane := project.Planned{Env: map[string]string{"KEROACK_REPORT": ".cache/lanes/x.json"},
		Confine: &project.Confinement{ReadOnly: true, Writable: []string{"$(setsid sleep 20 > /proc/$$/fd/1 &)/scratch"}}}
	started := time.Now()
	if _, err := confinement(context.Background(), laneProcessesFor(t), lane, t.TempDir(), []string{"PATH=" + os.Getenv("PATH")}); time.Since(started) > 10*time.Second {
		t.Errorf("an escaped descendant kept the expansion %s: %v", time.Since(started), err)
	}
}

// A part's report names each test from the repository: its path, then its suite.
func TestAPartsReportNamesItsTestsFromTheRepository(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(report, []byte(`{"tests": [{"id": "a::b", "outcome": "passed"}], "flaky": ["a::c"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := prefixReport(report, "packages/client"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(report); string(got) != `{"flaky":["packages/client/a::c"],"tests":[{"id":"packages/client/a::b","outcome":"passed"}]}` {
		t.Errorf("the report reads %s", got)
	}
}

// A plan from a registry other than the pinned Infra's own is a preview: its lanes name no pin,
// so no job runs commands the pinned commit does not hold, nor does project run.
func TestARegistryOverridePlansAPreview(t *testing.T) {
	root, infra := runProjectFixture(t)
	registry := filepath.Join(infra, "scaffold", "templates", "registry.toml")
	var stdout, stderr strings.Builder
	status := RunWith([]string{"project", "plan", "--root", root, "--registry", registry}, &stdout, &stderr, Options{RepositoryRoot: infra})
	var plan project.Plan
	if err := json.Unmarshal([]byte(stdout.String()), &plan); status != 0 || err != nil {
		t.Fatalf("%d %v %s", status, err, stderr.String())
	}
	if !plan.Preview || len(plan.Lanes) == 0 || slices.ContainsFunc(plan.Lanes, func(lane project.Planned) bool { return lane.Pin != "" }) {
		t.Errorf("an overriding registry plans preview %v, lanes %+v", plan.Preview, plan.Lanes)
	}
	stderr.Reset()
	status = RunWith([]string{"project", "run", "--root", root, "--lane", "quality", "--registry", registry}, &stdout, &stderr, Options{RepositoryRoot: infra})
	if _, err := os.Stat(filepath.Join(root, "ran.log")); status == 0 || err == nil || !strings.Contains(stderr.String(), "preview") {
		t.Errorf("a preview's lane ran: %d %s", status, stderr.String())
	}
}

// A billable lane runs natively only with the user's grant, refused before its sync otherwise.
func TestProjectRunRunsABillableLaneOnlyWithTheGrant(t *testing.T) {
	project, infra := runProjectFixture(t)
	t.Setenv("KEROACK_BILLABLE_TESTS", "")
	if status, _, stderr := runFixtureLane(t, project, infra, "test-demo-billable"); status == 0 || !strings.Contains(stderr, "grant") {
		t.Errorf("without the grant: %d %s", status, stderr)
	}
	if ran, err := os.ReadFile(filepath.Join(project, "ran.log")); err == nil {
		t.Errorf("a refused billable lane ran %q", ran)
	}
	t.Setenv("KEROACK_BILLABLE_TESTS", "1")
	if status, _, stderr := runFixtureLane(t, project, infra, "test-demo-billable"); status != 0 {
		t.Errorf("with the grant: %d %s", status, stderr)
	}
}

// laneProcessesFor is a lane's process ownership, ended with the test.
func laneProcessesFor(t *testing.T) *laneProcesses {
	t.Helper()
	processes, err := newLaneProcesses()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(processes.end)
	return processes
}

// A lane's report converts as a lane's command runs, within its processes and its output's
// drain: a jq whose descendant left its group holding its output open keeps the lane waiting no
// longer than a command's does.
func TestALanesReportConversionDrainsItsOutput(t *testing.T) {
	drain := outputDrain
	outputDrain = 200 * time.Millisecond
	defer func() { outputDrain = drain }()
	bin, dir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "jq"), []byte("#!/bin/bash\nsetsid sleep 20 &\necho '{\"tests\": []}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(dir, "report.json")
	if err := os.WriteFile(report+".raw", []byte("ran\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err := finishReport(context.Background(), laneProcessesFor(t), report, ".", dir, ".", []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")})
	if time.Since(started) > 10*time.Second {
		t.Errorf("an escaped descendant kept the conversion %s: %v", time.Since(started), err)
	}
}

// A lane's report converts within its run's time and its processes: a conversion that stalls ends
// with the run, its descendants with it.
func TestALanesReportConversionEndsWithItsRun(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	// The descendant leaves a mark only if it outlives the run: a killed process an unreaping
	// subreaper (a confined lane's engine) still holds answers kill -0 as a zombie.
	survived := filepath.Join(dir, "survived")
	if err := os.WriteFile(filepath.Join(bin, "jq"), []byte("#!/bin/bash\n(sleep 2; : > '"+survived+"') &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(dir, "report.json")
	if err := os.WriteFile(report+".raw", []byte("ran\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := finishReport(ctx, laneProcessesFor(t), report, ".", dir, ".", []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}); err == nil {
		t.Error("a stalled conversion finished")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(survived); err == nil {
		t.Error("the conversion's descendant outlived it")
	}
}

// emptyRegistry is a registry whose suite toolchain's parts declare their modes, each mode's lane
// writing the report the part's file "report" holds, none naming no test.
const emptyRegistry = "[env.linux]\n[stages]\ncandidate = \"mapped\"\nlanding = \"mapped\"\nweekly = \"full\"\nrelease = \"full\"\ngrant = \"full\"\n" +
	"[[pin-reach]]\nreach = \"suites\"\nmodes = [\"light\"]\npaths = [\"**\"]\n" +
	"[[modes]]\nname = \"light\"\ntriggers = [\"candidate\"]\nblocking = true\n" +
	"[[modes]]\nname = \"heavy\"\nlabel = \"Heavy tests\"\ntriggers = [\"weekly\"]\nblocking = true\n" +
	"[[modes]]\nname = \"billable\"\nlabel = \"Billable tests\"\ntriggers = [\"grant\"]\nblocking = true\ngrant = true\n" +
	"[[modes]]\nname = \"quarantine\"\nlabel = \"Quarantined tests\"\ntriggers = []\nblocking = false\n" +
	"[toolchains.suite]\nmode-check = \"true\"\nmarkers = [{ file = \"suite.toml\" }]\nlayers = [\"base\"]\n" +
	"[toolchains.suite.tests]\ntests = [\"tests/*.sh\"]\ncode = [\"*.sh\"]\nrun = \"true\"\n" +
	"[project.quality]\nhost = \"linux\"\nname = \"Quality\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\n" +
	"commands = [\"true\"]\n" +
	"[toolchains.suite.lane]\nhost = \"linux\"\nname = \"Suite\"\nrunner = \"ubuntu-24.04\"\ntimeout = 1\n" +
	"tests = [\"cat report > \\\"$KEROACK_REPORT\\\"\"]\n" +
	"[toolchains.suite.modes.heavy]\nfind = \"heavy\"\ntimeout = 1\ntests = [\"cat report > \\\"$KEROACK_REPORT\\\"\"]\n" +
	"[toolchains.suite.modes.billable]\nfind = \"billable\"\ntimeout = 1\ntests = [\"cat report > \\\"$KEROACK_REPORT\\\"\"]\n" +
	"[toolchains.suite.modes.quarantine]\nfind = \"quarantine\"\ntimeout = 1\ntests = [\"cat report > \\\"$KEROACK_REPORT\\\"\"]\n"

// A whole run of a mode its part declares, blocking and needing no grant, that runs no test
// fails, through project run and through project check-run, which the lane action asks after
// its tests: a selector that runs none of the part's tests is no pass. A light, billable or
// quarantined lane may run none, and so may a part that declares no modes. Only a test that
// passed or failed ran: an empty or unknown outcome did not, and a report it cannot read fails.
func TestARunOfADeclaredModeThatRunsNoTestFails(t *testing.T) {
	t.Setenv("KEROACK_BILLABLE_TESTS", "1")
	empty, passed := `{"tests":[{"id":"a","outcome":"skipped"}],"flaky":[]}`, `{"tests":[{"id":"a","outcome":"passed"}],"flaky":[]}`
	ranNone := "ran no test"
	for _, test := range []struct {
		modes, lane, report string
		fails               string
	}{
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", empty, ranNone},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", `{"tests":[],"flaky":[]}`, ranNone},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", `{"tests":[{}],"flaky":[]}`, ranNone},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", `{"tests":[null],"flaky":[]}`, ranNone},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", `{"tests":[{"id":"a","outcome":"cancelled"}],"flaky":[]}`, ranNone},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", `{"tests":[{"id":"a","outcome":"passed"}`, "unexpected end of JSON input"},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", passed, ""},
		{`["heavy", "billable", "quarantine"]`, "test-suite-heavy", `{"tests":[{"id":"a","outcome":"failed"}],"flaky":[]}`, ""},
		{`["heavy", "billable", "quarantine"]`, "test-suite-billable", empty, ""},
		{`["heavy", "billable", "quarantine"]`, "test-suite-quarantine", empty, ""},
		{`["heavy", "billable", "quarantine"]`, "quality-suite", empty, ""},
		{"", "quality-suite", empty, ""},
	} {
		project := t.TempDir()
		infra := filepath.Join(project, "third_party", "keroack", "infra")
		marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"
		if test.modes != "" {
			marker += "modes = " + test.modes + "\n"
		}
		for name, text := range map[string]string{"third_party/keroack/infra/scaffold/templates/registry.toml": emptyRegistry,
			".keroack/project.toml": marker, "suite.toml": "", ".gitignore": ".cache/\n", "report": test.report, "tests/a.sh": ""} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(project, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"-C", infra, "init", "-q"}, {"-C", infra, "add", "-A"}, {"-C", infra, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "pin"},
			{"-C", project, "init", "-q"}, {"-C", project, "add", "-A"}, {"-C", project, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "demo"}} {
			if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, output)
			}
		}
		for _, verb := range []string{"run", "check-run"} {
			status, _, stderr := runFixture(t, infra, readyRuntime(t), "project", verb, "--root", project, "--lane", test.lane)
			if (status != 0) != (test.fails != "") || !strings.Contains(stderr, test.fails) {
				t.Errorf("%s %s of a part declaring %q, reporting %s: %d %s", verb, test.lane, test.modes, test.report, status, stderr)
			}
		}
	}
}

func TestHeavyNodeHostLaneAndDirectTestCountOnlyNativeCases(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Node lane targets Linux")
	}
	const marker = `[project]
schema = 1
id = "demo"
name = "demo"
[components.ui]
path = "ui"
modes = ["heavy"]
`
	const firstFile = "ui/a.test.mjs"
	registry, err := os.ReadFile("../../../scaffold/templates/registry.toml")
	if err != nil {
		t.Fatal(err)
	}
	// The fixture has no dependencies to install.
	registry = bytes.Replace(registry, []byte(`sync = ["npm ci --no-audit --no-fund"]`), nil, 1)
	for _, row := range []struct {
		name, test, laneCases, directCases string
		laneStatus, nativeStatus           int
	}{
		{"empty", `test('light', () => {});`, "", `{"id":"ui/light","outcome":"passed"}`, 1, 0},
		{"one", `test('heavy: first', () => {});`, `{"id":"ui/heavy: first","outcome":"passed"}`, `{"id":"ui/heavy: first","outcome":"passed"}`, 0, 0},
		{"skipped", `test('heavy: skipped', {skip:true}, () => {});`, `{"id":"ui/heavy: skipped","outcome":"skipped"}`, `{"id":"ui/heavy: skipped","outcome":"skipped"}`, 1, 0},
		{"failed", `test('heavy: fails', () => { throw new Error('fixture'); });`, `{"id":"ui/heavy: fails","outcome":"failed","phase":"call","kind":"error"}`, `{"id":"ui/heavy: fails","outcome":"failed","phase":"call","kind":"error"}`, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, infra := runProjectFixture(t)
			if err := os.Mkdir(filepath.Join(root, "ui"), 0o755); err != nil {
				t.Fatal(err)
			}
			for file, content := range map[string]string{
				filepath.Join(infra, "scaffold/templates/registry.toml"): string(registry),
				filepath.Join(root, ".keroack/project.toml"):             marker,
				filepath.Join(root, "ui/package.json"):                   "{}",
				filepath.Join(root, "ui/package-lock.json"):              `{"lockfileVersion":3}`,
				filepath.Join(root, firstFile):                           "import test from 'node:test';\n" + row.test,
				filepath.Join(root, "ui/b.test.mjs"):                     "import test from 'node:test'; test('light second', () => {});",
			} {
				if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range []string{infra, root} {
				for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "fixture"}} {
					if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
						t.Fatalf("git: %v %s", err, output)
					}
				}
			}
			check := func(lane, cases string) {
				t.Helper()
				path := filepath.Join(root, ".cache/lanes", lane+".json")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var got, want map[string]any
				expected := fmt.Sprintf(`{"tests":[%s],"flaky":[],"complete":true,"build":"passed","test_exits":[%d]}`, cases, row.nativeStatus)
				if err := json.Unmarshal(data, &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(expected), &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s report %s, want %s", lane, data, expected)
				}
				if _, err := os.Stat(path + ".raw"); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s left its raw record: %v", lane, err)
				}
			}
			const lane = "test-ui-heavy"
			status, _, stderr := runFixtureLane(t, root, infra, lane)
			if status != row.laneStatus || strings.Contains(stderr, "ran no test") != (row.laneStatus != row.nativeStatus) {
				t.Errorf("whole lane exited %d, want %d: %s", status, row.laneStatus, stderr)
			}
			check(lane, row.laneCases)
			status, _, stderr = runFixture(t, infra, readyRuntime(t), "project", "test", "--root", root, "--", firstFile)
			if status != row.nativeStatus {
				t.Errorf("direct test exited %d, want %d: %s", status, row.nativeStatus, stderr)
			}
			check("test", row.directCases)
		})
	}
}

func TestProjectRunPreservesOriginalTestCommandExits(t *testing.T) {
	for _, row := range []struct {
		name, declaration string
		declaredMode      bool
		exits, want       []int
		status            int
	}{
		{"declared-mode", "no-tests-exit = 79\n", true, []int{79}, []int{79}, 1},
		{"native-empty", "no-tests-exit = 79\n", false, []int{79, 79}, []int{79, 79}, 0},
		{"mixed", "no-tests-exit = 79\n", false, []int{0, 79}, []int{0, 79}, 0},
		{"failure", "no-tests-exit = 79\n", false, []int{79, 23, 79}, []int{79, 23}, 23},
		{"undeclared", "", false, []int{79, 0}, []int{79}, 79},
		{"different-declaration", "no-tests-exit = 78\n", false, []int{79, 0}, []int{79}, 79},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, infra := runProjectFixture(t)
			text := runRegistry
			start, end := strings.Index(text, "[reports.lines]"), strings.Index(text, "[toolchains.demo.tests]")
			text = text[:start] + "[reports.lines]\ncapabilities = [\"jq\"]\nrecord = \"\"\n" + row.declaration +
				"filter = '''{tests: [], flaky: [], complete: true, build: \"passed\"}'''\n" + text[end:]
			var commands []string
			for _, code := range row.exits {
				commands = append(commands, fmt.Sprintf(`echo event >> "$KEROACK_REPORT.raw"; exit %d`, code))
			}
			encoded, _ := json.Marshal(commands)
			text = text[:strings.LastIndex(text, "\ntests = [")] + "\ntests = " + string(encoded) + "\n"
			lane := "quality-demo"
			if row.declaredMode {
				text += "\n[[modes]]\nname = \"heavy\"\nlabel = \"Heavy tests\"\ntriggers = [\"weekly\"]\nblocking = true\n[toolchains.demo.modes.heavy]\nfind = \"heavy\"\ntimeout = 1\ntests = " + string(encoded) + "\n"
				marker := filepath.Join(root, ".keroack/project.toml")
				data, err := os.ReadFile(marker)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte(strings.Replace(string(data), `modes = ["billable"]`, `modes = ["billable", "heavy"]`, 1)), 0o644); err != nil {
					t.Fatal(err)
				}
				lane = "test-demo-heavy"
			}
			if err := os.WriteFile(filepath.Join(infra, "scaffold/templates/registry.toml"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{infra, root} {
				for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "fixture"}} {
					if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
						t.Fatalf("git: %v %s", err, out)
					}
				}
			}
			status, _, stderr := runFixtureLane(t, root, infra, lane)
			data, _ := os.ReadFile(filepath.Join(root, ".cache/lanes/"+lane+".json"))
			var report struct {
				TestExits []int `json:"test_exits"`
				Complete  bool
				Build     string
			}
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatalf("report: %v, status %d: %s", err, status, stderr)
			}
			if !slices.Equal(report.TestExits, row.want) {
				t.Fatalf("original exits = %v, want %v", report.TestExits, row.want)
			}
			if status != row.status || !report.Complete || report.Build != "passed" {
				t.Fatalf("status %d report %s: %s", status, data, stderr)
			}
			if _, err := os.Stat(filepath.Join(root, ".cache/lanes/"+lane+".json.raw")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("raw report retained: %v", err)
			}
		})
	}
}

func TestProjectTestPreservesOriginalExitsAcrossPartReports(t *testing.T) {
	root := t.TempDir()
	for _, part := range []string{"a", "b", "c"} {
		if err := os.Mkdir(filepath.Join(root, part), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var runs []project.TestRun
	for index, code := range []int{0, 79, 0} {
		runs = append(runs, project.TestRun{Path: []string{"a", "b", "c"}[index], Commands: []string{"true", fmt.Sprintf(`printf 'event\n' > "$KEROACK_REPORT.raw"; exit %d`, code)}, Report: `{complete: true, build: "passed", tests: [{id:"test",outcome:"passed"}], flaky: []}`})
	}
	status, err := runTests(root, "linux-x64", runs, nil, func(...string) (engine.Environment, error) { return engine.Environment{}, nil }, io.Discard, io.Discard)
	data, _ := os.ReadFile(filepath.Join(root, ".cache/lanes/test.json"))
	var report struct {
		TestExits []int `json:"test_exits"`
		Complete  bool
		Tests     []struct{ ID string }
	}
	if decoded := json.Unmarshal(data, &report); decoded != nil {
		t.Fatal(decoded)
	}
	if !slices.Equal(report.TestExits, []int{0, 79}) {
		t.Fatalf("joined original exits = %v, want [0 79]", report.TestExits)
	}
	if status != 79 || err != nil || report.Complete || len(report.Tests) != 2 || report.Tests[0].ID != "a/test" || report.Tests[1].ID != "b/test" {
		t.Fatalf("status %d, %v, report %s", status, err, data)
	}
}

func TestHeavyAWholeGoE2ELaneRequiresAnOrdinaryOutcome(t *testing.T) {
	root, infra := runProjectFixture(t)
	registry, err := os.ReadFile("../../../scaffold/templates/registry.toml")
	if err != nil {
		t.Fatal(err)
	}
	const marker = `[project]
schema = 1
name = "demo"
modes = ["e2e"]

[[project.go-operator-e2e]]
package = "fixture"
tests = ["TestE2EOperator"]
`
	const source = `package fixture

import "testing"

func TestE2EOperator(t *testing.T) { t.Fatal("operator sentinel executed") }
`
	registryPath := "scaffold/templates/registry.toml"
	if err := os.WriteFile(filepath.Join(infra, registryPath), bytes.Replace(registry, []byte(`sync = ["uv sync --locked"]`), nil, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{
		".keroack/project.toml": marker,
		"go.mod":                "module fixture\n\ngo 1.22\n",
		"proof_test.go":         source,
	} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{infra, root} {
		for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "go fixture"}} {
			if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git: %v %s", err, output)
			}
		}
	}
	for _, row := range []struct {
		name, body, outcome string
		status              int
	}{
		{"empty", "", "", 1},
		{"all-skipped", `func TestE2EOrdinary(t *testing.T) { t.Skip("sentinel skip") }`, "skipped", 1},
		{"ordinary", `func TestE2EOrdinary(t *testing.T) {}`, "passed", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(root, "proof_test.go"), []byte(source+row.body+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			const lane = "test-go-e2e"
			status, stdout, stderr := runFixtureLane(t, root, infra, lane)
			if status != row.status || (status != 0) != strings.Contains(stderr, "ran no test") ||
				strings.Contains(stdout, "operator sentinel executed") {
				t.Errorf("run status %d, want %d: %s\n%s", status, row.status, stdout, stderr)
			}
			data, err := os.ReadFile(filepath.Join(root, ".cache/lanes", lane+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Complete  bool
				TestExits []int `json:"test_exits"`
				Tests     []struct{ ID, Outcome string }
			}
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if !report.Complete || !slices.Equal(report.TestExits, []int{0}) ||
				row.outcome == "" && len(report.Tests) != 0 ||
				row.outcome != "" && (len(report.Tests) != 1 || report.Tests[0].ID != "fixture::TestE2EOrdinary" || report.Tests[0].Outcome != row.outcome) {
				t.Errorf("whole lane report: %s", data)
			}
			status, _, stderr = runFixture(t, infra, readyRuntime(t), "project", "check-run", "--root", root, "--lane", lane)
			if status != row.status || (status != 0) != strings.Contains(stderr, "ran no test") {
				t.Errorf("check-run status %d, want %d: %s", status, row.status, stderr)
			}
		})
	}
}

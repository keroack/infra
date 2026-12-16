package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/act"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/project"
	"github.com/keroack/infra/provision/internal/strategy"
)

// laneMinute is the unit of a lane's timeout, and outputDrain how long a lane's command that
// ended may keep its output open.
var laneMinute, outputDrain = time.Minute, 5 * time.Second

// runLane runs the lane --lane names among those this host's plan runs, none of a preview's nor a
// billable one without the grant, natively from its path and within its timeout: its planned
// environment and version, its sync once, its other commands with every file's hooks, then its
// tests, every test selected, confined as its plan says; its report, an earlier run's removed
// before it starts, names its tests from the repository, as the lane action's does.
func runLane(registry *project.Registry, repository, infra, platformID string, values map[string]string, activate activator, stdout, stderr io.Writer) (int, error) {
	plan, err := registry.Plan(repository, infra, "host", values["--host"])
	if err != nil {
		return 1, err
	}
	if plan.Preview {
		return 1, Error{Msg: "a preview plan runs no lane: plan by the pinned Infra, unchanged, with its own registry"}
	}
	index := slices.IndexFunc(plan.Lanes, func(lane project.Planned) bool { return lane.ID == values["--lane"] })
	if index < 0 {
		return 1, Error{Msg: fmt.Sprintf("no lane %s runs on this host; deferred: %s", values["--lane"], strings.Join(plan.Deferred, " "))}
	}
	lane := plan.Lanes[index]
	if err := registry.Granted(lane); err != nil {
		return 1, err
	}
	dir := filepath.Join(repository, lane.Path)
	report := filepath.Join(dir, lane.Env["KEROACK_REPORT"])
	if len(lane.Tests) > 0 {
		if err := freshReport(report); err != nil {
			return 1, err
		}
	}
	env, err := laneEnvironment(repository, platformID, lane, activate, lane.Capabilities)
	if refused := (project.Refused{}); len(lane.Tests) > 0 && errors.As(err, &refused) {
		err = cmp.Or(os.WriteFile(report, []byte(refused.Reason.Report()), 0o644), err)
	}
	if err != nil {
		return 1, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(lane.Timeout)*laneMinute)
	defer cancel()
	processes, err := newLaneProcesses()
	if err != nil {
		return 1, err
	}
	defer processes.end()
	run := func(command string, words ...string) (int, error) {
		fmt.Fprintf(stderr, "lane: %s\n", command)
		words = append(words, "bash", "-euo", "pipefail", "-c", command)
		child := exec.CommandContext(ctx, words[0], words[1:]...)
		child.Dir, child.Env, child.Stdout, child.Stderr = dir, env, stdout, stderr
		// A child that left the commands' group may hold their output open past their end.
		child.WaitDelay = outputDrain
		err := processes.start(child)
		if err == nil {
			err = child.Wait()
		}
		var exited *exec.ExitError
		switch {
		case ctx.Err() != nil:
			return 1, fmt.Errorf("lane %s timed out after %d minutes", lane.ID, lane.Timeout)
		case errors.As(err, &exited):
			return exited.ExitCode(), nil
		case err != nil:
			return 1, err
		}
		return 0, nil
	}
	for _, command := range lane.Sync {
		if status, err := run(command); status != 0 || err != nil {
			return status, err
		}
	}
	for _, command := range lane.Commands[len(lane.Sync):] {
		if status, err := run(strings.ReplaceAll(command, "{hooks}", "--all-files")); status != 0 || err != nil {
			return status, err
		}
	}
	if len(lane.Tests) == 0 {
		return 0, nil
	}
	var confined []string
	words, err := confinement(ctx, processes, lane, dir, env)
	if err != nil {
		return 1, err
	}
	if len(words) > 0 {
		engine, err := os.Executable()
		if err != nil {
			return 1, err
		}
		confined = append(append([]string{engine, "confine"}, words...), "--")
		if lane.Confine.ReadOnly {
			env = append(env, "KEROACK_READ_ONLY=1")
		}
	}
	status := 0
	var exits []int
	for _, test := range lane.Tests {
		status, err = run(strings.ReplaceAll(test, "{selected}", ""), confined...)
		if err == nil {
			exits = append(exits, status)
		}
		if err != nil || status != 0 && status != lane.NoTestsExit {
			break
		}
	}
	proofStatus, proofErr := 0, error(nil)
	if lane.ModeCheck != "" {
		proofStatus, proofErr = run(lane.ModeCheck, confined...)
	}
	if err != nil {
		return 1, err
	}
	if err := finishReport(ctx, processes, report, lane.Report, dir, lane.Path, env, exits...); err != nil {
		return 1, err
	}
	if status == 0 || status == lane.NoTestsExit {
		if proofStatus != 0 || proofErr != nil {
			return proofStatus, proofErr
		}
		return checkRun(registry, repository, lane, report, stderr)
	}
	return status, nil
}

// checkRun fails a whole run of lane, its report at report, that ran none of the tests of the mode
// its part declares.
func checkRun(registry *project.Registry, repository string, lane project.Planned, report string, stderr io.Writer) (int, error) {
	data, _ := os.ReadFile(report)
	none, err := registry.RanNone(repository, lane, data)
	if err != nil {
		return 1, err
	}
	if !none {
		return 0, nil
	}
	_, err = fmt.Fprintf(stderr, "lane %s ran no test of the %s mode its part declares: its selector runs none, or the part declares a mode it lacks\n", lane.ID, lane.Mode)
	return 1, err
}

// freshReport makes room for a run's report, removing an earlier run's and its record.
func freshReport(report string) error {
	if err := os.MkdirAll(filepath.Dir(report), 0o755); err != nil {
		return err
	}
	for _, file := range []string{report, report + ".raw"} {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// finishReport turns a part's runner record, beside its report, into the report through its
// filter within ctx, processes and the output's drain, as a command runs, and the part's
// environment, its jq the one that environment's PATH finds, then names its tests from the
// repository; a run without either leaves none.
func finishReport(ctx context.Context, processes *laneProcesses, report, filter, dir, part string, env []string, exits ...int) error {
	if _, err := os.Stat(report + ".raw"); err == nil && filter != "" {
		var filtered bytes.Buffer
		convert := exec.CommandContext(ctx, "bash", "-c", `exec jq "$@"`, "jq", "-nR", "--arg", "checkout", dir+string(filepath.Separator), filter, report+".raw")
		convert.Env, convert.Stdout, convert.WaitDelay = env, &filtered, outputDrain
		err := processes.start(convert)
		if err == nil {
			err = convert.Wait()
		}
		if err != nil {
			return fmt.Errorf("reading the lane's record: %w", err)
		}
		if err := os.WriteFile(report, filtered.Bytes(), 0o644); err != nil {
			return err
		}
		if err := os.Remove(report + ".raw"); err != nil {
			return err
		}
	}
	if _, err := os.Stat(report); err == nil && (part != "." || len(exits) > 0) {
		return prefixReport(report, part, exits...)
	}
	return nil
}

// activator is what provisioning activates for capabilities, nothing where they name none.
type activator func(capabilities ...string) (engine.Environment, error)

// activation activates, as the host's package execution publishes it, the packages options'
// catalog, else infra's, holds for capabilities, through options' runtime, else production's; it
// refuses where one is not ready, as its probe says, but one the machine provides itself (its
// configuration's provision.host).
func activation(options Options, platformID, infra string) activator {
	return func(capabilities ...string) (engine.Environment, error) {
		if len(capabilities) == 0 {
			return engine.Environment{}, nil
		}
		cfg, err := config.Load(ConfigFacts(platformID), nil)
		if err != nil {
			return engine.Environment{}, err
		}
		catalogPath := options.CatalogPath
		if catalogPath == "" {
			catalogPath = filepath.Join(infra, "provision", "catalog.json")
		}
		cat, err := catalog.Load(catalogPath)
		if err != nil {
			return engine.Environment{}, err
		}
		runtime := options.Runtime
		if runtime == nil {
			production, err := newProduction(cat, platformID, infra, packageExecutionPolicies["host"], strategy.PublisherUser, false)
			if err != nil {
				return engine.Environment{}, err
			}
			runtime = production
		}
		provisioner := &engine.Engine{Catalog: cat, Platform: platformID, Runtime: runtime}
		verified, err := provisioner.Execute(engine.Request{Action: engine.ActionVerify, SelectionKind: engine.SelectionCapabilities, Capabilities: capabilities})
		if err != nil {
			return engine.Environment{}, err
		}
		provided := map[string]bool{}
		for _, capability := range strings.Fields(cfg.String("provision.host")) {
			provided[cat.Capabilities[capability].Supplier] = true
		}
		var unready []string
		for _, probe := range verified.Probed {
			if probe.State != engine.ProbeReady && !provided[probe.PackageID] {
				unready = append(unready, probe.PackageID+" "+probe.Detail)
			}
		}
		if len(unready) > 0 {
			return engine.Environment{}, Error{Msg: "the provisioned tools are not ready (" + strings.Join(unready, ", ") + "): run 'bash setup.sh development'"}
		}
		environment, err := provisioner.Environment(capabilities...)
		if err == nil && environment.Error != "" {
			err = Error{Msg: "the provisioned tools' activation is unavailable (" + environment.Error + "): run 'bash setup.sh development'"}
		}
		return environment, err
	}
}

// testEnvironment is what of the engine's environment git act passes a lane, then what activate
// gives the capabilities, its variables beneath the estate's caches and the PATH entries it leads with:
// what a project's tests see, run by a lane or by project test.
func testEnvironment(root, platformID string, activate activator, capabilities ...string) ([]string, error) {
	activated, err := activate(capabilities...)
	if err != nil {
		return nil, project.Refused{Reason: project.RefusedTools, Msg: err.Error()}
	}
	env := act.Inherited(os.Environ())
	cfg, err := config.Load(ConfigFacts(platformID, root), nil)
	if err != nil {
		return nil, err
	}
	locations, err := CacheLocations(platformID)
	if err != nil {
		return nil, err
	}
	caches, err := cfg.Env("host", locations, config.Runtime{})
	if err != nil {
		return nil, err
	}
	// A family variable replaces a package's, as in a package activation (Cargo's home).
	variables := map[string]string{}
	maps.Copy(variables, activated.Variables)
	maps.Copy(variables, caches.Variables)
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		env = append(env, name+"="+variables[name])
	}
	if len(activated.Paths) > 0 {
		env = append(env, "PATH="+strings.Join(append(activated.Paths, os.Getenv("PATH")), string(os.PathListSeparator)))
	}
	return env, nil
}

// laneEnvironment is a lane's test environment, capabilities activated, beneath its planned
// environment and its tree's version, as the lane action sets them.
func laneEnvironment(root, platformID string, lane project.Planned, activate activator, capabilities []string) ([]string, error) {
	env, err := testEnvironment(root, platformID, activate, capabilities...)
	if err != nil {
		return nil, err
	}
	git := func(args ...string) (string, error) {
		output, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
		return strings.TrimSpace(string(output)), err
	}
	// A component's lane stamps its own part's version, the root's where its path holds none; a
	// version.txt that is no readable regular file fails the lane.
	versionFile := filepath.Join(root, filepath.FromSlash(lane.Path), "version.txt")
	if _, err := os.Stat(versionFile); errors.Is(err, fs.ErrNotExist) {
		versionFile = filepath.Join(root, "version.txt")
	}
	release, version, build := "", "", ""
	content, err := os.ReadFile(versionFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, Error{Msg: fmt.Sprintf("%s cannot be read as a regular file: %v", versionFile, err)}
	}
	if err == nil {
		parsed, parseErr := project.ParseVersionBytes(content)
		if parseErr != nil {
			return nil, Error{Msg: project.SemVerLineError}
		}
		release = parsed.Release()
		oid, err := git("rev-parse", "--short", "HEAD")
		if err != nil {
			return nil, err
		}
		if status, err := git("status", "--porcelain"); err != nil || status != "" {
			oid += ".dirty"
		}
		if build, err = git("rev-list", "--count", "HEAD"); err != nil {
			return nil, err
		}
		version = release + "+" + oid
	}
	epoch, err := git("log", "-1", "--format=%ct")
	if err != nil {
		return nil, err
	}
	env = append(env, "KEROACK_RELEASE="+release, "KEROACK_VERSION="+version, "KEROACK_BUILD_NUMBER="+build,
		"SOURCE_DATE_EPOCH="+epoch, "KEROACK_ROOT="+root)
	for _, name := range slices.Sorted(maps.Keys(lane.Env)) {
		env = append(env, name+"="+lane.Env[name])
	}
	return env, nil
}

// confinement is the confine words of the lane's tests, as its plan says: read-only but for its
// report's directory, its toolchain's scratch, each a bash word expanded in the lane's directory
// and environment within ctx, as CI expands it, and fresh temporary directories; offline.
func confinement(ctx context.Context, processes *laneProcesses, lane project.Planned, dir string, env []string) ([]string, error) {
	if lane.Confine == nil {
		return nil, nil
	}
	var words []string
	if lane.Confine.ReadOnly {
		words = append(words, "--read-only", "--writable", filepath.Dir(lane.Env["KEROACK_REPORT"]))
		expand := exec.CommandContext(ctx, "bash", append([]string{"-c", `for word; do eval "printf '%s\0' \"$word\""; done`, "bash"}, lane.Confine.Writable...)...)
		var expanded bytes.Buffer
		expand.Dir, expand.Env, expand.Stdout, expand.WaitDelay = dir, env, &expanded, outputDrain
		err := processes.start(expand)
		if err == nil {
			err = expand.Wait()
		}
		if err != nil {
			return nil, fmt.Errorf("expanding the lane's scratch: %w", err)
		}
		for path := range strings.SplitSeq(expanded.String(), "\x00") {
			if path != "" {
				words = append(words, "--writable", path)
			}
		}
		for _, variable := range lane.Confine.Temporary {
			words = append(words, "--temporary", variable)
		}
	}
	if lane.Confine.Offline {
		words = append(words, "--network", "off")
	}
	return words, nil
}

// prefixReport binds the runner's original command exits and names each test from the
// repository, preserving the runner's other fields.
func prefixReport(report, part string, exits ...int) error {
	data, err := os.ReadFile(report)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return fmt.Errorf("reading the lane's report %s: %v", report, err)
	}
	if part != "." {
		var tests []map[string]any
		var flaky []string
		if err := json.Unmarshal(fields["tests"], &tests); err != nil || json.Unmarshal(fields["flaky"], &flaky) != nil {
			return fmt.Errorf("reading the lane's report %s: %v", report, err)
		}
		for _, test := range tests {
			test["id"] = part + "/" + fmt.Sprint(test["id"])
		}
		for index, id := range flaky {
			flaky[index] = part + "/" + id
		}
		if fields["tests"], err = json.Marshal(tests); err != nil {
			return err
		}
		if fields["flaky"], err = json.Marshal(flaky); err != nil {
			return err
		}
	}
	if len(exits) > 0 {
		fields["test_exits"], _ = json.Marshal(exits)
	}
	data, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	return os.WriteFile(report, data, 0o644)
}

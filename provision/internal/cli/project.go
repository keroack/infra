package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/act"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/project"
	"github.com/keroack/infra/provision/internal/strategy"
)

// executable is the engine that project test names to its parts' runs.
var executable = os.Executable

const ProjectUsage = `Project plans from the registry, each part's toolchain detected

Usage: keroack-provision project plan --root DIR [--execution hosted|act|host|estate] [--host linux|macos|windows]
         [--trigger TRIGGER [--base REF] [--lane ID]]   (a run's lanes; KEROACK_BILLABLE_TESTS=1 grants, KEROACK_BILLABLE_BUDGET_USD budgets)
       keroack-provision project install-args --root DIR -- [INSTALL_OPTION|SELECTION]... (NUL argv)
       keroack-provision project describe --starter STARTER [--platforms CSV|all] | --root DIR
       keroack-provision project pre-commit|agents|map --root DIR
       keroack-provision project check-versions --root DIR [--base REF] [--tag TAG]   (validate declared version.txt SemVer 2.0.0 format, monotonic bumps, and release-tag parity)
       keroack-provision project refresh --root DIR [--check]
       keroack-provision project job-image [--check]   (Infra's estate job recipe from its frozen inputs)
       keroack-provision project create --root DIR --starter STARTER [--name NAME] [--platforms CSV|all]
       keroack-provision project classify --root DIR -- PATH...
       keroack-provision project affected --root DIR --base REF   (the parts a change reaches, and its tests by the impact map; KEROACK_IMPACT_MAP names one)
       keroack-provision project collect --root DIR --lane ID --trigger TRIGGER [--execution hosted|act|host|estate]   (after its sync, the environment in which the lane's tests list their files, one NAME=VALUE line each; none where it selects without)
       keroack-provision project select --root DIR --lane ID --trigger TRIGGER [--base REF] [--execution hosted|act|host|estate]   (after its collection, the lane's tests its stage runs: selected=, record= and context= lines; status 3 runs none)
       keroack-provision project impact --root DIR [--trigger TRIGGER] [--merge DIR | --nearest REF | --import FILE]   (plan HEAD's impact map, merge recordings, full at a full stage's trigger, export a selection's map, or import HEAD's complete map)
       keroack-provision project test --root DIR -- FILE...   (each part's sync, then its tests, fail-fast)
       keroack-provision project run --root DIR --lane ID   (one lane this host's plan runs, natively from its path: its sync once, its commands, tests and mode proof, confined, within its timeout)
       keroack-provision project check-run --root DIR --lane ID [--execution hosted|act|host|estate]   (after a whole run of the lane's tests, fails one of a mode its part declares whose report names no test that ran)
       keroack-provision project artifacts --root DIR [--offline]
       keroack-provision project execution   (execution scope for CI: act when ACT=true, else KEROACK_EXECUTION or hosted)
       keroack-provision project schema
       plan and describe accept --registry FILE (- for standard input) in place of the checkout's registry.toml; a plan from it is a preview, its lanes naming no pin`

// runProject answers from scaffold/templates/registry.toml in the Infra checkout at root.
func runProject(args []string, stdout, stderr io.Writer, platformID, root string, given Options) (int, error) {
	if len(args) == 0 {
		return 1, Error{Msg: ProjectUsage}
	}
	operation := args[0]
	if operation == "help" && len(args) == 1 {
		_, err := io.WriteString(stdout, ProjectUsage+"\n")
		return 0, err
	}
	if operation == "schema" && len(args) == 1 {
		_, err := stdout.Write(project.PlanSchema())
		return 0, err
	}
	if operation == "job-image" && (len(args) == 1 || len(args) == 2 && args[1] == "--check") {
		return 0, act.EstateImage(root, len(args) == 2)
	}
	host, _, _ := strings.Cut(platformID, "-")
	values := map[string]string{"--execution": "host", "--host": host,
		"--registry": filepath.Join(root, "scaffold", "templates", "registry.toml")}
	allowed := map[string][]string{"plan": {"--root", "--execution", "--host", "--registry", "--trigger", "--base", "--lane"},
		"describe":     {"--starter", "--platforms", "--root", "--registry"},
		"install-args": {"--root"},
		"pre-commit":   {"--root", "--registry"}, "agents": {"--root", "--registry"}, "map": {"--root"},
		"check-versions": {"--root", "--base", "--tag", "--registry"},
		"classify":       {"--root", "--registry"}, "test": {"--root", "--registry"},
		"affected":  {"--root", "--base", "--registry"},
		"collect":   {"--root", "--lane", "--trigger", "--execution", "--registry"},
		"select":    {"--root", "--lane", "--trigger", "--base", "--execution", "--registry"},
		"run":       {"--root", "--lane", "--registry"},
		"check-run": {"--root", "--lane", "--execution", "--registry"},
		"impact":    {"--root", "--merge", "--nearest", "--import", "--trigger", "--registry"},
		"artifacts": {"--root", "--registry"}, "refresh": {"--root"}, "create": {"--root", "--starter", "--name", "--platforms"}, "execution": {}}[operation]
	if allowed == nil {
		return 1, Error{Msg: ProjectUsage}
	}
	// classify and test take their paths after --.
	options, paths := args[1:], []string(nil)
	offline, check := false, false
	if index := slices.Index(options, "--check"); operation == "refresh" && index >= 0 {
		check, options = true, slices.Delete(slices.Clone(options), index, index+1)
	}
	if index := slices.Index(options, "--offline"); operation == "artifacts" && index >= 0 {
		offline, options = true, slices.Delete(slices.Clone(options), index, index+1)
	}
	if operation == "classify" || operation == "test" || operation == "install-args" {
		separator := slices.Index(options, "--")
		if separator < 0 {
			return 1, Error{Msg: ProjectUsage}
		}
		options, paths = options[:separator], options[separator+1:]
	}
	seen := map[string]bool{}
	for index := 0; index < len(options); index += 2 {
		name := options[index]
		if !slices.Contains(allowed, name) || seen[name] || index+1 >= len(options) {
			return 1, Error{Msg: ProjectUsage}
		}
		seen[name] = true
		values[name] = options[index+1]
	}
	if operation == "execution" {
		_, err := fmt.Fprintln(stdout, ciExecution())
		return 0, err
	}
	if operation == "create" {
		return runProjectCreate(values, root, stdout)
	}
	if operation == "refresh" {
		if values["--root"] == "" {
			return 1, Error{Msg: "refresh requires --root DIR"}
		}
		status, err := runProjectRefresh(values["--root"], root, check, stdout, stderr)
		if err != nil {
			status = projectMutationStatus(err)
		}
		return status, err
	}
	var registry *project.Registry
	var err error
	if values["--registry"] == "-" {
		registry, err = project.ReadRegistry(os.Stdin)
	} else {
		registry, err = project.LoadRegistry(values["--registry"])
	}
	if err != nil {
		return 1, err
	}
	registry.Overridden = seen["--registry"]
	if operation == "pre-commit" || operation == "agents" {
		repository, err := filepath.Abs(values["--root"])
		if err == nil {
			repository, err = filepath.EvalSymlinks(repository)
		}
		if err != nil || values["--root"] == "" {
			return 1, Error{Msg: operation + " requires --root DIR"}
		}
		infra, err := filepath.EvalSymlinks(root)
		if err != nil {
			return 1, err
		}
		render := registry.PreCommit
		if operation == "agents" {
			render = registry.Agents
		}
		rendered, err := render(repository, infra)
		if err != nil {
			return 1, err
		}
		_, err = io.WriteString(stdout, rendered)
		return 0, err
	}
	if operation == "map" {
		if values["--root"] == "" {
			return 1, Error{Msg: "map requires --root DIR"}
		}
		problems, err := project.CheckMap(values["--root"])
		if err != nil {
			return 1, err
		}
		for _, problem := range problems {
			if _, err := fmt.Fprintf(stdout, "repository map: %s\n", problem); err != nil {
				return 1, err
			}
		}
		if len(problems) > 0 {
			return 1, nil
		}
		return 0, nil
	}
	if operation == "check-versions" {
		if values["--root"] == "" {
			return 1, Error{Msg: "check-versions requires --root DIR"}
		}
		problems, err := registry.CheckVersions(values["--root"], project.VersionCheckOptions{
			BaseRef:          values["--base"],
			Tag:              values["--tag"],
			GitHubRef:        os.Getenv("GITHUB_REF"),
			PreCommitFromRef: os.Getenv("PRE_COMMIT_FROM_REF"),
		})
		if err != nil {
			return 1, err
		}
		for _, problem := range problems {
			if _, err := fmt.Fprintf(stdout, "versions: %s\n", problem); err != nil {
				return 1, err
			}
		}
		if len(problems) > 0 {
			return 1, nil
		}
		return 0, nil
	}
	if operation == "affected" {
		if values["--root"] == "" || values["--base"] == "" {
			return 1, Error{Msg: "affected requires --root DIR and --base REF"}
		}
		changes, err := project.Changes(values["--root"], values["--base"])
		if err != nil {
			return 1, err
		}
		family, err := impactFamily(platformID)
		if err != nil {
			return 1, err
		}
		reached, selection, err := registry.Select(values["--root"], values["--base"], changes, family, os.Getenv("KEROACK_IMPACT_MAP"), nil)
		if err != nil {
			return 1, err
		}
		encoded, err := json.Marshal(map[string]any{"reached": append([]string{}, reached...), "selection": selection})
		if err != nil {
			return 1, err
		}
		_, err = fmt.Fprintf(stdout, "%s\n", encoded)
		return 0, err
	}
	if operation == "impact" {
		operations := 0
		for _, option := range []string{"--merge", "--nearest", "--import"} {
			if seen[option] {
				operations++
			}
		}
		if values["--root"] == "" || operations > 1 {
			return 1, Error{Msg: "impact requires --root DIR and at most one of --merge DIR, --nearest REF and --import FILE"}
		}
		family, err := impactFamily(platformID)
		if err != nil {
			return 1, err
		}
		var answer any
		switch {
		case seen["--nearest"]:
			file, err := registry.NearestMap(values["--root"], values["--nearest"], family)
			if err != nil {
				return 1, err
			}
			if file != "" {
				_, err = fmt.Fprintln(stdout, file)
			}
			return 0, err
		case seen["--merge"]:
			answer, err = registry.MergeImpact(values["--root"], family, values["--merge"], registry.Stages[values["--trigger"]] == project.StageFull)
		case seen["--import"]:
			answer, err = registry.ImportImpact(values["--root"], family, values["--import"])
		default:
			answer, err = registry.PlanImpact(values["--root"], family, registry.Stages[values["--trigger"]] == project.StageFull)
		}
		if err != nil {
			return 1, err
		}
		encoded, err := json.Marshal(answer)
		if err != nil {
			return 1, err
		}
		_, err = fmt.Fprintf(stdout, "%s\n", encoded)
		return 0, err
	}
	if operation == "classify" || operation == "test" {
		if values["--root"] == "" || operation == "test" && len(paths) == 0 {
			return 1, Error{Msg: operation + " requires --root DIR and paths after --"}
		}
		if operation == "test" {
			repository, err := physicalProjectRoot(values["--root"])
			if err != nil {
				return 1, err
			}
			runs, refused := registry.Test(repository, host, paths)
			return runTests(repository, platformID, runs, refused, activation(given, platformID, root), stdout, stderr)
		}
		classified, err := registry.Classify(values["--root"], paths)
		if err != nil {
			return 1, err
		}
		return 0, writeJSON(stdout, classified)
	}
	if operation == "artifacts" {
		if values["--root"] == "" {
			return 1, Error{Msg: "artifacts requires --root DIR"}
		}
		marker, err := registry.ReadMarker(values["--root"])
		if err != nil {
			return 1, err
		}
		layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment())
		if err != nil {
			return 1, err
		}
		client := &http.Client{Timeout: 10 * time.Minute}
		if err := fetchArtifacts(stdout, marker.Artifacts, layout.Cache, offline, client); err != nil {
			return 1, err
		}
		return 0, nil
	}
	if operation == "describe" && seen["--root"] {
		if seen["--starter"] || seen["--platforms"] {
			return 1, Error{Msg: "describe takes --root or --starter, not both"}
		}
		description, err := registry.DescribeProject(values["--root"])
		if err != nil {
			return 1, err
		}
		return 0, writeJSON(stdout, description)
	}
	if operation == "describe" {
		if seen["--platforms"] && values["--platforms"] == "" {
			return 1, Error{Msg: "--platforms must not be empty"}
		}
		description, err := registry.Describe(values["--starter"], values["--platforms"])
		if err != nil {
			return 1, err
		}
		return 0, writeJSON(stdout, description)
	}
	if values["--root"] == "" {
		return 1, Error{Msg: "plan requires --root"}
	}
	repository, err := physicalProjectRoot(values["--root"])
	if err != nil {
		return 1, err
	}
	execution := laneExecution(seen, values)
	if operation == "collect" {
		return collectLane(registry, repository, root, execution, values, stdout)
	}
	if operation == "select" {
		return selectLane(registry, repository, root, platformID, execution, values, stdout, stderr)
	}
	if operation == "run" {
		return runLane(registry, repository, root, platformID, values, activation(given, platformID, root), stdout, stderr)
	}
	if operation == "check-run" {
		lane, err := plannedLane(registry, "check-run", repository, root, execution, values, false)
		if err != nil {
			return 1, err
		}
		return checkRun(registry, repository, lane, filepath.Join(repository, lane.Path, lane.Env["KEROACK_REPORT"]), stderr)
	}
	plan, err := registry.Plan(repository, root, values["--execution"], values["--host"])
	if err != nil {
		return 1, err
	}
	if operation == "install-args" {
		return 0, writeProjectInstallArguments(stdout, stderr, paths, platformID, plan.Development)
	}
	if seen["--trigger"] {
		run := project.Run{Trigger: values["--trigger"], Base: values["--base"], Lane: values["--lane"],
			Granted: os.Getenv("KEROACK_BILLABLE_TESTS") == "1", Budget: os.Getenv("KEROACK_BILLABLE_BUDGET_USD")}
		if err := registry.Scope(repository, plan, run); err != nil {
			return 1, err
		}
	}
	return 0, writeJSON(stdout, plan)
}

func physicalProjectRoot(root string) (string, error) {
	repository, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(repository); err != nil || !info.IsDir() {
		return "", Error{Msg: "repository root must be a physical directory"}
	}
	return filepath.EvalSymlinks(repository)
}

// impactFamily is the impact cache family's directory on this machine.
func impactFamily(platformID string) (string, error) {
	cfg, err := config.Load(ConfigFacts(platformID), nil)
	if err != nil {
		return "", err
	}
	impact := slices.IndexFunc(config.Families, func(family config.Family) bool { return family.Name == "impact" })
	family, err := cfg.Family(config.Families[impact], config.Locations{})
	return family.Path, err
}

// runTests runs each part's sync, then its tests, from its path, in a lane's test environment
// with its parts' tools activated, and stops at the first failure with its status; a run its
// plan refused runs none. Whatever its status, the run's report, .cache/lanes/test.json, joins
// its parts'.
func runTests(root, platformID string, runs []project.TestRun, refused error, activate activator, stdout, stderr io.Writer) (int, error) {
	report := filepath.Join(root, ".cache", "lanes", "test.json")
	if err := freshReport(report); err != nil {
		return 1, err
	}
	joined, unreached, status := testReport{Flaky: []string{}, Tests: []json.RawMessage{}}, false, 0
	// A refused run, a part that cannot start or report, or a run whose tools cannot activate,
	// ends incomplete, its error kept, and a refusal says why.
	finish := func(status int, err error) (int, error) {
		if refused := (project.Refused{}); errors.As(err, &refused) {
			joined.Refused = refused.Reason
		}
		if err != nil {
			joined.Complete = &unreached
		}
		data, marshalled := json.Marshal(joined)
		if err = cmp.Or(err, marshalled); marshalled == nil {
			err = cmp.Or(err, os.WriteFile(report, data, 0o644))
		}
		return status, err
	}
	if refused != nil {
		return finish(1, refused)
	}
	var capabilities []string
	for _, run := range runs {
		capabilities = append(capabilities, run.Capabilities...)
	}
	env, err := testEnvironment(root, platformID, activate, capabilities...)
	if err != nil {
		return finish(1, err)
	}
	joined.Complete, joined.Build = new(true), new("passed")
	env = append(env, "KEROACK_REPORT="+report)
	// Its reports convert as a lane's do.
	processes, err := newLaneProcesses()
	if err != nil {
		return finish(1, err)
	}
	defer processes.end()
	engine, err := executable()
	if err != nil {
		return finish(1, err)
	}
	for _, run := range runs {
		tested := false
		var exits []int
		for index, command := range run.Commands {
			if status != 0 {
				break
			}
			tested = index == len(run.Commands)-1
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", command)
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = filepath.Join(root, run.Path), append(slices.Clone(env), "KEROACK_ENGINE="+engine), stdout, stderr
			for name, value := range run.Env {
				cmd.Env = append(cmd.Env, name+"="+value)
			}
			var exited *exec.ExitError
			if err := cmd.Run(); errors.As(err, &exited) {
				status = exited.ExitCode()
			} else if err != nil {
				return finish(1, err)
			}
			if tested {
				exits = append(exits, status)
			}
		}
		part := testReport{Complete: &unreached}
		if tested {
			part, err = partReport(processes, report, filepath.Join(root, run.Path), run, env, exits...)
		}
		joined.join(part)
		if err != nil {
			return finish(1, err)
		}
	}
	return finish(status, nil)
}

// testReport is what a run's parts' reports join: their tests and flaky ones, and whether every
// part's tests built and ran to their end, absent where a part does not say, whether every failed
// build failed on unresolved names, and why a part refused to run them.
type testReport struct {
	Build      *string           `json:"build,omitempty"`
	BuildCause string            `json:"build_cause,omitempty"`
	Complete   *bool             `json:"complete,omitempty"`
	Refused    project.Refusal   `json:"refused,omitempty"`
	Flaky      []string          `json:"flaky"`
	Tests      []json.RawMessage `json:"tests"`
	TestExits  []int             `json:"test_exits,omitempty"`
}

func (r *testReport) join(part testReport) {
	r.TestExits = append(r.TestExits, part.TestExits...)
	r.Tests, r.Flaky, r.Refused = append(r.Tests, part.Tests...), append(r.Flaky, part.Flaky...), cmp.Or(part.Refused, r.Refused)
	switch {
	case part.Complete != nil && !*part.Complete:
		r.Complete = part.Complete
	case part.Complete == nil && (r.Complete == nil || *r.Complete):
		r.Complete = nil
	}
	switch {
	case part.Build != nil && *part.Build == "failed":
		r.Build, r.BuildCause = part.Build, map[bool]string{true: "unresolved", false: "other"}[part.BuildCause == "unresolved" && cmp.Or(r.BuildCause, "unresolved") == "unresolved"]
	case part.Build == nil && (r.Build == nil || *r.Build != "failed"):
		r.Build = nil
	}
}

// partReport is a tested part's report, which it then leaves to the next part: none where its
// run wrote none.
func partReport(processes *laneProcesses, report, dir string, run project.TestRun, env []string, exits ...int) (testReport, error) {
	part := testReport{TestExits: exits}
	if err := finishReport(context.Background(), processes, report, run.Report, dir, run.Path, env, exits...); err != nil {
		return part, err
	}
	data, err := os.ReadFile(report)
	if errors.Is(err, os.ErrNotExist) {
		return part, nil
	}
	if err != nil || json.Unmarshal(data, &part) != nil {
		return part, fmt.Errorf("reading the part's report %s: %v", report, err)
	}
	return part, os.Remove(report)
}

// fetchArtifacts prints each declared artifact's name and its verified path in the downloads
// family, fetching what is missing unless offline, when a missing one fails.
func fetchArtifacts(stdout io.Writer, artifacts []project.Artifact, downloads string, offline bool, client *http.Client) error {
	for _, artifact := range artifacts {
		path := filepath.Join(downloads, artifact.Name+"-"+artifact.SHA256)
		var err error
		if offline {
			err = strategy.VerifiedFile(path, artifact.SHA256)
		} else {
			err = strategy.DownloadVerified(client, artifact.URL, artifact.SHA256, path, artifact.Size)
		}
		if err != nil {
			return fmt.Errorf("artifact %s: %w", artifact.Name, err)
		}
		if _, err := fmt.Fprintf(stdout, "%s\t%s\n", artifact.Name, path); err != nil {
			return err
		}
	}
	return nil
}

// ciExecution returns the CI execution scope: act when ACT=true, else KEROACK_EXECUTION or hosted.
func ciExecution() string {
	if os.Getenv("ACT") == "true" {
		return "act"
	}
	return cmp.Or(os.Getenv("KEROACK_EXECUTION"), "hosted")
}

// laneExecution is --execution when given, else ciExecution.
func laneExecution(seen map[string]bool, values map[string]string) string {
	if seen["--execution"] {
		return values["--execution"]
	}
	return ciExecution()
}

// plannedLane is the lane --lane names among those the project plans for execution, requiring --trigger when needTrigger is set.
func plannedLane(registry *project.Registry, operation, repository, infra, execution string, values map[string]string, needTrigger bool) (project.Planned, error) {
	plan, err := registry.Plan(repository, infra, execution, values["--host"])
	if err != nil {
		return project.Planned{}, err
	}
	index := slices.IndexFunc(plan.Lanes, func(lane project.Planned) bool { return lane.ID == values["--lane"] })
	if index < 0 || needTrigger && values["--trigger"] == "" {
		requirement := operation + " requires --lane ID planned here"
		if needTrigger {
			requirement += " and --trigger TRIGGER"
		}
		return project.Planned{}, Error{Msg: requirement}
	}
	return plan.Lanes[index], nil
}

// collectLane prints the environment in which the lane's tests list their files natively, one
// variable a line, or nothing where the lane selects without a collection.
func collectLane(registry *project.Registry, repository, infra, execution string, values map[string]string, stdout io.Writer) (int, error) {
	lane, err := plannedLane(registry, "collect", repository, infra, execution, values, true)
	if err != nil {
		return 1, err
	}
	environment, err := registry.CollectLane(repository, lane, values["--trigger"])
	if err != nil {
		return 1, err
	}
	for _, variable := range environment {
		if _, err := fmt.Fprintln(stdout, variable); err != nil {
			return 1, err
		}
	}
	return 0, nil
}

// selectLane prints what the lane runs at the run's trigger, as GitHub step outputs: its test
// files, shell words from its path, none naming every test, where it records its impact, and
// the files its hooks run on, as pre-commit's shell words; status 3 says it runs no test.
func selectLane(registry *project.Registry, repository, infra, platformID, execution string, values map[string]string, stdout, stderr io.Writer) (int, error) {
	lane, err := plannedLane(registry, "select", repository, infra, execution, values, true)
	if err != nil {
		return 1, err
	}
	family, err := impactFamily(platformID)
	if err != nil {
		return 1, err
	}
	selected, err := registry.SelectLane(repository, family, lane, values["--trigger"], values["--base"], stderr)
	if err != nil {
		return 1, err
	}
	words := func(values []string) string {
		quoted := make([]string, len(values))
		for at, value := range values {
			quoted[at] = config.ShellQuote(value)
		}
		return strings.Join(quoted, " ")
	}
	if _, err := fmt.Fprintf(stdout, "selected=%s\nrecord=%s\ncontext=%s\nhooks=%s\n", words(selected.Run), selected.Record, selected.Context, words(selected.Hooks)); err != nil {
		return 1, err
	}
	if selected.None() {
		return 3, nil
	}
	return 0, nil
}

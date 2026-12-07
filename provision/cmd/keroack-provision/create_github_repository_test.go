package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

type createGHReply struct {
	Status int     `json:"status"`
	Stdout *string `json:"stdout,omitempty"`
}

type createGHCall struct {
	Argv  []string `json:"argv"`
	Stdin string   `json:"stdin"`
}

type createGHBuiltFake struct {
	path string
	err  error
}

const createGHFakeSource = `package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
)

type reply struct {
	Status int     ` + "`json:\"status\"`" + `
	Stdout *string ` + "`json:\"stdout,omitempty\"`" + `
}

type record struct {
	Argv  []string ` + "`json:\"argv\"`" + `
	Stdin string   ` + "`json:\"stdin\"`" + `
}

func main() {
	args := os.Args[1:]
	if args == nil {
		args = []string{}
	}
	var stdin string
	if slices.Contains(args, "-") {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		stdin = string(data)
	}
	line, err := json.Marshal(record{Argv: args, Stdin: stdin})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logFile, err := os.OpenFile(os.Getenv("FAKE_GH_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := logFile.Write(append(line, '\n')); err != nil {
		_ = logFile.Close()
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := logFile.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	queuePath := os.Getenv("FAKE_GH_QUEUE")
	raw, err := os.ReadFile(queuePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var replies []reply
	if err := json.Unmarshal(raw, &replies); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(replies) == 0 {
		fmt.Fprintln(os.Stderr, "unexpected gh call")
		os.Exit(1)
	}
	current := replies[0]
	remaining, err := json.Marshal(replies[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(queuePath, remaining, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if current.Stdout != nil {
		fmt.Println(*current.Stdout)
	}
	os.Exit(current.Status)
}
`

var createGHBuildFake = sync.OnceValue(func() createGHBuiltFake {
	dir, err := os.MkdirTemp("", "keroack-fake-gh-*")
	if err != nil {
		return createGHBuiltFake{err: fmt.Errorf("mktemp fake gh: %w", err)}
	}
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(createGHFakeSource), 0o644); err != nil {
		return createGHBuiltFake{err: fmt.Errorf("write fake gh source: %w", err)}
	}
	exe := filepath.Join(dir, "gh")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", exe, src)
	cmd.Dir = dir
	env := infratest.SliceToEnv(os.Environ())
	for _, k := range []string{"GOOS", "GOARCH", "GOFLAGS", "GOTOOLCHAIN", "GOENV", "GOWORK"} {
		delete(env, k)
	}
	cmd.Env = infratest.EnvToSlice(env)
	if out, err := cmd.CombinedOutput(); err != nil {
		return createGHBuiltFake{err: fmt.Errorf("build fake gh: %w\n%s", err, string(out))}
	}
	return createGHBuiltFake{path: exe}
})

func createGHFakeBinary(t testing.TB) string {
	t.Helper()
	infratest.RequireExecutable(t, "go", "Go is required for fake gh fixture")
	built := createGHBuildFake()
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.path
}

func createGHScript(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "cmd", "project", "create-github-repository.sh")
}

func createGHStrPtr(s string) *string { return &s }

func createGHPreflight() []createGHReply {
	return []createGHReply{{Status: 0}, {Status: 1}} // signed in; free name
}

func createGHInvoke(
	t testing.TB,
	dir string,
	replies []createGHReply,
	service bool,
	args ...string,
) (infratest.CmdResult, []createGHCall) {
	t.Helper()
	project := filepath.Join(dir, "project")
	tools := filepath.Join(dir, "bin")
	for _, d := range []string{
		filepath.Join(project, ".keroack"),
		filepath.Join(project, ".github", "workflows"),
		tools,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	infratest.WriteText(t, filepath.Join(project, ".keroack", "project.toml"), "[project]\nschema = 1\n")
	if service {
		infratest.WriteText(t, filepath.Join(project, ".github", "workflows", "build-image.yaml"), "name: Images\n")
	}

	fakeData, err := os.ReadFile(createGHFakeBinary(t))
	if err != nil {
		t.Fatalf("read fake gh binary: %v", err)
	}
	ghName := "gh"
	if runtime.GOOS == "windows" {
		ghName = "gh.exe"
	}
	infratest.WriteFile(t, filepath.Join(tools, ghName), fakeData, 0o755)

	queuePath := filepath.Join(dir, "queue.json")
	logPath := filepath.Join(dir, "log.jsonl")
	if replies == nil {
		replies = []createGHReply{}
	}
	infratest.WriteJSON(t, queuePath, replies)
	infratest.WriteText(t, logPath, "")

	env := map[string]string{
		"PATH":          tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FAKE_GH_QUEUE": queuePath,
		"FAKE_GH_LOG":   logPath,
	}
	res := infratest.TryBash(t, infratest.CmdOptions{Dir: project, Env: env}, createGHScript(t), args...)

	var calls []createGHCall
	rawLog := strings.TrimSpace(infratest.ReadText(t, logPath))
	if rawLog != "" {
		for line := range strings.SplitSeq(rawLog, "\n") {
			if line == "" {
				continue
			}
			var c createGHCall
			if err := json.Unmarshal([]byte(line), &c); err != nil {
				t.Fatalf("unmarshal gh log line %q: %v", line, err)
			}
			calls = append(calls, c)
		}
	}
	return res, calls
}

func TestHeavyCreateGitHubRepositoryPreviewReadsAndWritesNothing(t *testing.T) {
	t.Parallel()
	res, calls := createGHInvoke(t, t.TempDir(), createGHPreflight(), false, "keroack/sample")
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	wantPrefixes := [][]string{{"auth", "status"}, {"repo", "view"}}
	if len(calls) != len(wantPrefixes) {
		t.Fatalf("expected %d gh calls, got %d: %#v", len(wantPrefixes), len(calls), calls)
	}
	for i, want := range wantPrefixes {
		if len(calls[i].Argv) < 2 || !slices.Equal(calls[i].Argv[:2], want) {
			t.Fatalf("call %d: expected prefix %v, got %v", i, want, calls[i].Argv)
		}
	}
	if !strings.Contains(res.Stdout, "Nothing was written") {
		t.Fatalf("expected preview message in stdout:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, `"enforcement": "disabled"`) {
		t.Fatalf("expected disabled enforcement in stdout:\n%s", res.Stdout)
	}
}

func TestHeavyCreateGitHubRepositoryApplyCreatesPrivateRepositoryAndDisabledRuleset(t *testing.T) {
	t.Parallel()
	replies := append(createGHPreflight(),
		createGHReply{Status: 0},
		createGHReply{Stdout: createGHStrPtr("42")},
		createGHReply{Stdout: createGHStrPtr("{}")},
	)
	res, calls := createGHInvoke(t, t.TempDir(), replies, true, "keroack/sample", "--apply")
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if len(calls) != 5 {
		t.Fatalf("expected 5 gh calls, got %d: %#v", len(calls), calls)
	}
	wantCreate := []string{
		"repo", "create", "keroack/sample", "--private", "--source", ".", "--remote", "origin",
	}
	if !slices.Equal(calls[2].Argv, wantCreate) {
		t.Fatalf("expected repo create argv %v, got %v", wantCreate, calls[2].Argv)
	}
	wantPost := []string{"api", "--method", "POST", "repos/keroack/sample/rulesets"}
	if len(calls[3].Argv) < 4 || !slices.Equal(calls[3].Argv[:4], wantPost) {
		t.Fatalf("expected POST rulesets prefix %v, got %v", wantPost, calls[3].Argv)
	}

	var ruleset struct {
		Enforcement string `json:"enforcement"`
		Conditions  struct {
			RefName struct {
				Include []string `json:"include"`
			} `json:"ref_name"`
		} `json:"conditions"`
		Rules []struct {
			Type       string         `json:"type"`
			Parameters map[string]any `json:"parameters"`
		} `json:"rules"`
	}
	if err := json.Unmarshal([]byte(calls[3].Stdin), &ruleset); err != nil {
		t.Fatalf("unmarshal ruleset stdin: %v\nstdin:\n%s", err, calls[3].Stdin)
	}
	if ruleset.Enforcement != "disabled" {
		t.Fatalf("expected enforcement disabled, got %q", ruleset.Enforcement)
	}
	if !slices.Equal(ruleset.Conditions.RefName.Include, []string{"refs/heads/main"}) {
		t.Fatalf("expected ref_name include [refs/heads/main], got %v", ruleset.Conditions.RefName.Include)
	}
	rules := make(map[string]map[string]any, len(ruleset.Rules))
	for _, r := range ruleset.Rules {
		rules[r.Type] = r.Parameters
	}
	wantRuleTypes := []string{"deletion", "non_fast_forward", "pull_request", "required_status_checks"}
	gotRuleTypes := make([]string, 0, len(rules))
	for k := range rules {
		gotRuleTypes = append(gotRuleTypes, k)
	}
	slices.Sort(gotRuleTypes)
	if !slices.Equal(gotRuleTypes, wantRuleTypes) {
		t.Fatalf("expected rule types %v, got %v", wantRuleTypes, gotRuleTypes)
	}
	if got := rules["pull_request"]["required_approving_review_count"]; got != float64(1) {
		t.Fatalf("expected required_approving_review_count=1, got %#v", got)
	}
	// A service builds its images and deploys none, so it requires the quality aggregate alone.
	checksRaw, err := json.Marshal(rules["required_status_checks"]["required_status_checks"])
	if err != nil {
		t.Fatalf("marshal required_status_checks: %v", err)
	}
	var checks []struct {
		Context       string `json:"context"`
		IntegrationID int    `json:"integration_id"`
	}
	if err := json.Unmarshal(checksRaw, &checks); err != nil {
		t.Fatalf("unmarshal required_status_checks: %v", err)
	}
	if len(checks) != 1 || checks[0].Context != "Project checks" || checks[0].IntegrationID != 15368 {
		t.Fatalf("unexpected required_status_checks: %+v", checks)
	}
	wantGet := []string{"api", "repos/keroack/sample/rulesets/42"}
	if !slices.Equal(calls[4].Argv, wantGet) {
		t.Fatalf("expected ruleset fetch argv %v, got %v", wantGet, calls[4].Argv)
	}
}

func TestHeavyCreateGitHubRepositoryExistingRepositoryOrRefusedRulesetFails(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	res, calls := createGHInvoke(
		t,
		filepath.Join(tmpDir, "taken"),
		[]createGHReply{{Status: 0}, {Status: 0}},
		false,
		"keroack/sample",
	)
	infratest.AssertFailure(t, res, 0, "keroack/sample already exists")
	if len(calls) != 2 {
		t.Fatalf("expected 2 gh calls for taken repo, got %d", len(calls))
	}

	replies := append(createGHPreflight(), createGHReply{Status: 0}, createGHReply{Status: 1})
	res, calls = createGHInvoke(
		t,
		filepath.Join(tmpDir, "free"),
		replies,
		false,
		"keroack/sample",
		"--apply",
	)
	infratest.AssertFailure(t, res, 0, "GitHub refused its ruleset")
	if len(calls) != 4 {
		t.Fatalf("expected 4 gh calls for refused ruleset, got %d", len(calls))
	}
}

func TestHeavyCreateGitHubRepositoryNeedsProjectRootAndOneRepository(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	script := createGHScript(t)
	for _, args := range [][]string{{}, {"sample"}, {"keroack/sample", "--force"}} {
		res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir}, script, args...)
		infratest.AssertFailure(t, res, 0, "Usage:")
	}
	res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir}, script, "keroack/sample")
	infratest.AssertFailure(t, res, 0, "a scaffolded project's root")
}

package workflowtest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const laneRepCheckout = "/runner/slot-3/checkout/app/"

type laneRepRegistry struct {
	Toolchains map[string]struct {
		Tests struct {
			Run    string `toml:"run"`
			Report string `toml:"report"`
		} `toml:"tests"`
	} `toml:"toolchains"`
	Reports map[string]struct {
		Record string `toml:"record"`
		Filter string `toml:"filter"`
	} `toml:"reports"`
}

func laneRepLoadRegistry(t testing.TB) laneRepRegistry {
	t.Helper()
	return infratest.ReadTOML[laneRepRegistry](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
}

func laneRepRunFilter(t testing.TB, checkout, filter, stdin string, extraArgs ...string) map[string]any {
	t.Helper()
	args := []string{"-nR", "--arg", "checkout", checkout, filter}
	args = append(args, extraArgs...)
	res := infratest.RunCmd(t, infratest.CmdOptions{Stdin: stdin}, "jq", args...)
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode jq report output: %v\nstdout:\n%s", err, res.Stdout)
	}
	return out
}

func laneRepEvents(t testing.TB, events ...map[string]any) string {
	t.Helper()
	var b strings.Builder
	for _, ev := range events {
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String()
}

func laneRepCompilerMessage(code *string, message, level string) map[string]any {
	var codeObj any
	if code != nil {
		codeObj = map[string]any{"code": *code}
	}
	return map[string]any{
		"reason": "compiler-message",
		"target": map[string]any{"kind": []string{"test"}, "name": "a"},
		"message": map[string]any{
			"code":    codeObj,
			"level":   level,
			"message": message,
		},
	}
}

func laneRepStrPtr(s string) *string { return &s }

func laneRepAnalyzed(codes ...string) map[string]any {
	diagnostics := make([]map[string]any, 0, len(codes)+1)
	for _, code := range codes {
		diagnostics = append(diagnostics, map[string]any{
			"code":     code,
			"severity": "ERROR",
			"type":     "COMPILE_TIME_ERROR",
		})
	}
	diagnostics = append(diagnostics, map[string]any{
		"code":     "unused_local_variable",
		"severity": "WARNING",
		"type":     "STATIC_WARNING",
	})
	return map[string]any{
		"version":     1,
		"diagnostics": diagnostics,
	}
}

func laneRepGoFailed(t testing.TB, pkg string) string {
	t.Helper()
	built := pkg + " [" + pkg + ".test]"
	return laneRepEvents(t,
		map[string]any{"ImportPath": built, "Action": "build-fail"},
		map[string]any{"Action": "start", "Package": pkg},
		map[string]any{"Action": "fail", "Package": pkg, "Elapsed": 0, "FailedBuild": built},
	)
}

func laneRepGoCause(t testing.TB, pkg, cause string) string {
	t.Helper()
	return laneRepEvents(t, map[string]any{
		"ImportPath": pkg + " [" + pkg + ".test]",
		"BuildCause": cause,
	})
}

// Each runner's own record of one run, as it writes it, trimmed to what the filter reads.
const laneRepGoRecord = `{"Action":"start","Package":"example.com/demo/sub"}
{"Action":"run","Package":"example.com/demo/sub","Test":"TestPass"}
{"Action":"output","Package":"example.com/demo/sub","Test":"TestPass/inner","Output":"ok\n"}
{"Action":"pass","Package":"example.com/demo/sub","Test":"TestPass/inner","Elapsed":0}
{"Action":"pass","Package":"example.com/demo/sub","Test":"TestPass","Elapsed":0}
{"Action":"fail","Package":"example.com/demo/sub","Test":"TestFail","Elapsed":0}
{"Action":"skip","Package":"example.com/demo/sub","Test":"TestSkip","Elapsed":0}
{"Action":"fail","Package":"example.com/demo/sub","Elapsed":0.003}
`

// libtest's lines, with cargo's on stderr naming each test binary: two binaries, a library's and an
// integration test's, of two packages may each hold a test of the same name. Cargo 1.100's build
// directory puts each binary beneath its package's folder, which the suite does not read.
const laneRepLibtestOutput = `     Running unittests src/lib.rs (/t/debug/build/a-one/1f96734e4293f773/out/a_one-1f96734e4293f773)

running 3 tests
test tests::ignored ... ignored, later
test tests::passes ... ok
test tests::fails ... FAILED

failures:
    tests::fails

test result: FAILED. 1 passed; 1 failed; 1 ignored; 0 measured; 0 filtered out; finished in 0.00s
     Running unittests src/lib.rs (/t/debug/build/b/8a70af0a0e67161a/out/b-8a70af0a0e67161a)

running 1 test
test tests::passes ... ok
     Running tests/loading.rs (/t/debug/build/b/c67d37330fa609df/out/loading-c67d37330fa609df)

running 1 test
test tests::passes ... ok
   Doc-tests a_one

running 1 test
test crates/a-one/src/lib.rs - f (line 1) ... ok
`

const laneRepCTestOutput = `Test project /work/build
    Start 1: passes
1/5 Test #1: passes ...........................   Passed    0.00 sec
    Start 2: fails
2/5 Test #2: fails ............................***Failed    0.00 sec
3/5 Test #3: skipped ..........................***Skipped   0.00 sec
4/5 Test #4: disabled .........................***Not Run (Disabled)   0.00 sec
Unable to find executable: /nonexistent/x
5/5 Test #5: missing ..........................***Not Run   0.00 sec

The following tests FAILED:
`

const laneRepUncompiled = "error: could not compile `r` (test \"a\") due to 2 previous errors\n"

func laneRepDartRecord(t testing.TB) string {
	t.Helper()
	return laneRepEvents(t,
		map[string]any{"type": "start", "protocolVersion": "0.1.1"},
		// Flutter names a suite by its absolute path, in whichever checkout ran it.
		map[string]any{
			"type":  "suite",
			"suite": map[string]any{"id": 0, "platform": "vm", "path": laneRepCheckout + "test/a_test.dart"},
		},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 1, "name": "loading test/a_test.dart", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 1, "result": "success", "skipped": false, "hidden": true},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 4, "name": "g passes", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 4, "result": "success", "skipped": false, "hidden": false},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 5, "name": "fails", "suiteID": 0}},
		map[string]any{"type": "error", "testID": 5, "error": "boom", "isFailure": true},
		map[string]any{"type": "testDone", "testID": 5, "result": "failure", "skipped": false, "hidden": false},
		// A test its metadata retries reports the failed attempt's error, then passes.
		map[string]any{"type": "testStart", "test": map[string]any{"id": 7, "name": "retried", "suiteID": 0}},
		map[string]any{"type": "error", "testID": 7, "error": "flake", "isFailure": true},
		map[string]any{"type": "print", "testID": 7, "messageType": "print", "message": "Retry: retried"},
		map[string]any{"type": "testDone", "testID": 7, "result": "success", "skipped": false, "hidden": false},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 6, "name": "skipped", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 6, "result": "success", "skipped": true, "hidden": false},
		// A VM test's own @ is escaped, so it names no platform.
		map[string]any{"type": "testStart", "test": map[string]any{"id": 8, "name": "passes@chrome", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 8, "result": "success", "skipped": false, "hidden": false},
		// A second run in the same record numbers its suites and tests afresh.
		map[string]any{"type": "start", "protocolVersion": "0.1.1"},
		map[string]any{"type": "suite", "suite": map[string]any{"id": 0, "platform": "chrome", "path": "test/b_test.dart"}},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 2, "name": "g passes", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 2, "result": "success", "skipped": false, "hidden": false},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 1, "name": "crashes", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 1, "result": "error", "skipped": false, "hidden": false},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 7, "name": "passes", "suiteID": 0}},
		map[string]any{"type": "testDone", "testID": 7, "result": "success", "skipped": false, "hidden": false},
	)
}

func laneRepDartLoadFailure(t testing.TB) string {
	t.Helper()
	return laneRepEvents(t,
		map[string]any{"type": "start", "protocolVersion": "0.1.1"},
		map[string]any{"type": "suite", "suite": map[string]any{"id": 0, "platform": "vm", "path": "test/a_test.dart"}},
		map[string]any{"type": "testStart", "test": map[string]any{"id": 1, "name": "loading test/a_test.dart", "suiteID": 0}},
		map[string]any{"type": "error", "testID": 1, "error": "Error: Undefined name 'x'.", "isFailure": false},
		map[string]any{"type": "testDone", "testID": 1, "result": "error", "skipped": false, "hidden": false},
		map[string]any{"type": "done", "success": false},
	)
}

func TestHeavyNodeReportAccountsForCasesAndRequiresTheRootSummary(t *testing.T) {
	registry := laneRepLoadRegistry(t)
	timingRe := regexp.MustCompile(`(\()\d+(?:\.\d+)?(ms\))|(duration_ms )\d+(?:\.\d+)?`)

	cases := []struct {
		name        string
		extraSource string
		brokenFile  string
		interrupted bool
	}{
		{name: "cases", extraSource: "", brokenFile: "", interrupted: false},
		{name: "syntax", extraSource: "const invalid =\n", brokenFile: "broken.test.mjs", interrupted: false},
		{name: "process-exit", extraSource: "process.exit(7);\n", brokenFile: "exit.test.mjs", interrupted: false},
		{name: "interrupted", extraSource: "", brokenFile: "", interrupted: true},
	}

	const aTestSource = `
import { describe, test } from 'node:test';
import assert from 'node:assert/strict';
test('a.test.mjs', () => assert.fail('real test named like the file'));
describe('empty suite', () => {});
describe('repeat', () => describe('repeat', () => {
    test('hash # slash \\ angle >', () => {});
    test('new\nline', () => {});
    test('new\\nline', () => {});
}));
test('skip', { skip: '' }, () => {});
test('todo', { todo: 'later' }, () => assert.fail('todo'));
test('throws', () => { throw new Error('boom'); });
test('only child fails', async (t) => await t.test('asserts', () => assert.fail('child')));
test('body fails too', async (t) => {
    await t.test('asserts', () => assert.fail('child'));
    throw new Error('parent');
});
test('dup', () => {});
`

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			infratest.WriteText(t, filepath.Join(tmpDir, "a.test.mjs"), aTestSource)
			infratest.WriteText(t, filepath.Join(tmpDir, "b.test.mjs"), "import { test } from 'node:test'; test('dup', () => {});\n")
			files := []string{"a.test.mjs", "b.test.mjs"}
			if tc.brokenFile != "" {
				infratest.WriteText(t, filepath.Join(tmpDir, tc.brokenFile), tc.extraSource)
				files = append(files, tc.brokenFile)
			}

			node := registry.Toolchains["node-tests"].Tests
			reporter := registry.Reports[node.Report]
			quotedFiles := make([]string, len(files))
			for i, f := range files {
				quotedFiles[i] = infratest.ShellQuote(f)
			}
			command := strings.ReplaceAll(node.Run, "{report}", reporter.Record)
			command = strings.ReplaceAll(command, "{selected}", strings.Join(quotedFiles, " "))

			runEnv := infratest.MergeEnv(infratest.BaseEnv(t), map[string]string{
				"KEROACK_REPORT": filepath.Join(tmpDir, "report.json"),
				"NODE_OPTIONS":   "--test-isolation=none",
			})
			recorded := infratest.TryCmd(t, infratest.CmdOptions{
				Dir:     tmpDir,
				FullEnv: runEnv,
			}, "bash", "-euo", "pipefail", "-c", command)
			if recorded.ExitCode != 1 {
				t.Fatalf("recorded exit = %d, want 1\nstderr:\n%s", recorded.ExitCode, recorded.Stderr)
			}

			raw := infratest.ReadText(t, filepath.Join(tmpDir, "report.json.raw"))
			type expectedCase struct {
				id      string
				outcome string
				kind    string
			}
			wantCases := []expectedCase{
				{"a.test.mjs", "failed", "assertion"},
				{`repeat > repeat > hash # slash \\ angle \>`, "passed", ""},
				{"repeat > repeat > new\nline", "passed", ""},
				{`repeat > repeat > new\\nline`, "passed", ""},
				{"skip", "skipped", ""},
				{"todo", "skipped", ""},
				{"throws", "failed", "error"},
				{"only child fails > asserts", "failed", "assertion"},
				{"body fails too > asserts", "failed", "assertion"},
				{"body fails too", "failed", "error"},
				{"dup", "passed", ""},
				{"dup", "passed", ""},
			}
			wantTests := make([]any, 0, len(wantCases))
			for _, c := range wantCases {
				entry := map[string]any{"id": c.id, "outcome": c.outcome}
				if c.kind != "" {
					entry["phase"] = "call"
					entry["kind"] = c.kind
				}
				wantTests = append(wantTests, entry)
			}
			buildStatus := "passed"
			if tc.brokenFile != "" {
				buildStatus = "failed"
			}
			expected := map[string]any{
				"tests":    wantTests,
				"flaky":    []any{},
				"complete": true,
				"build":    buildStatus,
			}
			if tc.brokenFile != "" {
				expected["build_cause"] = "other"
			}
			if tc.interrupted {
				// The file summaries and cases survive when the report ends before the root summary.
				trimmed := strings.TrimRight(raw, "\n")
				idx := strings.LastIndex(trimmed, "\n")
				if idx < 0 {
					t.Fatalf("expected multi-line raw report, got %q", raw)
				}
				raw = trimmed[:idx] + "\n"
				expected["complete"] = false
			}

			normalized := laneRepRunFilter(t, tmpDir+"/", reporter.Filter, raw)
			if normalized["complete"] != expected["complete"] {
				t.Fatalf("complete = %v, want %v", normalized["complete"], expected["complete"])
			}
			if !reflect.DeepEqual(normalized, expected) {
				gotJSON, _ := json.MarshalIndent(normalized, "", "  ")
				wantJSON, _ := json.MarshalIndent(expected, "", "  ")
				t.Fatalf("normalized report mismatch:\ngot:\n%s\nwant:\n%s", gotJSON, wantJSON)
			}

			stockEnv := maps.Clone(runEnv)
			delete(stockEnv, "NODE_OPTIONS")
			stockArgs := append([]string{"--test", "--test-reporter=spec"}, files...)
			stock := infratest.TryCmd(t, infratest.CmdOptions{
				Dir:     tmpDir,
				FullEnv: stockEnv,
			}, "node", stockArgs...)
			if stock.ExitCode != recorded.ExitCode {
				t.Fatalf("stock exit = %d, recorded exit = %d\nstock stderr:\n%s", stock.ExitCode, recorded.ExitCode, stock.Stderr)
			}
			gotStdout := timingRe.ReplaceAllString(recorded.Stdout, "${1}${2}${3}")
			wantStdout := timingRe.ReplaceAllString(stock.Stdout, "${1}${2}${3}")
			if gotStdout != wantStdout {
				t.Fatalf("stdout mismatch:\ngot:\n%s\nwant:\n%s", gotStdout, wantStdout)
			}
			if recorded.Stderr != stock.Stderr {
				t.Fatalf("stderr mismatch:\ngot:\n%s\nwant:\n%s", recorded.Stderr, stock.Stderr)
			}
		})
	}
}

func TestHeavyNodeInterruptionKeepsAFlushedRootSummaryIncomplete(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Node handles SIGTERM on POSIX")
	}
	registry := laneRepLoadRegistry(t)
	tmpDir := t.TempDir()

	infratest.WriteText(t, filepath.Join(tmpDir, "a.test.mjs"),
		"import test from 'node:test'; test('finished', () => {});\n")
	infratest.WriteText(t, filepath.Join(tmpDir, "b.test.mjs"), `
import test from 'node:test';
import { writeFileSync } from 'node:fs';
import { setTimeout } from 'node:timers/promises';
test('pending', async () => {
    writeFileSync('ready', '');
    await setTimeout(15000);
});
`)
	// Node forcibly exits after its signal handler. Let its report stream flush during teardown.
	infratest.WriteText(t, filepath.Join(tmpDir, "setup.mjs"),
		"export const globalTeardown = () => new Promise(resolve => setTimeout(resolve, 100));\n")

	rawPath := filepath.Join(tmpDir, "report.json.raw")
	reporter := registry.Reports[registry.Toolchains["node-tests"].Tests.Report]
	nodeCmd := "exec node --test --test-concurrency=1 --test-global-setup=setup.mjs " + reporter.Record + " a.test.mjs b.test.mjs"
	ready := filepath.Join(tmpDir, "ready")

	runEnv := infratest.MergeEnv(infratest.BaseEnv(t), map[string]string{
		"KEROACK_REPORT": filepath.Join(tmpDir, "report.json"),
	})
	cmd := exec.Command("bash", "-euo", "pipefail", "-c", nodeCmd)
	cmd.Dir = tmpDir
	cmd.Env = infratest.EnvToSlice(runEnv)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start node runner: %v", err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	defer func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("node exited before reaching pending case (err=%v)\nstdout:\n%s\nstderr:\n%s", waitErr, stdout.String(), stderr.String())
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(ready); err != nil {
		t.Fatalf("Node did not reach the pending case")
	}
	select {
	case <-done:
		t.Fatalf("node exited early before SIGTERM: %v", waitErr)
	default:
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for node after SIGTERM")
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("unexpected wait error: %v", waitErr)
		}
	}
	if exitCode != 1 {
		t.Fatalf("exit = %d, want 1\nstderr:\n%s", exitCode, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Interrupted while running:") {
		t.Fatalf("stdout = %q, want substring %q", stdout.String(), "Interrupted while running:")
	}

	rawLines := strings.Split(strings.TrimRight(infratest.ReadText(t, rawPath), "\n"), "\n")
	events := make([]map[string]any, 0, len(rawLines))
	for _, line := range rawLines {
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode raw event %q: %v", line, err)
		}
		events = append(events, ev)
	}
	if len(events) == 0 {
		t.Fatalf("no raw events written")
	}
	last := events[len(events)-1]
	if last["type"] != "test:summary" {
		t.Fatalf("last event type = %v, want test:summary (%v)", last["type"], events)
	}
	if _, hasFile := last["file"]; hasFile {
		t.Fatalf("root summary event should not have 'file': %v", last)
	}

	report := laneRepRunFilter(t, tmpDir+"/", reporter.Filter, "", rawPath)
	if report["complete"] != false {
		t.Fatalf("report.complete = %v, want false", report["complete"])
	}
	wantTests := []any{map[string]any{"id": "finished", "outcome": "passed"}}
	if !reflect.DeepEqual(report["tests"], wantTests) {
		t.Fatalf("report.tests = %#v, want %#v", report["tests"], wantTests)
	}
	foundInterrupted := false
	for _, ev := range events[:len(events)-1] {
		if ev["type"] == "test:interrupted" {
			foundInterrupted = true
			break
		}
	}
	if !foundInterrupted {
		t.Fatalf("expected test:interrupted in events before summary: %v", events)
	}
}

func TestHeavyEachToolchainsReportFilterReadsItsRunnersRecord(t *testing.T) {
	registry := laneRepLoadRegistry(t)
	dartRecord := laneRepDartRecord(t)

	type idOutcome struct {
		id      string
		outcome string
	}
	cases := []struct {
		name       string
		toolchains []string
		record     string
		tests      []idOutcome
		flaky      []string
	}{
		{
			name:       "go",
			toolchains: []string{"go"},
			record:     laneRepGoRecord,
			tests: []idOutcome{
				{"example.com/demo/sub::TestPass/inner", "passed"},
				{"example.com/demo/sub::TestPass", "passed"},
				{"example.com/demo/sub::TestFail", "failed"},
				{"example.com/demo/sub::TestSkip", "skipped"},
			},
			flaky: []string{},
		},
		{
			name:       "libtest",
			toolchains: []string{"rust"},
			record:     laneRepLibtestOutput,
			tests: []idOutcome{
				{"a_one/src/lib.rs::tests::ignored", "skipped"},
				{"a_one/src/lib.rs::tests::passes", "passed"},
				{"a_one/src/lib.rs::tests::fails", "failed"},
				{"b/src/lib.rs::tests::passes", "passed"},
				{"loading/tests/loading.rs::tests::passes", "passed"},
				{"a_one/doc-tests::crates/a-one/src/lib.rs - f (line 1)", "passed"},
			},
			flaky: []string{},
		},
		{
			name:       "ctest",
			toolchains: []string{"cmake"},
			record:     laneRepCTestOutput,
			tests: []idOutcome{
				{"passes", "passed"},
				{"fails", "failed"},
				{"skipped", "skipped"},
				{"disabled", "skipped"},
				{"missing", "failed"},
			},
			flaky: []string{},
		},
		{
			name:       "dart",
			toolchains: []string{"dart", "dart-tests", "flutter", "flutter-tests"},
			record:     dartRecord,
			tests: []idOutcome{
				{"test/a_test.dart::g passes", "passed"},
				{"test/a_test.dart::fails", "failed"},
				{"test/a_test.dart::retried", "passed"},
				{"test/a_test.dart::skipped", "skipped"},
				{`test/a_test.dart::passes\@chrome`, "passed"},
				{"test/b_test.dart::g passes@chrome", "passed"},
				{"test/b_test.dart::crashes@chrome", "failed"},
				{"test/b_test.dart::passes@chrome", "passed"},
			},
			// A test that failed an attempt, then passed, is flaky, as Python's plugin reports it.
			flaky: []string{"test/a_test.dart::retried"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, toolchain := range tc.toolchains {
				filter := registry.Reports[registry.Toolchains[toolchain].Tests.Report].Filter
				reported := laneRepRunFilter(t, laneRepCheckout, filter, tc.record)

				rawTests, ok := reported["tests"].([]any)
				if !ok {
					t.Fatalf("%s: tests is not array: %T", toolchain, reported["tests"])
				}
				gotTests := make([]idOutcome, 0, len(rawTests))
				for _, item := range rawTests {
					m := item.(map[string]any)
					gotTests = append(gotTests, idOutcome{
						id:      m["id"].(string),
						outcome: m["outcome"].(string),
					})
				}
				if !slices.Equal(gotTests, tc.tests) {
					t.Fatalf("%s: tests = %+v, want %+v", toolchain, gotTests, tc.tests)
				}

				rawFlaky, ok := reported["flaky"].([]any)
				if !ok {
					t.Fatalf("%s: flaky is not array: %T", toolchain, reported["flaky"])
				}
				gotFlaky := make([]string, 0, len(rawFlaky))
				for _, item := range rawFlaky {
					gotFlaky = append(gotFlaky, item.(string))
				}
				if !slices.Equal(gotFlaky, tc.flaky) {
					t.Fatalf("%s: flaky = %v, want %v", toolchain, gotFlaky, tc.flaky)
				}
			}
		})
	}
}

// Each runner's record says how far its run got, whether its tests built or loaded, and how each
// failed test failed: an assertion (Go's Error or Fatal, a Rust assert, Dart's expect) or an error.
func TestHeavyEachReportSaysHowFarItsRunGotAndHowItsTestsFailed(t *testing.T) {
	registry := laneRepLoadRegistry(t)

	cases := []struct {
		name      string
		toolchain string
		record    string
		complete  bool
		build     string
		failures  map[string]string
	}{
		{
			name:      "go",
			toolchain: "go",
			record: laneRepEvents(t,
				map[string]any{"Action": "start", "Package": "p"},
				map[string]any{"Action": "run", "Package": "p", "Test": "TestAsserts"},
				map[string]any{
					"Action":     "output",
					"Package":    "p",
					"Test":       "TestAsserts",
					"Output":     "    a_test.go:9: want 2\n",
					"OutputType": "error",
				},
				map[string]any{"Action": "fail", "Package": "p", "Test": "TestAsserts", "Elapsed": 0},
				map[string]any{"Action": "run", "Package": "p", "Test": "TestPanics"},
				map[string]any{
					"Action":  "output",
					"Package": "p",
					"Test":    "TestPanics",
					"Output":  "panic: boom\n",
				},
				map[string]any{"Action": "fail", "Package": "p", "Test": "TestPanics", "Elapsed": 0},
				map[string]any{"Action": "fail", "Package": "p", "Elapsed": 0.01},
			),
			complete: true,
			build:    "passed",
			failures: map[string]string{"p::TestAsserts": "assertion", "p::TestPanics": "error"},
		},
		{
			name:      "go-build",
			toolchain: "go",
			record: laneRepEvents(t,
				map[string]any{
					"ImportPath": "p [p.test]",
					"Action":     "build-output",
					"Output":     "a_test.go:3: undefined: x\n",
				},
				map[string]any{"ImportPath": "p [p.test]", "Action": "build-fail"},
				map[string]any{"Action": "start", "Package": "p"},
				map[string]any{"Action": "fail", "Package": "p", "Elapsed": 0, "FailedBuild": "p [p.test]"},
			),
			complete: true,
			build:    "failed",
			failures: map[string]string{},
		},
		{
			name:      "go-interrupted",
			toolchain: "go",
			record: laneRepEvents(t,
				map[string]any{"Action": "start", "Package": "p"},
				map[string]any{"Action": "run", "Package": "p", "Test": "TestHangs"},
			),
			complete: false,
			build:    "passed",
			failures: map[string]string{},
		},
		{
			name:      "libtest",
			toolchain: "rust",
			record: `     Running unittests src/lib.rs (/t/debug/build/a/1f96734e4293f773/out/a-1f96734e4293f773)

running 2 tests
test tests::asserts ... FAILED
test tests::panics ... FAILED

failures:

---- tests::asserts stdout ----

thread 'tests::asserts' panicked at src/lib.rs:9:9:
assertion ` + "`left == right`" + ` failed
  left: 1
 right: 2

---- tests::panics stdout ----

thread 'tests::panics' panicked at src/lib.rs:14:9:
boom

failures:
    tests::asserts
    tests::panics

test result: FAILED. 0 passed; 2 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s
`,
			complete: true,
			build:    "passed",
			failures: map[string]string{"a/src/lib.rs::tests::asserts": "assertion", "a/src/lib.rs::tests::panics": "error"},
		},
		{
			name:      "cargo-build",
			toolchain: "rust",
			record: "   Compiling a v0.1.0 (/work/a)\n" +
				"error[E0425]: cannot find value `x` in this scope\n" +
				"error: could not compile `a` (lib test) due to 1 previous error\n",
			complete: false,
			build:    "failed",
			failures: map[string]string{},
		},
		{
			name:      "dart",
			toolchain: "dart",
			record: laneRepEvents(t,
				map[string]any{"type": "start", "protocolVersion": "0.1.1"},
				map[string]any{"type": "suite", "suite": map[string]any{"id": 0, "platform": "vm", "path": "test/a_test.dart"}},
				map[string]any{"type": "testStart", "test": map[string]any{"id": 1, "name": "expects", "suiteID": 0}},
				map[string]any{"type": "error", "testID": 1, "error": "Expected: 2", "isFailure": true},
				map[string]any{"type": "testDone", "testID": 1, "result": "failure", "skipped": false, "hidden": false},
				map[string]any{"type": "testStart", "test": map[string]any{"id": 2, "name": "throws", "suiteID": 0}},
				map[string]any{"type": "error", "testID": 2, "error": "StateError", "isFailure": false},
				map[string]any{"type": "testDone", "testID": 2, "result": "error", "skipped": false, "hidden": false},
				map[string]any{"type": "done", "success": false},
			),
			complete: true,
			build:    "passed",
			failures: map[string]string{"test/a_test.dart::expects": "assertion", "test/a_test.dart::throws": "error"},
		},
		{
			name:      "dart-load",
			toolchain: "dart",
			record: laneRepEvents(t,
				map[string]any{"type": "start", "protocolVersion": "0.1.1"},
				map[string]any{"type": "suite", "suite": map[string]any{"id": 0, "platform": "vm", "path": "test/a_test.dart"}},
				map[string]any{"type": "testStart", "test": map[string]any{"id": 1, "name": "loading test/a_test.dart", "suiteID": 0}},
				map[string]any{"type": "error", "testID": 1, "error": "Error: undefined name", "isFailure": false},
				map[string]any{"type": "testDone", "testID": 1, "result": "error", "skipped": false, "hidden": false},
			),
			complete: false,
			build:    "failed",
			failures: map[string]string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filter := registry.Reports[registry.Toolchains[tc.toolchain].Tests.Report].Filter
			report := laneRepRunFilter(t, laneRepCheckout, filter, tc.record)
			if report["complete"] != tc.complete || report["build"] != tc.build {
				t.Fatalf("(complete, build) = (%v, %v), want (%v, %v)",
					report["complete"], report["build"], tc.complete, tc.build)
			}

			type phaseKind struct {
				phase any
				kind  any
			}
			gotFailures := map[string]phaseKind{}
			for _, item := range report["tests"].([]any) {
				m := item.(map[string]any)
				id := m["id"].(string)
				if m["outcome"] == "failed" {
					if _, want := tc.failures[id]; want {
						gotFailures[id] = phaseKind{phase: m["phase"], kind: m["kind"]}
					}
				}
			}
			wantFailures := make(map[string]phaseKind, len(tc.failures))
			for id, kind := range tc.failures {
				wantFailures[id] = phaseKind{phase: "call", kind: kind}
			}
			if !maps.Equal(gotFailures, wantFailures) {
				t.Fatalf("failures = %+v, want %+v", gotFailures, wantFailures)
			}
		})
	}
}

func TestHeavyAWindowsDartSuiteIsNamedByItsCheckoutRelativeSlashPath(t *testing.T) {
	// On Windows, Dart names a suite by its native path, absolute or relative, and Bash names
	// the checkout its own way: both name test/w_test.dart.
	registry := laneRepLoadRegistry(t)
	var events []map[string]any
	for suite, path := range []string{`D:\runner\app\test\w_test.dart`, `test\r_test.dart`} {
		events = append(events,
			map[string]any{"type": "suite", "suite": map[string]any{"id": suite, "platform": "vm", "path": path}},
			map[string]any{"type": "testStart", "test": map[string]any{"id": suite + 10, "name": "works", "suiteID": suite}},
			map[string]any{"type": "testDone", "testID": suite + 10, "result": "success", "hidden": false},
		)
	}
	record := laneRepEvents(t, events...)

	for _, toolchain := range []string{"dart", "flutter"} {
		t.Run(toolchain, func(t *testing.T) {
			filter := registry.Reports[registry.Toolchains[toolchain].Tests.Report].Filter
			report := laneRepRunFilter(t, "/d/runner/app/", filter, record)
			rawTests := report["tests"].([]any)
			got := make([]string, 0, len(rawTests))
			for _, item := range rawTests {
				got = append(got, item.(map[string]any)["id"].(string))
			}
			want := []string{"test/w_test.dart::works", "test/r_test.dart::works"}
			if !slices.Equal(got, want) {
				t.Fatalf("test ids = %v, want %v", got, want)
			}
		})
	}
}

// A failed build says why, from its compiler's own structured diagnostics: unresolved where every
// error left a name, type, import or method unresolved, a test of a change on the code before it;
// else, or where its record holds none, other.
func TestHeavyAFailedBuildSaysWhetherItFailedOnUnresolvedNames(t *testing.T) {
	registry := laneRepLoadRegistry(t)
	dartLoadFailure := laneRepDartLoadFailure(t)

	cases := []struct {
		name      string
		toolchain string
		record    string
		cause     string
	}{
		{
			name:      "rust",
			toolchain: "rust",
			record: laneRepEvents(t,
				laneRepCompilerMessage(laneRepStrPtr("E0432"), "unresolved import `r::missing`", "error"),
				laneRepCompilerMessage(laneRepStrPtr("E0425"), "cannot find function `undefined_fn` in this scope", "error"),
				laneRepCompilerMessage(laneRepStrPtr("E0433"), "cannot find module or crate `nocrate` in this scope", "error"),
				laneRepCompilerMessage(laneRepStrPtr("E0405"), "cannot find trait `NoTrait` in this scope", "error"),
				laneRepCompilerMessage(laneRepStrPtr("E0422"), "cannot find struct, variant or union type `Missing`", "error"),
				// Before Rust 1.99, a type it cannot find.
				laneRepCompilerMessage(laneRepStrPtr("E0412"), "cannot find type `Nope` in this scope", "error"),
				laneRepCompilerMessage(laneRepStrPtr("E0599"), "no method named `nomethod` found for type `u8`", "error"),
				laneRepCompilerMessage(nil, "Some errors have detailed explanations", "failure-note"),
			) + laneRepUncompiled,
			cause: "unresolved",
		},
		{
			name:      "rust-mismatched",
			toolchain: "rust",
			record: laneRepEvents(t,
				laneRepCompilerMessage(laneRepStrPtr("E0425"), "cannot find function `undefined_fn` in this scope", "error"),
				laneRepCompilerMessage(laneRepStrPtr("E0308"), "mismatched types", "error"),
			) + laneRepUncompiled,
			cause: "other",
		},
		{
			name:      "rust-syntax",
			toolchain: "rust",
			record: laneRepEvents(t,
				laneRepCompilerMessage(nil, "expected expression, found `;`", "error"),
			) + laneRepUncompiled,
			cause: "other",
		},
		{
			name:      "rust-text",
			toolchain: "rust",
			record:    laneRepUncompiled,
			cause:     "other",
		},
		{
			name:      "go",
			toolchain: "go",
			record: laneRepEvents(t,
				map[string]any{
					"ImportPath": "p [p.test]",
					"Action":     "build-output",
					"Output":     "./p_test.go:5:32: undefined: undefinedName\n",
				},
				map[string]any{"ImportPath": "p [p.test]", "Action": "build-fail"},
				map[string]any{"Action": "start", "Package": "p"},
				map[string]any{"Action": "fail", "Package": "p", "Elapsed": 0, "FailedBuild": "p [p.test]"},
			),
			cause: "other",
		},
		{
			name:      "go-unresolved",
			toolchain: "go",
			record:    laneRepGoFailed(t, "p") + laneRepGoCause(t, "p", "unresolved"),
			cause:     "unresolved",
		},
		{
			name:      "go-one-of-two",
			toolchain: "go",
			record: laneRepGoFailed(t, "p") +
				laneRepGoFailed(t, "q") +
				laneRepGoCause(t, "p", "unresolved") +
				laneRepGoCause(t, "q", "other"),
			cause: "other",
		},
		{
			name:      "go-unbuilt",
			toolchain: "go",
			record: laneRepGoFailed(t, "p") +
				laneRepEvents(t, map[string]any{"ImportPath": "q", "Action": "build-fail"}) +
				laneRepGoCause(t, "p", "unresolved"),
			cause: "other",
		},
		{
			name:      "go-failed",
			toolchain: "go",
			record: laneRepGoFailed(t, "p") +
				laneRepEvents(t, map[string]any{"Action": "fail", "Package": "q", "Elapsed": 0, "FailedBuild": "q"}) +
				laneRepGoCause(t, "p", "unresolved"),
			cause: "other",
		},
		{
			name:      "go-profile",
			toolchain: "go",
			// A main package's malformed default profile fails before any package compiles: its
			// failure names no package, so no unresolved cause can account for it.
			record: laneRepEvents(t,
				map[string]any{"ImportPath": "", "Action": "build-output", "Output": "# m/default.pgo\n"},
				map[string]any{"ImportPath": "", "Action": "build-fail"},
				map[string]any{"Action": "start", "Package": "m"},
				map[string]any{"Action": "fail", "Package": "m", "Elapsed": 0},
			) + laneRepGoCause(t, "m", "unresolved"),
			cause: "other",
		},
		{
			name:      "dart",
			toolchain: "dart",
			record: dartLoadFailure + laneRepEvents(t, laneRepAnalyzed(
				"uri_does_not_exist",
				"undefined_class",
				"undefined_function",
				"undefined_identifier",
				"undefined_method",
				"undefined_getter",
				"undefined_setter",
				"undefined_prefixed_name",
			)),
			cause: "unresolved",
		},
		{
			name:      "flutter-mismatched",
			toolchain: "flutter",
			record:    dartLoadFailure + laneRepEvents(t, laneRepAnalyzed("undefined_identifier", "invalid_assignment")),
			cause:     "other",
		},
		{
			name:      "dart-unanalyzed",
			toolchain: "dart",
			record:    dartLoadFailure,
			cause:     "other",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filter := registry.Reports[registry.Toolchains[tc.toolchain].Tests.Report].Filter
			report := laneRepRunFilter(t, laneRepCheckout, filter, tc.record)
			if report["build"] != "failed" || report["build_cause"] != tc.cause {
				t.Fatalf("(build, build_cause) = (%v, %v), want (failed, %q)",
					report["build"], report["build_cause"], tc.cause)
			}
		})
	}
}

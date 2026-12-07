package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

const (
	// A mode's run only guards against a hang: Chrome's runs took over two minutes on a busy host.
	appModeRunLimit = 600 * time.Second
	// What a stopped confine gets to end its run's processes before it is killed.
	appModeStopGrace = 30 * time.Second
)

var appModePhases = []string{"setUpAll", "setUp", "test", "tearDown", "tearDownAll"}

type appModeProbeSpec struct {
	name string
	tags []string
}

// Each probe's tags: a test runs in the lane of its last tag in the modes table's order.
var appModeProbes = []appModeProbeSpec{
	{"light", nil},
	{"contract", []string{"contract"}},
	{"heavy", []string{"heavy"}},
	{"host", []string{"host"}},
	{"heavy_host", []string{"heavy", "host"}},
	{"contract_host", []string{"contract", "host"}},
	{"e2e", []string{"e2e"}},
	{"billable", []string{"billable"}},
	{"both", []string{"heavy", "billable"}},
	{"quarantined", []string{"heavy", "quarantine"}},
	{"quarantined_billable", []string{"billable", "quarantine"}},
}

type appModeExpectation struct {
	withoutGrant []string
	withGrant    []string
}

// What each mode's lane runs, with and without the user's grant; all is every skipped test.
var appModeModes = map[string]appModeExpectation{
	"light":      {[]string{"light"}, []string{"light"}},
	"contract":   {[]string{"contract"}, []string{"contract"}},
	"heavy":      {[]string{"heavy"}, []string{"heavy"}},
	"host":       {[]string{"host", "heavy_host", "contract_host"}, []string{"host", "heavy_host", "contract_host"}},
	"e2e":        {[]string{"e2e"}, []string{"e2e"}},
	"billable":   {[]string{"billable", "both"}, []string{"billable", "both"}},
	"quarantine": {[]string{"quarantined"}, []string{"quarantined", "quarantined_billable"}},
	"all": {
		[]string{"light", "contract", "heavy", "host", "heavy_host", "contract_host", "e2e", "billable", "both", "quarantined", "quarantined_billable"},
		[]string{"light", "contract", "heavy", "host", "heavy_host", "contract_host", "e2e", "billable", "both", "quarantined", "quarantined_billable"},
	},
}

type appModeQuarantineMeta struct {
	owner string
	until string
}

var appModeQuarantinedCases = map[string]appModeQuarantineMeta{
	"flutter-chrome-heavy":                     {owner: "t6adcb6452ce62c", until: "2026-11-07"},
	"flutter-chrome-quarantine-opt-in":         {owner: "t6adcb6452ce62c", until: "2026-11-07"},
	"flutter-chrome-billable-malformed-opt-in": {owner: "t6add6235fd0958", until: "2026-11-08"},
	"flutter-chrome-e2e":                       {owner: "t6ade18c38e1caa", until: "2026-11-08"},
}

type appModeRegistry struct {
	Toolchains map[string]struct {
		ModeCheck string `toml:"mode-check"`
		ModeJoin  string `toml:"mode-join"`
		Modes     map[string]struct {
			Select string   `toml:"select"`
			Tests  []string `toml:"tests"`
		} `toml:"modes"`
		Targets map[string]struct {
			Checks struct {
				Modes map[string][]string `toml:"modes"`
			} `toml:"checks"`
		} `toml:"targets"`
	} `toml:"toolchains"`
}

func appModeLoadRegistry(t testing.TB) appModeRegistry {
	t.Helper()
	return infratest.ReadTOML[appModeRegistry](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
}

// appModeShellSplit splits a POSIX shell command line using shlex.split semantics.
func appModeShellSplit(input string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false
	for i := 0; i < len(input); i++ {
		c := input[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(input) {
				next := input[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					cur.WriteByte(next)
					i++
				} else {
					cur.WriteByte(c)
				}
			} else {
				cur.WriteByte(c)
			}
		default:
			switch c {
			case ' ', '\t', '\n', '\r':
				if inToken {
					words = append(words, cur.String())
					cur.Reset()
					inToken = false
				}
			case '\'':
				inSingle = true
				inToken = true
			case '"':
				inDouble = true
				inToken = true
			case '\\':
				inToken = true
				if i+1 < len(input) {
					i++
					cur.WriteByte(input[i])
				}
			default:
				inToken = true
				cur.WriteByte(c)
			}
		}
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in %q", input)
	}
	if inToken {
		words = append(words, cur.String())
	}
	return words, nil
}

func appModeBrowserConcurrency(t testing.TB) string {
	t.Helper()
	reg := appModeLoadRegistry(t)
	lightCmds := reg.Toolchains["flutter"].Targets["web"].Checks.Modes["light"]
	if len(lightCmds) != 1 {
		t.Fatalf("expected 1 flutter web light command, got %d", len(lightCmds))
	}
	words, err := appModeShellSplit(lightCmds[0])
	if err != nil {
		t.Fatalf("split flutter web light command: %v", err)
	}
	var found []string
	for _, word := range words {
		if strings.HasPrefix(word, "--concurrency=") {
			found = append(found, word)
		}
	}
	if len(found) != 1 {
		t.Fatalf("expected 1 --concurrency= flag in %v, got %v", words, found)
	}
	return found[0]
}

// appModeRunInLane runs a mode's command under confine, terminating confine on limit so any
// child processes (such as headless browsers) are cleaned up rather than orphaned.
func appModeRunInLane(
	t testing.TB,
	arguments []string,
	root string,
	env map[string]string,
	limit time.Duration,
) (infratest.CmdResult, bool, string) {
	t.Helper()
	if limit <= 0 {
		limit = appModeRunLimit
	}
	confinedArgs := append([]string{"confine", "--"}, arguments...)
	bin := infratest.HostEngine(t)
	cmd := exec.Command(bin, confinedArgs...)
	cmd.Dir = root
	cmd.Env = infratest.EnvToSlice(env)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start confine: %v", err)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	pipesDone := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(&stdoutBuf, stdoutPipe)
		}()
		go func() {
			defer wg.Done()
			_, _ = io.Copy(&stderrBuf, stderrPipe)
		}()
		wg.Wait()
		close(pipesDone)
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	formatArgs := func() string {
		quoted := make([]string, len(arguments))
		for i, a := range arguments {
			quoted[i] = infratest.ShellQuote(a)
		}
		return strings.Join(quoted, " ")
	}

	select {
	case waitErr := <-waitDone:
		<-pipesDone
		res := infratest.CmdResult{
			Args:   append([]string{bin}, confinedArgs...),
			Stdout: stdoutBuf.String(),
			Stderr: stderrBuf.String(),
			Err:    waitErr,
		}
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				res.ExitCode = exitErr.ExitCode()
			} else {
				res.ExitCode = -1
			}
		}
		return res, false, ""

	case <-time.After(limit):
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-waitDone:
			select {
			case <-pipesDone:
			case <-time.After(2 * time.Second):
			}
			msg := fmt.Sprintf("%s ran past %v:\n%s%s", formatArgs(), limit, stdoutBuf.String(), stderrBuf.String())
			return infratest.CmdResult{}, true, msg
		case <-time.After(appModeStopGrace):
			// What a killed confine leaves holds the pipes open: read no more.
			_ = cmd.Process.Kill()
			<-waitDone
			msg := fmt.Sprintf("%s ran past %v:\nconfine did not stop within %v", formatArgs(), limit, appModeStopGrace)
			return infratest.CmdResult{}, true, msg
		}
	}
}

func appModeRunning(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	text := string(data)
	idx := strings.LastIndex(text, ")")
	if idx < 0 || idx+1 >= len(text) {
		return false
	}
	fields := strings.Fields(text[idx+1:])
	if len(fields) == 0 {
		return false
	}
	return fields[0] != "Z"
}

func TestHeavyAppModeLaneRunStoppedAtLimitLeavesNothingRunning(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/proc process inspection is Linux-only")
	}
	tmpDir := t.TempDir()
	started := filepath.Join(tmpDir, "started")
	command := fmt.Sprintf("sleep 600 >/dev/null 2>&1 & echo $! > %s; wait", infratest.ShellQuote(started))
	_, timedOut, msg := appModeRunInLane(
		t,
		[]string{"sh", "-c", command},
		tmpDir,
		infratest.SliceToEnv(os.Environ()),
		2*time.Second,
	)
	if !timedOut || !strings.Contains(msg, "ran past") {
		t.Fatalf("expected timeout matching 'ran past', got timedOut=%v msg=%q", timedOut, msg)
	}
	pidText := strings.TrimSpace(infratest.ReadText(t, started))
	leftover, err := strconv.Atoi(pidText)
	if err != nil {
		t.Fatalf("parse child pid %q: %v", pidText, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for appModeRunning(leftover) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	alive := appModeRunning(leftover)
	if alive {
		if proc, err := os.FindProcess(leftover); err == nil {
			_ = proc.Kill()
		}
		t.Fatalf("the run's child (pid %d) outlived its stopped run", leftover)
	}
}

type appModeSelectionHooks struct {
	runInLane       func(t testing.TB, args []string, root string, env map[string]string, limit time.Duration) (infratest.CmdResult, bool, string)
	laneConfinement func(t testing.TB, toolchain, mode, root string, env map[string]string, writable ...string) []string
	lookPath        func(file string) (string, error)
	excludeHeavy    bool
}

func appModeSelector(t testing.TB, rt, mode string, granted, base bool) []string {
	t.Helper()
	if mode == "light" {
		return nil
	}
	if mode == "all" {
		return []string{"--run-skipped"}
	}
	tool := "flutter"
	if rt == "dart" {
		tool = "dart"
	}
	reg := appModeLoadRegistry(t)
	row := reg.Toolchains[tool].Modes[mode]
	if len(row.Tests) != 1 {
		t.Fatalf("expected 1 test command for %s/%s, got %d", tool, mode, len(row.Tests))
	}
	command := strings.ReplaceAll(row.Tests[0], "{select}", row.Select)
	if base {
		snapshot := infratest.ReadJSON[map[string]map[string][]string](
			t,
			infratest.RepoPath(t, "provision", "internal", "project", "testdata", "mode-selectors", "base.json"),
		)
		cmds := snapshot[tool][mode]
		if len(cmds) != 1 {
			t.Fatalf("expected 1 base selector command for %s/%s, got %d", tool, mode, len(cmds))
		}
		command = cmds[0]
	}
	grantVal := ""
	if granted {
		grantVal = "1"
	}
	bash := infratest.RequireBash(t)
	expanded := strings.ReplaceAll(strings.TrimSuffix(command, " || [ $? -eq 79 ]"), " {report}", "")
	script := fmt.Sprintf(`function %s() { printf "%%s\0" "$@"; }; %s`, tool, expanded)
	printed := infratest.RunCmd(t, infratest.CmdOptions{
		FullEnv: map[string]string{
			"PATH":                   os.Getenv("PATH"),
			"KEROACK_BILLABLE_TESTS": grantVal,
		},
	}, bash, "-euo", "pipefail", "-c", script)

	rawWords := strings.Split(printed.Stdout, "\x00")
	if len(rawWords) > 0 {
		rawWords = rawWords[:len(rawWords)-1]
	}
	var selection []string
	for i := 0; i < len(rawWords); i++ {
		w := rawWords[i]
		if w == "--run-skipped" {
			selection = append(selection, w)
		} else if (w == "--tags" || w == "--exclude-tags") && i+1 < len(rawWords) {
			selection = append(selection, w, rawWords[i+1])
		}
	}
	return selection
}

func appModeProbeIsBilled(name string) bool {
	for _, p := range appModeProbes {
		if p.name == name {
			return slices.Contains(p.tags, "billable")
		}
	}
	return false
}

func appModeProbeIsHeavy(name string) bool {
	for _, p := range appModeProbes {
		if p.name == name {
			return slices.Contains(p.tags, "heavy")
		}
	}
	return false
}

func appModeProbeNamesRegex() string {
	names := make([]string, len(appModeProbes))
	for i, p := range appModeProbes {
		names[i] = p.name
	}
	return "(" + strings.Join(names, "|") + "):(setUpAll|setUp|test|tearDownAll|tearDown)"
}

func appModePairSet(names []string) map[string]struct{} {
	out := make(map[string]struct{}, len(names)*len(appModePhases))
	for _, name := range names {
		for _, phase := range appModePhases {
			out[name+":"+phase] = struct{}{}
		}
	}
	return out
}

func appModeExtractPairs(prefix, output string) map[string]struct{} {
	re := regexp.MustCompile(prefix + appModeProbeNamesRegex())
	matches := re.FindAllStringSubmatch(output, -1)
	out := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		out[m[1]+":"+m[2]] = struct{}{}
	}
	return out
}

func appModeAssertNativeModeSelection(
	t testing.TB,
	root, rt, mode string,
	billableOptIn *string,
	hooks appModeSelectionHooks,
) {
	t.Helper()
	runFn := hooks.runInLane
	if runFn == nil {
		runFn = appModeRunInLane
	}
	confineFn := hooks.laneConfinement
	if confineFn == nil {
		confineFn = infratest.LaneConfinement
	}
	lookPathFn := hooks.lookPath
	if lookPathFn == nil {
		lookPathFn = exec.LookPath
	}

	env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	env["DART_TEST_CONFIG"] = filepath.Join(root, "empty-global.yaml")
	env["CI"] = "true"
	delete(env, "KEROACK_BILLABLE_TESTS")

	tool := "flutter"
	if rt == "dart" {
		tool = "dart"
	}
	prefix := []string{tool, "test", "--reporter", "expanded"}
	if rt == "dart" {
		if billableOptIn != nil {
			env["KEROACK_BILLABLE_TESTS"] = *billableOptIn
		}
	} else {
		// Flutter's tests read the opt-in as a define, on the VM and in Chrome alike; the
		// process environment never reaches them.
		prefix = append(prefix, "--no-pub")
		env["KEROACK_BILLABLE_TESTS"] = "1"
		if billableOptIn != nil {
			prefix = append(prefix, "--dart-define=KEROACK_BILLABLE_TESTS="+*billableOptIn)
		}
	}
	if rt == "flutter-chrome" {
		prefix = append(prefix, "--platform", "chrome", appModeBrowserConcurrency(t))
		chrome, err := lookPathFn("chrome")
		if err != nil || chrome == "" {
			t.Fatalf("chrome executable required for flutter-chrome: %v", err)
		}
		env["CHROME_EXECUTABLE"] = chrome
	}

	enabled := billableOptIn != nil && *billableOptIn == "1"
	bases := []bool{true, false}
	if mode == "light" || mode == "all" {
		bases = []bool{false}
	}

	for _, base := range bases {
		args := append(slices.Clone(prefix), appModeSelector(t, rt, mode, enabled, base)...)
		exp := appModeModes[mode]
		rawSelected := exp.withoutGrant
		if enabled {
			rawSelected = exp.withGrant
		}
		var selected []string
		for _, name := range rawSelected {
			if hooks.excludeHeavy && appModeProbeIsHeavy(name) {
				continue
			}
			selected = append(selected, name)
		}
		// A mode's tests run confined as its row says; every skipped test belongs to no mode.
		if mode != "all" {
			confinement := confineFn(t, tool, mode, root, env)
			args = append(confinement, args...)
		}
		result, timedOut, timeoutMsg := runFn(t, args, root, env, appModeRunLimit)
		if timedOut {
			t.Fatal(timeoutMsg)
		}
		output := result.Stdout + result.Stderr
		wantCode := 79
		if len(selected) > 0 {
			wantCode = 0
		}
		if result.ExitCode != wantCode {
			t.Fatalf("exit code = %d, want %d for %v\n%s", result.ExitCode, wantCode, args, output)
		}

		attempts := appModeExtractPairs("MODE_ATTEMPT:", output)
		wantAttempts := appModePairSet(selected)
		if !maps.Equal(attempts, wantAttempts) {
			t.Fatalf("attempts = %v, want %v\n%s", attempts, wantAttempts, output)
		}

		var blocked []string
		var permitted []string
		for _, name := range selected {
			if !enabled && appModeProbeIsBilled(name) {
				blocked = append(blocked, name)
			} else {
				permitted = append(permitted, name)
			}
		}
		rejections := appModeExtractPairs("MODE_BLOCKED:", output)
		wantBlocked := appModePairSet(blocked)
		if !maps.Equal(rejections, wantBlocked) {
			t.Fatalf("blocked = %v, want %v\n%s", rejections, wantBlocked, output)
		}
		events := appModeExtractPairs("MODE_PROBE:", output)
		wantPermitted := appModePairSet(permitted)
		if !maps.Equal(events, wantPermitted) {
			t.Fatalf("probes = %v, want %v\n%s", events, wantPermitted, output)
		}
	}
}

func TestAppModeChromeCaseRunsAtLaneBrowserConcurrency(t *testing.T) {
	t.Parallel()
	var commands [][]string
	var syntheticOutput strings.Builder
	for _, p := range appModePhases {
		fmt.Fprintf(&syntheticOutput, "MODE_ATTEMPT:light:%s\nMODE_PROBE:light:%s\n", p, p)
	}
	hooks := appModeSelectionHooks{
		runInLane: func(_ testing.TB, args []string, _ string, _ map[string]string, _ time.Duration) (infratest.CmdResult, bool, string) {
			commands = append(commands, slices.Clone(args))
			return infratest.CmdResult{Args: args, ExitCode: 0, Stdout: syntheticOutput.String()}, false, ""
		},
		laneConfinement: func(_ testing.TB, _, _, _ string, _ map[string]string, _ ...string) []string {
			return nil
		},
		lookPath: func(_ string) (string, error) {
			return "/synthetic/chrome", nil
		},
	}
	appModeAssertNativeModeSelection(t, "synthetic mode package", "flutter-chrome", "light", nil, hooks)
	concurrency := appModeBrowserConcurrency(t)
	if len(commands) == 0 || !slices.Contains(commands[0], concurrency) {
		t.Fatalf("expected %q in chrome invocation %v", concurrency, commands)
	}
}

var (
	appModePkgMu    sync.Mutex
	appModePkgCache = map[string]string{}
)

func appModeGetPackage(t testing.TB, rt string) string {
	t.Helper()
	if rt == "flutter-chrome" && runtime.GOOS != "linux" {
		t.Skip("Flutter Chrome qualification is supported only on Linux")
	}
	tool := "flutter"
	if rt == "dart" {
		tool = "dart"
	}
	command, err := exec.LookPath(tool)
	if err != nil || command == "" {
		t.Skipf("%s requires its native SDK", rt)
	}
	var chrome string
	if rt == "flutter-chrome" {
		chrome, err = exec.LookPath("chrome")
		if err != nil || chrome == "" {
			t.Skip("Flutter Chrome tests require Chrome")
		}
	}

	appModePkgMu.Lock()
	defer appModePkgMu.Unlock()
	if cached, ok := appModePkgCache[rt]; ok {
		return cached
	}

	root, err := os.MkdirTemp("", rt+" mode package ")
	if err != nil {
		t.Fatalf("mktemp mode package for %s: %v", rt, err)
	}
	dartTpl := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "dart")
	infratest.WriteText(t, filepath.Join(root, "dart_test.yaml"), infratest.ReadText(t, filepath.Join(dartTpl, "dart_test.yaml")))
	infratest.WriteText(t, filepath.Join(root, "empty-global.yaml"), "{}\n")

	dependency := "test: 1.32.0"
	if rt != "dart" {
		lock := infratest.ReadYAML[struct {
			Packages map[string]struct {
				Version string `yaml:"version"`
			} `yaml:"packages"`
		}](t, infratest.RepoPath(t, "scaffold", "templates", "starter", "flutter-app", "pubspec.lock"))
		dependency = "flutter_test:\n    sdk: flutter\n  test_api: " + lock.Packages["test_api"].Version
	}
	infratest.WriteText(t, filepath.Join(root, "pubspec.yaml"),
		"name: mode_probe\nenvironment:\n  sdk: '>=3.13.0 <4.0.0'\ndev_dependencies:\n  "+dependency+"\n")

	supportBillable := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", tool, "test", "support", "billable.dart"))
	infratest.WriteText(t, filepath.Join(root, "test", "support", "billable.dart"), supportBillable)

	pkgImport := "flutter_test/flutter_test.dart"
	annotationImport := "import 'package:test_api/scaffolding.dart' show Tags;\n"
	if rt == "dart" {
		pkgImport = "test/test.dart"
		annotationImport = ""
	}
	for _, probe := range appModeProbes {
		quotedTags := make([]string, len(probe.tags))
		for i, tag := range probe.tags {
			quotedTags[i] = "'" + tag + "'"
		}
		var src strings.Builder
		fmt.Fprintf(&src, "@Tags([%s])\nlibrary;\n\nimport 'package:%s';\n%s",
			strings.Join(quotedTags, ", "), pkgImport, annotationImport)
		isBilled := slices.Contains(probe.tags, "billable")
		if isBilled {
			src.WriteString("import 'support/billable.dart';\n")
		}
		src.WriteString("\nvoid main() {\n")
		for _, phase := range appModePhases {
			var op strings.Builder
			fmt.Fprintf(&op, "    print('MODE_ATTEMPT:%s:%s');\n", probe.name, phase)
			if isBilled {
				op.WriteString("    try {\n" +
					"      requireBillableTestsEnabled();\n" +
					"    } catch (error) {\n" +
					"      expect(error, isA<StateError>());\n" +
					"      expect(error.toString(), contains('Billable tests require '));\n" +
					fmt.Sprintf("      print('MODE_BLOCKED:%s:%s');\n", probe.name, phase) +
					"      return;\n" +
					"    }\n")
			}
			fmt.Fprintf(&op, "    print('MODE_PROBE:%s:%s');\n", probe.name, phase)
			if phase == "test" {
				src.WriteString("  test('guard the operation', () {\n" + op.String() + "  });\n")
			} else {
				fmt.Fprintf(&src, "  group('%s', () {\n    %s(() {\n%s    });\n    test('exercise the lifecycle callback', () {});\n  });\n",
					phase, phase, op.String())
			}
		}
		src.WriteString("}\n")
		infratest.WriteText(t, filepath.Join(root, "test", probe.name+"_test.dart"), src.String())
	}

	env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	env["DART_TEST_CONFIG"] = filepath.Join(root, "empty-global.yaml")
	env["CI"] = "true"
	if chrome != "" {
		env["CHROME_EXECUTABLE"] = chrome
	}
	res := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     root,
		FullEnv: env,
		Timeout: 120 * time.Second,
	}, command, "pub", "get", "--offline")
	if res.ExitCode != 0 {
		t.Fatalf("%s pub get --offline failed (exit %d):\n%s%s", command, res.ExitCode, res.Stdout, res.Stderr)
	}
	appModePkgCache[rt] = root
	return root
}

type appModeSelectionCase struct {
	id            string
	rt            string
	mode          string
	billableOptIn *string
}

func appModeStrPtr(s string) *string { return &s }

func appModeAllSelectionCases() []appModeSelectionCase {
	runtimes := []string{"dart", "flutter-vm", "flutter-chrome"}
	params := []struct {
		id            string
		mode          string
		billableOptIn *string
	}{
		{"light", "light", nil},
		{"contract", "contract", nil},
		{"heavy", "heavy", nil},
		{"host", "host", nil},
		{"e2e", "e2e", nil},
		{"billable-opt-in", "billable", appModeStrPtr("1")},
		{"billable-without-opt-in", "billable", nil},
		{"billable-malformed-opt-in", "billable", appModeStrPtr("true")},
		{"quarantine-without-opt-in", "quarantine", nil},
		{"quarantine-opt-in", "quarantine", appModeStrPtr("1")},
		{"run-skipped-without-opt-in", "all", nil},
		{"run-skipped-with-opt-in", "all", appModeStrPtr("1")},
	}
	cases := make([]appModeSelectionCase, 0, len(runtimes)*len(params))
	for _, rt := range runtimes {
		for _, p := range params {
			cases = append(cases, appModeSelectionCase{
				id:            rt + "-" + p.id,
				rt:            rt,
				mode:          p.mode,
				billableOptIn: p.billableOptIn,
			})
		}
	}
	return cases
}

func appModeHeavySelectionCases() []appModeSelectionCase {
	var out []appModeSelectionCase
	for _, tc := range appModeAllSelectionCases() {
		if _, quarantined := appModeQuarantinedCases[tc.id]; !quarantined {
			out = append(out, tc)
		}
	}
	return out
}

func appModeQuarantineSelectionCases() []appModeSelectionCase {
	var out []appModeSelectionCase
	for _, tc := range appModeAllSelectionCases() {
		if _, quarantined := appModeQuarantinedCases[tc.id]; quarantined {
			out = append(out, tc)
		}
	}
	return out
}

func TestHeavyAppModeNativeModesExcludeUnselectedAndBillableWithoutOptIn(t *testing.T) {
	for _, tc := range appModeHeavySelectionCases() {
		t.Run(tc.id, func(t *testing.T) {
			root := appModeGetPackage(t, tc.rt)
			appModeAssertNativeModeSelection(t, root, tc.rt, tc.mode, tc.billableOptIn, appModeSelectionHooks{})
		})
	}
}

func TestQuarantineAppModeNativeModesExcludeUnselectedAndBillableWithoutOptIn(t *testing.T) {
	for _, tc := range appModeQuarantineSelectionCases() {
		t.Run(tc.id, func(t *testing.T) {
			root := appModeGetPackage(t, tc.rt)
			appModeAssertNativeModeSelection(t, root, tc.rt, tc.mode, tc.billableOptIn, appModeSelectionHooks{})
		})
	}
}

func TestHeavyAppModeNativeSelectorsKeepConfigurationExclusions(t *testing.T) {
	for _, rt := range []string{"dart", "flutter-vm", "flutter-chrome"} {
		t.Run(rt, func(t *testing.T) {
			root := appModeGetPackage(t, rt)
			cfgPath := filepath.Join(root, "dart_test.yaml")
			original := infratest.ReadText(t, cfgPath)
			infratest.WriteText(t, cfgPath, "exclude_tags: \"heavy\"\n"+original)
			defer infratest.WriteText(t, cfgPath, original)

			for _, check := range []struct {
				mode  string
				grant *string
			}{
				{"heavy", nil},
				{"quarantine", nil},
				{"quarantine", appModeStrPtr("1")},
			} {
				appModeAssertNativeModeSelection(t, root, rt, check.mode, check.grant, appModeSelectionHooks{excludeHeavy: true})
			}
		})
	}
}

func TestHeavyAppModeNativeModeProofMatchesJoinedSelection(t *testing.T) {
	reg := appModeLoadRegistry(t)
	bash := infratest.RequireBash(t)
	probeRe := regexp.MustCompile(`PROOF_PROBE:([a-z0-9_]+)`)

	for _, rt := range []string{"dart", "flutter-vm"} {
		t.Run(rt, func(t *testing.T) {
			root := appModeGetPackage(t, rt)
			tool := "flutter"
			if rt == "dart" {
				tool = "dart"
			}
			row := reg.Toolchains[tool]
			if row.ModeCheck == "" {
				t.Fatalf("%s has no native mode-check", tool)
			}
			if row.ModeJoin != " || " {
				t.Fatalf("%s mode-join = %q, want %q", tool, row.ModeJoin, " || ")
			}

			cfgPath := filepath.Join(root, "dart_test.yaml")
			original := infratest.ReadText(t, cfgPath)
			globalCfgPath := filepath.Join(root, "empty-global.yaml")
			originalGlobal := infratest.ReadText(t, globalCfgPath)

			cfgMap := infratest.ReadYAML[map[string]any](t, cfgPath)
			tagsMap, _ := cfgMap["tags"].(map[string]any)
			if tagsMap == nil {
				tagsMap = map[string]any{}
				cfgMap["tags"] = tagsMap
			}
			tagsMap["auto"] = map[string]any{
				"add_tags": []string{"heavy"},
				"skip":     "configuration skip",
			}
			marshaledCfg, err := yaml.Marshal(cfgMap)
			if err != nil {
				t.Fatalf("marshal dart_test.yaml: %v", err)
			}
			infratest.WriteText(t, cfgPath, string(marshaledCfg))

			sourcePath := filepath.Join(root, "test", "proof_matrix_test.dart")
			pkgImport := "flutter_test/flutter_test.dart"
			if tool == "dart" {
				pkgImport = "test/test.dart"
			}
			modes := make([]string, 0, len(row.Modes))
			for m := range row.Modes {
				modes = append(modes, m)
			}
			slices.Sort(modes)
			var src strings.Builder
			fmt.Fprintf(&src, "import 'package:%s';\nvoid main() {\n", pkgImport)
			for _, a := range modes {
				for _, b := range modes {
					fmt.Fprintf(&src, "test('%s_%s', () { print('PROOF_PROBE:%s_%s'); }, tags: ['%s', '%s']);\n", a, b, a, b, a, b)
				}
			}
			src.WriteString("test('own_skip', () { print('PROOF_PROBE:own_skip'); }, tags: 'heavy', skip: 'own skip');\n")
			src.WriteString("test('auto', () { print('PROOF_PROBE:auto'); }, tags: 'auto');\n}\n")
			infratest.WriteText(t, sourcePath, src.String())

			integrationPath := filepath.Join(root, "integration_test", "proof_test.dart")
			if tool == "flutter" {
				infratest.WriteText(t, integrationPath,
					fmt.Sprintf("import 'package:%s';\nvoid main() { test('integration', () { print('PROOF_INTEGRATION'); }, tags: 'heavy'); }\n", pkgImport))
			}

			env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
			env["DART_TEST_CONFIG"] = globalCfgPath
			env["CI"] = "true"
			for _, drop := range []string{
				"KEROACK_BILLABLE_TESTS",
				"KEROACK_BILLABLE_BUDGET_USD",
				"KEROACK_BILLABLE_LEDGER",
				"KEROACK_REPORT",
				"KEROACK_IMPACT_RECORD",
				"KEROACK_IMPACT_COLLECTION_RECORD",
			} {
				delete(env, drop)
			}

			selection := "(" + row.Modes["heavy"].Select + ")" + row.ModeJoin + "(" + row.Modes["e2e"].Select + ")"
			execute := func(sel string) infratest.CmdResult {
				args := append(
					infratest.LaneConfinement(t, tool, "light", root, env),
					bash, "-euo", "pipefail", "-c", strings.ReplaceAll(row.ModeCheck, "{select}", sel),
				)
				res, timedOut, msg := appModeRunInLane(t, args, root, env, appModeRunLimit)
				if timedOut {
					t.Fatal(msg)
				}
				return res
			}
			extractProbes := func(stderr string) map[string]struct{} {
				out := map[string]struct{}{}
				for _, m := range probeRe.FindAllStringSubmatch(stderr, -1) {
					out[m[1]] = struct{}{}
				}
				return out
			}

			type renamePair struct{ orig, saved string }
			var renamed []renamePair
			brokenPath := filepath.Join(root, "test", "broken_test.dart")
			defer func() {
				_ = os.Remove(brokenPath)
				_ = os.Remove(sourcePath)
				_ = os.Remove(integrationPath)
				for _, pair := range renamed {
					if _, err := os.Stat(pair.saved); err == nil {
						_ = os.Rename(pair.saved, pair.orig)
					}
				}
				_ = os.Remove(sourcePath)
				infratest.WriteText(t, cfgPath, original)
				infratest.WriteText(t, globalCfgPath, originalGlobal)
			}()

			combined := execute(selection)
			if combined.ExitCode != 0 {
				t.Fatalf("combined proof failed (exit %d): %s", combined.ExitCode, combined.Stderr)
			}
			if combined.Stdout != selection+"\n" {
				t.Fatalf("combined stdout = %q, want %q (stderr=%s)", combined.Stdout, selection+"\n", combined.Stderr)
			}
			union := extractProbes(combined.Stderr)
			singles := map[string]struct{}{}
			for _, m := range []string{"heavy", "e2e"} {
				r := execute(row.Modes[m].Select)
				if r.ExitCode != 0 {
					t.Fatalf("single proof %s failed (exit %d): %s", m, r.ExitCode, r.Stderr)
				}
				maps.Copy(singles, extractProbes(r.Stderr))
			}
			if !maps.Equal(union, singles) {
				t.Fatalf("union probes %v != singles %v\n%s", union, singles, combined.Stderr)
			}
			for _, required := range []string{"own_skip", "auto"} {
				if _, ok := union[required]; !ok {
					t.Fatalf("union missing %q: %v\n%s", required, union, combined.Stderr)
				}
			}

			infratest.WriteText(t, cfgPath, "exclude_tags: \"heavy\"\n"+string(marshaledCfg))
			excluded := execute(selection)
			if excluded.ExitCode != 0 {
				t.Fatalf("excluded proof failed (exit %d): %s", excluded.ExitCode, excluded.Stderr)
			}
			observed := extractProbes(excluded.Stderr)
			if _, ok := observed["e2e_e2e"]; !ok {
				t.Fatalf("expected e2e_e2e in observed %v\n%s", observed, excluded.Stderr)
			}
			if _, ok := observed["auto"]; ok {
				t.Fatalf("auto must be excluded: %v\n%s", observed, excluded.Stderr)
			}
			for name := range observed {
				if strings.Contains(name, "heavy") {
					t.Fatalf("unexpected heavy probe %q in %v\n%s", name, observed, excluded.Stderr)
				}
			}

			infratest.WriteText(t, cfgPath, string(marshaledCfg))
			matches, err := filepath.Glob(filepath.Join(root, "test", "*_test.dart"))
			if err != nil {
				t.Fatalf("glob test files: %v", err)
			}
			for _, p := range matches {
				if filepath.Base(p) == "light_test.dart" {
					continue
				}
				saved := strings.TrimSuffix(p, ".dart") + ".saved"
				if err := os.Rename(p, saved); err != nil {
					t.Fatalf("rename %s -> %s: %v", p, saved, err)
				}
				renamed = append(renamed, renamePair{orig: p, saved: saved})
			}
			none := execute(selection)
			if none.ExitCode != 0 || none.Stdout != "" {
				t.Fatalf("none proof = exit %d stdout=%q stderr=%s", none.ExitCode, none.Stdout, none.Stderr)
			}
			if strings.Contains(none.Stderr, "PROOF_INTEGRATION") {
				t.Fatalf("no proof should run integration_test/: %s", none.Stderr)
			}

			infratest.WriteText(t, brokenPath, "not valid Dart ???\n")
			loadErr := execute(selection)
			if loadErr.ExitCode != 0 || loadErr.Stdout != selection+"\n" || !strings.Contains(loadErr.Stderr, "broken_test.dart") {
				t.Fatalf("load error proof = exit %d stdout=%q stderr=%s", loadErr.ExitCode, loadErr.Stdout, loadErr.Stderr)
			}
			if err := os.Remove(brokenPath); err != nil {
				t.Fatalf("remove broken test: %v", err)
			}

			infratest.WriteText(t, globalCfgPath, "exclude_tags: \"heavy\"\n")
			noAnswer := execute(selection)
			if noAnswer.ExitCode == 0 || noAnswer.ExitCode == 1 || noAnswer.ExitCode == 79 {
				t.Fatalf("expected invalid global config exit not in {0,1,79}, got %d stderr=%s", noAnswer.ExitCode, noAnswer.Stderr)
			}
			if noAnswer.Stdout != "" || !strings.Contains(noAnswer.Stderr, "isn't supported here") {
				t.Fatalf("no_answer stdout=%q stderr=%s", noAnswer.Stdout, noAnswer.Stderr)
			}
		})
	}
}

func TestHeavyAppModeQuarantineKeepsOnlyUnresolvedChromeCases(t *testing.T) {
	allCases := appModeAllSelectionCases()
	heavyCases := appModeHeavySelectionCases()
	quarantineCases := appModeQuarantineSelectionCases()

	if len(allCases) != 36 {
		t.Fatalf("total selection cases = %d, want 36", len(allCases))
	}
	if len(heavyCases) != 32 {
		t.Fatalf("heavy selection cases = %d, want 32", len(heavyCases))
	}
	if len(quarantineCases) != 4 {
		t.Fatalf("quarantined selection cases = %d, want 4", len(quarantineCases))
	}

	quarantinedSet := map[string]struct{}{}
	for _, tc := range quarantineCases {
		quarantinedSet[tc.id] = struct{}{}
	}
	if len(quarantinedSet) != len(appModeQuarantinedCases) {
		t.Fatalf("quarantined set size = %d, want %d", len(quarantinedSet), len(appModeQuarantinedCases))
	}
	for id := range appModeQuarantinedCases {
		if _, ok := quarantinedSet[id]; !ok {
			t.Fatalf("missing quarantined case %q", id)
		}
	}
	unionSet := maps.Clone(quarantinedSet)
	for _, tc := range heavyCases {
		if _, overlap := quarantinedSet[tc.id]; overlap {
			t.Fatalf("case %q is in both heavy and quarantine", tc.id)
		}
		unionSet[tc.id] = struct{}{}
	}
	if len(unionSet) != 36 {
		t.Fatalf("heavy union quarantine = %d, want 36", len(unionSet))
	}

	// Verify Go's native test-mode selectors isolate the quarantined test from heavy and light runs.
	listTests := func(pattern string) []string {
		res := infratest.RunCmd(t, infratest.CmdOptions{Dir: infratest.RepoRoot(t)}, "go", "test", "-list", pattern, "./provision/cmd/keroack-provision")
		var names []string
		for line := range strings.SplitSeq(res.Stdout, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Test") {
				names = append(names, line)
			}
		}
		return names
	}
	const (
		heavyName      = "TestHeavyAppModeNativeModesExcludeUnselectedAndBillableWithoutOptIn"
		quarantineName = "TestQuarantineAppModeNativeModesExcludeUnselectedAndBillableWithoutOptIn"
	)
	qListed := listTests("^TestQuarantine")
	if !slices.Contains(qListed, quarantineName) || slices.Contains(qListed, heavyName) {
		t.Fatalf("quarantine selector listed %v", qListed)
	}
	hListed := listTests("^TestHeavy")
	if !slices.Contains(hListed, heavyName) || slices.Contains(hListed, quarantineName) {
		t.Fatalf("heavy selector listed %v", hListed)
	}
	lightSkipRe := regexp.MustCompile(`^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)`)
	if !lightSkipRe.MatchString(heavyName) || !lightSkipRe.MatchString(quarantineName) {
		t.Fatalf("light skip regex must exclude both %s and %s", heavyName, quarantineName)
	}

	var quarantineDoc struct {
		Tests []struct {
			ID    string    `toml:"id"`
			Owner string    `toml:"owner"`
			Until time.Time `toml:"until"`
		} `toml:"tests"`
	}
	quarantineDoc = infratest.ReadTOML[struct {
		Tests []struct {
			ID    string    `toml:"id"`
			Owner string    `toml:"owner"`
			Until time.Time `toml:"until"`
		} `toml:"tests"`
	}](t, infratest.RepoPath(t, ".keroack", "quarantine.toml"))

	const goPrefix = quarantineName + "/"
	matched := map[string]bool{}
	for _, rec := range quarantineDoc.Tests {
		key, ok := strings.CutPrefix(rec.ID, goPrefix)
		if !ok || key == "" {
			continue
		}
		want, ok := appModeQuarantinedCases[key]
		if !ok {
			t.Fatalf("unexpected quarantined chrome case in .keroack/quarantine.toml: %q", rec.ID)
		}
		gotUntil := rec.Until.Format("2006-01-02")
		if rec.Owner != want.owner || gotUntil != want.until {
			t.Fatalf("quarantine.toml[%s] = (%q, %q), want (%q, %q)", key, rec.Owner, gotUntil, want.owner, want.until)
		}
		matched[key] = true
	}
	if len(matched) != len(appModeQuarantinedCases) {
		t.Fatalf("matched %d quarantine.toml entries (%v), want %d", len(matched), matched, len(appModeQuarantinedCases))
	}
}

func TestHeavyAppModeEstateRunnerExcludesDeferredTagsAndOmitsModeCheck(t *testing.T) {
	bash := infratest.RequireBash(t)
	for _, rt := range []string{"dart", "flutter-vm", "flutter-chrome"} {
		t.Run(rt, func(t *testing.T) {
			root := appModeGetPackage(t, rt)
			tool := "flutter"
			proofLane := "quality-flutter"
			if rt == "dart" {
				tool = "dart"
				proofLane = "verify-linux"
			}
			marker := filepath.Join(root, ".keroack", "project.toml")
			e2eTest := filepath.Join(root, "test", "undeclared_e2e_test.dart")
			collidingTest := filepath.Join(root, "test", "flutter test undeclared_e2e_test.dart")
			dartCfgPath := filepath.Join(root, "dart_test.yaml")
			originalCfg := infratest.ReadText(t, dartCfgPath)

			webIndex := filepath.Join(root, "web", "index.html")
			_, webErr := os.Stat(webIndex)
			createdWeb := rt == "flutter-chrome" && os.IsNotExist(webErr)
			if createdWeb {
				infratest.WriteText(t, webIndex, "")
			}

			pkgImport := "flutter_test/flutter_test.dart"
			if tool == "dart" {
				pkgImport = "test/test.dart"
			}
			body := fmt.Sprintf("import 'package:%s';\n"+
				"const _e2eTag = 'e2e';\n"+
				"void main() {\n"+
				"  setUpAll(() { print('E2E_SETUP_RAN'); });\n"+
				"  test('const tagged', () { print('E2E_BODY_RAN'); }, tags: _e2eTag);\n"+
				"  test('dual', () { print('E2E_BODY_RAN'); }, tags: ['heavy', 'e2e']);\n"+
				"  test('billable', () { print('BILLABLE_BODY_RAN'); }, tags: 'billable');\n"+
				"  test('quarantine', () { print('QUARANTINE_BODY_RAN'); }, tags: 'quarantine');\n"+
				"}\n", pkgImport)
			infratest.WriteText(t, e2eTest, body)
			if rt != "dart" {
				infratest.WriteText(t, collidingTest, body)
			}

			// Override default skips so only runner --exclude-tags stops undeclared tests.
			parsedCfg := infratest.ReadYAML[map[string]any](t, dartCfgPath)
			tagsMap, _ := parsedCfg["tags"].(map[string]any)
			if tagsMap == nil {
				tagsMap = map[string]any{}
				parsedCfg["tags"] = tagsMap
			}
			for _, deferredTag := range []string{"e2e", "billable", "quarantine"} {
				entry, _ := tagsMap[deferredTag].(map[string]any)
				if entry == nil {
					entry = map[string]any{}
					tagsMap[deferredTag] = entry
				}
				entry["skip"] = false
			}
			marshaled, err := yaml.Marshal(parsedCfg)
			if err != nil {
				t.Fatalf("marshal dart_test.yaml: %v", err)
			}
			infratest.WriteText(t, dartCfgPath, string(marshaled))

			defer func() {
				_ = os.Remove(e2eTest)
				_ = os.Remove(collidingTest)
				if createdWeb {
					_ = os.RemoveAll(filepath.Join(root, "web"))
				}
				infratest.WriteText(t, dartCfgPath, originalCfg)
				_ = os.RemoveAll(filepath.Join(root, ".keroack"))
			}()

			type planLane struct {
				ID        string            `json:"id"`
				ModeCheck string            `json:"mode_check"`
				Tests     []string          `json:"tests"`
				Env       map[string]string `json:"env"`
			}
			type planDoc struct {
				Lanes []planLane `json:"lanes"`
			}
			plan := func(execution string) planDoc {
				res := infratest.RunEngine(t, nil, root, "project", "plan", "--root", root, "--execution", execution, "--host", "linux")
				var doc planDoc
				if err := json.Unmarshal([]byte(res.Stdout), &doc); err != nil {
					t.Fatalf("unmarshal plan for %s: %v\n%s", execution, err, res.Stdout)
				}
				return doc
			}

			for _, modesLine := range []string{"", "modes = [\"contract\", \"heavy\", \"host\", \"billable\", \"quarantine\"]\n"} {
				infratest.WriteText(t, marker, "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n"+modesLine)
				doc := plan("estate")
				var targets []planLane
				for _, lane := range doc.Lanes {
					if rt == "flutter-chrome" {
						if strings.HasPrefix(lane.ID, "test-flutter-light-web-shard-") {
							targets = append(targets, lane)
						}
					} else if lane.ID == proofLane {
						targets = append(targets, lane)
					}
				}
				if len(targets) == 0 {
					t.Fatalf("no target lanes found in %+v", doc.Lanes)
				}

				sawLightProbe := false
				lastCombined := ""
				for _, entry := range targets {
					if entry.ModeCheck != "" {
						t.Fatalf("estate lane %s must omit mode_check, got %q", entry.ID, entry.ModeCheck)
					}
					testCommand := entry.Tests[0]
					if rt == "flutter-chrome" {
						deal, invocation, ok := strings.Cut(testCommand, `(( ${#kept[@]} )) || exit 0; share=("${kept[@]}"); fi; `)
						if !ok {
							t.Fatalf("unexpected web shard command: %s", testCommand)
						}
						if strings.Contains(deal, "--exclude-tags") {
							t.Fatalf("deal must not contain --exclude-tags: %s", deal)
						}
						const wantPrefix = `CHROME_EXECUTABLE=chrome flutter test --exclude-tags "e2e || billable || quarantine" `
						if !strings.HasPrefix(invocation, wantPrefix) {
							t.Fatalf("invocation = %q, want prefix %q", invocation, wantPrefix)
						}
					} else {
						wantPrefix := fmt.Sprintf(`%s test --exclude-tags "e2e || billable || quarantine" `, tool)
						if !strings.HasPrefix(testCommand, wantPrefix) {
							t.Fatalf("test command = %q, want prefix %q", testCommand, wantPrefix)
						}
					}

					lanesCache := filepath.Join(root, ".cache", "lanes")
					if err := os.MkdirAll(lanesCache, 0o755); err != nil {
						t.Fatalf("mkdir %s: %v", lanesCache, err)
					}
					env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
					env["DART_TEST_CONFIG"] = filepath.Join(root, "empty-global.yaml")
					env["CI"] = "true"
					env["KEROACK_BILLABLE_TESTS"] = "1"
					maps.Copy(env, entry.Env)
					rawReport := filepath.Join(root, filepath.FromSlash(env["KEROACK_REPORT"]+".raw"))
					_ = os.Remove(rawReport)

					args := append(
						infratest.LaneConfinement(t, tool, "light", root, env, lanesCache),
						bash, "-euo", "pipefail", "-c", strings.ReplaceAll(testCommand, "{selected}", ""),
					)
					res, timedOut, msg := appModeRunInLane(t, args, root, env, appModeRunLimit)
					if timedOut {
						t.Fatal(msg)
					}
					rawText := ""
					if info, err := os.Stat(rawReport); err == nil && !info.IsDir() {
						rawText = infratest.ReadText(t, rawReport)
					}
					combined := res.Stdout + res.Stderr + rawText
					lastCombined = combined
					if res.ExitCode != 0 {
						t.Fatalf("estate run failed (exit %d):\n%s", res.ExitCode, combined)
					}
					if strings.Contains(combined, "MODE_ATTEMPT:light:test") {
						sawLightProbe = true
					}
					for _, forbidden := range []string{"E2E_SETUP_RAN", "E2E_BODY_RAN", "BILLABLE_BODY_RAN", "QUARANTINE_BODY_RAN"} {
						if strings.Contains(combined, forbidden) {
							t.Fatalf("deferred probe %q ran under estate:\n%s", forbidden, combined)
						}
					}
				}
				if !sawLightProbe {
					t.Fatalf("expected MODE_ATTEMPT:light:test in output:\n%s", lastCombined)
				}
			}

			// Hosted and act keep their declaration proof unchanged.
			infratest.WriteText(t, marker, "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n")
			var hostedChecks []string
			for _, execution := range []string{"hosted", "act"} {
				doc := plan(execution)
				var entry *planLane
				for i := range doc.Lanes {
					if doc.Lanes[i].ID == proofLane {
						entry = &doc.Lanes[i]
						break
					}
				}
				if entry == nil || entry.ModeCheck == "" {
					t.Fatalf("expected non-empty mode_check on %s for %s", proofLane, execution)
				}
				hostedChecks = append(hostedChecks, entry.ModeCheck)
				env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
				env["DART_TEST_CONFIG"] = filepath.Join(root, "empty-global.yaml")
				env["CI"] = "true"
				maps.Copy(env, entry.Env)
				args := append(
					infratest.LaneConfinement(t, tool, "light", root, env),
					bash, "-euo", "pipefail", "-c", entry.ModeCheck,
				)
				proof, timedOut, msg := appModeRunInLane(t, args, root, env, appModeRunLimit)
				if timedOut {
					t.Fatal(msg)
				}
				if proof.ExitCode == 0 {
					t.Fatalf("expected %s mode_check to fail on undeclared e2e:\n%s%s", execution, proof.Stdout, proof.Stderr)
				}
				if !strings.Contains(proof.Stderr, "e2e") {
					t.Fatalf("expected 'e2e' in %s mode_check stderr:\n%s", execution, proof.Stderr)
				}
			}
			if hostedChecks[0] != hostedChecks[1] {
				t.Fatalf("hosted mode_check != act mode_check:\nhosted: %s\nact: %s", hostedChecks[0], hostedChecks[1])
			}
		})
	}
}

func TestHeavyAppModeNodeLaneDeferredUnderEstateAndModeCheckedUnderHostedAndAct(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node runtime unavailable")
	}
	bash := infratest.RequireBash(t)
	tmpDir := t.TempDir()
	infratest.WriteText(t, filepath.Join(tmpDir, ".keroack", "project.toml"),
		"[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n\n[components.ui]\npath = \"ui\"\n")
	infratest.WriteText(t, filepath.Join(tmpDir, "go.mod"), "module example.com/demo\n\ngo 1.27\n")
	infratest.WriteText(t, filepath.Join(tmpDir, "demo_test.go"),
		"package demo\nimport \"testing\"\nfunc TestOk(t *testing.T) {}\n")
	infratest.WriteText(t, filepath.Join(tmpDir, "ui", "package.json"), "{\"name\":\"ui\"}\n")
	infratest.WriteText(t, filepath.Join(tmpDir, "ui", "package-lock.json"), "{\"name\":\"ui\",\"lockfileVersion\":3}\n")
	infratest.WriteText(t, filepath.Join(tmpDir, "ui", "a.test.mjs"),
		"import test from \"node:test\";\n"+
			"const runCase = test;\n"+
			"test(\"unit: ok\", () => {});\n"+
			"runCase(\"e2e: touches browser\", () => {});\n")

	type nodePlan struct {
		Lanes []struct {
			ID        string `json:"id"`
			ModeCheck string `json:"mode_check"`
		} `json:"lanes"`
		Deferred []string `json:"deferred"`
	}
	plan := func(execution string) nodePlan {
		res := infratest.RunEngine(t, nil, tmpDir, "project", "plan", "--root", tmpDir, "--execution", execution, "--host", "linux")
		var doc nodePlan
		if err := json.Unmarshal([]byte(res.Stdout), &doc); err != nil {
			t.Fatalf("unmarshal plan (%s): %v\n%s", execution, err, res.Stdout)
		}
		return doc
	}

	estate := plan("estate")
	for _, lane := range estate.Lanes {
		if lane.ID == "quality-ui" {
			t.Fatalf("quality-ui must not be in estate lanes: %+v", estate.Lanes)
		}
	}
	if !slices.Contains(estate.Deferred, "quality-ui") {
		t.Fatalf("quality-ui must be in estate deferred: %v", estate.Deferred)
	}

	for _, execution := range []string{"hosted", "act"} {
		other := plan(execution)
		modeCheck := ""
		for _, lane := range other.Lanes {
			if lane.ID == "quality-ui" {
				modeCheck = lane.ModeCheck
				break
			}
		}
		if modeCheck == "" {
			t.Fatalf("expected non-empty mode_check for quality-ui under %s", execution)
		}
		proof := infratest.TryCmd(t, infratest.CmdOptions{
			Dir: filepath.Join(tmpDir, "ui"),
		}, bash, "-euo", "pipefail", "-c", modeCheck)
		if proof.ExitCode == 0 {
			t.Fatalf("expected %s mode_check failure, got exit 0:\n%s%s", execution, proof.Stdout, proof.Stderr)
		}
		if !strings.Contains(proof.Stderr, "ui holds a e2e test and does not declare that mode") {
			t.Fatalf("stderr missing mode declaration diagnostic:\n%s", proof.Stderr)
		}
		if !strings.Contains(proof.Stderr, "e2e: touches browser") {
			t.Fatalf("stderr missing test name diagnostic:\n%s", proof.Stderr)
		}
	}
}

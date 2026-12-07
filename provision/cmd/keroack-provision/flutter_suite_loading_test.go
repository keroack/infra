package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const flutterLoadDartTestYAML = `on_platform:
  browser:
    suite_load_timeout: 5m
`

const flutterLoadStubTestDart = "void main() {}\n"

const flutterLoadBrowserCloseProbeDart = `import 'dart:async';
import 'dart:convert';

import 'package:stream_channel/stream_channel.dart';
import 'package:test_api/scaffolding.dart' show Timeout;
import 'package:test_api/src/backend/group.dart';
import 'package:test_api/src/backend/invoker.dart' show LocalTest;
import 'package:test_core/src/platform.dart';
import 'package:test_core/src/runner.dart';

void require(bool condition, String message) {
  if (!condition) throw StateError(message);
}

class PendingBrowser extends PlatformPlugin {
  int loads = 0;
  int settledLoads = 0;
  bool ephemeralClosed = false;
  bool platformClosed = false;
  final channels = <StreamChannelController<Object?>>[];

  @override
  Future<RunnerSuite?> load(
    String path,
    SuitePlatform platform,
    SuiteConfiguration suiteConfig,
    Map<String, Object?> message,
  ) {
    loads++;
    final channel = StreamChannelController<Object?>();
    channels.add(channel);
    // The browser never sends registration. Closing its transport exercises the selected
    // deserializer's real pending-registration failure path, as browser shutdown does.
    return deserializeSuite(
      path,
      platform,
      suiteConfig,
      const PluginEnvironment(),
      channel.local,
      message,
    ).suite.whenComplete(() => settledLoads++);
  }

  @override
  Future<void> closeEphemeral() async {
    ephemeralClosed = true;
    for (final channel in channels) {
      await channel.foreign.sink.close();
    }
  }

  @override
  Future<void> close() async {
    platformClosed = true;
  }
}

class FailingBrowser extends PendingBrowser {
  int executions = 0;
  @override
  Future<RunnerSuite?> load(
    String path,
    SuitePlatform platform,
    SuiteConfiguration suiteConfig,
    Map<String, Object?> message,
  ) async {
    loads++;
    return RunnerSuite(
      const PluginEnvironment(),
      suiteConfig,
      Group.root([
        LocalTest('injected body failure', suiteConfig.metadata, () {
          executions++;
          throw StateError('injected assertion failure');
        }),
      ]),
      platform,
      path: path,
      onClose: () => settledLoads++,
    );
  }
}

Future<void> main(List<String> arguments) async {
  final config = Configuration.load('dart_test.yaml')
      .merge(Configuration.parse([...arguments, 'pending_test.dart', 'queued_test.dart']));
  require(config.concurrency == 1, 'Chrome must schedule one suite at a time');
  require(config.stopOnFirstFailure, 'Chrome must enable the runner fail-fast policy');
  require(config.reporter == 'expanded', 'Chrome needs expanded console diagnostics');
  require(
    config.fileReporters['json'] == 'build/quality-web-1.json.raw',
    'Chrome events must be retained separately',
  );
  final policy = config.suiteDefaults.forPlatform(SuitePlatform(Runtime.chrome));
  require(
    policy.suiteLoadTimeout.duration == const Duration(minutes: 5),
    'The browser loading policy must remain five minutes',
  );
  // The selected Invoker creates Zone.root timers, beyond zone fake clocks. Use its
  // supported Timeout scaling to inject a next-event deadline; Timeout.none stays none.
  final injectedTimeout = policy.suiteLoadTimeout.merge(const Timeout.factor(0));
  final eventConfig = Configuration.fromSuiteConfiguration(
    policy.change(suiteLoadTimeout: injectedTimeout),
  ).merge(Configuration.parse([...arguments, 'pending_test.dart', 'queued_test.dart']));
  final browser = PendingBrowser();
  registerPlatformPlugin([Runtime.chrome], () => browser);
  final runner = Runner(eventConfig);
  late bool success;
  try {
    success = await runner.run();
  } finally {
    await runner.close();
  }
  require(!success, 'A timed-out load must leave a failed run');
  // test_core 0.6.18 only checks stopOnFirstFailure for bodies, not LoadSuites.
  // Pin this observed limitation rather than claiming a loading timeout stops scheduling.
  require(browser.loads == 2, 'Reassess the selected runner loading-failure limitation');
  require(browser.settledLoads == 2, 'Browser transport closure must settle pending registration');
  final failingBrowser = FailingBrowser();
  registerPlatformPlugin([Runtime.chrome], () => failingBrowser);
  final bodyRunner = Runner(
    config.change(fileReporters: {'json': 'build/chrome-body-failure-events.jsonl'}),
  );
  late bool bodySuccess;
  try {
    bodySuccess = await bodyRunner.run();
  } finally {
    await bodyRunner.close();
  }
  require(!bodySuccess, 'An assertion failure must leave a failed run');
  require(
    failingBrowser.executions == 1,
    'Fail-fast must refuse bodies after an assertion failure',
  );
  print(
    jsonEncode({
      'success': success,
      'loads': browser.loads,
      'ephemeralClosed': browser.ephemeralClosed,
      'platformClosed': browser.platformClosed,
      'runnerClosed': true,
      'settledLoads': browser.settledLoads,
      'configuredTimeoutMilliseconds': policy.suiteLoadTimeout.duration!.inMilliseconds,
      'injectedTimeoutMilliseconds': injectedTimeout.duration!.inMilliseconds,
      'bodyFailure': {
        'success': bodySuccess,
        'executions': failingBrowser.executions,
        'ephemeralClosed': failingBrowser.ephemeralClosed,
        'platformClosed': failingBrowser.platformClosed,
      },
    }),
  );
}
`

type flutterLoadBodyFailure struct {
	Success         bool `json:"success"`
	Executions      int  `json:"executions"`
	EphemeralClosed bool `json:"ephemeralClosed"`
	PlatformClosed  bool `json:"platformClosed"`
}

type flutterLoadWitness struct {
	Success                       bool                   `json:"success"`
	Loads                         int                    `json:"loads"`
	EphemeralClosed               bool                   `json:"ephemeralClosed"`
	PlatformClosed                bool                   `json:"platformClosed"`
	RunnerClosed                  bool                   `json:"runnerClosed"`
	SettledLoads                  int                    `json:"settledLoads"`
	ConfiguredTimeoutMilliseconds int                    `json:"configuredTimeoutMilliseconds"`
	InjectedTimeoutMilliseconds   int                    `json:"injectedTimeoutMilliseconds"`
	BodyFailure                   flutterLoadBodyFailure `json:"bodyFailure"`
}

type flutterLoadRegistry struct {
	Reports struct {
		Dart struct {
			Record string `toml:"record"`
		} `toml:"dart"`
	} `toml:"reports"`
	Toolchains struct {
		Flutter struct {
			Targets struct {
				Web struct {
					Checks struct {
						Modes struct {
							Light []string `toml:"light"`
						} `toml:"modes"`
					} `toml:"checks"`
				} `toml:"web"`
			} `toml:"targets"`
		} `toml:"flutter"`
	} `toml:"toolchains"`
}

// flutterLoadShellSplit splits a POSIX shell command line using shlex.split semantics.
func flutterLoadShellSplit(input string) ([]string, error) {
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

func flutterLoadParseJSONLines(t testing.TB, path string) []map[string]any {
	t.Helper()
	text := infratest.ReadText(t, path)
	var events []map[string]any
	for line := range strings.SplitSeq(strings.TrimRight(text, "\r\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("parse event json line %q from %s: %v", line, path, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestHeavyFlutterLoadChromeTimeoutAndFailFastClosePaths(t *testing.T) {
	flutter, err := exec.LookPath("flutter")
	if err != nil || flutter == "" {
		t.Fatalf("The selected installed Flutter toolchain is required: %v", err)
	}
	bash := infratest.RequireBash(t)
	resolvedFlutter, err := filepath.EvalSymlinks(flutter)
	if err != nil {
		t.Fatalf("resolve flutter symlink %s: %v", flutter, err)
	}
	sdk := filepath.Dir(filepath.Dir(resolvedFlutter))
	packages := filepath.Join(sdk, "packages", "flutter_tools", ".dart_tool", "package_config.json")
	dartExe := "dart"
	if runtime.GOOS == "windows" {
		dartExe = "dart.exe"
	}
	dart := filepath.Join(sdk, "bin", "cache", "dart-sdk", "bin", dartExe)
	if info, err := os.Stat(packages); err != nil || info.IsDir() {
		t.Fatalf("Prepare the selected Flutter toolchain first (missing %s)", packages)
	}
	if info, err := os.Stat(dart); err != nil || info.IsDir() {
		t.Fatalf("Prepare the selected Flutter toolchain first (missing %s)", dart)
	}

	registry := infratest.ReadTOML[flutterLoadRegistry](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	command := registry.Toolchains.Flutter.Targets.Web.Checks.Modes.Light[0]
	record := strings.ReplaceAll(registry.Reports.Dart.Record, "$KEROACK_REPORT", "build/quality-web-1.json")
	words, err := flutterLoadShellSplit(strings.ReplaceAll(command, "{report}", record))
	if err != nil {
		t.Fatalf("split registry command: %v", err)
	}
	flutterIdx := slices.Index(words, "flutter")
	filesIdx := slices.Index(words, "{files}")
	if flutterIdx < 0 || filesIdx < 0 || flutterIdx+2 > filesIdx {
		t.Fatalf("unexpected web light command tokens: %v", words)
	}
	// Flutter owns these two options; package:test owns the remaining real registry options,
	// before the share of files the probe names itself.
	var arguments []string
	for _, word := range words[flutterIdx+2 : filesIdx] {
		if word != "--no-pub" && !strings.HasPrefix(word, "--dart-define=") {
			arguments = append(arguments, word)
		}
	}

	tmpDir := t.TempDir()
	infratest.WriteText(t, filepath.Join(tmpDir, "browser_close_probe.dart"), flutterLoadBrowserCloseProbeDart)
	infratest.WriteText(t, filepath.Join(tmpDir, "dart_test.yaml"), flutterLoadDartTestYAML)
	infratest.WriteText(t, filepath.Join(tmpDir, "pending_test.dart"), flutterLoadStubTestDart)
	infratest.WriteText(t, filepath.Join(tmpDir, "queued_test.dart"), flutterLoadStubTestDart)

	env := infratest.PrependPath(infratest.SliceToEnv(os.Environ()), filepath.Dir(dart))
	cmdArgs := append([]string{
		infratest.RepoPath(t, "tools", "cmd", "project", "run-sdk.sh"),
		"dart",
		"--packages=" + packages,
		filepath.Join(tmpDir, "browser_close_probe.dart"),
	}, arguments...)
	result := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: env,
		Timeout: 120 * time.Second,
	}, bash, cmdArgs...)
	if result.ExitCode != 0 {
		t.Fatalf("probe failed (exit %d):\nstdout:\n%s\nstderr:\n%s", result.ExitCode, result.Stdout, result.Stderr)
	}

	lines := strings.Split(strings.TrimRight(result.Stdout, "\r\n"), "\n")
	if len(lines) == 0 {
		t.Fatalf("expected JSON witness line on stdout, got empty output")
	}
	var witness flutterLoadWitness
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &witness); err != nil {
		t.Fatalf("parse witness JSON %q: %v", lines[len(lines)-1], err)
	}
	wantWitness := flutterLoadWitness{
		Success:                       false,
		Loads:                         2,
		EphemeralClosed:               true,
		PlatformClosed:                true,
		RunnerClosed:                  true,
		SettledLoads:                  2,
		ConfiguredTimeoutMilliseconds: 300000,
		InjectedTimeoutMilliseconds:   0,
		BodyFailure: flutterLoadBodyFailure{
			Success:         false,
			Executions:      1,
			EphemeralClosed: true,
			PlatformClosed:  true,
		},
	}
	if witness != wantWitness {
		t.Fatalf("witness = %+v, want %+v", witness, wantWitness)
	}

	events := flutterLoadParseJSONLines(t, filepath.Join(tmpDir, "build", "quality-web-1.json.raw"))
	if len(events) == 0 {
		t.Fatalf("expected timeout events in quality-web-1.json.raw")
	}
	hasTimeoutErr := false
	hasTestDoneErr := false
	for _, ev := range events {
		if ev["type"] == "error" {
			if msg, ok := ev["error"].(string); ok && strings.Contains(msg, "Timeout") {
				hasTimeoutErr = true
			}
		}
		if ev["type"] == "testDone" && ev["result"] == "error" {
			hasTestDoneErr = true
		}
	}
	if !hasTimeoutErr {
		t.Fatalf("missing Timeout error event in %v", events)
	}
	if !hasTestDoneErr {
		t.Fatalf("missing testDone error event in %v", events)
	}
	lastEvent := events[len(events)-1]
	if lastEvent["type"] != "done" || lastEvent["success"] != false {
		t.Fatalf("last timeout event = %v, want type=done success=false", lastEvent)
	}

	bodyEvents := flutterLoadParseJSONLines(t, filepath.Join(tmpDir, "build", "chrome-body-failure-events.jsonl"))
	if len(bodyEvents) == 0 {
		t.Fatalf("expected body failure events in chrome-body-failure-events.jsonl")
	}
	hasBodyErr := false
	for _, ev := range bodyEvents {
		if ev["type"] == "error" {
			if msg, ok := ev["error"].(string); ok && strings.Contains(msg, "injected assertion failure") {
				hasBodyErr = true
			}
		}
	}
	if !hasBodyErr {
		t.Fatalf("missing injected assertion failure event in %v", bodyEvents)
	}
	lastBody := bodyEvents[len(bodyEvents)-1]
	if lastBody["type"] != "done" || lastBody["success"] != false {
		t.Fatalf("last body event = %v, want type=done success=false", lastBody)
	}
}

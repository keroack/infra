import 'dart:async';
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

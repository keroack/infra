import 'dart:async';

import 'package:dart_tui/dart_tui.dart';
import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';
import 'package:test/test.dart';

import 'support/fakes.dart';

void main() {
  group('command-line boundary', () {
    test('help is handled before platform and TTY validation', () async {
      final terminal = FakeTerminalIo(
        platform: HostPlatform.unsupported,
        hasTerminalInput: false,
        hasTerminalOutput: false,
      );
      var constructed = false;

      final code = await runCli(
        const <String>['unexpected', '--help'],
        terminal: terminal,
        applicationFactory: (io) {
          constructed = true;
          return TuiApplication(terminal: io);
        },
      );

      expect(code, 0);
      expect(constructed, isFalse);
      expect(terminal.output.toString(), contains('Usage:'));
      expect(terminal.errors.toString(), isEmpty);
    });

    test('invalid arguments return usage status', () async {
      final terminal = FakeTerminalIo();

      final code = await runCli(const <String>['unexpected'], terminal: terminal);

      expect(code, usageExitCode);
      expect(terminal.errors.toString(), contains('Unexpected argument'));
    });

    test('unsupported platforms return usage status', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.unsupported);

      final code = await runCli(const <String>[], terminal: terminal);

      expect(code, usageExitCode);
      expect(terminal.errors.toString(), contains('supports Windows'));
    });

    test('both input and output must be terminals', () async {
      final noInput = FakeTerminalIo(hasTerminalInput: false);
      final noOutput = FakeTerminalIo(hasTerminalOutput: false);

      expect(await runCli(const <String>[], terminal: noInput), usageExitCode);
      expect(await runCli(const <String>[], terminal: noOutput), usageExitCode);
    });
  });

  group('application lifecycle', () {
    test('Windows normal quit restores input before program and signal disposal', () async {
      final lifecycleEvents = <String>[];
      final terminal = FakeTerminalIo(
        platform: HostPlatform.windows,
        lifecycleEvents: lifecycleEvents,
      );
      final signals = TestTerminationSignals(lifecycleEvents: lifecycleEvents);
      final state = reduceCounter(
        CounterState.initial(width: 80, height: 24),
        const QuitNormally(),
      );
      final program = RecordingProgramHost(
        result: CounterTuiModel(state),
        lifecycleEvents: lifecycleEvents,
      );

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) {
          lifecycleEvents.add('program.construct');
          return program;
        },
        signals: signals,
        timerFactory: (_, _) => FakeTimer(lifecycleEvents: lifecycleEvents),
      ).run();

      expect(code, 0);
      expect(program.disposeCount, 1);
      expect(terminal.errors.toString(), isEmpty);
      expect(lifecycleEvents, <String>[
        'terminal.snapshot',
        'program.construct',
        'program.run',
        'resize.stop',
        'terminal.line:true',
        'terminal.echo:true',
        'program.dispose',
        'signals.interrupt.dispose',
        'signals.hangup.dispose',
        'signals.terminate.dispose',
      ]);
      expectNormalInputModeRestored(terminal);
      await signals.close();
    });

    test('restores every input mode safely on all supported platforms', () async {
      final cases =
          <({HostPlatform platform, TerminalInputMode inputMode, List<String> operations})>[
            (
              platform: HostPlatform.linux,
              inputMode: const TerminalInputMode(lineMode: true, echoMode: true),
              operations: <String>['snapshot', 'line:true', 'echo:true'],
            ),
            (
              platform: HostPlatform.macos,
              inputMode: const TerminalInputMode(lineMode: true, echoMode: false),
              operations: <String>['snapshot', 'line:true', 'echo:false'],
            ),
            (
              platform: HostPlatform.windows,
              inputMode: const TerminalInputMode(lineMode: false, echoMode: true),
              operations: <String>['snapshot', 'echo:false', 'line:false', 'echo:true'],
            ),
            (
              platform: HostPlatform.windows,
              inputMode: const TerminalInputMode(lineMode: false, echoMode: false),
              operations: <String>['snapshot', 'echo:false', 'line:false'],
            ),
          ];

      for (final testCase in cases) {
        final terminal = FakeTerminalIo(platform: testCase.platform, inputMode: testCase.inputMode);

        final code = await TuiApplication(
          terminal: terminal,
          programHostFactory: (_) => RecordingProgramHost(),
          signals: const EmptyTerminationSignals(),
          timerFactory: (_, _) => FakeTimer(),
        ).run();

        expect(code, 0, reason: '${testCase.platform}');
        expect(terminal.inputModeOperations, testCase.operations, reason: '${testCase.platform}');
        expect(terminal.inputMode.lineMode, testCase.inputMode.lineMode);
        expect(terminal.inputMode.echoMode, testCase.inputMode.echoMode);
      }
    });

    test('raw Ctrl+C intent returns 130', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.windows);
      final state = reduceCounter(
        CounterState.initial(width: 80, height: 24),
        const InterruptApplication(),
      );

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => RecordingProgramHost(result: CounterTuiModel(state)),
        signals: const EmptyTerminationSignals(),
        timerFactory: (_, _) => FakeTimer(),
      ).run();

      expect(code, interruptExitCode);
      expectNormalInputModeRestored(terminal);
    });

    test('runtime failures return one after reporting the error', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.windows);
      final program = RecordingProgramHost(failure: StateError('failure'));

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => program,
        signals: const EmptyTerminationSignals(),
        timerFactory: (_, _) => FakeTimer(),
      ).run();

      expect(code, 1);
      expect(program.disposeCount, 1);
      expect(terminal.errors.toString(), contains('failure'));
      expectNormalInputModeRestored(terminal);
    });

    test('program disposal failures after a signal return one', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.windows);
      final signals = TestTerminationSignals();
      addTearDown(signals.close);
      final program = DisposalCallbackProgramHost(() async {
        signals.hangupController.add(null);
        throw StateError('dispose failure');
      });

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => program,
        signals: signals,
        timerFactory: (_, _) => FakeTimer(),
      ).run();

      expect(code, 1);
      expect(program.disposeCount, 1);
      expect(terminal.errors.toString(), contains('dispose failure'));
      expectNormalInputModeRestored(terminal);
      expect(signals.hangupController.hasListener, isFalse);
    });

    test('program construction failures return one', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.windows);

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => throw StateError('construction failure'),
        signals: const EmptyTerminationSignals(),
      ).run();

      expect(code, 1);
      expect(terminal.errors.toString(), contains('construction failure'));
      expectNormalInputModeRestored(terminal);
    });

    test('Windows polling failures occur before the program starts', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.windows);
      final program = RecordingProgramHost();

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => program,
        signals: const EmptyTerminationSignals(),
        timerFactory: (_, _) => throw StateError('timer failure'),
      ).run();

      expect(code, 1);
      expect(program.runCount, 0);
      expect(terminal.errors.toString(), contains('timer failure'));
      expectNormalInputModeRestored(terminal);
    });

    test('termination signals map to their graceful exit statuses', () async {
      for (final entry
          in <({String name, int code, void Function(TestTerminationSignals signals) emit})>[
            (
              name: 'SIGINT',
              code: interruptExitCode,
              emit: (signals) => signals.interruptController.add(null),
            ),
            (
              name: 'SIGHUP',
              code: hangupExitCode,
              emit: (signals) => signals.hangupController.add(null),
            ),
            (
              name: 'SIGTERM',
              code: terminateExitCode,
              emit: (signals) => signals.terminateController.add(null),
            ),
          ]) {
        final terminal = FakeTerminalIo(platform: HostPlatform.windows);
        final signals = TestTerminationSignals();
        try {
          final application = TuiApplication(
            terminal: terminal,
            programHostFactory: CancellationProgramHost.new,
            signals: signals,
            timerFactory: (_, _) => FakeTimer(),
          );

          final result = application.run();
          entry.emit(signals);

          expect(await result, entry.code, reason: entry.name);
          expect(signals.interruptController.hasListener, isFalse, reason: entry.name);
          expect(signals.hangupController.hasListener, isFalse, reason: entry.name);
          expect(signals.terminateController.hasListener, isFalse, reason: entry.name);
          expect(signals.resizeController.hasListener, isFalse, reason: entry.name);
          expectNormalInputModeRestored(terminal);
        } finally {
          await signals.close();
        }
      }
    });

    test('signals remain visible through restoration and program disposal', () async {
      Future<void> runSignalCase({required bool duringDisposal}) async {
        final lifecycleEvents = <String>[];
        final signals = TestTerminationSignals();
        final terminal = FakeTerminalIo(
          platform: HostPlatform.macos,
          lifecycleEvents: lifecycleEvents,
          onInputModeOperation: (operation) {
            if (!duringDisposal && operation == 'echo:true') {
              signals.terminateController.add(null);
            }
          },
        );
        final program = DisposalCallbackProgramHost(() async {
          lifecycleEvents.add('program.dispose');
          if (duringDisposal) {
            signals.terminateController.add(null);
            signals.hangupController.add(null);
          }
        });
        try {
          final code = await TuiApplication(
            terminal: terminal,
            programHostFactory: (_) => program,
            signals: signals,
          ).run();

          expect(code, terminateExitCode, reason: 'duringDisposal=$duringDisposal');
          expect(program.disposeCount, 1, reason: 'duringDisposal=$duringDisposal');
          expect(
            lifecycleEvents,
            containsAllInOrder(<String>[
              'terminal.line:true',
              'terminal.echo:true',
              'program.dispose',
            ]),
          );
          expect(signals.interruptController.hasListener, isFalse);
          expect(signals.hangupController.hasListener, isFalse);
          expect(signals.terminateController.hasListener, isFalse);
          expect(signals.resizeController.hasListener, isFalse);
          expectNormalInputModeRestored(terminal);
        } finally {
          await signals.close();
        }
      }

      await runSignalCase(duringDisposal: false);
      await runSignalCase(duringDisposal: true);
    });

    test('Windows timer cleanup failures do not prevent later cleanup or restoration', () async {
      final lifecycleEvents = <String>[];
      final terminal = FakeTerminalIo(
        platform: HostPlatform.windows,
        lifecycleEvents: lifecycleEvents,
      );
      final program = RecordingProgramHost(lifecycleEvents: lifecycleEvents);

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => program,
        signals: const EmptyTerminationSignals(),
        timerFactory: (_, _) => FakeTimer(
          lifecycleEvents: lifecycleEvents,
          cancelFailure: StateError('timer cleanup failure'),
        ),
      ).run();

      expect(code, 1);
      expect(program.disposeCount, 1);
      expect(terminal.errors.toString(), contains('timer cleanup failure'));
      expect(
        lifecycleEvents.indexOf('resize.stop'),
        lessThan(lifecycleEvents.indexOf('terminal.line:true')),
      );
      expect(
        lifecycleEvents.indexOf('terminal.echo:true'),
        lessThan(lifecycleEvents.indexOf('program.dispose')),
      );
      expectNormalInputModeRestored(terminal);
    });

    test('signal cleanup follows restoration and program disposal after a failure', () async {
      final lifecycleEvents = <String>[];
      final terminal = FakeTerminalIo(
        platform: HostPlatform.windows,
        lifecycleEvents: lifecycleEvents,
      );
      final signals = FailingSignalCancellationTerminationSignals(
        interruptFailure: StateError('signal cleanup failure'),
        lifecycleEvents: lifecycleEvents,
      );
      final program = RecordingProgramHost(lifecycleEvents: lifecycleEvents);

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) => program,
        signals: signals,
        timerFactory: (_, _) => FakeTimer(lifecycleEvents: lifecycleEvents),
      ).run();

      expect(code, 1);
      expect(terminal.errors.toString(), contains('signal cleanup failure'));
      expect(
        lifecycleEvents,
        containsAllInOrder(<String>[
          'terminal.line:true',
          'terminal.echo:true',
          'program.dispose',
          'signals.interrupt.dispose',
          'signals.hangup.dispose',
          'signals.terminate.dispose',
        ]),
      );
      expectNormalInputModeRestored(terminal);
      await signals.close();
    });

    test('restoration failures follow runtime errors and do not prevent later cleanup', () async {
      for (final runtimeFailure in <Object?>[
        null,
        StateError('runtime failure before restoration'),
      ]) {
        final lifecycleEvents = <String>[];
        final terminal = FakeTerminalIo(
          platform: HostPlatform.windows,
          lifecycleEvents: lifecycleEvents,
        )..setInputEchoModeFailure = StateError('restoration failure');
        final program = RecordingProgramHost(
          failure: runtimeFailure,
          lifecycleEvents: lifecycleEvents,
        );
        final signals = TestTerminationSignals(lifecycleEvents: lifecycleEvents);
        try {
          final code = await TuiApplication(
            terminal: terminal,
            programHostFactory: (_) => program,
            signals: signals,
            timerFactory: (_, _) => FakeTimer(),
          ).run();

          final errors = terminal.errors.toString();
          expect(code, 1);
          expect(
            RegExp('Terminal application failed:').allMatches(errors),
            hasLength(runtimeFailure == null ? 1 : 2),
          );
          if (runtimeFailure != null) {
            expect(
              errors.indexOf('runtime failure before restoration'),
              lessThan(errors.indexOf('restoration failure')),
            );
          }
          expect(errors, contains('restoration failure'));
          expect(terminal.inputModeOperations, <String>['snapshot', 'line:true', 'echo:true']);
          expect(program.disposeCount, 1);
          expect(
            lifecycleEvents,
            containsAllInOrder(<String>[
              'terminal.line:true',
              'terminal.echo:true',
              'program.dispose',
              'signals.interrupt.dispose',
              'signals.hangup.dispose',
              'signals.terminate.dispose',
            ]),
          );
          expect(signals.interruptController.hasListener, isFalse);
          expect(signals.hangupController.hasListener, isFalse);
          expect(signals.terminateController.hasListener, isFalse);
        } finally {
          await signals.close();
        }
      }
    });

    test('input-mode capture failures happen before program construction', () async {
      final terminal = FakeTerminalIo(platform: HostPlatform.windows)
        ..snapshotInputModeFailure = StateError('snapshot failure');
      var constructed = false;

      final code = await TuiApplication(
        terminal: terminal,
        programHostFactory: (_) {
          constructed = true;
          return RecordingProgramHost();
        },
        signals: const EmptyTerminationSignals(),
      ).run();

      expect(code, 1);
      expect(constructed, isFalse);
      expect(terminal.inputModeOperations, <String>['snapshot']);
      expect(terminal.errors.toString(), contains('snapshot failure'));
    });
  });

  test('managed input remains attached until explicit disposal', () async {
    final source = StreamController<List<int>>();
    var paused = false;
    var canceled = false;
    source
      ..onPause = () {
        paused = true;
      }
      ..onCancel = () {
        canceled = true;
      };
    final input = ManagedProgramInput(source.stream);
    final subscription = input.stream.listen((_) {});

    await subscription.cancel();

    expect(paused, isTrue);
    expect(canceled, isFalse);
    expect(source.hasListener, isTrue);

    await input.dispose();

    expect(canceled, isTrue);
    expect(source.hasListener, isFalse);
    await source.close();
  });

  test('Windows resize polling emits only changed dimensions', () {
    final terminal = FakeTerminalIo(
      platform: HostPlatform.windows,
      size: const TerminalSize(80, 24),
    );
    final program = RecordingProgramHost();
    late void Function(Timer) tick;
    final timer = FakeTimer();
    final poller = WindowsResizePoller(
      terminal: terminal,
      program: program,
      onFailure: (error) => fail('Unexpected polling failure: $error'),
      timerFactory: (duration, callback) {
        expect(duration, const Duration(milliseconds: 250));
        tick = callback;
        return timer;
      },
    );

    poller.start();
    tick(timer);
    terminal.terminalSize = const TerminalSize(101, 37);
    tick(timer);
    tick(timer);
    poller.stop();

    expect(program.sent, hasLength(1));
    final message = program.sent.single as WindowSizeMsg;
    expect((message.width, message.height), (101, 37));
    expect(timer.isActive, isFalse);
  });

  test('POSIX resize signals emit only changed dimensions', () async {
    final terminal = FakeTerminalIo(size: const TerminalSize(80, 24));
    final program = RecordingProgramHost();
    final signals = TestTerminationSignals();
    final watcher = PosixResizeWatcher(
      terminal: terminal,
      program: program,
      resize: signals.resize,
      onFailure: (error) => fail('Unexpected resize failure: $error'),
    );

    watcher.start();
    signals.resizeController.add(null);
    terminal.terminalSize = const TerminalSize(101, 37);
    signals.resizeController.add(null);
    signals.resizeController.add(null);
    await watcher.stop();

    expect(program.sent, hasLength(1));
    final message = program.sent.single as WindowSizeMsg;
    expect((message.width, message.height), (101, 37));
    expect(signals.resizeController.hasListener, isFalse);
    await signals.close();
  });

  test('Windows resize size failures cancel the program and return one', () async {
    final result = await runWindowsPollingFailure(sizeFailure: StateError('size failure'));

    expect(result.code, 1);
    expect(result.errors, contains('size failure'));
    expect(result.timerActive, isFalse);
    expect(result.inputModeOperations, <String>['snapshot', 'line:true', 'echo:true']);
  });

  test('Windows resize delivery failures cancel the program and return one', () async {
    final result = await runWindowsPollingFailure(sendFailure: StateError('send failure'));

    expect(result.code, 1);
    expect(result.errors, contains('send failure'));
    expect(result.timerActive, isFalse);
    expect(result.inputModeOperations, <String>['snapshot', 'line:true', 'echo:true']);
  });
}

final class DisposalCallbackProgramHost implements ProgramHost {
  DisposalCallbackProgramHost(this._dispose);

  final Future<void> Function() _dispose;
  int disposeCount = 0;

  @override
  Future<Model> run(Model initial) async => initial;

  @override
  void send(Msg msg) {}

  @override
  Future<void> dispose() {
    disposeCount++;
    return _dispose();
  }
}

void expectNormalInputModeRestored(FakeTerminalIo terminal) {
  expect(terminal.inputModeOperations, <String>['snapshot', 'line:true', 'echo:true']);
}

Future<({int code, String errors, bool timerActive, List<String> inputModeOperations})>
runWindowsPollingFailure({Object? sizeFailure, Object? sendFailure}) async {
  final terminal = FakeTerminalIo(platform: HostPlatform.windows, size: const TerminalSize(80, 24));
  late void Function(Timer) tick;
  final timer = FakeTimer();
  final result = TuiApplication(
    terminal: terminal,
    programHostFactory: (cancellation) =>
        CancellationProgramHost(cancellation, sendFailure: sendFailure),
    signals: const EmptyTerminationSignals(),
    timerFactory: (_, callback) {
      tick = callback;
      return timer;
    },
  ).run();

  if (sizeFailure != null) {
    terminal.sizeFailure = sizeFailure;
  } else {
    terminal.terminalSize = const TerminalSize(101, 37);
  }
  tick(timer);

  return (
    code: await result,
    errors: terminal.errors.toString(),
    timerActive: timer.isActive,
    inputModeOperations: terminal.inputModeOperations,
  );
}

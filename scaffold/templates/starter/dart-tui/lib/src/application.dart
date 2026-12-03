import 'dart:async';
import 'dart:io';

import 'package:dart_tui/dart_tui.dart';

import 'arguments.dart';
import 'counter.dart';
import 'terminal.dart';

const int usageExitCode = 64;
const int hangupExitCode = 129;
const int interruptExitCode = 130;
const int terminateExitCode = 143;

abstract interface class ProgramHost {
  Future<Model> run(Model initial);
  void send(Msg msg);
  Future<void> dispose();
}

typedef ProgramHostFactory = ProgramHost Function(Future<void> Function() cancellation);

final class ManagedProgramInput {
  ManagedProgramInput(Stream<List<int>> source) {
    stream = source.asBroadcastStream(
      onListen: (subscription) {
        _sourceSubscription = subscription;
      },
      onCancel: (subscription) {
        subscription.pause();
      },
    );
  }

  late final Stream<List<int>> stream;
  StreamSubscription<List<int>>? _sourceSubscription;

  Future<void> dispose() async {
    final subscription = _sourceSubscription;
    _sourceSubscription = null;
    await subscription?.cancel();
  }
}

final class DartTuiProgramHost implements ProgramHost {
  factory DartTuiProgramHost(Future<void> Function() cancellation, {Stream<List<int>>? input}) {
    final managedInput = ManagedProgramInput(input ?? stdin);
    return DartTuiProgramHost._(cancellation, managedInput);
  }

  DartTuiProgramHost._(Future<void> Function() cancellation, ManagedProgramInput input)
    : _input = input,
      _program = Program(
        options: <ProgramOption>[
          withContext(cancellation),
          withInput(input.stream),
          withAltScreen(),
          withHideCursor(),
          withoutSignalHandler(),
        ],
      );

  final ManagedProgramInput _input;
  final Program _program;

  @override
  Future<Model> run(Model initial) => _program.run(initial);

  @override
  void send(Msg msg) => _program.send(msg);

  @override
  Future<void> dispose() => _input.dispose();
}

abstract interface class TerminationSignals {
  Stream<void> get interrupt;
  Stream<void> get hangup;
  Stream<void> get terminate;
  Stream<void> get resize;
}

final class PosixTerminationSignals implements TerminationSignals {
  @override
  Stream<void> get interrupt => ProcessSignal.sigint.watch().map<void>((_) {});

  @override
  Stream<void> get hangup => ProcessSignal.sighup.watch().map<void>((_) {});

  @override
  Stream<void> get terminate => ProcessSignal.sigterm.watch().map<void>((_) {});

  @override
  Stream<void> get resize => ProcessSignal.sigwinch.watch().map<void>((_) {});
}

final class EmptyTerminationSignals implements TerminationSignals {
  const EmptyTerminationSignals();

  @override
  Stream<void> get interrupt => const Stream<void>.empty();

  @override
  Stream<void> get hangup => const Stream<void>.empty();

  @override
  Stream<void> get terminate => const Stream<void>.empty();

  @override
  Stream<void> get resize => const Stream<void>.empty();
}

final class SignalExitController {
  SignalExitController(this._signals);

  final TerminationSignals _signals;
  final Completer<void> _cancellation = Completer<void>();
  final List<StreamSubscription<void>> _subscriptions = <StreamSubscription<void>>[];
  Object? _failure;

  int? exitCode;
  Object? get failure => _failure;

  Future<void> waitForCancellation() => _cancellation.future;

  void start() {
    _subscriptions
      ..add(_signals.interrupt.listen((_) => _cancel(interruptExitCode)))
      ..add(_signals.hangup.listen((_) => _cancel(hangupExitCode)))
      ..add(_signals.terminate.listen((_) => _cancel(terminateExitCode)));
  }

  void _cancel(int code) {
    if (_cancellation.isCompleted) {
      return;
    }
    exitCode = code;
    _cancellation.complete();
  }

  void fail(Object error) {
    if (_cancellation.isCompleted) {
      return;
    }
    _failure = error;
    _cancellation.complete();
  }

  Future<void> dispose() async {
    Object? failure;
    for (final subscription in _subscriptions) {
      try {
        await subscription.cancel();
      } on Object catch (error) {
        failure ??= error;
      }
    }
    _subscriptions.clear();
    if (failure case final error?) {
      throw error;
    }
  }
}

typedef PeriodicTimerFactory = Timer Function(
  Duration duration,
  void Function(Timer timer) callback,
);
typedef RuntimeFailureHandler = void Function(Object error);

Timer _createPeriodicTimer(Duration duration, void Function(Timer timer) callback) =>
    Timer.periodic(duration, callback);

final class WindowsResizePoller {
  WindowsResizePoller({
    required this.terminal,
    required this.program,
    required this.onFailure,
    this.timerFactory = _createPeriodicTimer,
  });

  final TerminalIo terminal;
  final ProgramHost program;
  final RuntimeFailureHandler onFailure;
  final PeriodicTimerFactory timerFactory;
  TerminalSize? _lastSize;
  Timer? _timer;

  void start() {
    _lastSize = terminal.size;
    _timer = timerFactory(const Duration(milliseconds: 250), (timer) {
      try {
        pollNow();
      } on Object catch (error) {
        timer.cancel();
        _timer = null;
        onFailure(error);
      }
    });
  }

  void pollNow() {
    final current = terminal.size;
    if (current == null || current.width < 1 || current.height < 1 || current == _lastSize) {
      return;
    }
    _lastSize = current;
    program.send(WindowSizeMsg(current.width, current.height));
  }

  void stop() {
    _timer?.cancel();
    _timer = null;
  }
}

final class PosixResizeWatcher {
  PosixResizeWatcher({
    required this.terminal,
    required this.program,
    required this.resize,
    required this.onFailure,
  });

  final TerminalIo terminal;
  final ProgramHost program;
  final Stream<void> resize;
  final RuntimeFailureHandler onFailure;
  TerminalSize? _lastSize;
  StreamSubscription<void>? _subscription;

  void start() {
    _lastSize = terminal.size;
    _subscription = resize.listen(
      (_) {
        try {
          pollNow();
        } on Object catch (error) {
          onFailure(error);
        }
      },
      onError: (Object error) {
        onFailure(error);
      },
    );
  }

  void pollNow() {
    final current = terminal.size;
    if (current == null || current.width < 1 || current.height < 1 || current == _lastSize) {
      return;
    }
    _lastSize = current;
    program.send(WindowSizeMsg(current.width, current.height));
  }

  Future<void> stop() async {
    final subscription = _subscription;
    _subscription = null;
    await subscription?.cancel();
  }
}

final class TuiApplication {
  TuiApplication({
    required this.terminal,
    this.programHostFactory = _createProgramHost,
    TerminationSignals? signals,
    this.timerFactory = _createPeriodicTimer,
  }) : _signals = signals ?? _signalsFor(terminal.platform);

  final TerminalIo terminal;
  final ProgramHostFactory programHostFactory;
  final TerminationSignals _signals;
  final PeriodicTimerFactory timerFactory;

  Future<int> run() async {
    final signalController = SignalExitController(_signals);
    WindowsResizePoller? resizePoller;
    PosixResizeWatcher? resizeWatcher;
    ProgramHost? program;
    TerminalInputMode? inputMode;
    Model? finalModel;
    final failures = <Object>[];

    void recordFailure(Object error) {
      if (!failures.any((failure) => identical(failure, error))) {
        failures.add(error);
      }
    }

    try {
      if (terminal.platform != HostPlatform.unsupported) {
        inputMode = terminal.snapshotInputMode();
      }
      signalController.start();
      program = programHostFactory(signalController.waitForCancellation);
      final initialSize = terminal.size ?? const TerminalSize(80, 24);
      resizePoller = WindowsResizePoller(
        terminal: terminal,
        program: program,
        onFailure: signalController.fail,
        timerFactory: timerFactory,
      );
      if (terminal.platform == HostPlatform.windows) {
        resizePoller.start();
      } else {
        resizeWatcher = PosixResizeWatcher(
          terminal: terminal,
          program: program,
          resize: _signals.resize,
          onFailure: signalController.fail,
        );
        resizeWatcher.start();
      }
      finalModel = await program.run(
        CounterTuiModel(CounterState.initial(width: initialSize.width, height: initialSize.height)),
      );
    } on Object catch (error) {
      recordFailure(error);
    } finally {
      try {
        resizePoller?.stop();
      } on Object catch (error) {
        recordFailure(error);
      }
      try {
        await resizeWatcher?.stop();
      } on Object catch (error) {
        recordFailure(error);
      }
      try {
        if (inputMode case final savedMode?) {
          _restoreInputMode(savedMode);
        }
      } on Object catch (error) {
        recordFailure(error);
      }
      try {
        await program?.dispose();
      } on Object catch (error) {
        recordFailure(error);
      }
      try {
        await signalController.dispose();
      } on Object catch (error) {
        recordFailure(error);
      }
    }
    if (signalController.failure case final cancellationFailure?) {
      recordFailure(cancellationFailure);
    }
    if (finalModel != null && finalModel is! CounterTuiModel) {
      recordFailure(StateError('The terminal program returned an unexpected model.'));
    }
    for (final error in failures) {
      terminal.writeError('Terminal application failed: $error\n');
    }
    if (failures.isNotEmpty) {
      return 1;
    }
    if (signalController.exitCode case final signalCode?) {
      return signalCode;
    }
    return switch (finalModel) {
      CounterTuiModel(:final state) => switch (state.exitIntent) {
        ExitIntent.interrupt => interruptExitCode,
        ExitIntent.none || ExitIntent.normal => 0,
      },
      _ => 1,
    };
  }

  void _restoreInputMode(TerminalInputMode inputMode) {
    if (inputMode.lineMode) {
      terminal.setInputLineMode(true);
      terminal.setInputEchoMode(inputMode.echoMode);
      return;
    }
    terminal.setInputEchoMode(false);
    terminal.setInputLineMode(false);
    if (inputMode.echoMode) {
      terminal.setInputEchoMode(true);
    }
  }
}

ProgramHost _createProgramHost(Future<void> Function() cancellation) =>
    DartTuiProgramHost(cancellation);

TerminationSignals _signalsFor(HostPlatform platform) => switch (platform) {
  HostPlatform.linux || HostPlatform.macos => PosixTerminationSignals(),
  HostPlatform.windows || HostPlatform.unsupported => const EmptyTerminationSignals(),
};

typedef TuiApplicationFactory = TuiApplication Function(TerminalIo terminal);

Future<int> runCli(
  List<String> arguments, {
  TerminalIo? terminal,
  TuiApplicationFactory? applicationFactory,
}) async {
  final io = terminal ?? StdTerminalIo();
  final parsed = parseArguments(arguments);
  switch (parsed.mode) {
    case LaunchMode.help:
      io.writeOutput('$usageText\n');
      return 0;
    case LaunchMode.version:
      io.writeOutput('$projectVersion\n');
      return 0;
    case LaunchMode.invalid:
      io
        ..writeError('${parsed.error}\n')
        ..writeError('Use --help for usage.\n');
      return usageExitCode;
    case LaunchMode.run:
      break;
  }

  if (io.platform == HostPlatform.unsupported) {
    io.writeError('This application supports Windows, macOS, and Linux.\n');
    return usageExitCode;
  }
  if (!io.hasTerminalInput || !io.hasTerminalOutput) {
    io.writeError('An interactive input and output terminal is required.\n');
    return usageExitCode;
  }

  final factory = applicationFactory ?? (value) => TuiApplication(terminal: value);
  return factory(io).run();
}

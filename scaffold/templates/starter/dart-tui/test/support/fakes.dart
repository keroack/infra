import 'dart:async';

import 'package:dart_tui/dart_tui.dart';
import 'package:__PACKAGE_NAME__/__PACKAGE_NAME__.dart';

final class FakeTerminalIo implements TerminalIo {
  FakeTerminalIo({
    this.platform = HostPlatform.linux,
    this.hasTerminalInput = true,
    this.hasTerminalOutput = true,
    TerminalSize? size,
    TerminalInputMode? inputMode,
    List<String>? lifecycleEvents,
    this.onInputModeOperation,
  }) : terminalSize = size ?? const TerminalSize(80, 24),
       inputMode = inputMode ?? const TerminalInputMode(lineMode: true, echoMode: true),
       lifecycleEvents = lifecycleEvents ?? <String>[];

  @override
  HostPlatform platform;

  @override
  bool hasTerminalInput;

  @override
  bool hasTerminalOutput;

  TerminalSize? terminalSize;
  TerminalInputMode inputMode;
  Object? sizeFailure;
  Object? snapshotInputModeFailure;
  Object? setInputLineModeFailure;
  Object? setInputEchoModeFailure;
  final List<String> inputModeOperations = <String>[];
  final List<String> lifecycleEvents;
  final void Function(String operation)? onInputModeOperation;
  final StringBuffer output = StringBuffer();
  final StringBuffer errors = StringBuffer();

  @override
  TerminalSize? get size {
    final failure = sizeFailure;
    if (failure != null) {
      throw failure;
    }
    return terminalSize;
  }

  @override
  TerminalInputMode snapshotInputMode() {
    _recordInputModeOperation('snapshot');
    final failure = snapshotInputModeFailure;
    if (failure != null) {
      throw failure;
    }
    return inputMode;
  }

  @override
  void setInputLineMode(bool enabled) {
    _recordInputModeOperation('line:$enabled');
    final failure = setInputLineModeFailure;
    if (failure != null) {
      throw failure;
    }
    inputMode = TerminalInputMode(lineMode: enabled, echoMode: inputMode.echoMode);
  }

  @override
  void setInputEchoMode(bool enabled) {
    _recordInputModeOperation('echo:$enabled');
    final failure = setInputEchoModeFailure;
    if (failure != null) {
      throw failure;
    }
    inputMode = TerminalInputMode(lineMode: inputMode.lineMode, echoMode: enabled);
  }

  void _recordInputModeOperation(String operation) {
    inputModeOperations.add(operation);
    lifecycleEvents.add('terminal.$operation');
    onInputModeOperation?.call(operation);
  }

  @override
  void writeOutput(String value) => output.write(value);

  @override
  void writeError(String value) => errors.write(value);
}

final class RecordingProgramHost implements ProgramHost {
  RecordingProgramHost({this.result, this.failure, this.disposeFailure, this.lifecycleEvents});

  final Model? result;
  final Object? failure;
  final Object? disposeFailure;
  final List<String>? lifecycleEvents;
  final List<Msg> sent = <Msg>[];
  int runCount = 0;
  int disposeCount = 0;

  @override
  Future<Model> run(Model initial) async {
    lifecycleEvents?.add('program.run');
    runCount++;
    final error = failure;
    if (error != null) {
      throw error;
    }
    return result ?? initial;
  }

  @override
  void send(Msg msg) => sent.add(msg);

  @override
  Future<void> dispose() async {
    lifecycleEvents?.add('program.dispose');
    disposeCount++;
    final error = disposeFailure;
    if (error != null) {
      throw error;
    }
  }
}

final class CancellationProgramHost implements ProgramHost {
  CancellationProgramHost(this._cancellation, {this.sendFailure, this.lifecycleEvents});

  final Future<void> Function() _cancellation;
  final Object? sendFailure;
  final List<String>? lifecycleEvents;
  final List<Msg> sent = <Msg>[];
  int disposeCount = 0;

  @override
  Future<Model> run(Model initial) async {
    lifecycleEvents?.add('program.run');
    await _cancellation();
    return initial;
  }

  @override
  void send(Msg msg) {
    final failure = sendFailure;
    if (failure != null) {
      throw failure;
    }
    sent.add(msg);
  }

  @override
  Future<void> dispose() async {
    lifecycleEvents?.add('program.dispose');
    disposeCount++;
  }
}

final class TestTerminationSignals implements TerminationSignals {
  TestTerminationSignals({List<String>? lifecycleEvents})
    : interruptController = StreamController<void>.broadcast(
        sync: true,
        onCancel: () => lifecycleEvents?.add('signals.interrupt.dispose'),
      ),
      hangupController = StreamController<void>.broadcast(
        sync: true,
        onCancel: () => lifecycleEvents?.add('signals.hangup.dispose'),
      ),
      terminateController = StreamController<void>.broadcast(
        sync: true,
        onCancel: () => lifecycleEvents?.add('signals.terminate.dispose'),
      ),
      resizeController = StreamController<void>.broadcast(
        sync: true,
        onCancel: () => lifecycleEvents?.add('signals.resize.dispose'),
      );

  final StreamController<void> interruptController;
  final StreamController<void> hangupController;
  final StreamController<void> terminateController;
  final StreamController<void> resizeController;

  @override
  Stream<void> get interrupt => interruptController.stream;

  @override
  Stream<void> get hangup => hangupController.stream;

  @override
  Stream<void> get terminate => terminateController.stream;

  @override
  Stream<void> get resize => resizeController.stream;

  Future<void> close() async {
    await interruptController.close();
    await hangupController.close();
    await terminateController.close();
    await resizeController.close();
  }
}

final class FailingSignalCancellationTerminationSignals implements TerminationSignals {
  FailingSignalCancellationTerminationSignals({
    required Object interruptFailure,
    List<String>? lifecycleEvents,
  }) : _interruptController = StreamController<void>(
         sync: true,
         onCancel: () => _cancelSignalSubscription(
           lifecycleEvents,
           'signals.interrupt.dispose',
           interruptFailure,
         ),
       ),
       _hangupController = StreamController<void>(
         sync: true,
         onCancel: () => _cancelSignalSubscription(lifecycleEvents, 'signals.hangup.dispose', null),
       ),
       _terminateController = StreamController<void>(
         sync: true,
         onCancel: () =>
             _cancelSignalSubscription(lifecycleEvents, 'signals.terminate.dispose', null),
       );

  final StreamController<void> _interruptController;
  final StreamController<void> _hangupController;
  final StreamController<void> _terminateController;

  @override
  Stream<void> get interrupt => _interruptController.stream;

  @override
  Stream<void> get hangup => _hangupController.stream;

  @override
  Stream<void> get terminate => _terminateController.stream;

  @override
  Stream<void> get resize => const Stream<void>.empty();

  Future<void> close() async {
    await _interruptController.close();
    await _hangupController.close();
    await _terminateController.close();
  }
}

FutureOr<void> _cancelSignalSubscription(
  List<String>? lifecycleEvents,
  String event,
  Object? failure,
) {
  lifecycleEvents?.add(event);
  if (failure != null) {
    return Future<void>.error(failure);
  }
}

final class FakeTimer implements Timer {
  FakeTimer({this.cancelFailure, this.lifecycleEvents});

  final Object? cancelFailure;
  final List<String>? lifecycleEvents;
  bool _active = true;

  @override
  bool get isActive => _active;

  @override
  int get tick => 0;

  @override
  void cancel() {
    lifecycleEvents?.add('resize.stop');
    _active = false;
    final failure = cancelFailure;
    if (failure != null) {
      throw failure;
    }
  }
}

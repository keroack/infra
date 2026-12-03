import 'package:dart_tui/dart_tui.dart';

import 'view.dart';

const String projectTitle = '__PROJECT_TITLE__';

enum CounterStatus { ready, increased, decreased, reset }

enum ExitIntent { none, normal, interrupt }

final class CounterState {
  const CounterState({
    required this.count,
    required this.width,
    required this.height,
    required this.status,
    required this.exitIntent,
  });

  factory CounterState.initial({required int width, required int height}) {
    return CounterState(
      count: 0,
      width: width.clamp(1, 10000),
      height: height.clamp(1, 10000),
      status: CounterStatus.ready,
      exitIntent: ExitIntent.none,
    );
  }

  final int count;
  final int width;
  final int height;
  final CounterStatus status;
  final ExitIntent exitIntent;

  @override
  bool operator ==(Object other) =>
      other is CounterState &&
      other.count == count &&
      other.width == width &&
      other.height == height &&
      other.status == status &&
      other.exitIntent == exitIntent;

  @override
  int get hashCode => Object.hash(count, width, height, status, exitIntent);
}

sealed class CounterAction {
  const CounterAction();
}

final class IncrementCounter extends CounterAction {
  const IncrementCounter();
}

final class DecrementCounter extends CounterAction {
  const DecrementCounter();
}

final class ResetCounter extends CounterAction {
  const ResetCounter();
}

final class ResizeTerminal extends CounterAction {
  const ResizeTerminal(this.width, this.height);

  final int width;
  final int height;
}

final class QuitNormally extends CounterAction {
  const QuitNormally();
}

final class InterruptApplication extends CounterAction {
  const InterruptApplication();
}

CounterState reduceCounter(CounterState state, CounterAction action) {
  return switch (action) {
    IncrementCounter() => CounterState(
      count: state.count + 1,
      width: state.width,
      height: state.height,
      status: CounterStatus.increased,
      exitIntent: state.exitIntent,
    ),
    DecrementCounter() => CounterState(
      count: state.count - 1,
      width: state.width,
      height: state.height,
      status: CounterStatus.decreased,
      exitIntent: state.exitIntent,
    ),
    ResetCounter() => CounterState(
      count: 0,
      width: state.width,
      height: state.height,
      status: CounterStatus.reset,
      exitIntent: state.exitIntent,
    ),
    ResizeTerminal(:final width, :final height) => CounterState(
      count: state.count,
      width: width.clamp(1, 10000),
      height: height.clamp(1, 10000),
      status: state.status,
      exitIntent: state.exitIntent,
    ),
    QuitNormally() => CounterState(
      count: state.count,
      width: state.width,
      height: state.height,
      status: state.status,
      exitIntent: ExitIntent.normal,
    ),
    InterruptApplication() => CounterState(
      count: state.count,
      width: state.width,
      height: state.height,
      status: state.status,
      exitIntent: ExitIntent.interrupt,
    ),
  };
}

final class CounterTuiModel extends Model {
  CounterTuiModel(this.state);

  final CounterState state;

  @override
  (Model, Cmd?) update(Msg msg) {
    final action = actionForMessage(msg);
    if (action == null) {
      return (this, null);
    }
    final nextState = reduceCounter(state, action);
    final command = nextState.exitIntent == ExitIntent.none ? null : quit;
    return (CounterTuiModel(nextState), command);
  }

  @override
  View view() => View(content: renderCounter(state), windowTitle: projectTitle);
}

CounterAction? actionForMessage(Msg msg) {
  if (msg case WindowSizeMsg(:final width, :final height)) {
    return ResizeTerminal(width, height);
  }
  if (msg is! KeyPressMsg) {
    return null;
  }
  return switch (msg.key) {
    'up' || 'right' || '+' || 'shift++' => const IncrementCounter(),
    'down' || 'left' || '-' => const DecrementCounter(),
    'r' || 'R' || 'shift+r' => const ResetCounter(),
    'q' || 'Q' || 'shift+q' => const QuitNormally(),
    'ctrl+c' => const InterruptApplication(),
    _ => null,
  };
}

enum CounterStatus { ready, increased, decreased, reset, restored }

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

final class RestoreCounter extends CounterAction {
  const RestoreCounter(this.value);

  final int value;
}

final class CounterState {
  const CounterState({this.value = 0, this.status = CounterStatus.ready});

  final int value;
  final CounterStatus status;

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is CounterState && value == other.value && status == other.status;

  @override
  int get hashCode => Object.hash(value, status);
}

CounterState reduceCounter(CounterState state, CounterAction action) => switch (action) {
  IncrementCounter() => CounterState(value: state.value + 1, status: CounterStatus.increased),
  DecrementCounter() => CounterState(value: state.value - 1, status: CounterStatus.decreased),
  ResetCounter() => const CounterState(status: CounterStatus.reset),
  RestoreCounter(:final value) => CounterState(value: value, status: CounterStatus.restored),
};

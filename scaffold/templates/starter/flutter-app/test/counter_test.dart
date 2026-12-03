import 'package:__PACKAGE_NAME__/src/counter/counter.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('counter reducer returns immutable transitions', () {
    const initial = CounterState();

    final increased = reduceCounter(initial, const IncrementCounter());
    final decreased = reduceCounter(increased, const DecrementCounter());
    final reset = reduceCounter(increased, const ResetCounter());
    final restored = reduceCounter(initial, const RestoreCounter(7));

    expect(initial, const CounterState());
    expect(increased, const CounterState(value: 1, status: CounterStatus.increased));
    expect(decreased, const CounterState(status: CounterStatus.decreased));
    expect(reset, const CounterState(status: CounterStatus.reset));
    expect(restored, const CounterState(value: 7, status: CounterStatus.restored));
  });
}

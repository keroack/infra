import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'counter.dart';

final counterProvider = NotifierProvider<CounterController, CounterState>(
  CounterController.new,
  isAutoDispose: true,
  name: 'counterProvider',
);

final class CounterController extends Notifier<CounterState> {
  @override
  CounterState build() => const CounterState();

  void dispatch(CounterAction action) {
    state = reduceCounter(state, action);
  }
}

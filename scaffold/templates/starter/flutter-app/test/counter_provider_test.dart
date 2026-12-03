import 'package:__PACKAGE_NAME__/src/counter/counter.dart';
import 'package:__PACKAGE_NAME__/src/counter/counter_provider.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('manual provider owns transitions and auto-disposes', () async {
    final observer = _DisposalObserver();
    final container = ProviderContainer(observers: [observer]);
    final subscription = container.listen(
      counterProvider,
      (previous, next) {},
      fireImmediately: true,
    );

    container.read(counterProvider.notifier).dispatch(const IncrementCounter());
    expect(
      container.read(counterProvider),
      const CounterState(value: 1, status: CounterStatus.increased),
    );

    subscription.close();
    await container.pump();

    expect(observer.disposedProviders, contains(counterProvider));
    container.dispose();
  });
}

final class _DisposalObserver extends ProviderObserver {
  final List<Object?> disposedProviders = [];

  @override
  void didDisposeProvider(ProviderObserverContext context) {
    disposedProviders.add(context.provider);
  }
}

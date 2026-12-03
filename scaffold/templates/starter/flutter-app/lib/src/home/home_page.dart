import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../l10n/app_localizations.dart';
import '../counter/counter.dart';
import '../counter/counter_provider.dart';

final class HomePage extends ConsumerStatefulWidget {
  const HomePage({super.key});

  @override
  ConsumerState<HomePage> createState() => _HomePageState();
}

final class _HomePageState extends ConsumerState<HomePage> {
  final FocusNode _focusNode = FocusNode(debugLabel: 'homeKeyboardFocus');

  void _dispatch(WidgetRef ref, CounterAction action) {
    ref.read(counterProvider.notifier).dispatch(action);
  }

  KeyEventResult _handleKeyEvent(WidgetRef ref, KeyEvent event) {
    if (event is! KeyDownEvent && event is! KeyRepeatEvent) {
      return KeyEventResult.ignored;
    }
    final action = switch (event.logicalKey) {
      LogicalKeyboardKey.arrowUp ||
      LogicalKeyboardKey.add ||
      LogicalKeyboardKey.equal => const IncrementCounter(),
      LogicalKeyboardKey.arrowDown || LogicalKeyboardKey.minus => const DecrementCounter(),
      _ => null,
    };
    if (action == null) {
      return KeyEventResult.ignored;
    }
    _dispatch(ref, action);
    return KeyEventResult.handled;
  }

  String _statusLabel(AppLocalizations localizations, CounterStatus status) {
    return switch (status) {
      CounterStatus.ready => localizations.counterStatusReady,
      CounterStatus.increased => localizations.counterStatusIncreased,
      CounterStatus.decreased => localizations.counterStatusDecreased,
      CounterStatus.reset => localizations.counterStatusReset,
      CounterStatus.restored => localizations.counterStatusRestored,
    };
  }

  @override
  void dispose() {
    _focusNode.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final localizations = AppLocalizations.of(context);
    final counter = ref.watch(counterProvider);
    return ListView(
      key: const Key('homeContent'),
      restorationId: 'home-scroll',
      padding: const EdgeInsets.all(24),
      children: [
        Focus(
          key: const Key('homeKeyboardFocus'),
          focusNode: _focusNode,
          autofocus: true,
          onKeyEvent: (_, event) => _handleKeyEvent(ref, event),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Text(localizations.homeHeading, style: Theme.of(context).textTheme.headlineMedium),
              const SizedBox(height: 8),
              Text(localizations.homeIntroduction),
              const SizedBox(height: 24),
              Card(
                child: Padding(
                  padding: const EdgeInsets.all(24),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      Text(
                        localizations.counterHeading,
                        style: Theme.of(context).textTheme.titleLarge,
                      ),
                      const SizedBox(height: 16),
                      Semantics(
                        key: const Key('counterSemantics'),
                        container: true,
                        liveRegion: true,
                        label: localizations.counterSemanticsLabel(counter.value),
                        child: ExcludeSemantics(
                          child: Text(
                            localizations.counterValue(counter.value),
                            key: const Key('counterValue'),
                            style: Theme.of(context).textTheme.displaySmall,
                            textAlign: TextAlign.center,
                          ),
                        ),
                      ),
                      const SizedBox(height: 8),
                      Text(
                        _statusLabel(localizations, counter.status),
                        key: const Key('counterStatus'),
                        textAlign: TextAlign.center,
                      ),
                      const SizedBox(height: 24),
                      Wrap(
                        alignment: WrapAlignment.center,
                        crossAxisAlignment: WrapCrossAlignment.center,
                        spacing: 12,
                        runSpacing: 12,
                        children: [
                          IconButton.filledTonal(
                            key: const Key('decrementCounter'),
                            tooltip: localizations.decrementTooltip,
                            onPressed: () {
                              _dispatch(ref, const DecrementCounter());
                            },
                            icon: const Icon(Icons.remove),
                          ),
                          FilledButton.tonalIcon(
                            key: const Key('resetCounter'),
                            onPressed: () {
                              _dispatch(ref, const ResetCounter());
                            },
                            icon: const Icon(Icons.refresh),
                            label: Text(localizations.resetButtonLabel),
                          ),
                          IconButton.filled(
                            key: const Key('incrementCounter'),
                            tooltip: localizations.incrementTooltip,
                            onPressed: () {
                              _dispatch(ref, const IncrementCounter());
                            },
                            icon: const Icon(Icons.add),
                          ),
                        ],
                      ),
                      const SizedBox(height: 16),
                      Text(localizations.counterKeyboardHelp, textAlign: TextAlign.center),
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ],
    );
  }
}

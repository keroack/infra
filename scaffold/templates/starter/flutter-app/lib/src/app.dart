import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../l10n/app_localizations.dart';
import 'counter/counter.dart';
import 'counter/counter_provider.dart';
import 'navigation/app_router.dart';
import 'theme/app_theme.dart';

typedef AppRouterFactory = GoRouter Function();

final class ProjectApp extends StatefulWidget {
  const ProjectApp({super.key, this.routerFactory = createAppRouter});

  final AppRouterFactory routerFactory;

  @override
  State<ProjectApp> createState() => _ProjectAppState();
}

final class _ProjectAppState extends State<ProjectApp> {
  late final GoRouter _router;

  @override
  void initState() {
    super.initState();
    _router = widget.routerFactory();
  }

  @override
  void dispose() {
    _router.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return MaterialApp.router(
      restorationScopeId: 'application',
      onGenerateTitle: (context) => AppLocalizations.of(context).appTitle,
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      theme: AppTheme.light,
      darkTheme: AppTheme.dark,
      highContrastTheme: AppTheme.highContrastLight,
      highContrastDarkTheme: AppTheme.highContrastDark,
      routerConfig: _router,
      builder: (context, child) {
        return _CounterRestorationHost(child: child ?? const SizedBox.shrink());
      },
    );
  }
}

final class _CounterRestorationHost extends ConsumerStatefulWidget {
  const _CounterRestorationHost({required this.child});

  final Widget child;

  @override
  ConsumerState<_CounterRestorationHost> createState() => _CounterRestorationHostState();
}

final class _CounterRestorationHostState extends ConsumerState<_CounterRestorationHost>
    with RestorationMixin {
  final RestorableInt _restoredCount = RestorableInt(0);
  ProviderSubscription<CounterState>? _counterSubscription;

  @override
  String get restorationId => 'counter-state';

  @override
  void restoreState(RestorationBucket? oldBucket, bool initialRestore) {
    registerForRestoration(_restoredCount, 'value');
    final controller = ref.read(counterProvider.notifier);
    _counterSubscription ??= ref.listenManual(counterProvider, (previous, next) {
      if (_restoredCount.value != next.value) {
        _restoredCount.value = next.value;
      }
    });
    final current = ref.read(counterProvider);
    if (current.value != _restoredCount.value) {
      final restoredCount = _restoredCount.value;
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (!mounted || ref.read(counterProvider).value == restoredCount) {
          return;
        }
        controller.dispatch(RestoreCounter(restoredCount));
      });
    }
  }

  @override
  void dispose() {
    _counterSubscription?.close();
    _restoredCount.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => widget.child;
}

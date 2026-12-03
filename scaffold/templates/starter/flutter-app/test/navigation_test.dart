import 'package:__PACKAGE_NAME__/src/app.dart';
import 'package:__PACKAGE_NAME__/src/navigation/app_router.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';

const _projectTitle = '__PROJECT_TITLE__';

void main() {
  testWidgets('opens the named about route, returns home, and disposes its router', (tester) async {
    late final GoRouter router;
    await _pumpRouter(tester, () => router = createAppRouter(initialLocation: AppRoutePath.about));

    expect(router.namedLocation(AppRoute.home.name), AppRoutePath.home);
    expect(router.namedLocation(AppRoute.about.name), AppRoutePath.about);
    expect(find.text('About $_projectTitle'), findsOneWidget);
    expect(find.byKey(const Key('wideNavigation')), findsOneWidget);

    await tester.tap(find.byKey(const Key('aboutReturnHome')));
    await tester.pumpAndSettle();
    expect(find.text('Welcome to $_projectTitle'), findsOneWidget);

    final routeInformationProvider = router.routeInformationProvider;
    await tester.pumpWidget(const SizedBox.shrink());
    expect(() => routeInformationProvider.addListener(() {}), throwsFlutterError);
  });

  testWidgets('recovers from an unknown localized location', (tester) async {
    await _pumpRouter(tester, () => createAppRouter(initialLocation: '/missing'));

    expect(find.text('Page not found'), findsOneWidget);
    expect(find.text('The location “/missing” is not available.'), findsOneWidget);

    await tester.tap(find.byKey(const Key('unknownReturnHome')));
    await tester.pumpAndSettle();
    expect(find.text('Welcome to $_projectTitle'), findsOneWidget);
  });
}

Future<void> _pumpRouter(WidgetTester tester, AppRouterFactory routerFactory) async {
  tester.view.devicePixelRatio = 1;
  tester.view.physicalSize = const Size(800, 800);
  addTearDown(tester.view.resetDevicePixelRatio);
  addTearDown(tester.view.resetPhysicalSize);
  await tester.pumpWidget(ProviderScope(child: ProjectApp(routerFactory: routerFactory)));
  await tester.pumpAndSettle();
}

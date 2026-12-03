import 'package:__PACKAGE_NAME__/src/app.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

const _packageName = '__PACKAGE_NAME__';
const _projectTitle = '__PROJECT_TITLE__';
const _expectWebTestRuntime = bool.fromEnvironment('KEROACK_EXPECT_WEB_TEST_RUNTIME');

void main() {
  testWidgets('home interaction isolates hidden compact-navigation focus', (tester) async {
    await _setSurfaceSize(tester, const Size(599, 800));
    await _pumpApp(tester);

    expect(find.text('No steps yet'), findsOneWidget);
    expect(find.text('Ready'), findsOneWidget);

    final homeFocusWidget = tester.widget<Focus>(find.byKey(const Key('homeKeyboardFocus')));
    final homeFocus = homeFocusWidget.focusNode!;
    expect(homeFocusWidget.autofocus, isTrue);
    expect(homeFocus.hasFocus, isTrue);
    await tester.sendKeyEvent(LogicalKeyboardKey.equal);
    await tester.pump();
    expect(find.text('1 step'), findsOneWidget);
    expect(find.text('Increased'), findsOneWidget);

    await tester.tap(find.text('About'));
    await tester.pumpAndSettle();
    expect(find.text('About $_projectTitle'), findsOneWidget);
    expect(homeFocus.hasFocus, isFalse);
    expect(find.text('Package'), findsOneWidget);
    expect(find.text(_packageName), findsOneWidget);
    expect(find.text('Platform'), findsOneWidget);
    expect(find.text(kIsWeb ? 'Web' : _currentPlatformName()), findsOneWidget);

    await tester.sendKeyEvent(LogicalKeyboardKey.equal);
    await tester.tap(find.text('Home'));
    await tester.pumpAndSettle();
    expect(find.text('1 step'), findsOneWidget);
    expect(
      tester.widget<Focus>(find.byKey(const Key('homeKeyboardFocus'))).focusNode,
      same(homeFocus),
    );
    expect(homeFocus.hasFocus, isTrue);

    await tester.sendKeyEvent(LogicalKeyboardKey.equal);
    await tester.pump();
    expect(find.text('2 steps'), findsOneWidget);

    await tester.tap(find.byKey(const Key('incrementCounter')));
    await tester.pump();
    expect(find.text('3 steps'), findsOneWidget);
    expect(find.text('Increased'), findsOneWidget);

    await tester.tap(find.byKey(const Key('decrementCounter')));
    await tester.pump();
    expect(find.text('2 steps'), findsOneWidget);
    expect(find.text('Decreased'), findsOneWidget);

    await tester.tap(find.byKey(const Key('resetCounter')));
    await tester.pump();
    expect(find.text('No steps yet'), findsOneWidget);
    expect(tester.widget<Text>(find.byKey(const Key('counterStatus'))).data, 'Reset');
  });

  for (final testCase in [
    (width: 599.0, wide: false),
    (width: 600.0, wide: true),
    (width: 1440.0, wide: true),
  ]) {
    testWidgets('uses ${testCase.wide ? 'wide' : 'compact'} navigation at '
        '${testCase.width.toInt()} pixels', (tester) async {
      await _setSurfaceSize(tester, Size(testCase.width, 900));
      await _pumpApp(tester);

      expect(
        find.byKey(const Key('wideNavigation')),
        testCase.wide ? findsOneWidget : findsNothing,
      );
      expect(
        find.byKey(const Key('compactNavigation')),
        testCase.wide ? findsNothing : findsOneWidget,
      );
      final viewportSize = tester.getSize(find.byKey(const Key('destinationViewport')));
      expect(viewportSize.width, lessThanOrEqualTo(960));
      if (testCase.width == 1440) {
        expect(viewportSize.width, 960);
      }
      expect(tester.takeException(), isNull);
    });
  }

  testWidgets('supports scaled text and counter semantics', (tester) async {
    await _setSurfaceSize(tester, const Size(320, 900));
    tester.platformDispatcher.textScaleFactorTestValue = 2;
    addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    final semantics = tester.ensureSemantics();
    try {
      await _pumpApp(tester);

      expect(find.byKey(const Key('wideNavigation')), findsNothing);
      expect(find.byKey(const Key('compactNavigation')), findsOneWidget);
      final viewportSize = tester.getSize(find.byKey(const Key('destinationViewport')));
      expect(viewportSize.width, lessThanOrEqualTo(960));
      expect(find.text('No steps yet'), findsOneWidget);
      final counterSemantics = tester.getSemantics(find.byKey(const Key('counterSemantics')));
      expect(counterSemantics.label, 'Counter value: 0');
      expect(counterSemantics.flagsCollection.isLiveRegion, isTrue);
      expect(tester.takeException(), isNull);
    } finally {
      semantics.dispose();
    }
  });

  testWidgets('exposes localized Material 3 theme variants', (tester) async {
    await _pumpApp(tester);

    final app = tester.widget<MaterialApp>(find.byType(MaterialApp));
    expect(app.supportedLocales, const [Locale('en')]);
    expect(app.theme?.useMaterial3, isTrue);
    expect(app.theme?.brightness, Brightness.light);
    expect(app.darkTheme?.brightness, Brightness.dark);
    expect(app.highContrastTheme?.colorScheme, isNot(app.theme?.colorScheme));
    expect(app.highContrastDarkTheme?.colorScheme, isNot(app.darkTheme?.colorScheme));
    expect(find.text('Welcome to $_projectTitle'), findsOneWidget);
  });

  testWidgets('restores the selected destination and counter state', (tester) async {
    await _setSurfaceSize(tester, const Size(800, 800));
    await _pumpApp(tester);

    await tester.tap(find.byKey(const Key('incrementCounter')));
    await tester.pump();
    await tester.tap(find.text('About'));
    await tester.pumpAndSettle();
    expect(find.text('About $_projectTitle'), findsOneWidget);

    await tester.restartAndRestore();
    expect(find.text('About $_projectTitle'), findsOneWidget);

    await tester.tap(find.text('Home'));
    await tester.pumpAndSettle();
    expect(find.text('1 step'), findsOneWidget);

    final homeFocus = tester.widget<Focus>(find.byKey(const Key('homeKeyboardFocus'))).focusNode!;
    expect(homeFocus.hasFocus, isTrue);
    await tester.sendKeyEvent(LogicalKeyboardKey.equal);
    await tester.pump();
    expect(find.text('2 steps'), findsOneWidget);
  });
}

Future<void> _pumpApp(WidgetTester tester) async {
  expect(kIsWeb, _expectWebTestRuntime);
  await tester.pumpWidget(const ProviderScope(child: ProjectApp()));
  await tester.pump();
}

Future<void> _setSurfaceSize(WidgetTester tester, Size size) async {
  tester.view.devicePixelRatio = 1;
  tester.view.physicalSize = size;
  addTearDown(tester.view.resetDevicePixelRatio);
  addTearDown(tester.view.resetPhysicalSize);
}

String _currentPlatformName() {
  return switch (defaultTargetPlatform) {
    TargetPlatform.android => 'Android',
    TargetPlatform.fuchsia => 'Fuchsia',
    TargetPlatform.iOS => 'iOS',
    TargetPlatform.linux => 'Linux',
    TargetPlatform.macOS => 'macOS',
    TargetPlatform.windows => 'Windows',
  };
}

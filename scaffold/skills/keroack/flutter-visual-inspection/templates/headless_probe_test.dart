// Headless visual probe: renders real widgets to a PNG through the Flutter
// test binding, with no display server, window, or GPU involved.
//
// Use it when the live lane is unavailable (no DISPLAY, CI, SSH) or when you
// need a widget pinned to an exact size, locale, theme, and clock.
//
// Run it without copying it into test/ so the suite stays untouched:
//
//   PROBE_OUT=/tmp/probe.png flutter test /abs/path/to/headless_probe_test.dart
//
// This is a diagnostic, not a behavior test. Delete it when the diagnosis is
// done, or promote it to a reviewed golden under test/ if the visual contract
// is worth locking.

import 'dart:io';
import 'dart:typed_data';
import 'dart:ui' as ui;

import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

// TODO(agent): import the widget under inspection, for example:
// import 'package:your_app/src/home/summary_card.dart';

/// Registers a real text font with the test binding.
///
/// The test binding ships a font with no glyphs, so every string renders as
/// placeholder boxes until a real font is loaded. Without this, a probe can
/// only be trusted for geometry, never for text.
Future<void> loadProbeFonts() async {
  final candidates = <String>[
    if (Platform.environment['PROBE_FONT'] case final String override) override,
    if (Platform.environment['FLUTTER_ROOT'] case final String root) ...[
      '$root/engine/src/flutter/txt/third_party/fonts/Roboto-Regular.ttf',
      '$root/bin/cache/artifacts/engine/common/flutter_patched_sdk/Roboto-Regular.ttf',
    ],
    '/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf',
    '/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf',
    '/System/Library/Fonts/Supplemental/Arial.ttf',
    'C:/Windows/Fonts/arial.ttf',
  ];

  for (final path in candidates) {
    final file = File(path);
    if (!file.existsSync()) {
      continue;
    }
    final bytes = ByteData.view(Uint8List.fromList(file.readAsBytesSync()).buffer);
    // Material text styles resolve through both family names.
    for (final family in const <String>['Roboto', 'packages/flutter/Roboto']) {
      await (FontLoader(family)..addFont(Future<ByteData>.value(bytes))).load();
    }
    stdout.writeln('probe: loaded font $path');
    return;
  }
  stdout.writeln('probe: no real font found; text will render as placeholder boxes');
}

/// Writes the pixels beneath [finder] to [path].
///
/// The capture runs inside [WidgetTester.runAsync] because `toImage` completes
/// on a real engine callback; under the test binding's fake async it would
/// never resolve and the test would hang until it times out.
Future<void> capture(
  WidgetTester tester,
  Finder finder,
  String path, {
  double pixelRatio = 3.0,
}) async {
  final boundary = tester.renderObject<RenderRepaintBoundary>(finder);
  await tester.runAsync(() async {
    final ui.Image image = await boundary.toImage(pixelRatio: pixelRatio);
    final ByteData? png = await image.toByteData(format: ui.ImageByteFormat.png);
    image.dispose();
    if (png == null) {
      throw StateError('probe: encoding produced no bytes');
    }
    File(path)
      ..createSync(recursive: true)
      ..writeAsBytesSync(png.buffer.asUint8List());
    stdout.writeln('probe: wrote $path (${png.lengthInBytes} bytes)');
  });
}

void main() {
  const probeKey = Key('probe');

  testWidgets('visual probe', (tester) async {
    await loadProbeFonts();

    // Pin every input a rendered pixel depends on.
    final now = DateTime.utc(2026, 1, 1, 12);
    const surface = Size(400, 200);
    await tester.binding.setSurfaceSize(surface);
    addTearDown(() => tester.binding.setSurfaceSize(null));

    await tester.pumpWidget(
      MaterialApp(
        debugShowCheckedModeBanner: false,
        theme: ThemeData(useMaterial3: true, brightness: Brightness.light),
        locale: const Locale('en'),
        home: Center(
          child: RepaintBoundary(
            key: probeKey,
            child: SizedBox(
              // TODO(agent): set the constraints the real parent imposes.
              width: 320,
              height: 120,
              // TODO(agent): replace with the widget under inspection.
              child: Placeholder(color: Colors.blue, child: Text('probe $now')),
            ),
          ),
        ),
      ),
    );
    await tester.pump();

    // A probe that deliberately reproduces an overflow must consume the layout
    // exception, or the test fails before it can write the image.
    if (tester.takeException() case final Object thrown) {
      stdout.writeln('probe: layout exception -> $thrown');
    }

    await capture(
      tester,
      find.byKey(probeKey),
      Platform.environment['PROBE_OUT'] ?? 'probe.png',
    );
  });
}

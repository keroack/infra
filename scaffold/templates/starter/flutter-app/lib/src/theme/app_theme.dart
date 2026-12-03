import 'package:flutter/material.dart';

abstract final class AppTheme {
  static const Color seedColor = Color(0xFF365E8D);

  static final ThemeData light = _create(Brightness.light);
  static final ThemeData dark = _create(Brightness.dark);
  static final ThemeData highContrastLight = _create(Brightness.light, contrastLevel: 1);
  static final ThemeData highContrastDark = _create(Brightness.dark, contrastLevel: 1);

  static ThemeData _create(Brightness brightness, {double contrastLevel = 0}) {
    final colorScheme = ColorScheme.fromSeed(
      seedColor: seedColor,
      brightness: brightness,
      contrastLevel: contrastLevel,
    );
    return ThemeData(
      colorScheme: colorScheme,
      useMaterial3: true,
      visualDensity: VisualDensity.adaptivePlatformDensity,
    );
  }
}

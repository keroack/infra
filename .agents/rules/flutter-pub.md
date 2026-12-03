---
description: Apply Flutter Pub and manifest conventions to pubspec, l10n, and build files.
trigger: glob
globs: "**/pubspec.yaml, **/pubspec.lock, **/analysis_options.yaml, **/build.yaml, **/l10n.yaml, **/*.arb"
paths:
  - "**/pubspec.yaml"
  - "**/pubspec.lock"
  - "**/analysis_options.yaml"
  - "**/build.yaml"
  - "**/l10n.yaml"
  - "**/*.arb"
---

# Flutter Pub conventions

Apply to Flutter manifests, locks, and localization files (`pubspec.yaml`,
`pubspec.lock`, `analysis_options.yaml`, `build.yaml`, `l10n.yaml`, and `*.arb`).

- Verified repository pins always take precedence. For unpinned greenfield
  Flutter work, use Flutter 3.47 and language version 3.13; do not mix it
  with a separately selected Dart SDK.
- A dependency change is a mutation: `flutter pub get`, keep the lockfile.
  `flutter pub get --enforce-lockfile` verifies. Without `--no-pub`,
  `flutter analyze` and `flutter test` mutate via `pub get`. There is no
  `flutter format`; the Dart base owns formatting.

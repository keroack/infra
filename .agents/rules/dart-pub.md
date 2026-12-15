---
description: Apply Pub and manifest conventions to pubspec, analysis_options, and build.yaml.
trigger: glob
globs: "**/pubspec.yaml, **/pubspec.lock, **/analysis_options.yaml, **/build.yaml"
paths:
  - "**/pubspec.yaml"
  - "**/pubspec.lock"
  - "**/analysis_options.yaml"
  - "**/build.yaml"
---

# Pub and manifest conventions

Apply to `pubspec.yaml`, `pubspec.lock`, `analysis_options.yaml`, and
`build.yaml`.

- Verified repository pins win. For new projects without a pin, use Dart 3.14
  with language version 3.14. Do not enable experiments to bypass this baseline.
- Manifests (`pubspec.yaml`, `analysis_options.yaml`, `build.yaml`) are
  source; `pubspec.lock` is generated. `dart pub get` mutates; keep the
  lockfile change. `dart pub get --enforce-lockfile` verifies; it fails
  when they disagree instead of resolving them.

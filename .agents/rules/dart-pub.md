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

- Verified repository pins win. Unpinned greenfield Dart: SDK 3.13
  (language 3.13). Do not enable experiments to bypass the selected baseline.
- Manifests (`pubspec.yaml`, `analysis_options.yaml`, `build.yaml`) are
  source; `pubspec.lock` is generated. `dart pub get` mutates; keep the
  lockfile change. `dart pub get --enforce-lockfile` verifies; it fails
  when they disagree instead of resolving them.

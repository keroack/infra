---
description: Apply Flutter addendum conventions to Flutter application work.
trigger: glob
globs: "**/*.dart, **/android/**/*.kt, **/ios/**/*.swift, **/linux/**/*.cc, **/macos/**/*.swift, **/windows/**/*.cpp"
paths:
  - "**/*.dart"
  - "**/android/**/*.kt"
  - "**/ios/**/*.swift"
  - "**/linux/**/*.cc"
  - "**/macos/**/*.swift"
  - "**/windows/**/*.cpp"
---

# Flutter addendum

Apply only for Flutter work: the task creates Flutter, repository guidance
identifies Flutter, or the owning `pubspec.yaml` declares `sdk: flutter` or
`environment: flutter:`. The `**/*.dart` glob also matches dart-tui; skip
pure Dart. Flutter work also follows the Dart base.

- After an asynchronous gap, check the exact object about to be used:
  `context.mounted` protects that `BuildContext`; `State.mounted` protects
  `setState` and the `State` object's context. Neither check cancels work or
  proves a late result still belongs to the latest request. Cancel or
  generation-token stale completions before changing state or navigation.
- Named routes are supported, not deprecated. `MaterialApp.routes`,
  `onGenerateRoute`, and `Navigator.pushNamed` names are not routing-package
  names; do not treat one API as the other.

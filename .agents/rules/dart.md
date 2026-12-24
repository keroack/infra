---
description: Apply Dart conventions to governed Dart and Flutter code.
trigger: glob
globs: "**/*.dart"
paths:
  - "**/*.dart"
---

# Dart conventions

This is the Dart-only base for governed Dart and Flutter work. Apply the
Flutter addendum only when its applicability gate is satisfied.

- `Future.timeout` stops waiting; it does not cancel the source. Use a
  cancellable API, or reject late results with a generation token.
- One owner for terminal init, input, render, resize, and teardown.
  Restore raw mode, cursor, and alternate screen on every exit path.
- Never edit generated Dart by hand. Change schema or annotations, run the
  declared generator, and keep output only when policy tracks it. Let
  `dart format` own layout.
- Give the Dart MCP server the package's own folder as its root, such as
  `clients/gui`, never the repository's. In a new worktree, get the package's
  dependencies first.

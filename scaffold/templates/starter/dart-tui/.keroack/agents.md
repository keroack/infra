## Repository map

- `bin/__PACKAGE_NAME__.dart`: the entry point.
- `lib/src/counter.dart`: the immutable state and reducer.
- `lib/src/view.dart`: a pure, width-bounded renderer.
- `lib/src/application.dart`: command-line validation, signal-to-status mapping, and the
  single `dart_tui.Program` lifecycle.
- `test/`: the tests; bare `dart test` runs the light ones.
- `docs/terminal-smoke.md`: the representative terminal checks before a release.
- `third_party/`: pinned submodules, Infra at `third_party/keroack/infra`.

## Runtime contracts

- Handle `--help` before operating-system and TTY checks. Do not call `exit()`.
- `dart_tui.Program` owns raw-mode, cursor, alternate-screen, and remaining
  Win32 input flags. `TuiApplication` owns resize delivery and the line/echo
  snapshot. After the program returns, restore input then dispose subscriptions.
- Poll terminal dimensions only on Windows. Do not add a ConPTY dependency
  without an explicit requirement.
- Preserve the exit statuses documented in `README.md`. Keep Unix PTY tests
  responsible for every child process and file descriptor they create.

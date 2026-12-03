## Repository map

- `lib/src/counter/`: the immutable package-neutral model and manual Riverpod provider.
- `lib/src/navigation/`: the `go_router` route table and the responsive stateful shell.
- `lib/l10n/`: English ARB resources, the only user-visible copy.
- `lib/src/theme/`: visual tokens.
- `test/`: the tests; bare `flutter test --no-pub` runs the light ones.

<!-- __IF_PLATFORM_ANDROID__ -->

- `android/`: the Android runner.

<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_IOS__ -->

- `ios/`: the iOS runner.

<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_LINUX__ -->

- `linux/`: the Linux runner.

<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_MACOS__ -->

- `macos/`: the macOS runner.

<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_WEB__ -->

- `web/`: the Web entry page and manifest.

<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_WINDOWS__ -->

- `windows/`: the Windows runner.

<!-- __END_PLATFORM__ -->

- `third_party/`: pinned submodules, Infra at `third_party/keroack/infra`.

## Runtime contracts

- Keep counter decisions free of Flutter and Riverpod types. Use manual
  providers only; do not add annotations, code generation, or a custom lint
  stack without an explicit requirement.
- Do not replace the central `go_router` table, restoration IDs, or localized
  unknown-location recovery without an explicit requirement.
- Generated localization and native plugin-registrant files remain untracked.
- Signing, provisioning, stores, installers, notarization, and deployment are
  outside this starter.

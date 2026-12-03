Run `bash setup.sh development` once before relying on linked rules, skills or hooks: it
provisions the project's tools, then validates the exact Flutter version, the adjacent bundled
Dart command and the required regular, non-symlinked inputs, and checks both dependency locks
semantically before changing the project.

`flutter pub get --enforce-lockfile` verifies. Run `flutter gen-l10n` before format, analysis,
test, and build. Without `--no-pub`, `flutter analyze` and `flutter test` mutate via `pub get`.
Bare `flutter test --no-pub` runs light tests; a tag, declared in `dart_test.yaml`, names a
test's other mode (`contract`, `heavy`, `host`, `e2e`, `billable` or `quarantine`), and
`--run-skipped --tags heavy` runs heavy ones. A light test writes nothing but its temporary
directory, which its lane refuses otherwise: tag such a test heavy. Native skip overrides are
not spending authorization. Import `test/support/billable.dart` and call
`requireBillableTestsEnabled()` immediately before every billable operation, including setup and
teardown; billable tests also need `--dart-define=KEROACK_BILLABLE_TESTS=1` on that invocation
(VM or Chrome), where the user granted them.

Native here: `sealed` classes with switch expressions carry variants, as `counter.dart` does;
Riverpod providers hold state and `go_router` owns routes; `flutter gen-l10n` regenerates the
localizations, which no cache keeps. The analyzer fails a `default:` in a switch over an enum
(`no_default_cases`); it does not see a `_` pattern, so name each variant.

When the project selects the Web, run the guarded Chrome command on Ubuntu. At Flutter 3.47,
the prescribed `--platform chrome` backend is deprecated and its Windows CanvasKit path can
hang. The ordinary `-d/--device-id chrome` selector does not select that backend for widget
tests and can leave them on the VM, producing a false green. Flutter
[issue #162798](https://github.com/flutter/flutter/issues/162798) documents the Windows
Chrome-test hang. Recheck only for an intentional Flutter upgrade or changed official
guidance.

The generated `Project checks` aggregate requires `Quality` and one `Build (Platform)` lane for
each selected platform; making it a branch-protection requirement is a separate
repository-settings write. Release builds prove compilation only.

It builds for {platforms}.

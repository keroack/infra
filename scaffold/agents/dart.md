Run `bash setup.sh development` once before relying on linked rules, skills or hooks: it
provisions the project's tools, then validates the exact Dart command and the required
regular, non-symlinked inputs and checks both dependency locks semantically before changing
the project.

`dart pub get --enforce-lockfile` verifies; it does not resolve disagreements. Bare `dart test`
runs light tests; a tag, declared in `dart_test.yaml`, names a test's other mode (`contract`,
`heavy`, `host`, `e2e`, `billable` or `quarantine`), and `--run-skipped --tags heavy` runs heavy
ones. A light test writes nothing but its temporary directory, which its lane refuses otherwise:
tag such a test heavy. Native skip overrides are not spending authorization. Import
`test/support/billable.dart` and call `requireBillableTestsEnabled()` immediately before every
billable operation, including setup and teardown; billable tests run only with
`KEROACK_BILLABLE_TESTS=1`, where the user granted them.

Native here: `sealed` classes with switch expressions carry variants, as `counter.dart` does. The
analyzer fails a `default:` in a switch over an enum (`no_default_cases`); it does not see a `_`
pattern, so name each variant.

PTY lifecycle tests cover Linux and macOS. Follow `docs/terminal-smoke.md` for representative
terminal checks before release: native compilation and `--help` do not replace them. The
generated `Project checks` aggregate requires `Quality` and each `Build (Platform)` lane;
making it a branch-protection requirement is a separate repository-settings write.

It builds for {platforms}.

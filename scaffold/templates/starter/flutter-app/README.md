<!-- prettier-ignore -->
# __PROJECT_TITLE__

<!-- prettier-ignore -->
__PROJECT_TITLE__ is a Material 3 Flutter application for
the selected platforms: `__PROJECT_PLATFORMS__`. It is source-visible proprietary software, not open
source. See `LICENSE` for the governing terms.

The canonical platform selection is stored in `.keroack/project.toml`. Setup
and CI read that selection. Scaffold reruns preserve it; changing targets
later requires manual project changes.

## Development

Install Git and Bash 5+ first; on Windows install full Git for Windows, with
real symlink support (Developer Mode or an elevated account, `core.symlinks=true`)
enabled before checkout. Initialize the immutable Infra checkout, then provision
and initialize the locked development environment:

```bash
git submodule update --init --recursive
bash setup.sh development --elevation ask
```

The catalog declares supported native hosts and capability gaps. Choose
`--elevation never` to reject required host escalation.
Setup uses one managed version per user: another consumer's Infra pin can
upgrade or downgrade that shared toolchain.

`third_party/keroack/infra/provision/packages.sh plan|verify --capability NAME`
shows what installing a tool would do, or checks it without installing;
`setup.sh install` provisions the plan's capabilities, or an explicit selection.
On Windows every task, first use and `development` included, runs through
`setup.ps1`: the bootstrap discovers full Git for Windows, installs it for this
user through WinGet when it is missing, or stops with the manual
<https://gitforwindows.org> prerequisite when WinGet is absent, then hands the
task to the adjacent `setup.sh` in that Git's Bash. These commands require the
exact unpatched Infra pin and never synchronize submodules implicitly. Help
works offline.
See [provisioning](third_party/keroack/infra/docs/provisioning.md) for platform,
root, privilege, and recovery contracts.

Open a new shell after the first install so its interactive direnv hook is active.
When provisioning creates the first direnv configuration, it intentionally trusts
every absolute POSIX path; an existing configuration remains authoritative. The
tracked `.envrc` watches `version.txt` and `.venv/pyvenv.cfg`, exports the exact
leading-`v` `PROJECT_VERSION`, and activates this checkout's `.venv` when present.
A missing or invalid version clears the export with a diagnostic while venv
activation continues. Noninteractive commands must use explicit `uv run` or
tool invocations.

Development provisions Flutter 3.47 with bundled Dart 3.13, validates
required regular lock/configuration files, uses exact managed Python for
`uv sync --locked`, runs `flutter pub get --enforce-lockfile`, generates
localization, and installs pre-commit hooks. Lock resolution does not silently
update project pins.

The application pins `flutter_riverpod` 3.4, `go_router` 18.0, and
`intl` 0.20, with `flutter_lints` 6.0 for development. The tracked Pub lock
is the resolved dependency authority.

Run the application on an available target:

```bash
flutter run
```

The starter has Home and About destinations. Home demonstrates an immutable
Dart counter reducer wrapped by a manual Riverpod provider. The shell uses a
bottom navigation bar below 600 logical pixels and a navigation rail at wider
sizes. Counter state and routing participate in Flutter state restoration.

Application kinds register the Dart MCP server (`dart mcp-server`) for Claude,
Codex, Grok, Qwen, Antigravity CLI, and ZCode. The harness starts it when Dart
is on PATH. Do not add a second Dart MCP server, and do not run `npx skills add`
against this tree.

## Architecture

- `lib/src/counter/` owns package-neutral state and transitions plus the manual
  Riverpod owner.
- `lib/src/navigation/` owns the `go_router` route table, the stateful shell,
  and unknown location recovery.
- `lib/src/home/` and `lib/src/about/` own the two destination views.
- `lib/l10n/app_en.arb` is the source for all initial user-visible text.
- `lib/src/theme/` derives light, dark, and high-contrast themes from one seed.

The starter deliberately includes no generated routing, Riverpod annotations,
plugins, networking, persistence, authentication, or speculative data layer.

## Native identity

<!-- __IF_PLATFORM_ANDROID__ -->

Android uses `xyz.keroack.__PACKAGE_NAME__`.
<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_LINUX__ -->

Linux uses `xyz.keroack.__PACKAGE_NAME__` and executable `__PACKAGE_NAME__`.
<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_IOS__ -->

iOS uses `xyz.keroack.__APPLE_BUNDLE_NAME__`, with `.RunnerTests` for tests.
<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_MACOS__ -->

macOS uses `xyz.keroack.__APPLE_BUNDLE_NAME__`, with `.RunnerTests` for tests.
<!-- __END_PLATFORM__ -->
<!-- __IF_PLATFORM_WINDOWS__ -->

Windows uses executable `__PACKAGE_NAME__`.
<!-- __END_PLATFORM__ -->

Visible labels use `__PROJECT_TITLE__`.

## Quality

A bare test command runs light tests: `dart_test.yaml` skips those tagged `heavy` or
`billable`, and `--run-skipped --tags heavy --exclude-tags billable` runs the heavy ones,
which the lanes run after landing, in Chrome too when the Web is selected. Commits do not run the tests; the lanes do.
`.agents/PLANS.md` and `.agents/TASKS.md` remain ignored local files across
commits and pushes. See `AGENTS.md` for the shared policy.

Import `test/support/billable.dart` and call `requireBillableTestsEnabled()` before
every billable operation, including setup and teardown. This throws unless the
independent opt-in is present; `--run-skipped` cannot enable it. After explicit user
authorization, select `--run-skipped --tags billable` and also supply
`--dart-define=KEROACK_BILLABLE_TESTS=1` on that invocation (VM or Chrome).

Generate localization before every format, analysis, test, or build path:

```bash
flutter pub get --enforce-lockfile
flutter gen-l10n
uv run --locked pre-commit run --all-files --show-diff-on-failure
flutter analyze --no-pub
flutter test --no-pub
# __IF_PLATFORM_WEB__
flutter test --platform chrome --no-pub \
  --dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true
# __END_PLATFORM__
```

<!-- __IF_PLATFORM_WEB__ -->

Run the guarded Chrome command on Ubuntu. Flutter 3.47 marks the prescribed
`--platform chrome` backend deprecated and intended for framework testing, and
its Windows path can hang while loading CanvasKit. The ordinary
`-d/--device-id chrome` selector does not select that backend for widget tests
and can run them on the VM, so it is not equivalent browser evidence. Flutter
[issue #162798](https://github.com/flutter/flutter/issues/162798) documents the
Windows Chrome-test hang. Recheck this restriction only with an intentional
Flutter upgrade or changed official guidance.
<!-- __END_PLATFORM__ -->

Clean-checkout release compilation uses:

```bash
# __IF_PLATFORM_ANDROID__
flutter build apk --release
# __END_PLATFORM__
# __IF_PLATFORM_IOS__
flutter build ios --release --no-codesign
# __END_PLATFORM__
# __IF_PLATFORM_LINUX__
flutter build linux --release
# __END_PLATFORM__
# __IF_PLATFORM_MACOS__
flutter build macos --release
# __END_PLATFORM__
# __IF_PLATFORM_WEB__
flutter build web --release
# __END_PLATFORM__
# __IF_PLATFORM_WINDOWS__
flutter build windows --release
# __END_PLATFORM__
```

The generated workflow exposes `Quality` and one `Build (Platform)` check for
each selected platform.
Making those names branch-protection requirements is a separate
repository-setting change.

The builds prove clean-checkout compilation; the iOS build is unsigned.
Signing, provisioning, installers, notarization, store submission, verified
deep links, physical-device and real-browser behavior, and screen-reader
behavior require separate release work and human evidence. A successful build
on one host does not substitute for an unavailable target or manual evidence.

## Versioning

`version.txt` is the project's only version, and no manifest copies it: a lane builds with
`--build-name=${KEROACK_RELEASE%%-*}` (numeric `MAJOR.MINOR.PATCH`), the integer
`--build-number=$KEROACK_BUILD_NUMBER` and `--dart-define=PROJECT_VERSION=$KEROACK_VERSION`,
which the About page shows as `MAJOR.MINOR.PATCH[-(alpha|beta|rc).N]+<oid>[.dirty]`.

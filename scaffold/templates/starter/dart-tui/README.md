<!-- prettier-ignore -->
# __PROJECT_TITLE__

<!-- prettier-ignore -->
__PROJECT_TITLE__ is a small, responsive terminal application for
the selected platforms: `__PROJECT_PLATFORMS__`. It is source-visible proprietary software, not open source.
See `LICENSE` for the governing terms.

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

Development provisions Dart 3.13 from the managed Flutter SDK, validates
required regular lock/configuration files, uses exact managed Python for
`uv sync --locked`, runs `dart pub get --enforce-lockfile`, and installs
pre-commit hooks. Lock resolution does not silently update project pins.

The application pins `dart_tui` 2.1, with `lints` 6.1 and `test` 1.32
for development. The tracked Pub lock is the resolved dependency authority.

Run the application in an interactive terminal:

```bash
dart run
```

The arrow keys or `+` and `-` change the counter, `R` resets it, `Q` exits
normally, and `Ctrl+C` cancels. Resize the terminal to see the layout adapt.
`--help` works without an interactive terminal.

Application kinds register the Dart MCP server (`dart mcp-server`) for Claude,
Codex, Grok, Qwen, Antigravity CLI, and ZCode. The harness starts it when Dart
is on PATH. Do not add a second Dart MCP server, and do not run `npx skills add`
against this tree.

## Quality

A bare test command runs light tests: `dart_test.yaml` skips those tagged `heavy` or
`billable`, and `--run-skipped --tags heavy --exclude-tags billable` runs the heavy ones,
which the lanes run after landing. Commits do not run the tests; the lanes do.
`.agents/PLANS.md` and `.agents/TASKS.md` remain ignored local files across
commits and pushes. See `AGENTS.md` for the shared policy.

Import `test/support/billable.dart` and call `requireBillableTestsEnabled()` before
every billable operation, including setup and teardown. This throws unless the
independent opt-in is present; `--run-skipped` cannot enable it. After explicit user
authorization, select `--run-skipped --tags billable` and also supply
`KEROACK_BILLABLE_TESTS=1` on that invocation.

```bash
dart pub get --enforce-lockfile
uv run --locked pre-commit run --all-files --show-diff-on-failure
dart analyze
dart test
dart compile exe bin/__PACKAGE_NAME__.dart -o build/__PACKAGE_NAME__
build/__PACKAGE_NAME__ --help
```

The Unix test suite uses only the Python standard library to exercise the
compiled application in a PTY. It verifies resize delivery, signal exit
statuses, runtime-failure teardown, cursor restoration, and alternate-screen
restoration. Windows uses injected lifecycle tests and native compilation;
follow [`docs/terminal-smoke.md`](docs/terminal-smoke.md) for representative
terminal smokes on each selected platform before a release. The protocol starts
as `not run`; generating or compiling the project does not satisfy it. Native
compilation alone is not terminal-lifecycle evidence.

The generated workflow exposes `Quality` and one `Test (Platform)` check for
each selected platform. Configuring those names as branch-protection requirements is
a separate repository-setting change.

## Exit statuses

| Status | Meaning                                                             |
| -----: | ------------------------------------------------------------------- |
|    `0` | Help or normal quit                                                 |
|   `64` | Unsupported platform, invalid arguments, or non-terminal invocation |
|  `129` | POSIX `SIGHUP`                                                      |
|  `130` | Raw `Ctrl+C` or POSIX `SIGINT`                                      |
|  `143` | POSIX `SIGTERM`                                                     |
|    `1` | Runtime or teardown failure                                         |

`version.txt` is the project's only version, and no manifest copies it: a lane compiles
with `-DPROJECT_VERSION=$KEROACK_VERSION`, and `--version` reports
`MAJOR.MINOR.PATCH+<oid>[.dirty]` (an unversioned build reports `unversioned`).

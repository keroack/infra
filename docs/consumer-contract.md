# Consumer contract

A consumer's own tools' files say what each of its parts is; Infra decides how its
environment, setup, checks and CI behave. Every path Infra provides in a consumer has exactly
one form, and a consumer repeats no Infra logic.

| path                                                                                        | form                                                                                                                                                                                                                                  | owner                                             | update             |
| ------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------- | ------------------ |
| `.agents/rules`, `.claude/skills`                                                           | link into `third_party/keroack/infra`                                                                                                                                                                                                 | Infra                                             | pin bump           |
| `.envrc`                                                                                    | stub, identical everywhere; project lines may follow it                                                                                                                                                                               | Infra (stub), project (rest)                      | `setup.sh refresh` |
| `setup.sh`, `setup.ps1`                                                                     | stubs from `scaffold/templates/base`: `setup.sh` delegates to `tools/cmd/project/setup.sh` as `ROOT TASK ...`; `setup.ps1` only bootstraps full Git for Windows and hands every task to the adjacent `setup.sh` in its Bash           | Infra                                             | `setup.sh refresh` |
| `.github/workflows/quality.yaml`                                                            | stub, identical in each but for its Infra pin and optional hardware-labeled ARC runner from `.keroack/ci.json` (default `ubuntu-24.04-2c-3g`): path-scoped BuildKit Bake checks                                                       | Infra                                             | `setup.sh refresh` |
| `.github/workflows/build-image.yaml` (projects that declare images)                         | stub, identical in each but for its Infra pin and optional hardware-labeled ARC runner from `.keroack/images.json` (default `ubuntu-24.04-2c-3g`): the images, which the estate's publisher delivers and its product platform deploys | Infra                                             | `setup.sh refresh` |
| `AGENTS.md`                                                                                 | rendered by the pinned engine: Infra's instructions, then `.keroack/agents.md`                                                                                                                                                        | Infra (rendering), project (`.keroack/agents.md`) | `setup.sh refresh` |
| `.keroack/project.toml`                                                                     | declared data                                                                                                                                                                                                                         | project                                           | by hand            |
| `.pre-commit-config.yaml`                                                                   | shared, rendered by the pinned engine from Infra's layers                                                                                                                                                                             | Infra                                             | `setup.sh refresh` |
| editor and agent settings (below)                                                           | shared, identical in every project of a toolchain                                                                                                                                                                                     | Infra                                             | `setup.sh refresh` |
| yamllint, actionlint and zizmor configuration                                               | none: the hooks read Infra's own through the pin                                                                                                                                                                                      | Infra                                             | pin bump           |
| `.prettierignore`                                                                           | optional, the project's own entries                                                                                                                                                                                                   | project                                           | by hand            |
| sources, lockfiles, a service's `Dockerfile`, `.gitignore`, `.codex/config.toml`, `LICENSE` | rendered once                                                                                                                                                                                                                         | project                                           | by hand            |

The shared files are the registry's `shared` list: the pre-commit configuration and the
settings editors and agents read by location, `.editorconfig`, `.gitattributes`,
`.prettierrc.json`, `.worktreeinclude`, `.claude/settings.json`, `.grok/config.toml`,
`.qwen/settings.json`, `.vscode/`'s `extensions.json` and `settings_recommended.json`, and the
harness wiring: `.agents/hooks/run.sh`, which runs the pinned Infra's `hook`, `.codex/hooks.json`,
`.agents/hooks.json`, which runs the guard an orchestrator lane names for Antigravity, and
`opencode.json`. Each renders from the last of the project's template layers holding it, the
registry's `[project] layers`, then its own part's toolchain's and its options', and Infra's own
root carries them too, so `verify --drift` checks Infra against its own templates; the base
layer's `infra-drift` hook runs it on every commit. A toolchain may add shared files of its own,
each from the template it names, which a project carries at its root whether the toolchain is its
own part's or a component's: Rust adds `rustfmt.toml`, so a Rust component formats as a Rust
project does. A component's toolchain's option renders its stubs at the component's path, as a
Python package component's `version.py`, which reads the component's `version.txt`: refresh
writes such a stub where the component holds none or holds Infra's rendering, which carries
Infra's own docstring line saying `Infra renders this file` where Infra's puts it, an earlier
revision's included, and leaves any other file byte for byte, naming it in `refresh` and
`refresh --check` without failing either, as the component's own, to remove or to keep in step
with its `version.txt` by hand. Where the component lacks the `version.txt` Infra's stub would
read (a link to one counts, as its lane reads it), refresh writes no stub and names the component,
and `refresh --check` fails, naming it too. A configuration only a
hook reads stays in Infra: yamllint takes `--config-file`, actionlint `-config-file` and zizmor `--config` through the
pin, and the prettier hook's excludes hold the shared ignores, leaving a project's
`.prettierignore` its own entries.

Infra publishes a seven-day minimum publish age, a dependency cooldown, in the environment its
packages publish: what `use keroack` loads in a checkout, setup's tool environment, the shell
profiles an install writes and the provisioning action's environment for lanes. A process that
starts outside them, such as an editor launched from the desktop, may lack it.

- Cargo: Rust's environment sets `CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE=7 days` (Cargo 1.100's
  `registry.global-min-publish-age`), which outranks Cargo's configuration files, so every
  resolution, `cargo update` and `cargo add` among them, skips a crate version published in the
  last seven days unless `Cargo.lock` holds it. Cargo itself exempts `cargo install`, registry
  versions that carry no publish time and git dependencies, and a project's own
  `registries.<name>.min-publish-age` outranks the global value. A project that sets
  `resolver.incompatible-publish-age = "allow"` disables the cooldown even when the environment
  sets the global minimum publish age. To take a newer crate deliberately, run
  `cargo update -p CRATE --precise VERSION --config 'resolver.incompatible-publish-age="allow"'`,
  which admits that version's new transitive dependencies too.
- npm: Node's environment sets `NPM_CONFIG_MIN_RELEASE_AGE=7` (npm 11.20.0's `min-release-age`,
  in days), which outranks a project's `.npmrc`, so npm resolves no version published in the last
  seven days. `npm install` exempts packages a project lists in `min-release-age-exclude`.
  Take one newer version deliberately with `npm install NAME@VERSION --min-release-age-exclude=NAME`.
- uv is owed: 0.13.5's `exclude-newer = "7 days"` is recorded in `uv.lock`, so setting it
  re-resolves every lock and fails `--locked` until the lock is made again; it arrives with a
  coordinated relock of each repository at its Infra pin bump.
- The local act prerequisites image uses the catalog's dated Ubuntu archive.
  The override lasts for the prerequisite script. Later APT calls with network
  access use the base image's live archives.
- Go modules and Dart pub have no cooldown.

Cargo keeps the versions `Cargo.lock` holds. `npm ci` applies the cutoff when it resolves
dependencies, including when it fetches a registry entry without a `resolved` URL. An exact
locked version younger than seven days fails that lookup. pre-commit runs a separate
`npm install` when it sets up Node hooks such as Prettier, outside the lanes' locked
dependency commands.

A job that names an action of a repository receives GitHub's archive of the commit, which holds
no submodule, and the runner copies it following every link: a link whose target the archive
lacks fails the job before its first step. `.gitattributes` therefore keeps the agent
directories, which hold every tracked link, out of every archive, and the base layer's
`archive-links` hook fails a commit while a tracked link's own path is not `export-ignore`.

`AGENTS.md` is Infra's shared sections for every project (`scaffold/agents/base.md`), one
`## Validation` section from the fragments of its own part's toolchain and options and its
components' toolchains (`scaffold/agents/<toolchain>.md` and `python-package.md`; Dart's and
Flutter's say the platforms the part builds for), and `images.md` for a project that declares
images, then the
project's own, `.keroack/agents.md`, which project
create starts from its starter and the project owns (`project agents --root .`): its own
validation notes first, then its `## Repository map` and any headings of its own, none a shared
one. The `repository-map` pre-commit hook (`project map --root .`) keeps the map true to the
tree. Codex reads only a real file, so the project carries the rendering, and
`.claude/CLAUDE.md` links to it. Infra renders its own the same way.

pre-commit has no include mechanism, so the engine renders the configuration
(`project pre-commit --root .`): the base layer in `scaffold/pre-commit`, then the layers the
registry names for its own part's toolchain and for each component's (`pre-commit = [...]`),
each once. Every project of a toolchain with the same components and verbatim files holds the
same file;
per-project selection lives in each tool's own configuration (mypy checks what
`[tool.mypy] files` names) or ignore file. The whitespace fixers (`end-of-file-fixer`,
`mixed-line-ending` and `trailing-whitespace`) read neither, so they skip the declared
verbatim files. Its commit-msg hook holds each commit subject to a Conventional
Commit.

## Detected parts

`.keroack/project.toml` names the project and, for a repository with more than one part, its
components, each a name at a path. What each part is, Infra detects from the files its toolchain's
own tool reads, tracked by Git (the worktree's outside a checkout), at the root and at each
component's path alone; it never scans. Lanes come from toolchains, never from tools: a project
that declares `go` and `node` as tools gets no Go or Node lane.

```toml
[project]
schema = 1
id = "example"
name = "example"
verbatim = ["tests/fixtures/kept original.txt"]

[components.server]
path = "Cargo.toml"
modes = ["heavy", "host", "billable"]

[hooks]
pre-sync = "tools/prepare-python-dependencies.sh"
post-sync = "bash tools/prepare-checks.sh"
```

A part's `tools` table, under `[project]` or `[components.<name>]`, names capabilities as
space-separated strings, each once per entry. Its keys are `sync`, `light` or a mode the part
declares. Sync tools reach every lane of that part; light tools reach its existing light-test
entries and component base lane, including a command-only component; a mode's tools reach its
mode lanes alone. A project's tools stay in its own lanes. Development provisions every part's
tools, and `project test` every tool of each part it runs.

| Toolchain (own part / component) | Marked by                                                                                  |
| -------------------------------- | ------------------------------------------------------------------------------------------ |
| `python` / `python-tests`        | pytest's configuration: `pytest.ini`, or `pyproject.toml` with `[tool.pytest.ini_options]` |
| `flutter` / `flutter-tests`      | a `pubspec.yaml` on the Flutter SDK (`sdk: flutter`)                                       |
| `dart` / `dart-tests`            | any other `pubspec.yaml`                                                                   |
| `go`, `rust`, `cmake`, either    | `go.mod`, `Cargo.toml`, `CMakePresets.json`                                                |
| `node-tests`, `repository-audit` | `package.json`, `.gitleaks.toml`, components alone                                         |

Each component resolves first: its `path` names a directory, which holds the marker of one
toolchain a component runs, or one marker file, whose directory is the part's path. A marker its toolchain names by the file alone is never opened: a path Git does not track marks nothing, a tracked regular file marks, whether or not the engine could read it, and a tracked path the worktree does not hold as a regular file reached through real directories (a symlink, a directory, a path it lacks) refuses the plan, naming it. A component's `path` names a marker file where Git tracks it and the worktree holds it so, and is otherwise taken for a directory, refused where it marks no toolchain. Only a marker read for a key, a pattern or a bake target is opened. The project's
own part is then the one toolchain with template layers marked at the root by a file no component
names; a root that marks none has no own part, and its plan holds `quality` and its components'
lanes. A root marking several, or a directory marking several, is refused, naming the files: name
one of them in a component's `path`. A `pyproject.toml` without pytest's configuration is the uv
project every Infra project holds for its tools, and marks nothing. A Python own part is also a
package, Infra owning `version.py`, where `pyproject.toml`'s `[tool.hatch.version]` names
`path = "version.py"`, and a service where a `docker-bake.json` target builds its own root
`Dockerfile` from the root, linking the service skills. A `python-tests` component is a package
by the same marker at its path, with the `version.py` stub beside it (above), and its lane then
checks its format, lints it and type-checks it with Ruff and mypy from its locked environment,
which a test suite that is no package need not hold. A refresh removes the rule and skill links of a link set the project no longer selects, as where it stops being a service, and `--check` names each as an obsolete managed link. Such a link is the engine's where the index records it so, one stage-zero symlink to exactly the pinned Infra's rule or skill, committed or only staged, whoever made it. A refresh unlinks a link it retires before removing its index entry, so a stop or failure leaves either the entry, which the next refresh retires once any external obstruction is cleared (a stale `index.lock` included), or neither the entry nor the link. A refresh uses Git in the project's own repository alone, of which the project's root must be the top level. No inherited variable that selects a repository, as `git rev-parse --local-env-vars` lists them, moves its reads or writes elsewhere, and it stages into the index a hook of that repository is given where Git keeps it, in the repository's Git directory; an index kept elsewhere is not staged into. The rest of the environment, Git's trace destinations among it, is the user's own. A refresh assumes it is the only writer of its managed links' paths while it runs, as Git assumes of its own worktree. With another writer, a file put at such a path during the refresh may be removed, and a link recreated there may be left untracked. It leaves what the project holds under `.agents`, `.claude` and `.qwen` by another name, by that name in another form, or outside the index. Every consumer carries the unified BuildKit Bake [`quality.yaml` stub](#lanes), invoking `keroack/infra/.github/actions/bake@<pin>`. A project that tracks
`.keroack/ci.json` or `.keroack/images.json` develops with act and Docker for
[local CI](local-act-validation.md#the-quality-stub). Infra also owns `build-image.yaml` for
projects that track `.keroack/images.json`. A Flutter part builds for the platforms whose root directory holds a tracked file;
a Dart part for those its pubspec's `platforms:` field names, all three where it names none. A
`flutter-tests` component's sync generates the localizations its `l10n.yaml` configures, as a
Flutter part's sync does, where it holds one.
`keroack-provision project describe --root .` prints what Infra detects.

`modes`, under `[project]` or a `[components.<name>]`, is an optional array of the modes beyond
light the part's tests take, each once and each one its toolchain defines. Declared modes
produce eligible lanes subject to the registry's hosts, `once`, triggers and target shards;
a part declaring none plans no mode lanes. Plan refuses a part with tracked files matching its
test rule if no entry carries tests for the requested host and execution. Each executed base
light testing entry finishes by asking its runner about the whole-part selection of modes the
part does not declare, even with
an empty ordinary selection, under the entry's light confinement. Go, Rust and CTest list;
pytest checks membership during collection; Dart and Flutter run one joined selection; Node
runs each undeclared mode separately. An unreached entry removed by scope runs nothing; a whole
run reaches every eligible part. Mode lanes, build-only entries and target shards carry no proof.

The optional `target-test-modes` table under `[project]` or `[components.<name>]` limits that
part's target shards. The root may name its detected targets with checks. A component may
name a target detected for the component or the root when that target's checks include the
component's toolchain. Each list names distinct non-light modes declared by the part and
checked by that target. For example,
`web = ["heavy"]` schedules Web Light and Heavy. An omitted target keeps all eligible modes.
An empty list schedules Light alone. Base lanes and other parts follow their own declarations.
An explicitly selected blocking mode that needs no grant must have candidate test files, and
each whole shard still requires a native passed or failed case.

A detected root Go project can declare exact operator-only E2E tests in its marker.

```toml
[[project.go-operator-e2e]]
package = "example.com/service/internal/bootstrap"
tests = ["TestE2EOperatorRestore"]
```

Each row names a literal Go import path and a nonempty array of top-level `TestE2E`
identifiers. Each package and test pair appears once. The registry must supply a Go mode
proof and a nonempty valid E2E discovery selector. The light proof checks the inventory
against native `go test -json -list` over `./...`, including external tests under their Go
import path. A missing or ambiguous native match fails the proof. It reports each verified
pair as an outstanding operator proof on stderr, including when the project declares
ordinary `e2e`. Unlisted E2E tests still require that mode. Go components keep their own
mode declarations and checks.

The root's E2E lane and file-focused `project test` check each selected package receiving
exclusions before running its tests. Each registered identity must list exactly once there.
The runner replays literal package operands so a checkout path cannot widen the selection.
Native Go output and failures feed the existing report. Listings contribute no test
outcomes. A whole blocking E2E lane still requires a passed or failed ordinary test.
The project retains its direct `go test` selectors and operator grants.

The registry's optional mode `select` fills `{select}` in its lane and proof commands, before
file selection and report expansion; the test rule's separate `select` translates filenames.
Toolchain `mode-check` prints nothing for none, native matching records for a finding, and
exits nonzero for no answer. Python keeps stdout empty; its plugin owns findings and refusal
on stderr. Optional `mode-join` joins parenthesized missing selectors into one
selection. Component forms inherit `modes`, `mode-check` and `mode-join`, supplying none of their
own. The optional planned `mode_check` remains in schema 11, bound to the producing pin's
executor. It runs after ordinary tests, without a billable grant or report/impact writers;
a proof failure preserves an earlier ordinary failure and never becomes an ordinary outcome.

Findings say `<part> holds a <mode> test and does not declare that mode: add it to its modes`,
followed by native matching records. A selector-free finding says
`<part> holds a test of a mode it does not declare`, followed by those records.
Every test lane provides `KEROACK_TEST_MODES` (light and declared modes) and `KEROACK_TEST_SCOPE`
(`root` or the component name). Pytest checks selected
and deselected items, including inherited and hook-added marks, and sorts each mode's node IDs.
Dart/Flutter say `<part> holds tests of a mode it does not declare, one of <modes>: <selector>: add that mode to its modes`.
Their finding identifies the requested selector; native output is on stderr. Native exits 0
and 1 both mean finding, whatever exit 1's cause; 79 means none. Other exits fail without an answer.

Membership follows the lane's native selection and exclusions within these limits. Go's listing
ignores `-skip`, so tests excluded through `GOFLAGS` still require their modes to be declared.
Node's proof reads names by the mode's prefix; changing a Node mode's pattern in the registry
requires changing its `mode-check` row. Node's nested names can belong to more than one lane:
`heavy: suite > e2e: nested` requires both declarations. Dart, Flutter and Node can execute a
test they discover. The proof is required to find none; a found selection fails even when its
tests pass. It has no billable grant. Flutter's proof runs in the VM and covers no test that
registers in a browser alone, through `@TestOn('browser')` or a Web define. No lane, proof or
`project test` runs `integration_test/`, which Flutter runs only on a device and never beside
unit tests: `project test` refuses such a file as `unclaimed`. No proof certifies output cut
short by a runner that exits 0, nor a quarantine test that only the billable grant selects.

Reported fixture measurements were about 0.9 seconds per Go listing, 1.1–1.4 seconds per
Rust mode, 10 milliseconds plus preflight for CTest, 1.7 seconds for Dart, 2.8 seconds for Flutter
and 0.9 seconds per Node mode. Actual cost depends on collection, building, loading and any
selected execution.

`project.links` is an optional array of registry link-set names (such as `["cloudflare", "tailscale"]`)
that a project selects beyond its default, own-part and component toolchain sets. Unknown or duplicate names are
refused; removing a name from `project.links` lets `refresh` retire its managed links.

`project.verbatim` is an optional array of exact repository-relative file paths for
originals kept byte for byte. Each path must be nonempty, printable and canonical, with
no empty, `.` or `..` segments, and name a regular file reached through real directories.
Absolute paths, duplicates, missing files, directories and symlinks are refused; glob
selections are not expanded. Provenance digests remain project-owned. Only the three
shared whitespace fixers skip these files; other tools keep their own selection rules.

`hooks.pre-sync` is sourced from the project root before the first sync command (the
conventional `tools/prepare-python-dependencies.sh` when the marker names none); `post-sync`
runs after the sync commands, wherever they run: development and every lane of the project. A
component's own `pre-sync` (`[components.<name>] pre-sync = "PATH"`, a path from the repository
root) is sourced the same way before the first sync command of each of its lanes.
A component's `reads` (`[components.<name>] reads = ["GLOB", ...]`) are globs from the
repository root, inside it, of files beyond its own that its tests run, such as a suite's
subprocess drivers or a sibling suite's shared fixture: a change matching one runs the component
whole, as a gitlink moved, added or removed under it does.

`warm` and `doctor`, under `[project]`, are the project's own warm steps and offline checks, in
the registry's forms (a command; `{ what = "…", run = "…" }`), run from the root after its
toolchain's: `setup.sh warm` runs the steps, `setup.sh doctor --offline` the checks, each reported
`offline: ok` or `offline: missing` with its `what`. Infra's fetch and check the packages its Dart
and Flutter starters lock, which its witnesses resolve offline.

A download the project needs, rather than a committed binary, a private cache or a split file,
is an `[[artifacts]]` entry: `name` (lowercase), an `https` `url`, `sha256` and `size`.
`setup.sh warm` fetches each into the downloads family as `<name>-<sha256>`, `setup.sh doctor
--offline` reports one that is missing, and `keroack-provision project artifacts --root .
[--offline]` prints each name and its path, verified on every call, for the scripts that read
them; systemd-tmpfiles removes one unused past the downloads family's `max-age`, which
`setup.sh warm` fetches again.
What each part is, and how it behaves, is decided by its files, the marker and the registry,
`scaffold/templates/registry.toml`, nowhere else: `keroack-provision project plan` reads them.

## Lanes

Every consumer's `.github/workflows/quality.yaml` renders the same Bake action
at its Infra gitlink and the ARC runner label from `.keroack/ci.json`'s optional
`"runner"` field (`^ubuntu-24\.04-[1-9][0-9]*c-[1-9][0-9]*g$`, default
`ubuntu-24.04-2c-3g`). Bake verifies the action revision against the gitlink.
Public non-`main` refs use GitHub-hosted `ubuntu-24.04`. Private repositories
and public `main` use ARC when `KEROACK_ARC_ENABLED=true`.

For private Quality checks on GitHub-hosted `ubuntu-24.04`, set both repository Actions variables
`KEROACK_HOSTED_QUALITY_ENABLED=true` and `KEROACK_ARC_ENABLED=false`. This enables Bake on
`main` pushes and manual dispatches. Private pull requests, including forks, have no eligible
Bake job in this mode, so `Project checks` fails on those events. Setting both variables to
`true` in a private repository also leaves both jobs skipped and fails `Project checks`.
Hosted Bake uses the runner's Docker Buildx and needs only the built-in read-only GitHub token.
Image builds require ARC enrollment separately.

By default, Bake initializes the public Infra submodule when it selects checks. If no check
uses its files, set `"infra_checkout": false` at the top level of `.keroack/ci.json` to skip
that checkout. The action still verifies its pin. Local `git act` resolves the action from
the clean, initialized Infra submodule even when Bake skips initialization.

On a push to `main`, `bake.sh` first asks GitHub whether that exact commit already passed, and then
builds nothing. It skips only a single commit, on a parent that is itself the last commit of `main` whose push
run passed, whose one pull request, from this repository into
`main` and never moved to another base, passed the only `Quality` run any pull request gave that
commit, and which touches no lockfile, dependency manifest, build definition or CI file: that run refreshes the caches pull
requests read. Any other answer, or none, runs the checks of every target that changed since the last passed
commit of `main`, or of all targets if there is none. The question is part of the job, so
`Project checks` reports every time. `checks-arc` can read pull requests and workflow runs.
Hosted checks fall back to all targets on a push if they cannot read run history. The token
never reaches a build.

On a push to `main`, `Project checks` then releases each declared version newer than its newest tag
(README, Versioning) with the pinned Infra's `tools/cmd/release/release.sh`, which the step fetches by
itself, so that neither a failed download nor a failed release turns the checks red. Its job alone may
write to the repository: it runs on GitHub's machine, checks nothing out, and the script reads the
version files through GitHub's API. Infra itself takes the script of the pushed commit.

A Rust check starts from what `main`'s last passed check compiled, where its builder keeps that
([caching](caching.md#in-ci)). Its one step asks for the kept files and compiles in a cache mount, between a load
and a save, where `keroack/jaaas/core-ci` stands for the repository and the target:

```dockerfile
ARG KEROACK_FRESH=
RUN --network=none --device=keroack.xyz/compiled \
    --mount=type=cache,id=core-ci-target,target=/src/services/core/target,sharing=locked \
    --mount=type=bind,source=third_party/keroack/infra/.github/actions/bake/compiled.sh,target=/tmp/compiled.sh <<'CI'
#!/bin/bash
set -euo pipefail
bash /tmp/compiled.sh load keroack/jaaas/core-ci target /src
cargo clippy --workspace --all-targets --locked --offline -- -D warnings
cargo test --workspace --locked --offline
bash /tmp/compiled.sh save keroack/jaaas/core-ci target
CI
```

The load comes after `PATH` is set, because it reads the programs there. The save comes last, so a failed check
keeps nothing. The same step runs for `main` and for a pull request, whose builder lets it read only. Where a
builder offers no folder, as on a workstation, both do nothing.

Both Quality Bake jobs default to 45 minutes. Set the repository variable
`KEROACK_QUALITY_TIMEOUT_MINUTES` to a positive integer in minutes for a measured
cold build that needs longer. Leave it unset elsewhere. The Project checks gate
keeps its five-minute timeout. Local `git act` timings do not prove timeout enforcement.

For local development, testing, and impact selection (`project plan`, `project run`, `project test`, `project select`, `project impact`, and `keroack-provision confine`), a toolchain's behaviour remains data in `scaffold/templates/registry.toml`: each lane's runner, timeout, capabilities, the
bash commands it runs and its tests, which `project run` executes in order, the tests confined as the lane's mode says (the plan's `confine`, which
`keroack-provision confine` applies: offline, read-only but for the toolchain's `scratch` and
`temporary` directories). Under act, a lane whose mode may write runs its tests with a fresh
`TMPDIR` beneath `KEROACK_DOCKER_TMP`, the directory `act config --write` makes private to its
checkout (refusing a link, a file, or a directory another user owns, even as the superuser) at `/tmp/kdt-<uid>/<12 hex of its repository key>` (at most 32 bytes, so a browser's
socket beneath it fits) and binds into every job at the same path, so a container a test starts
through the job's Docker daemon binds the test's files where the test wrote them; it is removed
when the lane passes and kept when it fails. A read-only lane, and a hosted run, keep their own.
A whole run of a mode its part declares (`modes`), one that blocks and needs no grant, fails where
its report names no test whose outcome is `passed` or `failed`, or cannot be read, whatever its
runner's status: a selector that runs
none of the part's tests, or a declared mode its tests lack, is no pass. `project run --lane` checks
it after its report, and the lane action after a whole run's tests pass, through
`provision/packages.sh project check-run --root . --lane ID`; a selected run, a light lane, a
billable or quarantined one and a part that declares no modes may run none.
Each report retains the ordered original `test_exits` of its test commands. A runner may
configure `no-tests-exit` in the registry's report row; its plan carries `no_tests_exit`.
Lane owners normalize that status only after reporting, while other exits fail the lane.
Direct `project test` keeps its original failure status and joins every reached part's exits,
including a command whose report is missing or malformed. A report row's `capabilities` reach
every testing entry that uses it and each direct test run, before activation.
A Python part's tests run the environment
the lane's locked sync prepared (`uv run --no-sync`), and so do a retried test and the
affected-test runner's, which sync first too: none syncs again, so a confined run never
reinstalls what the project always reinstalls. Every lane
runs with the registry's environment for the system it runs on beneath its own (`[env.*]`: a
fixed time zone and hash seed, and the C.UTF-8 locale on Linux) and SOURCE_DATE_EPOCH set
to its commit's time. Every project's quality lane runs its hooks and declared quality
commands from `[project.quality]`, which has no tests field or target checks. Each part's
`[toolchains.<toolchain>.quality]` adds its capabilities, and the own part's adds its commands;
a toolchain's other lane is its `[toolchains.<toolchain>.lane]` table, the own part's `quality-<toolchain>` and a
component's `quality-<component>`, which runs, after its sync and from its path, its
toolchain's quality commands (`dart analyze`, `flutter analyze --no-pub`) and those of each of
its toolchain's options marking that path, and `keroack-provision project plan --root .` prints a
repository's.

A lane's id says what it runs: `quality` runs the hooks and declared quality commands;
`quality-<scope>` runs a part's light tests (`quality-python`, `quality-server`), with lint
only where its toolchain lane's commands, or a component's quality commands, name it. A
command-only component runs its commands there. `test[-<scope>]-<mode>[-<runtime>][-shard-<n>]` runs one mode's
tests alone (`test-python-heavy`, `test-contracts-heavy`, `test-heavy-linux`), `build[-<component>]-<platform>`
compiles a target and `verify[-<component>]-<platform>` compiles and tests one (`build-web`,
`build-gui-web`). A lane's scope is its
component, or the project's own lane beside quality (`quality-rust`); its runtime is the target
platform it runs on. Each lane is one job of a matrix the plan emits; lanes another host runs
are the plan's `deferred`: a host plan (`--execution host`) runs Linux's lanes and its own
platform's, whose `run` is `project run`, natively. The modes table's hosts, `once` and triggers
and the selected targets' shards determine which declared-mode entries run beside a light lane
(`modes`, above); the base light testing entries prove undeclared modes after their tests. A selected target's
`checks` run beside the own part's lane, each lane of the components whose toolchains they name, and
each of those lanes' mode lanes they name, as shards (`test-flutter-light-web-shard-1`,
`test-flutter-heavy-web-shard-2`, `test-client-light-web-shard-1`): the own part's platforms select them
for the project's components too. A `flutter-tests` component also selects, as a Flutter part
does, the platforms whose directory at its path holds a tracked file: it builds each from its path
after its sync (`build-gui-web`) and runs that target's checks beside its lanes; no other
component selects platforms of its own. Each runs its lane's sync,
then the mode's tests on its share of the files the checks name (a mode other than light's,
only those that may hold its tests: its find pattern matches them, or the toolchain's `indirect` pattern
does, or a support file beside them may give them its tests), with the lane's mode,
environment, timeout and confinement, where the checks' hosts say. The shares deal the files,
sorted, round-robin into as few as hold at most `per-entry` each, but no more than a run's
`KEROACK_EXECUTORS` where it names them, so together they hold each file once; a part with none plans no entry. A Flutter project that selects the Web runs its
Chrome tests so, and its `flutter-tests` components' (no other component's), twelve of a part's
`test/**/*_test.dart` at most an entry, each reporting as every lane does, while
`quality-flutter` and Flutter testing components run the VM's alone; a project that selects
no Web plans as before. Each lane names its `triggers`
and whether it is `blocking`; the plan action keeps the lanes the run's trigger selects:
`KEROACK_TRIGGER` (the caller's, which git act passes), or the event's (a push to main lands, a
tag releases, any other run is a candidate), with the billable lanes
where `KEROACK_BILLABLE_TESTS=1`, the user's grant, alone, and only `KEROACK_LANE` (a lane
command's) where it is set; a billable lane spends within `KEROACK_BILLABLE_BUDGET_USD`, the
caller's, where it gives one. Given a base (`KEROACK_BASE`, the caller's, or the event's), a lane whose commands
are its `sync` alone runs where the change reaches its part (`project affected`). A trigger
may select no lane, which skips the lane job. A lane that does not block
reports its tests' failure and passes. Under act the lanes share the bound checkout, so the
plan's `max_parallel` runs them one at a time there; hosted, they run at once.

The `bake` and `images` actions reach Infra's scripts through their own path. In Infra itself,
`.github/workflows/quality.yaml` invokes `bash .github/actions/bake/bake.sh` directly. The images
stub stays a separate entry because it runs on the estate's runners alone; neither stub holds a
secret.

## Pins

The Infra gitlink is the pin: both the quality (`bake`) and images (`images`) stubs call
`keroack/infra`'s actions at the gitlink's commit, which `setup.sh refresh` renders and each action
checks against `third_party/keroack/infra`'s recorded gitlink; `setup.sh bump <commit>` moves the gitlink, then reports drift. The hook adapter runs the gitlink's commit from the project's own Git directory, exported once into a view there, and reads nothing below `third_party/keroack/infra`: it reads the store of the submodule named `keroack/infra` in `.git/modules/keroack/infra`, as `project create` makes it (`git submodule absorbgitdirs` moves an in-tree one there). It refuses a pin the index does not record, a project that records no gitlink, and, when no view of that commit exists yet, a commit that Git directory cannot export. An existing view is used as it is. Codex's hook runs only from a session started where the checkout's `.git` lies, and opens that `.git` by name. The hook starts `/bin/bash`, and before its first lookup the adapter drops from `PATH` every entry that is not absolute or lies in the checkout, by its physical name, and refuses when none is left. direnv loads Infra's library and engine from the same view: the `.envrc` stub starts the adapter with `view`, sources `tools/cmd/project/use-keroack.sh` from the view it names, and watches that store's `HEAD` and its log. The consumer stub also watches the worktree index that records the gitlink, so staging a different pin reloads the environment at the next prompt.

The hook trusts the adapter of the directory the session starts in and what that directory's `.git` holds. The hook and direnv run the selected commit's files as committed, symbolic links included: the adapter refuses a link only at `provision/packages.sh` itself. Codex keeps a session from writing its own starting directory's `.git`, `.agents` and `.codex`, not those of another checkout or worktree: start a session only in a checkout no other session could write. A linked worktree is out of a session's reach at its main checkout only when its directory lies, by its physical path, in that checkout's `.agents`: keep worktrees in `.agents/worktrees/` where that is a directory. Infra's own `.agents/worktrees` is a link to `.claude/worktrees`, which a session at Infra's root may write, so Infra's worktrees have no such protection. In a worktree the hook's Git reads its main checkout's configuration, so that checkout's `.git` must lie outside every directory a session started in the worktree may write (`/tmp`, `$TMPDIR`, a configured writable root). Run `bash setup.sh refresh` in a worktree before a session starts there, since a worktree at an older commit carries that commit's adapter. The rules the hook answers with are the checkout's `.agents/rules`, whose files in a consumer link into the pin's checkout: an edit there changes what the hook tells the model, not what it runs. What the shell that started Codex exports reaches the hook unchanged: the user's Git configuration, Bash's startup variables and exported functions, the dynamic loader's variables. The adapter keeps `PATH` entries in another directory a session may write (`/tmp`, `$TMPDIR`), and on a case-insensitive file system it may keep an entry spelled with other letter cases than the checkout. On Windows the hook's command has not been run and is unverified, and it finds Git through `PATH`. direnv rests on its approval of `.envrc` by content: approve the stub once with `direnv allow` after the refresh that brings it. A checkout under a prefix of direnv's whitelist, `direnv.allow`'s or one its `direnv.toml` already held, has no such approval, and direnv loads whatever its `.envrc` holds. direnv starts the Bash its `direnv.toml` names by absolute path, which `config apply` writes ([Provisioning](provisioning.md#environment-publication-and-direnv)). Until a `config apply` of this Infra has written that file, or after an older Infra's has rewritten it where `direnv.allow` is set, direnv looks `bash` up on the shell's `PATH`, whose first entry, once Infra's environment is loaded, is the project's `.venv/bin`, which a session may write: a `bash` written there runs as the user at the next reload, and `setup.sh doctor` names the file stale. A shell that exports `DIRENV_CONFIG` has direnv read another `direnv.toml`, which `config apply` does not write. `bash_path` holds only while direnv's configuration directory and its `direnv.toml`, through any link, lie outside what a session may write, and while no project line moves `XDG_CONFIG_HOME`, `XDG_DATA_HOME` or `HOME`, from which direnv then reads its configuration and its approvals. A whitelist kept only in direnv's legacy `config.toml` is ignored once `direnv.toml` exists. Project lines after the stub, and direnv's own `source_env`, which runs `cygpath` where it finds one, look programs up on the `PATH` that `use keroack` leaves, whose first entry is the project's `.venv/bin`. An entry a session may write that is already on the shell's `PATH` before direnv loads, such as an activated virtual environment or a relative entry, stays there after direnv's revert, and the stub's own `source_env`, before `use keroack`, the library, `packages.sh` and `install.sh` look their programs up on it. A cold engine build unpacks Go and builds under `TMPDIR`, by default `/tmp`, which a session may write, before its result is cached. The worktree conditions above hold for direnv too: a checkout's stub starts that checkout's own adapter, a pin's checkout included, so approve a stub only in a checkout no other session may write.

## Commands

The project's setup keeps what composes several tools; each tool answers the rest itself, and
the plan names, for a coordinator, the commands it runs (`commands` and each
lane's `run`):

| command                                                                       | does                                                                                                                                                                                                                                                                                                                                                                  |
| ----------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `setup.sh development`                                                        | provisions the plan's development capabilities, syncs the locked dependencies and installs the hooks                                                                                                                                                                                                                                                                  |
| `setup.sh install [selection]`                                                | provisions the plan's capabilities, or an explicit selection, without the sync and hooks; on Windows, `setup.ps1 install` runs the same task through the adjacent `setup.sh`                                                                                                                                                                                          |
| `setup.sh warm`                                                               | fetches what the project needs at its pins, then runs local CI once online                                                                                                                                                                                                                                                                                            |
| `setup.sh doctor --offline`                                                   | what an offline run would miss, from each tool's offline mode and the engine's `act doctor`, drift in the files `config apply` writes (`config apply --check`) and the Go module cache's size                                                                                                                                                                         |
| `setup.sh refresh [--check]`                                                  | rewrites the Infra-owned files from the pinned templates, keeping the project lines after the `.envrc` stub block; `--check` reports instead where they drift: shared files, stubs and the bootstrap copy that differ from the pinned templates, rule and skill links that leave the pinned tree, a pre-commit configuration other than the pinned engine's rendering |
| `setup.sh bump COMMIT`                                                        | moves the gitlink and reports drift with the new pin's setup                                                                                                                                                                                                                                                                                                          |
| `act`                                                                         | the plan's lanes as CI runs them                                                                                                                                                                                                                                                                                                                                      |
| `KEROACK_LANE=ID git act workflow_dispatch -W .github/workflows/quality.yaml` | one lane alone, as CI runs it, on Linux; hosted CI runs every platform's target lanes                                                                                                                                                                                                                                                                                 |
| `provision/packages.sh install\|plan\|verify SELECTION`                       | provisions a tool, shows what installing it would do, or checks it                                                                                                                                                                                                                                                                                                    |
| `provision/packages.sh project classify --root . -- PATH...`                  | each path's class, test, support, code or other, in the part of the project whose toolchain's tests rule claims it (JSON)                                                                                                                                                                                                                                             |
| `provision/packages.sh project test --root . -- FILE...`                      | the given tests fail-fast, each part's from its path after its sync; their report, `.cache/lanes/test.json`, whatever the status                                                                                                                                                                                                                                      |
| `provision/packages.sh project run --root . --lane ID`                        | one lane this host's plan runs (`project plan --root . --execution host`), natively from its path: its sync once, its commands with every file's hooks, then every test and its mode proof, confined as its mode says (Linux alone enforces it; elsewhere a warning), within its timeout, its capabilities' provisioned tools activated; its report as CI's           |

On Windows the same tasks need no prior Git Bash: the generated `setup.ps1`
discovers full Git for Windows, installs it for the user through WinGet when it
is missing (and stops with the manual `https://gitforwindows.org` prerequisite
when WinGet is absent), then hands every task to the adjacent `setup.sh` in
that Git's Bash, whose pinned-Infra checks and provisioning run unchanged.
`install` plans without jq; `development` and `warm` load the engine's activation
and install managed jq if it is still absent. The other tasks require jq on PATH
or available through activation and never install it. The bootstrap assumes a
trusted materialized checkout: a new Windows
clone still needs real symlink support (Developer Mode or an elevated account,
`core.symlinks=true`) and initialized submodules before development, and
installing Git alone does not repair flattened links. Bash's reserved reboot
status 194 crosses to the outer PowerShell 3010; every other child status is
returned unchanged. Native Windows execution remains deferred qualification:
the Linux mocks and parsing that witness this handoff do not prove Windows
execution.

The tools' paths are the pinned Infra's (`third_party/keroack/infra/`), Infra's own root's in
Infra. `setup.sh verify --drift`, what an older pin's bump and drift hook run, reports drift as
`refresh --check` does.

A toolchain's tests rule in the registry names, as globs under its path, a change's tests, their
support and its code, and the command that runs given tests fail-fast; a component claims
its own paths first, the deepest first. A project whose tests live in separate subprojects
declares each as a component, so its tests run from their own project in a lane of their own:
a Python sub-project with its own uv project runs as `python-tests`, a Node package as
`node-tests` (Node's own test runner), a Dart package as `dart-tests` and a Flutter one as
`flutter-tests`, toolchains that run only as components.

pre-commit and act need no verb: `uv run --locked pre-commit run --all-files` runs the
hooks, a bare `act` runs local CI from the machine's configuration, and `git act` runs it for
one checkout among others ([Local CI](#local-ci)).

Infra's own `setup.sh` runs the same commands on its root, where `verify --drift` and
`refresh` cover the shared files and AGENTS.md alone and `bump` has nothing to do. The stubs hold no
toolchain: the shared setup takes everything that depends on the parts (development's
capabilities, required files, sync, stubs, lanes, warm and doctor steps) from the plan.

A coordinator runs what the plan names, its own policy deciding when: the
plan's `commands` (the fix, given test files and local CI, as `ci`, Infra's own checkout
running its workflow's quality job) and each lane's `run`, all from `[project.commands]`.
`commands.jobs` runs local CI by workflow job, the same `ci` with `--job JOB` (`job`, and
`own-job` in Infra's own checkout), one command a job the plan's act lanes run in: `lane`, the
container matrix, and `host-lane`, the self-hosted one. act runs the job's needs, the plan, then
that job's lanes alone, so a coordinator places each job apart: containers on a runner, host lanes
here.
Its act commands render the checkout's configuration, then run `git act`, so any clone runs
them; a caller passes a run's trigger and base as `KEROACK_TRIGGER` and `KEROACK_BASE` in their
environment.
The quick check is a committed candidate's local CI from its base, the plan's `ci` command
run with `KEROACK_TRIGGER=candidate KEROACK_BASE=REF`: its quality lane runs the commit stage's
hooks on the files `REF...HEAD` changes (`pre-commit run --from-ref REF --to-ref HEAD`), and
each of its test lanes what its change reaches in its mode: where its map covers the mode, the
test files the change reaches by dependency, unchanged ones included; where it does not, or
without a usable map or collection, the reached parts whole. A landing's run, `KEROACK_TRIGGER=landing`
from the last publication point, selects the same way (its stage, `mapped`, also records the
map where the family lacks the tip's); at either, a change to the project's manifests or to a
part's own runs the parts it reaches whole in every mode. A lane that selects no test exits `project select` with status 3: its commands
run, its ordinary tests do not, and it writes no ordinary report. Its declaration proof still runs and can fail; proof activity changes no ordinary counts or reports. Its resolved selection summary adds
`"empty_selection": {"lane": ID, "context": TREE}` only for that native none decision, bound
to the lane and `HEAD^{tree}`. All and nonempty file selections never carry the fact. Counts
stay unchanged, including unknown values; the fact supplies no individual-test count or map
completeness. Each lane prints on stderr, after its sync and selection resolution, `selection {"selected","total","units","why","map","drift"}`, with
`"files"` (the map's file selection, from the root) only when `why` is `map`: the map's test
counts of the lane's mode and its test files selected and in all (null before the
project's first map), why (`map`, `no map`, `map unreadable`, `recorder changed`, `parts
changed`, `drift`, `global: PATH`, or `mode uncovered` where the map does not cover the lane's
mode, which runs the parts the change reaches whole), the map's tree (12 hex digits) and its first-parent distance
from the base, and for a move of the Infra pin `"pin": {"reach","by"}`: the reach the registry's
`pin-reach` rows give the Infra diff between the two pins (`plan`, `rendered` or `suites`, which
alone runs every test of its row's `modes`) and the Infra path that decided it. A change to a `uv.lock`
runs whole the components it reaches, its why staying what the rest of the change gives: each part
whose workspace member (the lock's package at the part's path, or any where the lock names none at
its own directory) is a package whose records change in either version, or one depending on it, as
a change of the part's own manifest would, in every mode whatever the map covers, and no other part;
the map's update re-records those parts whole. A lock
added, removed or unreadable stays a manifest (`global: PATH` for the project's). A gitlink moved,
added or removed reaches the same way every part at or beneath the deepest component holding it,
and a change matching a component's `reads` that component; a gitlink the project itself holds,
the Infra pin aside, stays `global: PATH`. A manifest's
change, a project's or a part's own, reaches what a lock's does: the parts it reaches run and
re-record whole, and in the drift since a map run whole. Impact maps are
schema 2 (`<family>/<project>/<tree>/map-2.json`, recorder 4), whose parts carry their `path`
and `units` and match the project's parts by path (an older engine's `kind` beside them is
ignored); an older pin's `map.json` is neither read nor replaced. A map is one graph, as a merge records it: its `paths` distinct, one row of `edges` for each, each unit among its paths; any other reads as `map unreadable`, and its import is refused. A map stands in a tree's place only where it names that tree: one there that names another, whether or not Git knows the tree it names, reads as `map unreadable` too, as its import is refused; a map `KEROACK_IMPACT_MAP` names stands in no place, and is read as the map of the tree it names. A file at a tree's place that a selection would not read as a map (`map unreadable`, `recorder changed`, `parts changed`) is none the family holds of that tree: `project impact --root .` answers `"present": false` there, the tree's recording runs as at a tree with none, and its merge, or an import, replaces the file. The nearest file on the first-parent chain is the one read, usable or not: a file no selection reads as a map, lying between `HEAD` and a usable map, hides that map, so each later tip plans its map in full and its based lanes record none, until a full or unbased run, or an import, records a map at such a tip. `KEROACK_IMPACT_MAP=FILE`, within the checkout under act, names the map a selection
reads, and a recording updates, instead of the nearest, which `project impact --root . --nearest REF` names. Where a part
records impact, its based candidate and landing lanes run their tests with
`KEROACK_IMPACT_RECORD` (the directory Infra's pytest plugin writes its partials in, writable in
the lanes' confinement), `KEROACK_IMPACT_ROOT` (the real repository root) and
`KEROACK_IMPACT_MODE` (the lane's mode), and the last recorded lane to pass merges the candidate
tree's map into the `impact` cache family, printing
`impact {"tree","full","from","units","edges","bytes"}`; an earlier lane, or a merge that cannot
complete, prints `map not recorded (why)` and fails nothing. An incremental map covers the
modes its base covers, keeping its base's graph and counts where the change reaches nothing,
and the last full-run timestamp.
A candidate run without a CLI base executes every recorded mode whole, but a
usable prior map can still make its merge incremental, covering the modes its base covers.
Full recording, including when no usable incremental predecessor
exists, covers every recorded mode; weekly and release stages force it. A plan before schema 11
names the project's `kind` and `layers`, which schema 11 drops; one before schema 9
names its own `gate` and `impact` commands, which its pinned Infra runs; one before schema 10
names each lane's `executor` (`act`) and no `report`, which schema 10 adds: the jq filter that
turns the lane's runner record into its report.
A consumer's `lane`, `test` and `ci` commands first refuse a pinned Infra other than the
gitlink its index records, or holding a change (`error: the pinned Infra differs from its
gitlink`), before the pinned engine runs; each plan entry names that gitlink as its `pin`, and the
lane action refuses an entry another pin planned. Only the Infra the gitlink pins, at its commit
and holding no change, plans a consumer; a plan without a pin, outside a Git checkout or without
a gitlink, is a `preview` that no job runs. Each entry also names its `scope`: `root` for the
project's own lanes, else its component's name.
A recorded part's candidate test commands name the selected test files by
`{selected}`, from the lane's path, which a whole run leaves empty. A lane
runs as CI runs it, through act (`KEROACK_LANE=ID git act workflow_dispatch -W
.github/workflows/quality.yaml`, the stub's plan narrowed to that lane), so a lane a coordinator ran and the same lane in local CI
are one executor; Infra's own checkout runs its workflow's lane job the same way, and another
platform's lanes wait for a hosted run. A
coordinator that classes a change's paths itself, instead of through `project classify`, reads
the plan's `test_first`: every part's test and code globs from the root, the deepest part's first.

## Report identity

A lane's report names each test, in `tests[].id` and `flaky[]`, by one contract, the same in
every checkout, slot and runner that runs it:
`<component path>/<suite>::<native name with parameters>[@<variant>]`. The component path is the
lane's repository-relative `path`, omitted for the project's own part (`.`), which the lane
action prefixes once, after the runner's filter. The suite and name are the runner's own:

| Runner       | Suite                                                                                                         | Name                                                  | Variant                                               |
| ------------ | ------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------- | ----------------------------------------------------- |
| pytest       | the test file, from the part                                                                                  | the node's name, with its parameters (`test_x[1-2]`)  | none                                                  |
| libtest      | `<crate>/<source>` from cargo's `Running` line (`a_one/src/lib.rs`, `it/tests/it.rs`), or `<crate>/doc-tests` | libtest's (`tests::loads`)                            | none                                                  |
| `go test`    | the package's import path                                                                                     | the test's, with its subtests (`TestA/inner`)         | none                                                  |
| package:test | the suite's path with `/`, the checkout's own stripped from Flutter's absolute one, Windows' included         | the test's, its groups' included, `\` and `@` escaped | `@<platform>` for any platform but the VM (`@chrome`) |
| Node         | none                                                                                                          | its nesting, joined by `>`, `\` and `>` escaped       | none                                                  |
| ctest        | none: ctest's names are its project's                                                                         | ctest's                                               | none                                                  |

The libtest record keeps cargo's stderr, which names each test binary. Two packages' integration
tests of the same file name and test name still share an id: cargo names a binary's package only
in its build directory's path, whose layout Cargo keeps internal. Node's top-level tests of the same name in two files
share one too. An id that a lane's report names more than once is ambiguous: its outcome never
certifies a repair, and a coordinator holds the repair until its operator clears it.

A report whose `build` is `failed` says why in `build_cause`, from its compiler's own structured
diagnostics, never its console text: `unresolved` where every error left a name, type, import or
method unresolved, as a change's tests do on the code before it, else `other`, which also stands
for any failure the record cannot classify, so a coordinator takes it as inconclusive, never red.

| Runner       | Diagnostics                                                                                                                      | `unresolved` errors                                                                                                                                                          |
| ------------ | -------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| pytest       | each collector's failure, the plugin's own                                                                                       | a module's import raising `ImportError`, `ModuleNotFoundError`, `NameError` or `AttributeError` itself                                                                       |
| libtest      | cargo's `--message-format=json` `compiler-message`s, which every Rust test command records                                       | `E0405`, `E0412`, `E0422`, `E0425`, `E0432`, `E0433`, `E0599`                                                                                                                |
| package:test | `dart analyze --format=json` of the requested files, which `project test` appends after a failed run; a lane records none        | `undefined_identifier`, `undefined_function`, `undefined_class`, `undefined_method`, `undefined_getter`, `undefined_setter`, `undefined_prefixed_name`, `uri_does_not_exist` |
| `go test`    | go/types' codes for each package `go test` failed to build, which `project test` appends after a failed run; a lane records none | `MissingLitField`, `UndeclaredImportedName`, `UndeclaredName`, `MissingFieldOrMethod`, of every failed build                                                                 |
| Node         | a failed file process's own terminal event                                                                                       | none: always `other`                                                                                                                                                         |

Go's compiler and `go test -json` carry its errors as text alone, so the engine
(`keroack-provision go-build-cause PATTERN...`) type-checks each package that failed to compile
with the toolchain that built the engine, the catalog's Go, and reads go/types' own codes, kept
unexported as a preview, by reflection, as gopls does. Its codes are verified for that toolchain
alone: an engine another builds, or a `go` that PATH or a module's toolchain selects other than
it, says nothing, and a catalog Go bump fails the engine's tests until they are verified again.
Each package checks in its build's context, its module's language version and its target's
sizes. A package outside a module, one with a cgo file, compiled or left out, or one whose
imports did not build, stays `other`.

A Node test of a new export imports its module's namespace and asserts the export is there
before it uses it (`import * as m from './m.mjs'; assert.equal(typeof m.added, 'function')`):
on the code before the change it then fails by an assertion, where a named import of a missing
export fails to load, which stays `other`.

Node reports cases from process-isolated files. Completion requires the root summary without
a native interruption. Suites supply nesting. A file process failure sets `build` to `failed`.
A failed case's kind is `assertion` for `ERR_ASSERTION`, otherwise `error`.
A Node part's `native` lane (weekly and release, on `keroack-host` in the `host-lane` job)
runs its `native:` tests. If the part holds `native.expected`, each line must exactly match
the bare name of a passing case, including nested cases. Skip, todo and expected-failure
directives disqualify the case from satisfying a named expectation.

A `project test` or `project run` that refuses to run its tests still writes its report,
incomplete and naming no test, whose `refused` says why, one of:

| `refused`   | Why                                                                                                                                                 | Status                    |
| ----------- | --------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------- |
| `size`      | `project test`'s requested files, or the runner arguments its toolchain selects for them, spell past the 24 KiB a command line holds: request fewer | 1, or 2 before the runner |
| `tools`     | the provisioned tools the run activates are not ready or cannot activate: run `bash setup.sh development`                                           | 1                         |
| `unclaimed` | `project test`'s requested files name one no part claims as a test                                                                                  | 1                         |

A report without `refused` is a run's that started its tests.

## Local CI

Local CI is plain act from the configuration Infra renders ([Local CI](local-act-validation.md)):
a bare `act` runs the committed stubs as they are, so the lanes run locally from the same
file as hosted. `git act` runs one checkout among others, under its repository's lock, by
the configuration `act config --root . --write` renders into its Git directory. A nonempty
`KEROACK_ARTIFACT_SERVER_PATH` in the caller's environment is where it stores the run's
`actions/upload-artifact` uploads (act's `--artifact-server-path`, one argument); unset or
empty, act's command line is unchanged. The plan's top-level `"artifact_server": true` says
that its Infra does this; a plan without the field comes from an Infra whose act runs record no
artifacts.

## Migration

Keep the old marker while the old engine validates the pin move. Move the Infra gitlink to
the new pin, then replace scalar tools with the per-phase tools tables and declare each part's
modes. Refresh with the new pin, then run the refresh check. Commit the pin, marker and
generated changes together.

The new decoder rejects scalar `tools` as a field-type error under `project marker:`; it does
not broadcast the scalar into phases. If `bump` fails in its post-move refresh check, verify
whether both the gitlink and pinned checkout moved to the intended pin before continuing the
marker conversion. A failure before the move must be resolved first; it is not permission to
continue the conversion.

Until a consumer adopts this contract, its callers of `project-python.yaml`,
`project-dart.yaml` or `project-flutter.yaml`, its `.envrc` and its setup scripts keep
working at its pin, where its own local CI keeps running them. A pin past this contract has
none of those workflows, so a bump without adopting fails closed. Adopting is one pin bump, `setup.sh refresh`,
moving workflow inputs and hooks into `project.toml`, moving its own `AGENTS.md` lines into
`.keroack/agents.md`, and deleting what the stubs replace and what the hooks read through
the pin: `.yamllint.yaml`, `.github/zizmor.yml` and the shared entries of `.prettierignore`.

A pin move past Infra `951316e1` gives every Python part's heavy, e2e and billable commands,
a `python-tests` component's included, pytest-rerunfailures' `--reruns`; `setup.sh refresh` never
re-renders a consumer's `pyproject.toml` or `uv.lock`, so the pin move's commit adds
`pytest-rerunfailures>=16.7` to the development dependencies of each Python project and
component and locks it, or those lanes fail on the unrecognized argument.

The pin move that drops the python-service `deploy/` scaffold leaves a service its images and
no deployment: its product platform declares that, and `keroack/cluster` applies it. Neither
`project create` nor `setup.sh refresh` touches a consumer's existing `deploy/` tree, which
stays the consumer's until it removes it; Argo CD runs none of it, so nothing is lost. The
refresh rewrites `build-image.yaml` to the build job alone, without the digest proposal and
the `Verify deployment` job, so drop that context from the repository's required checks, and
the `DIGEST_BOT_CLIENT_ID` variable and `DIGEST_BOT_PRIVATE_KEY` secret with it. A
`.keroack/images.json` that still maps `deployments` or `render_paths` fails the images
action as an unsupported field until both go. A service no longer provisions `kubectl` or
`kustomize`; a project that runs them itself names them in its `tools`.

The pin move that builds images on the estate's runners rewrites `build-image.yaml`. It runs after
`Quality` completes on `main` and on dispatch when repository variable `KEROACK_ARC_ENABLED` is
`'true'`, on the literal hardware-labeled ARC runner rendered from `.keroack/images.json`'s optional
`"runner"` field (default `ubuntu-24.04-2c-3g`), in the runner image, with Infra's `images` action
at the gitlink's commit. It uploads the image's OCI archive and receipt for a day and publishes
nothing. An admitted build may receive the cache-only robot. The estate publisher holds the
image-publisher credential. Drop the `CONTAINER_REGISTRY_USERNAME` and `CONTAINER_REGISTRY_PASSWORD`
secrets, set `KEROACK_ARC_ENABLED=true`, and declare one image in `.keroack/images.json`. In the
same commit, apply the Python template's `ENV` line to the project's recipe. Omit
`UV_COMPILE_BYTECODE` and set `UV_NO_INSTALLER_METADATA=1` to keep build-time timestamps out of the
image.

The pin move whose `.worktreeinclude` drops `.secret` stops copying a checkout's credentials
into the worktrees made after it: `setup.sh refresh` rewrites the file, and the `infra-drift`
hook fails until it does. Worktrees made before keep the `.secret` they copied until it, or
the worktree, is deleted. Work that needs a credential, such as a live proof, runs in the
checkout that holds `.secret` or receives the value through its environment.

A consumer whose root wrappers still speak the retired `ROOT KIND PROFILE ACTION` protocol
cannot invoke this contract's refresh through them. Its first adoption records the new
gitlink, verifies that the checked-out Infra HEAD equals it and is clean, then runs the
shared runner directly once from the consumer root:

```sh
bash third_party/keroack/infra/tools/cmd/project/setup.sh "$PWD" refresh
```

That direct invocation is an adoption operation after the explicit verification above, not
a route that skips the wrapper's trust checks in normal setup. After it, the refreshed
root's `setup.sh refresh --check`, `setup.sh verify --drift` and `setup.sh bump` use the
new protocol.

Adopting the shared Native first policy requires a pin containing that guidance,
`bash setup.sh refresh`, then `bash setup.sh refresh --check`. Annotate retained
project-owned scripts and sourced entrypoints using the
[native comment syntax and removal-trailer procedure](../README.md#native-first-procedure).
Record each wrapper removed during migration in that removal commit. That pin also
carries the `native-gap` hook, which holds every retained local command to the
annotation contract: once refreshed, `uv run --locked pre-commit run native-gap
--all-files` passes only after every project-owned entrypoint — shell, PowerShell
and batch scripts, `.envrc`, extensionless `bin`/`binx` commands, and the Python and
Node files of `tools`, `scripts`, `helpers` and `references` command bundles — opens
with its reason. Test trees, fixtures and the imported `tools/pytest` plugin stay
outside the gate, as do symlinks, submodules and binary content.

The pin move that detects each part's toolchain ([Detected parts](#detected-parts)) reads no
`kind` or `platforms` line: each part is what its files mark, as the old kind was.

| Old `kind`                                                                                    | Detected as                                                   | Marked by                                                                                                                  |
| --------------------------------------------------------------------------------------------- | ------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `python-workspace`                                                                            | the own part's `python`                                       | pytest's configuration                                                                                                     |
| `python-library`                                                                              | `python`, a package                                           | the same, and `[tool.hatch.version]` naming `path = "version.py"`                                                          |
| `python-service`                                                                              | `python`, a package and a service; images declared separately | the same, and a `docker-bake.json` target building the root `Dockerfile`; a tracked `.keroack/images.json` declares images |
| `dart-tui`, `flutter-app`                                                                     | `dart`, `flutter`, for the platforms it builds                | its `pubspec.yaml`, and its `platforms:` field or its platform directories                                                 |
| `go-module`, `rust-workspace`, `cmake-project`                                                | `go`, `rust`, `cmake`                                         | `go.mod`, `Cargo.toml`, `CMakePresets.json`                                                                                |
| a component's `python-tests`, `node-tests`, `dart-tests`, `flutter-tests`, `repository-audit` | the same name                                                 | pytest's configuration, `package.json`, `pubspec.yaml`, `.gitleaks.toml`                                                   |

Adopting it is one commit: `setup.sh bump COMMIT`, then `setup.sh refresh`, whose plan
(`project plan --root .`) lists the same lanes as before but for schema 11, which drops `kind` and
`layers`. Where the plan refuses a directory or a root that marks two toolchains, the component's
`path` names its marker file (`path = "Cargo.toml"`). A project that builds images commits
`.keroack/images.json`, which a service's starter holds by example, or Infra stops owning its
`build-image.yaml` and its development loses act and Docker. A test that
reads Infra's internals reads `scaffold/templates/registry.toml`, whose `[toolchains.*]` rows
replace `[kinds.*]`, and the fragments named for toolchains (`scaffold/agents/dart.md` for
`dart-tui.md`). `project create --starter STARTER` starts a project, in a destination holding its
marker alone too, which it keeps; `setup.sh refresh` starts none. The ignored lines go when
convenient: until then `setup.sh refresh --check` names them on its error stream.

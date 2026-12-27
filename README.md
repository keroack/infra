# Keroack infrastructure baseline

`keroack/infra` is the shared, project-agnostic baseline for Keroack repositories. It
provides safe project scaffolding, deterministic submodule management, version
stamping, image-reference helpers, and a framework-neutral two-environment service
layout.

The repository is source-visible but proprietary. It is **not open source**. See
[`LICENSE`](LICENSE) for the applicable restrictions and [`SECURITY.md`](SECURITY.md)
for private vulnerability reporting.

## Requirements

- Bash 5 or newer.
- GNU command-line tools on Linux and macOS; install current Bash and GNU tools with
  Homebrew on macOS. Windows is supported through Git Bash.
- Git 2.32 or newer.
- Real Git symlink support. On Windows, enable Developer Mode or use an elevated
  account and configure `core.symlinks=true` before checkout or scaffolding.
- jq, used by infrastructure and deployment scripts.
- Python 3.14 or newer and [uv](https://docs.astral.sh/uv/).
- [direnv](https://direnv.net/) to load the tracked `.envrc`, which activates the
  workspace `.venv` and supplies the `pip`, `pip3`, and `python3` entry points uv
  does not create. Provisioning installs direnv and hooks it into every shell the
  platform serves. Open a new shell after the first install so the interactive hook
  is active.
- Dart 3.14 when validating the Dart terminal-application scaffold.
- Flutter 3.50 when validating the Flutter application scaffold.
- A container client supported by the selected image action. Docker and nerdctl
  are preferred; other suitable clients are permitted where the tool supports them.
- Kustomize when rendering a generated service deployment.

Run the locked development setup from Bash:

```sh
bash setup.sh development
go test -count=1 -skip '^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)' ./...
uv run --directory tools/pytest --locked pytest
uv run --locked pre-commit run --all-files
```

The tracked `.envrc` asks the hook adapter for the view of this checkout's last commit (`.agents/hooks/run.sh view`) and loads the direnv library `tools/cmd/project/use-keroack.sh` from it, which loads installed packages from that commit's provisioning catalog and the machine's cache families (see [Caching](docs/caching.md)) in one engine call; an edit of the library, the engine or the catalog reaches direnv once it is committed. Managed package paths precede
ambient commands; the checkout's venv takes precedence over those paths.
Package variables replace any value the shell inherited, so a stale one never
outlives a pin. Put consumer-specific variable and path changes after the default loading
code in the tracked `.envrc`. No additional environment files load automatically.

The engine's script also watches `version.txt` and `.venv/pyvenv.cfg`. It exports the
exact leading-`v` `PROJECT_VERSION` independently of the venv and activates this
checkout's `.venv` when present. A missing or invalid version clears the export
with a diagnostic while venv activation continues. Noninteractive commands must
use explicit `uv run` or tool invocations because interactive shell hooks do not
run for them.
Missing or rejected package defaults leave version and venv handling available.
See [environment publication and direnv](docs/provisioning.md#environment-publication-and-direnv) for
activation, reload, and consumer adoption contracts.

`uv.lock` is part of the repository and must be updated in the same change as
`pyproject.toml` dependency changes. The `dev` group locks Ruff at the version its
pre-commit hooks run, so `uv run --locked ruff check --fix` and
`uv run --locked ruff format` apply the fixes those hooks report.

Infra keeps its disposable files, such as pytest and tool scratch, hook logs and
pending edit records, under one per-user temporary root: `${TMPDIR:-/tmp}/infra` on POSIX and `infra` in the
system temporary directory on Windows. It is created `0700` and refused when it is
a link, another user's, or writable by others. Its contents are disposable: the
host may age them out, as `systemd-tmpfiles` does after ten days. Infra never
exports the root to the processes it runs. Durable state, caches, and files
renamed atomically into place stay where they are.

The portable `.vscode/settings_recommended.json` is tracked. Scaffolding copies it
to the ignored `.vscode/settings.json` that VS Code loads, while preserving local
changes to that file on reruns.

## Provision host packages

`provision/packages.sh` is the public entrypoint. `provision/catalog.json` owns
packages, capabilities, pins, and probes. The provisioner is one Go engine, which
no commit carries: the root `install.sh` builds it from the checkout's sources
with the catalog's Go on first use, into the user's cache keyed by those sources
(`KEROACK_ENGINE_CACHE` moves it), then runs it. Go's own build cache makes a
rebuild after a change recompile only what changed; `engine-path` prints the
engine a checkout runs.

On Ubuntu 24.04/26.04 and macOS, select everything the platform has, or the
capabilities a project needs:

```sh
bash provision/packages.sh install all
bash provision/packages.sh install --capability python --capability uv
```

Use `plan all --format json` to inspect work, `install all --elevation never` to
prohibit escalation, and `verify all` to check readiness without installing.
Some capabilities may require explicit host elevation for native C++ or missing
Docker host prerequisites; the provisioner itself remains the user.

On Windows, where nothing else runs until Git Bash exists, the `setup.ps1`
bootstrap is the first entrypoint: rendered beside a project's `setup.sh` from
the canonical `scaffold/templates/base/setup.ps1`, it discovers full Git for
Windows and, finding none, installs it for the user through WinGet (`Git.Git`,
user scope, no elevation); without WinGet it stops with the manual
<https://gitforwindows.org> prerequisite. It then hands every task to the
adjacent `setup.sh` in that Git's Bash. The shared runner,
`tools/cmd/project/setup.sh ROOT TASK ...`, takes the same `install`,
`development`, `warm`, `doctor`, `refresh`, `bump` and `verify` tasks as on
POSIX: the consumer's Bash stub checks the pinned Infra gitlink before invoking
the shared runner, which provisions through
`provision/packages.sh`, whose root `install.sh` builds the engine. A first use
of `install`, `development` or `warm` needs no jq, Python or Go already on PATH.
`install` plans without jq; `development` and `warm` load the engine's activation
and install managed jq if it is still absent. The other tasks require jq on PATH
or available through activation and never install it. The bootstrap assumes a
trusted checkout materialized beside it: a genuinely new Windows clone still
needs real symlink support (Developer Mode or an elevated account,
`core.symlinks=true`) and
`git submodule update --init --recursive` before development, and installing Git
alone does not repair flattened links. Bash's reserved reboot status 194 crosses
to the outer PowerShell 3010; every other child status is returned unchanged.
Native Windows execution is deferred qualification: the Linux mocks and parsing
that test this handoff witness the logic only.

See [Package provisioning](docs/provisioning.md) for the command
grammar, capability lists, roots, probes, agreements, Docker/reboot handoffs,
and qualification boundaries.

Archive extraction preserves regular-file modification times. An existing ready,
receipt-owned direct archive can explicitly repair extraction metadata from
verified cached supply with `install PACKAGE --root UNIT=ABSOLUTE_PATH
--repair-extraction-metadata --elevation never`; follow the
[retained-root procedure](docs/provisioning.md#repair-archive-extraction-metadata)
to retain its original catalogue and root association.

The explicit `--fresh-frozen-flutter` command can prepare the exact frozen
schema-4 Flutter supply into a literally absent Linux x64 root using verified
cache only. Follow the [absent-root procedure](docs/provisioning.md#fresh-install-the-frozen-flutter-supply)
with the reviewed standalone engine and original catalogue projection.

## Agent configuration

Every repository's [`AGENTS.md`](AGENTS.md), Infra's included, is rendered: Infra's shared
sections (`scaffold/agents/base.md`), one `## Validation` section from the fragments of the
toolchains Infra detects in its parts, then the repository's own `.keroack/agents.md`, which
opens with its own
validation notes and holds its `## Repository map`. A pre-commit hook (`project map`) checks
that each item of the map opens with a path that exists and that the map names every top-level
directory. AGENTS.md keeps only what an agent cannot get from its harness, its rules or the
repository: command recipes and lane selectors live here and in each starter's README.

Infra keeps the rules and skills that sessions in Infra and scaffolded projects read;
role contracts and custom agent definitions belong to whatever coordinates a session's
work, not to Infra. Keep instructions specific and evidence current.

### Native-first procedure

The shared `## Native first` guidance requires an opening `# Native gap:` reason
for every production script or sourced entrypoint. Put horizontal whitespace and
non-whitespace reason text on the same line as the marker. Preserve a shebang at
byte zero and any Python encoding declaration in its interpreter-supported
position. Preserve consecutive opening PowerShell `#Requires` directives before
the reason. Put ordinary summaries, license text, ShellCheck directives and
executable code below the reason; leave no blank line before it.

Use legal native comments: Node uses `// # Native gap: Node has no built-in heap-snapshot growth comparison.`;
batch uses `@rem # Native gap: Windows needs Python discovery and module-path setup.`
before `@echo off`.

For a native replacement, review the staged deletion set and commit with Git's
native trailer option, substituting the repository-relative path and concrete
replacement command or facility:

```sh
git diff --cached --name-only --diff-filter=D
git commit -m 'refactor: replace wrapper with native feature' \
  --trailer 'Replaces: <path> -> <native feature>'
```

Repeat `--trailer` once for each removed wrapper path. Review the commit's deletions
against its parsed trailers:

```sh
git show --format= --name-only --diff-filter=D HEAD
git log -1 --format=%B | git interpret-trailers --parse
```

This is a commit and review requirement; the commit-message hook does not compare
trailers with deleted paths. Add trailers when removing wrappers; do not rewrite
earlier commits.

### Worktree files

The root `.worktreeinclude` and shared scaffold template select `.env`, whose values
are public, and never `.secret`: credentials stay in the checkout that holds them, so
work that needs one runs there or receives the value through its environment. Lanes
and supporting providers copy files that both match and are Git-ignored. Provider
copying is documented for
[Claude's Git-created workspaces](https://code.claude.com/docs/en/worktrees#copy-gitignored-files-into-worktrees)
and [Codex's local desktop workspaces](https://learn.chatgpt.com/docs/environments/git-worktrees#copy-ignored-local-files-into-managed-worktrees);
other provider surfaces must establish their own support. Inclusion does not
initialize submodules or dependencies; lanes initialize submodules, and their
first `uv run` or other setup command provides dependencies.

`.agents/worktrees` is a Git symlink to `.claude/worktrees`. Claude Code makes
worktrees only in a real `.claude/worktrees`, so a worktree made under
`.agents/worktrees/<purpose>/` goes there through the link and one folder holds
every worktree. Both paths stay ignored, and no clone holds the folder until a
worktree is made, so `check-symlinks` skips the link.

### Provider discovery

| Provider    | Instructions                       | Path-scoped rules                                                   |
| ----------- | ---------------------------------- | ------------------------------------------------------------------- |
| Claude Code | `.claude/CLAUDE.md` -> `AGENTS.md` | `.claude/rules/` links, on file access                              |
| Codex       | `AGENTS.md`                        | the hook, before a patch or a one-file read; again after compaction |
| Qwen Code   | `AGENTS.md`                        | `.qwen/rules/` links, on file access                                |
| Grok Build  | `AGENTS.md`                        | `.claude/rules/`, all at session start (its compatibility)          |
| Antigravity | `AGENTS.md`                        | `.agents/rules/`, `trigger: glob`, on file access                   |
| OpenCode    | `AGENTS.md`                        | `opencode.json` `instructions`: every rule, always                  |
| ZCode       | workspace `AGENTS.md`              | -                                                                   |

Codex's project hook runs `.agents/hooks/run.sh`, which answers through the pinned Infra's
`keroack-provision hook` with the project's rules for the files a call touches. Codex starts it through Bash only from a session whose working directory holds the checkout's `.git`, the name Codex takes for the project's root and keeps its sandbox from writing; any other session, below a checkout's top level or outside Git, is refused with status 1, since Codex tells a hook nothing of where its configuration lies. The adapter opens that `.git` by name and discovers no repository, so nothing written beside it is taken for one. The adapter runs the Infra commit the checkout selects, from Git's objects: the gitlink its index records, which the checkout's own Git directory holds for the submodule `keroack/infra` (`.git/modules/keroack/infra`), or the `HEAD` of Infra's own repository, which its committed marker names (`id = "keroack-infra"`). It exports that commit once into a view kept in that Git directory (`keroack-hook/<commit>`) and runs it there. It reads nothing below `third_party/keroack/infra` and runs no Git there, so a pin's checkout that is moved, modified, absent or holding untracked files changes nothing it runs, and Infra's own hook runs its last commit, not its working tree. It refuses with status 1 a pin its index does not record, a project that records no gitlink, and, when no view of that commit exists yet, a commit that Git directory cannot export, since none of its Git calls fetches. An existing view is used as it is. The hook starts `/bin/bash`, and before its first lookup the adapter drops from `PATH` every entry that is not absolute or lies in the checkout, by its physical name, and refuses when none is left. A checkout that is no project, holding no `.keroack/project.toml`, answers nothing. What it leaves to the user is stated in the consumer contract's [Pins](docs/consumer-contract.md#pins).

direnv loads the same view. The `.envrc` stub starts the adapter with `view`, which prints where the selected commit's view is kept and makes it when absent, and sources Infra's direnv library from there; the library runs that view's engine. The project's stub watches and reads nothing below `third_party/keroack/infra`, nor Infra's own working-tree library, engine or catalog, and loads only a view the adapter admits. Consumers watch the index of their current worktree, so an index-only gitlink change reloads the pinned environment at the next prompt. The stubs also watch the view's store `HEAD` and its log, which cover submodule updates and commits in Infra's own checkout. Where the Git directory cannot export the commit, direnv loads nothing of Infra, says what to run, and reloads once the store appears. Its residuals are stated with the hook's in the consumer contract's [Pins](docs/consumer-contract.md#pins).

Antigravity
takes no hooks per run, so `.agents/hooks.json` runs the guard an orchestrator lane names in
its hook environment variable before each tool and model call, with the event's words after it
(`pretool antigravity`, `invocation antigravity`); without one it reads the event and answers
allow, so no other session, machine or runner needs setup. No other project hook decides whether
a call runs. A harness runs project hooks only once trusted: Codex's trusted
project and `/hooks` review, Grok's `/hooks-trust` or `--trust`. Grok's compatibility switches
live in `~/.grok/config.toml` alone. Provider permissions remain native, and a tool permission
does not authorize publication. The Git pre-commit hook runs the configured hooks on every commit.

Portable `PLANS.md` and `TASKS.md` records own task evidence. Update them and any
exposed native task list at the same task transitions; record unavailable tools
or synchronization failures explicitly. The execution-memory guide maps known
provider tools without treating background-process or conversation lists as todos.
Project settings enable Claude's task tools and Qwen's native todo tool; restart
an existing session if its tool set has not refreshed. Runtime restrictions can
still make a tool unavailable. Existing consumer Qwen settings remain consumer-owned
on scaffold reruns.
Setup installs a native adapter as the pre-commit and commit-msg hooks that selects
the current checkout's locked interpreter and preserves existing user hooks. Bash
runs a preserved `pre-commit.legacy` or `commit-msg.legacy` hook before the
configured hooks, so its POSIX shebang also works on native Windows. The commit-msg
hook holds each subject to a Conventional Commit. Without a terminal, as for agents and Git clients, the adapter prints
failing hooks in full and one line counting the passing and skipped ones. It never manages execution
records. Both canonical records are Git-ignored local files; commits and pushes
leave them intact regardless of status. Setup preserves recovery snapshots created
by older hooks.

Claude detail plans use `.agents/plans`, Grok session plans remain provider-private,
and ZCode drafts use ignored `.zcode/plans`. ZCode workflow runs and drafts stay in
ignored `.zcode/workflow-runs` and `.zcode/workflow-drafts`; saved `.zcode/workflows`
definitions remain tracked source. The repository adds no record imports; its one
compaction hook re-arms Codex's rules.

### Rules, skills, and validation

`.agents/rules/` and `scaffold/skills/<category>/<name>/` own canonical consumer bodies (while
`.agents/skills/sync-upstream-skills/` stays Infra-only and `.agents/skills/` links only
Infra's own workflow skills from `scaffold/skills/keroack/`); `.claude/rules/`, `.qwen/rules/`
and `.claude/skills/` are real Git symlink projections. A rule's `paths` is a list (Claude Code,
Qwen Code) and its `globs` the same patterns as one comma string (Antigravity). Materialized
text targets are not equivalent imports. `.codex/rules/` holds Codex's command policy, not
conventions. Language rules are toolchain-scoped. Read only the matching
claimed file; Python also governs `pyproject.toml` and `uv.lock`, and Flutter
adds to the Dart base. Repository pins take precedence over language defaults.

The scaffold's managed-link maps own the skill and language-rule inventory: the
universal tier reaches every project, Dart additions reach projects with Dart or Flutter
parts, Flutter and Web additions reach Flutter parts, and opt-in tiers (`buf`,
`cloudflare`, `docker`, `playwright`, `stripe`, `tailscale`, `terraform`, `web`) are
selected through `project.links` in `.keroack/project.toml`. Inspect those maps and
the linked file rather than maintaining another name catalog. `draft-goal` is user-invoked, inspects
read-only, and returns a shortest-sufficient goal command without activating it.
The vendored `playwright-cli` needs Node 18+, which provisioning does not install.

Select validation from the changed behavior and affected boundaries. The
coordinator reconciles checks and independent review against the integrated
candidate. Structural guidance tests check discovery paths, schemas, tool access,
and parity; they do not demonstrate live discovery or model behavior. Infra's
broad pytest run uses grouped xdist scheduling capped at four workers or the
available CPU count.

### Test modes

A test's mode says what it may touch, and its marks name it: a test with none is light, and one
with several runs in the lane of the last in this order.

| Mode         | What it may touch                                                              | Its lanes run at                    |
| ------------ | ------------------------------------------------------------------------------ | ----------------------------------- |
| `light`      | memory alone: pure logic, in-memory fakes, widget trees                        | candidate, landing, weekly, release |
| `contract`   | committed fixtures it reads: schemas, recorded responses, golden files         | candidate, landing, weekly, release |
| `heavy`      | hermetic integration: files, subprocesses, local containers, no internet       | candidate, landing, weekly, release |
| `host`       | a heavy test that needs this machine's own services, such as its user systemd  | candidate, landing, weekly, release |
| `native`     | real browsers, containers and mounts under this machine's own user (Node only) | weekly, release                     |
| `e2e`        | the whole system: built binaries, browsers, simulators, local clusters         | candidate, landing, weekly, release |
| `billable`   | live services and paid keys                                                    | release, the user's grant           |
| `quarantine` | a heavy, end-to-end or billable test that proved unreliable, until it is fixed | asked by name only; it never blocks |

`scaffold/templates/registry.toml` holds the order, each mode's triggers and whether its lanes
block (its `[[modes]]` table), and each toolchain's selectors. A host lane runs on runner
`keroack-host`, which `act config` maps to act's `-self-hosted` platform: on the machine, outside
a job container. A bare test command runs the light tests alone:

- pytest: `@pytest.mark.contract` and the others; the configuration's addopts,
  `-m "not contract and not heavy and not host and not e2e and not billable and not quarantine"`,
  makes a bare run light, and a command-line `-m` replaces it.
- Dart and Flutter: `@Tags(['heavy'])` and the others; `dart_test.yaml` skips every mode's
  tags, and `--run-skipped --tags heavy` runs heavy tests.
- Rust: `#[ignore]`, and the function's name says which mode: `contract_`, `host_`, `e2e_` or
  `quarantine_` starts it, a billable test's holds `billable`, and any other is heavy. libtest's
  filters match substrings of a test's path, so no other test's path may hold those words.
- Go: `TestContract...`, `TestHeavy...`, `TestHost...`, `TestE2E...`, `TestBillable...`,
  `TestQuarantine...`. A root Go project can declare exact operator-only E2E tests in its
  marker ([consumer contract](docs/consumer-contract.md#detected-parts)).
- Node: a test's or suite's name starts with its mode, as in `heavy: ...`. A native lane runs on
  `keroack-host` in the host lanes' job, and where its part holds `native.expected`, one test name
  a line, fails unless its runner records each as passed
  ([consumer contract](docs/consumer-contract.md#report-identity)).
- CTest: the test's `LABELS`.

In a part that declares the heavy mode, `tools.heavy-linux` adds capabilities to
its Linux heavy lanes and to development and direct test commands on Linux.

A run's trigger selects the lanes: a pull request or a coordinator's gate is a candidate, a push
to main a landing and a tag a release, and the weekly full suite names its own
(`KEROACK_TRIGGER=weekly git act ...`). A candidate runs its light, contract, heavy, host and
end-to-end lanes, and a landing runs them again over its change since the last publication
point, selecting as a candidate does. The user's grant adds the billable lanes to any run, and a
quarantined billable test runs only with it. A lane that does not block reports its tests'
failure as a warning and passes.

A change reaches the part (the project or a component) whose tests rule claims each path it
changes, and every part through a path no rule claims, such as a manifest, a script or the
Infra pin (`keroack-provision project affected --base REF`). Given the commit a
change starts from (a pull request's base, a push's before, or a caller's `KEROACK_BASE`), a
lane that only syncs and tests runs where the change reaches its part, except a candidate's or
a landing's lanes whose tests its impact map records and a full stage's lanes, which all run; lanes with
checks of their own always run. A commit runs fast checks only (format, lint, secret and message
hooks); tests run in the quick check before landing, once per candidate, and are reused
afterwards. A coordinator gates a committed candidate by the plan's local CI with
`KEROACK_TRIGGER=candidate` and `KEROACK_BASE=REF`, and records a landed tip's impact map by it
without a base.

Where a part's toolchain records impact (Python's), a candidate or a landing runs only the test
files whose files the change reaches, by the impact map nearest its base: Infra's pytest plugin
records which repository files each test file imports, reads or lists. A change to a `uv.lock`
selects by component: Infra decodes both versions of the lock, reaches each package whose
records change and every package depending on it in either version, and runs whole each part
whose workspace member (the lock's package at the part's path, or any where the lock names none
at its own directory) is one of them, in every mode, whatever the map covers and at any stage,
and reaches no other part, mapped or not; a map's update re-records those parts whole. A lock it
cannot read, or one added or removed, stays a manifest. A gitlink moved, added or removed under
a component (an upstream an integration suite holds in its `.sources/`) runs whole, the same way,
every part at or beneath the deepest component holding it, and a change matching a component's
`reads` globs (`[components.<name>] reads = ["GLOB", ...]`, from the repository root: the files
beyond its own its tests run, such as a sibling suite's driver) runs that component whole.
Otherwise a change to a part's own
manifest or lockfile runs that part whole. A change to a project manifest or lockfile,
`.keroack/project.toml` or a gitlink the project itself holds, other than the Infra pin, runs every test, but for a
project of its own below the root (a directory holding its own `uv.lock`, such as a fixture or a
template), whose manifests select what reads them as any file's do. What such a change installs
may change what the tests load, so a map's update re-records the parts it reaches whole, from the
recordings of the run that validated them; where none completes, no map is recorded, and a later
change selecting by an older map runs those parts whole, the manifest change being in its drift. A move of
the Infra pin reaches what the widest of the Infra paths it changes reaches, by the registry's
`pin-reach` rows: `suites` runs every test of the modes of every such row it matches, whatever the map
covers (every mode a candidate runs), while `rendered` and `plan` add nothing to what the
consumer's own changed files select; the selection names the reach and its deciding path as `pin`.
Every mode a candidate runs selects by reach, at a candidate and at a landing alike. A lane whose
map covers its mode runs the test files its change reaches, unchanged ones included, as the part's
native mode collection lists them, with reached parts running whole where that selects fewer
tests. A lane whose map does not cover its mode (`mode uncovered`), or that has no usable map or
collection, runs the parts its change reaches whole, as does a reached part that records no impact.
A manifest change runs the parts it reaches whole in every mode, and registered pin, lock, gitlink
and read-input whole-part reach applies to every mode.

Each based candidate or landing lane prints `selection {json}` after its sync:
its map counts, reason, tree and drift, with `files` only when the reason is
`map`. Recorded lanes' recordings merge into the `impact` family; an incremental
map covers the modes its base covers, keeping its base's graph and counts where the
change reaches nothing, and the last full-run timestamp. The last required recorded lane writes
`impact {json}`; an incomplete merge prints `map not recorded (why)` and fails
nothing. A candidate without a CLI base executes all recorded lanes, but a
usable prior map can still make its merge incremental. Full
recording, including when no usable incremental predecessor exists, covers all
recorded modes; weekly and release stages force full recording. A map is a committed tree's: a worktree whose tracked files, index or submodules differ
from HEAD's, or that holds a file Git neither tracks nor ignores (an untracked `conftest.py`
changes what tests observe), selects and runs its tests but records no map, saying
`map not recorded (the worktree differs from HEAD: PATH...)`, as after a sync that rewrites a
tracked file, and a merge refuses it. A lane that selects no test, such as one whose map shows
no test of its mode reads the change, makes `project select` exit with status 3: its commands still run,
its tests do not, and it writes no report. A weekly or release run's lane runs every test.

Impact inventories come from pytest's own collection in each prepared part and mode, under the
mode's marker expression: a mode lists each test file holding a test its command selects, however
the test gets its mark, honoring `testpaths`, naming and collection hooks. Collection imports the
test modules; one that fails leaves the inventory incomplete. Test-first classification still recognizes explicitly named integration tests
outside that default collection. The prepared checks driver supplies a complete current
inventory to the data APIs. Missing, stale or incomplete discovery runs whole reached parts;
recording refuses to publish a map. Planning, merging and importing never launch pytest or
sync a project.
Recorded parts include every declared candidate mode and let the native runner select marks.
Selected native files run in each mode whose collection lists them, even when its recorded count was zero.
A scheduled file must report a completed count in its mode, including a real zero; failed
module collection cannot become a known empty unit. Each scheduled native command separately
proves that collection completed, including commands sharing the same files; collection errors
or a worker lost before collection refuse publication. Fully collected tests may fail assertions
and still supply useful recording data. An incremental part with no planned work retains its
prior counts.

A lane runs its tests confined as its mode's row says (`keroack-provision confine`). Offline,
light and contract tests run in a network namespace of their own with loopback up, and the
local Docker daemon's socket is hidden from them. Read-only, light and contract tests write
nothing but their runner's scratch, which their toolchain names (uv's cache, `.dart_tool`, cargo's
target directory) and fresh temporary directories; Landlock withholds every other write on
Linux, and the pytest plugin fails a test that writes, runs a subprocess or opens a socket,
whatever it catches, so a Python light test writes nothing at all. Beside each light lane, the
plan includes eligible lanes for the modes its part declares in `.keroack/project.toml`
(`modes = ["contract", "heavy"]` under `[project]` or a `[components.<name>]`, the modes beyond
light), following the registry's modes table (`hosts`, `once`, `triggers`) and the selected
targets' shards. A part declaring none plans no mode lanes. Each executed base light testing
entry finishes by asking its runner about the whole-part selection of modes the part does not
declare, even when ordinary selection is empty, under that entry's confinement. Go, Rust and
CTest list; pytest checks membership during collection; Dart and Flutter run one joined
selection; Node runs each undeclared mode separately. An unreached entry removed by scope runs
nothing; a whole run reaches every eligible part. Proof activity contributes no ordinary counts
or reports; an empty ordinary selection writes no ordinary report but can fail its proof.

Registry modes hold native selection in `select`; `mode-check` uses it for the proof, and
`mode-join` joins parenthesized selectors where supported. Component forms inherit these from
their parent. The optional planned `mode_check` runs after ordinary tests. Findings say
`<part> holds a <mode> test and does not declare that mode: add it to its modes`, followed by
native matching records (pytest's sorted node IDs). A selector-free finding says
`<part> holds a test of a mode it does not declare`, followed by those records. Dart/Flutter say
`<part> holds tests of a mode it does not declare, one of <modes>: <selector>: add that mode to its modes`:
the finding identifies the requested selector, and native output is on stderr. Every test lane
provides `KEROACK_TEST_MODES` and `KEROACK_TEST_SCOPE` (`root` or the component name); pytest
checks selected and deselected items, including inherited and hook-added marks.

Membership follows the registry lane's native selection within the
[mode proof's limits](docs/consumer-contract.md#detected-parts). Node's nested names
can belong to more than one lane: `heavy: suite > e2e: nested` requires both declarations.
Dart, Flutter and Node can execute a test they discover. The proof is required to find none;
a found selection fails even when its tests pass. It has no billable grant. Flutter's proof
runs in the VM and covers no browser-only registration. No lane, proof or `project test` runs
`integration_test/`, which Flutter runs only on a device and never beside unit tests:
`project test` refuses such a file as `unclaimed`. A Flutter project that selects the
Web runs its Chrome tests, and its Flutter test components', beside their light lanes and each
of those but the billable one, in entries of at most twelve test files each (`test-flutter-light-web-shard-1`,
`test-flutter-heavy-web-shard-1`, `test-client-light-web-shard-1`), each within
its mode's timeout (docs/consumer-contract.md, Lanes).

Billable tests run only with `KEROACK_BILLABLE_TESTS=1`, which the user grants for one run; no
standing budget runs them, a release's included, and credentials, a budget and a broad
selection never authorize them. A run without the grant leaves out every billable lane, which
its plan names as grant only. A granted run spends within the caller's budget,
`KEROACK_BILLABLE_BUDGET_USD`'s US dollars, where it gives one. The pytest plugin fails a billable
test before its setup without the grant; in a granted run with a budget, each names the most one
run of it may spend,
`@pytest.mark.billable(usd=0.05)`, and reserves it first from the run's ledger, failing there once
the budget would be passed. A caller that bounds a whole run, or several, names one ledger for it,
`KEROACK_BILLABLE_LEDGER`, in the directory `cache env --format json` names (`billable_ledgers`),
which git act's jobs reach at its own path; without one, each lane keeps its own. Dart and Flutter tests
call `test/support/billable.dart`'s `requireBillableTestsEnabled()` immediately before every
billable operation, setup and teardown included (Flutter reads
`--dart-define=KEROACK_BILLABLE_TESTS=1`, on the VM and in Chrome). Billable work happens only
inside gated tests or callbacks, never at import or registration; tag the owning suite so shared
setup stays excluded. A pre-commit hook rejects a tracked assignment of the opt-in or a budget, and
git act passes them and the ledger into jobs only from a caller that set them.

Every lane that runs tests reports each one's outcome in `.cache/lanes/<lane>.json` in the
checkout (the plan's `KEROACK_REPORT`), as `{"tests": [{"id", "outcome"}]}`, removing an earlier
run's before it starts, so a lane that selects no test leaves none: the pytest plugin
writes it; every other runner records its own account (`go test -json`, package:test's JSON file
reporter, libtest's and ctest's plain lines, Node's TAP), which the lane turns into the report
through the registry's `[reports]` filter. Each id is the test's identity in the repository
(`docs/consumer-contract.md` → Report identity). The pytest, Go, libtest and package:test
reports say too how far the run got (`complete`, false where the record ends before its runner's
own end, or where pytest lost an xdist worker, which exits 3 whatever its tests did), whether the
tests built or loaded (`build`, `passed` or `failed`, and where failed whether on
unresolved names alone, `build_cause`), and of each failed
test its `phase` (pytest's setup, call or teardown; elsewhere call) and `kind`: `assertion`
(an assertion or `pytest.fail`, Go's `Error` or `Fatal`, a Rust `assert` panic, a Dart
`expect`) or `error`. A field a report lacks is unknown, never an assertion's red. `project test`
writes `.cache/lanes/test.json` the same way whatever its status, joining its parts' reports:
`complete` is false where a part's tests never ran, or a part could not start or report, and absent
where a part does not say, and `build_cause` is `unresolved` only where every part whose build
failed says so (Go's from go/types' codes, which the engine reads after a failed run; a Node
test of a new export imports its module's namespace and asserts the export, so the code before
it fails by assertion, [consumer contract](docs/consumer-contract.md#report-identity)); a run
refused before its tests says why in `refused` (`size`,
`tools` or `unclaimed`, [consumer contract](docs/consumer-contract.md#report-identity)). A failed test of a heavy, end-to-end or billable lane is
retried by its runner's own retry where its toolchain's tests rule names one (Python's:
pytest-rerunfailures' `--reruns 1`). A test that then passes is flaky: the lane passes, and the
report names it in `flaky` for the coordinator, which opens a classification task; one that fails
every attempt fails the lane. Dart and Flutter retry only a test whose own metadata names
`retry`, which the report then names in `flaky` too; Rust and Go retry nothing. Elsewhere a flaky
test fails its lane, and a post-merge rerun on the same tree classifies it; coordinators
run no failed test. Every report names its `flaky` tests, none where its runner retries nothing.

A test marked `quarantine` runs in its lane's quarantine lane, which never blocks, until its owner
fixes it; `.keroack/quarantine.toml` names each: its `id`, as its lane's report names it, its
`owner` (the fix task) and `until`, the date its quarantine expires, after which its coordinator
reports it to the user, to demote the test or extend the date.

```toml
[[tests]]
id = "tests/test_sync.py::test_resumes"
owner = "task-1234"
until = 2026-11-05
```

A Python billable test marked `cassette` bridges the billable and contract lanes: a billable run
records its responses with vcrpy, the project's dev dependency, into
`cassettes/<module>/<test>.yaml` beside its module, and the contract lane replays them read-only and
offline, spending nothing, or skips the test until a cassette exists. A billable run replays a
cassette under a week old, recorded from its test's source as it stands, and records the others
again, reserving the test's spend first; the coordinator commits what it recorded. A recording keeps
credentials out: headers and query parameters named for them read `<redacted>`, and the value of
each variable `.secret.example` names, from the environment or `.secret` and eight characters or
more, reads `<NAME>`, as does what a replay sends in its place; a replay answers with the run's own
value where it has one, and a cassette that would still hold a value is refused.

Whole-project scaffolds and renders (`provision/internal/project/scaffolding_test.go`,
`scaffold_renderer_test.go`, `provision/cmd/keroack-provision/setup_powershell_test.go`),
package builds, fresh-environment pytest validation (`tools/pytest/tests/test_pytest_modes.py`),
rendered-workflow lint execution and Dart PTY compilation are heavy. Infra's Go test suites run
via `go test`, and the pytest plugin suite via `uv run --directory tools/pytest --locked pytest`.

## Scaffold a project

[New product](docs/new-product.md) is the whole path: one command,
`bash tools/cmd/project/workspace.sh --parent DIR --name NAME --mission TEXT STARTER:REPOSITORY...`,
creates a product's repositories from any starter in `scaffold/templates/registry.toml`. It
resolves this checkout's engine through `sh install.sh --checkout CHECKOUT engine-path`, then
invokes `project create --root DEST --starter STARTER` with this Infra checkout as its `--infra`
context.
It sets them up, commits them, runs their local CI and registers them with the coordinator as
one workspace. The
[consumer contract](docs/consumer-contract.md) says which files Infra owns in each, how its setup,
checks and CI behave, and how it updates.

## Pin and synchronize submodules

Register a submodule with plain Git, then commit the staged `.gitmodules` entry
and gitlink:

```sh
git submodule add --name keroack/infra https://github.com/keroack/infra.git third_party/keroack/infra
```

Check out the pinned full commit object ID inside the submodule before
committing; the committed gitlink is the registration.

Git checks out exactly the commits the repository's gitlinks record, at every depth, without
following or advancing branches; `setup.sh development` runs it, and a fresh clone can take
`--recurse-submodules` instead:

```sh
git submodule update --init --recursive
```

### Library consumer example

Pin a library with `git submodule add`, then declare it as an explicit
non-editable uv path source:

```toml
[project]
dependencies = ["shared-library"]

[tool.uv.sources]
shared-library = { path = "third_party/keroack/shared-library", editable = false }
```

This keeps Git responsible for the exact source revision and uv responsible for the
Python dependency graph.

## Versioning

Every project and shipped component follows Semantic Versioning 2.0.0
(<https://semver.org/spec/v2.0.0.html>). `version.txt` holds a project's only version, one line
in `vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]` form with no leading zeroes, and no manifest copies
it. `-dev.N` is intentionally omitted so SemVer 2.0.0 section 11 and PEP 440 pre-release
precedence stay 1:1 identical (`alpha.N < beta.N < rc.N < stable`). Every build reads
`version.txt` through its own tool and reports
`MAJOR.MINOR.PATCH[-(alpha|beta|rc).N]+<oid>[.dirty]` (build metadata `+<oid>[.dirty]` is
ignored for precedence): the commit Git abbreviates and `.dirty` while the tree has uncommitted
changes. A build that knows no commit reports `+unknown`: `go test` and `go run`, and a Python
package installed before its checkout's first commit.

| toolchain       | the release                                                                                                | the commit                                                          |
| --------------- | ---------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| Python packages | Hatchling's code source runs the Infra-owned `version.py` (`-alpha`/`-beta`/`-rc` -> PEP 440 `a`/`b`/`rc`) | Git; an sdist's `PKG-INFO`; `PROJECT_GIT_OID`                       |
| Rust            | the crate's `build.rs`                                                                                     | Git, over the watched code; `PROJECT_GIT_OID`                       |
| Go              | the root package embeds `version.txt`                                                                      | `go build`'s build information (12 digits)                          |
| CMake           | `file(READ)` sets numeric `MAJOR.MINOR.PATCH` in `project(VERSION)` and full SemVer define                 | Git at configure                                                    |
| Dart, Flutter   | the lane's `KEROACK_RELEASE` (Flutter `--build-name=${KEROACK_RELEASE%%-*}` numeric core)                  | the lane's `KEROACK_VERSION` (`-DPROJECT_VERSION`, `--dart-define`) |

In a project made of components, each component's own `version.txt` is that component's only
version: a lane at the component's path stamps it, the root's where the component holds none, a
Python package component's Infra-owned `version.py` reads the one beside it, and an image whose
descriptor names one as its `version` tags with it. A component-only monorepo (no detected root
toolchain and no image target defaulting to root `version.txt`) omits root `version.txt`;
interactive direnv leaves `PROJECT_VERSION` unset with no diagnostic.

Bump `version.txt` once per cohesive shipped change landing on `main` (resolved at landing so
parallel work does not collide; in component projects, bump every shipped component whose
behavior or build changes, including shared crates and contracts) and never modify or reuse a
released version:

- `!` or `BREAKING CHANGE:` bumps `MAJOR` (`MINOR=PATCH=0`).
- `feat:` bumps `MINOR` (`PATCH=0`).
- `fix:` or `perf:` bumps `PATCH`.
- Docs, test, style, CI, or chore-only changes do not bump.
- During initial development (`v0.y.z`), breaking changes and new features both bump `MINOR`
  (`PATCH=0`), bug fixes bump `PATCH`, and promotion to `v1.0.0` requires explicit owner
  authorization.
- Pre-release suffixes (`-(alpha|beta|rc).N`) are opt-in only, started or advanced when
  explicitly requested until promoted to stable `vMAJOR.MINOR.PATCH`.
- Release Git tags use `vX.Y.Z[-PRERELEASE]` (root projects) or
  `<component>/vX.Y.Z[-PRERELEASE]` (component projects), where `<component>` is the key
  `[components.<name>]` of `.keroack/project.toml`, not its path or its image's name.

`Quality` makes them. The first commit of `main` whose checks pass with a version newer than the
component's newest tag becomes that version's GitHub Release, which carries the tag. Its notes
are the messages of the commits since the previous one: what a breaking change asks for first,
then features, fixes and performance, each with its commit, and maintenance folded away. Notes on
one change, or on a few of one kind, give the reasons too, save a paragraph that opens with `Bump
version.txt`. A version that no commit passed with gets none. A release that fails leaves the checks
green and an error on the run's page: run the `Project checks` job of that commit again, which GitHub
refuses once `main` has another workflow file, or let the next push to `main` that passes with the
same version get it. Nobody creates, moves or deletes a release tag by hand.

The `semver-versions` pre-commit hook (`provision/packages.sh project check-versions --root .`)
enforces three deterministic checks: strict SemVer 2.0.0 format on declared `version.txt` files
(root when required or present, declared components, and `.keroack/images.json` targets, leaving
non-component schema files untouched), monotonic advancement (`new > old`) whenever a declared
`version.txt` changes against base or `HEAD`, and release-tag parity. Bumps remain
human/agent-authored with no auto-bump bot and no per-commit bump gate.

A lane exports `KEROACK_RELEASE`, `KEROACK_VERSION` and `KEROACK_BUILD_NUMBER` (the commit
count, Flutter's integer build number) from the tree it checks, and the images pipeline
passes `PROJECT_GIT_OID` into every image build, whose context holds no Git metadata. A virtual
uv project, which builds nothing, fills the version uv requires with `0.0.0`.

## Build images

The portable batch pipeline uses `tools/cmd/images/build.sh` on a host, in a
container, or through a thin Action. A static Bake recipe and
`.keroack/images.json` declare independent targets and selected committed sources.
Docker is the default image client; nerdctl uses explicit containerd routing, a
prepared pinned BuildKit builder and standalone Buildx. The images action provisions
the shared tools under act; the
[image backend contract](docs/container-builds.md#nerdctl-backend) identifies
nerdctl runner prerequisites.
Actions expose JSON receipt paths; core scripts emit stdout.

The maintained batch adapter is `.github/actions/images`. The images stub of each consumer that declares images, identical but for its pin, calls it at the commit its gitlink records, on the estate's runners; it receives no image-publisher credential and publishes nothing (admitted `main` jobs may receive a cache-only credential staged privately around the build).
The estate's publisher delivers the images it exports, and the service's product platform
deploys them.

The version-independent build-input reference names the selected committed tree.
Its exporter creates the exact Docker context, including clean gitlink-pinned
submodules and only their recorded selected patches. The supplied commit must be
checked out; dirty selected paths and any selection covering `deploy/` fail.

These actions do not source `.envrc` or reference files, infer GitHub variables, log
in to registries, detect `ACT`, or make an ambient push decision.

See [`docs/container-builds.md`](docs/container-builds.md) for the canonical unified
build flow, registry layer caching, and Dockerfile cache mounts.

## Local application validation

The wrapper runs Linux/amd64 jobs in the upstream Ubuntu image pinned by the
catalog digest. Each job provisions its required pinned tools. Repository-scoped
uv, pre-commit, Pub, action-source, and verified archive caches survive edits;
validation cache-server data remains scoped to the full checkout snapshot.
The cache cleanup collects them with the other families. See [`docs/local-act-validation.md`](docs/local-act-validation.md) for
commands, retention, credential isolation, and native-platform evidence limits.

A macOS or Windows target lane, which act cannot run, runs natively on its own host after
`setup.sh development`: `bash third_party/keroack/infra/provision/packages.sh project run --root .
--lane ID` runs one lane of that host's plan whole, its sync once, then its commands and tests,
confined as on Linux where the host can (elsewhere it warns and runs them unconfined), in what
git act would pass a job of the caller's environment with the lane's capabilities' provisioned
tools activated, as `packages.sh env` activates them.

## Service promotion

A service builds its images and holds no deployment. Its product platform holds
each tier's prerequisites in `deploy/overlays/<tier>` and workload sources in
`deploy/workloads/<tier>`. `keroack/cluster` validates the sources, applies the
prerequisites and renders the tenant's `AppProject`, one workload `Application`
per product and tier, and the Promoter objects. The management cluster's shared
Argo CD reconciles the workloads. Every environment runs the same image set.

Development promotion is automatic after health succeeds. Production uses
manually approved proposed-branch pull requests, gated by development. Source
Hydrator and GitOps Promoter are still pre-stable components, so the operating
model is fail-closed and reversible.

See [`docs/service-promotion.md`](docs/service-promotion.md) for the ownership model,
branch contract, platform prerequisites, pilot, and audited break-glass procedure.
See [`docs/cluster-architecture.md`](docs/cluster-architecture.md) for the target
cluster policy, product mesh boundaries, initial-site exceptions, and progressive-delivery
roadmap; `keroack/cluster` owns the concrete inventory and lifecycle, and product
platforms consume it as a pinned submodule.
See [`docs/publication.md`](docs/publication.md) before making this repository public.
See [`docs/branch-protection.md`](docs/branch-protection.md) for the disabled-first
`main` ruleset activation and rollback procedure.

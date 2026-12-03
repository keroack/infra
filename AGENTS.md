<!-- Rendered by Infra. Put project instructions in .keroack/agents.md, then run `bash setup.sh refresh`. -->

# Agent instructions

**Language:** Respond in English exclusively, regardless of the user's input language.

These instructions serve one intent: code that is native-first, polymorphic
where behavior really varies, and lean, so that an agent or an engineer can act
on it correctly after loading little. Where rules pull against each other,
authorization and secret opacity come first, then the requested outcome and
verified contracts, then behavior proven by tests, then economy of code and
prose. The pinned Infra is `keroack/infra` at `third_party/keroack/infra`; in
Infra's own repository it is the repository itself.

## Authorization and secrets

- Answers, reviews, diagnoses, and plans are read-only unless state changes are
  requested. Implementation authorizes reversible local changes, validation,
  and owned local commits within scope. Destruction, irreversible actions,
  external writes, costs outside delegated tasks, and scope expansion need
  separate authorization.
- Live values in `.secret`, credential stores, and secret-bearing environment
  variables are opaque: never read, reveal, test, copy, or migrate them through
  model-visible tools. Use names, schemas, fakes, or redacted metadata. `.env`
  is not opaque: it holds the non-secret half of the same configuration, such
  as a public key whose private key is in `.secret`, so read it to learn what
  `.secret` pairs with.

## Change conventions

Deliver the requested outcome across affected implementations, callers, tests,
docs, configuration, templates, and generated forms. Preserve unaffected
contracts; replace superseded behavior directly, retaining compatibility only
when requested or required by a verified contract. Fix incorrect paths that
compromise the outcome; omit unrelated cleanup and speculative abstractions.

## Native first

Better is simpler, reused, cached, deterministic and polymorphic: the fewest
lines and the least to know. Reach first for the language's types and standard
library, then the tool's own configuration, lockfile, cache, test selector,
generator and checker, then an existing dependency; write code, a script or a
wrapper only where none serves, and delete what a native facility replaces.
Keep one source per fact, which each tool reads its own way. A change leaves
fewer production lines than it found, or its handoff says why; test lines may
grow. The pinned Infra's docs record the estate's choices, such as
`docs/caching.md` for caches; follow them rather than choosing again.

Every production script or sourced entrypoint opens with a nonempty `# Native gap:`
reason explaining the missing native facility, using legal native comment syntax
after required interpreter preambles. When a native facility replaces wrappers,
record one `Replaces: <path> -> <native feature>` commit trailer per removed wrapper.
Review the deletion set against the trailers.

## Source clarity

Name artifacts by purpose; execution ordinals belong in records unless the
artifact owns the order or version. Express behavior in code, names, and types.
Keep prose only when required or needed for a non-obvious public contract,
safety invariant, constraint, or rationale; remove affected misleading prose.

## Test-driven development

Change behavior test first: write or extend the smallest test that fails without
the change, see it fail on an assertion rather than an import or setup error,
then make it pass; a bug fix starts by reproducing the bug. Each test proves an
acceptance criterion or a fixed bug: none passes before the change, mirrors the
implementation, or covers trivial code. Undoing any changed code hunk must fail
a changed test; drop code no test needs. Pin untested behavior with a
characterization test before refactoring or replacing it. Remove or skip a test
only with the requirement it proves, and report it.

## Polymorphism

Variation is data. Variants that differ only in values share one table,
registry, or configuration file that code reads. Variants that differ in
behavior each get a type behind one interface, chosen in a single dispatch
that the compiler, type checker, or linter proves exhaustive; no fallback
hides a missing variant. Callers use a variant's properties and methods: only
that dispatch asks which variant it holds, so no other conditional tests a
variant's kind, platform, environment, or provider. A new variant is one new
row or type with no caller edits, and it passes the interface's tests, which
run parametrized over every variant. Introduce the table or interface with
the second variant, not the first.

## Lean by design

Lean is a goal in its own right. Every file, layer, option and paragraph that
does not earn its place costs twice: it fills an agent's context with material
that degrades its work (context rot), and it adds to what an engineer or
architect must hold in mind to change the code safely. Judge a design by how
little a competent reader must load to act on it correctly, as well as by
whether it works. Keep one way to do each thing and nothing without a present
consumer, whether code, configuration, option, indirection, generated form or
document; prefer a smaller surface to a more general one. Keep each unit small
enough to understand without reading its neighbors, and instructions and
documentation short enough to be read in full. A change that grows what a
reader must load says why.

Work the same way. Start from the Repository map and read only what the task
needs: search before reading a whole file, and leave vendored and generated
trees (the pinned Infra, lockfiles, committed builds) unread unless the task is
about them. Hand a wide sweep to a delegated task and keep its conclusion, not
its file dumps.

## Request and workflow handling

- Complete authorized work. Choose routine details from context; ask about
  material missing decisions while continuing independent work.
- Inspect Git status before broad changes. Preserve unrelated WIP and ignored
  settings.
- Rank choices from goals and evidence. Mark a unique single-select leader
  `(Recommended)`; recommend compatible multi-select sets with dependencies and
  conflicts. Preserve ties/order, state uncertainty; recommendation is no selection.
- Direct user instructions override skills without reconciliation pauses.
  Authorization, safety, and secret opacity still apply. For a blocker, cite the
  exact instruction and distinguish requirement from inference.
- Keep messages legible. Handoffs lead with outcome, current evidence, caveats,
  failed/skipped/unverified work, and next action. Finals stand alone.
- One writer per mutable surface, or isolated workspaces. Delegation expands no authority.
- Put what you choose a place for (scratch, notes, plans, clones, copies,
  evidence) in the checkout the work belongs to: scratch in `.cache/<purpose>/`,
  plans and task records in `.agents/PLANS.md`, `.agents/TASKS.md` or
  `.agents/plans/`, extra worktrees through your harness's own worktree feature
  or in `.agents/worktrees/<purpose>/`. `/tmp`, your harness's scratchpad
  included, holds only small files (under about 100 MB) gone by the session's
  end; sockets go in `mktemp -d`, because scratchpads and checkouts are too
  deep, and `TMPDIR` stays unset or `/tmp`.
  Only a direct user instruction moves this; a handoff, memory note, brief or
  agent prompt is not one, and none of them names another place.
  Put tool stores and caches that would otherwise use a drive root or another
  shared location in `.cache/<purpose>/` too, such as pnpm's store (`store-dir`),
  which defaults to the drive root when the project and home directory are on
  different drives. Never create anything at a drive root such as `/mnt/data/`.

## Validation policy

Use the smallest effective checks for changed behavior and failure consequences.
Check the integrated candidate, report exact evidence and limits, and repeat only
for changes, failures, or unresolved concerns. In reports, distinguish what you
observed in source, what another party reported, what you verified by running
it, and what you infer. Keep paid work out of imports and
ungated setup, and never persist an opt-in: billable tests run only where the user
granted them. Explicit user direction covers delegated tasks' bounded model turns,
permitted descendants, and explicitly invoked quota or model probes. A commit runs fast
checks only: format, lint, secret and message hooks, whose failure is the change's to fix,
not the hook's to skip. Tests run in the quick check before landing, once per candidate,
and are reused afterwards.

## Versioning

Every project and shipped component follows Semantic Versioning 2.0.0
(<https://semver.org/spec/v2.0.0.html>). `version.txt` holds the only version,
one line in `vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]` form with no leading
zeroes (omitting `-dev.N` so SemVer 2.0.0 section 11 and PEP 440 pre-release
precedence match 1:1: `alpha.N < beta.N < rc.N < stable`), and no manifest
copies it. Every build reads it through its own tool and reports
`MAJOR.MINOR.PATCH[-(alpha|beta|rc).N]+<oid>[.dirty]` (build metadata is
ignored for precedence); the pinned Infra's README, Versioning, says how each
toolchain does. In a project made of components, each component's own
`version.txt` is that component's only version, which its lanes, its Python
package's `version.py` and an image naming it in `.keroack/images.json` read;
component-only monorepos with no root toolchain and no image defaulting to root
`version.txt` omit root `version.txt`. Outside a checkout, `PROJECT_GIT_OID`
names the commit. Interactive direnv exports `version.txt`'s exact value as
`PROJECT_VERSION`; a missing or invalid version clears it with a diagnostic,
while a component-only monorepo without root `version.txt` leaves it unset
quietly.

Bump `version.txt` once per cohesive shipped change landing on `main` (resolved
at landing so parallel work does not collide; in component projects, bump every
shipped component whose behavior or build changes, including shared crates and
contracts) and never modify or reuse a released version: `!` or
`BREAKING CHANGE:` bumps `MAJOR` (`MINOR=PATCH=0`), `feat:` bumps `MINOR`
(`PATCH=0`), `fix:` or `perf:` bumps `PATCH`, and docs/test/style/ci/chore-only
changes do not bump. During initial development (`v0.y.z`), breaking changes
and new features both bump `MINOR` (`PATCH=0`), bug fixes bump `PATCH`, and
promotion to `v1.0.0` requires explicit owner authorization. Pre-release suffixes
(`-(alpha|beta|rc).N`) are opt-in and only started or advanced when explicitly
requested until promoted to stable `vMAJOR.MINOR.PATCH`. Release Git tags are
`vX.Y.Z[-PRERELEASE]` (root projects) or `<component>/vX.Y.Z[-PRERELEASE]`
(component projects). The `semver-versions` hook checks declared `version.txt`
format, monotonic bumps, and release-tag parity.

## Validation

Run `bash setup.sh development` once: it provisions the project's tools, syncs and installs the
hooks. When tests exist, `uv run --locked pytest` runs the light ones; a mark names a test's other
mode (`contract`, `heavy`, `host`, `e2e`, `billable` or `quarantine`, the pinned Infra's README,
Test modes), and `-m heavy` runs the heavy ones. Billable ones run only with
`KEROACK_BILLABLE_TESTS=1`, where the user granted them; each names the most one run of it may
spend, `@pytest.mark.billable(usd=0.05)`, which a granted run's budget holds it to. A billable test
marked `cassette` also replays, in the contract lane, the responses a billable run recorded (vcrpy
in the dev group). A light test writes no file, runs no subprocess and opens no socket, which its
lane refuses: mark such a test heavy.

Native here: `pyproject.toml` configures every tool, uv's dependency groups and `uv.lock` hold the
dependencies, and pytest's fixtures, `parametrize` and marks shape tests before any helper does.
Model variants with `enum`, dataclasses and `typing.Protocol`, cache with `functools.cache`, and
read data with `tomllib`, `json` and `importlib.resources`. mypy's `exhaustive-match` fails a
`match` that misses a variant; a `case _:` hides one from it, so name each variant.

Read the pinned Infra's `docs/container-builds.md` before changing the image workflow; the
project's product platform deploys its images (`docs/service-promotion.md`).

Run `bash setup.sh development` once: it provisions the project's tools and installs the
hooks. The Go lane runs `go vet ./...` and golangci-lint's `exhaustive` (a switch over a
type's constants names each one; a `default` does not count), then the light tests; a test's
name says its other mode (`TestContract...`, `TestHeavy...`, `TestHost...`, `TestE2E...`,
`TestBillable...`, `TestQuarantine...`), `go test -count=1 -run '^TestHeavy' ./...` runs the heavy ones, and billable ones
run only where the user granted them. A light test writes nothing but its temporary directory,
which its lane refuses otherwise: make such a test heavy. gofmt runs with the other formatters in pre-commit.

Native here: `//go:embed` carries files, such as `version.txt`; `slices`, `maps`, `sync.OnceValue`
and `testing/fstest` come before a helper; table-driven tests run each row through `t.Run`; Go's
own build cache is the cache.

Dart 3.13 and Flutter 3.47 validate the application templates. Hosted Service pipeline
CI runs the pinned native image checks.

## Repository map

`keroack/infra` is the proprietary tooling and template baseline Keroack repositories pin at
`third_party/keroack/infra`; public visibility grants no open-source rights. Read the linked
topic before changing its surface: it owns the detailed contract.

- `ci/`: `ci/Dockerfile` runs Infra's own BuildKit Bake CI checks declared in `.keroack/ci.json`
  and `docker-bake.json`.
- `scaffold/`: `scaffold/templates/` holds static project content and the registry, which
  the engine's `project create` and `project refresh` render, and `scaffold/agents/` the
  instructions every AGENTS.md renders. Read `README.md` → Scaffold a project.
- `provision/`: the engine, its committed builds, and `provision/catalog.json`, which owns
  provisioning identities. Read `docs/provisioning.md` and `docs/naming-register.md` before
  changing them.
- `tools/`: `tools/cmd/images/build.sh` is the image batch interface and `.github/actions/images`
  its public adapter (`docs/container-builds.md`).
- `docs/`: the contracts. Read `docs/service-promotion.md`, `docs/cluster-architecture.md`, and
  `docs/branch-protection.md` before those surfaces; never add secrets or cluster bootstraps to
  templates.
- `tests/`: `tests/{contract,lifecycle,provision,scaffold,workflows}/` own the
  domain suites.
- `tofu/`: `tofu/modules/<module>/` holds the OpenTofu modules consumers call through the pin,
  each with its interface's descriptions and its `tests/`, which
  `TF_DATA_DIR=$PWD/.cache/tofu/<module> tofu -chdir=tofu/modules/<module> init -backend=false`
  then `tofu test` run against mock providers (`docs/cluster-architecture.md`).

`.agents/` owns neutral rules and skills; provider directories are thin discovery adapters with
provider-compatible projections. Read `README.md` → Agent configuration before adapter changes.

# Package provisioning

The provisioner installs a user-first development toolchain for fresh hosts and
new consumers. One compiled Go engine serves Linux, macOS, and Windows on x64
and ARM64. Capability availability is explicit: supporting an engine platform
does not imply that every upstream SDK supports it.

Ubuntu 24.04 and 26.04 are the supported Linux releases. macOS follows the
selected vendors' supported releases. Windows targets Windows 11 and Server
2025 where the selected capability supports Server; Docker Desktop does not.
There is no historical installation migration, compatibility alias, or host
retirement pipeline. Managed versions coexist until separately retired.

The package authority is [catalog.json](../provision/catalog.json). Public
identities and naming rules live in [naming-register.md](naming-register.md).
Desktop preferences and unrelated applications remain outside this repository.

## Job image provisioning

An install in a job declaring `KEROACK_JOB_IMAGE_CATALOG` requires the full
lowercase SHA-256 of the exact validated catalog bytes. The engine refuses
invalid metadata or a different catalog before package provisioning starts.
The bootstrap may already have obtained Go or built the engine.

With the marker present, an absent engine key can be built and earns a notice
after promotion. An existing entry must be a physical, executable file. A
selected engine runs once and its failure ends the bootstrap. The verified
Go archive retains its recovery rule for a corrupt cached download.

After successful package provisioning, a separate notice counts the selected
dependency closure and names packages installed in that phase. Failures and
handoffs retain their native diagnostics and status. Hook selection and native
installation are reported separately in the lane.

## Commands

The checkout package entrypoint is [packages.sh](../provision/packages.sh),
which forwards to the root [install.sh](../install.sh), the sole Go bootstrap
on Linux, macOS and Windows, and then the native engine.

```text
install|verify|plan [--capability NAME... | PACKAGE [VERSION] | all]
                    [--root INSTALL_UNIT=ABSOLUTE_PATH]...
                    [--package-execution host|ci]
install accepts --elevation ask|never|allow
install PACKAGE --root INSTALL_UNIT=ABSOLUTE_PATH --repair-extraction-metadata
install flutter --root flutter=ABSOLUTE_PATH --fresh-frozen-flutter --elevation never
plan accepts --format human|json
env [--format json|nul] [--cache] [--package-execution host|ci]
config path|show|get|set|validate|schema|init ...
cache env|status ...
catalog outdated
```

```bash
bash provision/packages.sh plan --capability python --capability uv --format json
bash provision/packages.sh install --capability python --capability uv --elevation never
bash provision/packages.sh verify --capability python
bash provision/packages.sh install --capability dart --capability flutter-native --elevation never
bash provision/packages.sh plan --capability dart --capability chrome --format json
bash provision/packages.sh install all --elevation never
bash provision/packages.sh install flutter --root flutter=/opt/keroack/flutter
```

On Windows, use the generated consumer's `setup.ps1`, rendered from the canonical
[template](../scaffold/templates/base/setup.ps1) beside its `setup.sh`:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\setup.ps1 `
  install --capability python --capability uv --elevation never
```

The bootstrap discovers full Git for Windows and, if missing, installs it through
WinGet (`Git.Git`, user scope, no elevation). Without WinGet it stops with the
manual <https://gitforwindows.org> prerequisite. It launches the adjacent
`setup.sh` in that Git's Bash, preserving each argument, including empty strings,
quotes and backslashes. The Bash stub checks the pinned Infra gitlink and invokes
`tools/cmd/project/setup.sh ROOT TASK ...`; provisioning then uses `packages.sh`
and `install.sh`. Bash's reserved reboot status 194 maps to outer PowerShell
3010; every other child status is returned unchanged. Direct package commands,
including `plan` and `verify`, run through `packages.sh` in Git Bash.

PowerShell's execution-policy override applies only to that process; it neither
grants administrator authority nor changes the persistent policy.

The bootstrap assumes a trusted materialized checkout: enable real symlink
support (Developer Mode or an elevated account and `core.symlinks=true`) before
checkout or scaffolding, and run `git submodule update --init --recursive` before
development. Installing Git does not repair flattened links. Native Windows
execution remains deferred qualification: Linux mocks and parsing witness the
handoff logic only.

Low-level package install, plan and verify commands require a selection.
Generated setup's `install` and `development` use the project's development
capabilities; an explicit `install` selection overrides those defaults. `all` selects
every catalog package the platform has, but the suppliers of the capabilities the
machine provides itself: the machine configuration's `provision.host`
(`KEROACK_PROVISION_HOST` for one run), such as `docker` where Docker is the
host's. Help lists the capabilities available on the current native platform.
Capability names can differ from package IDs: PowerShell supplies `pwsh`; Git
supplies `bash` or `git-bash`.

Repeat `--capability NAME` to select capabilities. These selections cannot be
combined with a positional package, version, or `all`. The engine resolves the
union of capability suppliers and transitive dependencies once per execution,
deduplicates packages, and checks platform availability and root overrides before
probing or mutation. An install uses one existing installation lock for the
complete union: on POSIX, its layout's state root's (`package-installation.lock`
under `$XDG_STATE_HOME/keroack/infra`), which act's lane containers of one catalog
share while each has its own home. A second install into the same layout waits for
the first, up to 30 minutes, then fails naming the root; on Windows the lock is the
user's, waited 30 seconds, which already serializes all of that user's installs. On
POSIX, an install also locks each resolved selected root, and recovery each root of its
pending transaction, deduplicated and ordered by canonical physical identity, through
`.NAME.keroack-root.lock` beside root `NAME`, outside its payload: installs from
different state layouts into one physical root wait for each other the same way,
while unrelated roots proceed independently.
Capability selection reaches internal capabilities such as `flutter-native`;
positional operations retain their catalog-declared direct-operation restrictions.

Managed versions are exact catalog pins. An optional install version must match
the catalog's version-argument policy; `latest`, channels, and partial versions
do not choose a different managed payload. Verify accepts no version. Native
package managers use catalog-declared observational versions where exact
historical installation is not their contract.

### Planning and elevation

`plan` reports the resolved selection, catalog digest, roots, readiness, intended
mutations, and privilege requirements without downloading, installing, taking
installation locks, accepting agreements, or publishing environment. Human
output is the default. JSON is an informational snapshot, not an executable
authorization document; install resolves and validates again under its lock.
A blocked selection returns a nonzero status. JSON (schema 2) retains the
original `selection` and includes structured `capabilities` plus
`selection_identity`. Explicit capabilities are sorted and deduplicated in the
identity; `all`'s names the capabilities the machine provides. The identity is
informational and does not replace package ownership or recovery context.

The default elevation policy is `ask`. The engine requests approval only when
the selected missing host prerequisites need privilege. Without an interactive
affirmative answer, that operation is blocked. `never` prohibits privilege
escalation; `allow` explicitly authorizes necessary host elevation. Neither
option bypasses operating-system permissions or guarantees that a host supports
the requested package.

Managed payload installation remains in the originating user process. Windows
elevation is limited to a named host operation, such as WSL enablement, or to a
vendor installer's own supported elevation path. The entire provisioner is not
restarted as administrator. Linux privileged commands use a physically resolved
`sudo -n` after policy approval, so the package operation cannot unexpectedly
prompt for a password. Hosts without a usable privilege route fail explicitly.

An already-ready selection needs no install capacity or elevation just to be
verified. `install` can still repair the user's environment publication for a
ready package; `verify` does not.

### Repair archive extraction metadata

Regular files extracted from TAR (gzip or XZ) and ZIP retain their archive
modification timestamps, including the precision the format supplies. Extraction
order does not determine freshness. Metadata errors fail extraction.

An explicit `install PACKAGE --root UNIT=ABSOLUTE_PATH
--repair-extraction-metadata --elevation never` repairs an already-ready,
receipt-owned direct-archive root. It requires one positional package ID, its
explicit root, no version, and no companion roots. Capabilities, `all`, `verify`
and `plan` cannot request this operation. Every dependency must already be ready;
only the selected package is repaired and published. Ordinary ready installs
continue to leave payload metadata alone.

Repair reads only the selected archive's digest-named download-cache entry,
verifies its catalogue SHA-256 and size bound, and extracts a private copy. A
missing or corrupt entry fails without downloading or changing the active
payload. Root resolution, the installation lock, ownership and receipt identity,
content/mode/link checks and environment publication protections still apply.
Archive-seeded content or mode differences are refused even when an ownership
inventory or generated-cache policy would otherwise accept them. Unowned roots,
changed receipts, conflicting unknown files and unsafe links are preserved.

The operation stages the original archive and uses the existing managed
replacement/publication transaction. Artifact bytes and modes are retained;
regular-file mtimes come from the archive, and transaction/ownership records are
renewed. Existing declared generated caches may be discarded during replacement.
It installs no host prerequisites. Publication failures use normal rollback;
interrupted/conflicting transactions retain their normal recovery requirements.
Do not edit an SDK or run its tools during repair: provisioning locks do not
serialize arbitrary external writers.

For a retained root, use the reviewed corrected engine with the **original
verified catalogue**, not a newer checkout's selection. Existing `--infra TREE`
selects the Infra tree supplying that catalogue independently of the engine's
source. Before running, independently check the engine/source association,
catalogue digest, selected package/artifact, cached archive digest and filename,
remembered root, owner, receipt, and unchanged manifest/lock bytes. Preserve the
original root's data/state locations. Ordinary catalogue loading and commands
require schema 5. Only the validated explicit repair command additionally accepts
schema 4's unchanged runtime contract, which has no `actions` table or package/
artifact `upstream` fields. It applies the same file, wire, identity, graph and
runtime-policy validation, retains the original schema and raw-byte digest, and
restricts the loaded catalogue to repair. Other schemas and mixed schema
semantics fail before runtime mutation. Rewriting the catalogue or substituting
newer package identities is not an extraction-metadata repair. On Linux the
bounded invocation is:

```bash
env XDG_DATA_HOME="$RETAINED_DATA" XDG_STATE_HOME="$RETAINED_STATE" \
  KEROACK_DOWNLOAD_CACHE="$VERIFIED_DOWNLOAD_CACHE" KEROACK_CACHE_OFFLINE=true \
  GITHUB_ACTIONS=true GITHUB_ENV="$REPAIR_OUTPUT/provisioned-environment" \
  GITHUB_PATH="$REPAIR_OUTPUT/provisioned-path" \
  timeout --kill-after=10s 600s "$CORRECTED_ENGINE" confine --network off -- \
  "$CORRECTED_ENGINE" --infra "$ORIGINAL_INFRA_TREE" \
  install "$PACKAGE" --root "$UNIT=$RETAINED_ROOT" \
  --repair-extraction-metadata --elevation never
```

These variables name independently verified absolute paths and the original
package/unit; `REPAIR_OUTPUT` is an existing task-owned output directory. Its
GitHub publication files avoid shell-profile changes. Do not use the historical
engine, which lacks the repair option, or a newer catalogue that selects another
artifact. No timestamp normalization, manual `touch`, bootstrap patch, derived
lock timestamp or generic force/reinstall operation is part of this procedure.

For retained Flutter preparation, separately authorized work may then regenerate
`packages/flutter_tools/.dart_tool/package_config.json`, if necessary, by running
the SDK's adjacent Dart from `packages/flutter_tools` with the shared `PUB_CACHE`
and network disabled:
`dart pub get --offline --enforce-lockfile --suppress-analytics`. Manifest and
lock bytes must remain unchanged. Independently recheck the complete
supply/root association, package roots, genuine manifest/lock freshness,
snapshot/stamp/framework identity and updater prerequisites before a separately
bounded ordinary-launcher identity probe. Successful repair alone grants no
launcher readiness or native qualification.

### Fresh install the frozen Flutter supply

`install flutter --root flutter=ABSOLUTE_PATH --fresh-frozen-flutter --elevation never`
is a cache-only compatibility command for Linux x64 and this exact frozen supply:

| Input                                 | Required value                                                     |
| ------------------------------------- | ------------------------------------------------------------------ |
| Original Infra catalogue source       | `ebb3ccaa92acbb0013b859c3061ce7c5faba967f`                         |
| Raw schema-4 catalogue SHA-256        | `ec2ddd0195474ec4ede09d668e8c6d740fb7a5d60162b83912f4e6695c59dbfe` |
| Package / artifact / platform         | `flutter` / `flutter-linux-x64` / `linux-x64`                      |
| Flutter / framework                   | `3.47.4` / `9584c6713b324636289d067944a46fd6b49df14b`              |
| Adjacent Dart                         | `3.13.3`                                                           |
| Archive SHA-256                       | `5b45f0ceda99b9bebdc873e7e69f6450aeb4c30f454b505e2e62fc9255a907d3` |
| Independently required archive length | **1,576,174,568 bytes**                                            |

The original catalogue's `size: null`, bytes and digest stay unchanged. The
additional exact-length check does not enter package receipt or ownership
identity. Re-encoding or altering the catalogue, even with equivalent JSON,
fails. Ordinary loading remains schema-5-only; the existing extraction repair
loader retains its separate contract. The fresh loader authorizes only this
explicit install, never ordinary install, help, env, verify or plan. Versions,
capabilities, `all`, companion roots, repeated flags, other packages/platforms,
elevation other than explicit `never`, and extraction repair combinations fail
before installation locks, root access or probes.

Use a reviewed, published standalone engine built from the support candidate,
with its source OID, compiler/build inputs and binary digest independently
recorded. Materialize `provision/catalog.json` directly from the original Infra
commit into a task-owned physical `ORIGINAL_INFRA_TREE/provision/catalog.json`;
verify its raw digest without rewriting it. Engine source and catalogue source
are distinct. Existing `--infra` selects this original projection; no consumer
pin change is required.

Before installation, independently verify the physical digest-named cache file,
its SHA-256 and exact length, original dependency closure readiness (Git and its
Bash requirements), normal root-selection/publication context and at least the
catalogue's 8,589,934,592-byte disk requirement. Bind every path below to verified
absolute paths. The frozen preparation layout is
`G=<cache-root>/toolchains/4ac18d6cb1edc289/ec2ddd0195474ec4`,
`R=G/data/keroack/packages/flutter`, with state at `G/state`. Refresh the absence
of `R`, the selected journal at
`G/state/keroack/infra/replacements/linux-x64-flutter.json` and the named
historical stage before running. Any pending transaction or publication authority
is a refusal: this command never recovers it. An occupied or ready root, a link
(including a dangling link), changed ancestors or a late collision is preserved.
Do not edit the root or run SDK tools concurrently.

```bash
env XDG_DATA_HOME="$G/data" XDG_STATE_HOME="$G/state" \
  KEROACK_DOWNLOAD_CACHE="$VERIFIED_DOWNLOAD_CACHE" KEROACK_CACHE_OFFLINE=true \
  GITHUB_ACTIONS=true GITHUB_ENV="$PREPARATION_OUTPUT/provisioned-environment" \
  GITHUB_PATH="$PREPARATION_OUTPUT/provisioned-path" \
  timeout --signal=TERM --kill-after=10s 600s \
  "$PUBLISHED_ENGINE" confine --network off -- \
  "$PUBLISHED_ENGINE" --infra "$ORIGINAL_INFRA_TREE" \
  install flutter --root "flutter=$R" --fresh-frozen-flutter --elevation never
```

`PREPARATION_OUTPUT` is an existing task-owned directory; its GitHub publication
files avoid shell-profile changes. Cache-only supply is enforced by the session
independently of the offline environment flag. Missing, corrupt or wrong-length
supply fails without network fallback or SDK execution. Dependencies must already
be ready; only Flutter is installed and published. The existing lock, private
stage, strict extraction, normal receipt/owner, staged readiness, no-replace
rename, publication, completion and rollback apply. Preserve the primary exit and
record ordinary bounded process-group cleanup separately; stop on conflict or
timeout. An interrupted transaction requires separately scoped normal recovery,
never a fresh retry or manual deletion.

Afterward, independently inspect the new owner/receipt, completed transaction,
publication outputs, exact framework/Dart identity and genuine manifest/lock/
snapshot/stamp freshness. Do not manufacture timestamps or reuse historical
owner/token identities. Source/Mock acceptance of this command does not establish
current cache bytes, successful native preparation, launcher readiness, GUI
applicability, loading, qualification or activation. Independent candidate review
and upstream publication precede preparation; supply acceptance and any SDK
package-configuration preparation or launcher observation remain separate gates.

## Capability lists and platform availability

Every selection is a capability list or `all`. The registry
(`scaffold/templates/registry.toml`) lists what every project develops with
(`[project] develop`), what each toolchain and option adds and where it develops
(`capabilities`, `hosts`), and what each lane and target provisions; Infra's CI and actions list
their own. A contract test resolves each registry list on every platform it is
used on.

| List                       | Capabilities                                                                       |
| -------------------------- | ---------------------------------------------------------------------------------- |
| Development, every project | bash, direnv, gh, git, jq, node, pwsh, python, ripgrep, uv                         |
| + python-service           | act, docker                                                                        |
| + dart-tui                 | dart                                                                               |
| + flutter-app              | flutter                                                                            |
| + rust-workspace           | rust, sccache                                                                      |
| + go-module                | go, golangci-lint                                                                  |
| + cmake-project            | cpp, sccache; Linux only                                                           |
| Hooks quality              | bash, git, jq, node, pwsh, python, uv; each part's quality capabilities            |
| Repository audit           | bash, git, gitleaks                                                                |
| Dart verification          | bash, dart, git, jq, python, uv                                                    |
| Flutter VM tests           | flutter, jq; python and uv for the own part                                        |
| Flutter Chrome shards      | the VM entry's capabilities plus chrome                                            |
| Flutter builds             | bash, flutter, git, jq, python, uv; android and jdk, or flutter-native for natives |
| Image builds               | bash, docker, git, jq                                                              |
| End-to-end qualification   | act, bash, docker, gh, git, jq, kind, kubectl, python, uv, yq                      |

Host, container, local act, and GitHub Actions resolve the same lists; Actions is
a publication target, not another platform identity.

All six engine platforms have the core Python, infrastructure-test, and
Kubernetes deployment capabilities. Current upstream artifact gaps restrict:

- Flutter and the Android SDK to Linux x64, both macOS architectures, and
  Windows x64.
- Docker and kind to those four platforms plus Linux ARM64; Windows ARM64
  Docker Desktop is not claimed as a supported stable capability.
- Host-native Flutter targets to their matching operating system. Mobile and web
  builds have their own catalog bindings.
- Helm and OpenTofu to Linux x64, available explicitly with `--capability helm`
  or `--capability tofu`, or a part's `tools` table. Each uses its
  verified official archive and file-identity receipt, publishes its managed root
  on `PATH`, and shares the download cache. Readiness invokes neither, and
  qualifies no Kubernetes cluster or infrastructure.
- Compose's standalone `docker-compose` to Linux x64 and ARM64, available
  explicitly with `--capability docker-compose` or a part's `tools` table. It is
  the release's own executable at its exact pin, verified by its digest and
  receipt and published from its managed root on `PATH`. It is no dependency of
  `docker`, whose readiness still checks `docker compose` through its own CLI,
  and no default or warm selection names it, so a consumer that selects nothing
  downloads, installs and probes nothing for it, with two qualifications: an
  unfiltered `env` verifies an owned Compose installation where one exists, and
  every plan reports the catalogue's new digest. The
  ARM64 executable is pinned by its digest alone: its version output has not
  been observed.
- Backblaze B2 CLI (`b2`) to Linux x64, Linux ARM64, and Windows x64, available
  explicitly with `--capability b2` or a part's `tools` table. Each uses the
  release's standalone executable at its exact pin, verified by digest and
  receipt and published on `PATH`. Non-`linux-x64` executables are pinned by
  their published digests alone.
- Contabo CLI (`cntb`) to Linux x64, Linux ARM64, macOS x64, macOS ARM64, and
  Windows x64, available explicitly with `--capability cntb` or a part's `tools`
  table. Each uses its verified official archive and file-identity receipt,
  publishes its managed root on `PATH`, and shares the download cache.
  Non-`linux-x64` archives are pinned by their published digests alone.
- Stripe CLI (`stripe`) to Linux x64, Linux ARM64, macOS x64, macOS ARM64, and
  Windows x64, available explicitly with `--capability stripe` or a part's
  `tools` table. Each uses its verified official archive and file-identity
  receipt, publishes its managed root on `PATH`, and shares the download cache.
  Non-`linux-x64` archives are pinned by their published digests alone.

The Talos CLI (`talosctl`) is available explicitly across all six engine
platforms with `--capability talosctl` or a part's `tools` table. Each uses the
release's standalone executable at its exact pin, verified by digest and receipt
and published on `PATH`. Non-`linux-x64` executables are pinned by their
published digests alone.

Some capabilities, such as rsync and sqlite3, are the Linux distribution's own
packages and exist on Linux alone: apt installs a missing one with host
elevation, and each is ready once its command resolves, whatever its version.

The catalog and native `help` output are authoritative; this document does not
maintain a second package-version table. Selecting an unavailable capability
fails before mutation. No x64 emulation silently stands in for ARM64.

## Versioned managed roots

Each managed install unit uses `Packages/UNIT/VERSION`, where `VERSION` is its
owning package's effective catalog pin, or its platform baseline when unpinned.
Different versions coexist. Each checkout's passive environment selects its
pin's verified installation; global user publication reflects the last explicit
installation. Installation and publication retain their existing locks.

| Platform | Packages                                                | State                                                 | Download cache                                  |
| -------- | ------------------------------------------------------- | ----------------------------------------------------- | ----------------------------------------------- |
| Linux    | `${XDG_DATA_HOME:-$HOME/.local/share}/keroack/packages` | `${XDG_STATE_HOME:-$HOME/.local/state}/keroack/infra` | `${XDG_CACHE_HOME:-$HOME/.cache}/keroack/infra` |
| macOS    | `${XDG_DATA_HOME:-$HOME/.local/share}/keroack/packages` | `~/Library/Application Support/xyz.keroack.infra`     | `~/Library/Caches/xyz.keroack.infra/infra`      |
| Windows  | `%LOCALAPPDATA%\Keroack\Packages`                       | `%LOCALAPPDATA%\Keroack\State`                        | `%LOCALAPPDATA%\Keroack\Cache\infra`            |

Windows resolves per-user Known Folders through the operating system rather
than trusting ambient environment values. Native/vendor applications retain
their platform-owned locations.

An initial `--root UNIT=ABSOLUTE_PATH` chooses that unit's exact payload root,
without appending a version. Successful
installation remembers explicit roots per catalog, in
`State/catalogs/CATALOG-SHA256/root-overrides-PLATFORM.json`; defaults stay implicit,
and an installed default root selects itself. Later invocations with that catalog must
agree. Moving an established root is rejected, not treated as a new installation.
Overrides must name selected units.

Rust owns both `cargo/VERSION` and `rustup/VERSION` at its Rust pin. Python's
`python/VERSION` and Android's `android/VERSION` use their own pins; their uv and
Android CLI dependencies use those packages' independent pins. Manager-internal
layouts remain beneath these roots. Versions must be portable path components:
separators, traversal, colon/ADS syntax, trailing dots and Windows device names
are refused. Case aliases and ambiguous unit owners are rejected.

An occupied default version address must have the same package, unit, platform
and managed payload identity. A changed artifact or component policy at the same
version is a preserved conflict. Use disjoint exact overrides for that catalog.
A rustup update at the same Rust version needs both `--root cargo=…` and
`--root rustup=…`. Android tool updates at the same NDK version need
`--root android=…`.
Same-identity repair retains staged verification and rollback. Selected roots
must not overlap, including Windows case aliases.

A legacy owned `Packages/UNIT` blocks a nested default installation before any
directories are created. Its payload, receipts, remembered roots and pending
transactions remain intact. Install the new catalog into a disjoint exact
override. Returning to the canonical default requires separately authorized
retirement of the legacy installation after its users have drained, then a fresh
install. macOS's former `~/Library/Developer/Keroack/Packages` base is left intact.
Frozen Flutter and extraction-metadata repair retain their exact explicit roots.

Remembered roots belong to one catalog digest, so a changed catalog, even by one byte,
remembers none and resolves each unit to its default. Passive `env` resolves every unit of
the platform, so while any unit's default sits under a legacy owned `Packages/UNIT`, whether
the host uses that unit or not, it returns its watch-only snapshot naming that parent; and
`project test` refuses tools that resolve to no installation. Once per host and catalog,
from any checkout at the new pin:

1. Plan the new catalog at the previous catalog's roots, its
   `State/catalogs/OLD-SHA256/root-overrides-PLATFORM.json` as `--root UNIT=BASE` pairs:
   `bash provision/packages.sh plan all --root UNIT=BASE...`. A package whose payload
   identity is unchanged plans `ready` there, and the new catalog shares that payload.
2. Remember the ready ones, downloading nothing and changing no payload or shell profile:

   ```bash
   env GITHUB_ACTIONS=true GITHUB_ENV="$OUT/provisioned-environment" \
     GITHUB_PATH="$OUT/provisioned-path" \
     bash provision/packages.sh install --require-ready --capability NAME... \
     --root UNIT=BASE... --elevation never
   ```

   The capabilities select the packages that planned `ready`, the roots are their units'
   pairs, and `OUT` is an existing task-owned directory whose files take the publication
   in place of the profiles. The publication writes the new catalog's
   `root-overrides-PLATFORM.json` and prepares this checkout's sccache frontend.

3. Install each remaining unit under a legacy owned parent, and each remaining unit the
   host uses, at a disjoint exact root: its new `VERSION` beside the old one where its pin
   moved, a new override where its identity changed at the same version. Retiring a legacy
   installation, separately authorized, takes its unit out of this step.
4. Check that `env --format json` reports no `error` and that `verify` passes for each
   project's capabilities (`project install-args --root PROJECT --` lists them). Other
   checkouts at the pin share the record; an explicit install in each prepares its own
   sccache frontend.

Flutter requires a writable ASCII-simple root without whitespace or special
characters. Windows does not substitute an 8.3 alias. If the default path is
unsuitable, choose a safe root on the first install.

Node, npm, and npx come from verified official Node archives. There is no NVM
installation or NVM environment. Global npm packages use `NPM_CONFIG_PREFIX`
under `state/user-data/npm`, outside the replaceable Node payload, and
`NPM_CONFIG_MIN_RELEASE_AGE=7` keeps npm from resolving a package version published in the
last seven days ([Consumer contract](consumer-contract.md)).

Rust retains rustup for toolchain management. Its managed roots are distinct from persistent
Cargo user data. The engine fetches the pinned channel manifest from `https://static.rust-lang.org`
and checks the probe's `channel-manifest-sha256`. A pin change carries the digest published in
`channel-rust-VERSION.toml.sha256` with it. The engine selects the host's profile and extra
components declared by `native_bootstrap` (minimal with Clippy and rustfmt). It verifies the
first archive with a URL and digest in rustup's order, zstd, xz, then gzip. It stages those
archives, the manifest and its checksum in a private mirror inside
the Rustup stage. The pinned installer gets only local `file://` distribution and update URLs.
The engine removes the mirror when the installer returns. After an interruption, the next
installation that recovers the transaction removes its mirror. A successful install writes a receipt.
`CARGO_INSTALL_ROOT` points at `state/user-data/cargo`, and `CARGO_HOME` at the `cargo` cache
family's folder ([Caching](caching.md)), by default that same folder, so registries and
user-installed Cargo tools survive a toolchain replacement.
`RUSTUP_TOOLCHAIN` selects the absolute managed toolchain, avoiding rustup's
implicit stable-channel selection, `RUSTUP_AUTO_INSTALL=0` makes a stray channel request
fail at its caller instead of installing into the managed root, and
`CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE=7 days` keeps Cargo from resolving a crate version
published in the last seven days ([Consumer contract](consumer-contract.md)). Rust depends on sccache, which publishes its
verified native frontend as `RUSTC_WRAPPER` and on `PATH`. The default package
execution policy is `host`; explicit install prepares the frontend without starting
a server or replacing a ready SDK. Passive environment discovery requires that
frontend's current ownership record, its own verified engine copy and the raw executable.
The `images` action explicitly selects `--package-execution ci` when provisioning image tools
under act, retaining the raw wrapper and job-owned server in act jobs. Package
execution policy is separate from `project plan --execution` and is never inferred
from the OS or CI environment variables.

Native environment JSON captures optional `managed_sccache` metadata with activation.
Every present record requires `schema: 1`; bounded consumers reject missing or unknown
schemas before owned admission. This wire version is independent of frontend identity.
`state: "none"` explicitly admits no managed compiler service; a caller must also reject an
effective `RUSTC_WRAPPER`. An absent field means unsupported or unknown, including failed
activation, and grants no such admission. `state: "managed"` carries the verified frontend
in `bindings.RUSTC_WRAPPER`, its directory in `path`, `ensure` as
`[frontend, "--prepare-guarded"]`, and `compiler_environment` as
`[["KEROACK_SCCACHE_ATTACH_ONLY", "1"]]`. A bounded caller validates these original bindings
against its effective environment, runs that exact preparation before its guardian, then
applies the compiler environment to guarded work. It never repeats activation after a failed
report. Preparation uses existing storage when a validated Cargo context is inherited;
a cold caller must prepare before binding. Install and passive discovery do not start storage.

Cargo compilations share sccache's own
per-user cache outside any replaceable payload. Python publishes the `generated` cache family's
`PYTHONPYCACHEPREFIX`, outside the replaceable interpreter, and Go the `go-build` and `go-mod`
families' `GOCACHE` and `GOMODCACHE`, the ones direnv, lanes, act and the cache cleanup's units
set, so Go run outside a project's environment builds and downloads there too, not in its own
defaults; a machine configuration that does not load publishes none of them, nor `CARGO_HOME`,
and nor does a job act runs, which holds the folders act's configuration binds.
Android user data and useful external language caches are not old runtime
versions and are not removed with a replaced payload.

Replacement stages and verifies the new payload before making it active. Only
proven-owned superseded payloads may be removed after successful publication.
Unknown files, invalid ownership metadata, unexpected links, and concurrent
changes are conflicts to preserve and report, not permission for recursive
cleanup. One stage goes whole: a first install's that failed before its
ownership manifest, which never became active and carries its transaction's
marker; the marker goes last, so recovery finishes a removal cut short. Otherwise
one failed first install would stop every later install into its layout. A stage
whose package had a previous root, or without its transaction's marker, is
preserved. Recovery of an interrupted current transaction is part of that
contract; importing older receipt formats or installation layouts is not.
There is no general uninstall or pruning command for host installations.

The catalog's `generated_caches` declaration makes narrow in-SDK tool state
disposable during replacement: Flutter `bin/cache`,
`packages/flutter_tools/.dart_tool`, `.pub-preload-cache` and `.git`, Python `__pycache__`
directories beneath originally owned interpreter library directories, and the empty
`extensions` directory Chrome makes beside its executable when it runs with extensions on. The
declaration is sealed into the installed ownership manifest; a package name
alone does not authorize deletion. Generated regular files and directories in
those namespaces may change and will be downloaded or regenerated as needed.
Archive-seeded links must retain their exact identity, and newly introduced
links or reparse points are conflicts. Cleanup freezes the accepted inventory
before deletion and reuses it on interrupted cleanup; it does not adopt new
files during replay. Project files and external npm/Cargo data remain protected.
Changes elsewhere, including direct rustup modifications, still block replacement
and are preserved for explicit resolution.

## Readiness, installation, and recovery

The engine resolves the complete dependency/capability closure and probes every
selected package before mutation. Probe states are `ready`, `absent`,
`mismatch`, and `blocked`. Verify fails any non-ready result. A blocked initial
probe prevents installation and environment publication for the selection.

`install --require-ready` publishes only when the complete selected closure is already ready
under the existing installation and SDK-root guards. It rejects explicit versions, repair
and fresh-install options, and refuses pending or unsafe replacement recovery state without
replaying it. A refusal installs or downloads nothing and publishes no profile or frontend;
coordination lock files may be created. Successful publication can prepare the native
sccache frontend for the exact physical Infra source without changing SDK payload bytes.
An active bounded caller performs this preparation before its one original passive `env`
capture; environment discovery itself remains passive and a failed capture is never repaired
or repeated.

Preflight computes the mutation set before evaluating required disk space,
privilege, and agreement mechanisms. Unknown destination-volume facts fail
closed instead of substituting the engine's state volume. Installation follows
dependency order and probes each result before publishing it. Failure, a
required reboot, or a session-refresh handoff stops dependent work. Successful
earlier packages are not rolled back solely because a later package fails.

Running `install` authorizes the selected catalog-declared noninteractive
agreements, including Android SDK, Docker Desktop, Visual Studio, and WinGet
source/package terms where applicable. Unsupported acceptance mechanisms block
before selected-package mutation. There is no separate Android consent variable
or fabricated agreement evidence ledger.

The Android SDK's components (build-tools, the platform and the NDK) install
through Google's Android CLI (`android sdk install`), the cataloged `android-cli`
package: its own executable, pinned and checked by digest like any other, since
the command-line tools' launcher would download the CLI's latest build. It runs
with `--no-metrics` and a private `ANDROID_USER_HOME`, where it unpacks its
runtime, removed after the run. The CLI presents the SDK's terms itself, with no
separate license step.

Current package receipts, incomplete markers, ownership manifests, and
transaction journals have distinct roles. A receipt alone does not prove
runtime readiness. Direct executables require exact digests; SDKs additionally
check their declared metadata and bounded semantic probes. Native C++
prerequisites are checked for the actual requested target.

Environment publication and managed replacement must recover as one consistent
operation with corroborated publication authority. Profile and task-owned GitHub
event-file recovery also requires the original publication context. Ownership manifests (schema 2)
record the package's effective version; schema-1 manifests remain readable as they
are. A transaction journal and its publication authority record the catalog's
raw-byte digest and effective version beside the exact active, stage and previous
roots; recovery with another catalog stops naming the original one, and a changed
publisher context names the original publication targets. A changed context,
independently changed file or Registry value, or different previous-runtime owner
stops recovery and preserves the pending transaction. Retry in the original context
or explicitly resolve the preserved conflict before another serialized install.
Runner-file publication records its intent before appending. Interruption when
an append may be visible retains the journal, authority and roots for explicit
resolution. Recovery leaves both the original and later step files untouched.
A confirmed zero-byte failure uses the normal private-state rollback. A package
whose publication committed durably can finish private cleanup after step rotation.
If its publication lock release or private replacement cleanup fails after that commit,
the install fails and reports the committed package and completed runner appends.
If both fail, the install reports that outcome once and includes both causes.
The same cleanup diagnostic applies when a later install resumes cleanup.
Locks coordinate provisioner processes, not arbitrary editors, SDK processes,
or other filesystem writers; this is not an operating-system-wide transaction
or a promise that external applications cannot modify the active SDK.

## Environment publication and direnv

`env` passively reports installed packages across the current catalog, independent
of any selection. Missing, incomplete, unsafe, or mismatched installations contribute
no activation. It does not install, repair, download, take provisioning locks,
execute shell activation hooks, or write profiles, Registry, or GitHub files.
Necessary interpreter discovery is bounded and offline. `--cache` adds, in the
same call, the cache families' variables from [`config.toml`](caching.md) (a
family's replaces a package's, as Cargo's home does) and watches the configuration
files and the engine's own catalog and executable; a configuration that fails to
load turns the snapshot into a watch-only failure. `config` and `cache` read and
write machine policy; see [Caching](caching.md).

When both verified SDKs are admitted, Flutter's bundled Dart leads standalone Dart on the
native and Actions paths.

JSON contains `variables`, ordered `paths`, and `watch_files`, never a dump of
the inherited environment. `--format nul` emits alternating NUL-terminated
key/value fields: `PATH`, `WATCH_FILE`, or a package activation variable, ending
with empty `DONE`. `--format sh` writes the same as `export` lines for a shell, and
`--format direnv [--root DIR]` as direnv stdlib calls (below). Rejected
remembered-root state returns a watch-only snapshot with a JSON `error`, a final NUL
`ERROR`, or for direnv a `log_status` beside its watches, instead of activation. That
snapshot returns zero so direnv can watch for state repair; `--format sh` fails.
Other failures return nonzero without partial output.

Infra's `.envrc` and the scaffold's are stubs of a few lines. Each starts the hook adapter with `view`, which prints where the view of the Infra commit the checkout selects is kept and makes it when absent. Each watches the `HEAD` and its log in the Git directory that holds the view, loads the direnv library `tools/cmd/project/use-keroack.sh` from the view with `source_env`, and calls `use keroack` from the project root. The consumer stub also watches the index beside the Git directory's `modules/` directory, including in a linked worktree. Infra's own stub selects `HEAD`. direnv compares watched timestamps to the second. Where no view exists, the stub prints what to run, and direnv reloads once the store appears. The library evaluates the one script the engine writes for it (`env --format direnv --cache --root
.`): direnv stdlib calls, `watch_file` for the engine's inputs, the configuration,
the project's Git `HEAD` and configuration, `version.txt` and the
venv, an `export` per package and cache variable over any value the shell inherited (so a
stale value never outlives a pin), `PATH_add` for the managed paths, `PROJECT_VERSION` from
`version.txt`, and the project's `.venv` as `VIRTUAL_ENV` ahead of them. A consumer whose `.envrc` predates
the stub adopts it with the pin bump (`setup.sh refresh`); setup reads the same
environment as `env --format sh`. Loading never synchronizes or repairs the submodule and reads nothing of its checkout: the library and the engine are the recorded commit's.

The consumer remains the root for `version.txt`, `.venv`, and `.direnv`. The engine
refuses variable names a shell must not take (`PATH`, `IFS`, `BASH_ENV`, `LD_*`,
`DYLD_*`, `DIRENV_*` and the like), quotes every value, and spells Windows paths as Git
Bash takes them: POSIX for `PATH` and watches, mixed for tools. The script is evaluated
only once complete, so a failed engine leaves only a `log_status` of what to run.
Consumer overrides belong after the stub in the tracked `.envrc`. No `.env`,
`.envrc.local`, or shell-startup file is loaded implicitly. The venv is activated, not
synchronized: direnv's `layout uv` would run `uv sync` on each reload, past a project's
`hooks.pre-sync`.

Watch inputs include the view's library, the engine and its catalog
as the engine reports them, the configuration files, remembered roots,
installation presence, and the project's `HEAD` and the `HEAD` of the store that holds the view.
These watches rest on Git's files backend. A store or checkout using reftable does
not reload at a pin move or a commit, and Infra's own checkout without reflogs
(`core.logAllRefUpdates=false`) does not reload at a commit on a branch; each keeps
the commit it loaded until something else reloads it. Changes
reload at the next prompt; leaving restores the previous environment through
direnv. If Homebrew itself or GNU formulas were absent at discovery, reload after
installing them.

Explicit install publishes an owned block into applicable user shell profiles.
Windows also publishes exact HKCU values and raw user-Path entries.
`GITHUB_ACTIONS=true` selects `GITHUB_ENV`/`GITHUB_PATH` publication. Direct
installs use task-owned paths that the engine can create and replace transactionally.
`install --runner-command-files` requires `GITHUB_ACTIONS=true` and two existing,
distinct regular files. The engine opens both for append for the install and writes
each package's prepared ENV records before its PATH records under the publication
lock. Earlier records, independent appends and file identities survive a failed
append. File delivery and application by the runner are separate events.
Duplicate or malformed owned profile blocks fail preflight.
Separate publication locks coordinate shared user profiles,
including a home-scoped Linux lock when XDG state is redirected.

User publication retains one bounded receipt per package at
`~/.local/state/keroack/infra/publication-ownership/PACKAGE.json`, shared across
redirected State layouts (layouts without a home use State). It records the
catalog, platform, effective version and exact selected roots, the exact profile
blocks, typed Registry baselines, and only raw Path entries Infra inserted.
Later publications keep the original user baseline and replace those tracked
additions; preexisting Path spelling and unrelated profile/Path edits survive.
An edited owned block/value, ambiguous Path entry, changed profile context or
unreadable receipt fails closed. Receipts are limited to 8 MiB, 32 profiles,
32 Registry values and 128 inserted Path entries.

The receipt commits and rolls back in the existing publication transaction;
replacement recovery corroborates it through the original publication authority.
A rollback conflict retains authority for the uncertain references. Guarded
retraction requires the exact recorded payload identity and restores only proven
owned state under the publication lock. Retirement callers must also hold the
installation and selected-root locks. Retraction leaves a bounded empty receipt
and preserves profile files and their current modes. This is retirement support,
not a collector. GitHub event files retain
their append-only, original-context contract and acquire no user ownership receipt.

Installation never writes direnv's configuration. `config apply`, which
`setup.sh development` runs, and `config set` write direnv's `direnv.toml` whole.
Its `bash_path` names the Bash 5 direnv starts, by absolute path, so that direnv
never looks `bash` up on `PATH`, where Infra's environment puts the project's
`.venv/bin` first: `/bin/bash` on Linux; Homebrew's on macOS,
`/opt/homebrew/bin/bash` on arm64 and `/usr/local/bin/bash` on x64; and on Windows
`%LOCALAPPDATA%\Programs\Git\bin\bash.exe`, of the Git for Windows that WinGet
installs for the user. Where that Bash is absent, direnv loads nothing and names it
at each prompt, never falling back to `PATH`. Its `[whitelist] prefix` is the
machine configuration's `direnv.allow`, the checkouts direnv trusts without
`direnv allow`; while `direnv.allow` is empty, the whitelist the file holds,
`prefix` and `exact`, is kept. direnv matches a prefix as a string, so `config apply`
ends each `direnv.allow` directory with a separator, admitting that directory alone;
a prefix the file already held is kept as written. `config set` of any key,
`--scope system` included, writes the `direnv.toml` of the invoking user's home.
Every other key of the file is dropped. While `direnv.allow` is empty, a
`direnv.toml` whose whitelist cannot be read, as one that is not valid TOML or holds
another type there, stops `config apply`, and stops `config set` after it has
written its key.

## Project setup and immutable consumers

Generated setup wrappers delegate to the recorded Infra commit at
`third_party/keroack/infra`. Git and Bash 5+ are prerequisites; on Windows,
`setup.ps1` discovers or installs full Git for Windows as described above. Help
requires neither initialized Infra nor Git. Initialize submodules explicitly
before first development: `git submodule update --init --recursive` checks them
out at their gitlinks. After preflight, `development` runs it again; no other task
does.

New consumers bake one full Infra commit into setup authentication and reusable
workflow references. The gitlink, baked identity and workflow `uses` revision must
agree. Consumer-owned files are not
rewritten on a scaffold rerun. See [scaffolding](../README.md#scaffold-a-project).

Hosted guards bind the actual defining workflow through GitHub.com's
[`job.workflow_ref` and `job.workflow_sha`](https://docs.github.com/en/actions/reference/workflows-and-actions/contexts#job-context),
not caller-supplied revision inputs alone. These contexts are unavailable on
GitHub Enterprise Server, which is outside this hosted workflow contract.
Local act materialization validates the source workflow reference before
substituting its verified identity and disabling external publication.

Both setup entrypoints run the shared Bash tasks `install`, `development`,
`warm`, `doctor --offline`, `refresh [--check]`, `bump COMMIT` and
`verify --drift`. The internal runner takes `ROOT TASK ...`; PowerShell forwards
to the adjacent Bash stub. Package planning and verification use `packages.sh`;
setup's `verify` checks drift. Install and development defaults come from the
project plan's development capabilities: every project's, its parts' toolchains' and
options', an application's selected host capabilities and every value of every part's `tools`
table in `.keroack/project.toml`. Each value lists space-separated catalog capabilities; `sync`
reaches every lane of its part, `light` its existing light-test entries and component base
lane (including a command-only component), and a declared mode its own lanes alone. The engine
refuses a tool its platform cannot supply. Explicit selectors bypass those defaults.

First use of `install`, `development` or `warm` needs no jq, Python or Go on PATH.
`install` plans without jq; `development` and `warm` load the engine's activation
and install managed jq if it is still absent. Other tasks require jq on PATH or
available through activation and never install it.

`bash setup.sh development [--elevation ask|never|allow]` provisions the
development capabilities first, then loads their authoritative activation. It uses the
exact managed `UV_PYTHON` with `UV_PYTHON_DOWNLOADS=never` for locked uv sync.
Dart/Flutter development performs its package setup with the provisioned SDK.
Ambient interpreters do not bypass the pinned setup contract.
After activation and before that exact sync command, development setup sources an
optional caller-owned `tools/prepare-python-dependencies.sh` from the project
root. The hook and sync share a strict Bash subshell, confining exported transport
variables, cwd changes, and traps. A missing hook preserves sync; any present
nonregular entry or symlink, including dangling, refuses before sync. Preparation
failure stops sync; either failure stops SDK setup and Git hook installation.
The caller owns preparation and cleanup, including temporary-resource `EXIT`
traps, which complete before subsequent setup. The shared Python workflow uses
the same [hook contract](../README.md#scaffold-a-project) before its locked sync.

No workflow is reusable: both the quality stub (`quality.yaml`) and the images
stub (`build-image.yaml`), identical across consumers but for their pin, call
Infra's remote composite actions (`bake` and `images`) at the gitlink's commit,
keep their own triggers and permissions, and map no secret. When running under
`act`, the `images` action installs its capability list (`bash docker git jq`)
through `provision/packages.sh install --package-execution ci
--runner-command-files` with its `elevation` input (`never` by default); the
engine remains authoritative for catalog and platform availability before
installation. No shared action
and no workflow of Infra's changes a host's policy: a runner must already let an unprivileged
user namespace keep its capabilities, which GitHub's hosted Ubuntu does not as shipped; on a
runner that does not, a lane's confined tests fail with the engine's confine error. See
[container builds](container-builds.md) and [local act validation](local-act-validation.md).

## Docker and host prerequisites

Docker readiness requires a responding Linux daemon plus working Compose and
Buildx through the selected physical CLI. Linux x64 and ARM64 daemons, including
remote daemons, are accepted. Verify never pulls images, starts containers, or
bootstraps builders.

On Linux, an available ready rootless setup tool installs for the current user
without machine changes. Otherwise the supported Ubuntu package route installs
the cataloged Docker packages and rootless prerequisites with explicit host
elevation. A non-root caller then configures rootless Docker; the provisioner
does not add the user to the root-equivalent Docker group. Existing daemon
configuration is not removed. Rootless operation still depends on working user
namespaces, subordinate IDs, and host service support; it is not a privilege
bypass. A root caller uses the system service.

Inside a container (Docker's `/.dockerenv`, Podman's `/run/.containerenv`, or a
`container` variable), such as a local act job or a delegation runner's, Docker is
the host's: the container mounts the host daemon's socket, as act does, and a ready
probe needs nothing more. When it is not ready the install blocks instead of
installing an engine there. The gpg check of Docker's apt key runs in a private
temporary home, so an account without `~/.gnupg`, such as a fresh host user or a
container's root, verifies it.

On Windows 11 x64, the verified Docker Desktop installer runs with `--user`
and the WSL backend in the originating user process. A ready WSL installation
needs no UAC. Missing WSL host enablement or an outdated WSL installation may
need a separately approved host operation. The installer does not create a user
Linux distribution. Installed-but-unhealthy WSL blocks with diagnostics.
Docker's [per-user requirements](https://docs.docker.com/desktop/setup/install/windows-install/)
and Microsoft's [WSL commands](https://learn.microsoft.com/en-us/windows/wsl/basic-commands)
define those vendor boundaries.

On macOS, the verified vendor disk image is mounted read-only. The app is copied,
signature-checked, and published under `~/Applications/Docker.app`, without
Homebrew's privileged application postflight. Existing applications and late
destination collisions are preserved. A failed staged app is reported and
preserved instead of recursively deleted.

Docker Desktop installation hands off to a first launch rather than claiming a
running daemon. On macOS choose user-directory CLI installation without
privileged port mapping. Start Desktop and rerun verification; a discovered CLI
alone is not readiness. This first-launch boundary is distinct from privilege
needed for host prerequisites.

Windows installer status `3010` means reboot required. PowerShell preserves
`3010`; Git Bash observes `194`. Pending state binds package, platform, user/home,
catalog digest, roots, and boot identity before a native installer runs.
A matching rerun remains blocked until boot identity changes and boot start
advances. Verify observes without clearing the record; install clears satisfied
state before continuing. Interrupted installers retain the guard. No reboot is
performed automatically.

## Bootstrap, artifacts, and trust

The Go engine owns policy and platform adapters. `packages.sh` launches the sole
Go bootstrap, `install.sh`; the canonical PowerShell setup template only discovers
or installs Git for Windows and launches adjacent `setup.sh`. No Python or Go
installation is required for first-run bootstrap: no commit carries an engine
binary.

The bootstrap runs from a checkout: its own tree, or `--checkout PATH` before the
normal action (a piped trampoline requires it). It builds the engine the checkout's
sources make (`provision/cmd`, `provision/internal` without tests, `go.mod`,
`go.sum`) with the catalog's Go (`go-<platform>`, downloaded into the download cache
under the engine's archive name). A cached regular Go archive is copied within the
catalog's size bound into job-private storage and verified by SHA-256; a mismatch
downloads once, replacing the cache entry only after verification. Go extraction
consumes this job's verified private copy. The build uses `CGO_ENABLED=0`,
`GOTOOLCHAIN=local` and `go build -trimpath -buildvcs=false`, using the `go-build`
and `go-mod` family directories unless `GOCACHE` and `GOMODCACHE` name others. The
build lands in the cache root's `engine/` under a key of those sources, the toolchain and
the platform (`KEROACK_ENGINE_CACHE` moves it), so a copy of the same sources anywhere
reuses it. On Linux systemd-tmpfiles removes an engine unused for 14 days (`config apply` writes
its rule); on macOS and Windows an engine untouched for 14 days goes when another is built, and
everywhere a superseded Go, which works only whole, goes then too. The
trampoline places the root, the download cache, the engines and both Go families where the cache
placement `config apply` renders from the machine configuration says
([Caching](caching.md#configuration)), before any engine can read the configuration.
The engine then runs with `--infra ROOT`, the checkout it serves, reading that placement's
download cache itself; without a placement it gets the trampoline's as `KEROACK_DOWNLOAD_CACHE`.
`engine-path` prints its path instead. Native
architecture detection avoids selecting an x64 toolchain merely because a shell is
emulated on an ARM64 host.

The Go download is bounded while streaming by the catalog's size (256 MiB when it
names none); HTTPS redirects and transfer duration are bounded, and failed
transfers discard only their private partial files.

Download-cache filenames bind sanitized artifact ID and digest. Different
verified archives may coexist for reuse across catalog changes; they are not
inactive installed runtimes. Every use verifies size/digest and extracts from a
private copy. Unknown cache entries are not adopted or deleted.
`KEROACK_DOWNLOAD_CACHE` explicitly selects the reusable archive cache; otherwise it is where
the cache placement keeps downloads. Managed
Python installs keep the interpreter archive `uv` downloads in its `uv-python/`
subdirectory (`UV_PYTHON_CACHE_DIR`), so a fresh install root, such as a CI
container's, installs it again without fetching it. Local act runs mount this one
cache for every repository (see `docs/local-act-validation.md`).

Archive extraction uses rooted filesystem operations, rejects escaping links,
checks captured entry identity, and preserves concurrent replacements. Package
receipts do not authorize deleting arbitrary adjacent content.

The catalog schema, artifact identities, and supported strategy/probe
combinations are validated in the domain suites.

## Lagging pins

The catalog records upstreams as data: each pinned package's `upstream`
lists a feed per version it tracks (its pin, the version its artifacts share, or a probe's
expected value, as Android's components), the runner image names its tag, and the `actions`
table records each GitHub Action the workflows pin to a commit, with its release (a contract
test keeps every `uses:` to the table's rows). A feed is a GitHub repository's latest release or
newest tag, a JSON index (go.dev, nodejs.org's Current releases, python.org, stable Dart and Flutter
releases, Chrome for Testing), an OCI tag's manifest, the Android repository, or a `key=value` file (the
Android CLI's `METADATA`). A pin held back on purpose
carries `lag`: its reason, and the date or event it waits for.

From the Infra root, `bash provision/packages.sh catalog outdated` asks each upstream and prints
one JSON report: `current`, `lagging`, `held` (lagging with its rationale) or `unknown` (with the
upstream's error). Inspect every entry: exit 0 means the report was emitted, not that every pin
is fresh; an upstream failure remains `unknown` even when a lag rationale exists.

The report appends the `apt_snapshot` checkpoint as `kind: snapshot`. Its `apt_snapshot_lag`
reuses the catalog's reason and date-or-event rationale. This selected Ubuntu package baseline
is held until a newer snapshot passes native act prerequisite-image and runner qualification.
The entry is `held` with its `lag`, but has no `newest`: it declares a qualification hold without
querying an upstream latest release. A nonempty checkpoint without a rationale reports
`unknown` with an error. Neither an absent `newest` nor a held checkpoint proves freshness.

Before an `actions` row moves to another commit, check that commit's tree: Cluster's runners end
a job whose downloaded actions hold a link, and a downloaded action carries no submodule's files.
This command must print `[false,0]`, and a composite action's own `uses:` need the same check:

```sh
gh api "repos/OWNER/REPO/git/trees/SHA?recursive=1" \
  --jq '[.truncated, ([.tree[] | select(.mode == "120000" or .mode == "160000")] | length)]'
```

For local qualification, build the prerequisites image via [act configuration](local-act-validation.md#images-and-system-packages)
and run the candidate's Linux container checks on it. Record the checkout revision, catalog
digest, selected image, and results with the qualification report.

For pins outside the catalog, use the tools' native reports with the normal shared caches:

- **Hook revisions:** copy each canonical `scaffold/pre-commit/*.yaml` layer into owned scratch
  space. Run `pre-commit autoupdate --freeze --config COPY` on each copy, then
  `diff -u SOURCE COPY` against its canonical source. [Autoupdate](https://pre-commit.com/#pre-commit-autoupdate-options)
  rewrites its input and has no documented dry-run option; leave the rendered root configuration
  untouched during reporting. The local PSScriptAnalyzer hook's `-AnalyzerVersion` in
  `scaffold/pre-commit/base.yaml` needs its own comparison with
  `gh api repos/PowerShell/PSScriptAnalyzer/releases/latest --jq .tag_name`; autoupdate cannot
  inspect that dependency.
- **Python locks:** run `uv tree --outdated --locked --all-groups --universal` in the Infra root
  and disposable rendered projects for `python-workspace`, `python-library`, `python-service`
  and a starter using `toolchain/tools` (for example, `go-module`). Use the engine's
  `project create --root DEST --starter STARTER` described in
  [Scaffold a project](../README.md#scaffold-a-project), then run the reports in the resulting
  project roots, never against unresolved template placeholders or a layer without its manifest.
  [uv's flags](https://docs.astral.sh/uv/reference/cli/#uv-tree) preserve the lock and include all
  dependency groups, Python versions and platforms. Separately, `uv lock --check --offline`
  checks manifest/lock consistency using cached metadata; it may fail when that metadata is
  missing and does not establish release freshness.
- **Go modules:** from each module root, `go list -m -u all` reports available upgrades;
  `go mod tidy -diff` checks consistency, prints necessary changes and exits nonzero for a diff
  without rewriting `go.mod` or `go.sum`. See the [Go module reference](https://go.dev/ref/mod).
- **Cargo and Dart dependencies:** retain `cargo update --dry-run` and `dart pub outdated` in
  their project roots.
- **Image toolchain and Dockerfile bases:** follow the existing
  [native release and digest checks](container-builds.md#provisioning-and-cli).

Remove owned scratch copies and disposable projects after reporting. Keep intentional holds
beside the facts: catalog `upstream[].lag` (and `apt_snapshot_lag`), adjacent comments for
non-catalog hook revisions, Python constraints, Go requirements and Dockerfile arguments, and
the linked container-builds discussion keyed by toolchain field. The existing `go.mod` comment
explains its module hold. Compatibility floors such as `minimum_pre_commit_version` and
non-Ruff Python lower bounds are not selected release pins. Historical values in the byte-exact
frozen schema-4 catalog and synthetic project-plan fixtures are intentional; freshness reporting
does not refresh those fixtures or raise compatibility floors.

## Qualification boundaries

Implementation coverage is not native qualification. Linux fake-host tests,
Linux PowerShell parsing, cross-builds, and local act each prove only their
observed boundary. Windows UAC/Registry/reboot, macOS app startup/signature
behavior, and real Ubuntu rootless/service behavior require native execution.
GitHub hosted permissions, reusable-workflow access, and native matrix execution
require hosted evidence.

Use focused regressions, full affected domain suites, locked pre-commit, rebuilt
artifacts, and independent review before local landing. Use the repository-owned
act wrapper for local workflow checks. Real host installation, private consumer
creation, external repository settings, publication, administrator operations,
and reboot require their own authority. Historical validation of a different
revision does not qualify the current candidate.

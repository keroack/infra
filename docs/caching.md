# Caching

Infra decides where every Keroack repository's caches live, who shares them, how large
they grow, how long they stay and how they behave offline: Infra itself, its consumers
and coordinators alike. A consumer asks Infra (`provision/packages.sh cache env`); it never
spells Infra's paths or collects Infra's data itself.

Each tool keeps its own cache mechanism (its variable or configuration, its locking,
its prune or size cap, its offline switch) at the place Infra chooses. Infra writes its
own machinery only where no tool mechanism exists.

The estate’s runners follow the owner’s rule: “no job writes what a later job runs; a job may keep what is verified at use.” On the estate’s runners, nothing a job wrote is read by a later job. The sharing described below concerns a user’s machine and local act runs.

## Configuration

One `config.toml` holds machine policy; project needs stay in project files
(`.keroack/project.toml`, lockfiles, Cargo profiles). Its commented defaults,
[`provision/internal/config/defaults.toml`](../provision/internal/config/defaults.toml),
are also its documentation, and its JSON Schema (`schema = 1`) is
[`provision/internal/config/schema.json`](../provision/internal/config/schema.json).

Layers, lowest first: built-in defaults, the system file, the user file, the file named
by `KEROACK_CONFIG`, per-key environment variables, then command-line flags.

| platform | system file                                                  | user file                                                     |
| -------- | ------------------------------------------------------------ | ------------------------------------------------------------- |
| Linux    | `/etc/keroack/config.toml`                                   | `${XDG_CONFIG_HOME:-~/.config}/keroack/config.toml`           |
| macOS    | `/Library/Application Support/xyz.keroack.infra/config.toml` | `~/Library/Application Support/xyz.keroack.infra/config.toml` |
| Windows  | `%ProgramData%\Keroack\config.toml`                          | `%LOCALAPPDATA%\Keroack\config.toml`                          |

A key's environment variable is `KEROACK_` and its dotted name in upper case with `.`
and `-` as `_` (`cache.offline` is `KEROACK_CACHE_OFFLINE`).

Before the engine exists, the checkout trampoline (`provision/packages.sh`) reads no
configuration file but the cache placement `config apply` renders from it, as the engine resolves
it: `cache-placement.env` beneath the engine's state (`${XDG_STATE_HOME:-~/.local/state}/keroack/infra`
on Linux, `~/Library/Application Support/xyz.keroack.infra` on macOS, `%LOCALAPPDATA%\Keroack\State`
on Windows), one `KEY=VALUE` line (systemd's `environment.d` form, the value verbatim to the
line's end) for the root, each family's folder and the engines', under the variable that sets
it (`KEROACK_CACHE_ROOT`, `KEROACK_CACHE_GO_MOD_PATH`, `KEROACK_ENGINE_CACHE`). `config apply`
writes it again only when the placement changes. The engine the trampoline builds, the Go
archive, the toolchain and the build's Go caches land where it says (`GOCACHE` and `GOMODCACHE`
name others, `KEROACK_ENGINE_CACHE` the engines'), and the engine downloads into its downloads
folder too, unless `KEROACK_DOWNLOAD_CACHE` names another for the run. A host without one, or
one exporting a `KEROACK_CACHE_ROOT` that names another root, places them beneath that root or
the platform's default, the downloads where `KEROACK_DOWNLOAD_CACHE` names; a host whose
configuration moved the root runs `config apply` once with `KEROACK_CACHE_ROOT` exported.

Otherwise the provision engine is the only reader and writer, through that trampoline:

- `config path|show|get|set|validate|schema|init`: `show` names each value's layer;
  `set --scope system|user` validates, locks, writes atomically and keeps comments.
- `cache env [--for host|container]`: the variables (and, for containers, the mounts)
  every consumer uses: the environment library, setup, act's configuration, the runner
  image and coordinators.
- `act config [--root DIR] [--write]` and `act doctor --root DIR`: act's configuration,
  the machine's or one checkout's, in its Git directory, with its `git act`, from the catalog and these
  families ([Local CI](local-act-validation.md)). A bare doctor reads every workflow, so it
  reports the images stub's two remote actions as missing offline, which `setup.sh warm` does
  not fetch: its local CI run is the quality workflow's, and act skips the images job. A
  consumer's `setup.sh doctor --offline` reads its quality workflow alone and is unaffected.
- `cache status [--sizes]`: each family's place, owner and, with `--sizes`, size; as JSON also
  each cache disk's free space against `cache.min-free` and the cache cleanup's last run as the
  user's systemd reports it (`last_cleanup`: when its service last exited and its result, or
  `null`), which a coordinator's cache view shows.
- `cache retire [--repo DIR|PATTERN]... [--apply]`: the provisioner's retirement plan, which only
  `--apply` runs.
- `config apply [--check]` writes the cache cleanup's units and `--check` says whether the
  installed ones still run it; systemd's own `systemctl --user cat keroack-cache-cleanup.service`
  shows them, and `systemctl --user disable --now keroack-cache-cleanup.timer` stops them.

## Families

One cache root: `${XDG_CACHE_HOME:-~/.cache}/keroack` on Linux,
`~/Library/Caches/xyz.keroack.infra` on macOS, `%LOCALAPPDATA%\Keroack\Cache` on Windows.
Every family lives beneath it unless `config.toml` places it elsewhere, which matters
where a filesystem does: uv hardlinks into environments only on the filesystem that
holds them, so a machine whose checkouts sit on another disk places `uv` beside them.
With `cache.downloads.path` unset, the download cache is the one `KEROACK_DOWNLOAD_CACHE`
names, else the root's `infra` on every platform. No family's folder, the download cache's and
the engines' (`engine`, or where `KEROACK_ENGINE_CACHE` names) included, may be or hold another:
each one's cleaner would sweep the other's entries, so the engine refuses such a placement and
names both folders.

| family        | variable set for the tool                                            | shared across                             | GC owner                                                                                      |
| ------------- | -------------------------------------------------------------------- | ----------------------------------------- | --------------------------------------------------------------------------------------------- |
| `downloads`   | `KEROACK_DOWNLOAD_CACHE` (verified archives only)                    | repositories, host and containers         | systemd-tmpfiles: entries unused past `max-age`                                               |
| `toolchains`  | the engine's package roots, per catalog                              | repositories on one catalog               | `cache retire`: what no pin holds                                                             |
| `uv`          | `UV_CACHE_DIR`                                                       | repositories, host and containers         | `uv cache prune`                                                                              |
| `pub`         | `PUB_CACHE`                                                          | repositories, host and containers         | `dart pub cache gc`                                                                           |
| `pre-commit`  | `PRE_COMMIT_HOME` (per runtime)                                      | repositories on one runtime               | locked `pre-commit gc`; `cache retire`: runtimes                                              |
| `ruff`        | `RUFF_CACHE_DIR`                                                     | repositories, host and containers         | systemd-tmpfiles: entries unused past `max-age`                                               |
| `cargo`       | `CARGO_HOME` (registry and Git sources)                              | repositories, host and containers         | Cargo's global-cache GC, `clean-every`                                                        |
| `cargo-build` | none: earlier pins' `CARGO_BUILD_BUILD_DIR`                          | checkouts by path, at earlier pins        | systemd-tmpfiles: entries unused past `max-age`                                               |
| `sccache`     | `SCCACHE_DIR`                                                        | repositories, host and containers         | sccache's own size cap (10 GiB)                                                               |
| `go-mod`      | `GOMODCACHE`                                                         | repositories, host and containers         | kept whole: `setup.sh doctor` reports its size                                                |
| `go-build`    | `GOCACHE`                                                            | repositories, host and containers         | Go's own trimming                                                                             |
| `gradle`      | `GRADLE_USER_HOME`                                                   | repositories, host and containers         | Gradle's own cleanup                                                                          |
| `npm`         | `npm_config_cache`                                                   | repositories, host and containers         | `npm cache verify`                                                                            |
| `impact`      | `KEROACK_CACHE_IMPACT_PATH`: `<project id>/<tree>/map-<schema>.json` | checkouts of one project                  | systemd-tmpfiles: maps unused past `max-age`                                                  |
| `act`         | act's action cache and one cache server per repo                     | act runs (actions); one repository (rest) | `cache retire`: repositories that are gone; Docker's own `image prune` of its dangling images |
| `generated`   | `PYTHONPYCACHEPREFIX` (`python-bytecode/`) and digest-keyed outputs  | per runtime                               | systemd-tmpfiles: entries unused past `max-age`                                               |

A family is shared across host and container runtimes only where the tool's entries are
runtime-neutral, and keyed by runtime only where entries embed interpreter or system
paths (pre-commit hook environments, Python bytecode). ruff keys its entries by project, so
one cache serves every checkout and no checkout holds a `.ruff_cache`. mypy keys its cache by
module name alone, and checkouts sharing one overwrite each other's entries mid-run, so each
project keeps mypy's own git-ignored `.mypy_cache`. Lanes run pytest without its cache
plugin. Containers mount each host family at the identical path. Act keeps the workspace's
container path when copying it, so lockfiles, `.dart_tool/package_config.json` and recorded
paths stay valid on both sides.

### Job image hook stores

The lane hashes the exact bytes of the checkout's root `uv.lock` before sync
or hooks. An exact match with the image's recorded lock SHA-256 selects the
image's advertised hook home, regardless of the inherited `PRE_COMMIT_HOME`.
Changed hook revisions use pre-commit's own environment keys. The producer
records the warming configuration digest separately.

A missing lock or absent, malformed or different recorded digest selects one
empty job-private store beneath `RUNNER_TEMP`. Supply a physical path without
`..` components, disjoint from the advertised store and image tree. Selection makes
no filesystem access to the warmed store on a miss. An unrelated lock change
can cause a private install. A hash or allocation failure ends the lane.

Native pre-commit may install or repair environments in the selected store's
job-private writable state. Its output is visible, and a fatal error ends the
lane with its native status. Both job-image stores are ephemeral and outside
host cache accounting and retirement.

## Rust

Cargo keeps its intermediate artifacts in each workspace's own build directory, its native
`build.build-dir`, which defaults to `target/` beside the final artifacts, and Cargo's own lock
keeps two builds of one workspace apart. A checkout that stays, as each of a coordinator's fixed
slots does, keeps its build warm; one removed takes its build along, so no collector looks for
build directories whose checkout is gone. Earlier pins kept them per checkout path in the
`cargo-build` family (`{workspace-path-hash}`): `config apply` writes the user's
systemd-tmpfiles rule (`user-tmpfiles.d/keroack-cache.conf`), and `systemd-tmpfiles-clean.timer`
ages those out by access time past the family's `max-age`. The rule names the family alone, where
no checkout lives and Cargo no longer writes, so it never reaches a checkout's `target/`.
Cargo's global-cache GC trims `CARGO_HOME` as often as `cache.cargo.clean-every` says
(`CARGO_CACHE_AUTO_CLEAN_FREQUENCY`).

Builds outside an interactive shell (lanes, runners, act, CI) run with `CARGO_INCREMENTAL=0`,
which sccache needs to cache workspace crates. At the pinned sccache 0.19, Rust cache keys
include the compiler's working directory; `SCCACHE_BASEDIRS` does not normalize Rust keys.
Registry dependencies compiled at stable shared paths can hit across checkouts; a
checkout-local crate at a different physical path misses. See the pinned
[Rust hasher](https://github.com/mozilla/sccache/blob/v0.19.0/src/compiler/rust.rs#L1791).
Interactive builds keep incremental compilation.

The native package execution policy publishes a verified sccache frontend: a copy of the engine,
which recovers its fixed dispatch from the record beside it and verifies the engine copy kept
there, and starts its managed server as that engine copy, so cleaning the cache root never breaks
it. No shell stands between Cargo and the
compiler, so environment names that are not shell identifiers, such as `CARGO_BIN_EXE_<bin>` for
a hyphenated binary, reach it; an install republishes a script frontend an earlier Infra left. Its managed
server stores in the family's own folder (`sccache`), which every version shares: sccache keys its
entries by its own version, and its size cap ages a superseded version's out. Each version keeps
its endpoint beneath the separate `sccache.keroack-sccache` authority. A server of the earlier
layout, which stored in `sccache.vVERSION`, is refused rather than taken over: stop it with the
frontend that started it (`--stop-server`) before a frontend of this layout runs. That folder is
then no family's: an operator moves its entries into `sccache` or removes it once. Compiler work runs in the client process;
the server provides storage, so native command lifetime supervision contains compiler
children. Install prepares the frontend; unbound compilation can start the server. Passive
discovery does neither. A bounded native caller retains its original successful environment
report and runs its `managed_sccache.ensure` operation before entering its lifetime guardian,
then applies the returned compiler environment. This prepares persistent storage outside the
guardian while `KEROACK_SCCACHE_ATTACH_ONLY=1` keeps compiler clients from repairing or starting
storage inside it. The frontend changes no inherited descriptor policy. Missing or failed activation,
unsupported metadata and CI's raw activation cannot certify bounded compiler execution.
Native owners register physical roots, which a subsequent managed restart
loads as the server's `SCCACHE_BASEDIRS`; registering another root does not interrupt
existing clients. A compiler invocation registers the nearest Git working tree holding its
working directory, as Git names its top level, unless that lies in a cache family, and nothing
outside a working tree: a linked worktree or submodule inside a checkout registers itself, the
longest base directory holding its compiles, which sccache picks where it normalizes keys (not
for Rust keys, above), and a top level that does not hold the directory, as `core.worktree` can
name, a planted or unrecognized `.git` and a directory below no `.git` register nothing, the last
without asking Git. Cargo compiles each registry dependency from its own source directory and each
git dependency from its own checkout in Cargo's home; a directory among the cargo family's
dependency sources (`git/checkouts`, `registry/src`) is that family's content, no checkout the
caches must keep clear of, while a checkout anywhere else in a family's folder is refused. The
bounded roots record keeps one entry per project checkout. A roots record
an earlier frontend filled with dependency directories keeps them while they exist: with no
build running, stop the managed server through the frontend (`--stop-server`), then remove the
version's `roots.json` beside its `ready.json`; the next compiler call records its checkout
afresh and restarts the server with it. Inherited endpoints, storage settings and base directories cannot
override that authority.
Native roots containing the OS path-list separator are refused before registration;
sccache's base-directory environment setting cannot encode them.

The shared provisioning action explicitly selects the CI package execution policy. Each
act job retains its own raw server (`SCCACHE_SERVER_UDS`, since jobs share the host's
network), as each hosted job does, with `SCCACHE_BASEDIRS` set to its checkout.

On x86_64 Linux rustc already links with its bundled `rust-lld`, so no linker is configured.
A workspace's profile is its own; the standard dev profile keeps line tables for
backtraces, drops dependencies' debug information and keeps Linux debug information beside
the objects rather than linked in:

```toml
[profile.dev]
debug = "line-tables-only"
split-debuginfo = "unpacked"

[profile.dev.package."*"]
debug = false
```

`split-debuginfo = "unpacked"` suits workspaces built on Linux and macOS; Windows MSVC accepts
only `packed`. On a seven-crate workspace (2026-10-20), a fresh lane's
`cargo test --workspace --no-run` took 189 s and 1.9 GB (target 227 MB, build directory
1.7 GB) against 285 s and 6.2 GB with full debug information; a second fresh lane at another
path compiled 87% of its Rust from sccache, in 123 s; and an edit-compile loop through a core
crate took 8 s against 21 s.

## Flutter and Gradle

`PUB_CACHE` and `GRADLE_USER_HOME` come from the `pub` and `gradle` families, mounted at their
own paths in containers, so `.dart_tool/package_config.json` stays valid on both sides. A lane
resolves packages once (`pub get --enforce-lockfile`) and runs everything after it with
`--no-pub`; localizations are regenerated, being cheap and deterministic. Gradle relies on its
own cache locking, so act jobs share the writable family; its read-only dependency cache
(`GRADLE_RO_DEP_CACHE`) would serve only jobs that cannot write it. SDK tests run with the
registry's fixed `--concurrency`; pytest's workers are the caller's allocation,
`PYTEST_XDIST_AUTO_NUM_WORKERS`, which act forwards into its jobs, or four where it gives none.

## Toolchains

Installed toolchains persist in the `toolchains` family, keyed by catalog so that
consumers pinned to different catalogs never replace each other's packages mid-run. act
jobs mount it at the identical path, so the engine's probe finds each unit ready instead
of installing into an empty job volume, and Flutter keeps its tool snapshot and engine
artifacts in its own `bin/cache` under its own lock. Dependencies stay in their native
caches, keyed by lockfiles.

Within the unchanged `toolchains/<runner>/<catalog>` mount, versioned package roots use
`data-versioned/keroack/packages/<unit>/<version>`. Legacy payloads remain under `data`;
their receipts, shared `state` and pending transactions are preserved without manual
cleanup or relocation. Both layouts stay within the same catalog's retention boundary.

What apt installs lives in no family, so act jobs run on a prerequisites image, the runner
image with the catalog's apt packages preinstalled, built natively once per runner image and
package set and tagged for the act scope it serves (a checkout's repository, or a bare act's
machine): a scope's next package set leaves its image before dangling, and the cache cleanup
runs Docker's own `docker image prune --force --filter label=io.keroack.cache.family=act`, which
removes only the dangling images labelled as act's, never another user's or project's. Scopes at
other pins keep their own, and a scope whose package set another scope built tags that image
rather than building it again.

Docker Desktop's sccache controller image follows the same pattern: tagged for the act scope it
serves and labelled as act's, so a scope's next build leaves the one before dangling for the same
prune once no controller runs it. That prune reaches the daemon the cleanup service's
`DOCKER_HOST` names; a Desktop daemon elsewhere prunes with the same command there.

## Locks

Infra's own locks are kernel locks held by the process they guard, so a killed run cannot leave
a stale lock: `git act` holds its repository's with `flock(1)`, and the engine takes its own as
`fcntl` record locks on Unix and a named mutex on Windows. Inside a family, the tool's own
locking applies.

## Retention and collection

`/tmp/kdt-<uid>/`, the directory act's jobs share with their Docker daemon
(`KEROACK_DOCKER_TMP`), is scratch, not a cache: no family holds it, a passing lane removes its
own directory beneath it, a failing one keeps it for diagnosis, and the system's `/tmp` cleaning
collects the rest.

What stands alone, each entry useful without the others, systemd-tmpfiles ages by access time:
`config apply` writes the user's rules (`user-tmpfiles.d/keroack-cache.conf`, Linux), one `e` line
per family whose entries stand alone (`downloads`, `ruff`, `cargo-build`, `impact`, `generated`)
with its `max-age`, and one on the engines' folder (14 days), which excludes (`x`) the extracted
Go beside the engines; `systemd-tmpfiles-clean.timer` runs them. Each file goes once its newest
access, change or modification time passes the age, then each directory left empty; a pin that
needs a removed archive downloads it again. The downloads family keeps 30 days, since archives
pinned catalogs name age too: a run each week keeps them. Hook environments, toolchain and package roots and
act's folders work only whole, so no rule names them. When `install.sh` builds another engine, it
removes a superseded Go whole once untouched for 14 days, and on macOS and Windows, which run no
user tmpfiles, the engine builds untouched as long.

Every other family collects itself, with no budget of Infra's: Cargo's global-cache GC at
`clean-every`, sccache's own size cap (its default, 10 GiB), Go's build cache, Gradle, and the
tools' own collectors the cache cleanup runs. Go's module cache has only a full clean, which
`setup.sh doctor` leaves to the operator by reporting its size. What only the provisioner can
prove unused it removes itself, below.

Docker's build cache is the daemon's: its default builder GC, on unless
the daemon's own configuration (`daemon.json`'s `builder.gc`) turns it off, keeps it within the
daemon's limits, and Infra writes nothing to that configuration. act's images go by the cache
cleanup's Docker prune.

A project's runtime images, such as a coordinator's runner, carry their own key,
`io.keroack.cache.runtime-family`, never `io.keroack.cache.family`, and their operators prune
them with Docker's own command in the daemon that holds them, `docker image prune --filter
label=io.keroack.cache.runtime-family=<family>`: it removes only that family's dangling images,
and tagged images and those a container uses stay.

What a catalog installed only the provisioner can prove no pin holds, so it retires that
itself (`cache retire`), from the catalogs its inventory discovers: this engine's, each
`--repo`'s and each of `cache.toolchains.repos`' pinned one, their Git worktrees and each
consumer pin's recorded catalog. It retires a managed package root no live catalog claims once
an applied run has seen it unreferenced for `cache.toolchains.max-age`, under the installation
and root locks, after rediscovering the catalogs; with no repository named it keeps every one.
It retires a container's toolchains (`toolchains/<runner>/<catalog>`) of a catalog no live
catalog is once unused for that `max-age` (a day: its downloads rebuild them; with no catalog
named every one stays) whole, markers included, under that layout's installation lock, and
keeps one a host package root lies in. It removes whole the folders no tool of theirs collects:
act's state of a repository whose Git directory is gone (`act/servers/<key>`, which records it,
and `act/actions/<key>`), and a container runtime's pre-commit home
(`pre-commit/runtimes/<runner>/<catalog>`), which the host's `pre-commit gc` never sees, once
unused for `cache.pre-commit.max-age`. A folder a managed package root is, holds or lies in
stays, as does every one while root discovery is incomplete or one holding the provisioner's
markers; one it cannot inspect stays and fails the run.

A `--repo` with glob characters is a pattern matched on each run, because lanes and clones
come and go: a match without a pinned catalog is skipped, and a named directory without one
fails the run. It reports each cache disk's free space against `cache.min-free`.
The cache cleanup is one systemd user service, `keroack-cache-cleanup.service`, and the timer that
starts it every `cache.gc-every` (Linux; launchd and Task Scheduler are to come). `config apply`
writes both from the family table, then enables the timer and `systemd-tmpfiles-clean.timer` where the user's
manager answers; where it does not, as in a container, it warns and keeps the files. Each
family's command is an `ExecStart=-` line, so one failing never stops the next, in the
families' order: `cache retire --apply`, `uv cache prune`, `dart pub cache gc --force`,
`uv tool run pre-commit@<version> gc` at the version Infra's `uv.lock` pins, `npm cache verify`,
and `docker image prune --force
--filter label=io.keroack.cache.family=act`. A tool runs where the engine's package activation
published it, else from systemd's own `PATH` (the host's Docker), with the families' variables
and that activation in the service's environment, since units run outside direnv; one not
installed has no line. The Docker command reaches the daemon the service's `DOCKER_HOST` names,
the user's default without one. It carries
them itself rather than reading the cache placement (`EnvironmentFile=`): its tools read their own
variables (`UV_CACHE_DIR`, `PUB_CACHE`), which the placement does not hold. The
provisioner's commands run a copy of the engine and the catalog it serves, which `config apply`
publishes beneath the engine's state (`provisioner/<digest of both>`) and names with `--infra`:
the units outlive the checkout that rendered them, every checkout of one Infra renders the same
bytes, and `config apply` writes or reloads nothing when they are already installed. Writing
another Infra's units removes the copies no unit runs any more. A native systemd service drop-in
may pin a public Docker context. `config apply --check` fails on installed units that no longer
run the cleanup: units running this Infra's copy must match what it writes now, exactly, units
another Infra published must still find their copy, and any other, an older Infra's or an engine
binary's, fail; the repair is `config apply`. It reads the main files only: it does not attest to
effective drop-ins or prove activation or a next scheduled run. systemd records each run, which
`cache status` reports; coordinators show it and never collect Infra data themselves.

## Offline

`cache.offline` maps to each tool's switch: `UV_OFFLINE`, `CARGO_NET_OFFLINE`,
`pub get --offline`, `GOPROXY=off` with `GOFLAGS=-mod=mod`, `npm_config_offline`, act's
`--action-offline-mode` and no image pulls. Local CI goes offline with the setting or with
`act config --offline`: jobs then run with no network at all (`--network none`), so a step
that would reach out fails at once rather than quietly fetching, and the prerequisites
image is not built (apt would need its archives).

`setup.sh warm` fetches what a repository needs at its pins, each tool doing its own
fetching: the provisioned tools, the locked uv, pub and Cargo dependencies, Go's modules and
the hook environments, then one online local CI run for what its jobs keep (act's actions,
the runner and prerequisites images, and the toolchains and hook environments kept per
runner image). `setup.sh doctor --offline` asks each tool's offline mode what it lacks (uv's
dry run, `pub get --offline --dry-run`, `cargo fetch --offline`, Go with `GOPROXY=off`) and
the engine's `act doctor` what a job would miss: the images, the toolchains and hook
environments for the runner image and catalog, and the actions its workflow reaches in act's
cache, then `config apply --check` whether each file `config apply` writes (direnv's `direnv.toml`,
the tmpfiles rules, the cache placement) still holds what it would write, naming each that
differs without writing it, and whether the cleanup's units still run the cleanup, and
last the size of the `go-mod` family, which only Go's own `go clean -modcache` empties, when the
operator chooses. act skips
the local repository's checkout, so that action needs no cache; a step that
reaches the network by design (publishing, a release download) is inherently online and is
named as such. Gradle has no switch the Flutter tool forwards, so an Android target needs
Gradle's cache warm and stays online-only for now.

## Registry mirror

Behind configuration, pull-through registries spare runners and kind clusters from pulling
the same images again and let them work offline: `cache.mirror` names one (`http://host:port`)
per upstream, `docker-io`, `ghcr-io`, `quay-io` and `registry-k8s-io`, all empty by default.
`cache mirror show` renders what each consumer reads and changes nothing:

- Docker daemons, the host's and DinD's, take `registry-mirrors` in `daemon.json`. Docker
  Engine 29 documents it for Docker Hub alone; with its containerd image store the default on
  fresh installs, no source shows the daemon reading containerd's `hosts.toml` for other
  registries, so their pulls from a daemon stay upstream until a test pull shows otherwise.
- kind nodes run containerd, which reads `hosts.toml` beneath its `config_path` for every
  registry: a cluster mounts the rendered files at `/etc/containerd/certs.d` and points its
  containerd configuration there.
- Each mirror is a distribution registry in proxy mode with one upstream, its storage beneath
  the cache root (`mirror/<name>`), and its own TTL (168 hours) removing what nobody pulled
  again.

Running the registries and changing a live daemon's configuration (which restarts it) are
the operator's steps.

## Generated data

Cheap, deterministic outputs are regenerated rather than cached (`flutter gen-l10n`).
Expensive deterministic outputs stay in the producing tool's cache (Go's build cache for
the engine the trampolines build, sccache) or under `generated/` keyed by their inputs' digest.
Python writes its bytecode beneath `generated/python-bytecode` (`PYTHONPYCACHEPREFIX`), which
the managed Python's shell profile publishes too and which mirrors each source directory, and systemd-tmpfiles removes each file unused past the family's
`max-age`. Built engines live in `<cache root>/engine/<key>`, the key a digest of the engine's
sources, Go and platform, until unused for 14 days. Test-impact maps, which files each test file touches, live in the
`impact` family as `<project id>/<tree>/map-<schema>.json`; `project impact` writes HEAD's from a
recording's partials, updating the nearest one or, weekly, in full; `project affected` selects a
change's test files from the nearest one on its base's first-parent chain, or the file
`KEROACK_IMPACT_MAP` names, and marks it used.

A lane selects its own tests after its sync (`project select`): its trigger's stage, the
registry's `[stages]`, runs every test or what the change reaches in the lane's mode: by a map
covering the mode, the test files the change reaches, unchanged ones included; without one, or
without a usable map or collection, the reached parts whole. A manifest change, and registered
pin, lock, gitlink and read-input reach, run the parts they reach whole in every mode. A mapped
lane of a recorded part first collects its files natively (`project collect` names the
environment its test commands run in, confined as its tests), each command reporting into the
checkout's `.cache/impact/collection/<context>/`, and records beneath `.cache/impact/record/<context>/`,
each lane in a directory of its own; `project impact --merge` writes the candidate tree's map
once the required recordings complete: the modes its base covers for an incremental
map, every recorded candidate mode for full recording, including when there is
no usable incremental map predecessor. An absent CLI base makes a candidate execute all recorded
lanes, but its merge can still update a prior map incrementally. The merge otherwise refuses, naming what it
waits for. `KEROACK_IMPACT_COLLECTION` instead names the prepared checks driver's schema-1 file
inventory: the candidate/index `context`, `parts` mapping each recorded component and mode to
its native collector paths, and `commands` holding their completed native-command counts. The data APIs
validate the source context, complete expected command and mode coverage, normalized tracked
paths and most-specific ownership. Invalid or missing inventory falls back to whole parts for
selection and refuses merging a recording. The inventory is temporary; pytest's configuration and
hooks remain the collection authority. Selected native units run in every applicable candidate
mode, including modes with historical count zero, without collecting the existing test items.
Recording partials also carry that context, the zero-based command ordinal across all planned
entries of their component/mode, `worker` provenance, and `collection_complete`. Only explicit
`worker: false` from serial pytest or the xdist controller certifies a command; worker receipts
alone and missing/unknown provenance cannot. Every scheduled ordinal must complete independently; a retry cannot erase an incomplete receipt or stand in for another
command. Older partials lacking this binding are refused and must be recorded again; the
schema-2 complete map format is unchanged.

An incremental map covers the modes its base covers. It preserves `From`, the last
full-run timestamp and its base's graph and counts where the change reaches nothing.
Full, weekly and release recording still covers all recorded modes and requires their
native command/controller receipts.

`project impact --root DIR --import FILE` accepts a complete returned map for
`HEAD`'s exact tree, checks its schema, recorder, committed project selection,
each returned unit's tracked ownership and the graph, each unit among its paths, then atomically replaces that tree's map.
It preserves the returned recording's lineage without merging the host's nearest ancestor.
The result uses the merge's `Recorded` summary; `full` and `from` describe the
recording, not the transfer. Import is exclusive with `--merge` and `--nearest`.
Plans advertise `can_import: true`, including when the map is already present;
callers keep recording locally when an older pin lacks that capability.
`--nearest REF` retains its nearest-map behavior, so a returned map's `tree`
must match the requested finished tree before it can be imported.

## Safety

Digests are verified on every use, no family lives inside a checkout or Git metadata, and
uncertainty fails closed. Machinery that a tool's own guarantees make redundant goes.

## Migration

| today                                                 | target                                            | step                                               |
| ----------------------------------------------------- | ------------------------------------------------- | -------------------------------------------------- |
| tools' default homes (`~/.npm`, `~/.gradle`, ...)     | families under the cache root                     | environment library                                |
| `~/.cache/uv` hand-linked to another disk             | `uv` placed in `config.toml`                      | environment library                                |
| act's per-repository generations and membership files | identical-path family mounts, one server per repo | act contract; older pins' generations removed once |
| mkdir locks and their recovery in callers             | kernel locks held for the child's lifetime        | act contract                                       |
| toolchains reinstalled into an empty volume per job   | the `toolchains` family                           | act contract                                       |
| Go modules and apt archives in `downloads`            | `go-mod` and an `apt` family                      | collection                                         |
| retention in V1's and coordinators' `[housekeeping]`  | each tool's own cleanup and `cache retire`        | collection                                         |

Defaults reproduce today's effective locations until a step moves them, and two
collectors never act on one path: a path moves to its new cleaner in the same change that
takes it from its previous one.

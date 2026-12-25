# Caching

Infra decides where every Keroack repository's caches live, who shares them and what clears them.
Each tool keeps its own cache mechanism: its variable, its locking, its size limit and its offline
switch. Infra writes machinery only where no tool has any. This page holds what no command or
configuration file shows.

## In CI

1. A `main` job may reuse caches that earlier `main` jobs of the same product wrote.
2. A pull-request job may read `main`'s caches. It writes nothing that another job reads.
3. No cache is shared between products.
4. A release can always be built clean, without any cache.

Agents write most pull requests, so an entry one of them wrote could reach a release: hence rule 2.
A bad entry written on `main` could too, and rule 4 is the way out: dispatch `Build images` with
`verify_reproducibility`, which builds again without any cache, empties the build's cache mounts and
compares the digests. A compile step keeps `RUN --network=none`, and no image build keeps Cargo's
`target` in a cache mount: its source files are all dated 0, so Cargo would take changed code for
code it already built.

A Rust check starts from the files `main`'s last passed check compiled, and compiles only what changed.
The builder keeps them in a folder of its own disk and offers it to a check's step as the device
`keroack.xyz/compiled`: `main`'s to write, a pull request's to read. The step works in a cache mount,
which lies on the same disk, so a copy shares its blocks: loading and saving 3 GB takes under two seconds
and writes almost nothing. `.github/actions/bake/compiled.sh` does both. Cargo goes by dates, which a
build does not keep, so it also dates each source at the check that first saw its content: only a package
with a changed file, and what depends on it, compiles again. A check starts from nothing when it is
dispatched, and when a system package or a program on `PATH` differs, since Cargo does not see a build
script's `buf` or compiler change. A new Infra alone changes neither.
No image build may ask for the device: only the check action allows it.

A Flutter check's test step mounts `/tmp` in memory (`--mount=type=tmpfs,target=/tmp`): for each test file
the compiler writes the whole program there anew, 11.7 GB a run in jaaas's client.

`main` skips the checks of a commit that its pull request already passed
([lanes](consumer-contract.md#lanes)), unless the change touches a lockfile, a build definition or a
CI file: that run also refreshes the dependency layers that pull requests read.

## Configuration

`config.toml` holds the machine's policy, and
[its commented defaults](../provision/internal/config/defaults.toml) document each key. Project needs
stay in project files. Later layers win: built-in defaults, the system file, the user file, the file
`KEROACK_CONFIG` names, a key's own variable (`cache.offline` is `KEROACK_CACHE_OFFLINE`), then flags.

| To see or do                                           | `provision/packages.sh …` |
| ------------------------------------------------------ | ------------------------- |
| where each value comes from, and the files' paths      | `config show`, `path`     |
| the variables and mounts every consumer uses           | `cache env`               |
| each family's place, size and owner; the last clean-up | `cache status --sizes`    |
| what the clean-up would retire                         | `cache retire`            |
| whether the installed clean-up units are current       | `config apply --check`    |

The checkout trampoline runs before the engine exists, so it reads only `cache-placement.env`, which
`config apply` writes. After moving the cache root, run `config apply` once with `KEROACK_CACHE_ROOT`
exported.

## Families

A family is one tool's folder beneath the cache root. Repositories, the host and containers share it
at one identical path, so lockfiles and recorded paths stay valid on both sides. The exceptions have
reasons:

- **Keyed by runtime:** pre-commit environments and Python bytecode, which embed system paths.
- **Keyed by catalog:** toolchains, so projects at different pins never replace each other's.
- **Kept in the project:** mypy's cache. It keys entries by module name alone, so checkouts that
  shared one would overwrite each other. Cargo's build directory is the other: it stays warm with its
  checkout and goes with it.
- **Placed with the checkouts:** uv hardlinks only within one filesystem, so a machine whose
  checkouts sit on another disk places `uv` there.

No family's folder may hold another's, since each cleaner would sweep the other's entries; the engine
refuses such a placement.

## Rust

- Builds outside an interactive shell set `CARGO_INCREMENTAL=0`, because sccache cannot cache an
  incremental compilation. Interactive builds stay incremental.
- sccache strips `SCCACHE_BASEDIRS` from Rust's keys since 0.20, the working directory included, so
  checkouts at different paths can share a crate's result.
- Cargo starts Infra's copy of the engine as its `sccache`, not a shell: a shell drops variables whose
  names it cannot hold, such as `CARGO_BIN_EXE_<bin>` of a hyphenated binary.
- Compilers run in the client and the server only stores, so a lane's lifetime guard contains them. A
  bounded caller starts the server before it enters its guard (`managed_sccache.ensure`).
- Each act job runs its own server, since jobs share the host's network.

## Clean-up

Each cache has one cleaner, and a path changes cleaner in the same change that takes it from its
previous one.

- **systemd-tmpfiles** ages files that are useful alone, by last access.
- **The tool itself** does the rest, on its own or from `keroack-cache-cleanup.timer`.
- **`cache retire`** removes what only the engine can prove unused: a toolchain no pin names, or act's
  state of a repository that is gone. It keeps everything when it cannot read every pin.
- **Nothing clears Go's module cache**, which Go can only empty whole: `setup.sh doctor` reports its
  size.
- **Docker's layers and a project's runtime images** belong to the daemon and to their operator.
  Images act built carry `io.keroack.cache.family=act`; a runtime image carries
  `io.keroack.cache.runtime-family` instead, so the clean-up never takes one.

## Offline

`cache.offline` sets each tool's own switch. Local CI then runs with no network at all, so a step
that would fetch fails at once. `setup.sh warm` fetches what a repository needs, and
`setup.sh doctor --offline` names what is still missing. Android builds stay online: Flutter forwards
no offline switch to Gradle.

`cache.mirror` names a pull-through registry for each upstream, and `cache mirror show` prints what to
configure. Docker reads mirrors for Docker Hub alone; kind's containerd reads them for every registry.

## Safety

A digest is verified at every use, no family lives inside a checkout, and anything uncertain is kept
or refused rather than guessed. Infra's own locks are held by the process they guard, so a killed run
leaves none behind.

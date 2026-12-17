# Naming register

The maintained index of public identifier namespaces. A contract test keeps it
in lockstep with `provision/catalog.json`: every catalog identity must appear
here. Public files, actions, workflows, options, packages, capabilities, and
root units use lowercase kebab-case. JSON fields use snake_case; Infra-owned
public environment variables use `KEROACK_*`. Ecosystem interfaces keep their
native conventions, including `JAVA_HOME`, `UV_PYTHON`, `NPM_CONFIG_PREFIX`,
`GITHUB_*`, Docker image references, and language package identifiers.
Names describe purpose; execution milestone numbers do not belong in source names.

Platforms are `linux-x64`, `linux-arm64`, `macos-x64`, `macos-arm64`,
`windows-x64`, and `windows-arm64`. Public architecture names are `x64` and
`arm64`; adapters translate upstream `amd64`, `x86_64`, `aarch64`, and
`darwin` names at their boundaries. Catalog JSON uses schema-versioned wire names.
GitHub required-context names are externally governed by
[branch protection](branch-protection.md).

Catalog `generated_caches` values are `flutter-bin-cache` (Flutter tool state:
`bin/cache`, `packages/flutter_tools/.dart_tool`, `.pub-preload-cache` and `.git`),
`python-bytecode` (Python `__pycache__` beneath owned interpreter libraries) and
`chrome-extensions` (the empty `extensions` directory Chrome makes beside its executable).
They authorize only those disposable SDK namespaces and are sealed into managed
ownership, not inferred from a package name.

## Verification vocabulary

One word per concept, in code, docs and every tool that reports them:

- **workflow:** the whole Actions graph of a workflow file;
- **job:** one Actions scheduling unit (`plan`, `lane`, `host-lane`, `quality`);
- **lane:** one planned verification unit, a matrix child of the `lane` or `host-lane` job;
- **part:** a project's own root, or one of its components, which Infra plans lanes for;
- **toolchain:** what a part is, a registry row (`python`, `go`, `node-tests`) that Infra detects
  from the files its own tool reads, never declared;
- **starter:** what `project create` renders a new project from (`python-service`, `dart-tui`),
  read by create alone;
- **mode:** a test category, the registry's modes table (`light`, `contract`, `heavy`,
  `host`, `e2e`, `billable`, `quarantine`);
- **trigger:** why a run verifies (`candidate`, `landing`, `weekly`, `release`, `grant`);
- **selection:** which tests a run selects: the registry's `[stages]` (`mapped` or `full`);
- **check:** a reported verdict, such as the required `Project checks` context;
- **slot:** an agent's checkout.

Lane ids follow one grammar: `quality` runs the hooks and declared quality commands;
`quality-<scope>` runs a part's light tests, with lint only where its toolchain lane's commands,
or a component's quality commands, name it (a command-only component runs its commands there);
`test[-<scope>]-<mode>[-<runtime>][-shard-<n>]` runs one mode's tests alone;
`build[-<component>]-<platform>` compiles a target and `verify[-<component>]-<platform>`
compiles and tests one. A scope is
a component, or a project lane beside quality; a runtime is a target platform. Workflow file
names, job ids and required-check names keep their established spellings.

## Catalog packages

| id             | names                                                          |
| -------------- | -------------------------------------------------------------- |
| act            | nektos/act binary                                              |
| android        | Android SDK components                                         |
| android-cli    | Android CLI binary, which installs the SDK's components        |
| b2             | Backblaze B2 CLI standalone binary                             |
| buf            | buf binary                                                     |
| bwrap          | distribution bubblewrap, installed through the package manager |
| certutil       | distribution NSS tools, installed through the package manager  |
| chrome         | Chrome for web tests                                           |
| cloud-init     | distribution cloud-init for node schema checks                 |
| cntb           | Contabo CLI binary                                             |
| dart           | Dart SDK                                                       |
| direnv         | direnv binary                                                  |
| docker         | Docker Engine or Desktop                                       |
| docker-compose | Compose's standalone binary, which a consumer selects itself   |
| flutter        | Flutter SDK                                                    |
| flutter-native | native C++ prerequisites, distinct from the SDK package        |
| gh             | GitHub CLI                                                     |
| git            | Git distribution; also supplies `bash` and `git-bash`          |
| gitleaks       | gitleaks binary                                                |
| go             | Go toolchain                                                   |
| golangci-lint  | golangci-lint binary; its `exhaustive` check gates Go lanes    |
| helm           | Helm binary                                                    |
| jdk            | JDK distribution                                               |
| jq             | jq binary                                                      |
| kind           | kind cluster lifecycle binary                                  |
| kubectl        | kubectl; also supplies `kustomize`                             |
| node           | Official Node runtime with npm and npx                         |
| opentofu       | OpenTofu binary; supplies `tofu`                               |
| powershell     | PowerShell runtime; supplies `pwsh`                            |
| python         | uv-managed CPython                                             |
| ripgrep        | ripgrep binary; stages `rg`                                    |
| rsync          | distribution rsync, installed through the package manager      |
| rust           | rustup-managed toolchain; owns the `cargo` and `rustup` roots  |
| sccache        | sccache binary; Rust's compiler cache                          |
| sqlite3        | distribution sqlite3, installed through the package manager    |
| strace         | distribution strace for Linux syscall tracing                  |
| stripe         | Stripe CLI binary                                              |
| talosctl       | Talos command-line client                                      |
| uv             | uv binary                                                      |
| yq             | yq binary                                                      |

## Capabilities

The launcher `Capabilities:` heading prints capability tokens, never package
ids. Generic `--capability` selections use supplier platform availability, while
positional operations use `direct_platforms`. A capability is not required to
equal its package:

| capability     | supplied by                                       |
| -------------- | ------------------------------------------------- |
| act            | `act`                                             |
| android        | `android`                                         |
| android-cli    | `android-cli`                                     |
| b2             | `b2` on Linux and Windows x64                     |
| bash           | `git` on POSIX                                    |
| buf            | `buf`                                             |
| bwrap          | `bwrap` on Linux                                  |
| certutil       | `certutil` on Linux                               |
| chrome         | `chrome`                                          |
| cntb           | `cntb` on Linux, macOS, and Windows x64           |
| cpp            | `flutter-native`; positional operation on Linux   |
| dart           | `dart`                                            |
| direnv         | `direnv`                                          |
| docker         | `docker`                                          |
| docker-compose | `docker-compose` on Linux                         |
| flutter        | `flutter`                                         |
| flutter-native | `flutter-native`                                  |
| gh             | `gh`                                              |
| git            | `git`                                             |
| git-bash       | `git` on Windows                                  |
| gitleaks       | `gitleaks`                                        |
| go             | `go`                                              |
| golangci-lint  | `golangci-lint`                                   |
| helm           | `helm` on Linux x64                               |
| jdk            | `jdk`                                             |
| jq             | `jq`                                              |
| kind           | `kind`                                            |
| kubectl        | `kubectl`                                         |
| kustomize      | `kubectl`                                         |
| node           | `node`                                            |
| pwsh           | `powershell`                                      |
| python         | `python`                                          |
| ripgrep        | `ripgrep`                                         |
| rsync          | `rsync` on Linux                                  |
| rust           | `rust`                                            |
| sccache        | `sccache`                                         |
| sqlite3        | `sqlite3` on Linux                                |
| stripe         | `stripe` on Linux, macOS, and Windows x64         |
| talosctl       | `talosctl`                                        |
| tofu           | `opentofu` on Linux x64                           |
| uv             | `uv`                                              |
| visual-studio  | `flutter-native`; positional operation on Windows |
| yq             | `yq`                                              |

## Selections

A selection is capabilities, a package or `all`: every catalog package the platform has,
but the suppliers of the capabilities the machine configuration's `provision.host` names
(`KEROACK_PROVISION_HOST` for one run). Lists name capabilities, never a bundle of them.

`--root` and `root_units` name install units. Workflow job and required-context names in
`docs/branch-protection.md` are `externally-bound`.

## Root units

| root unit      | owns                         |
| -------------- | ---------------------------- |
| act            | act install root             |
| android        | Android SDK root             |
| android-cli    | Android CLI root             |
| b2             | Backblaze B2 CLI root        |
| buf            | buf root                     |
| cargo          | cargo home, owned by `rust`  |
| chrome         | Chrome root                  |
| cntb           | Contabo CLI root             |
| dart           | Dart SDK root                |
| direnv         | direnv root                  |
| docker-compose | Compose root                 |
| flutter        | Flutter SDK root             |
| gh             | gh root                      |
| gitleaks       | gitleaks root                |
| go             | GOROOT                       |
| golangci-lint  | golangci-lint root           |
| helm           | Helm root                    |
| jdk            | JAVA_HOME                    |
| jq             | jq root                      |
| kind           | kind root                    |
| kubectl        | kubectl root                 |
| node           | Node runtime root            |
| opentofu       | OpenTofu root                |
| powershell     | PowerShell runtime root      |
| python         | uv Python root               |
| ripgrep        | ripgrep root                 |
| rustup         | RUSTUP_HOME, owned by `rust` |
| sccache        | sccache root                 |
| stripe         | Stripe CLI root              |
| talosctl       | Talos client root            |
| uv             | uv root                      |
| yq             | yq root                      |

## Artifacts

Artifact IDs are `{package-or-component}-{platform}`. Current IDs:

`act-linux-arm64`, `act-linux-x64`, `act-macos-arm64`, `act-macos-x64`, `act-windows-arm64`,
`act-windows-x64`, `android-cli-linux-x64`, `android-cli-macos-arm64`, `android-cli-macos-x64`,
`android-cli-windows-x64`, `android-command-line-linux-x64`, `android-command-line-macos-arm64`,
`android-command-line-macos-x64`, `android-command-line-windows-x64`,
`android-platform-tools-linux-x64`, `android-platform-tools-macos-arm64`,
`android-platform-tools-macos-x64`, `android-platform-tools-windows-x64`, `b2-linux-arm64`,
`b2-linux-x64`, `b2-windows-x64`, `buf-linux-arm64`,
`buf-linux-x64`, `buf-macos-arm64`, `buf-macos-x64`, `buf-windows-arm64`, `buf-windows-x64`,
`buildx-linux-arm64`, `buildx-linux-x64`,
`chrome-linux-arm64`, `chrome-linux-x64`, `chrome-macos-arm64`, `chrome-macos-x64`,
`chrome-windows-x64`, `cntb-linux-arm64`, `cntb-linux-x64`, `cntb-macos-arm64`, `cntb-macos-x64`,
`cntb-windows-x64`, `dart-linux-arm64`, `dart-linux-x64`, `dart-macos-arm64`, `dart-macos-x64`,
`dart-windows-arm64`, `dart-windows-x64`, `direnv-linux-arm64`, `direnv-linux-x64`, `direnv-macos-arm64`,
`direnv-macos-x64`, `direnv-windows-arm64`, `direnv-windows-x64`, `docker-compose-linux-arm64`,
`docker-compose-linux-x64`, `docker-desktop-macos-arm64`, `docker-desktop-macos-x64`,
`docker-desktop-windows-x64`, `flutter-linux-x64`,
`flutter-macos-arm64`, `flutter-macos-x64`, `flutter-windows-x64`, `gh-linux-arm64`,
`gh-linux-x64`, `gh-macos-arm64`, `gh-macos-x64`, `gh-windows-arm64`, `gh-windows-x64`,
`gitleaks-linux-arm64`, `gitleaks-linux-x64`, `gitleaks-macos-arm64`, `gitleaks-macos-x64`,
`gitleaks-windows-arm64`, `gitleaks-windows-x64`, `go-linux-arm64`, `go-linux-x64`,
`go-macos-arm64`, `go-macos-x64`, `go-windows-arm64`, `go-windows-x64`,
`golangci-lint-linux-arm64`, `golangci-lint-linux-x64`, `golangci-lint-macos-arm64`,
`golangci-lint-macos-x64`, `golangci-lint-windows-arm64`, `golangci-lint-windows-x64`,
`helm-linux-x64`,
`jdk-linux-arm64`,
`jdk-linux-x64`, `jdk-macos-arm64`, `jdk-macos-x64`, `jdk-windows-x64`, `jq-linux-arm64`,
`jq-linux-x64`, `jq-macos-arm64`, `jq-macos-x64`, `jq-windows-arm64`, `jq-windows-x64`,
`kind-linux-arm64`, `kind-linux-x64`, `kind-macos-arm64`, `kind-macos-x64`,
`kind-windows-x64`, `kubectl-linux-arm64`, `kubectl-linux-x64`, `kubectl-macos-arm64`,
`kubectl-macos-x64`, `kubectl-windows-arm64`, `kubectl-windows-x64`, `node-linux-arm64`,
`node-linux-x64`, `node-macos-arm64`, `node-macos-x64`, `node-windows-arm64`,
`node-windows-x64`, `opentofu-linux-x64`, `powershell-linux-arm64`, `powershell-linux-x64`,
`powershell-macos-arm64`, `powershell-macos-x64`, `powershell-windows-arm64`,
`powershell-windows-x64`, `ripgrep-linux-arm64`, `ripgrep-linux-x64`, `ripgrep-macos-arm64`,
`ripgrep-macos-x64`, `ripgrep-windows-arm64`, `ripgrep-windows-x64`,
`runner-image-linux-arm64`, `runner-image-linux-x64`,
`rustup-linux-arm64`, `rustup-linux-x64`, `rustup-macos-arm64`, `rustup-macos-x64`,
`rustup-windows-arm64`, `rustup-windows-x64`, `sccache-linux-arm64`, `sccache-linux-x64`,
`sccache-macos-arm64`, `sccache-macos-x64`, `sccache-windows-arm64`, `sccache-windows-x64`,
`stripe-linux-arm64`, `stripe-linux-x64`, `stripe-macos-arm64`, `stripe-macos-x64`,
`stripe-windows-x64`,
`talosctl-linux-arm64`, `talosctl-linux-x64`, `talosctl-macos-arm64`, `talosctl-macos-x64`,
`talosctl-windows-arm64`, `talosctl-windows-x64`,
`uv-linux-arm64`, `uv-linux-x64`,
`uv-macos-arm64`, `uv-macos-x64`, `uv-windows-arm64`, `uv-windows-x64`, `yq-linux-arm64`,
`yq-linux-x64`, `yq-macos-arm64`, `yq-macos-x64`, `yq-windows-arm64`, `yq-windows-x64`.

The container images beside the runner image: the Dockerfile frontend every Infra Dockerfile names
and the image integration suite's fixture registry, `dockerfile-frontend-image-linux-x64` and
`registry-image-linux-x64`.

The bootstrap manifest is `provision/catalog.json`.

## Agreements

`android-sdk-license`, `docker-desktop-terms`, `visual-studio-license`,
`winget-package-agreements`, `winget-source-agreements`.

## Probe kinds and expected names

Probe _kinds_ — `android-sdk`, `command-version`,
`docker-readiness`, `file-identity`, `flutter-sdk`, `jdk`, `kubectl-kustomize`,
`native-prerequisites`, `package-manager` — name the identity check, not a CI
action. The catalog `probe` field is a package identity declaration;
image availability probing is an internal batch-build operation.
Expected-value names stay with their package probes.

## Environment activations

Activation tokens — `direnv-shell-hooks`,
`macos-gnu-toolchain`, `node-direct`, `none`, `rustc-wrapper`, `uv-python-interpreter` —
name what a package publishes into the environment. They are catalog values in
`platform_bindings[<platform>].environment_activation`, resolved by the engine.
Publication targets interpret the activation independently. Direnv shell hooks
belong to user shell publication; the GitHub publisher emits no direnv hook.

## Launcher grammar

`install` mutates, `verify` checks readiness, `plan` observes planned work,
repeated `--capability` selects capabilities, and `--root` overrides an install unit.
`all` selects every package the platform has but what the machine provides, and
`help`/`-h`/`--help` print usage. A package, capability, or `all` selection is
required by low-level install/verify/plan commands. Capability selections exclude
positional packages, versions, and `all`. Generated setup wrappers supply their
project's development capabilities only when their caller omits a selection.

Checkout launchers also expose `env [--format json|nul|sh | --format direnv [--root DIR]]
[--cache]` for passive activation of all installed catalog packages. It takes no package,
capability or version arguments; `--root` names the project whose version and venv
direnv's script adds. JSON reports `variables`, ordered `paths`, and `watch_files`; `sh` and
`direnv` write a script of `export` lines or direnv stdlib calls; the NUL transport uses
NUL-terminated key/value records and a final empty `DONE` record.
`PATH` and `WATCH_FILE` identify path and reload records. Other keys name only
package activation variables. First-run trampolines expose it only with an explicit local `--checkout`.
Rejected remembered-root state returns a watch-only snapshot with an `error` in
JSON or a final diagnostic `ERROR` record replacing `DONE`. It contains no
activation values and permits direnv to watch for state repair.

Checkout launchers expose `hook codex --root PROJECT_ROOT`, which reads one Codex event on
standard input and answers with the project's rules for the files the call touches; each
project's `.agents/hooks/run.sh` runs it.

Install accepts `--elevation ask|never|allow`. Plan accepts
`--format human|json`. Plan JSON is informational; installation re-resolves the
selection under its lock. Plan JSON (schema 2) exposes canonical `capabilities` and
`selection_identity` separately from the original `selection`; these do not
identify package recovery transactions. Managed Node publishes `NPM_CONFIG_PREFIX` and
`NPM_CONFIG_MIN_RELEASE_AGE=7`, and
managed Python publishes `UV_PYTHON`, `UV_PYTHON_INSTALL_DIR`, and
`PYTHONPYCACHEPREFIX`. Rust publishes absolute `RUSTUP_TOOLCHAIN` alongside
`RUSTUP_HOME`, `CARGO_HOME`, `CARGO_INSTALL_ROOT`, `RUSTUP_AUTO_INSTALL=0` and
`CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE=7 days`; sccache publishes its
absolute executable as `RUSTC_WRAPPER`.

Install also accepts `--repair-extraction-metadata` with one explicit positional
direct-archive package ID and its `--root UNIT=ABSOLUTE_PATH`, without a version
or companion roots. It repairs only that already-ready receipt-owned root from
verified cached supply. Capabilities, `all` and other actions reject it; it is
not a general force or reinstall option. This explicit path alone may read an
original schema-4 catalogue without schema-5 release-tracking fields; ordinary
catalogue loading remains schema-5-only, and the original bytes/digest remain
unchanged. See the
[retained-root procedure](provisioning.md#repair-archive-extraction-metadata).

`--fresh-frozen-flutter` names the separate cache-only absent-root compatibility
operation: only `install flutter --root flutter=ABSOLUTE_PATH --elevation never`
on Linux x64, with the exact original schema-4 catalogue and frozen supply.
It accepts no version, capability, `all`, companion root, repeated flag or
extraction-repair combination. Its catalogue is restricted to this install;
ordinary catalogue inventories and schema-5 loading remain unchanged. See the
[absent-root preparation procedure](provisioning.md#fresh-install-the-frozen-flutter-supply).

## `KEROACK_*` environment variables

| variable                                       | names                      |
| ---------------------------------------------- | -------------------------- |
| `KEROACK_ACT_CGROUP_PARENT`                    | a run's jobs' cgroup       |
| `KEROACK_ACT_PATH`                             | act executable for tests   |
| `KEROACK_ACT_VERSION`                          | act version pin            |
| `KEROACK_BILLABLE_GRANT`                       | a session's billable grant |
| `KEROACK_BASE`                                 | the commit a change starts |
| `KEROACK_BILLABLE_TESTS`                       | billable tests' opt-in     |
| `KEROACK_BILLABLE_BUDGET_USD`                  | billable tests' budget     |
| `KEROACK_BILLABLE_LEDGER`                      | a budget's reservations    |
| `KEROACK_BUILD_NUMBER`                         | a lane's commit count      |
| `KEROACK_BASE_IMAGE`                           | immutable base image       |
| `KEROACK_CATALOG_SHA256`                       | catalog digest             |
| `KEROACK_COMPARE_MODE`                         | tree-digest compare mode   |
| `KEROACK_DOWNLOAD_CACHE`                       | verified archive cache     |
| `KEROACK_ENGINE_TREE_SHA256`                   | engine tree digest         |
| `KEROACK_EXECUTION`                            | plan and lane execution    |
| `KEROACK_EXPECT_WEB_TEST_RUNTIME`              | Chrome web-test gate       |
| `KEROACK_FINGERPRINT`                          | runner fingerprint         |
| `KEROACK_IMPACT_MAP`                           | the map a selection reads  |
| `KEROACK_IMPACT_MODE`                          | a recording lane's mode    |
| `KEROACK_IMPACT_RECORD`                        | a recording's partials     |
| `KEROACK_IMPACT_ROOT`                          | a recording's repository   |
| `KEROACK_JOB_IMAGE_CATALOG`                    | raw image catalog SHA-256  |
| `KEROACK_JOB_IMAGE_HOOK_HOME`                  | absolute warmed hook home  |
| `KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256`           | raw warming lock SHA-256   |
| `KEROACK_LANE`                                 | the one lane a run plans   |
| `KEROACK_LEFT_NATIVE` / `KEROACK_RIGHT_NATIVE` | tree-digest compare sides  |
| `KEROACK_LOCAL_IMAGE_REPOSITORY`               | local image repository     |
| `KEROACK_PROBE_EXECUTABLE`                     | attest executable          |
| `KEROACK_PROVISION_LAUNCHER`                   | launcher path              |
| `KEROACK_READ_ONLY`                            | a read-only lane's tests   |
| `KEROACK_RECIPE_SHA256`                        | recipe digest              |
| `KEROACK_RELEASE`                              | a lane's version.txt       |
| `KEROACK_RUNNER_IMAGE_ID`                      | runner image id            |
| `KEROACK_RUNNER_PACKAGE_SHA256`                | runner package digest      |
| `KEROACK_SCHEMA`                               | contract schema            |
| `KEROACK_TARGET_PLATFORM`                      | linux/amd64                |
| `KEROACK_TARGET_RELEASE`                       | ubuntu-24.04               |
| `KEROACK_TOOLCHAIN_IMAGE_ID`                   | fingerprint image id       |
| `KEROACK_TOOLCHAIN_PROFILE_SHA256`             | inner profile digest       |
| `KEROACK_TOOLCHAIN_ROOTS_SHA256`               | inner roots digest         |
| `KEROACK_TRIGGER`                              | the run a plan selects for |
| `KEROACK_VERSION`                              | a lane's release+commit    |
| `KEROACK_WORKFLOW_REF`                         | defining workflow ref      |
| `KEROACK_WORKFLOW_SHA`                         | defining workflow commit   |

## Composite actions

The maintained Actions are `bake` and `images`. Public action inputs and outputs use
kebab-case: `targets`, `selected`, `skipped`, `repository-root`, `commit-oid`, `git-ref`,
and `local-repository`; their CLI counterparts use the same spellings. Receipt JSON remains
snake_case.

The images stub builds with the remote client, on the estate's runners alone; the image
CLI's client selection uses `container-client`, `containerd-address`,
`containerd-namespace`, `nerdctl-snapshotter`, `builder-state-root`, `buildx-binary`,
`buildkit-host` and `export-directory`. These select
supported adapters and prerequisites, not a repository-wide CLI allowlist.

`bake` owns the optional `targets` input and `selected`/`skipped` outputs for path-scoped
BuildKit Bake checks declared in `.keroack/ci.json`. `images` accepts `elevation` (`never`
by default, used when provisioning `bash docker git jq` under act), `targets`, and
`verify-reproducibility`, and publishes a complete `receipt` path.

There are no reusable workflows: a consumer's quality stub calls Infra's `bake` action and
its images stub calls Infra's `images` action at the gitlink's commit, fetched from
GitHub, and the gitlink is the only Infra pin. Lane ids follow the lane grammar
under Verification vocabulary. The marker's
`hooks.post-sync` command runs after locked dependency installation and before
hooks and Light tests.
The optional conventional `tools/prepare-python-dependencies.sh` is caller-owned;
it is not a workflow input. The shared Python workflow and Bash development setup
source a regular, non-symlinked hook from the project root after provisioning and
immediately before locked Python sync in the same strict Bash subshell. Absence
keeps existing sync behavior; other entry types refuse. The caller owns cleanup;
exports, cwd changes, and traps are confined, and cleanup completes before
post-sync preparation, checks, SDK setup, or Git hook installation. See the
[hook contract](../README.md#scaffold-a-project).

## Cache authority

[Caching](caching.md) and the [consumer contract](consumer-contract.md) define these names.
Cache families are `downloads`, `toolchains`, `uv`, `pub`, `pre-commit`, `cargo`,
`cargo-build`, `sccache`, `go-mod`, `go-build`, `gradle`, `npm`, `impact`, `act`, and `generated`;
each names a `[cache.<family>]` table in `config.toml` and an entry of `cache status`.
Configuration keys are kebab-case beneath `schema`, `cache.root`, `cache.offline`,
`cache.min-free`, `cache.gc-every`, each family's `path`, the `max-age` of `downloads`,
`toolchains`, `pre-commit`, `ruff`, `cargo-build`, `impact` and `generated`,
`cache.toolchains.repos`, `cache.cargo.clean-every`, and `direnv.allow`; a key's
environment variable is
`KEROACK_` plus the key in upper case with `.` and `-` as `_`, and `KEROACK_CONFIG` names a
configuration file layered above the user's. Engine operations add `config`
(`path`, `show`, `get`, `set`, `validate`, `schema`, `init`, `apply`), `cache` (`env`, `status`,
`retire`, `mirror`), `cache status`'s `last_cleanup` (`at`, `result`), `act` (`config`, `doctor`), `project` (`plan`, `describe`,
`pre-commit`, `agents`, `classify`, `test`, `artifacts`, `schema`), `catalog` (`outdated`, whose
entries are `current`, `lagging`, `held` or `unknown`; feeds are `github-releases`, `github-tags`,
`json-index`, `oci-tag`, `oci-tags`, `android-repository` and `properties`, a version they track `pin`, `artifacts` or
`expected:` a probe value, and a `lag` its `reason` with `until` or `event`), and `lock`; the
registry's `pre-commit`
key names layers in `scaffold/pre-commit` (`base`, `python`, `dart`, `flutter`, `go`, `cpp`);
act's configuration sets
`vars.ACT` and, for one checkout (`<Git directory>/keroack/act/actrc`), `vars.KEROACK_RUN`, which `git act`
names; a caller's `KEROACK_TRIGGER` names the run's trigger, and act's state in the `act` family is
`servers/<key>/`, `actions/<key>/`, `apt-lists/<runner key>/` and
`apt-sandbox.conf`, a bare act's key being `machine`; the cache cleanup's units are
`keroack-cache-cleanup.service` and `keroack-cache-cleanup.timer`, which run the engine's state's
`provisioner/<digest>` copy, and the cache
placement the trampoline reads is the engine's state's `cache-placement.env`. The direnv library is
`tools/cmd/project/use-keroack.sh`, defining `use_keroack`. The verification workflow is
the quality stub, whose jobs run the `bake` action. `project.toml`
adds `project.links` as an array of opt-in registry link-set names, `project.verbatim` as an array of exact file paths, `components.<name>` tables with
`path`, a directory or one marker file in it, `hooks` with `pre-sync` and
`post-sync`, and `[[artifacts]]` with `name`, `url`, `sha256` and `size`; the pytest test-mode
plugin is `tools/pytest/keroack_pytest_modes.py`; the registry's `[[modes]]` table (`name`, `label`, `triggers`, `once`, `blocking`,
`offline`, `read-only`, `placement`, `runner`; the modes `light`, `contract`, `heavy`, `host`,
`e2e`, `billable` and `quarantine`, the triggers `candidate`, `landing`, `weekly`, `release` and `grant`), a
toolchain's `markers`, `modes` (`find`, `timeout`, `tests`), `scratch` and `temporary`, and a lane's `tests`
plan a lane's `mode`, `placement`, `sync`, `triggers`, `blocking`, `tests`, `confine` (`offline`, `read_only`,
`writable`, `temporary`); `keroack-provision confine` (`--network off`,
`--read-only`, `--writable`, `--temporary`) runs a lane's tests, `project affected`
names the parts a change reaches, `project impact` (`--merge`, `--nearest`) records and names
test-impact maps, `project collect` names the environment a lane's tests list their files in,
`project select` names a lane's tests there, and
`KEROACK_READ_ONLY=1` marks a read-only lane's,
and `KEROACK_BILLABLE_TESTS=1` is billable tests' opt-in; `rust` and `go` are toolchains of a project's own part or a component's, and the registry is `scaffold/templates/registry.toml`, its starters' layers under `scaffold/templates/starter/` and its toolchains' and options' under `scaffold/templates/toolchain/`. Setup entry
commands are `install`, `development`, `warm`, `doctor`, `verify`, `refresh`, and `bump`. A product's
workspace starts with `tools/cmd/project/workspace.sh --parent DIR --name NAME --mission TEXT
[--coordinator COMMAND] STARTER:REPOSITORY[:PLATFORMS]...`, and a new project's GitHub repository
and disabled `main` ruleset come from
`tools/cmd/project/create-github-repository.sh OWNER/NAME [--apply]`.

## Generated setup runners

Consumer `setup.sh` and `setup.ps1` are generated from `scaffold/templates/base`
and refreshed together. The Bash stub delegates to Infra's
`tools/cmd/project/setup.sh` as `ROOT TASK ...`; the PowerShell bootstrap,
`scaffold/templates/base/setup.ps1`, is the one canonical Windows source: it
installs or discovers full Git for Windows and hands every task to the adjacent
`setup.sh` in its Bash, mapping Bash's reserved reboot status 194 to the outer
PowerShell 3010. The shared setup takes the development capabilities and
every step that depends on the parts from the engine's project plan. The tasks are `install`,
`development`, `warm`, `doctor`, `refresh` (`--check`), `bump` and `verify`
(`--drift`, what an older pin's hooks run). Install's and development's
defaults are every project's capabilities, its parts' toolchains' and options' and
the selected host capabilities from the plan; explicit selectors override them.
These runner interfaces are internal to the pinned wrapper/Infra pair; the
consumer-facing commands remain the setup entrypoints.

## Tests

`tests/` module names are categorized by domain under
`tests/{contract,provision,scaffold,lifecycle,workflows}/`.

Docker cache ownership labels are `io.keroack.cache.family` for the images a cache family
builds and `io.keroack.cache.runtime-family` for a project's runtime images, which its operators
prune with Docker's own `docker image prune --filter label=io.keroack.cache.runtime-family=<family>`.
The family key must not label runtime images.

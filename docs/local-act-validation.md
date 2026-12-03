# Local CI with act

Local CI is plain [act](https://github.com/nektos/act) running a repository's committed
workflows on Linux/amd64. It supplements hosted CI; it cannot prove native platforms, devices,
signing, terminal lifecycle, accessibility, publication, or hosted services.

## Configuration

act reads its configuration as its own command line, one flag a line. The engine renders it
from [`provision/catalog.json`](../provision/catalog.json), the sole runner identity
authority, and the machine's [cache configuration](caching.md):

```sh
bash provision/packages.sh act config            # print it
bash provision/packages.sh act config --write    # write the machine's, $XDG_CONFIG_HOME/act/actrc
```

(`third_party/keroack/infra/provision/packages.sh` in a consumer.) With the machine's file
written, a bare `act` in any repository runs what act can run for the event: a consumer's
quality stub (plan, lanes, the aggregate); Infra's plan,
lanes, its repository audit (the quality-repository lane) included. The audit scans the files Git
holds in the working tree, untracked ones included, never those it ignores: a job binds the
user's checkout, whose ignored caches, run records and `.secret` are no content of the
repository's. Jobs that run hosted only test `vars.ACT`, which the file sets,
because a job's condition cannot read `env.ACT`.

The file pins every job to the catalog's runner image, or to the prerequisites image below,
for `ubuntu-24.04` and `ubuntu-latest`; it binds the checkout, never pulls, runs one job at a
time, removes containers, gives jobs no `.env`, `.secrets`, `.vars` or `.input` file and an
empty `GITHUB_TOKEN`, and keeps act's action sources and cache server in the `act` family.

Jobs take their caches from the engine's `cache env --for container`, as every consumer of
the machine's caches does: each family mounted at the host's own path, as the checkout is, so
recorded paths (`.dart_tool/package_config.json`, a venv's interpreter) stay valid on both
sides, and each tool's own variable names it (`UV_CACHE_DIR`, `PUB_CACHE`, `CARGO_HOME`,
`SCCACHE_DIR`, `GOMODCACHE`, `GOCACHE`, `GRADLE_USER_HOME`, `npm_config_cache`,
`KEROACK_DOWNLOAD_CACHE`). Provisioning in a job act runs publishes none of these, which the job
already holds. pre-commit's hook environments, which embed interpreter paths, are
kept per runner image, and the engine's packages and state (`XDG_DATA_HOME`,
`XDG_STATE_HOME`) per runner image and catalog, so jobs on different catalogs never replace
each other's packages. On Windows, whose paths a Linux container cannot name, mounts go
beneath `/var/cache/keroack`. No family may live inside the checkout or its Git metadata.

Where Docker maps no user, a container job runs as root over the checkout and the host's
directories it binds, which the configuration names in `KEROACK_HOST_DIRECTORIES`; each lane's
last step, whatever its result, gives back to the checkout's owner what root left there, so the
user's own runs and a host lane find their files theirs. It gives back the checkout first, and
fails, naming each entry quoted, if root's files remain in it, its submodules' metadata included
where it lies physically beneath the checkout, as in an ordinary clone's `.git/modules`. It then
gives back the bound directories, which other lanes write meanwhile, and only warns for them:
where the lane's checkout is itself a linked worktree or a submodule, its Git directory lies
outside it, among them, with the metadata of the submodules nested in it, and is given back best
effort only. Nothing walks what lies on another filesystem mounted inside the
checkout, nor what a process the lane left running writes after the walk. The step runs within
the lane's timeout, so a lane stopped:

| When the lane stops                             | What root may still own                                              |
| ----------------------------------------------- | -------------------------------------------------------------------- |
| before the step, or as it starts                | anything it wrote, in the checkout and the bound directories         |
| while the step gives back the checkout          | part of the checkout, and the bound directories                      |
| while the step checks the checkout              | the bound directories; the checkout was given back, but not verified |
| while the step gives back the bound directories | part of them, with no warning                                        |

A warning means the step could not give back some of root's entries in a bound directory. It names
them as the lane's container sees them: such a path is not a host path, and the apt lists a
container sees at `/var/lib/apt/lists` are act's own, never the host's. The next container lane's
handback tries again, and may warn again. This guide gives no command to change owners by hand,
because the directory a container path stood for in a past run cannot be established from the
current settings.

## One checkout: `git act`

```sh
bash provision/packages.sh act config --root . --write   # setup.sh development does this
git act workflow_dispatch -W .github/workflows/ci.yaml --job quality
KEROACK_TRIGGER=weekly git act workflow_dispatch -W .github/workflows/ci.yaml --job quality
git act workflow_dispatch -W .github/workflows/quality.yaml   # a consumer's stub
```

`act config --root DIR --write` renders the checkout's configuration into its Git directory,
`<Git directory>/keroack/act/actrc`, and sets the repository's `git act`: act with that folder
as its configuration home (`XDG_CONFIG_HOME`), so it reads the checkout's configuration and never
the machine's, which another Infra version may have written, holding the repository's lock,
`flock -F -E 75 -w 0` on its Git common directory. One run at a time runs
per Git repository, in any of its linked worktrees; a separate clone, such as a coordinator's
check slot, has its own lock and its own act state, so its runs go in parallel. Another run of
the same repository fails at once with status 75, and the kernel
releases the lock with act, however act ends. Each `git act` names its run
(`vars.KEROACK_RUN`), so act keeps its job containers apart from those of a run Docker may
still be removing. A plan's act commands, its local CI and each lane's, render the
configuration first, so any clone runs them.

The configuration binds the checkout into jobs, mounts the object stores the checkout borrows
through Git alternates read-only at their own paths, and a linked worktree's repository Git
directory at its own. For a consumer checkout, it validates the canonical clean
`third_party/keroack/infra` submodule before writing state (refusing absent, uninitialized,
standalone, dirty, or mismatched checkouts) and maps
`--local-repository keroack/infra@<gitlink>=<checkout>` so `act` (and `act doctor`) resolve the
pinned remote Infra actions locally without ambient tokens or `GIT_CONFIG_*` reaching jobs. It
refuses a `~/.actrc` or a checkout's `./.actrc` holding more than
comments: act reads both too, and their container options, secrets or env file would reach jobs
past any flag.

What a run varies comes from its caller's environment, which act expands in the configuration
(`${NAME}`, empty where unset); jobs see no other variable of the caller's. `git act` starts act
with only those variables and the ones act and a self-hosted job need (`HOME`, `USER`,
`LOGNAME`, `PATH`, `LANG`, `LC_ALL`, `TERM`, `TMPDIR`, Docker's `DOCKER_HOST`, `DOCKER_CONTEXT`,
`DOCKER_CONFIG`, `DOCKER_CERT_PATH`, `DOCKER_TLS_VERIFY` and `DOCKER_API_VERSION`, the
`SSH_AUTH_SOCK` an `ssh://` daemon's connection uses, the user systemd's `XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS`, and
the orchestrator runner's job marker environment variable, by which it stops what a check leaves),
each where the caller sets it. A run's trigger
selects the plan's lanes (the README's Test modes): a dispatch is a candidate unless
`KEROACK_TRIGGER` names another (`candidate`, `landing`, `weekly` or `release`),
`KEROACK_LANE` names one lane that runs alone, `KEROACK_IMPACT_MAP` names a map within the
checkout, which jobs bind at its own path, that selections read and recordings update, and
a caller that sets `KEROACK_BILLABLE_TESTS=1`, which the user grants, adds the billable lanes,
which no other run runs; they spend within the caller's
`KEROACK_BILLABLE_BUDGET_USD`, where it gives one, reserving from the ledger the caller names in
`KEROACK_BILLABLE_LEDGER`, a file in the directory `cache env --format json` names
(`billable_ledgers`), which every job reaches at its own path. `KEROACK_BASE` names the commit
the change starts from: a lane that only syncs and tests then runs where the change reaches its
part, as the README's Test modes say. A caller that measures a run's CPU names a cgroup parent,
such as a systemd slice of its own for the run, in `KEROACK_ACT_CGROUP_PARENT`: the jobs'
containers run beneath it, where its CPU accounting counts them. A checkout's jobs carry a
checkout label holding the full SHA-256 of the checkout's physical root in hex, by which a
coordinator finds the containers its checkout's runs left.

act's exit status is the run's. act v0.2.89's
[job executor cleanup](https://github.com/nektos/act/blob/v0.2.89/pkg/runner/job_executor.go)
has a fixed one-minute deadline, which a loaded Docker daemon can exceed after successful
jobs; a plan's commands run act with `--json`, by which a caller tells that failure from a
failed job. act keeps one result for a whole matrix (`setJobResult`), so once a lane fails every
later lane's `jobResult` reads `failure`: a lane's own result is its `Run the lane` step's
`stepResult`, and the run's is the aggregate job's.

`--offline`, or the machine's `cache.offline`, renders jobs with no network (`--network
none`), act's cached actions and each tool's offline switch; `cache.root` places every family
beneath a directory.

act's state lives in the `act` family, per repository keyed by its physical Git common
directory: `servers/<key>/` holds the local cache server, the empty policy file and the
repository it belongs to, for the collector; `actions/<key>/` holds the action sources.
The server remains available for consumer actions; Infra's actions use no `actions/cache`
steps. A bare act's key is `machine`. `apt-lists/<runner key>/` holds the runner image's
package lists.

## Images and system packages

What apt installs lives outside every family. The prerequisites image preinstalls the
catalog's common apt packages and the Ubuntu apt packages selected by the checkout's
eligible Linux container lanes. Bare act and checkouts whose eligible lanes need
only common packages use the common set. The image also carries the
pipeline's Buildx client at
`tools/internal/images/toolchain.json`'s pin (the catalog's `buildx-linux-x64`,
checksum-verified) in Docker's first system plugin folder, so a job's `docker buildx` is the
version the build requires, as the estate's runner image ships it, built once per runner image
and package set by BuildKit with apt's lists and downloads bound in rather than kept, labelled as act's
(`io.keroack.cache.family=act`) and tagged for its act scope, so the cache cleanup's Docker
prune removes it once the scope's next package set supersedes it. apt reads Ubuntu's own
sources alone, with their URIs pointing to the catalog's dated archive at snapshot.ubuntu.com.
APT skips the runner image's other archives, including PPAs. Moving the snapshot builds a new
image. Writing a configuration online builds it when it is missing. A failed build leaves
jobs on the runner image, installing the packages themselves,
and `KEROACK_ACT_PREREQUISITES_IMAGE=0` keeps them there. apt downloads as the job's root
(`/etc/apt/apt.conf.d/99keroack-cache`, read-only), so the kept lists hold no file of an
unmapped sandbox user, and keeps what it downloads in the download cache's `apt-archives/`,
out of reach of the runner image's docker-clean hook.

Each job's sccache server listens on a socket in the job's own `/tmp`
(`SCCACHE_SERVER_UDS`): jobs share the host's network, where the default TCP port would join
another job's server, which cannot see the job's files. Jobs get a 2 GB `/dev/shm`, as hosted
runners have more than Docker's 64 MB: Chrome passes loaded scripts through it, and a Flutter
web suite stalls without it.

## The image stub

The image stub runs on the estate's runners alone: its job tests `vars.ACT`, which local CI
sets, and is skipped. A repository or organization variable named `ACT` is reserved to local
CI, since a value of `true` skips the images job on the estate's runners too. Under act the
images action builds locally with Docker into the checkout's own namespace. Infra's hosted
`Service pipeline` check exercises that action with its committed fixture workflow. Developers
can build a project's declared images on their Docker daemon with the CLI described in
[Portable image pipelines](container-builds.md).

## The quality stub

Act's job limit does not reach matrix children, so the
plan sets `max_parallel` to 1 under act: act reads `strategy.max-parallel` without evaluating
its expression and runs a matrix with an unreadable limit one job at a time, while hosted
runs take the plan's value. Under act the plan keeps `quality`, the Dart Linux target or the
selected Flutter Android, Linux and Web targets, and each component's lane, and reports
selected iOS, macOS and Windows targets as deferred to native hosts. A lane's light tests run
in a network namespace of their own (`keroack-provision confine`), which needs the
`--cap-add SYS_ADMIN` and `--security-opt apparmor=unconfined` the rendered configuration gives
job containers: Docker's `docker-default` AppArmor profile refuses the confinement's mounts
whatever the capability, and a host without AppArmor ignores the option. A job already holds the
Docker socket act binds into it, which is the machine's root, so this gives it no reach it
lacks. The marker's
`hooks.pre-sync` file runs before locked synchronization and `hooks.post-sync` after it, as in
[development](../README.md#scaffold-a-project). The aggregate succeeds only when planning and
every planned lane succeed; a local pass is separate from the hosted `Project checks`
context. A `host` lane, for tests that need the machine's own services such as its user systemd,
runs on runner `keroack-host`, which the rendered configuration maps to act's `-self-hosted`
platform: its job runs on the machine, outside a container, so only the machine its tests need
runs it. act gives such a job an empty workspace of its own, where it skips the checkout it
binds, so the `host-lane` job links it to `KEROACK_CHECKOUT` and validates the initialized
`third_party/keroack/infra` submodule directly without re-initializing Infra, handing the engine the
checkout's physical root. The job inherits act's environment, the variables `git act` keeps of its
caller's, and runs as the same user,
which isolates no file of the user's; its Python project environment lies in its own
`RUNNER_TEMP`, apart from another clone's host job.

Flutter quality runs VM tests alone, retaining their concurrency of four. With Web selected,
each Chrome entry (`test-light-web-shard-<n>`, a Flutter test component's
`test-<name>-light-web-shard-<n>`, and each nonbillable mode's, such as `test-heavy-web-shard-<n>`) runs on Linux on its share of at most
twelve test files: `CHROME_EXECUTABLE=chrome flutter test --platform chrome --no-pub
--dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true --concurrency=1 --fail-fast --reporter expanded
--file-reporter "json:$KEROACK_REPORT.raw" <files>`, with its mode's tags and eligibility. Serial
browser scheduling keeps queued suites from spending their loading budget behind Flutter's
browser lock, and each entry's report is its own.

The `package:test` JSON events become the entry's `.cache/lanes/<id>.json` report after a pass or
failure, as every lane's runner record does. Files flush when the runner closes; killing a run
can lose its latest events or leave a partial report. Fail-fast refuses remaining test bodies after a registered
test failure and keeps the check red; child failures propagate through the CLI/action with
their original status.
The selected `test_core 0.6.18` does not apply fail-fast to failed suite loads: it still
attempts queued loads, each subject to the consumer's loading bound. The deterministic
fake-browser witness records this limitation separately from body-failure fail-fast and
successful Mock closure; it does not establish immediate refusal after a load timeout.
Suite-loading timeouts are the consumer's browser policy, and do not bound prior compilation
or guarantee runner shutdown. The caller's finite guard and ordinary owned-process cleanup
remain necessary if shutdown stalls.

Fail-fast, interrupted, partial, timed-out and failed runs never qualify publication. A pass
still requires every eligible test to complete with successful terminal JSON, including GUI's
27 standing-consent fixture cases, all three observer cases and unchanged 20 MiB recovery
coverage. No skip, quarantine or mode migration follows from this policy. Mock shutdown
checks do not prove CanvasKit initialization or Native/full C11 qualification.

## Earlier wrappers' caches

Runs at Infra pins before 15fd2113 kept their own generations (`repositories/`, `locks/`,
`shared/` beneath their act cache root), and before 7eebb4bb a run's copy of its caller
(`servers/<key>/project-run.*`). No pin in use makes them any more and nothing collects them: an
operator removes what remains once. Docker's own `docker buildx du --builder NAME` and
`docker buildx prune --builder NAME --filter until=DURATION` inspect and prune a Buildx
builder's cache.

## Native-platform qualification boundary

Every act job runs inside the cataloged Linux/amd64 image. It does not qualify Windows or
native macOS behavior, even when invoked from those hosts: the macOS integration, Dart, iOS
and macOS build paths remain unqualified until they pass on a native host or funded runner at
the exact catalog and commit identities. Report that state as environment-blocked, never
deferred or green. Record the checkout revision, catalog digest, selected job and result for
each run; earlier local passes do not qualify a changed candidate.

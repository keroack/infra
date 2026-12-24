# Portable image pipelines

Hosts, containers, and GitHub Actions invoke the same Bash scripts. Consumers
declare independent named images in static Docker Bake JSON and
`.keroack/images.json`; Actions adapt explicit inputs and output files. Docker and nerdctl are preferred for container operations; other suitable
clients are permitted. The interfaces below define supported pipeline capabilities.

## Adoption

The service starter contains `docker-bake.json`, whose target building the root
`Dockerfile` makes a Python project a service, and `.keroack/images.example.json`.
Copy the example to `.keroack/images.json` and commit it to declare the images the project
builds. Configure the repositories and build paths; for the service starter, name your console
script as the bake target's `ENTRYPOINT` argument, and commit the configuration and sources.
`bash setup.sh refresh` then renders `.github/workflows/build-image.yaml`, and
`bash setup.sh development` provisions act and Docker. A project of any toolchain, or of none,
adopts the same way. The engine takes the descriptor's presence alone, a tracked regular file: a symlink, a directory or a path the worktree lacks declares nothing, and a file it could not read declares as any other. Two reads open nothing: whether the project holds a path as a tracked regular file, asked of the descriptor and of a component's `path`, which may name it, and whether it tracks a marker its toolchain names by the file alone. A marker read for its content (a key, a pattern or a bake target) and a platforms file are opened, and a link there is followed: a tracked `pyproject.toml` that is a link to the descriptor opens it. The images pipeline's own `tools/cmd/images/descriptor.jq` admits or refuses its content when the workflow runs.

A service's Dockerfile is its own, which `project create` renders once from the starter: BuildKit
stages from the catalog's Python and uv images pinned by digest (uv copied with
`COPY --link`), the locked third-party dependencies synchronized from the lockfile
alone, then the project and its path dependencies installed as wheels with
`uv sync --locked --no-dev --no-editable`, both through the `keroack-uv` cache
mount, and a non-root runtime running `ENTRYPOINT`. It compiles no bytecode and writes no
installer metadata (`UV_NO_INSTALLER_METADATA`): either would put a time of the build into the
image, preventing deterministic output. Build backends resolve within
uv's build isolation; pin them with `[tool.uv] build-constraint-dependencies`. The
ignore file beside it is the project's.

The descriptor selects exactly one `bake_file`, and may set a top-level `"runner"` hardware label
matching `^ubuntu-24\.04-[1-9][0-9]*c-[1-9][0-9]*g$` (default `ubuntu-24.04-2c-3g`), which
`setup.sh refresh` renders into `.github/workflows/build-image.yaml`'s literal `runs-on:` without
affecting `recipe_sha256` or target `platforms`. Its image keys select concrete
Bake targets; each image declares an untagged `repository` and nonempty
`build_paths`. An image may name its own `version`, a committed file at or beneath one
of its string `build_paths`, whose version its tags carry, as each component of a
project made of them keeps its own; an image naming none carries the root
`version.txt`'s. A descriptor maps no deployment: a service's product platform names
the images each environment runs ([service promotion](service-promotion.md)).

To select only directories in a Git submodule, add an object to that target's
`build_paths` alongside its ordinary paths:

```json
{
  "gitlink": "third_party/acme/sdk",
  "directories": [
    { "path": "contracts/product/python", "tree": "<40 lowercase hex digits>" }
  ]
}
```

Obtain the tree with `git -C third_party/acme/sdk rev-parse HEAD:contracts/product/python`.
The parent gitlink supplies the commit and its committed `.gitmodules` registration
supplies the GitHub repository. Keep whole and scoped selections disjoint within
a target. The scoped gitlink cannot carry a patch and each selected tree contains
only directories and regular Git files.

Refresh resolves the staged descriptor, registration and gitlinks and checks the
trees in the registered sibling object store. Stage the rendered workflow before
checking drift. The check compares its staged bytes and Git mode with the render.
The workflow prepares each distinct sibling action at the exact pin. On a hosted runner, Cluster must approve
that action before acquisition and demonstrate effective read-only access to the
mounted action store before activation. The image build checks its committed
workflow, checkout and Infra action before opening the pinned sibling archive.
Local and act builds use the registered checkout, with act initializing only the
scoped parent and recursively synchronizing each whole selection.

Plan records the scoped identities without opening the sibling. A Bake named
context can name a directory selected explicitly by a scope. The Actions adapter
and planner read the descriptor from the same commit. Builds check raw staged bytes and Git modes against the declared trees before export or reuse.
The receipt records the selected tuples in `scoped_inputs`. Publisher revisions
using the string-only descriptor schema require a qualified pin update before
activating a typed descriptor.

Bake supports literal JSON `target`/`group` objects, inheritance, local primary
and named contexts, Dockerfiles, stages, string arguments, and labels. Include each
Dockerfile, effective ignore file, and consumed source in its target's build
paths. Dockerfile-specific ignore files take precedence over `.dockerignore`.
Recipe configuration and the `deploy/` tree cannot be selected as raw build inputs.

Dynamic HCL, interpolation, remote or target-dependent contexts, secrets, SSH,
entitlements, consumer tags, exporters, attestations, and cache settings are
unsupported and rejected before a builder starts. Paths must remain inside the
repository.

A target may declare `"platforms": ["linux/amd64", "linux/arm64"]` in its image descriptor.
The declaration requires the remote OCI exporter, which normalizes the order of the two platforms.
An omitted declaration uses the existing single Linux amd64 build. Docker and nerdctl remain
single-image loaders.
Bake receives the effective selection from the CLI.

## Provisioning and CLI

Use Bash 5 and tools that support the documented GNU options. Synchronize the
immutable Infra gitlink before invoking its tools; see
[provisioning](provisioning.md).

The images action provisions its capability list under act alone, and provisions nothing on
the estate's runners; the list works on its supported platforms, locally and in containers:

```bash
bash third_party/keroack/infra/provision/packages.sh install --capability bash --capability docker \
  --capability git --capability jq
```

The image list's `docker` includes Docker readiness/provisioning. For an existing
nerdctl environment, provision the shared non-runtime tools explicitly instead:

```bash
bash third_party/keroack/infra/provision/packages.sh install \
  --capability bash --capability git --capability jq
```

Select `--container-client docker` (the default), `--container-client nerdctl` or
`--container-client remote`; there is no automatic fallback. The build script requires the exact Buildx
version in `tools/internal/images/toolchain.json`. Docker uses its Buildx plugin, installed
by the Actions adapter. Nerdctl and the remote client use the caller-provided standalone Buildx binary
selected by `--buildx-binary` (default `buildx`), not `nerdctl buildx`.
Nerdctl and containerd remain separately provisioned runtime prerequisites.
The same toolchain file pins BuildKit by immutable image digest. It also pins two images the
estate's publisher runs: the copy tool, `skopeo`, by its upstream `-immutable` tag and digest,
and `jq`'s upstream image at the catalog's `jq` version and by digest, since the copy tool's
image carries no `jq` (Delivery, below).

Freshness is checked natively, and the pinned files keep the facts. Compare the
toolchain file's `buildx` and `nerdctl` values (they omit the leading `v` the
release tags carry) and its `buildkit` tag against each upstream's latest
release:

```bash
gh api repos/docker/buildx/releases/latest --jq .tag_name
gh api repos/containerd/nerdctl/releases/latest --jq .tag_name
gh api repos/moby/buildkit/releases/latest --jq .tag_name
gh api repos/containers/skopeo/releases/latest --jq .tag_name
```

Upstream builds an image of a skopeo release only once Fedora ships it, so the newest release
may have no `-immutable` tag yet; the pin waits for one.

Digest-pinned references are verified with `docker buildx imagetools inspect`:
the `buildkit` reference, the `skopeo` and `jq` references, the images stub's job container and
the service Dockerfile's `PYTHON_IMAGE` and `UV_IMAGE` base defaults each strip their `@sha256:`
suffix for the lookup only; the top-level `Digest:` the command returns is what the tag currently
resolves to, and it is compared with the stored digest, never with the
per-platform manifests listed below it. Inspection reads registry manifests
alone: it builds, pulls and pushes nothing. The Python, uv and jq release versions that the base
tags and the `jq` reference carry are catalog pins; their reporting belongs to
`catalog outdated`, not to this lookup. A toolchain field held back on purpose
is recorded in this discussion, named by field with its reason and the event it
waits for, never with the version value, which only the toolchain file carries.
A Dockerfile base held back records its reason in an adjacent comment beside
the argument.

Policy uses the descriptor’s effective platform selection and sets
`SOURCE_DATE_EPOCH` to `0` (matching the normalized context mtimes so commit
timestamps do not invalidate BuildKit heredoc caches), or to the explicit
owning-source time below. It rewrites layer timestamps and disables
attestations. Dockerfiles
must also avoid mutable downloads and nondeterministic commands so builds remain reproducible;
each missing target runs one Bake solve and must report a valid `containerimage.digest`.

Scripts require an explicit repository root. An optional full commit OID must
equal its checked-out HEAD; builds also require a full branch or tag ref. JSON
goes to stdout, diagnostics to stderr. `--output` atomically publishes a receipt
file. Its existing parent is resolved from the invocation directory, and the final component
is retained literally. The same-directory rename commits the receipt and its verified archives.
Core scripts never write ambient `GITHUB_OUTPUT`. The Action checks the receipt and verifies
the named archive before handing paths to the runner. A failed handoff restores the command
file's prior bytes and preserves any prior act receipt copy.

```bash
infra=/absolute/consumer/third_party/keroack/infra
project=/absolute/consumer
bash "$infra/tools/cmd/images/build.sh" plan \
  --repository-root "$project" --git-ref refs/heads/main
bash "$infra/tools/cmd/images/build.sh" build \
  --repository-root "$project" --git-ref refs/heads/main \
  --output /absolute/receipts/local.json
```

Local policy is the default: no image pull or push, and no registry cache unless
`--layer-cache` is explicit. Loaded images use a
repository-scoped `keroack.invalid` namespace. Each local repository component
encodes the exact target name as `target-SHA256(NAME)`, preserving distinct Bake
names such as `api`, `API`, and `_api`. Repeat `--target NAME` for a
subset. In Docker mode, an explicit `--builder` must have one docker-container node configured
with the pinned BuildKit image. Otherwise the script creates or reuses its marked
builder without switching the active builder or modifying a foreign one.

### Nerdctl backend

The initial nerdctl backend targets Linux amd64 with the exact nerdctl and Buildx
versions recorded in `tools/internal/images/toolchain.json`. It requires an existing,
running BuildKit container; it does not install a runtime, start a daemon,
change socket permissions, or adopt an arbitrary remote builder.

```bash
bash "$infra/tools/cmd/images/build.sh" build \
  --repository-root "$project" --git-ref refs/heads/main \
  --container-client nerdctl \
  --containerd-address /run/containerd/containerd.sock \
  --containerd-namespace image-builds --nerdctl-snapshotter overlayfs \
  --builder-state-root /absolute/data-drive/image-builders \
  --builder service-buildkit --buildx-binary /absolute/tools/buildx \
  --output /absolute/data-drive/receipts/local.json
```

Every nerdctl image/container operation uses the explicit daemon socket,
namespace and snapshotter. The state root must already exist, be owned by the
caller, deny group/other access, and contain no symlink traversal. Nerdctl's
own metadata uses `STATE/nerdctl` through explicit `--data-root`; runner
preparation must use the same directory. This is separate from containerd's
daemon store and does not relocate it. For builder
`NAME`, the preprovisioned container named `NAME` must use the immutable pinned
BuildKit image and writable bind mounts:

| Host path below the state root | Container path      |
| ------------------------------ | ------------------- |
| `NAME/socket`                  | `/run/buildkit`     |
| `NAME/cache`                   | `/var/lib/buildkit` |

The caller must be able to connect to `NAME/socket/buildkitd.sock`. The container
label `xyz.keroack.image-builder.owner` is the SHA-256 of these NUL-terminated
values, in order: physical repository root, builder name, physical state root,
containerd socket path, namespace, snapshotter, and pinned BuildKit image.
Preparation belongs to the runner/platform owner; a matching label alone does
not bypass the image, running-state, mount or socket checks. Existing resources
are never automatically removed, repaired or relabeled.

Use the nerdctl-only `build-images.sh preflight` with the same repository, client and builder
options to validate these existing resources without building, bootstrapping
or publishing. It is a builder preflight, not source or runtime qualification.

Buildx uses fresh invocation-private metadata and an explicit remote Unix-socket
builder, then exports a Docker-format archive for `nerdctl load`. Nerdctl handles
local inspection, pull, tag and push. Standalone Buildx handles registry manifest
inspection; no Docker executable or daemon is selected by the nerdctl adapter.
Archive output paths and temporary builder metadata do not enter recipe hashes.

For authenticated publication, callers own login and select registry policy:

```bash
bash "$infra/tools/cmd/images/build.sh" build \
  --repository-root "$project" --git-ref refs/heads/main \
  --policy registry --publish true --output /absolute/receipts/published.json
```

Registry policy probes the recipe-derived tag, pulls an available image, or builds
a missing one. Authentication and network errors stop the run. Registries that
report an absent repository as unauthorized need an authenticated first push.
Publication writes version, ref-scoped version, full-commit, and build-input tags.
Cache references are never image destinations: import the current-ref and literal
main fallback, export only when publication is enabled.

### Remote backend

The remote client is standalone Buildx with its remote driver, building on the BuildKit daemon
`--buildkit-host` names (`tcp://HOST:PORT` or `unix:///PATH`). The daemon is its runner owner's:
Infra neither starts nor prepares it, and the CLI never reads `BUILDKIT_HOST`. Each target stages its OCI archive, `TARGET.oci.tar`, privately until every target passes, then
moves verified archives into `--export-directory`, an existing empty directory the caller owns,
named by its canonical path. Private staging uses that filesystem so exposure uses atomic renames.
Choose an `--output` path distinct from every selected archive.
On refusal or interruption, uncompleted staged or exposed archives
and temporary receipts are removed. Alternatively, `--stage-prefix REPOSITORY_PREFIX` (mutually
exclusive with `--export-directory`, requiring `--git-ref refs/heads/main` and disjoint from
declared image repositories and `--layer-cache`) stages OCI manifests directly to Harbor at
`<prefix>/<target>:build-v2-<recipe_sha256>`, probing for content-addressed reuse before solving
and recording `.export.staged[TARGET]` (`{ref, digest[, children]}`) in the receipt. The backend
takes local image policy alone and loads, pulls, and publishes no release images; explicit
`--layer-cache` and `--stage-prefix` registry traffic remains independent of local image policy.

`--verify-reproducibility` repeats each remote `build` solve over the same exported context and
build arguments, including `SOURCE_DATE_EPOCH`, with Bake's `--no-cache` and no layer-cache import
or export. Archive mode verifies both archives; staged mode skips reuse and compares the pushed
digest against a `type=image,push=false,oci-mediatypes=true,rewrite-timestamp=true` rebuild.

```bash
bash "$infra/tools/cmd/images/build.sh" build \
  --repository-root "$project" --git-ref refs/heads/main \
  --container-client remote --buildkit-host tcp://127.0.0.1:1234 \
  --export-directory /absolute/exports --buildx-binary /absolute/tools/buildx \
  --output /absolute/receipts/remote.json
```

## Identity and receipts

Each target receives its own fresh export of committed Git blobs and modes.
Initialized gitlink-pinned submodules are verified and exported recursively with
recorded selected patches for non-Infra submodules. Infra must be unpatched. Ambient files, Git metadata, and unselected tracked
files never enter the context. Missing or dirty selected inputs and escaping
source symlinks fail.

Recipe SHA-256 covers selected source records, effective target settings, pipeline
implementation, platform, and toolchain. It excludes temporary paths, unrelated
documentation, other targets' settings, and publication-only metadata. An explicitly selected `version.txt` still affects source identity.
The selected image backend is part of the build identity; shared Bake inputs do
not by themselves establish identical imported or published manifests across
Docker and nerdctl.

A receipt identifies the transport commit/ref and each target's repository, recipe hash,
source tree, platform, selected container client, toolchain, build-input reference, built/reused result,
publication flag, digest, and immutable reference. Unpublished entries have null
digest/reference. A partial failure emits no complete receipt; already published
images may remain and the next run reuses them.
Receipt readers retain the existing schema-1 contract: older receipts may omit
`container_client`; when present, it must name a supported backend. This field is
descriptive and never selects the caller's executable or daemon. A remote build adds the optional
member `export: {"buildkit": VERSION, "archives": {TARGET: {"digest": MANIFEST, "sha256": ARCHIVE}}}`:
an image's `toolchain` names Infra's pins, while `export.buildkit` names the daemon that built it.
A dual build uses the exact `platforms` array in place of the single `platform`
field. Its archive's `digest` seals the OCI index bytes, with `children` mapping
each platform to its distinct image manifest digest. The same verifier checks the
index, both platform configurations and complete blob closure for the CLI and receiver.
When `--layer-cache` is passed, `layer_cache` records `{import_ref, import_digest, export_ref, import_completed}`,
capturing requested cache work and observed import completion rather than hit rates.
Plans record requested tags with null observations. A completed import records its digest and
`true`; an authenticated cold build records null and `false`; native image reuse records null
and null because it performs no cache operation. `published:false` still describes the image.

### Exported owning source

For a verified export committed into a fresh transport repository, `plan` and
`build` accept the pair `--source-commit FULL_OID --source-date-epoch SECONDS`.
The pair applies to every selected target. Use separate invocations for targets
with different owners or source times. The commit must be a nonzero lowercase
40- or 64-digit hex OID; seconds must be canonical unsigned decimal Unix seconds,
with at most 10 digits. Both operands must appear exactly once. Empty, partial,
malformed or repeated operands fail before frontend use. They are not accepted
by builder `preflight`.

```bash
bash "$infra/tools/cmd/images/build.sh" plan \
  --repository-root "$transport" --commit-oid "$transport_commit" \
  --git-ref refs/heads/image-inputs \
  --source-commit "$owning_commit" --source-date-epoch "$owning_commit_time"
```

The caller must first verify that the complete selected transport inputs have
the owning source's exact admitted paths, modes and bytes, and that the supplied
OID and timestamp identify that source. Retain that source-map association and
verify it before and after building. Infra validates operand syntax and its
existing committed-input/cleanliness rules; it does not authenticate the claim,
inspect an absent owning repository, prove byte equality to it, or confer
release or runtime authority. This is a Source/Mock interface; fake-builder
regressions supply no real image or runtime qualification.

The plan and retained receipt add the optional schema-1 member
`owning_source: {"commit": "FULL_OID", "source_date_epoch": "SECONDS"}`.
Existing `source_commit` and `git_ref` continue to identify transport HEAD/ref;
each image's `source_tree` continues to identify its selected transport inputs.
The owning pair supplies the recipe's exact `PROJECT_GIT_OID` and
`SOURCE_DATE_EPOCH` arguments, so either operand or a selected input change
changes reproducibility identity. Effective Bake arguments for either field
must be absent or equal to the supplied pair; conflicting values fail before
any image probe or build. The pair survives receipt retention.

Without the pair, the plan/receipt shape and selected-path-history behavior
remain unchanged: the recipe uses the abbreviated OID of the last commit
touching each target's build paths and `SOURCE_DATE_EPOCH` `0`, preserving
unrelated-commit recipe stability and deterministic BuildKit heredoc caching. Ambient `PROJECT_GIT_OID`/`SOURCE_DATE_EPOCH` and Bake arguments never
select owning authority. Image tags and registry cache refs remain transport
scoped. The GitHub Action keeps its ordinary checked-out-source interface;
exported-source callers use the portable CLI explicitly.

## Shared workflows and Actions

Every consumer that declares images carries the images stub, `.github/workflows/build-image.yaml`,
rendered from Infra's template with its Infra gitlink pin, any pinned sibling-source preparation
steps for scoped sibling build paths, and a default-off `workflow_dispatch` `verify_reproducibility`
input. When `.keroack/images.json` declares more than one image, it adds a `targets` input and one
raw archive upload step per declared target.
The gitlink is the only Infra pin. The action refuses
to run at any other: called remotely, it compares its own ref with the checkout's gitlink before
synchronizing any whole submodules selected by `build_paths` (leaving unselected submodules such as
`third_party/keroack/infra` and scoped siblings untouched), and called as a local action, the form act
runs, it synchronizes the submodule to the gitlink under act and refuses one that differs from it.
On the estate's runners it exports every selected image declared in `.keroack/images.json` (all
declared images by default, or the optional space-separated `targets` input) through the
[remote backend](#remote-backend), from the BuildKit daemon the runner provides; under act it builds
local images with Docker, in the checkout's own namespace. It receives no image-publisher credential
and publishes nothing: admitted remote `main` `push`, `workflow_dispatch`, or `workflow_run` jobs
may receive a cache-only credential (`KEROACK_LAYER_CACHE_PROJECT`, `KEROACK_LAYER_CACHE_AUTHFILE`,
`KEROACK_LAYER_CACHE_CA`, and optionally `KEROACK_IMAGE_STAGE_PROJECT` for Harbor LAN staging),
which the Action stages into an attempt-private `0700`/`0600`
`DOCKER_CONFIG` directory removed on every exit; the estate's publisher delivers the images, and the
service's product platform deploys them ([service promotion](service-promotion.md)). Access to a
private shared repository must be enabled for the caller repositories in GitHub. No workflow can
grant itself that access.

The `images` Action accepts an optional space-separated `targets` input (empty builds every declared
image) and an optional `verify-reproducibility` input for remote builds. It exposes the complete
JSON receipt's path as `receipt`, a JSON object mapping each exported
target name to its OCI archive path as `archives`, and—when a single target is exported on the
estate's runners—that archive's path as `archive` (empty under act or when multiple targets are
exported). Scripts resolve from `GITHUB_ACTION_PATH`. The build engine's
compose, probe, and publish helpers live under `tools/internal/images/`; they are not
consumer APIs. The batch protocol owns `build-v2-RECIPE_SHA256` and
`cache-v2-SHA256(TARGET:REF)` identities.

The images stub runs after `Quality` completes on `main` (`workflow_run`, guarding conclusion,
branch, repository, and `head_sha == github.sha`) and on `workflow_dispatch` when repository
variable `KEROACK_ARC_ENABLED` is `'true'`, on the literal hardware-labeled ARC runner rendered
from `.keroack/images.json`'s optional `"runner"` field (`^ubuntu-24\.04-[1-9][0-9]*c-[1-9][0-9]*g$`,
default `ubuntu-24.04-2c-3g`), in the runner image pinned by digest, whose Buildx is the action's
pin. The job defaults to 45 minutes. Set the repository variable `KEROACK_IMAGE_TIMEOUT_MINUTES` to
a positive integer when the runner needs a different budget. To isolate one release commit on `main`
in its own concurrency group or give it a separate timeout budget, set `KEROACK_IMAGE_RELEASE_SHA`
to the exact commit that will land on `main` (and optionally `KEROACK_IMAGE_RELEASE_TIMEOUT_MINUTES`)
before publishing that commit; both ordinary and registered release builds run on the same rendered
literal hardware runner label.
The job calls the action at the commit the gitlink records: the template names it
`__INFRA_COMMIT__`, which `project refresh` renders from the gitlink, and its checkout
initializes no submodule (the action initializes only whole submodules selected by `build_paths`).
It uploads each exported image's OCI archive (omitted when Harbor LAN staging is active) and the
run's receipt as raw run artifacts kept for a day, receives no image-publisher credential, and
publishes nothing. Its job tests `vars.ACT`, which
local CI sets, and is skipped there. The nerdctl backend stays a
portable-CLI path for prepared runners: the CLI takes the client, daemon address,
namespace, snapshotter, builder, state root and standalone frontend explicitly, and
it does not install containerd or nerdctl, grant socket access, or prepare a BuildKit
daemon. Runner owners must isolate untrusted jobs from durable builder state and
credentials. Build and registry requests must not use or overwrite the runner's
ambient credentials. A receipt never selects a daemon or executable on the
caller's behalf.

[Local act validation](local-act-validation.md) owns image-mode pin verification,
empty credentials, and cache isolation. An unpublished local Infra commit runs from
its verified gitlink.
The optional `--image-receipt PATH` requests the image receipt at an absent
repository-relative path with a physical existing parent.
That local act lane currently supports Docker and rejects a nerdctl-selected
consumer before allocation; it does not qualify the nerdctl backend.
Neither act nor a cross-build establishes native macOS/Windows or hosted GitHub
permissions enforcement.

Registry image probing uses the pinned Buildx client. Missing manifests permit a build;
authentication and transport errors stop the invocation.

### Explicit layer caching (`--layer-cache`)

Explicit cache traffic is independent of `--policy local|registry` and never publishes images:

An explicit-cache miss stages a verified decoder for the **client** platform. The
private Infra Action carries Linux/amd64 in its immutable Action tree. Matching
direct Linux/amd64 checkouts can use that copy. Other direct clients supply
`--cache-decoder ABSOLUTE_PATH` to the artifact prepared in advance with their
trusted setup. The same size, SHA-256 and producer stamp apply to either path.
Planning, native reuse and ordinary builds work without the decoder executable.

The pinned producer can reproduce the local artifacts from the verified Go and
BuildKit archives:

```bash
bash tools/ci/build-layer-cache-decoder.sh PRODUCER_OID ABSOLUTE_GO_ARCHIVE \
  ABSOLUTE_BUILDKIT_SOURCE_ARCHIVE ABSOLUTE_NEW_OUTPUT_DIR
```

Read the producer OID and archive identities from
`tools/internal/images/toolchain.json`. The producer runs on Linux/amd64 and
builds the five locked client targets. Consumers outside Infra's Action-sharing
organization use their eligible private preparation and direct artifact route.

- `--layer-cache REPOSITORY_PREFIX` requires `--git-ref refs/heads/main` and an explicit registry
  authority with a dot or port, or `localhost`. Docker Hub aliases and repository collisions are
  refused. `preflight` rejects the option. `plan` performs no authenticated probe. Prefixes,
  credentials, and CA paths do not enter `recipe_sha256`.
- For missing targets (`reused` images skip cache probes and exports), `tools/internal/images/layer-cache.sh`
  reads `DOCKER_CONFIG/config.json` without exposing secret values, runs one native HTTPS `curl` manifest
  GET using an optional CA bundle (`--cacert` / `KEROACK_LAYER_CACHE_CA`), pins `cache-from` to the
  returned body digest `@sha256:...` (omitting `cache-from` on structured `404` `MANIFEST_UNKNOWN`,
  `NAME_UNKNOWN`, or `NOT_FOUND` cold misses and failing before solving on any other response), sets `cache-to`
  `mode=max` to `PREFIX/TARGET:cache-v2-SHA256(TARGET:refs/heads/main)`, and accepts the solve only
  after `--progress=plain` (`PROGRESS_NO_TRUNC=1`) shows terminal `DONE` import completion with no vertex
  errors. Explicit cache sharing across `main` jobs relies on the estate's procedural writer trust
  boundaries and confers no release authority.

The estate adapter requires its declared Harbor CA bundle. Relative CA paths are based on
the invocation directory. Curl and Buildx's authentication client use the same file, through
`--cacert` and `SSL_CERT_FILE`. Commissioning checks that the selected builder's endpoint,
mirror routing and TLS trust agree with the probe. A loopback name can reach a different
endpoint from the daemon's namespace. Buildx and the daemon are trusted authentication participants;
no authfile is mounted into the daemon or supplied as a Dockerfile input or `RUN` secret.
For explicit caching with Docker, keep the selected builder and use the authority's exact
`DOCKER_CONFIG/config.json` entry. The build refuses alternate Buildx auth scopes for that
authority so the probe and solve use the same credential source.
A cache robot can overwrite sibling repositories in its project. Digest integrity and import
completion do not establish that a writer's cached layer implements the recipe.
The internal resolver's `--allow-http-loopback` is for disposable rehearsal on localhost or
127.0.0.1 and bypasses ambient HTTP proxies. The production image command leaves it disabled.

With `KEROACK_LAYER_CACHE_MODE=ro` beside `KEROACK_IMAGE_STAGE_PROJECT`, the `images` action passes
`--layers-from <project>/<owner>/<repo>/ci` in place of `--layer-cache`: a staged build then reads
the layers `main`'s checks left at `<prefix>/<check>:cache-v2-SHA256(<check>:refs/heads/main)`, for
every check `.keroack/ci.json` declares, and writes none. A toolchain a builder has dropped comes
from the registry, not from the internet, as long as a check installs it with the same steps. A
missing or unreachable copy only costs the time to build the layer, and neither the recipe's
identity nor `--verify-reproducibility` depends on it.

Build caches and staging stay strictly regional to the executing region's Harbor. A build reads
and writes only its own region's `--layer-cache` (`KEROACK_LAYER_CACHE_PROJECT`, companion
`*-build-cache` projects), `--stage-prefix` (`KEROACK_IMAGE_STAGE_PROJECT`), tool caches, and
pull-through caches, and never copies or mirrors cache projects or whole Harbor storage buckets
across regions. An empty region starts cold on a structured `404` cache miss and warms locally
on subsequent builds. Inter-region registry reads and restores remain limited to approved release
images, their delivery records, and the readiness canary.

When `KEROACK_LAYER_CACHE_PROJECT`, `KEROACK_LAYER_CACHE_AUTHFILE`, and `KEROACK_LAYER_CACHE_CA`
are set for the `bake` action, each selected check target with an OCI-valid target name imports
`cache-from` from its disjoint CI cache reference
`<project>/<owner>/<repo>/ci/<target>:cache-v2-SHA256(<target>:refs/heads/main)` before any
declared `cache_source` release fallback. `KEROACK_LAYER_CACHE_MODE` defaults to read-only (`ro`
or unset), neutralizing all `cache-to` entries with `--set '*.cache-to='` so pull requests and
non-`main` checks never write Harbor cache. Setting `KEROACK_LAYER_CACHE_MODE=rw` requires a
remote non-act `push` or `workflow_dispatch` on `refs/heads/main` (failing closed otherwise) and
exports best-effort (`ignore-error=true`) `mode=max` zstd cache solely to each selected target's
`/ci/<target>` reference. A push exports only when a build definition, lockfile, dependency manifest
or the pinned Infra changed since the last commit of `main` that passed: pull requests read the
toolchain and dependency layers, which any other change leaves as they are, while preparing an
export took 17 to 46 seconds a target for 19 MB of new layers in all (jaaas, 2026-12-24).

## Delivery

The estate's publisher delivers what a product's `main` builds. Cluster runs it on management as a
CronJob per product: a pass of four steps of `tools/cmd/images/deliver.sh`, each a container that
holds one credential alone, `survey` the mirror's, `fetch` the GitHub read token, `import` the
product's Harbor push robot and `mirror` the mirror's again. `survey` and `mirror` are one role, run
before `fetch` and after `import`. Each step writes `<step>.json` in the pass's work directory and
reads the earlier steps' files, and each refuses another command's credential flag. Required
predecessor files must each contain one object, the required mode where applicable, and the arrays
that step traverses; failure leaves no result.

Keep failed or interrupted pass directories and any result files as evidence. Once the previous
pass and its retries are quiescent, start at `survey` in a fresh `--work` directory. The new pass
obtains a current binding through `fetch`. Step files and layouts belong to the pass that made them.

The script starts Bash in privileged mode (`-p`), which withholds inherited functions,
`BASH_ENV`, `ENV` and inherited shell options. Its launcher runs it by its executable path or with
`bash -p`. The clean re-execution retains the launcher's `PATH` and `HOME`, which remain trusted
inputs. It uses `env -i` before reading inputs and receives no inherited token or document
variable, shell startup-control variable or curl configuration-home variable; credentials and
delivery settings come from the command’s flags,
files and table. No trust setting crosses it either: each registry's root reaches the copy tool
through its own directory, `/etc/containers/certs.d/<registry host>/`, which the launcher mounts, and
GitHub's is the image's own store. Each step's image holds `/bin/bash` and `env`.

The copy tool and `jq` run from the images the toolchain file pins. Cluster renders the delivery
table every step reads, one per product; `deliver.sh --help` lists its keys. Each step's `--work` is
one directory, named by its canonical path, that the step's user owns and can write; a volume's root
owned by another user is refused.

`survey` reads both registries and writes to neither. For each of the table's names it lists the
tags Harbor holds, anonymously, and the mirror's at `<mirror>/<project>/<name>` with its credential,
and records the digest each serves, or `null` for a tag Harbor lists and no longer serves. An absent
repository is empty; any other refusal stops the pass. Reconciliation runs one way, from Harbor: a
tag Harbor lists and no longer serves is pulled from the mirror for `import` to restore, and a tag
the mirror holds that Harbor does not list is a hold, never a write. A tag both serve at different
digests is held too. A delivery record Harbor serves and the mirror lacks is pulled for `fetch`.
Each pull bounds the blobs by `max-archive-bytes` and refuses external URLs before copying. A
delivery record must match the record's own shape. A commit image is either a
single `linux/amd64` manifest or an OCI index with one runnable `linux/amd64` and one runnable
`linux/arm64` leaf. The media type selects the root's shape. Manifest and configuration documents
are read as single JSON objects with exact OCI keys and no repeated keys. Dual pulls verify the
immutable child manifests and platform configs before copying, count shared blobs once when their
descriptors agree, and verify the copied layout's full closure. A failed root manifest read stops
the pass. A failed configuration or child read, or a refused copy, leaves the tag refused while
survey reads on. A refused record fences its set for both import and mirror. The `harbor` URL's
scheme sets the copy tool's TLS mode at both registries:
`http`, which only a rehearsal uses, reads and writes without verification.

`fetch` binds runs by GitHub’s listing and writes no registry. It reopens `--github-token-file`
before each GitHub API request so rotation takes effect during a pass. Mount the directory so
replacements are visible. An empty or unavailable token stops the pass before the next request.

A builder row of the table names a builder repository, its build workflow,
its checks workflow or `none`, the events it admits (1 to 3 distinct values from `push`,
`workflow_dispatch`, and `workflow_run`), and the
names it alone may write. An optional `source-registry AUTHORITY` row sets the
registry that the builder's descriptor and producer receipts must name. It
defaults to the Harbor authority in the table. Published images, staging
reads and credentials use the Harbor destination in the table.
An optional `stage PREFIX` row enables Harbor LAN staging under Harbor's
authority (and, when `restore-peer-registry` is also declared, under that peer Harbor's authority
for a single-host receipt): a build run's latest attempt may supply either all unexpired
`<target>.oci.tar` archives or zero `.oci.tar` artifacts with one live sealed `images-receipt.json`
(<= 1 MiB) whose `.export.staged` entries `import` verifies atomically (authenticating with
`--harbor-authfile`) before copying into the local Harbor destination. A run is bound when GitHub lists it on `main` as a success of the row's
workflow, by an admitted event, in the builder's own repository; a successful run that fails one of
these is refused by name. A commit is qualified when every workflow the row names has a bound run
for it, and its build run's latest attempt holds one unexpired `<target>.oci.tar` for every target
`.keroack/images.json` declares at that commit, each naming an allowed image in the table's project at the producer registry. The descriptor is read within 1048576 bytes as one JSON object with no repeated key, and
two targets it sends to one name are refused. A dual declaration and its name’s trusted
`profile NAME dual` row must agree. When any target declares both platforms, the build run must
list a unique live receipt and every archive in the same attempt, with valid digests and sizes
within their limits. The lowest run ID among eligible attempts takes precedence. Walking `main`'s first parents newest first, `fetch`
reads each commit's state by every name the builder writes. The walk ends at the first commit the
mirror lists a record for under any name, including that commit if it is pending under another
name. No pass binds a commit older than one it delivered, whatever Harbor now says of it.
Within the walk, `fetch` binds pending commits oldest first. A pending record under a name the
set does not write holds the set.
The newest-first candidate search stops at the first pending commit that binds without a hold.
It otherwise chooses the newest qualified commit that is neither pending, held, nor holding a
record the survey refused. `fetch.json` lists each builder's pending sets oldest first, with the
candidate last.
Unless a rate limit ends its builder’s pass first, a pending record the walk does not reach is held.
`fetch` downloads each archive within `max-archive-bytes` and refuses one whose
bytes do not hash to the digest GitHub records, one
that GNU tar 1.35 cannot read as a plain tar from standard input or whose listing does not read as
tar’s columns, one whose JSON does not read as one object without repeated keys and with the
checked OCI keys in their exact case or whose entries list more bytes than the archive holds, one
that fails the image profile or whose referenced blobs do not match their sizes and digests, and one
whose source label names a repository of the mirror's organization. A name defaults to a single
`linux/amd64` OCI image. The shared verifier for the producer and receiver rejects repeated
paths and any extraction failure for a dual archive. The dual receipt must match the
commit, target repository, archive checksum, OCI index and both child digests. Dual
intake preserves the root index bytes and descriptor order. Live publication still
requires the authorized producer, receiver and mirror proof.
Both tar listing and extraction read standard input, so tar refuses compressed input before decompression; the
publisher reports `it is not a readable tar`. A Harbor tag that differs from the bound image is held.
A 404 on a download, a 410 on an archive, or a 404 or oversized response for a descriptor refuses
the commit. A receipt answered 410 is omitted for single-platform delivery and
refuses a dual delivery. A receipt with a digest mismatch refuses the commit.
A re-run keeps the build's commit and ref. GitHub allows up to 50 re-runs within 30 days of the
first attempt, with repository write permission and an enabled workflow. When a re-run is no
longer available, a dispatch on `main` can rebuild only its current head.
A rate limit on any request, including a download’s redirect target or a
response whose body exceeds its bound, ends that builder’s pass and keeps its completed sets.
A 429, or a 403 with `x-ratelimit-remaining` equal to `0` or a nonempty
`retry-after`, takes precedence over curl’s exit. Bounded tag-placement reads retain unsuccessful
HTTP statuses even when the body exceeds the bound. In other cases, curl exit 63 reports a body
past its bound. Any other failure of GitHub stops the pass. What stays undelivered is named by the
row's form: under `none`, the candidate once its build run is `stale-after` seconds old, unless a
newer commit was pending, held, refused or left outside the binding range in the walk, or the
candidate itself is held; under a checks workflow, the head of `main` whose first run is that old
and whose build or checks did not succeed. A head an owed commit leaves outside the range is
qualified for that word after the bindings, from its descriptor and artifact listings alone; an
artifact listing GitHub answers 404 for then refuses that head, not the pass.

A tag `refs/tags/deliver/<label>` on a builder declares its commit owed from the moment the ref
change succeeds. Each pass, `fetch` reads a builder's tags once, after `main`'s head, commits and
runs and before binding: one matching-refs answer within 1 MiB and without a next page, or nothing
of that builder binds; an unreadable answer stops the pass.
`fetch` follows annotated delivery tags by immutable object ID. The typed refs, tag replies and
commit history used for placement must agree. Invalid required answers stop `fetch` before it
produces a result. A terminal tree or blob receives an outside notice. A resolved commit is met
for the walk when the current survey observes its exact `.delivery` tag served under any name
assigned to the builder. Pending siblings still require a matching binding in the current pass.
For other commits, the verified first-parent path from the pinned head establishes whether the
target is owed, late, or outside. Only a path proved to root can exclude an unmirrored commit.
Each builder has eight supplementary requests shared by tag objects and history. Admitted evidence
remains usable after the eighth. A placement gap refuses binding for that builder and names the
actual gap, pinned head, and last verified commit row. A recognized rate limit retains its F17 word.
Supplementary reads keep the 1 MiB bound. Tag-object answers must be complete. An anchored history
page contributes its validated rows even when GitHub advertises more pages. Any further history
read starts at the next required first-parent anchor.
The oldest owed commit bounds both binding loops: older pending sets still bind first, then the newest
qualified commit at or before it, and the head left outside gets a notice; its runs are read again
by SHA, whole or the builder is refused. Each pass names the owed set by its labels, bound or not,
and what it lacks, with what can still give it a run; labels show percent-encoded beyond printable
ASCII, cut at 64 characters, five at most. A late tag is refused on every pass that reads it, so the
product's pass exits 1 while it stands, even when newer sets deliver; the coordinator records that
failure, and neither a new commit carrying the change nor withdrawing the tag delivers it.

The candidate's delivery record, `delivery.json`, names the builder and commit, the runs that
qualify it, each image's archive, digest and destinations, the commits it supersedes, the
publisher's cluster commit and images, and the producer's receipt, kept verbatim and never read. It
states qualification as the conclusion of runs whose workflows the builder's authors control. The
record, tagged `<commit>.delivery`, is an OCI 1.1 artifact of type
`application/vnd.keroack.delivery.v1+json` whose config is the empty descriptor and whose layers are
`delivery.json` and the receipt; Harbor lists it as type `UNKNOWN` with that artifact type. A record
Harbor already holds stands when it lies under a name its set writes, everything it states but
`supersedes` and `publisher` equals what this pass binds, its delivery document is in the compact,
key-sorted form `fetch` writes, and its layers are that document and, when it names one, the
receipt; the set then carries the record as `survey` pulled it. `supersedes` and `publisher` are
trusted to whoever holds the product's push robot, so nothing may read them as authority.

`import` holds the product's Harbor robot authfile alone. It checks all fetched bindings as whole
sets before repairs or destination work. An attributable refused binding fences its table-derived
set for the step; no repair or import of that set follows. Destination checks validate each name
against the table and its builder, the full commit, and each layout's single manifest digest
before writing that destination. Harbor is read anonymously before each write and read back afterward; equality
needs no copy. An immutable refusal is complete only when that read-back serves the bound
digest. After writing or finding each member, import checks its complete closure by digest. Only
after all members pass does it write the same record into every member repository. Import checks
each record's attachments before marking the set imported. Pending records
are imported as pulled, including their original outer manifest bytes; an interrupted record
write completes from that layout on the next pass. A differing standing record holds its set.

A listed tag whose manifest Harbor no longer serves is repaired by digest from the layouts survey
pulled from the mirror. Import, mirror and operator restore check for missing blobs beneath a
still-served manifest when they verify a set. An already-delivered set can still serve as the
history cursor even when a pass does not recheck its content.
The shared Harbor and mirror tag readers classify a failed read as absent when skopeo exits 2.
A tag read that fails with another status, and a failed tag list, are judged by their last line,
case-insensitively: `unauthorized`, `denied` or `forbidden` anywhere outside the reference the read
named refuses the read; otherwise a match of
`(^|[^[:alnum:]])name unknown|repository name not known|(repository|artifact) [^ ]+ not found`
reads as absent, and every other failure remains a refusal. The reference is set aside only as the
copy tool and Harbor print it (`docker://<reference>`, `manifest <tag> in <image>:`, and the
repository's path, with or without its tag, as a word between spaces), so a name or a tag may hold
one of the three words; in another spelling the word refuses the read. A failure of another kind
whose last line holds an absence sentence reads as absent; the write then attempted is still
judged by the table, Harbor's immutable tags, the read-back and the members' pulls.
Import rechecks Harbor and checks the tag after the
copy. A restore whose set was held later in survey or fetch is skipped. The separate incomplete-binding
fence also skips pass-mode repairs of an attributable refused set; that refusal is not a hold.
A mirror-only tag needs the operator's explicit two-step restore: `survey --restore`, then
`import --restore`, in a fresh work directory. For a regional seed, add `--restore-commit SHA`
to survey with the full approved build commit. Survey stages only that commit's images and
delivery records and fails if it finds no readable Harbor image or restorable mirror image
for the commit. Add `--restore-digests FILE` to require the complete approved set. The file
contains a nonempty JSON object whose keys are delivery table image names and whose values
are approved `sha256:…` manifest digests. Survey reads only those repositories and requires
each approved manifest to be readable at the commit in Harbor or the mirror before copying.
A conflicting or unreadable Harbor tag, a conflicting mirror tag, or a failed image stage
leaves no survey to import. Import uses the resulting survey in the same work directory and attempts
all surveyed commit tags before any record write. Records follow members whose commit tags serve
the expected digests and which an anonymous Harbor reader can pull whole by digest, after the
manifest checks. Each member must belong to the table owner of the name holding the record,
at the record tag's commit. A required member that
Harbor does not serve at its recorded digest or that an anonymous reader cannot pull prevents
every record of that set from being restored in the run; other sets continue. The same fence
applies when survey could not pull a sibling's record. Import verifies each restored record's
attachments before reporting it restored. A still-correct tag with missing content requires
operator removal before another restore. Existing tags and read-backs are compared, and a
conflicting tag is never moved.

An optional `restore-peer-registry AUTHORITY` row admits records from one peer Harbor
in explicit restore mode and, when paired with `stage`, admits peer-staged promotion on an
authoritative publisher (`PEER_FOLLOWER == false`) from that peer's stage prefix into the local
Harbor destination. Every restored record member must name the same Harbor, use the table's project
and satisfy the same ownership, commit and digest checks. Survey reads from the mirror,
and import checks, writes and reads back the exact record in the destination Harbor.

When `source-registry` names a non-local authority and `restore-peer-registry` matches
`source-registry`, a regular pass follows peer publications from the mirror without contacting the
peer Harbor. `survey` keeps accepted holds unchanged and stages unaccepted mirror-only commit tags
and `<commit>.delivery` records via bounded pulls while still holding non-commit mirror-only tags.
`fetch` verifies every staged peer commit against `main`'s first parents, bound workflow runs,
GitHub's `images-receipt.json` (with `stage` validated against `source-registry` or the local
Harbor authority), pulled image layouts, and peer-authored `.delivery` records, fencing any
mismatch; newer qualified commits staged at either authority and not yet mirrored wait with a
notice. `import` refuses direct build sets on a peer-follower and writes only `fetch`-verified
peer restores to Harbor tags, enforcing peer record eligibility and anonymous reader pulls.

A restore trusts the mirror's writer. It checks that a record and its members agree and lie
inside the table; it does not establish that a pass once accepted them.

`mirror` holds the mirror authfile alone and writes only there. It checks all fetched bindings as
whole sets before copying; attributable refused sets are fenced before bound delivery and
reconciliation. It then resolves imported sets back to the completed fetch bindings and rechecks
table ownership and commits. Each Harbor member must
still serve its bound digest. Copies read Harbor by digest, read the mirror before writing and
check its digest afterward. Every member is then pulled with its blobs at both registries into
temporary verification layouts, which are removed. Harbor's reader is anonymous; a private
product's mirror reader uses the authfile, and a public product's uses the fixed bearer value in
the table, for both manifest inspection and the pull. After verifying every member and Harbor's
own records, mirror copies the records at their original digest. Delivery counts the set once
the exact record and its attachments read back from each member repository. A pending record
retains the bytes survey pulled throughout both steps.

`mirror` follows the order in `fetch.json`. If import or mirror fails a set and no step holds it,
later sets of that builder wait for the next pass. Each deferred set gets a notice naming both
sets. Holds and fenced bindings affect only their own sets. Deferred members stay claimed by
their bindings.

Generic reconciliation copies Harbor tags the mirror lacks in the same direction, by digest.
Survey's inventory alone does not validate those images: mirror checks each producer index,
every forwarded child manifest and every configuration as one object without repeated keys or
case-conflicting OCI fields, without imposing commit-image platform rules on arbitrary tags.
A failed bound-set path cannot fall through to this copying. A fenced set contributes no generic
tag even when its malformed binding supplies no member claims. A `<commit>.delivery` tag never
uses generic reconciliation: only a set bound in this pass can send its record to the mirror,
including when a builder-wide limit left later pending records without an individual hold.

Mirror and operator restore print `delivery of <project>: <d> delivered, <r> refused, <h> held,
<s> stale` last on stdout. Refusals count every word, including builder-wide F17 with a null set;
delivered sets are counted once, and notices do not fail the pass. Earlier words remain in their
own step files. Any refused, held or stale total makes that final step exit 1. Accepted holds, below,
add `delivery of <project>: <a> accepted by the delivery table` just before that line and fail no pass.

Each step reports its words on standard error and in its file. A hold is per set and stops all
writes for that set at both registries in the pass. Sets are `<builder>@<commit>` for commit images
and records and `<name>:<tag>` for other tags. An operator settles a hold by choosing the digest that
stands and deleting the tag at the other registry, restoring the mirror's tag into Harbor, or
deleting the mirror's tag.

The obligation owner may instead accept a hold on known history, which writes and moves nothing. A
table row `accept <name>:<tag> <digest>` accepts survey's hold on a tag the mirror serves at exactly
that digest and Harbor does not list, and `fetch`'s hold on a pending set once every record Harbor lists for
that set under its builder's names and the mirror lacks, pulled or not, has a row at the digest
Harbor serves, and no run of it was refused. A pass treats an accepted set as held from the moment
it is accepted, so nothing of it is pulled, bound or written at either registry, and an operator
restore can still settle it. A set survey accepts still needs a row for each record Harbor serves
for it and the mirror lacks, or that record holds it. Each step names
the acceptance as an `accepted` word on standard error and in its file. Any other digest, tag,
record or conflict holds as before, so the rows cannot cover records added later. A record row pins
the record alone: a Harbor-only member tag of an accepted set is not compared with the record, so a
member tag that Harbor later serves at another digest goes unnoticed while the set stays accepted.

A conflict both registries serve is accepted only in a pass, never in an operator restore, and only
by its own row, `accept-equivalent <name>:<tag> <Harbor digest> <mirror digest>`, while survey,
reading both indexes again by those digests, finds each one JSON object that hashes to its digest
and the two equal once `io.github.containers.compression.zstd` is removed from the annotations of
each `manifests` entry: the same child digests, sizes, media types, platforms and other annotations
in the same order, and the same index annotations. Another digest at either side, a failed read or
any other difference holds. Cluster renders the rows from the owner's reviewed acceptance.

Delivery tags are changes of intent, written on the obligation owner's authority by the writers the
owner selected for that builder, under the enforcement recorded with them. A pass cannot see a tag made after its read, so each creation or
withdrawal happens in a publication window: the product's scheduled and manual passes excluded,
every pass that could act on an earlier survey finished through `mirror`, any uncertain record
write read back; then the ref changed, read back, and seen in the publisher's matching-refs answer
before passes resume and `main` advances. While a declaration stands, `main` advances only by
extending its previous head through first parents: a merge whose first parent is a topic is still a
fast-forward but moves the tagged commit off that path, a publication incident and not a
withdrawal. Where the tag's visibility cannot be relied on, the successor waits for the owed
commit's verified delivery. Declare with a lightweight tag on the commit and move no label in place.
To transfer an obligation, place the replacement on `main`'s first parents ahead of the mirrored
boundary, or see it delivered, declare it, then remove the last old label in the same window,
recording the owner's authority, reason, actor, time and the ref read-back.

A commit is delivered when the mirror lists its record under any name. Never retire any tag of
that commit. A set cut between its record writes, mirrored under one name and pending under
another, has no settlement beyond the refusal or hold that stands: a pass writes the second name
only from a current binding that matches. Keep its maps and records, let a pass rebind it while the
set is still reachable, and keep any successor that needs the whole set gated until it closes or an
owner-approved replacement stands. That is a recorded limit of ordinary publication, whose
disposition the owner gives with the consent that opens publication.
For any other pending commit with expired archives, re-run its build first while no newer commit
of that builder is mirrored. Once the re-run succeeds and supplies fresh archives, retire its
Harbor record. Retire a member tag only where the next pass holds it at a different digest.
Retirement is irreversible. Deleting the only tag for a member the re-run did not rebuild at its
original digest can lose that image.

A held older set stranded behind a newer mirrored commit must be known to be wholly unmirrored to
qualify for the stranded-record exception. Any mirror record alias for that commit protects every
tag of the commit. An eligible set keeps its Harbor record until all three conditions hold.

1. The obligation owner has authorized the exact compatible replacement and the disposition.
2. The coordinator has filed a receipt naming the builder, the old commit, its record digest and
   members, the replacement commit and its accepted record digest, the compatibility evidence,
   the reason, the obligations checked or released, the authorizer, the operator and the time.
3. Cluster has verified an accepted copy it can retrieve independently of the registry and the
   coordinator's working copy.

One retirement of that record may then follow. Every member tag stays, and a late tag authorizes
no deletion.

To retire tags, suspend the product's CronJob, disable Harbor immutability, delete at the mirror
first and then in Harbor by the required administrative procedure, re-enable immutability, then
resume the CronJob. The publisher deletes no tags.

## Native image checks

The service image test uses two empty BuildKit workers and a private
Distribution registry. It checks that the image digest is reproducible and
that the non-root container runs. The layer-cache tests use simulated clients
to check digest-bound imports, misses, progress and failure handling.
The action tests also simulate local execution.

For a native cache check, use disposable builders and a private registry.
Have the first builder export a layer with one deterministic file and one
random file. On an empty second builder, import the manifest by digest.
Require completed import, a cache hit on the producing step and identical
files. Change one input and verify which steps rerun. Check that separate
feature traffic leaves the main cache tag unchanged.

For a delivery rehearsal compare the source, effective recipe and platform
digests across the native CLI, its container and the committed action in act.
Use disposable development targets. Production delivery still requires the
authorized producer and publisher, full receipt and content checks, and an
independent product-reader pull from GHCR during cold recovery. Harbor is the
owned origin and GHCR the recovery mirror.

CLI Git trust applies only to the explicitly supplied physical repository and
selected, verified gitlink paths for the invocation. It permits different
container user identities without changing global Git configuration.

## Resource ownership

Builds never automatically delete images, builders, volumes, or registry caches.
`docker buildx du --builder NAME` reports an existing builder's cache and
`docker buildx prune --builder NAME --filter until=DURATION` prunes it; builder caches
may span repositories. The cache cleanup collects act's filesystem caches.

This is a greenfield consumer contract. Infra pin updates reuse shared policy at
the selected immutable commit; there is no patch overlay or historical workflow
migration pipeline. Consumer configuration remains consumer-owned. Platform
repositories retain cluster installation and credential ownership.

Real build equivalence is evidence of its own. Record exact commits, toolchain
identities, and observed results; a failed or skipped case does not qualify a
candidate.

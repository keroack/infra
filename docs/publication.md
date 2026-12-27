# Publication checklist

Publication, a repository's first push to GitHub, is a deliberate maintainer operation. The
implementation workflow stops with verified local commits: it does not create a remote, push,
or change GitHub organization settings. Release tags follow by themselves (README, Versioning).

## Blockers before publication

- Rotate the previously identified GitHub personal access token and Harbor
  credentials. Revoke and replace them without printing, testing, copying, or
  migrating their old values.
- Scan both the working tree and the complete Git history for secrets. Treat every
  finding as exposed until it is rotated and investigated.
- Run all pre-commit and integration checks on Ubuntu 24.04, Arm64 macOS 15
  with Bash 5+ and GNU tools, and Windows 2025 Git Bash with Python 3.14.
- Validate the generated Dart template with Dart 3.14 on Linux, macOS, and Windows.
  Validate the Flutter template quality and clean builds with Flutter 3.50.
- Validate the library wheel/import, all service Kustomize bundles, and the
  full-object-ID library-consumer example.
- Replace the unpublished repository's initial commit with one polished root commit
  only after all checks pass. Keep `version.txt` at `v0.1.0` and create no tag.
- Confirm every committed repository URL is textually identical to
  `https://github.com/keroack/infra.git`.

Useful local checks include:

```sh
uv sync --locked
uv run --locked pre-commit run --all-files
go test -count=1 -skip '^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)' ./...
uv run --directory tools/pytest --locked pytest
gitleaks dir --redact --no-banner .
gitleaks git --redact --no-banner .
```

Use the organization's approved scanner for both the working tree and every reachable
historical object, always with redaction enabled. Review its results without echoing
secret values into CI logs.

## GitHub repository controls

Before inviting contributors, configure:

1. Apply the exact disabled-first `main` ruleset, hosted-check history gate,
   GitHub Actions ownership check, readback, activation, and rollback procedure
   in [`branch-protection.md`](branch-protection.md). Do not activate protection
   while its capability or any required hosted context is unavailable.
2. A ruleset for `environment/*` that blocks deletion, force pushes, and direct human
   writes. Retain every `*-next` branch. Grant bypass/write only to the specific Argo
   CD or GitOps Promoter identity responsible for that branch pair.
3. Secret scanning and push protection, including organization-level custom patterns
   for internal credentials where applicable.
4. The dependency graph, Dependabot alerts, and Dependabot security updates.
5. Private vulnerability reporting so [`SECURITY.md`](../SECURITY.md) can use the
   repository's private advisory flow.
6. Least-privilege GitHub App credentials. Repository pull/write credentials must be
   scoped to only the repositories and operations each controller needs.

For generated `dart-tui` and `flutter-app` repositories, require the stable
`Project checks` aggregate. It covers successful planning, quality, and every
selected target from `.keroack/project.toml`; unexpected skips and cancellations
fail the aggregate. Per-target `Test (...)` or `Build (...)` checks reflect the
selected platforms and may change when that declaration changes. Making any check
a branch-protection requirement is a separate external repository-settings write.

Keep the repository described as **source-visible and proprietary, not open source**.
Do not select an OSI-approved license or advertise public contribution rights that
conflict with [`LICENSE`](../LICENSE).

## Application evidence boundaries

Validating a generated Dart template resolves the lock, analyzes, tests, compiles
a native executable, and runs `--help` on Linux, macOS, and Windows. Automated
Unix PTY tests cover resize and teardown behavior; Windows uses injected lifecycle
tests. Before publication, manually smoke quit, Ctrl+C, resize, cursor
restoration, and alternate-screen restoration in representative Windows,
macOS, and Linux terminals, plus HUP and TERM teardown on Unix. A native
compile is not terminal-lifecycle evidence. Generated Dart repositories carry
the exact protocol in `docs/terminal-smoke.md`; completing that protocol remains
a human release gate.

Flutter `Quality` generates localization, checks formatting and analysis, and
runs VM widget tests and guarded Chrome tests when Web is selected. The selected
build checks prove clean-checkout
release compilation on their assigned hosts; iOS is unsigned. They do not
prove signing, provisioning, installation, physical-device or real-browser
behavior, screen-reader behavior, notarization, store readiness, or
deployment. Record unavailable host, browser, device, and accessibility
evidence rather than substituting a build from another platform.

Repository-owned local `act` validation supplements these hosted jobs; it never
replaces GitHub-hosted Ubuntu results or any macOS or Windows check context. See
[`local-act-validation.md`](local-act-validation.md) for the pinned local runner,
supported lanes, and its evidence limits.

## Platform prerequisite

The image publisher's standard table accepts single-manifest `linux/amd64` archives.
Fresh dual intake requires a trusted `profile NAME dual` row for the
builder-owned name and an agreeing committed dual declaration. One complete
attempt supplies the archives and the receipt that binds the exact dual archive,
index and both leaves. Commission the row after the
producer, receiver and mirror qualify under the authorized publication path.
The root digest pins the unchanged index bytes and order. Its only runnable
manifests are `linux/amd64` and `linux/arm64`,
with the default arm64 `v8` spelling accepted. The closure check verifies each
manifest, config and layer by digest and size, counting shared blobs once when their
size and media type agree.

Bound copies and verify both registries' complete image content before recording
mirror delivery. A listed `.delivery` tag still advances the publication history
cursor. Recovery can restore a previously recorded dual index under a legacy table.
It reads the exact root and child metadata before the copy and verifies the complete
Harbor image before restoring its delivery record. Qualify real consumer pulls with
the product's own read grant and verify the exact reverse copy before producer adoption.

Promotion runs on `keroack/cluster`'s Argo CD and GitOps Promoter, at the releases its lock
pins, with the ordering gate a strategy names. Enable hydration only against a cluster
configuration qualified at those releases.

Upgrade and validate development, then production before enabling
hydration. The management cluster and changes to `keroack/cluster` remain platform
work; they are not performed from this repository.

- [Argo CD releases](https://github.com/argoproj/argo-cd/releases)
- [Argo CD Source Hydrator](https://argo-cd.readthedocs.io/en/stable/user-guide/source-hydrator/)
- [GitOps Promoter releases](https://github.com/argoproj-labs/gitops-promoter/releases)

## Final review

Review the public commit as an unauthenticated reader. Verify that no personal paths,
machine settings, cluster credentials, kubeconfigs, GitHub App keys, registry
credentials, or internal repository URLs are present. Publish the single root commit
without a tag, then apply the rulesets and security settings before normal work
begins.

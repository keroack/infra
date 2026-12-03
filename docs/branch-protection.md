# Main branch-protection runbook

Branch protection is an external maintainer operation. Local validation may
prepare evidence, but it does not authorize a repository-settings change. Create
the `main` ruleset disabled, verify its complete readback, and activate it only
after the capability and check-history gates below pass.

## Required check contract

The ruleset requires these sixteen contexts exactly:

1. `Changed scopes`
2. `Project checks`
3. `Integration (ubuntu-24.04)`
4. `Integration (macos-15)`
5. `Integration (windows-2025)`
6. `Service pipeline`
7. `Dart template (ubuntu-24.04)`
8. `Dart template (macos-15)`
9. `Dart template (windows-2025)`
10. `Flutter template quality`
11. `Flutter template build (Android)`
12. `Flutter template build (iOS)`
13. `Flutter template build (Linux)`
14. `Flutter template build (macOS)`
15. `Flutter template build (Web)`
16. `Flutter template build (Windows)`

Every context must be bound to the GitHub Actions App, not merely matched by
name. Before activation, all sixteen must have completed successfully in this
repository within the preceding seven days. Use one current full commit SHA for
the review so the set, conclusions, completion times, and owners describe the
same revision. A local `act` result is not remote check history.

The root workflow keeps these names while provisioning from the canonical
catalog: `Project checks` requires Infra's plan and its lanes (`Quality`, `Go (engine)` and
`Audit (repository)`, the secret scan of the working tree and the history, each with the
capabilities its plan lists). Jobs that provision tools name their capability lists. Integration's
includes the real `direnv` binary its cross-platform checks use, Flutter quality's adds
`chrome`, and each Flutter build target's its platform's SDKs. `Service pipeline` uses the
hosted Docker daemon, pinned Buildx and BuildKit, and a disposable loopback registry. It checks
cache import, exact registry and archive digests, and portable CLI and action behavior.
Cache actions may store downloaded state, but they do not own tool versions or artifact identities.

The optional `Catalog Provisioning (ubuntu-24.04)` context installs `all` but the runner's
Docker, hosted or under act. It is not part of the sixteen required names. Full-catalog Desktop
qualification is environment-blocked on the hosted macOS and Windows images:
Docker Desktop needs first launch on macOS and does not support Windows Server 2025. Those environments must be qualified on supported native Desktop hosts;
a smaller tool subset or a cross-build does not substitute for that evidence.
All sixteen required contexts above remain unchanged.

## Scoped runs and skipped contexts

`Changed scopes` runs on every hosted run. Its fail-open detector publishes which
Dart, Flutter, and service-pipeline confidence lanes a change can affect. The job
also builds and verifies the pinned decoder fixtures and uploads the macOS and
Windows outputs in one same-run artifact. All three Integration legs depend on
its success independently of path selection.

The four scoped jobs consume the scope outputs. On a change that cannot affect a
lane, that context completes as `skipped`, which satisfies a required check.
Every context is still requested on every run,
which is why the scope decision is a job-level condition rather than a
workflow-level `paths` filter or a dynamic matrix: either of those would stop
creating the context, and an unreported required context blocks the pull
request permanently.

`Changed scopes` is itself required for the same reason. A failed dependency
skips its dependents, and those skips would satisfy the requirement, so an
unrequired gate would let its own failure waive dependent lanes silently.

Because scope selection reduces what a pull request runs, the seven-day history
evidence comes from `main` pushes, which always run every context. Confirm on a
pull request that each skipped matrix leg still reports as its own context
before activating the ruleset.

## Generated application checks

Application consumers require the stable `Project checks` context, the quality stub's
`quality` job. Planning reads `.keroack/project.toml`; quality always runs, and the
selected desktop test or Flutter build matrix follows that declaration. The aggregate uses `always()` and
fails when planning, quality, or an expected target fails, is cancelled, or is
unexpectedly skipped. A dynamic per-target context can disappear after a deliberate
platform-selection change, so it is not the stable branch-protection requirement.
Configuring consumer branch protection remains a separate maintainer operation.

Infra's own sixteen required contexts above remain fixed and cover every supported
platform. Each target job scaffolds its lowercase singleton selection, while
Flutter quality scaffolds explicit `all` and runs the plan's light `quality` lane and each of
its `test-light-web-shard-<n>` Chrome entries.
Local `act` reports `Project checks` with its run's suffix for its selected Linux subset; this
creates no hosted check history and cannot satisfy the consumer's hosted gate.

## Qualification boundary

Catalog closure, mocked platform tests, and local Linux/amd64 act runs do not
qualify native macOS. Until the exact commit and catalog identities pass on a
native macOS arm64 host or funded runner, report the macOS adapter and its four
hosted contexts—Integration, Dart template, Flutter iOS, and Flutter macOS—as
environment-blocked and unqualified. They must still remain in the sixteen-name
ruleset contract; do not treat absent native evidence as permission to remove,
rename, or mark them green. The same local evidence also does not create GitHub
check history for any context.

## Capability preflight

Use a repository-administrator account and make only read requests first:

```sh
gh api repos/keroack/infra \
  --jq '{visibility: .visibility, default_branch: .default_branch, admin: .permissions.admin}'
gh api repos/keroack/infra/rulesets \
  --jq 'map({id, name, enforcement, target})'
gh api repos/keroack/infra/branches/main/protection \
  --jq '{required_status_checks, enforce_admins}'
```

Stop if either protection endpoint returns `403`, if `admin` is not `true`, if
the default branch is not `main`, or if the account cannot administer rulesets.
On a capable repository, the classic-protection endpoint may instead return
`404` when `main` has no classic protection configured; record that state and
continue only if the administrator and ruleset checks succeeded. Treat other
unexpected responses as failures. Do not work around a plan limitation by
making the repository public; visibility or billing changes are separate
decisions.

Select a full commit SHA from a successful hosted run, then inspect both check
runs and commit statuses:

```sh
gh api "repos/keroack/infra/commits/<full-commit-sha>/check-runs" \
  --jq '.check_runs[] | [.name, .conclusion, .completed_at, .app.slug, .app.id] | @tsv'
gh api "repos/keroack/infra/commits/<full-commit-sha>/status" \
  --jq '.statuses[] | [.context, .state, .updated_at, .creator.login] | @tsv'
```

Compare the output with the exact ordered inventory above. Each check run must
be `success`, recent enough, and owned by `github-actions`; record the App ID
returned by the API and select that same source for every required context.
Investigate duplicate commit-status contexts before proceeding because a check
run and commit status with the same required name are both enforced.

## Disabled-first creation

In **Settings → Rules → Rulesets**, create a branch ruleset with these values:

- Name: `main`.
- Enforcement status: **Disabled**.
- Target: the default branch only, which must resolve to `refs/heads/main`.
- Bypass actors: none unless a separately reviewed governing policy requires
  one.
- Restrict deletions and block non-fast-forward updates.
- Require changes through pull requests, require one approval, dismiss stale
  approvals when new reviewable commits are pushed, and require every review
  thread to be resolved.
- Require the sixteen contexts above, each sourced from the GitHub Actions App
  ID observed during preflight. Do not add a similarly named context from a
  different App or an unowned legacy commit status.
- Preserve the repository's reviewed merge methods and do not enable a merge
  queue as part of this operation.

Do not activate during creation. Record the returned ruleset ID, then read the
complete object back:

```sh
gh api "repos/keroack/infra/rulesets/<ruleset-id>"
```

Verify `enforcement` is `disabled`, the target and ref condition select only
`main`, the deletion, non-fast-forward, pull-request, review, and resolution
rules match the list above, and `required_status_checks` contains exactly
sixteen unique entries with the reviewed GitHub Actions integration ID. Review
any inherited organization rules at the same time; layered rules can make the
effective policy stricter than this repository object.

## Activation and readback

Immediately before activation, repeat the capability and hosted-history
preflights. Stop if a context has aged beyond seven days, failed, disappeared,
changed spelling, or changed owner. Export or otherwise retain the disabled
ruleset readback for comparison.

Change only the ruleset enforcement status from **Disabled** to **Active**.
Read the object back again and verify that the only intended change is
`enforcement: active`. Confirm from an existing pull request that all sixteen
checks are requested and that a direct update, deletion, or force push would be
blocked. Do not perform a destructive push as a test.

## Rollback

If activation selects the wrong branches, requests the wrong contexts, accepts
an unexpected source, or blocks the normal pull-request path, immediately set
the same ruleset to **Disabled**. Read it back and verify
`enforcement: disabled`; do not delete it while diagnosing because its ID,
history, and reviewed configuration are rollback evidence. Restore the last
reviewed disabled configuration before considering another activation.

## Recorded environment state

On 2026-07-31, `keroack/infra` was a private GitHub Free repository. Both the
rulesets and classic branch-protection read preflights returned `403` with an
upgrade-or-public-visibility requirement. The remote `main` history exposed
only the older `Quality` and three `Integration (*-latest)` contexts, not the
sixteen contexts above. Branch protection is therefore environment-blocked
until capability exists and every required hosted check has succeeded within
seven days. Re-run every preflight rather than treating this snapshot as
continuing authority.

GitHub documents the seven-day history rule, same-name check/status behavior,
and App-source enforcement in its
[required-status-check guidance](https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks).

# Main branch-protection runbook

Branch protection is an external maintainer operation. Local validation may
prepare evidence, but it does not authorize a repository-settings change. Create
the `main` ruleset disabled, verify its complete readback, and activate it only
after the capability and check-history gates below pass. Updating the live
GitHub ruleset on `keroack/infra` `main` to match this contract is a manual
owner follow-up.

## Required check contract

The ruleset requires this single context exactly (matching `keroack/cluster` and
`keroack/jaaas`):

1. `Project checks`

The context must be bound to the GitHub Actions App, not merely matched by
name. Before activation, `Project checks` must have completed successfully in
this repository within the preceding seven days. Use one current full commit SHA
for the review so the conclusion, completion time, and owner describe the same
revision. A local `act` or `docker buildx bake` result is not remote check
history.

Infra's `Quality` workflow (`.github/workflows/quality.yaml`) runs path-scoped
BuildKit Bake checks declared in `.keroack/ci.json` through `checks-arc` (on ARC
for private repositories and public `main` enrolled in ARC) or `checks-hosted`
(on `ubuntu-24.04` for public non-`main` refs and opted-in private pushes and
dispatches). The aggregate `quality` job reports `Project checks` using
`always()` and passes only when the selected check job succeeds and the
unselected one skips. A private repository that requires passing pull-request
checks needs ARC under the current [Quality routing rules](consumer-contract.md#lanes).

## Consumer checks

Every consumer renders the same unified BuildKit Bake `quality.yaml` stub and
requires the stable `Project checks` context. Path-scoped selection lives inside
`.github/actions/bake`, so `Project checks` is always requested on every push
and pull request rather than disappearing under workflow-level `paths` filters.
Configuring consumer branch protection remains a separate maintainer operation.

## Qualification boundary

Catalog closure, mocked platform tests, Linux/amd64 Bake checks, and local
Linux/amd64 `act` runs do not qualify native macOS or Windows hosts. Until the
exact commit and catalog identities pass on a native macOS arm64 host or funded
runner, report macOS and Windows native behavior as environment-blocked and
unqualified. Local evidence does not create GitHub check history for any
context.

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

Confirm `Project checks` is `success`, recent enough, and owned by
`github-actions`; record the App ID returned by the API and select that same
source for the required context. Investigate duplicate commit-status contexts
before proceeding because a check run and commit status with the same required
name are both enforced.

## Disabled-first creation

In **Settings → Rules → Rulesets**, create or update the `main` branch ruleset
with these values:

- Name: `main`.
- Enforcement status: **Disabled** (for initial creation).
- Target: the default branch only, which must resolve to `refs/heads/main`.
- Bypass actors: none unless a separately reviewed governing policy requires
  one.
- Restrict deletions and block non-fast-forward updates.
- Require changes through pull requests, require one approval, dismiss stale
  approvals when new reviewable commits are pushed, and require every review
  thread to be resolved.
- Require the single `Project checks` context above, sourced from the GitHub
  Actions App ID observed during preflight. Do not add a similarly named context
  from a different App or an unowned legacy commit status.
- Preserve the repository's reviewed merge methods and do not enable a merge
  queue as part of this operation.

Do not activate during creation. Record the returned ruleset ID, then read the
complete object back:

```sh
gh api "repos/keroack/infra/rulesets/<ruleset-id>"
```

Verify `enforcement` is `disabled`, the target and ref condition select only
`main`, the deletion, non-fast-forward, pull-request, review, and resolution
rules match the list above, and `required_status_checks` contains exactly the
single `Project checks` entry with the reviewed GitHub Actions integration ID.
Review any inherited organization rules at the same time; layered rules can make
the effective policy stricter than this repository object.

## Activation and readback

Immediately before activation, repeat the capability and hosted-history
preflights. Stop if `Project checks` has aged beyond seven days, failed,
disappeared, changed spelling, or changed owner. Export or otherwise retain the
disabled ruleset readback for comparison.

Change only the ruleset enforcement status from **Disabled** to **Active**.
Read the object back again and verify that the only intended change is
`enforcement: active`. Confirm from an existing pull request that
`Project checks` is requested and that a direct update, deletion, or force push
would be blocked. Do not perform a destructive push as a test.

## Rollback

If activation selects the wrong branches, requests the wrong contexts, accepts
an unexpected source, or blocks the normal pull-request path, immediately set
the same ruleset to **Disabled**. Read it back and verify
`enforcement: disabled`; do not delete it while diagnosing because its ID,
history, and reviewed configuration are rollback evidence. Restore the last
reviewed disabled configuration before considering another activation.

GitHub documents the seven-day history rule, same-name check/status behavior,
and App-source enforcement in its
[required-status-check guidance](https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks).

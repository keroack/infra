#!/bin/bash
# Native gap: gh does not create a repository and Infra's disabled main ruleset in one operation.
# Creates a scaffolded project's private GitHub repository and its `main` ruleset, disabled
# until its required checks have hosted history (docs/branch-protection.md). Both are external
# writes: without --apply it shows what it would send and writes nothing.

set -euo pipefail

function die() {
  echo "create-github-repository: $*" >&2
  exit 1
}

function usage() {
  printf '%s\n' \
    "Usage: create-github-repository.sh OWNER/NAME [--apply]" \
    "" \
    "Run from the project's root. Without --apply it writes nothing."
}

repository="${1:-}" apply=false
[[ "${2:-}" != --apply ]] || apply=true
if (($# < 1 || $# > 2)) || [[ ! "$repository" =~ ^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$ ]] ||
  [[ $# == 2 && "$apply" == false ]]; then
  usage >&2
  exit 1
fi
[[ -f .keroack/project.toml ]] || die "run it from a scaffolded project's root"

# The required check: the quality stub's aggregate, bound to the GitHub Actions App.
ruleset="$(jq -n --argjson contexts '["Project checks"]' '{
  name: "main", target: "branch", enforcement: "disabled",
  conditions: {ref_name: {include: ["refs/heads/main"], exclude: []}},
  rules: [
    {type: "deletion"}, {type: "non_fast_forward"},
    {type: "pull_request", parameters: {required_approving_review_count: 1,
      dismiss_stale_reviews_on_push: true, require_code_owner_review: false,
      require_last_push_approval: false, required_review_thread_resolution: true}},
    {type: "required_status_checks", parameters: {strict_required_status_checks_policy: false,
      required_status_checks: [$contexts[] | {context: ., integration_id: 15368}]}}
  ]}')"

gh auth status > /dev/null 2>&1 || die "gh is not signed in"
! gh repo view "$repository" > /dev/null 2>&1 || die "$repository already exists"
echo "gh repo create $repository --private --source . --remote origin"
echo "gh api --method POST repos/$repository/rulesets with:"
jq . <<< "$ruleset"
if [[ "$apply" == false ]]; then
  echo "Nothing was written; rerun with --apply on the maintainer's go."
  exit 0
fi

gh repo create "$repository" --private --source . --remote origin
# A private repository on GitHub Free has no rulesets: the API answers 403, and visibility or
# billing is a separate decision.
id="$(gh api --method POST "repos/$repository/rulesets" --input - --jq .id <<< "$ruleset")" ||
  die "$repository was created, but GitHub refused its ruleset (rulesets on a private repository need a paid plan)"
gh api "repos/$repository/rulesets/$id"
echo "Created $repository and its disabled main ruleset $id. Push main; activate the ruleset once"
echo "its checks have hosted history (docs/branch-protection.md)."

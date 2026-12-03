#!/bin/bash
# Native gap: Git hooks do not select each invoking checkout's locked pre-commit environment.
# Git runs this adapter as its pre-commit and commit-msg hooks: pre-commit's hooks of the stage
# the hook's file name names, in the checkout's own locked environment, so linked checkouts
# sharing one hooks directory each run theirs.

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
hook="${0##*/}"
command -v uv > /dev/null || {
  printf 'error: the %s hook needs uv on PATH; add it or run "bash setup.sh development" in %s, then commit again\n' "$hook" "$root" >&2
  exit 1
}

# A preserved user hook runs here rather than inside pre-commit, which cannot
# resolve POSIX shebangs such as #!/bin/bash on native Windows.
legacy="$hook_dir/$hook.legacy"
legacy_status=0
if [[ -f "$legacy" && -x "$legacy" ]]; then
  PRE_COMMIT_RUNNING_LEGACY=1 "$legacy" "$@" || legacy_status=$?
fi

hooks=(uv run --directory "$root" --locked python -m pre_commit hook-impl
  --config=.pre-commit-config.yaml --hook-type="$hook" -- "$@")
status=0
if [[ -t 1 ]]; then
  "${hooks[@]}" || status=$?
else
  # Callers without a terminal, such as agents, get failing hooks in full and a
  # count of the passing and skipped ones in place of a line each.
  "${hooks[@]}" | awk '
    /\.\.\.(\(no files to check\))?(Passed|Skipped)$/ { quiet++; next }
    { print }
    END { if (quiet) printf "pre-commit: %d passed or skipped hook(s) not shown\n", quiet }
  ' || status=$?
fi
exit $((legacy_status | status))

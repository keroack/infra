#!/bin/bash
# Native gap: Bash does not verify the recorded Infra gitlink before dispatching shared project setup.
# Infra owns this stub (its docs/consumer-contract.md): every task runs the pinned Infra's
# tools/cmd/project/setup.sh, which plans the project from its files and .keroack/project.toml.
# `bash setup.sh refresh` rewrites it from the pinned templates.

set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
readonly ROOT INFRA_PATH="third_party/keroack/infra"
readonly PROJECT_SETUP="$INFRA_PATH/tools/cmd/project/setup.sh"

function die() {
  echo "error: $*" >&2
  exit 1
}

function require_real_directory() {
  [[ -d "$ROOT/$1" && ! -L "$ROOT/$1" ]] || die "$1 must be a regular, non-symlinked directory"
}

function require_real_file() {
  [[ -f "$ROOT/$1" && ! -L "$ROOT/$1" ]] || die "$1 must be a regular, non-symlinked file"
}

# The pinned checkout is a repository of its own: a Git hook's context, such as a commit's
# GIT_INDEX_FILE, names the outer one.
function infra_git() {
  # shellcheck disable=SC2046
  (unset $(git rev-parse --local-env-vars) && git --no-replace-objects --no-optional-locks -C "$ROOT/$INFRA_PATH" "$@")
}

case "${1:-help}" in
  -h | --help | help)
    if [[ ! -f "$ROOT/$PROJECT_SETUP" ]]; then
      printf '%s\n' "Project setup tasks" "" \
        "Infra is not initialized: run 'git submodule update --init --recursive', then '$0 help'."
      exit 0
    fi
    ;;
esac
command -v git > /dev/null 2>&1 || die "git is required"
require_real_directory third_party
for relative in third_party/keroack "$INFRA_PATH" "$INFRA_PATH/tools" "$INFRA_PATH/tools/cmd" \
  "$INFRA_PATH/tools/cmd/project"; do
  require_real_directory "$relative"
done
require_real_file "$PROJECT_SETUP"
# No code from the pinned checkout runs unless it is the gitlink the index records (so a pin
# `setup.sh bump` moved counts before it is committed) and unmodified; the shared setup then
# checks each file its task runs.
recorded="$(git -C "$ROOT" rev-parse ":$INFRA_PATH")" ||
  die "unable to read the recorded $INFRA_PATH gitlink"
[[ "$(infra_git rev-parse HEAD)" == "$recorded" ]] ||
  die "$INFRA_PATH is not checked out at its recorded gitlink $recorded; run: git submodule update --init --recursive"
status="$(infra_git status --porcelain=v1 --untracked-files=all --ignore-submodules=none)" ||
  die "unable to inspect $INFRA_PATH"
[[ -z "$status" ]] || die "$INFRA_PATH worktree is not clean"
exec bash -- "$ROOT/$PROJECT_SETUP" "$ROOT" "$@"

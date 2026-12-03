#!/bin/bash
# Native gap: GitHub path filters do not preserve required checks while conservatively selecting confidence lanes.

set -euo pipefail

# shellcheck source=tools/internal/lib/lib.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../internal/lib" && pwd)/lib.sh"

# Scope decisions must fail open: any indeterminate base, diff, or path runs
# every confidence lane. Narrowing a run is never allowed to hide a regression.

BASE=""
HEAD_REVISION="HEAD"
REPOSITORY="."
DIFF_FILE=""
DART=false
FLUTTER=false
SERVICE_PIPELINE=false

readonly BASE_BRANCH_REF="refs/remotes/origin/main"

USAGE_TEXT="Usage: $0 [--base <commit>] [--head <commit>] [--repository <dir>] [detect]"

function cleanup() {
  if [[ -n "$DIFF_FILE" ]]; then
    rm -f -- "$DIFF_FILE"
  fi
}

function publish() {
  emit "dart=$DART" "flutter=$FLUTTER" "service_pipeline=$SERVICE_PIPELINE"
  printf 'dart=%s flutter=%s service_pipeline=%s (%s)\n' \
    "$DART" "$FLUTTER" "$SERVICE_PIPELINE" "$1" >&2
}

function run_everything() {
  DART=true
  FLUTTER=true
  SERVICE_PIPELINE=true
  publish "$1"
}

# Paths that cannot change any scoped confidence lane. The full integration job
# still runs pytest, so documentation and dedicated test edits do not fabricate
# application-SDK dependencies.
function inert_path() {
  case "$1" in
    docs/* | tests/* | .agents/* | .claude/* | .codex/*) return 0 ;;
    .github/actions/*) return 0 ;;
    LICENSE | SECURITY.md) return 0 ;;
    */*) return 1 ;;
    *.md) return 0 ;;
  esac
  return 1
}

function service_pipeline_only_path() {
  case "$1" in
    .github/actions/images/* | scaffold/templates/starter/python-service/* | \
      scaffold/templates/toolchain/python-images/* | scaffold/templates/toolchain/images/*) return 0 ;;
    docs/cluster-architecture.md | docs/container-builds.md | \
      docs/local-act-validation.md | docs/service-promotion.md) return 0 ;;
    tests/fixtures/service-pipeline/* | tests/workflows/test_image_pipeline.py | \
      tests/workflows/test_images.py | tests/workflows/test_image_delivery.py) return 0 ;;
    tools/cmd/images/* | tools/internal/images/* | \
      tools/native/layer-cache-decoder/* | tools/ci/build-layer-cache-decoder.sh) return 0 ;;
  esac
  return 1
}

function dart_only_path() {
  case "$1" in
    scaffold/templates/starter/dart-tui/*) return 0 ;;
    scaffold/templates/toolchain/dart/*) return 0 ;;
  esac
  return 1
}

function flutter_only_path() {
  case "$1" in
    scaffold/templates/starter/flutter-app/*) return 0 ;;
    scaffold/templates/toolchain/flutter/*) return 0 ;;
  esac
  return 1
}

function classify() {
  local path="$1"
  case "$path" in
    tests/scaffold/test_app_test_modes.py | scaffold/templates/toolchain/dart/dart_test.yaml | \
      scaffold/templates/toolchain/dart/.agents/* | \
      scaffold/templates/toolchain/dart/.codex/* | \
      scaffold/templates/toolchain/dart/.grok/* | \
      scaffold/templates/toolchain/dart/.qwen/* | \
      scaffold/templates/toolchain/dart/.mcp.json)
      DART=true
      FLUTTER=true
      return 0
      ;;
    provision/internal/act/* | docs/local-act-validation.md | \
      tests/workflows/test_git_act.py | .github/actions/pin.sh | \
      .github/actions/plan/* | .github/actions/lane/* | \
      scaffold/templates/base/.github/workflows/quality.yaml | \
      provision/internal/project/* | \
      tests/workflows/test_project_checks.py)
      DART=true
      FLUTTER=true
      SERVICE_PIPELINE=true
      return 0
      ;;
    .github/actions/provision-tools/* | \
      .github/actions/cache-project-dependencies/* | tests/workflows/test_shared_automation.py)
      DART=true
      FLUTTER=true
      SERVICE_PIPELINE=true
      return 0
      ;;
  esac
  if service_pipeline_only_path "$path"; then
    SERVICE_PIPELINE=true
    return 0
  fi
  if inert_path "$path"; then
    return 0
  fi
  if ! flutter_only_path "$path"; then
    DART=true
  fi
  if ! dart_only_path "$path"; then
    FLUTTER=true
  fi
  if ! dart_only_path "$path" && ! flutter_only_path "$path"; then
    SERVICE_PIPELINE=true
  fi
}

# Pull requests supply the base explicitly. Branch pushes carry none, so they
# scope against the merge base with the default branch, which covers the whole
# branch rather than only the newest push.
function resolve_base() {
  if [[ -n "$BASE" ]]; then
    printf '%s\n' "$BASE"
    return 0
  fi
  if [[ -n "${GITHUB_EVENT_NAME:-}" && "${GITHUB_EVENT_NAME}" != push ]]; then
    return 1
  fi
  if [[ "${GITHUB_REF:-}" == refs/heads/main ]]; then
    return 1
  fi
  git -C "$REPOSITORY" merge-base "$BASE_BRANCH_REF" "$HEAD_REVISION" 2> /dev/null
}

function detect() {
  require_command git "git is required." || return 2
  if [[ ! -d "$REPOSITORY" ]]; then
    echo "repository directory '$REPOSITORY' does not exist." >&2
    return 2
  fi

  if [[ -n "${ACT:-}" ]]; then
    run_everything "act runner, scope detection disabled"
    return 0
  fi

  local base
  if ! base="$(resolve_base)" || [[ -z "$base" ]]; then
    run_everything "no comparison base for this event"
    return 0
  fi
  if ! git -C "$REPOSITORY" rev-parse --verify --quiet "$base^{commit}" > /dev/null; then
    run_everything "base '$base' does not resolve to a commit"
    return 0
  fi

  DIFF_FILE="$(infra_mktemp changed-scopes)"
  trap cleanup EXIT
  # --no-renames keeps both sides of a cross-lane move visible; -z keeps paths
  # verbatim because Git quote-escapes unusual bytes by default.
  if ! git -C "$REPOSITORY" diff -z --name-only --no-renames \
    "$base" "$HEAD_REVISION" > "$DIFF_FILE"; then
    run_everything "unable to diff '$base' against '$HEAD_REVISION'"
    return 0
  fi

  local path
  local count=0
  while IFS= read -r -d '' path; do
    count=$((count + 1))
    printf 'changed: %s\n' "$path" >&2
    classify "$path"
  done < "$DIFF_FILE"

  publish "$count changed path(s) against $base"
}

function main() {
  while (($# > 0)); do
    case "$1" in
      --base | --head | --repository)
        (($# >= 2)) || {
          usage >&2
          return 1
        }
        case "$1" in
          --base) BASE="$2" ;;
          --head) HEAD_REVISION="$2" ;;
          --repository) REPOSITORY="$2" ;;
        esac
        shift 2
        ;;
      detect) shift ;;
      -h | --help | help)
        usage
        return 0
        ;;
      *)
        usage >&2
        return 1
        ;;
    esac
  done
  detect
}

main "$@"

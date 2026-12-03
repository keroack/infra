#!/bin/bash
# Native gap: Bash has no shared pipeline contract for Git isolation, image-reference validation and diagnostics.

# shellcheck source=tools/internal/lib/temporary.sh
source "$(dirname -- "${BASH_SOURCE[0]}")/temporary.sh"

function fail() {
  printf 'error: %s\n' "$*" >&2
  return 1
}

function usage() {
  printf '%s\n' "${USAGE_TEXT:-Usage: $0}"
}

function emit() {
  printf '%s\n' "$@"
}

function script_dir() {
  local source="${BASH_SOURCE[1]:-${BASH_SOURCE[0]}}"
  cd -- "$(dirname -- "$source")" && pwd -P
}

function repo_root() {
  local dir="${1:-.}"
  git -C "$dir" rev-parse --show-toplevel 2> /dev/null || fail "Not inside a Git worktree."
}

function require_command() {
  local cmd="$1"
  local message="${2:-$cmd is required.}"
  command -v "$cmd" > /dev/null 2>&1 || fail "$message"
}

function trust_git_directory() {
  local directory="$1" index="${GIT_CONFIG_COUNT:-0}"
  [[ "$directory" == /* && "$index" =~ ^[0-9]+$ ]] || return 1
  printf -v "GIT_CONFIG_KEY_$index" '%s' safe.directory
  printf -v "GIT_CONFIG_VALUE_$index" '%s' "$directory"
  export "GIT_CONFIG_KEY_$index" "GIT_CONFIG_VALUE_$index"
  export GIT_CONFIG_COUNT="$((index + 1))"
}

# Drop inherited GIT_* state and pin hardened defaults so pipeline Git
# observations cannot be redirected by ambient caller configuration.
function scrub_ambient_git_environment() {
  unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
  unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE
  unset GIT_CONFIG GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_REPLACE_REF_BASE
  unset GIT_SHALLOW_FILE GIT_CEILING_DIRECTORIES GIT_EXEC_PATH GIT_QUARANTINE_PATH
  unset GIT_LITERAL_PATHSPECS GIT_GLOB_PATHSPECS GIT_NOGLOB_PATHSPECS GIT_ICASE_PATHSPECS
  while IFS= read -r variable; do
    case "$variable" in GIT_CONFIG_KEY_* | GIT_CONFIG_VALUE_*) unset "$variable" ;; esac
  done < <(compgen -v)
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1
  export GIT_NO_REPLACE_OBJECTS=1 GIT_NO_LAZY_FETCH=1 GIT_OPTIONAL_LOCKS=0
  export GIT_LITERAL_PATHSPECS=1 GIT_ATTR_NOSYSTEM=1
}

function sha256_text() {
  local value="${1:-}" output digest
  local LC_ALL=C
  output="$(printf '%s' "$value" | sha256sum)" || return 1
  digest="${output%%[[:space:]]*}"
  [[ "$digest" =~ ^[0-9a-f]{64}$ ]] || return 1
  printf '%s\n' "$digest"
}

function validate_image_reference() {
  local value="${1:-}"
  local image_base image_suffix image_last
  [[ -n "$value" ]] || return 1
  image_base="${value%%@*}"
  [[ "$value" != *[[:space:]]* && "$value" != *://* &&
    "$value" != /* && "$value" != */ && "$value" != *//* ]] || return 1
  if [[ "$value" == *@* ]]; then
    image_suffix="${value#*@}"
    [[ "$value" != *@*@* && "$image_suffix" =~ ^[A-Za-z][A-Za-z0-9+._-]*:[0-9a-fA-F]{32,}$ ]] ||
      return 1
  fi
  image_last="${image_base##*/}"
  if [[ "$image_last" == *:* ]]; then
    image_suffix="${image_last#*:}"
    image_base="${image_base%:*}"
    [[ "$image_suffix" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || return 1
  fi
  [[ "$image_base" =~ ^[A-Za-z0-9][A-Za-z0-9._:/-]*$ && "$image_base" != *..* ]]
}

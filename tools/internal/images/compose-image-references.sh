#!/bin/bash
# Native gap: Container clients do not derive Infra's version, ref, commit and selected-tree image tags.

set -euo pipefail

# shellcheck source=tools/internal/images/context.sh
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/context.sh"
fi

USAGE_TEXT="Usage:
  REPOSITORY=... VERSION=... SUFFIX=... GIT_REF=... COMMIT_OID=... BUILD_PATHS=... $0 compose
  COMMIT_OID=... BUILD_PATHS=... $0 export <destination>"

function validate_compose_inputs() {
  local repository="$1" final="${1##*/}"
  [[ "$repository" =~ ^[A-Za-z0-9][A-Za-z0-9._:/-]*$ && "$repository" != */ &&
    "$repository" != *//* && "$repository" != *..* && "$final" != *:* ]] ||
    fail "Malformed image repository: $repository"
  [[ "$VERSION" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ &&
    "$SUFFIX" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] ||
    fail "VERSION and SUFFIX must be safe image-tag components."
  git check-ref-format "$GIT_REF" > /dev/null 2>&1 || fail "GIT_REF must be one explicit ref."
}

function validate_tag() {
  local tag="$1"
  [[ "$tag" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ && ${#tag} -le 128 ]] ||
    fail "Composed image tag is invalid or exceeds 128 characters: $tag"
}

function compose_image_references() {
  : "${REPOSITORY:?REPOSITORY must be set}" "${VERSION:?VERSION must be set}"
  : "${SUFFIX:?SUFFIX must be set}" "${GIT_REF:?GIT_REF must be set}"
  validate_compose_inputs "$REPOSITORY"
  local ref_hash version_tag branch_tag commit_tag build_tag cache_tag tag
  ref_hash="$(sha256_text "$GIT_REF")"
  version_tag="$VERSION-$SUFFIX"
  branch_tag="$version_tag-branch-$ref_hash"
  commit_tag="$version_tag-commit-$COMMIT_OID"
  build_tag="$SUFFIX-build-$IMAGE_CONTEXT_TREE_OID"
  cache_tag="$SUFFIX-cache-$ref_hash"
  for tag in "$version_tag" "$branch_tag" "$commit_tag" "$build_tag" "$cache_tag"; do
    validate_tag "$tag"
  done
  emit \
    "version=$REPOSITORY:$version_tag" \
    "branch=$REPOSITORY:$branch_tag" \
    "full_commit=$REPOSITORY:$commit_tag" \
    "build_input=$REPOSITORY:$build_tag" \
    "cache=$REPOSITORY:$cache_tag"
}

function main() {
  local action="${1:-compose}"
  (($# == 0)) || shift
  case "$action" in
    compose)
      (($# == 0)) || {
        usage >&2
        return 1
      }
      prepare_image_context
      compose_image_references
      ;;
    export) export_context "$@" ;;
    -h | --help | help) usage ;;
    *)
      usage >&2
      return 1
      ;;
  esac
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then main "$@"; fi

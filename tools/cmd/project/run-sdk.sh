#!/bin/bash
# Native gap: Dart and Flutter launchers inherit Git hook context that belongs to the calling project.

set -euo pipefail

case "${1:-}" in
  dart | flutter) ;;
  *)
    printf 'run-sdk: expected dart or flutter as the SDK command\n' >&2
    exit 2
    ;;
esac

# Hook Git context belongs to the application, not the SDK repository.
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT \
  GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE \
  GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX \
  GIT_INTERNAL_SUPER_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR GIT_QUARANTINE_PATH

exec "$@"

#!/bin/bash
# Native gap: Image inspectors do not expose Infra's common available, missing and error result protocol.

set -euo pipefail

# shellcheck source=tools/internal/lib/lib.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../lib" && pwd)/lib.sh"
# shellcheck source=tools/internal/images/image-backend.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/image-backend.sh"

USAGE_TEXT="Usage: IMAGE=... MODE=local|remote $0 [probe]"
PROBE_TEMP=""

function probe() {
  : "${IMAGE:?IMAGE must be set}" "${MODE:?MODE must be local or remote}"
  local inspector="${REMOTE_INSPECTOR:-manifest}"
  if ! validate_image_reference "$IMAGE" ||
    [[ "$MODE" != local && "$MODE" != remote ]] ||
    [[ "$inspector" != manifest && "$inspector" != buildx ]]; then
    emit "status=error"
    fail "Malformed image reference or probe mode." || return 2
  fi
  local temporary message rc missing_pattern='^time="[0-9tz:+.-]+"$'
  local -a command=(image_client image inspect)
  if [[ "$MODE" == remote ]]; then image_backend_validate frontend; else image_backend_validate client; fi
  if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl && "$MODE" == local ]]; then
    image_backend_client_version "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
  fi
  if [[ "$MODE" == remote ]]; then
    if [[ "$inspector" == buildx ]]; then
      command=(image_buildx imagetools inspect --raw)
    elif [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl ]]; then
      image_backend_die "nerdctl registry probes require the pinned Buildx inspector."
    else command=(docker manifest inspect); fi
  fi
  temporary="$(image_backend_temp)"
  PROBE_TEMP="$temporary"
  trap 'rm -rf -- "$PROBE_TEMP"' EXIT
  if [[ "$MODE" == remote ]]; then
    image_backend_frontend_setup "$temporary"
    if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl ]]; then
      image_backend_version "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
    fi
  fi
  if "${command[@]}" "$IMAGE" > /dev/null 2> "$temporary/error"; then
    emit "status=available"
    return 0
  else
    rc=$?
  fi
  message="$(tr '[:upper:]' '[:lower:]' < "$temporary/error")"
  if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl && "$MODE" == local ]]; then
    if [[ "${message%%' level=fatal msg='*}" =~ $missing_pattern &&
      "${message#*' level=fatal msg='}" == "\"1 errors:\\nno such image: ${IMAGE,,}\"" ]]; then
      emit "status=missing"
      return 0
    fi
    emit "status=error"
    cat -- "$temporary/error" >&2
    return "$rc"
  fi
  if [[ "$MODE" == remote && "$inspector" == buildx && "$message" == "error: ${IMAGE,,}: not found" ]]; then
    emit "status=missing"
    return 0
  fi
  case "$message" in
    *"no such image"* | *"no such object"* | *"manifest unknown"* | \
      *"manifest_unknown"* | *"no such manifest"* | *"manifest does not exist"* | \
      *"name unknown"*)
      emit "status=missing"
      return 0
      ;;
    *)
      emit "status=error"
      cat -- "$temporary/error" >&2
      return "$rc"
      ;;
  esac
}

function main() {
  case "${1:-probe}" in
    probe)
      (($# <= 1)) || {
        usage >&2
        return 1
      }
      probe
      ;;
    -h | --help | help) usage ;;
    *)
      usage >&2
      return 1
      ;;
  esac
}

main "$@"

#!/bin/bash
# Native gap: Container clients do not validate and deduplicate a destination set under an explicit push policy.

set -euo pipefail

# shellcheck source=tools/internal/lib/lib.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../lib" && pwd)/lib.sh"
# shellcheck source=tools/internal/images/image-backend.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/image-backend.sh"

USAGE_TEXT="Usage: SOURCE=... DESTINATIONS=... PUSH=true|false $0 [publish]"

function publish() {
  : "${SOURCE:?SOURCE must be set}" "${DESTINATIONS:?DESTINATIONS must be set}"
  : "${PUSH:?PUSH must be explicitly true or false}"
  validate_image_reference "$SOURCE" || fail "Malformed source image: $SOURCE"
  [[ "$PUSH" == true || "$PUSH" == false ]] || fail "PUSH must be exactly true or false."
  local destination
  local -a unique=()
  local -A seen=()
  while IFS= read -r destination || [[ -n "$destination" ]]; do
    [[ -n "$destination" ]] || fail "DESTINATIONS contains an empty entry."
    validate_image_reference "$destination" ||
      fail "Malformed destination image: $destination"
    if [[ -z "${seen[$destination]+x}" ]]; then
      seen["$destination"]=1
      unique+=("$destination")
    fi
  done < <(printf '%s' "$DESTINATIONS")
  ((${#unique[@]})) || fail "DESTINATIONS must contain an image."
  image_backend_validate client
  if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl ]]; then
    image_backend_client_version "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
  fi
  for destination in "${unique[@]}"; do image_client tag "$SOURCE" "$destination"; done
  if [[ "$PUSH" == true ]]; then
    for destination in "${unique[@]}"; do image_push "$destination"; done
  fi
}

function main() {
  case "${1:-publish}" in
    publish)
      (($# <= 1)) || {
        usage >&2
        return 1
      }
      publish
      ;;
    -h | --help | help) usage ;;
    *)
      usage >&2
      return 1
      ;;
  esac
}

main "$@"

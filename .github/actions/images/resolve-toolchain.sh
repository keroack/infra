#!/bin/bash
# Native gap: Buildx setup does not read and validate Infra's committed toolchain manifest.

set -euo pipefail

toolchain="$GITHUB_ACTION_PATH/../../../tools/internal/images/toolchain.json"
[[ -f "$toolchain" && ! -L "$toolchain" ]] || {
  echo "Pipeline toolchain manifest is unavailable: $toolchain" >&2
  exit 1
}
buildx="$(jq -er '.buildx | strings' "$toolchain")"
[[ "$buildx" =~ ^[0-9]+[.][0-9]+[.][0-9]+$ ]] || {
  echo "Pipeline Buildx pin is malformed: $buildx" >&2
  exit 1
}
echo "buildx=v$buildx" >> "$GITHUB_OUTPUT"

#!/bin/bash
# Native gap: Composite actions do not translate capability inputs into Infra provisioning arguments.

set -euo pipefail

[[ "$ELEVATION" == never || "$ELEVATION" == allow ]] || {
  echo 'Elevation must be never or allow.' >&2
  exit 2
}
capabilities=()
capability_input="${CAPABILITIES:-}"
[[ ! "$capability_input" =~ [^a-z0-9\ -] ]] || {
  echo 'Invalid provision capabilities: expected space-separated capability names.' >&2
  exit 2
}
read -r -a capabilities <<< "$capability_input"
for capability in "${capabilities[@]}"; do
  [[ "$capability" =~ ^[a-z0-9]+(-[a-z0-9]+)*$ ]] || {
    echo "Invalid provision capability: $capability" >&2
    exit 2
  }
done
((${#capabilities[@]} > 0)) || {
  echo 'Provision capabilities are required.' >&2
  exit 2
}
# all, which no capability is named, selects every package the platform has.
selection=(all)
if [[ "${capabilities[*]}" != all ]]; then
  selection=()
  for capability in "${capabilities[@]}"; do
    selection+=(--capability "$capability")
  done
fi
infra="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)"
bash "$infra/provision/packages.sh" install --package-execution ci --runner-command-files "${selection[@]}" --elevation "$ELEVATION"

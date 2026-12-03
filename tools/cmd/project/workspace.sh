#!/bin/bash
# Native gap: No native command scaffolds, validates and registers Infra's multi-repository workspaces.
# Starts a product's workspace: scaffolds each repository beside the others from this Infra
# checkout, sets it up for development, makes its first commit and runs its local CI, then
# registers the repositories as one workspace with its mission through the coordinator's own
# command, or says how to.

set -euo pipefail

function usage() {
  printf '%s\n' \
    "Usage: workspace.sh --parent DIR --name WORKSPACE --mission TEXT [--coordinator COMMAND]" \
    "                    STARTER:REPOSITORY[:PLATFORMS]..." \
    "" \
    "Each repository is scaffolded at DIR/REPOSITORY. COMMAND is the coordinator's CLI with" \
    "its --config; without it, the registration commands are printed."
}

function refuse() {
  usage >&2
  [[ -z "${1:-}" ]] || echo "workspace: $1" >&2
  exit 2
}

INFRA="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)"
readonly INFRA
readonly NAME_PATTERN='^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'
parent="" name="" mission="" coordinator=() repositories=()
while (($#)); do
  case "$1" in
    --parent | --name | --mission | --coordinator)
      (($# >= 2)) || refuse "$1 requires a value"
      case "$1" in
        --parent) parent="$2" ;;
        --name) name="$2" ;;
        --mission) mission="$2" ;;
        *) read -r -a coordinator <<< "$2" ;;
      esac
      shift 2
      ;;
    -*) refuse "unknown option $1" ;;
    *)
      [[ "$1" =~ ^[a-z0-9-]+:[A-Za-z0-9._-]+(:[a-z0-9,]+)?$ ]] || refuse "not STARTER:REPOSITORY[:PLATFORMS]: $1"
      repositories+=("$1")
      shift
      ;;
  esac
done
[[ -d "$parent" && "$name" =~ $NAME_PATTERN && -n "$mission" && ${#repositories[@]} -gt 0 ]] || refuse
parent="$(cd -- "$parent" && pwd -P)"
engine="$(sh "$INFRA/install.sh" --checkout "$INFRA" engine-path)"

for repository in "${repositories[@]}"; do
  IFS=: read -r starter repo platforms <<< "$repository"
  destination="$parent/$repo"
  create=("$engine" --infra "$INFRA" project create --root "$destination" --starter "$starter")
  [[ -z "$platforms" ]] || create+=(--platforms "$platforms")
  "${create[@]}"
  (cd -- "$destination" && bash setup.sh development)
  git -C "$destination" add -A
  git -C "$destination" commit -q -m "feat: scaffold $repo"
  (cd -- "$destination" && git act workflow_dispatch -W .github/workflows/quality.yaml)
done

register=(workspace add "$name" --mission "$mission")
if ((${#coordinator[@]})); then
  "${coordinator[@]}" "${register[@]}"
else
  echo "Register the workspace with its coordinator:"
  printf '  COORDINATOR %s\n' "${register[*]}"
fi
for repository in "${repositories[@]}"; do
  IFS=: read -r _ repo _ <<< "$repository"
  register=(repo add "$parent/$repo" --workspace "$name" --name "$repo")
  if ((${#coordinator[@]})); then
    "${coordinator[@]}" "${register[@]}"
  else
    printf '  COORDINATOR %s\n' "${register[*]}"
  fi
done

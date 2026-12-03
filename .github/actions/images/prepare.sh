#!/bin/bash
# Native gap: Actions expressions do not compare an action's pin with the checkout's gitlink, validate tracked image descriptors or derive local image namespaces.
# The pin, the backend, then the descriptor: under act, local images with Docker in the checkout's
# own namespace; on the estate's runners, OCI archives from the runner's BuildKit daemon.

set -euo pipefail

# shellcheck source=tools/internal/lib/lib.sh
source "$GITHUB_ACTION_PATH/../../../tools/internal/lib/lib.sh"
# shellcheck source=tools/internal/images/scoped.sh
source "$GITHUB_ACTION_PATH/../../../tools/internal/images/scoped.sh"
if [[ "${ACT:-}" != true ]]; then
  scrub_ambient_git_environment
fi
checkout_root="$(pwd -P)"
trust_git_directory "$checkout_root"
if [[ "$PWD" == /* && "$PWD" != "$checkout_root" ]]; then
  trust_git_directory "$PWD"
fi
declare descriptor=.keroack/images.json client record common targets_json
declare -a selected_targets=()
commit="$(scoped_git rev-parse --verify 'HEAD^{commit}')"

function check_action_pin() {
  local gitlink
  # A remote action runs at its pin; a local one, empty here, is the gitlink's own checkout.
  if [[ -n "${ACTION_REF:-}" ]]; then
    gitlink="$(scoped_git ls-tree "$commit" -- third_party/keroack/infra | awk '$1 == "160000" {print $3}')"
    [[ "${gitlink:=none}" == "$ACTION_REF" ]] || {
      printf "error: the workflow pins Infra at %s, and this checkout's gitlink is %s: pin the action to the gitlink\n" \
        "$ACTION_REF" "$gitlink" >&2
      exit 1
    }
  fi
}

check_action_pin

# On push to main with empty explicit targets and a valid before commit, detect whether any
# declared image's build_paths (or image control files) changed. Returns 0 when at least one
# declared input changed (or when the diff cannot be proven), 1 when zero targets changed.
function image_push_has_changes() {
  local committed="$1" head_commit="$2"
  local before="${GITHUB_BEFORE_SHA:-}" bake_file changed_files
  local zero_sha="0000000000000000000000000000000000000000"
  local raw_targets="${TARGETS:-}"
  [[ "${ACT:-}" != true && "${GITHUB_EVENT_NAME:-}" == push && "${GITHUB_REF:-}" == refs/heads/main &&
    -z "${raw_targets//[[:space:]]/}" ]] || return 0
  [[ "$before" =~ ^[0-9a-f]{40}$ && "$before" != "$zero_sha" ]] || return 0
  scoped_git cat-file -e "${before}^{commit}" 2> /dev/null || return 0
  changed_files="$(scoped_git -c core.quotePath=false diff --no-renames --name-only "$before..$head_commit")" || return 0
  bake_file="$(scoped_jq -r '.bake_file' <<< "$committed")"
  # shellcheck disable=SC2016 # jq expressions use their own variables.
  if scoped_jq -e --argjson desc "$committed" --arg bake_file "$bake_file" -Rn '
    [inputs | select(length > 0)] as $files
    | [".keroack/images.json", $bake_file, ".github/workflows/build-image.yaml", "third_party/keroack/infra"] as $controls
    | ([$desc.images[] | ((.version // "version.txt"), (.build_paths[] | if type == "string" then . else .gitlink end))] | unique) as $paths
    | any($files[]; . as $f | any($controls[]; $f == .) or any($paths[]; . as $p | $f == $p or ($f | startswith($p + "/"))))
  ' <<< "$changed_files" > /dev/null; then
    return 0
  fi
  return 1
}

if [[ "${1:-}" == --sync && $# == 1 ]]; then
  if [[ "${ACT:-}" == true ]]; then
    scoped=false
    if committed="$(git show "$commit:$descriptor" 2> /dev/null)"; then
      rc=0
      jq -e 'any(.images[]?.build_paths[]?; type == "object")' <<< "$committed" > /dev/null || rc=$?
      case "$rc" in
        0) scoped=true ;;
        1) ;;
        *) exit "$rc" ;;
      esac
    fi
    if [[ "$scoped" == true ]]; then
      committed="$(jq -ce -f "$GITHUB_ACTION_PATH/../../../tools/cmd/images/descriptor.jq" <<< "$committed")"
      scoped_act_sync "$committed" "$commit"
    else
      git submodule update --init --recursive
    fi
    exit
  fi
  record="$(scoped_git ls-tree "$commit" -- "$descriptor")"
  if [[ -z "$record" && ! -e "$descriptor" && ! -L "$descriptor" ]]; then
    exit 0
  fi
  if [[ "$record" != 100644\ * && "$record" != 100755\ * ]] || [[ ! -f "$descriptor" || -L "$descriptor" ]]; then
    echo 'Image descriptor must be a regular file tracked by HEAD.' >&2
    exit 1
  fi
  committed="$(image_commit_blob . "$commit" "$descriptor")"
  committed="$(scoped_jq -ce -f "$GITHUB_ACTION_PATH/../../../tools/cmd/images/descriptor.jq" <<< "$committed")"
  if ! image_push_has_changes "$committed" "$commit"; then
    exit 0
  fi
  resolved_targets="$(image_resolve_targets "$committed" "${TARGETS:-}")"
  mapfile -t selected_targets <<< "$resolved_targets"
  scoped_sync_whole "$committed" "$commit" "${selected_targets[@]}"
  exit
fi
if [[ "${ACT:-}" == true ]]; then
  # Under local CI, images go to a namespace of the checkout's own, named by its Git directory.
  if [[ -z "${KEROACK_LOCAL_IMAGE_REPOSITORY:-}" ]]; then
    common="$(cd -- "$(git rev-parse --path-format=absolute --git-common-dir)" && pwd -P)"
    KEROACK_LOCAL_IMAGE_REPOSITORY="keroack.invalid/act/$(printf 'keroack-act-repository:%s' "$common" |
      sha256sum | cut -c1-32)"
  fi
  [[ "$KEROACK_LOCAL_IMAGE_REPOSITORY" =~ ^keroack[.]invalid/act/[0-9a-f]{32}$ ]] || {
    echo 'A local image run needs the repository namespace local CI names.' >&2
    exit 1
  }
  client=docker
  printf 'client=docker\nrepository=%s\n' "$KEROACK_LOCAL_IMAGE_REPOSITORY" >> "${GITHUB_OUTPUT:?}"
elif [[ -n "${KEROACK_LOCAL_IMAGE_REPOSITORY:-}" ]]; then
  echo 'A local image repository is for local CI alone.' >&2
  exit 1
else
  client=remote
  printf 'client=remote\nrepository=\n' >> "${GITHUB_OUTPUT:?}"
fi
record="$(scoped_git ls-tree "$commit" -- "$descriptor")"
if [[ -z "$record" && ! -e "$descriptor" && ! -L "$descriptor" ]]; then
  echo 'present=false' >> "$GITHUB_OUTPUT"
  echo 'No image descriptor yet; skipping the image pipeline.' >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
  exit 0
fi
if [[ "$record" != 100644\ * && "$record" != 100755\ * ]] || [[ ! -f "$descriptor" || -L "$descriptor" ]]; then
  echo 'Image descriptor must be a regular file tracked by HEAD.' >&2
  exit 1
fi
committed="$(image_commit_blob . "$commit" "$descriptor")"
scoped_jq -e -f "$GITHUB_ACTION_PATH/../../../tools/cmd/images/descriptor.jq" <<< "$committed" > /dev/null
if [[ "$client" == remote ]] && ! image_push_has_changes "$committed" "$commit"; then
  printf 'action_ref=%s\npresent=true\nchanged=false\ncommit_oid=%s\ntargets=\ngit_ref=%s\n' \
    "${ACTION_REF:-}" "$commit" "$GITHUB_REF" >> "$GITHUB_OUTPUT"
  echo 'No declared image build_paths changed; skipping the image build.' >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
  exit 0
fi
resolved_targets="$(image_resolve_targets "$committed" "${TARGETS:-}")"
mapfile -t selected_targets <<< "$resolved_targets"
# shellcheck disable=SC2016 # jq expressions use their own variables.
targets_json="$(scoped_jq -cn '$ARGS.positional' --args -- "${selected_targets[@]}")"
# shellcheck disable=SC2016 # jq expressions use their own variables.
if [[ "$client" != remote ]] && scoped_jq -e --argjson targets "$targets_json" \
  'any(.images | to_entries[] | select(.key | IN($targets[])); .value | has("platforms"))' <<< "$committed" > /dev/null; then
  echo 'An image declaring two platforms requires the remote OCI exporter.' >&2
  exit 1
fi
printf 'action_ref=%s\n' "${ACTION_REF:-}" >> "$GITHUB_OUTPUT"
printf 'present=true\nchanged=true\ncommit_oid=%s\ntargets=%s\n' "$commit" "${selected_targets[*]}" >> "$GITHUB_OUTPUT"
if [[ "${GITHUB_EVENT_NAME:-}" == pull_request ]]; then
  echo "git_ref=refs/heads/$GITHUB_HEAD_REF" >> "$GITHUB_OUTPUT"
else
  echo "git_ref=$GITHUB_REF" >> "$GITHUB_OUTPUT"
fi

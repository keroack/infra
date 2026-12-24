#!/bin/bash
# Native gap: Bake does not enforce Infra's descriptor admission and build receipt validation contract.

set -euo pipefail

INFRA_ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)"
readonly INFRA_ROOT
IMAGE_CMD="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
readonly IMAGE_CMD
IMAGE_INTERNAL="$INFRA_ROOT/tools/internal/images"
readonly IMAGE_INTERNAL

# shellcheck source=tools/internal/images/context.sh
source "$IMAGE_INTERNAL/context.sh"
# shellcheck source=tools/internal/images/compose-image-references.sh
source "$IMAGE_INTERNAL/compose-image-references.sh"
# shellcheck source=tools/internal/images/image-backend.sh
source "$IMAGE_INTERNAL/image-backend.sh"
# shellcheck source=tools/internal/images/layer-cache.sh
source "$IMAGE_INTERNAL/layer-cache.sh"

PIPELINE_TOOLS="$IMAGE_INTERNAL"
readonly PIPELINE_TOOLS
PIPELINE_ROOT="" PIPELINE_DESCRIPTOR=".keroack/images.json" PIPELINE_COMMIT=""
PIPELINE_REF="" PIPELINE_POLICY=local PIPELINE_PUBLISH=false PIPELINE_BUILDER=""
PIPELINE_OUTPUT="" PIPELINE_TEMP="" PIPELINE_LOCAL_REPOSITORY="" PIPELINE_BAKE=""
PIPELINE_RECEIPT_TEMP=""
PIPELINE_STAGE_DIRECTORY=""
PIPELINE_SOURCE_COMMIT="" PIPELINE_SOURCE_EPOCH="" PIPELINE_EXPORT_DIRECTORY="" PIPELINE_REMOTE_BUILDKIT=""
PIPELINE_LAYER_CACHE="" PIPELINE_LAYER_CACHE_SET=false PIPELINE_COMPLETED=false
PIPELINE_STAGE_PREFIX="" PIPELINE_STAGE_PREFIX_SET=false PIPELINE_LAYERS_FROM=""
PIPELINE_CACHE_DECODER=""
PIPELINE_VERIFY_REPRODUCIBILITY=false
PIPELINE_SCOPES='{}'
PIPELINE_MANAGED_BUILDER=false
PIPELINE_NERDCTL_BUILDER_READY=false
declare -a PIPELINE_TARGETS=() PIPELINE_EXPOSED_ARCHIVES=()

function pipeline_cleanup() {
  local rc=$?
  trap '' HUP INT TERM
  # The atomic rename is the commit point, including a signal delivered while mv returns.
  if [[ -n "$PIPELINE_RECEIPT_TEMP" && ! -e "$PIPELINE_RECEIPT_TEMP" ]]; then
    PIPELINE_COMPLETED=true rc=0
  fi
  if [[ "$PIPELINE_COMPLETED" != true ]]; then
    local exposed
    for exposed in "${PIPELINE_EXPOSED_ARCHIVES[@]}"; do
      [[ -e "$PIPELINE_STAGE_DIRECTORY/${exposed##*/}" ]] || rm -f -- "$exposed"
    done
  fi
  [[ -z "$PIPELINE_RECEIPT_TEMP" ]] || rm -f -- "$PIPELINE_RECEIPT_TEMP"
  [[ -z "$PIPELINE_STAGE_DIRECTORY" ]] || rm -rf -- "$PIPELINE_STAGE_DIRECTORY"
  [[ -z "$PIPELINE_TEMP" ]] || rm -rf -- "$PIPELINE_TEMP"
  exit "$rc"
}

function pipeline_die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

function pipeline_path() {
  local input="$1" part
  local -a segments=()
  [[ -n "$input" && "$input" != /* && "$input" != *:* &&
    "$input" != *\\* && "$input" != *[[:cntrl:]]* ]] ||
    pipeline_die "Expected a repository-relative path."
  while IFS= read -r part; do
    case "$part" in
      "" | .) ;;
      ..)
        (("${#segments[@]}" > 0)) || pipeline_die "Path escapes the repository."
        unset 'segments[-1]'
        ;;
      .git) pipeline_die "Git metadata cannot be a build input." ;;
      *) segments+=("$part") ;;
    esac
  done < <(printf '%s\n' "$input" | tr / '\n')
  if (("${#segments[@]}")); then
    (
      IFS=/
      printf '%s\n' "${segments[*]}"
    )
  else
    printf '.\n'
  fi
}

function pipeline_physical_path() {
  local path="$1" part cursor="$PIPELINE_ROOT"
  local -a parts=()
  [[ "$path" != . ]] || return 0
  IFS=/ read -r -a parts <<< "$path"
  for part in "${parts[@]}"; do
    cursor="$cursor/$part"
    [[ ! -L "$cursor" ]] || pipeline_die "Path traverses a symlink: $path"
  done
}

function pipeline_blob() {
  local path="$1"
  path="$(pipeline_path "$path")"
  pipeline_physical_path "$path"
  image_commit_blob "$PIPELINE_ROOT" "$PIPELINE_COMMIT" "$path"
}

function pipeline_output() {
  if [[ -z "$PIPELINE_OUTPUT" ]]; then
    cat -- "$1"
  else
    PIPELINE_RECEIPT_TEMP="$(mktemp "${PIPELINE_OUTPUT%/*}/.keroack-receipt.XXXXXX")"
    cat -- "$1" > "$PIPELINE_RECEIPT_TEMP" || pipeline_die "Could not prepare output."
    mv -fT -- "$PIPELINE_RECEIPT_TEMP" "$PIPELINE_OUTPUT" || pipeline_die "Could not publish output."
  fi
  PIPELINE_COMPLETED=true
}

function pipeline_arguments() {
  while (($#)); do
    case "$1" in
      --verify-reproducibility)
        PIPELINE_VERIFY_REPRODUCIBILITY=true
        shift
        ;;
      --repository-root | --descriptor | --commit-oid | --git-ref | --policy | \
        --publish | --builder | --output | --target | --local-repository | \
        --container-client | --containerd-address | --containerd-namespace | \
        --nerdctl-snapshotter | --builder-state-root | --buildx-binary | --source-commit | --source-date-epoch | \
        --buildkit-host | --export-directory | --layer-cache | --layers-from | --stage-prefix | --cache-decoder)
        (($# >= 2)) || pipeline_die "$1 requires a value."
        case "$1" in
          --repository-root) PIPELINE_ROOT="$2" ;;
          --descriptor) PIPELINE_DESCRIPTOR="$2" ;;
          --commit-oid) PIPELINE_COMMIT="$2" ;;
          --git-ref) PIPELINE_REF="$2" ;;
          --source-commit)
            [[ -z "$PIPELINE_SOURCE_COMMIT" && -n "$2" ]] || pipeline_die "Ambiguous owning source commit."
            PIPELINE_SOURCE_COMMIT="$2"
            ;;
          --source-date-epoch)
            [[ -z "$PIPELINE_SOURCE_EPOCH" && -n "$2" ]] || pipeline_die "Ambiguous owning source date."
            PIPELINE_SOURCE_EPOCH="$2"
            ;;
          --policy) PIPELINE_POLICY="$2" ;;
          --publish) PIPELINE_PUBLISH="$2" ;;
          --builder) PIPELINE_BUILDER="$2" ;;
          --output) PIPELINE_OUTPUT="$2" ;;
          --target) PIPELINE_TARGETS+=("$2") ;;
          --local-repository) PIPELINE_LOCAL_REPOSITORY="$2" ;;
          --container-client) IMAGE_CONTAINER_CLIENT="$2" ;;
          --containerd-address) IMAGE_CONTAINERD_ADDRESS="$2" ;;
          --containerd-namespace) IMAGE_CONTAINERD_NAMESPACE="$2" ;;
          --nerdctl-snapshotter) IMAGE_NERDCTL_SNAPSHOTTER="$2" ;;
          --builder-state-root) IMAGE_BUILDER_STATE_ROOT="$2" ;;
          --buildx-binary) IMAGE_BUILDX_BINARY="$2" ;;
          --buildkit-host) IMAGE_BUILDKIT_HOST="$2" ;;
          --export-directory) PIPELINE_EXPORT_DIRECTORY="$2" ;;
          --layer-cache)
            [[ "$PIPELINE_LAYER_CACHE_SET" == false && -n "$2" ]] || pipeline_die "Invalid or ambiguous --layer-cache prefix."
            PIPELINE_LAYER_CACHE="$2"
            PIPELINE_LAYER_CACHE_SET=true
            ;;
          --layers-from) PIPELINE_LAYERS_FROM="$2" ;;
          --stage-prefix)
            [[ "$PIPELINE_STAGE_PREFIX_SET" == false && -n "$2" ]] || pipeline_die "Invalid or ambiguous --stage-prefix prefix."
            PIPELINE_STAGE_PREFIX="$2"
            PIPELINE_STAGE_PREFIX_SET=true
            ;;
          --cache-decoder)
            [[ -z "$PIPELINE_CACHE_DECODER" && -n "$2" ]] || pipeline_die "Invalid or ambiguous --cache-decoder path."
            PIPELINE_CACHE_DECODER="$2"
            ;;
        esac
        shift 2
        ;;
      *) pipeline_die "Unknown argument: $1" ;;
    esac
  done
}

function pipeline_initialize() {
  local name top parent leaf
  for name in git jq sha256sum realpath; do require_command "$name"; done
  # Keep LF output on Windows while allowing jq 1.6 on the estate bootstrap.
  jq_binary=()
  if jq -bn empty > /dev/null 2>&1; then jq_binary=(-b); fi
  image_backend_validate build
  if [[ "$IMAGE_CONTAINER_CLIENT" == docker ]]; then require_command docker; fi
  [[ "${BASH_VERSINFO[0]}" -ge 5 ]] || pipeline_die "Bash 5 or newer is required."
  [[ -n "$PIPELINE_ROOT" && -d "$PIPELINE_ROOT" ]] ||
    pipeline_die "--repository-root must identify a Git worktree."
  [[ "$PIPELINE_POLICY" == local || "$PIPELINE_POLICY" == registry ]] ||
    pipeline_die "--policy must be local or registry."
  [[ "$PIPELINE_PUBLISH" == true || "$PIPELINE_PUBLISH" == false ]] ||
    pipeline_die "--publish must be true or false."
  [[ "$PIPELINE_PUBLISH" != true || "$PIPELINE_POLICY" == registry ]] ||
    pipeline_die "Publication requires registry policy."
  scrub_ambient_git_environment
  PIPELINE_ROOT="$(cd -- "$PIPELINE_ROOT" && pwd -P)"
  trust_git_directory "$PIPELINE_ROOT"
  export IMAGE_CONTEXT_TRUST_ROOT="$PIPELINE_ROOT"
  top="$(git -C "$PIPELINE_ROOT" rev-parse --show-toplevel)"
  [[ "$(cd -- "$top" && pwd -P)" == "$PIPELINE_ROOT" ]] ||
    pipeline_die "--repository-root must be the worktree root."
  if [[ -n "$PIPELINE_OUTPUT" ]]; then
    leaf="${PIPELINE_OUTPUT##*/}"
    parent="${PIPELINE_OUTPUT%/*}"
    [[ "$parent" != "$PIPELINE_OUTPUT" ]] || parent=.
    parent="$(realpath -e -- "${parent:-/}" && printf .)" ||
      pipeline_die "Output parent must exist."
    parent="${parent%$'\n.'}"
    PIPELINE_OUTPUT="${parent%/}/$leaf"
    [[ -d "$parent" && -n "$leaf" && "$leaf" != . && "$leaf" != .. && ! -L "$PIPELINE_OUTPUT" &&
      (! -e "$PIPELINE_OUTPUT" || -f "$PIPELINE_OUTPUT") ]] || pipeline_die "Unsafe output destination."
  fi
  if [[ "$PIPELINE_LAYER_CACHE_SET" == true || "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
    [[ -z "${KEROACK_LAYER_CACHE_CA:-}" || "$KEROACK_LAYER_CACHE_CA" == /* ]] ||
      KEROACK_LAYER_CACHE_CA="$PWD/$KEROACK_LAYER_CACHE_CA"
    [[ -z "${DOCKER_CONFIG:-}" ]] || DOCKER_CONFIG="$(realpath -m -- "$DOCKER_CONFIG")"
    [[ "$IMAGE_CONTAINER_CLIENT" != docker || -z "${BUILDX_CONFIG:-}" ]] ||
      BUILDX_CONFIG="$(realpath -m -- "$BUILDX_CONFIG")"
  fi
  if [[ -n "${KEROACK_BUILDKIT_TLS_DIR:-}" && "$KEROACK_BUILDKIT_TLS_DIR" != /* ]]; then
    KEROACK_BUILDKIT_TLS_DIR="$PWD/$KEROACK_BUILDKIT_TLS_DIR"
  fi
  cd -- "$PIPELINE_ROOT"
  top="$(git rev-parse --verify 'HEAD^{commit}')"
  PIPELINE_COMMIT="${PIPELINE_COMMIT:-$top}"
  [[ "$PIPELINE_COMMIT" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ && "$PIPELINE_COMMIT" == "$top" ]] ||
    pipeline_die "--commit-oid must equal the checked-out full commit."
  [[ "$PIPELINE_REF" == refs/heads/* || "$PIPELINE_REF" == refs/tags/* ]] ||
    pipeline_die "--git-ref must be an explicit full branch or tag ref."
  git check-ref-format "$PIPELINE_REF" ||
    pipeline_die "--git-ref must be an explicit full branch or tag ref."
  if [[ "$PIPELINE_LAYER_CACHE_SET" == true ]]; then
    [[ "$PIPELINE_REF" == refs/heads/main ]] || pipeline_die "--layer-cache requires --git-ref refs/heads/main."
    image_cache_validate_prefix "$PIPELINE_LAYER_CACHE" || pipeline_die "Invalid --layer-cache repository prefix."
  fi
  if [[ "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
    [[ "$PIPELINE_REF" == refs/heads/main ]] || pipeline_die "--stage-prefix requires --git-ref refs/heads/main."
    image_cache_validate_prefix "$PIPELINE_STAGE_PREFIX" || pipeline_die "Invalid --stage-prefix repository prefix."
  fi
  if [[ -n "$PIPELINE_LAYERS_FROM" ]]; then
    [[ "$PIPELINE_STAGE_PREFIX_SET" == true && "$PIPELINE_LAYER_CACHE_SET" == false ]] ||
      pipeline_die "--layers-from requires --stage-prefix and excludes --layer-cache."
    image_cache_validate_prefix "$PIPELINE_LAYERS_FROM" || pipeline_die "Invalid --layers-from repository prefix."
  fi
  PIPELINE_DESCRIPTOR="$(pipeline_path "$PIPELINE_DESCRIPTOR")"
  PIPELINE_TEMP="$(image_backend_temp)"
  trap pipeline_cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  image_backend_frontend_setup "$PIPELINE_TEMP"
}

function pipeline_selected_control() {
  local target="$1" path="$2"
  selected_path_covers "$path" ||
    pipeline_die "Target $target must select its Dockerfile and effective ignore file: $path"
}

function pipeline_recipe() {
  local target="$1" input="$PIPELINE_TEMP/resolved.json"
  local context dockerfile ignore named path mode selected control platforms
  context="$(jq "${jq_binary[@]}" -r --arg target "$target" '.target[$target].context // "."' "$input")"
  context="$(pipeline_path "$context")"
  pipeline_physical_path "$context"
  [[ "$context" == . || -d "$PIPELINE_ROOT/$context" ]] ||
    pipeline_die "Missing local context for $target."
  dockerfile="$(jq "${jq_binary[@]}" -r --arg target "$target" '.target[$target].dockerfile // "Dockerfile"' "$input")"
  dockerfile="$(pipeline_path "$context/$dockerfile")"
  pipeline_physical_path "$dockerfile"
  mode="$(git ls-tree "$PIPELINE_COMMIT" -- "$dockerfile")"
  [[ "$mode" == "100644 "* || "$mode" == "100755 "* ]] ||
    pipeline_die "Dockerfile must be committed and regular: $dockerfile"
  pipeline_selected_control "$target" "$dockerfile"
  ignore="$dockerfile.dockerignore"
  if ! git cat-file -e "$PIPELINE_COMMIT:$ignore" 2> /dev/null; then
    ignore="$(pipeline_path "$context/.dockerignore")"
  fi
  if git cat-file -e "$PIPELINE_COMMIT:$ignore" 2> /dev/null; then
    pipeline_selected_control "$target" "$ignore"
    pipeline_blob "$ignore" > /dev/null
  fi
  for selected in "${IMAGE_CONTEXT_PATHS[@]}"; do
    for control in "$PIPELINE_DESCRIPTOR" "$PIPELINE_BAKE"; do
      [[ "$control" != "$selected" && "$control" != "$selected"/* ]] ||
        pipeline_die "Select recipe settings through configuration, not raw build paths."
    done
  done
  local oid="$PIPELINE_SOURCE_COMMIT" epoch="$PIPELINE_SOURCE_EPOCH"
  local -a history=("${IMAGE_CONTEXT_PATHS[@]}")
  if [[ "$IMAGE_SCOPED_INPUTS" != '[]' ]]; then
    mapfile -t -O "${#history[@]}" history < <(scoped_jq -r 'map(.gitlink) | unique[]' <<< "$IMAGE_SCOPED_INPUTS")
  fi
  if [[ -n "$oid" ]]; then
    jq -e --arg target "$target" --arg oid "$oid" --arg epoch "$epoch" '
      .target[$target].args // {} |
      ((has("PROJECT_GIT_OID") | not) or .PROJECT_GIT_OID == $oid) and
      ((has("SOURCE_DATE_EPOCH") | not) or .SOURCE_DATE_EPOCH == $epoch)
    ' "$input" > /dev/null || pipeline_die "Target $target owning source conflicts with Bake arguments."
  else
    # Selected-path history keeps unrelated transport commits out of ordinary recipes;
    # epoch 0 matches touch -h -d @0 so commit timestamps do not invalidate BuildKit heredoc caches.
    oid="$(git -C "$PIPELINE_ROOT" log -1 --format='%h' "$PIPELINE_COMMIT" -- "${history[@]}")"
    epoch="0"
  fi
  platforms="$(jq -c --arg target "$target" '.images[$target].platforms // ["linux/amd64"] | sort' "$PIPELINE_TEMP/descriptor.json")"
  jq --arg target "$target" --arg context "$context" --arg dockerfile "$dockerfile" \
    --arg oid "$oid" --arg epoch "$epoch" --arg client "$IMAGE_CONTAINER_CLIENT" \
    --argjson staged "$PIPELINE_STAGE_PREFIX_SET" --argjson platforms "$platforms" '
    .target[$target] |
    {context: $context, dockerfile: $dockerfile, target: (.target // ""),
     args: ((.args // {}) + {SOURCE_DATE_EPOCH: $epoch, PROJECT_GIT_OID: $oid}), labels: (.labels // {}),
     contexts: (.contexts // {}), platforms: $platforms,
     attest: ["type=provenance,disabled=true", "type=sbom,disabled=true"],
     output: [(if $staged then {type: "registry", "oci-mediatypes": "true", "rewrite-timestamp": "true"}
               elif $client == "remote" then {type: "oci", "rewrite-timestamp": "true"}
               else {type: "docker", "rewrite-timestamp": "true"} end)]}
  ' "$input" > "$PIPELINE_TEMP/recipe.json"
  while IFS= read -r named; do
    path="$(jq "${jq_binary[@]}" -r --arg name "$named" '.contexts[$name]' "$PIPELINE_TEMP/recipe.json")"
    path="$(pipeline_path "$path")"
    # shellcheck disable=SC2016 # The variable belongs to jq.
    if ! scoped_jq -e --arg path "$path" 'any(.[]; .gitlink + "/" + .path == $path)' <<< "$IMAGE_SCOPED_INPUTS" > /dev/null; then
      pipeline_physical_path "$path"
      [[ "$path" == . || -d "$PIPELINE_ROOT/$path" ]] ||
        pipeline_die "Named context must be a local directory."
    fi
    jq --arg name "$named" --arg path "$path" '.contexts[$name] = $path' \
      "$PIPELINE_TEMP/recipe.json" > "$PIPELINE_TEMP/updated.json"
    mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/recipe.json"
  done < <(jq "${jq_binary[@]}" -r '.contexts | keys[]' "$PIPELINE_TEMP/recipe.json")
}

function pipeline_plan() {
  local target selection refs version_file version source_identity recipe_identity repository local_key cache_ref cache_repo stage_repo
  PIPELINE_BAKE=""
  pipeline_blob "$PIPELINE_DESCRIPTOR" > "$PIPELINE_TEMP/input.json"
  jq -e -f "$IMAGE_CMD/descriptor.jq" "$PIPELINE_TEMP/input.json" > "$PIPELINE_TEMP/descriptor.json"
  if jq -e 'any(.images[].build_paths[]; type == "object")' "$PIPELINE_TEMP/descriptor.json" > /dev/null; then
    scoped_git ls-tree -rtz --full-tree "$PIPELINE_COMMIT" > "$PIPELINE_TEMP/git-view"
    scoped_git_view commit < "$PIPELINE_TEMP/git-view"
    scoped_registrations
    PIPELINE_SCOPES="$(scoped_descriptor_inputs "$(cat "$PIPELINE_TEMP/descriptor.json")")"
  fi
  PIPELINE_BAKE="$(jq "${jq_binary[@]}" -r .bake_file "$PIPELINE_TEMP/descriptor.json")"
  pipeline_blob "$PIPELINE_BAKE" > "$PIPELINE_TEMP/input.json"
  jq -e -f "$PIPELINE_TOOLS/bake.jq" "$PIPELINE_TEMP/input.json" > "$PIPELINE_TEMP/bake.json"
  IMAGE_CONTEXT_ROOT="$PIPELINE_ROOT"
  IMAGE_CONTEXT_PATHS=("$PIPELINE_DESCRIPTOR" "$PIPELINE_BAKE")
  COMMIT_OID="$PIPELINE_COMMIT"
  selected_paths_are_clean || pipeline_die "Selected image configuration is dirty."
  if (("${#PIPELINE_TARGETS[@]}" == 0)); then
    mapfile -t PIPELINE_TARGETS < <(jq "${jq_binary[@]}" -r '.images | keys[]' "$PIPELINE_TEMP/descriptor.json")
  fi
  local -A seen_targets=()
  for target in "${PIPELINE_TARGETS[@]}"; do
    [[ -z "${seen_targets[$target]+x}" ]] || pipeline_die "Duplicate image target: $target."
    seen_targets["$target"]=1
    jq -e --arg target "$target" '.images | has($target)' "$PIPELINE_TEMP/descriptor.json" > /dev/null ||
      pipeline_die "Unknown image target."
    jq -e --arg target "$target" '.target | has($target)' "$PIPELINE_TEMP/bake.json" > /dev/null ||
      pipeline_die "Image $target must name a concrete Bake target."
    if [[ "$IMAGE_CONTAINER_CLIENT" != remote ]] &&
      jq -e --arg target "$target" '.images[$target] | has("platforms")' "$PIPELINE_TEMP/descriptor.json" > /dev/null; then
      pipeline_die "Image $target declares two platforms and requires the remote OCI exporter."
    fi
  done
  export BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP=1 BUILDX_METADATA_PROVENANCE=false
  image_backend_version "$PIPELINE_TOOLS"
  image_buildx bake --file "$PIPELINE_TEMP/bake.json" --print "${PIPELINE_TARGETS[@]}" > "$PIPELINE_TEMP/resolved.json"
  jq -e -f "$PIPELINE_TOOLS/bake.jq" "$PIPELINE_TEMP/resolved.json" > /dev/null
  for target in "${PIPELINE_TARGETS[@]}"; do
    jq -e --arg target "$target" '.target | has($target)' "$PIPELINE_TEMP/resolved.json" > /dev/null ||
      pipeline_die "Image $target did not resolve to a concrete Bake target."
  done
  local_key="$(git rev-parse --path-format=absolute --git-common-dir)"
  local_key="$(sha256_text "$local_key")"
  PIPELINE_LOCAL_REPOSITORY="${PIPELINE_LOCAL_REPOSITORY:-keroack.invalid/local/${local_key:0:24}}"
  [[ "$PIPELINE_LOCAL_REPOSITORY" == keroack.invalid/* ]] ||
    pipeline_die "Local repository must use keroack.invalid."
  validate_image_reference "$PIPELINE_LOCAL_REPOSITORY" ||
    pipeline_die "Local repository must use keroack.invalid."
  jq -n --arg commit "$PIPELINE_COMMIT" --arg ref "$PIPELINE_REF" \
    --arg source "$PIPELINE_SOURCE_COMMIT" --arg epoch "$PIPELINE_SOURCE_EPOCH" '
    {schema: 1, source_commit: $commit, git_ref: $ref, images: {}} +
    (if $source == "" then {} else {owning_source: {commit: $source, source_date_epoch: $epoch}} end)
  ' > "$PIPELINE_TEMP/plan.json"
  for target in "${PIPELINE_TARGETS[@]}"; do
    selection="$(jq -c --arg target "$target" '.images[$target].build_paths' "$PIPELINE_TEMP/descriptor.json")"
    BUILD_PATHS="$(jq "${jq_binary[@]}" -r '.[] | strings' <<< "$selection")"
    IMAGE_SCOPED_INPUTS="$(jq "${jq_binary[@]}" -c --arg target "$target" '.[$target] // []' <<< "$PIPELINE_SCOPES")"
    prepare_image_context
    source_identity="$IMAGE_CONTEXT_TREE_OID"
    pipeline_recipe "$target"
    recipe_identity="$(
      {
        printf '%s\n' "$target" "$source_identity" "$IMAGE_CONTAINER_CLIENT"
        jq "${jq_binary[@]}" -Sc . "$PIPELINE_TEMP/recipe.json" "$PIPELINE_TOOLS/toolchain.json"
        sha256sum "$IMAGE_CMD/build.sh" "$PIPELINE_TOOLS/context.sh" "$PIPELINE_TOOLS/bake.jq" \
          "$PIPELINE_TOOLS/image-backend.sh" "$PIPELINE_TOOLS/layer-cache.sh" "$PIPELINE_TOOLS/probe-image-availability.sh" \
          "$PIPELINE_TOOLS/publish-image.sh" "$PIPELINE_TOOLS/compose-image-references.sh" |
          awk '{print $1}'
        if [[ "$IMAGE_SCOPED_INPUTS" != '[]' ]]; then
          sha256sum "$PIPELINE_TOOLS/scoped.sh" | awk '{print $1}'
        fi
        if jq -e '.platforms | length == 2' "$PIPELINE_TEMP/recipe.json" > /dev/null; then
          sha256sum "$IMAGE_CMD/deliver.sh" | awk '{print $1}'
        fi
      } | sha256sum
    )"
    recipe_identity="${recipe_identity%% *}"
    repository="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].repository' "$PIPELINE_TEMP/descriptor.json")"
    cache_ref="" cache_repo="" stage_repo=""
    if [[ "$PIPELINE_LAYER_CACHE_SET" == true ]]; then
      image_cache_valid_component "$target" || pipeline_die "Target $target is incompatible with --layer-cache."
      cache_repo="$PIPELINE_LAYER_CACHE/$target"
      jq -e --arg repo "$cache_repo" '
        def endpoint: split("/") | .[0] |= (ascii_downcase | sub(":0*443$"; "")) | join("/");
        ($repo | endpoint) as $key | any(.images[]; (.repository | endpoint) == $key) | not
      ' "$PIPELINE_TEMP/descriptor.json" > /dev/null ||
        pipeline_die "Explicit layer-cache repository collides with declared image repository."
      cache_ref="$cache_repo:cache-v2-$(sha256_text "$target:refs/heads/main")"
    fi
    if [[ "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
      image_cache_valid_component "$target" || pipeline_die "Target $target is incompatible with --stage-prefix."
      stage_repo="$PIPELINE_STAGE_PREFIX/$target"
      jq -e --arg repo "$stage_repo" '
        def endpoint: split("/") | .[0] |= (ascii_downcase | sub(":0*443$"; "")) | join("/");
        ($repo | endpoint) as $key | any(.images[]; (.repository | endpoint) == $key) | not
      ' "$PIPELINE_TEMP/descriptor.json" > /dev/null ||
        pipeline_die "Staging repository collides with declared image repository."
      if [[ "$PIPELINE_LAYER_CACHE_SET" == true ]]; then
        jq -ne --arg cache "$cache_repo" --arg stage "$stage_repo" '
          def endpoint: split("/") | .[0] |= (ascii_downcase | sub(":0*443$"; "")) | join("/");
          ($cache | endpoint) != ($stage | endpoint)
        ' > /dev/null ||
          pipeline_die "Staging repository must be disjoint from --layer-cache repository."
      fi
    fi
    # An image tags with the version file it names among its build paths, else the root's.
    version_file="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].version // "version.txt"' "$PIPELINE_TEMP/descriptor.json")"
    version="$(
      pipeline_blob "$version_file"
      printf .
    )"
    version="${version%.}"
    version="${version%$'\n'}"
    [[ "$version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$ ]] ||
      pipeline_die "Invalid committed $version_file: expected one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line."
    refs="$(REPOSITORY="$repository" VERSION="$version" SUFFIX="$target" GIT_REF="$PIPELINE_REF" \
      compose_image_references)"
    printf '%s\n' "$refs" | jq -Rn '[inputs | split("=") | {(.[0]): .[1]}] | add' > "$PIPELINE_TEMP/refs.json"
    jq --arg target "$target" --arg repository "$repository" --arg tree "$source_identity" \
      --arg hash "$recipe_identity" --arg local "$PIPELINE_LOCAL_REPOSITORY/target-$(sha256_text "$target")" \
      --argjson scopes "$IMAGE_SCOPED_INPUTS" --arg policy "$PIPELINE_POLICY" --arg client "$IMAGE_CONTAINER_CLIENT" --arg cache_ref "$cache_ref" \
      --slurpfile recipe "$PIPELINE_TEMP/recipe.json" --slurpfile refs "$PIPELINE_TEMP/refs.json" \
      --slurpfile descriptor "$PIPELINE_TEMP/descriptor.json" --slurpfile toolchain "$PIPELINE_TOOLS/toolchain.json" '
      .images[$target] = ({
        repository: $repository, recipe_sha256: $hash, source_tree: $tree,
        container_client: $client, recipe: $recipe[0],
        build_paths: $descriptor[0].images[$target].build_paths,
        toolchain: $toolchain[0],
        refs: ($refs[0] + {build_input: ($repository + ":build-v2-" + $hash)}),
        build_input: ((if $policy == "local" then $local else $repository end) + ":build-v2-" + $hash)
      } + (if $scopes == [] then {} else {scoped_inputs: $scopes} end)
        + (if ($recipe[0].platforms | length) == 2 then {platforms: $recipe[0].platforms}
        else {platform: $recipe[0].platforms[0]} end)
        + (if $cache_ref == "" then {} else {layer_cache: {import_ref: $cache_ref, import_digest: null, export_ref: $cache_ref, import_completed: null}} end))' \
      "$PIPELINE_TEMP/plan.json" > "$PIPELINE_TEMP/updated.json"
    mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/plan.json"
  done
}

function pipeline_builder() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker) ;;
    nerdctl)
      pipeline_nerdctl_builder
      return
      ;;
    remote)
      pipeline_remote_builder
      return
      ;;
  esac
  local record driver version name image identity configured owner count
  image="$(jq -br .buildkit "$PIPELINE_TOOLS/toolchain.json")"
  identity="$(sha256_text "$PIPELINE_ROOT:$image")"
  if [[ -z "$PIPELINE_BUILDER" ]]; then
    PIPELINE_BUILDER="keroack-images-${identity:0:24}"
    PIPELINE_MANAGED_BUILDER=true
  fi
  [[ "$PIPELINE_BUILDER" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] ||
    pipeline_die "Invalid builder name."
  record="$(pipeline_builder_record)"
  if [[ -z "$record" && "$PIPELINE_MANAGED_BUILDER" == true ]]; then
    docker buildx create --name "$PIPELINE_BUILDER" --driver docker-container \
      --driver-opt "image=$image" --driver-opt "env.KEROACK_IMAGE_OWNER=$identity" \
      --driver-opt provenance-add-gha=false > /dev/null
    record="$(pipeline_builder_record)"
  fi
  [[ -n "$record" && "$record" != *$'\n'* ]] || pipeline_die "Cannot identify one selected builder."
  IFS='|' read -r _ driver count name configured owner <<< "$record"
  [[ "$driver" == docker-container && "$count" == 1 && "$configured" == "$image" ]] ||
    pipeline_die "Selected builder must have one docker-container node with the pinned BuildKit image."
  if [[ "$PIPELINE_MANAGED_BUILDER" == true ]]; then
    [[ "$owner" == "$identity" ]] || pipeline_die "Builder name is occupied by an unowned instance."
  fi
  name="buildx_buildkit_$name"
  if docker container inspect "$name" --format '{{.Config.Image}}' > "$PIPELINE_TEMP/builder-image" 2> /dev/null; then
    [[ "$(cat "$PIPELINE_TEMP/builder-image")" == "$image" ]] ||
      pipeline_die "Selected builder does not use the pinned BuildKit image."
  fi
  docker buildx inspect "$PIPELINE_BUILDER" --bootstrap > /dev/null
  version="$(docker container inspect "$name" --format '{{.Config.Image}}')"
  [[ "$version" == "$image" ]] || pipeline_die "Cannot verify selected builder image."
}

function pipeline_nerdctl_builder() {
  local image identity directory socket metadata
  [[ "$PIPELINE_BUILDER" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ && "$PIPELINE_BUILDER" != . && "$PIPELINE_BUILDER" != .. ]] ||
    pipeline_die "nerdctl builds require an explicit --builder name."
  image="$(jq -br .buildkit "$PIPELINE_TOOLS/toolchain.json")"
  identity="$(image_backend_owner "$PIPELINE_ROOT" "$PIPELINE_BUILDER" "$image")"
  directory="$IMAGE_BUILDER_STATE_ROOT/$PIPELINE_BUILDER"
  socket="$directory/socket/buildkitd.sock"
  image_backend_path "$directory/cache"
  image_backend_path "$socket"
  [[ -d "$directory/cache" && -S "$socket" && -r "$socket" && -w "$socket" ]] ||
    pipeline_die "The preprovisioned BuildKit cache and accessible Unix socket are required."
  metadata="$(image_client container inspect "$PIPELINE_BUILDER" --format \
    '{{json .Config.Image}}{{"\n"}}{{json (index .Config.Labels "xyz.keroack.image-builder.owner")}}{{"\n"}}{{json .State.Running}}{{"\n"}}{{range .Mounts}}{{if or (eq .Destination "/run/buildkit") (eq .Destination "/var/lib/buildkit")}}{{json .}}{{"\n"}}{{end}}{{end}}')" ||
    pipeline_die "Cannot inspect the selected BuildKit container."
  jq -se --arg image "$image" --arg owner "$identity" --arg path "$directory" '
    length == 5 and (.[0] == $image or .[0] == ("docker.io/" + $image)) and .[1] == $owner and .[2] == true and
    ([.[3:][] | select(.Type == "bind" and .RW == true and
      ((.Destination == "/run/buildkit" and .Source == ($path + "/socket")) or
       (.Destination == "/var/lib/buildkit" and .Source == ($path + "/cache"))))] |
      length == 2 and (map(.Destination) | unique | length) == 2)
  ' <<< "$metadata" > /dev/null || pipeline_die "BuildKit container image, ownership or socket/cache binding is invalid."
  [[ "${1:-build}" != preflight ]] || return 0
  if [[ "$PIPELINE_NERDCTL_BUILDER_READY" == false ]]; then
    image_buildx create --name "$PIPELINE_BUILDER" --driver remote "unix://$socket" > /dev/null
    PIPELINE_NERDCTL_BUILDER_READY=true
  fi
  image_buildx inspect "$PIPELINE_BUILDER" --bootstrap > /dev/null
}

# The runner's own BuildKit daemon, which Infra neither starts nor prepares, builds every target.
function pipeline_remote_builder() {
  [[ -z "$PIPELINE_REMOTE_BUILDKIT" ]] || return 0
  local -a create_args=(create --name keroack-remote --driver remote)
  if [[ -n "${KEROACK_BUILDKIT_TLS_DIR:-}" ]]; then
    [[ -d "$KEROACK_BUILDKIT_TLS_DIR" ]] ||
      pipeline_die "KEROACK_BUILDKIT_TLS_DIR must name a directory."
    local cert_file
    for cert_file in ca.crt tls.crt tls.key; do
      [[ -f "$KEROACK_BUILDKIT_TLS_DIR/$cert_file" && -r "$KEROACK_BUILDKIT_TLS_DIR/$cert_file" ]] ||
        pipeline_die "KEROACK_BUILDKIT_TLS_DIR is missing readable $cert_file."
    done
    create_args+=(
      --driver-opt "cacert=$KEROACK_BUILDKIT_TLS_DIR/ca.crt"
      --driver-opt "cert=$KEROACK_BUILDKIT_TLS_DIR/tls.crt"
      --driver-opt "key=$KEROACK_BUILDKIT_TLS_DIR/tls.key"
    )
  fi
  image_buildx "${create_args[@]}" "$IMAGE_BUILDKIT_HOST" > /dev/null
  PIPELINE_REMOTE_BUILDKIT="$(image_buildx inspect keroack-remote --bootstrap |
    sed -nE 's/^BuildKit version: +(.+)$/\1/p')"
  [[ "$PIPELINE_REMOTE_BUILDKIT" =~ ^v[0-9]+[.][0-9]+[.][0-9]+ && "$PIPELINE_REMOTE_BUILDKIT" != *$'\n'* ]] ||
    pipeline_die "Cannot read the BuildKit version of the remote builder."
  PIPELINE_BUILDER=keroack-remote
}

function pipeline_builder_record() {
  docker buildx ls --format '{{if eq .Name .Builder.Name}}{{.Builder.Name}}|{{.Builder.Driver}}|{{len .Builder.Nodes}}|{{range .Builder.Nodes}}{{.Name}}|{{index .DriverOpts "image"}}|{{index .DriverOpts "env.KEROACK_IMAGE_OWNER"}}{{end}}{{end}}' |
    awk -F '|' -v name="$PIPELINE_BUILDER" '$1 == name' | sort -u
}

function pipeline_check_export() {
  local root="$1" link resolved
  while IFS= read -r -d '' link; do
    resolved="$(realpath -m -- "$link")"
    [[ "$resolved" == "$root" || "$resolved" == "$root/"* ]] ||
      pipeline_die "Selected source contains a symlink outside its exported context."
  done < <(find "$root" -type l -print0)
}

function pipeline_metadata_digest() {
  jq "${jq_binary[@]}" -ser --arg target "$1" '
    select(length == 1) | .[0] | select(type == "object") | .[$target] | select(type == "object")
    | .["containerimage.digest"] | select(type == "string" and test("\\Asha256:[0-9a-f]{64}\\z"))
  ' "$2" 2> /dev/null || pipeline_die "Image $1 metadata did not report a valid containerimage.digest."
}

function pipeline_verify_archive() {
  local target="$1" archive="$2" digest="$3" scratch witness
  if jq -e --arg target "$target" '.images[$target] | has("platforms")' "$PIPELINE_TEMP/plan.json" > /dev/null; then
    scratch="$(mktemp -d "$PIPELINE_STAGE_DIRECTORY/.oci-verify.XXXXXX")" ||
      pipeline_die "Cannot stage OCI verification for $target."
    witness="$(bash -p "$IMAGE_CMD/deliver.sh" verify-dual "$archive" "$scratch")" ||
      pipeline_die "Image $target lacks a verified dual OCI closure."
    rm -rf -- "$scratch" || pipeline_die "Cannot clear OCI verification for $target."
    jq -cer --arg digest "$digest" 'select(.digest == $digest) | .children' <<< "$witness" ||
      pipeline_die "Image $target archive index does not match the Buildx digest."
  else
    tar -xOf "$archive" index.json | jq -e --arg digest "$digest" '[.manifests[].digest] == [$digest]' > /dev/null ||
      pipeline_die "Image $target archive does not hold the one manifest Buildx reports."
    printf 'null\n'
  fi
}

function pipeline_verify_staged_manifest() {
  local target="$1" manifest="$2"
  if jq -e --arg target "$target" '.images[$target] | has("platforms")' "$PIPELINE_TEMP/plan.json" > /dev/null; then
    jq "${jq_binary[@]}" -ce '
      def digest: type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
      def runnable: type == "object" and .os == "linux" and
        ((.architecture == "amd64" and (has("variant") | not))
          or (.architecture == "arm64" and ((has("variant") | not) or .variant == "v8")));
      select(.schemaVersion == 2 and .mediaType == "application/vnd.oci.image.index.v1+json"
        and (has("artifactType") | not) and (has("subject") | not)
        and (has("config") | not) and (has("layers") | not)
        and (.manifests | type == "array" and length == 2)
        and all(.manifests[]; type == "object"
          and .mediaType == "application/vnd.oci.image.manifest.v1+json"
          and (.digest | digest)
          and (.size | type == "number" and . >= 0 and floor == .)
          and (has("urls") | not) and (has("data") | not)
          and (.platform | runnable and (keys - ["architecture", "os", "variant"] == [])))
        and ([.manifests[].platform.architecture] | sort) == ["amd64", "arm64"]
        and ([.manifests[].digest] | unique | length) == 2)
      | .manifests | map({key: ("linux/" + .platform.architecture), value: .digest}) | from_entries
    ' "$manifest" 2> /dev/null ||
      pipeline_die "Staged manifest for $target is not a valid dual OCI image index."
  else
    jq -e '
      def digest: type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
      def desc: type == "object" and (.digest | digest)
        and (.size | type == "number" and . >= 0 and floor == .) and (has("urls") | not);
      .schemaVersion == 2 and .mediaType == "application/vnd.oci.image.manifest.v1+json"
        and (.config | desc and .mediaType == "application/vnd.oci.image.config.v1+json")
        and (.layers | type == "array" and length > 0 and all(.[]; desc))
    ' "$manifest" > /dev/null 2>&1 ||
      pipeline_die "Staged manifest for $target is not a valid single OCI image manifest."
    printf 'null\n'
  fi
}

function pipeline_verify_reproducibility() {
  local target="$1" context="$2" digest="$3" rebuilt
  local metadata="$PIPELINE_TEMP/rebuild-metadata.json"
  if [[ "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
    jq --arg target "$target" '
      .target[$target] |= (
        del(.["cache-from"], .["cache-to"], .tags)
        | .output = [{type: "image", push: "false", "oci-mediatypes": "true", "rewrite-timestamp": "true"}]
      )
    ' "$PIPELINE_TEMP/execution.json" > "$PIPELINE_TEMP/rebuild.json"
    (
      cd -- "$context"
      image_buildx bake --builder "$PIPELINE_BUILDER" \
        --file "$PIPELINE_TEMP/rebuild.json" --no-cache --metadata-file "$metadata" "$target" >&2
    )
    rebuilt="$(pipeline_metadata_digest "$target" "$metadata")"
    [[ "$digest" == "$rebuilt" ]] ||
      pipeline_die "Image $target digest changed from $digest to $rebuilt without cache (not reproducible)."
    rm -- "$metadata"
    return
  fi
  local archive="$PIPELINE_STAGE_DIRECTORY/.rebuild.oci.tar"
  jq --arg target "$target" --arg archive "$archive" '
    .target[$target] |= (del(.["cache-from"], .["cache-to"]) | .output[0].dest = $archive)
  ' "$PIPELINE_TEMP/execution.json" > "$PIPELINE_TEMP/rebuild.json"
  (
    cd -- "$context"
    image_buildx bake --builder "$PIPELINE_BUILDER" --allow "fs.write=$PIPELINE_STAGE_DIRECTORY" \
      --file "$PIPELINE_TEMP/rebuild.json" --no-cache --metadata-file "$metadata" "$target" >&2
  )
  rebuilt="$(pipeline_metadata_digest "$target" "$metadata")"
  pipeline_verify_archive "$target" "$archive" "$rebuilt" > /dev/null
  [[ "$digest" == "$rebuilt" ]] ||
    pipeline_die "Image $target digest changed from $digest to $rebuilt without cache (not reproducible)."
  rm -- "$archive" "$metadata"
}

function pipeline_build() {
  local target tag status mode source digest reference context repository metadata archive archive_sha children
  local cache_ref resolve_json import_digest import_completed progress bake_rc oracle_rc oracle_json scoped_auth alternate decoder=""
  local stage_ref stage_manifest stage_status stage_digest recipe_sha
  local -a destinations=() allow=() expected_imports=()
  if [[ "$PIPELINE_LAYER_CACHE_SET" == true || "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
    unset DOCKER_AUTH_CONFIG SSLKEYLOGFILE
    [[ -z "${KEROACK_LAYER_CACHE_CA:-}" ]] || export SSL_CERT_FILE="$KEROACK_LAYER_CACHE_CA"
  fi
  image_backend_client_version "$PIPELINE_TOOLS"
  cp -- "$PIPELINE_TEMP/plan.json" "$PIPELINE_TEMP/receipt.json"
  if [[ "$IMAGE_CONTAINER_CLIENT" == remote ]]; then
    if [[ "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
      jq '.export = {buildkit: null, staged: {}}' "$PIPELINE_TEMP/receipt.json" > "$PIPELINE_TEMP/updated.json"
      mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/receipt.json"
    else
      for target in "${PIPELINE_TARGETS[@]}"; do
        [[ "$PIPELINE_OUTPUT" != "$PIPELINE_EXPORT_DIRECTORY/$target.oci.tar" ]] ||
          pipeline_die "Output destination overlaps a selected archive."
      done
      PIPELINE_STAGE_DIRECTORY="$(mktemp -d "$PIPELINE_EXPORT_DIRECTORY/.keroack-stage.XXXXXX")"
    fi
  fi
  local check layers='[]'
  if [[ -n "$PIPELINE_LAYERS_FROM" && -n "$(git ls-tree "$PIPELINE_COMMIT" -- .keroack/ci.json)" ]]; then
    layers="$(
      pipeline_blob .keroack/ci.json | jq "${jq_binary[@]}" -r '.checks | keys[]' | while IFS= read -r check; do
        ! image_cache_valid_component "$check" ||
          printf '%s/%s:cache-v2-%s\n' "$PIPELINE_LAYERS_FROM" "$check" "$(sha256_text "$check:refs/heads/main")"
      done | jq -Rn '[inputs | {type: "registry", ref: .}]'
    )"
  fi
  for target in "${PIPELINE_TARGETS[@]}"; do
    BUILD_PATHS="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].build_paths[] | strings' "$PIPELINE_TEMP/plan.json")"
    IMAGE_SCOPED_INPUTS="$(jq "${jq_binary[@]}" -c --arg target "$target" '.images[$target].scoped_inputs // []' "$PIPELINE_TEMP/plan.json")"
    context="$PIPELINE_TEMP/context-$target"
    if [[ "$IMAGE_SCOPED_INPUTS" != '[]' ]]; then
      local parent checkout
      while IFS= read -r parent; do
        checkout="$(scoped_checkout "$parent")"
        if [[ -z "$checkout" && -z "$IMAGE_SCOPED_STORE" ]]; then
          IMAGE_SCOPED_STORE="$(scoped_action_store "$INFRA_ROOT" "$PIPELINE_COMMIT" "$PIPELINE_REF" "$PIPELINE_DESCRIPTOR" <<< "$PIPELINE_SCOPES")"
        fi
      done < <(scoped_jq -r 'map(.gitlink) | unique[]' <<< "$IMAGE_SCOPED_INPUTS")
      export_context "$context"
      pipeline_check_export "$context"
    fi
    tag="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].build_input' "$PIPELINE_TEMP/plan.json")"
    repository="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].repository' "$PIPELINE_TEMP/plan.json")"
    recipe_sha="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].recipe_sha256' "$PIPELINE_TEMP/plan.json")"
    stage_ref="" stage_manifest=""
    mode=local
    [[ "$PIPELINE_POLICY" != registry ]] || mode=remote
    # The remote archive client keeps no image to reuse; staged mode probes build-v2-<recipe_sha256>.
    status=status=missing
    if [[ "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
      stage_ref="$PIPELINE_STAGE_PREFIX/$target:build-v2-$recipe_sha"
      stage_manifest="$PIPELINE_TEMP/stage-manifest-$target.json"
      if [[ "$PIPELINE_VERIFY_REPRODUCIBILITY" != true ]]; then
        if [[ -z "$decoder" ]]; then
          decoder="$(image_cache_stage_decoder "$PIPELINE_CACHE_DECODER" "$PIPELINE_TEMP")" || exit 1
        fi
        resolve_json="$(image_cache_resolve "$decoder" --body-out "$stage_manifest" "$stage_ref")" || exit 1
        stage_status="$(jq "${jq_binary[@]}" -r '.status' <<< "$resolve_json")"
        if [[ "$stage_status" == resolved ]]; then
          stage_digest="$(jq "${jq_binary[@]}" -r '.digest' <<< "$resolve_json")"
          children="$(pipeline_verify_staged_manifest "$target" "$stage_manifest")"
          jq --arg target "$target" --arg ref "$stage_ref" --arg digest "$stage_digest" --argjson children "$children" '
            .export.staged[$target] = ({ref: $ref, digest: $digest}
              + if $children == null then {} else {children: $children} end)' \
            "$PIPELINE_TEMP/receipt.json" > "$PIPELINE_TEMP/updated.json"
          mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/receipt.json"
          status=status=staged
        elif [[ "$stage_status" != cold ]]; then
          pipeline_die "Stage probe did not return a recognized result."
        fi
      fi
    elif [[ "$IMAGE_CONTAINER_CLIENT" != remote ]]; then
      status="$(IMAGE="$tag" MODE="$mode" REMOTE_INSPECTOR=buildx bash "$PIPELINE_TOOLS/probe-image-availability.sh")"
    fi
    source=reused cache_ref="" import_digest="" import_completed=null
    if [[ "$status" == status=missing ]]; then
      source=built
      expected_imports=()
      if [[ "$PIPELINE_LAYER_CACHE_SET" == true ]]; then
        if [[ "$IMAGE_CONTAINER_CLIENT" == docker && -n "${DOCKER_CONFIG:-}" ]]; then
          scoped_auth="${BUILDX_CONFIG:-$DOCKER_CONFIG/buildx}/config/${PIPELINE_LAYER_CACHE%%/*}"
          for alternate in "$scoped_auth" "$scoped_auth"@*; do
            [[ ! -e "$alternate" && ! -L "$alternate" ]] ||
              pipeline_die "Buildx scoped auth for the layer-cache authority conflicts with DOCKER_CONFIG."
          done
        fi
        cache_ref="$(jq "${jq_binary[@]}" -r --arg target "$target" '.images[$target].layer_cache.export_ref' "$PIPELINE_TEMP/plan.json")"
        if [[ -z "$decoder" ]]; then
          decoder="$(image_cache_stage_decoder "$PIPELINE_CACHE_DECODER" "$PIPELINE_TEMP")" || exit 1
        fi
        resolve_json="$(image_cache_resolve "$decoder" "$cache_ref")" || exit 1
        import_digest="$(jq "${jq_binary[@]}" -r '.digest // ""' <<< "$resolve_json")"
        if [[ -n "$import_digest" ]]; then
          expected_imports=("${cache_ref%:*}@$import_digest")
          import_completed=true
        else
          import_completed=false
        fi
      fi
      if [[ "$IMAGE_SCOPED_INPUTS" == '[]' ]]; then
        export_context "$context"
        pipeline_check_export "$context"
      fi
      find "$context" -depth -exec touch -h -d @0 -- {} +
      pipeline_builder
      case "$IMAGE_CONTAINER_CLIENT" in
        docker) archive="" ;;
        nerdctl) archive="$PIPELINE_TEMP/image-$target.tar" ;;
        remote)
          if [[ "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
            archive=""
          else
            archive="$PIPELINE_STAGE_DIRECTORY/$target.oci.tar"
          fi
          ;;
      esac
      allow=()
      if [[ -n "$archive" ]]; then allow=(--allow "fs.write=${archive%/*}"); fi
      local cargo_jobs="" dual_target=false
      if jq -e --arg target "$target" '.images[$target] | has("platforms")' "$PIPELINE_TEMP/plan.json" > /dev/null; then
        dual_target=true
      fi
      if [[ "$dual_target" == true ]]; then
        if [[ -n "${KEROACK_CARGO_BUILD_JOBS_DUAL:-}" ]]; then
          cargo_jobs="$KEROACK_CARGO_BUILD_JOBS_DUAL"
        elif [[ -n "${KEROACK_CARGO_BUILD_JOBS:-}" ]]; then
          [[ "$KEROACK_CARGO_BUILD_JOBS" =~ ^[1-9][0-9]*$ ]] ||
            pipeline_die "KEROACK_CARGO_BUILD_JOBS must be a positive integer."
          cargo_jobs=1
        fi
      elif [[ -n "${KEROACK_CARGO_BUILD_JOBS:-}" ]]; then
        cargo_jobs="$KEROACK_CARGO_BUILD_JOBS"
      fi
      [[ -z "$cargo_jobs" || "$cargo_jobs" =~ ^[1-9][0-9]*$ ]] ||
        pipeline_die "CARGO_BUILD_JOBS override must be a positive integer."
      jq --arg target "$target" --arg root "$context" --arg tag "$tag" --arg archive "$archive" \
        --arg stage_ref "$stage_ref" \
        --arg cache_mode "$([[ "$PIPELINE_LAYER_CACHE_SET" == true ]] && echo explicit || echo "$PIPELINE_POLICY")" \
        --arg from "${expected_imports[0]:-}" --arg to "$cache_ref" \
        --arg current "$repository:cache-v2-$(sha256_text "$target:$PIPELINE_REF")" \
        --arg main "$repository:cache-v2-$(sha256_text "$target:refs/heads/main")" \
        --arg cargo_jobs "$cargo_jobs" --argjson layers "$layers" \
        --argjson push "$PIPELINE_PUBLISH" '
        .images[$target].recipe |
        .context = ($root + "/" + .context) |
        .dockerfile = ($root + "/" + .dockerfile) |
        .contexts |= with_entries(.value = ($root + "/" + .value)) |
        (if $cargo_jobs == "" then . else .args = ((.args // {}) + {CARGO_BUILD_JOBS: $cargo_jobs}) end) |
        (if $stage_ref == "" then
          .tags = [$tag] |
          (if $archive == "" then . else .output[0].dest = $archive end)
        else
          del(.tags) |
          .output[0].name = $stage_ref
        end) |
        (if $cache_mode == "explicit" then
          (if $from == "" then del(.["cache-from"]) else .["cache-from"] = [{type:"registry", ref:$from}] end) |
          .["cache-to"] = [{type:"registry", ref:$to, mode:"max", compression:"zstd", "oci-mediatypes":"true", "force-compression":"true"}]
        elif $cache_mode == "registry" then
          .["cache-from"] = ([$current, $main] | unique | map({type:"registry", ref:.})) |
          .["cache-to"] = (if $push then [{type:"registry", ref:$current, mode:"max", compression:"zstd", "oci-mediatypes":"true", "force-compression":"true"}] else [] end)
        elif $layers == [] then . else .["cache-from"] = $layers end) |
        {target: {($target): .}}
      ' "$PIPELINE_TEMP/plan.json" > "$PIPELINE_TEMP/execution.json"
      metadata="$PIPELINE_TEMP/metadata-$target.json"
      if [[ "$PIPELINE_LAYER_CACHE_SET" == true ]]; then
        progress="$PIPELINE_TEMP/progress-$target.log"
        bake_rc=0 oracle_rc=0
        (
          cd -- "$context"
          PROGRESS_NO_TRUNC=1 image_buildx bake --builder "$PIPELINE_BUILDER" "${allow[@]}" \
            --file "$PIPELINE_TEMP/execution.json" --progress=plain --metadata-file "$metadata" "$target"
        ) > "$progress" 2>&1 || bake_rc=$?
        cat -- "$progress" >&2
        oracle_json="$(image_cache_check_progress "$progress" "$bake_rc" "${expected_imports[@]}")" || oracle_rc=$?
        ((bake_rc == 0)) || exit "$bake_rc"
        ((oracle_rc == 0)) || pipeline_die "Layer cache verification failed for $target ($(jq -r .reason <<< "$oracle_json"))."
      else
        (
          cd -- "$context"
          image_buildx bake --builder "$PIPELINE_BUILDER" "${allow[@]}" --file "$PIPELINE_TEMP/execution.json" \
            --metadata-file "$metadata" "$target" >&2
        )
      fi
      digest="$(pipeline_metadata_digest "$target" "$metadata")"
      if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl ]]; then
        image_client load --platform linux/amd64 --input "$archive" >&2
        image_client image inspect "$tag" > /dev/null
      elif [[ "$IMAGE_CONTAINER_CLIENT" == remote && "$PIPELINE_STAGE_PREFIX_SET" == true ]]; then
        if [[ -z "$decoder" ]]; then
          decoder="$(image_cache_stage_decoder "$PIPELINE_CACHE_DECODER" "$PIPELINE_TEMP")" || exit 1
        fi
        rm -f -- "$stage_manifest"
        resolve_json="$(image_cache_resolve "$decoder" --body-out "$stage_manifest" "$stage_ref")" || exit 1
        stage_status="$(jq "${jq_binary[@]}" -r '.status' <<< "$resolve_json")"
        [[ "$stage_status" == resolved ]] ||
          pipeline_die "Staged image $target was not found at $stage_ref after push."
        stage_digest="$(jq "${jq_binary[@]}" -r '.digest' <<< "$resolve_json")"
        [[ "$stage_digest" == "$digest" ]] ||
          pipeline_die "Staged image $target manifest digest ($stage_digest) does not match Buildx digest ($digest)."
        children="$(pipeline_verify_staged_manifest "$target" "$stage_manifest")"
        if [[ "$PIPELINE_VERIFY_REPRODUCIBILITY" == true ]]; then
          pipeline_verify_reproducibility "$target" "$context" "$digest"
        fi
        jq --arg target "$target" --arg buildkit "$PIPELINE_REMOTE_BUILDKIT" --arg ref "$stage_ref" \
          --arg digest "$digest" --argjson children "$children" '
          .export.buildkit = $buildkit | .export.staged[$target] = ({ref: $ref, digest: $digest}
            + if $children == null then {} else {children: $children} end)' \
          "$PIPELINE_TEMP/receipt.json" > "$PIPELINE_TEMP/updated.json"
        mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/receipt.json"
      elif [[ "$IMAGE_CONTAINER_CLIENT" == remote ]]; then
        children="$(pipeline_verify_archive "$target" "$archive" "$digest")"
        if [[ "$PIPELINE_VERIFY_REPRODUCIBILITY" == true ]]; then
          pipeline_verify_reproducibility "$target" "$context" "$digest"
        fi
        archive_sha="$(image_cache_sha256 "$archive")" || pipeline_die "Image $target archive checksum failed."
        jq --arg target "$target" --arg buildkit "$PIPELINE_REMOTE_BUILDKIT" --arg digest "$digest" \
          --arg sha256 "$archive_sha" --argjson children "$children" '
          .export.buildkit = $buildkit | .export.archives[$target] = ({digest: $digest, sha256: $sha256}
            + if $children == null then {} else {children: $children} end)' \
          "$PIPELINE_TEMP/receipt.json" > "$PIPELINE_TEMP/updated.json"
        mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/receipt.json"
      fi
    elif [[ "$status" == status=staged ]]; then
      :
    elif [[ "$status" == status=available ]]; then
      [[ "$PIPELINE_POLICY" != registry ]] || image_pull "$tag" >&2
    else
      pipeline_die "Image probe did not return a recognized result."
    fi
    digest="" reference=""
    if [[ "$PIPELINE_PUBLISH" == true ]]; then
      mapfile -t destinations < <(jq -br --arg target "$target" \
        '.images[$target].refs | .version, .branch, .full_commit, .build_input' "$PIPELINE_TEMP/plan.json")
      SOURCE="$tag" DESTINATIONS="$(printf '%s\n' "${destinations[@]}")" PUSH=true \
        bash "$PIPELINE_TOOLS/publish-image.sh" >&2
      digest="$(image_buildx imagetools inspect "$tag" --format '{{.Manifest.Digest}}')"
      [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] || pipeline_die "Registry did not return an image manifest digest."
      reference="$repository@$digest"
      image_buildx imagetools inspect "$reference" > /dev/null
    fi
    jq --arg target "$target" --arg source "$source" --arg digest "$digest" \
      --arg reference "$reference" --argjson published "$PIPELINE_PUBLISH" \
      --arg cache_digest "$import_digest" --argjson cache_completed "$import_completed" '
      .images[$target] |= (del(.recipe, .refs, .build_paths) +
        {source:$source, published:$published,
         digest:(if $digest == "" then null else $digest end),
         reference:(if $reference == "" then null else $reference end)} +
        (if has("layer_cache") then {layer_cache: (.layer_cache + {import_digest:(if $cache_digest == "" then null else $cache_digest end), import_completed:$cache_completed})} else {} end))
      ' "$PIPELINE_TEMP/receipt.json" > "$PIPELINE_TEMP/updated.json"
    mv -- "$PIPELINE_TEMP/updated.json" "$PIPELINE_TEMP/receipt.json"
  done
  if [[ "$IMAGE_CONTAINER_CLIENT" == remote && "$PIPELINE_STAGE_PREFIX_SET" == false ]]; then
    for target in "${PIPELINE_TARGETS[@]}"; do
      PIPELINE_EXPOSED_ARCHIVES+=("$PIPELINE_EXPORT_DIRECTORY/$target.oci.tar")
      mv -nT -- "$PIPELINE_STAGE_DIRECTORY/$target.oci.tar" "$PIPELINE_EXPORT_DIRECTORY/$target.oci.tar"
      [[ -f "$PIPELINE_EXPORT_DIRECTORY/$target.oci.tar" && ! -e "$PIPELINE_STAGE_DIRECTORY/$target.oci.tar" ]] ||
        pipeline_die "Could not expose verified archive for $target."
    done
  fi
  pipeline_output "$PIPELINE_TEMP/receipt.json"
}

function main() {
  local action="${1:-}"
  case "$action" in
    -h | --help | help)
      printf '%s\n' 'Usage: build-images.sh preflight|plan|build --repository-root PATH [--git-ref REF] [--descriptor PATH] [--commit-oid OID] [--target NAME] [--policy local|registry] [--publish true|false] [--builder NAME] [--output PATH] [--layer-cache REPOSITORY_PREFIX]' \
        'Exported source: --source-commit FULL_OID --source-date-epoch SECONDS (both required; caller proves source/input equality)' \
        'Explicit cache: --layer-cache REPOSITORY_PREFIX [--cache-decoder ABSOLUTE_PATH] (requires --git-ref refs/heads/main; plan needs no credential)' \
        'Staged remote: --stage-prefix REPOSITORY_PREFIX (requires --container-client remote --git-ref refs/heads/main; mutually exclusive with --export-directory)' \
        'Staged remote: --layers-from REPOSITORY_PREFIX reads, and never writes, the layers the checks of .keroack/ci.json left at PREFIX/CHECK' \
        'Remote build: --verify-reproducibility repeats each solve without cache and requires matching OCI digests.' \
        'Backend: --container-client docker|nerdctl|remote --containerd-address SOCKET --containerd-namespace NAME --nerdctl-snapshotter NAME --builder-state-root PATH --buildx-binary PATH --buildkit-host ADDRESS --export-directory PATH' \
        'preflight is nerdctl-only. plan/build require --git-ref. nerdctl preflight/build require an explicit --builder identifying a running, pinned, owned BuildKit container with verified cache/socket mounts.'
      return
      ;;
    preflight | plan | build) shift ;;
    *) pipeline_die "Expected preflight, plan or build; use --help." ;;
  esac
  pipeline_arguments "$@"
  [[ "$action" != preflight || "$PIPELINE_LAYER_CACHE_SET" == false ]] ||
    pipeline_die "--layer-cache is not supported for preflight."
  [[ "$action" != preflight || "$PIPELINE_STAGE_PREFIX_SET" == false ]] ||
    pipeline_die "--stage-prefix is not supported for preflight."
  if [[ -n "$PIPELINE_SOURCE_COMMIT" || -n "$PIPELINE_SOURCE_EPOCH" ]]; then
    [[ "$action" != preflight && "$PIPELINE_SOURCE_COMMIT" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ &&
      "$PIPELINE_SOURCE_COMMIT" =~ [1-9a-f] && "$PIPELINE_SOURCE_EPOCH" =~ ^(0|[1-9][0-9]{0,9})$ ]] ||
      pipeline_die "Explicit owning source requires a full nonzero commit and canonical Unix seconds (up to 10 digits), for plan/build."
  fi
  image_backend_validate build
  [[ "$PIPELINE_VERIFY_REPRODUCIBILITY" == false || ("$action" == build && "$IMAGE_CONTAINER_CLIENT" == remote) ]] ||
    pipeline_die "--verify-reproducibility requires a remote build."
  if [[ "$IMAGE_CONTAINER_CLIENT" != remote ]]; then
    [[ -z "$IMAGE_BUILDKIT_HOST" && -z "$PIPELINE_EXPORT_DIRECTORY" ]] ||
      pipeline_die "--buildkit-host and --export-directory are for the remote client alone."
    [[ "$PIPELINE_STAGE_PREFIX_SET" == false ]] ||
      pipeline_die "--stage-prefix is for the remote client alone."
  else
    [[ "$PIPELINE_POLICY" == local && "$PIPELINE_PUBLISH" == false ]] ||
      pipeline_die "The remote client exports archives and publishes nothing: build with --policy local."
    [[ -z "$PIPELINE_BUILDER" ]] || pipeline_die "The remote client names its daemon with --buildkit-host, not --builder."
    [[ "$PIPELINE_STAGE_PREFIX_SET" == false || -z "$PIPELINE_EXPORT_DIRECTORY" ]] ||
      pipeline_die "--stage-prefix and --export-directory are mutually exclusive."
  fi
  if [[ "$IMAGE_CONTAINER_CLIENT" == remote && "$action" == build ]]; then
    [[ "$IMAGE_BUILDKIT_HOST" =~ ^(tcp|unix)://[^[:space:][:cntrl:]]+$ ]] ||
      pipeline_die "--buildkit-host must name the runner's BuildKit daemon as tcp://HOST:PORT or unix:///PATH."
    if [[ "$PIPELINE_STAGE_PREFIX_SET" == false ]]; then
      if ! (image_backend_path "$PIPELINE_EXPORT_DIRECTORY") 2> /dev/null || [[ ! -d "$PIPELINE_EXPORT_DIRECTORY" ||
        ! -O "$PIPELINE_EXPORT_DIRECTORY" || ! -w "$PIPELINE_EXPORT_DIRECTORY" || -n "$(ls -A -- "$PIPELINE_EXPORT_DIRECTORY")" ]]; then
        pipeline_die "--export-directory must be an existing empty directory the caller owns, named by its canonical absolute path."
      fi
    fi
  fi
  if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl && "$action" != plan ]]; then
    [[ "$PIPELINE_BUILDER" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ && "$PIPELINE_BUILDER" != . && "$PIPELINE_BUILDER" != .. ]] ||
      pipeline_die "nerdctl builds require an explicit --builder name."
  fi
  if [[ "$action" == preflight ]]; then
    [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl ]] || pipeline_die "preflight is supported only for nerdctl."
    if [[ "$IMAGE_CONTAINER_CLIENT" == nerdctl ]]; then
      [[ -d "$PIPELINE_ROOT" ]] || pipeline_die "--repository-root must identify an existing directory."
      PIPELINE_ROOT="$(cd -- "$PIPELINE_ROOT" && pwd -P)"
      IMAGE_FRONTEND_STATE="$IMAGE_BUILDER_STATE_ROOT"
      export IMAGE_FRONTEND_STATE
      image_backend_version "$PIPELINE_TOOLS"
      image_backend_client_version "$PIPELINE_TOOLS"
      pipeline_nerdctl_builder preflight
    fi
    return 0
  fi
  pipeline_initialize
  pipeline_plan
  if [[ "$action" == plan ]]; then
    pipeline_output "$PIPELINE_TEMP/plan.json"
  else
    pipeline_build
  fi
}

main "$@"

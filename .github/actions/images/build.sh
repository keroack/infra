#!/bin/bash
# Native gap: Composite Actions do not validate portable build receipts, bind private layer-cache credentials, or retain output paths.

set -euo pipefail

function die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

estate_job=false
descriptor=.keroack/images.json
buildx=/usr/local/lib/docker/cli-plugins/docker-buildx
if [[ "${1:-}" == --estate-job && $# == 1 ]]; then
  estate_job=true
  [[ "${GITHUB_REPOSITORY:-}" == keroack/infra && "${GITHUB_JOB:-}" == build &&
    "${GITHUB_EVENT_NAME:-}" == workflow_dispatch && "${GITHUB_REF:-}" == refs/heads/main &&
    "${GITHUB_WORKFLOW_REF:-}" == keroack/infra/.github/workflows/job-image.yaml@refs/heads/main &&
    "${ACT:-}" != true ]] || die 'The estate job requires the Infra main manual producer.'
  [[ "${RUNNER_OS:-}" == Linux && "${RUNNER_ARCH:-}" == X64 && "$(uname -sm)" == 'Linux x86_64' ]] ||
    die 'The estate job requires Linux x86-64.'
  ((BASH_VERSINFO[0] >= 5)) || die 'Bash 5 or newer is required.'
  for tool in awk bash cat chmod cp curl cut date dirname env find git head install jq ls mkdir mktemp mv realpath rm sed sha256sum sort stat tar touch tr truncate wc; do
    command -v "$tool" > /dev/null || die "The estate job requires $tool."
  done
  [[ "$(tar --version)" == *'GNU tar'* ]] || die 'The estate job requires GNU tar.'
  GITHUB_ACTION_PATH="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
  root="$(cd -- "$GITHUB_ACTION_PATH/../../.." && pwd -P)"
  [[ "$root" == "$(cd -- "${GITHUB_WORKSPACE:?}" && pwd -P)" ]] || die 'Expected the Infra workflow checkout.'
  GITHUB_WORKSPACE="$root"
  # shellcheck source=tools/internal/lib/lib.sh
  source "$root/tools/internal/lib/lib.sh"
  scrub_ambient_git_environment
  trust_git_directory "$root"
  checkout=(git -C "$root")
  COMMIT_OID="${GITHUB_SHA:-}"
  [[ "$COMMIT_OID" =~ ^[0-9a-f]{40}$ && "$COMMIT_OID" == "$("${checkout[@]}" rev-parse --verify 'HEAD^{commit}')" &&
  "$root" == "$("${checkout[@]}" rev-parse --show-toplevel)" ]] || die 'The dispatch SHA must equal checkout HEAD.'
  CLIENT=remote GIT_REF="$GITHUB_REF" LOCAL_REPOSITORY="" TARGETS=""

  bake=tools/cmd/images/job.bake.json
  dockerfile=tools/cmd/images/job/Dockerfile
  catalog=provision/catalog.json
  destination="${KEROACK_ESTATE_JOB_REPOSITORY:-ghcr.io/keroack/job}"
  controls=("$descriptor" "$bake" "$dockerfile" "$catalog" tools/internal/images/toolchain.json)
  for file in "${controls[@]}"; do
    record="$("${checkout[@]}" ls-tree "$COMMIT_OID" -- "$file")"
    [[ "$record" == 100644\ * || "$record" == 100755\ * ]] &&
      [[ -f "$root/$file" && "$(realpath -e -- "$root/$file")" == "$root/$file" &&
      "$("${checkout[@]}" hash-object --no-filters -- "$file")" == "$("${checkout[@]}" rev-parse "$COMMIT_OID:$file")" ]] ||
      die "Expected a committed, unchanged regular file: $file"
  done
  snapshot_epoch="$(TZ=UTC0 jq -ser '
    select(length == 1) | .[0].apt_snapshot
    | select(type == "string" and test("\\A[0-9]{8}T[0-9]{6}Z\\z"))
    | . as $snapshot | strptime("%Y%m%dT%H%M%SZ") | mktime
    | select(strftime("%Y%m%dT%H%M%SZ") == $snapshot)
  ' "$root/$catalog")" || die 'The catalog must name a valid UTC APT snapshot.'
  now="$(date -u +%s)"
  ((now - snapshot_epoch >= 7 * 24 * 60 * 60)) || die 'The estate APT snapshot must be at least seven days old.'
  jq -se --arg bake "$bake" --arg destination "$destination" '
    length == 1 and (.[0] | .bake_file == $bake and (.images | keys) == ["job"]
      and .images.job.repository == $destination and (.images.job.platforms | sort) == ["linux/amd64", "linux/arm64"])
  ' <<< "$("${checkout[@]}" cat-file blob "$COMMIT_OID:$descriptor")" > /dev/null ||
    die "The estate descriptor must declare only the job image for $destination."
  if ! jq -se --arg dockerfile "$dockerfile" '
    length == 1 and (.[0].target | keys == ["job"] and
      (.job | (.context // ".") == "." and .dockerfile == $dockerfile and .target == "job"))
  ' "$root/$bake" > /dev/null ||
    ! awk 'toupper($1) == "FROM" { job = (toupper($(NF-1)) == "AS" && $NF == "job") } END { exit !job }' "$root/$dockerfile"; then
    die 'The estate Bake file must select only the generated Dockerfile and its final job stage.'
  fi
  bash "$root/provision/packages.sh" project job-image --check
fi

arguments=(
  build --repository-root "${GITHUB_WORKSPACE:?}" --descriptor "$descriptor"
  --commit-oid "$COMMIT_OID" --git-ref "$GIT_REF" --policy local --publish false
  --container-client "$CLIENT"
)
case "${KEROACK_VERIFY_REPRODUCIBILITY:-false}" in
  true) arguments+=(--verify-reproducibility) ;;
  false) ;;
  *) die 'verify-reproducibility must be true or false.' ;;
esac
receipt="" auth_dir="" tool_dir="" copy_stage="" index_file="" succeeded=false
output_size="" output_missing=false appended=false
declare -a archives=() selected_targets=()
function cleanup() {
  local rc=$?
  trap '' HUP INT TERM
  if [[ "$succeeded" == true || ("$appended" == true && -n "$copy_stage" && ! -e "$copy_stage") ]]; then
    succeeded=true rc=0
  fi
  [[ -z "$auth_dir" ]] || rm -rf -- "$auth_dir" || rc=1
  [[ -z "$tool_dir" ]] || rm -rf -- "$tool_dir" || rc=1
  [[ -z "$copy_stage" ]] || rm -f -- "$copy_stage" || rc=1
  [[ -z "$index_file" ]] || rm -f -- "$index_file" || rc=1
  if [[ "$succeeded" != true ]]; then
    if [[ "$output_missing" == true ]]; then
      rm -f -- "$GITHUB_OUTPUT" || rc=1
    elif [[ -n "$output_size" ]]; then
      truncate -s "$output_size" -- "$GITHUB_OUTPUT" || rc=1
    fi
    [[ -z "$receipt" ]] || rm -f -- "$receipt" || rc=1
    if ((${#archives[@]})); then
      rm -f -- "${archives[@]}" || rc=1
    fi
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

[[ "$RUNNER_TEMP" != *[$'\r\n']* ]] || die 'Runner output paths cannot contain CR or LF.'
[[ ! -L "$GITHUB_OUTPUT" && (! -e "$GITHUB_OUTPUT" || -f "$GITHUB_OUTPUT") ]] ||
  die 'GITHUB_OUTPUT must name a regular command file.'

declare -a cli_env=()
cache_project="${KEROACK_LAYER_CACHE_PROJECT:-}"
cache_authfile="${KEROACK_LAYER_CACHE_AUTHFILE:-}"
cache_ca="${KEROACK_LAYER_CACHE_CA:-}"
stage_project="${KEROACK_IMAGE_STAGE_PROJECT:-}"
staged_mode=false
if [[ "$estate_job" == true ]]; then
  [[ -n "$cache_project" && -n "$cache_authfile" && -n "$cache_ca" ]] ||
    die 'The estate job requires its projected layer-cache project, authfile and CA.'
elif [[ -n "$stage_project" ]]; then
  staged_mode=true
fi
if [[ "$staged_mode" == true || -n "$cache_project" || -n "$cache_authfile" || -n "$cache_ca" ]]; then
  if [[ "$staged_mode" == true ]]; then
    [[ "$CLIENT" == remote && "${ACT:-}" != true && "$GIT_REF" == refs/heads/main &&
      ("${GITHUB_EVENT_NAME:-}" == push || "${GITHUB_EVENT_NAME:-}" == workflow_dispatch || "${GITHUB_EVENT_NAME:-}" == workflow_run) ]] ||
      die 'Staged image transport requires remote non-act main push, workflow_dispatch, or workflow_run.'
    [[ -n "$cache_authfile" && -n "$cache_ca" ]] ||
      die 'KEROACK_IMAGE_STAGE_PROJECT requires KEROACK_LAYER_CACHE_AUTHFILE and KEROACK_LAYER_CACHE_CA.'
    # shellcheck source=tools/internal/images/layer-cache.sh
    source "$GITHUB_ACTION_PATH/../../../tools/internal/images/layer-cache.sh"
    image_cache_validate_prefix "$stage_project" ||
      die 'Invalid KEROACK_IMAGE_STAGE_PROJECT repository prefix.'
  else
    [[ -n "$cache_project" && -n "$cache_authfile" ]] ||
      die 'KEROACK_LAYER_CACHE_PROJECT and KEROACK_LAYER_CACHE_AUTHFILE must be set together.'
    [[ "$CLIENT" == remote && "${ACT:-}" != true && "$GIT_REF" == refs/heads/main &&
      ("${GITHUB_EVENT_NAME:-}" == push || "${GITHUB_EVENT_NAME:-}" == workflow_dispatch || "${GITHUB_EVENT_NAME:-}" == workflow_run) ]] ||
      die 'Explicit layer caching requires remote non-act main push, workflow_dispatch, or workflow_run.'
  fi
  repo_lower="${GITHUB_REPOSITORY:-}"
  repo_lower="${repo_lower,,}"
  owner="${repo_lower%%/*}"
  [[ "$repo_lower" =~ ^[a-z0-9]+(-[a-z0-9]+)*/[a-z0-9._-]+$ && ${#owner} -le 39 &&
    "${repo_lower#*/}" != . && "${repo_lower#*/}" != .. ]] ||
    die 'GITHUB_REPOSITORY must be a canonical owner/repository identity.'
  [[ -f "$cache_authfile" && -r "$cache_authfile" ]] ||
    die 'KEROACK_LAYER_CACHE_AUTHFILE must name a readable credential file.'
  [[ -n "$cache_ca" && -f "$cache_ca" && -r "$cache_ca" ]] ||
    die 'KEROACK_LAYER_CACHE_CA must name a readable CA-bundle file.'
  auth_dir="$(mktemp -d "$RUNNER_TEMP/.keroack-layer-cache.XXXXXX")"
  chmod 700 -- "$auth_dir"
  (umask 077 && install -m 0600 -- "$cache_authfile" "$auth_dir/config.json")
  [[ -z "$cache_project" ]] || arguments+=(--layer-cache "$cache_project/$repo_lower")
  [[ "$staged_mode" != true ]] || arguments+=(--stage-prefix "$stage_project/$repo_lower")
  cli_env=(-u DOCKER_AUTH_CONFIG -u KEROACK_LAYER_CACHE_AUTHFILE
    "DOCKER_CONFIG=$auth_dir" "KEROACK_LAYER_CACHE_CA=$cache_ca")
fi

if [[ "$estate_job" == true ]]; then
  artifact="$(jq -ser '
    select(length == 1) | [.[0].artifacts[] | select(.id == "buildx-linux-x64")]
    | select(length == 1) | .[0] | select(.kind == "executable" and .platform == "linux-x64")
    | select(.url | strings | test("\\Ahttps://[^[:space:][:cntrl:]]+\\z"))
    | select(.size | numbers | . > 0 and floor == .)
    | select(.sha256 | strings | test("\\A[0-9a-f]{64}\\z")) | [.url, .size, .sha256] | @tsv
  ' "$root/$catalog")" || die 'The catalog must identify one Linux x64 Buildx executable.'
  IFS=$'\t' read -r url size checksum <<< "$artifact"
  tool_dir="$(mktemp -d "$RUNNER_TEMP/.keroack-buildx.XXXXXX")"
  buildx="$tool_dir/buildx"
  env -u SSLKEYLOGFILE -u DOCKER_CONFIG -u DOCKER_AUTH_CONFIG -u KEROACK_LAYER_CACHE_AUTHFILE \
    curl --disable --fail --silent --show-error --location \
    --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 120 --max-filesize "$size" \
    --output "$buildx" "$url" || die 'Could not download the catalog Buildx executable.'
  if [[ "$(stat -c %s -- "$buildx")" != "$size" ]] ||
    ! sha256sum --check --status <(printf '%s  -\n' "$checksum") < "$buildx"; then
    die 'The catalog Buildx size or checksum does not match.'
  fi
  chmod 0700 -- "$buildx"
fi

explicit_targets=false
if [[ -n "${TARGETS:-}" && -n "${TARGETS//[[:space:]]/}" ]]; then
  explicit_targets=true
fi
if [[ "$CLIENT" == remote ]]; then
  if [[ "$estate_job" != true ]]; then
    # shellcheck source=tools/internal/lib/lib.sh
    source "$GITHUB_ACTION_PATH/../../../tools/internal/lib/lib.sh"
    scrub_ambient_git_environment
    workspace_root="$(cd -- "$GITHUB_WORKSPACE" && pwd -P)"
    trust_git_directory "$workspace_root"
    if [[ "$GITHUB_WORKSPACE" == /* && "$GITHUB_WORKSPACE" != "$workspace_root" ]]; then
      trust_git_directory "$GITHUB_WORKSPACE"
    fi
  fi
  # The consumer stub's runner image supplies Buildx. Both callers use the runner's daemon.
  # shellcheck source=tools/internal/images/scoped.sh
  source "$GITHUB_ACTION_PATH/../../../tools/internal/images/scoped.sh"
  committed="$(image_commit_blob "$GITHUB_WORKSPACE" "$COMMIT_OID" "$descriptor")"
  # jq 1.6 lacks -b. Use it when available to keep native Windows output in LF.
  jq_binary=()
  if jq -bn empty > /dev/null 2>&1; then jq_binary=(-b); fi
  resolved_targets="$(image_resolve_targets "$committed" "${TARGETS:-}")"
  mapfile -t selected_targets <<< "$resolved_targets"
  ((${#selected_targets[@]} > 0)) || die 'The remote Action requires at least one declared image.'
  if [[ "$estate_job" == true && ("${#selected_targets[@]}" != 1 || "${selected_targets[0]}" != job) ]]; then
    die 'The estate job requires the single job target.'
  fi
  directory="$RUNNER_TEMP/keroack-images"
  mkdir -m 0700 -- "$directory"
  receipt="$directory/images-receipt.json"
  for target in "${selected_targets[@]}"; do
    if [[ "$staged_mode" != true ]]; then
      archives+=("$directory/$target.oci.tar")
    fi
    if [[ "$explicit_targets" == true ]]; then
      arguments+=(--target "$target")
    fi
  done
  if [[ "$staged_mode" == true ]]; then
    arguments+=(--buildkit-host "${BUILDKIT_HOST:-}" --buildx-binary "$buildx")
  else
    arguments+=(--buildkit-host "${BUILDKIT_HOST:-}" --export-directory "$directory"
      --buildx-binary "$buildx")
  fi
else
  if [[ "$explicit_targets" == true ]]; then
    [[ "$TARGETS" != *[$'\r\n']* ]] || die 'targets cannot contain CR or LF.'
    declare -a requested_targets=()
    declare -A seen_targets=()
    read -r -a requested_targets <<< "$TARGETS"
    for target in "${requested_targets[@]}"; do
      [[ "$target" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$ ]] || die "invalid image target: $target"
      [[ -z "${seen_targets[$target]+x}" ]] || die "duplicate image target: $target"
      seen_targets["$target"]=1
    done
    resolved_targets="$(jq -rn '$ARGS.positional | sort[]' --args -- "${!seen_targets[@]}")"
    mapfile -t selected_targets <<< "$resolved_targets"
    for target in "${selected_targets[@]}"; do
      arguments+=(--target "$target")
    done
  fi
  receipt="$(mktemp "$RUNNER_TEMP/keroack-images.XXXXXX.json")"
fi
[[ -z "${LOCAL_REPOSITORY:-}" ]] || arguments+=(--local-repository "$LOCAL_REPOSITORY")
env "${cli_env[@]}" \
  bash "$GITHUB_ACTION_PATH/../../../tools/cmd/images/build.sh" "${arguments[@]}" --output "$receipt"
[[ -f "$receipt" && ! -L "$receipt" ]] || die 'The CLI did not leave a regular receipt.'
jq -se 'length == 1 and (.[0] | type == "object" and .schema == 1 and (.images | type == "object"))' \
  "$receipt" > /dev/null
record="receipt=$receipt"
if [[ "$CLIENT" == remote ]]; then
  targets_json="$(jq "${jq_binary[@]}" -cn '$ARGS.positional' --args -- "${selected_targets[@]}")"
  if [[ "$staged_mode" == true ]]; then
    stage_prefix="$stage_project/$repo_lower"
    jq "${jq_binary[@]}" -e --argjson targets "$targets_json" '
      (.images | keys) == $targets and (.export.staged | keys) == $targets and
      (.export | has("archives") | not) and
      (if any(.images[]; .source == "built") then
         (.export.buildkit | type == "string" and test("^v[0-9]+[.][0-9]+[.][0-9]+"))
       else
         (.export.buildkit == null or (.export.buildkit | type == "string" and test("^v[0-9]+[.][0-9]+[.][0-9]+")))
       end)
    ' "$receipt" > /dev/null || die 'The receipt must name every selected staged image.'
    for target in "${selected_targets[@]}"; do
      dual="$(jq -r --arg target "$target" '.images[$target] | has("platforms")' <<< "$committed")"
      repository="$(jq -er --arg target "$target" '.images[$target].repository' <<< "$committed")"
      jq "${jq_binary[@]}" -e --arg target "$target" --arg repository "$repository" \
        --arg commit "$COMMIT_OID" --arg ref "$GIT_REF" --arg stage_prefix "$stage_prefix" \
        --argjson dual "$dual" '
        def digest: type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
        .schema == 1 and .source_commit == $commit and .git_ref == $ref and
        (.images[$target] | .repository == $repository and .container_client == "remote" and
          (.source == "built" or .source == "reused") and .published == false and
          has("digest") and .digest == null and has("reference") and .reference == null and
          (.recipe_sha256 | type == "string" and test("\\A[0-9a-f]{64}\\z")) and
          (if $dual then (has("platform") | not) and .platforms == ["linux/amd64", "linux/arm64"]
           else (has("platforms") | not) and .platform == "linux/amd64" end)) and
        (.export.staged[$target] as $s |
          $s.ref == ($stage_prefix + "/" + $target + ":build-v2-" + .images[$target].recipe_sha256) and
          ($s.digest | digest) and
          (if $dual then
             ($s | keys == ["children", "digest", "ref"]) and
             ($s.children | type == "object" and keys == ["linux/amd64", "linux/arm64"] and
               all(.[]; digest) and ([.[]] | unique | length) == 2)
           else
             ($s | keys == ["digest", "ref"])
           end))
      ' "$receipt" > /dev/null || die "The staged receipt is invalid for $target."
    done
    record+=$'\n'"archive="
    record+=$'\n'"archives={}"
  else
    jq "${jq_binary[@]}" -e --argjson targets "$targets_json" '
      (.images | keys) == $targets and (.export.archives | keys) == $targets
    ' "$receipt" > /dev/null || die 'The receipt must name every selected archive.'
    declare -a archive_pairs=()
    for target in "${selected_targets[@]}"; do
      archive="$directory/$target.oci.tar"
      archive_hash="$(jq "${jq_binary[@]}" -er --arg target "$target" '
        .export.archives[$target].sha256 | select(type == "string" and test("\\A[0-9a-f]{64}\\z"))
      ' "$receipt")" || die "The receipt must name the declared archive and its checksum for $target."
      [[ -f "$archive" && ! -L "$archive" ]] || die "The declared archive is missing or not regular: $target"
      sha256sum --check --status <(printf '%s  -\n' "$archive_hash") < "$archive" ||
        die "The declared archive checksum does not match for $target."
      if [[ "$estate_job" == true ]]; then
        cache_tag="$(printf '%s' "$target:$GIT_REF" | sha256sum)"
        cache_ref="$cache_project/$repo_lower/$target:cache-v2-${cache_tag%% *}"
        jq -e --arg cache "$cache_ref" '
          def digest: strings | select(test("\\Asha256:[0-9a-f]{64}\\z"));
          (has("owning_source") | not) and
          (.images.job.layer_cache | .import_ref == $cache and .export_ref == $cache and has("import_digest") and
            ((.import_completed == false and .import_digest == null) or
             (.import_completed == true and any(.import_digest; digest))))
        ' "$receipt" > /dev/null || die 'The estate receipt does not bind the job layer cache.'
      fi
      dual="$(jq -r --arg target "$target" '.images[$target] | has("platforms")' <<< "$committed")"
      if [[ "$dual" == true ]]; then
        manifest="$(jq -er --arg target "$target" '.export.archives[$target].digest
          | strings | select(test("\\Asha256:[0-9a-f]{64}\\z"))' "$receipt")" ||
          die "The dual receipt must seal an exact OCI index for $target."
        tar -xOf - index.json < "$archive" | jq -se --arg digest "$manifest" '
          length == 1 and (.[0].manifests | length == 1 and
            .[0].digest == $digest and .[0].mediaType == "application/vnd.oci.image.index.v1+json")' > /dev/null ||
          die "The archive must hold the OCI index named by its receipt for $target."
        manifest_hash="${manifest#sha256:}"
        index_file="$(mktemp "$directory/.keroack-oci-index.XXXXXX")"
        tar -xOf - -- "blobs/sha256/$manifest_hash" < "$archive" | head -c 4194305 > "$index_file" ||
          die "The archive must contain the sealed OCI index blob for $target."
        if [[ "$(stat -c %s -- "$index_file")" -gt 4194304 ]] ||
          ! sha256sum --check --status <(printf '%s  -\n' "$manifest_hash") < "$index_file"; then
          die "The archive must contain the OCI index blob matching the receipt digest for $target."
        fi
        child_digests="$(jq -cse '
          select(length == 1) | .[0] | select(.schemaVersion == 2 and .mediaType == "application/vnd.oci.image.index.v1+json")
          | .manifests | select(length == 2)
          | map({key: (.platform.os + "/" + .platform.architecture), value: .digest}) | from_entries
        ' "$index_file")" || die "The dual archive must declare both runnable children for $target."
        repository="$(jq -er --arg target "$target" '.images[$target].repository' <<< "$committed")"
        jq -e --arg target "$target" --arg repository "$repository" --arg commit "$COMMIT_OID" --arg ref "$GIT_REF" \
          --arg root "$manifest" --arg archive_sha "$archive_hash" --argjson children "$child_digests" \
          -f "$GITHUB_ACTION_PATH/../../../tools/cmd/images/dual-receipt.jq" "$receipt" > /dev/null ||
          die "The producer receipt must bind the exact dual archive and both children for $target."
        rm -f -- "$index_file"
        index_file=""
      fi
      archive_pairs+=("$target" "$archive")
    done
    archives_json="$(jq "${jq_binary[@]}" -cn '
      [$ARGS.positional as $a | range(0; $a | length; 2) | {key: $a[.], value: $a[. + 1]}] | from_entries
    ' --args -- "${archive_pairs[@]}")"
    [[ "$archives_json" != *[$'\r\n']* ]] || die 'Archive output map cannot contain CR or LF.'
    if ((${#selected_targets[@]} == 1)); then
      record+=$'\n'"archive=${archives[0]}"
    else
      record+=$'\n'"archive="
    fi
    record+=$'\n'"archives=$archives_json"
  fi
fi
[[ -z "$auth_dir" ]] || rm -rf -- "$auth_dir" || die 'Could not remove the private Docker configuration.'
auth_dir=""
[[ -z "$tool_dir" ]] || rm -rf -- "$tool_dir" || die 'Could not remove the private Buildx directory.'
tool_dir=""
# Local CI may ask for the receipt in the checkout, which it reads once the run ends as another
# user than the one act ran the job as; the receipt holds no secret.
act_copy="${KEROACK_IMAGE_RECEIPT:-}"
if [[ "${ACT:-}" == true && -n "$act_copy" ]]; then
  copy_parent="$(dirname -- "$act_copy")"
  mkdir -p -- "$copy_parent"
  copy_stage="$(mktemp "$copy_parent/.keroack-receipt.XXXXXX")"
  install -m 0644 -- "$receipt" "$copy_stage"
fi
if [[ -e "$GITHUB_OUTPUT" ]]; then
  output_size="$(stat -c %s -- "$GITHUB_OUTPUT")"
  # A prior output record may end at EOF without a newline.
  [[ "$output_size" == 0 ]] || record=$'\n'"$record"
else
  output_missing=true
fi
cat <<< "$record" >> "$GITHUB_OUTPUT" || die 'Could not append the runner output record.'
# Keep the append tentative until the checked act rename, if any, commits the handoff.
appended=true
[[ -z "$copy_stage" ]] || mv -fT -- "$copy_stage" "$act_copy" || die 'Could not publish the act receipt.'
succeeded=true

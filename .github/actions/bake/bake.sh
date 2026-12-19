#!/bin/bash
# Native gap: Docker Bake does not enforce Infra's .keroack/ci.json schema, path-scoped target selection, polymorphic BuildKit backends, or gated Harbor CI layer caching.

set -euo pipefail

ACTION_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
readonly ACTION_DIR
INFRA_ROOT="$(cd -- "$ACTION_DIR/../../.." && pwd -P)"
readonly INFRA_ROOT

# shellcheck source=tools/internal/lib/lib.sh
source "$INFRA_ROOT/tools/internal/lib/lib.sh"
# shellcheck source=tools/internal/images/layer-cache.sh
source "$INFRA_ROOT/tools/internal/images/layer-cache.sh"

readonly DESCRIPTOR_PATH=".keroack/ci.json"
readonly IMAGES_DESCRIPTOR_PATH=".keroack/images.json"
readonly ZERO_SHA="0000000000000000000000000000000000000000"

work_dir=""
auth_dir=""

function die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

function cleanup() {
  local rc=$?
  trap '' HUP INT TERM
  [[ -z "$auth_dir" ]] || rm -rf -- "$auth_dir" || rc=1
  [[ -z "$work_dir" ]] || rm -rf -- "$work_dir" || rc=1
  exit "$rc"
}

trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

function write_outputs() {
  local selected_text="$1" skipped="$2"
  [[ -n "${GITHUB_OUTPUT:-}" ]] || return 0
  [[ ! -L "$GITHUB_OUTPUT" && (! -e "$GITHUB_OUTPUT" || -f "$GITHUB_OUTPUT") ]] ||
    die 'GITHUB_OUTPUT must name a regular file.'
  printf 'selected=%s\nskipped=%s\n' "$selected_text" "$skipped" >> "$GITHUB_OUTPUT"
}

function check_action_pin() {
  local ref="${ACTION_REF:-}" commit gitlink
  [[ -n "$ref" ]] || return 0
  commit="$(git --no-replace-objects rev-parse --verify 'HEAD^{commit}')" ||
    die 'Unable to resolve checkout HEAD commit.'
  gitlink="$(git --no-replace-objects ls-tree "$commit" -- third_party/keroack/infra |
    awk '$1 == "160000" {print $3}')"
  [[ "${gitlink:=none}" == "$ref" ]] ||
    die "the workflow pins Infra at $ref, and this checkout's gitlink is $gitlink: pin the action to the gitlink"
}

function ensure_infra_submodule() {
  local infra="third_party/keroack/infra"
  local url="https://github.com/keroack/infra.git"
  [[ -f .gitmodules && ! -L .gitmodules ]] || return 0
  local recorded pin path_cfg url_cfg head
  recorded="$(git --no-replace-objects --no-optional-locks ls-files --stage -- "$infra" 2> /dev/null || true)"
  [[ -n "$recorded" ]] || return 0
  read -r _ pin _ _ <<< "$recorded"
  [[ "$pin" =~ ^[0-9a-f]{40}$ && "$recorded" == "160000 $pin 0"$'\t'"$infra" ]] ||
    die "$infra requires a recorded stage-zero gitlink."
  path_cfg="$(git --no-replace-objects --no-optional-locks config -f .gitmodules --get-all submodule.keroack/infra.path 2> /dev/null || true)"
  url_cfg="$(git --no-replace-objects --no-optional-locks config -f .gitmodules --get-all submodule.keroack/infra.url 2> /dev/null || true)"
  [[ "$path_cfg" == "$infra" && "$url_cfg" == "$url" ]] || return 0
  if [[ -e "$infra/.git" || -L "$infra/.git" ]]; then
    return 0
  fi
  [[ ! -e "$infra" || -z "$(find "$infra" -mindepth 1 -maxdepth 1 -print -quit)" ]] ||
    die "$infra is not an empty uninitialized submodule."
  # Native gap: actions/checkout submodules: true also clones private sibling submodules without credentials;
  # initialize only the public keroack/infra submodule cleanly.
  local -a sub_cfg=(
    -c "submodule.keroack/infra.url=$url"
    -c "credential.helper="
    -c "http.followRedirects=false"
    -c "protocol.file.allow=never"
  )
  GIT_TERMINAL_PROMPT=0 git --no-replace-objects "${sub_cfg[@]}" \
    submodule update --init --depth 1 --checkout -- "$infra"
  trust_git_directory "$(cd -- "$infra" && pwd -P)"
  head="$(git --no-replace-objects --no-optional-locks -C "$infra" rev-parse --verify 'HEAD^{commit}')" ||
    die "Unable to read initialized $infra HEAD."
  [[ "$head" == "$pin" ]] ||
    die "Initialized $infra HEAD ($head) does not match gitlink ($pin)."
}

function resolve_explicit_targets() {
  local descriptor="$1" raw="$2" target
  local -a requested=()
  local -A seen=()
  [[ "$raw" != *[$'\r\n']* ]] || die 'targets cannot contain CR or LF.'
  read -r -a requested <<< "$raw"
  for target in "${requested[@]}"; do
    [[ "$target" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$ ]] || die "invalid check target: $target"
    [[ -z "${seen[$target]+x}" ]] || die "duplicate check target: $target"
    jq -e --arg target "$target" '.checks | has($target)' <<< "$descriptor" > /dev/null ||
      die "unknown check target: $target"
    seen["$target"]=1
  done
  jq -rn '$ARGS.positional | sort[]' --args -- "${!seen[@]}"
}

function select_targets_for_changes() {
  local descriptor="$1" bake_file="$2" changed_files="$3"
  # shellcheck disable=SC2016 # jq expressions use their own variables.
  jq -r --argjson ci "$descriptor" --arg bake_file "$bake_file" -Rn '
    def regex_escape: gsub("(?<c>[\\\\.^$*+?()|\\[\\]{}])"; "\\\(.c)");
    def glob_to_regex:
      if . == "." or . == "**" then "^.*$"
      elif test("[*?\\[]") | not then "^" + regex_escape + "(/.*)?$"
      else
        gsub("\\\\"; "")
        | gsub("(?<c>[.^$+()|\\[\\]{}])"; "\\\(.c)")
        | gsub("\\*\\*/"; "\u0001")
        | gsub("/\\*\\*$"; "\u0002")
        | gsub("\\*\\*"; "\u0003")
        | gsub("\\*"; "[^/]*")
        | gsub("\\?"; "[^/]")
        | gsub("\u0001"; "(.*/)?")
        | gsub("\u0002"; "(/.*)?")
        | gsub("\u0003"; ".*")
        | "^" + . + "$"
      end;
    [inputs | select(length > 0)] as $files
    | [".keroack/ci.json", $bake_file, "third_party/keroack/infra", ".github/workflows/quality.yaml"] as $controls
    | if ($files | length) == 0 then empty
      elif any($files[]; IN($controls[])) then ($ci.checks | keys | sort[])
      else
        $ci.checks | to_entries | sort_by(.key)[]
        | select(. as $entry | any($entry.value.paths[]; glob_to_regex as $re | any($files[]; test($re))))
        | .key
      end
  ' <<< "$changed_files"
}

function resolve_targets() {
  local descriptor="$1" bake_file="$2" event="${GITHUB_EVENT_NAME:-}"
  local raw="${TARGETS:-}" base before merge_base changed_files
  if [[ -n "${raw//[[:space:]]/}" ]]; then
    resolve_explicit_targets "$descriptor" "$raw"
    return 0
  fi
  case "$event" in
    pull_request)
      base="${GITHUB_BASE_SHA:-}"
      if [[ "$base" =~ ^[0-9a-f]{40}$ && "$base" != "$ZERO_SHA" ]] &&
        git cat-file -e "${base}^{commit}" 2> /dev/null &&
        merge_base="$(git merge-base "$base" HEAD 2> /dev/null)"; then
        changed_files="$(git -c core.quotePath=false --no-replace-objects diff --no-renames --name-only "$merge_base..HEAD")"
        select_targets_for_changes "$descriptor" "$bake_file" "$changed_files"
        return 0
      fi
      printf 'bake: pull_request base commit unavailable; selecting all check targets.\n' >&2
      ;;
    push)
      before="${GITHUB_BEFORE_SHA:-}"
      if [[ "$before" =~ ^[0-9a-f]{40}$ && "$before" != "$ZERO_SHA" ]] &&
        git cat-file -e "${before}^{commit}" 2> /dev/null; then
        changed_files="$(git -c core.quotePath=false --no-replace-objects diff --no-renames --name-only "$before..HEAD")"
        select_targets_for_changes "$descriptor" "$bake_file" "$changed_files"
        return 0
      fi
      printf 'bake: push before commit unavailable or zero; selecting all check targets.\n' >&2
      ;;
    *) ;;
  esac
  jq -r '.checks | keys | sort[]' <<< "$descriptor"
}

function resolve_buildx_command() {
  local backend="$1"
  if [[ -n "${KEROACK_BUILDX_BINARY:-}" ]]; then
    command -v "$KEROACK_BUILDX_BINARY" > /dev/null ||
      die "KEROACK_BUILDX_BINARY is not executable: $KEROACK_BUILDX_BINARY"
    BUILDX_CMD=("$KEROACK_BUILDX_BINARY")
    return 0
  fi
  case "$backend" in
    remote-mtls | remote-loopback)
      if [[ -x /usr/local/lib/docker/cli-plugins/docker-buildx ]]; then
        BUILDX_CMD=(/usr/local/lib/docker/cli-plugins/docker-buildx)
      elif command -v buildx > /dev/null 2>&1; then
        BUILDX_CMD=(buildx)
      elif command -v docker > /dev/null 2>&1; then
        BUILDX_CMD=(docker buildx)
      else
        die 'Remote Bake backend requires buildx or docker buildx.'
      fi
      ;;
    local)
      command -v docker > /dev/null 2>&1 || die 'Local Bake backend requires docker.'
      BUILDX_CMD=(docker buildx)
      ;;
    *) die "Unsupported Bake backend: $backend" ;;
  esac
}

function select_backend() {
  local host="${BUILDKIT_HOST:-}" tls_dir="${KEROACK_BUILDKIT_TLS_DIR:-}"
  if [[ -z "$host" ]]; then
    [[ -z "$tls_dir" ]] || die 'KEROACK_BUILDKIT_TLS_DIR requires BUILDKIT_HOST.'
    printf 'local\n'
    return 0
  fi
  [[ "$host" =~ ^(tcp|unix)://[^[:space:][:cntrl:]]+$ ]] ||
    die 'BUILDKIT_HOST must be a tcp:// or unix:// BuildKit endpoint.'
  if [[ -n "$tls_dir" ]]; then
    [[ -d "$tls_dir" ]] || die "KEROACK_BUILDKIT_TLS_DIR must name a directory: $tls_dir"
    local cert_file
    for cert_file in ca.crt tls.crt tls.key; do
      [[ -f "$tls_dir/$cert_file" && -r "$tls_dir/$cert_file" ]] ||
        die "KEROACK_BUILDKIT_TLS_DIR is missing readable $cert_file."
    done
    printf 'remote-mtls\n'
  else
    printf 'remote-loopback\n'
  fi
}

function run_isolated_buildx() {
  local buildx_state="$1"
  shift
  env -u DOCKER_HOST -u DOCKER_CONTEXT -u DOCKER_TLS -u DOCKER_TLS_VERIFY \
    -u DOCKER_CERT_PATH -u BUILDX_BUILDER -u BUILDKIT_HOST \
    "${cache_env[@]}" \
    BUILDX_CONFIG="$buildx_state" \
    BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP=1 \
    "${BUILDX_CMD[@]}" "$@"
}

function main() {
  require_command git
  require_command jq
  require_command sha256sum

  scrub_ambient_git_environment
  local checkout_root
  checkout_root="$(pwd -P)"
  trust_git_directory "$checkout_root"
  if [[ "$PWD" == /* && "$PWD" != "$checkout_root" ]]; then
    trust_git_directory "$PWD"
  fi

  check_action_pin

  [[ -f "$DESCRIPTOR_PATH" && ! -L "$DESCRIPTOR_PATH" ]] ||
    die "Missing regular CI descriptor: $DESCRIPTOR_PATH"
  local descriptor bake_file
  descriptor="$(jq -cse 'select(length == 1) | .[0]' "$DESCRIPTOR_PATH" | jq -ce -f "$ACTION_DIR/descriptor.jq")" ||
    die "Invalid CI descriptor: $DESCRIPTOR_PATH"
  bake_file="$(jq -r '.bake_file' <<< "$descriptor")"
  [[ -f "$bake_file" && ! -L "$bake_file" ]] ||
    die "Missing regular Bake file: $bake_file"

  local -a selected_targets=()
  local resolved
  resolved="$(resolve_targets "$descriptor" "$bake_file")"
  if [[ -n "$resolved" ]]; then
    mapfile -t selected_targets <<< "$resolved"
  fi
  if ((${#selected_targets[@]} == 0)); then
    printf 'bake: zero check targets affected; skipping Bake.\n' >&2
    printf 'Zero check targets matched this change; skipped Bake.\n' >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
    write_outputs "" true
    exit 0
  fi

  if [[ "$(jq -r '.infra_checkout' <<< "$descriptor")" != false ]]; then
    ensure_infra_submodule
  fi

  local backend
  backend="$(select_backend)"
  declare -a BUILDX_CMD=()
  resolve_buildx_command "$backend"

  local tmp_base="${RUNNER_TEMP:-${TMPDIR:-/tmp}}"
  work_dir="$(mktemp -d "$tmp_base/.keroack-bake.XXXXXX")"

  declare -a cache_env=()
  declare -a set_args=()
  local cache_project="${KEROACK_LAYER_CACHE_PROJECT:-}"
  local cache_authfile="${KEROACK_LAYER_CACHE_AUTHFILE:-}"
  local cache_ca="${KEROACK_LAYER_CACHE_CA:-}"
  local cache_mode="${KEROACK_LAYER_CACHE_MODE:-}"
  local cache_write=false
  if [[ -n "$cache_project" || -n "$cache_authfile" || -n "$cache_ca" || -n "$cache_mode" ]]; then
    [[ -n "$cache_project" && -n "$cache_authfile" && -n "$cache_ca" ]] ||
      die 'KEROACK_LAYER_CACHE_PROJECT, KEROACK_LAYER_CACHE_AUTHFILE, and KEROACK_LAYER_CACHE_CA must be set together.'
    case "$cache_mode" in
      "" | ro) ;;
      rw)
        [[ "$backend" != local && "${ACT:-}" != true && "${GITHUB_REF:-}" == refs/heads/main &&
          ("${GITHUB_EVENT_NAME:-}" == push || "${GITHUB_EVENT_NAME:-}" == workflow_dispatch) ]] ||
          die 'KEROACK_LAYER_CACHE_MODE=rw requires remote non-act main push or workflow_dispatch.'
        cache_write=true
        ;;
      *) die "KEROACK_LAYER_CACHE_MODE must be ro or rw: $cache_mode" ;;
    esac
    image_cache_validate_prefix "$cache_project" ||
      die 'Invalid KEROACK_LAYER_CACHE_PROJECT prefix.'
    local repo_lower="${GITHUB_REPOSITORY:-}" owner
    repo_lower="${repo_lower,,}"
    owner="${repo_lower%%/*}"
    [[ "$repo_lower" =~ ^[a-z0-9]+(-[a-z0-9]+)*/[a-z0-9._-]+$ && ${#owner} -le 39 &&
      "${repo_lower#*/}" != . && "${repo_lower#*/}" != .. ]] ||
      die 'GITHUB_REPOSITORY must be a canonical owner/repository identity.'
    [[ -f "$cache_authfile" && -r "$cache_authfile" ]] ||
      die 'KEROACK_LAYER_CACHE_AUTHFILE must name a readable credential file.'
    [[ -f "$cache_ca" && -r "$cache_ca" ]] ||
      die 'KEROACK_LAYER_CACHE_CA must name a readable CA-bundle file.'
    auth_dir="$(mktemp -d "$tmp_base/.keroack-bake-auth.XXXXXX")"
    chmod 700 -- "$auth_dir"
    (umask 077 && install -m 0600 -- "$cache_authfile" "$auth_dir/config.json")
    cache_env=(
      -u DOCKER_AUTH_CONFIG
      -u KEROACK_LAYER_CACHE_AUTHFILE
      "DOCKER_CONFIG=$auth_dir"
      "SSL_CERT_FILE=$cache_ca"
    )
    local has_images=false
    if [[ -f "$IMAGES_DESCRIPTOR_PATH" && ! -L "$IMAGES_DESCRIPTOR_PATH" ]]; then
      has_images=true
    fi
    local target cache_source main_hash ci_hash ci_ref
    for target in "${selected_targets[@]}"; do
      ci_ref=""
      if image_cache_valid_component "$target"; then
        ci_hash="$(sha256_text "$target:refs/heads/main")"
        ci_ref="${cache_project}/${repo_lower}/ci/${target}:cache-v2-${ci_hash}"
        set_args+=(
          --set "${target}.cache-from=type=registry,ref=${ci_ref}"
        )
      fi
      cache_source="$(jq -r --arg target "$target" '.checks[$target].cache_source // ""' <<< "$descriptor")"
      if [[ -z "$cache_source" && "$has_images" == true ]]; then
        if jq -e --arg target "$target" '(.images | type == "object") and (.images | has($target))' \
          "$IMAGES_DESCRIPTOR_PATH" > /dev/null 2>&1; then
          cache_source="$target"
        fi
      fi
      if [[ -n "$cache_source" ]]; then
        image_cache_valid_component "$cache_source" ||
          die "Check target $target has invalid cache_source: $cache_source"
        main_hash="$(sha256_text "$cache_source:refs/heads/main")"
        set_args+=(
          --set "${target}.cache-from=type=registry,ref=${cache_project}/${repo_lower}/${cache_source}:cache-v2-${main_hash}"
        )
      fi
      if [[ "$cache_write" == true && -n "$ci_ref" ]]; then
        set_args+=(
          --set "${target}.cache-to=type=registry,ref=${ci_ref},mode=max,compression=zstd,oci-mediatypes=true,force-compression=true,ignore-error=true"
        )
      fi
    done
  fi

  local cargo_jobs="${KEROACK_CARGO_BUILD_JOBS:-}"
  if [[ -n "$cargo_jobs" ]]; then
    [[ "$cargo_jobs" =~ ^[1-9][0-9]*$ ]] ||
      die 'KEROACK_CARGO_BUILD_JOBS must be a positive integer.'
    local target
    for target in "${selected_targets[@]}"; do
      set_args+=(--set "${target}.args.CARGO_BUILD_JOBS=${cargo_jobs}")
    done
  fi

  local -a bake_args=(
    --file "$bake_file"
    --set '*.cache-to='
    "${set_args[@]}"
    --set '*.output=type=cacheonly'
    --progress=plain
    "${selected_targets[@]}"
  )

  case "$backend" in
    remote-mtls)
      local buildx_state="$work_dir/buildx" tls_dir="$KEROACK_BUILDKIT_TLS_DIR"
      mkdir -m 0700 -- "$buildx_state"
      run_isolated_buildx "$buildx_state" create --name keroack-bake --driver remote \
        --driver-opt "cacert=$tls_dir/ca.crt" \
        --driver-opt "cert=$tls_dir/tls.crt" \
        --driver-opt "key=$tls_dir/tls.key" \
        "$BUILDKIT_HOST" > /dev/null
      run_isolated_buildx "$buildx_state" bake --builder keroack-bake "${bake_args[@]}"
      ;;
    remote-loopback)
      local buildx_state="$work_dir/buildx"
      mkdir -m 0700 -- "$buildx_state"
      run_isolated_buildx "$buildx_state" create --name keroack-bake --driver remote \
        "$BUILDKIT_HOST" > /dev/null
      run_isolated_buildx "$buildx_state" bake --builder keroack-bake "${bake_args[@]}"
      ;;
    local)
      env "${cache_env[@]}" BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP=1 \
        "${BUILDX_CMD[@]}" bake "${bake_args[@]}"
      ;;
  esac

  write_outputs "${selected_targets[*]}" false
}

main "$@"

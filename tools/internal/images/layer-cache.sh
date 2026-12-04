#!/bin/bash
# Native gap: Curl and Buildx plain progress do not enforce Infra's opaque Docker-config resolution, cold classification, or import-completion checks.

set -euo pipefail

if ! declare -F infra_mktemp > /dev/null; then
  # shellcheck source=tools/internal/lib/lib.sh
  source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../lib" && pwd)/lib.sh"
fi

function image_cache_valid_component() {
  [[ "${1:-}" =~ ^[a-z0-9]+(([._]|__|[-]+)[a-z0-9]+)*$ ]]
}

function image_cache_validate_prefix() {
  local prefix="${1:-}" authority="${1%%/*}"
  [[ "$authority" == localhost || "$authority" == *[.:]* ]] || return 1
  local host="${authority%:443}"
  case "${host,,}" in docker.io | index.docker.io | registry-1.docker.io) return 1 ;; esac
  [[ "$prefix" != *[[:cntrl:]]* && "$prefix" != *..* && "$authority" != *.-* && "$authority" != *-.* &&
    "$prefix" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[1-9][0-9]{0,4})?(/([a-z0-9]+(([._]|__|[-]+)[a-z0-9]+)*))+$ ]] || return 1
  [[ "$authority" != *:* ]] || (("${authority##*:}" <= 65535))
}

function image_cache_validate_ref() {
  local kind="$1" ref="${2:-}"
  [[ -n "$ref" && "$ref" != *[[:space:][:cntrl:]]* ]] || return 1
  if [[ "$kind" == tag ]]; then
    [[ "$ref" != *@* && "${ref##*/}" == *:* ]] &&
      image_cache_validate_prefix "${ref%:*}" &&
      [[ "${ref##*:}" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]]
  else
    [[ "$ref" == *@* && "$ref" != *@*@* ]] &&
      image_cache_validate_prefix "${ref%@*}" &&
      [[ "${ref#*@}" =~ ^sha256:[0-9a-f]{64}$ ]]
  fi
}

function image_cache_sha256() {
  local sum
  sum="$(sha256sum < "$1")" || return 1
  sum="${sum%% *}"
  [[ "$sum" =~ ^[0-9a-f]{64}$ ]] || return 1
  printf '%s\n' "$sum"
}

function image_cache_stage_decoder() {
  local requested="$1" work="$2" tools platform machine suffix="" source staged record stamp size digest actual
  tools="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)" || return 1
  case "$(uname -s)" in
    Linux) platform=linux ;;
    Darwin) platform=darwin ;;
    MINGW* | MSYS* | CYGWIN*) platform=windows suffix=.exe ;;
    *) fail "Unsupported layer-cache decoder client platform." || return 1 ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) machine=amd64 ;;
    aarch64 | arm64) machine=arm64 ;;
    *) fail "Unsupported layer-cache decoder client architecture." || return 1 ;;
  esac
  record="$(jq -ej --arg platform "$platform/$machine" '
    .layer_cache_decoder | select(.producer | test("\\A[0-9a-f]{40}\\z")) |
    select(.version | test("\\A[0-9]+[.][0-9]+[.][0-9]+[+][0-9a-f]{40}\\z")) |
    select(.producer == (.version | split("+")[1])) |
    .version as $version | .platforms[$platform] |
    select(.size | type == "number" and . > 0 and . <= 100000000 and floor == .) |
    select(.sha256 | test("\\A[0-9a-f]{64}\\z")) |
    [$version, .size, .sha256] | @tsv
  ' "$tools/toolchain.json" 2> /dev/null)" || fail "No valid locked layer-cache decoder for $platform/$machine." || return 1
  IFS=$'\t' read -r stamp size digest <<< "$record"
  if [[ -z "$requested" && "$platform/$machine" == linux/amd64 ]]; then
    requested="$(cd -- "$tools/../../.." && pwd -P)/.github/actions/images/bin/layer-cache-decoder-linux-amd64"
  fi
  [[ "$requested" == /* && "$requested" != *[[:cntrl:]]* && -f "$requested" && ! -L "$requested" && -r "$requested" ]] ||
    fail "Layer-cache decoder requires a readable regular absolute path (--cache-decoder)." || return 1
  source="$(realpath -e -- "$requested")" || return 1
  [[ "$source" == "$requested" ]] || fail "Layer-cache decoder path must be physical." || return 1
  staged="$work/layer-cache-decoder$suffix"
  (umask 077 && head -c "$((size + 1))" -- "$source" > "$staged") || return 1
  [[ "$(wc -c < "$staged")" -eq "$size" ]] || fail "Layer-cache decoder size mismatch." || return 1
  actual="$(image_cache_sha256 "$staged")" || return 1
  [[ "$actual" == "$digest" ]] || fail "Layer-cache decoder digest mismatch." || return 1
  chmod 0700 -- "$staged" || return 1
  [[ "$("$staged" version)" == "$stamp" ]] || fail "Layer-cache decoder stamp mismatch." || return 1
  printf '%s\n' "$staged"
}

function image_cache_resolve() {
  local decoder="$1" requested="" cacert="" body_out="" allow_http_loopback=false tag_ref=""
  shift
  while (($#)); do
    case "$1" in
      --cacert)
        (($# >= 2 && ${#2} > 0)) || fail "--cacert requires a path." || return 1
        cacert="$2"
        shift 2
        ;;
      --body-out)
        (($# >= 2 && ${#2} > 0)) && [[ -z "$body_out" && "$2" != *[[:cntrl:]]* ]] ||
          fail "--body-out requires one path." || return 1
        body_out="$2"
        shift 2
        ;;
      --cache-decoder)
        (($# >= 2 && ${#2} > 0)) && [[ -z "$requested" ]] ||
          fail "--cache-decoder requires one absolute path." || return 1
        requested="$2"
        shift 2
        ;;
      --allow-http-loopback)
        allow_http_loopback=true
        shift
        ;;
      -*) fail "Unknown resolve option: $1" || return 1 ;;
      *)
        [[ -z "$tag_ref" ]] || fail "Expected one TAG_REFERENCE." || return 1
        tag_ref="$1"
        shift
        ;;
    esac
  done
  image_cache_validate_ref tag "$tag_ref" || fail "Invalid cache tag reference: $tag_ref" || return 1
  cacert="${cacert:-${KEROACK_LAYER_CACHE_CA:-}}"
  [[ -z "$cacert" || "$cacert" == /* ]] || cacert="$PWD/$cacert"
  [[ -z "$cacert" ]] || [[ -f "$cacert" && -r "$cacert" && "$cacert" != *[[:cntrl:]]* ]] ||
    fail "Invalid layer-cache CA bundle path." || return 1
  if [[ -n "$body_out" ]]; then
    [[ "$body_out" == /* ]] || body_out="$PWD/$body_out"
    [[ ! -L "$body_out" ]] || fail "--body-out must not be a symlink." || return 1
  fi
  local repo="${tag_ref%:*}" tag="${tag_ref##*:}"
  local authority="${repo%%/*}" repo_path="${repo#*/}" scheme=https
  if [[ "$allow_http_loopback" == true ]]; then
    [[ "$authority" =~ ^(localhost|127\.0\.0\.1)(:[1-9][0-9]{0,4})?$ ]] ||
      fail "--allow-http-loopback permits only localhost or 127.0.0.1 authorities." || return 1
    scheme=http
  fi
  local config="${DOCKER_CONFIG:-}/config.json"
  [[ -n "${DOCKER_CONFIG:-}" && -d "$DOCKER_CONFIG" && -f "$config" && ! -L "$config" && -r "$config" ]] ||
    fail "DOCKER_CONFIG must hold a readable regular config.json." || return 1

  (
    { set +x; } 2> /dev/null
    unset DOCKER_AUTH_CONFIG
    umask 077
    local work=""
    trap '[[ -z "$work" ]] || rm -rf -- "$work"' EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    work="$(infra_mktemp -d layer-cache)" || exit 1

    [[ -n "$decoder" ]] || decoder="$(image_cache_stage_decoder "$requested" "$work")" || exit 1
    "$decoder" auth "$authority" < "$config" > "$work/cfg" 2> /dev/null ||
      fail "layer-cache probe refused: missing or malformed auth for $authority" || exit 1

    local accept="application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json"
    local url="$scheme://$authority/v2/$repo_path/manifests/$tag" http_code curl_rc=0 digest
    local -a curl_args=(
      -q --config - --silent --connect-timeout 10 --max-time 30 --max-redirs 0
      --proto "=$scheme" -H "Accept: $accept"
      --output "$work/body" --dump-header "$work/headers" --write-out '%{http_code}'
    )
    [[ -z "$cacert" ]] || curl_args+=(--cacert "$cacert")
    [[ "$allow_http_loopback" == false ]] || curl_args+=(--noproxy '*')
    http_code="$(env -u SSLKEYLOGFILE curl "${curl_args[@]}" "$url" < "$work/cfg" 2> /dev/null)" || curl_rc=$?
    ((curl_rc == 0)) || fail "layer-cache probe refused for $tag_ref (transport or TLS error, curl exit $curl_rc)" || exit 1

    if [[ "$http_code" == 200 ]]; then
      "$decoder" envelope < "$work/body" > /dev/null 2>&1 ||
        fail "layer-cache probe refused for $tag_ref (unrecognized manifest)" || exit 1
      digest="$(image_cache_sha256 "$work/body")" ||
        fail "layer-cache probe refused for $tag_ref (manifest checksum failed)" || exit 1
      digest="sha256:$digest"
      LC_ALL=C awk -F ':' -v expected="$digest" '
        tolower($1) == "docker-content-digest" && NF > 1 {
          sub(/^[^:]*:[[:space:]]*/, ""); sub(/[[:space:]]*\r?$/, ""); if ($0 != expected) bad = 1
        }
        END { exit bad }
      ' "$work/headers" || fail "layer-cache probe refused for $tag_ref (manifest digest header mismatch)" || exit 1
      if [[ -n "$body_out" ]]; then
        cp -- "$work/body" "$body_out" ||
          fail "layer-cache probe refused for $tag_ref (could not write manifest body)" || exit 1
      fi
      jq -nc --arg requested "$tag_ref" --arg digest "$digest" '{status: "resolved", requested: $requested, digest: $digest}'
    elif [[ "$http_code" == 404 ]] && jq -se '
        length == 1 and (.[0] | type == "object") and (.[0].errors | type == "array" and length > 0)
        and all(.[0].errors[]; type == "object" and (.code == "MANIFEST_UNKNOWN" or .code == "NAME_UNKNOWN" or .code == "NOT_FOUND"))
      ' "$work/body" > /dev/null 2>&1; then
      printf 'layer-cache: cold miss for %s\n' "$tag_ref" >&2
      jq -nc --arg requested "$tag_ref" '{status: "cold", requested: $requested, digest: null}'
    else
      fail "layer-cache probe refused for $tag_ref (HTTP $http_code)" || exit 1
    fi
  )
}

function image_cache_check_progress() {
  (($# >= 2)) || fail "check-progress requires LOG and NATIVE_EXIT." || return 1
  local log_file="$1" native_exit="$2" ref expected_joined="" summary result
  shift 2
  [[ -f "$log_file" && -r "$log_file" && "$native_exit" =~ ^[0-9]+$ ]] ||
    fail "check-progress requires a readable LOG and non-negative integer NATIVE_EXIT." || return 1
  local -A seen_expected=()
  for ref in "$@"; do
    image_cache_validate_ref digest "$ref" || fail "Expected digest reference is invalid: $ref" || return 1
    [[ ! -v "seen_expected[$ref]" ]] || fail "Duplicate expected digest reference: $ref" || return 1
    seen_expected["$ref"]=1
    expected_joined+="${expected_joined:+$'\n'}$ref"
  done

  summary="$(
    LC_ALL=C awk -v native_exit="$native_exit" -v expected_joined="$expected_joined" '
      BEGIN {
        n_exp = (expected_joined != "") ? split(expected_joined, exp_arr, "\n") : 0
        for (i = 1; i <= n_exp; i++) expected[exp_arr[i]] = 1
        prefix = "importing cache manifest from "
        other_err = 0; changed = 0; failed_n = 0; unexp_n = 0; obs_n = 0
      }
      {
        sub(/\r$/, "")
        if (!match($0, /^#[0-9]+ /)) next
        id = substr($0, 2, RLENGTH - 2); rest = substr($0, RLENGTH + 1)
        if (index(rest, prefix) == 1) {
          ref = substr(rest, length(prefix) + 1)
          if (id in import_ref) {
            if (import_ref[id] != ref || (id in vertex_term) || previous == id) changed = 1
          } else {
            if (id in vertex_any) changed = 1
            import_ref[id] = ref
            if (!(ref in obs_map)) { obs_map[ref] = 1; obs_order[++obs_n] = ref }
            import_seen[ref]++
            import_verts[ref] = (import_seen[ref] > 1 ? import_verts[ref] "," id : id)
            if (!(ref in expected) && !(ref in unexp_map)) { unexp_map[ref] = 1; unexp[++unexp_n] = ref }
          }
        } else if (match(rest, /^DONE( [0-9]+(\.[0-9]+)?s)?$/)) {
          if (id in import_ref) import_done[id] = 1
          vertex_any[id] = 1; vertex_term[id] = 1
        } else if (match(rest, /^(ERROR|CANCELED)($|[[:space:]:].*)/)) {
          if (id in import_ref) import_err[id] = 1; else other_err = 1
          if (!(id in failed_map)) { failed_map[id] = 1; failed[++failed_n] = id }
          vertex_any[id] = 1; vertex_term[id] = 1
        } else if (match(rest, /^\[/) || !(id in import_ref) || (id in vertex_term)) {
          if (id in import_ref) changed = 1
          vertex_any[id] = 1
        }
        previous = id
      }
      END {
        for (i = 1; i <= n_exp; i++) {
          ref = exp_arr[i]; c = import_seen[ref] + 0
          if (c == 0) { miss_imp = 1; continue }
          if (c > 1) dup_imp = 1
          n_v = split(import_verts[ref], vs, ",")
          for (j = 1; j <= n_v; j++) {
            if (vs[j] in import_err) failed_imp = 1
            if (!(vs[j] in import_done)) miss_imp = 1
          }
        }
        if (native_exit + 0 != 0) reason = "native-error"
        else if (failed_imp) reason = "cache-import-error"
        else if (other_err) reason = "progress-error"
        else if (changed) reason = "changed-vertex-identity"
        else if (unexp_n > 0) reason = "unexpected-import"
        else if (dup_imp) reason = "duplicate-import-observation"
        else if (miss_imp) reason = "missing-import-observation"
        else reason = "accepted"
        printf "R\t%s\n", reason
        for (i = 1; i <= failed_n; i++) printf "F\t%s\n", failed[i]
        for (i = 1; i <= unexp_n; i++) printf "U\t%s\n", unexp[i]
        for (i = 1; i <= obs_n; i++) {
          ref = obs_order[i]; n_v = split(import_verts[ref], vs, ",")
          ok = (n_v == 1 && (vs[1] in import_done)) ? 1 : 0; bad = 0
          for (j = 1; j <= n_v; j++) if (vs[j] in import_err) bad = 1
          printf "O\t%s\t%s\t%d\t%d\n", ref, import_verts[ref], (ok && !bad), bad
        }
      }
    ' "$log_file"
  )"
  result="$(
    printf '%s\n' "$summary" | jq -Rs --argjson native_exit "$native_exit" \
      --argjson expected "$(printf '%s\n' "$@" | jq -Rn '[inputs | select(length > 0)]')" '
      split("\n") | map(select(length > 0) | split("\t")) as $rows | ($rows | map(select(.[0] == "R"))[0][1]) as $reason |
      {accepted: ($reason == "accepted"), reason: $reason, native_exit: $native_exit, expected_imports: $expected,
       observed_imports: [$rows[] | select(.[0] == "O") | {reference: .[1], vertices: (.[2] | split(",")), completed: (.[3] == "1"), failed: (.[4] == "1")}],
       unexpected_imports: [$rows[] | select(.[0] == "U") | .[1]], failed_vertices: [$rows[] | select(.[0] == "F") | .[1]]}'
  )"
  printf '%s\n' "$result"
  jq -e '.accepted == true' <<< "$result" > /dev/null
}

function main() {
  case "${1:-}" in
    resolve)
      shift
      image_cache_resolve "" "$@"
      ;;
    check-progress)
      shift
      image_cache_check_progress "$@"
      ;;
    -h | --help | help)
      printf '%s\n' \
        'Usage: layer-cache.sh resolve [--cache-decoder ABSOLUTE_PATH] [--cacert PATH] [--body-out PATH] [--allow-http-loopback] TAG_REFERENCE' \
        '       layer-cache.sh check-progress LOG NATIVE_EXIT [EXPECTED_DIGEST_REFERENCE...]'
      ;;
    *) fail "Expected resolve or check-progress; use --help." ;;
  esac
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then main "$@"; fi

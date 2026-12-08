#!/bin/bash
# Native gap: Git views and Actions do not select and bind partial sibling trees for image builds.

# jq expressions use their own variables.
# shellcheck disable=SC2016

declare -A SCOPED_MODE=() SCOPED_OID=() SCOPED_REGISTRATION=() SCOPED_REPOSITORY=()
SCOPED_WORKFLOW=.github/workflows/build-image.yaml
SCOPED_TEMPLATE=scaffold/templates/toolchain/images/$SCOPED_WORKFLOW
SCOPED_INFRA=third_party/keroack/infra
SCOPED_MODULES=.gitmodules
SCOPED_DESCRIPTOR=.keroack/images.json

function scoped_die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

function scoped_git() {
  GIT_NO_LAZY_FETCH=1 git --no-replace-objects --literal-pathspecs "$@"
}

function image_commit_blob() {
  local root="$1" commit="$2" path="$3" record
  record="$(scoped_git -C "$root" ls-tree "$commit" -- "$path")" || return 1
  [[ "$record" == 100644\ * || "$record" == 100755\ * ]] ||
    scoped_die "Expected a committed regular file: $path"
  scoped_git -C "$root" cat-file blob "$commit:$path"
}

# The hosted bootstrap still uses jq 1.6, which predates binary output mode.
function scoped_jq() {
  if jq -bn empty > /dev/null 2>&1; then jq -b "$@"; else jq "$@"; fi
}

# Input is one NUL-terminated stage or tree inventory; all subsequent reads use object IDs.
function scoped_git_view() {
  local view="$1" record mode object stage path
  SCOPED_MODE=() SCOPED_OID=()
  while IFS= read -r -d '' record; do
    path="${record#*$'\t'}"
    if [[ "$view" == index ]]; then
      read -r mode object stage <<< "${record%%$'\t'*}"
      if [[ "$stage" != 0 ]]; then
        SCOPED_MODE["$path"]=unmerged
        continue
      fi
    else
      read -r mode _ object <<< "${record%%$'\t'*}"
    fi
    SCOPED_MODE["$path"]="$mode" SCOPED_OID["$path"]="$object"
  done
}

function scoped_registrations() {
  local records key value name path canonical
  local -A paths=() urls=()
  SCOPED_REGISTRATION=() SCOPED_REPOSITORY=()
  case "${SCOPED_MODE[$SCOPED_MODULES]:-}" in
    100644 | 100755) ;;
    *)
      scoped_die "Scoped build paths require a regular .gitmodules blob."
      ;;
  esac
  records="$(scoped_git config --no-includes --null --blob "${SCOPED_OID[$SCOPED_MODULES]}" \
    --get-regexp '^submodule\..*\.(path|url)$' |
    scoped_jq -Rrs 'split("\u0000")[] | select(length > 0) |
      capture("\\A(?<key>[^\\n]+)\\n(?<value>[^\\x00]*)\\z") |
      if .value | test("[\\x00-\\x1f\\x7f\\\\]") then error("Invalid submodule registration value")
      else [.key, .value] | @tsv end')" ||
    scoped_die "Invalid scoped .gitmodules registration."
  while IFS=$'\t' read -r key value; do
    name="${key#submodule.}" name="${name%.*}"
    [[ "$name" =~ ^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$ && "/$name/" != */../* &&
      "/$name/" != */./* && "$value" != *[[:cntrl:]]* ]] ||
      scoped_die "Invalid scoped .gitmodules registration."
    case "$key" in
      *.path)
        [[ -n "$value" && -z "${paths[$name]+x}" ]] ||
          scoped_die "Duplicate submodule path registration."
        paths["$name"]="$value"
        ;;
      *.url)
        [[ -n "$value" && -z "${urls[$name]+x}" ]] ||
          scoped_die "Duplicate submodule URL registration."
        urls["$name"]="$value"
        ;;
    esac
  done <<< "$records"
  for name in "${!paths[@]}"; do
    path="${paths[$name]}" key="${path,,}"
    [[ -z "${SCOPED_REGISTRATION[$key]+x}" ]] ||
      scoped_die "Ambiguous submodule path registration."
    SCOPED_REGISTRATION["$key"]="$name"
    canonical="${urls[$name]:-}"
    if [[ "$canonical" =~ ^https://github\.com/([A-Za-z0-9][A-Za-z0-9-]*)/([A-Za-z0-9_.-]+)\.git$ ]]; then
      canonical="${BASH_REMATCH[1],,}/${BASH_REMATCH[2],,}"
      [[ "${canonical#*/}" != . && "${canonical#*/}" != .. ]] &&
        SCOPED_REPOSITORY["$path"]="$canonical"
    fi
  done
}

function scoped_overlaps() {
  local first="${1,,}" second="${2,,}"
  [[ "$first" == "$second" || "$first" == "$second/"* || "$second" == "$first/"* ]]
}

function scoped_inputs() {
  local selection="$1" parent path tree pin patch size repository
  local -a parents=() children=() ordinary=() tuples=()
  mapfile -t ordinary < <(scoped_jq -r '.[] | strings' <<< "$selection")
  while IFS= read -r parent; do
    [[ "${parent,,}" != deploy && "${parent,,}" != deploy/* &&
      "${SCOPED_MODE[$parent]:-}" == 160000 && -n "${SCOPED_REPOSITORY[$parent]:-}" ]] ||
      scoped_die "Expected a registered GitHub gitlink at $parent."
    pin="${SCOPED_OID[$parent]}" repository="${SCOPED_REPOSITORY[$parent]}"
    [[ "$pin" =~ ^[0-9a-f]{40}$ && "$pin" != 0000000000000000000000000000000000000000 ]] ||
      scoped_die "Expected a full sibling commit for $parent."
    for path in "${parents[@]}" "${ordinary[@]}"; do
      if scoped_overlaps "$parent" "$path"; then
        scoped_die "Overlapping build paths include scoped gitlink $parent."
      fi
    done
    parents+=("$parent")
    patch="$parent.patch"
    case "${SCOPED_MODE[$patch]:-}" in
      "")
        # The index records directory contents as leaves.
        for path in "${!SCOPED_MODE[@]}"; do
          [[ "$path" != "$patch/"* ]] || scoped_die "Scoped gitlink $parent has an invalid patch entry."
        done
        ;;
      100644 | 100755)
        size="$(scoped_git cat-file -s "${SCOPED_OID[$patch]}")" || return 1
        [[ "$size" == 0 ]] || scoped_die "Scoped gitlink $parent has a committed patch."
        ;;
      *)
        scoped_die "Scoped gitlink $parent has an invalid patch entry."
        ;;
    esac
  done < <(scoped_jq -r '.[] | objects | .gitlink' <<< "$selection")
  while IFS=$'\t' read -r parent path tree; do
    for patch in "${children[@]}"; do
      if scoped_overlaps "$parent/$path" "$patch"; then
        scoped_die "Overlapping child directories at $parent/$path."
      fi
    done
    children+=("$parent/$path")
    tuples+=("$parent" "${SCOPED_REPOSITORY[$parent]}" "${SCOPED_OID[$parent]}" "$path" "$tree")
  done < <(scoped_jq -r '.[] | objects | .gitlink as $parent | .directories[] | [$parent, .path, .tree] | @tsv' <<< "$selection")
  scoped_jq -nc '[$ARGS.positional as $args | range(0; $args | length; 5) as $i |
    $args[$i:$i+5] | {gitlink:.[0], repository:.[1], commit:.[2], path:.[3], tree:.[4]}]
    | sort_by(.gitlink, .repository, .commit, .path, .tree)' --args -- "${tuples[@]}"
}

# Distinguish absent or empty physical directories from a failed initialized checkout.
function scoped_checkout() {
  local parent="$1" directory="$PWD/$1" component physical top store expected contents
  local common_dir modules_root reg gitfile extra gitdir resolved_gitdir
  local cursor="$PWD"
  local -a components=() reg_components=()
  IFS=/ read -r -a components <<< "$parent"
  for component in "${components[@]}"; do
    cursor="$cursor/$component"
    [[ ! -L "$cursor" && (! -e "$cursor" || -d "$cursor") ]] ||
      scoped_die "Invalid scoped checkout path: $parent."
  done
  [[ -d "$directory" ]] || return 0
  contents="$(ls -A -- "$directory")" || return 1
  [[ -n "$contents" ]] || return 0
  [[ -f "$directory/.git" && ! -L "$directory/.git" ]] ||
    scoped_die "Invalid initialized scoped checkout: $parent."
  common_dir="$(scoped_git rev-parse --path-format=absolute --git-common-dir)" || return 1
  if [[ "${OSTYPE:-}" == msys* ]]; then common_dir="$(cygpath -u -- "$common_dir")" || return 1; fi
  [[ -d "$common_dir" ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  common_dir="$(cd -- "$common_dir" && pwd -P)" || return 1
  modules_root="$common_dir/modules"
  [[ -d "$modules_root" && ! -L "$modules_root" ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  reg="${SCOPED_REGISTRATION[${parent,,}]:-}"
  [[ -n "$reg" ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  cursor="$modules_root"
  IFS=/ read -r -a reg_components <<< "$reg"
  for component in "${reg_components[@]}"; do
    cursor="$cursor/$component"
    [[ -d "$cursor" && ! -L "$cursor" ]] ||
      scoped_die "Expected the registered Git directory for $parent."
  done
  expected="$(cd -- "$cursor" && pwd -P)" || return 1
  [[ "$expected" == "$modules_root/$reg" ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  gitfile="" extra=""
  {
    IFS= read -r gitfile || [[ -n "$gitfile" ]] || gitfile=""
    if IFS= read -r extra || [[ -n "$extra" ]]; then
      gitfile=""
    fi
  } < "$directory/.git"
  gitfile="${gitfile%$'\r'}"
  [[ "$gitfile" == 'gitdir: '* ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  gitdir="${gitfile#gitdir: }"
  if [[ "$gitdir" == /* || "$gitdir" =~ ^[A-Za-z]:[\\/] ]]; then
    [[ -d "$gitdir" ]] || scoped_die "Expected the registered Git directory for $parent."
    resolved_gitdir="$(cd -- "$gitdir" && pwd -P)" ||
      scoped_die "Expected the registered Git directory for $parent."
  else
    [[ -n "$gitdir" && -d "$directory/$gitdir" ]] ||
      scoped_die "Expected the registered Git directory for $parent."
    resolved_gitdir="$(cd -- "$directory/$gitdir" && pwd -P)" ||
      scoped_die "Expected the registered Git directory for $parent."
  fi
  [[ "$resolved_gitdir" == "$expected" ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  top="$(scoped_git -c "safe.directory=$directory" -C "$directory" rev-parse --show-toplevel)" || return 1
  top="$(cd -- "$top" && pwd -P)" || return 1
  store="$(scoped_git -c "safe.directory=$directory" -C "$directory" rev-parse --absolute-git-dir)" || return 1
  physical="$(cd -- "$store" && pwd -P)" || return 1
  [[ "$top" == "$directory" && "$physical" == "$expected" ]] ||
    scoped_die "Expected the registered Git directory for $parent."
  printf '%s\n' "$directory"
}

function scoped_git_tree() {
  local checkout="$1" pin="$2" child="$3" tree="$4" mode entries
  [[ "$(scoped_git -c "safe.directory=$checkout" -C "$checkout" cat-file -t "$pin:$child")" == tree &&
  "$(scoped_git -c "safe.directory=$checkout" -C "$checkout" rev-parse --verify "$pin:$child")" == "$tree" ]] ||
    scoped_die "Git tree witness differs for $child."
  # Use an explicit tree to examine every member, including nested Git links.
  entries="$(scoped_git -c "safe.directory=$checkout" -C "$checkout" ls-tree -r --format='%(objectmode)' "$tree")" || return 1
  while IFS= read -r mode; do
    case "$mode" in
      "" | 100644 | 100755) ;;
      *)
        scoped_die "Non-regular Git entry under $child."
        ;;
    esac
  done <<< "$entries"
}

function scoped_workflow() {
  local pin="$1" sources="$2" targets_text="${3:-}" runner="${4:-ubuntu-24.04-2c-3g}" line source target anchors=0 actions=0 runners=0
  local dispatches=0 action_inputs=0 uploads=0 in_upload=false upload_uses="" multi=false
  [[ "$runner" =~ ^ubuntu-24\.04-[1-9][0-9]*c-[1-9][0-9]*g$ ]] ||
    scoped_die "Invalid ARC runner: $runner"
  local -a target_list=()
  if [[ -n "$targets_text" ]]; then
    while IFS= read -r target; do
      [[ -n "$target" ]] || continue
      target_list+=("$target")
    done <<< "$targets_text"
  fi
  ((${#target_list[@]} <= 1)) || multi=true
  local anchor='      - name: Build the declared images'
  while IFS= read -r line || [[ -n "$line" ]]; do
    if [[ "$in_upload" == true ]]; then
      if [[ "$line" == '        uses: actions/upload-artifact@'* ]]; then
        upload_uses="$line"
        continue
      fi
      if [[ "$line" == '      - name: Upload the image receipt' ]]; then
        [[ -n "$upload_uses" ]] || scoped_die "Invalid scoped image workflow template."
        for target in "${target_list[@]}"; do
          printf '      - name: Upload the %s image archive\n' "$target"
          printf "        if: fromJSON(steps.images.outputs.archives || '{}')['%s'] != null\n" "$target"
          printf '%s\n' "$upload_uses"
          printf '        with:\n'
          printf "          path: \${{ fromJSON(steps.images.outputs.archives || '{}')['%s'] }}\n" "$target"
          printf '          archive: false\n'
          printf '          retention-days: 1\n'
          printf '          if-no-files-found: error\n'
        done
        in_upload=false
        printf '%s\n' "$line"
        continue
      fi
      continue
    fi
    if [[ "$multi" == true && "$line" == '    inputs:' ]]; then
      dispatches=$((dispatches + 1))
      printf '%s\n' "$line"
      printf '      targets:\n'
      printf '        description: Space-separated image targets to build; empty builds every declared image.\n'
      printf '        required: false\n'
      printf '        default: ""\n'
      printf '        type: string\n'
      continue
    fi
    if [[ "$multi" == true && "$line" == '      - name: Upload the image archive' ]]; then
      uploads=$((uploads + 1))
      in_upload=true
      continue
    fi
    if [[ "$line" == *__ARC_RUNNER__* ]]; then
      runners=$((runners + 1))
    fi
    if [[ "$line" == '        uses: keroack/infra/.github/actions/images@__INFRA_COMMIT__' ]]; then
      actions=$((actions + 1))
    fi
    if [[ "$line" == "$anchor" ]]; then
      anchors=$((anchors + 1))
      while IFS= read -r source; do
        [[ -n "$source" ]] || continue
        printf '      - name: Prepare sibling image source\n        uses: %s\n' "$source"
      done <<< "$sources"
    fi
    line="${line//__INFRA_COMMIT__/$pin}"
    line="${line//__ARC_RUNNER__/$runner}"
    printf '%s\n' "$line"
    if [[ "$multi" == true && "$line" == '          verify-reproducibility: '* ]]; then
      action_inputs=$((action_inputs + 1))
      printf '          targets: ${{ inputs.targets }}\n'
    fi
  done
  [[ "$anchors:$actions:$runners" == 1:1:1 ]] || scoped_die "Invalid scoped image workflow template."
  if [[ "$multi" == true ]]; then
    [[ "$dispatches:$action_inputs:$uploads:$in_upload" == 1:1:1:false && -n "$upload_uses" ]] ||
      scoped_die "Invalid scoped image workflow template."
  fi
}

function image_resolve_targets() {
  local committed="$1" raw="${2:-}" target
  local -a requested=()
  local -A seen=()
  if [[ -z "${raw//[[:space:]]/}" ]]; then
    scoped_jq -er '.images | keys | select(length > 0) | .[]
      | select(test("\\A[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}\\z"))' <<< "$committed"
    return
  fi
  [[ "$raw" != *[$'\r\n']* ]] || scoped_die "targets cannot contain CR or LF."
  read -r -a requested <<< "$raw"
  for target in "${requested[@]}"; do
    [[ "$target" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$ ]] ||
      scoped_die "invalid image target: $target"
    [[ -z "${seen[$target]+x}" ]] ||
      scoped_die "duplicate image target: $target"
    scoped_jq -e --arg target "$target" '.images | has($target)' <<< "$committed" > /dev/null ||
      scoped_die "unknown image target: $target"
    seen["$target"]=1
  done
  scoped_jq -rn '$ARGS.positional | sort[]' --args -- "${!seen[@]}"
}

# Initialize only whole submodules covered by selected targets' plain string build_paths.
# Unselected submodules (such as private third_party/keroack/infra) and scoped siblings stay untouched.
function scoped_sync_whole() (
  local descriptor="$1" commit="$2"
  shift 2
  local inventory path selected targets_json
  local -a whole=()
  (($# > 0)) || return 0
  targets_json="$(scoped_jq -cn '$ARGS.positional' --args -- "$@")" || return 1
  inventory="$(mktemp)" || return 1
  trap 'rm -f -- "$inventory"' EXIT
  scoped_git ls-tree -rtz --full-tree "$commit" > "$inventory"
  scoped_git_view commit < "$inventory"
  while IFS= read -r selected; do
    [[ -n "$selected" ]] || continue
    for path in "${!SCOPED_MODE[@]}"; do
      if [[ "${SCOPED_MODE[$path]}" == 160000 && ("$path" == "$selected" || "$path" == "$selected/"*) ]]; then
        whole+=("$path")
      fi
    done
  done < <(scoped_jq -r --argjson targets "$targets_json" '
    [.images | to_entries[] | select(.key | IN($targets[])) | .value.build_paths[] | strings] | unique[]
  ' <<< "$descriptor")
  if (("${#whole[@]}" == 0)); then
    return 0
  fi
  local unique_whole
  unique_whole="$(scoped_jq -rn '$ARGS.positional | unique[]' --args -- "${whole[@]}")"
  mapfile -t whole <<< "$unique_whole"
  [[ -f .gitmodules && ! -L .gitmodules && -n "${SCOPED_OID[$SCOPED_MODULES]:-}" &&
    "$(scoped_git hash-object --no-filters -- .gitmodules)" == "${SCOPED_OID[$SCOPED_MODULES]}" ]] ||
    scoped_die "Selected submodules require committed .gitmodules bytes."
  scoped_git diff --cached --quiet --ignore-submodules=none "$commit" -- .gitmodules "${whole[@]}" ||
    scoped_die "Selected submodules require committed gitlink and registration records."
  scoped_git submodule update --init --recursive --checkout -- "${whole[@]}"
)

function scoped_descriptor_inputs() {
  local target selection scopes
  while IFS= read -r target; do
    selection="$(scoped_jq -c --arg target "$target" '.images[$target].build_paths' <<< "$1")" || return 1
    scopes="$(scoped_inputs "$selection")" || return 1
    scoped_jq -nc --arg target "$target" --argjson scopes "$scopes" '{($target):$scopes}' || return 1
  done < <(scoped_jq -r '.images | keys[]' <<< "$1") | scoped_jq -sc 'add'
}

function scoped_actions() {
  scoped_jq -r 'map(.repository + "/.github/actions/source@" + .commit) | unique[]'
}

# Called from refresh with the selected Infra scripts and the captured stage inventory.
function scoped_render_index() {
  local schema="$1" template="$2" pin="$3" descriptor inputs parent child tree commit checkout sources="" targets runner
  scoped_git_view index
  [[ "${SCOPED_MODE[$SCOPED_INFRA]:-}" == 160000 && "$pin" == "${SCOPED_OID[$SCOPED_INFRA]}" ]] ||
    scoped_die "The staged Infra gitlink changed while resolving the image workflow."
  descriptor="$(scoped_git cat-file blob "${SCOPED_OID[$SCOPED_DESCRIPTOR]}" | scoped_jq -ce "$schema")"
  if scoped_jq -e 'any(.images[].build_paths[]; type == "object")' <<< "$descriptor" > /dev/null; then
    scoped_registrations
    inputs="$(scoped_descriptor_inputs "$descriptor")"
    while IFS=$'\t' read -r parent commit child tree; do
      checkout="$(scoped_checkout "$parent")"
      [[ -n "$checkout" ]] || scoped_die "Scoped sibling $parent is uninitialized."
      scoped_git_tree "$checkout" "$commit" "$child" "$tree"
    done < <(scoped_jq -r '.[][] | [.gitlink,.commit,.path,.tree] | @tsv' <<< "$inputs")
    sources="$(scoped_jq -c '[.[][]]' <<< "$inputs" | scoped_actions)"
  fi
  runner="$(scoped_jq -r '.runner // "ubuntu-24.04-2c-3g"' <<< "$descriptor")"
  targets="$(scoped_jq -r '.images | keys[]' <<< "$descriptor")"
  scoped_workflow "$pin" "$sources" "$targets" "$runner" <<< "${template%$'\n'}"
}

# act has a normal checkout. Materialize only the declared parents; full
# selections retain recursive checkout, including any of their own nested links.
function scoped_act_sync() (
  local descriptor="$1" commit="$2" inventory inputs parent path selected
  local -a parents=() whole=()
  inventory="$(mktemp)" || return 1
  trap 'rm -f -- "$inventory"' EXIT
  scoped_git ls-tree -rtz --full-tree "$commit" > "$inventory"
  scoped_git_view commit < "$inventory"
  scoped_registrations
  inputs="$(scoped_descriptor_inputs "$descriptor")"
  [[ -f .gitmodules && ! -L .gitmodules &&
    "$(scoped_git hash-object --no-filters -- .gitmodules)" == "${SCOPED_OID[$SCOPED_MODULES]}" ]] ||
    scoped_die "act needs the committed .gitmodules bytes."
  mapfile -t parents < <(scoped_jq -r '[.[][] | .gitlink] | unique[]' <<< "$inputs")
  while IFS= read -r selected; do
    for path in "${!SCOPED_MODE[@]}"; do
      if [[ "${SCOPED_MODE[$path]}" == 160000 && ("$path" == "$selected" || "$path" == "$selected/"*) ]]; then
        whole+=("$path")
      fi
    done
  done < <(scoped_jq -r '[.images[].build_paths[] | strings] | unique[]' <<< "$descriptor")
  scoped_git diff --cached --quiet --ignore-submodules=none "$commit" -- .gitmodules "${parents[@]}" "${whole[@]}" ||
    scoped_die "act needs the committed gitlink and registration records."
  for parent in "${parents[@]}"; do scoped_checkout "$parent" > /dev/null; done
  scoped_git -c submodule.recurse=false submodule update --init --checkout -- "${parents[@]}"
  if (("${#whole[@]}")); then
    scoped_git submodule update --init --recursive --checkout -- "${whole[@]}"
  fi
)

# Name the physical Actions tree through the admitted runner's work/temp layout.
# Cluster owns the prior approval of downloaded actions and the mounted-access proof.
function scoped_readonly_path() {
  local cursor="$1" relative="$2" component
  local -a components=()
  [[ -d "$cursor" && ! -L "$cursor" && -x "$cursor" && ! -w "$cursor" ]] ||
    scoped_die "Expected a read-only downloaded-action store."
  IFS=/ read -r -a components <<< "$relative"
  for component in "${components[@]}"; do
    cursor="$cursor/$component"
    [[ -d "$cursor" && ! -L "$cursor" && -x "$cursor" && ! -w "$cursor" ]] ||
      scoped_die "Unsafe or writable downloaded-action directory: $cursor."
  done
}

function scoped_action_store() {
  local infra="$1" commit="$2" ref="$3" descriptor="$4" pin="${KEROACK_IMAGE_ACTION_REF:-}"
  local temp="${RUNNER_TEMP:-}" expected sources
  local work="${temp%/_temp}"
  local repository="${GITHUB_REPOSITORY:-}"
  [[ "${ACT:-}" != true && "${IMAGE_CONTAINER_CLIENT:-}" == remote &&
    "${GITHUB_ACTION_REPOSITORY:-}" == keroack/infra && "${GITHUB_JOB:-}" == build &&
    "$repository" =~ ^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$ &&
    "${GITHUB_REF:-}" == refs/heads/main && "$ref" == "$GITHUB_REF" && "$descriptor" == .keroack/images.json &&
    ("${GITHUB_EVENT_NAME:-}" == push || "${GITHUB_EVENT_NAME:-}" == workflow_dispatch || "${GITHUB_EVENT_NAME:-}" == workflow_run) &&
    "${GITHUB_WORKFLOW_REF:-}" == "$repository/$SCOPED_WORKFLOW@refs/heads/main" &&
    "${GITHUB_SHA:-}" == "$commit" && "${GITHUB_WORKFLOW_SHA:-}" == "$commit" &&
    "${SCOPED_MODE[$SCOPED_INFRA]:-}" == 160000 &&
    "$pin" =~ ^[0-9a-f]{40}$ && "$pin" == "${SCOPED_OID[$SCOPED_INFRA]}" &&
    "$work" == /* && "$temp" == "$work/_temp" &&
    "${GITHUB_WORKSPACE:-}" == "$work/${repository#*/}/${repository#*/}" &&
    "$PWD" == "$GITHUB_WORKSPACE" && "$(cd -- "$work" && pwd -P)" == "$work" &&
    "$infra" == "$work/_actions/keroack/infra/$pin" &&
    "${GITHUB_ACTION_PATH:-}" == "$infra/.github/actions/images" ]] ||
    scoped_die "Scoped sibling is uninitialized and no admitted hosted action binds its archive."
  scoped_readonly_path "$work/_actions" "keroack/infra/$pin/.github/actions/images" || return 1
  [[ -f "$GITHUB_ACTION_PATH/action.yaml" && ! -L "$GITHUB_ACTION_PATH/action.yaml" &&
    -r "$GITHUB_ACTION_PATH/action.yaml" && ! -w "$GITHUB_ACTION_PATH/action.yaml" ]] ||
    scoped_die "Expected the executing pinned Infra action manifest."
  sources="$(scoped_jq -c '[.[][]]' | scoped_actions)" || return 1
  case "${SCOPED_MODE[$SCOPED_WORKFLOW]:-}" in
    100644 | 100755) ;;
    *)
      scoped_die "The admitted workflow is not a committed regular file."
      ;;
  esac
  local descriptor_blob targets runner
  descriptor_blob="$(scoped_git cat-file blob "${SCOPED_OID[$descriptor]}")" || return 1
  targets="$(scoped_jq -r '.images | keys[]' <<< "$descriptor_blob")" || return 1
  runner="$(scoped_jq -r '.runner // "ubuntu-24.04-2c-3g"' <<< "$descriptor_blob")" || return 1
  expected="$(scoped_git cat-file blob "${SCOPED_OID[$SCOPED_WORKFLOW]}" | scoped_git hash-object --stdin)" || return 1
  [[ "$expected" == "$(scoped_workflow "$pin" "$sources" "$targets" "$runner" < "$infra/$SCOPED_TEMPLATE" | scoped_git hash-object --stdin)" ]] ||
    scoped_die "The admitted workflow differs from the exact pinned image workflow."
  printf '%s/_actions\n' "$work"
}

function scoped_archive() {
  local store="$1" repository="$2" pin="$3" child="$4"
  local root="$repository/$pin" action=".github/actions/source"
  scoped_readonly_path "$store" "$root/$action" || return 1
  local yaml="$store/$root/$action/action.yaml" yml="$store/$root/$action/action.yml"
  if [[ -e "$yaml" || -L "$yaml" ]]; then
    [[ ! -e "$yml" && ! -L "$yml" ]] ||
      scoped_die "Ambiguous pinned sibling action manifest."
    action="$action/action.yaml"
  else
    action="$action/action.yml"
  fi
  [[ -f "$store/$root/$action" && ! -L "$store/$root/$action" &&
    -r "$store/$root/$action" && ! -w "$store/$root/$action" ]] ||
    scoped_die "Expected the pinned sibling action manifest."
  scoped_readonly_path "$store" "$root/$child" || return 1
  printf '%s/%s/%s\n' "$store" "$root" "$child"
}

# Hash the private staged directory with Git's raw object semantics. The archive
# branch copies only regular files and normalizes their mode before hashing.
function scoped_staged_tree() (
  local gitdir="$1" destination="$2" archive="${3:-}" path name kind mode oid
  local -a tree_entries=()
  shopt -s dotglob nullglob
  if [[ -n "$archive" ]]; then
    mkdir -p -- "$destination" || return 1
  fi
  for path in "${archive:-$destination}"/*; do
    name="${path##*/}"
    if [[ "${name,,}" == .git || -L "$path" || (-n "$archive" && -w "$path") ]]; then
      scoped_die "Unsafe selected sibling entry: $path."
    elif [[ -d "$path" ]]; then
      mode=040000 kind=tree
      oid="$(scoped_staged_tree "$gitdir" "$destination/$name" "${archive:+$path}")" || return 1
    elif [[ -f "$path" ]]; then
      kind=blob
      if [[ -n "$archive" ]]; then
        mode=100644
        if ((8#$(stat -c '%a' -- "$path") & 0100)); then mode=100755; fi
        cat -- "$path" > "$destination/$name" && chmod "${mode#100}" -- "$destination/$name" || return 1
      fi
      oid="$(scoped_git --git-dir="$gitdir" hash-object -w --no-filters -- "$destination/$name")" || return 1
      # Derive the receipt witness from the actual staging mode.
      mode=100644
      if ((8#$(stat -c '%a' -- "$destination/$name") & 0100)); then mode=100755; fi
    else
      scoped_die "Non-regular selected sibling entry: $path."
    fi
    tree_entries+=("$mode $kind $oid"$'\t'"$name")
  done
  { if (("${#tree_entries[@]}")); then printf '%s\0' "${tree_entries[@]}"; fi; } |
    scoped_git --git-dir="$gitdir" mktree -z
)

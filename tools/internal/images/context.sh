#!/bin/bash
# Native gap: Git archive does not validate and export selected gitlink trees with their recorded patches.

# shellcheck source=tools/internal/lib/lib.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../lib" && pwd)/lib.sh"

# shellcheck source=tools/internal/images/scoped.sh
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/scoped.sh"

IMAGE_SCOPED_INPUTS='[]'
IMAGE_SCOPED_STORE=""
IMAGE_CONTEXT_ROOT=""
IMAGE_CONTEXT_TREE_OID=""
declare -a IMAGE_CONTEXT_PATHS=() IMAGE_CONTEXT_GITLINK_PATHS=()
declare -a IMAGE_CONTEXT_GITLINK_OIDS=() IMAGE_CONTEXT_PATCH_PATHS=()

function trust_image_gitlink() {
  local directory="$1" physical
  [[ -n "${IMAGE_CONTEXT_TRUST_ROOT:-}" ]] || return 0
  [[ "$directory" == "$IMAGE_CONTEXT_TRUST_ROOT/"* ]] ||
    fail "Selected submodule escapes the explicit repository."
  physical="$(cd -- "$directory" && pwd -P)"
  [[ "$physical" == "$directory" ]] || fail "Selected submodule traverses a symlink."
  trust_git_directory "$physical"
}

# A submodule worktree legitimately carries its recorded <path>.patch, so a
# clean checkout is exactly the pinned gitlink plus that patch.
function verify_image_submodule_worktree() {
  (
    local repository="$1" path="$2" commit="$3" patch_ref="${4:-}"
    local worktree="$repository/$path"
    local index objects copy paths temporary_objects regenerated expected
    if [[ "$(git -C "$worktree" rev-parse HEAD)" != "$commit" ]]; then
      fail "Submodule $path is not checked out at its recorded gitlink."
      return 1
    fi
    index="$(git -C "$worktree" rev-parse --path-format=absolute --git-path index)" || return 1
    objects="$(git -C "$worktree" rev-parse --path-format=absolute --git-path objects)" || return 1
    objects="$(cd -- "$objects" && pwd -P)" || return 1
    copy="$(infra_mktemp image-context-index)" || return 1
    paths="$(infra_mktemp image-context-paths)" || return 1
    temporary_objects="$(infra_mktemp -d image-context-objects)" || return 1
    regenerated="$(infra_mktemp image-context-patch)" || return 1
    expected="$(infra_mktemp image-context-expected)" || return 1
    trap 'rm -rf -- "$temporary_objects"; rm -f -- "$copy" "$paths" "$regenerated" "$expected"' EXIT
    # Rebuild the worktree patch through a scratch index with an isolated
    # object store so hidden index flags and untracked files count and nothing
    # here touches the real index or objects.
    cp -p -- "$index" "$copy" || return 1
    if ! GIT_INDEX_FILE="$copy" git -C "$worktree" ls-files -z > "$paths" ||
      ! GIT_INDEX_FILE="$copy" git -C "$worktree" update-index --no-assume-unchanged \
        -z --stdin < "$paths" ||
      ! GIT_INDEX_FILE="$copy" git -C "$worktree" update-index --no-skip-worktree \
        -z --stdin < "$paths" ||
      ! GIT_INDEX_FILE="$copy" GIT_OBJECT_DIRECTORY="$temporary_objects" \
        GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects" git -C "$worktree" add -N -- . ||
      ! GIT_INDEX_FILE="$copy" GIT_OBJECT_DIRECTORY="$temporary_objects" \
        GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects" git -C "$worktree" \
        diff HEAD --binary --no-ext-diff --no-textconv --output "$regenerated"; then
      return 1
    fi
    if [[ -n "$patch_ref" ]]; then
      git -C "$repository" cat-file blob "$patch_ref" > "$expected" || return 1
      if cmp -s -- "$regenerated" "$expected"; then
        return 0
      fi
      fail "Submodule $path worktree does not match its recorded gitlink plus $path.patch."
      return 1
    fi
    if [[ -s "$regenerated" ]]; then
      fail "Submodule $path worktree is not a clean checkout of its recorded gitlink."
      return 1
    fi
  )
}

function validate_path() {
  local path="$1" wrapped="/$1/"
  [[ -n "$path" && "$path" != /* && "$path" != :* && ! "$path" =~ ^[A-Za-z]: &&
    "$path" != *\\* && "$path" != */ && "$path" != *//* && "$path" != *$'\r'* &&
    "$path" != *$'\t'* && "$path" != *\** && "$path" != *\?* && "$path" != *\[* ]] ||
    fail "Unsafe build path: $path"
  [[ "$path" != . && "$path" != deploy && "$path" != deploy/* ]] ||
    fail "BUILD_PATHS must not cover deploy/: $path"
  [[ "$wrapped" != */../* && "$wrapped" != */./* && "$wrapped" != */.git/* ]] ||
    fail "Unsafe build path: $path"
}

function selected_path_covers() {
  local candidate="$1" selected
  for selected in "${IMAGE_CONTEXT_PATHS[@]}"; do
    [[ "$candidate" == "$selected" || "$candidate" == "$selected"/* ]] && return 0
  done
  return 1
}

function tree_mode() {
  local path="$1" record
  record="$(git -C "$IMAGE_CONTEXT_ROOT" ls-tree --full-tree "$COMMIT_OID" -- "$path")"
  [[ -n "$record" ]] || return 1
  printf '%s\n' "${record%% *}"
}

function selected_paths_are_clean() {
  (
    local index copy paths selected_status
    index="$(git -C "$IMAGE_CONTEXT_ROOT" rev-parse --path-format=absolute --git-path index)" || return 1
    copy="$(infra_mktemp image-context-index)" || return 1
    paths=""
    trap 'rm -f -- "$copy" "$paths"' EXIT
    paths="$(infra_mktemp image-context-paths)" || return 1
    cp -p -- "$index" "$copy" || return 1
    GIT_INDEX_FILE="$copy" git -C "$IMAGE_CONTEXT_ROOT" ls-files -z -- \
      "${IMAGE_CONTEXT_PATHS[@]}" > "$paths" || return 1
    GIT_INDEX_FILE="$copy" git -C "$IMAGE_CONTEXT_ROOT" update-index \
      --no-assume-unchanged -z --stdin < "$paths" || return 1
    GIT_INDEX_FILE="$copy" git -C "$IMAGE_CONTEXT_ROOT" update-index \
      --no-skip-worktree -z --stdin < "$paths" || return 1
    selected_status="$(
      GIT_INDEX_FILE="$copy" git -C "$IMAGE_CONTEXT_ROOT" status \
        --porcelain=v1 --untracked-files=all --ignore-submodules=all -- \
        "${IMAGE_CONTEXT_PATHS[@]}"
    )" || return 1
    [[ -z "$selected_status" ]] || return 1
    GIT_INDEX_FILE="$copy" git -C "$IMAGE_CONTEXT_ROOT" diff --cached --quiet \
      "$COMMIT_OID" -- "${IMAGE_CONTEXT_PATHS[@]}"
  )
}

function prepare_image_context() {
  : "${COMMIT_OID:?COMMIT_OID must be set}" "${BUILD_PATHS:?BUILD_PATHS must be set}"
  local head path mode record metadata oid gitlink_path patch_path patch_mode patch_size patch_ref
  IMAGE_CONTEXT_PATHS=() IMAGE_CONTEXT_GITLINK_PATHS=()
  IMAGE_CONTEXT_GITLINK_OIDS=() IMAGE_CONTEXT_PATCH_PATHS=()
  IMAGE_CONTEXT_ROOT="$(repo_root)" || return 1
  IMAGE_CONTEXT_ROOT="$(cd -- "$IMAGE_CONTEXT_ROOT" && pwd -P)" || return 1
  head="$(git -C "$IMAGE_CONTEXT_ROOT" rev-parse --verify 'HEAD^{commit}')"
  [[ "$COMMIT_OID" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ && "$COMMIT_OID" == "$head" ]] ||
    fail "COMMIT_OID must be the checked-out full commit ($head)."

  while IFS= read -r path || [[ -n "$path" ]]; do
    [[ -n "$path" ]] || fail "BUILD_PATHS contains an empty entry."
    validate_path "$path"
    IMAGE_CONTEXT_PATHS+=("$path")
  done < <(printf '%s' "$BUILD_PATHS")
  ((${#IMAGE_CONTEXT_PATHS[@]})) || fail "BUILD_PATHS must select at least one path."

  for path in "${IMAGE_CONTEXT_PATHS[@]}"; do
    mode="$(tree_mode "$path")" || fail "BUILD_PATHS entry selects no Git records: $path"
    [[ "$mode" != 120000 ]] || fail "BUILD_PATHS entry must not be a symlink: $path"
  done
  selected_paths_are_clean || fail "Selected build paths are dirty."

  while IFS= read -r -d '' record; do
    metadata="${record%%$'\t'*}"
    gitlink_path="${record#*$'\t'}"
    read -r mode _ oid <<< "$metadata"
    [[ "$mode" == 160000 ]] || continue
    trust_image_gitlink "$IMAGE_CONTEXT_ROOT/$gitlink_path"
    patch_path="$gitlink_path.patch"
    patch_size=0
    if git -C "$IMAGE_CONTEXT_ROOT" cat-file -e "$COMMIT_OID:$patch_path" 2> /dev/null; then
      patch_mode="$(tree_mode "$patch_path")"
      [[ "$patch_mode" == 100644 || "$patch_mode" == 100755 ]] ||
        fail "Submodule patch must be a regular file: $patch_path"
      patch_size="$(git -C "$IMAGE_CONTEXT_ROOT" cat-file -s "$COMMIT_OID:$patch_path")"
    fi
    patch_ref=""
    if ((patch_size)); then
      selected_path_covers "$patch_path" ||
        fail "Recorded patch $patch_path is outside BUILD_PATHS; add it or its parent directory."
      patch_ref="$COMMIT_OID:$patch_path"
    else
      patch_path=""
    fi
    verify_image_submodule_worktree "$IMAGE_CONTEXT_ROOT" "$gitlink_path" "$oid" "$patch_ref" ||
      fail "Submodule under BUILD_PATHS is not in its recorded state: $gitlink_path"
    verify_nested_image_submodules "$IMAGE_CONTEXT_ROOT/$gitlink_path" "$oid"
    IMAGE_CONTEXT_GITLINK_PATHS+=("$gitlink_path")
    IMAGE_CONTEXT_GITLINK_OIDS+=("$oid")
    IMAGE_CONTEXT_PATCH_PATHS+=("$patch_path")
  done < <(
    git -C "$IMAGE_CONTEXT_ROOT" ls-tree -rz --full-tree "$COMMIT_OID" \
      -- "${IMAGE_CONTEXT_PATHS[@]}"
  )

  # shellcheck disable=SC2034 # Context identity is consumed by reference and recipe callers.
  IMAGE_CONTEXT_TREE_OID="$(
    {
      git -C "$IMAGE_CONTEXT_ROOT" ls-tree -rz --full-tree "$COMMIT_OID" \
        -- "${IMAGE_CONTEXT_PATHS[@]}"
      if [[ "$IMAGE_SCOPED_INPUTS" != '[]' ]]; then
        printf '%s\0%s\0' keroack-scoped-image-inputs-v1 "$IMAGE_SCOPED_INPUTS"
      fi
    } | git -C "$IMAGE_CONTEXT_ROOT" hash-object --stdin
  )"
}

function verify_nested_image_submodules() {
  local repository="$1" commit="$2"
  local record metadata mode oid path patch_mode patch_size patch_ref
  while IFS= read -r -d '' record; do
    metadata="${record%%$'\t'*}"
    path="${record#*$'\t'}"
    read -r mode _ oid <<< "$metadata"
    [[ "$mode" == 160000 ]] || continue
    trust_image_gitlink "$repository/$path"
    patch_size=0
    if git -C "$repository" cat-file -e "$commit:$path.patch" 2> /dev/null; then
      patch_mode="$(git -C "$repository" ls-tree --full-tree "$commit" -- "$path.patch")"
      patch_mode="${patch_mode%% *}"
      [[ "$patch_mode" == 100644 || "$patch_mode" == 100755 ]] ||
        fail "Nested submodule patch must be a regular file: $path.patch"
      patch_size="$(git -C "$repository" cat-file -s "$commit:$path.patch")"
    fi
    patch_ref=""
    if ((patch_size)); then
      patch_ref="$commit:$path.patch"
    fi
    verify_image_submodule_worktree "$repository" "$path" "$oid" "$patch_ref" ||
      fail "Nested submodule is not in its recorded state: $path"
    verify_nested_image_submodules "$repository/$path" "$oid"
  done < <(git -C "$repository" ls-tree -rz --full-tree "$commit")
}

function export_git_tree() {
  (
    local repository="$1" commit="$2" destination="$3"
    shift 3
    local record metadata mode oid path records="" index=""
    local -a link_paths=() directories=()
    trap '[[ -z "$records" ]] || rm -f -- "$records"; [[ -z "$index" ]] || rm -f -- "$index"' EXIT
    records="$(infra_mktemp image-context-records)"
    # Scoped callers pass a complete tree. Preserve even explicit empty directories.
    (($# != 0)) || directories=(-t)
    git -C "$repository" ls-tree -rz -r "${directories[@]}" --full-tree "$commit" -- "$@" > "$records"
    while IFS= read -r -d '' record; do
      metadata="${record%%$'\t'*}"
      path="${record#*$'\t'}"
      read -r mode _ oid <<< "$metadata"
      case "$mode" in
        100644 | 100755)
          mkdir -p -- "$destination/$(dirname -- "$path")"
          git -C "$repository" cat-file blob "$oid" > "$destination/$path"
          chmod "${mode#100}" -- "$destination/$path"
          ;;
        120000) link_paths+=("$path") ;;
        040000 | 160000) mkdir -p -- "$destination/$path" ;;
        *) fail "Unsupported Git mode in image context: $mode $path" ;;
      esac
    done < "$records"
    ((${#link_paths[@]})) || exit 0
    index="$(infra_mktemp image-context-links)"
    rm -f -- "$index"
    GIT_INDEX_FILE="$index" git -C "$repository" read-tree "$commit"
    printf '%s\0' "${link_paths[@]}" |
      GIT_INDEX_FILE="$index" git -C "$repository" -c core.symlinks=true checkout-index \
        --force --stdin -z --prefix="$destination/"
  )
}

function export_image_submodule() {
  local repository="$1" commit="$2" destination="$3"
  local record metadata mode oid path patch_mode
  export_git_tree "$repository" "$commit" "$destination" .
  while IFS= read -r -d '' record; do
    metadata="${record%%$'\t'*}"
    path="${record#*$'\t'}"
    read -r mode _ oid <<< "$metadata"
    [[ "$mode" == 160000 ]] || continue
    export_image_submodule "$repository/$path" "$oid" "$destination/$path"
    if git -C "$repository" cat-file -e "$commit:$path.patch" 2> /dev/null; then
      patch_mode="$(git -C "$repository" ls-tree "$commit" -- "$path.patch")"
      [[ "$patch_mode" == "100644 "* || "$patch_mode" == "100755 "* ]] ||
        fail "Nested submodule patch must be a committed regular file: $path.patch"
      if [[ "$(git -C "$repository" cat-file -s "$commit:$path.patch")" != 0 ]]; then
        git -C "$repository" cat-file blob "$commit:$path.patch" |
          git -C "$destination/$path" apply --binary --whitespace=nowarn -
      fi
    fi
  done < <(git -C "$repository" ls-tree -rz --full-tree "$commit")
}

function export_scoped_inputs() (
  local destination="$1" gitdir parent repository commit child tree checkout observed archive
  local -A checked=()
  [[ "$IMAGE_SCOPED_INPUTS" != '[]' ]] || return 0
  gitdir="$(infra_mktemp -d image-scoped-objects)"
  trap 'rm -rf -- "$gitdir"' EXIT
  scoped_git init --quiet --bare --template= --object-format=sha1 "$gitdir"
  while IFS=$'\t' read -r parent repository commit child tree; do
    checkout="$(scoped_checkout "$parent")"
    archive=""
    if [[ -n "$checkout" ]]; then
      if [[ -z "${checked[$parent]+x}" ]]; then
        trust_image_gitlink "$checkout"
        verify_image_submodule_worktree "$IMAGE_CONTEXT_ROOT" "$parent" "$commit" ||
          fail "Scoped sibling is not a clean checkout of the selected pin: $parent."
        checked["$parent"]=1
      fi
      scoped_git_tree "$checkout" "$commit" "$child" "$tree"
      mkdir -p -- "$destination/$parent/$child"
      export_git_tree "$checkout" "$tree" "$destination/$parent/$child"
    else
      [[ -n "$IMAGE_SCOPED_STORE" ]] ||
        fail "Scoped sibling $parent is uninitialized and has no admitted hosted archive."
      archive="$(scoped_archive "$IMAGE_SCOPED_STORE" "$repository" "$commit" "$child")"
    fi
    observed="$(scoped_staged_tree "$gitdir" "$destination/$parent/$child" "$archive")"
    [[ "$observed" == "$tree" ]] ||
      fail "Staged Git tree witness differs for $parent/$child."
  done < <(scoped_jq -r '.[] | [.gitlink, .repository, .commit, .path, .tree] | @tsv' <<< "$IMAGE_SCOPED_INPUTS")
)

function export_context() {
  (($# == 1)) || {
    usage >&2
    return 1
  }
  prepare_image_context
  local destination="$1" parent temporary="" path oid patch index marker nested
  [[ ! -e "$destination" && ! -L "$destination" ]] ||
    fail "Image context destination already exists: $destination"
  parent="$(dirname -- "$destination")"
  [[ -d "$parent" && ! -L "$parent" ]] ||
    fail "Image context parent must be a regular directory: $parent"

  (
    temporary="$(mktemp -d "$parent/.keroack-image-context.XXXXXX")"
    trap '[[ -z "$temporary" ]] || rm -rf -- "$temporary"' EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    export_git_tree "$IMAGE_CONTEXT_ROOT" "$COMMIT_OID" "$temporary" \
      "${IMAGE_CONTEXT_PATHS[@]}"
    for ((index = 0; index < ${#IMAGE_CONTEXT_GITLINK_PATHS[@]}; index++)); do
      path="${IMAGE_CONTEXT_GITLINK_PATHS[$index]}"
      oid="${IMAGE_CONTEXT_GITLINK_OIDS[$index]}"
      patch="${IMAGE_CONTEXT_PATCH_PATHS[$index]}"
      [[ ! -L "$temporary/$path" ]] || fail "Exported submodule path is a symlink: $path"
      mkdir -p -- "$temporary/$path"
      export_image_submodule "$IMAGE_CONTEXT_ROOT/$path" "$oid" "$temporary/$path"
      if [[ -n "$patch" ]]; then
        git -C "$IMAGE_CONTEXT_ROOT" show "$COMMIT_OID:$patch" |
          git -C "$temporary/$path" apply --binary --whitespace=nowarn -
      fi
    done
    export_scoped_inputs "$temporary"
    marker="$(mktemp "$temporary/.keroack-publish.XXXXXX")"
    marker="${marker##*/}"
    mv -n -- "$temporary" "$destination"
    [[ ! -e "$temporary" && ! -L "$temporary" ]] ||
      fail "Image context destination appeared during publication: $destination"
    nested="$destination/${temporary##*/}"
    if [[ -f "$nested/$marker" && ! -L "$nested/$marker" ]]; then
      temporary="$nested"
      fail "Image context destination appeared during publication: $destination"
    fi
    [[ -f "$destination/$marker" && ! -L "$destination/$marker" ]] ||
      fail "Could not verify published image context: $destination"
    rm -f -- "$destination/$marker"
    temporary=""
  )
}

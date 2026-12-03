#!/bin/bash
# Native gap: Git does not bind GitHub's remote action reference and a lane's planned pin to the consumer gitlink.
set -euo pipefail

die() {
  echo "error: $*" >&2
  exit 1
}

clean_git() {
  local dir="$1"
  shift
  # shellcheck disable=SC2046
  (unset $(git rev-parse --local-env-vars) && git --no-replace-objects --no-optional-locks -C "$dir" "$@")
}

real_dir() { (cd -- "$1" && pwd -P) 2> /dev/null; }

(($# == 2 || $# == 3)) || die "expected 2 or 3 arguments"
root_arg="$1"
action_ref="$2"
entry_pin="${3:-}"
check_entry=$(($# == 3))
[[ -n "$root_arg" && -d "$root_arg" ]] || die "${root_arg:-root} must be a directory"
root="$(real_dir "$root_arg")" || die "unable to resolve $root_arg"
action_root="$(real_dir "${BASH_SOURCE[0]%/*}/../..")" || die "unable to resolve action checkout"

git_info="$(clean_git "$root" rev-parse --is-inside-work-tree --show-toplevel 2> /dev/null)" ||
  die "$root must be a Git checkout"
[[ "${git_info%%$'\n'*}" == true && "$(real_dir "${git_info#*$'\n'}")" == "$root" ]] ||
  die "$root must be a Git checkout root"

if [[ "$root" == "$action_root" ]]; then
  head="$(clean_git "$root" rev-parse --verify -q HEAD)" || die "$root has no HEAD commit"
  [[ -z "$action_ref" || "$action_ref" == "$head" ]] ||
    die "the Infra action reference $action_ref does not match HEAD $head"
  ((! check_entry)) || [[ "$entry_pin" == "$head" ]] ||
    die "the lane was planned by Infra ${entry_pin:-unknown}, not this job's pinned $head"
  printf '%s\n' "$root"
  exit 0
fi

mapfile -d '' -t stage_rows < <(clean_git "$root" ls-files --stage -z -- third_party/keroack/infra)
pattern=$'^160000 ([0-9a-f]{40}) 0\tthird_party/keroack/infra$'
((${#stage_rows[@]} == 1)) && [[ "${stage_rows[0]}" =~ $pattern ]] ||
  die "third_party/keroack/infra requires a recorded stage-zero gitlink"
pin="${BASH_REMATCH[1]}"
[[ "$action_ref" == "$pin" ]] ||
  die "the Infra action reference ${action_ref:-unknown} does not match the consumer gitlink $pin"

for dir in third_party third_party/keroack third_party/keroack/infra; do
  [[ ! -L "$root/$dir" ]] || die "expected $dir not to be a symbolic link"
  [[ -d "$root/$dir" ]] || die "$dir must be a physical directory; run: git submodule update --init --recursive"
done
checkout="$root/third_party/keroack/infra"
store_msg="third_party/keroack/infra must use the registered keroack/infra submodule Git directory"
checkout_top="$(clean_git "$checkout" rev-parse --show-toplevel 2> /dev/null)" ||
  die "third_party/keroack/infra must be its own repository"
[[ "$(real_dir "$checkout_top")" == "$checkout" ]] ||
  die "third_party/keroack/infra must be its own repository"

actual_store="$(clean_git "$checkout" rev-parse --path-format=absolute --git-dir 2> /dev/null)" || die "$store_msg"
expected_store="$(clean_git "$root" rev-parse --path-format=absolute --git-path modules/keroack/infra 2> /dev/null)" || die "$store_msg"
[[ -f "$checkout/.git" && ! -L "$checkout/.git" && -d "$expected_store" && ! -L "$expected_store" ]] || die "$store_msg"
expected_physical="$(real_dir "$expected_store")" || die "$store_msg"
[[ "$(real_dir "$actual_store")" == "$expected_physical" ]] || die "$store_msg"

clean_git "$root" --git-dir="$expected_physical" --work-tree="$expected_physical" cat-file -e "${pin}^{commit}" 2> /dev/null ||
  die "this checkout's Git directory holds no commit $pin for its submodule keroack/infra; run: git submodule update --init --recursive"
head="$(clean_git "$checkout" rev-parse --verify -q HEAD 2> /dev/null)" || die "third_party/keroack/infra has no HEAD commit"
[[ "$head" == "$pin" ]] || die "the pinned Infra differs from its gitlink ($head != $pin)"
status="$(clean_git "$checkout" status --porcelain=v1 --untracked-files=all --ignore-submodules=none)" ||
  die "unable to inspect third_party/keroack/infra"
[[ -z "$status" ]] || die "third_party/keroack/infra holds changes its commit does not"
((! check_entry)) || [[ "$entry_pin" == "$pin" ]] ||
  die "the lane was planned by Infra ${entry_pin:-unknown}, not this job's pinned $pin"
printf '%s\n' "$checkout"

#!/bin/bash
# Native gap: mktemp does not validate ownership and write permissions of Infra's shared temporary parent.

# Print Infra's per-user temporary root, `${TMPDIR:-/tmp}/infra`, creating it private. The
# fixed name is shared by every user of the host, so a link, another user's directory, or one
# others can write is refused.
function infra_temporary_root() {
  local infra_temporary="${TMPDIR:-/tmp}" infra_mode=""
  infra_temporary="${infra_temporary%/}/infra"
  [[ -e "$infra_temporary" || -L "$infra_temporary" ]] ||
    mkdir -m 700 -- "$infra_temporary" 2> /dev/null || true
  [[ -L "$infra_temporary" || ! -d "$infra_temporary" ]] ||
    infra_mode="$(ls -ld -- "$infra_temporary")"
  if [[ -z "$infra_mode" || ! -O "$infra_temporary" ]] ||
    [[ "${infra_mode:5:1}" == w || "${infra_mode:8:1}" == w ]]; then
    printf 'error: temporary root is not a private directory: %s\n' "$infra_temporary" >&2
    return 1
  fi
  printf '%s\n' "$infra_temporary"
}

# Create `<root>/NAME.XXXXXX` with mktemp, passing its leading options such as -d. NAME may
# start with directories inside the root, such as scratch/NAME.
function infra_mktemp() {
  local infra_name="${*: -1}" infra_temporary
  infra_temporary="$(infra_temporary_root)" || return 1
  mkdir -p -- "$(dirname -- "$infra_temporary/$infra_name")" || return 1
  mktemp "${@:1:$#-1}" "$infra_temporary/$infra_name.XXXXXX"
}

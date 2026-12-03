#!/bin/bash
# Native gap: Shell command lookup does not resolve this skill's bundled screenshot diagnostic.

# One-command, fresh-shell proof that the skill works end to end.
#   ./selftest.sh          human-readable
#   ./selftest.sh --json   machine-readable
set -euo pipefail
unset CDPATH
SELF=$0
while [ -L "$SELF" ]; do
  # shellcheck disable=SC2012  # symlink-chain walk must work where readlink -f does not
  _l=$(ls -ld -- "$SELF" | sed 's/.*-> //')
  case $_l in
    /*) SELF=$_l ;;
    *) SELF=$(dirname -- "$SELF")/$_l ;;
  esac
done
HERE=$(cd -- "$(dirname -- "$SELF")" && pwd)
exec "$HERE/binx/agent-shot" selftest "$@"

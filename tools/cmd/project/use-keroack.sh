# Native gap: direnv needs a sourceable bridge to the engine's environment and watch records.
# shellcheck shell=bash
# Keroack's direnv library. A project's .envrc loads it with source_env from the view of the
# Infra commit the checkout selects, which its hook adapter names (.agents/hooks/run.sh view),
# and calls `use keroack` from the project root; loading it defines use_keroack and changes no
# variable. That commit's engine writes the environment as direnv stdlib calls: what to watch,
# the installed packages and the cache families, PROJECT_VERSION and the project's virtual
# environment. It loads no secrets, and checks nothing of where it runs: a view is the commit's
# files, kept in the checkout's Git directory.

# direnv's source_env sources this file from its own directory and BASH_SOURCE names it
# relative to there, so the Infra root resolves while loading; a shell variable, it never
# reaches the environment.
_keroack_infra="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)"

use_keroack() {
  local script
  if script="$(unset BASH_ENV ENV && bash -- "${_keroack_infra:?}/provision/packages.sh" env --format direnv --cache --root "$PWD")"; then
    eval "$script"
  else
    log_status "package defaults unavailable - run 'bash setup.sh development'"
  fi
}

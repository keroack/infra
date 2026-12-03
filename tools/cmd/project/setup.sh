#!/bin/bash
# Native gap: the engine does not orchestrate project provisioning, dependency sync and hook installation.

set -euo pipefail

readonly INFRA_PATH="third_party/keroack/infra"

declare ROOT="" INFRA_ROOT="" PLAN=""

function usage() {
  printf '%s\n' \
    "Project setup tasks" \
    "" \
    "Usage: $ROOT/setup.sh <task> [options]" \
    "" \
    "  install [selection/options]  provision the plan capabilities, or an explicit selection" \
    "  development [--elevation ask|never|allow]  provision, sync and install the hooks" \
    "  warm                       fetch what the project needs at its pins, then run local CI once" \
    "  doctor --offline           what an offline run would miss; drift in the files config apply" \
    "                             writes; the Go module cache's size" \
    "  refresh [--check]          rewrite the Infra-owned files, or report where they drift" \
    "  bump COMMIT                move the Infra pin, then report drift" \
    "" \
    "The tools answer the rest themselves: $INFRA_PATH/provision/packages.sh install|plan|verify" \
    "provisions, act runs the lanes as CI does (one alone: KEROACK_LANE=ID git act" \
    "workflow_dispatch -W .github/workflows/quality.yaml), and packages.sh project classify|test" \
    "sorts paths and runs given tests."
}

# Exits rather than returns: a task such as verify runs others in AND-OR lists, where errexit
# does not apply.
function die() {
  echo "error: $*" >&2
  exit 1
}

function require_command() {
  local name="$1"
  command -v "$name" > /dev/null 2>&1 || die "$name is required"
}

function require_regular_file() {
  local relative="$1"
  [[ -f "$ROOT/$relative" && ! -L "$ROOT/$relative" ]] ||
    die "$relative must be a regular, non-symlinked file"
}

function require_infra_file() {
  local relative="$1" parent="${1%/*}"
  [[ -d "$INFRA_ROOT/$parent" && ! -L "$INFRA_ROOT/$parent" ]] ||
    die "$INFRA_PATH/$parent must be a regular, non-symlinked directory"
  [[ -f "$INFRA_ROOT/$relative" && ! -L "$INFRA_ROOT/$relative" ]] ||
    die "$INFRA_PATH/$relative must be a regular non-symlinked file"
}

# Infra checks itself from its own root, and carries no stubs or pin of its own.
function is_infra() {
  [[ "$ROOT" == "$INFRA_ROOT" ]]
}

# Runs commands at their paths, each in its own bash, one entry per NUL-terminated record of
# the jq filter over the plan (or the given JSON): the path of each run, then its command.
function run_planned() {
  local filter="$1" path command
  local -a records=()
  mapfile -d '' -t records < <(jq -j "$filter" <<< "${2:-$PLAN}")
  (
    # A Git hook's context belongs to the repository it runs in, not to the tools these run.
    # shellcheck disable=SC2046
    unset $(git rev-parse --local-env-vars)
    for ((index = 0; index < ${#records[@]}; index += 2)); do
      path="${records[index]}" command="${records[index + 1]}"
      (cd -- "$ROOT/$path" && bash -euo pipefail -c "$command")
    done
  )
}

# Each task's pinned sources, physical and present before anything runs; the stub has checked
# the checkout.
function require_task_files() {
  local action="$1" relative parent
  local -a files=()
  ! is_infra || return 0
  case "$action" in
    install | development | warm | doctor) files+=(install.sh provision/packages.sh scaffold/templates/registry.toml) ;;
    refresh | verify | bump) files+=(provision/packages.sh scaffold/templates/registry.toml) ;;
  esac
  for relative in "${files[@]}"; do
    parent="${relative%/*}"
    [[ "$parent" == "$relative" ]] || [[ -d "$INFRA_ROOT/$parent" && ! -L "$INFRA_ROOT/$parent" ]] ||
      die "$INFRA_PATH/$parent must be a regular, non-symlinked directory"
    [[ -f "$INFRA_ROOT/$relative" && ! -L "$INFRA_ROOT/$relative" ]] ||
      die "$INFRA_PATH/$relative must be a regular, non-symlinked file"
  done
}

# Git's own command checks every submodule out at its gitlink, at every depth.
function sync_infra() {
  is_infra || git -C "$ROOT" submodule update --init --recursive
}

function run_packages() {
  local -a forwarded=()
  require_infra_file provision/packages.sh
  capture_packages project install-args --root "$ROOT" -- "${@:2}" ||
    die "unable to plan the project's installation"
  mapfile -d '' -t forwarded < "$PACKAGE_CAPTURE"
  clear_packages_capture
  bash -- "$INFRA_ROOT/provision/packages.sh" "${forwarded[@]}"
}

# Keep complete engine output in a private file, including across exit or interruption.
function capture_packages() {
  PACKAGE_CAPTURE="$(mktemp)" || return 1
  trap 'rm -f -- "$PACKAGE_CAPTURE"' EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  bash -- "$INFRA_ROOT/provision/packages.sh" "$@" > "$PACKAGE_CAPTURE"
}

function clear_packages_capture() {
  rm -f -- "$PACKAGE_CAPTURE"
  trap - EXIT HUP INT TERM
}

function activate_managed() {
  capture_packages env --format sh || die "the selected managed tool environment is unavailable"
  # shellcheck disable=SC1090
  source "$PACKAGE_CAPTURE"
  clear_packages_capture
}

function require_jq() {
  command -v jq > /dev/null 2>&1 && return 0
  activate_managed
  if ! command -v jq > /dev/null 2>&1; then
    case "$1" in
      install | development | warm)
        bash -- "$INFRA_ROOT/provision/packages.sh" install --capability jq --elevation never
        activate_managed
        ;;
    esac
  fi
  command -v jq > /dev/null 2>&1 || die "jq is required; run 'bash setup.sh development'"
}

# The machine's cache families, so what setup installs lands where the environment's does;
# records are read as data, never evaluated.
function export_cache_env() {
  local snapshot key index
  local -a records=()
  snapshot="$(mktemp)" || return 1
  if ! bash -- "$INFRA_ROOT/provision/packages.sh" cache env --format nul > "$snapshot"; then
    rm -f -- "$snapshot"
    return 1
  fi
  mapfile -d '' -t records < "$snapshot"
  rm -f -- "$snapshot"
  ((${#records[@]} >= 2 && ${#records[@]} % 2 == 0)) || return 1
  [[ "${records[-2]}" == DONE && -z "${records[-1]}" ]] || return 1
  for ((index = 0; index < ${#records[@]} - 2; index += 2)); do
    key="${records[index]}"
    [[ "$key" != WATCH_FILE ]] || continue
    [[ "$key" =~ ^[A-Za-z_][A-Za-z0-9_]*$ && "$key" != PATH && "$key" != DONE ]] || return 1
    export "$key=${records[index + 1]}"
  done
}

# Moves the Infra pin, the gitlink being the only one, to the given commit, then reports drift
# with the new pin's own setup.
function bump_pin() {
  local commit="${1:-}" old
  (($# == 1)) && [[ "$commit" =~ ^[0-9a-f]{40}$ ]] || die "bump takes one full Infra commit"
  ! is_infra || die "Infra has no pin of its own"
  bash -- "$INFRA_ROOT/provision/packages.sh" project describe --root "$ROOT" > /dev/null ||
    die "unable to validate .keroack/project.toml"
  old="$(git -C "$ROOT" rev-parse ":$INFRA_PATH")" || die "unable to read the $INFRA_PATH gitlink"
  if [[ "$old" != "$commit" ]]; then
    [[ -z "$(git -C "$INFRA_ROOT" status --porcelain --untracked-files=all)" ]] ||
      die "$INFRA_PATH worktree is not clean"
    git -C "$INFRA_ROOT" cat-file -e "$commit^{commit}" 2> /dev/null ||
      git -C "$INFRA_ROOT" fetch -q --no-tags origin "$commit" ||
      die "unable to fetch $commit into $INFRA_PATH"
    git -C "$INFRA_ROOT" checkout -q --detach "$commit"
    git -C "$ROOT" add -- "$INFRA_PATH"
  fi
  echo "Infra is pinned at $commit; commit the gitlink."
  exec bash -- "$INFRA_ROOT/tools/cmd/project/setup.sh" "$ROOT" refresh --check
}

# Everything an offline run needs, fetched by each tool at the project's pins: the provisioned
# tools and locked dependencies (development), what the plan's warm steps fetch, then one online
# local CI run of the checkout, Infra's quality job or the project's stub, for what its jobs keep
# (actions, images, the toolchains and hook environments of the runner image).
function run_warm() {
  (($# == 0)) || die "warm takes no arguments"
  setup_development never
  export_cache_env || die "the cache configuration is invalid"
  bash -- "$INFRA_ROOT/provision/packages.sh" project artifacts --root "$ROOT" > /dev/null
  run_planned '.warm[] | "\(.path)\u0000\(.run)\u0000"'
  cd -- "$ROOT"
  exec bash -c "$(jq -r '.commands.ci' <<< "$PLAN")"
}

# What an offline run would miss, asked of each tool's own offline mode on this host (its
# caches are the ones jobs mount) by the plan's doctor steps, then of the engine for the
# artifacts the project declares and for what jobs keep; whether the files config apply writes
# still hold what it would write; and the size of Go's module cache, which only Go's own full
# clean empties, when the operator chooses.
function run_doctor() {
  local status=0 index artifacts modules
  local -a checks=()
  [[ $# -eq 1 && "$1" == --offline ]] || die "doctor takes --offline"
  export_cache_env || die "the cache configuration is invalid"
  mapfile -d '' -t checks < <(jq -j '.doctor[] | "\(.path)\u0000\(.what)\u0000\(.run)\u0000"' <<< "$PLAN")
  for ((index = 0; index < ${#checks[@]}; index += 3)); do
    if (cd -- "$ROOT/${checks[index]}" && bash -euo pipefail -c "${checks[index + 2]}") > /dev/null 2>&1; then
      printf 'offline: ok %s\n' "${checks[index + 1]}"
    else
      printf 'offline: missing %s\n' "${checks[index + 1]}"
      status=1
    fi
  done
  if artifacts="$(bash -- "$INFRA_ROOT/provision/packages.sh" project artifacts --root "$ROOT" --offline 2> /dev/null)"; then
    [[ -z "$artifacts" ]] || echo "offline: ok the declared artifacts"
  else
    echo "offline: missing the declared artifacts"
    status=1
  fi
  # Local CI runs the plan and its lanes, every job through the pinned Infra's plan and lane
  # actions: an offline run of it needs the actions those reach, not every workflow job's.
  bash -- "$INFRA_ROOT/provision/packages.sh" act doctor --root "$ROOT" \
    --workflow "$INFRA_ROOT/.github/actions/plan/action.yaml" \
    --workflow "$INFRA_ROOT/.github/actions/lane/action.yaml" || status=1
  ((status == 0)) || echo "Run 'bash setup.sh warm' online to fetch what is missing."
  bash -- "$INFRA_ROOT/provision/packages.sh" config apply --check || status=1
  modules="$(du -sh -- "$GOMODCACHE" 2> /dev/null)" || modules=0
  echo "go-mod: ${modules%%[[:space:]]*} in $GOMODCACHE; 'go clean -modcache' empties it"
  return "$status"
}

function install_hooks() {
  require_infra_file tools/cmd/project/install-git-hooks.py
  uv run --directory "$ROOT" --locked python "$INFRA_ROOT/tools/cmd/project/install-git-hooks.py" "$ROOT" "$INFRA_ROOT"
}

function preflight_development() {
  local relative
  require_command bash
  require_command git
  while IFS= read -r relative; do
    require_regular_file "$relative"
  done < <(jq -r '.requires[]' <<< "$PLAN")
}

function development_elevation() {
  local elevation=ask
  if (($#)); then
    case "$1" in
      --elevation)
        (($# == 2)) || die "development accepts only --elevation ask|never|allow"
        elevation="$2"
        ;;
      --elevation=*)
        (($# == 1)) || die "development accepts only --elevation ask|never|allow"
        elevation="${1#--elevation=}"
        ;;
      *) die "development accepts only --elevation ask|never|allow" ;;
    esac
  fi
  case "$elevation" in ask | never | allow) ;; *) die "invalid elevation policy: $elevation" ;; esac
  printf '%s\n' "$elevation"
}

function setup_development() {
  local elevation="$1"
  preflight_development
  sync_infra
  run_packages install --elevation "$elevation"
  activate_managed
  export_cache_env || die "the cache configuration is invalid"
  [[ -n "${UV_PYTHON:-}" && -f "$UV_PYTHON" ]] ||
    die "the provisioner did not publish its exact managed Python interpreter"
  # The plan's sync, with the project's hooks, installs the locked dependencies; uv reads the
  # exact interpreter from UV_PYTHON.
  UV_PYTHON_DOWNLOADS=never run_planned '.sync[] | ".\u0000\(.)\u0000"'
  install_hooks
  # A bare act reads the machine's configuration and git act the checkout's, in its Git
  # directory, which the engine renders when development provisions act.
  if jq -e '.development.capabilities | index("act")' <<< "$PLAN" > /dev/null; then
    bash -- "$INFRA_ROOT/provision/packages.sh" act config --write > /dev/null ||
      echo "warning: act's configuration was not written; run 'provision/packages.sh act config --write'" >&2
    bash -- "$INFRA_ROOT/provision/packages.sh" act config --root "$ROOT" --write > /dev/null ||
      echo "warning: git act's configuration was not written; run 'provision/packages.sh act config --root . --write'" >&2
  fi
  # direnv's configuration, the user's tmpfiles rules and the cache cleanup units come from the
  # machine configuration.
  bash -- "$INFRA_ROOT/provision/packages.sh" config apply > /dev/null ||
    die "config apply did not write the machine configuration's files: direnv's configuration, the user's tmpfiles rules and the cache cleanup units"
  echo "Development environment ready."
}

# The stubs call `setup.sh ROOT TASK ...` and the project's marker names its kind.
function main() {
  local self action elevation
  (($# >= 2)) || die "project setup requires ROOT and a task"
  ROOT="$1"
  shift
  [[ -d "$ROOT" && ! -L "$ROOT" ]] || die "project root must be a regular directory"
  ROOT="$(cd -- "$ROOT" && pwd -P)"
  case "$1" in
    -h | --help | help)
      usage
      return 0
      ;;
    install | development | warm | doctor | refresh | verify | bump) ;;
    *)
      usage >&2
      die "unknown task: $1"
      ;;
  esac
  self="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)"
  INFRA_ROOT="$ROOT/$INFRA_PATH"
  [[ "$ROOT" != "$self" ]] || INFRA_ROOT="$ROOT"
  readonly ROOT INFRA_ROOT
  action="$1"
  shift
  require_task_files "$action"
  case "$action" in
    development) elevation="$(development_elevation "$@")" ;;
    warm) (($# == 0)) || die "warm takes no arguments" ;;
    doctor) [[ $# -eq 1 && "$1" == --offline ]] || die "doctor takes --offline" ;;
    refresh) (($# == 0)) || [[ $# -eq 1 && "$1" == --check ]] || die "refresh takes only --check" ;;
    verify) [[ $# -eq 1 && "$1" == --drift ]] || die "verify takes only --drift; the tools verify through provision/packages.sh" ;;
    bump) [[ $# -eq 1 && "$1" =~ ^[0-9a-f]{40}$ ]] || die "bump takes one full Infra commit" ;;
  esac
  require_regular_file .keroack/project.toml
  case "$action" in
    install | development | warm | doctor)
      # Only dependency and lane tasks consume the full project plan.
      PLAN="$(bash -- "$INFRA_ROOT/provision/packages.sh" project plan --root "$ROOT" --execution host)" ||
        die "unable to plan the project from .keroack/project.toml"
      readonly PLAN
      [[ "$action" == install ]] || require_jq "$action"
      ;;
  esac
  case "$action" in
    install) run_packages install "$@" ;;
    development) setup_development "$elevation" ;;
    warm) run_warm "$@" ;;
    doctor) run_doctor "$@" ;;
    refresh) exec bash -- "$INFRA_ROOT/provision/packages.sh" project refresh --root "$ROOT" "$@" ;;
    # What an older pin's bump, and the drift hook it rendered, run on the new pin.
    verify) exec bash -- "$INFRA_ROOT/provision/packages.sh" project refresh --root "$ROOT" --check ;;
    bump) bump_pin "$@" ;;
    -h | --help | help) usage ;;
    *)
      usage >&2
      return 1
      ;;
  esac
}

main "$@"

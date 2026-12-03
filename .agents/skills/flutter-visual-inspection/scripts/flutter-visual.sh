#!/bin/bash
# Native gap: Flutter's CLI has no command for VM Service widget capture and inspection.

set -euo pipefail

# Drives a debug-mode Flutter app through the Dart VM Service so an agent can
# see what it just changed. Every action is plain HTTP plus POSIX signals, so
# any harness that can run bash can use it without an editor, MCP server, or
# screen capture tool.

REPO_ROOT="$(git rev-parse --show-toplevel 2> /dev/null || pwd -P)"
readonly REPO_ROOT
readonly STATE_DIR="${REPO_ROOT}/build/flutter-visual"
readonly RUN_LOG="${STATE_DIR}/run.log"
readonly PID_FILE="${STATE_DIR}/flutter.pid"
readonly DEFAULT_DEVICE="linux"
readonly STARTUP_TIMEOUT=600
readonly SIGNAL_TIMEOUT=180
readonly RPC_TIMEOUT=30

function die() {
  printf 'flutter-visual: %s\n' "$*" >&2
  exit 1
}

function note() {
  printf '%s\n' "$*" >&2
}

function usage() {
  cat << 'EOF'
Usage: flutter-visual.sh <action> [options]

Lifecycle
  start [--device ID] [--target FILE]  Launch the app in debug mode and wait for the VM Service.
  stop                                 Terminate the app and clear driver state.
  status                               Report pid, VM Service URI, and view count.

See the change
  reload                               Hot reload (SIGUSR1); waits for the tool's confirmation.
  restart                              Hot restart (SIGUSR2); waits for the tool's confirmation.
  shot [options]                       Write a PNG of the running UI.
    --out PATH                         Output file (default: build/flutter-visual/shot.png).
    --view N                           View index from `views` (default: 0).
    --widget PATTERN                   Screenshot only the first widget whose description matches.
    --width N / --height N             Bounding box in logical pixels (default: 1280x720).
    --scale N                          Max device pixel ratio (default: 1.0).
    --debug-paint                      Overlay layout guides and overflow banners.

Understand the change
  views                                List Flutter views and their isolates.
  tree [--view N] [--filter REGEX]     Project widgets with their source file and line.
  render-tree [--view N]               Render tree with sizes and constraints.
  toggle NAME [VALUE]                  Read or set an ext.flutter.* service extension.
  logs [--lines N] [--errors]          Recent app output, or only framework exceptions.

Requires: flutter, curl, jq. Hot reload and restart use POSIX signals and are
unavailable on Windows; see the skill's SKILL.md for that fallback.
EOF
}

function require_cmd() {
  local cmd
  for cmd in "$@"; do
    command -v -- "${cmd}" > /dev/null 2>&1 || die "required command not found: ${cmd}"
  done
}

# GNU coreutils decodes with --decode; BSD base64 on macOS uses -D.
function decode_base64() {
  if base64 --decode < /dev/null > /dev/null 2>&1; then
    base64 --decode
  else
    base64 -D
  fi
}

function read_pid() {
  [[ -s ${PID_FILE} ]] || die "app is not running (no pid file); run 'start' first"
  local pid
  pid="$(tr -cd '0-9' < "${PID_FILE}")"
  [[ -n ${pid} ]] || die "pid file is malformed: ${PID_FILE}"
  printf '%s' "${pid}"
}

# Guards against signalling an unrelated process that reused a stale pid.
function assert_owned_pid() {
  local pid="$1" args
  kill -0 "${pid}" 2> /dev/null || die "process ${pid} is not running; run 'stop' then 'start'"
  args="$(ps -p "${pid}" -o args= 2> /dev/null || true)"
  case "${args}" in
    *flutter_tools* | *flutter*run*) return 0 ;;
    *) die "process ${pid} is not a flutter run process; refusing to signal it" ;;
  esac
}

function vm_uri() {
  [[ -s ${RUN_LOG} ]] || die "no run log; run 'start' first"
  local uri
  # The log also advertises a DevTools URL on the same host and port, so match
  # the VM Service line first and keep the path segment free of separators.
  uri="$(grep -a 'Dart VM Service' -- "${RUN_LOG}" |
    grep -aoE 'http://127\.0\.0\.1:[0-9]+/[A-Za-z0-9_=-]+/' | tail -n 1)"
  [[ -n ${uri} ]] || die 'VM Service URI not found in the run log; the app may still be building'
  printf '%s' "${uri}"
}

function rpc() {
  local method="$1"
  shift
  local uri args=(--silent --show-error --max-time "${RPC_TIMEOUT}" --get) pair
  uri="$(vm_uri)"
  for pair in "$@"; do
    args+=(--data-urlencode "${pair}")
  done
  curl "${args[@]}" -- "${uri}${method}"
}

function rpc_checked() {
  local method="$1" out
  out="$(rpc "$@")" || die "VM Service request failed: ${method}"
  if printf '%s' "${out}" | jq -e 'has("error")' > /dev/null 2>&1; then
    die "VM Service error for ${method}: $(printf '%s' "${out}" | jq -c '.error')"
  fi
  printf '%s' "${out}"
}

function isolate_for_view() {
  local index="$1" id
  id="$(rpc_checked _flutter.listViews | jq -r --argjson i "${index}" '.result.views[$i].isolate.id // empty')"
  [[ -n ${id} ]] || die "no Flutter view at index ${index}; run 'views' to list them"
  printf '%s' "${id}"
}

function file_size() {
  wc -c < "$1" | tr -cd '0-9'
}

function signal_and_wait() {
  local signal="$1" pattern="$2" label="$3" pid before elapsed=0 tail_from
  pid="$(read_pid)"
  assert_owned_pid "${pid}"
  before="$(file_size "${RUN_LOG}")"
  tail_from=$((before + 1))
  kill -"${signal}" "${pid}" || die "failed to send ${signal} to ${pid}"
  while ((elapsed < SIGNAL_TIMEOUT)); do
    if tail -c "+${tail_from}" -- "${RUN_LOG}" | grep -aqE "${pattern}"; then
      tail -c "+${tail_from}" -- "${RUN_LOG}" | grep -aoE "${pattern}" | head -n 1
      return 0
    fi
    sleep 1
    elapsed=$((elapsed + 1))
  done
  die "${label} did not confirm within ${SIGNAL_TIMEOUT}s; check ${RUN_LOG}"
}

function action_start() {
  local device="${DEFAULT_DEVICE}" target='' elapsed=0
  while (($# > 0)); do
    case "$1" in
      --device)
        device="${2:?--device needs a value}"
        shift 2
        ;;
      --target)
        target="${2:?--target needs a value}"
        shift 2
        ;;
      *) die "unknown option for start: $1" ;;
    esac
  done

  if [[ -s ${PID_FILE} ]] && kill -0 "$(tr -cd '0-9' < "${PID_FILE}")" 2> /dev/null; then
    die "an app is already running; use 'stop' first, or 'status' to inspect it"
  fi

  mkdir -p -- "${STATE_DIR}"
  rm -f -- "${RUN_LOG}" "${PID_FILE}"

  local run_args=(run -d "${device}" --pid-file "${PID_FILE}")
  [[ -n ${target} ]] && run_args+=(--target "${target}")

  # Detach so the app outlives the tool call that started it.
  if command -v setsid > /dev/null 2>&1; then
    setsid nohup flutter "${run_args[@]}" > "${RUN_LOG}" 2>&1 < /dev/null &
  else
    nohup flutter "${run_args[@]}" > "${RUN_LOG}" 2>&1 < /dev/null &
  fi

  note "building and launching on ${device}; this can take a few minutes on a cold build"
  while ((elapsed < STARTUP_TIMEOUT)); do
    if grep -aqE 'Dart VM Service .* is available at|A Dart VM Service' -- "${RUN_LOG}" 2> /dev/null; then
      printf 'started\n  pid:  %s\n  uri:  %s\n  log:  %s\n' "$(read_pid)" "$(vm_uri)" "${RUN_LOG}"
      return 0
    fi
    if grep -aqE 'Error: |Exception: |ninja: build stopped|Unable to find suitable|No supported devices' -- "${RUN_LOG}" 2> /dev/null; then
      note "startup failed; last output from ${RUN_LOG}:"
      tail -c 2000 -- "${RUN_LOG}" >&2
      die 'app failed to start'
    fi
    sleep 2
    elapsed=$((elapsed + 2))
  done
  die "app did not report a VM Service within ${STARTUP_TIMEOUT}s; check ${RUN_LOG}"
}

function action_stop() {
  if [[ ! -s ${PID_FILE} ]]; then
    note 'no app is running'
    return 0
  fi
  local pid
  pid="$(read_pid)"
  if kill -0 "${pid}" 2> /dev/null; then
    assert_owned_pid "${pid}"
    kill -TERM "${pid}" 2> /dev/null || true
    local elapsed=0
    while ((elapsed < 20)) && kill -0 "${pid}" 2> /dev/null; do
      sleep 1
      elapsed=$((elapsed + 1))
    done
    kill -0 "${pid}" 2> /dev/null && kill -KILL "${pid}" 2> /dev/null || true
  fi
  rm -f -- "${PID_FILE}"
  printf 'stopped\n'
}

function action_status() {
  if [[ ! -s ${PID_FILE} ]]; then
    printf 'not running\n'
    return 0
  fi
  local pid
  pid="$(read_pid)"
  if ! kill -0 "${pid}" 2> /dev/null; then
    printf 'not running (stale pid file: %s)\n' "${PID_FILE}"
    return 0
  fi
  printf 'running\n  pid:   %s\n  uri:   %s\n  log:   %s\n  views: %s\n' \
    "${pid}" "$(vm_uri)" "${RUN_LOG}" \
    "$(rpc_checked _flutter.listViews | jq -r '.result.views | length')"
}

function action_views() {
  rpc_checked _flutter.listViews |
    jq -r '.result.views | to_entries[] | "\(.key)\t\(.value.id)\t\(.value.isolate.id)"'
}

function action_reload() {
  signal_and_wait USR1 'Reloaded [0-9]+( of [0-9]+)? libraries in [0-9,.]+m?s|Try again after fixing the above error|Reload rejected' 'hot reload'
}

function action_restart() {
  signal_and_wait USR2 'Restarted application in [0-9,.]+m?s|Try again after fixing the above error' 'hot restart'
}

function action_shot() {
  local out="${STATE_DIR}/shot.png" view=0 pattern='' width=1280 height=720 scale=1.0 debug_paint=false
  while (($# > 0)); do
    case "$1" in
      --out)
        out="${2:?--out needs a value}"
        shift 2
        ;;
      --view)
        view="${2:?--view needs a value}"
        shift 2
        ;;
      --widget)
        pattern="${2:?--widget needs a value}"
        shift 2
        ;;
      --width)
        width="${2:?--width needs a value}"
        shift 2
        ;;
      --height)
        height="${2:?--height needs a value}"
        shift 2
        ;;
      --scale)
        scale="${2:?--scale needs a value}"
        shift 2
        ;;
      --debug-paint)
        debug_paint=true
        shift
        ;;
      *) die "unknown option for shot: $1" ;;
    esac
  done

  local isolate group target_id payload
  isolate="$(isolate_for_view "${view}")"
  group="flutter-visual-$$"

  if [[ -n ${pattern} ]]; then
    target_id="$(
      rpc_checked ext.flutter.inspector.getRootWidgetSummaryTree \
        "isolateId=${isolate}" "objectGroup=${group}" |
        jq -r --arg p "${pattern}" \
          '[.. | objects | select(has("valueId") and ((.description? // "") | test($p)))] | .[0].valueId // empty'
    )"
    [[ -n ${target_id} ]] || die "no widget matched /${pattern}/; run 'tree' to see what is mounted"
  else
    target_id="$(
      rpc_checked ext.flutter.inspector.getRootWidget \
        "isolateId=${isolate}" "objectGroup=${group}" |
        jq -r '.result.result.valueId // empty'
    )"
    [[ -n ${target_id} ]] || die 'could not resolve the root widget'
  fi

  payload="$(
    rpc_checked ext.flutter.inspector.screenshot \
      "isolateId=${isolate}" "id=${target_id}" \
      "width=${width}" "height=${height}" "maxPixelRatio=${scale}" \
      "debugPaint=${debug_paint}" |
      jq -r '.result.result // empty'
  )"
  rpc ext.flutter.inspector.disposeGroup "isolateId=${isolate}" "objectGroup=${group}" > /dev/null 2>&1 || true

  [[ -n ${payload} ]] || die 'the inspector returned no image; the target widget may not paint (try a different --widget)'

  local dir tmp
  dir="$(dirname -- "${out}")"
  mkdir -p -- "${dir}"
  tmp="$(mktemp -- "${dir}/.flutter-visual.XXXXXX")"
  # shellcheck disable=SC2064 # expand the path now so cleanup targets this file.
  trap "rm -f -- '${tmp}'" EXIT
  printf '%s' "${payload}" | decode_base64 > "${tmp}"
  mv -f -- "${tmp}" "${out}"
  trap - EXIT
  printf '%s\n' "${out}"
}

function action_tree() {
  local view=0 filter='.'
  while (($# > 0)); do
    case "$1" in
      --view)
        view="${2:?--view needs a value}"
        shift 2
        ;;
      --filter)
        filter="${2:?--filter needs a value}"
        shift 2
        ;;
      *) die "unknown option for tree: $1" ;;
    esac
  done
  local isolate group
  isolate="$(isolate_for_view "${view}")"
  group="flutter-visual-$$"
  rpc_checked ext.flutter.inspector.getRootWidgetSummaryTree \
    "isolateId=${isolate}" "objectGroup=${group}" |
    jq -r --arg f "${filter}" '
      [.. | objects
        | select(has("description") and (.creationLocation.file? // "" | test("/lib/")))
        | select(.description | test($f))
        | "\(.description)\t\(.creationLocation.file | sub("^file://"; "")):\(.creationLocation.line)"]
      | unique | .[]'
  rpc ext.flutter.inspector.disposeGroup "isolateId=${isolate}" "objectGroup=${group}" > /dev/null 2>&1 || true
}

function action_render_tree() {
  local view=0
  while (($# > 0)); do
    case "$1" in
      --view)
        view="${2:?--view needs a value}"
        shift 2
        ;;
      *) die "unknown option for render-tree: $1" ;;
    esac
  done
  local isolate
  isolate="$(isolate_for_view "${view}")"
  rpc_checked ext.flutter.debugDumpRenderTree "isolateId=${isolate}" | jq -r '.result.data // empty'
}

function action_toggle() {
  (($# >= 1)) || die 'toggle needs an extension name, for example: toggle debugPaint true'
  local name="$1" view=0
  shift
  local params=()
  if (($# > 0)) && [[ $1 != --view ]]; then
    case "${name}" in
      brightnessOverride | platformOverride) params+=("value=$1") ;;
      timeDilation) params+=("timeDilation=$1") ;;
      *) params+=("enabled=$1") ;;
    esac
    shift
  fi
  while (($# > 0)); do
    case "$1" in
      --view)
        view="${2:?--view needs a value}"
        shift 2
        ;;
      *) die "unknown option for toggle: $1" ;;
    esac
  done
  local isolate
  isolate="$(isolate_for_view "${view}")"
  rpc_checked "ext.flutter.${name}" "isolateId=${isolate}" "${params[@]+"${params[@]}"}" | jq -c '.result'
}

function action_logs() {
  local lines=60 errors_only=false
  while (($# > 0)); do
    case "$1" in
      --lines)
        lines="${2:?--lines needs a value}"
        shift 2
        ;;
      --errors)
        errors_only=true
        shift
        ;;
      *) die "unknown option for logs: $1" ;;
    esac
  done
  [[ -s ${RUN_LOG} ]] || die "no run log; run 'start' first"
  if [[ ${errors_only} == true ]]; then
    grep -aoE '(EXCEPTION CAUGHT BY [A-Z ]+|A RenderFlex overflowed by [0-9]+ pixels on the [a-z]+|Another exception was thrown: .{0,80}|[A-Za-z0-9_/.-]+\.dart:[0-9]+:[0-9]+)' \
      -- "${RUN_LOG}" | tail -n "${lines}"
  else
    tail -n "${lines}" -- "${RUN_LOG}"
  fi
}

function main() {
  (($# > 0)) || {
    usage
    exit 2
  }
  local action="$1"
  shift
  case "${action}" in
    start)
      require_cmd flutter git
      action_start "$@"
      ;;
    stop) action_stop "$@" ;;
    status)
      require_cmd curl jq
      action_status "$@"
      ;;
    views)
      require_cmd curl jq
      action_views "$@"
      ;;
    reload) action_reload "$@" ;;
    restart) action_restart "$@" ;;
    shot)
      require_cmd curl jq
      action_shot "$@"
      ;;
    tree)
      require_cmd curl jq
      action_tree "$@"
      ;;
    render-tree)
      require_cmd curl jq
      action_render_tree "$@"
      ;;
    toggle)
      require_cmd curl jq
      action_toggle "$@"
      ;;
    logs) action_logs "$@" ;;
    -h | --help | help)
      usage
      ;;
    *)
      usage >&2
      die "unknown action: ${action}"
      ;;
  esac
}

main "$@"

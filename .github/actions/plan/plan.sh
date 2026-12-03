#!/bin/bash
# Native gap: Actions name a run's trigger and base by event, which the engine's plan of its lanes takes.

set -euo pipefail

declare execution plan base trigger="${KEROACK_TRIGGER:-}"
infra="$(bash "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)/pin.sh" "$GITHUB_WORKSPACE" "${ACTION_REF:-}")"
execution="$(bash "$infra/provision/packages.sh" project execution)"
# The run's trigger: the caller's KEROACK_TRIGGER, or the event's, where a push to main lands, a
# tag releases and any other run is a candidate.
if [[ -z "$trigger" ]]; then
  case "${GITHUB_EVENT_NAME:-}:${GITHUB_REF:-}" in
    push:refs/heads/main) trigger=landing ;;
    push:refs/tags/*) trigger=release ;;
    *) trigger=candidate ;;
  esac
fi
# The engine keeps the run's lanes: KEROACK_LANE alone, whatever the trigger; else the lanes the
# trigger, or the user's grant (KEROACK_BILLABLE_TESTS=1), selects, given a base (the caller's
# KEROACK_BASE, a pull request's base or a push's before) only those a lane that just syncs and
# tests needs where the change reaches its part, with each billable lane's budget.
declare -a run=(--trigger "$trigger")
if [[ -n "${KEROACK_LANE:-}" ]]; then
  run+=(--lane "$KEROACK_LANE")
else
  base="${KEROACK_BASE:-}"
  if [[ -z "$base" && -f "${GITHUB_EVENT_PATH:-}" ]]; then
    base="$(jq -r '.pull_request.base.sha // (.before // "" | select(test("^0*$") | not)) // ""' "$GITHUB_EVENT_PATH")"
  fi
  [[ -z "$base" ]] || run+=(--base "$base")
fi
plan="$(bash "$infra/provision/packages.sh" project plan \
  --root "$GITHUB_WORKSPACE" --execution "$execution" "${run[@]}")"
jq -r --arg trigger "$trigger" '"Lanes at \($trigger): \([.lanes[].id] | join(", ")); another host runs: \(.deferred | join(", ") | if . == "" then "none" else . end)\(.grant_only // [] | if . == [] then "" else "; only the grant runs: \(join(", "))" end)"' <<< "$plan"
jq -r '"lanes=\(.lanes | map(select(.job == "lane")) | tojson)",
  "host-lanes=\(.lanes | map(select(.job == "host-lane")) | tojson)", "max-parallel=\(.max_parallel)"' \
  <<< "$plan" >> "${GITHUB_OUTPUT:?}"

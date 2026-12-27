#!/usr/bin/env bash

taxiway_is_plan() {
  [[ "${TAXIWAY_EXECUTION_MODE:-apply}" == "plan" ]]
}

taxiway_can_inspect() {
  [[ "${TAXIWAY_PLAN_INSPECTION:-available}" == "available" ]]
}

# taxiway_in_lab tells whether this script runs in a lab, where Taxiway mounts it under
# /lab. Run on a host by mistake, a hook would act on the user's own agents and tmux
# sessions.
taxiway_in_lab() {
  [[ "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" == /lab/infra/commands ]]
}

# taxiway_restart_lab_hint tells how to end processes that a stop hook could not end.
taxiway_restart_lab_hint() {
  printf '  Stop the lab and start it again, then retry: taxiway down %s; taxiway up %s\n' \
    "${TAXIWAY_LAB:-<lab>}" "${TAXIWAY_LAB:-<lab>}" >&2
}

taxiway_plan_step() {
  taxiway_is_plan || return 1
  log "$1"
  return 0
}

taxiway_step() {
  local label="$1"
  shift
  log "$label"
  if taxiway_is_plan; then
    return 0
  fi
  "$@"
}

taxiway_apply() {
  if taxiway_is_plan; then
    return 0
  fi
  "$@"
}

taxiway_plan_detail() {
  if taxiway_is_plan; then
    printf '  %s\n' "$*"
  fi
}

taxiway_plan_detail_if_unavailable() {
  if taxiway_is_plan && ! taxiway_can_inspect; then
    printf '  %s\n' "$*"
  fi
}

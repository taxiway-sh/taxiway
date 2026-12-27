#!/usr/bin/env bash

taxiway_is_plan() {
  [[ "${TAXIWAY_EXECUTION_MODE:-apply}" == "plan" ]]
}

taxiway_can_inspect() {
  [[ "${TAXIWAY_PLAN_INSPECTION:-available}" == "available" ]]
}

# Only the current command decides whether this is a dry run. A script that loads
# the lab's env file calls the first function before it and the second one after it,
# so that no line of the file can change that. A value that the command did not pass
# is unset again.
taxiway_save_command_mode() {
  readonly _TAXIWAY_COMMAND_MODE="${TAXIWAY_EXECUTION_MODE:-}"
  readonly _TAXIWAY_COMMAND_INSPECTION="${TAXIWAY_PLAN_INSPECTION:-}"
}

taxiway_restore_command_mode() {
  # Fails, and stops the script, when the file made one of them readonly.
  unset TAXIWAY_EXECUTION_MODE TAXIWAY_PLAN_INSPECTION || exit 1
  [[ -z "$_TAXIWAY_COMMAND_MODE" ]] || export TAXIWAY_EXECUTION_MODE="$_TAXIWAY_COMMAND_MODE"
  [[ -z "$_TAXIWAY_COMMAND_INSPECTION" ]] || export TAXIWAY_PLAN_INSPECTION="$_TAXIWAY_COMMAND_INSPECTION"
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

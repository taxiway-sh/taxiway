#!/usr/bin/env bash
# stop.sh — stop hook for gastown.
#
# Stops the Gas Town services of the HQ so the workspace can be cleared, and fails
# while a process still works there: it would create files again behind the removal.

set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

log() { printf '\n\033[1;34m[gastown-stop]\033[0m %s\n' "$*"; }

HQ_DIR="${TAXIWAY_HQ_DIR:-/lab/work/gt}"
HQ_DIR="${HQ_DIR%/}"

log "Stopping Gas Town services when present"
if taxiway_is_plan || [[ ! -d "$HQ_DIR" ]]; then
    exit 0
fi
tmux kill-session -t "=gastown" 2>/dev/null || true
# A broken HQ, or a missing gt, must not prevent a reset: what decides is what still
# runs.
gastown_stop_hq "$HQ_DIR" || echo "WARN: gt down reported a failure; checking what still runs" >&2
if ! gastown_wait_for_hq_processes "$HQ_DIR"; then
    (cd "$HQ_DIR" && timeout 20 gt daemon status) >&2 || true
    printf '       Stop them, or restart the lab, then reset again:\n         taxiway down %s\n         taxiway up %s --prepare-only\n' "${TAXIWAY_LAB:-<lab>}" "${TAXIWAY_LAB:-<lab>}" >&2
    exit 1
fi

#!/usr/bin/env bash
# stop.sh — stop hook for gascity.
#
# Stops the city, the Gas City supervisor and its deferred-nudge pollers. Unless
# `taxiway down` runs it, it then closes the shell session, so the workspace can be
# cleared, and fails while a process still uses the workspace. The Lima systemd user
# unit stays installed until the lab is removed.

set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=../../infra/agents/tmux-session.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/agents/tmux-session.sh"
# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

log() { printf '\n\033[1;34m[gascity-stop]\033[0m %s\n' "$*"; }

if [[ "${TAXIWAY_STOP_BEFORE_DOWN:-false}" == true ]] && ! taxiway_is_plan; then
    # The lab stops next and keeps the workspace: a shell of the user's own is no failure.
    log "Stopping the Gas City city, supervisor and nudge pollers when present"
    gascity_stop_city
    exit 0
fi

log "Stopping the Gas City session, city, supervisor and nudge pollers when present"
taxiway_plan_detail "nothing is deleted while a process still uses /lab/work"
if taxiway_is_plan; then
    exit 0
fi
# Without gc, its commands fail and what still runs decides.
if ! gascity_stop_city; then
    GASCITY_LEFT="$(gascity_still_running)"
    if [[ -n "$GASCITY_LEFT" ]]; then
        gascity_report_left ""
        exit 1
    fi
fi
# Not before: a supervisor started from this session would die without stopping its city.
agent_stop_tmux_session "gascity"
gascity_finish_stop
# Gas City keeps its tmux server without a session. Its name is the city directory's.
tmux -L "$(basename "$GASCITY_CITY_DIR")" kill-server >/dev/null 2>&1 || true

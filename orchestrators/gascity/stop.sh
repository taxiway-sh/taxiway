#!/usr/bin/env bash
# stop.sh — stop hook for gascity.
#
# Closes the shell session, then stops the city, the Gas City supervisor and its
# deferred-nudge pollers so the workspace can be cleared. Fails while a process
# still uses the workspace. The Lima systemd user unit stays installed until the
# lab is removed.

set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=../../infra/agents/tmux-session.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/agents/tmux-session.sh"
# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

log() { printf '\n\033[1;34m[gascity-stop]\033[0m %s\n' "$*"; }

log "Stopping the Gas City session, city, supervisor and nudge pollers when present"
taxiway_plan_detail "nothing is deleted while a process still uses /lab/work"
if taxiway_is_plan || ! command -v gc >/dev/null 2>&1; then
    exit 0
fi
agent_stop_tmux_session "gascity"
if ! gascity_stop_city || ! gascity_finish_stop; then
    printf '  The city, or a part of it, is stopped. To use it again instead: taxiway start %s\n' "${TAXIWAY_LAB:-<lab>}" >&2
    printf '  To reset: end these processes, or run taxiway down %s; taxiway up %s --prepare-only. Then reset again.\n' \
        "${TAXIWAY_LAB:-<lab>}" "${TAXIWAY_LAB:-<lab>}" >&2
    exit 1
fi

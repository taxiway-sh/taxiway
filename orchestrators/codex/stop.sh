#!/usr/bin/env bash
# stop.sh — stop hook for codex.
#
# Stops the native Codex session, then the background server that Codex may have
# started from it, so the workspace can be cleared. taxiway up starts them again.

set -euo pipefail

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=../../infra/agents/tmux-session.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/agents/tmux-session.sh"
# shellcheck source=../../agents/codex/server.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../agents/codex/server.sh"

log() { printf '\n\033[1;34m[codex-stop]\033[0m %s\n' "$*"; }

log "Stopping the Codex session and background server when present"
if taxiway_is_plan || ! command -v tmux >/dev/null 2>&1; then
    exit 0
fi
agent_stop_tmux_session "codex"
codex_stop_server

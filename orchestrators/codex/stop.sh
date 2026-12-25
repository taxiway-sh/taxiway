#!/usr/bin/env bash
# stop.sh — stop hook for codex.
#
# Stops the native Codex session so the workspace can be cleared. taxiway up
# starts it again.

set -euo pipefail

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=../../infra/agents/tmux-session.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/agents/tmux-session.sh"

log() { printf '\n\033[1;34m[codex-stop]\033[0m %s\n' "$*"; }

log "Stopping the Codex session when present"
if taxiway_is_plan || ! command -v tmux >/dev/null 2>&1; then
    exit 0
fi
agent_stop_tmux_session "codex"

#!/usr/bin/env bash
# stop.sh — stop hook for claude-code.
#
# Stops the native Claude Code session, and those sent to the background, so the
# workspace can be cleared. taxiway up starts the first again.

set -euo pipefail

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=../../infra/agents/tmux-session.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/agents/tmux-session.sh"
# shellcheck source=../../agents/claude-code/background.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../agents/claude-code/background.sh"

log() { printf '\n\033[1;34m[claude-code-stop]\033[0m %s\n' "$*"; }

log "Stopping the Claude Code session and background sessions when present"
if taxiway_is_plan || ! command -v tmux >/dev/null 2>&1; then
    exit 0
fi
# In this order: the open client could start the supervisor again.
agent_stop_tmux_session "claude-code"
claude_stop_background_sessions

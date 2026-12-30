#!/usr/bin/env bash
# Verify Claude Code orchestrator-level assets.
#
# The `claude` CLI is verified by agents/claude-code/verify.sh.

set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/../../infra/trace/events.sh" 2>/dev/null || lab_emit_phase() { :; }
# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"

if taxiway_is_plan; then
  printf '\n\033[1;34m[claude-code-orchestrator-verify]\033[0m no orchestrator-level verify required\n'
  exit 0
fi

lab_emit_phase start

printf '\n\033[1;34m[claude-code-orchestrator-verify]\033[0m no orchestrator-level verify required\n'
lab_emit_phase done

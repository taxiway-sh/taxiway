#!/usr/bin/env bash
# Diagnose Gas Town orchestrator installation.

set -euo pipefail

# shellcheck source=../../infra/trace/events.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/trace/events.sh" 2>/dev/null || lab_emit_phase() { :; }

export PATH="$HOME/.local/bin:$PATH"

lab_emit_phase start
"$(dirname "${BASH_SOURCE[0]}")/verify.sh"

HQ_DIR="${TAXIWAY_HQ_DIR:-/lab/work/gt}"
if [[ ! -d "$HQ_DIR" ]]; then
    echo "Gas Town HQ not found at $HQ_DIR; run taxiway start first" >&2
    exit 1
fi

cd "$HQ_DIR"
if [[ "${TAXIWAY_DOCTOR_FIX:-false}" == "true" ]]; then
    gt doctor --fix
else
    gt doctor
fi
lab_emit_phase done

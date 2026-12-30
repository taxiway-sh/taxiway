#!/usr/bin/env bash
# Diagnose the Gas City orchestrator installation and city.

set -euo pipefail

# shellcheck source=../../infra/trace/events.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/trace/events.sh" 2>/dev/null || lab_emit_phase() { :; }

export PATH="$HOME/.local/bin:$PATH"

lab_emit_phase start
"$(dirname "${BASH_SOURCE[0]}")/verify.sh"

CITY_DIR="${TAXIWAY_CITY_DIR:-/lab/work/gc}"
if [[ ! -f "$CITY_DIR/city.toml" ]]; then
    echo "Gas City city not found at $CITY_DIR; run taxiway start first" >&2
    exit 1
fi

cd "$CITY_DIR"
if [[ "${TAXIWAY_DOCTOR_FIX:-false}" == "true" ]]; then
    gc doctor --fix
else
    gc doctor
fi
lab_emit_phase done

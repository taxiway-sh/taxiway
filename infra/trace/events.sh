#!/usr/bin/env bash
# infra/trace/events.sh — helper for the phase events that lab scripts print.
#
# Usage:
#   source "$(dirname "${BASH_SOURCE[0]}")/../../infra/trace/events.sh" 2>/dev/null || lab_emit_phase() { :; }
#   lab_emit_phase start
#   # ... work ...
#   lab_emit_phase done
#
# Without this file, the script runs and prints no event.
#
# Format: LAB_AGENT_EVENT {"type":"phase","ts":"<ts>","phase":"<start|done>"}
# Taxiway adds where it read the line.

lab_emit_phase() {
  printf 'LAB_AGENT_EVENT {"type":"phase","ts":"%s","phase":"%s"}\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1"
}

# Kept until the Gas Town and Gas City scripts call lab_emit_phase.
lab_emit_event() { lab_emit_phase "$2"; }

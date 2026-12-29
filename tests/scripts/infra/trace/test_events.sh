#!/usr/bin/env bash
# tests/scripts/infra/trace/test_events.sh - tests for infra/trace/events.sh and
# for the scripts that use it.
#
# Run: bash tests/scripts/infra/trace/test_events.sh
# Exit 0 = all tests pass; non-zero = failures detected.

set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
LIB="$REPO/infra/trace/events.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

pass=0
fail=0

# _check <name> <output> <command...>: the command tells whether the test passes.
_check() {
  local test_name="$1" output="$2"
  shift 2
  if "$@"; then
    echo "  PASS: $test_name"
    pass=$((pass + 1))
  else
    echo "  FAIL: $test_name"
    echo "        output: $output"
    fail=$((fail + 1))
  fi
}

# ── Event format ──────────────────────────────────────────────────────────────

echo "=== Event format ==="

for phase in start "done"; do
  out="$(env -i bash -c 'source "$1"; lab_emit_phase "$2"' _ "$LIB" "$phase")"
  pattern='^LAB_AGENT_EVENT \{"type":"phase","ts":"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z","phase":"'"$phase"'"\}$'
  _check "lab_emit_phase $phase prints one event" "$out" test "$(grep -cE "$pattern" <<<"$out")" = 1
  _check "lab_emit_phase $phase prints nothing else" "$out" test "$(wc -l <<<"$out" | tr -d ' ')" = 1
done

# ── Scripts without the helper ────────────────────────────────────────────────

echo ""
echo "=== Scripts without the helper ==="

# These scripts need no tool, so they can run to their end outside a lab.
mkdir -p "$tmp/infra/commands" "$tmp/home"
cp "$REPO/infra/commands/steps.sh" "$tmp/infra/commands/"
for orch in claude-code codex; do
  mkdir -p "$tmp/orchestrators/$orch"
  for script in install verify doctor; do
    cp "$REPO/orchestrators/$orch/$script.sh" "$tmp/orchestrators/$orch/"
    status=0
    out="$(env -i HOME="$tmp/home" PATH=/usr/bin:/bin bash "$tmp/orchestrators/$orch/$script.sh" 2>&1)" || status=$?
    _check "$orch/$script.sh succeeds without events.sh" "status=$status $out" test "$status" = 0
    _check "$orch/$script.sh does its work without events.sh" "$out" grep -qF "[$orch-orchestrator-$script]" <<<"$out"
  done
done

fallback='/infra/trace/events.sh" 2>/dev/null || lab_emit_phase() { :; }'
while IFS= read -r script; do
  _check "$script goes on without events.sh" "$(grep -F trace/events.sh "$REPO/$script" || true)" \
    grep -qF "$fallback" "$REPO/$script"
done < <(cd "$REPO" && grep -rlE '^ *lab_emit_' agents orchestrators/claude-code orchestrators/codex | sort)

# ── Summary ───────────────────────────────────────────────────────────────────

echo ""
echo "=== Results: $pass passed, $fail failed ==="
if [ "$fail" -gt 0 ]; then
  exit 1
fi

#!/usr/bin/env bash
# tests/scripts/infra/agents/test_tmux_session.sh - stop hook tests for the adapters
# that run one native agent in a tmux session.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"

pass=0
fail=0

_check() {
  if [[ "$2" == "$3" ]]; then
    echo "  PASS: $1"
    pass=$((pass + 1))
  else
    echo "  FAIL: $1"
    echo "        expected: $3"
    echo "        got:      $2"
    fail=$((fail + 1))
  fi
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
# The pane is process 41 with a child 42. $ENDS_ON names what ends them.
cat > "$tmp/bin/tmux" <<'EOS'
#!/usr/bin/env bash
echo "tmux $*" >> "$LOG"
case "$1" in
  list-panes) [[ "$*" == *"-t =$SESSION "* ]] && echo 41 ;;
  kill-session) if [[ "$ENDS_ON" == hangup ]]; then touch "$LOG.ended"; fi ;;
esac
EOS
cat > "$tmp/bin/pgrep" <<'EOS'
#!/usr/bin/env bash
[[ -f "$LOG.ended" ]] && exit 1
[[ "$*" == "-s 41" ]] && printf '41\n42\n'
EOS
cat > "$tmp/bin/pkill" <<'EOS'
#!/usr/bin/env bash
echo "pkill $*" >> "$LOG"
if [[ "$ENDS_ON" == kill ]]; then touch "$LOG.ended"; fi
EOS
printf '#!/usr/bin/env bash\n' > "$tmp/bin/sleep"
chmod +x "$tmp/bin/"*

# _stop <orchestrator> <running session> <what ends it> [VAR=value...]
_stop() {
  local orch="$1" session="$2" ends_on="$3"
  shift 3
  rm -f "$tmp/log" "$tmp/log.ended"
  : > "$tmp/log"
  status=0
  output="$(env PATH="$tmp/bin:$PATH" LOG="$tmp/log" SESSION="$session" ENDS_ON="$ends_on" "$@" \
    bash "$ROOT_DIR/orchestrators/$orch/stop.sh" 2>&1)" || status=$?
  calls="$(grep -v '^tmux list-panes' "$tmp/log" || true)"
}

for orch in claude-code codex; do
  echo "=== $orch stop hook ==="
  _stop "$orch" "$orch" hangup
  _check "closes the exact session" "$status $calls" "0 tmux kill-session -t =$orch"
  _stop "$orch" "$orch" kill
  _check "kills an agent that ignores the hangup" "$status ${calls##*$'\n'}" "0 pkill -KILL -s 41"
  _stop "$orch" "$orch" never
  _check "fails while a process remains" "$status" "1"
  [[ "$output" == *"did not stop: 41 42"* ]] && named=yes || named=no
  _check "names what remains" "$named" "yes"
  _stop "$orch" other hangup
  _check "does nothing without its session" "$status $calls" "0 "
  _stop "$orch" "$orch" hangup TAXIWAY_EXECUTION_MODE=plan
  _check "plan mode changes nothing" "$status $calls" "0 "
done

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]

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
# The hooks also stop what the agent recorded in its home.
export HOME="$tmp/home"
unset CODEX_HOME
# The hooks act only in a lab: run a copy whose lab is this directory.
lab="$tmp/lab"
mkdir -p "$lab"
cp -R "$ROOT_DIR/agents" "$ROOT_DIR/infra" "$ROOT_DIR/orchestrators" "$lab/"
sed -i.bak "s#== /lab/infra/commands#== $lab/infra/commands#" "$lab/infra/commands/steps.sh"
# The pane is process 41 with a child 42. $ENDS_ON names what ends them.
cat > "$tmp/bin/tmux" <<'EOS'
#!/usr/bin/env bash
echo "tmux $*" >> "$LOG"
case "$1" in
  list-panes) [[ "$*" == *"-t =$SESSION: "* ]] && echo 41 ;;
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
    bash "${scripts:-$lab}/orchestrators/$orch/stop.sh" 2>&1)" || status=$?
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
  _stop "$orch" "$orch" never TAXIWAY_LAB=my-lab
  [[ "$output" == *"taxiway down my-lab; taxiway up my-lab"* ]] && named=yes || named=no
  _check "tells how to end it" "$named" "yes"
  _stop "$orch" other hangup
  _check "does nothing without its session" "$status $calls" "0 "
  _stop "$orch" "$orch" hangup TAXIWAY_EXECUTION_MODE=plan
  _check "plan mode changes nothing" "$status $calls" "0 "
  scripts="$ROOT_DIR" _stop "$orch" "$orch" hangup
  _check "outside a lab the user's session is left alone" "$status $(cat "$tmp/log")" "0 "
done

# With the real tmux, on a socket of its own.
if real_tmux="$(command -v tmux)"; then
  echo "=== exact session with the real tmux ==="
  mkdir -p "$tmp/real" "$tmp/sockets"
  on_socket=(env -u TMUX TMUX_TMPDIR="$tmp/sockets" "$real_tmux" -f /dev/null -L stop-test)
  trap '"${on_socket[@]}" kill-server 2>/dev/null || true; rm -rf "$tmp"' EXIT
  printf '#!/usr/bin/env bash\nexec env -u TMUX TMUX_TMPDIR=%q %q -f /dev/null -L stop-test "$@"\n' \
    "$tmp/sockets" "$real_tmux" > "$tmp/real/tmux"
  printf '#!/usr/bin/env bash\necho "$2" >> "$LOG"\nexit 1\n' > "$tmp/real/pgrep"
  chmod +x "$tmp/real/"*
  "${on_socket[@]}" new-session -d -s codex 'sleep 60'
  pane="$("${on_socket[@]}" list-panes -s -t '=codex:' -F '#{pane_pid}')"
  # Another session, more recent, with a window of the same name.
  "${on_socket[@]}" new-session -d -s codex-other -n codex 'sleep 60'
  _real_stop() {
    : > "$tmp/real.log"
    status=0
    env PATH="$tmp/real:$PATH" LOG="$tmp/real.log" bash "$lab/orchestrators/codex/stop.sh" >/dev/null 2>&1 || status=$?
    sessions="$("${on_socket[@]}" list-sessions -F '#{session_name}')"
  }
  _real_stop
  _check "waits for the panes of its session only" "$status $(cat "$tmp/real.log")" "0 $pane"
  _check "leaves the other session" "$sessions" "codex-other"
  _real_stop
  _check "does nothing once its session is gone" "$status $(cat "$tmp/real.log") $sessions" "0  codex-other"
fi

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]

#!/usr/bin/env bash
# tests/scripts/orchestrators/gastown/test_stop.sh - stop hook tests for the Gas Town adapter.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STOP_SH="$SCRIPT_DIR/../../../../orchestrators/gastown/stop.sh"

pass=0
fail=0

_pass() {
  echo "  PASS: $1"
  ((pass++)) || true
}

_fail() {
  echo "  FAIL: $1"
  shift
  for line in "$@"; do
    echo "        $line"
  done
  ((fail++)) || true
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fake_bin="$tmp/bin"
hq="$tmp/work/gt"
mkdir -p "$fake_bin" "$hq/mayor" "$tmp/home" "$tmp/proc"
cat > "$fake_bin/gt" <<'EOF'
#!/usr/bin/env bash
printf 'cwd=%s gt %s\n' "$PWD" "$*" >> "$GT_LOG"
[[ "$1" != down ]] || exit "${GT_DOWN_STATUS:-0}"
EOF
printf '#!/usr/bin/env bash\nshift\nexec "$@"\n' > "$fake_bin/timeout"
printf '#!/usr/bin/env bash\necho "tmux $*" >> "$GT_LOG"\n' > "$fake_bin/tmux"
# A process ends while stop.sh waits, unless it is stuck.
printf '#!/usr/bin/env bash\n[[ -n "${STUCK:-}" ]] || rm -rf "$GASTOWN_PROC_DIR"/[0-9]*\n' > "$fake_bin/sleep"
chmod +x "$fake_bin/"*

# _process <pid> <name> <directory>
_process() {
  mkdir -p "$tmp/proc/$1"
  echo "$2" > "$tmp/proc/$1/comm"
  ln -sfn "$3" "$tmp/proc/$1/cwd"
}

run_stop() {
  : > "$tmp/gt.log"
  PATH="$fake_bin:$PATH" HOME="$tmp/home" GASTOWN_PROC_DIR="$tmp/proc" GT_LOG="$tmp/gt.log" TAXIWAY_HQ_DIR="$hq" "$@" bash "$STOP_SH" 2>&1
}

echo "=== gastown stop hook ==="
if out="$(run_stop env)" && [[ "$(cat "$tmp/gt.log")" == *"cwd=$hq gt down --all --polecats"* ]]; then
  _pass "stops the HQ services"
else
  _fail "stops the HQ services" "$out" "$(cat "$tmp/gt.log")"
fi
if [[ -d "$hq" ]]; then
  _pass "leaves clearing the workspace to reset"
else
  _fail "leaves clearing the workspace to reset"
fi

if out="$(run_stop env TAXIWAY_HQ_DIR="$tmp/missing")" && [[ ! -s "$tmp/gt.log" ]]; then
  _pass "does nothing without an HQ"
else
  _fail "does nothing without an HQ" "$out" "$(cat "$tmp/gt.log")"
fi

if out="$(run_stop env TAXIWAY_EXECUTION_MODE=plan)" && [[ ! -s "$tmp/gt.log" ]]; then
  _pass "plan mode changes nothing"
else
  _fail "plan mode changes nothing" "$out" "$(cat "$tmp/gt.log")"
fi

if out="$(run_stop env)" && [[ "$(cat "$tmp/gt.log")" == *"tmux kill-session -t =gastown"*"tmux kill-session -t =feed"*"tmux kill-session -t =dashboard"* ]]; then
  _pass "closes the sessions that Taxiway opens"
else
  _fail "closes the sessions that Taxiway opens" "$out" "$(cat "$tmp/gt.log")"
fi

_process 7 dolt "$hq/.dolt-data"
if out="$(run_stop env)" && [[ ! -e "$tmp/proc/7" ]]; then
  _pass "waits for the processes of the HQ"
else
  _fail "waits for the processes of the HQ" "$out"
fi

_process 6 "tmux: server" "$hq"
if out="$(run_stop env STUCK=1 TAXIWAY_GASTOWN_STOP_TIMEOUT_SECONDS=0)"; then
  _pass "the tmux server that gt down keeps does not block"
else
  _fail "the tmux server that gt down keeps does not block" "$out"
fi

_process 7 dolt "$hq/.dolt-data"
_process 8 bash "$tmp/work/gt-other"
if ! out="$(run_stop env STUCK=1 TAXIWAY_GASTOWN_STOP_TIMEOUT_SECONDS=0)" && [[ "$out" == *"7 dolt ($hq/.dolt-data)"* && "$out" != *"8 bash"* && "$out" != *"6 tmux"* ]]; then
  _pass "fails and names what still works in the HQ"
else
  _fail "fails and names what still works in the HQ" "$out"
fi
rm -rf "$tmp/proc/7"

_process 9 gt "$hq (deleted)"
if ! out="$(run_stop env STUCK=1 TAXIWAY_GASTOWN_STOP_TIMEOUT_SECONDS=0 TAXIWAY_LAB=demo)" && [[ "$out" == *"9 gt ($hq (deleted))"* && "$out" == *"taxiway down demo"* ]]; then
  _pass "sees a process of an HQ that was deleted and created again"
else
  _fail "sees a process of an HQ that was deleted and created again" "$out"
fi
rm -rf "$tmp/proc/9"

rmdir "$hq/mayor"
if out="$(run_stop env)" && [[ "$(cat "$tmp/gt.log")" != *"gt down"* ]]; then
  _pass "an HQ that was never completed can be reset"
else
  _fail "an HQ that was never completed can be reset" "$out" "$(cat "$tmp/gt.log")"
fi
mkdir "$hq/mayor"

if out="$(run_stop env GT_DOWN_STATUS=1)" && [[ "$out" == *"WARN: gt down reported a failure"* ]]; then
  _pass "a broken HQ can still be reset when nothing runs"
else
  _fail "a broken HQ can still be reset when nothing runs" "$out"
fi

mkdir "$tmp/no-gt"
for tool in timeout tmux sleep; do ln -s "$fake_bin/$tool" "$tmp/no-gt/$tool"; done
_process 10 claude "$hq"
if ! out="$(run_stop env PATH="$tmp/no-gt:/usr/bin:/bin" STUCK=1 TAXIWAY_GASTOWN_STOP_TIMEOUT_SECONDS=0)" && [[ "$out" == *"10 claude ($hq)"* ]]; then
  _pass "looks at what still runs even without gt"
else
  _fail "looks at what still runs even without gt" "$out"
fi
rm -rf "$tmp/proc/10"

echo ""
echo "Results: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]

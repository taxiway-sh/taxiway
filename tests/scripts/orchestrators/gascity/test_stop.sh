#!/usr/bin/env bash
# tests/scripts/orchestrators/gascity/test_stop.sh - stop hook tests for the Gas City adapter.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/../../../.." && pwd)"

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
home="$tmp/home"
fake_bin="$tmp/bin"
city="$tmp/work/gc"
mkdir -p "$home" "$fake_bin" "$city"
touch "$city/city.toml"
mkdir -p "$tmp/proc"
# The hook closes Taxiway's session only in a lab: run a copy whose lab is this directory.
lab="$tmp/lab"
mkdir -p "$lab"
cp -R "$ROOT_DIR/infra" "$ROOT_DIR/orchestrators" "$lab/"
sed -i.bak "s#== /lab/infra/commands#== $lab/infra/commands#" "$lab/infra/commands/steps.sh"
STOP_SH="$lab/orchestrators/gascity/stop.sh"

# Fake gc: the supervisor runs while $GC_RUNNING exists; a sticky supervisor
# refuses to stop. `gc stop` number $GC_STOP_WORKS_ON ends the processes of the city.
cat > "$fake_bin/gc" <<'EOF'
#!/usr/bin/env bash
printf 'gc %s\n' "$*" >> "$GC_LOG"
case "$1 ${2:-}" in
  "supervisor status") [[ -f "$GC_RUNNING" ]] ;;
  "supervisor stop") [[ -n "${GC_SUPERVISOR_STICKY:-}" ]] || rm -f "$GC_RUNNING" ;;
  "stop "*)
    if (( $(grep -c '^gc stop' "$GC_LOG") >= ${GC_STOP_WORKS_ON:-1} )); then
      rm -rf "$GASCITY_PROC_DIR"/1[0-9][0-9]
      [[ -z "${GC_STOP_WARNS:-}" ]] || echo "gc stop: bead store: still open" >&2
    else
      [[ -n "${GC_STOP_SILENT:-}" ]] || echo "bead store is locked" >&2
      exit 1
    fi ;;
esac
EOF
cat > "$fake_bin/pkill" <<'EOF'
#!/usr/bin/env bash
printf 'pkill %s\n' "$*" >> "$GC_LOG"
EOF
# The guest has coreutils' timeout; hosts such as macOS do not. The fakes
# return at once, so the stand-in runs the command without a bound.
cat > "$fake_bin/timeout" <<'EOF'
#!/usr/bin/env bash
shift
exec "$@"
EOF
# $HUNG_SUPERVISOR: its process is there, but `gc supervisor status` gets no answer.
cat > "$fake_bin/pgrep" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *"gc supervisor run") [[ -n "${HUNG_SUPERVISOR:-}" ]] && echo 77 ;;
  *"gc nudge poll") [[ -n "${POLLER_STAYS:-}" ]] ;;
  *) exit 1 ;;
esac
EOF
cat > "$fake_bin/tmux" <<'EOF'
#!/usr/bin/env bash
printf 'tmux %s\n' "$*" >> "$GC_LOG"
[[ "$1" != list-panes ]] || echo 41
EOF
# In a Lima VM, systemd starts a dead supervisor again after 5 seconds, unless its unit
# is stopped. $REVIVES is how many times it does so.
cat > "$fake_bin/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$GC_LOG"
[[ -z "${NO_USER_MANAGER:-}" ]] || exit 1
[[ "$*" != "--user stop gascity-supervisor.service" ]] || touch "$GC_LOG.unit-stopped"
EOF
# Between two empty listings, $COMES_BACK makes a process of the city appear once.
cat > "$fake_bin/sleep" <<'EOF'
#!/usr/bin/env bash
printf 'sleep %s\n' "$*" >> "$GC_LOG"
if [[ ! -e "$GC_LOG.unit-stopped" ]] && (( $(cat "$GC_LOG.revived" 2>/dev/null || echo 0) < ${REVIVES:-0} )); then
  echo $(( $(cat "$GC_LOG.revived" 2>/dev/null || echo 0) + 1 )) > "$GC_LOG.revived"
  touch "$GC_RUNNING"
fi
if [[ -n "${COMES_BACK:-}" && ! -e "$GC_LOG.back" ]]; then
  touch "$GC_LOG.back"
  cp -R "$COMES_BACK" "$GASCITY_PROC_DIR/150"
fi
EOF
chmod +x "$fake_bin/"*

# _process <pid> <name> <directory> [argument...]: 1xx belong to the city.
_process() {
  local dir="$tmp/proc/$1" name="$2" cwd="$3"
  shift 3
  mkdir -p "$dir"
  echo "$name" > "$dir/comm"
  ln -sfn "$cwd" "$dir/cwd"
  printf '%s\0' "$name" "$@" > "$dir/cmdline"
  printf 'Name:\t%s\nPPid:\t1\n' "$name" > "$dir/status"
}

_gc_stops() { grep -c '^gc stop' "$tmp/gc.log" || true; }

run_stop() {
  : > "$tmp/gc.log"
  rm -f "$tmp/gc.log."*
  PATH="$fake_bin:$PATH" HOME="$home" GC_LOG="$tmp/gc.log" GC_RUNNING="$tmp/running" GASCITY_PROC_DIR="$tmp/proc" \
    TAXIWAY_GASCITY_STOP_TIMEOUT_SECONDS=0 TAXIWAY_CITY_DIR="$city" "$@" 2>&1
}

echo "=== gascity stop hook ==="
touch "$tmp/running"
if out="$(run_stop env bash "$STOP_SH")"; then
  calls="$(cat "$tmp/gc.log")"
  if [[ "$calls" == *"gc stop $city"* && "$calls" == *"gc supervisor stop --wait"* && "$calls" == *"pkill -u $(id -u) -f gc nudge poll"* && ! -f "$tmp/running" ]]; then
    _pass "stops the city, the supervisor and the nudge pollers"
  else
    _fail "stops the city, the supervisor and the nudge pollers" "$calls"
  fi
else
  _fail "stops a running city" "$out"
fi

if [[ "$(_gc_stops)" == 1 ]]; then
  _pass "asks a city that stops only once"
else
  _fail "asks a city that stops only once" "$(cat "$tmp/gc.log")"
fi
if [[ "$(cat "$tmp/gc.log")" == *"gc supervisor stop"*"tmux kill-session -t =gascity"* ]]; then
  _pass "closes Taxiway's own session once the supervisor has stopped"
else
  _fail "closes Taxiway's own session once the supervisor has stopped" "$(cat "$tmp/gc.log")"
fi

if out="$(run_stop env bash "$STOP_SH")" && [[ "$(_gc_stops)" == 0 ]]; then
  _pass "does not wait on a stopped city that left nothing"
else
  _fail "does not wait on a stopped city that left nothing" "$out" "$(cat "$tmp/gc.log")"
fi

# The supervisor has died: its agents and bead stores go on.
_process 101 claude "$city/.gc/agents/mayor"
_process 102 dolt / --config "$city/.beads/dolt.yaml"
if out="$(run_stop env bash "$STOP_SH")" && [[ "$(_gc_stops)" == 1 && ! -e "$tmp/proc/101" ]]; then
  _pass "stops a city whose supervisor is gone"
else
  _fail "stops a city whose supervisor is gone" "$out" "$(cat "$tmp/gc.log")"
fi
rm -rf "$tmp/proc/"1*

_process 101 claude "$city/.gc/agents/mayor"
if out="$(run_stop env GC_STOP_WORKS_ON=2 GC_STOP_SILENT=1 bash "$STOP_SH")" && [[ "$(_gc_stops)" == 2 ]]; then
  _pass "asks a second time when gc stop fails"
else
  _fail "asks a second time when gc stop fails" "$out" "$(cat "$tmp/gc.log")"
fi
rm -rf "$tmp/proc/"1*

_process 150 bd "$city (deleted)" db-proxy-child
mv "$tmp/proc/150" "$tmp/bd"
if out="$(run_stop env COMES_BACK="$tmp/bd" bash "$STOP_SH")" && [[ "$(_gc_stops)" == 1 && ! -e "$tmp/proc/150" ]]; then
  _pass "sees a bead store that comes back after a first empty listing"
else
  _fail "sees a bead store that comes back after a first empty listing" "$out" "$(cat "$tmp/gc.log")"
fi
rm -rf "$tmp/proc/"1*

# The supervisor died just before the reset, and the city left nothing.
rm -f "$tmp/running"
if out="$(run_stop env REVIVES=9 bash "$STOP_SH")" && [[ ! -f "$tmp/running" && "$(_gc_stops)" == 0 ]]; then
  _pass "keeps systemd from starting a dead supervisor again"
else
  _fail "keeps systemd from starting a dead supervisor again" "$out" "$(cat "$tmp/gc.log")"
fi
rm -f "$tmp/running"
if out="$(run_stop env REVIVES=1 NO_USER_MANAGER=1 bash "$STOP_SH")" && [[ ! -f "$tmp/running" ]]; then
  _pass "stops a supervisor that comes back during the stop"
else
  _fail "stops a supervisor that comes back during the stop" "$out" "$(cat "$tmp/gc.log")"
fi
rm -f "$tmp/running"
if ! out="$(run_stop env REVIVES=99 NO_USER_MANAGER=1 bash "$STOP_SH")" && [[ "$(_gc_stops)" == 2 && "$out" == *"nothing was deleted"*"the Gas City supervisor"* ]]; then
  _pass "fails when the supervisor keeps coming back"
else
  _fail "fails when the supervisor keeps coming back" "$out" "$(cat "$tmp/gc.log")"
fi
rm -f "$tmp/running"

if ! out="$(run_stop env HUNG_SUPERVISOR=1 bash "$STOP_SH")" && [[ "$out" == *"nothing was deleted"*"77 gc (the Gas City supervisor)"* &&
  "$out" == *"--prepare-only"* ]]; then
  _pass "names a supervisor that does not answer"
else
  _fail "names a supervisor that does not answer" "$out"
fi

# 101 is found by its directory, 102 by its arguments alone, which can hold a key.
_process 101 claude "$tmp/work/repo (deleted)"
_process 102 dolt / --key sk-made-up --config "$city/.beads/dolt.yaml"
_process 103 less / "$tmp/work"
_process 201 "tmux: server" "$tmp/work"
_process 202 bash "$tmp/work-other"
if ! out="$(run_stop env GC_STOP_WORKS_ON=9 TAXIWAY_LAB=demo bash "$STOP_SH")" && [[ "$out" == *"101 claude"* && "$out" == *"102 dolt"* && "$out" == *"103 less"* &&
  "$out" != *"201 "* && "$out" != *"202 "* && "$out" == *"bead store is locked"* && "$out" == *"The city, or a part of it, is stopped"*"taxiway down demo; taxiway up demo"*"taxiway down demo; taxiway up demo --prepare-only"* ]]; then
  _pass "fails and names what does not stop"
else
  _fail "fails and names what does not stop" "$out"
fi
# Without a supervisor, a start would not stop the former agents.
if [[ "$out" != *"taxiway start"* && "$out" == *"taxiway shell is usually closed"*"Do not use --from start --force"* ]]; then
  _pass "does not advise a start beside what is left"
else
  _fail "does not advise a start beside what is left" "$out"
fi
if [[ "$out" != *"sk-made-up"* && "$out" != *"dolt.yaml"* ]]; then
  _pass "shows no argument of a process"
else
  _fail "shows no argument of a process" "$out"
fi
rm -rf "$tmp/proc/"[0-9]*

_process 101 claude "$city"
if ! out="$(run_stop env GC_STOP_WORKS_ON=9 GC_STOP_SILENT=1 bash "$STOP_SH")" && [[ "$out" == *"exit code 1"* ]]; then
  _pass "gives the exit code of a gc stop that fails without a message"
else
  _fail "gives the exit code of a gc stop that fails without a message" "$out"
fi
rm -rf "$tmp/proc/"[0-9]*

# The city has stopped, and what is left is the user's own.
_process 203 vim "$tmp/work/repo"
if ! out="$(run_stop env GC_STOP_WARNS=1 bash "$STOP_SH")" && [[ "$out" == *"203 vim"*"gc stop: bead store: still open"* ]]; then
  _pass "shows what a gc stop that succeeds complains about"
else
  _fail "shows what a gc stop that succeeds complains about" "$out"
fi
if ! out="$(run_stop env bash "$STOP_SH")" && [[ "$(_gc_stops)" == 1 && "$out" == *"203 vim"* ]]; then
  _pass "does not ask a second time for a process that gc stop leaves as it was"
else
  _fail "does not ask a second time for a process that gc stop leaves as it was" "$out" "$(cat "$tmp/gc.log")"
fi
rm -rf "$tmp/proc/"[0-9]*

_process 101 claude "$city"
_process 203 vim "$tmp/work/repo"
if ! out="$(run_stop env bash "$STOP_SH")" && [[ "$(_gc_stops)" == 1 && "$out" == *"203 vim"* && "$out" != *"101 claude"* ]]; then
  _pass "does not ask a second time when gc stop ended the rest"
else
  _fail "does not ask a second time when gc stop ended the rest" "$out" "$(cat "$tmp/gc.log")"
fi
rm -rf "$tmp/proc/"[0-9]*

_process 204 gc "$city" nudge poll
if ! out="$(run_stop env POLLER_STAYS=1 bash "$STOP_SH")" && [[ "$out" == *"204 gc"* ]]; then
  _pass "fails and names a nudge poller that stays"
else
  _fail "fails and names a nudge poller that stays" "$out"
fi
rm -rf "$tmp/proc/"[0-9]*

_process 101 claude "$city"
mv "$city/city.toml" "$tmp/city.toml"
if ! out="$(run_stop env bash "$STOP_SH")" && [[ "$(_gc_stops)" == 0 && "$out" == *"101 claude"* ]]; then
  _pass "names what is left of a city without its file"
else
  _fail "names what is left of a city without its file" "$out" "$(cat "$tmp/gc.log")"
fi
mv "$tmp/city.toml" "$city/city.toml"
rm -rf "$tmp/proc/"[0-9]*

# Without gc, what still runs decides.
mv "$fake_bin/gc" "$tmp/gc"
touch "$tmp/gc.log"
if command -v gc >/dev/null 2>&1; then
  echo "  SKIP: gc is installed on this machine"
else
  _process 203 vim "$tmp/work/repo"
  if ! out="$(run_stop env bash "$STOP_SH")" && [[ "$out" == *"nothing was deleted"*"203 vim"* ]]; then
    _pass "checks the processes without gc"
  else
    _fail "checks the processes without gc" "$out"
  fi
  rm -rf "$tmp/proc/"[0-9]*
  if out="$(run_stop env bash "$STOP_SH")" && [[ "$(cat "$tmp/gc.log")" == *"tmux kill-session -t =gascity"* ]]; then
    _pass "closes the session and succeeds without gc"
  else
    _fail "closes the session and succeeds without gc" "$out"
  fi
fi
mv "$tmp/gc" "$fake_bin/gc"

if ! out="$(run_stop env GASCITY_PROC_DIR="$tmp/missing" bash "$STOP_SH")" && [[ "$out" == *"nothing was deleted"*"could not be listed"* ]]; then
  _pass "fails when the processes cannot be listed"
else
  _fail "fails when the processes cannot be listed" "$out"
fi

# Gas City keeps its tmux server without a session, and no process shows it.
if out="$(run_stop env bash "$STOP_SH")" && [[ "$(tail -n 1 "$tmp/gc.log")" == "tmux -L gc kill-server" ]]; then
  _pass "ends the city's tmux server once nothing is left"
else
  _fail "ends the city's tmux server once nothing is left" "$out" "$(cat "$tmp/gc.log")"
fi
_process 203 vim "$tmp/work/repo"
if ! out="$(run_stop env bash "$STOP_SH")" && [[ "$(cat "$tmp/gc.log")" != *kill-server* ]]; then
  _pass "keeps the city's tmux server when reset is refused"
else
  _fail "keeps the city's tmux server when reset is refused" "$out"
fi
rm -rf "$tmp/proc/"[0-9]*

# A shell that launches the hook may name the workspace in its arguments.
cat > "$tmp/launch.sh" <<'EOF'
mkdir -p "$GASCITY_PROC_DIR/$$"
echo bash > "$GASCITY_PROC_DIR/$$/comm"
ln -s / "$GASCITY_PROC_DIR/$$/cwd"
printf 'bash\0-c\0env X=%s/repo bash stop.sh\0' "$TAXIWAY_WORK" > "$GASCITY_PROC_DIR/$$/cmdline"
printf 'PPid:\t1\n' > "$GASCITY_PROC_DIR/$$/status"
bash -c 'mkdir -p "$GASCITY_PROC_DIR/$$"; printf "PPid:\t%s\n" "$PPID" > "$GASCITY_PROC_DIR/$$/status"; exec bash "$1"' stop "$1"
EOF
if out="$(run_stop env TAXIWAY_WORK="$tmp/work" bash "$tmp/launch.sh" "$STOP_SH")" && [[ "$(_gc_stops)" == 0 ]]; then
  _pass "does not count the shells that run it"
else
  _fail "does not count the shells that run it" "$out"
fi
rm -rf "$tmp/proc/"[0-9]*

touch "$tmp/running"
if out="$(run_stop env GC_SUPERVISOR_STICKY=1 HUNG_SUPERVISOR=1 bash "$STOP_SH")"; then
  _fail "fails when the supervisor does not stop" "$out"
elif [[ "$out" == *"could not stop the running Gas City supervisor"*"nothing was deleted"*"77 gc (the Gas City supervisor)"*"taxiway down"* ]]; then
  _pass "fails when the supervisor does not stop"
else
  _fail "fails when the supervisor does not stop" "$out"
fi
rm -f "$tmp/running"

# `taxiway down` keeps the workspace, and limits this script to 30 seconds.
touch "$tmp/running"
_process 203 bash "$tmp/work/repo"
if out="$(run_stop env TAXIWAY_STOP_BEFORE_DOWN=true bash "$STOP_SH")" && [[ "$(_gc_stops)" == 1 && ! -f "$tmp/running" &&
  "$out" != *"203 bash"* && "$out" != *"session"* && "$(cat "$tmp/gc.log")" != *"sleep "* ]]; then
  _pass "stops the city before down without waiting for the user's own shell"
else
  _fail "stops the city before down without waiting for the user's own shell" "$out" "$(cat "$tmp/gc.log")"
fi
touch "$tmp/running"
if ! out="$(run_stop env bash "$STOP_SH")" && [[ "$out" == *"nothing was deleted"*"203 bash"* ]]; then
  _pass "refuses a reset with the same shell open"
else
  _fail "refuses a reset with the same shell open" "$out" "$(cat "$tmp/gc.log")"
fi
rm -rf "$tmp/proc/"[0-9]*
touch "$tmp/running"
if ! out="$(run_stop env TAXIWAY_STOP_BEFORE_DOWN=true GC_SUPERVISOR_STICKY=1 bash "$STOP_SH")" &&
  [[ "$out" == *"could not stop the running Gas City supervisor"* && "$out" != *"nothing was deleted"* ]]; then
  _pass "fails before down when the supervisor does not stop"
else
  _fail "fails before down when the supervisor does not stop" "$out"
fi
rm -f "$tmp/running"

if out="$(run_stop env TAXIWAY_EXECUTION_MODE=plan bash "$STOP_SH")" && [[ ! -s "$tmp/gc.log" ]]; then
  _pass "plan mode changes nothing"
else
  _fail "plan mode changes nothing" "$out" "$(cat "$tmp/gc.log")"
fi

echo ""
echo "Results: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]

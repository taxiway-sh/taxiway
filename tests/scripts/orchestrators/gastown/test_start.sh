#!/usr/bin/env bash
# tests/scripts/orchestrators/gastown/test_start.sh - contract tests for Gastown start phase.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
START_SH="$SCRIPT_DIR/../../../../orchestrators/gastown/start.sh"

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

_assert_contains() {
  local test_name="$1" output="$2" expected="$3"
  if grep -qF -- "$expected" <<<"$output"; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected to find: $expected" "in output: $output"
  fi
}

_assert_not_contains() {
  local test_name="$1" output="$2" unexpected="$3"
  if grep -qF -- "$unexpected" <<<"$output"; then
    _fail "$test_name" "did not expect to find: $unexpected" "in output: $output"
  else
    _pass "$test_name"
  fi
}

_assert_order() {
  local test_name="$1" output="$2" first="$3" second="$4"
  local first_line second_line
  first_line="$(grep -nF -- "$first" <<<"$output" | head -n1 | cut -d: -f1)"
  second_line="$(grep -nF -- "$second" <<<"$output" | head -n1 | cut -d: -f1)"
  if [[ -n "$first_line" && -n "$second_line" && "$first_line" -lt "$second_line" ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected '$first' before '$second'" "in output: $output"
  fi
}

_assert_count() {
  local test_name="$1" output="$2" expected="$3" needle="$4"
  local count
  count="$(grep -cF -- "$needle" <<<"$output" || true)"
  if [[ "$count" == "$expected" ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected $expected occurrence(s) of: $needle" "found $count in output: $output"
  fi
}

_write_fakes() {
  local fake_bin="$1"
  mkdir -p "$fake_bin"

  cat > "$fake_bin/gt" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'gt' >> "$GT_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$GT_LOG"
done
printf '\n' >> "$GT_LOG"

case "${1:-}" in
  daemon)
    case "${2:-}" in
      status)
        if [[ -f "${GT_DAEMON_STARTED_FILE:-$GT_LOG.daemon-started}" ]]; then
          printf '%s\n' "${GT_DAEMON_STATUS_AFTER_START_OUTPUT:-Daemon is running}"
          exit "${GT_DAEMON_STATUS_AFTER_START:-0}"
        fi
        printf '%s\n' "${GT_DAEMON_STATUS_OUTPUT:-Daemon is not running}"
        exit "${GT_DAEMON_STATUS:-1}"
        ;;
      start)
        touch "${GT_DAEMON_STARTED_FILE:-$GT_LOG.daemon-started}"
        exit 0
        ;;
      logs)
        if [[ -f "${GT_DAEMON_STARTED_FILE:-$GT_LOG.daemon-started}" ]]; then
          printf '%s\n' "${GT_DAEMON_LOGS_OUTPUT:-daemon logs}"
        else
          if [[ -n "${GT_DAEMON_LOGS_BEFORE_OUTPUT:-}" ]]; then
            printf '%s\n' "$GT_DAEMON_LOGS_BEFORE_OUTPUT"
          fi
        fi
        exit 0
        ;;
    esac
    ;;
  up|enable|status)
    if [[ "${1:-}" == "up" ]]; then
      exit "${GT_UP_STATUS:-0}"
    fi
    exit 0
    ;;
  crew)
    [[ "${2:-}" == "start" ]] && exit 0
    ;;
  shell)
    [[ "${2:-}" == "install" ]] && exit 0
    ;;
  doctor)
    exit 0
    ;;
  rig)
    if [[ -n "${GT_RIG_LIST:-}" ]]; then
      echo "$GT_RIG_LIST"
    else
      printf 'No rigs configured.\n\nAdd one with: gt rig add <name> <git-url>\n'
    fi
    exit "${GT_RIG_LIST_STATUS:-0}"
    ;;
  down)
    exit "${GT_DOWN_STATUS:-0}"
    ;;
  install)
    mkdir -p "$2/mayor"
    exit 0
    ;;
esac
EOF
  chmod +x "$fake_bin/gt"

  printf '#!/usr/bin/env bash\nshift\nexec "$@"\n' > "$fake_bin/timeout"
  chmod +x "$fake_bin/timeout"

  cat > "$fake_bin/tmux" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'tmux' >> "$TMUX_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$TMUX_LOG"
done
printf '\n' >> "$TMUX_LOG"

if [[ "${1:-}" == "has-session" ]]; then
  exit 1
fi
exit 0
EOF
  chmod +x "$fake_bin/tmux"
}

echo "=== gastown start waits for daemon heartbeat before gt up ==="

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fake_bin="$tmp/bin"
_write_fakes "$fake_bin"

gt_log="$tmp/gt.log"
tmux_log="$tmp/tmux.log"
home="$tmp/home"
hq="$tmp/hq"
mkdir -p "$home" "$hq/.claude" "$hq/demo_rig/crew/demo_crew"
touch "$hq/.taxiway-hq-initialized"

PATH="$fake_bin:$PATH" \
HOME="$home" \
GT_LOG="$gt_log" \
ENABLE_TOOL_SEARCH=false \
ENABLE_CLAUDEAI_MCP_SERVERS=true \
TAXIWAY_SET_TOOL_SEARCH=auto:5 \
TAXIWAY_SET_CLAUDEAI_MCP_SERVERS= \
TMUX_LOG="$tmux_log" \
GT_DAEMON_STATUS=1 \
GT_DAEMON_STATUS_OUTPUT="Daemon is not running" \
GT_DAEMON_LOGS_OUTPUT="Heartbeat complete (#1)" \
TAXIWAY_HQ_DIR="$hq" \
TAXIWAY_SET_MODEL="test-selected-claude-model" \
TAXIWAY_LITELLM_API_KEY="test-key" \
TAXIWAY_RIG_NAME="demo_rig" \
TAXIWAY_CREW_NAME="demo_crew" \
bash "$START_SH" >/dev/null

gt_output="$(cat "$gt_log")"
if python3 - "$hq/settings/agents.json" "$hq/settings/config.json" "$hq" <<'PY'
import json
import sys

registry = json.load(open(sys.argv[1]))
settings = json.load(open(sys.argv[2]))
agent = registry["agents"]["claude-code-litellm"]
assert agent["provider"] == "claude"
assert agent["command"] == "/lab/orchestrators/gastown/launch-agent.sh"
assert agent["args"] == [sys.argv[3], "claude", "--model", "test-selected-claude-model", "--dangerously-skip-permissions"]
assert agent["process_names"] == ["claude", "node"]
assert "TAXIWAY_WORKSPACE_TRUST_ROOT" not in agent["env"]
assert settings["default_agent"] == "claude-code-litellm"
for role in ("boot", "crew", "deacon", "dog", "mayor", "polecat", "refinery", "witness"):
    assert settings["role_agents"][role] == "claude-code-litellm"
PY
then
  _pass "all Gastown roles use the launcher and recognize the final Claude process"
else
  _fail "all Gastown roles use the launcher and recognize the final Claude process"
fi
_assert_contains "checks daemon status" "$gt_output" "gt daemon status"
_assert_contains "starts daemon before gt up when heartbeat is absent" "$gt_output" "gt daemon start"
_assert_contains "checks daemon logs for heartbeat" "$gt_output" "gt daemon logs -n 1000"
_assert_contains "runs gt up" "$gt_output" "gt up"
_assert_order "starts daemon before gt up" "$gt_output" "gt daemon start" "gt up"
_assert_order "waits for heartbeat before gt up" "$gt_output" "gt daemon logs -n 1000" "gt up"
_assert_count "does not retry gt up" "$gt_output" 1 "gt up"
_assert_not_contains "does not print old retry diagnostic" "$gt_output" "Gastown startup failed on attempt"

echo "=== gastown restart applies overrides and restores defaults ==="
for value in false true ''; do
  PATH="$fake_bin:$PATH" HOME="$home" GT_LOG="$gt_log" TMUX_LOG="$tmux_log" \
  GT_DAEMON_STATUS_AFTER_START_OUTPUT="Daemon is running. Last heartbeat: now" \
  GT_DAEMON_LOGS_OUTPUT="Heartbeat complete (#1)" \
  TAXIWAY_HQ_DIR="$hq" TAXIWAY_LITELLM_API_KEY="test-key" TAXIWAY_SET_MODEL="test-selected-claude-model" \
  TAXIWAY_SET_TOOL_SEARCH="$value" TAXIWAY_SET_CLAUDEAI_MCP_SERVERS="$value" \
  bash "$START_SH" >/dev/null
  if python3 - "$START_SH" "$home" "$hq" "$value" <<'PY'
import json
import os
from pathlib import Path
import subprocess
import sys

launcher = Path(sys.argv[1]).with_name("launch-agent.sh")
env = dict(os.environ, HOME=sys.argv[2], ENABLE_TOOL_SEARCH="stale",
           ENABLE_CLAUDEAI_MCP_SERVERS="stale",
           TAXIWAY_LITELLM_BASE_URL="http://gateway.example:4000",
           TAXIWAY_LITELLM_API_KEY="test-key")
result = subprocess.run(
    ["bash", str(launcher), sys.argv[3], sys.executable, "-c",
     'import json, os; print(json.dumps([os.environ.get("ENABLE_TOOL_SEARCH"), os.environ.get("ENABLE_CLAUDEAI_MCP_SERVERS")]))'],
    cwd=sys.argv[3], env=env, capture_output=True, text=True, check=True)
assert json.loads(result.stdout) == [sys.argv[4] or "true", sys.argv[4] or "false"]
PY
  then
    _pass "restart applies MCP settings (${value:-defaults})"
  else
    _fail "restart applies MCP settings (${value:-defaults})"
  fi
done

echo "=== gastown start --force deletes the HQ only when confirmed ==="
force_hq="$tmp/force-hq"
mkdir -p "$force_hq/demo_rig/crew/demo_crew" "$force_hq/mayor"
touch "$force_hq/.taxiway-hq-initialized"
# A port of this test: the host may run its own server on the default one.
force_port="$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
mkdir -p "$tmp/force-proc"
git init -q "$force_hq/demo_rig/crew/demo_crew"
# Lines left in the lab's env file must not ask for the deletion or confirm it.
force_home="$tmp/force-home"
mkdir -p "$force_home/.config/taxiway"
for name in TAXIWAY_FORCE TAXIWAY_FORCE_CONFIRMED FORCE FORCE_CONFIRMED; do
  echo "$name=true"
done > "$force_home/.config/taxiway/env"
# Nor may one make a dry run real.
echo "TAXIWAY_EXECUTION_MODE=apply" >> "$force_home/.config/taxiway/env"
echo work > "$force_hq/demo_rig/crew/demo_crew/unsaved.txt"

run_force() {
  PATH="$fake_bin:$PATH" HOME="$force_home" GT_LOG="$tmp/force-gt.log" TMUX_LOG="$tmux_log" \
  GT_DAEMON_STATUS_AFTER_START_OUTPUT="Daemon is running. Last heartbeat: now" \
  GT_DAEMON_LOGS_OUTPUT="Heartbeat complete (#1)" \
  TAXIWAY_HQ_DIR="$force_hq" TAXIWAY_LAB=demo TAXIWAY_LITELLM_API_KEY="test-key" \
  TAXIWAY_SET_MODEL="test-selected-claude-model" TAXIWAY_FORCE=true \
  TAXIWAY_RIG_NAME=demo_rig TAXIWAY_CREW_NAME=demo_crew GT_DOLT_PORT="$force_port" \
  GASTOWN_PROC_DIR="$tmp/force-proc" "$@" bash "$START_SH" 2>&1
}

force_output="$(run_force env TAXIWAY_FORCE=false TAXIWAY_FORCE_CONFIRMED=false)"
if [[ -f "$force_hq/demo_rig/crew/demo_crew/unsaved.txt" ]]; then
  _pass "a plain start keeps the HQ whatever the env file says"
else
  _fail "a plain start keeps the HQ whatever the env file says" "$force_output"
fi
_assert_contains "a plain start runs the crew of the rig" "$(cat "$tmp/force-gt.log")" "gt crew start --rig demo_rig"

: > "$tmp/force-gt.log"
set +e
force_output="$(run_force env)"
force_status=$?
set -e
if [[ "$force_status" != 0 && -f "$force_hq/demo_rig/crew/demo_crew/unsaved.txt" ]]; then
  _pass "keeps the HQ without --yes"
else
  _fail "keeps the HQ without --yes" "status $force_status" "$force_output"
fi
_assert_contains "names the directory" "$force_output" "--force deletes the Gas Town HQ at $force_hq"
_assert_contains "names the repository with work" "$force_output" "$force_hq/demo_rig/crew/demo_crew: uncommitted files: 1, commits not pushed: 0, stashes: 0"
_assert_contains "says how to confirm" "$force_output" "taxiway start demo --force --yes"
_assert_contains "the refusal names the work pushed only to the lab's repository" "$force_output" "pushed only to the lab's repository"
_assert_not_contains "runs no gt command before the confirmation" "$(cat "$tmp/force-gt.log")" "gt"

force_output="$(run_force env TAXIWAY_EXECUTION_MODE=plan TAXIWAY_FORCE_CONFIRMED=true)"
if [[ -f "$force_hq/demo_rig/crew/demo_crew/unsaved.txt" ]]; then
  _pass "the plan of a confirmed command deletes nothing"
else
  _fail "the plan of a confirmed command deletes nothing" "$force_output"
fi
_assert_contains "the plan of a confirmed command announces the new HQ" "$force_output" "Initializing Gas Town HQ"
_assert_contains "the plan of a confirmed command stops the services" "$force_output" "Stopping the services of the Gas Town HQ"
_assert_not_contains "the plan of a confirmed command starts no crew" "$force_output" "Starting crew workspace"
_assert_contains "the plan of a confirmed command says how to add the repository back" "$force_output" "taxiway workspace demo"
force_output="$(run_force env TAXIWAY_EXECUTION_MODE=plan)"
_assert_contains "the plan names the repository with work" "$force_output" "$force_hq/demo_rig/crew/demo_crew:"
_assert_contains "the plan says that --yes is needed" "$force_output" "Without --yes, nothing is deleted"
_assert_contains "the plan names the work pushed only to the lab's repository" "$force_output" "pushed only to the lab's repository"
_assert_not_contains "the plan of a refused command announces no new HQ" "$force_output" "Initializing Gas Town HQ"
force_output="$(run_force env TAXIWAY_EXECUTION_MODE=plan TAXIWAY_PLAN_INSPECTION=unavailable)"
_assert_contains "the plan of a stopped lab says that --yes is needed" "$force_output" "an existing HQ is deleted only with --yes"
force_output="$(run_force env TAXIWAY_EXECUTION_MODE=plan TAXIWAY_RIG_NAME=)"
_assert_not_contains "a lab without a repository has no such work" "$force_output" "pushed only to the lab's repository"

# _expect_kept <name> <message> <env...>: the confirmed command fails and the HQ
# is where it was, with its content.
_expect_kept() {
  local name="$1" message="$2" status
  shift 2
  : > "$tmp/force-gt.log"
  set +e
  force_output="$(run_force env TAXIWAY_FORCE_CONFIRMED=true "$@")"
  status=$?
  set -e
  if [[ "$status" != 0 && -f "$force_hq/demo_rig/crew/demo_crew/unsaved.txt" && -f "$force_hq/.taxiway-hq-initialized" ]]; then
    _pass "$name"
  else
    _fail "$name" "status $status" "$force_output"
  fi
  _assert_contains "$name: says why" "$force_output" "$message"
  _assert_contains "$name: says how to go on" "$force_output" "taxiway start demo --force --yes"
  _assert_contains "$name: says how to stop everything" "$force_output" "taxiway down demo"
  _assert_contains "$name: says how to start the HQ again" "$force_output" "taxiway up demo --from start --force"
  _assert_not_contains "$name: installs nothing" "$(cat "$tmp/force-gt.log")" "gt install"
}

_expect_kept "keeps the HQ when its services do not stop" "could not stop the Gas Town services" GT_DOWN_STATUS=1

mv "$force_hq/.taxiway-hq-initialized" "$tmp/marker"
if force_output="$(run_force env TAXIWAY_FORCE_CONFIRMED=true GT_DOWN_STATUS=1)"; then
  _fail "keeps an HQ that has no marker" "$force_output"
else
  _pass "keeps an HQ that has no marker"
fi
_assert_contains "an HQ without marker: says how to stop everything" "$force_output" "taxiway down demo"
_assert_not_contains "an HQ without marker: does not offer to start it" "$force_output" "--from start --force"
mv "$tmp/marker" "$force_hq/.taxiway-hq-initialized"

mkdir -p "$tmp/force-proc/7"
echo claude > "$tmp/force-proc/7/comm"
ln -s "$force_hq/demo_rig" "$tmp/force-proc/7/cwd"
_expect_kept "keeps the HQ while a process works in it" "7 claude ($force_hq/demo_rig)" TAXIWAY_GASTOWN_STOP_TIMEOUT_SECONDS=0
rm -rf "$tmp/force-proc/7"

python3 -c 'import socket, sys, time
s = socket.socket()
s.bind(("127.0.0.1", int(sys.argv[1])))
s.listen()
open(sys.argv[2], "w").close()
time.sleep(60)' "$force_port" "$tmp/listening" &
listener=$!
while [[ ! -e "$tmp/listening" ]] && kill -0 "$listener" 2>/dev/null; do sleep 0.1; done
_expect_kept "keeps the HQ when its database port is still in use" "port $force_port is still in use" TAXIWAY_GASTOWN_PORT_TIMEOUT_SECONDS=0
kill "$listener"
wait "$listener" 2>/dev/null || true

: > "$tmp/force-gt.log"
force_output="$(run_force env TAXIWAY_FORCE_CONFIRMED=true)"
_assert_order "stops the services before creating the new HQ" "$(cat "$tmp/force-gt.log")" "gt down --all --polecats" "gt install"
if [[ ! -e "$force_hq/demo_rig" ]]; then
  _pass "deletes the HQ with --yes"
else
  _fail "deletes the HQ with --yes" "$force_output"
fi
_assert_contains "says that an interruption cancels nothing" "$force_output" "Interrupting the command may not cancel this"
_assert_contains "creates the HQ again" "$(cat "$tmp/force-gt.log")" "gt install $force_hq --git"
_assert_not_contains "does not start a crew on the missing rig" "$(cat "$tmp/force-gt.log")" "gt crew start"
_assert_contains "says it again at the end" "${force_output##*tmux session}" "no crew was started"
_assert_contains "says how to add the repository back" "$force_output" "taxiway workspace demo"

: > "$tmp/force-gt.log"
force_output="$(run_force env TAXIWAY_FORCE=false TAXIWAY_FORCE_CONFIRMED=false GT_RIG_LIST='[{"name": "demo_rig"}]')"
_assert_contains "a known rig whose directory is missing is not passed over" "$(cat "$tmp/force-gt.log")" "gt crew start --rig demo_rig"

: > "$tmp/force-gt.log"
force_output="$(run_force env TAXIWAY_FORCE=false TAXIWAY_FORCE_CONFIRMED=false TAXIWAY_RIG_NAME=rig)"
_assert_not_contains "Gas Town's advice is not taken for a rig" "$(cat "$tmp/force-gt.log")" "gt crew start"
_assert_contains "says that the repository is not a rig" "$force_output" "the repository is not a rig of this HQ"

: > "$tmp/force-gt.log"
force_output="$(run_force env TAXIWAY_FORCE=false TAXIWAY_FORCE_CONFIRMED=false GT_RIG_LIST_STATUS=1)"
_assert_contains "a failed list of the rigs does not hide the crew" "$(cat "$tmp/force-gt.log")" "gt crew start --rig demo_rig"

rm -rf "$force_hq/mayor"
: > "$tmp/force-gt.log"
force_output="$(run_force env TAXIWAY_FORCE_CONFIRMED=true)"
_assert_not_contains "an HQ that was never completed has no service to stop" "$(cat "$tmp/force-gt.log")" "gt down"
_assert_contains "an HQ that was never completed is created again" "$(cat "$tmp/force-gt.log")" "gt install $force_hq --git"

echo "=== gastown start logs daemon output when gt up fails ==="

tmp_failure="$(mktemp -d)"
trap 'rm -rf "$tmp" "$tmp_failure"' EXIT
fake_bin_failure="$tmp_failure/bin"
_write_fakes "$fake_bin_failure"

gt_log_failure="$tmp_failure/gt.log"
tmux_log_failure="$tmp_failure/tmux.log"
stderr_failure="$tmp_failure/stderr.log"
home_failure="$tmp_failure/home"
hq_failure="$tmp_failure/hq"
mkdir -p "$home_failure" "$hq_failure/.claude" "$hq_failure/demo_rig/crew/demo_crew"
touch "$hq_failure/.taxiway-hq-initialized"

set +e
PATH="$fake_bin_failure:$PATH" \
HOME="$home_failure" \
GT_LOG="$gt_log_failure" \
TMUX_LOG="$tmux_log_failure" \
GT_UP_STATUS=1 \
GT_DAEMON_STATUS=1 \
GT_DAEMON_STATUS_OUTPUT="Daemon is not running" \
GT_DAEMON_LOGS_OUTPUT="Heartbeat complete (#1)" \
TAXIWAY_HQ_DIR="$hq_failure" \
TAXIWAY_SET_MODEL="test-selected-claude-model" \
TAXIWAY_LITELLM_API_KEY="test-key" \
TAXIWAY_RIG_NAME="demo_rig" \
TAXIWAY_CREW_NAME="demo_crew" \
bash "$START_SH" >/dev/null 2>"$stderr_failure"
status_failure=$?
set -e

gt_output_failure="$(cat "$gt_log_failure")"
stderr_output_failure="$(cat "$stderr_failure")"
if [[ "$status_failure" != "0" ]]; then
  _pass "returns non-zero when gt up fails"
else
  _fail "returns non-zero when gt up fails" "expected non-zero status"
fi
_assert_contains "runs gt up before logging failure" "$gt_output_failure" "gt up"
_assert_contains "logs daemon output after gt up failure" "$gt_output_failure" "gt daemon logs"
_assert_count "reads daemon logs for heartbeat and failure" "$gt_output_failure" 3 "gt daemon logs"
_assert_contains "prints daemon logs to stderr" "$stderr_output_failure" "Heartbeat complete"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]

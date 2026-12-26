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
      stop)
        rm -f "${GT_DAEMON_STARTED_FILE:-$GT_LOG.daemon-started}"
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
esac
EOF
  chmod +x "$fake_bin/gt"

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

echo "=== gastown start routes roles to the models of the profile ==="
profile_dir="$SCRIPT_DIR/../../../../orchestrators/gastown/profiles/budget"
hq_profile="$tmp/hq-profile"
mkdir -p "$hq_profile/.claude"
touch "$hq_profile/.taxiway-hq-initialized"

_start_profile_hq() {
  env PATH="$fake_bin:$PATH" HOME="$home" GT_LOG="$gt_log" TMUX_LOG="$tmux_log" \
    GT_DAEMON_STATUS_AFTER_START_OUTPUT="Daemon is running. Last heartbeat: now" \
    GT_DAEMON_LOGS_OUTPUT="Heartbeat complete (#1)" \
    TAXIWAY_HQ_DIR="$hq_profile" TAXIWAY_LITELLM_API_KEY="test-key" TAXIWAY_SET_MODEL="test-selected-claude-model" \
    ANTHROPIC_DEFAULT_SONNET_MODEL="test-sonnet" ANTHROPIC_DEFAULT_HAIKU_MODEL="test-haiku" \
    "$@" bash "$START_SH" >/dev/null
}

# _check_routing <models>: "budget", "single" for the preset alone, or "removed" for
# the preset alone after a profile.
_check_routing() {
  python3 - "$hq_profile" "$1" <<'PY'
import json
import sys

hq, routing = sys.argv[1:]
settings = json.load(open(f"{hq}/settings/config.json"))
registry = json.load(open(f"{hq}/settings/agents.json"))["agents"]
low = {"boot", "dog"}
for role in ("boot", "crew", "deacon", "dog", "mayor", "polecat", "refinery", "witness"):
    name = settings["role_agents"][role]
    # Gas Town prefers an agent of config.json, which would bypass the launcher.
    assert name not in settings.get("agents", {}), role
    agent = registry[name]
    model = "test-selected-claude-model"
    if routing == "budget":
        model = "test-haiku" if role in low else "test-sonnet"
    assert agent["command"] == "/lab/orchestrators/gastown/launch-agent.sh", role
    assert agent["args"] == [hq, "claude", "--model", model, "--dangerously-skip-permissions"], (role, agent["args"])
    assert agent["process_names"] == ["claude", "node"], role
# What Gas Town falls back to must stay behind the gateway.
assert settings["default_agent"] == "claude-code-litellm", settings["default_agent"]
assert "claude-code-litellm" in registry
if routing == "budget":
    assert settings["role_effort"]["boot"] == "low"
else:
    for key in ("role_effort", "cost_tier", "scheduler"):
        assert key not in settings, key
if routing == "removed":
    # A running agent hands off to the agent it was started with.
    for name in ("claude-sonnet", "claude-haiku"):
        assert registry[name]["command"] == "/lab/orchestrators/gastown/launch-agent.sh", name
PY
}

_expect_routing() {
  if _check_routing "$2"; then _pass "$1"; else _fail "$1"; fi
}

_start_profile_hq
_expect_routing "without a profile, every role has the single model" single

: > "$gt_log"
_start_profile_hq TAXIWAY_ORCH_PROFILE_DIR="$profile_dir"
_expect_routing "the budget profile chooses the model of each role" budget
_assert_order "a running daemon restarts to know the new agents" "$(cat "$gt_log")" "gt daemon stop" "gt daemon start"

: > "$gt_log"
_start_profile_hq TAXIWAY_ORCH_PROFILE_DIR="$profile_dir"
_expect_routing "installing the profile again gives the same routing" budget
_assert_not_contains "the daemon keeps running when nothing changed" "$(cat "$gt_log")" "gt daemon stop"

: > "$gt_log"
_start_profile_hq
_expect_routing "a start without the profile goes back to the single model" removed
_assert_contains "the daemon restarts after that too" "$(cat "$gt_log")" "gt daemon stop"

_start_profile_hq TAXIWAY_ORCH_PROFILE_DIR="$profile_dir"
_start_profile_hq TAXIWAY_ORCH_PROFILE_CLEAR=true
_expect_routing "removing the profile restores the single model" removed

python3 - "$hq_profile/settings/config.json" <<'PY'
import json
import sys

settings = json.load(open(sys.argv[1]))
settings["scheduler"] = {"max_polecats": 3}
json.dump(settings, open(sys.argv[1], "w"))
path = sys.argv[1].replace("config.json", "agents.json")
registry = json.load(open(path))
registry["agents"]["own-agent"] = {"command": "own-command"}
json.dump(registry, open(path, "w"))
PY
_start_profile_hq
_assert_contains "without a profile, a start keeps the lab's own settings" "$(cat "$hq_profile/settings/config.json")" '"max_polecats": 3'
_assert_contains "without a profile, a start keeps the lab's own agents" "$(cat "$hq_profile/settings/agents.json")" '"own-command"'

touch "$hq_profile/from-the-former-hq"
_start_profile_hq TAXIWAY_ORCH_PROFILE_DIR="$profile_dir" TAXIWAY_FORCE=true TAXIWAY_FORCE_CONFIRMED=true
if [[ ! -e "$hq_profile/from-the-former-hq" ]]; then _pass "a forced start replaces the HQ"; else _fail "a forced start replaces the HQ"; fi
_expect_routing "a forced start installs the profile in the new HQ" budget

_profile_plan() {
  env PATH="$fake_bin:$PATH" HOME="$home" GT_LOG="$gt_log" TMUX_LOG="$tmux_log" TAXIWAY_EXECUTION_MODE=plan \
    TAXIWAY_HQ_DIR="$hq_profile" TAXIWAY_LITELLM_API_KEY="test-key" TAXIWAY_SET_MODEL="test-selected-claude-model" "$@" bash "$START_SH"
}
_assert_contains "the plan says that the settings of a removed profile are reset" "$(_profile_plan)" "Resetting the Gas Town settings of the removed profile"
python3 - "$hq_profile/settings/agents.json" <<'PY'
import json
import sys

registry = json.load(open(sys.argv[1]))
registry["agents"]["own-agent"] = {"command": "own-command"}
json.dump(registry, open(sys.argv[1], "w"))
PY
_assert_not_contains "the plan of a selected profile resets nothing" "$(_profile_plan TAXIWAY_ORCH_PROFILE_NAME=budget)" "Resetting the Gas Town settings"
_start_profile_hq
_expect_routing "removing the profile after a forced start restores the single model" removed
_assert_contains "removing a profile keeps the lab's own agents" "$(cat "$hq_profile/settings/agents.json")" '"own-command"'

echo "=== gastown start keeps every role on a launcher agent ==="
# The user's own Claude agent, added in the lab without a profile.
python3 - "$hq_profile/settings/config.json" <<'PY'
import json
import sys

settings = json.load(open(sys.argv[1]))
settings["agents"] = {"own-claude": {"command": "claude", "args": ["--model", "own-model"], "env": {"ANTHROPIC_BASE_URL": "http://own.example"}}}
json.dump(settings, open(sys.argv[1], "w"))
PY
_start_profile_hq
if python3 - "$hq_profile/settings" <<'PY'
import json
import sys

settings = json.load(open(f"{sys.argv[1]}/config.json"))
registry = json.load(open(f"{sys.argv[1]}/agents.json"))["agents"]
assert settings["agents"] == {"own-claude": {"command": "claude", "args": ["--model", "own-model"], "env": {"ANTHROPIC_BASE_URL": "http://own.example"}}}
assert "own-claude" not in registry
PY
then
  _pass "without a profile, a start leaves the user's own Claude agent alone"
else
  _fail "without a profile, a start leaves the user's own Claude agent alone"
fi

other_profile="$tmp/other-profile"
mkdir -p "$other_profile/settings"
cat > "$other_profile/settings/config.json" <<'JSON'
{
  "default_agent": "cheap",
  "agents": {
    "cheap": {"command": "claude", "args": ["--model", "sonnet"]},
    "not-claude": {"command": "other-tool"}
  },
  "role_agents": {"mayor": "missing", "crew": "not-claude", "witness": "cheap"}
}
JSON
_start_profile_hq TAXIWAY_ORCH_PROFILE_DIR="$other_profile"
if python3 - "$hq_profile/settings" <<'PY'
import json
import sys

roles = json.load(open(f"{sys.argv[1]}/config.json"))["role_agents"]
registry = json.load(open(f"{sys.argv[1]}/agents.json"))["agents"]
assert roles["mayor"] == "claude-code-litellm", roles
assert roles["crew"] == "claude-code-litellm", roles
assert roles["witness"] == "cheap", roles
assert roles["deacon"] == "cheap", roles
for role, name in roles.items():
    assert registry[name]["command"] == "/lab/orchestrators/gastown/launch-agent.sh", role
PY
then
  _pass "a role with an unknown or other agent uses the lab's preset"
else
  _fail "a role with an unknown or other agent uses the lab's preset"
fi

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

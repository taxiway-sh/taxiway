#!/usr/bin/env bash
# tests/scripts/orchestrators/gascity/test_start.sh - contract tests for the Gas City start phase.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
START_SH="$SCRIPT_DIR/../../../../orchestrators/gascity/start.sh"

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

_assert_line() {
  local test_name="$1" output="$2" expected="$3"
  if grep -qxF -- "$expected" <<<"$output"; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected the exact line: $expected" "in output: $output"
  fi
}

_assert_order() {
  local test_name="$1" output="$2" first="$3" second="$4"
  local first_line second_line
  first_line="$(grep -nF -- "$first" <<<"$output" | head -n1 | cut -d: -f1)" || true
  second_line="$(grep -nF -- "$second" <<<"$output" | tail -n1 | cut -d: -f1)" || true
  if [[ -n "$first_line" && -n "$second_line" && "$first_line" -lt "$second_line" ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected '$first' before '$second'" "in output: $output"
  fi
}

_write_fakes() {
  local fake_bin="$1"
  mkdir -p "$fake_bin"

  # Fake gc: the supervisor runs once `gc start` was called; session state
  # comes from $GC_SESSION_STATE. $GC_CITY_LISTED is a city that stayed
  # registered; `gc start` refuses it until the supervisor reports it.
  cat > "$fake_bin/gc" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'gc' >> "$GC_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$GC_LOG"
done
printf '\n' >> "$GC_LOG"
case "$1 ${2:-}" in
  "init "*)
    mkdir -p "$2"
    printf '[workspace]\nprovider = "claude"\n\n[providers]\n[providers.claude]\nbase = "builtin:claude"\nready_delay_ms = 0\n' > "$2/city.toml"
    ;;
  "supervisor status")
    [[ -f "$GC_RUNNING" ]]
    ;;
  "supervisor stop")
    if [[ -n "${GC_SUPERVISOR_STICKY:-}" ]]; then
      echo "fake: supervisor refused to stop" >&2
      exit 1
    fi
    rm -f "$GC_RUNNING"
    ;;
  "supervisor start")
    printf 'detached GC_SUPERVISOR_ENV=%s TAXIWAY_LITELLM_API_KEY=%s\n' "${GC_SUPERVISOR_ENV:-}" "${TAXIWAY_LITELLM_API_KEY:+set}" >> "$GC_LOG"
    touch "$GC_RUNNING"
    echo "Dashboard:  http://127.0.0.1:8372/"
    ;;
  "cities "*)
    if [[ -n "${GC_CITIES_FAILS:-}" ]]; then
      echo "fake: unreadable registry" >&2
      exit 1
    fi
    printf '{"schema_version":"1","cities":[%s]}\n' "${GC_CITY_LISTED:+{\"name\":\"gc\",\"path\":\"$GC_CITY_LISTED\"\}}"
    ;;
  "start "*)
    if [[ -n "${GC_CITY_LISTED:-}" && ! -f "$GC_RUNNING.city" ]]; then
      echo "gc start: controller already running for $2, but its hosting mode is unavailable; refusing to assume it is standalone" >&2
      exit 1
    fi
    if [[ -f "$GC_RUNNING.failed" ]]; then
      echo "gc start: city failed to start: fake error" >&2
      exit 1
    fi
    printf 'GC_SUPERVISOR_ENV=%s\n' "${GC_SUPERVISOR_ENV:-}" >> "$GC_LOG"
    printf 'ANTHROPIC_AUTH_TOKEN=%s\n' "${ANTHROPIC_AUTH_TOKEN:+set}" >> "$GC_LOG"
    touch "$GC_RUNNING"
    ;;
  "config show")
    if [[ -n "${GC_CONFIG_FAILS:-}" ]]; then
      echo "fake: no configuration" >&2
      exit 1
    fi
    if [[ -n "${GC_CONFIG:-}" ]]; then
      printf '%s\n' "$GC_CONFIG"
      exit 0
    fi
    printf '[[named_session]]\ntemplate = "mayor"\nscope = "city"\nmode = "always"\n'
    ;;
  "bd show")
    sleep "${GC_SLOW_RECORD:-0}"
    printf '[{"id":"%s","metadata":%s}]\n' "$3" "${GC_RECORD:-null}"
    ;;
  "session list")
    if [[ "${3:-}" != --json ]]; then
      printf 'ID    TEMPLATE         STATE   REASON\n'
      printf 'gc-1  gastown.mayor    active  session,config\n'
      exit 0
    fi
    if [[ -n "${GC_LATER_SESSIONS:-}" ]]; then # the second look and later ones
      if [[ -e "$GC_LOOKED" ]]; then
        printf '%s\n' "$GC_LATER_SESSIONS"
        exit 0
      fi
      touch "$GC_LOOKED"
    fi
    if [[ -n "${GC_SESSIONS:-}" ]]; then
      printf '%s\n' "$GC_SESSIONS"
      exit "${GC_SESSIONS_EXIT:-0}"
    fi
    printf '{"ok":true,"sessions":[{"id":"gc-1","state":"%s","template":"gastown.mayor"}]}\n' "${GC_SESSION_STATE:-active}"
    ;;
  "status --json")
    # start.sh asks once before the wait, then the first look asks: the third answer is a later one.
    if [[ -n "${GC_LATER_STATUS:-}" ]]; then
      printf 'asked\n' >> "$GC_LOOKED.status"
      if [[ "$(wc -l < "$GC_LOOKED.status")" -ge 3 ]]; then
        printf '%s\n' "$GC_LATER_STATUS"
        exit "${GC_STATUS_EXIT:-0}"
      fi
    fi
    if [[ -n "${GC_STATUS_FAILS_ONCE:-}" && ! -e "$GC_STATUS_FAILS_ONCE" ]]; then
      touch "$GC_STATUS_FAILS_ONCE"
      exit 1
    fi
    if [[ -n "${GC_STATUS:-}" ]]; then
      printf '%s\n' "$GC_STATUS"
      exit "${GC_STATUS_EXIT:-0}"
    fi
    printf '{"ok":true,"suspended":%s}\n' "${GC_CITY_SUSPENDED:-false}"
    ;;
  "rig list")
    printf '{"ok":true,"rigs":[{"name":"demo","path":"%s"}]}\n' "${GC_RIG_PATH:-}"
    ;;
esac
EOF
  chmod +x "$fake_bin/gc"

  # Fake supervisor API: one status of $GC_CITY_STATUSES per request, the last
  # one repeated. "none" is a city the supervisor does not list, "error" a
  # request without an answer, "died" the same from a supervisor that ended.
  cat > "$fake_bin/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'curl %s\n' "${*: -1}" >> "$GC_LOG"
# A lab can carry the proxy settings of the host's Docker configuration: curl
# only reaches the supervisor without them.
[[ "$*" == *"--noproxy *"* ]] || exit 5
read -ra statuses <<<"${GC_CITY_STATUSES:-running}"
asked="$(cat "$GC_RUNNING.asked" 2>/dev/null || echo 0)"
echo "$((asked + 1))" > "$GC_RUNNING.asked"
((asked < ${#statuses[@]})) || asked=$((${#statuses[@]} - 1))
status="${statuses[$asked]}"
running=false
case "$status" in
  error) exit 7 ;;
  died) rm -f "$GC_RUNNING"; exit 7 ;;
  none)
    # A city that left the list no longer holds its lock.
    [[ ! -f "$GC_RUNNING.listed" ]] || touch "$GC_RUNNING.city"
    printf '{"items":[]}\n'; exit 0 ;;
  running) running=true; status=""; touch "$GC_RUNNING.city" ;;
  init_failed) touch "$GC_RUNNING.city" "$GC_RUNNING.failed" ;;
  *) touch "$GC_RUNNING.listed" ;;
esac
printf '{"items":[{"name":"other","path":"/other","running":true},{"name":"gc","path":"%s","running":%s,"status":"%s"}]}\n' \
  "$GC_CITY_LISTED" "$running" "$status"
EOF
  chmod +x "$fake_bin/curl"

  cat > "$fake_bin/tmux" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'tmux' >> "$TMUX_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$TMUX_LOG"
done
printf '\n' >> "$TMUX_LOG"
# Interleave session closes with gc calls to check their relative order.
if [[ "${1:-}" == kill-session ]]; then
  printf 'tmux kill-session\n' >> "${GC_LOG:-/dev/null}"
fi
[[ "${1:-}" != has-session ]]
EOF
  chmod +x "$fake_bin/tmux"

  cat > "$fake_bin/pkill" <<'EOF'
#!/usr/bin/env bash
printf 'pkill %s\n' "$*" >> "$GC_LOG"
exit 1
EOF
  chmod +x "$fake_bin/pkill"

  # The guest has coreutils' timeout; hosts such as macOS do not. The fakes
  # return at once, so the stand-in runs the command without a bound.
  cat > "$fake_bin/timeout" <<'EOF'
#!/usr/bin/env bash
shift
exec "$@"
EOF
  chmod +x "$fake_bin/timeout"
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fake_bin="$tmp/bin"
_write_fakes "$fake_bin"
home="$tmp/home"
city="$tmp/work/gc"
rig="$tmp/work/demo"
mkdir -p "$home/.config/taxiway" "$rig/.git"
printf "TAXIWAY_LITELLM_BASE_URL='http://demo.litellm.internal:4000/'\nTAXIWAY_LITELLM_API_KEY='sk-test-gateway'\n" > "$home/.config/taxiway/env"

run_start() {
  PATH="$fake_bin:$PATH" HOME="$home" \
  GC_LOG="$tmp/gc.log" GC_RUNNING="$tmp/running" TMUX_LOG="$tmp/tmux.log" \
  TAXIWAY_CITY_DIR="$city" TAXIWAY_LAB=demo \
  TAXIWAY_REPO_URL=https://github.com/example/demo.git TAXIWAY_WORKSPACE_DIR="$rig" \
  TAXIWAY_SET_MODEL=test-selected-claude-model \
  ANTHROPIC_DEFAULT_OPUS_MODEL=test-opus \
  TAXIWAY_GASCITY_READY_TIMEOUT_SECONDS=4 \
  "$@" bash "$START_SH" 2>&1
}

echo "=== gascity start configures the gateway and starts the city ==="
out="$(run_start env GC_RIG_PATH= TAXIWAY_SET_AUTH_MODE=api-key)"
gc_calls="$(cat "$tmp/gc.log")"
_assert_contains "creates the missing city" "$gc_calls" "gc init $city --template gastown"
_assert_contains "registers the workspace rig" "$gc_calls" "gc rig add $rig --name demo"
_assert_not_contains "does not stop a supervisor that is not running" "$gc_calls" "gc stop"
_assert_line "opts the gateway variables into the supervisor environment" "$gc_calls" \
  "GC_SUPERVISOR_ENV=TAXIWAY_LITELLM_API_KEY TAXIWAY_LITELLM_BASE_URL"
_assert_contains "api-key mode exports the native gateway credential" "$gc_calls" "ANTHROPIC_AUTH_TOKEN=set"
_assert_contains "waits for agent sessions" "$out" "Gas City agent sessions are active"
_assert_contains "lists the sessions" "$out" "gastown.mayor    active"
_assert_not_contains "reports no agent as held when none is" "$out" "asleep for a time"
_assert_contains "opens the workspace shell session" "$(cat "$tmp/tmux.log")" "tmux new-session -d -s gascity -c $rig"
_assert_order "closes the previous shell session before starting the city" "$gc_calls" "tmux kill-session" "gc start $city"
if python3 - "$city" "$home" "$rig" <<'PY'
import json, pathlib, stat, sys, tomllib
city, home, rig = map(pathlib.Path, sys.argv[1:])
fragment = city / "taxiway.toml"
assert stat.S_IMODE(fragment.stat().st_mode) == 0o600
text = fragment.read_text()
assert "sk-test-gateway" not in text, "gateway key must stay a $VAR reference"
data = tomllib.loads(text)
upstream = data["upstreams"]["taxiway-litellm"]
assert upstream["base_url"] == "http://demo.litellm.internal:4000"
assert upstream["base_url_env"] == "ANTHROPIC_BASE_URL"
assert upstream["auth_token"] == "$TAXIWAY_LITELLM_API_KEY"
assert upstream["auth_token_env"] == "ANTHROPIC_AUTH_TOKEN"
assert upstream["env"]["ANTHROPIC_CUSTOM_HEADERS"] == "x-litellm-api-key: Bearer $TAXIWAY_LITELLM_API_KEY"
assert data["agent_defaults"]["upstream"] == "taxiway-litellm"
claude = data["providers"]["claude"]
assert claude["args"] == ["--model", "test-selected-claude-model"]
assert claude["env"]["ENABLE_TOOL_SEARCH"] == "true"
assert claude["env"]["ENABLE_CLAUDEAI_MCP_SERVERS"] == "false"
assert claude["env"]["CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN"] == "1"
assert claude["env"]["ANTHROPIC_DEFAULT_OPUS_MODEL"] == "test-opus"
config = tomllib.loads((city / "city.toml").read_text())
assert config["include"] == ["taxiway.toml"]
assert config["providers"]["claude"] == {"base": "builtin:claude", "ready_delay_ms": 0, "option_defaults": {"effort": "max"}}
projects = json.loads((home / ".claude.json").read_text())["projects"]
for root in (city, rig):
    assert projects[str(root)]["hasTrustDialogAccepted"] is True
PY
then
  _pass "fragment routes Claude through the gateway with the selected model and default effort, city and rig trusted"
else
  _fail "fragment routes Claude through the gateway with the selected model and default effort, city and rig trusted"
fi

echo ""
echo "=== gascity restart is idempotent and applies subscription mode ==="
: > "$tmp/gc.log"
# Gas City rewrites city.toml in its own layout: a commented include and the
# option defaults as a subtable must both be handled.
cat > "$city/city.toml" <<'EOF'
include = ["other.toml"] # operator fragment

[workspace]
provider = "claude"

[providers]
[providers.claude]
base = "builtin:claude"

[providers.claude.option_defaults]
effort = "max"
permission_mode = "unrestricted"

[daemon]
patrol_interval = "30s"
EOF
chmod 640 "$city/city.toml"
out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_SET_AUTH_MODE=subscription ANTHROPIC_AUTH_TOKEN=stale TAXIWAY_SET_TOOL_SEARCH=false TAXIWAY_SET_EFFORT=high)"
gc_calls="$(cat "$tmp/gc.log")"
_assert_not_contains "reuses the existing city" "$gc_calls" "gc init"
_assert_not_contains "reuses the registered rig" "$gc_calls" "rig add"
_assert_order "stops the running city before restarting the supervisor" "$gc_calls" "gc stop $city" "gc start $city"
_assert_order "stops the supervisor before starting it again" "$gc_calls" "gc supervisor stop --wait" "gc start $city"
_assert_contains "subscription mode clears an inherited native credential" "$gc_calls" "ANTHROPIC_AUTH_TOKEN="
_assert_not_contains "subscription mode never forwards the gateway key as a token" "$gc_calls" "ANTHROPIC_AUTH_TOKEN=set"
if python3 - "$city" <<'PY'
import pathlib, sys, tomllib
city = pathlib.Path(sys.argv[1])
data = tomllib.loads((city / "taxiway.toml").read_text())
upstream = data["upstreams"]["taxiway-litellm"]
assert "auth_token" not in upstream and "auth_token_env" not in upstream
assert data["providers"]["claude"]["env"]["ENABLE_TOOL_SEARCH"] == "false"
text = (city / "city.toml").read_text()
config = tomllib.loads(text)
assert config["include"] == ["other.toml", "taxiway.toml"]
assert "# operator fragment" in text
assert config["providers"]["claude"]["option_defaults"] == {"effort": "high", "permission_mode": "unrestricted"}
assert config["daemon"] == {"patrol_interval": "30s"}
assert (city / "city.toml").stat().st_mode & 0o777 == 0o640
assert not list(city.glob(".taxiway-*")), "temporary files must not remain"
PY
then
  _pass "restart rewrites the fragment, keeps a single include and updates only the effort"
else
  _fail "restart rewrites the fragment, keeps a single include and updates only the effort"
fi

echo ""
echo "=== gascity start reports an include it cannot extend ==="
printf 'include = [\n  "other.toml",\n]\n%s\n' "$(sed '1d' "$city/city.toml")" > "$city/city.toml"
cp "$city/city.toml" "$tmp/city.before"
set +e
out="$(run_start env GC_RIG_PATH="$rig")"
status=$?
set -e
if [[ "$status" != 0 ]] && cmp -s "$city/city.toml" "$tmp/city.before"; then
  _pass "multi-line include fails without changing city.toml"
else
  _fail "multi-line include fails without changing city.toml" "status=$status"
fi
_assert_contains "names the include to add" "$out" 'include is not a single-line array; add "taxiway.toml" to it'
printf 'include = ["other.toml", "taxiway.toml"]\n%s\n' "$(sed '1,3d' "$city/city.toml")" > "$city/city.toml"

echo ""
echo "=== gascity start validates template and effort ==="
for setting in TAXIWAY_SET_TEMPLATE=custom TAXIWAY_SET_EFFORT=extreme; do
  set +e
  out="$(run_start env GC_RIG_PATH="$rig" "$setting")"
  status=$?
  set -e
  if [[ "$status" != 0 && "$out" == *"unsupported Gas City"* ]]; then
    _pass "rejects $setting"
  else
    _fail "rejects $setting" "status=$status" "$out"
  fi
done

echo ""
echo "=== gascity start runs the supervisor detached in a container guest ==="
: > "$tmp/gc.log"
out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_GUEST_KIND=container TAXIWAY_DASHBOARD_HOST_PORT=23456)"
gc_calls="$(cat "$tmp/gc.log")"
_assert_not_contains "does not announce a dashboard Docker does not publish" "$out" "Dashboard: http://127.0.0.1:23456"
_assert_order "says that the address Gas City prints answers only inside the lab" "$out" \
  "Dashboard:  http://127.0.0.1:8372/" "Gas City's dashboard address answers only inside the lab"
_assert_order "stops the running supervisor before starting it detached" "$gc_calls" "gc supervisor stop --wait" "gc supervisor start"
_assert_order "starts the detached supervisor before the city" "$gc_calls" "gc supervisor start" "gc start $city"
_assert_line "the detached supervisor inherits the gateway key without a service opt-in" "$gc_calls" \
  "detached GC_SUPERVISOR_ENV= TAXIWAY_LITELLM_API_KEY=set"
_assert_line "no service environment opt-in for the city start" "$gc_calls" "GC_SUPERVISOR_ENV="
_assert_contains "explains gc's systemd message in a container" "$out" "expected in a container guest"
_assert_contains "reports the container runtime" "$out" "Starting the Gas City supervisor detached (container guest)"

echo ""
echo "=== gascity start waits for a city that the new supervisor starts by itself ==="
# In a lab that stopped without `gc stop`, the city is still registered: the
# supervisor starts it at once, and `gc start` refuses it until the supervisor
# reports it.
restart_listed_city() { # <statuses> [env assignment...]
  local statuses="$1"; shift
  rm -f "$tmp/running" "$tmp/running.city" "$tmp/running.asked" "$tmp/running.failed" "$tmp/running.listed"
  : > "$tmp/gc.log"
  status=0
  out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_GUEST_KIND=container \
    GC_CITY_LISTED="$(cd "$city" && pwd -P)" GC_CITY_STATUSES="$statuses" "$@")" || status=$?
  gc_calls="$(cat "$tmp/gc.log")"
}
restart_listed_city "error none starting_bead_store running" TAXIWAY_GASCITY_START_TIMEOUT_SECONDS=60
if [[ "$status" == 0 && "$(grep -c '^curl ' <<<"$gc_calls")" == 4 ]]; then
  _pass "starts once the supervisor reports the city as running"
else
  _fail "starts once the supervisor reports the city as running" "status=$status" "$gc_calls" "$out"
fi
_assert_order "asks the supervisor before gc start" "$gc_calls" "curl http://127.0.0.1:8372/v0/cities" "gc start $city"

restart_listed_city init_failed
if [[ "$status" != 0 && "$(grep -c '^curl ' <<<"$gc_calls")" == 1 ]]; then
  _pass "leaves a failed initialization to gc start at once"
else
  _fail "leaves a failed initialization to gc start at once" "status=$status" "$gc_calls" "$out"
fi
_assert_contains "shows the error that gc start reports" "$out" "city failed to start: fake error"

restart_listed_city "starting_agents none" TAXIWAY_GASCITY_START_TIMEOUT_SECONDS=60
if [[ "$status" == 0 && "$(grep -c '^curl ' <<<"$gc_calls")" == 2 ]]; then
  _pass "leaves a city whose start ended early to gc start"
else
  _fail "leaves a city whose start ended early to gc start" "status=$status" "$gc_calls" "$out"
fi

restart_listed_city "starting_bead_store died" TAXIWAY_GASCITY_START_TIMEOUT_SECONDS=60
if [[ "$status" != 0 && "$(grep -c '^curl ' <<<"$gc_calls")" == 2 ]]; then
  _pass "stops at once when the supervisor ends"
else
  _fail "stops at once when the supervisor ends" "status=$status" "$gc_calls" "$out"
fi
_assert_contains "says that the supervisor ended" "$out" "the Gas City supervisor stopped while it was starting $city (last status: starting_bead_store)"

# A suspended city runs too: only its agents wait for `gc resume`.
restart_listed_city "starting_agents running" GC_CITY_SUSPENDED=true GC_SESSION_STATE=creating TAXIWAY_GASCITY_START_TIMEOUT_SECONDS=60
if [[ "$status" == 0 && "$(grep -c '^curl ' <<<"$gc_calls")" == 2 ]]; then
  _pass "starts a suspended city without waiting for its agents"
else
  _fail "starts a suspended city without waiting for its agents" "status=$status" "$gc_calls" "$out"
fi
_assert_contains "names the suspension after a stopped lab" "$out" "The city is suspended: no agent runs"

restart_listed_city starting_bead_store TAXIWAY_GASCITY_START_TIMEOUT_SECONDS=3
if [[ "$status" != 0 ]]; then
  _pass "stops waiting at the limit"
else
  _fail "stops waiting at the limit" "$out"
fi
_assert_contains "names the last reported status" "$out" "the Gas City supervisor did not finish starting $city within 3s (last status: starting_bead_store)"
_assert_not_contains "does not call gc start on a city that is still starting" "$gc_calls" "gc start $city"

restart_listed_city running GC_CITIES_FAILS=1
_assert_contains "says that the wait is skipped when the registry cannot be read" "$out" "Could not read the registered cities"
_assert_contains "goes on to gc start when the registry cannot be read" "$gc_calls" "gc start $city"

mkdir -p "$home/.gc"
printf '[supervisor]\nbind = "0.0.0.0"\nport = 9000\n' > "$home/.gc/supervisor.toml"
restart_listed_city running
_assert_contains "asks at the address configured for the supervisor" "$gc_calls" "curl http://127.0.0.1:9000/v0/cities"
rm "$home/.gc/supervisor.toml"

rm -f "$tmp/running"
: > "$tmp/gc.log"
out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_GUEST_KIND=container)"
_assert_not_contains "does not wait for a city that is not registered" "$(cat "$tmp/gc.log")" "curl "

rm -rf "$home/.config/taxiway/agents"
for limit in 5m 0 -1; do
  : > "$tmp/gc.log"
  status=0
  out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_GUEST_KIND=container TAXIWAY_GASCITY_START_TIMEOUT_SECONDS="$limit")" || status=$?
  if [[ "$status" != 0 && ! -s "$tmp/gc.log" && ! -e "$home/.config/taxiway/agents" && "$out" == *"TAXIWAY_GASCITY_START_TIMEOUT_SECONDS must be a positive whole number"* ]]; then
    _pass "rejects a start limit of $limit before any change"
  else
    _fail "rejects a start limit of $limit before any change" "status=$status" "$out"
  fi
done

echo ""
echo "=== gascity start uses gc start alone in a VM guest ==="
: > "$tmp/gc.log"
out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_GUEST_KIND=vm TAXIWAY_DASHBOARD_HOST_PORT=23456)"
gc_calls="$(cat "$tmp/gc.log")"
_assert_contains "announces the forwarded dashboard" "$out" "Dashboard: http://127.0.0.1:23456"
_assert_not_contains "does not say that the dashboard answers only inside the lab" "$out" "Gas City's dashboard address answers only inside the lab"
_assert_not_contains "does not start a detached supervisor" "$gc_calls" "gc supervisor start"
_assert_line "opts the gateway variables into the service unit" "$gc_calls" "GC_SUPERVISOR_ENV=TAXIWAY_LITELLM_API_KEY TAXIWAY_LITELLM_BASE_URL"

echo ""
echo "=== gascity start refuses a supervisor that does not stop ==="
for kind in container vm; do
  touch "$tmp/running"
  : > "$tmp/gc.log"
  set +e
  out="$(run_start env GC_RIG_PATH="$rig" TAXIWAY_GUEST_KIND="$kind" GC_SUPERVISOR_STICKY=1)"
  status=$?
  set -e
  gc_calls="$(cat "$tmp/gc.log")"
  if [[ "$status" != 0 ]]; then
    _pass "fails when the supervisor survives the retry ($kind)"
  else
    _fail "fails when the supervisor survives the retry ($kind)"
  fi
  _assert_contains "reports the stuck supervisor ($kind)" "$out" "could not stop the running Gas City supervisor"
  _assert_contains "shows the stop error ($kind)" "$out" "fake: supervisor refused to stop"
  if [[ "$(grep -cxF 'gc supervisor stop --wait' <<<"$gc_calls")" == 2 ]]; then
    _pass "retries the bounded stop once ($kind)"
  else
    _fail "retries the bounded stop once ($kind)" "$gc_calls"
  fi
  _assert_not_contains "never reuses the stale supervisor ($kind)" "$gc_calls" "gc start $city"
done
rm -f "$tmp/running"

echo ""
echo "=== gascity start does not wait for the agents of a suspended city ==="
: > "$tmp/tmux.log"
set +e
out="$(run_start env GC_RIG_PATH="$rig" GC_CITY_SUSPENDED=true GC_SESSION_STATE=creating)"
status=$?
set -e
if [[ "$status" == 0 ]]; then
  _pass "a suspended city starts"
else
  _fail "a suspended city starts" "status $status" "$out"
fi
_assert_contains "names the suspension" "$out" "The city is suspended: no agent runs"
_assert_not_contains "does not wait for the agents" "$out" "Waiting for Gas City agent sessions"
_assert_contains "names the command that lifts it" "$out" "cd $city && gc resume"
_assert_not_contains "does not claim that agents are active" "$out" "agent sessions are active"
_assert_contains "opens the shell session to resume it from" "$(cat "$tmp/tmux.log")" "tmux new-session -d -s gascity"

set +e
out="$(run_start env GC_RIG_PATH="$rig" GC_CITY_SUSPENDED=true GC_SESSION_STATE=creating GC_STATUS_FAILS_ONCE="$tmp/status-failed")"
status=$?
set -e
if [[ "$status" == 0 && -e "$tmp/status-failed" ]]; then
  _pass "a suspension missed by the first check does not fail the start"
else
  _fail "a suspension missed by the first check does not fail the start" "status $status" "$out"
fi
_assert_contains "names the suspension after the wait" "$out" "The city is suspended: no agent runs"
_assert_not_contains "prints no error before it" "$out" "ERROR: timed out"

rm -f "$tmp/looked" "$tmp/status-failed"
set +e
out="$(run_start env GC_RIG_PATH="$rig" GC_CITY_SUSPENDED=true GC_STATUS_FAILS_ONCE="$tmp/status-failed" GC_LOOKED="$tmp/looked" \
  GC_CONFIG=$'[[named_session]]\ntemplate = "mayor"\nmode = "always"\n[[named_session]]\ntemplate = "deacon"\nmode = "always"' \
  GC_SESSIONS='{"sessions":[{"id":"gc-1","state":"active","template":"gastown.mayor"}]}' \
  GC_LATER_SESSIONS='{"sessions":[{"id":"gc-1","state":"asleep","template":"gastown.mayor"}]}' \
  TAXIWAY_GASCITY_READY_TIMEOUT_SECONDS=1)"
status=$?
set -e
if [[ "$status" == 0 ]]; then
  _pass "a city suspended after it was ready starts"
else
  _fail "a city suspended after it was ready starts" "status $status" "$out"
fi
_assert_contains "names that suspension" "$out" "The city is suspended: no agent runs"
_assert_not_contains "names no agent as missing" "$out" "permanent agents are not active"

echo ""
echo "=== gascity start fails when sessions never become active ==="
set +e
out="$(run_start env GC_RIG_PATH="$rig" GC_SESSION_STATE=creating)"
status=$?
set -e
if [[ "$status" != 0 ]]; then
  _pass "returns non-zero after the bounded readiness timeout"
else
  _fail "returns non-zero after the bounded readiness timeout"
fi
_assert_contains "reports the readiness timeout" "$out" "timed out after 4s waiting for Gas City agent sessions"
_assert_line "names the agent it waited for" "$out" "These permanent agents are not active: gastown.mayor (creating)"

echo ""
echo "=== gascity start waits for the permanent agents of the city's configuration ==="
# The names, states and shapes are those of real gastown labs with Gas City 1.5.0.
gastown_config='[[named_session]]
template = "mayor"
scope = "city"
mode = "always"
[[named_session]]
template = "deacon"
scope = "city"
mode = "always"
[[named_session]]
template = "witness"
scope = "rig"
dir = "demo"
mode = "always"
[[named_session]]
template = "refinery"
scope = "rig"
dir = "demo"
mode = "on_demand"
[[agent]]
name = "dog"
min_active_sessions = 0'
sessions() { # sessions <template=state...>
  local row list="" number=0
  for row in "$@"; do
    number=$((number + 1))
    list+="${list:+,}{\"id\":\"gc-$number\",\"template\":\"${row%=*}\",\"state\":\"${row##*=}\"}"
  done
  printf '{"ok":true,"sessions":[%s]}' "$list"
}
wait_case() { # wait_case <name> <passes|fails> <env...>: sets out
  local name="$1" expected="$2" status=0 limit=4 result=passes
  shift 2
  [[ "$expected" == passes ]] || limit=1
  rm -f "$tmp/looked" "$tmp/looked.status"
  out="$(run_start env GC_RIG_PATH="$rig" GC_LOOKED="$tmp/looked" TAXIWAY_GASCITY_READY_TIMEOUT_SECONDS="$limit" "$@")" || status=$?
  [[ "$status" == 0 ]] || result=fails
  if [[ "$result" == "$expected" ]]; then
    _pass "$name"
  else
    _fail "$name" "status $status" "$out"
  fi
}
up3=(gastown.mayor=active gastown.deacon=active demo/gastown.witness=active)

wait_case "a temporary agent still being created does not fail the start" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions "${up3[@]}" gastown.dog=start-pending)"
_assert_line "names the temporary agent" "$out" "Still being created, not waited for: gastown.dog (start-pending)"
_assert_line "says that the agents are active" "$out" "Gas City agent sessions are active"

wait_case "an on-demand agent is not waited for" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions "${up3[@]}" demo/gastown.refinery=asleep)"
_assert_not_contains "does not name it as missing" "$out" "WARN:"

wait_case "a permanent agent that stays in creation fails the start" fails \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=asleep demo/gastown.witness=start-pending gastown.dog=active)"
_assert_line "names each missing agent with its state" "$out" \
  "These permanent agents are not active: demo/gastown.witness (start-pending), gastown.deacon (asleep)"

wait_case "a permanent agent that sleeps does not fail the start while another one is active" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=asleep demo/gastown.witness=active)"
_assert_not_contains "does not wait for it any longer" "$out" "Still waiting"
_assert_line "names the agent that sleeps" "$out" "WARN: these permanent agents are not active: gastown.deacon (asleep)"

wait_case "nor does a permanent agent without a session" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=active demo/gastown.witness=active)"
_assert_line "names the agent that has no session" "$out" "WARN: these permanent agents are not active: deacon (no session)"

wait_case "an agent of another rig is not taken for it" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=active other/gastown.witness=active)"
_assert_line "names the agent with its rig" "$out" "WARN: these permanent agents are not active: demo/witness (no session)"

wait_case "a start without any active agent fails" fails \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=asleep)"
_assert_line "names all its permanent agents" "$out" \
  "These permanent agents are not active: gastown.mayor (asleep), deacon (no session), demo/witness (no session)"

later="$(date -u -v+5M +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d '+5 minutes' +%Y-%m-%dT%H:%M:%SZ)"
wait_case "agents that were active and are now all held fail the start" fails GC_CONFIG="$gastown_config" \
  GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=creating demo/gastown.witness=creating)" \
  GC_LATER_SESSIONS="$(sessions gastown.mayor=asleep gastown.deacon=asleep demo/gastown.witness=asleep)" \
  GC_RECORD="{\"sleep_reason\":\"context-churn\",\"quarantined_until\":\"$later\"}"
_assert_not_contains "does not claim that agents are active" "$out" "Gas City agent sessions are active"
wait_case "an agent that was active and is now held does not fail the start" passes GC_CONFIG="$gastown_config" \
  GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=creating demo/gastown.witness=creating)" \
  GC_LATER_SESSIONS="$(sessions gastown.mayor=asleep gastown.deacon=active demo/gastown.witness=active)" \
  GC_RECORD="{\"sleep_reason\":\"context-churn\",\"quarantined_until\":\"$later\"}"
_assert_line "names it" "$out" \
  "WARN: Gas City holds these agents asleep for a time, then starts them again: gastown.mayor (context-churn, until $later)"

wait_case "an agent that wakes up late does not fail a city that was ready" passes GC_CONFIG="$gastown_config" \
  GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=asleep demo/gastown.witness=active)" \
  GC_LATER_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=start-pending demo/gastown.witness=active)"
_assert_line "names that agent" "$out" "WARN: these permanent agents are not active: gastown.deacon (start-pending)"

wait_case "the start waits for permanent agents that are being created" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=creating gastown.deacon=creating demo/gastown.witness=creating)" \
  GC_LATER_SESSIONS="$(sessions "${up3[@]}")"

wait_case "an agent that was active and starts again does not hold the start" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=creating gastown.deacon=active demo/gastown.witness=creating)" \
  GC_LATER_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=start-pending demo/gastown.witness=active)"

pool_config='[[agent]]
name = "worker"
min_active_sessions = 2'
wait_case "a user's own pool is waited for" fails GC_CONFIG="$pool_config" GC_SESSIONS="$(sessions worker=active worker=creating)"
_assert_line "names the missing session of the pool" "$out" "These permanent agents are not active: worker (creating)"
wait_case "of two agents with the same name, the highest minimum counts" fails GC_SESSIONS="$(sessions gastown.dog=creating)" \
  GC_CONFIG=$'[[agent]]\nname = "dog"\nmin_active_sessions = 1\n[[agent]]\nname = "dog"\nmin_active_sessions = 0'
_assert_line "waits for that agent" "$out" "These permanent agents are not active: gastown.dog (creating)"
wait_case "a full pool lets the start pass" passes GC_CONFIG="$pool_config" GC_SESSIONS="$(sessions worker=active worker=active)"

wait_case "a city without permanent agents starts" passes \
  GC_CONFIG=$'[[agent]]\nname = "worker"' GC_SESSIONS='{"ok":true,"sessions":null}'
_assert_line "says why" "$out" "No permanent agent to wait for: the city's configuration has none"
wait_case "a city with only a temporary agent starts" passes GC_CONFIG=$'[[agent]]\nname = "dog"' GC_SESSIONS="$(sessions bd.dog=active)"
_assert_line "says why too" "$out" "No permanent agent to wait for: the city's configuration has none"
_assert_line "says that its agent is active" "$out" "Gas City agent sessions are active"
wait_case "a city whose permanent agents are suspended in its configuration starts" passes GC_SESSIONS='{"sessions":[]}' \
  GC_CONFIG=$'[[named_session]]\ntemplate = "mayor"\nmode = "always"\n[[agent]]\nname = "mayor"\nsuspended = true\n[[agent]]\nname = "worker"\nmin_active_sessions = 1\nsuspended = true'
_assert_line "says that they are suspended" "$out" "No permanent agent to wait for: all are suspended"
wait_case "a city whose permanent agents are suspended while it runs starts" passes GC_SESSIONS="$(sessions gastown.mayor=asleep bd.dog=active)" \
  GC_STATUS='{"suspended":false,"agents":[{"qualified_name":"gastown.mayor","suspended":true}]}'
_assert_line "says so then too" "$out" "No permanent agent to wait for: all are suspended"

wait_case "slow answers do not hide a city that became ready" passes GC_CONFIG="$gastown_config" GC_SLOW_RECORD=5 \
  GC_SESSIONS="$(sessions gastown.mayor=creating gastown.deacon=active demo/gastown.witness=asleep)" \
  GC_LATER_SESSIONS="$(sessions "${up3[@]}")"

echo ""
echo "=== gascity start reads what real labs printed ==="
# Recorded from new gastown and minimal labs with Gas City 1.5.0, reduced to names, states and modes.
real_config='[[named_session]]
template = "mayor"
mode = "always"
[[named_session]]
template = "deacon"
mode = "always"
[[named_session]]
template = "boot"
mode = "always"
[[named_session]]
template = "witness"
dir = "e2e-fixture"
mode = "always"
[[named_session]]
template = "refinery"
dir = "e2e-fixture"
mode = "on_demand"
[[agent]]
name = "dog"
min_active_sessions = 0
[[agent]]
name = "control-dispatcher"
[[agent]]
name = "mayor"
[[agent]]
name = "polecat"
dir = "e2e-fixture"
min_active_sessions = 0
[[agent]]
name = "witness"
dir = "e2e-fixture"'
real_up=(gastown.boot=active gastown.deacon=active gastown.mayor=active e2e-fixture/gastown.witness=active)
wait_case "a new gastown lab" passes GC_CONFIG="$real_config" GC_SESSIONS="$(sessions bd.dog=creating "${real_up[@]}")"
_assert_line "names only the temporary agent" "$out" "Still being created, not waited for: bd.dog (creating)"
_assert_not_contains "takes no agent for a missing one" "$out" "WARN:"
wait_case "a new minimal lab" passes GC_SESSIONS="$(sessions bd.dog=creating mayor=active)"
_assert_not_contains "finds its only permanent agent" "$out" "WARN:"
wait_case "a gastown lab with a suspended rig" passes GC_CONFIG="$real_config" \
  GC_SESSIONS="$(sessions gastown.dog=active bd.dog=active gastown.deacon=active e2e-fixture/gastown.witness=asleep gastown.mayor=active gastown.boot=active)" \
  GC_STATUS='{"suspended":false,"rigs":[{"name":"e2e-fixture","suspended":true}],"agents":[{"qualified_name":"gastown.mayor","suspended":false},{"qualified_name":"e2e-fixture/gastown.witness","suspended":true}]}'
_assert_not_contains "does not name the agent of that rig" "$out" "WARN:"
wait_case "a restarted gastown lab whose temporary agent is active first" passes GC_CONFIG="$real_config" \
  GC_SESSIONS="$(sessions bd.dog=active)" GC_LATER_SESSIONS="$(sessions bd.dog=active "${real_up[@]}")"
_assert_not_contains "waits for its permanent agents" "$out" "WARN:"
wait_case "a minimal lab whose permanent agent comes after a temporary one" passes \
  GC_SESSIONS="$(sessions mayor=creating bd.dog=active)" GC_LATER_SESSIONS="$(sessions mayor=active bd.dog=active)"
_assert_not_contains "waits for that agent" "$out" "WARN:"
wait_case "a restarted minimal lab whose permanent agent does not come" passes TAXIWAY_GASCITY_READY_TIMEOUT_SECONDS=8 \
  GC_SESSIONS="$(sessions bd.dog=active)" GC_LATER_SESSIONS="$(sessions mayor=creating bd.dog=active)"
_assert_line "names the agent that is still being created at the limit" "$out" \
  "WARN: these permanent agents are not active: mayor (creating)"
if [[ "$(printf '%s\n' "$out" | grep -c '^Still waiting, for up to 8s in all, for these permanent agents: mayor (creating)$')" == 1 ]]; then
  _pass "says once what it waits for"
else
  _fail "says once what it waits for" "$out"
fi
_assert_line "says that no permanent agent is active" "$out" "WARN: no permanent agent of the city is active"

echo ""
echo "=== gascity start does not wait for suspended agents ==="
two_up="$(sessions gastown.mayor=active gastown.deacon=active demo/gastown.witness=asleep)"
wait_case "a suspended rig does not fail the start" passes GC_CONFIG="$gastown_config" GC_SESSIONS="$two_up" \
  GC_STATUS='{"suspended":false,"rigs":[{"name":"demo","suspended":true}],"agents":[]}'
_assert_not_contains "does not name the agent of the suspended rig" "$out" "WARN:"
wait_case "a suspended agent does not fail the start" passes GC_CONFIG="$gastown_config" GC_SESSIONS="$two_up" \
  GC_STATUS='{"suspended":false,"rigs":[],"agents":[{"qualified_name":"demo/gastown.witness","suspended":true}]}'
_assert_not_contains "does not name the suspended agent" "$out" "WARN:"
wait_case "a suspended session does not fail the start" passes GC_CONFIG="$gastown_config" \
  GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=active demo/gastown.witness=suspended)"
_assert_not_contains "does not name the suspended session" "$out" "WARN:"

echo ""
echo "=== gascity start does not wait for the sessions that the user suspended ==="
# What Gas City 1.5.0 keeps of `gc session suspend` once the process has ended, from its source:
# the reason after an orderly end, else the intent.
for field in sleep_reason sleep_intent; do
  by_user="{\"$field\":\"user-hold\",\"held_until\":\"2126-01-01T00:00:00Z\"}"
  wait_case "a suspended session that is now asleep does not hold the start ($field)" passes GC_CONFIG="$gastown_config" \
    GC_SESSIONS="$two_up" GC_RECORD="$by_user"
  _assert_line "says that the agents are active ($field)" "$out" "Gas City agent sessions are active"
  _assert_not_contains "does not name it as missing ($field)" "$out" "WARN:"
  wait_case "a city whose only agent is a suspended session, now asleep, starts ($field)" passes \
    GC_SESSIONS="$(sessions gastown.mayor=asleep)" GC_RECORD="$by_user"
  _assert_line "says that it is suspended ($field)" "$out" "No permanent agent to wait for: all are suspended"
done
wait_case "a suspension that has ended is not one" fails GC_SESSIONS="$(sessions gastown.mayor=asleep)" \
  GC_RECORD='{"sleep_intent":"user-hold","held_until":"2026-01-01T00:00:00Z"}'
_assert_line "waits for that agent too" "$out" "These permanent agents are not active: gastown.mayor (asleep)"
wait_case "a suspended session of a pool must be replaced" passes GC_CONFIG="$pool_config" \
  GC_SESSIONS="$(sessions worker=suspended worker=active)"
_assert_line "names the missing one" "$out" "WARN: these permanent agents are not active: worker (no session)"
wait_case "so must one that is now asleep" passes GC_CONFIG="$pool_config" \
  GC_SESSIONS="$(sessions worker=asleep worker=active)" GC_RECORD="$by_user"
_assert_line "names the missing one too" "$out" "WARN: these permanent agents are not active: worker (no session)"
wait_case "an agent that the user suspends during the wait does not fail the start" passes \
  GC_SESSIONS="$(sessions gastown.mayor=asleep)" GC_STATUS='{"suspended":false,"agents":[]}' \
  GC_LATER_STATUS='{"suspended":false,"agents":[{"qualified_name":"gastown.mayor","suspended":true}]}'
_assert_line "says that it is suspended too" "$out" "No permanent agent to wait for: all are suspended"
wait_case "a session with the name of one that starts again is named" passes GC_CONFIG="$pool_config" \
  GC_SESSIONS="$(sessions worker=active worker=creating)" \
  GC_LATER_SESSIONS="$(sessions worker=start-pending worker=active worker=start-pending)"
_assert_line "names the third session" "$out" "Still being created, not waited for: worker (start-pending)"

echo ""
echo "=== gascity start names the agents that Gas City holds asleep ==="
wait_case "a held agent does not fail the start while another one is active" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$two_up" \
  GC_RECORD="{\"sleep_reason\":\"context-churn\",\"quarantined_until\":\"$later\"}"
_assert_line "names the held agent, the reason and the time" "$out" \
  "WARN: Gas City holds these agents asleep for a time, then starts them again: demo/gastown.witness (context-churn, until $later)"

wait_case "a held agent does not fail the start while a temporary one is active" passes \
  GC_SESSIONS="$(sessions gastown.mayor=asleep gastown.dog=active)" \
  GC_RECORD="{\"sleep_reason\":\"rate_limit\",\"quarantined_until\":\"$later\"}"
_assert_line "names the held agent" "$out" \
  "WARN: Gas City holds these agents asleep for a time, then starts them again: gastown.mayor (rate_limit, until $later)"
_assert_line "says that no permanent agent is active" "$out" "WARN: no permanent agent of the city is active"
_assert_not_contains "does not wait for it" "$out" "Still waiting"

wait_case "a start whose only agent is held fails" fails TAXIWAY_GASCITY_READY_TIMEOUT_SECONDS=5 GC_SESSIONS="$(sessions gastown.mayor=asleep)" \
  GC_RECORD="{\"sleep_reason\":\"rate_limit\",\"quarantined_until\":\"$later\"}"
_assert_line "says that the start waits for it" "$out" \
  "Still waiting, for up to 5s in all, for these permanent agents: gastown.mayor (rate_limit, until $later)"
_assert_line "names the held agent after a failure too" "$out" \
  "These permanent agents are not active: gastown.mayor (rate_limit, until $later)"

heartbeat="{\"held_until\":\"$later\"}" # what `gc runtime heartbeat` keeps
wait_case "an agent asleep under its own hold does not fail the start while another one is active" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$two_up" GC_RECORD="$heartbeat"
_assert_line "names it with the end of its hold" "$out" \
  "WARN: Gas City holds these agents asleep for a time, then starts them again: demo/gastown.witness (until $later)"
wait_case "a start whose only agent is under its own hold fails" fails GC_SESSIONS="$(sessions gastown.mayor=asleep)" GC_RECORD="$heartbeat"
_assert_line "names that agent too" "$out" "These permanent agents are not active: gastown.mayor (until $later)"

wait_case "a hold that has ended is not a hold" fails GC_SESSIONS="$(sessions gastown.mayor=asleep)" \
  GC_RECORD='{"sleep_reason":"context-churn","quarantined_until":"2026-01-01T00:00:00Z"}'
_assert_line "waits for that agent" "$out" "These permanent agents are not active: gastown.mayor (asleep)"

echo ""
echo "=== gascity start fails when Gas City does not answer ==="
wait_case "an unreadable session list fails the start" fails GC_SESSIONS='not json'
_assert_line "says when the sessions are unknown" "$out" "Gas City did not report its agent sessions at the last check"
wait_case "an error is not taken for an empty city" fails GC_SESSIONS='{"ok":false,"error":{"code":"store_open_failed"}}'
_assert_line "says so after an error too" "$out" "Gas City did not report its agent sessions at the last check"
wait_case "a list from a command that failed is no answer" fails GC_SESSIONS="$(sessions gastown.mayor=active)" GC_SESSIONS_EXIT=1
_assert_line "says so after that failure too" "$out" "Gas City did not report its agent sessions at the last check"
wait_case "a city suspended during the wait starts, even if gc status exits with 1" passes GC_STATUS_EXIT=1 \
  GC_SESSIONS="$(sessions gastown.mayor=asleep)" GC_STATUS='{"suspended":false}' GC_LATER_STATUS='{"suspended":true}'
_assert_contains "names the suspension of the city" "$out" "The city is suspended: no agent runs"
wait_case "a suspended agent is recognized then too" passes GC_STATUS_EXIT=1 GC_SESSIONS="$(sessions gastown.mayor=asleep)" \
  GC_STATUS='{"suspended":false,"agents":[{"qualified_name":"gastown.mayor","suspended":true}]}'
_assert_line "says that it is suspended as well" "$out" "No permanent agent to wait for: all are suspended"
wait_case "a session list that fails later does not fail a city that was ready" passes \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=active gastown.deacon=asleep)" GC_LATER_SESSIONS='not json'
_assert_line "says that the last list is missing" "$out" "WARN: Gas City did not report its agent sessions at the last check"
_assert_not_contains "does not show the former list as the last one" "$out" "these permanent agents are not active"
wait_case "a session list that fails later fails a city that was not ready" fails \
  GC_CONFIG="$gastown_config" GC_SESSIONS="$(sessions gastown.mayor=creating)" GC_LATER_SESSIONS='not json'

wait_case "an unexpected status does not fail a city that is ready" passes GC_CONFIG="$gastown_config" GC_SESSIONS="$two_up" \
  GC_STATUS='{"suspended":false,"rigs":["demo"],"agents":[null]}'
wait_case "nor does an unexpected record" passes GC_CONFIG="$gastown_config" GC_SESSIONS="$two_up" GC_RECORD='"text"'

wait_case "an unreadable configuration does not fail a city that is ready" passes GC_CONFIG_FAILS=1
_assert_line "says that the permanent agents are unknown" "$out" \
  "WARN: Gas City did not report its configuration: its permanent agents are not known"
wait_case "an unreadable configuration fails a city that is not ready" fails GC_CONFIG_FAILS=1 GC_SESSION_STATE=creating
_assert_line "says when the configuration is unknown" "$out" "Gas City did not report its configuration"

echo ""
echo "=== gascity start fails only where some agent must still start ==="
sed -n "/<<'PY'\$/,/^PY\$/p" "$SCRIPT_DIR/../../../../orchestrators/gascity/wait_for_agents.sh" | sed '1d;$d' > "$tmp/wait_for_agents.py"
if python3 - "$tmp/wait_for_agents.py" <<'PY'
import itertools, pathlib, subprocess, sys
sys.path.insert(0, str(pathlib.Path(sys.argv[1]).parent))
import wait_for_agents
from wait_for_agents import BY_USER, Wait
# Two permanent agents and a temporary one, in every combination of states. A city where
# one session is active and none is being created must always start.
STATES = ("active", "creating", "start-pending", "asleep", "held", "suspended", "suspended, asleep", "drained", "quarantined", "none")
PAUSED = {"suspended", "suspended, asleep"}
PERMANENT = {("", "mayor"): (1, 0), ("demo", "witness"): (1, 0)}  # named sessions, not pools
NAMES = ("gastown.mayor", "demo/gastown.witness", "gastown.dog")
RIG_SUSPENDED = {"rigs": [{"name": "demo", "suspended": True}]}

def sessions(states):
    holds = {"held": "until later", "suspended, asleep": BY_USER}
    return [{"id": name, "template": name, "state": "asleep" if state in holds else state, "hold": holds.get(state)}
            for name, state in zip(NAMES, states) if state != "none"]

def new_wait(status=None):
    return Wait(hold=lambda s: s["hold"], read_status=lambda: status)

def ready(states):
    return "active" in states and not {"creating", "start-pending"} & set(states)

checked = 0
for states in itertools.product(STATES, repeat=3):
    for permanent, status in ((PERMANENT, None), (PERMANENT, RIG_SUSPENDED), ({}, None), (None, None)):
        wait = new_wait(status)
        wait.look(permanent, sessions(states))
        if ready(states):
            assert wait.is_over(True, True), (states, permanent, status)
        if permanent and not status and {"creating", "start-pending"} & set(states[:2]):
            assert not wait.is_over(True, False), (states, "a permanent agent is being created")
            if not ready(states):
                assert not wait.is_over(True, True), (states, "a permanent agent is being created")
        if permanent and not status and "active" not in states and set(states[:2]) - PAUSED:
            assert not wait.is_over(True, True), (states, "no agent is active")
        if permanent and not status and "active" not in states[:2] and set(states[:2]) - PAUSED - {"held"}:
            assert not wait.is_over(True, False), (states, "a permanent agent may still start")
        if permanent and not set(states[:2]) - PAUSED:
            assert wait.is_over(False, False), (states, "all suspended: nothing to wait for")
        if permanent and not status and states == ("held", "held", "active"):
            assert wait.is_over(False, False), "all held: nothing to wait for"
        checked += 1
# The same, when the states change before the start stops waiting.
few = ("active", "start-pending", "asleep", "held", "none")
for first, second in itertools.product(itertools.product(few, repeat=3), repeat=2):
    wait = new_wait()
    wait.look(PERMANENT, sessions(first))
    wait.look(PERMANENT, sessions(second))
    if ready(first) or ready(second):
        assert wait.is_over(True, True), (first, second)
        if "active" in second[:2]:
            assert wait.is_over(True, False), (first, second, "a permanent agent is active")
    elif "active" not in second:
        assert not wait.is_over(True, True), (first, second, "no agent is active any more")
    if "active" not in second[:2] and set(second[:2]) != {"held"}:
        assert not wait.is_over(True, False), (first, second, "a permanent agent may still start")
    held = [name for name, state in zip(NAMES[:2], second) if state == "held"]
    assert wait.held == [f"{name} (until later)" for name in held], (first, second, wait.held)
    checked += 1
real_gc = wait_for_agents.gc
# A configuration of an unexpected shape is an unknown one.
for text in ('[[named_session]]\nmode = "always"', '[[named_session]]\ntemplate = 1\nmode = "always"',
             '[[agent]]\nmin_active_sessions = 1', '[[agent]]\nname = "worker"\nmin_active_sessions = "two"',
             '[[agent]]\nname = "worker"\nmin_active_sessions = inf', '[agent]\nname = "worker"', "agent = 1",
             "not = toml = at all", "", None):
    wait_for_agents.gc = lambda *args: text
    assert wait_for_agents.permanent_agents() is None, text
# A status that cannot be read is asked for once in a look.
asked = []
wait = Wait(hold=lambda s: None, read_status=lambda: asked.append(1))
wait.look(PERMANENT, [])
assert len(asked) == 1, asked
# Afterwards it is kept, until it is due again; a missing answer does not replace it.
answers = [{"agents": []}, RIG_SUSPENDED, None]
wait = Wait(hold=lambda s: None, read_status=lambda: answers.pop(0))
for due, blocked in ((False, 2), (False, 2), (True, 1), (True, 1)):
    wait.status_is_due = wait.status_is_due or due
    wait.look(PERMANENT, [])
    assert len(wait.blocking(False)) == blocked, (due, blocked, answers)
assert not answers, answers
# The city gets as long to say that it is suspended as in start.sh.
limits = []
wait_for_agents.gc = lambda *args, seconds=10, any_exit=False: limits.append(seconds)
assert not wait_for_agents.city_is_suspended() and limits == [60], limits
# As in start.sh, a status that was printed counts even if gc does not end in time.
def never_ends(*args, **options):
    raise subprocess.TimeoutExpired("gc", 1, output=b'{"suspended":true,"sessions":[]}')
wait_for_agents.gc, wait_for_agents.subprocess.run = real_gc, never_ends
assert wait_for_agents.city_is_suspended() and wait_for_agents.agent_sessions() is None
assert checked > 19000, checked
PY
then
  _pass "the wait decides rightly for every combination of states"
else
  _fail "the wait decides rightly for every combination of states"
fi

echo ""
echo "=== gascity start rejects values Gas City would expand ==="
set +e
out="$(run_start env GC_RIG_PATH="$rig" 'TAXIWAY_SET_MODEL=claude-$HOME')"
status=$?
set -e
if [[ "$status" != 0 ]]; then
  _pass "model containing a \$ reference is rejected"
else
  _fail "model containing a \$ reference is rejected" "$out"
fi

echo ""
echo "=== gascity start requires the gateway ==="
set +e
out="$(PATH="$fake_bin:$PATH" HOME="$tmp/empty-home" GC_LOG="$tmp/gc.log" GC_RUNNING="$tmp/running" TMUX_LOG="$tmp/tmux.log" \
  TAXIWAY_CITY_DIR="$city" TAXIWAY_SET_MODEL=m bash "$START_SH" 2>&1)"
status=$?
set -e
if [[ "$status" != 0 ]]; then
  _pass "missing gateway key fails"
else
  _fail "missing gateway key fails"
fi
_assert_contains "points to taxiway gateway" "$out" "taxiway gateway"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]

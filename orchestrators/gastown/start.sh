#!/usr/bin/env bash
set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=../../infra/workspace/reinitialize.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/workspace/reinitialize.sh"
# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

log() { printf '\n\033[1;34m[gastown-start]\033[0m %s\n' "$*"; }

# Only the current command may ask for a deletion and confirm it. Its values are
# read before the lab's env file, which cannot change them.
readonly _TAXIWAY_COMMAND_FORCE="${TAXIWAY_FORCE:-false}"
readonly _TAXIWAY_COMMAND_FORCE_CONFIRMED="${TAXIWAY_FORCE_CONFIRMED:-false}"

taxiway_save_command_mode
if [ -f "${HOME}/.config/taxiway/env" ]; then
    set -a
    # shellcheck disable=SC1091
    . "${HOME}/.config/taxiway/env"
    set +a
fi
taxiway_restore_command_mode

if ! taxiway_is_plan; then
    # shellcheck source=../../agents/claude-code/env.sh
    source "$(dirname "${BASH_SOURCE[0]}")/../../agents/claude-code/env.sh"
    claude_code_write_env "${TAXIWAY_SET_TOOL_SEARCH:-true}" "${TAXIWAY_SET_CLAUDEAI_MCP_SERVERS:-false}"
fi

HQ_DIR="${TAXIWAY_HQ_DIR:-/lab/work/gt}"
HQ_DIR="${HQ_DIR%/}"
FORCE="$_TAXIWAY_COMMAND_FORCE"
TAXIWAY_FORCE_CONFIRMED="$_TAXIWAY_COMMAND_FORCE_CONFIRMED"
MARKER="$HQ_DIR/.taxiway-hq-initialized"
GASTOWN_LITELLM_AGENT="claude-code-litellm"
GASTOWN_MODEL="${TAXIWAY_SET_MODEL:?Missing model: start this orchestrator through Taxiway}"
TAXIWAY_LITELLM_BASE_URL="${TAXIWAY_LITELLM_BASE_URL:-http://${TAXIWAY_LAB:-lab}.litellm.internal:4000}"

PUSHED_WORK_NOTICE="The workspace phase drops work that was pushed only to the lab's repository. Read it before that phase runs again: https://github.com/taxiway-sh/taxiway/blob/main/docs/reference/concepts.md#read-what-a-lab-pushed"

confirm_reinitialize() {
    if [[ -n "${TAXIWAY_RIG_NAME:-}" && -d "$HQ_DIR" && -n "$(ls -A "$HQ_DIR")" ]]; then
        # Git counts this work as pushed, so the list of lost work leaves it out.
        printf '\n%s\n' "$PUSHED_WORK_NOTICE"
    fi
    taxiway_confirm_reinitialize "Gas Town HQ" "$HQ_DIR" \
        "every rig with its clones, crews and worktrees, and all tasks and mail"
}

print_add_repository() {
    printf 'To add it and start its crew:\n  taxiway workspace %s\n  taxiway start %s\n' "${TAXIWAY_LAB:-<lab>}" "${TAXIWAY_LAB:-<lab>}"
}

# gastown_rig_known also returns true when Gas Town cannot tell: starting the crew
# then fails and says why.
gastown_rig_known() {
    local rigs
    rigs="$(gt rig list 2>/dev/null)" || return 0
    # A rig's line holds a status sign and the name, and nothing else.
    awk -v name="$TAXIWAY_RIG_NAME" 'NF == 2 && $2 == name { found = 1 } END { exit !found }' <<<"$rigs"
}

if taxiway_is_plan; then
    log "Configuring Claude Code tool search and MCP settings"
    taxiway_plan_detail "tool search: ${TAXIWAY_SET_TOOL_SEARCH:-true}"
    taxiway_plan_detail "Claude AI MCP servers: ${TAXIWAY_SET_CLAUDEAI_MCP_SERVERS:-false}"
    log "Configuring Gas Town for the Taxiway LiteLLM gateway"
    taxiway_plan_detail "model: $GASTOWN_MODEL"
    if [[ "$FORCE" == "true" ]]; then
        if taxiway_can_inspect; then
            confirm_reinitialize
            if taxiway_reinitialize_refused "$HQ_DIR"; then
                exit 0
            fi
        else
            taxiway_plan_detail "an existing HQ is deleted only with --yes"
            [[ -z "${TAXIWAY_RIG_NAME:-}" ]] || taxiway_plan_detail "$PUSHED_WORK_NOTICE"
        fi
        log "Stopping the services of the Gas Town HQ when there is one"
        log "Removing the Gas Town HQ at $HQ_DIR when there is one"
    fi
    if taxiway_can_inspect && [[ -f "$MARKER" ]] && [[ "$FORCE" != "true" ]]; then
        log "Gas Town HQ already initialized at $HQ_DIR"
    else
        log "Initializing Gas Town HQ at $HQ_DIR when required"
    fi
    log "Checking Gas Town runtime health"
    log "Starting Gas Town daemon if required"
    log "Starting Gas Town services"
    if [[ -n "${TAXIWAY_RIG_NAME:-}" && "$FORCE" == "true" ]]; then
        log "Starting no crew: the new HQ has no rig until the repository is added again"
        print_add_repository
    elif [[ -n "${TAXIWAY_RIG_NAME:-}" ]]; then
        log "Starting crew workspace for rig '$TAXIWAY_RIG_NAME' when the HQ has it"
    else
        log "Starting crew workspace when a rig is configured"
    fi
    log "Enabling Gas Town integrations and shell support"
    log "Running Gas Town startup repair checks"
    log "Starting feed and dashboard sessions"
    if taxiway_can_inspect && tmux has-session -t gastown 2>/dev/null; then
        log "Stopping existing tmux session 'gastown'"
    fi
    log "Starting tmux session 'gastown'"
    exit 0
fi

prepare_beads_dir() {
    mkdir -p "$HQ_DIR/.beads"
    chmod 700 "$HQ_DIR/.beads"
}

install_town_settings() {
    if [[ "${TAXIWAY_ORCH_PROFILE_CLEAR:-false}" == "true" ]]; then
        rm -f "$HQ_DIR/settings/config.json"
        rm -f "$HQ_DIR/settings/agents.json"
        return
    fi

    local file
    for file in config.json agents.json; do
        if [[ -f "${TAXIWAY_ORCH_PROFILE_DIR:-}/settings/$file" ]]; then
            mkdir -p "$HQ_DIR/settings"
            cp "$TAXIWAY_ORCH_PROFILE_DIR/settings/$file" "$HQ_DIR/settings/$file"
        fi
    done
}

require_litellm_env() {
    if [ -z "${TAXIWAY_LITELLM_API_KEY:-}" ]; then
        printf '  \033[1;31mERROR\033[0m LiteLLM is required for Gas Town but TAXIWAY_LITELLM_API_KEY is missing\n'
        printf '        From the host, run: taxiway gateway %s\n' "${TAXIWAY_LAB:-<lab>}"
        exit 1
    fi
}

configure_litellm_town_settings() {
    require_litellm_env
    mkdir -p "$HQ_DIR/settings"
    GASTOWN_SETTINGS_DIR="$HQ_DIR/settings" \
    GASTOWN_LITELLM_AGENT="$GASTOWN_LITELLM_AGENT" \
    GASTOWN_MODEL="$GASTOWN_MODEL" \
    TAXIWAY_LITELLM_BASE_URL="$TAXIWAY_LITELLM_BASE_URL" \
    TAXIWAY_LITELLM_API_KEY="$TAXIWAY_LITELLM_API_KEY" \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="${CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:-1}" \
    python3 - <<'PY'
import json
import os
from pathlib import Path

settings_dir = Path(os.environ["GASTOWN_SETTINGS_DIR"])
config_path = settings_dir / "config.json"
agents_path = settings_dir / "agents.json"
agent_name = os.environ["GASTOWN_LITELLM_AGENT"]
model = os.environ["GASTOWN_MODEL"]
base_url = os.environ["TAXIWAY_LITELLM_BASE_URL"].rstrip("/")
api_key = os.environ["TAXIWAY_LITELLM_API_KEY"]


def load_json(path):
    if not path.exists():
        return {}
    with path.open(encoding="utf-8") as fh:
        return json.load(fh)


def write_json(path, value):
    with path.open("w", encoding="utf-8") as fh:
        json.dump(value, fh, indent=2)
        fh.write("\n")


town_settings = load_json(config_path)
town_settings.setdefault("type", "town-settings")
town_settings.setdefault("version", 1)
town_settings["default_agent"] = agent_name

role_agents = town_settings.get("role_agents")
if not isinstance(role_agents, dict):
    role_agents = {}
for role in ("boot", "crew", "deacon", "dog", "mayor", "polecat", "refinery", "witness"):
    role_agents[role] = agent_name
town_settings["role_agents"] = role_agents
write_json(config_path, town_settings)

agent_registry = load_json(agents_path)
agent_registry.setdefault("version", 1)
agents = agent_registry.get("agents")
if not isinstance(agents, dict):
    agents = {}
agents[agent_name] = {
    "provider": "claude",
    "command": "/lab/orchestrators/gastown/launch-agent.sh",
    "args": [
        str(settings_dir.parent),
        "claude",
        "--model",
        model,
        "--dangerously-skip-permissions",
    ],
    # The launcher execs Claude: liveness checks must not look for the script.
    "process_names": ["claude", "node"],
    "env": {
        "ANTHROPIC_BASE_URL": base_url,
        "ANTHROPIC_CUSTOM_HEADERS": f"x-litellm-api-key: Bearer {api_key}",
        "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": os.environ["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"],
    },
}
agent_registry["agents"] = agents
write_json(agents_path, agent_registry)
PY
}

start_dashboard() {
    local dashboard_host_port dashboard_port_file dashboard_url
    DASHBOARD_SESSION="dashboard"
    dashboard_host_port="${TAXIWAY_DASHBOARD_HOST_PORT:-}"
    dashboard_port_file="$HQ_DIR/.runtime/dashboard.port"
    if [[ -z "$dashboard_host_port" && -f "$dashboard_port_file" ]]; then
        dashboard_host_port="$(<"$dashboard_port_file")"
    fi
    dashboard_url=""
    if [[ -n "$dashboard_host_port" ]]; then
        dashboard_url="http://127.0.0.1:$dashboard_host_port"
    fi

    if tmux has-session -t "$DASHBOARD_SESSION" 2>/dev/null; then
        echo "Dashboard tmux session '$DASHBOARD_SESSION' already running"
        if [[ -n "$dashboard_url" ]]; then
            echo "Dashboard: $dashboard_url"
        fi
        return
    fi

    mkdir -p "$HQ_DIR/.runtime"
    if [[ -n "$dashboard_host_port" ]]; then
        printf '%s\n' "$dashboard_host_port" > "$dashboard_port_file"
    fi
    tmux new-session -d -s "$DASHBOARD_SESSION" -c "$HQ_DIR" "gt dashboard --bind 127.0.0.1"

    if [[ -n "$dashboard_url" ]]; then
        echo "Dashboard: $dashboard_url"
    fi
}

start_feed() {
    FEED_SESSION="feed"

    if tmux has-session -t "$FEED_SESSION" 2>/dev/null; then
        echo "Feed tmux session '$FEED_SESSION' already running"
        return
    fi

    tmux new-session -d -s "$FEED_SESSION" -c "$HQ_DIR" "gt feed"
    echo "Feed tmux session '$FEED_SESSION' created"
}

run_startup_doctor_fix() {
    local log_file
    log_file="$HQ_DIR/.runtime/doctor-fix.log"
    mkdir -p "$HQ_DIR/.runtime"

    if gt doctor --fix --no-start >"$log_file" 2>&1; then
        return
    fi

    echo "WARN: gt doctor --fix --no-start reported issues during startup; continuing" >&2
    sed 's/^/  /' "$log_file" >&2 || true
}

start_gastown() {
    local status

    # Gas Town's gt up has a very short daemon readiness check. Start the daemon
    # first and wait for its initial heartbeat so gt up does not race it.
    ensure_gastown_daemon_ready

    if gt up; then
        return 0
    else
        status=$?
        gt daemon logs >&2 || true
        return "$status"
    fi
}

ensure_gastown_daemon_ready() {
    local log_lines

    if gastown_daemon_has_heartbeat; then
        return 0
    fi

    log_lines="$(gastown_daemon_log_line_count)"
    if ! gastown_daemon_is_running; then
        gt daemon start || true
        if ! gastown_daemon_is_running; then
            gt daemon logs >&2 || true
            return 1
        fi
    fi

    wait_for_gastown_daemon_heartbeat "$log_lines"
}

gastown_daemon_is_running() {
    local status
    status="$(gt daemon status 2>&1 || true)"

    if [[ "$status" == *"not running"* ]]; then
        return 1
    fi
    [[ "$status" == *"Daemon is"* && "$status" == *"running"* ]]
}

gastown_daemon_has_heartbeat() {
    local status
    status="$(gt daemon status 2>&1 || true)"

    [[ "$status" == *"Last heartbeat:"* ]]
}

gastown_daemon_log_line_count() {
    { gt daemon logs -n 1000 2>/dev/null || true; } | wc -l | tr -d '[:space:]'
}

wait_for_gastown_daemon_heartbeat() {
    local start_line="${1:-0}"
    local timeout="${TAXIWAY_GASTOWN_DAEMON_HEARTBEAT_TIMEOUT_SECONDS:-60}"
    local deadline=$((SECONDS + timeout))

    while (( SECONDS < deadline )); do
        if gastown_daemon_has_heartbeat; then
            return 0
        fi
        if { gt daemon logs -n 1000 2>/dev/null || true; } | tail -n "+$((start_line + 1))" | grep -q "Heartbeat complete"; then
            return 0
        fi
        sleep 1
    done

    echo "ERROR: timed out waiting for Gas Town daemon initial heartbeat" >&2
    gt daemon logs >&2 || true
    return 1
}

# stop_hq_before_deletion fails while something of the HQ still runs: it would
# keep working in a deleted directory, and gt install refuses a port in use.
stop_hq_before_deletion() {
    echo "Stopping the services of the existing HQ at $HQ_DIR, then deleting it."
    echo "Interrupting the command may not cancel this: it may go on in the lab, or stop halfway."
    tmux kill-session -t "=gastown" 2>/dev/null || true
    if ! gastown_stop_hq "$HQ_DIR"; then
        echo "ERROR: could not stop the Gas Town services" >&2
    elif gastown_wait_for_hq_processes "$HQ_DIR" && gastown_wait_for_free_port; then
        return 0
    fi
    printf '       The HQ at %s was not deleted, but some of its services may be stopped.\n' "$HQ_DIR" >&2
    # The shell session is closed, so the advice must work from the host. The lab's
    # gateway stops with the lab, and --prepare-only does not start it.
    local lab="${TAXIWAY_LAB:-<lab>}"
    printf '       To delete it all the same, restart the lab, which stops everything, then try again:\n' >&2
    printf '         taxiway down %s\n         taxiway up %s --prepare-only\n         taxiway gateway %s\n         taxiway start %s --force --yes\n' "$lab" "$lab" "$lab" "$lab" >&2
    # Without its marker, the start phase would create an HQ over this one.
    [[ ! -f "$MARKER" ]] ||
        printf '       To keep it and start its services again: taxiway up %s --from start --force\n' "$lab" >&2
    return 1
}

if [[ "$FORCE" == "true" ]]; then
    confirm_reinitialize
fi

source "$(dirname "$0")/../../infra/trace/events.sh" 2>/dev/null || true
lab_emit_event phase start

require_litellm_env

# Idempotence check
if [[ -f "$MARKER" ]] && [[ "$FORCE" != "true" ]]; then
    echo "HQ already initialized at $HQ_DIR"
else
    # Force: remove existing HQ
    if [[ "$FORCE" == "true" ]] && [[ -d "$HQ_DIR" ]]; then
        stop_hq_before_deletion
        echo "Removing existing HQ at $HQ_DIR"
        rm -rf "$HQ_DIR"
    fi

    mkdir -p "$HQ_DIR"
    prepare_beads_dir

    echo "Initializing gastown HQ at $HQ_DIR"
    gt install "$HQ_DIR" --git

    # Write marker
    touch "$MARKER"
    echo "HQ initialized at $HQ_DIR"
fi
install_town_settings
configure_litellm_town_settings

cd "$HQ_DIR"
rm -f "$HQ_DIR/.claude/settings.json"
start_gastown
rig_missing=false
if [[ -n "${TAXIWAY_RIG_NAME:-}" ]]; then
    if [[ -d "$HQ_DIR/$TAXIWAY_RIG_NAME" ]] || gastown_rig_known; then
        gt crew start --rig "$TAXIWAY_RIG_NAME"
    else
        # A new HQ, for example after start --force: only workspace.sh adds the rig.
        rig_missing=true
        {
            echo "WARN: the repository is not a rig of this HQ, so no crew was started. $PUSHED_WORK_NOTICE"
            print_add_repository
        } >&2
    fi
fi
gt enable
gt shell install
run_startup_doctor_fix
gt status
start_feed
start_dashboard

SESSION="gastown"
tmux kill-session -t "$SESSION" 2>/dev/null || true

start_dir="$HQ_DIR"
if [[ -n "${TAXIWAY_RIG_NAME:-}" && -n "${TAXIWAY_CREW_NAME:-}" ]]; then
    crew_dir="$HQ_DIR/$TAXIWAY_RIG_NAME/crew/$TAXIWAY_CREW_NAME"
    if [[ -d "$crew_dir" ]]; then
        start_dir="$crew_dir"
    fi
fi

tmux new-session -d -s "$SESSION" -c "$start_dir" "${SHELL:-/bin/bash}" -l
echo "tmux session '$SESSION' created (cwd: $start_dir)"
if [[ "$rig_missing" == "true" ]]; then
    printf '\nWARN: no crew was started, because the repository is not a rig of this HQ.\n' >&2
    print_add_repository >&2
fi

lab_emit_event phase done

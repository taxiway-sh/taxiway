#!/usr/bin/env bash
set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"

# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"

log() { printf '\n\033[1;34m[gastown-start]\033[0m %s\n' "$*"; }

if [ -f "${HOME}/.config/taxiway/env" ]; then
    set -a
    # shellcheck disable=SC1091
    . "${HOME}/.config/taxiway/env"
    set +a
fi

if ! taxiway_is_plan; then
    # shellcheck source=../../agents/claude-code/env.sh
    source "$(dirname "${BASH_SOURCE[0]}")/../../agents/claude-code/env.sh"
    claude_code_write_env "${TAXIWAY_SET_TOOL_SEARCH:-true}" "${TAXIWAY_SET_CLAUDEAI_MCP_SERVERS:-false}"
fi

HQ_DIR="${TAXIWAY_HQ_DIR:-/lab/work/gt}"
FORCE="${TAXIWAY_FORCE:-false}"
MARKER="$HQ_DIR/.taxiway-hq-initialized"
# Present while config.json holds the settings of a profile.
PROFILE_MARKER="$HQ_DIR/.taxiway-profile-installed"
GASTOWN_LITELLM_AGENT="claude-code-litellm"
GASTOWN_MODEL="${TAXIWAY_SET_MODEL:?Missing model: start this orchestrator through Taxiway}"
TAXIWAY_LITELLM_BASE_URL="${TAXIWAY_LITELLM_BASE_URL:-http://${TAXIWAY_LAB:-lab}.litellm.internal:4000}"

if taxiway_is_plan; then
    log "Configuring Claude Code tool search and MCP settings"
    taxiway_plan_detail "tool search: ${TAXIWAY_SET_TOOL_SEARCH:-true}"
    taxiway_plan_detail "Claude AI MCP servers: ${TAXIWAY_SET_CLAUDEAI_MCP_SERVERS:-false}"
    log "Configuring Gas Town for the Taxiway LiteLLM gateway"
    taxiway_plan_detail "model: $GASTOWN_MODEL"
    if taxiway_can_inspect && [[ -f "$MARKER" ]] && [[ "$FORCE" != "true" ]]; then
        log "Gas Town HQ already initialized at $HQ_DIR"
    else
        log "Initializing Gas Town HQ at $HQ_DIR when required"
    fi
    if [[ -n "${TAXIWAY_ORCH_PROFILE_NAME:-}" ]]; then
        log "Applying Gas Town profile settings"
        taxiway_plan_detail "profile: $TAXIWAY_ORCH_PROFILE_NAME"
    elif taxiway_can_inspect && [[ -f "$PROFILE_MARKER" && "$FORCE" != "true" ]]; then
        log "Resetting the Gas Town settings of the removed profile"
    fi
    log "Checking Gas Town runtime health"
    log "Starting Gas Town daemon if required"
    log "Starting Gas Town services"
    if [[ -n "${TAXIWAY_RIG_NAME:-}" ]]; then
        log "Starting crew workspace for rig '$TAXIWAY_RIG_NAME'"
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

require_litellm_env() {
    if [ -z "${TAXIWAY_LITELLM_API_KEY:-}" ]; then
        printf '  \033[1;31mERROR\033[0m LiteLLM is required for Gas Town but TAXIWAY_LITELLM_API_KEY is missing\n'
        printf '        From the host, run: taxiway gateway %s\n' "${TAXIWAY_LAB:-<lab>}"
        exit 1
    fi
}

configure_litellm_town_settings() {
    local profile_config="" reset=false
    require_litellm_env
    mkdir -p "$HQ_DIR/settings"
    if [[ -f "${TAXIWAY_ORCH_PROFILE_DIR:-}/settings/config.json" ]]; then
        profile_config="$TAXIWAY_ORCH_PROFILE_DIR/settings/config.json"
        touch "$PROFILE_MARKER"
    elif [[ -f "$PROFILE_MARKER" || "${TAXIWAY_ORCH_PROFILE_CLEAR:-false}" == "true" ]]; then
        # The profile may have been removed by an earlier command.
        reset=true
    fi
    GASTOWN_SETTINGS_DIR="$HQ_DIR/settings" \
    GASTOWN_LITELLM_AGENT="$GASTOWN_LITELLM_AGENT" \
    GASTOWN_MODEL="$GASTOWN_MODEL" \
    GASTOWN_PROFILE_CONFIG="$profile_config" \
    GASTOWN_RESET_SETTINGS="$reset" \
    TAXIWAY_LITELLM_BASE_URL="$TAXIWAY_LITELLM_BASE_URL" \
    TAXIWAY_LITELLM_API_KEY="$TAXIWAY_LITELLM_API_KEY" \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="${CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:-1}" \
    python3 - <<'PY'
import json
import os
import shutil
from pathlib import Path

settings_dir = Path(os.environ["GASTOWN_SETTINGS_DIR"])
config_path = settings_dir / "config.json"
agents_path = settings_dir / "agents.json"
agent_name = os.environ["GASTOWN_LITELLM_AGENT"]
launcher = "/lab/orchestrators/gastown/launch-agent.sh"
model = os.environ["GASTOWN_MODEL"]
base_url = os.environ["TAXIWAY_LITELLM_BASE_URL"].rstrip("/")
api_key = os.environ["TAXIWAY_LITELLM_API_KEY"]


def load_json(path):
    if not path.exists():
        return {}
    with path.open(encoding="utf-8") as fh:
        return json.load(fh)


def write_json(path, value):
    # In one step: a running Gas Town must never read a half-written file.
    new = path.with_name(path.name + ".new")
    new.touch()
    if path.exists():
        shutil.copymode(path, new)
    with new.open("w", encoding="utf-8") as fh:
        json.dump(value, fh, indent=2)
        fh.write("\n")
    new.replace(path)


profile_config = os.environ["GASTOWN_PROFILE_CONFIG"]
if profile_config:
    town_settings = load_json(Path(profile_config))
elif os.environ["GASTOWN_RESET_SETTINGS"] == "true":
    town_settings = {}
else:
    town_settings = load_json(config_path)
town_settings.setdefault("type", "town-settings")
town_settings.setdefault("version", 1)

agent_registry = load_json(agents_path)
agent_registry.setdefault("version", 1)
agents = agent_registry.get("agents")
if not isinstance(agents, dict):
    agents = {}
if os.environ["GASTOWN_RESET_SETTINGS"] == "true":
    # Running agents keep the name of their agent, and a handoff looks it up here.
    agents = {name: agent for name, agent in agents.items() if isinstance(agent, dict) and agent.get("command") == launcher}


def launched(args):
    return {
        "provider": "claude",
        "command": launcher,
        "args": [str(settings_dir.parent), "claude", *args],
        # The launcher execs Claude: liveness checks must not look for the script.
        "process_names": ["claude", "node"],
    }


def full_model(args):
    # The gateway's model list holds full names, not aliases.
    args = list(args)
    for i, arg in enumerate(args[:-1]):
        if arg == "--model":
            args[i + 1] = os.environ.get(f"ANTHROPIC_DEFAULT_{args[i + 1].upper()}_MODEL") or args[i + 1]
    return args


# The Claude agents of a profile run through the launcher too, which loads the
# gateway settings. They move to agents.json: Gas Town reads config.json first
# and starts its own Claude command for some roles when it finds them there.
town_agents = town_settings.get("agents")
if isinstance(town_agents, dict):
    for name, agent in list(town_agents.items()):
        if isinstance(agent, dict) and agent.get("command") == "claude":
            agents[name] = {**agent, **launched(full_model(agent.get("args") or []))}
            del town_agents[name]
    if not town_agents:
        del town_settings["agents"]

agents[agent_name] = {
    **launched(["--model", model, "--dangerously-skip-permissions"]),
    "env": {
        "ANTHROPIC_BASE_URL": base_url,
        "ANTHROPIC_CUSTOM_HEADERS": f"x-litellm-api-key: Bearer {api_key}",
        "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": os.environ["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"],
    },
}
agent_registry["agents"] = agents


def routed(name):
    # Any agent that does not use the launcher would bypass the gateway.
    # Without a profile, every role uses the lab's model.
    if not profile_config:
        return agent_name
    agent = agents.get(name) if isinstance(name, str) else None
    return name if isinstance(agent, dict) and agent.get("command") == launcher else agent_name


default_role_agent = routed(town_settings.get("default_agent"))
# Gas Town falls back to default_agent when it does not know a role's agent. The
# preset is always in agents.json, so that fallback stays behind the gateway. One
# exception, with or without a profile: Gas Town starts "dog" with its own Haiku
# command and ignores the role's agent when that agent's provider is Claude.
town_settings["default_agent"] = agent_name
role_agents = town_settings.get("role_agents")
if not isinstance(role_agents, dict):
    role_agents = {}
for role in ("boot", "crew", "deacon", "dog", "mayor", "polecat", "refinery", "witness"):
    role_agents[role] = routed(role_agents[role]) if role in role_agents else default_role_agent
town_settings["role_agents"] = role_agents
write_json(agents_path, agent_registry)
write_json(config_path, town_settings)
PY
    if [[ "$reset" == true ]]; then
        rm -f "$PROFILE_MARKER"
    fi
}

town_settings_checksum() {
    { cat "$HQ_DIR/settings/config.json" "$HQ_DIR/settings/agents.json" 2>/dev/null || true; } | cksum
}

# Gas Town's daemon reads agents.json once. With an old copy, it does not find the
# agents that config.json now names, and starts them with default_agent: behind the
# gateway, but with the wrong model.
restart_daemon_after_settings_change() {
    [[ "$(town_settings_checksum)" != "$1" ]] || return 0
    gastown_daemon_is_running || return 0
    echo "Agent settings changed: restarting the Gas Town daemon"
    gt daemon stop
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

source "$(dirname "$0")/../../infra/trace/events.sh" 2>/dev/null || true
lab_emit_event phase start

require_litellm_env

# Idempotence check
if [[ -f "$MARKER" ]] && [[ "$FORCE" != "true" ]]; then
    echo "HQ already initialized at $HQ_DIR (use --force to reinitialize)"
else
    # Force: remove existing HQ
    if [[ "$FORCE" == "true" ]] && [[ -d "$HQ_DIR" ]]; then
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
settings_before="$(town_settings_checksum)"
configure_litellm_town_settings

cd "$HQ_DIR"
restart_daemon_after_settings_change "$settings_before"
rm -f "$HQ_DIR/.claude/settings.json"
start_gastown
if [[ -n "${TAXIWAY_RIG_NAME:-}" ]]; then
    gt crew start --rig "$TAXIWAY_RIG_NAME"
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

lab_emit_event phase done

#!/usr/bin/env bash
# tmux-session.sh — helper for the stop hook of adapters that run one native agent
# in a tmux session.
#
# Provides: agent_stop_tmux_session <session>
# Needs infra/commands/steps.sh.

# _agent_session_processes <pane pid>... prints what still runs in the panes. A pane
# leads its own process session, which its children stay in.
_agent_session_processes() {
    local pid
    for pid in "$@"; do
        pgrep -s "$pid" || true
    done
}

# agent_stop_tmux_session closes a session and waits until its processes ended. It
# fails if some remain: they would go on in a directory that reset deletes.
# Outside a lab it does nothing: the session would be the user's own.
agent_stop_tmux_session() {
    taxiway_in_lab || return 0
    local session="$1" panes attempt
    # "=" asks for this exact name: tmux also accepts the start of one. Without the
    # colon, list-panes first looks for a window of that name in any session.
    panes="$(tmux list-panes -s -t "=$session:" -F '#{pane_pid}' 2>/dev/null)" || return 0
    tmux kill-session -t "=$session" || return 1
    for ((attempt = 0; attempt < 15; attempt++)); do
        # shellcheck disable=SC2086 # one PID per word
        [[ -n "$(_agent_session_processes $panes)" ]] || return 0
        if ((attempt == 10)); then
            local pid
            for pid in $panes; do
                pkill -KILL -s "$pid" || true
            done
        fi
        sleep 1
    done
    # shellcheck disable=SC2086
    printf 'ERROR: processes of the session %s did not stop: %s\n' "$session" \
        "$(_agent_session_processes $panes | tr '\n' ' ')" >&2
    taxiway_restart_lab_hint
    return 1
}

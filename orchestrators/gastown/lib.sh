#!/usr/bin/env bash
# Shared helpers for the Gas Town scripts. Sourced, never executed.

# gastown_stop_hq <hq> stops the services of the HQ, the polecats and the tmux
# sessions that Taxiway opens in it, except the shell session. It fails when Gas
# Town reports that something is still running.
gastown_stop_hq() {
    local hq="$1" session
    for session in feed dashboard; do
        tmux kill-session -t "=$session" 2>/dev/null || true
    done
    # Without a town, for example after an interrupted gt install, gt down fails
    # and there is no service to stop.
    [[ -d "$hq/mayor" ]] || return 0
    (cd "$hq" && timeout 180 gt down --all --polecats)
}

# gastown_wait_for_free_port waits for the Dolt server of a stopped HQ to leave
# its port: gt install refuses to run otherwise.
gastown_wait_for_free_port() {
    local port="${GT_DOLT_PORT:-3307}"
    local deadline=$((SECONDS + ${TAXIWAY_GASTOWN_PORT_TIMEOUT_SECONDS:-15}))
    while (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; do
        if (( SECONDS >= deadline )); then
            echo "ERROR: port $port is still in use" >&2
            return 1
        fi
        sleep 1
    done
}

# gastown_refuse_unfinished_replacement <hq> fails when a replacement of the HQ
# was killed halfway: the former HQ is then beside it, and must not be lost.
gastown_refuse_unfinished_replacement() {
    local hq="$1"
    [[ -e "$hq.previous" ]] || return 0
    printf 'ERROR: an earlier start --force was interrupted and left the former HQ at %s.\n' "$hq.previous" >&2
    printf '       Nothing was changed. In the lab, move it back to %s, or delete it.\n' "$hq" >&2
    return 1
}

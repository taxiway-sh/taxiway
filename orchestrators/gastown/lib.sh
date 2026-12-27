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

# gastown_hq_processes <hq> prints the processes that work in the HQ, or in a
# deleted one of the same name. tmux servers are left out: gt down keeps the town's
# server alive on purpose, it stays in the directory where it was started, and it
# writes nothing there. What runs in its panes is listed.
gastown_hq_processes() {
    local hq="$1" proc cwd name
    for proc in "${GASTOWN_PROC_DIR:-/proc}"/[0-9]*; do
        cwd="$(readlink "$proc/cwd" 2>/dev/null)" || continue
        case "$cwd" in
          # Linux adds " (deleted)" once the directory is gone, for example after an
          # earlier start --force; an HQ created since does not hide the process.
          "$hq"|"$hq (deleted)"|"$hq"/*) ;;
          *) continue ;;
        esac
        name="$(cat "$proc/comm" 2>/dev/null)" || continue
        [[ "$name" == tmux* ]] || printf '%s %s (%s)\n' "${proc##*/}" "$name" "$cwd"
    done
}

# gastown_wait_for_hq_processes <hq> fails when processes still work in the HQ after
# the time limit, and names them.
gastown_wait_for_hq_processes() {
    local hq="$1" left
    local deadline=$((SECONDS + ${TAXIWAY_GASTOWN_STOP_TIMEOUT_SECONDS:-30}))
    while left="$(gastown_hq_processes "$hq")"; [[ -n "$left" ]]; do
        if (( SECONDS >= deadline )); then
            printf 'ERROR: processes still work in %s:\n%s\n' "$hq" "$left" >&2
            return 1
        fi
        sleep 1
    done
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

# gastown_list_names <gt list command...> prints the names that the command lists,
# one per line. The display starts each line with a status sign, so it is not read.
gastown_list_names() {
    local answer
    answer="$("$@" --json)" || return 1
    python3 -c '
import json, sys

answer = sys.argv[1].strip()
# With nothing to list, Gas Town prints a sentence instead of JSON. About rigs, it
# prints the first sentence alone when it cannot read its registry.
no_rig = answer.startswith("No rigs configured.") and "Add one with:" in answer
if not no_rig and answer != "No crew workspaces found.":
    try:
        names = [item["name"] for item in json.loads(answer)]
    except (KeyError, TypeError, ValueError):
        sys.exit("ERROR: Gas Town did not answer with a list of names")
    print("\n".join(names))
' "$answer"
}

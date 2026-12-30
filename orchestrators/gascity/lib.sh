#!/usr/bin/env bash
# Shared Gas City helpers for the workspace, start and stop phases.
#
# The city lives at $GASCITY_CITY_DIR (default /lab/work/gc). Its workspace
# repository, when configured, is a rig rooted at the repository clone.

GASCITY_CITY_DIR="${TAXIWAY_CITY_DIR:-/lab/work/gc}"
GASCITY_TEMPLATE="${TAXIWAY_SET_TEMPLATE:-gastown}"
GASCITY_EFFORT="${TAXIWAY_SET_EFFORT:-max}"

# Both templates define always-on sessions, which start readiness relies on.
case "$GASCITY_TEMPLATE" in
    gastown|minimal) ;;
    *)
        printf 'ERROR: unsupported Gas City template %q; use gastown or minimal\n' "$GASCITY_TEMPLATE" >&2
        exit 1 ;;
esac
# Gas City's builtin Claude effort tiers.
case "$GASCITY_EFFORT" in
    low|medium|high|xhigh|max) ;;
    *)
        printf 'ERROR: unsupported Gas City effort %q; use low, medium, high, xhigh or max\n' "$GASCITY_EFFORT" >&2
        exit 1 ;;
esac

# gascity_rig_root prints the repository clone used as the rig root. Gas City
# rigs are whole repositories, so --repo-path does not move the rig.
gascity_rig_root() {
    local dir="${TAXIWAY_WORKSPACE_DIR:-}"
    if [[ -n "${TAXIWAY_REPO_PATH:-}" ]]; then
        dir="${dir%/"$TAXIWAY_REPO_PATH"}"
    fi
    printf '%s\n' "$dir"
}

# gascity_rig_name prints the rig name derived from the repository directory.
gascity_rig_name() {
    local name
    name="$(basename "$(gascity_rig_root)")"
    if [[ ! "$name" =~ ^[A-Za-z0-9._-]{1,64}$ || "$name" =~ ^[0-9]+$ ]]; then
        printf 'ERROR: repository name %q is not a valid Gas City rig name\n' "$name" >&2
        return 1
    fi
    printf '%s\n' "$name"
}

# gascity_ensure_city creates the city non-interactively when it is missing.
# The template only applies to a new city; an existing city keeps its own.
gascity_ensure_city() {
    if [[ -f "$GASCITY_CITY_DIR/city.toml" ]]; then
        echo "Gas City city already initialized at $GASCITY_CITY_DIR"
        return 0
    fi
    # Never adopt a half-initialized directory: gc init refuses to overwrite.
    rm -rf "$GASCITY_CITY_DIR"
    mkdir -p "$(dirname "$GASCITY_CITY_DIR")"
    echo "Initializing Gas City city at $GASCITY_CITY_DIR (template: $GASCITY_TEMPLATE)"
    gc init "$GASCITY_CITY_DIR" --template "$GASCITY_TEMPLATE" \
        --default-provider claude --providers claude \
        --yes --no-start --skip-provider-readiness
}

# gascity_stop_city stops the city, the machine-wide supervisor and the
# deferred-nudge pollers, which outlive the city and keep its files open.
# Without a running supervisor it only ends the pollers: agents and bead stores
# outlive a supervisor that died, and gascity_finish_stop ends them. A supervisor
# that survives one bounded retry is an error in both guest kinds.
gascity_stop_city() {
    local stop_error=""
    if gc supervisor status >/dev/null 2>&1; then
        if [[ -f "$GASCITY_CITY_DIR/city.toml" ]]; then
            (cd "$GASCITY_CITY_DIR" && timeout 180 gc stop "$GASCITY_CITY_DIR") >/dev/null 2>&1 || true
        fi
        stop_error="$(timeout 120 gc supervisor stop --wait 2>&1 >/dev/null)" || true
        if gc supervisor status >/dev/null 2>&1; then
            echo "Gas City supervisor still running; retrying the stop once" >&2
            stop_error="$(timeout 120 gc supervisor stop --wait 2>&1 >/dev/null)" || true
            if gc supervisor status >/dev/null 2>&1; then
                printf 'ERROR: could not stop the running Gas City supervisor\n%s\n' "$stop_error" >&2
                return 1
            fi
        fi
    fi
    pkill -u "$(id -u)" -f 'gc nudge poll' 2>/dev/null || true
}

# gascity_stop_pollers ends the nudge pollers and waits for them: they use the bead
# store of the city, and outlive `gc stop` on Gas City 1.5.0.
gascity_stop_pollers() {
    local attempt
    for ((attempt = 0; attempt < 10; attempt++)); do
        pkill -u "$(id -u)" -f 'gc nudge poll' 2>/dev/null || true
        pgrep -u "$(id -u)" -f 'gc nudge poll' >/dev/null 2>&1 || return 0
        sleep 1
    done
}

# gascity_supervisor prints the running supervisor, with its process number. One that
# hangs does not answer `gc supervisor status`: look for its process first.
gascity_supervisor() {
    local pids
    if pids="$(pgrep -u "$(id -u)" -f '^[^ ]*gc supervisor run' 2>/dev/null)"; then
        sed 's/$/ gc (the Gas City supervisor)/' <<<"$pids"
    elif gc supervisor status >/dev/null 2>&1; then
        echo "the Gas City supervisor"
    fi
}

# gascity_end_supervisor stops a supervisor that came back since gascity_stop_city. In
# a Lima VM, systemd starts one that died again after 5 seconds. `gc supervisor stop`
# does nothing in between, so stop its unit too: a start uses it again.
gascity_end_supervisor() {
    if [[ -n "$(gascity_supervisor)" ]]; then
        timeout 120 gc supervisor stop --wait >/dev/null 2>&1 || true
    fi
    timeout 120 systemctl --user stop gascity-supervisor.service >/dev/null 2>&1 || true
}

# gascity_still_running prints what must end before the workspace is deleted: the
# supervisor, and the number and name of the lab user's processes whose directory is in
# the workspace, deleted or not, or which name it in their arguments. These can hold the
# gateway key: never print them. Left out are tmux servers, since the processes in
# their panes are listed and stop.sh ends the city's own server last, and, as a
# precaution, the shells that run this script, which may name the workspace.
gascity_still_running() {
    local root="${GASCITY_PROC_DIR:-/proc}" work own=" " pid="$$" proc cwd name args
    gascity_supervisor
    [[ -d "$root" && -r "$root" ]] || echo "unknown: the processes of the lab could not be listed"
    work="$(dirname "$GASCITY_CITY_DIR")"
    while [[ "$pid" =~ ^[0-9]+$ ]] && ((pid > 1)); do
        own+="$pid "
        pid="$(awk '/^PPid:/ {print $2}' "$root/$pid/status" 2>/dev/null)" || break
    done
    for proc in "$root"/[0-9]*; do
        [[ -O "$proc" && "$own" != *" ${proc##*/} "* ]] || continue
        cwd="$(readlink "$proc/cwd" 2>/dev/null)" || cwd=""
        args="$(tr '\0' '\n' 2>/dev/null <"$proc/cmdline")"$'\n' || continue
        case "$cwd" in
          "$work"|"$work (deleted)"|"$work"/*) ;;
          *)
            [[ "$args" == *"$work/"* || "$args" == *"$work"$'\n'* ]] || continue ;;
        esac
        name="$(cat "$proc/comm" 2>/dev/null)" || continue
        [[ "$name" != gc || "$args" != *$'\nsupervisor\nrun\n'* ]] || continue # listed above
        [[ "$name" == tmux* ]] || printf '%s %s\n' "${proc##*/}" "$name"
    done
}

# gascity_wait_until_ended fails when something is still running after the time limit,
# and leaves its list in GASCITY_LEFT. The second empty list is a mitigation: on Gas City
# 1.5.0, a `bd` proxy and its Dolt server came back within 5 seconds of a `gc stop`. The
# cause is not known.
gascity_wait_until_ended() {
    local empty=0 deadline=$((SECONDS + ${TAXIWAY_GASCITY_STOP_TIMEOUT_SECONDS:-15}))
    while true; do
        GASCITY_LEFT="$(gascity_still_running)"
        if [[ -z "$GASCITY_LEFT" ]]; then
            ((empty == 0)) || return 0
            empty=1
            sleep 5
        else
            empty=0
            ((SECONDS < deadline)) || return 1
            sleep 1
        fi
    done
}

# gascity_finish_stop runs after gascity_stop_city, before the workspace is deleted.
# It stops what the city left behind, and fails with the names of what remains. A
# second attempt helps when `gc stop` failed, or when a supervisor is there or
# something came back, not for processes that a successful one left as they were.
gascity_finish_stop() {
    local attempt before status=0 stop_error=""
    gascity_end_supervisor
    gascity_wait_until_ended && return 0
    for attempt in 1 2; do
        echo "Something still uses the workspace; stopping the city again ($attempt/2)"
        before="$GASCITY_LEFT"
        gascity_stop_pollers
        if [[ -f "$GASCITY_CITY_DIR/city.toml" ]] && command -v gc >/dev/null 2>&1; then
            status=0
            stop_error="$(cd "$GASCITY_CITY_DIR" && timeout 180 gc stop "$GASCITY_CITY_DIR" 2>&1 >/dev/null)" || status=$?
            # It can fail to stop a task database and still exit with 0.
            ((status == 0)) || stop_error="${stop_error:+$stop_error$'\n'}exit code $status"
        fi
        gascity_end_supervisor
        gascity_stop_pollers
        gascity_wait_until_ended && return 0
        [[ "$status" != 0 || "$GASCITY_LEFT" == *"Gas City supervisor"* ]] \
            || grep -qvxF -- "$before" <<<"$GASCITY_LEFT" || break
    done
    gascity_report_left "$stop_error"
    return 1
}

# gascity_report_left <what gc stop reported> says what stopped a reset and how to go on.
gascity_report_left() {
    local lab="${TAXIWAY_LAB:-<lab>}"
    printf 'ERROR: still running, so nothing was deleted in %s:\n%s\n' \
        "$(dirname "$GASCITY_CITY_DIR")" "$GASCITY_LEFT" >&2
    [[ -z "$1" ]] || printf 'gc stop reported:\n%s\n' "$(tail -n 5 <<<"$1")" >&2
    # Not `taxiway start`: without a supervisor, it would not stop the former agents.
    printf '  The city, or a part of it, is stopped. To use it again: taxiway down %s; taxiway up %s\n' "$lab" "$lab" >&2
    printf '  To reset: taxiway down %s; taxiway up %s --prepare-only. Then reset again.\n' "$lab" "$lab" >&2
    printf '  taxiway down ends every process in the lab, your own too. To avoid it, end those named above yourself.\n' >&2
    printf '  taxiway shell is usually closed by now. Do not use --from start --force, which it advises:' >&2
    printf ' that starts the city beside what still runs.\n' >&2
}

# gascity_rig_path <name> prints the registered path of a rig, if any.
gascity_rig_path() {
    (cd "$GASCITY_CITY_DIR" && timeout 30 gc rig list --json 2>/dev/null) \
        | jq -r --arg name "$1" '(.rigs // .)[]? | select(.name == $name) | .path // empty' 2>/dev/null \
        | head -n 1
}

# gascity_ensure_rig registers the workspace repository as a rig (idempotent).
gascity_ensure_rig() {
    local root name existing
    root="$(gascity_rig_root)"
    name="$(gascity_rig_name)" || return 1
    [[ -d "$root/.git" ]] || { echo "ERROR: workspace repository not found at $root" >&2; return 1; }
    existing="$(gascity_rig_path "$name")"
    if [[ -n "$existing" ]]; then
        if [[ "$(cd "$existing" 2>/dev/null && pwd -P)" != "$(cd "$root" && pwd -P)" ]]; then
            echo "ERROR: rig '$name' already exists at '$existing', not '$root'" >&2
            return 1
        fi
        echo "Rig '$name' already registered — skipping 'gc rig add'"
        return 0
    fi
    echo "Adding rig '$name' from $root"
    (cd "$GASCITY_CITY_DIR" && gc rig add "$root" --name "$name")
}

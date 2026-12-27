#!/usr/bin/env bash
# tests/scripts/agents/test_codex_server.sh - Codex background server tests: the stop
# hook ends it, and a pinned release also applies to it.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"

pass=0
fail=0
_assert() {
    local name="$1"
    shift
    if "$@"; then
        echo "  PASS: $name"
        ((pass++)) || true
    else
        echo "  FAIL: $name"
        [[ ! -f "$tmp/out" ]] || sed 's/^/        /' "$tmp/out" "$tmp/calls"
        ((fail++)) || true
    fi
}

tmp="$(mktemp -d)"
processes=()
cleanup() {
    ((${#processes[@]} == 0)) || kill -KILL "${processes[@]}" 2>/dev/null || true
    rm -rf "$tmp"
}
trap cleanup EXIT
unset CODEX_HOME
fake_bin="$tmp/bin"
home="$tmp/home"
state="$home/.codex/app-server-daemon"
copy="$home/.codex/packages/app-server-daemon/current/bin"
mkdir -p "$fake_bin"
# The hooks act only in a lab: run a copy whose lab is this directory.
lab="$tmp/lab"
mkdir -p "$lab"
cp -R "$REPO_ROOT/agents" "$REPO_ROOT/infra" "$REPO_ROOT/orchestrators" "$lab/"
sed -i.bak "s#== /lab/infra/commands#== $lab/infra/commands#" "$lab/infra/commands/steps.sh"
scripts="$lab"

cat > "$fake_bin/codex" <<'SH'
#!/usr/bin/env bash
case "$*" in
    --version) echo "codex-cli 2.0.0" ;;
    "app-server daemon update --help") echo "${FAKE_UPDATE_HELP---from-cli}" ;;
    "app-server daemon update"*) echo "$*" >> "$CALLS"; exit "${FAKE_UPDATE_STATUS:-0}" ;;
    *) echo "$*" >> "$CALLS"; exit "${FAKE_STOP_STATUS:-0}" ;;
esac
SH
# The guest has coreutils' timeout; hosts such as macOS do not. The first command can
# be made to run out of time.
cat > "$fake_bin/timeout" <<'SH'
#!/usr/bin/env bash
shift
"$@" || exit
[[ -z "${FAKE_FIRST_TIMEOUT:-}" || "$(wc -l < "$CALLS")" -gt 1 ]] || exit 124
SH
printf '#!/usr/bin/env bash\n[[ "$1" != list-panes ]]\n' > "$fake_bin/tmux"
chmod +x "$fake_bin/"*

fresh_home() {
    rm -rf "$home"
    mkdir -p "$state"
}
server() {
    : > "$tmp/calls"
    env PATH="$fake_bin:$PATH" HOME="$home" CALLS="$tmp/calls" "$@" > "$tmp/out" 2>&1
}
stop_hook() { server "$@" bash "$scripts/orchestrators/codex/stop.sh"; }
policy() { server bash -c 'set -euo pipefail; source "$1/infra/commands/steps.sh"; source "$1/agents/codex/server.sh"; codex_server_version_policy "$2"' _ "$scripts" "$1"; }
refused() { ! "$@"; }
calls() { [[ "$(cat "$tmp/calls")" == "$1" ]]; }
says() { grep -q "$1" "$tmp/out"; }
setting() { [[ "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("updater", {}).get("autoUpdateEnabled"))' "$state/settings.json")" == "$1" ]]; }

daemon_stop="app-server daemon stop"

echo "=== Stop hook ==="
fresh_home
_assert "the hook succeeds without a background server" stop_hook env
_assert "nothing is asked of Codex then" calls ""
echo '{}' > "$state/daemon.pid"
_assert "the hook stops a background server" stop_hook env
_assert "through Codex's own command, once" calls "$daemon_stop"
_assert "the hook ends a task that goes on" stop_hook env FAKE_FIRST_TIMEOUT=1
_assert "with a second request" calls "$daemon_stop"$'\n'"$daemon_stop"
_assert "and says so" says "A task is still running"
_assert "the hook fails when the server cannot be stopped" refused stop_hook env FAKE_STOP_STATUS=1
_assert "with the reason" says "ERROR: could not stop the Codex background server"
_assert "and the way out" says "taxiway down <lab>; taxiway up <lab>"
_assert "a failure of a named lab" refused stop_hook env TAXIWAY_LAB=my-lab FAKE_STOP_STATUS=1
_assert "names it in the way out" says "taxiway down my-lab; taxiway up my-lab"
sleep 0 &
gone=$!
wait "$gone"
echo "{\"pid\": $gone}" > "$state/daemon.pid"
_assert "the hook accepts the record of a server that is gone" stop_hook env FAKE_STOP_STATUS=1
_assert "and asks nothing of Codex" calls ""

if [[ -r /proc/sys/kernel/random/boot_id ]]; then
    # record <tick offset> [file]: starts a process and records it as Codex does
    record() {
        setsid sleep 300 &
        updater=$!
        processes+=("$updater")
        until [[ "$(ps -o comm= -p "$updater")" == sleep ]]; do sleep 0.1; done
        python3 - "$updater" "$1" > "$state/${2:-daemon-updater.pid}" <<'PY'
import json, sys
pid = int(sys.argv[1])
ticks = int(open(f"/proc/{pid}/stat").read().rpartition(")")[2].split()[19])
boot = open("/proc/sys/kernel/random/boot_id").read().strip()
print(json.dumps({"pid": pid, "processStartTime": "", "processIdentity": {"bootId": boot, "startTicks": ticks + int(sys.argv[2])}}))
PY
    }
    runs() { [[ "$(ps -o stat= -p "$updater")" == [!Z]* ]]; }
    record 0
    _assert "the hook succeeds with a running updater" stop_hook env
    _assert "and ends it" refused runs
    record 1
    _assert "the hook succeeds with a stale record" stop_hook env
    _assert "and leaves the process that reuses its number" runs
    echo "{\"pid\": $updater, \"processStartTime\": \"\"}" > "$state/daemon-updater.pid"
    _assert "the hook fails when nothing identifies the updater" refused stop_hook env
    _assert "and leaves that process" runs
    printf 'made-up-caf\303' > "$state/daemon-updater.pid"
    _assert "the hook fails when a record cannot be read" refused stop_hook env
    _assert "without showing its content" refused grep -aq made-up "$tmp/out"
    : > "$state/daemon-updater.pid"
    _assert "the hook accepts a record left empty by a start that was ended" stop_hook env
    if ((EUID != 0)); then
        echo '{"pid": 1, "processIdentity": {"bootId": "before", "startTicks": 1}}' > "$state/daemon-updater.pid"
        _assert "the hook accepts a number that a process of another user has" stop_hook env
    fi
    rm "$state/"*.pid
    record 0 daemon.pid
    _assert "the hook stops a recorded server that runs" stop_hook env
    _assert "through Codex" calls "$daemon_stop"
    record 1 daemon.pid
    _assert "the hook accepts a server's number that another process has" stop_hook env FAKE_STOP_STATUS=1
    _assert "and asks nothing of Codex then" calls ""
else
    echo "  SKIP: the updater is identified through /proc, which this host does not have"
fi

echo "=== Outside a lab ==="
fresh_home
echo '{}' > "$state/daemon.pid"
scripts="$REPO_ROOT"
_assert "the hook succeeds" stop_hook env
_assert "and leaves the user's own server alone" calls ""
_assert "a pinned release is accepted" policy 2.0.0
_assert "and leaves the user's own settings alone" test ! -e "$state/settings.json"
scripts="$lab"

echo "=== Pinned release ==="
fresh_home
echo '{"shutdownGraceSeconds": 5}' > "$state/settings.json"
_assert "a pinned release is accepted" policy 2.0.0
_assert "it turns the updater off" setting False
_assert "it keeps the other settings" grep -q shutdownGraceSeconds "$state/settings.json"
_assert "it starts and stops nothing" calls ""
_assert "clearing the pin is accepted" policy latest
_assert "it gives the updater back" setting None

echo '{"updater": {"autoUpdateEnabled": true}}' > "$state/settings.json"
policy 2.0.0
_assert "a pin keeps updates that the user turned on" setting True
echo '{"updater": {"autoUpdateEnabled": false}}' > "$state/settings.json"
policy 2.0.0
policy latest
_assert "clearing a pin keeps updates that the user turned off" setting False

echo '{"updater": null}' > "$state/settings.json"
_assert "a pin accepts empty updater settings" policy 2.0.0
_assert "and turns the updater off" setting False
policy latest
for invalid in '{' '[]' '{"updater": 1}'; do
    echo "$invalid" > "$state/settings.json"
    _assert "a pin refuses the settings $invalid" refused policy 2.0.0
    _assert "with the file to correct" says "^ERROR: could not read the Codex settings"
    _assert "without a pin they are left to Codex" policy latest
done

fresh_home
mkdir -p "$copy"
printf '#!/bin/sh\necho "codex-cli 1.0.0"\n' > "$copy/codex"
chmod +x "$copy/codex"
echo '{}' > "$state/daemon.pid"
_assert "a pin accepts a server at another release" policy 2.0.0
_assert "it stops the server, then moves it to the pinned release" \
    calls "$daemon_stop"$'\n'"app-server daemon update --from-cli --yes"
fails_to_move() { ! FAKE_UPDATE_STATUS=1 policy 2.0.0; }
_assert "a server that cannot be moved is an error" fails_to_move
_assert "with what to do" says "taxiway start"
FAKE_UPDATE_HELP="" policy 2.0.0
_assert "it leaves the copy when this Codex cannot replace it" calls ""
policy latest
_assert "without a pin the server keeps its release" calls ""
_assert "nothing is said of a copy that follows the releases" refused says "daemon update"
policy 2.0.0
mv "$home/.codex/packages/app-server-daemon/current" "$home/.codex/packages/app-server-daemon/local-1"
ln -s local-1 "$home/.codex/packages/app-server-daemon/current"
policy latest
_assert "after a pin that moved the copy, it says how to update it again" says "codex app-server daemon update"
policy latest
_assert "once" refused says "daemon update"
sed -i.bak 's/1\.0\.0/2.0.0/' "$copy/codex"
policy 2.0.0
_assert "a server at the pinned release is left alone" calls ""

echo ""
echo "Results: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]

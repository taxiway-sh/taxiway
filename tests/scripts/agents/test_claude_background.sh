#!/usr/bin/env bash
# tests/scripts/agents/test_claude_background.sh - Claude Code background sessions: the
# stop hook ends them, and only them. With real processes, found through /proc.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"

if [[ ! -r /proc/self/stat ]]; then
    echo "  SKIP: background sessions are found through /proc, which this host does not have"
    exit 0
fi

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
        sed 's/^/        /' "$tmp/out" "$tmp/calls" 2>/dev/null || true
        ((fail++)) || true
    fi
}

tmp="$(mktemp -d)"
started=()
cleanup() {
    ((${#started[@]} == 0)) || kill -KILL "${started[@]}" 2>/dev/null || true
    rm -rf "$tmp"
}
trap cleanup EXIT
unset CLAUDE_CONFIG_DIR
home="$tmp/home"
config="$home/.claude"
# The hooks act only in a lab: run a copy whose lab is this directory.
lab="$tmp/lab"
mkdir -p "$lab" "$tmp/bin"
cp -R "$REPO_ROOT/agents" "$REPO_ROOT/infra" "$REPO_ROOT/orchestrators" "$lab/"
sed -i.bak "s#== /lab/infra/commands#== $lab/infra/commands#" "$lab/infra/commands/steps.sh"

# There is no tmux session here. A supervisor runs one session, which runs a command.
printf '#!/usr/bin/env bash\n[[ "$1" != list-panes ]]\n' > "$tmp/bin/tmux"
cat > "$tmp/bin/claude" <<'SH'
#!/usr/bin/env bash
case "$*" in
    "daemon run")
        setsid "$0" bg-pty-host &
        echo "$!" > "$RECORDS/session"
        wait ;;
    bg-pty-host)
        sleep 300 &
        echo "$!" > "$RECORDS/command"
        wait ;;
    "daemon stop --any")
        echo "$PWD: $*" >> "$RECORDS/calls"
        [[ -z "${FAKE_STUCK:-}" ]] || exit 0
        # As the real one, it answers before the last process ended.
        kill "$(cat "$RECORDS/supervisor")"
        if [[ -n "${FAKE_LATE:-}" ]]; then
            setsid "$0" late-session >/dev/null 2>&1 &
            late=$!
            echo "$late" > "$RECORDS/late"
            read -r _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ _ start _ < "/proc/$late/stat"
            printf '{"workers": {"b": {"pid": %s, "procStart": "%s"}}}\n' "$late" "$start" > "$HOME/.claude/daemon/roster.json"
        fi
        (sleep 1; kill "$(cat "$RECORDS/session")" "$(cat "$RECORDS/command")") >/dev/null 2>&1 & ;;
    late-session) exec sleep 300 ;;
    *) echo "unexpected: $*" >> "$RECORDS/calls"; exit 1 ;;
esac
SH
chmod +x "$tmp/bin/"*

ticks() { python3 -c 'import sys; print(open(f"/proc/{sys.argv[1]}/stat").read().rpartition(")")[2].split()[19])' "$1"; }
# supervise: starts a supervisor and its session, and records them as Claude Code does
supervise() {
    rm -rf "$home"
    mkdir -p "$config/daemon"
    rm -f "$tmp/supervisor" "$tmp/session" "$tmp/command"
    : > "$tmp/calls"
    RECORDS="$tmp" setsid "$tmp/bin/claude" daemon run >/dev/null 2>&1 &
    echo "$!" > "$tmp/supervisor"
    until [[ -s "$tmp/command" ]]; do sleep 0.1; done
    supervisor="$(cat "$tmp/supervisor")"
    session="$(cat "$tmp/session")"
    command="$(cat "$tmp/command")"
    started+=("$supervisor" "$session" "$command")
    printf '{"pid": %s, "procStart": "%s"}\n' "$supervisor" "$(ticks "$supervisor")" > "$config/daemon.lock"
    printf '{"workers": {"a": {"pid": %s, "procStart": "%s"}}}\n' "$session" "$(ticks "$session")" > "$config/daemon/roster.json"
}
stop_hook() {
    env PATH="$tmp/bin:$PATH" HOME="$home" RECORDS="$tmp" "$@" \
        bash "${scripts:-$lab}/orchestrators/claude-code/stop.sh" > "$tmp/out" 2>&1
}
refused() { ! "$@"; }
runs() { local state; state="$(ps -o stat= -p "$1")" && [[ "$state" != Z* ]]; }
none_runs() { ! runs "$supervisor" && ! runs "$session" && ! runs "$command"; }
all_run() { runs "$supervisor" && runs "$session" && runs "$command"; }
calls() { [[ "$(cat "$tmp/calls")" == "$1" ]]; }
says() { grep -q "$1" "$tmp/out"; }

supervise
scripts="$REPO_ROOT" stop_hook env
_assert "outside a lab the user's own sessions are left alone" all_run
_assert "a running supervisor is accepted" stop_hook env
_assert "Claude Code's own command is used, from the home directory" calls "$home: daemon stop --any"
_assert "the hook waits until every process ended" none_runs

supervise
_assert "a command that stops nothing is accepted" stop_hook env FAKE_STUCK=1
_assert "the hook then ends the processes itself" none_runs

supervise
_assert "a session that starts during the stop is accepted" stop_hook env FAKE_LATE=1
started+=("$(cat "$tmp/late")")
_assert "it is ended too" refused runs "$(cat "$tmp/late")"
_assert "and the others" none_runs

supervise
rm "$config/daemon.lock"
_assert "a session without its supervisor is accepted" stop_hook env
_assert "it is ended too" refused runs "$session"
_assert "without asking Claude Code" calls ""

supervise
sleep 300 &
other=$!
started+=("$other")
printf '{"pid": %s, "procStart": "1"}\n' "$other" > "$config/daemon.lock"
printf '{"workers": {}}\n' > "$config/daemon/roster.json"
_assert "a stale record is accepted" stop_hook env
_assert "a process that reuses its number is left alone" runs "$other"
_assert "Claude Code is not asked for anything" calls ""

rm -rf "$home"
mkdir -p "$home"
_assert "nothing to stop is accepted" stop_hook env
_assert "and Claude Code is not started" calls ""

mkdir -p "$config"
echo '{"rvAuth": "made-up", ' > "$config/daemon.lock"
_assert "a record that cannot be read is an error" refused stop_hook env TAXIWAY_LAB=my-lab
_assert "it names the file" says "$config/daemon.lock"
_assert "and the way out" says "taxiway down my-lab; taxiway up my-lab"
_assert "but not its content" refused says made-up
printf '{"rvAuth": "made-up-caf\303' > "$config/daemon.lock"
_assert "a record that is not UTF-8 is an error" refused stop_hook env
_assert "it names the file too" says "$config/daemon.lock"
_assert "and does not show its content" refused grep -aq made-up "$tmp/out"

echo ""
echo "Results: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]

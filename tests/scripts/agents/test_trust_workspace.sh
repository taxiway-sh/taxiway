#!/usr/bin/env bash
# Contract tests for agent workspace-trust hooks.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
CLAUDE_HOOK="$REPO_ROOT/agents/claude-code/trust-workspace.sh"
CODEX_HOOK="$REPO_ROOT/agents/codex/trust-workspace.sh"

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

_assert_hook_runs() {
    local test_name="$1" hook="$2" home="$3" workspace="$4"
    if HOME="$home" TAXIWAY_WORKSPACE_TRUST_PATH="$workspace" bash "$hook" >/dev/null 2>&1; then
        _pass "$test_name"
    else
        _fail "$test_name" "hook failed: $hook"
    fi
}

tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

echo "=== Claude Code workspace trust ==="

claude_empty_home="$tmp_dir/claude-empty-home"
mkdir -p "$claude_empty_home"
_assert_hook_runs "Claude hook creates missing config" \
    "$CLAUDE_HOOK" "$claude_empty_home" "/lab/work"
if jq -e '.projects["/lab/work"].hasTrustDialogAccepted == true' \
    "$claude_empty_home/.claude.json" >/dev/null 2>&1; then
    _pass "Claude hook creates valid trust config"
else
    _fail "Claude hook creates valid trust config"
fi

claude_home="$tmp_dir/claude-home"
claude_workspace="$tmp_dir/work/repo-\"quoted"
mkdir -p "$claude_home" "$claude_workspace"
cat > "$claude_home/.claude.json" <<'EOF'
{
  "theme": "dark",
  "projects": {
    "/existing/project": {
      "allowedTools": ["Read"]
    }
  }
}
EOF

_assert_hook_runs "Claude hook merges trust into existing config" \
    "$CLAUDE_HOOK" "$claude_home" "$claude_workspace"

if jq -e --arg path "$claude_workspace" \
    '.theme == "dark" and .projects["/existing/project"].allowedTools == ["Read"] and .projects[$path].hasTrustDialogAccepted == true' \
    "$claude_home/.claude.json" >/dev/null 2>&1; then
    _pass "Claude hook preserves config and escapes the workspace path"
else
    _fail "Claude hook preserves config and escapes the workspace path"
fi

claude_before="$tmp_dir/claude-before.json"
cp "$claude_home/.claude.json" "$claude_before"
_assert_hook_runs "Claude hook can be run repeatedly" \
    "$CLAUDE_HOOK" "$claude_home" "$claude_workspace"
if cmp -s "$claude_before" "$claude_home/.claude.json"; then
    _pass "Claude hook is idempotent"
else
    _fail "Claude hook is idempotent"
fi
if HOME="$claude_home" TAXIWAY_WORKSPACE_TRUST_PATH="relative/path" \
    bash "$CLAUDE_HOOK" >/dev/null 2>&1; then
    _fail "Claude hook rejects relative paths"
else
    _pass "Claude hook rejects relative paths"
fi

echo ""
echo "=== Claude Code workspace trust while others save the file ==="

# Claude Code's lock is a folder beside the file. These cases wait for it for up
# to 20 s, so they run at the same time.
lock_results="$tmp_dir/lock-results"
python3 - "$CLAUDE_HOOK" "$tmp_dir" >"$lock_results" <<'PY' || true
from concurrent.futures import ThreadPoolExecutor
import fcntl
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time

hook, root = sys.argv[1], Path(sys.argv[2])
started = []
# Runs the hook's program, but another session takes the lock at the moment when
# the hook takes over an abandoned one. The hook renews that lock in place. A hook
# that moved or removed it instead would meet the other session there too, so that
# this case notices such a change.
INTERRUPTED_PYTHON = f"""#!{sys.executable}
import os
import sys

lock = os.environ["HOME"] + "/.claude.json.lock"
utime, rename, rmdir = os.utime, os.rename, os.rmdir


def another_session():
    if os.path.exists(lock):
        rmdir(lock)
    os.mkdir(lock)
    status = os.stat(lock)
    with open(os.environ["HOME"] + "/theirs", "w") as output:
        output.write(f"{{status.st_ino}} {{status.st_mtime_ns}}")


def interrupted_utime(*args, **options):
    another_session()
    utime(*args, **options)


def interrupted_rename(source, target):
    if source != lock:
        return rename(source, target)
    another_session()
    rename(source, target)
    another_session()


def interrupted_rmdir(path):
    if path == lock:
        another_session()
    rmdir(path)


os.utime, os.rename, os.rmdir = interrupted_utime, interrupted_rename, interrupted_rmdir
sys.argv = sys.argv[1:]
exec(compile(sys.stdin.read(), "hook", "exec"), {{"__name__": "__main__"}})
"""
# Written before any thread starts: a process that another thread starts during the
# write inherits the open file, and Linux refuses to run a file that is open for
# writing ("Text file busy").
interrupted_bin = root / "interrupted-bin"
interrupted_bin.mkdir()
(interrupted_bin / "python3").write_text(INTERRUPTED_PYTHON)
(interrupted_bin / "python3").chmod(0o755)


class Home:
    def __init__(self, name, fifo=False):
        self.path = root / f"lock-{name}"
        self.path.mkdir()
        self.config, self.lock = self.path / ".claude.json", self.path / ".claude.json.lock"
        if fifo:  # the script then holds the lock until the test gives it the content
            os.mkfifo(self.config)
        else:
            self.config.write_text('{"theme": "dark"}')

    def start(self, workspace="/lab/work", **variables):
        env = dict(os.environ, HOME=str(self.path), TAXIWAY_WORKSPACE_TRUST_PATH=workspace, **variables)
        process = subprocess.Popen(["bash", hook], env=env, text=True, start_new_session=True,
                                   stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        started.append(process)
        return process

    def held(self):
        try:
            status = self.lock.stat()
            return status.st_ino, status.st_mtime_ns
        except FileNotFoundError:
            return None

    def another_takes_the_lock(self):
        """In one step, so that the script cannot take the lock in between."""
        other = self.path / "other-lock"
        other.mkdir()
        other.rename(self.lock)
        return self.held()

    def give(self, content, seconds=10, before_the_end=None):
        """Gives the script that holds the lock the content of the file. The script
        goes on once it has the whole content, after before_the_end."""
        end = time.monotonic() + seconds
        while True:
            try:
                pipe = os.open(self.config, os.O_WRONLY | os.O_NONBLOCK)
                break
            except OSError:  # nobody reads yet
                assert time.monotonic() < end, "the script does not read the file"
                time.sleep(0.01)
        with os.fdopen(pipe, "w") as output:
            output.write(content)
            if before_the_end:
                before_the_end()

    def left_copies(self):
        return list(self.path.glob(".claude.json.tmp.*"))

    def trusts(self, workspace="/lab/work"):
        return json.loads(self.config.read_text()).get("projects", {}).get(workspace, {}).get("hasTrustDialogAccepted") is True


def until(condition, seconds=10):
    end = time.monotonic() + seconds
    while not condition():
        assert time.monotonic() < end, "timed out"
        time.sleep(0.01)


def finish(process, seconds=30):
    try:
        return process.communicate(timeout=seconds)[1]
    except subprocess.TimeoutExpired:
        raise AssertionError("the script did not end") from None


def waits_for_the_lock():
    home = Home("held")
    home.lock.mkdir()
    process = home.start()
    time.sleep(2)
    assert process.poll() is None and not home.trusts(), "wrote while the lock was held"
    home.config.write_text('{"theme": "light", "saved": "meanwhile"}')
    home.lock.rmdir()
    finish(process)
    assert process.returncode == 0 and home.trusts()
    data = json.loads(home.config.read_text())
    assert data["theme"] == "light" and data["saved"] == "meanwhile", "lost what was saved meanwhile"
    assert not home.lock.exists(), "left the lock behind"


def gives_up_on_a_live_lock():
    home = Home("live")
    home.lock.mkdir()
    inode, before = home.lock.stat().st_ino, home.config.read_bytes()
    process, began = home.start(), time.monotonic()
    while process.poll() is None and time.monotonic() - began < 30:
        os.utime(home.lock)
        time.sleep(0.5)
    message = finish(process, 1)
    assert process.returncode != 0 and str(home.lock) in message, "no error that names the lock"
    assert home.config.read_bytes() == before, "wrote without the lock"
    assert home.lock.stat().st_ino == inode, "removed a lock in use"


def gives_up_on_another_script():
    home = Home("other-script")
    before = home.config.read_bytes()
    with open(f"{home.config}.taxiway.lock", "w") as other:
        fcntl.flock(other, fcntl.LOCK_EX)
        process = home.start()
        message = finish(process)
    assert process.returncode != 0 and other.name in message, "no error that names the lock"
    assert home.config.read_bytes() == before, "wrote without the lock"


def takes_over_an_abandoned_lock():
    home = Home("abandoned")
    home.lock.mkdir()
    processes = [home.start(f"/lab/{name}") for name in ("one", "two", "three")]
    for process in processes:
        finish(process)
    assert all(process.returncode == 0 for process in processes)
    assert all(home.trusts(f"/lab/{name}") for name in ("one", "two", "three")), "an entry is missing"
    assert not [path for path in home.path.iterdir() if path.is_dir()], "left a lock behind"


def leaves_a_lock_that_another_takes_over():
    home = Home("replaced")
    home.lock.mkdir()
    process = home.start()
    time.sleep(10)
    theirs = home.another_takes_the_lock()
    message = finish(process)
    assert process.returncode != 0 and str(home.lock) in message, "did not wait for the new lock"
    assert home.held() == theirs, "touched the lock of another"
    assert not home.trusts(), "wrote without the lock"


def leaves_a_lock_taken_during_the_takeover():
    home = Home("taken-over")
    home.lock.mkdir()
    process = home.start(PATH=f"{interrupted_bin}:{os.environ['PATH']}")
    message = finish(process)
    theirs = home.path / "theirs"
    assert theirs.exists(), f"no takeover: this case proves nothing: {message}"
    assert home.held() == tuple(map(int, theirs.read_text().split())), "touched the lock of another"
    assert process.returncode != 0 and not home.trusts(), "wrote without the lock"


def names_a_lock_that_is_not_a_folder():
    home = Home("file")
    home.lock.write_text("")
    message = finish(home.start())
    assert str(home.lock) in message and "Traceback" not in message, "no clear message"
    assert home.lock.exists() and not home.trusts()


def stops_while_waiting():
    home = Home("stop-waiting")
    home.lock.mkdir()
    process = home.start()
    time.sleep(2)
    assert process.poll() is None, "did not wait"
    os.killpg(process.pid, signal.SIGTERM)
    finish(process, 3)
    assert process.returncode != 0 and not home.trusts()
    assert home.lock.is_dir(), "removed the lock of another"


def releases_the_lock_when_stopped():
    home = Home("stop-holding", fifo=True)
    process = home.start()
    until(home.lock.is_dir)
    os.killpg(process.pid, signal.SIGTERM)
    home.give("{}")
    finish(process, 5)
    until(lambda: not home.lock.exists(), 3)


def leaves_a_lock_taken_while_holding():
    home = Home("taken-while-holding", fifo=True)
    saved = '{"saved": "by the other session"}'
    process = home.start()
    until(home.held)

    # Well within the longest hold: only the look at the lock can stop the script.
    def another_session():
        other = home.path / "other-file"
        other.write_text(saved)
        other.rename(home.config)
        home.another_takes_the_lock()

    home.give("{}", before_the_end=another_session)
    theirs = home.held()
    time.sleep(1)
    assert theirs and home.held() == theirs, "removed the lock of another"
    assert home.config.read_text() == saved, "saved over what the other session saved"
    home.lock.rmdir()
    finish(process)
    data = json.loads(home.config.read_text())
    assert process.returncode == 0 and home.trusts() and data["saved"] == "by the other session"
    assert not home.left_copies(), "left a copy of the file behind"


def starts_again_after_a_long_hold():
    home = Home("long-hold", fifo=True)
    process = home.start()
    until(home.held)
    first = home.held()
    time.sleep(1.3)
    home.give('{"read": "too long ago"}')
    until(lambda: home.held() not in (None, first))
    home.give('{"read": "in time"}')
    finish(process)
    data = json.loads(home.config.read_text())
    assert process.returncode == 0 and home.trusts() and data["read"] == "in time", "wrote after a long hold"
    assert not home.left_copies(), "left a copy of the file behind"
    assert not home.lock.exists(), "left the lock behind"


cases = {
    "waits for Claude Code's lock and keeps what it saved": waits_for_the_lock,
    "fails and changes nothing when the lock stays in use": gives_up_on_a_live_lock,
    "fails when another run of the script never ends": gives_up_on_another_script,
    "takes over an abandoned lock once": takes_over_an_abandoned_lock,
    "leaves a lock that another session takes over": leaves_a_lock_that_another_takes_over,
    "leaves a lock that another session takes during the takeover": leaves_a_lock_taken_during_the_takeover,
    "saves nothing and leaves the lock when another session has taken it": leaves_a_lock_taken_while_holding,
    "names a lock that is not a folder": names_a_lock_that_is_not_a_folder,
    "leaves the lock of another when stopped": stops_while_waiting,
    "releases its lock when stopped": releases_the_lock_when_stopped,
    "reads the file again after holding the lock too long": starts_again_after_a_long_hold,
}
with ThreadPoolExecutor(len(cases)) as pool:
    results = {name: pool.submit(case) for name, case in cases.items()}
for process in started:
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGKILL)
for name, result in results.items():
    error = result.exception()
    print(f"FAIL\t{name}\t{type(error).__name__}: {error}" if error else f"PASS\t{name}\t")
print("END\t\t")
PY
while IFS=$'\t' read -r result name detail; do
    case "$result" in
        PASS) _pass "Claude hook $name" ;;
        FAIL) _fail "Claude hook $name" "$detail" ;;
    esac
done <"$lock_results"
if [[ "$(tail -n 1 "$lock_results")" != END* ]]; then
    _fail "Claude hook lock cases ran to the end"
fi

echo ""
echo "=== Codex workspace trust ==="

codex_empty_home="$tmp_dir/codex-empty-home"
mkdir -p "$codex_empty_home"
_assert_hook_runs "Codex hook creates missing config" \
    "$CODEX_HOOK" "$codex_empty_home" "/lab/work"
if python3 - "$codex_empty_home/.codex/config.toml" <<'PY'
import sys
import tomllib

with open(sys.argv[1], "rb") as config_file:
    config = tomllib.load(config_file)

assert config["projects"]["/lab/work"]["trust_level"] == "trusted"
PY
then
    _pass "Codex hook creates valid trust config"
else
    _fail "Codex hook creates valid trust config"
fi

codex_home="$tmp_dir/codex-home"
codex_workspace="$tmp_dir/work/repo-🚀-\"quoted"
mkdir -p "$codex_home/.codex" "$codex_workspace"
cat > "$codex_home/.codex/config.toml" <<'EOF'
model = "gpt-test"

[projects."/existing/project"]
trust_level = "trusted"
marker = "preserve-me"
EOF
toml_codex_workspace="${codex_workspace//\\/\\\\}"
toml_codex_workspace="${toml_codex_workspace//\"/\\\"}"
printf '\n[projects."%s"]\nmarker = "preserve-target"\n' \
    "$toml_codex_workspace" >> "$codex_home/.codex/config.toml"

_assert_hook_runs "Codex hook merges trust into existing config" \
    "$CODEX_HOOK" "$codex_home" "$codex_workspace"

if python3 - "$codex_home/.codex/config.toml" "$codex_workspace" <<'PY'
import sys
import tomllib

with open(sys.argv[1], "rb") as config_file:
    config = tomllib.load(config_file)

assert config["model"] == "gpt-test"
assert config["projects"]["/existing/project"]["marker"] == "preserve-me"
assert config["projects"][sys.argv[2]]["marker"] == "preserve-target"
assert config["projects"][sys.argv[2]]["trust_level"] == "trusted"
PY
then
    _pass "Codex hook preserves config and escapes the workspace path"
else
    _fail "Codex hook preserves config and escapes the workspace path"
fi

codex_before="$tmp_dir/codex-before.toml"
cp "$codex_home/.codex/config.toml" "$codex_before"
_assert_hook_runs "Codex hook can be run repeatedly" \
    "$CODEX_HOOK" "$codex_home" "$codex_workspace"
if cmp -s "$codex_before" "$codex_home/.codex/config.toml"; then
    _pass "Codex hook is idempotent"
else
    _fail "Codex hook is idempotent"
fi
if HOME="$codex_home" TAXIWAY_WORKSPACE_TRUST_PATH="relative/path" \
    bash "$CODEX_HOOK" >/dev/null 2>&1; then
    _fail "Codex hook rejects relative paths"
else
    _pass "Codex hook rejects relative paths"
fi

if python3 - "$CODEX_HOOK" "$tmp_dir" <<'PY'
import os
from pathlib import Path
import subprocess
import sys
import tomllib

hook, root = sys.argv[1:]
for index, header in enumerate([
    '[projects."/lab/work"] # keep comment',
    "  [ projects . '/lab/work' ]  ",
    '[projects."/lab/\\u0077ork"]',
]):
    config_dir = Path(root) / f"codex-format-{index}" / ".codex"
    config_dir.mkdir(parents=True)
    config = config_dir / "config.toml"
    original = header + '\nnotes = """\n[not_a_table]\ntrust_level = "not_a_setting"\n"""\n"trust_level" = "untrusted"\nmarker = "keep"\n  [other]\nvalue = "keep"\n'
    config.write_text(original)
    env = dict(os.environ, HOME=str(config_dir.parent), TAXIWAY_WORKSPACE_TRUST_PATH="/lab/work")
    subprocess.run(["bash", hook], env=env, check=True)
    result = config.read_text()
    parsed = tomllib.loads(result)
    expected = tomllib.loads(original)
    expected["projects"]["/lab/work"]["trust_level"] = "trusted"
    assert parsed == expected
    assert header in result
    subprocess.run(["bash", hook], env=env, check=True)
    assert config.read_text() == result
    config.write_text("invalid = [")
    failed = subprocess.run(["bash", hook], env=env, capture_output=True)
    assert failed.returncode != 0
    assert config.read_text() == "invalid = ["
PY
then
    _pass "Codex hook preserves alternate TOML headers and is idempotent"
else
    _fail "Codex hook preserves alternate TOML headers and is idempotent"
fi

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]

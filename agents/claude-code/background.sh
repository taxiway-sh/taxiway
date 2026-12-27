#!/usr/bin/env bash
# background.sh — the background sessions of Claude Code. A supervisor outside the
# agent's session runs them: it is there once the user presses the left arrow, or uses
# /bg or `claude --bg`.
#
# Provides: claude_stop_background_sessions
# Needs infra/commands/steps.sh. Outside a lab it does nothing: the sessions would be
# the user's own.

# claude_stop_background_sessions ends the supervisor and its sessions with Claude Code's
# own command. That command answers before all their processes ended, and some releases
# say "stopped" too when they did not: wait for the processes, kill what remains after 10
# seconds, and fail if something is still left.
claude_stop_background_sessions() {
    taxiway_in_lab || return 0
    python3 - "${CLAUDE_CONFIG_DIR:-$HOME/.claude}" <<'PY' || { taxiway_restart_lab_hint; return 1; }
import json
import os
import signal
import subprocess
import sys
import time
from pathlib import Path


def processes():
    """Every process that runs: number -> (start time, parent, words of its command)."""
    found = {}
    for stat in Path("/proc").glob("[0-9]*/stat"):
        try:
            # The command name, in parentheses, may itself hold spaces and parentheses.
            fields = stat.read_text().rpartition(")")[2].split()
            words = (stat.parent / "cmdline").read_bytes().replace(b"\0", b" ").decode(errors="replace").split()
        except OSError:
            continue
        if fields[0] != "Z":
            found[int(stat.parent.name)] = (fields[19], int(fields[1]), words)
    return found


def role(words):
    """Where the command says which part of Claude Code this is, or 0."""
    for at in (1, 2):
        if "claude" in "".join(words[at - 1:at]) and (words[at:at + 2] == ["daemon", "run"] or words[at:at + 1] == ["bg-pty-host"]):
            return at
    return 0


def recorded(config):
    """The records of the supervisor and of its sessions."""
    for name in ("daemon.lock", "daemon/roster.json"):
        path = Path(config, name)
        try:
            content = json.loads(path.read_text())
            entries = [content] if name == "daemon.lock" else list(content["workers"].values())
            yield from [(entry["pid"], entry.get("procStart")) for entry in entries]
        except FileNotFoundError:
            continue
        except (ValueError, KeyError, TypeError, AttributeError, OSError) as error:
            # The error itself may hold what was read, and these files hold secrets.
            sys.exit(f"ERROR: could not read which background sessions of Claude Code run, in {path} (remove this file if none does): {type(error).__name__}")


def running(config):
    """The recorded processes and their descendants, with their start time. A process
    that has only the number of a recorded one is not theirs."""
    current = processes()
    theirs = {pid for pid, start in recorded(config) if pid in current and (current[pid][0] == start or role(current[pid][2]))}
    while more := {pid for pid, (_, parent, _) in current.items() if parent in theirs} - theirs:
        theirs |= more
    return {(pid, current[pid][0]): current[pid][2] for pid in theirs}


known = running(sys.argv[1])
if not known:
    sys.exit()
print("Stopping the background sessions of Claude Code", flush=True)
supervisor = next((words for words in known.values() if "daemon" in words and role(words)), None)
if supervisor:
    # As the supervisor itself was started; what counts is what is left afterwards.
    try:
        subprocess.run([*supervisor[:role(supervisor)], "daemon", "stop", "--any"], cwd=Path.home(),
                       stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, timeout=20)
    except (OSError, subprocess.TimeoutExpired) as error:
        print(f"claude daemon stop: {error}", file=sys.stderr)
for attempt in range(150):
    current = processes()
    left = [pid for pid, start in known if pid in current and current[pid][0] == start]
    if not left:
        # The supervisor may have started another session before it stopped.
        known = running(sys.argv[1])
        if not known:
            sys.exit()
        left = [pid for pid, _ in known]
    if attempt >= 100:
        for pid in left:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
    time.sleep(0.1)
sys.exit(f"ERROR: background sessions of Claude Code did not stop: {' '.join(map(str, sorted(left)))}")
PY
}

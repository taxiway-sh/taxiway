#!/usr/bin/env bash
# Mark a Taxiway-managed workspace as trusted by Claude Code.

set -euo pipefail

workspace_path="${TAXIWAY_WORKSPACE_TRUST_PATH:-}"
if (( $# > 0 )); then
    echo "trust-workspace.sh accepts no arguments; set TAXIWAY_WORKSPACE_TRUST_PATH" >&2
    exit 1
fi
if [[ -z "$workspace_path" || "$workspace_path" != /* ]]; then
    echo "TAXIWAY_WORKSPACE_TRUST_PATH must be an absolute path" >&2
    exit 1
fi
case "$workspace_path" in
    *$'\n'*|*$'\r'*)
        echo "TAXIWAY_WORKSPACE_TRUST_PATH must not contain newlines" >&2
        exit 1
        ;;
esac

python3 - "$HOME/.claude.json" "$workspace_path" <<'PY'
import fcntl
import json
import os
from pathlib import Path
import signal
import sys
import tempfile
import time

config = Path(sys.argv[1])
workspace = sys.argv[2]
own_lock = f"{config}.taxiway.lock"
# Claude Code creates this folder while it reads, changes and saves the file.
claude_lock = f"{config}.lock"
# Seconds. Claude Code saves without the lock after waiting about 1.5 s for it,
# and takes it over after about 10 s without a change.
LONGEST_WAIT = 20
LONGEST_HOLD = 1
ABANDONED_AFTER = 15
STOP_SIGNALS = {signal.SIGHUP, signal.SIGINT, signal.SIGTERM}

deadline = time.monotonic() + LONGEST_WAIT
watched, watched_since = None, 0.0


def wait_for(step, lock):
    while not step():
        if time.monotonic() >= deadline:
            sys.exit(f"trust-workspace.sh: gave up waiting for {lock}; {workspace} is not marked as trusted")
        time.sleep(0.01)


def take_own_lock():
    try:
        fcntl.flock(own_lock_file, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return True
    except BlockingIOError:
        return False


def identity(path):
    try:
        status = os.stat(path, follow_symlinks=False)
    except FileNotFoundError:
        return None
    return status.st_ino, status.st_mtime_ns


def remove_if_abandoned():
    """Removes Claude Code's lock once this script has seen it unchanged for long
    enough. Its age by date is not used: the clock can jump."""
    global watched, watched_since
    current = identity(claude_lock)
    if current is None or current != watched:
        watched, watched_since = current, time.monotonic()
    elif time.monotonic() - watched_since >= ABANDONED_AFTER:
        # Claude Code may take it over at the same moment: move it, then look.
        aside = f"{claude_lock}.taxiway.{os.getpid()}"
        try:
            os.rename(claude_lock, aside)
        except FileNotFoundError:
            return
        if identity(aside) == watched:
            os.rmdir(aside)
        else:
            os.rename(aside, claude_lock)


def add_entry():
    """Adds the entry under Claude Code's lock. False: not done, try again."""
    # A stop waits for the release, some milliseconds later.
    signal.pthread_sigmask(signal.SIG_BLOCK, STOP_SIGNALS)
    try:
        taken = time.monotonic()
        try:
            os.mkdir(claude_lock)
        except FileExistsError:
            remove_if_abandoned()
            return False
        ours = identity(claude_lock)
        try:
            return save_entry(lambda: time.monotonic() - taken < LONGEST_HOLD and identity(claude_lock) == ours)
        finally:
            if identity(claude_lock) == ours:
                os.rmdir(claude_lock)
    finally:
        signal.pthread_sigmask(signal.SIG_UNBLOCK, STOP_SIGNALS)


def save_entry(still_protected):
    data = json.loads(config.read_text(encoding="utf-8")) if config.exists() else {}
    projects = data.get("projects") or {}
    project = projects.get(workspace) or {}
    if project.get("hasTrustDialogAccepted") is True:
        return True
    project["hasTrustDialogAccepted"] = True
    projects[workspace] = project
    data["projects"] = projects
    fd, temporary = tempfile.mkstemp(prefix=config.name + ".tmp.", dir=config.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as output:
            json.dump(data, output, indent=2)
            output.write("\n")
        if not still_protected():
            return False
        os.replace(temporary, config)
        return True
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


config.parent.mkdir(parents=True, exist_ok=True)
# Runs of this script wait for each other on a file that is never replaced, then
# for Claude Code's sessions.
with os.fdopen(os.open(own_lock, os.O_CREAT | os.O_RDWR, 0o600), "w") as own_lock_file:
    wait_for(take_own_lock, own_lock)
    wait_for(add_entry, claude_lock)
PY

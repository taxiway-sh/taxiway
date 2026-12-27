#!/usr/bin/env bash
# server.sh — the background server that Codex shares between its sessions, and the
# updater of that server. Both start their own process session, so closing the agent's
# session leaves them running.
#
# Provides: codex_stop_server, codex_server_version_policy <codex-version>
# Needs infra/commands/steps.sh. Outside a lab both do nothing: the server and its
# settings would be the user's own.

_codex_server_state() { printf '%s/app-server-daemon' "${CODEX_HOME:-$HOME/.codex}"; }

# _codex_server_processes <stop-updater|server-may-run> reads the records that Codex keeps
# of the two processes, with their start time: a process that has only the same number is
# not theirs.
#   stop-updater    ends the updater, which `codex app-server daemon stop` leaves running,
#                   with its group as Codex does; it signals nothing that has no identity
#   server-may-run  succeeds unless the recorded server is gone; what cannot be told is
#                   left to Codex, which makes its own checks
_codex_server_processes() {
    python3 - "$(_codex_server_state)" "$1" <<'PY'
import json
import os
import signal
import sys
import time
from pathlib import Path


def read(path):
    """The record, or None: an empty file is a start under way, or one that was ended."""
    for _ in range(50):
        text = path.read_text()
        if text.strip():
            return json.loads(text)
        time.sleep(0.1)
    return None


def is_running(pid, identity):
    try:
        os.kill(pid, 0)
        if identity is None:
            return True
        stat = Path(f"/proc/{pid}/stat").read_text()
    except (FileNotFoundError, ProcessLookupError, PermissionError):
        # Codex's processes are this user's: another user's only reuses the number.
        return False
    # The command name, in parentheses, may itself hold spaces and parentheses.
    fields = stat.rpartition(")")[2].split()
    boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
    return fields[0] != "Z" and identity == {"bootId": boot, "startTicks": int(fields[19])}


def stop(path):
    record = read(path)
    if record is None:
        return
    pid, identity = record["pid"], record.get("processIdentity")
    if not is_running(pid, identity):
        return
    if identity is None:
        raise RuntimeError(f"nothing proves that process {pid} is the updater")
    try:
        leads = os.getpgid(pid) == pid
    except ProcessLookupError:
        return
    if not leads:
        raise RuntimeError(f"process {pid} does not lead its group")
    for signum in (signal.SIGTERM, signal.SIGKILL):
        try:
            os.killpg(pid, signum)
        except ProcessLookupError:
            return
        for _ in range(50):
            if not is_running(pid, identity):
                return
            time.sleep(0.1)
    raise RuntimeError(f"process {pid} is still running")


def may_run(path):
    try:
        record = read(path)
        return record is not None and is_running(record["pid"], record.get("processIdentity"))
    except FileNotFoundError:
        return False
    except Exception:
        return True


state = Path(sys.argv[1])
if sys.argv[2] == "server-may-run":
    sys.exit(not any(may_run(state / name) for name in ("daemon.pid", "app-server.pid")))
for path in (state / "daemon-updater.pid", state / "app-server-updater.pid"):
    if not path.exists():
        continue
    try:
        stop(path)
    except Exception as error:
        # Other errors may hold what was read.
        reason = error if isinstance(error, RuntimeError) else type(error).__name__
        sys.exit(f"ERROR: could not stop the updater of the Codex background server recorded in {path}: {reason}")
PY
}

# codex_stop_server ends the updater, then the server. It fails if one remains: it would
# go on in a directory that reset deletes.
codex_stop_server() {
    taxiway_in_lab || return 0
    local state status=0
    state="$(_codex_server_state)"
    [[ -n "$(compgen -G "$state/*.pid")" ]] || return 0
    _codex_server_processes stop-updater || { taxiway_restart_lab_hint; return 1; }
    _codex_server_processes server-may-run || return 0
    printf 'Stopping the Codex background server; a running task has 10 seconds to end\n'
    timeout 10 codex app-server daemon stop >/dev/null || status=$?
    if ((status == 124)); then
        # A server that is already stopping ends its tasks at the second request.
        printf 'A task is still running: ending it\n'
        status=0
        timeout 20 codex app-server daemon stop >/dev/null || status=$?
    fi
    ((status == 0)) || {
        printf 'ERROR: could not stop the Codex background server (exit code %s)\n' "$status" >&2
        taxiway_restart_lab_hint
        return 1
    }
}

# codex_server_version_policy <codex-version>
# The server runs from its own copy of Codex, which its updater moves to the latest
# release. With a pinned Codex, turn the updater off and keep that copy at the pinned
# release. A value that the user set is kept. Codex does not update a copy that was moved
# to a release until the user asks for it: say so once the pin is cleared.
codex_server_version_policy() {
    taxiway_in_lab || return 0
    local updates copy current="${CODEX_HOME:-$HOME/.codex}/packages/app-server-daemon/current"
    updates="$(python3 - "$(_codex_server_state)/settings.json" "${CODEX_HOME:-$HOME/.codex}/taxiway-server-updates-off" "${1:-latest}" <<'PY'
import json
import os
import sys
from pathlib import Path

path, ours, version = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
if version == "latest" and not ours.exists():
    sys.exit()
try:
    settings = json.loads(path.read_text()) if path.exists() else {}
    updater = settings["updater"] = settings.get("updater") or {}
    before = updater.get("autoUpdateEnabled")
except (ValueError, AttributeError, TypeError) as error:
    sys.exit(f"ERROR: could not read the Codex settings {path}: {error}")
if version != "latest" and before is None:
    updater["autoUpdateEnabled"] = False
    ours.touch()
elif version == "latest":
    if before is False:
        del updater["autoUpdateEnabled"]
    ours.unlink()
if updater.get("autoUpdateEnabled") != before:
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    temporary = path.with_name("settings.json.taxiway")
    temporary.write_text(json.dumps(settings, indent=2) + "\n")
    os.replace(temporary, path)
if version == "latest":
    print("given back")
elif updater.get("autoUpdateEnabled") is False:
    print("off")
PY
)" || return 1
    if [[ "$updates" == "given back" && "$(readlink "$current")" == *local-* ]]; then
        printf 'The Codex background server stays at its present release. To update it again, run in the lab:\n'
        printf '  codex app-server daemon update\n'
    fi
    [[ "$updates" == off ]] || return 0
    _codex_server_processes stop-updater || { taxiway_restart_lab_hint; return 1; }
    copy="$current/bin/codex"
    [[ -x "$copy" && "$("$copy" --version)" != "$(codex --version)" ]] || return 0
    # Releases before 0.156.0 neither start this server nor use its copy.
    [[ "$(codex app-server daemon update --help 2>/dev/null)" == *--from-cli* ]] || return 0
    codex_stop_server || return 1
    printf 'Moving the Codex background server to the pinned release\n'
    timeout 180 codex app-server daemon update --from-cli --yes >/dev/null || {
        printf 'ERROR: could not move the Codex background server to release %s (exit code %s)\n' "$1" "$?" >&2
        printf '  Retry with: taxiway start %s\n' "${TAXIWAY_LAB:-<lab>}" >&2
        printf '  Or go on without the pin: taxiway install %s --clear-set codex-version\n' "${TAXIWAY_LAB:-<lab>}" >&2
        return 1
    }
}

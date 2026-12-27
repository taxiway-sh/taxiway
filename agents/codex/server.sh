#!/usr/bin/env bash
# server.sh — the background server that Codex shares between its sessions, and the
# updater of that server. Both start their own process session, so closing the agent's
# session leaves them running.
#
# Provides: codex_stop_server, codex_server_version_policy <codex-version>
# Needs infra/commands/steps.sh. Outside a lab both do nothing: the server and its
# settings would be the user's own.

_codex_server_state() { printf '%s/app-server-daemon' "${CODEX_HOME:-$HOME/.codex}"; }

# _codex_stop_server_updater ends the updater, which `codex app-server daemon stop`
# leaves running. Codex records the process with its start time: only a process that
# still matches the record is signaled, with its group as Codex does.
_codex_stop_server_updater() {
    python3 - "$(_codex_server_state)" <<'PY'
import json
import os
import signal
import sys
import time
from pathlib import Path


def is_running(pid, identity):
    try:
        stat = Path(f"/proc/{pid}/stat").read_text()
    except (FileNotFoundError, ProcessLookupError):
        return False
    # The command name, in parentheses, may itself hold spaces and parentheses.
    fields = stat.rpartition(")")[2].split()
    boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
    return fields[0] != "Z" and identity == {"bootId": boot, "startTicks": int(fields[19])}


def stop(path):
    record = json.loads(path.read_text())
    pid, identity = record["pid"], record.get("processIdentity")
    if identity is None and Path(f"/proc/{pid}").exists():
        raise RuntimeError(f"nothing proves that process {pid} is the updater")
    if not is_running(pid, identity):
        return
    if os.getpgid(pid) != pid:
        raise RuntimeError(f"process {pid} does not lead its group")
    for signum in (signal.SIGTERM, signal.SIGKILL):
        os.killpg(pid, signum)
        for _ in range(50):
            if not is_running(pid, identity):
                return
            time.sleep(0.1)
    raise RuntimeError(f"process {pid} is still running")


for name in ("daemon-updater.pid", "app-server-updater.pid"):
    path = Path(sys.argv[1], name)
    if not path.exists():
        continue
    try:
        stop(path)
    except Exception as error:
        sys.exit(f"ERROR: could not stop the updater of the Codex background server recorded in {path}: {error!r}")
PY
}

_codex_server_way_out() {
    printf '  Stop the lab and start it again, then retry: taxiway down %s; taxiway up %s\n' \
        "${TAXIWAY_LAB:-<lab>}" "${TAXIWAY_LAB:-<lab>}" >&2
}

# codex_stop_server ends the updater, then the server. It fails if one remains: it would
# go on in a directory that reset deletes.
codex_stop_server() {
    taxiway_in_lab || return 0
    local state status=0
    state="$(_codex_server_state)"
    [[ -n "$(compgen -G "$state/*.pid")" ]] || return 0
    _codex_stop_server_updater || { _codex_server_way_out; return 1; }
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
        _codex_server_way_out
        return 1
    }
}

# codex_server_version_policy <codex-version>
# The server runs from its own copy of Codex, which its updater moves to the latest
# release. With a pinned Codex, turn the updater off and keep that copy at the pinned
# release. A value that the user set is kept.
codex_server_version_policy() {
    taxiway_in_lab || return 0
    local updates copy
    updates="$(python3 - "$(_codex_server_state)/settings.json" "${CODEX_HOME:-$HOME/.codex}/taxiway-server-updates-off" "${1:-latest}" <<'PY'
import json
import os
import sys
from pathlib import Path

path, ours, version = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
try:
    settings = json.loads(path.read_text()) if path.exists() else {}
except ValueError as error:
    sys.exit(f"ERROR: could not read the Codex settings {path}: {error}")
updater = settings.setdefault("updater", {})
before = updater.get("autoUpdateEnabled")
if version != "latest" and before is None:
    updater["autoUpdateEnabled"] = False
    ours.touch()
elif version == "latest" and ours.exists():
    if before is False:
        del updater["autoUpdateEnabled"]
    ours.unlink()
if updater.get("autoUpdateEnabled") != before:
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    temporary = path.with_name("settings.json.taxiway")
    temporary.write_text(json.dumps(settings, indent=2) + "\n")
    os.replace(temporary, path)
print("off" if updater.get("autoUpdateEnabled") is False else "on")
PY
)" || return 1
    [[ "${1:-latest}" != latest && "$updates" == off ]] || return 0
    _codex_stop_server_updater || { _codex_server_way_out; return 1; }
    copy="${CODEX_HOME:-$HOME/.codex}/packages/app-server-daemon/current/bin/codex"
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

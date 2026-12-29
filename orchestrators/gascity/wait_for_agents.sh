# shellcheck shell=bash
# wait_for_agents.sh — sourced by start.sh.
#
# wait_for_agents <seconds> waits, in the city's directory, until its agents have started.
# The city's own configuration names the permanent agents: its named sessions with mode
# "always", and its agents with min_active_sessions. The start waits for one that is
# being created until the time limit. While another permanent agent is active, one that is
# asleep or has no session gets a quarter of that time, then is only named: it must not
# fail a city whose other agents work. The start does not wait for other agents, for an
# agent that the user suspended, or for one that Gas City holds asleep for a time. Once a
# session was active and none was being created, the start always succeeds in the end:
# after a quarter of the time if a permanent agent is active or none can come, else at the
# limit. The configuration is never printed.
# Returns 3 when the time ran out because the user suspended the city.
wait_for_agents() {
    python3 - "$1" <<'PY'
import datetime
import json
import subprocess
import sys
import time
import tomllib
from collections import Counter

PENDING = ("creating", "start-pending")
CITY_SUSPENDED = 3  # exit code
HOLDS = ("context-churn", "quarantine", "rate_limit")  # early ends, or a usage limit


def gc(*args):
    """Returns the output of a gc command, or None when it failed."""
    try:
        done = subprocess.run(["gc", *args], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, text=True, timeout=30)
    except (OSError, subprocess.SubprocessError, UnicodeError):
        return None
    return done.stdout if done.returncode == 0 else None


def gc_json(*args):
    try:
        return json.loads(gc(*args, "--json") or "null")
    except ValueError:
        return None


def permanent_agents():
    """Counts the sessions that the city keeps running, by (rig, agent).

    Returns None when the configuration cannot be read, or has another shape than expected."""
    def key(entry, name):
        agent = entry.get("dir", ""), entry[name]
        if not all(isinstance(part, str) for part in agent):
            raise TypeError
        return agent
    try:
        config = tomllib.loads(gc("config", "show") or "")
        if not config:
            return None
        named = Counter(key(s, "template") for s in config.get("named_session", []) if s.get("mode") == "always")
        agents = config.get("agent", [])
        # This output leaves out the pack, so agents of two packs can have the same name, such as
        # the dogs of bd and gastown. They cannot be told apart: the highest minimum counts.
        pools = Counter()
        for a in agents:
            if not a.get("suspended"):
                pools[key(a, "name")] = max(pools[key(a, "name")], int(a.get("min_active_sessions", 0)))
        paused = {key(a, "name") for a in agents if a.get("suspended")} - set(pools)
    except (ValueError, TypeError, KeyError, AttributeError, OverflowError):
        return None
    return {agent: count for agent, count in (named | pools).items() if agent not in paused}


def agent_sessions():
    report = gc_json("session", "list")
    if not isinstance(report, dict) or "sessions" not in report:  # an error has no such key
        return None
    sessions = report["sessions"] or []
    if not isinstance(sessions, list) or not all(isinstance(s, dict) for s in sessions):
        return None
    return sessions


def is_agent(qualified_name, agent):
    # The configuration leaves out the pack: "mayor" there is "gastown.mayor" in a session.
    rig, _, name = qualified_name.rpartition("/")
    return rig == agent[0] and (name == agent[1] or name.endswith("." + agent[1]))


def state_of(session):
    return str(session.get("state") or "unknown").lower()


def name_of(session):
    return str(session.get("template") or session.get("session_name") or "?")


def id_of(session):
    return str(session.get("id"))


def described(session):
    return f"{name_of(session)} ({state_of(session)})"


def hold_of(session):
    """Returns why and until when Gas City holds a session asleep, or None."""
    record = gc_json("bd", "show", id_of(session))
    record = record[0] if isinstance(record, list) and record else record
    metadata = record.get("metadata") if isinstance(record, dict) else None
    if not isinstance(metadata, dict):
        return None
    until = str(metadata.get("quarantined_until") or "")
    try:
        if datetime.datetime.fromisoformat(until.replace("Z", "+00:00")) <= datetime.datetime.now(datetime.timezone.utc):
            return None
    except (TypeError, ValueError):
        return None
    reason = metadata.get("sleep_reason")
    return f"{reason}, until {until}" if reason in HOLDS else f"until {until}"


def is_suspended(status, agent):
    try:
        return (any(r.get("name") == agent[0] and r.get("suspended") for r in status.get("rigs") or [])
                or any(is_agent(a.get("qualified_name", ""), agent) and a.get("suspended")
                       for a in status.get("agents") or []))
    except (AttributeError, TypeError):  # no answer, or another shape than expected
        return False


class Wait:
    def __init__(self, hold=hold_of, read_status=lambda: gc_json("status")):
        self.hold = hold
        self.read_status = read_status
        self.status = None
        self.was_active = set()
        self.settled = False  # once, a session was active and none was being created
        self.active, self.coming, self.stopped, self.ended = 0, [], [], []

    def look(self, permanent, sessions):
        """Sorts the permanent agents; permanent is None when it could not be read."""
        now_active = {id_of(s) for s in sessions if state_of(s) == "active"}
        self.created = [described(s) for s in sessions if state_of(s) in PENDING]
        self.settled = self.settled or bool(now_active and not self.created)
        self.was_active |= now_active
        self.any_active = bool(now_active)
        self.known = permanent is not None
        self.expected = self.active = 0  # permanent agents that nobody suspended, and those active now
        # Held asleep by Gas City; being created; not started; active at an earlier look only.
        self.held, self.coming, self.stopped, self.ended = [], [], [], []
        status_was_read = False
        for agent, count in (permanent or {}).items():
            ours = [s for s in sessions if is_agent(name_of(s), agent)]
            count -= sum(state_of(s) == "suspended" for s in ours)
            active = sum(id_of(s) in now_active for s in ours)
            if 0 < count and active < count:
                if self.status is None and not status_was_read:
                    self.status, status_was_read = self.read_status(), True
                if is_suspended(self.status, agent):
                    continue
            if count <= 0:
                continue
            self.expected += count
            self.active += active
            count -= active
            stopped = []
            for s in ours:
                if count <= 0:
                    break
                if id_of(s) in now_active or state_of(s) == "suspended":
                    continue
                hold = None if state_of(s) in PENDING else self.hold(s)
                if hold:
                    self.held.append(f"{name_of(s)} ({hold})")
                elif id_of(s) in self.was_active:
                    self.ended.append(described(s))
                elif state_of(s) in PENDING:
                    self.coming.append(described(s))
                else:
                    stopped.append(described(s))
                    continue
                count -= 1
            if count > 0:
                name = "/".join(part for part in agent if part)
                self.stopped += stopped or [f"{name} (no session)"]

    def starts_anyway(self, long_enough, out_of_time):
        """Once the city was settled, the start succeeds in the end, whatever the last look says.

        While no permanent agent is active and one can still come, the end is the time limit:
        a temporary agent alone may be active for a minute after the start of a running city."""
        can_come = self.coming or self.stopped or self.ended
        return self.settled and (out_of_time or (long_enough and bool(self.active or not can_come)))

    def is_over(self, long_enough, out_of_time):
        """Tells whether the start succeeds after the last look."""
        if self.starts_anyway(long_enough, out_of_time):
            return True
        if not self.known or self.coming or (self.stopped and not long_enough):
            return False
        # An agent that was active and ended, or starts again, is not waited for while
        # another permanent one is active.
        if not self.active and (self.stopped or self.ended):
            return False
        return self.any_active or not self.expected


def main(seconds):
    began = time.monotonic()
    wait, permanent, told = Wait(), None, False
    while True:
        # The sessions first: a configuration that is slow to read must not hide a ready city.
        sessions = agent_sessions()
        permanent = permanent_agents() if permanent is None else permanent
        if sessions is not None:
            wait.look(permanent, sessions)
        elapsed = time.monotonic() - began
        long_enough = elapsed >= seconds / 4
        out_of_time = elapsed >= seconds
        if sessions is None and wait.starts_anyway(long_enough, out_of_time):
            print("Gas City agent sessions were active")
            print("WARN: Gas City did not report its agent sessions at the last check")
            return 0
        if sessions is not None and wait.is_over(long_enough, out_of_time):
            break
        if out_of_time:
            city = gc_json("status")
            if isinstance(city, dict) and city.get("suspended") is True:
                return CITY_SUSPENDED
            print(f"ERROR: timed out after {seconds}s waiting for Gas City agent sessions", file=sys.stderr)
            if sessions is None:
                return "Gas City did not report its agent sessions at the last check"
            if permanent is None:
                return "Gas City did not report its configuration"
            missing = wait.coming + wait.stopped + wait.held + wait.ended
            if not missing:
                return "No agent session is active"
            return "These permanent agents are not active: " + ", ".join(missing)
        missing = wait.coming + wait.stopped + wait.ended
        if long_enough and missing and not told:
            print(f"Still waiting, for up to {seconds}s in all, for these permanent agents: " + ", ".join(missing), flush=True)
            told = True
        time.sleep(3)

    if permanent is None:
        print("WARN: Gas City did not report its configuration: its permanent agents are not known")
    if wait.held:
        print("WARN: Gas City holds these agents asleep for a time, then starts them again: " + ", ".join(wait.held))
    missing = wait.coming + wait.stopped + wait.ended
    if missing:
        print("WARN: these permanent agents are not active: " + ", ".join(missing))
    if not wait.any_active:
        print("WARN: no agent session is active any more" if wait.settled else "There is no permanent agent to wait for")
    elif wait.expected and not wait.active:
        print("WARN: no permanent agent of the city is active")
    else:
        print("Gas City agent sessions are active")
    others = [name for name in wait.created if name not in wait.coming + wait.ended]
    if others:
        print("Still being created, not waited for: " + ", ".join(others))
    return 0


if __name__ == "__main__":
    sys.exit(main(int(sys.argv[1])))
PY
}

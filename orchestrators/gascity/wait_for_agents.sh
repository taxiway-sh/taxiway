# shellcheck shell=bash
# wait_for_agents.sh — sourced by start.sh.
#
# wait_for_agents <seconds> waits, in the city's directory, until its agents have started.
# The city's own configuration names the permanent agents: its named sessions with mode
# "always", and its agents with min_active_sessions. The start waits for one that is
# being created until the time limit. One that is asleep or has no session gets a quarter
# of that time, then is only named: it must not fail a city whose other agents work. The
# start does not wait for other agents, for an agent that the user suspended, or for one
# that Gas City holds asleep for a time. The configuration is never printed.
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
        pools = Counter({key(a, "name"): int(a.get("min_active_sessions", 0)) for a in agents})
        paused = {key(a, "name") for a in agents if a.get("suspended")}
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


class Suspensions:
    """What the user suspended, read once, when an agent is missing."""
    status = None

    def include(self, agent):
        if self.status is None:
            self.status = gc_json("status")
        try:
            return (any(r.get("name") == agent[0] and r.get("suspended") for r in self.status.get("rigs") or [])
                    or any(is_agent(a.get("qualified_name", ""), agent) and a.get("suspended")
                           for a in self.status.get("agents") or []))
        except (AttributeError, TypeError):  # no answer, or another shape than expected
            return False


class Wait:
    def __init__(self, hold=hold_of, is_suspended=None):
        self.hold = hold
        self.is_suspended = is_suspended or Suspensions().include
        self.was_active = set()  # an agent can end normally, and start again, while others start
        self.settled = False     # once, a session was active and none was being created

    def look(self, permanent, sessions):
        """Sorts the permanent agents; permanent is None when it could not be read."""
        states = [state_of(s) for s in sessions]
        self.was_active |= {id_of(s) for s in sessions if state_of(s) == "active"}
        self.settled = self.settled or ("active" in states and not any(state in PENDING for state in states))
        self.known = permanent is not None
        self.created = [described(s) for s in sessions if state_of(s) in PENDING]
        self.active = 0
        self.held, self.coming, self.stopped = [], [], []
        for agent, count in (permanent or {}).items():
            known = [s for s in sessions if is_agent(name_of(s), agent) and state_of(s) != "suspended"]
            count -= sum(is_agent(name_of(s), agent) and state_of(s) == "suspended" for s in sessions)
            started = [s for s in known if id_of(s) in self.was_active]
            self.active += len(started)
            count -= len(started)
            if count <= 0 or self.is_suspended(agent):
                continue
            others = [s for s in known if s not in started]
            coming = [described(s) for s in others if state_of(s) in PENDING]
            holds = [(s, self.hold(s)) for s in others if state_of(s) not in PENDING]
            self.held += [f"{name_of(s)} ({hold})" for s, hold in holds if hold]
            count -= sum(bool(hold) for _, hold in holds)
            if count <= 0:
                continue
            self.coming += coming
            if count > len(coming):
                name = "/".join(part for part in agent if part)
                self.stopped += [described(s) for s, hold in holds if not hold] or [f"{name} (no session)"]

    def has_waited(self, long_enough):
        """Once the city was settled, the start always succeeds in the end."""
        return long_enough and self.settled

    def is_over(self, long_enough):
        """Tells whether the start succeeds after the last look."""
        if self.has_waited(long_enough):
            return True
        if not self.known or self.coming:
            return False
        if self.stopped:
            return bool(long_enough and self.was_active)
        return bool(self.was_active or not self.held)


def main(seconds):
    began = time.monotonic()
    wait, permanent, sessions = Wait(), None, None
    while True:
        permanent = permanent_agents() if permanent is None else permanent
        sessions = agent_sessions()
        if sessions is not None:
            wait.look(permanent, sessions)
        elapsed = time.monotonic() - began
        long_enough = elapsed >= seconds / 4
        if sessions is None and wait.has_waited(long_enough):
            print("Gas City agent sessions were active")
            print("WARN: Gas City did not report its agent sessions at the last check")
            return 0
        if sessions is not None and wait.is_over(long_enough):
            break
        if elapsed >= seconds:
            print(f"ERROR: timed out after {seconds}s waiting for Gas City agent sessions", file=sys.stderr)
            if sessions is None:
                return "Gas City did not report its agent sessions at the last check"
            if permanent is None:
                return "Gas City did not report its configuration"
            missing = wait.coming + wait.stopped + wait.held
            return "These permanent agents are not active: " + ", ".join(missing)
        time.sleep(3)

    if permanent is None:
        print("WARN: Gas City did not report its configuration: its permanent agents are not known")
    if wait.held:
        print("WARN: Gas City holds these agents asleep for a time, then starts them again: " + ", ".join(wait.held))
    if wait.coming or wait.stopped:
        print("WARN: these permanent agents are not active: " + ", ".join(wait.coming + wait.stopped))
    if permanent and not wait.active and (wait.held or wait.coming or wait.stopped):
        print("WARN: no permanent agent of the city is active")
    elif wait.was_active:
        print("Gas City agent sessions are active")
    else:
        print("The city has no permanent agent to wait for")
    others = [name for name in wait.created if name not in wait.coming]
    if others:
        print("Still being created, not waited for: " + ", ".join(others))
    return 0


if __name__ == "__main__":
    sys.exit(main(int(sys.argv[1])))
PY
}

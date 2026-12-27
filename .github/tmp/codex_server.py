"""codex_server.py <codex-version>

Codex's background server in a real Docker lab: `reset` ends it and its updater, also
during a task, and nothing else; the agent then works in the new workspace, with the
dashboard and "Run in background"; a pinned release also applies to the server.
Exit 0: all as expected. 1: something is not. 3: not checked.
No account and no provider: the login is made up, and every provider's address is
one where nothing listens. A task runs on because the gateway is paused.
"""
import json
import os
import pathlib
import re
import subprocess
import sys
import time

VERSION = sys.argv[1]
LAB = "server"
NOWHERE = "http://127.0.0.1:9"  # in the gateway's own container
SECRETS = re.compile(r"(sk-|KEY=|TOKEN=|made-up-)[^\s'\"]*")


def show(text):
    print(SECRETS.sub("[hidden]", text), flush=True)


def not_checked(why):
    show(f"STOP  {why}")
    sys.exit(3)


def run(*argv, limit=300, check=True):
    done = subprocess.run(argv, stdin=subprocess.DEVNULL, text=True, capture_output=True, timeout=limit)
    if check and done.returncode:
        show(done.stdout[-4000:] + done.stderr[-4000:])
        not_checked(f"{' '.join(argv[:4])}: exit code {done.returncode}")
    return done


def lab(script, check=True):
    done = run("docker", "exec", "-u", "taxiway", "-e", "HOME=/home/taxiway", f"taxiway-{LAB}", "bash", "-lc", script, check=check)
    return done.stdout + done.stderr


def without_provider():
    """What configureE2ELiteLLMModelCatalog does, with an address that answers nothing."""
    gateway = pathlib.Path(os.environ["TAXIWAY_RUNTIME_DIR"], "infra/gateway/litellm")
    lines = []
    for line in (gateway / "models.yaml").read_text().splitlines():
        lines.append(line)
        if line == "    provider: chatgpt":
            lines.append(f"    api_base: {NOWHERE}/backend-api/codex")
        elif line.startswith("    provider: "):
            lines += [f"    api_base: {NOWHERE}", "    api_key: made-up-key"]
    text = "\n".join(lines) + "\n"
    if text.count("    provider: ") != text.count("    api_base: ") or "chatgpt" not in text:
        not_checked("the model catalog does not have the expected form")
    (gateway / "models.yaml").write_text(text)
    # The gateway's ChatGPT adapter takes its address from this variable only.
    with (gateway / "callbacks/codex_session_mapper.py").open("a") as mapper:
        mapper.write(f"\nimport os\nos.environ['CHATGPT_API_BASE'] = '{NOWHERE}/backend-api/codex'\n")
    login = pathlib.Path.home() / ".codex/auth.json"
    login.parent.mkdir(mode=0o700, exist_ok=True)
    with login.open("x") as file:  # fails if there is one
        json.dump({"access_token": "made-up-access", "refresh_token": "made-up-refresh", "id_token": "made-up-id",
                   "account_id": "made-up-account", "expires_at": 32503680000}, file)
    login.chmod(0o600)
    run("taxiway", "credentials", "codex")  # converts that file for the gateway, offline


def up(version=VERSION):
    run("taxiway", "up", LAB, "--driver", "docker", "--type", "codex", "--skip-auth-check",
        "--set", f"codex-version={version}", "--repo", "https://github.com/taxiway-sh/e2e-fixture.git", limit=1800)
    lab("sleep 20")


FAILED = []


def judge(what, ok, details=""):
    show(f"{'PASS' if ok else 'FAIL'}  codex {VERSION}: {what}")
    if not ok:
        FAILED.append(what)
        show(details)


def processes():
    return lab(r"""
for p in /proc/[0-9]*; do
  pid=${p#/proc/}; [ "$pid" != $$ ] || continue
  line="$(ps -o pid=,ppid=,sid=,etimes=,stat=,args= -p "$pid" 2>/dev/null)" || continue
  printf '%s  [cwd %s]\n' "$line" "$(readlink "$p/cwd" 2>/dev/null)"
done | grep -v ' ps -o ' | cut -c1-300""", check=False)


def server():
    return lab("pgrep -af '[c]odex app-server.*managed-daemon' || true", check=False).strip()


def updater():
    return lab("pgrep -af '[p]id-update-loop' || true", check=False).strip()


def screen():
    return "\n".join(line for line in lab("tmux capture-pane -p -t codex", check=False).splitlines() if line.strip())


def keys(*names):
    lab(f"tmux send-keys -t codex {' '.join(names)}; sleep 3")


def works(when):
    """At its prompt, without a message about the server, and running a command that needs no model."""
    before = screen()
    judge(f"{when}: the agent is at its prompt", "Ask Codex" in before and "background server" not in before, before)
    lab("tmux send-keys -t codex -l '!pwd; ls -A | head -3; echo ran-$((40+2))'; sleep 1; tmux send-keys -t codex Enter; sleep 10")
    after = screen()
    judge(f"{when}: it runs a command in the workspace", "ran-42" in after and "/lab/work/e2e-fixture" in after, after)
    show(f"SEEN  {when}: server [{server()}] updater [{updater()}]")


def reset(when, slowest=30):
    # A process of the user, whose command line also names Codex.
    lab("cd /home/taxiway; setsid bash -c 'exec -a my-codex-app-server-notes sleep 900' >/dev/null 2>&1 &")
    started = time.monotonic()
    done = run("taxiway", "reset", LAB, "--driver", "docker", "--yes", check=False)
    took = time.monotonic() - started
    show(f"SEEN  {when}: reset takes {took:.1f} s\n{done.stdout[-1500:]}{done.stderr[-1500:]}")
    judge(f"{when}: reset succeeds", done.returncode == 0)
    judge(f"{when}: reset takes less than {slowest} s", took < slowest)
    left = processes()
    codex = [line for line in left.splitlines() if "codex" in line and "my-codex-app-server-notes" not in line]
    # Codex 0.160.0 downloads its plugins in the background; this has its own line.
    plugins = [line for line in codex if "openai/plugins.git" in line]
    codex = [line for line in codex if line not in plugins]
    show(f"SEEN  {when}: {len(plugins)} processes left of a download of Codex's plugins")
    judge(f"{when}: no Codex process is left", not codex, left)
    judge(f"{when}: no process is left in a deleted directory", "(deleted)" not in left, left)
    judge(f"{when}: the user's own process is left", "my-codex-app-server-notes" in left, left)
    lab("pkill -f '^my-codex-app-server-notes' || true", check=False)
    return done.stdout + done.stderr


def gateway(action):
    run("docker", action, "taxiway-proxy")


def start_a_task():
    """The gateway is paused, so the request neither ends nor fails."""
    gateway("pause")
    lab("tmux send-keys -t codex -l 'say hello'; sleep 1; tmux send-keys -t codex Enter; sleep 5")
    if "esc to interrupt" not in screen():
        show(screen())
        gateway("unpause")
        not_checked("no task is running")


def features():
    """What the server gives: the dashboard, and "Run in background" on Ctrl+C."""
    keys("Left")
    seen = screen()
    show(f"--- the dashboard key\n{seen}")
    judge("the agents dashboard is not refused", "Shared agents unavailable" not in seen)
    run("taxiway", "start", LAB, "--driver", "docker")  # back to a plain prompt
    lab("sleep 20")
    start_a_task()
    keys("C-c")
    seen = screen()
    show(f"--- Ctrl+C during a task\n{seen}")
    judge('"Run in background" is offered', "Run in background" in seen)
    keys("Escape")


def reset_during_a_command():
    """A command typed in the agent, still running in the workspace: one in front, one behind."""
    lab("tmux send-keys -t codex -l '!sleep 612 & sleep 611; echo done'; sleep 1; tmux send-keys -t codex Enter; sleep 5")
    before = processes()
    show("--- while the command runs\n" + before)
    if "sleep 611" not in before or "sleep 612" not in before:
        show(screen())
        not_checked("the command does not run")
    reset("reset during a command", 45)
    left = processes()
    for number, where in (("611", "in front"), ("612", "in the background")):
        judge(f"reset during a command: the one {where} is ended", f"sleep {number}" not in left, left)
    lab("pkill -f '^sleep 61[12]' || true", check=False)


def server_release():
    said = lab("codex app-server daemon version", check=False)
    show(f"SEEN  codex --version: {lab('codex --version').strip()}; server: {said.strip()}")
    return said


def main():
    pinned = VERSION != "latest"
    automatic = VERSION != "0.156.0"  # it knows the server, but starts it only on demand
    without_provider()
    up()
    works("after up")
    reset_during_a_command()
    up()
    works("after a reset during a command, and up")
    judge("after up: the server is there if this release starts it", bool(server()) == automatic, processes())
    if automatic:
        judge("after up: the updater runs only without a pin", bool(updater()) != pinned, processes())
    reset("reset")
    up()
    works("after reset and up")
    if automatic:
        features()  # leaves a task running
        said = reset("reset during a task", 45)
        judge("reset during a task: it says that a task is ended", "A task is still running" in said, said)
        gateway("unpause")
        up()
        works("after a reset during a task, and up")

    show("=== a server and an updater from before the fix")
    lab("codex app-server daemon stop; rm -f ~/.codex/app-server-daemon/settings.json ~/.codex/taxiway-server-updates-off; "
        "cd /lab/work/e2e-fixture && codex app-server daemon start; sleep 3")
    if not server() or not updater():
        show(processes())
        not_checked("the server and its updater did not start by hand")
    reset("lab from before the fix")
    up()
    works("lab from before the fix, after reset and up")

    if VERSION == "0.160.0":
        show("=== another pinned release")
        run("taxiway", "install", LAB, "--driver", "docker", "--set", "codex-version=0.180.0", limit=900)
        up("0.180.0")
        works("after a change of release")
        judge("after a change of release: the server runs the new one", '"appServerVersion":"0.180.0"' in server_release().replace(" ", ""))
        judge("after a change of release: no updater", not updater(), processes())
    sys.exit(1 if FAILED else 0)


main()

# Gas City

The `gascity` adapter provisions
[Gas City](https://github.com/gastownhall/gascity), the orchestration toolkit
that runs Gas Town-style agent cities, with a workspace shell. The adapter provisions Claude Code as the agent CLI inside the lab.

## Quick Start

```bash
taxiway up mylab --type gascity --repo https://github.com/org/repo
taxiway shell mylab
```

Workspace repository access is resolved by Git on the host before the lab uses a
local bare mirror. Every Gas City agent runs Claude Code through the per-lab
LiteLLM endpoint generated during `taxiway up`. Run `taxiway observe up`
separately when you also want Langfuse traces.

## Lab Layout

| Path | Contents |
|---|---|
| `/lab/work/gc` | The city (`city.toml`, `pack.toml`, `.gc/` runtime, agent directories under `.gc/agents/`) |
| `/lab/work/<repo>` | The workspace repository, registered as a rig named after the repository |
| `/lab/work/gc/taxiway.toml` | Taxiway-managed config fragment, included from `city.toml` |

During the workspace phase, Taxiway clones the repository, creates the city
when it is missing and registers the repository as a rig:

```bash
gc init /lab/work/gc --template <template> --default-provider claude \
  --providers claude --yes --no-start --skip-provider-readiness
gc rig add /lab/work/<repo> --name <repo>
```

Both steps are idempotent: an existing city keeps its configuration (the
`template` setting only applies to a new city) and a registered rig is reused.
A rig with the same name but another path fails explicitly. Gas City rigs are
whole repositories, so `--repo-path` is ignored with a warning. Without
`--repo`, the start phase creates the city without a rig.

`gc init` fetches the selected template's pack from GitHub, pinned by commit, so
the lab needs network access to GitHub when the city is created.

### The Commit in Your Repository

Gas City keeps the task store of a rig in the repository itself, under `.beads/`.
`gc rig add` therefore leaves one local commit in the lab's clone, `/lab/work/<repo>`:
`bd init: initialize beads issue tracking`. Uncommitted changes to `.gitignore` and to
files under `.beads/` follow. This is expected.

A push from this checkout stays in the
[lab's own copy](../reference/concepts.md#workspace-repositories) of your repository,
but takes Gas City's commit with it, whether you or an agent runs it. To push a change
of your own without that commit, start another worktree from the branch that the lab
works on, the one of `--repo-ref` or the default one:

```bash
cd /lab/work/<repo>
git fetch origin
git worktree add --no-track -b my-change /lab/work/my-change '@{upstream}'
cd /lab/work/my-change
# edit and commit, then:
git push origin my-change
```

If `--repo-ref` is a tag, there is no such branch: give the tag instead of
`'@{upstream}'`. Polecats see your change once `git push origin HEAD:<branch>`, from a
worktree started from `origin/<branch>`, has put it in the branch that they start from:
the repository's default branch, or the target set on their task.

Do not remove the commit with `git reset --hard`: that also deletes files under
`.beads/` that Gas City uses.

## Gateway Routing

Taxiway edits only two keys of Gas City's own `city.toml`: one
`include = ["taxiway.toml"]` entry and the `effort` key of the Claude
provider's `option_defaults` (Gas City reads provider option defaults only from
`city.toml`). It writes `city.toml` atomically, keeps its permissions and every
other setting, and refuses an include list it cannot extend safely. On every
`taxiway start`, it also rewrites the private (`0600`) `taxiway.toml` fragment:

- `[upstreams.taxiway-litellm]` points `ANTHROPIC_BASE_URL` at the lab gateway
  and sends the gateway key in `ANTHROPIC_CUSTOM_HEADERS`;
- `[agent_defaults] upstream = "taxiway-litellm"` selects it for every agent;
- `[providers.claude]` passes `--model <model>` and the managed Claude settings
  (tool search, connector import, model aliases, the gateway model list and the
  pinned-version update policy).

The fragment references the key as `$TAXIWAY_LITELLM_API_KEY`; Gas City expands
it from the supervisor environment when it launches a session, so the key is not
written into city configuration (see [Gateway key exposure](#gateway-key-exposure)
for where it does appear). Rewriting the whole fragment keeps restarts
idempotent and applies to every session Gas City creates later, including
restarts (`gc session reset`) and new sessions (`gc session new`).

In `auth_mode=api-key`, the upstream also renders the gateway key as the native
`ANTHROPIC_AUTH_TOKEN` credential. Subscription mode omits it, clears any
inherited token before the supervisor starts, and uses the saved native OAuth
login, as with the other Claude Code adapters.

## Supervisor and Startup

`taxiway start` stops a running city and the machine-wide Gas City supervisor,
then starts them again with Gas City's official method for the lab's
environment type (`TAXIWAY_GUEST_KIND`), so the supervisor carries the current
lab environment and fragment. When a Docker lab stopped without `gc stop`, for
example with its host, or when `gc stop` failed, the city is still registered and
the new supervisor starts it by itself: start waits for it (300 seconds at most)
before `gc start`.

Unless the city is [suspended](#pause-the-city), start then waits for the
permanent agents of the city: the named sessions with `mode = "always"` in its
configuration, and the agents with `min_active_sessions`. It does not wait for
suspended agents, including those suspended with `gc session suspend`, or for
temporary ones such as Gas Town's dogs; it names the temporary ones still being
created.

| Permanent agent | What the start does |
|---|---|
| Being created | Waits, for up to 240 seconds by default, then fails and names it, with the exception below |
| Asleep, or without a session | Waits for 60 seconds, then names it and succeeds if another permanent agent is active; otherwise waits for up to 240 seconds |
| Active earlier in the wait, then ended or starting again | Does not wait for it if another permanent agent is active; otherwise waits for up to 240 seconds |
| Held asleep by Gas City | Names it, with the time when the hold ends, and succeeds if another agent is active |

Gas City holds an agent for about 5 minutes after early ends, or about 30 minutes
after a usage limit. An agent can also ask for a hold with `gc runtime heartbeat`:
if it is asleep, Gas City starts it again only after that time, unless it has
assigned work.

Gas City can also pause a temporary agent for about 5 minutes when its start is
interrupted about five times in a row, for example by repeated `taxiway start`.
It then starts the agent by itself: wait until the agent has been active for a
minute before you run `taxiway start` again.

When no agent of the city is active, the start fails after 240 seconds, unless
the city has no permanent agent to wait for: run `taxiway up` again after the
hold. There is one exception: when an agent was active and none was being created
at one of the looks of the start, the start succeeds in the end. It names the
agents that are missing, or says that Gas City no longer lists its sessions. The
start then ends after 60 seconds if a permanent agent is active, or after 240
seconds if none is and one can still start. After the first 60 seconds, a line
names the agents that the start still waits for.

A city with no permanent agent to wait for starts at once. The start then says
why: the city's configuration has none, or all are suspended.

It then opens the `gascity` tmux session used by `taxiway shell` and
`taxiway record`.

| Lab | Guest | Supervisor |
|---|---|---|
| Docker | `container` | `gc supervisor start` runs the canonical `gc supervisor run` loop detached, as Gas City's own container images run it under an init; then `gc start` registers the city. No service unit is installed. |
| Lima | `vm` | `gc start` installs, enables and starts Gas City's systemd user unit. |

In a Docker lab the detached supervisor inherits the start environment, and
Docker's init (PID 1) reaps the processes the city leaves behind. The
container has no systemd user manager, so Gas City never installs a unit
there; `gc start` still prints that a per-user systemd instance is not
available, which is expected in a container guest (start says so just before).
If a running supervisor does not stop after one bounded retry, start fails
with the stop error instead of reusing it, in both environments. A Lima unit only receives allow-listed variables: Taxiway sets
`GC_SUPERVISOR_ENV="TAXIWAY_LITELLM_API_KEY TAXIWAY_LITELLM_BASE_URL"` during
`gc start` so the fragment references resolve. The per-environment runtime
contract is tracked in #179.

### Gateway key exposure

On a Lima lab, Gas City writes its supervisor environment into
the enabled user unit `~/.local/share/systemd/user/gascity-supervisor.service`
(mode `0600`). The unit stores `TAXIWAY_LITELLM_API_KEY`,
`TAXIWAY_LITELLM_BASE_URL` and every `ANTHROPIC_*` variable of the start
environment, including `ANTHROPIC_AUTH_TOKEN` (the gateway key) in
`auth_mode=api-key` and the `ANTHROPIC_DEFAULT_*_MODEL` aliases. The unit
persists across `taxiway reset` until the lab is removed. Docker labs have no
such unit.

On every driver, Gas City starts each session with `tmux new-session -e
NAME=value`, so the session environment, including the gateway key header and
token, briefly appears in the guest's process arguments. Keeping the gateway key
in a single guest location is tracked in #180.

Agent sessions run on the city's own tmux socket (`tmux -L gc`), with names
such as `gastown__mayor`, `gastown__deacon` and `<rig>--gastown__witness`.

## Workspace Trust and Onboarding

Gas City launches `claude --dangerously-skip-permissions --settings
/lab/work/gc/.gc/settings.json`; that settings file already skips the bypass
warning. Taxiway trusts the city root and the rig in `~/.claude.json`, which
covers every agent directory under `.gc/agents/` and the rig, including
directories created later. It takes Claude Code's own lock on that file, so that
sessions saving it at the same time keep the entries. On a very busy machine,
Claude Code can still save without its lock and remove the entries. If Taxiway
cannot have the lock within 20 seconds for one of the two, the start fails.

Gas City does not dismiss Claude Code's first-run screens. Complete the native
onboarding once (or copy an existing login, see
[Claude Code](claude-code.md)) before relying on agents.

## Settings

The adapter exposes these settings through `--set`:

| Setting | Description | Default |
|---|---|---|
| `version` | Exact Gas City release, verified against its published checksums | `1.5.3`, except in a [lab that holds data](#dolt-and-existing-data) |
| `beads-version` | [Beads](https://github.com/gastownhall/beads) (`bd`) release override | Selected from the compatibility matrix (`1.3.2`); a [lab that holds data](#dolt-and-existing-data) keeps its own when the default would change Dolt |
| `dolt-version` | [Dolt](https://github.com/dolthub/dolt) release override | Selected from the compatibility matrix (`2.6.0`), except in a [lab that holds data](#dolt-and-existing-data) |
| `template` | Template for a new city: `gastown` or `minimal` (both define always-on sessions, which start waits for) | `gastown` |
| `claude-code-version` | Claude Code CLI release used by Gas City agents: `latest` or an exact release; distinct from `version` | `latest` |
| `model` | Claude Code model name passed with `--model` to every agent through LiteLLM | `claude-opus-5-5` |
| `effort` | Claude Code effort passed with `--effort` to every agent: `low`, `medium`, `high`, `xhigh`, or `max` | `max` (Gas City's default) |
| `tool-search` | Load MCP tool definitions on demand: `true`, `false`, `auto`, or `auto:N` | `true` |
| `claudeai-mcp-servers` | Import Claude.ai connectors: `true` or `false` | `false` |

Releases are exact, so a lab is reproducible: `latest` is not accepted for
`version`. Unsupported `template` or `effort` values fail before the city is
created or changed. The compatibility matrix follows Gas City's own CI pins; a Gas City
release without a mapping requires both `beads-version` and `dolt-version`.
Gas City and Beads archives are verified against their published checksums, and
the Dolt archives of the mapped releases against pinned digests.

Settings persist with the lab; `--clear-set` restores the default. A
[lab that holds data](#dolt-and-existing-data) keeps its installed releases only
when the default would change Dolt: otherwise `--clear-set beads-version` can
replace Beads 1.4 with 1.3, and Gas City then refuses to start on data that 1.4
has migrated.
Gateway, model, effort and MCP settings apply at the next `taxiway start`,
which restarts the city. A changed model also needs `taxiway gateway <lab>`
first: see [when a running gateway restarts](../how-to/gateway.md#models-and-lifecycle).

The install phase also disables Beads anonymous usage metrics
(`bd metrics off`, stored in `~/.config/bd`) in Gas City labs.

Example:

```bash
taxiway up mylab --type gascity --repo https://github.com/org/repo \
  --set template=minimal --set model=claude-sonnet-5-5
```

### Dolt and Existing Data

In a lab that already holds data in `/lab/work`, Taxiway never changes the Dolt
release by itself: another release may change a city's data for good, or fail to
read it. When the install phase would change it, it keeps the installed Gas
City, Beads and Dolt, and says what it did not apply. An explicit
`beads-version` still applies. A `version` that is neither the default nor the
installed one is refused, unless `dolt-version` names the Dolt release to use.
The refusal gives a command that keeps the three installed releases, when they
can be read. It saves them as settings, so the lab also keeps them at later
updates.

A lab with a saved `dolt-version` keeps that Dolt release, but gets the default
Gas City and Beads at its next install, unless `version` and `beads-version`
are saved too.

When the lab holds data and its Dolt release is unknown, the install phase
stops and asks for `dolt-version`: name the release that wrote the data. With
Gas City 1.5.0, the default was `2.2.0`, then `2.1.7`. The command that it gives
also names the installed Gas City and Beads, so that they do not move.

Since 1.5.2, Gas City refuses Beads older than 1.3.0 or from 1.5.0 on, and Beads
1.4 needs Dolt 2.6.0 or later.

To get another Dolt release, use a new lab. An explicit `dolt-version` still
changes it in an existing lab, but Taxiway makes no copy of the data first and
the change may be permanent: Gas City calls the move from Dolt 2.2 to 2.6
[one-way](https://github.com/gastownhall/gascity/releases/tag/v1.5.2).

## Shell Behavior

`taxiway shell <lab>` attaches to the `gascity` tmux session, opened in the rig
directory (or the city without `--repo`). From this shell:

| Command | Description |
|---|---|
| `gc status` | City-wide status |
| `gc session list` | Agent sessions and their state |
| `gc session attach gastown.mayor` | Join the Mayor session |
| `gc session submit gastown.mayor "<message>"` | Send a message to a session |
| `gc suspend` / `gc resume` | Pause the city between uses, then resume it; see [Pause the City](#pause-the-city) |
| `Ctrl-b d` | Detach and return to the shell while preserving the session |

On Lima, Taxiway forwards the supervisor dashboard and API (guest port `8372`)
to a per-lab host port and prints it when the city starts. Docker labs do not
publish it.

## Pause the City

An idle `gastown` city keeps calling the model (see
[Limitations](#limitations)). Pause it whenever it is not in use, from
`taxiway shell <lab>`. When you stop using the lab:

```bash
cd /lab/work/gc && gc suspend
```

To use it again:

```bash
cd /lab/work/gc && gc resume
```

`gc suspend` stops the agent sessions, and the city stays suspended until
`gc resume`, even when the lab is stopped and started again. Taxiway's start
phase keeps it suspended: it does not wait for agents, prints the command that
resumes the city and opens the `gascity` session.

## Stop the Lab

`taxiway down` runs the adapter's `stop.sh`, which stops the city and the
supervisor, before it stops the lab. Agents at work get Gas City's normal stop:
it interrupts them, then ends their sessions after a few seconds. Without it, Gas
City takes agents that were cut off with their lab for failed ones, and after
three such restarts in a few minutes it holds them asleep for about five minutes.
See [`taxiway down`](../reference/commands.md#labs) for its time limit and for
what `Ctrl-C` does. A shell that you left open in `/lab/work` does not hold it up,
and ends with the lab.

## Reset

`taxiway reset` stops the city, the supervisor and the remaining `gc nudge poll`
processes, closes the `gascity` session, then checks that no process still uses
`/lab/work` before it clears it. An open `taxiway shell` is closed with every
command started in it, even one started with `nohup`, and a recording ends.

The check takes about 5 seconds, because a task database can come back just after
the stop. A city whose supervisor has died is stopped too, which takes about 50
seconds.

If something does not stop, reset names it and deletes nothing. A process of your
own counts too, for example a shell that you opened in `/lab/work` in another way.
The city, or a part of it, is stopped by then. To use it again, run
`taxiway down <lab>`, then `taxiway up <lab>`: this ends every process in the lab,
your own too. To reset, end what is named or restart the lab, then reset again.

```bash
taxiway down <lab>
taxiway up <lab> --prepare-only
taxiway reset <lab> --yes
```

## Limitations

- Gas City 1.5.3 drops the builtin Claude upstream binding for providers based
  on `builtin:claude`, so the fragment names `base_url_env` and
  `auth_token_env` explicitly. Removing this workaround once a release
  containing [gastownhall/gascity#5985](https://github.com/gastownhall/gascity/pull/5985)
  is pinned is tracked in #178.
- Agent sessions run Claude Code with its classic renderer
  (`CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=1`). The Gas Town pack that Gas City
  1.5.3 pins (commit `33d3a43`) sends wheel-up to tmux copy mode even
  over fullscreen applications, whose tmux history is empty, so wheel-up could
  not scroll an agent session back. Removing this workaround once a release
  bundles [gastownhall/gascity-packs#205](https://github.com/gastownhall/gascity-packs/pull/205)
  is tracked in #260.
- `gc start` can refuse a city that its supervisor is still starting, with
  "its hosting mode is unavailable", so start waits for that city first in a
  Docker lab.
  [gastownhall/gascity#9946](https://github.com/gastownhall/gascity/issues/9946)
  reports the same refusal in another case, and its fix may not cover this one.
  This workaround goes away once restarting a lab that stopped without `gc stop`
  works without it.
- On Lima, the gateway key is also stored in Gas City's supervisor unit, and
  sessions receive it through `tmux -e` arguments; see
  [Gateway key exposure](#gateway-key-exposure) (tracked in #180).
- An idle `gastown` city keeps calling the model. Gas City 1.5.3 pins the Gas
  Town pack at commit `33d3a43`, whose always-on patrol agents restart instead
  of backing off and reload their full prompt on each fresh start
  ([gastownhall/gascity#5727](https://github.com/gastownhall/gascity/issues/5727),
  [gastownhall/gascity#4911](https://github.com/gastownhall/gascity/issues/4911),
  [gastownhall/gascity#1751](https://github.com/gastownhall/gascity/issues/1751),
  [gastownhall/gascity-packs#268](https://github.com/gastownhall/gascity-packs/issues/268));
  the boot fix [gastownhall/gascity-packs#261](https://github.com/gastownhall/gascity-packs/pull/261)
  and its follow-up [gastownhall/gascity-packs#420](https://github.com/gastownhall/gascity-packs/pull/420)
  are not in that pack. On an idle Lima lab with the default model and
  `effort=high`, boot started a fresh session about every 30 seconds and the
  witness ran back-to-back patrol cycles, for about $40 of gateway spend per
  hour. Spend depends on the model and effort; the default effort is `max`
  ([Settings](#settings)). [Pause the City](#pause-the-city) when it is not
  in use; tracked in #259.
- Every `gc` command prints a `named_session ... mode "always" with wake_mode
  "fresh"` warning for the mayor, deacon and boot, and for each rig's
  witness. The pack chooses this lifecycle on purpose and Gas City cannot
  acknowledge it yet
  ([gastownhall/gascity#7674](https://github.com/gastownhall/gascity/issues/7674));
  tracked in #259.
- A full `gastown` city uses about 2.2 GiB of memory and more than 200
  processes; size the lab accordingly. Starting or restarting the city takes
  one to two minutes.
- Docker labs created before Taxiway added `--init` keep `sleep infinity` as
  PID 1, which does not reap Gas City's orphaned `dolt`, `bd` and `gc`
  processes; recreate them.

## Inspect the Adapter

```bash
taxiway describe gascity
```

## Autonomous permissions

Gas City launches every agent with `--dangerously-skip-permissions`; this
adapter does not offer a restrictive permission mode.

See [guest capabilities](../contributing/live-tests.md#guest-capabilities).

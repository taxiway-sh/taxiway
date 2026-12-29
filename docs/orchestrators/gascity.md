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
`gc rig add` therefore changes the lab's clone, `/lab/work/<repo>`:

- one local commit on the checked-out branch, `bd init: initialize beads issue
  tracking`, with files under `.beads/` and lines in `.gitignore`;
- then uncommitted changes to `.gitignore` and to files under `.beads/`.

`git status` thus shows a branch that is ahead of `origin`, with changes that you did
not make. This is expected, and nothing is pushed: `origin` is the
[lab's own copy](../reference/concepts.md#workspace-repositories) of your repository.

What this means for the work of the agents depends on the agent:

- **Polecats and refinery** (`gastown` template) do not start from this checkout, but
  from the repository's default branch on `origin`, or from the target set on the task,
  even when `--repo-ref` checks out another branch. The commit is therefore not in their
  work, unless someone pushes it there. What they deliver goes to that branch on
  `origin`, and this checkout does not follow: run `git fetch`, then look at
  `origin/HEAD`, which is the default branch, or at `origin/<target>`.
- **`<repo>/claude` agents** (both templates; the only workers for the repository in a
  new `minimal` city) work in this checkout. Their default instructions are to commit
  there, and do not include a push: their commits stay on top of Gas City's. Take them
  out with `git cherry-pick`, as below.
- **The `gastown` Mayor** may edit code in this checkout, and its instructions tell it to
  commit and push. It can then push Gas City's commit too. Ask it to give code changes to
  a polecat, or to use a worktree as below.

Do not push from this checkout yourself: the commit would go to `origin`, and from there
it can get into the work of the polecats. To add a change of your own, use another
worktree that starts from `origin`:

```bash
cd /lab/work/<repo>
git fetch origin
git worktree add --no-track -b my-change /lab/work/my-change origin/HEAD
cd /lab/work/my-change
# edit and commit, then:
git push origin my-change
```

For commits that are already in the rig checkout, yours or an agent's, run
`git cherry-pick <commit>` in the new worktree before you push. Leave out Gas City's
commit, and first check with `git show --stat <commit>` that the others do not touch
`.beads/` or `.gitignore`: `git commit -a` in the rig checkout also takes Gas City's
changes.

Polecats and the refinery see your change only once it is in the branch that they start
from; `<repo>/claude` agents see what is in the rig checkout. To take a change out of
the lab, see [Read what a lab pushed](../reference/concepts.md#read-what-a-lab-pushed).

Do not remove Gas City's commit from the rig checkout with `git reset --hard`: that also
deletes files under `.beads/` that Gas City uses.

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

In `auth-mode=api-key`, the upstream also renders the gateway key as the native
`ANTHROPIC_AUTH_TOKEN` credential. Subscription mode omits it, clears any
inherited token before the supervisor starts, and uses the saved native OAuth
login, as with the other Claude Code adapters.

## Supervisor and Startup

`taxiway start` stops a running city and the machine-wide Gas City supervisor,
then starts them again with Gas City's official method for the lab's
environment type (`TAXIWAY_GUEST_KIND`), so the supervisor carries the current
lab environment and fragment. Unless the city is
[suspended](#pause-the-city), it then waits (bounded, 240 seconds by default)
until the city reports active agent sessions and none is still being created.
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
`auth-mode=api-key` and the `ANTHROPIC_DEFAULT_*_MODEL` aliases. The unit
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
| `version` | Exact Gas City release, verified against its published checksums | `1.5.0`, except in a [lab that holds data](#dolt-and-existing-data) |
| `beads-version` | [Beads](https://github.com/gastownhall/beads) (`bd`) release override | Selected from the compatibility matrix (`1.3.1`), except in a [lab that holds data](#dolt-and-existing-data) |
| `dolt-version` | [Dolt](https://github.com/dolthub/dolt) release override | Selected from the compatibility matrix (`2.1.7`), except in a [lab that holds data](#dolt-and-existing-data) |
| `template` | Template for a new city: `gastown` or `minimal` (both define always-on sessions, which start waits for) | `gastown` |
| `claude-code-version` | Claude Code CLI release used by Gas City agents: `latest` or an exact release; distinct from `version` | `latest` |
| `model` | Claude Code model name passed with `--model` to every agent through LiteLLM | `claude-opus-5-5` |
| `auth-mode` | How the agent logs in: `subscription`, or `api-key`, which needs a provider API key in LiteLLM: see [Claude Code](claude-code.md) | `subscription` |
| `effort` | Claude Code effort passed with `--effort` to every agent: `low`, `medium`, `high`, `xhigh`, or `max` | `max` (Gas City's default) |
| `tool-search` | Load MCP tool definitions on demand: `true`, `false`, `auto`, or `auto:N` | `true` |
| `claudeai-mcp-servers` | Import Claude.ai connectors: `true` or `false` | `false` |

Releases are exact, so a lab is reproducible: `latest` is not accepted for
`version`. Unsupported `template` or `effort` values fail before the city is
created or changed. The compatibility matrix follows Gas City's own CI pins; a Gas City
release without a mapping requires both `beads-version` and `dolt-version`.
Gas City and Beads archives are verified against their published checksums, and
the default Dolt archive against a pinned digest.

Settings persist with the lab; `--clear-set` restores the default, except for
the installed releases of a [lab that holds data](#dolt-and-existing-data).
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
`beads-version` still applies. To install another `version` on the current Dolt
release, name that release with `dolt-version`.

When the lab holds data and its Dolt release is unknown, the install phase
stops and asks for `dolt-version`: name the release that wrote the data. The
former default was `2.2.0`.

To get another Dolt release, use a new lab. An explicit `dolt-version` still
changes it in an existing lab, but Taxiway makes no copy of the data first and
the change may be permanent.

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

## Reset

`taxiway reset` runs the adapter's `stop.sh`, which stops the city, the
supervisor and the remaining `gc nudge poll` processes, before clearing
`/lab/work`. If the supervisor does not stop after one bounded retry, reset
fails without deleting anything.

## Limitations

- Gas City 1.5.0 drops the builtin Claude upstream binding for providers based
  on `builtin:claude`, so the fragment names `base_url_env` and
  `auth_token_env` explicitly. Removing this workaround once a release
  containing [gastownhall/gascity#5985](https://github.com/gastownhall/gascity/pull/5985)
  is pinned is tracked in #178.
- Agent sessions run Claude Code with its classic renderer
  (`CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=1`). The Gas Town pack that Gas City
  1.5.0 pins (commit `33d3a43`) sends wheel-up to tmux copy mode even
  over fullscreen applications, whose tmux history is empty, so wheel-up could
  not scroll an agent session back. Removing this workaround once a release
  bundles [gastownhall/gascity-packs#205](https://github.com/gastownhall/gascity-packs/pull/205)
  is tracked in #260.
- On Lima, the gateway key is also stored in Gas City's supervisor unit, and
  sessions receive it through `tmux -e` arguments; see
  [Gateway key exposure](#gateway-key-exposure) (tracked in #180).
- An idle `gastown` city keeps calling the model. Gas City 1.5.0 pins the Gas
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

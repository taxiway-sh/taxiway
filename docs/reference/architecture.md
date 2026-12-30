# Architecture

Taxiway is a CLI-first lab runner. Its core job is to turn a requested lab into
a reproducible environment by selecting a driver, persisting lab metadata,
executing lifecycle phases, and delegating orchestrator-specific behavior to
adapter scripts.

## System Overview

```mermaid
flowchart TD
  user[User] --> cli[taxiway CLI]
  cli --> config[Config resolver]
  cli --> phases[Phase runner]
  cli --> gateway[Gateway runtime]
  cli --> observe[Observability runtime]
  phases --> driver[Driver interface]
  driver --> lima[Lima driver]
  driver --> docker[Docker driver]
  phases --> adapters["orchestrators/&lt;type&gt; scripts"]
  adapters --> agents["agents/&lt;agent&gt; scripts"]
  config --> state[(~/.taxiway/lab-state)]
  gateway --> proxy[(Caddy proxy + lab LiteLLM)]
  observe --> langfuse[(Langfuse, optional)]
```

The Go CLI owns command parsing, phase ordering, state paths, driver selection,
event parsing, and user-facing output. Drivers own the mechanics of creating
and operating labs. Orchestrator and agent scripts own tool-specific setup
inside the lab.

## Main Components

| Component | Responsibility |
|---|---|
| `cmd/taxiway` | CLI entry point |
| `internal/cli` | Cobra commands, global flags, lifecycle orchestration |
| `internal/config` | Runtime paths, state paths, lab metadata, orchestrator validation |
| `internal/phases` | Canonical phase names, ordering, and phase marker files |
| `internal/driver` | Driver interface shared by Lima, Docker, and dry-run execution |
| `internal/event` | `LAB_AGENT_EVENT` parsing and the lab's `events.jsonl` file |
| `internal/cli/proxy.go` | Shared Caddy proxy runtime, route registry, and generated Caddyfile |
| `internal/cli/lab_gateway.go` | Per-lab LiteLLM sidecar, Postgres, route, and gateway environment generation |
| `orchestrators/<type>` | Adapter scripts for install, verify, workspace, auth, start, doctor |
| `agents/<agent>` | Agent CLI install, verify and auth scripts, and an optional doctor script |
| `infra/` | Runtime assets copied or mounted into labs |

## Runtime Assets and User State

Taxiway separates immutable runtime assets from mutable user state.

```mermaid
flowchart LR
  release[Installed release] --> runtime["~/.taxiway/runtime"]
  source[Source checkout] --> envrc[.envrc overrides]
  envrc --> runtimeDev[TAXIWAY_RUNTIME_DIR=$PWD]
  envrc --> authDev[TAXIWAY_AUTH_DIR=$PWD/.auth]
  envrc --> proxyDev[TAXIWAY_PROXY_DIR=$PWD/.proxy]
  envrc --> observeDev[TAXIWAY_OBSERVABILITY_DIR=$PWD/.observability]
  envrc --> labDev[TAXIWAY_LAB_STATE_DIR=$PWD/.lab-state]
  userState[Mutable state] --> labState[~/.taxiway/lab-state]
  userState --> observability[~/.taxiway/observability]
  userState --> auth[~/.taxiway/auth]
  userState --> proxy[~/.taxiway/proxy]
```

Release installs use `~/.taxiway/runtime` for runtime assets.
Source-checkout development sets checkout-local runtime state through `.envrc`.

## Lab Metadata

Each lab has a persisted `ref.json` file under the lab state directory. It is
the source of truth for resuming commands without repeating command-line flags.

```json
{
  "version": 5,
  "lab": "mylab",
  "orch": "codex",
  "driver": "lima",
  "workspace": {
    "repo": "https://github.com/org/repo",
    "ref": "main",
    "path": "subdir"
  },
  "orchestrator_profile": {
    "name": "default"
  },
  "settings": {
    "codex-version": "latest"
  }
}
```

The lab name determines the environment name, usually `taxiway-<lab>`. The
orchestrator type is stored separately so commands such as
`taxiway run <lab>` can resume the correct adapter without another `--type`
flag.

## Phase Execution

`taxiway up` is a phase runner. Each phase has a marker file under the lab state
directory. Completed markers let Taxiway resume interrupted work without
rerunning finished phases.

```mermaid
flowchart LR
  create[create] --> bootstrap[bootstrap]
  bootstrap --> install[install]
  install --> verify[verify]
  verify --> gateway[gateway]
  gateway --> workspace[workspace]
  workspace --> auth[auth]
  auth --> start[start]
```

| Phase | Owner | Purpose |
|---|---|---|
| `create` | Driver | Create the lab environment and write `ref.json` |
| `bootstrap` | Infra command | Install system dependencies |
| `install` | Orchestrator and agents | Install adapter-specific tools |
| `verify` | Orchestrator and agents | Verify installed tools without doing real work |
| `gateway` | CLI + driver | Reconcile generated LiteLLM/proxy access and write lab gateway env |
| `workspace` | Orchestrator adapter | Prepare the workspace repository |
| `auth` | Agent scripts | Run interactive authentication when needed |
| `start` | Orchestrator adapter | Start runtime sessions |

An orchestrator can have no `verify.sh`, `workspace.sh` or `start.sh`.
`taxiway up`, and the command of the phase alone, then say that the script is
missing. Without `verify.sh`, the agents are still verified and the phase is done.
Without `workspace.sh`, Taxiway still prepares the lab's copy of the repository,
but the phase is not marked as done. Without `start.sh`, nothing runs and the
phase is not marked as done.

### Verify and doctor

An orchestrator names its agents in its manifest: one or more, and an agent can
have the name of its orchestrator, as `claude-code` and `codex` do. Each side has
its own scripts:

- `verify.sh` checks, while the lab is prepared, that the tools are installed and
  answer. An agent must have one.
- `doctor.sh` is optional. It looks for problems of a lab that is already set up,
  such as a session that no longer runs. An agent has one only when it checks more
  than its `verify.sh`.

`taxiway doctor` checks the tools of the lab, then runs the orchestrator's
`doctor.sh`, then the `verify.sh` and the `doctor.sh` of each agent. It names each
missing `doctor.sh`, goes on after a failed check, and reports all failures at the
end. It stops early only when the lab is down or no longer sees Taxiway's scripts.
With `--fix`, the scripts get `TAXIWAY_DOCTOR_FIX=true`: Gas Town and Gas City
then run their own repair, and Claude Code and Codex say that they have none.

## Driver Boundary

All lab operations go through `internal/driver.Driver`. CLI commands do not call
`limactl`, `docker`, or shell commands directly for lifecycle operations.

```mermaid
flowchart TD
  cli[CLI command] --> iface[driver.Driver]
  iface --> lifecycle[Lab lifecycle]
  iface --> metadata[LabRef read/write]
  iface --> transfer[File copy]
  iface --> exec[Command execution]
  iface --> shell[Interactive shell]
  lifecycle --> lima[Lima]
  lifecycle --> docker[Docker]
```

This boundary keeps lifecycle commands independent from the underlying driver
implementation. Lima and Docker can differ internally while exposing the same
lifecycle, copy, exec, and shell methods to the CLI.

Driver-specific runtime behavior is documented in [Drivers](../README.md#drivers).

## Adapter Boundary

Orchestrator adapters live under `orchestrators/<type>/`. Agent installers live
under `agents/<agent>/`. The adapter manifest declares which agents are
currently supported by that adapter, and the guest port, if any, that Taxiway
forwards from a Lima lab to the host.

```mermaid
flowchart LR
  cli[Phase runner] --> manifest["orchestrators/&lt;type&gt;/manifest.yaml"]
  manifest --> adapterScripts[orchestrator scripts]
  manifest --> agentList[supported agents]
  agentList --> agentScripts["agents/&lt;agent&gt; scripts"]
  adapterScripts --> lab[Lab environment]
  agentScripts --> lab
```

Taxiway owns the lab lifecycle and calls the adapter at known phase boundaries.
The adapter owns the details of installing, verifying, configuring, starting and
stopping the specific orchestrator. Before `taxiway reset` clears `/lab/work`,
Taxiway runs the adapter's optional `stop.sh`, which stops the services it
started; `infra/commands/reset.sh` only clears the workspace and knows no
orchestrator. A failing `stop.sh` aborts the reset before anything is deleted.
`taxiway down` runs `stop.sh` before it stops the lab only when the adapter's
manifest sets `stop_before_down: true`, for a limited time; a failure is only a
warning there. It then passes `TAXIWAY_STOP_BEFORE_DOWN=true`, so the script can
leave out what only matters before the workspace is deleted.

Every script Taxiway runs in a lab (phase scripts, agent hooks and
`reset.sh`) receives `TAXIWAY_GUEST_KIND`, declared by the lab's driver:
`container` for Docker labs and `vm` for Lima labs, so adapters can choose
how to install and run each tool per environment type. A container guest runs
an init as PID 1 that reaps orphaned processes, and it has no systemd user
manager: `systemctl --user` fails there. System-manager calls remain logged
no-ops only for the Docker engine install during bootstrap.

Adding an orchestrator follows the
[`taxiway-orchestrator` skill](https://github.com/taxiway-sh/taxiway/blob/main/.agents/skills/taxiway-orchestrator/SKILL.md),
which owns the procedure, the file checklist and the installation principles
per environment type.

Agents can optionally provide `trust-workspace.sh`. Taxiway calls this hook
after agent installation for `/lab/work`, then again after repository
provisioning for the resolved workspace. The lifecycle owns when trust is
granted, while each agent owns its native configuration format.

## Events and Observability

Adapter and agent scripts can print `LAB_AGENT_EVENT {json}` lines on their
standard output. The driver execution path parses those lines and adds them to
the lab's `events.jsonl` file. On standard error, or over 1 MiB, such a line is
ordinary output and is not recorded. Taxiway itself records the start and the end
of an agent login.

```mermaid
flowchart LR
  scripts[Adapter and agent scripts] --> eventLine[LAB_AGENT_EVENT JSON lines]
  eventLine --> parser[internal/event parser]
  parser --> jsonl[Local JSONL events]
  login[Agent login, recorded by Taxiway] --> jsonl
```

The file is a local trace to read by hand. Taxiway never reads it back. Each line
is one JSON object:

| Key | Value |
|---|---|
| `type` | `phase` when a step starts or ends, `agent-version` when an installed agent is checked |
| `source` | `stdout` for a line printed by a script in the lab, `taxiway` for an event of Taxiway itself |
| `ts` | Time of the event, in UTC |
| `lab_name` | The lab's id, only in the events of an agent login |
| `fields` | The rest of the event: `phase` (`start` or `done`), and `agent` for a login; `agent`, `requested`, `actual` and `executable` for `agent-version` |

These steps record a `start` and a `done`: the install, verify, workspace, start and
doctor scripts of an adapter, the install and verify scripts of an agent, and agent
logins. When one of them fails, its `done` is missing, and its `start` too if it
failed before recording it. The other steps, such as `bootstrap`, `stop` and
`reset`, record nothing, and neither does a dry run.

The record of a script does not name the script, so the file alone does not say
which step failed. `taxiway doctor` also runs verify scripts, which add their own
records: a `done` may come from one of them while the diagnosis itself failed.

The output of a login goes to the terminal, and Taxiway does not read events from
it. The file grows with each command; lines written by an earlier release keep
their form.

Langfuse traces come from LiteLLM model traffic, not from Taxiway's internal
phase events.

## Extension Points

| Extension | Files to add or change |
|---|---|
| New orchestrator adapter | `orchestrators/<type>/manifest.yaml`, phase scripts, and optional `doctor.sh` and `stop.sh` |
| New supported agent CLI | `agents/<agent>/install.sh`, `verify.sh`, `auth.sh`, and optional `trust-workspace.sh` and `doctor.sh` |
| New driver | Implementation of `internal/driver.Driver` and driver selection wiring |
| New phase behavior | `internal/phases`, corresponding CLI command, and driver/adapter calls |
| New local event sink | `internal/event` and driver execution wiring |
| What an agent needs from the lab's gateway | `litellm` in `agents/<agent>/manifest.yaml`: its `providers`, its LiteLLM `callbacks` among those that the gateway mounts, and `models_env`, the variable that gives its scripts the lab's models |

The preferred extension path is to add narrow adapters or drivers behind
existing interfaces rather than expanding the CLI command surface first.

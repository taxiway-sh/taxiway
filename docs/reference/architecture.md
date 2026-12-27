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
| `internal/event` | `LAB_AGENT_EVENT` parsing and formatting |
| `internal/cli/proxy.go` | Shared Caddy proxy runtime, route registry, and generated Caddyfile |
| `internal/cli/lab_gateway.go` | Per-lab LiteLLM sidecar, Postgres, route, and gateway environment generation |
| `orchestrators/<type>` | Adapter scripts for install, verify, workspace, auth, start, doctor |
| `agents/<agent>` | Agent CLI install, verify, auth, and doctor scripts |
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
currently supported by that adapter.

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

Adapter and agent scripts can emit `LAB_AGENT_EVENT {json}` lines. The driver
execution path parses those lines and writes structured events to a local JSONL
file for lab debugging.

```mermaid
flowchart LR
  scripts[Adapter and agent scripts] --> eventLine[LAB_AGENT_EVENT JSON lines]
  eventLine --> parser[internal/event parser]
  parser --> jsonl[Local JSONL events]
```

Langfuse traces come from LiteLLM model traffic, not from Taxiway's internal
phase events.

## Design Choices

### Proxy lifecycle

One proxy serves every lab gateway and Langfuse. `taxiway init` is the explicit
first step: it starts the proxy together with Langfuse. The commands that need
the proxy later also start it when it is stopped, so a lab works without
`taxiway init` and without Langfuse. `taxiway down`, `taxiway rm`,
`taxiway observe down` and `taxiway observe rm` start it too when it is stopped,
and so can `taxiway repair`.

Nothing stops the proxy automatically, even when no route is left. This is a
choice, which keeps the lab commands simple. The price is an idle proxy after
the last lab is removed. `taxiway destroy` removes it, but only together with
every lab, every gateway and all Langfuse data.

### `.localhost` on the host, `.internal` in labs

Each lab gateway has two names on the same proxy:

| Name | Used by |
|---|---|
| `<lab>.litellm.localhost` | People and tools on the host |
| `<lab>.litellm.internal` | Agents in the lab |

Inside a lab, loopback is the lab itself, not the host that runs the proxy. Some
clients, such as the native Claude Code binary, resolve every `*.localhost` name
to loopback before they read the address that the driver configured, and never
reach the gateway
([#72](https://github.com/taxiway-sh/taxiway/issues/72)). The `.internal` name
has no such special meaning: Docker maps it to the host with `--add-host`, and
Lima with a line in the guest's `/etc/hosts`.

### `127.0.0.1` for host-side calls

Proxy URLs shown to users keep `localhost` and `*.localhost`. When the CLI itself
calls the proxy, it connects to `127.0.0.1` and names the route in the `Host`
header, so the call does not depend on how the platform resolves `localhost`,
which can be the IPv6 address `::1` first. Health probes that run inside a
gateway container use `127.0.0.1` too.
[#4](https://github.com/taxiway-sh/taxiway/issues/4) tracks the open question of
using one form everywhere.

### Resource names

Names start with `taxiway-`. A source checkout (`dev`) and an end-to-end run
(`e2e`) add their context and its ID, so that several checkouts and test runs
share one Docker or Lima installation without touching each other's resources:

| Resource | Installed release | `dev` and `e2e` |
|---|---|---|
| Lab container or VM | `taxiway-<lab>` | `taxiway-<context>-<id>-<lab>` |
| Lab gateway Compose project | `taxiway-<lab>-gateway` | `taxiway-<context>-<id>-<lab>-gateway` |
| Proxy container | `taxiway-proxy` | `taxiway-<context>-<id>-proxy` |
| Observability Compose project | `taxiway-observability` | `taxiway-<context>-<id>-observability` |

Each Compose project has one network, named after it with `_default` at the end,
such as `taxiway-<lab>-gateway_default`. The proxy has its own network,
`taxiway-proxy_default`, and joins the networks of the gateways and of Langfuse.

Gateway names use the lab name in lowercase, with dashes instead of underscores.
The volume of a Docker lab is an exception: it repeats the prefix, as in
`taxiway-taxiway-<lab>-lab`
([#68](https://github.com/taxiway-sh/taxiway/issues/68)).

### Documentation layout

`docs/reference/` describes Taxiway as a whole and `docs/how-to/` explains tasks.
`docs/drivers/` and `docs/orchestrators/` stay beside them, so that readers find
these pages directly and existing links keep working.

## Extension Points

| Extension | Files to add or change |
|---|---|
| New orchestrator adapter | `orchestrators/<type>/manifest.yaml`, phase scripts and optional `stop.sh` |
| New supported agent CLI | `agents/<agent>/install.sh`, `verify.sh`, `auth.sh`, `doctor.sh`, and optional `trust-workspace.sh` |
| New driver | Implementation of `internal/driver.Driver` and driver selection wiring |
| New phase behavior | `internal/phases`, corresponding CLI command, and driver/adapter calls |
| New local event sink | `internal/event` and driver execution wiring |

The preferred extension path is to add narrow adapters or drivers behind
existing interfaces rather than expanding the CLI command surface first.

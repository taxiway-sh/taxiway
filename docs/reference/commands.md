# CLI Usage

Run `taxiway help` or `taxiway help <command>` for the live CLI reference.

## Lifecycle

| Command | Description |
|---|---|
| `taxiway up <lab> [--type <orch>]` | Run prepare then runtime phases |
| `taxiway prepare <lab> [--type <orch>]` | Run `create`, `bootstrap`, `install`, `verify` |
| `taxiway run <lab>` | Run `gateway`, `workspace`, `auth`, `start` |

## Lifecycle Phases

| Command | Description |
|---|---|
| `taxiway create <lab> [--type <orch>]` | Create the lab |
| `taxiway bootstrap <lab>` | Install system dependencies |
| `taxiway install <lab>` | Install the orchestrator and agents |
| `taxiway verify <lab>` | Verify the orchestrator and agents |
| `taxiway gateway <lab>` | Reconcile generated lab gateway access |
| `taxiway workspace <lab>` | Prepare the lab workspace |
| `taxiway auth <lab> [agent...]` | Run lab agent authentication interactively |
| `taxiway start <lab> [--force --yes]` | Start lab runtime sessions; `--force` deletes the Gas Town HQ or Gas City city first |

`--force` has two meanings:

| Command | Effect of `--force` |
|---|---|
| `up`, `prepare`, `run` | Run phases again even if they are done. The Gas Town HQ or Gas City city is kept, but the workspace phase drops [work pushed only to the lab's repository](concepts.md#read-what-a-lab-pushed) |
| `start` | Delete the Gas Town HQ or Gas City city and create it again. Refused for the city of a lab made with `--repo`. Claude Code and Codex labs ignore it |

When there is an HQ or a city, `taxiway start --force` lists what it would
delete, with the Git repositories that hold uncommitted or unpushed work, and
stops. Files that Git ignores are not listed, and the list says when
Taxiway cannot tell what is pushed. Add `--yes` to delete it. While the
lab is running, `--dry-run` shows the same list.

In a Gas City lab made with `--repo`, the command refuses even with `--yes`,
because the tasks of the repository could be lost, and lists nothing: see
[Recreate the City](../orchestrators/gascity.md#recreate-the-city).

## Labs

| Command | Description |
|---|---|
| `taxiway list [<lab>]` / `taxiway ls [<lab>]` | List labs, or show one lab |
| `taxiway record` | Manage lab recordings |
| `taxiway record start <lab> [--name <name>]` | Start recording the lab shell |
| `taxiway record stop <lab> [--name <name>]` | Stop a running recording |
| `taxiway record list [<lab>]` | List recordings for one lab, or all labs |
| `taxiway record player <lab>` | Serve the browser player for lab recordings |
| `taxiway record analyze <lab>` | Analyze stopped recordings with a local agent runner |
| `taxiway record rm <lab> <name> [--force]` | Remove a recording and its cast file |
| `taxiway shell <lab>` | Attach to the lab shell or orchestrator session |
| `taxiway shell <lab> --check` | Verify that the lab session target is ready without attaching |
| `taxiway doctor <lab>` | Diagnose the lab environment |
| `taxiway down <lab>` | Stop a lab and preserve its state |
| `taxiway rm <lab>` | Delete a lab |
| `taxiway reset <lab> --yes` | Stop the agent or orchestrator, reset a lab and clear phase markers after success; `taxiway up` starts it again |

## Runtime

| Command | Description |
|---|---|
| `taxiway init` | Initialize the Taxiway runtime, including proxy and observability |
| `taxiway status` | Show global Taxiway runtime status: labs, proxy, lab gateways, and optional Langfuse |
| `taxiway access` | Show service URLs and credentials for Langfuse and lab gateways |
| `taxiway repair` | Restore generated Taxiway runtime state and restart an initialized proxy if needed |
| `taxiway destroy` | Destroy labs, gateways, observability, proxy, volumes, and generated runtime state |
| `taxiway credentials codex` | Prepare host Codex auth for LiteLLM gateways |
| `taxiway observe up` | Start optional local Langfuse trace storage |
| `taxiway observe down` | Stop the observability stack and preserve containers, volumes, and runtime state |
| `taxiway observe rm` | Remove observability stack containers and clear runtime state |
| `taxiway observe rm --volumes` | Remove observability stack containers, data volumes, and runtime state |
| `taxiway observe reset` | Remove volumes, clear runtime state, and restart |
| `taxiway observe open` | Open Langfuse UI through the Taxiway proxy |

## Utility

| Command | Description |
|---|---|
| `taxiway describe <orchestrator>` | Describe an orchestrator adapter |
| `taxiway version` | Show CLI version and runtime paths |
| `taxiway completion <shell>` | Generate shell completion |
| `taxiway help [command]` | Show help |

## Common Flags

| Flag | Description |
|---|---|
| `--driver <name>` | Force a driver: `lima` or `docker` |
| `--dry-run` | Preview lab lifecycle operations without changing runtime or state |
| `--state-dir <path>` | Override state directory |
| `-v`, `--verbose` | Enable verbose logging |

`--dry-run` is available on `up`, `prepare`, `run`, `create`, `bootstrap`,
`install`, `verify`, `gateway`, `workspace`, `auth`, `start`, `down`, `rm`, and
`reset`. Plans can inspect an existing lab to describe the work needed. They
do not provision credentials, change phase markers, or start services.

Runtime commands such as `destroy`, `observe rm`, and `observe reset` reject
`--dry-run` before performing any operation.

`LAB_DRIVER` can set the default driver for the shell when `--driver` is not
provided. The flag takes precedence over the environment variable.

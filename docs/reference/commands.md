# CLI Usage

Run `taxiway help` or `taxiway help <command>` for the live CLI reference.
`taxiway <command> help` shows the same page as `taxiway <command> --help`.

## Lifecycle

| Command | Description |
|---|---|
| `taxiway up <lab> [--type <orch>]` | Run prepare then runtime phases |
| `taxiway prepare <lab> [--type <orch>]` | Run `create`, `bootstrap`, `install`, `verify` |
| `taxiway run <lab>` | Run `gateway`, `workspace`, `auth`, `start` |

## Lifecycle Phases

| Command | Description |
|---|---|
| `taxiway create <lab> [--type <orch>]` | Create the lab, or start an existing one with its gateway |
| `taxiway bootstrap <lab>` | Install system dependencies |
| `taxiway install <lab>` | Install the orchestrator and agents |
| `taxiway verify <lab>` | Verify the orchestrator and agents |
| `taxiway gateway <lab>` | Reconcile generated lab gateway access; [restarts the gateway](../how-to/gateway.md#models-and-lifecycle) when its configuration changed |
| `taxiway workspace <lab>` | Prepare the lab workspace |
| `taxiway auth <lab> [agent...]` | Run lab agent authentication interactively |
| `taxiway start <lab>` | Start lab runtime sessions |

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
| `taxiway doctor <lab> [--fix]` | Diagnose the lab, its orchestrator and its agents; `--fix` also applies the orchestrator's own fixes, when it has some |
| `taxiway down <lab>` | Stop a lab and its gateway, and preserve their state; `taxiway up <lab>` starts them again |
| `taxiway rm <lab>` | Delete a lab |
| `taxiway reset <lab> [--yes]` | Ask for confirmation, stop the agent or orchestrator, reset a lab and clear phase markers after success; `taxiway up` starts it again. `--yes` skips the question |

Every `list` command also answers to `ls`, and every `rm` command, `taxiway observe
rm` included, to `remove` and `delete`.

`taxiway down` of a Gas City lab stops the city before the lab, which takes a few
seconds more: agents at work get Gas City's normal stop instead of being cut off.
After 30 seconds, or if that stop fails, Taxiway prints a warning and stops the
lab anyway. `Ctrl-C` during that stop leaves the lab running, perhaps without
its agents, and the stop may go on in the lab: run `taxiway down <lab>` again,
then `taxiway up <lab>` if you want its agents back.

A lab that cannot be inspected is listed with the status `unknown`.
`taxiway list` and `taxiway status` still show every other lab, then print the
error and exit with a nonzero status. `taxiway list` itself needs the program
of the selected driver, `docker` or `limactl`. States such as `paused`, `dead`
or `broken` are shown under their own name instead of `stopped`.

## Runtime

| Command | Description |
|---|---|
| `taxiway init` | Initialize the Taxiway runtime, including proxy and observability |
| `taxiway status` | Show global Taxiway runtime status: labs, proxy, lab gateways, and optional Langfuse |
| `taxiway access` | Show service URLs and credentials for Langfuse and lab gateways |
| `taxiway repair` | Restore generated Taxiway runtime state; start an initialized proxy that is missing or stopped, or reload the configuration of one that runs |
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

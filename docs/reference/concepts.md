# Concepts

Taxiway creates isolated labs for agent orchestrators. A lab is a disposable,
repeatable environment that contains the tools, workspace, and runtime
sessions an orchestrator needs before it starts working.

## Labs

A lab has:

- a name, such as `mylab`;
- an orchestrator type, such as `claude-code`, `codex`, `gastown`, or `gascity`;
- a driver, currently `lima` or `docker`;
- host-side state under the Taxiway state directory;
- runtime sessions inside the lab environment.

Lab names are used to derive lab identifiers. The default prefix is
`taxiway-`, so `mylab` becomes `taxiway-mylab`.

A new lab's name:

- has 48 characters or fewer: letters, numbers, dashes and underscores;
- starts and ends with a letter or a number, with no two dashes or underscores
  in a row;
- does not start with `taxiway-`, and is not `proxy`, `help` or `version`;
- differs from the names of existing labs by more than case or a dash instead of
  an underscore: `my-lab` and `My_Lab` would share one gateway.

Labs created before these rules keep their names. When two of them share a
gateway, `taxiway rm` says so before it removes it.

## Drivers

Taxiway can create labs with either Lima or Docker.

| Driver | Use case |
|---|---|
| `lima` | Lima-backed local labs on macOS and Linux |
| `docker` | Container-backed local labs and Docker-backed end-to-end coverage |

By default, Taxiway auto-selects a driver. Use `--driver <name>` to choose the
driver of a new lab; see [Configuration](configuration.md#drivers) for existing
labs. See [Drivers](../README.md#drivers) for backend-specific behavior.

The gateway is a separate host service. It uses Docker for the shared Caddy
proxy and per-lab LiteLLM sidecars regardless of the selected lab driver. Lab
commands start gateway pieces automatically when an orchestrator needs them.
Langfuse observability is optional and starts separately with
`taxiway observe up`.

## Orchestrators

Each subdirectory of `orchestrators/` is a self-contained adapter. An adapter
declares how to install, verify, configure, and start one orchestrator.

See [Orchestrators](../README.md#orchestrators) for adapter-specific setup for
`claude-code`, `codex`, `gastown`, and `gascity`.

Use this command to inspect any adapter:

```bash
taxiway describe <type>
```

## Phases

`taxiway up` runs two phase groups:

```mermaid
flowchart TB
  subgraph Prepare
    direction LR
    create[create] --> bootstrap[bootstrap] --> install[install] --> verify[verify]
  end
  subgraph Run
    direction LR
    gateway[gateway] --> workspace[workspace] --> auth[auth] --> start[start]
  end
  verify --> gateway
```

Prepare phases create the environment and install the orchestrator. Runtime
phases reconcile generated gateway access, prepare the workspace, run
interactive authentication, and start sessions. The gateway phase is responsible
for the lab LiteLLM sidecar and proxy route; it does not require Langfuse to be
running.

The shared Taxiway proxy is a runtime entry point. `taxiway init` starts the
proxy and Langfuse observability. Lab or observability `down`/`rm` commands
remove their routes without automatically stopping the proxy. If an initialized
proxy container is missing or stopped, `taxiway repair` starts it again. Use
`taxiway destroy` when you want to remove the whole local runtime.

Phases are idempotent. If a phase already completed, Taxiway records that state
and can resume from later phases.

## Workspace Repositories

Attach a repository when the orchestrator should work on real code:

```bash
taxiway up mylab --type <type> --repo https://github.com/org/repo
```

During the workspace phase, the host fetches the source repository into its own
copy, `<lab-state>/<lab>/source/<repo>.git`, which labs cannot reach. Git in the
lab then brings its branches and tags into the lab's bare repository,
`/lab/git/<repo>.git`. Orchestrator workspace scripts clone from that isolated
local remote. The lab's `origin` points at the lab-local remote, not at the
source repository, so pushes stay inside the lab state unless an orchestrator
explicitly reconfigures remotes.

The host's copy uses about as much disk as the source. Each workspace phase
sends the lab a complete copy, and needs disk space for it while it runs: a
bundle on the host, then the bundle and a clone in the lab. `taxiway reset` keeps
the host's copy and the lab's bare repository; `taxiway rm` and `taxiway destroy`
delete both.

Useful options:

| Option | Description |
|---|---|
| `--repo-ref <branch|tag|sha>` | Checkout a specific ref |
| `--repo-path <subdir>` | Use a subdirectory as the working root |

### Read what a lab pushed

The lab's bare repository belongs to the lab, its Git settings included, so do
not run Git, an editor or another tool on `<lab-state>/<lab>/git`. Let Git in the
lab, which must be running, write a bundle to a file of yours. For a Docker lab:

```bash
docker exec -u taxiway taxiway-mylab git --git-dir=/lab/git/repo.git bundle create - --all > mylab.bundle
```

For a Lima lab:

```bash
limactl shell --workdir=/lab taxiway-mylab git --git-dir=/lab/git/repo.git bundle create - --all > mylab.bundle
```

Then fetch from that file into a repository of your own:

```bash
git fetch --no-tags ./mylab.bundle '+refs/heads/*:refs/remotes/mylab/*'
```

If Git refuses the bundle of a Lima lab, a login profile in the lab may have added
text to it: silence that profile, then make the bundle again.

Review the result like any other contribution before running it.

Read the lab's work before the workspace phase runs again: that phase gives the
lab's repository the branches of the source, and drops what the lab pushed.

## State

Installed releases keep runtime assets under:

```text
~/.taxiway/runtime
```

User state lives under:

```text
~/.taxiway/lab-state
~/.taxiway/auth
~/.taxiway/proxy
~/.taxiway/observability
```

Source-checkout development can override runtime and lab state with `.envrc`.
See [Development](../contributing/development.md).

## Recordings

Taxiway can record the same interactive session target used by
`taxiway shell <lab>`. Recordings are stored in the lab state `recordings`
directory and mounted into the lab at `/lab/recordings`.

Recording requires the target session to be running and `asciinema` plus
`tmux` to be available inside the lab runtime.

See [Recordings](../how-to/recordings.md) for the recording workflow.

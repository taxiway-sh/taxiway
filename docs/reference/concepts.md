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

## Drivers

Taxiway can create labs with either Lima or Docker.

| Driver | Use case |
|---|---|
| `lima` | Lima-backed local labs on macOS and Linux |
| `docker` | Container-backed local labs and Docker-backed end-to-end coverage |

By default, Taxiway auto-selects a driver. Use `--driver <name>` to force one.
See [Drivers](../README.md#drivers) for backend-specific behavior.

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

It lists the settings that `--set <key>=<value>` accepts. Taxiway warns about any
other key, and `--clear-set <key>` removes it from the lab. `-`, `_`, `.` and
the case of letters make no difference in a key: `tool_search` is another spelling of
`tool-search`, and is saved under that name.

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

A setting saved by a command that fails, or that does not run the phases that apply
it, such as `taxiway gateway <lab> --set model=<model>`, is applied by the next
`taxiway up <lab>`. That command runs the start phase again, as `taxiway start <lab>`
does: a Claude Code or Codex session is restarted. For Gas Town, agents that already run
keep their settings until they [restart or hand off](../orchestrators/gastown.md). When
the setting selects a release, that `up` first runs the install and verify phases again:
until the install phase is done, `verify` and `start` run on the installed release and
are not recorded as completed. A saved setting alone does not run the workspace phase
again. `taxiway run <lab>` does the same, but asks for `taxiway prepare <lab> --type <type>`
first when a release changed. Give `prepare` the type of the lab: its default is
`claude-code`.

The bootstrap phase installs Node.js 24, with npm and Corepack. A lab created
with another major version keeps it until its bootstrap phase runs again;
`taxiway bootstrap <lab>` runs it at once.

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

When the workspace phase runs again, Taxiway brings source updates into that
local remote without discarding what the lab pushed: branches, tags, pull
request refs and notes. One that the lab changed is kept, even if the source
deletes it, with a warning when the source moves it differently. If the source
already contains the lab's commits, a branch that the lab then moves back can
follow the source again. One that the lab deleted stays deleted, unless
`--repo-ref` selects it. The source version stays available in the lab under
`refs/taxiway/source/`, for example
`git fetch origin refs/taxiway/source/heads/main`.

`refs/taxiway/` is reserved for Taxiway: refs of the source under that name are
not brought in. A ref selected with `--repo-ref`, such as `pull/1/head`, follows
the source in the same way, but its branch in the lab stays if the source deletes
the pull request. On a filesystem that ignores case, as on most Macs, refs whose
names or folders differ only by case are not updated, and Taxiway names them in a
warning.

In a lab created with v0.4.0 or earlier, Taxiway cannot tell which branches the
lab changed. It then only adds newer source commits to existing branches, and
deletes none; a branch that the lab had deleted comes back once. To follow
the source fully, save the lab's work elsewhere, then delete the lab with
`taxiway rm` and create it again.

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

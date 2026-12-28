# Lima

The Lima driver creates one Lima-backed lab per Taxiway lab. It is the preferred
local driver when `limactl` is available.

## Requirements

- `limactl` on `PATH`.
- A host that can run Lima instances.
- Docker, with enough memory for the shared services; see
  [Memory for Docker](../reference/installation.md#memory-for-docker).

Taxiway auto-selects Lima before Docker when both are available.

The shared gateway is not part of the Lima VM. It runs on the host through
Docker and provides Caddy plus per-lab LiteLLM sidecars. Langfuse observability
also runs on the host through Docker when started with `taxiway observe up`.

## Template

The driver renders a Lima VM template into the lab state directory before
running:

```bash
limactl start --name=<id> <rendered-yaml>
```

The rendered YAML is kept with the lab state for debugging.

## Mounts

```mermaid
flowchart LR
  runtime[Runtime assets] --> infra["/lab/infra"]
  runtime --> agents["/lab/agents"]
  runtime --> orch["/lab/orchestrators/<type>"]
  state --> git["/lab/git"]
  state --> recordings["/lab/recordings"]
  internal[Internal lab state] --> work["/lab/work"]
```

The template mounts only the runtime assets needed inside the lab:

- `/lab/infra`
- `/lab/agents`
- `/lab/orchestrators/<type>`
- `/lab/git`
- `/lab/recordings`

`/lab/work` is created inside the lab and is not host-mounted. Workspace
working trees live there, while `/lab/git` remains the host-visible bare remote
mount, where only the lab runs Git
([Workspace Repositories](../reference/concepts.md#workspace-repositories)),
and `/lab/recordings` remains the host-visible recordings mount.

The template intentionally does not define a top-level Lima `users:` block, so
Lima keeps its default host-user mapping.

The template turns off the containerd that Lima installs in the guest by
default, along with its `nerdctl` and BuildKit. The bootstrap phase installs
Docker, which labs use instead. A lab created before this change keeps its
containerd until it is recreated.

## Commands

The driver shells out to `limactl` for lifecycle, copy, shell, and exec
operations. A command starts in `/lab` when Taxiway gives no other directory.
By default, `limactl` does not forward the environment of a command to the guest.
The phase scripts receive theirs as arguments, on Lima and on Docker.

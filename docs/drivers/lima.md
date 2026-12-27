# Lima

The Lima driver creates one Lima-backed lab per Taxiway lab. It is the preferred
local driver when `limactl` is available.

## Requirements

- `limactl` on `PATH`.
- A host that can run Lima instances.

Use Lima 2.3 or later. With earlier versions, the first boot of a lab more often
leaves the guest's login service, `systemd-logind`, in a busy loop: it uses a
whole CPU, each new login waits two minutes, and user services may stop with the
last session
([Lima issue 5570](https://github.com/lima-vm/lima/issues/5570)). The template
checks this service at each start and restarts it when it does not answer. A lab
created before this check gets it only when you recreate the lab.

If a lab still shows this fault, or if `systemctl --user` fails in it, stop it
with `taxiway down <lab>` and start it again with `taxiway up <lab>`. In a Gas
City lab, `taxiway up` can succeed although `systemctl --user` fails and the
user service of its supervisor, `gascity-supervisor.service`, is not active: the
remedy is the same.

Stop the agents' work first. While the login service is stuck, `taxiway down` is
not a clean shutdown: it can take several minutes, then Lima cuts the VM.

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
mount and `/lab/recordings` remains the host-visible recordings mount.

The template intentionally does not define a top-level Lima `users:` block, so
Lima keeps its default host-user mapping.

The template turns off the containerd that Lima installs in the guest by
default, along with its `nerdctl` and BuildKit. The bootstrap phase installs
Docker, which labs use instead. A lab created before this change keeps its
containerd until it is recreated.

## Commands

The driver shells out to `limactl` for lifecycle, copy, shell, and exec
operations.

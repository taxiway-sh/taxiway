# Configuration

Taxiway separates installed runtime assets from mutable user state.

## Runtime Assets

Release installs place runtime assets under:

```text
~/.taxiway/runtime
```

The runtime directory contains files needed to create labs:

- `infra/`
- `agents/`
- `orchestrators/`

Override it with `TAXIWAY_RUNTIME_DIR` when developing from a source checkout.

## Lab State

Lab state defaults to:

```text
~/.taxiway/lab-state
```

Override it with `--state-dir <path>` or `TAXIWAY_LAB_STATE_DIR`.

When running Taxiway from a source checkout, an `.envrc` redirects all state
paths into the checkout — see [Development](../contributing/development.md).

## Drivers

Taxiway supports:

| Driver | Requirement |
|---|---|
| `lima` | `limactl` available on `PATH` |
| `docker` | `docker` on `PATH` and daemon |

Force a driver for one command:

```bash
taxiway up mylab --driver docker
```

Set a default driver for the shell:

```bash
export LAB_DRIVER=docker
taxiway up mylab
```

Driver resolution order is:

1. `--driver <name>`
2. `LAB_DRIVER`
3. auto-detection: Lima when `limactl` is available, then Docker

See [Drivers](../README.md#drivers) for Lima and Docker details.

### Lima startup timeout

Taxiway allows up to 15 minutes for each Lima VM start, on all platforms.
This applies to both lab creation and restarting an existing VM. A ready VM
returns immediately; the timeout is a maximum, not a delay.

Override it for a slow machine or first-time downloads:

```bash
TAXIWAY_LIMA_START_TIMEOUT=20m taxiway up mylab --driver lima
```

The value must be a positive duration such as `90s` or `20m`. Taxiway passes it
to Lima and bounds startup plus guest readiness/preparation, honoring an earlier
caller deadline or cancellation. Native Lima progress appears while startup runs.
On failure, the error retains a bounded output tail, the last reported readiness
stage and the instance name. A timeout does not delete the VM; inspect that
instance with the suggested `limactl list` command before retrying or removing it.

`Running` alone does not prove the guest is ready: an interrupted `taxiway up` or
`taxiway create` can leave a VM that is still booting. The next one waits until
SSH answers and Lima's native boot-completion marker exists, within the same time
limit, before marking creation complete. It stops sooner, with the cause, when
the VM refuses the SSH login for a minute without a break. At the limit, it
reports the unfinished stage with its last failure and keeps the lab. If the
boot is only slow, run `taxiway up <lab>` again, or set a longer
`TAXIWAY_LIMA_START_TIMEOUT`. Otherwise restart the lab with `taxiway down
<lab>`, then `taxiway up <lab>`, or remove it with `taxiway rm <lab> --yes`.

## Gateway

Taxiway starts host-local gateway pieces automatically from lab commands such as
`taxiway up`, `taxiway run`, and `taxiway gateway <lab>`. The gateway path uses
the shared proxy plus one LiteLLM sidecar per lab.

Lab-specific gateway state lives under each lab:

```text
~/.taxiway/lab-state/<lab>/gateway
```

Converted provider auth used by gateways lives under:

```text
~/.taxiway/auth
```

See [Gateway](../how-to/gateway.md).

## Observability

Taxiway can manage an optional Langfuse observability stack:

```bash
taxiway observe up
taxiway observe open
```

Initialize the full host-local runtime with:

```bash
taxiway init
```

`taxiway init` starts the shared proxy and Langfuse. It does not create a lab.

Langfuse is exposed through the Taxiway proxy at
`http://langfuse.localhost:<proxy-port>`. The observability Compose stack does
not publish its own host ports.

Mutable observability state lives under:

```text
~/.taxiway/observability
```

Proxy state lives under:

```text
~/.taxiway/proxy
```

See [Observability](../how-to/observability.md).

## Shell Completion

Generate completion for the installed CLI:

```bash
taxiway completion zsh > ~/.zsh/completions/_taxiway
taxiway completion bash > ~/.bash_completion.d/taxiway
taxiway completion fish > ~/.config/fish/completions/taxiway.fish
```

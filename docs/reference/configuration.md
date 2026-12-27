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

Driver resolution order for a new lab is:

1. `--driver <name>`
2. `LAB_DRIVER`
3. auto-detection: Lima when `limactl` is available, then Docker

An existing lab keeps the driver it was created with, and `taxiway create` refuses
another `--driver` for it.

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

Taxiway completes its commands in Bash, Zsh and Fish. In WSL, follow the steps of
your Linux shell. `taxiway completion <shell> --help` shows the same steps.

After an installation, check it: open a new shell, type `taxiway ` and press Tab
(twice in Bash). The commands are listed.

### Bash

Completion needs Bash 4.2 or later and the
[bash-completion](https://github.com/scop/bash-completion) package, version 2.2 or
later. macOS ships Bash 3.2, which is too old.

The package must be loaded when the shell starts. Many Linux distributions
already do it. If yours does not, add this line to `~/.bashrc`, with the path
that your package manager gives, and open a new shell:

```bash
. /usr/share/bash-completion/bash_completion
```

On macOS, add it also to the file that a new terminal reads: `~/.bash_profile`, or
`~/.bash_login` if you only have that one. A new `~/.bash_profile` makes Bash
ignore `~/.profile`, so copy into it the settings you need. Do not add the line to
`~/.profile`: other shells read it and fail.

Try completion in the current shell:

```bash
source <(taxiway completion bash)
```

Install it for every new shell. bash-completion reads this folder by itself. If
you set `BASH_COMPLETION_USER_DIR`, use the `completions` folder of one of its
directories instead; otherwise, if you set `XDG_DATA_HOME`, use
`$XDG_DATA_HOME/bash-completion/completions`.

```bash
mkdir -p ~/.local/share/bash-completion/completions
taxiway completion bash > ~/.local/share/bash-completion/completions/taxiway.bash
```

### Zsh

Try completion in the current shell:

```zsh
autoload -U compinit && compinit
source <(taxiway completion zsh)
```

Install it for every new shell:

```zsh
mkdir -p ~/.zsh/completions
taxiway completion zsh > ~/.zsh/completions/_taxiway
```

Then add these lines to `~/.zshrc`. `fpath` lists the folders where Zsh looks for
completion scripts, and `compinit` loads what it finds there. If `~/.zshrc`
already runs `compinit` or loads Oh My Zsh, add only the first line, before that:

```zsh
fpath=(~/.zsh/completions $fpath)
autoload -U compinit && compinit
```

### Fish

Try completion in the current shell:

```fish
taxiway completion fish | source
```

Install it for every new shell. Fish reads this folder by itself. If you set
`XDG_CONFIG_HOME`, use `$XDG_CONFIG_HOME/fish/completions` instead.

```fish
mkdir -p ~/.config/fish/completions
taxiway completion fish > ~/.config/fish/completions/taxiway.fish
```

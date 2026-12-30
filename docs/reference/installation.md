# Installation

To get started, install Docker, then install Taxiway. Add Lima when you want
VM-backed labs.

## Prerequisites

- **Docker**, running on your machine, with Docker Compose, for either driver.
- At least **4 GiB of memory for Docker**, for the shared services and one lab;
  see [Memory for Docker](#memory-for-docker).
- **Git** 2.29 or later, for labs with a repository (`--repo`).
- **Lima**, when using the Lima driver; Docker-only labs do not require it.

Already have the prerequisites for your driver? Go straight to
[Install Taxiway](#install-taxiway).

### Memory for Docker

4 GiB is enough for the shared services and one lab. Each further `claude-code`
Docker lab takes about 750 MiB before its agent signs in, and more once it works.
A full [Gas City](../orchestrators/gascity.md) Docker lab uses about 2.2 GiB: give
Docker about 6 GiB for it.

Below 3.5 GiB, commands that start the shared services or a lab's gateway, such
as `taxiway init` and `taxiway up`, print a warning and go on. Docker can report a
little less than its setting, so a setting of exactly 3.5 GiB may also get the
warning.

**Changing the memory stops Docker, and with it Langfuse and running labs.** Do it
when no agent is working:

- **Docker Desktop on macOS or Linux:** set at least 4 GiB under
  **Settings > Resources**, which restarts Docker.
- **Colima, if it has less than 4 GiB:** run `colima stop`, then
  `colima start --memory 4`. With a named profile, add its name to both commands.
- **Docker Engine on Linux:** it uses the memory of the machine; there is nothing
  to set.
- **WSL2:** Docker gets half of the machine's memory by default. Change it only if
  Taxiway warns that Docker has too little: the setting is a limit for everything
  in WSL2, so never put less than you have today. In `%UserProfile%\.wslconfig` on
  Windows, set:

  ```ini
  [wsl2]
  memory=4GB
  ```

  Then run `wsl --shutdown` on Windows. **It stops everything that runs in WSL2,
  in all your distributions**, and closes their terminals. Open your distribution
  again, and start Docker if it does not start by itself.

Afterwards, run `taxiway observe up`, then `taxiway up <lab>` for each lab.

### macOS

Install and open [Docker Desktop](https://docs.docker.com/desktop/setup/install/mac-install/).
For Lima-backed labs, also follow the
[Lima installation guide](https://lima-vm.io/docs/installation/).

### Linux

Follow the [Docker Engine installation guide](https://docs.docker.com/engine/install/)
for your distribution, including the Compose plugin. For Lima-backed labs,
also follow the [Lima installation guide](https://lima-vm.io/docs/installation/),
including QEMU.

### Windows with WSL2

Set up [WSL2](https://learn.microsoft.com/en-us/windows/wsl/install) with your
preferred Linux distribution. Inside that distribution, follow the Linux
instructions above to install Docker and Lima.

Run all the commands below in your WSL2 terminal.

## Install Taxiway

Copy this command into your terminal:

```bash
curl -fsSL https://taxiway.run | sh
```

If your terminal cannot find `taxiway`, add this line to your shell
configuration, then open a new terminal:

```bash
export PATH="$HOME/.local/bin:$PATH"
```

- Zsh: `~/.zshrc`.
- Bash on Linux or WSL2: `~/.bashrc`.
- Bash on macOS: the first of `~/.bash_profile`, `~/.bash_login` and `~/.profile`
  that exists, or a new `~/.bash_profile`. A new terminal does not read
  `~/.bashrc`.

Then initialize Taxiway:

```bash
taxiway init
```

The first run downloads and starts the shared services. This can take a few
minutes.

## Update Taxiway

Run the installation command again. A lab that is running loses its access to
Taxiway's scripts during the update. The agents that already run continue, but
commands such as `taxiway up`, `start`, `verify` and `doctor` stop and tell you to
restart the lab. In Gas Town, a new agent or a handoff also needs these scripts, so
neither can start until then. A lab can also keep the former scripts, and then these
commands only warn.
Restart each running lab when its agents can stop:

```bash
taxiway down <lab>
taxiway up <lab>
```

`taxiway status` marks the running labs whose scripts are missing or differ from the
installed ones. It says nothing about a lab that does not answer in time. A lab that
was created from another runtime directory is marked too, and restarting it changes
nothing.

## Check your installation

```bash
taxiway status
```

Check that Docker is available and the shared services are running.
You can then [choose an orchestrator](../README.md#orchestrators) and create
your first lab.

For a specific release or a different installation directory, see
[Installer options](../contributing/release.md#installer).

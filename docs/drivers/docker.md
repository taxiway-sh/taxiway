# Docker

The Docker driver creates one long-running container per lab. It is useful for
Linux development, CI, and fast end-to-end coverage without requiring Lima.

## Requirements

- `docker` on `PATH`.
- Docker daemon reachable through `docker info`.
- At least 4 GiB of memory for Docker; see
  [Memory for Docker](../reference/installation.md#memory-for-docker).
- Bind mounts visible in detached containers.
- The `ubuntu:24.04` image available locally, or network access for the first
  pull.

Known working storage drivers include `overlay2` and `btrfs`. Docker-in-Docker
setups using `vfs` can break bind-mount visibility; Docker-backed end-to-end
tests skip this case instead of failing.

## Lab Layout

```mermaid
flowchart LR
  repo[Runtime repo] --> infra["Bind mount: /lab/infra read-only"]
  repo --> agents["Bind mount: /lab/agents read-only"]
  repo --> orch["Bind mount: /lab/orchestrators/<type> read-only"]
  git[Host git dir] --> gitMount["Bind mount: /lab/git writable"]
  recordings[Host recordings dir] --> recordingsMount["Bind mount: /lab/recordings writable"]
  labVolume["Docker volume: /lab"] --> container[Lab container]
  labVolume --> work["Internal: /lab/work writable"]
  infra --> container
  agents --> container
  orch --> container
  work --> container
  gitMount --> container
  recordingsMount --> container
```

The driver:

- creates a named Docker volume for `/lab`;
- starts a container with a Taxiway-owned non-root `taxiway` user for lab
  commands, and Docker's init (`--init`) as PID 1 so orphaned guest processes
  are reaped as in a VM;
- installs `sudo`;
- installs a `systemctl` shim: system-manager calls (such as the Docker
  installer's `systemctl enable --now docker`) are logged no-ops, while
  `systemctl --user` fails with `[docker-shim] no systemd user manager in
  container`, so tools never mistake the container for a host with a per-user
  service manager;
- bind-mounts runtime assets read-only at `/lab/infra`, `/lab/agents`, and
  `/lab/orchestrators/<type>`;
- keeps `/lab/work` as internal writable lab state inside the Docker volume;
- bind-mounts the per-lab directory for bare Git remotes at `/lab/git`; only the
  lab runs Git there ([Workspace Repositories](../reference/concepts.md#workspace-repositories));
- bind-mounts the host recordings directory at `/lab/recordings`;
- publishes no port: a dashboard that an orchestrator declares is forwarded from
  Lima labs only.

This matches the Lima driver contract: runtime assets are read-only, while
`/lab/git` and `/lab/recordings` are host-visible writable per-lab state
directories under `.lab-state/<lab>/`. `/lab/work` is writable but remains
internal to the lab for stronger isolation.

Docker labs created before the `--init` change keep `sleep infinity` as PID 1
and the old `systemctl` shim, which reported success for `systemctl --user`;
remove and recreate them (`taxiway rm`, then `taxiway up`) to get the init and
the current shim.

Phase scripts receive `TAXIWAY_GUEST_KIND=container` in Docker labs; see
[Adapter Boundary](../reference/architecture.md#adapter-boundary).

The default image is `ubuntu:24.04`. It follows the tag so lab containers pick
up upstream image patch updates when Docker pulls the image.

`taxiway rm` may also start a short-lived container of this image, without
network access: on native Linux, it deletes what the lab wrote in `/lab/git` and
`/lab/recordings` when those files belong to another user ID than yours. If the
image is no longer there, Docker pulls it again.

Manual pull:

```bash
docker pull ubuntu:24.04
```

Docker driver test coverage (unit tests and the end-to-end suite) is documented
in [Testing](../contributing/testing.md).

## Troubleshooting

### `failed to mount overlay`

This usually means the host cannot use `overlay2`, often because Docker is
running inside an unprivileged container. Use a standard Linux host, Docker
Desktop, or a GitHub Actions `ubuntu-latest` runner.

### Orphan Containers

The end-to-end tests clean up when they end, but a killed run leaves containers,
volumes, networks and its folder of files behind. The next end-to-end run removes them.
To remove them without running a test:

```bash
make test-e2e-clean-list  # shows what would be removed, and removes nothing
make test-e2e-clean
```

Both look only at end-to-end runs that have ended. Your labs, other runs in progress and
every resource that does not belong to an ended run stay. When something of an ended run
is left, because Docker does not answer, a removal fails or the command cannot tell whose
resource it is, the command says so, keeps the run's files and exits with an error.

- It finds the runs in the temporary directory of your session (`TMPDIR`): run it with
  the same one as the interrupted tests. With another Docker daemon than theirs, it
  leaves them and fails. If that daemon no longer exists, or if the run did not record
  it, delete by hand the folder that the command names.
- On native Linux, files that a lab's user wrote in the lab's shared folders can need a
  short-lived container to be deleted. It uses the image of the labs, which is never
  pulled for this: without it, the command keeps the run and names the folder.
- The list does not name the anonymous volumes that go with the run's containers.
- The proxy's own container is not covered yet. When one is left, the command prints
  how to remove it, once only since the run's files then go; this is not an error.
- A killed run stays in progress until the last command that it started has ended, such
  as a `docker compose up` that still pulls images. The command names the run and leaves
  it: run it again later. If the run never ends, `lsof <folder>/run.lock` lists the
  processes that still hold it.
- It names, and leaves, a run that may still be in progress because it carries no mark,
  such as one from before this command existed.
- Some tests also use temporary folders of their own, which a killed run leaves behind.

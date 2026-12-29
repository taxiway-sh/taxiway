# Recordings

Taxiway can record a lab session so you can replay or analyze what happened
during an orchestrator run.

Recordings use the same session target as `taxiway shell <lab>`. Cast files and
their index are stored on the host under the lab state directory and mounted
inside the lab at `/lab/recordings`.

## Prerequisites

Before starting a recording:

- the lab must exist;
- the lab session target must be running;
- `asciinema` and `tmux` must be available inside the lab runtime;
- with asciinema 3.x, `setpriv` must be available too. It is part of util-linux,
  which Ubuntu includes.

If `asciinema` or `tmux` is missing, run `taxiway bootstrap <lab>`.

Bootstrap installs asciinema 3.2.1, on `x86_64` and `aarch64`. When it cannot
download that version, when the file does not match its pinned digest, when the
program does not run in the lab, or on another architecture, it warns and keeps
the installed asciinema, or installs the one of the distribution. A lab that has
asciinema 2.x keeps recording with it, and gets the new version at its next
`taxiway bootstrap <lab>`. If another asciinema comes first in `PATH`, bootstrap
warns and recordings use that one. Without a network, bootstrap can wait about
two minutes before it gives up on this download, each time that it runs. A very
slow download can take up to 10 minutes.

## Start A Recording

Start a recording for a lab:

```bash
taxiway record start mylab
```

Give the recording a stable name when you want to refer to it later:

```bash
taxiway record start mylab --name delivery-run
```

Only one recording can be active for a lab at a time. Stop the active recording
before starting another one.

The recorder attaches to the lab session in read-only mode. The size of the
recording depends on the asciinema version of the lab and on who uses the session:

| At the start | Size of the recording | Lab session |
|---|---|---|
| No terminal attached | 160x48 with the status line: 47 of the 48 rows of the session | Resized to 160x48 |
| Terminal attached, asciinema 3.x | Size of the session, plus its status line | Unchanged |
| Terminal attached, asciinema 2.x | Set by tmux from the attached terminals | Resized to 160x48 |

When you later open the lab shell, Taxiway resizes the live shell and active
recordings to match your terminal. From then on, the status line takes one row of
the recording: with a 220x60 terminal, it shows 59 of the 60 rows of the session.
Recordings use the asciicast v2 format.

## Stop A Recording

Stop the latest active recording:

```bash
taxiway record stop mylab
```

Omit `--name` to stop the latest active recording. Taxiway detaches only the
recorder’s client, independently of tmux key bindings, and waits for the recorder
to end before marking the entry stopped. A timeout leaves it active for retry.

Or stop a recording by name:

```bash
taxiway record stop mylab --name delivery-run
```

If the recorder session has disappeared or the lab is stopped, `record stop`
reconciles the index, preserves the cast file and warns that the cast can miss what
followed. `record rm --force` can also
recover these entries, but removes the cast. Inspection or transport failures
leave the entry active so they can be retried safely.

Recording entries are saved before the recorder starts. If a start fails, use
`record stop` to recover the entry before starting another recording.

Stopped recordings can be listed, replayed in the browser player, analyzed, or
removed.

## List Recordings

List recordings for one lab:

```bash
taxiway record list mylab
```

List recordings across all labs:

```bash
taxiway record list
```

The columns are, in order, `NAME`, `STATE`, `STARTED`, `STOPPED`, `CAST` and
`ID`. The global list adds `LAB` first. An ID is unique; a name is not, so scripts
should use the ID with `record rm --id`. Times are in UTC, and `-` means that there
is no value. The state `ended` means that the recorder is gone although nobody ran
`record stop`: it ends with the session it records, for example when
`taxiway start` or `taxiway up --from start --force` restarts the agent, or when
the lab stops. What followed is not in the cast. Run `record stop` to close the
entry, then start a new recording. When something else kills the tmux session of
the recorder, the last line of the cast can be cut: the browser player leaves out
such a line, and still refuses a cast that is broken elsewhere. Global listing warns by lab name when an index cannot be read and
continues with the healthy labs.

An index entry is invalid when its ID is missing or malformed, when it names
another lab, when its cast path is not one that `record start` writes for this
lab, when its host and lab cast paths disagree, or when its cast is a symbolic
link. The commands below never open what such an entry points to:

| Command | With an invalid entry |
|---|---|
| `record list <lab>` | Shows the other recordings, reports the entry, exits 1 |
| `record list` | Shows the other recordings and prints a warning |
| `record stop`, `record rm` | Refuses that entry; the others can be stopped or removed |
| `record start` | Refuses only if the entry is marked active |
| `record analyze` | Refuses to run, even for another recording |

`record player` does not read the index with these checks. No command corrects
or removes an invalid entry. The message names the index file: correct or delete
the entry there. When the file is not valid JSON or a field has the wrong type,
the whole index is refused.

## After A Move

Saved recordings stay usable after you move the state directory with its
contents. Taxiway looks for each cast by its file name, only in the lab's
recordings directory.

New recordings are different. A lab keeps the paths of the host folders that it
was created with. What `record start` does after a move depends on the driver, on
the host, and on whether the lab was restarted:

| `record start` | What it means |
|---|---|
| Starts, and the cast appears | The lab uses the new place. This can happen with Docker on Linux while a lab keeps running, if the state directory was renamed on the same file system. It ends when the lab restarts |
| Warns that the cast is not visible yet | If the file does not appear, the lab writes to the old place. Run `record stop` to close the entry |
| Exits 1: the lab cannot write to its recordings folder | For example, Docker on Linux created the old folder again when the lab started, owned by root |
| Starts without a warning, but no cast appears | The lab could not create the cast. Run `record stop` to close the entry |

To record in this lab again, put the state directory back. These steps were tried
on Linux, with one Docker lab (ARM) and one Lima lab that were stopped during the
move and restarted with `taxiway create`. They have not been tried on macOS, or
after a move while the lab runs. They cover recordings only, not the other uses of
the state directory. Do not follow them if you created a lab since the move: that
lab uses the new path.

1. Stop every lab with `taxiway down <lab>`: the state directory holds them all.
2. Look at the old path. If it exists again, look at what it holds: labs may have
   written recordings and Git pushes there. Do not delete it, and do not move
   anything over it. Rename it, for example to `<old path>.aside`; when root owns
   it, this can need `sudo`.
3. Check that nothing is left at the old path, then move the state directory back
   there. If you select it with `--state-dir` or `TAXIWAY_LAB_STATE_DIR`, use the
   old path again.
4. If the folder set aside holds casts, copy them to the `recordings` folder of
   the same lab without replacing a file; on Linux this can need `sudo` too,
   because the lab's user can own that folder. Keep the folder set aside: its
   `git` folders can hold pushes that exist nowhere else.
5. Start each lab with `taxiway up <lab>`.

Do not use `taxiway rm` for this: it deletes the lab with its recordings and work.

## Replay Recordings

Serve the browser player for a lab:

```bash
taxiway record player mylab
```

By default Taxiway writes `index.html` into the lab recordings directory, starts
a local HTTP server, and opens the player in the browser. The default player
port is allocated per lab and stored in lab state, so multiple lab players can
run side by side.

Useful options:

| Option | Description |
|---|---|
| `--port <port>` | Use a specific local port |
| `--no-open` | Print the URL without opening the browser |
| `--write-only` | Write `index.html` without starting the HTTP server |

The player reads `recordings.json` and local `.cast` files from the recordings
directory. Its pinned asciinema-player bundle is served locally with its license;
playback needs no CDN or internet connection.

## Analyze Recordings

Analyze stopped recordings with a local agent runner:

```bash
taxiway record analyze mylab
```

Analyze one named recording:

```bash
taxiway record analyze mylab --record delivery-run
```

When several recordings have that name, pass the ID shown by `record list`
instead.

Taxiway generates an analysis prompt and runs it with the configured local
runner.

Taxiway reads casts within the lab's recordings directory before handing them to
an agent. Local runners receive private snapshots which are removed when the
analysis ends; `--prompt-only` includes the captured contents in its output.
Both modes reject recordings outside that directory and symbolic links. Missing
casts must be recovered or removed before analysis.

Use interactive mode when you want to keep working with the agent after the
initial analysis:

```bash
taxiway record analyze mylab --record delivery-run --interactive
```

In this mode, Taxiway opens the selected runner in its native interactive UI
with the recording analysis prompt already loaded. After the first answer, you
can ask follow-up questions, request more detail about a suspicious step,
compare the terminal timeline with the expected workflow, or ask the agent to
focus on setup, tooling, or orchestration issues visible in the recording.

Interactive mode is useful when the first analysis points to several possible
causes and you want to investigate them without manually rebuilding the prompt
or copying cast file references.

Supported runners:

| Runner | CLI |
|---|---|
| `codex` | local Codex CLI |
| `claude-code` | local Claude Code CLI |

Useful options:

| Option | Description |
|---|---|
| `--runner <name>` | Select `codex` or `claude-code` for this run |
| `--prompt-only` | Print the generated prompt with captured recording contents |
| `--interactive` | Open the selected runner in its native interactive UI |
| `--detail summary\|full` | Control analysis detail |
| `--language <code>` | Request an output language, such as `en` or `fr` |
| `--pretty` | Render the final Markdown analysis for the terminal |

Use `TAXIWAY_ANALYZE_RUNNER` to set the default runner when `--runner` is not
provided.

## Remove A Recording

Remove a stopped recording and its cast file:

```bash
taxiway record rm mylab delivery-run
```

Each start gets a unique ID, including repeated starts with the same name in
one second. Names must be unique for removal. If a name appears more than once, select
the ID shown by `record list`:

```bash
taxiway record rm mylab --id '<ID-from-record-list>'
```

Taxiway saves the index before deleting the cast. A failed index save preserves
the cast. If the cast cannot be deleted, the command exits 1 and names the file,
and the recording stays listed. Solve the cause, then run the command that the
message gives. A cast that no longer exists is not an error.

Active recordings are protected by default. Use `--force` only when you want
Taxiway to stop the active recorder process and remove the recording in one
operation:

```bash
taxiway record rm mylab delivery-run --force
```

## Troubleshooting

If `record start` says that the lab cannot write to `/lab/recordings`, check first
whether the state directory moved since the lab was created: see
[After A Move](#after-a-move). Only a lab that never had this folder needs to be
created again, and `taxiway rm` deletes the former one with its recordings and
work.

If analysis reports that no stopped recordings exist, stop the active recording
first or select a stopped recording with `--record`.

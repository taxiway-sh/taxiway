package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/recording"
)

func buildRecordTestRoot(t *testing.T) (*cobra.Command, *RootState, *driver.MockDriver, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	root, state, _, _ := buildTestRoot(t)
	mock, ok := state.Driver.(*driver.MockDriver)
	require.True(t, ok)
	root.AddCommand(newRecordCmd(state))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	return root, state, mock, &stdout, &stderr
}

func createRecordLab(t *testing.T, state *RootState, mock *driver.MockDriver, lab, orch string) {
	t.Helper()
	ctx := context.Background()
	id := config.IDOf(lab)
	require.NoError(t, mock.Create(ctx, id, driver.CreateOptions{Lab: lab, Orch: orch}))
	require.NoError(t, mock.WriteLabRef(ctx, id, config.LabRef{
		Lab:    lab,
		Orch:   orch,
		Driver: mock.Name(),
	}))
	require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "orchestrators", orch), 0o755))
}

func TestRecordHelpIsRegistered(t *testing.T) {
	root, _, _, stdout, stderr := buildRecordTestRoot(t)

	out, errOut, err := execRoot(t, root, stdout, stderr, "record", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "Manage lab recordings")
	require.Contains(t, out, "start")
	require.Contains(t, out, "stop")
	require.Contains(t, out, "list")
	require.Contains(t, out, "rm")
	require.Contains(t, out, "player")
	require.Contains(t, out, "analyze")
	require.Empty(t, errOut)
}

func TestRecordPlayerHelpDocumentsNoOpen(t *testing.T) {
	root, _, _, stdout, stderr := buildRecordTestRoot(t)

	out, errOut, err := execRoot(t, root, stdout, stderr, "record", "player", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "Serve the browser player")
	require.Contains(t, out, "no-open")
	require.Contains(t, out, "stable per lab")
	require.NotContains(t, out, "default 8000")
	require.Empty(t, errOut)
}

func TestRecordRmHelpDocumentsForce(t *testing.T) {
	root, _, _, stdout, stderr := buildRecordTestRoot(t)

	out, errOut, err := execRoot(t, root, stdout, stderr, "record", "rm", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "Remove a lab recording")
	require.Contains(t, out, "--name")
	require.Contains(t, out, "Removal is explicit")
	require.Contains(t, out, "force")
	require.Empty(t, errOut)
}

func TestRecordStopHelpDocumentsDefaultLatest(t *testing.T) {
	root, _, _, stdout, stderr := buildRecordTestRoot(t)

	out, errOut, err := execRoot(t, root, stdout, stderr, "record", "stop", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "Stop a running lab recording")
	require.Contains(t, out, "When --name is omitted, Taxiway stops the latest active recording")
	require.Contains(t, out, "--name")
	require.NotContains(t, out, "--latest")
	require.Empty(t, errOut)
}

func TestRecordStartUsesDefaultShellTarget(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)

	var commands [][]string
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		commands = append(commands, slices.Clone(req.Argv))
		return driver.MockExecResponse{ExitCode: 0}
	}

	out, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)
	require.Contains(t, out, "Recording started")
	require.Contains(t, out, "walkthrough")
	require.Contains(t, joinedCommands(commands), "tmux has-session -t sampleorch")
	require.Contains(t, joinedCommands(commands), "asciinema rec --overwrite")
	require.NotContains(t, joinedCommands(commands), "=taxiway-record-")
	require.Contains(t, joinedCommands(commands), "tmux attach-session -f read-only,ignore-size -t sampleorch")
	require.Contains(t, joinedCommands(commands), "/lab/recordings/")
	require.Contains(t, joinedCommands(commands), "test -d '/lab/recordings'")
	require.NotContains(t, joinedCommands(commands), "mkdir -p /lab/recordings")
	require.NotContains(t, joinedCommands(commands), "/lab/work/recordings")
	require.Contains(t, out, filepath.Join(stateDir, "demo", "recordings"))
	require.NotContains(t, out, filepath.Join(stateDir, "demo", "work", "recordings"))
	require.NotContains(t, joinedCommands(commands), "gastown")
}

func TestRecordStartUsesStableRecordingSizeAndResizesTargetTmux(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")

	var commands [][]string
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		commands = append(commands, slices.Clone(req.Argv))
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)

	joined := joinedCommands(commands)
	resizeCommand := fmt.Sprintf("tmux resize-window -t sampleorch -x %d -y %d", recordingDefaultCols, recordingDefaultRows)
	startCommand := fmt.Sprintf("tmux new-session -d -x %d -y %d -s", recordingDefaultCols, recordingDefaultRows)
	require.Contains(t, joined, resizeCommand)
	require.Contains(t, joined, startCommand)
	require.Less(t, strings.Index(joined, resizeCommand), strings.Index(joined, startCommand), "target tmux must be resized before recorder starts")
	require.Contains(t, joined, "tmux attach-session -f read-only,ignore-size -t sampleorch")
}

func TestRecordStartAdaptsToAsciinemaAndToTheSession(t *testing.T) {
	const (
		asciinema2 = "usage: asciinema rec [-h] [--stdin] [--append] [--raw] [--overwrite]"
		asciinema3 = "Usage: asciinema record [OPTIONS] <PATH>\n  -f, --output-format <FORMAT>\n  --window-size <COLSxROWS>"
		v2Format   = "asciinema rec --overwrite --output-format asciicast-v2 -c"
		oldCommand = "asciinema rec --overwrite -c"
		person     = "attached,focused,UTF-8 "
		recorder   = "attached,focused,ignore-size,read-only,UTF-8 "
	)
	for name, test := range map[string]struct {
		help, profile, session string
		sessionExit            int
		command                string
		cols, rows             int
		resizes                bool
	}{
		"asciinema 2":                       {help: asciinema2, session: person + "220 60 on", command: oldCommand, cols: 160, rows: 48, resizes: true},
		"asciinema 3, nobody attached":      {help: asciinema3, command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, terminal":             {help: asciinema3, session: person + "220 60 on\n", command: v2Format, cols: 220, rows: 61},
		"asciinema 3, two small terminals":  {help: asciinema3, session: person + "80 24 on\n" + person + "80 24 on\n", command: v2Format, cols: 80, rows: 25},
		"asciinema 3, only a recorder left": {help: asciinema3, session: recorder + "160 48 on\n", command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, recorder and person":  {help: asciinema3, session: recorder + "220 60 on\n" + person + "220 60 on\n", command: v2Format, cols: 220, rows: 61},
		"asciinema 3, login profile":        {help: asciinema3, session: "Welcome to the lab\n1 2 3 on\n\n" + person + "220 60 on\n", command: v2Format, cols: 220, rows: 61},
		"asciinema 3, profile, no newline":  {help: asciinema3, profile: "Welcome to the lab", session: person + "220 60 on\n", command: v2Format, cols: 220, rows: 61},
		"asciinema 3, only a login profile": {help: asciinema3, session: "Welcome to the lab\n1 2 3 on\n", command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, no status line":       {help: asciinema3, session: person + "220 60 off\n", command: v2Format, cols: 220, rows: 60},
		"asciinema 3, two status lines":     {help: asciinema3, session: person + "220 60 2\n", command: v2Format, cols: 220, rows: 62},
		"asciinema 3, tmux fails":           {help: asciinema3, session: person + "220 60 on\n", sessionExit: 1, command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, not a size":           {help: asciinema3, session: person + "220 $(id) on", command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, not a status":         {help: asciinema3, session: person + "220 60 $(id)", command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, size of no tmux":      {help: asciinema3, session: person + "0 99999 on", command: v2Format, cols: 160, rows: 48, resizes: true},
		"asciinema 3, too many answers":     {help: asciinema3, session: person + "220 60 on 1", command: v2Format, cols: 160, rows: 48, resizes: true},
	} {
		t.Run(name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildRecordTestRoot(t)
			createRecordLab(t, state, mock, "demo", "sampleorch")
			var commands [][]string
			mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
				commands = append(commands, slices.Clone(req.Argv))
				switch command := strings.Join(req.Argv, " "); {
				case command == "asciinema rec --help":
					return driver.MockExecResponse{Stdout: test.help}
				case strings.HasPrefix(command, "/bin/sh -c echo; exec tmux list-clients -t 'sampleorch' -F "):
					return driver.MockExecResponse{Stdout: test.profile + "\n" + test.session, ExitCode: test.sessionExit}
				}
				return driver.MockExecResponse{}
			}
			_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "size")
			require.NoError(t, err)
			joined := joinedCommands(commands)
			size := fmt.Sprintf("-x %d -y %d", test.cols, test.rows)
			require.Contains(t, joined, test.command)
			require.Contains(t, joined, "tmux new-session -d "+size+" -s")
			// tmux may ignore the size of a new session: the recorder sets it itself.
			fit := fmt.Sprintf(`%s 2>/dev/null || true; i=0; until test "$(stty size)" = "%d %d"`, size, test.rows, test.cols)
			if test.help == asciinema3 {
				require.Contains(t, joined, fit)
				require.Less(t, strings.Index(joined, fit), strings.Index(joined, test.command))
				// The recorder ends with its shell, which has to stay its parent.
				require.Contains(t, joined, "done; setpriv --pdeathsig KILL "+test.command)
				require.Contains(t, joined, `.cast'\''; exit $?'`)
			} else {
				require.NotContains(t, joined, "setpriv")
				require.NotContains(t, joined, "stty size")
			}
			require.Contains(t, joined, "tmux attach-session -f read-only,ignore-size -t sampleorch")
			require.NotContains(t, joined, "--window-size")
			if test.resizes {
				require.Contains(t, joined, "tmux resize-window -t sampleorch "+size)
			} else {
				require.NotContains(t, joined, "tmux resize-window -t sampleorch")
			}
		})
	}
}

func TestRecordStartSavesNothingWhenAsciinemaCannotBeChecked(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Join(req.Argv, " ") == "asciinema rec --help" {
			return driver.MockExecResponse{ExitCode: 126}
		}
		return driver.MockExecResponse{}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "size")
	require.ErrorContains(t, err, "cannot check asciinema: exit code 126\nIf asciinema is broken in the lab, run: ")
	idx, err := recording.NewStore(state.Flags.StateDir, "demo").Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordStartSavesNothingWhenARecorderCouldOutliveItsSession(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		switch strings.Join(req.Argv, " ") {
		case "asciinema rec --help":
			return driver.MockExecResponse{Stdout: "  -f, --output-format <FORMAT>"}
		case "/bin/sh -c setpriv --pdeathsig KILL true; exit $?": // The shell has to stay its parent.
			return driver.MockExecResponse{ExitCode: 127}
		}
		return driver.MockExecResponse{}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "size")
	require.ErrorContains(t, err, "cannot run setpriv --pdeathsig in the lab: exit code 127. Recording with asciinema 3 needs it, from the util-linux package")
	require.NotContains(t, err.Error(), "bootstrap", "another bootstrap does not install setpriv")
	idx, err := recording.NewStore(state.Flags.StateDir, "demo").Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordStartUsesManifestShellCommand(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "customorch")
	require.NoError(t, os.WriteFile(filepath.Join(state.RepoDir, "orchestrators", "customorch", "manifest.yaml"), []byte("name: customorch\nshell:\n  command: [\"custom\", \"attach\", \"--main\"]\n"), 0o644))

	var commands [][]string
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		commands = append(commands, slices.Clone(req.Argv))
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "custom")
	require.NoError(t, err)
	require.Contains(t, joinedCommands(commands), "custom attach --main")
}

func TestRecordStartFailsWhenAnyRecordingIsAlreadyActive(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "first")
	require.NoError(t, err)

	_, _, err = execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "second")
	require.Error(t, err)
	require.Contains(t, err.Error(), "recording \"first\" is already active for lab \"demo\"")
	require.Contains(t, err.Error(), "stop it before starting a new one")
}

func TestRecordStartFailsWhenShellTargetMissing(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "tmux has-session") {
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo")
	require.Error(t, err)
	require.Contains(t, err.Error(), `lab "demo" shell session "sampleorch" is not running`)
	require.Contains(t, err.Error(), "tmux session may have been closed")
	require.Contains(t, err.Error(), "taxiway up demo --from start --force")
	require.Contains(t, err.Error(), "taxiway doctor demo")
}

func TestRecordListShowsNoRecordings(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")

	out, _, err := execRoot(t, root, stdout, stderr, "record", "list", "demo")
	require.NoError(t, err)
	require.Contains(t, out, "(no recordings found)")
}

func TestRecordListLsAlias(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")

	out, _, err := execRoot(t, root, stdout, stderr, "record", "ls", "demo")
	require.NoError(t, err)
	require.Contains(t, out, "(no recordings found)")
}

func TestRecordListAllShowsRecordingsForAllLabs(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "alpha", "sampleorch")
	createRecordLab(t, state, mock, "beta", "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 0}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "alpha", "--name", "demo-alpha")
	require.NoError(t, err)
	_, _, err = execRoot(t, root, stdout, stderr, "record", "start", "beta", "--name", "demo-beta")
	require.NoError(t, err)

	out, _, err := execRoot(t, root, stdout, stderr, "record", "list")
	require.NoError(t, err)
	require.Contains(t, out, "LAB")
	require.Contains(t, out, "alpha")
	require.Contains(t, out, "demo-alpha")
	require.Contains(t, out, "beta")
	require.Contains(t, out, "demo-beta")
}

func TestRecordListAllAlignsLongLabNames(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	lab := "recording-lab-with-long-name"
	createRecordLab(t, state, mock, lab, "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 0}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", lab, "--name", "demo")
	require.NoError(t, err)

	out, _, err := execRoot(t, root, stdout, stderr, "record", "list")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2)
	headerNameIdx := strings.Index(lines[0], "NAME")
	rowNameIdx := strings.Index(lines[1], "demo")
	require.NotEqual(t, -1, headerNameIdx)
	require.Equal(t, headerNameIdx, rowNameIdx, out)
}

func TestRecordStopWithoutNameStopsLatestActiveRecording(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = recordingLifecycleResponder()
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)

	var stopCommands [][]string
	respond := recordingLifecycleResponder()
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		stopCommands = append(stopCommands, slices.Clone(req.Argv))
		return respond("", req)
	}
	out, _, err := execRoot(t, root, stdout, stderr, "record", "stop", "demo")
	require.NoError(t, err)
	require.Contains(t, out, "Recording stopped")
	require.Contains(t, joinedCommands(stopCommands), "tmux detach-client")
	require.NotContains(t, joinedCommands(stopCommands), "C-b d")

	out, _, err = execRoot(t, root, stdout, stderr, "record", "list", "demo")
	require.NoError(t, err)
	require.Contains(t, out, "stopped")
	require.Contains(t, out, "-walkthrough-")
	require.Contains(t, out, ".cast")
	require.NotContains(t, out, filepath.Join(state.Flags.StateDir, "demo", "recordings"))
}

func TestRecordRmDeletesStoppedRecordingAndCast(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = recordingLifecycleResponder()
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)
	_, _, err = execRoot(t, root, stdout, stderr, "record", "stop", "demo", "--name", "walkthrough")
	require.NoError(t, err)

	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	store := recording.NewStore(stateDir, "demo")
	idx, err := store.Load()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 1)
	castPath := idx.Sessions[0].CastPathHost
	require.NoError(t, os.WriteFile(castPath, []byte("cast"), 0o644))

	out, _, err := execRoot(t, root, stdout, stderr, "record", "rm", "demo", "--name", "walkthrough")
	require.NoError(t, err)
	require.Contains(t, out, "Recording removed: walkthrough")
	require.NoFileExists(t, castPath)

	idx, err = store.Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordRmRefusesActiveRecording(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 0}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)

	_, _, err = execRoot(t, root, stdout, stderr, "record", "rm", "demo", "--name", "walkthrough")
	require.Error(t, err)
	require.Contains(t, err.Error(), "recording \"walkthrough\" is active")
	require.Contains(t, err.Error(), "stop it before removing it")
}

func TestRecordRmForceStopsActiveRecordingThenDeletesIt(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = recordingLifecycleResponder()
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)

	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	store := recording.NewStore(stateDir, "demo")
	idx, err := store.Load()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 1)
	castPath := idx.Sessions[0].CastPathHost
	require.NoError(t, os.WriteFile(castPath, []byte("cast"), 0o644))

	var removeCommands [][]string
	respond := recordingLifecycleResponder()
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		removeCommands = append(removeCommands, slices.Clone(req.Argv))
		return respond("", req)
	}
	out, _, err := execRoot(t, root, stdout, stderr, "record", "rm", "demo", "--name", "walkthrough", "--force")
	require.NoError(t, err)
	require.Contains(t, out, "Recording removed: walkthrough")
	require.Contains(t, joinedCommands(removeCommands), "tmux detach-client")
	require.NotContains(t, joinedCommands(removeCommands), "C-b d")
	require.NoFileExists(t, castPath)

	idx, err = store.Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordListAllShowsCastBasename(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 0}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "walkthrough")
	require.NoError(t, err)

	out, _, err := execRoot(t, root, stdout, stderr, "record", "list")
	require.NoError(t, err)
	require.Contains(t, out, "demo")
	require.Contains(t, out, "walkthrough")
	require.Contains(t, out, ".cast")
	require.NotContains(t, out, filepath.Join(state.Flags.StateDir, "demo", "recordings"))
}

func TestRecordPlayerWriteOnlyWritesIndex(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	recordingsDir := filepath.Join(stateDir, "demo", "recordings")
	require.NoError(t, os.MkdirAll(recordingsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(recordingsDir, "recordings.json"), []byte(`{"sessions":[]}`+"\n"), 0o644))

	out, _, err := execRoot(t, root, stdout, stderr, "record", "player", "demo", "--write-only")
	require.NoError(t, err)
	require.Contains(t, out, "Recording player ready")
	require.Contains(t, out, "\n\n")
	require.Contains(t, out, "  Player:")
	require.Contains(t, out, "  Recordings:")
	require.Contains(t, out, filepath.Join(recordingsDir, "index.html"))
	require.Contains(t, out, recordingsDir)

	data, err := os.ReadFile(filepath.Join(recordingsDir, "index.html"))
	require.NoError(t, err)
	require.Contains(t, string(data), `fetch("recordings.json"`)
}

func TestRecordPlayerPortAllocatesStablePortPerLab(t *testing.T) {
	stateDir := t.TempDir()

	port, err := recordPlayerPort(stateDir, "demo", 0, false)
	require.NoError(t, err)
	require.NotZero(t, port)

	again, err := recordPlayerPort(stateDir, "demo", 0, false)
	require.NoError(t, err)
	require.Equal(t, port, again)

	data, err := os.ReadFile(filepath.Join(stateDir, "demo", recordPlayerPortFile))
	require.NoError(t, err)
	require.Contains(t, string(data), fmt.Sprintf("%d", port))
}

func TestRecordPlayerPortSkipsPortsAllocatedToOtherLabs(t *testing.T) {
	stateDir := t.TempDir()
	alphaPort, err := recordPlayerPort(stateDir, "alpha", 0, false)
	require.NoError(t, err)

	betaPort, err := recordPlayerPort(stateDir, "beta", 0, false)
	require.NoError(t, err)
	require.NotEqual(t, alphaPort, betaPort)
}

func TestRecordPlayerPortUsesExplicitPortWithoutPersisting(t *testing.T) {
	stateDir := t.TempDir()

	port, err := recordPlayerPort(stateDir, "demo", 8123, false)
	require.NoError(t, err)
	require.Equal(t, 8123, port)

	require.NoFileExists(t, filepath.Join(stateDir, "demo", recordPlayerPortFile))
}

func joinedCommands(commands [][]string) string {
	parts := make([]string, 0, len(commands))
	for _, cmd := range commands {
		parts = append(parts, strings.Join(cmd, " "))
	}
	return strings.Join(parts, "\n")
}

func TestRecordRecovery(t *testing.T) {
	for _, stoppedLab := range []bool{false, true} {
		for _, remove := range []bool{false, true} {
			t.Run(fmt.Sprintf("stopped=%t/remove=%t", stoppedLab, remove), func(t *testing.T) {
				root, state, mock, stdout, stderr := buildRecordTestRoot(t)
				createRecordLab(t, state, mock, "demo", "sampleorch")
				mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse { return driver.MockExecResponse{} }
				_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "recovery")
				require.NoError(t, err)
				store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "demo")
				idx, err := store.Load()
				require.NoError(t, err)
				cast := idx.Sessions[0].CastPathHost
				require.NoError(t, os.WriteFile(cast, []byte("recorded evidence"), 0600))
				mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
					require.NotContains(t, strings.Join(req.Argv, " "), "send-keys")
					return driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}
				}
				if stoppedLab {
					require.NoError(t, mock.Stop(context.Background(), config.IDOf("demo")))
				}
				args := []string{"record", "stop", "demo"}
				if remove {
					args = []string{"record", "rm", "demo", "--name", "recovery", "--force"}
				}
				_, _, err = execRoot(t, root, stdout, stderr, args...)
				require.NoError(t, err)
				idx, err = store.Load()
				require.NoError(t, err)
				if remove {
					require.Empty(t, idx.Sessions)
					require.NoFileExists(t, cast)
				} else {
					require.Equal(t, recording.StateStopped, idx.Sessions[0].State)
					data, err := os.ReadFile(cast)
					require.NoError(t, err)
					require.Equal(t, "recorded evidence", string(data))
				}
			})
		}
	}
}

func TestRecordingWhoseRecorderIsGoneIsShownAsEnded(t *testing.T) {
	present := driver.MockExecResponse{}
	gone := driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}
	for name, tc := range map[string]struct {
		probe      driver.MockExecResponse
		stoppedLab bool
		want       string
	}{
		"recorder running":      {probe: present, want: "recording"},
		"recorder gone":         {probe: gone, want: "ended"},
		"lab stopped":           {probe: present, stoppedLab: true, want: "ended"},
		"inspection impossible": {probe: driver.MockExecResponse{Err: fmt.Errorf("transport unavailable")}, want: "recording"},
	} {
		t.Run(name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildRecordTestRoot(t)
			createRecordLab(t, state, mock, "demo", "sampleorch")
			mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse { return present }
			_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "evidence")
			require.NoError(t, err)
			// The agent was restarted: its session is there, the recorder's is not.
			mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
				if strings.Contains(strings.Join(req.Argv, " "), "taxiway-record-") {
					return tc.probe
				}
				return present
			}
			if tc.stoppedLab {
				require.NoError(t, mock.Stop(context.Background(), config.IDOf("demo")))
			}

			for _, args := range [][]string{{"record", "list", "demo"}, {"record", "list"}} {
				out, _, err := execRoot(t, root, stdout, stderr, args...)
				require.NoError(t, err)
				require.Regexp(t, `evidence\s+`+tc.want+`\s`, out)
			}
			idx, err := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "demo").Load()
			require.NoError(t, err)
			require.Equal(t, recording.StateRecording, idx.Sessions[0].State, "listing changes nothing")
			if tc.want != "ended" {
				return
			}
			if !tc.stoppedLab {
				_, _, err = execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "next")
				require.ErrorContains(t, err, "ended without record stop")
			}
			_, warning, err := execRoot(t, root, stdout, stderr, "record", "stop", "demo")
			require.NoError(t, err)
			require.Contains(t, warning, `the tmux session of recording "evidence" was already closed`)
		})
	}
}

func TestRecordStartPersistsBeforeLaunch(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	launched := false
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "asciinema rec --overwrite") {
			idx, err := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "demo").Load()
			require.NoError(t, err)
			require.Len(t, idx.Sessions, 1)
			require.Equal(t, recording.StateRecording, idx.Sessions[0].State)
			launched = true
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "recovery")
	require.Error(t, err)
	require.True(t, launched)
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}
	}
	_, _, err = execRoot(t, root, stdout, stderr, "record", "stop", "demo")
	require.NoError(t, err)
}

func TestRecordStopKeepsStateOnInspectionFailure(t *testing.T) {
	for _, response := range []driver.MockExecResponse{
		{ExitCode: 1, Stderr: "error connecting to /tmp/tmux (Permission denied)"},
		{ExitCode: 127, Stderr: "tmux: not found"},
		{Err: fmt.Errorf("transport unavailable")},
	} {
		t.Run(fmt.Sprintf("%v", response), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildRecordTestRoot(t)
			createRecordLab(t, state, mock, "demo", "sampleorch")
			mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse { return driver.MockExecResponse{} }
			_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "evidence")
			require.NoError(t, err)
			mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse { return response }
			_, _, err = execRoot(t, root, stdout, stderr, "record", "stop", "demo")
			require.Error(t, err)
			idx, err := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "demo").Load()
			require.NoError(t, err)
			require.Equal(t, recording.StateRecording, idx.Sessions[0].State)
		})
	}
}

func TestRecordStartPreflightFailureLeavesNoActiveEntry(t *testing.T) {
	root, state, mock, stdout, stderr := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "command -v asciinema") {
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{}
	}
	_, _, err := execRoot(t, root, stdout, stderr, "record", "start", "demo", "--name", "failed")
	require.ErrorContains(t, err, "recording requires asciinema and tmux")
	idx, err := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "demo").Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordStopDoesNotMarkLiveRecorderStopped(t *testing.T) {
	root, state, mock, out, errs := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse { return driver.MockExecResponse{} }
	_, _, err := execRoot(t, root, out, errs, "record", "start", "demo", "--name", "live")
	require.NoError(t, err)
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "show-option") {
			return driver.MockExecResponse{Stdout: "/dev/pts/42"}
		}
		return driver.MockExecResponse{}
	}
	_, _, err = execRoot(t, root, out, errs, "record", "stop", "demo")
	require.Error(t, err)
	idx, err := recording.NewStore(state.Flags.StateDir, "demo").Load()
	require.NoError(t, err)
	require.Equal(t, recording.StateRecording, idx.Sessions[0].State)
	require.Nil(t, idx.Sessions[0].StoppedAt)
}
func TestRecordRmAmbiguousNamePreservesCasts(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	store := recording.NewStore(state.Flags.StateDir, "demo")
	idx := recording.Index{Sessions: []recording.Session{{ID: "one", Name: "same", State: recording.StateStopped}, {ID: "two", Name: "same", State: recording.StateStopped}}}
	require.NoError(t, store.Save(idx))
	_, _, err := execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "same")
	require.Error(t, err)
	require.Contains(t, err.Error(), "--id")
	got, err := store.Load()
	require.NoError(t, err)
	require.Len(t, got.Sessions, 2)
	_, _, err = execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "", "--id", "two")
	require.NoError(t, err)
	got, err = store.Load()
	require.NoError(t, err)
	require.Len(t, got.Sessions, 1)
	require.Equal(t, "one", got.Sessions[0].ID)
}
func TestRecordRmSaveFailurePreservesCast(t *testing.T) {
	root, state, mock, out, errs := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	store := recording.NewStore(state.Flags.StateDir, "demo")
	cast := filepath.Join(store.Dir(), "safe.cast")
	session := recording.Session{ID: "one", Name: "safe", State: recording.StateRecording, RecorderSession: "recorder", CastPathHost: cast}
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{session}}))
	require.NoError(t, os.WriteFile(cast, []byte("evidence"), 0600))
	indexPath := filepath.Join(store.Dir(), "recordings.json")
	indexBefore, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	savedIndex := filepath.Join(store.Dir(), "saved-recordings.json")
	injected := false
	restoreIndex := func() {
		if injected {
			require.NoError(t, os.Remove(indexPath))
			require.NoError(t, os.Rename(savedIndex, indexPath))
			injected = false
		}
	}
	t.Cleanup(restoreIndex)
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		require.Equal(t, []string{"tmux", "has-session", "-t", "=recorder"}, req.Argv)
		// Removal has loaded the index before checking the active recorder.
		// A directory at the destination makes the subsequent atomic rename
		// fail for root and regular users alike, without changing production IO.
		require.NoError(t, os.Rename(indexPath, savedIndex))
		require.NoError(t, os.Mkdir(indexPath, 0700))
		injected = true
		return driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}
	}
	_, _, err = execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "safe", "--force")
	require.ErrorContains(t, err, "recording: write index: recording: replace artifact:")
	require.True(t, injected)
	castAfter, err := os.ReadFile(cast)
	require.NoError(t, err)
	require.Equal(t, "evidence", string(castAfter))
	indexAfter, err := os.ReadFile(savedIndex)
	require.NoError(t, err)
	require.Equal(t, indexBefore, indexAfter)
	restoreIndex()
	idx, err := store.Load()
	require.NoError(t, err)
	require.Equal(t, []recording.Session{session}, idx.Sessions)
}

func TestRecordCommandsRejectOutsideRecordingMetadata(t *testing.T) {
	for _, mode := range []string{"outside", "symlink"} {
		t.Run(mode, func(t *testing.T) {
			root, state, _, out, errs := buildRecordTestRoot(t)
			// Should the refusal break, no installed runner may start.
			runs := captureAnalyzeRunnerExecution(t)
			t.Setenv("PATH", testPathWithCommands(t, "codex"))
			store := recording.NewStore(state.Flags.StateDir, "demo")
			require.NoError(t, store.Save(recording.Index{}))
			outside := filepath.Join(t.TempDir(), "sentinel.cast")
			require.NoError(t, os.WriteFile(outside, []byte("harmless outside sentinel"), 0600))
			cast := outside
			if mode == "symlink" {
				cast = filepath.Join(store.Dir(), "unsafe.cast")
				require.NoError(t, os.Symlink(outside, cast))
			}
			idx := recording.Index{Sessions: []recording.Session{{ID: "unsafe", Name: "unsafe", Lab: "demo", State: recording.StateStopped, CastPathHost: cast}}}
			data, err := json.Marshal(idx)
			require.NoError(t, err)
			indexPath := filepath.Join(store.Dir(), "recordings.json")
			require.NoError(t, os.WriteFile(indexPath, data, 0600))
			for _, args := range [][]string{
				// First: --prompt-only stays set on this root and would hide the runner.
				{"record", "analyze", "demo", "--runner", "codex"},
				{"record", "list", "demo"},
				{"record", "rm", "demo", "--name", "unsafe"},
				{"record", "analyze", "demo", "--prompt-only"},
			} {
				output, _, err := execRoot(t, root, out, errs, args...)
				require.Empty(t, *runs)
				require.Error(t, err)
				require.NotContains(t, output, outside)
				require.NotContains(t, output, "harmless outside sentinel")
			}
			current, err := os.ReadFile(indexPath)
			require.NoError(t, err)
			require.Equal(t, data, current)
			sentinel, err := os.ReadFile(outside)
			require.NoError(t, err)
			require.Equal(t, "harmless outside sentinel", string(sentinel))
		})
	}
}
func TestRecordRmCastDeleteFailureKeepsEntryForRetry(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	store := recording.NewStore(state.Flags.StateDir, "demo")
	cast := filepath.Join(store.Dir(), "nonempty.cast")
	session := recording.Session{ID: "one", Name: "safe", State: recording.StateStopped, CastPathHost: cast}
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{session}}))
	require.NoError(t, os.Mkdir(cast, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(cast, "child"), []byte("evidence"), 0600))
	output, _, err := execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "safe")
	require.ErrorContains(t, err, "cast "+cast+" could not be deleted")
	require.ErrorContains(t, err, "taxiway --state-dir "+shellQuote(state.Flags.StateDir)+" record rm --id one -- 'demo'")
	require.NotContains(t, output, "Recording removed")
	idx, err := store.Load()
	require.NoError(t, err)
	require.Equal(t, []recording.Session{session}, idx.Sessions)
	require.DirExists(t, cast)

	require.NoError(t, os.Remove(filepath.Join(cast, "child")))
	output, _, err = execRoot(t, root, out, errs, "record", "rm", "--name", "", "--id", "one", "--", "demo")
	require.NoError(t, err)
	require.Contains(t, output, "Recording removed: safe")
	require.NoDirExists(t, cast)
	idx, err = store.Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordRmForceCastDeleteFailureLeavesAStoppedEntry(t *testing.T) {
	root, state, mock, out, errs := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, _ driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}
	}
	store := recording.NewStore(state.Flags.StateDir, "demo")
	cast := filepath.Join(store.Dir(), "nonempty.cast")
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{ID: "one", Name: "live", State: recording.StateRecording, RecorderSession: "recorder", CastPathHost: cast}}}))
	require.NoError(t, os.Mkdir(cast, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cast, "child"), nil, 0o600))

	_, _, err := execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "live", "--force")
	require.ErrorContains(t, err, "record rm --id one -- 'demo'")
	idx, err := store.Load()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 1)
	// The recorder is gone: the retry must not need --force.
	require.Equal(t, recording.StateStopped, idx.Sessions[0].State)
	require.NotNil(t, idx.Sessions[0].StoppedAt)
}

func TestRecordRmWithoutCastFileRemovesEntry(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	store := recording.NewStore(state.Flags.StateDir, "demo")
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{ID: "one", Name: "gone", State: recording.StateStopped, CastPathHost: filepath.Join(store.Dir(), "gone.cast")}}}))
	output, _, err := execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "gone")
	require.NoError(t, err)
	require.Contains(t, output, "Recording removed: gone")
	idx, err := store.Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordingsStayUsableAfterStateDirectoryMoves(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	from := t.TempDir()
	store := recording.NewStore(from, "demo")
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{
		ID: "one", Name: "evidence", Lab: "demo", State: recording.StateStopped,
		CastPath: "/lab/recordings/one.cast", CastPathHost: filepath.Join(store.Dir(), "one.cast"),
	}}}))
	cast := "{\"version\":2,\"width\":80,\"height\":24}\n[0.1,\"o\",\"hello\"]\n"
	require.NoError(t, os.WriteFile(filepath.Join(store.Dir(), "one.cast"), []byte(cast), 0o600))
	state.Flags.StateDir = filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(from, state.Flags.StateDir))

	output, _, err := execRoot(t, root, out, errs, "record", "list", "demo")
	require.NoError(t, err)
	require.Contains(t, output, "one.cast")
	output, _, err = execRoot(t, root, out, errs, "record", "analyze", "demo", "--prompt-only")
	require.NoError(t, err)
	require.Contains(t, output, "hello")
	_, _, err = execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "evidence")
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(state.Flags.StateDir, "demo", "recordings", "one.cast"))
}

func TestRecordStopWorksAfterStateDirectoryMoves(t *testing.T) {
	root, state, mock, out, errs := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = recordingLifecycleResponder()
	old := filepath.Join(t.TempDir(), "demo", "recordings", "one.cast")
	store := recording.NewStore(state.Flags.StateDir, "demo")
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{
		ID: "one", Name: "evidence", Lab: "demo", State: recording.StateRecording, RecorderSession: "recorder",
		CastPath: "/lab/recordings/one.cast", CastPathHost: old,
	}}}))
	_, _, err := execRoot(t, root, out, errs, "record", "stop", "demo")
	require.NoError(t, err)
	idx, err := store.Load()
	require.NoError(t, err)
	require.Equal(t, recording.StateStopped, idx.Sessions[0].State)
	require.Equal(t, filepath.Join(store.Dir(), "one.cast"), idx.Sessions[0].CastPathHost)
}

func TestRecordStartWithoutWritableFolderSavesNothingAndProtectsTheLab(t *testing.T) {
	root, state, mock, out, errs := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "test -w") {
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{}
	}
	_, _, err := execRoot(t, root, out, errs, "record", "start", "demo", "--name", "next")
	require.ErrorContains(t, err, `lab "demo" cannot write to its recordings folder, /lab/recordings`)
	require.ErrorContains(t, err, recordingsMoveGuide)
	require.ErrorContains(t, err, fmt.Sprintf(labDeletionWarning, "demo"))
	idx, err := recording.NewStore(state.Flags.StateDir, "demo").Load()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
}

func TestRecordStartReportsACastThatIsOnlyInTheLab(t *testing.T) {
	for name, test := range map[string]struct {
		answer string
		exit   int
		onHost bool
		warns  bool
	}{
		"in the lab and on the host": {answer: "present\n", onHost: true},
		"only in the lab":            {answer: "present\n", warns: true},
		"slow to start":              {},
		"lab does not answer":        {exit: 1},
	} {
		t.Run(name, func(t *testing.T) {
			root, state, mock, out, errs := buildRecordTestRoot(t)
			createRecordLab(t, state, mock, "demo", "sampleorch")
			store := recording.NewStore(state.Flags.StateDir, "demo")
			mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
				if !strings.Contains(strings.Join(req.Argv, " "), "echo present") {
					return driver.MockExecResponse{}
				}
				if test.onHost {
					idx, err := store.Load()
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(idx.Sessions[0].CastPathHost, nil, 0o600))
				}
				return driver.MockExecResponse{Stdout: test.answer, ExitCode: test.exit}
			}
			output, warning, err := execRoot(t, root, out, errs, "record", "start", "demo", "--name", "next")
			require.NoError(t, err)
			require.Contains(t, output, "Recording started: next")
			if test.warns {
				require.Contains(t, warning, "not visible here yet: "+store.Dir())
				require.Contains(t, warning, "record stop -- 'demo'")
				require.NotContains(t, output, "Cast:")
			} else {
				require.NotContains(t, warning, "not visible here")
				require.Contains(t, output, "Cast: "+store.Dir())
			}
			idx, err := store.Load()
			require.NoError(t, err)
			require.Len(t, idx.Sessions, 1)
			require.Equal(t, recording.StateRecording, idx.Sessions[0].State, "record stop needs the entry")
		})
	}
}

func TestListRecordingAgainKeepsWhatChangedMeanwhile(t *testing.T) {
	store := recording.NewStore(t.TempDir(), "demo")
	meanwhile := recording.Session{ID: "two", Name: "started", State: recording.StateRecording}
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{meanwhile}}))
	removed := recording.Session{ID: "one", Name: "evidence", State: recording.StateStopped}
	require.NoError(t, listRecordingAgain(store, removed))
	idx, err := store.Load()
	require.NoError(t, err)
	require.ElementsMatch(t, []recording.Session{removed, meanwhile}, idx.Sessions)

	index := filepath.Join(store.Dir(), "recordings.json")
	require.NoError(t, os.WriteFile(index, []byte("not an index"), 0o600))
	require.ErrorContains(t, listRecordingAgain(store, removed), "parse index")
	data, err := os.ReadFile(index)
	require.NoError(t, err)
	require.Equal(t, "not an index", string(data))
}

func saveRecordingsWithInvalidEntry(t *testing.T, store recording.Store, valid, invalid recording.Session) {
	t.Helper()
	require.NoError(t, store.Save(recording.Index{}))
	invalid.CastPathHost = filepath.Join(t.TempDir(), "sentinel.cast")
	data, err := json.Marshal(recording.Index{Sessions: []recording.Session{valid, invalid}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(store.Dir(), "recordings.json"), data, 0o600))
}

func TestRecordListShowsValidEntriesNextToInvalidOnes(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	store := recording.NewStore(state.Flags.StateDir, "demo")
	saveRecordingsWithInvalidEntry(t, store,
		recording.Session{ID: "good", Name: "evidence", Lab: "demo", State: recording.StateStopped},
		recording.Session{ID: "bad", Name: "unsafe", Lab: "demo", State: recording.StateStopped})

	output, _, err := execRoot(t, root, out, errs, "record", "list", "demo")
	require.ErrorContains(t, err, `recording entry "bad"`)
	require.ErrorContains(t, err, filepath.Join(store.Dir(), "recordings.json"))
	require.Contains(t, output, "evidence")

	output, warning, err := execRoot(t, root, out, errs, "record", "list")
	require.NoError(t, err)
	require.Contains(t, output, "evidence")
	require.Contains(t, warning, `recording entry "bad"`)
}

func TestRecordRmNextToInvalidEntry(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	store := recording.NewStore(state.Flags.StateDir, "demo")
	saveRecordingsWithInvalidEntry(t, store,
		recording.Session{ID: "good", Name: "same", Lab: "demo", State: recording.StateStopped},
		recording.Session{ID: "bad", Name: "same", Lab: "demo", State: recording.StateStopped})

	_, _, err := execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "same")
	require.ErrorContains(t, err, "ambiguous")
	_, _, err = execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "", "--id", "bad")
	require.ErrorContains(t, err, `recording entry "bad"`)
	idx, err := store.LoadValid()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 1)
	require.Len(t, idx.Invalid, 1)

	_, _, err = execRoot(t, root, out, errs, "record", "rm", "demo", "--name", "", "--id", "good")
	require.NoError(t, err)
	idx, err = store.LoadValid()
	require.NoError(t, err)
	require.Empty(t, idx.Sessions)
	require.Len(t, idx.Invalid, 1)
	_, _, err = execRoot(t, root, out, errs, "record", "rm", "demo", "--id", "", "--name", "same")
	require.ErrorContains(t, err, `recording entry "bad"`)
}

func TestRecordStartAndStopNextToInvalidEntry(t *testing.T) {
	root, state, mock, out, errs := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	mock.ExecResponder = recordingLifecycleResponder()
	store := recording.NewStore(state.Flags.StateDir, "demo")
	invalid := recording.Session{ID: "bad", Name: "unsafe", Lab: "demo", State: recording.StateRecording}
	valid := recording.Session{ID: "good", Name: "evidence", Lab: "demo", State: recording.StateStopped}
	saveRecordingsWithInvalidEntry(t, store, valid, invalid)
	_, _, err := execRoot(t, root, out, errs, "record", "start", "demo", "--name", "next")
	require.ErrorContains(t, err, `recording entry "bad"`)
	_, _, err = execRoot(t, root, out, errs, "record", "stop", "demo")
	require.ErrorContains(t, err, `recording entry "bad"`)

	invalid.State = recording.StateStopped
	saveRecordingsWithInvalidEntry(t, store, valid, invalid)
	_, _, err = execRoot(t, root, out, errs, "record", "stop", "demo")
	require.ErrorContains(t, err, "no active recording found")
	_, _, err = execRoot(t, root, out, errs, "record", "start", "demo", "--name", "next")
	require.NoError(t, err)
	_, _, err = execRoot(t, root, out, errs, "record", "stop", "demo")
	require.NoError(t, err)
	idx, err := store.LoadValid()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 2)
	require.Len(t, idx.Invalid, 1)
}

func TestRecordListAllContinuesPastCorruptLab(t *testing.T) {
	root, state, _, out, errs := buildRecordTestRoot(t)
	bad := recording.NewStore(state.Flags.StateDir, "aaa-corrupt")
	require.NoError(t, bad.Save(recording.Index{}))
	require.NoError(t, os.WriteFile(filepath.Join(bad.Dir(), "recordings.json"), []byte("invalid"), 0600))
	good := recording.NewStore(state.Flags.StateDir, "healthy")
	require.NoError(t, good.Save(recording.Index{Sessions: []recording.Session{{ID: "one", Name: "evidence", Lab: "healthy"}}}))
	result, warning, err := execRoot(t, root, out, errs, "record", "list")
	require.NoError(t, err)
	require.Contains(t, result, "evidence")
	require.Contains(t, warning, "aaa-corrupt")
}

func recordingLifecycleResponder() func(string, driver.ExecRequest) driver.MockExecResponse {
	detached := false
	return func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		command := strings.Join(req.Argv, " ")
		if strings.Contains(command, "show-option") {
			return driver.MockExecResponse{Stdout: "/dev/pts/42"}
		}
		if strings.Contains(command, "detach-client") {
			detached = true
		}
		if strings.Contains(command, "has-session") && detached {
			return driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}
		}
		return driver.MockExecResponse{}
	}
}

func TestRecordRestartSameSecondPreservesDistinctCasts(t *testing.T) {
	root, state, mock, _, _ := buildRecordTestRoot(t)
	createRecordLab(t, state, mock, "demo", "sampleorch")
	now := time.Date(2026, 10, 4, 11, 0, 0, 0, time.UTC)
	mock.ExecResponder = recordingLifecycleResponder()
	require.NoError(t, runRecordStartAt(root, state, "demo", "repeat", now))
	store := recording.NewStore(state.Flags.StateDir, "demo")
	idx, err := store.Load()
	require.NoError(t, err)
	first := idx.Sessions[0]
	require.NoError(t, os.WriteFile(first.CastPathHost, []byte("first run evidence"), 0600))
	require.NoError(t, runRecordStop(root, state, "demo", "repeat"))
	mock.ExecResponder = recordingLifecycleResponder()
	require.NoError(t, runRecordStartAt(root, state, "demo", "repeat", now))
	idx, err = store.Load()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 2)
	second := idx.Sessions[1]
	require.NotEqual(t, first.ID, second.ID)
	require.NotEqual(t, first.CastPathHost, second.CastPathHost)
	require.Equal(t, first.StartedAt, second.StartedAt)
	require.NoError(t, os.WriteFile(second.CastPathHost, []byte("second run evidence"), 0600))
	firstData, err := os.ReadFile(first.CastPathHost)
	require.NoError(t, err)
	require.Equal(t, "first run evidence", string(firstData))
	secondData, err := os.ReadFile(second.CastPathHost)
	require.NoError(t, err)
	require.Equal(t, "second run evidence", string(secondData))
}

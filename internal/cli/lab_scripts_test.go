package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

const (
	missingScriptsText = `lab "gastown" no longer sees Taxiway's scripts`
	otherScriptsText   = `lab "gastown" runs with other Taxiway scripts than the installed ones`
)

// stubLabScripts replaces what the lab sees. change receives the installed scripts.
func stubLabScripts(t *testing.T, change func(map[string]string) (map[string]string, error)) *int {
	t.Helper()
	calls := 0
	original := inspectLabScripts
	inspectLabScripts = func(_ context.Context, _ driver.Driver, repoDir string, ref config.LabRef, _ time.Duration) (labScripts, error) {
		calls++
		installed, err := installedLabScripts(repoDir, ref.Orch)
		require.NoError(t, err)
		seen, err := installedLabScripts(repoDir, ref.Orch)
		require.NoError(t, err)
		if seen, err = change(seen); err != nil {
			return labScripts{}, err
		}
		return labScripts{inLab: seen, installed: installed}, nil
	}
	t.Cleanup(func() { inspectLabScripts = original })
	return &calls
}

func sameScripts(s map[string]string) (map[string]string, error) { return s, nil }
func noScripts(map[string]string) (map[string]string, error)     { return nil, nil }
func otherScripts(s map[string]string) (map[string]string, error) {
	for name := range s {
		s[name] = "former"
	}
	return s, nil
}
func unknownScripts(map[string]string) (map[string]string, error) {
	return nil, errors.New("no answer")
}

func TestScriptCommandsReportTheScriptsOfTheLab(t *testing.T) {
	const restart = `taxiway --state-dir '`
	for _, command := range [][]string{
		{"start", "gastown"},
		{"verify", "gastown"},
		{"doctor", "gastown"},
		{"bootstrap", "gastown"},
		{"reset", "gastown", "--yes"},
	} {
		for name, tc := range map[string]struct {
			seen    func(map[string]string) (map[string]string, error)
			stops   bool
			warning string
		}{
			"installed ones": {seen: sameScripts},
			"none":           {seen: noScripts, stops: true},
			"other ones":     {seen: otherScripts, warning: otherScriptsText},
			"no answer":      {seen: unknownScripts},
		} {
			t.Run(command[0]+"/"+name, func(t *testing.T) {
				root, state, mock, stdout, stderr := buildAliasTestRoot(t)
				createAliasLab(t, state, "gastown")
				require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
				calls := stubLabScripts(t, tc.seen)

				var err error
				warned := captureProxyNetworkWarnings(t, func() {
					_, _, err = execAlias(t, root, stdout, stderr, command...)
				})
				warned += stderr.String()

				if tc.stops {
					require.ErrorContains(t, err, missingScriptsText)
					require.ErrorContains(t, err, restart)
					require.ErrorContains(t, err, " down gastown, then: ")
					require.ErrorContains(t, err, " up gastown (\"down\" stops the agents of the lab)")
					require.Empty(t, mock.ExecLog, "no script can run")
					return
				}
				require.NoError(t, err)
				require.NotEmpty(t, mock.ExecLog, "the command goes on")
				if tc.warning != "" {
					require.Equal(t, 1, bytes.Count([]byte(warned), []byte(tc.warning)), warned)
					require.Equal(t, 1, *calls, "the lab is asked once")
				} else {
					require.NotContains(t, warned, "Taxiway's scripts")
					require.NotContains(t, warned, "Taxiway scripts than")
				}
				checks := command[0] == "verify" || command[0] == "doctor"
				if name == "no answer" && checks {
					require.Contains(t, warned, `cannot tell whether lab "gastown" has the installed Taxiway scripts`)
				} else {
					require.NotContains(t, warned, "cannot tell")
				}
			})
		}
	}
}

func TestAPartlyMissingScriptStopsOnlyItsOwnCommand(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
	stubLabScripts(t, func(s map[string]string) (map[string]string, error) {
		delete(s, "orchestrators/gastown/start.sh")
		return s, nil
	})

	_, _, err := execAlias(t, root, stdout, stderr, "start", "gastown")
	require.ErrorContains(t, err, "orchestrators/gastown/start.sh is missing in the lab: "+otherScriptsText)
	require.ErrorContains(t, err, "A lab created from another runtime directory keeps the scripts of that directory")
	require.NotContains(t, err.Error(), missingScriptsText, "the lab sees the other scripts")
	state.labScripts, state.labScriptsReported = nil, false

	warned := captureProxyNetworkWarnings(t, func() {
		_, _, err = execAlias(t, root, stdout, stderr, "verify", "gastown")
	})
	require.NoError(t, err)
	require.Contains(t, warned, otherScriptsText)
}

func TestSignInReportsTheScriptsOfTheLab(t *testing.T) {
	for _, command := range [][]string{
		{"auth", "gastown"},
		{"up", "gastown", "--type", "gastown"},
	} {
		for name, tc := range map[string]struct {
			seen    func(map[string]string) (map[string]string, error)
			stops   bool
			warning string
		}{
			"installed ones": {seen: sameScripts},
			"none":           {seen: noScripts, stops: true},
			"other ones":     {seen: otherScripts, warning: otherScriptsText},
		} {
			t.Run(command[0]+"/"+name, func(t *testing.T) {
				root, state, mock, stdout, stderr := buildUpTestRoot(t)
				id := createAliasLab(t, state, "gastown")
				setAgents(t, state, "gastown", "claude-code")
				addAgentLifecycleScripts(t, state, "claude-code")
				stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
				markPrepareCompleted(t, stateDir, id)
				for _, phase := range []phases.Phase{phases.PhaseGateway, phases.PhaseStart} {
					require.NoError(t, phases.Mark(stateDir, id, phase))
				}
				original := ensureLabLiteLLMSidecarForUp
				ensureLabLiteLLMSidecarForUp = func(context.Context, *RootState, config.LabRef, bool) error { return nil }
				t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = original })
				stubLabScripts(t, tc.seen)

				var err error
				warned := captureProxyNetworkWarnings(t, func() {
					_, _, err = execUpRoot(t, root, stdout, stderr, command...)
				})

				if tc.stops {
					require.ErrorContains(t, err, "agents/claude-code/auth.sh is missing in the lab: "+missingScriptsText)
					require.Empty(t, mock.InteractiveExecLog, "no script can run")
					return
				}
				require.NoError(t, err)
				require.Len(t, mock.InteractiveExecLog, 1, "the command goes on")
				if tc.warning == "" {
					require.NotContains(t, warned, "Taxiway scripts than")
					return
				}
				require.Equal(t, 1, bytes.Count([]byte(warned), []byte(tc.warning)), warned)
			})
		}
	}
}

func TestALabThatHangsIsAskedOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"timeout":         {err: context.DeadlineExceeded, want: 1},
		"another failure": {err: errors.New("not running yet"), want: 2},
	} {
		t.Run(name, func(t *testing.T) {
			_, state, _, _, _ := buildAliasTestRoot(t)
			require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
			calls := stubLabScripts(t, func(map[string]string) (map[string]string, error) { return nil, tc.err })
			ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}
			for range 2 {
				var out bytes.Buffer
				require.NoError(t, checkLabScript(testCtx(t), state, ref, LabRepoRoot+"/orchestrators/gastown/start.sh", &out))
				require.Empty(t, out.String())
			}
			require.Equal(t, tc.want, *calls)
		})
	}
}

func TestAnUnansweredCheckDoesNotHideALaterWarning(t *testing.T) {
	_, state, _, _, _ := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
	state.checksLab = true
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}
	var out bytes.Buffer
	for _, seen := range []func(map[string]string) (map[string]string, error){
		unknownScripts, unknownScripts, otherScripts, otherScripts,
	} {
		stubLabScripts(t, seen)
		require.NoError(t, checkLabScript(testCtx(t), state, ref, LabRepoRoot+"/orchestrators/gastown/start.sh", &out))
	}
	require.Equal(t, 1, bytes.Count(out.Bytes(), []byte("cannot tell")), out.String())
	require.Equal(t, 1, bytes.Count(out.Bytes(), []byte(otherScriptsText)), out.String())
}

func TestADryRunDoesNotAskTheLabForItsScripts(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	calls := stubLabScripts(t, noScripts)

	_, _, err := execAlias(t, root, stdout, stderr, "start", "gastown", "--dry-run")
	require.NoError(t, err)
	require.Zero(t, *calls)
}

func TestAStoppedLabGetsNoMessageAboutItsScripts(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	id := createAliasLab(t, state, "gastown")
	require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
	require.NoError(t, state.Driver.Stop(testCtx(t), id))
	stubLabScripts(t, unknownScripts)

	var err error
	warned := captureProxyNetworkWarnings(t, func() {
		_, _, err = execAlias(t, root, stdout, stderr, "verify", "gastown")
	})
	require.ErrorContains(t, err, "not running")
	require.NotContains(t, warned+stderr.String(), "cannot tell")
}

func TestPlainUpReportsTheScriptsOfTheLab(t *testing.T) {
	for name, tc := range map[string]struct {
		seen func(map[string]string) (map[string]string, error)
		want string
	}{
		"installed ones": {seen: sameScripts},
		"none":           {seen: noScripts, want: missingScriptsText},
		"other ones":     {seen: otherScripts, want: otherScriptsText},
		"no answer":      {seen: unknownScripts},
	} {
		t.Run(name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			id := idName("gastown")
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
			require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
			markPrepareCompleted(t, stateDir, id)
			for _, phase := range []phases.Phase{phases.PhaseGateway, phases.PhaseStart} {
				require.NoError(t, phases.Mark(stateDir, id, phase))
			}
			original := ensureLabLiteLLMSidecarForUp
			ensureLabLiteLLMSidecarForUp = func(context.Context, *RootState, config.LabRef, bool) error { return nil }
			t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = original })
			stubLabScripts(t, tc.seen)

			var err error
			warned := captureProxyNetworkWarnings(t, func() {
				_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--skip-auth-check")
			})

			require.NoError(t, err, "the exit code stays as it was")
			require.Empty(t, mock.ExecLog, "every phase is done")
			if tc.want == "" {
				require.NotContains(t, warned, "scripts")
				return
			}
			require.Contains(t, warned, "  WARN "+tc.want)
		})
	}
}

func TestStatusReportsTheScriptsOfRunningLabs(t *testing.T) {
	repo := t.TempDir()
	for _, folder := range []string{"infra", "agents", "orchestrators/gastown"} {
		require.NoError(t, os.MkdirAll(filepath.Join(repo, folder), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(repo, "infra", "a.sh"), []byte("a"), 0o644))
	state := &RootState{RepoDir: repo, Driver: driver.NewMockDriver(t.TempDir())}
	rows := []labRuntimeRow{
		{lab: "gastown", orch: "gastown", driver: "mock", runtime: "running"},
		{lab: "stopped", orch: "gastown", driver: "mock", runtime: "stopped"},
		{lab: "broken", orch: "gastown", driver: "mock", runtime: "unknown", err: errors.New("no")},
	}

	stubLabScripts(t, noScripts)
	found := statusLabScripts(context.Background(), state, t.TempDir(), rows)
	require.Len(t, found, 1)
	require.Contains(t, found["gastown"], missingScriptsText)

	var out bytes.Buffer
	printStatusLabDetails(&out, rows, found)
	require.Equal(t, 1, bytes.Count(out.Bytes(), []byte("    Scripts: lab ")))

	for _, seen := range []func(map[string]string) (map[string]string, error){sameScripts, unknownScripts} {
		stubLabScripts(t, seen)
		require.Empty(t, statusLabScripts(context.Background(), state, t.TempDir(), rows))
	}
}

func TestStatusReadsTheStateOfTheLabForItsScripts(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	id := createAliasLab(t, state, "gastown")
	require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "agents"), 0o755))
	stubLabScripts(t, noScripts)

	var out bytes.Buffer
	require.NoError(t, printStatusLabs(&out, state, dockerRuntimeStatus{}))
	require.Equal(t, 1, bytes.Count(out.Bytes(), []byte("    Scripts: "+missingScriptsText)), out.String())

	require.NoError(t, state.Driver.Stop(testCtx(t), id))
	out.Reset()
	require.NoError(t, printStatusLabs(&out, state, dockerRuntimeStatus{}))
	require.Contains(t, out.String(), "  gastown:\n")
	require.NotContains(t, out.String(), "Scripts:")
}

// shellDriver runs the command of an Exec on this machine, in place of a guest.
type shellDriver struct {
	*driver.MockDriver
	lab     string
	profile string // what a login profile prints first
}

func (d *shellDriver) Name() string { return "docker" }

func (d *shellDriver) Exec(ctx context.Context, _ string, req driver.ExecRequest) (driver.ExecResult, error) {
	argv := append([]string(nil), req.Argv...)
	for i := range argv {
		if argv[i] == LabRepoRoot {
			argv[i] = d.lab
		}
	}
	if _, err := io.WriteString(req.Stdout, d.profile); err != nil {
		return driver.ExecResult{}, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = req.Stdout
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return driver.ExecResult{ExitCode: exit.ExitCode()}, nil
	}
	return driver.ExecResult{}, err
}

func TestReadLabScriptsComparesTheFiles(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is not installed")
	}
	fill := func(root string) {
		for name, text := range map[string]string{
			"infra/commands/doctor.sh":          "doctor",
			"infra/gateway/litellm/models.yaml": "models",
			"agents/codex/a script.sh":          "spaces",
			"orchestrators/codex/start.sh":      "start",
			"orchestrators/gastown/start.sh":    "another orchestrator",
		} {
			file := filepath.Join(root, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
			require.NoError(t, os.WriteFile(file, []byte(text), 0o644))
		}
	}
	repo, lab := t.TempDir(), t.TempDir()
	fill(repo)
	fill(lab)
	d := &shellDriver{MockDriver: driver.NewMockDriver(t.TempDir()), lab: lab}
	ref := config.LabRef{Lab: "one", Orch: "codex"}
	read := func() (labScripts, error) {
		return readLabScripts(context.Background(), d, repo, ref, time.Minute)
	}

	got, err := read()
	require.NoError(t, err)
	require.False(t, got.differ())
	require.Len(t, got.inLab, 3, "only the scripts that the lab mounts")
	require.Contains(t, got.inLab, "agents/codex/a script.sh")

	d.profile = "welcome, without an end of line"
	got, err = read()
	require.NoError(t, err)
	require.False(t, got.differ(), "text of a login profile hides no script")

	// The gateway's files are not the lab's scripts.
	require.NoError(t, os.WriteFile(filepath.Join(lab, "infra/gateway/litellm/models.yaml"), []byte("other"), 0o644))
	got, err = read()
	require.NoError(t, err)
	require.False(t, got.differ())

	require.NoError(t, os.WriteFile(filepath.Join(lab, "orchestrators/codex/start.sh"), []byte("former"), 0o644))
	got, err = read()
	require.NoError(t, err)
	require.True(t, got.differ())
	require.False(t, got.missing())

	for _, folder := range []string{"infra", "agents", "orchestrators"} {
		require.NoError(t, os.RemoveAll(filepath.Join(lab, folder)))
	}
	require.NoError(t, os.Mkdir(filepath.Join(lab, "infra"), 0o755))
	got, err = read()
	require.NoError(t, err)
	require.True(t, got.missing(), "empty and absent folders")

	d.lab = filepath.Join(lab, "absent")
	_, err = read()
	require.Error(t, err, "a lab without its folder gives no answer, not an empty one")
}

func TestReadLabScriptsNeedsACompleteAnswerInTime(t *testing.T) {
	_, err := parseLabScripts("")
	require.Error(t, err)

	repo := t.TempDir()
	for _, folder := range labScriptFolders("codex") {
		require.NoError(t, os.MkdirAll(filepath.Join(repo, folder), 0o755))
	}
	d := &hangingDriver{MockDriver: driver.NewMockDriver(t.TempDir()), release: make(chan struct{})}
	t.Cleanup(func() { close(d.release) })
	_, err = readLabScripts(context.Background(), d, repo, config.LabRef{Lab: "one", Orch: "codex"}, 50*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

type hangingDriver struct {
	*driver.MockDriver
	release chan struct{}
}

func (d *hangingDriver) Name() string { return "lima" }

func (d *hangingDriver) Exec(context.Context, string, driver.ExecRequest) (driver.ExecResult, error) {
	<-d.release
	return driver.ExecResult{}, nil
}

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

func answerPrompt(t *testing.T, input string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	file, err := os.Open(path)
	require.NoError(t, err)
	orig := os.Stdin
	os.Stdin = file
	t.Cleanup(func() {
		os.Stdin = orig
		_ = file.Close()
	})
}

// writeLabWork puts a file where the lab's pushed commits live on the host.
func writeLabWork(t *testing.T, stateDir, lab string) string {
	t.Helper()
	path := filepath.Join(stateDir, lab, "git", "proj.git", "HEAD")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("lab work\n"), 0o644))
	return path
}

func TestRmDeletesOnlyAfterConfirmation(t *testing.T) {
	for _, tc := range []struct {
		input   string
		deleted bool
	}{
		{"", false}, {"\n", false}, {"n\n", false}, {"yes please\n", false},
		{"y\n", true}, {"Y\n", true},
	} {
		t.Run(fmt.Sprintf("%q", tc.input), func(t *testing.T) {
			root, state, _, stdout, stderr := buildUpTestRoot(t)
			_, _, err := execUpRoot(t, root, stdout, stderr, "up", "mylab", "--type", "gastown")
			require.NoError(t, err)
			work := writeLabWork(t, state.Flags.StateDir, "mylab")
			answerPrompt(t, tc.input)

			out, _, err := execUpRoot(t, root, stdout, stderr, "rm", "mylab")

			require.NoError(t, err)
			if tc.deleted {
				require.NoDirExists(t, filepath.Join(state.Flags.StateDir, "mylab"))
				return
			}
			require.Contains(t, out, "Aborted.")
			require.FileExists(t, work)
			require.True(t, phases.Done(state.Flags.StateDir, idName("mylab"), phases.PhaseCreate))
		})
	}
}

func TestResetClearsOnlyAfterConfirmation(t *testing.T) {
	for _, tc := range []struct {
		input   string
		cleared bool
		wantErr string
	}{
		{"", false, "--yes"}, {"\n", false, ""}, {"n\n", false, ""}, {"yes please\n", false, ""},
		{"y\n", true, ""}, {"Y\n", true, ""},
	} {
		t.Run(fmt.Sprintf("%q", tc.input), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			id := createAliasLab(t, state, "gastown")
			require.NoError(t, phases.Mark(state.Flags.StateDir, id, phases.PhaseBootstrap))
			answerPrompt(t, tc.input)

			out, _, err := execAlias(t, root, stdout, stderr, "reset", "gastown")

			require.Contains(t, out, `Reset lab "gastown"? This will stop the agent or orchestrator, delete everything in /lab/work, uncommitted and unpushed work included`)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, !tc.cleared, phases.Done(state.Flags.StateDir, id, phases.PhaseBootstrap))
			if tc.cleared {
				require.Equal(t, []string{"stop.sh", "reset.sh"}, mock.ExecLog)
				return
			}
			require.Empty(t, mock.ExecLog)
			if tc.wantErr == "" {
				require.Contains(t, out, "Aborted.")
			}
		})
	}
}

type failingDeleteDriver struct {
	*driver.MockDriver
	err error
}

func (d *failingDeleteDriver) Delete(ctx context.Context, id string) error {
	if d.err != nil {
		return d.err
	}
	return d.MockDriver.Delete(ctx, id)
}

// A removal that fails half-way must leave a lab that can be removed again.
func TestRmFailureKeepsTheLabUntilARetrySucceeds(t *testing.T) {
	steps := []string{"stop sidecar", "remove Langfuse project", "remove sidecar state", "delete lab"}
	for failing, name := range steps {
		t.Run(name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			_, _, err := execUpRoot(t, root, stdout, stderr, "up", "mylab", "--type", "gastown")
			require.NoError(t, err)
			work := writeLabWork(t, state.Flags.StateDir, "mylab")

			injected := errors.New("injected failure")
			errs := make([]error, len(steps))
			errs[failing] = injected
			var ran []string
			step := func(i int) error {
				ran = append(ran, steps[i])
				return errs[i]
			}
			origStop, origLangfuse, origSidecar := stopLabLiteLLMSidecarForRm, removeLabLangfuseProjectForRm, removeLabLiteLLMSidecarForRm
			t.Cleanup(func() {
				stopLabLiteLLMSidecarForRm, removeLabLangfuseProjectForRm, removeLabLiteLLMSidecarForRm = origStop, origLangfuse, origSidecar
			})
			stopLabLiteLLMSidecarForRm = func(context.Context, *RootState, config.LabRef) error { return step(0) }
			removeLabLangfuseProjectForRm = func(*RootState, string, config.LabRef) error { return step(1) }
			removeLabLiteLLMSidecarForRm = func(context.Context, *RootState, config.LabRef) error { return step(2) }
			failingDriver := &failingDeleteDriver{MockDriver: mock, err: errs[3]}
			state.Driver = failingDriver

			_, _, err = execUpRoot(t, root, stdout, stderr, "rm", "--yes", "mylab")

			require.ErrorIs(t, err, injected)
			require.Equal(t, steps[:min(failing+1, 3)], ran, "no step may run after the failed one")
			require.FileExists(t, work)
			_, found, err := config.ReadLabRef(state.Flags.StateDir, idName("mylab"))
			require.NoError(t, err)
			require.True(t, found, "ref.json is needed to retry")
			require.True(t, phases.Done(state.Flags.StateDir, idName("mylab"), phases.PhaseCreate))

			errs[failing] = nil
			failingDriver.err = nil
			_, _, err = execUpRoot(t, root, stdout, stderr, "rm", "--yes", "mylab")
			require.NoError(t, err)
			require.NoDirExists(t, filepath.Join(state.Flags.StateDir, "mylab"))
		})
	}
}

type destroyFixture struct {
	stateDir, proxyDir, observabilityDir, logPath string
	run                                           func() (string, error)
}

// newDestroyFixture has three Docker labs. onRemove is the shell command that
// the fake Docker runs when asked to remove the container of lab-b.
func newDestroyFixture(t *testing.T, onRemove string, args ...string) destroyFixture {
	t.Helper()
	tmp := t.TempDir()
	f := destroyFixture{
		stateDir:         filepath.Join(tmp, "labs"),
		proxyDir:         filepath.Join(tmp, "proxy"),
		observabilityDir: filepath.Join(tmp, "observability"),
		logPath:          filepath.Join(tmp, "docker.log"),
	}
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_PROXY_DIR", f.proxyDir)
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", f.observabilityDir)
	require.NoError(t, os.MkdirAll(f.proxyDir, 0o700))
	require.NoError(t, os.MkdirAll(f.observabilityDir, 0o700))
	for _, lab := range []string{"lab-a", "lab-b", "lab-c"} {
		require.NoError(t, config.WriteLabRef(f.stateDir, lab, config.LabRef{Lab: lab, Orch: "codex", Driver: "docker"}))
		writeLabWork(t, f.stateDir, lab)
	}
	writeFakeDocker(t, fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$*" = %q ]; then %s; fi
exit 0
`, f.logPath, "rm -f "+idName("lab-b"), onRemove))
	root, state, stdout, _ := buildObserveTestRoot(t, tmp)
	state.Flags.StateDir = f.stateDir
	f.run = func() (string, error) {
		stdout.Reset()
		root.SetArgs(append([]string{"destroy"}, args...))
		err := root.Execute()
		return stdout.String(), err
	}
	return f
}

func TestDestroyKeepsEverythingUnlessConfirmed(t *testing.T) {
	for _, input := range []string{"", "\n", "n\n", "yes please\n"} {
		t.Run(fmt.Sprintf("%q", input), func(t *testing.T) {
			f := newDestroyFixture(t, "exit 0")
			answerPrompt(t, input)

			out, err := f.run()

			require.NoError(t, err)
			require.Contains(t, out, "Aborted.")
			for _, lab := range []string{"lab-a", "lab-b", "lab-c"} {
				require.FileExists(t, filepath.Join(f.stateDir, lab, "git", "proj.git", "HEAD"))
			}
			require.DirExists(t, f.proxyDir)
			require.DirExists(t, f.observabilityDir)
			log, err := os.ReadFile(f.logPath)
			require.NoError(t, err)
			require.NotContains(t, string(log), "rm")
		})
	}
}

// When one lab cannot be deleted, its state and everything not yet removed
// stay, so that destroy can be run again.
func TestDestroyFailureKeepsWhatIsNotRemovedYet(t *testing.T) {
	f := newDestroyFixture(t, "echo 'container is locked' >&2; exit 1", "--yes")

	out, err := f.run()

	require.ErrorContains(t, err, "container is locked")
	require.NotContains(t, out, "removed")
	require.NoDirExists(t, filepath.Join(f.stateDir, "lab-a"))
	for _, lab := range []string{"lab-b", "lab-c"} {
		require.FileExists(t, filepath.Join(f.stateDir, lab, "git", "proj.git", "HEAD"))
		require.FileExists(t, filepath.Join(f.stateDir, lab, "ref.json"))
	}
	require.DirExists(t, f.proxyDir)
	require.DirExists(t, f.observabilityDir)
	log, err := os.ReadFile(f.logPath)
	require.NoError(t, err)
	require.NotContains(t, string(log), "network rm")
	require.NotContains(t, string(log), "down -v")
}

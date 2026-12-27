package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

func TestResolveShellTargetUsesManifestCommand(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := t.TempDir()
	writeShellManifest(t, repoDir, "testorch", "name: testorch\nshell:\n  command: [\"echo\", \"test\"]\n")
	mock := driver.NewMockDriver(stateDir)
	state := &RootState{RepoDir: repoDir, Flags: GlobalFlags{StateDir: stateDir}, Driver: mock}
	ref := config.LabRef{Lab: "testorch", Orch: "testorch", Driver: "mock"}

	target, err := resolveShellTarget(context.Background(), state, ref)

	require.NoError(t, err)
	require.Equal(t, LabRepoRoot, target.Workdir)
	require.Equal(t, "exec 'echo' 'test'", target.Command)
	require.Equal(t, "echo test", target.AttachCommand)
	require.False(t, target.RequiresTmux)
	require.Empty(t, mock.ExecLog)
}

func TestResolveShellTargetRequiresExistingTmuxSessionForDefaultTarget(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := t.TempDir()
	writeShellManifest(t, repoDir, "gastown", "name: gastown\n")
	mock := driver.NewMockDriver(stateDir)
	id := config.IDOf("gastown")
	require.NoError(t, mock.Create(context.Background(), id, driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(context.Background(), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	checkedTmux := false
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if len(req.Argv) >= 2 && req.Argv[0] == "tmux" && req.Argv[1] == "has-session" {
			checkedTmux = true
			return driver.MockExecResponse{ExitCode: 0}
		}
		return driver.MockExecResponse{ExitCode: 1}
	}
	state := &RootState{RepoDir: repoDir, Flags: GlobalFlags{StateDir: stateDir}, Driver: mock}
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}

	target, err := resolveShellTarget(context.Background(), state, ref)

	require.NoError(t, err)
	require.True(t, target.RequiresTmux)
	require.Equal(t, "gastown", target.SessionName)
	require.Equal(t, "tmux attach-session -t gastown", target.AttachCommand)
	require.Contains(t, target.Command, "tmux attach-session -t gastown")
	require.True(t, checkedTmux)
}

func TestResolveShellTargetErrorsWhenDefaultTmuxSessionIsMissing(t *testing.T) {
	stateDir := t.TempDir()
	repoDir := t.TempDir()
	writeShellManifest(t, repoDir, "gastown", "name: gastown\n")
	mock := driver.NewMockDriver(stateDir)
	id := config.IDOf("gastown")
	require.NoError(t, mock.Create(context.Background(), id, driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(context.Background(), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: 1}
	}
	state := &RootState{RepoDir: repoDir, Flags: GlobalFlags{StateDir: stateDir}, Driver: mock}
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}

	_, err := resolveShellTarget(context.Background(), state, ref)

	require.Error(t, err)
	require.Contains(t, err.Error(), `shell session "gastown" is not running`)
	require.Contains(t, err.Error(), "tmux session may have been closed")
	require.Contains(t, err.Error(), "taxiway up gastown --from start --force")
	require.Contains(t, err.Error(), "taxiway doctor")
	require.Contains(t, err.Error(), "taxiway shell gastown --no-session")
}

func TestShellTargetOfALabThatIsNotRunning(t *testing.T) {
	for _, tc := range []struct{ flag, start string }{
		{"", "taxiway up gastown"},
		{"--check", "taxiway up gastown"},
		{"--no-session", "taxiway up gastown --prepare-only, then its gateway with: taxiway gateway gastown"},
	} {
		t.Run("shell "+tc.flag, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			id := createAliasLab(t, state, "gastown")
			args := []string{"shell", "gastown"}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}

			require.NoError(t, mock.Stop(context.Background(), id))
			_, _, err := execAlias(t, root, stdout, stderr, args...)
			require.EqualError(t, err, `lab "gastown" is not running; start it with: `+tc.start)
		})
	}
}

// failedWithoutError is what a driver returns when only the command failed.
func failedWithoutError(string, driver.ExecRequest) driver.MockExecResponse {
	return driver.MockExecResponse{ExitCode: 1}
}

// goneLabDriver acts as if the container or VM was removed outside Taxiway.
type goneLabDriver struct{ *driver.MockDriver }

func (goneLabDriver) Status(_ context.Context, id string) (driver.Status, error) {
	return driver.Status{Name: id, State: "absent", Driver: "mock"}, nil
}

func TestShellOfALabWhoseContainerIsGone(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	state.Driver = goneLabDriver{mock}
	mock.ExecResponder = failedWithoutError
	message := `the container or VM of lab "gastown" no longer exists; `
	create := "create it again with: taxiway up gastown --type gastown --force"

	for _, args := range [][]string{{"shell", "gastown"}, {"shell", "gastown", "--no-session"}} {
		_, _, err := execAlias(t, root, stdout, stderr, args...)
		require.EqualError(t, err, message+create)
	}

	require.NoError(t, mock.WriteLabRef(t.Context(), idName("gastown"), config.LabRef{
		Lab: "gastown", Orch: "gastown", Driver: "mock", Workspace: &config.Workspace{Repo: "https://github.com/acme/demo.git"},
	}))
	_, _, err := execAlias(t, root, stdout, stderr, "shell", "gastown")
	repository := filepath.Join(config.StateDir(state.Flags.StateDir, state.RepoDir), "gastown", "git", "demo.git")
	require.EqualError(t, err, message+"first fetch the work that was pushed only to its local repository, "+repository+
		", because the next command may replace it; then "+create)
}

func TestShellTargetReportsADriverError(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	mock.ExecResponder = func(string, driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{ExitCode: -1, Err: errors.New("connection refused")}
	}

	_, _, err := execAlias(t, root, stdout, stderr, "shell", "gastown", "--check")

	require.ErrorContains(t, err, "connection refused")
	require.NotContains(t, err.Error(), "may have been closed")
}

func writeShellManifest(t *testing.T, repoDir, orch, content string) {
	t.Helper()
	dir := filepath.Join(repoDir, "orchestrators", orch)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(content), 0o644))
}

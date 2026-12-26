package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

// failCommandsContaining answers like the Docker and Lima drivers: a failing
// command is an exit code, not an error.
func failCommandsContaining(mock *driver.MockDriver, fragment string) {
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), fragment) {
			return driver.MockExecResponse{ExitCode: 1, Stdout: "raw output", Stderr: "raw output"}
		}
		return driver.MockExecResponse{}
	}
}

// The error gives the exit code, the path in the lab and what to check there, not
// what the command printed.
func requireLabCommandError(t *testing.T, err error, labPath string) {
	t.Helper()
	require.ErrorContains(t, err, "exited with code 1")
	require.ErrorContains(t, err, "check the owner and the permissions of "+labPath)
	require.ErrorContains(t, err, "free space")
	require.NotContains(t, err.Error(), "raw output")
}

func TestGatewayFailsWhenTheLabEnvFileCannotBeHandled(t *testing.T) {
	for name, tc := range map[string]struct {
		fragment string
		step     string
		copies   int
	}{
		// Writing after a failed read would erase the lab's own settings.
		"read":    {`cat "$HOME/.config/taxiway/env"`, "read existing env file failed", 0},
		"install": {`mv `, "install env file failed", 1},
	} {
		t.Run(name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			id := idName("mylab")
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "mylab", Orch: "gastown", Driver: "mock"}))
			failCommandsContaining(mock, tc.fragment)

			_, _, err := execUpRoot(t, root, stdout, stderr, "gateway", "mylab")

			require.ErrorContains(t, err, tc.step)
			requireLabCommandError(t, err, "~/.config/taxiway/env")
			require.Len(t, mock.CopyLog, tc.copies)
			require.False(t, phases.Done(state.Flags.StateDir, id, phases.PhaseGateway))
		})
	}
}

func TestAgentCredentialInstallFailureIsReported(t *testing.T) {
	mock := driver.NewMockDriver(t.TempDir())
	require.NoError(t, mock.Create(testCtx(t), idName("mylab"), driver.CreateOptions{}))
	failCommandsContaining(mock, "mv ")
	src := filepath.Join(t.TempDir(), "credential")
	require.NoError(t, os.WriteFile(src, []byte("placeholder"), 0o600))

	err := copyAgentAuthCredentialFile(testCtx(t), mock, config.LabRef{Lab: "mylab"}, "codex", src,
		config.AgentAuthCredentialFile{LabPath: "~/.codex/auth.json"})

	require.ErrorContains(t, err, "install lab credential failed")
	requireLabCommandError(t, err, "~/.codex/auth.json")
}

// The lab may hold a newer credential than the host, for example after a login
// in the lab.
func TestAgentCredentialIsNotReplacedWhenItsCheckFails(t *testing.T) {
	mock := driver.NewMockDriver(t.TempDir())
	require.NoError(t, mock.Create(testCtx(t), idName("mylab"), driver.CreateOptions{}))
	failCommandsContaining(mock, "[ -s ")
	src := filepath.Join(t.TempDir(), "credential")
	require.NoError(t, os.WriteFile(src, []byte("placeholder"), 0o600))

	err := bootstrapAgentAuthCredential(testCtx(t), mock, config.LabRef{Lab: "mylab"}, "codex",
		config.AgentAuthCredentialFile{HostPath: src, LabPath: "~/.codex/auth.json"})

	require.ErrorContains(t, err, "check lab credential file")
	requireLabCommandError(t, err, "~/.codex/auth.json")
	require.Empty(t, mock.CopyLog)
}

// A login profile in the lab may print text around the answer.
func TestAgentCredentialIsCopiedOnlyWhenTheLabHasNone(t *testing.T) {
	for name, tc := range map[string]struct {
		stdout  string
		copies  int
		wantErr string
	}{
		"present":              {"taxiway-credential-present\n", 0, ""},
		"present after banner": {"Welcome\n\ntaxiway-credential-present\n", 0, ""},
		"absent after banner":  {"Welcome\n\ntaxiway-credential-absent\nBye\n", 1, ""},
		"no answer":            {"Welcome\n", 0, "gave no answer; check that no login profile"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := driver.NewMockDriver(t.TempDir())
			require.NoError(t, mock.Create(testCtx(t), idName("mylab"), driver.CreateOptions{}))
			mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
				if strings.Contains(strings.Join(req.Argv, " "), "[ -s ") {
					return driver.MockExecResponse{Stdout: tc.stdout}
				}
				return driver.MockExecResponse{}
			}
			src := filepath.Join(t.TempDir(), "credential")
			require.NoError(t, os.WriteFile(src, []byte("placeholder"), 0o600))

			err := bootstrapAgentAuthCredential(testCtx(t), mock, config.LabRef{Lab: "mylab"}, "codex",
				config.AgentAuthCredentialFile{HostPath: src, LabPath: "~/.codex/auth.json"})

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			require.Len(t, mock.CopyLog, tc.copies)
		})
	}
}

// The mock driver runs these commands in a real shell.
func TestLabAuthCredentialFilePresent(t *testing.T) {
	mock := driver.NewMockDriver(t.TempDir())
	require.NoError(t, mock.Create(testCtx(t), idName("mylab"), driver.CreateOptions{}))
	dir := filepath.Join(t.TempDir(), "agent")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "filled"), []byte("placeholder"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty"), nil, 0o600))
	for name, want := range map[string]bool{"filled": true, "empty": false, "missing": false} {
		present, err := labAuthCredentialFilePresent(testCtx(t), mock, config.LabRef{Lab: "mylab"}, filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, want, present, name)
	}

	if os.Geteuid() == 0 {
		t.Skip("root can search any directory")
	}
	require.NoError(t, os.Chmod(dir, 0o600))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := labAuthCredentialFilePresent(testCtx(t), mock, config.LabRef{Lab: "mylab"}, filepath.Join(dir, "filled"))
	requireLabCommandError(t, err, filepath.Join(dir, "filled"))
}

type stoppedLabDriver struct{ *driver.MockDriver }

func (stoppedLabDriver) Running(context.Context, string) (bool, error) { return false, nil }

// Docker answers a command for a stopped container with an exit code.
func TestLabCommandErrorSaysWhenTheLabIsNotRunning(t *testing.T) {
	mock := driver.NewMockDriver(t.TempDir())
	require.NoError(t, mock.Create(testCtx(t), idName("mylab"), driver.CreateOptions{}))
	failCommandsContaining(mock, "cat ")

	_, err := readExistingLabEnvFile(testCtx(t), stoppedLabDriver{mock}, config.LabRef{Lab: "mylab"})

	require.ErrorContains(t, err, "is not running; start it with: taxiway up mylab")
}

func TestReadLabEnvFileFailsWhenItsDirectoryCannotBeSearched(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can search any directory")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "taxiway")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env"), []byte("KEPT=1\n"), 0o600))
	mock := driver.NewMockDriver(t.TempDir())
	require.NoError(t, mock.Create(testCtx(t), idName("mylab"), driver.CreateOptions{}))

	content, err := readExistingLabEnvFile(testCtx(t), mock, config.LabRef{Lab: "mylab"})
	require.NoError(t, err)
	require.Equal(t, "KEPT=1\n", content)

	require.NoError(t, os.Chmod(dir, 0o600))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err = readExistingLabEnvFile(testCtx(t), mock, config.LabRef{Lab: "mylab"})
	requireLabCommandError(t, err, "~/.config/taxiway/env")
}

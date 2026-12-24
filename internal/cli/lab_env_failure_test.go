package cli

import (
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
			return driver.MockExecResponse{ExitCode: 1, Stderr: "permission denied"}
		}
		return driver.MockExecResponse{}
	}
}

func TestGatewayFailsWhenTheLabEnvFileCannotBeHandled(t *testing.T) {
	for name, tc := range map[string]struct {
		fragment string
		copies   int
	}{
		// Writing after a failed read would erase the lab's own settings.
		"read":    {`cat "$HOME/.config/taxiway/env"`, 0},
		"install": {`mv `, 1},
	} {
		t.Run(name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			id := idName("mylab")
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "mylab", Orch: "gastown", Driver: "mock"}))
			failCommandsContaining(mock, tc.fragment)

			_, _, err := execUpRoot(t, root, stdout, stderr, "gateway", "mylab")

			require.ErrorContains(t, err, "permission denied")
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
	require.ErrorContains(t, err, "permission denied")
}

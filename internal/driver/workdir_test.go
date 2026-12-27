package driver

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A command starts in /lab on every driver when its caller names no directory.
func TestCommandsStartInLabByDefault(t *testing.T) {
	const id = "taxiway-demo"
	ctx := context.Background()
	calls := map[string]func(Driver) error{
		"Exec": func(d Driver) error {
			_, err := d.Exec(ctx, id, ExecRequest{Argv: []string{"true"}})
			return err
		},
		"InteractiveExec": func(d Driver) error {
			return d.InteractiveExec(ctx, id, InteractiveExecRequest{Argv: []string{"true"}})
		},
		"Shell":     func(d Driver) error { return d.Shell(ctx, id, "") },
		"ShellExec": func(d Driver) error { return d.ShellExec(ctx, id, "", "true") },
	}
	// The fakes log the arguments of the client and run nothing.
	const fake = "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TAXIWAY_FAKE_"
	for name, call := range calls {
		t.Run("docker/"+name, func(t *testing.T) {
			log := installFakeDocker(t, fake+"DOCKER_LOG\"\n")
			require.NoError(t, call(NewDockerDriver(t.TempDir())))
			commands := readCommandLog(t, log)
			require.Contains(t, commands[len(commands)-1], " -w /lab "+id)
		})
		t.Run("lima/"+name, func(t *testing.T) {
			log := installFakeLimactl(t, fake+"LIMACTL_LOG\"\n")
			require.NoError(t, call(NewLimaDriver(t.TempDir())))
			commands := readCommandLog(t, log)
			// The first command prepares the guest's directories.
			require.True(t, strings.HasPrefix(commands[len(commands)-1], "shell --workdir=/lab "+id), commands)
		})
	}
	t.Run("mock/Exec", func(t *testing.T) {
		m := newMock(t)
		m.RepoDir = t.TempDir() // stands for /lab
		require.NoError(t, m.Create(ctx, id, CreateOptions{}))
		var out bytes.Buffer
		_, err := m.Exec(ctx, id, ExecRequest{Argv: []string{"/bin/pwd"}, Stdout: &out})
		require.NoError(t, err)
		got, err := os.Stat(strings.TrimSpace(out.String()))
		require.NoError(t, err)
		want, err := os.Stat(m.RepoDir)
		require.NoError(t, err)
		require.True(t, os.SameFile(want, got), out.String())
	})
}

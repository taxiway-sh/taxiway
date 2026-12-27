package driver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
)

// The lab directory holds pushed work and what is needed to retry a removal.
func TestFailedDeleteKeepsTheLabDirectory(t *testing.T) {
	for name, tc := range map[string]struct {
		install func(*testing.T, string) string
		failOn  string
		driver  func(string) Driver
	}{
		"docker container": {installFakeDocker, "rm -f", func(dir string) Driver { return NewDockerDriver(dir) }},
		"docker volume":    {installFakeDocker, "volume rm", func(dir string) Driver { return NewDockerDriver(dir) }},
		"lima instance":    {installFakeLimactl, "delete --force", func(dir string) Driver { return NewLimaDriver(dir) }},
	} {
		t.Run(name, func(t *testing.T) {
			tc.install(t, "#!/bin/sh\nif [ \"$1 $2\" = '"+tc.failOn+"' ]; then echo 'resource is busy' >&2; exit 1; fi\nexit 0\n")
			stateDir := t.TempDir()
			work := filepath.Join(stateDir, "demo", "git", "HEAD")
			require.NoError(t, os.MkdirAll(filepath.Dir(work), 0o755))
			require.NoError(t, os.WriteFile(work, []byte("lab work\n"), 0o644))

			err := deleteLab(tc.driver(stateDir), stateDir, "taxiway-demo")

			require.ErrorContains(t, err, "resource is busy")
			require.FileExists(t, work)
		})
	}
}

// A lab created by its full name has files under both of its names. ref.json goes
// last, so that a removal that failed can be run again.
func TestLimaDeleteRemovesBothLabDirectories(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may delete anything")
	}
	for name, locked := range map[string]bool{"everything can be deleted": false, "a file cannot be deleted": true} {
		t.Run(name, func(t *testing.T) {
			installFakeLimactl(t, "#!/bin/sh\nexit 0\n")
			stateDir := t.TempDir()
			short := filepath.Join(stateDir, "demo")
			full := filepath.Join(stateDir, "taxiway-demo")
			work := filepath.Join(short, "work")
			for path, content := range map[string]string{
				filepath.Join(short, "ref.json"):              `{"version": 1, "lab": "taxiway-demo", "orch": "codex", "driver": "lima"}`,
				filepath.Join(work, "notes.txt"):              "lab work\n",
				filepath.Join(full, "git", "HEAD"):            "pushed work\n",
				filepath.Join(full, "recordings", "one.cast"): "recording\n",
			} {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
			}
			if locked {
				require.NoError(t, os.Chmod(work, 0o500))
				t.Cleanup(func() { _ = os.Chmod(work, 0o755) })
			}

			err := deleteLab(NewLimaDriver(stateDir), stateDir, "taxiway-demo")

			require.NoDirExists(t, filepath.Join(full, "git"))
			if locked {
				require.ErrorContains(t, err, "remove the state of taxiway-demo")
				require.FileExists(t, filepath.Join(short, "ref.json"))
				return
			}
			require.NoError(t, err)
			require.NoDirExists(t, full)
			require.NoDirExists(t, short)
		})
	}
}

// deleteLab deletes a lab as rm does.
func deleteLab(d Driver, stateDir, id string) error {
	dirs, err := config.LabStateDirs(stateDir, id)
	if err != nil {
		return err
	}
	return d.Delete(context.Background(), id, dirs)
}

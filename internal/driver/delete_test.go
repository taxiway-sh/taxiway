package driver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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

			err := tc.driver(stateDir).Delete(context.Background(), "taxiway-demo")

			require.ErrorContains(t, err, "resource is busy")
			require.FileExists(t, work)
		})
	}
}

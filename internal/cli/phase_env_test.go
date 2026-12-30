package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
)

// A variable that no lab script names looks as if it carried a value, and does not.
func TestLabScriptsNameEveryVariableTheyReceive(t *testing.T) {
	repoDir, err := filepath.Abs("../..")
	require.NoError(t, err)
	named := map[string]bool{}
	comment := regexp.MustCompile(`(?m)^\s*#.*$`)
	variable := regexp.MustCompile(`\w+`)
	for _, dir := range []string{"agents", "infra", "orchestrators"} {
		require.NoError(t, filepath.WalkDir(filepath.Join(repoDir, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !slices.Contains([]string{".sh", ".py"}, filepath.Ext(path)) {
				return err
			}
			data, err := os.ReadFile(path)
			for _, word := range variable.FindAllString(comment.ReplaceAllString(string(data), ""), -1) {
				named[word] = true
			}
			return err
		}))
	}

	// The models of the catalog retire: the date must not change the result.
	previous := modelNow
	modelNow = func() time.Time { return time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { modelNow = previous })
	t.Setenv("TAXIWAY_HQ_DIR", "/lab/work/gt")

	for _, orch := range []string{"claude-code", "codex", "gastown", "gascity"} {
		t.Run(orch, func(t *testing.T) {
			env, err := buildBaseEnv(repoDir, config.LabRef{Lab: "demo", Orch: orch, Driver: "mock", Workspace: &config.Workspace{
				Repo: "https://example.com/demo.git", Ref: "main", Path: "sub", Fork: "file:///lab/git/demo.git",
			}})
			require.NoError(t, err)
			manifest, err := config.LoadOrchManifest(repoDir, orch)
			require.NoError(t, err)
			for _, agent := range manifestAgents(manifest) {
				_, err := injectAgentAuthEnv(repoDir, agent, env)
				require.NoError(t, err)
			}
			require.Contains(t, env, "TAXIWAY_LAB")
			require.Contains(t, env, "TAXIWAY_AUTH_MODE")
			for name := range env {
				// Settings are declared, and checked, in the manifests.
				if !strings.HasPrefix(name, "TAXIWAY_SET_") {
					assert.True(t, named[name], "no lab script names %s", name)
				}
			}
		})
	}
}

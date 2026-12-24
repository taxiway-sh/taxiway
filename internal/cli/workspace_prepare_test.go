package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

// workspaceRemotes is a source repository, the lab's bare origin prepared from
// it, and an agent clone that pushes to that origin. All of it is real Git.
type workspaceRemotes struct {
	state  *RootState
	ref    config.LabRef
	source string
	bare   string
	agent  string
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func commitFile(t *testing.T, dir, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644))
	gitOutput(t, dir, "add", name)
	gitOutput(t, dir, "commit", "-q", "-m", "add "+name)
	return gitOutput(t, dir, "rev-parse", "HEAD")
}

func newWorkspaceRemotes(t *testing.T, repoRef string) workspaceRemotes {
	t.Helper()
	// Keep the user's Git configuration (signing, hooks) out of the test.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "Test")
		t.Setenv("GIT_"+who+"_EMAIL", "test@example.invalid")
	}

	tmp := t.TempDir()
	r := workspaceRemotes{source: filepath.Join(tmp, "proj"), agent: filepath.Join(tmp, "agent")}
	require.NoError(t, os.MkdirAll(r.source, 0o755))
	gitOutput(t, r.source, "init", "-q", "-b", "main")
	commitFile(t, r.source, "first")

	stateDir := filepath.Join(tmp, "state")
	r.state = &RootState{RepoDir: tmp, Flags: GlobalFlags{StateDir: stateDir}, Driver: driver.NewMockDriver(stateDir)}
	r.ref = config.LabRef{Lab: "mylab", Orch: "claude-code", Driver: "mock", Workspace: &config.Workspace{Repo: r.source, Ref: repoRef}}
	r.prepare(t)
	r.bare = hostWorkspaceBareRepoPath(stateDir, r.ref)
	gitOutput(t, tmp, "clone", "-q", r.bare, r.agent)
	return r
}

func (r *workspaceRemotes) prepare(t *testing.T) {
	t.Helper()
	require.NoError(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref))
}

func TestWorkspaceRefreshKeepsBranchesPushedByTheLab(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "feature")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "feature")

	r.prepare(t)

	require.Equal(t, pushed, gitOutput(t, r.bare, "rev-parse", "refs/heads/feature"))
}

func TestWorkspaceRefreshKeepsCommitsTheLabPushedToASourceBranch(t *testing.T) {
	for name, repoRef := range map[string]string{"default branch": "", "explicit ref": "main"} {
		t.Run(name, func(t *testing.T) {
			r := newWorkspaceRemotes(t, repoRef)
			pushed := commitFile(t, r.agent, "agent-work")
			gitOutput(t, r.agent, "push", "-q", "origin", "main")

			r.prepare(t)
			require.Equal(t, pushed, gitOutput(t, r.bare, "rev-parse", "refs/heads/main"), "source unchanged")

			commitFile(t, r.source, "source-work")
			r.prepare(t)
			require.Equal(t, pushed, gitOutput(t, r.bare, "rev-parse", "refs/heads/main"), "source diverged")
		})
	}
}

func TestWorkspaceRefreshBringsSourceUpdates(t *testing.T) {
	r := newWorkspaceRemotes(t, "main")
	// A branch the lab moved must not hold back the others.
	gitOutput(t, r.source, "branch", "moved")
	r.prepare(t)
	gitOutput(t, r.agent, "checkout", "-q", "-b", "moved")
	commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "moved")

	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "new")
	gitOutput(t, r.source, "tag", "v1")
	r.prepare(t)

	for _, ref := range []string{"refs/heads/main", "refs/heads/new", "refs/tags/v1"} {
		require.Equal(t, updated, gitOutput(t, r.bare, "rev-parse", ref), ref)
	}
}

func TestWorkspaceRefreshFailsWhenTheSourceIsUnreachable(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.source))

	err := prepareWorkspaceRepository(testCtx(t), r.state, &r.ref)

	require.ErrorContains(t, err, "update workspace bare repo")
}

package cli

import (
	"context"
	"errors"
	"fmt"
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
	// Replace the user's Git configuration (signing, hooks). Pruning is a
	// common setting there, and must not reach the refs the lab pushed.
	globalConfig := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(globalConfig, []byte("[fetch]\n\tprune = true\n\tpruneTags = true\n"), 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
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

func (r *workspaceRemotes) bareRef(t *testing.T, name string) string {
	t.Helper()
	return gitOutput(t, r.bare, "for-each-ref", "--format=%(objectname)", name)
}

func TestWorkspaceRefreshKeepsRefsCreatedByTheLab(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "feature")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "tag", "lab-tag")
	gitOutput(t, r.agent, "push", "-q", "origin", "feature", "lab-tag")

	r.prepare(t)

	require.Equal(t, pushed, r.bareRef(t, "refs/heads/feature"))
	require.Equal(t, pushed, r.bareRef(t, "refs/tags/lab-tag"))
}

func TestWorkspaceRefreshKeepsCommitsTheLabPushedToASourceBranch(t *testing.T) {
	for _, repoRef := range []string{"", "main", "refs/heads/main"} {
		t.Run("ref="+repoRef, func(t *testing.T) {
			r := newWorkspaceRemotes(t, repoRef)
			pushed := commitFile(t, r.agent, "agent-work")
			gitOutput(t, r.agent, "push", "-q", "origin", "main")

			r.prepare(t)
			require.Equal(t, pushed, r.bareRef(t, "refs/heads/main"), "source unchanged")

			updated := commitFile(t, r.source, "source-work")
			r.prepare(t)
			require.Equal(t, pushed, r.bareRef(t, "refs/heads/main"), "source diverged")
			gitOutput(t, r.agent, "fetch", "-q", "origin", "refs/taxiway/source/heads/main")
			require.Equal(t, updated, gitOutput(t, r.agent, "rev-parse", "FETCH_HEAD"), "source version available")

			gitOutput(t, r.source, "checkout", "-q", "-b", "other")
			gitOutput(t, r.source, "branch", "-D", "main")
			r.prepare(t)
			require.Equal(t, pushed, r.bareRef(t, "refs/heads/main"), "source deleted the branch")
		})
	}
}

func TestWorkspaceRefreshFastForwardsALabBranchMergedInTheSource(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "main")
	gitOutput(t, r.source, "pull", "-q", r.agent, "main")
	merged := commitFile(t, r.source, "source-work")

	r.prepare(t)

	require.Equal(t, merged, r.bareRef(t, "refs/heads/main"))
}

func TestWorkspaceRefreshBringsSourceUpdates(t *testing.T) {
	r := newWorkspaceRemotes(t, "main")
	for _, branch := range []string{"moved", "rewritten", "deleted", "topic"} {
		gitOutput(t, r.source, "branch", branch)
	}
	gitOutput(t, r.source, "tag", "latest")
	r.prepare(t)
	// A branch the lab moved must not hold back the others.
	gitOutput(t, r.agent, "checkout", "-q", "-b", "moved")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "moved")

	gitOutput(t, r.source, "branch", "-D", "deleted", "topic")
	gitOutput(t, r.source, "checkout", "-q", "--orphan", "unrelated")
	rewritten := commitFile(t, r.source, "rewritten-history")
	gitOutput(t, r.source, "branch", "-f", "rewritten")
	gitOutput(t, r.source, "checkout", "-q", "main")
	updated := commitFile(t, r.source, "source-work")
	for _, branch := range []string{"new", "topic/a"} {
		gitOutput(t, r.source, "branch", branch)
	}
	gitOutput(t, r.source, "tag", "-f", "latest")
	gitOutput(t, r.source, "branch", "-f", "moved")
	r.prepare(t)

	for _, ref := range []string{"refs/heads/main", "refs/heads/new", "refs/heads/topic/a", "refs/tags/latest"} {
		require.Equal(t, updated, r.bareRef(t, ref), ref)
	}
	require.Equal(t, rewritten, r.bareRef(t, "refs/heads/rewritten"))
	require.Empty(t, r.bareRef(t, "refs/heads/deleted"))
	require.Equal(t, pushed, r.bareRef(t, "refs/heads/moved"))
}

func TestWorkspaceRefreshKeepsALabBranchThatBlocksASourceBranch(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "topic")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "topic")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "topic/a")

	r.prepare(t)

	require.Equal(t, pushed, r.bareRef(t, "refs/heads/topic"))
	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))

	gitOutput(t, r.agent, "push", "-q", "origin", ":topic")
	r.prepare(t)
	require.Equal(t, updated, r.bareRef(t, "refs/heads/topic/a"), "no longer blocked")
}

// A lab push that also reaches the source is still the lab's: what the source
// does with it later must not remove it from the lab.
func TestWorkspaceRefreshKeepsLabPushesTheSourceHeldForAWhile(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "main", "main:feature")
	gitOutput(t, r.source, "pull", "-q", r.agent, "main")
	gitOutput(t, r.source, "branch", "feature")
	r.prepare(t)

	gitOutput(t, r.source, "branch", "-D", "feature")
	gitOutput(t, r.source, "reset", "-q", "--hard", first)
	commitFile(t, r.source, "source-work")
	r.prepare(t)

	require.Equal(t, pushed, r.bareRef(t, "refs/heads/feature"))
	require.Equal(t, pushed, r.bareRef(t, "refs/heads/main"))
}

func TestWorkspaceRefreshRecoversFromAnInterruptedRun(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "deleted")
	gitOutput(t, r.source, "tag", "latest")
	r.prepare(t)
	gitOutput(t, r.source, "branch", "-D", "deleted")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "tag", "-f", "latest")

	runGit := runWorkspaceGit
	t.Cleanup(func() { runWorkspaceGit = runGit })
	runWorkspaceGit = func(ctx context.Context, dir, stdin string, args ...string) (string, error) {
		if args[0] == "update-ref" {
			return "", errors.New("interrupted")
		}
		return runGit(ctx, dir, stdin, args...)
	}
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "interrupted")
	runWorkspaceGit = runGit
	r.prepare(t)

	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
	require.Equal(t, updated, r.bareRef(t, "refs/tags/latest"))
	require.Empty(t, r.bareRef(t, "refs/heads/deleted"))
}

func TestWorkspaceRefreshLeavesABranchTheLabDeleted(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "topic")
	r.prepare(t)
	gitOutput(t, r.agent, "push", "-q", "origin", ":topic")
	commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "-f", "topic")

	r.prepare(t)

	require.Empty(t, r.bareRef(t, "refs/heads/topic"))
}

func TestWorkspaceRefBringsBackABranchTheLabDeleted(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "topic")
	r.ref.Workspace.Ref = "topic"
	r.prepare(t)
	gitOutput(t, r.agent, "push", "-q", "origin", ":topic")

	r.prepare(t)

	require.Equal(t, gitOutput(t, r.source, "rev-parse", "topic"), r.bareRef(t, "refs/heads/topic"))
}

func TestWorkspaceRefreshFollowsTheDefaultBranch(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "-m", "main", "trunk")
	updated := commitFile(t, r.source, "source-work")

	r.prepare(t)

	clone := filepath.Join(t.TempDir(), "clone")
	gitOutput(t, "", "clone", "-q", r.bare, clone)
	require.Equal(t, "trunk", gitOutput(t, clone, "symbolic-ref", "--short", "HEAD"))
	require.Equal(t, updated, gitOutput(t, clone, "rev-parse", "HEAD"))
}

func TestWorkspaceRefreshFollowsARenameThatOnlyChangesCase(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "Feature")
	r.prepare(t)
	gitOutput(t, r.bare, "config", "core.ignorecase", "true")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "-D", "Feature")
	gitOutput(t, r.source, "branch", "feature")

	r.prepare(t)

	names := gitOutput(t, r.bare, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	require.Contains(t, names, "refs/heads/feature "+updated)
	require.NotContains(t, names, "refs/heads/Feature ")
}

func TestWorkspaceIgnoresTheUsersRemoteName(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.bare))
	gitOutput(t, r.source, "config", "--global", "clone.defaultRemoteName", "upstream")
	r.prepare(t)
	updated := commitFile(t, r.source, "source-work")

	r.prepare(t)

	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
}

// A mirror without applied refs, as v0.4.0 made it: nothing shows which refs the
// lab changed, so none may lose commits.
func TestWorkspaceRefreshOnlyAddsCommitsToAPlainMirror(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	for _, branch := range []string{"rewritten", "deleted"} {
		gitOutput(t, r.source, "branch", branch)
	}
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	require.NoError(t, os.RemoveAll(r.bare))
	gitOutput(t, "", "clone", "-q", "--mirror", r.source, r.bare)
	gitOutput(t, r.source, "checkout", "-q", "--orphan", "unrelated")
	commitFile(t, r.source, "rewritten-history")
	gitOutput(t, r.source, "branch", "-f", "rewritten")
	gitOutput(t, r.source, "branch", "-D", "deleted")
	gitOutput(t, r.source, "checkout", "-q", "main")
	updated := commitFile(t, r.source, "source-work")

	r.prepare(t)

	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
	require.Equal(t, first, r.bareRef(t, "refs/heads/rewritten"))
	require.Equal(t, first, r.bareRef(t, "refs/heads/deleted"))
}

func TestWorkspaceRefreshLeavesNamesTheFilesystemConfuses(t *testing.T) {
	for _, names := range [][2]string{{"Fix", "fix"}, {"Fix/a", "fix/b"}, {"Topic", "topic/a"}} {
		t.Run(names[0]+" "+names[1], func(t *testing.T) {
			r := newWorkspaceRemotes(t, "")
			first := gitOutput(t, r.source, "rev-parse", "HEAD")
			// Packed refs hold both names whatever the filesystem of this machine;
			// the files of reflogs would not.
			gitOutput(t, r.source, "config", "core.logAllRefUpdates", "false")
			for _, name := range names {
				gitOutput(t, r.source, "branch", name)
				gitOutput(t, r.source, "pack-refs", "--all")
			}
			require.NoError(t, os.RemoveAll(r.bare))
			r.prepare(t)
			gitOutput(t, r.bare, "config", "core.ignorecase", "true")
			updated := commitFile(t, r.source, "source-work")
			gitOutput(t, r.source, "branch", "-f", names[1])

			r.prepare(t)

			require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
			for _, name := range names {
				require.Equal(t, first, r.bareRef(t, "refs/heads/"+name), name)
			}
		})
	}
}

func TestWorkspaceRefreshLeavesASourceNameTheLabUsesInAnotherCase(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.bare, "config", "core.ignorecase", "true")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "Fix")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "Fix")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "fix")

	r.prepare(t)

	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
	require.Equal(t, pushed, r.bareRef(t, "refs/heads/Fix"))
	require.Empty(t, r.bareRef(t, "refs/heads/fix"))
}

// The lab's "fix" and the source's "Fix" can be the same file or not, and can
// hold the same commit or not.
func TestWorkspaceRefreshDeletesANameTheLabUsesInAnotherCase(t *testing.T) {
	for _, sameCommit := range []bool{true, false} {
		t.Run(fmt.Sprintf("same commit=%v", sameCommit), func(t *testing.T) {
			r := newWorkspaceRemotes(t, "")
			gitOutput(t, r.source, "branch", "Fix")
			r.prepare(t)
			gitOutput(t, r.bare, "config", "core.ignorecase", "true")
			gitOutput(t, r.agent, "checkout", "-q", "-b", "fix")
			if !sameCommit {
				commitFile(t, r.agent, "agent-work")
			}
			pushed := gitOutput(t, r.agent, "rev-parse", "HEAD")
			// What a push from a Linux lab leaves: "Fix" packed, "fix" in a file.
			gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:refs/heads/other")
			require.NoError(t, os.WriteFile(filepath.Join(r.bare, "refs", "heads", "fix"), []byte(pushed+"\n"), 0o644))
			gitOutput(t, r.source, "branch", "-D", "Fix")
			updated := commitFile(t, r.source, "source-work")

			r.prepare(t)
			r.prepare(t)

			names := gitOutput(t, r.bare, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
			require.Contains(t, names, "refs/heads/fix "+pushed)
			require.NotContains(t, names, "refs/heads/Fix ")
			require.Contains(t, names, "refs/heads/main "+updated)
		})
	}
}

func TestWorkspaceRefreshFollowsPullRequestsAndNotes(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	for _, ref := range []string{"refs/pull/1/head", "refs/pull/2/head", "refs/pull/3/head"} {
		gitOutput(t, r.source, "update-ref", ref, first)
	}
	gitOutput(t, r.source, "notes", "add", "-m", "one", first)
	r.prepare(t)
	require.Equal(t, first, r.bareRef(t, "refs/pull/1/head"), "opened after the first clone")

	// The lab changes pull request 2 and the source changes everything.
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:refs/pull/2/head")
	gitOutput(t, r.source, "checkout", "-q", "--orphan", "rewritten")
	rewritten := commitFile(t, r.source, "rewritten-history")
	gitOutput(t, r.source, "checkout", "-q", "main")
	for _, ref := range []string{"refs/pull/1/head", "refs/pull/2/head", "refs/pull/4/head"} {
		gitOutput(t, r.source, "update-ref", ref, rewritten)
	}
	gitOutput(t, r.source, "update-ref", "-d", "refs/pull/3/head")
	gitOutput(t, r.source, "notes", "append", "-m", "two", first)

	r.prepare(t)

	require.Equal(t, rewritten, r.bareRef(t, "refs/pull/1/head"), "rewritten")
	require.Equal(t, pushed, r.bareRef(t, "refs/pull/2/head"), "changed by the lab")
	require.Equal(t, rewritten, r.bareRef(t, "refs/taxiway/source/pull/2/head"), "source version available")
	require.Empty(t, r.bareRef(t, "refs/pull/3/head"), "deleted")
	require.Equal(t, rewritten, r.bareRef(t, "refs/pull/4/head"), "opened later")
	require.Equal(t, gitOutput(t, r.source, "rev-parse", "refs/notes/commits"), r.bareRef(t, "refs/notes/commits"))
}

// A source can hold Taxiway's own refs, if a lab's repository was copied to it.
func TestWorkspaceIgnoresTaxiwayRefsOfTheSource(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "update-ref", "refs/taxiway/source/heads/main", first)
	gitOutput(t, r.source, "update-ref", "refs/taxiway/applied/heads/main", first)
	updated := commitFile(t, r.source, "source-work")
	require.NoError(t, os.RemoveAll(r.bare))
	r.prepare(t)
	require.Equal(t, updated, r.bareRef(t, "refs/taxiway/source/heads/main"))

	updated = commitFile(t, r.source, "more-source-work")
	r.prepare(t)

	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
	require.Empty(t, r.bareRef(t, "refs/taxiway/source/taxiway/source/heads/main"))
}

func TestWorkspaceRefreshSucceedsWhenRefsCannotBePacked(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	updated := commitFile(t, r.source, "source-work")
	require.NoError(t, os.WriteFile(filepath.Join(r.bare, "packed-refs.lock"), nil, 0o600))

	r.prepare(t)

	require.Equal(t, updated, r.bareRef(t, "refs/heads/main"))
}

func TestWorkspaceCloneInterruptedBeforeRecordingStartsAgain(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.bare))
	runGit := runWorkspaceGit
	t.Cleanup(func() { runWorkspaceGit = runGit })
	runWorkspaceGit = func(ctx context.Context, dir, stdin string, args ...string) (string, error) {
		if args[0] == "update-ref" {
			return "", errors.New("interrupted")
		}
		return runGit(ctx, dir, stdin, args...)
	}
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "interrupted")
	runWorkspaceGit = runGit
	r.prepare(t)

	gitOutput(t, r.source, "checkout", "-q", "--orphan", "rewritten")
	rewritten := commitFile(t, r.source, "rewritten-history")
	gitOutput(t, r.source, "branch", "-f", "main")
	r.prepare(t)

	require.Equal(t, rewritten, r.bareRef(t, "refs/heads/main"))
}

func TestWorkspaceRefCanBeAPullRequest(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	head := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "update-ref", "refs/pull/1/head", head)
	r.ref.Workspace.Ref = "pull/1/head"
	r.prepare(t)
	r.prepare(t)

	require.Equal(t, head, r.bareRef(t, "refs/heads/pull/1/head"))
}

func TestWorkspacePullRequestFollowsARewriteUnlessTheLabChangedIt(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	const branch = "refs/heads/pull/1/head"
	rewrite := func(name string) string {
		gitOutput(t, r.source, "checkout", "-q", "--orphan", name)
		id := commitFile(t, r.source, name)
		gitOutput(t, r.source, "update-ref", "refs/pull/1/head", id)
		gitOutput(t, r.source, "checkout", "-q", "main")
		return id
	}
	rewrite("one")
	r.ref.Workspace.Ref = "pull/1/head"
	r.prepare(t)

	second := rewrite("two")
	r.prepare(t)
	require.Equal(t, second, r.bareRef(t, branch), "untouched by the lab")

	gitOutput(t, r.agent, "fetch", "-q", "origin", branch)
	gitOutput(t, r.agent, "checkout", "-q", "FETCH_HEAD")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:"+branch)
	rewrite("three")
	r.prepare(t)
	require.Equal(t, pushed, r.bareRef(t, branch), "changed by the lab")

	gitOutput(t, r.source, "update-ref", "-d", "refs/pull/1/head")
	r.prepare(t)
	require.Equal(t, pushed, r.bareRef(t, branch), "gone from the source")
}

func TestWorkspaceRefKeepsATagTheLabMovedAndTheSourceDeleted(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "tag", "v1")
	r.ref.Workspace.Ref = "v1"
	r.prepare(t)
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "-f", "origin", "HEAD:refs/tags/v1")
	gitOutput(t, r.source, "tag", "-d", "v1")

	r.prepare(t)

	require.Equal(t, pushed, r.bareRef(t, "refs/tags/v1"))
}

func TestWorkspaceRefCanBeATagOrACommit(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "tag", "-a", "-m", "release", "v1")
	second := commitFile(t, r.source, "source-work")
	for name, want := range map[string]string{"v1": first, first: first, second: second} {
		r.ref.Workspace.Ref = name
		r.prepare(t)
		r.prepare(t)
		clone := filepath.Join(t.TempDir(), "clone")
		gitOutput(t, "", "clone", "-q", "--branch", name, r.bare, clone)
		require.Equal(t, want, gitOutput(t, clone, "rev-parse", "HEAD"), name)
	}
	require.Empty(t, r.bareRef(t, "refs/heads/v1"), "a branch would hide later moves of the tag")
}

func TestWorkspaceRefreshFailsWhenTheSourceIsUnreachable(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.source))

	err := prepareWorkspaceRepository(testCtx(t), r.state, &r.ref)

	require.ErrorContains(t, err, "update workspace bare repo")
}

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

// workspaceRemotes is a source repository and the lab's mirror prepared from
// it, all of it real Git. Commands of the lab run here with LAB_MOCK=1, on the
// folders that stand for its mounts.
type workspaceRemotes struct {
	state   *RootState
	mock    *driver.MockDriver
	ref     config.LabRef
	source  string // the user's repository
	host    string // the host's copy of it
	mirror  string // the host side of the lab's mirror
	labWork string
	agent   string // a clone that pushes to the mirror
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

func newWorkspaceRemotes(t *testing.T, repoRef string) *workspaceRemotes {
	t.Helper()
	// Replace the user's Git configuration (signing, hooks).
	globalConfig := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(globalConfig, nil, 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "Test")
		t.Setenv("GIT_"+who+"_EMAIL", "test@example.invalid")
	}

	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	r := &workspaceRemotes{mock: driver.NewMockDriver(stateDir), source: filepath.Join(tmp, "proj"), labWork: filepath.Join(tmp, "work")}
	gitOutput(t, tmp, "init", "-q", "-b", "main", r.source)
	r.state = &RootState{RepoDir: tmp, Flags: GlobalFlags{StateDir: stateDir}, Driver: r.mock}
	r.ref = config.LabRef{Lab: "mylab", Orch: "claude-code", Driver: "mock", Workspace: &config.Workspace{Repo: r.source, Ref: repoRef}}
	r.host = hostWorkspaceSourcePath(stateDir, r.ref)
	r.mirror = hostWorkspaceBareRepoPath(stateDir, r.ref)
	require.NoError(t, os.MkdirAll(filepath.Dir(r.mirror), 0o755))
	require.NoError(t, os.MkdirAll(r.labWork, 0o755))

	r.mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		argv := make([]string, len(req.Argv))
		for i, arg := range req.Argv {
			arg = strings.ReplaceAll(arg, LabGitRoot, filepath.Dir(r.mirror))
			argv[i] = strings.ReplaceAll(arg, LabWorkRoot, r.labWork)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = r.labWork
		cmd.Env = append(os.Environ(), "LAB_MOCK=1")
		cmd.Stdin = req.Stdin
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = nil
		}
		return driver.MockExecResponse{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: cmd.ProcessState.ExitCode(), Err: err}
	}
	r.mock.CopyResponder = func(_, src, dst string) error {
		info, err := os.Stat(src)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		data, err := os.ReadFile(src)
		require.NoError(t, err)
		return os.WriteFile(strings.ReplaceAll(dst, LabWorkRoot, r.labWork), data, 0o600)
	}
	require.NoError(t, r.mock.Create(testCtx(t), idName(r.ref.Lab), driver.CreateOptions{}))
	return r
}

// newPushedWorkspaceRemotes also prepares the mirror from a first commit, and
// gives it an agent.
func newPushedWorkspaceRemotes(t *testing.T, repoRef string) *workspaceRemotes {
	t.Helper()
	r := newWorkspaceRemotes(t, repoRef)
	// Pruning is a common setting, and must not reach the refs the lab pushed.
	gitOutput(t, r.source, "config", "--global", "fetch.prune", "true")
	gitOutput(t, r.source, "config", "--global", "fetch.pruneTags", "true")
	commitFile(t, r.source, "first")
	r.prepare(t)
	r.agent = filepath.Join(t.TempDir(), "agent")
	gitOutput(t, r.source, "clone", "-q", r.mirror, r.agent)
	return r
}

func (r *workspaceRemotes) prepare(t *testing.T) {
	t.Helper()
	require.NoError(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref))
}

func (r *workspaceRemotes) mirrorRef(t *testing.T, name string) string {
	t.Helper()
	return gitOutput(t, r.source, "--git-dir="+r.mirror, "for-each-ref", "--format=%(objectname)", name)
}

// requireNoBundle checks that nothing of the transfer is left on either side.
func (r *workspaceRemotes) requireNoBundle(t *testing.T) {
	t.Helper()
	left, err := os.ReadDir(r.labWork)
	require.NoError(t, err)
	require.Empty(t, left)
	left, err = os.ReadDir(filepath.Dir(r.host))
	require.NoError(t, err)
	require.Len(t, left, 1, "only the repository stays in the host's folder")
}

func TestWorkspaceHostGitIgnoresWhatTheLabWrites(t *testing.T) {
	// Each case writes what a lab can write in its mirror. The marker appears if
	// the host, rather than the lab, acts on it.
	write := func(t *testing.T, path, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o755))
	}
	script := func(marker, then string) string {
		return "#!/bin/sh\n[ -n \"$LAB_MOCK\" ] && touch '" + marker + ".lab' || touch '" + marker + "'\n" + then + "\n"
	}
	t.Run("hook", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "main")
		commitFile(t, r.source, "first")
		r.prepare(t)
		marker := filepath.Join(t.TempDir(), "marker")
		write(t, filepath.Join(r.mirror, "hooks", "reference-transaction"), script(marker, ""))

		updated := commitFile(t, r.source, "second")
		r.prepare(t)

		require.NoFileExists(t, marker)
		require.FileExists(t, marker+".lab", "the lab's own Git still runs the lab's hooks")
		require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	})
	t.Run("settings", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "main")
		commitFile(t, r.source, "first")
		r.prepare(t)
		marker := filepath.Join(t.TempDir(), "marker")
		helper := filepath.Join(r.mirror, "helper")
		write(t, helper, script(marker, `exec git-upload-pack "$@"`))
		mirrorGit := "--git-dir=" + r.mirror
		gitOutput(t, r.source, mirrorGit, "config", "remote.origin.url", r.source)
		gitOutput(t, r.source, mirrorGit, "config", "remote.origin.uploadpack", helper)
		gitOutput(t, r.source, mirrorGit, "config", "core.alternateRefsCommand", helper)

		updated := commitFile(t, r.source, "second")
		r.prepare(t)

		require.NoFileExists(t, marker)
		require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	})
	t.Run("link", func(t *testing.T) {
		// In a real lab the link leads to a path of the lab. The mock has only one
		// filesystem, so the lab's own update of the mirror is left out.
		r := newWorkspaceRemotes(t, "main")
		commitFile(t, r.source, "first")
		r.prepare(t)
		other := filepath.Join(t.TempDir(), "other.git")
		gitOutput(t, r.source, "clone", "-q", "--mirror", r.source, other)
		gitOutput(t, r.source, "--git-dir="+other, "update-ref", "refs/heads/only-here", "main")
		require.NoError(t, os.RemoveAll(r.mirror))
		require.NoError(t, os.Symlink(other, r.mirror))
		respond := r.mock.ExecResponder
		r.mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
			if slices.Contains(req.Argv, "fetch") && slices.Contains(req.Argv, "--stdin") {
				return driver.MockExecResponse{ExitCode: 1}
			}
			return respond(id, req)
		}

		require.Error(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref))

		require.NotEmpty(t, gitOutput(t, r.source, "--git-dir="+other, "for-each-ref", "refs/heads/only-here"))
	})
	t.Run("working directory", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "main")
		commitFile(t, r.source, "first")
		r.prepare(t)
		runGit := runWorkspaceGit
		t.Cleanup(func() { runWorkspaceGit = runGit })
		calls := 0
		runWorkspaceGit = func(ctx context.Context, dir, repo string, args ...string) (string, error) {
			calls++
			require.Equal(t, filepath.Dir(r.host), dir, "git %v", args)
			if args[0] != "clone" {
				require.Equal(t, r.host, repo, "git %v", args)
			}
			return runGit(ctx, dir, repo, args...)
		}
		t.Chdir(r.mirror)
		r.prepare(t)
		require.NoError(t, os.RemoveAll(r.host))
		r.prepare(t)
		require.NotZero(t, calls)
	})
}

func TestWorkspaceMirrorFollowsTheSource(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := commitFile(t, r.source, "first")
	gitOutput(t, r.source, "tag", "v1")
	gitOutput(t, r.source, "branch", "old")
	gitOutput(t, r.source, "update-ref", "refs/pull/1/head", "HEAD")
	r.prepare(t)
	r.requireNoBundle(t)
	for _, ref := range []string{"refs/heads/main", "refs/heads/old", "refs/tags/v1", "refs/pull/1/head"} {
		require.Equal(t, first, r.mirrorRef(t, ref), ref)
	}
	require.Equal(t, "refs/heads/main", gitOutput(t, r.source, "--git-dir="+r.mirror, "symbolic-ref", "HEAD"))
	require.NotContains(t, gitOutput(t, r.source, "--git-dir="+r.mirror, "config", "--list", "--local"), r.source,
		"the mirror does not record the source address")
	info, err := os.Stat(filepath.Dir(r.host))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	gitOutput(t, r.source, "branch", "-q", "-D", "old")
	gitOutput(t, r.source, "checkout", "-q", "-b", "trunk")
	updated := commitFile(t, r.source, "second")
	gitOutput(t, r.source, "commit", "-q", "--amend", "-m", "rewritten")
	rewritten := gitOutput(t, r.source, "rev-parse", "HEAD")
	require.NotEqual(t, updated, rewritten)
	r.prepare(t)
	require.Equal(t, rewritten, r.mirrorRef(t, "refs/heads/trunk"))
	require.Empty(t, r.mirrorRef(t, "refs/heads/old"))
	require.Equal(t, "refs/heads/trunk", gitOutput(t, r.source, "--git-dir="+r.mirror, "symbolic-ref", "HEAD"))
}

func TestWorkspaceMirrorKeepsOneCopyOfTheSource(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	// Keep every received pack, and never repack.
	gitOutput(t, r.source, "config", "--global", "transfer.unpackLimit", "1")
	gitOutput(t, r.source, "config", "--global", "gc.auto", "0")
	gitOutput(t, r.source, "config", "--global", "maintenance.auto", "false")
	commitFile(t, r.source, "first")
	r.prepare(t)
	for _, name := range []string{"second", "third"} {
		commitFile(t, r.source, name)
		r.prepare(t)
	}
	objects := len(strings.Split(gitOutput(t, r.source, "rev-list", "--all", "--objects"), "\n"))
	require.Contains(t, gitOutput(t, r.source, "--git-dir="+r.mirror, "count-objects", "-v"), fmt.Sprintf("in-pack: %d\n", objects))
}

func TestWorkspacePreparationWithARelativeStateDir(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := commitFile(t, r.source, "first")
	t.Chdir(filepath.Dir(r.state.Flags.StateDir))
	r.state.Flags.StateDir = filepath.Base(r.state.Flags.StateDir)
	r.prepare(t)
	r.requireNoBundle(t)
	require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspaceLabAnswers(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := commitFile(t, r.source, "first")
	respond := r.mock.ExecResponder
	r.mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		response := respond(id, req)
		response.Stdout = "a line of the profile\n" + response.Stdout
		return response
	}
	r.prepare(t)
	r.prepare(t)
	require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))

	r.mock.ExecResponder = func(string, driver.ExecRequest) driver.MockExecResponse {
		return driver.MockExecResponse{Stdout: "something else\n"}
	}
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "unexpected answer")

	output := labOutput{limit: labOutputLimit}
	_, err := output.Write(make([]byte, 15<<20))
	require.NoError(t, err)
	_, err = output.Write(make([]byte, 2<<20))
	require.Error(t, err)
}

func TestWorkspaceMirrorHasTheRequestedRef(t *testing.T) {
	for _, name := range []string{"main", "pull/1/head", "commit"} {
		t.Run(name, func(t *testing.T) {
			r := newWorkspaceRemotes(t, name)
			first := commitFile(t, r.source, "first")
			gitOutput(t, r.source, "update-ref", "refs/pull/1/head", "HEAD")
			if name == "commit" {
				r.ref.Workspace.Ref = first
			}
			r.prepare(t)
			r.prepare(t)
			require.Equal(t, first, r.mirrorRef(t, "refs/heads/"+r.ref.Workspace.Ref))
		})
	}
}

func TestWorkspaceMirrorOfAnUnusualSource(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run("empty, "+format, func(t *testing.T) {
			r := newWorkspaceRemotes(t, "")
			require.NoError(t, os.RemoveAll(r.source))
			gitOutput(t, filepath.Dir(r.source), "init", "-q", "-b", "main", "--object-format="+format, r.source)
			r.prepare(t)
			gitOutput(t, r.source, "clone", "-q", r.mirror, filepath.Join(t.TempDir(), "clone"))
			first := commitFile(t, r.source, "first")
			r.prepare(t)
			require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))
		})
	}
	t.Run("empty after a first preparation", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "")
		first := commitFile(t, r.source, "first")
		r.prepare(t)
		r.ref.Workspace.Repo = filepath.Join(t.TempDir(), "proj")
		gitOutput(t, r.source, "init", "-q", r.ref.Workspace.Repo)
		r.prepare(t)
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))
	})
	t.Run("names that differ by case", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "")
		first := commitFile(t, r.source, "first")
		// Packed refs hold both names on any filesystem.
		gitOutput(t, r.source, "pack-refs", "--all")
		packed := filepath.Join(r.source, ".git", "packed-refs")
		require.NoError(t, os.WriteFile(packed, []byte("# pack-refs with: peeled fully-peeled sorted \n"+
			first+" refs/heads/Fix\n"+first+" refs/heads/fix\n"+first+" refs/heads/main\n"), 0o644))
		r.prepare(t)
		r.prepare(t)
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/Fix"))
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/fix"))
	})
	t.Run("a branch named like a full ref", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "")
		first := commitFile(t, r.source, "first")
		gitOutput(t, r.source, "update-ref", "refs/heads/refs/heads/main", first)
		r.prepare(t)
		r.prepare(t)
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/refs/heads/main"))
	})
	t.Run("sha256", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "")
		require.NoError(t, os.RemoveAll(r.source))
		gitOutput(t, filepath.Dir(r.source), "init", "-q", "-b", "main", "--object-format=sha256", r.source)
		commitFile(t, r.source, "first")
		r.prepare(t)
		updated := commitFile(t, r.source, "second")
		r.prepare(t)
		require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	})
	t.Run("detached", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "")
		commitFile(t, r.source, "first")
		gitOutput(t, r.source, "checkout", "-q", "--detach")
		detached := commitFile(t, r.source, "second")
		r.prepare(t)
		require.Equal(t, detached, gitOutput(t, r.source, "--git-dir="+r.mirror, "rev-parse", "HEAD"))
		detached = commitFile(t, r.source, "third")
		r.prepare(t)
		require.Equal(t, detached, gitOutput(t, r.source, "--git-dir="+r.mirror, "rev-parse", "HEAD"))
	})
}

// A mirror that the host cloned itself, as earlier versions did, keeps working.
func TestWorkspaceMirrorMadeByTheHostIsUpdated(t *testing.T) {
	r := newWorkspaceRemotes(t, "main")
	commitFile(t, r.source, "first")
	gitOutput(t, r.source, "clone", "-q", "--mirror", r.source, r.mirror)
	updated := commitFile(t, r.source, "second")
	r.prepare(t)
	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspacePreparationRespectsExplicitBareRepositories(t *testing.T) {
	r := newWorkspaceRemotes(t, "main")
	gitOutput(t, r.source, "config", "--global", "safe.bareRepository", "explicit")
	commitFile(t, r.source, "first")
	r.prepare(t)
	updated := commitFile(t, r.source, "second")
	r.prepare(t)
	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspacePreparationRemovesTheBundleAfterAFailure(t *testing.T) {
	for _, step := range []string{"copy", "clone"} {
		t.Run(step, func(t *testing.T) {
			r := newWorkspaceRemotes(t, "")
			commitFile(t, r.source, "first")
			respond, copied := r.mock.ExecResponder, r.mock.CopyResponder
			if step == "copy" {
				r.mock.CopyResponder = func(id, src, dst string) error {
					require.NoError(t, copied(id, src, dst))
					return errors.New("interrupted")
				}
			} else {
				r.mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
					if strings.Contains(strings.Join(req.Argv, " "), " clone ") {
						return driver.MockExecResponse{ExitCode: 1}
					}
					return respond(id, req)
				}
			}
			require.Error(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref))
			require.NotEmpty(t, r.mock.CopyLog)
			r.requireNoBundle(t)

			r.mock.ExecResponder, r.mock.CopyResponder = respond, copied
			r.prepare(t)
			require.NotEmpty(t, r.mirrorRef(t, "refs/heads/main"))
		})
	}
}

// Ctrl-C ends Taxiway before it can remove its files.
func TestWorkspacePreparationReplacesFilesOfAnInterruptedRun(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	first := commitFile(t, r.source, "first")
	for _, dir := range []string{r.host + ".partial", r.mirror + ".partial"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "objects"), 0o755))
	}
	for _, file := range []string{strings.TrimSuffix(r.host, ".git") + ".bundle.lock", filepath.Join(r.labWork, "taxiway-proj.bundle"), filepath.Join(r.labWork, "taxiway-proj.git")} {
		require.NoError(t, os.WriteFile(file, []byte("cut short"), 0o600))
	}
	r.prepare(t)
	require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))
	require.NoDirExists(t, r.mirror+".partial")
	r.requireNoBundle(t)
}

func TestWorkspaceLabErrorsLeaveOutTheScript(t *testing.T) {
	r := newWorkspaceRemotes(t, "")
	_, err := runInWorkspaceLabCommand(testCtx(t), r.state, r.ref, "", "sh", "-c", "echo the reason >&2; exit 3 # its text", "sh", "an-argument")
	require.EqualError(t, err, "[script an-argument]: exit code 3\nthe reason\n")
}

func TestWorkspaceGitErrorsHideCredentials(t *testing.T) {
	for _, password := range []string{"not-a-secret", "not-a@secret"} {
		r := newWorkspaceRemotes(t, "")
		r.ref.Workspace.Repo = "http://user:" + password + "@127.0.0.1:1/proj"
		err := prepareWorkspaceRepository(testCtx(t), r.state, &r.ref)
		require.ErrorContains(t, err, "http://***@127.0.0.1:1/proj")
		require.NotContains(t, err.Error(), "secret")
	}
}

func TestWorkspaceRefreshKeepsRefsCreatedByTheLab(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "feature")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "tag", "lab-tag")
	gitOutput(t, r.agent, "push", "-q", "origin", "feature", "lab-tag")

	r.prepare(t)

	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/feature"))
	require.Equal(t, pushed, r.mirrorRef(t, "refs/tags/lab-tag"))
}

func TestWorkspaceRefreshKeepsCommitsTheLabPushedToASourceBranch(t *testing.T) {
	for _, repoRef := range []string{"", "main", "refs/heads/main"} {
		t.Run("ref="+repoRef, func(t *testing.T) {
			r := newPushedWorkspaceRemotes(t, repoRef)
			pushed := commitFile(t, r.agent, "agent-work")
			gitOutput(t, r.agent, "push", "-q", "origin", "main")

			r.prepare(t)
			require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/main"), "source unchanged")

			updated := commitFile(t, r.source, "source-work")
			r.prepare(t)
			require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/main"), "source diverged")
			gitOutput(t, r.agent, "fetch", "-q", "origin", "refs/taxiway/source/heads/main")
			require.Equal(t, updated, gitOutput(t, r.agent, "rev-parse", "FETCH_HEAD"), "source version available")

			gitOutput(t, r.source, "checkout", "-q", "-b", "other")
			gitOutput(t, r.source, "branch", "-D", "main")
			r.prepare(t)
			require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/main"), "source deleted the branch")
		})
	}
}

// Without its marker, a plain up runs the workspace phase again.
func TestUpWithoutTheWorkspaceMarkerKeepsWhatTheLabPushed(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	onMain := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "lab-only")
	onLabOnly := commitFile(t, r.agent, "more-agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "main", "lab-only")
	updated := commitFile(t, r.source, "source-work")
	orchDir := filepath.Join(r.state.RepoDir, "orchestrators", r.ref.Orch)
	require.NoError(t, os.MkdirAll(orchDir, 0o755))
	for _, script := range []string{"install.sh", "workspace.sh"} {
		require.NoError(t, os.WriteFile(filepath.Join(orchDir, script), []byte("#!/bin/bash\n"), 0o755))
	}
	run := r.mock.ExecResponder
	r.mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		argv := strings.Join(req.Argv, " ")
		if strings.Contains(argv, "trust-mirror.sh") || strings.Contains(argv, "workspace.sh") {
			return driver.MockExecResponse{} // They are not part of this test's lab.
		}
		return run(id, req)
	}
	stateDir, id := r.state.Flags.StateDir, idName(r.ref.Lab)
	for _, phase := range phases.Order {
		if phase != phases.PhaseWorkspace {
			require.NoError(t, phases.Mark(stateDir, id, phase))
		}
	}

	var out strings.Builder
	require.NoError(t, runUp(testCtx(t), r.state, r.ref, id, stateDir, runUpOpts{out: &out, skipGateway: true, skipAuthCheck: true}))

	require.True(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "the phase must have run: %s", out.String())
	require.Equal(t, updated, r.mirrorRef(t, "refs/taxiway/source/heads/main"))
	require.Equal(t, onMain, r.mirrorRef(t, "refs/heads/main"))
	require.Equal(t, onLabOnly, r.mirrorRef(t, "refs/heads/lab-only"))
}

func TestWorkspaceRefreshFastForwardsALabBranchMergedInTheSource(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "main")
	gitOutput(t, r.source, "pull", "-q", r.agent, "main")
	merged := commitFile(t, r.source, "source-work")

	r.prepare(t)

	require.Equal(t, merged, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspaceRefreshKeepsABranchTheLabMovedBack(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	kept := gitOutput(t, r.source, "rev-parse", "HEAD")
	dropped := commitFile(t, r.source, "to-drop")
	r.prepare(t)
	require.Equal(t, dropped, r.mirrorRef(t, "refs/heads/main"))
	gitOutput(t, r.agent, "push", "-q", "--force", "origin", kept+":refs/heads/main")
	updated := commitFile(t, r.source, "source-work")

	warnings := captureProxyNetworkWarnings(t, func() { r.prepare(t) })

	require.Equal(t, kept, r.mirrorRef(t, "refs/heads/main"))
	require.Equal(t, updated, r.mirrorRef(t, "refs/taxiway/source/heads/main"))
	require.Contains(t, warnings, "git fetch origin 'refs/taxiway/source/heads/main'")
}

func TestSourceVersionHintQuotesTheRef(t *testing.T) {
	require.Equal(t, `to get the source version in the lab: git fetch origin 'refs/heads/$(é)'`, sourceVersionHint("refs/heads/$(é)"))
	require.Equal(t, `to get the source version in the lab: git fetch origin 'refs/heads/it'\''s'`, sourceVersionHint("refs/heads/it's"))
	for ref, want := range map[string]string{
		"refs/heads/a\u009bb": `the source version is "refs/heads/a\u009bb"`,
		"refs/heads/a\x9bb":   `the source version is "refs/heads/a\x9bb"`,
	} {
		require.Equal(t, want, sourceVersionHint(ref))
	}
}

func TestWorkspaceRefreshChangesOnlyTheAliasTheLabMade(t *testing.T) {
	t.Run("deleted by the source", func(t *testing.T) {
		r := newPushedWorkspaceRemotes(t, "")
		first := gitOutput(t, r.source, "rev-parse", "HEAD")
		gitOutput(t, r.source, "branch", "old")
		r.prepare(t)
		gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:refs/heads/lab-only")
		gitOutput(t, r.source, "--git-dir="+r.mirror, "symbolic-ref", "refs/heads/old", "refs/heads/lab-only")
		gitOutput(t, r.source, "branch", "-D", "old")

		r.prepare(t)

		require.Empty(t, r.mirrorRef(t, "refs/heads/old"))
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/lab-only"))
	})
	t.Run("moved by the source with its target", func(t *testing.T) {
		r := newPushedWorkspaceRemotes(t, "")
		gitOutput(t, r.source, "branch", "same")
		r.prepare(t)
		gitOutput(t, r.source, "--git-dir="+r.mirror, "symbolic-ref", "refs/heads/same", "refs/heads/main")
		updated := commitFile(t, r.source, "source-work")
		gitOutput(t, r.source, "branch", "-f", "same")

		r.prepare(t)

		require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
		require.Equal(t, updated, r.mirrorRef(t, "refs/heads/same"))
	})
}

func TestWorkspaceRefreshWarnsOnceAboutTheRequestedRef(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "main")
	pushed := commitFile(t, r.agent, "lab-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:refs/heads/main")
	commitFile(t, r.source, "source-work")

	warnings := captureProxyNetworkWarnings(t, func() { r.prepare(t) })

	require.Equal(t, 1, strings.Count(warnings, "WARN: did not update the lab's"), warnings)
	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspaceRefreshListsManyRefs(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	for i := range 20 {
		gitOutput(t, r.source, "branch", fmt.Sprintf("branch-%02d", i))
	}
	output, refs := labOutputLimit, labRefsOutputLimit
	t.Cleanup(func() { labOutputLimit, labRefsOutputLimit = output, refs })
	labOutputLimit = 1024
	r.prepare(t)
	require.NotEmpty(t, r.mirrorRef(t, "refs/heads/branch-19"))
	r.prepare(t)

	labRefsOutputLimit = 1024
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "printed more than 1024 bytes")
}

func TestWorkspaceRefreshBringsSourceUpdates(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "main")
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
		require.Equal(t, updated, r.mirrorRef(t, ref), ref)
	}
	require.Equal(t, rewritten, r.mirrorRef(t, "refs/heads/rewritten"))
	require.Empty(t, r.mirrorRef(t, "refs/heads/deleted"))
	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/moved"))
}

func TestWorkspaceRefreshKeepsALabBranchThatBlocksASourceBranch(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "topic")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "topic")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "topic/a")

	r.prepare(t)

	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/topic"))
	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))

	gitOutput(t, r.agent, "push", "-q", "origin", ":topic")
	r.prepare(t)
	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/topic/a"), "no longer blocked")
}

// A lab push that also reaches the source is still the lab's: what the source
// does with it later must not remove it from the lab.
func TestWorkspaceRefreshKeepsLabPushesTheSourceHeldForAWhile(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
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

	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/feature"))
	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspaceRefreshRecoversFromAnInterruptedRun(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "deleted")
	gitOutput(t, r.source, "tag", "latest")
	r.prepare(t)
	gitOutput(t, r.source, "branch", "-D", "deleted")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "tag", "-f", "latest")

	respond := r.mock.ExecResponder
	r.mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if req.Stdin != nil {
			return driver.MockExecResponse{ExitCode: 1, Stderr: "interrupted"}
		}
		return respond(id, req)
	}
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "interrupted")
	r.mock.ExecResponder = respond
	r.prepare(t)

	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	require.Equal(t, updated, r.mirrorRef(t, "refs/tags/latest"))
	require.Empty(t, r.mirrorRef(t, "refs/heads/deleted"))
}

func TestWorkspaceRefreshLeavesABranchTheLabDeleted(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "topic")
	r.prepare(t)
	gitOutput(t, r.agent, "push", "-q", "origin", ":topic")
	commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "-f", "topic")

	r.prepare(t)

	require.Empty(t, r.mirrorRef(t, "refs/heads/topic"))
}

func TestWorkspaceRefBringsBackABranchTheLabDeleted(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "topic")
	r.ref.Workspace.Ref = "topic"
	r.prepare(t)
	gitOutput(t, r.agent, "push", "-q", "origin", ":topic")

	r.prepare(t)

	require.Equal(t, gitOutput(t, r.source, "rev-parse", "topic"), r.mirrorRef(t, "refs/heads/topic"))
}

func TestWorkspaceRefreshFollowsTheDefaultBranch(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "-m", "main", "trunk")
	updated := commitFile(t, r.source, "source-work")

	r.prepare(t)

	clone := filepath.Join(t.TempDir(), "clone")
	gitOutput(t, "", "clone", "-q", r.mirror, clone)
	require.Equal(t, "trunk", gitOutput(t, clone, "symbolic-ref", "--short", "HEAD"))
	require.Equal(t, updated, gitOutput(t, clone, "rev-parse", "HEAD"))
}

func TestWorkspaceRefreshFollowsARenameThatOnlyChangesCase(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "branch", "Feature")
	r.prepare(t)
	gitOutput(t, r.mirror, "config", "core.ignorecase", "true")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "-D", "Feature")
	gitOutput(t, r.source, "branch", "feature")

	r.prepare(t)

	names := gitOutput(t, r.mirror, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	require.Contains(t, names, "refs/heads/feature "+updated)
	require.NotContains(t, names, "refs/heads/Feature ")
}

func TestWorkspaceIgnoresTheUsersRemoteName(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.mirror))
	gitOutput(t, r.source, "config", "--global", "clone.defaultRemoteName", "upstream")
	r.prepare(t)
	updated := commitFile(t, r.source, "source-work")

	r.prepare(t)

	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
}

// A mirror without applied refs, as v0.4.0 made it: nothing shows which refs the
// lab changed, so none may lose commits.
func TestWorkspaceRefreshOnlyAddsCommitsToAPlainMirror(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	for _, branch := range []string{"rewritten", "deleted"} {
		gitOutput(t, r.source, "branch", branch)
	}
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	require.NoError(t, os.RemoveAll(r.mirror))
	gitOutput(t, "", "clone", "-q", "--mirror", r.source, r.mirror)
	gitOutput(t, r.source, "checkout", "-q", "--orphan", "unrelated")
	commitFile(t, r.source, "rewritten-history")
	gitOutput(t, r.source, "branch", "-f", "rewritten")
	gitOutput(t, r.source, "branch", "-D", "deleted")
	gitOutput(t, r.source, "checkout", "-q", "main")
	updated := commitFile(t, r.source, "source-work")

	r.prepare(t)

	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	require.Equal(t, first, r.mirrorRef(t, "refs/heads/rewritten"))
	require.Equal(t, first, r.mirrorRef(t, "refs/heads/deleted"))
}

func TestWorkspaceRefreshLeavesNamesTheFilesystemConfuses(t *testing.T) {
	for _, names := range [][2]string{{"Fix", "fix"}, {"Fix/a", "fix/b"}, {"Topic", "topic/a"}} {
		t.Run(names[0]+" "+names[1], func(t *testing.T) {
			r := newPushedWorkspaceRemotes(t, "")
			first := gitOutput(t, r.source, "rev-parse", "HEAD")
			// Packed refs hold both names whatever the filesystem of this machine;
			// the files of reflogs would not.
			gitOutput(t, r.source, "config", "core.logAllRefUpdates", "false")
			for _, name := range names {
				gitOutput(t, r.source, "branch", name)
				gitOutput(t, r.source, "pack-refs", "--all")
			}
			require.NoError(t, os.RemoveAll(r.mirror))
			r.prepare(t)
			gitOutput(t, r.mirror, "config", "core.ignorecase", "true")
			updated := commitFile(t, r.source, "source-work")
			gitOutput(t, r.source, "branch", "-f", names[1])

			r.prepare(t)

			require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
			for _, name := range names {
				require.Equal(t, first, r.mirrorRef(t, "refs/heads/"+name), name)
			}
		})
	}
}

func TestWorkspaceRefreshLeavesASourceNameTheLabUsesInAnotherCase(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.mirror, "config", "core.ignorecase", "true")
	gitOutput(t, r.agent, "checkout", "-q", "-b", "Fix")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "Fix")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "fix")

	r.prepare(t)

	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	require.Equal(t, pushed, r.mirrorRef(t, "refs/heads/Fix"))
	require.Empty(t, r.mirrorRef(t, "refs/heads/fix"))
}

// The lab's "fix" and the source's "Fix" can be the same file or not, and can
// hold the same commit or not.
func TestWorkspaceRefreshDeletesANameTheLabUsesInAnotherCase(t *testing.T) {
	for _, sameCommit := range []bool{true, false} {
		t.Run(fmt.Sprintf("same commit=%v", sameCommit), func(t *testing.T) {
			r := newPushedWorkspaceRemotes(t, "")
			gitOutput(t, r.source, "branch", "Fix")
			r.prepare(t)
			gitOutput(t, r.mirror, "config", "core.ignorecase", "true")
			gitOutput(t, r.agent, "checkout", "-q", "-b", "fix")
			if !sameCommit {
				commitFile(t, r.agent, "agent-work")
			}
			pushed := gitOutput(t, r.agent, "rev-parse", "HEAD")
			// What a push from a Linux lab leaves: "Fix" packed, "fix" in a file.
			gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:refs/heads/other")
			require.NoError(t, os.WriteFile(filepath.Join(r.mirror, "refs", "heads", "fix"), []byte(pushed+"\n"), 0o644))
			gitOutput(t, r.source, "branch", "-D", "Fix")
			updated := commitFile(t, r.source, "source-work")

			r.prepare(t)
			r.prepare(t)

			names := gitOutput(t, r.mirror, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
			require.Contains(t, names, "refs/heads/fix "+pushed)
			require.NotContains(t, names, "refs/heads/Fix ")
			require.Contains(t, names, "refs/heads/main "+updated)
		})
	}
}

func TestWorkspaceRefreshFollowsPullRequestsAndNotes(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	for _, ref := range []string{"refs/pull/1/head", "refs/pull/2/head", "refs/pull/3/head"} {
		gitOutput(t, r.source, "update-ref", ref, first)
	}
	gitOutput(t, r.source, "notes", "add", "-m", "one", first)
	r.prepare(t)
	require.Equal(t, first, r.mirrorRef(t, "refs/pull/1/head"), "opened after the first clone")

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

	require.Equal(t, rewritten, r.mirrorRef(t, "refs/pull/1/head"), "rewritten")
	require.Equal(t, pushed, r.mirrorRef(t, "refs/pull/2/head"), "changed by the lab")
	require.Equal(t, rewritten, r.mirrorRef(t, "refs/taxiway/source/pull/2/head"), "source version available")
	require.Empty(t, r.mirrorRef(t, "refs/pull/3/head"), "deleted")
	require.Equal(t, rewritten, r.mirrorRef(t, "refs/pull/4/head"), "opened later")
	require.Equal(t, gitOutput(t, r.source, "rev-parse", "refs/notes/commits"), r.mirrorRef(t, "refs/notes/commits"))
}

// A source can hold Taxiway's own refs, if a lab's repository was copied to it.
func TestWorkspaceIgnoresTaxiwayRefsOfTheSource(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "update-ref", "refs/taxiway/source/heads/main", first)
	gitOutput(t, r.source, "update-ref", "refs/taxiway/applied/heads/main", first)
	updated := commitFile(t, r.source, "source-work")
	require.NoError(t, os.RemoveAll(r.mirror))
	r.prepare(t)
	require.Equal(t, updated, r.mirrorRef(t, "refs/taxiway/source/heads/main"))

	updated = commitFile(t, r.source, "more-source-work")
	r.prepare(t)

	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
	require.Empty(t, r.mirrorRef(t, "refs/taxiway/source/taxiway/source/heads/main"))
}

func TestWorkspaceRefreshSucceedsWhenRefsCannotBePacked(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	updated := commitFile(t, r.source, "source-work")
	require.NoError(t, os.WriteFile(filepath.Join(r.mirror, "packed-refs.lock"), nil, 0o600))

	warnings := captureProxyNetworkWarnings(t, func() { r.prepare(t) })

	for _, line := range strings.Split(strings.TrimSpace(warnings), "\n") {
		require.Contains(t, line, "WARN: could not pack the refs")
	}
	require.Equal(t, updated, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspaceCloneInterruptedBeforeRecordingStartsAgain(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.mirror))
	respond := r.mock.ExecResponder
	r.mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if req.Stdin != nil {
			return driver.MockExecResponse{ExitCode: 1, Stderr: "interrupted"}
		}
		return respond(id, req)
	}
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "interrupted")
	r.mock.ExecResponder = respond
	r.prepare(t)

	gitOutput(t, r.source, "checkout", "-q", "--orphan", "rewritten")
	rewritten := commitFile(t, r.source, "rewritten-history")
	gitOutput(t, r.source, "branch", "-f", "main")
	r.prepare(t)

	require.Equal(t, rewritten, r.mirrorRef(t, "refs/heads/main"))
}

func TestWorkspaceRefCanBeAPullRequest(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	head := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "update-ref", "refs/pull/1/head", head)
	r.ref.Workspace.Ref = "pull/1/head"
	r.prepare(t)
	r.prepare(t)

	require.Equal(t, head, r.mirrorRef(t, "refs/heads/pull/1/head"))
}

func TestWorkspacePullRequestFollowsARewriteUnlessTheLabChangedIt(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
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
	require.Equal(t, second, r.mirrorRef(t, branch), "untouched by the lab")

	gitOutput(t, r.agent, "fetch", "-q", "origin", branch)
	gitOutput(t, r.agent, "checkout", "-q", "FETCH_HEAD")
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "origin", "HEAD:"+branch)
	rewrite("three")
	r.prepare(t)
	require.Equal(t, pushed, r.mirrorRef(t, branch), "changed by the lab")

	gitOutput(t, r.source, "update-ref", "-d", "refs/pull/1/head")
	r.prepare(t)
	require.Equal(t, pushed, r.mirrorRef(t, branch), "gone from the source")
}

func TestWorkspaceRefKeepsATagTheLabMovedAndTheSourceDeleted(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	gitOutput(t, r.source, "tag", "v1")
	r.ref.Workspace.Ref = "v1"
	r.prepare(t)
	pushed := commitFile(t, r.agent, "agent-work")
	gitOutput(t, r.agent, "push", "-q", "-f", "origin", "HEAD:refs/tags/v1")
	gitOutput(t, r.source, "tag", "-d", "v1")

	r.prepare(t)

	require.Equal(t, pushed, r.mirrorRef(t, "refs/tags/v1"))
}

func TestWorkspaceRefCanBeATagOrACommit(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "tag", "-a", "-m", "release", "v1")
	second := commitFile(t, r.source, "source-work")
	for name, want := range map[string]string{"v1": first, first: first, second: second} {
		r.ref.Workspace.Ref = name
		r.prepare(t)
		r.prepare(t)
		clone := filepath.Join(t.TempDir(), "clone")
		gitOutput(t, "", "clone", "-q", "--branch", name, r.mirror, clone)
		require.Equal(t, want, gitOutput(t, clone, "rev-parse", "HEAD"), name)
	}
	require.Empty(t, r.mirrorRef(t, "refs/heads/v1"), "a branch would hide later moves of the tag")
}

func TestWorkspaceRefreshFailsWhenTheSourceIsUnreachable(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	require.NoError(t, os.RemoveAll(r.source))

	err := prepareWorkspaceRepository(testCtx(t), r.state, &r.ref)

	require.ErrorContains(t, err, "fetch workspace source")
}

// The lab's answers stay in the lab: nothing it says reaches a host command.
func TestWorkspaceHostGitIgnoresTheLabsRefs(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "main")
	gitOutput(t, r.agent, "push", "-q", "origin", "main:lab-name", "main:Fix")
	gitOutput(t, r.source, "--git-dir="+r.mirror, "config", "core.ignorecase", "true")
	commitFile(t, r.source, "second")
	gitOutput(t, r.source, "branch", "fix")
	runGit := runWorkspaceGit
	t.Cleanup(func() { runWorkspaceGit = runGit })
	calls := 0
	runWorkspaceGit = func(ctx context.Context, dir, repo string, args ...string) (string, error) {
		calls++
		for _, name := range []string{"lab-name", "heads/Fix"} {
			require.NotContains(t, strings.Join(args, " "), name)
		}
		return runGit(ctx, dir, repo, args...)
	}
	r.prepare(t)
	require.NotZero(t, calls)
	require.NotEmpty(t, r.mirrorRef(t, "refs/heads/lab-name"))
	require.Empty(t, gitOutput(t, r.source, "--git-dir="+r.host, "for-each-ref", "refs/heads/lab-name"))
}

func TestWorkspaceRequestedRefStaysApartFromTheSourceRefs(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "update-ref", "refs/pull/1/head", first)
	r.ref.Workspace.Ref = "pull/1/head"
	r.prepare(t)
	require.Empty(t, r.mirrorRef(t, "refs/taxiway/source/heads/pull/1/head"))
	require.Equal(t, first, r.mirrorRef(t, "refs/taxiway/requested/source/heads/pull/1/head"))

	r.ref.Workspace.Ref = ""
	r.prepare(t)
	require.Equal(t, first, r.mirrorRef(t, "refs/heads/pull/1/head"), "still in the lab")
	require.Empty(t, gitOutput(t, r.source, "--git-dir="+r.host, "for-each-ref", "refs/taxiway"))
}

func TestWorkspaceRefThatTheSourceDoesNotHave(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	r.ref.Workspace.Ref = "nowhere"
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "fetch the requested ref")
	require.NoError(t, os.RemoveAll(r.mirror))
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "fetch the requested ref")
	require.NoDirExists(t, r.mirror)
}

func TestWorkspaceRefOfAnEmptySource(t *testing.T) {
	r := newWorkspaceRemotes(t, "nowhere")
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "fetch the requested ref")
	require.NoDirExists(t, r.mirror)
	r.ref.Workspace.Ref = ""
	r.prepare(t)
	r.ref.Workspace.Ref = "nowhere"
	require.ErrorContains(t, prepareWorkspaceRepository(testCtx(t), r.state, &r.ref), "fetch the requested ref")
}

func TestWorkspaceHostCopyKeepsNamesTheFilesystemConfuses(t *testing.T) {
	r := newPushedWorkspaceRemotes(t, "")
	first := gitOutput(t, r.source, "rev-parse", "HEAD")
	gitOutput(t, r.source, "config", "core.logAllRefUpdates", "false")
	for _, name := range []string{"Topic", "topic/a", "Fix", "fix"} {
		gitOutput(t, r.source, "branch", name)
		gitOutput(t, r.source, "pack-refs", "--all")
	}
	r.prepare(t)
	gitOutput(t, r.source, "--git-dir="+r.host, "config", "core.ignorecase", "true")
	updated := commitFile(t, r.source, "source-work")
	gitOutput(t, r.source, "branch", "-f", "topic/a")
	gitOutput(t, r.source, "pack-refs", "--all")

	r.prepare(t)

	listed := gitOutput(t, r.source, "--git-dir="+r.host, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	for name, want := range map[string]string{"Topic": first, "topic/a": updated, "Fix": first, "fix": first, "main": updated} {
		require.Contains(t, listed, "refs/heads/"+name+" "+want)
	}
}

func TestWorkspaceLabGitAnswers(t *testing.T) {
	answer := func(out string) workspaceLabGit {
		return func(string, ...string) (string, error) { return out, nil }
	}
	id := strings.Repeat("a", 40)
	refs, err := workspaceRefs(answer("a line of the profile\nrefs/heads/main " + id + "\nrefs/heads/bad\x1bname " + id + "\nrefs/heads/short abc\n"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"refs/heads/main": id}, refs)
	for out, want := range map[string]bool{"0\n": true, "1\n": false} {
		got, err := workspaceIsAncestor(answer(out), id, id)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	for _, out := range []string{"", "2\n", "0\n1\n"} {
		_, err := workspaceIsAncestor(answer(out), id, id)
		require.Error(t, err)
	}
}

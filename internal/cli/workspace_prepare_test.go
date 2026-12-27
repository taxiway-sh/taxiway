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
			if strings.Contains(strings.Join(req.Argv, " "), "+refs/*:refs/*") {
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
		"the source address stays on the host")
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

	var output labOutput
	_, err := output.Write(make([]byte, 17<<20))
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
	t.Run("empty", func(t *testing.T) {
		r := newWorkspaceRemotes(t, "")
		r.prepare(t)
		gitOutput(t, r.source, "clone", "-q", r.mirror, filepath.Join(t.TempDir(), "clone"))
		first := commitFile(t, r.source, "first")
		r.prepare(t)
		require.Equal(t, first, r.mirrorRef(t, "refs/heads/main"))
	})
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
	_, err := runInWorkspaceLabCommand(testCtx(t), r.state, r.ref, "sh", "-c", "echo the reason >&2; exit 3 # its text", "sh", "an-argument")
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

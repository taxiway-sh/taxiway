package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

func TestCommandsFromDeletedWorkingDirectory(t *testing.T) {
	for _, name := range []string{"up", "recreated-directory", "workspace", "existing-up", "existing-up-profile", "existing-run", "workspace-new-repo", "cached-up", "mirror-workspace", "prepare", "create", "no-workspace", "skip-workspace", "version", "help", "create-dry-run", "up-dry-run", "workspace-dry-run", "prepare-only", "from-auth", "from-start", "relative-state"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestWorkingDirectoryProcess$")
			cmd.Env = append(os.Environ(), "TAXIWAY_TEST_WORKING_DIRECTORY="+name)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			require.Contains(t, string(out), workingDirectoryCaseDone+name, "the child test must have run")
		})
	}
}

const workingDirectoryCaseDone = "working directory case ran: "

// A subprocess owns the cwd mutation so neither parallel tests nor the parent
// process can observe the deleted directory.
func TestWorkingDirectoryProcess(t *testing.T) {
	name := os.Getenv("TAXIWAY_TEST_WORKING_DIRECTORY")
	if name == "" {
		return
	}
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	var gitCommands []string
	installFakeWorkspaceGit(t, &gitCommands)
	existing := strings.HasPrefix(name, "existing-") || name == "workspace" || name == "workspace-new-repo" || name == "cached-up" || name == "mirror-workspace" ||
		name == "workspace-dry-run" || name == "from-auth" || name == "from-start"
	var refBefore []byte
	markersBefore := map[string][]byte{}
	if existing {
		createCLITestLabWithOrch(t, state, "demo", "claude-code")
		ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("demo"))
		require.NoError(t, err)
		require.True(t, ok)
		if name != "workspace-new-repo" {
			ref.Workspace = &config.Workspace{Repo: "https://github.com/example/project.git"}
		}
		if name == "mirror-workspace" {
			source := filepath.Join(t.TempDir(), "source.git")
			out, err := exec.Command("git", "init", "--bare", source).CombinedOutput()
			require.NoError(t, err, string(out))
			ref.Workspace.Repo = source
			hostCopy := hostWorkspaceSourcePath(state.Flags.StateDir, ref)
			require.NoError(t, os.MkdirAll(filepath.Dir(hostCopy), 0700))
			out, err = exec.Command("git", "clone", "--mirror", source, hostCopy).CombinedOutput()
			require.NoError(t, err, string(out))
			runWorkspaceGit = func(ctx context.Context, dir, repo string, args ...string) (string, error) {
				gitCommands = append(gitCommands, "host "+repo+" git "+strings.Join(args, " "))
				return runWorkspaceGitCommand(ctx, dir, repo, args...)
			}
		}
		require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("demo"), ref))
		refBefore, err = os.ReadFile(filepath.Join(state.Flags.StateDir, "demo", "ref.json"))
		require.NoError(t, err)
		for _, phase := range phases.Order {
			require.NoError(t, phases.Mark(state.Flags.StateDir, idName("demo"), phase))
			marker := filepath.Join(phases.Dir(state.Flags.StateDir, idName("demo")), string(phase)+".done")
			markersBefore[marker], err = os.ReadFile(marker)
			require.NoError(t, err)
		}
		if name == "existing-up-profile" {
			require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "orchestrators", ref.Orch, "profiles", "new"), 0700))
		}
	}
	original, err := os.Getwd()
	require.NoError(t, err)
	cwd := filepath.Join(t.TempDir(), "cwd")
	require.NoError(t, os.Mkdir(cwd, 0700))
	require.NoError(t, os.Chdir(cwd))
	defer func() { require.NoError(t, os.Chdir(original)) }()
	if name != "relative-state" {
		require.NoError(t, os.Remove(cwd))
		require.NoDirExists(t, cwd)
	}
	if name == "recreated-directory" {
		require.NoError(t, os.Mkdir(cwd, 0700))
	}
	args := []string{name, "demo"}
	switch name {
	case "up", "recreated-directory":
		args[0] = "up"
		args = append(args, "--repo", "https://github.com/example/project.git", "--skip-auth-check", "--skip-gateway")
	case "existing-up":
		args = []string{"up", "demo", "--repo", "https://github.com/example/project.git", "--set", "codex-version=new", "--skip-auth-check", "--skip-gateway"}
	case "existing-up-profile":
		args = []string{"up", "demo", "--profile", "new", "--skip-auth-check", "--skip-gateway"}
	case "existing-run":
		args = []string{"run", "demo", "--set", "codex-version=new", "--skip-auth-check", "--skip-gateway"}
	case "workspace-new-repo":
		args = []string{"workspace", "demo", "--repo", "https://github.com/example/project.git", "--set", "codex-version=new"}
	case "cached-up":
		args = []string{"up", "demo", "--skip-auth-check", "--skip-gateway"}
	case "mirror-workspace":
		args = []string{"workspace", "demo"}
	case "version":
		args = []string{"version"}
	case "help":
		args = []string{"--help"}
	case "no-workspace":
		args = []string{"up", "demo", "--skip-auth-check", "--skip-gateway"}
	case "skip-workspace":
		args = []string{"up", "demo", "--repo", "https://github.com/example/project.git", "--skip-workspace", "--skip-auth-check", "--skip-gateway"}
	case "create-dry-run":
		args = []string{"create", "demo", "--dry-run"}
	case "up-dry-run":
		// The start phase of a dry run needs an orchestrator with start.sh.
		args = []string{"up", "demo", "--type", "gastown", "--repo", "https://github.com/example/project.git", "--dry-run"}
	case "workspace-dry-run":
		args = []string{"workspace", "demo", "--dry-run"}
	case "prepare-only":
		args = []string{"up", "demo", "--repo", "https://github.com/example/project.git", "--prepare-only"}
	case "from-auth", "from-start":
		// --force: a workspace phase already done would not need the check.
		args = []string{"up", "demo", "--from", strings.TrimPrefix(name, "from-"), "--force", "--skip-auth-check"}
	case "relative-state":
		state.Flags.StateDir = "relative-state"
		relative := driver.NewMockDriver(state.Flags.StateDir)
		relative.RepoDir = state.RepoDir
		state.Driver = relative
		args = []string{"up", "demo", "--repo", "https://github.com/example/project.git", "--skip-auth-check", "--skip-gateway"}
	}
	_, _, err = execRoot(t, root, stdout, stderr, args...)
	fmt.Println(workingDirectoryCaseDone + name)
	wantError := name == "up" || name == "recreated-directory" || name == "workspace" || strings.HasPrefix(name, "existing-") || name == "workspace-new-repo"
	if !wantError {
		require.NoError(t, err)
		if name == "relative-state" {
			require.FileExists(t, filepath.Join(cwd, "relative-state", "demo", "ref.json"))
		} else if name == "version" || name == "help" || name == "create-dry-run" || name == "up-dry-run" {
			require.NoDirExists(t, filepath.Join(state.Flags.StateDir, "demo"))
		} else {
			require.FileExists(t, filepath.Join(state.Flags.StateDir, "demo", "ref.json"))
		}
		if name == "relative-state" {
			require.NotEmpty(t, gitCommands)
			require.Contains(t, gitCommands[0], "git clone --quiet --mirror")
		} else if name != "mirror-workspace" {
			require.Empty(t, gitCommands)
		} else {
			require.NotEmpty(t, gitCommands)
			require.Contains(t, gitCommands[0], "git ls-remote")
			for _, command := range gitCommands {
				require.NotContains(t, command, "clone")
			}
		}
		return
	}
	require.Error(t, err)
	require.Contains(t, err.Error(), "current working directory")
	require.Contains(t, err.Error(), "cd")
	require.Contains(t, err.Error(), "rerun")
	require.Empty(t, gitCommands, "Git must not run from the deleted directory")
	require.Empty(t, mock.ExecLog, "no lifecycle script should run before the diagnostic")
	if existing {
		refAfter, err := os.ReadFile(filepath.Join(state.Flags.StateDir, "demo", "ref.json"))
		require.NoError(t, err)
		require.Equal(t, refBefore, refAfter, "preflight must precede persisted workspace, settings and profile changes")
		for marker, before := range markersBefore {
			after, err := os.ReadFile(marker)
			require.NoError(t, err, "preflight must precede phase invalidation")
			require.Equal(t, before, after)
		}
		ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("demo"))
		require.NoError(t, err)
		require.True(t, ok)
		if ref.Workspace != nil {
			require.Empty(t, ref.Workspace.Fork, "workspace preparation must not persist a mirror before the diagnostic")
		}
	} else {
		require.NoDirExists(t, filepath.Join(state.Flags.StateDir, "demo"), "preflight must precede provisioning")
	}
}

func TestUpRejectsAnUnknownFromPhaseBeforeSavingAnything(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	createCLITestLabWithOrch(t, state, "demo", "claude-code")
	refPath := filepath.Join(state.Flags.StateDir, "demo", "ref.json")
	refBefore, err := os.ReadFile(refPath)
	require.NoError(t, err)
	for _, phase := range phases.Order {
		require.NoError(t, phases.Mark(state.Flags.StateDir, idName("demo"), phase))
	}

	_, _, err = execRoot(t, root, stdout, stderr, "up", "demo",
		"--repo", "https://github.com/example/project.git", "--set", "codex-version=new", "--from", "nope")

	require.ErrorContains(t, err, `unknown phase "nope"`)
	refAfter, err := os.ReadFile(refPath)
	require.NoError(t, err)
	require.Equal(t, string(refBefore), string(refAfter))
	for _, phase := range phases.Order {
		require.True(t, phases.Done(state.Flags.StateDir, idName("demo"), phase), "marker of %s", phase)
	}
	require.Empty(t, mock.ExecLog)
}

// On Linux os.Getwd already fails in a deleted directory, so the cases above
// reach this comparison only on macOS.
func TestSameDirectory(t *testing.T) {
	tmp := t.TempDir()
	current := filepath.Join(tmp, "current")
	other := filepath.Join(tmp, "other")
	link := filepath.Join(tmp, "link")
	require.NoError(t, os.Mkdir(current, 0o700))
	require.NoError(t, os.Mkdir(other, 0o700))
	require.NoError(t, os.Symlink(current, link))

	require.NoError(t, sameDirectory(current, current))
	require.NoError(t, sameDirectory(link, current))
	require.ErrorIs(t, sameDirectory(filepath.Join(tmp, "missing"), current), os.ErrNotExist)
	require.ErrorContains(t, sameDirectory(other, current), "replaced by another directory")
}

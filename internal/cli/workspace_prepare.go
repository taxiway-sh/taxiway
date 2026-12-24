package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"

	"github.com/taxiway-sh/taxiway/internal/config"
)

var runWorkspaceGit = runWorkspaceGitCommand

func workspaceRepoCloneDir(ref config.LabRef) string {
	if ref.Workspace == nil || ref.Workspace.Repo == "" {
		return ""
	}
	return path.Join(LabWorkRoot, "repo", repoBasename(ref.Workspace.Repo))
}

func workspaceBareRepoPath(ref config.LabRef) string {
	if ref.Workspace == nil || ref.Workspace.Repo == "" {
		return ""
	}
	return path.Join(LabGitRoot, repoBasename(ref.Workspace.Repo)+".git")
}

func workspaceBareRepoURL(ref config.LabRef) string {
	barePath := workspaceBareRepoPath(ref)
	if barePath == "" {
		return ""
	}
	return "file://" + barePath
}

func hostWorkspaceBareRepoPath(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, ref.Lab, "git", repoBasename(ref.Workspace.Repo)+".git")
}

func hostWorkspaceCloneDir(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, ref.Lab, "work", "repo", repoBasename(ref.Workspace.Repo))
}

func workspaceConfigured(ref config.LabRef) bool {
	return ref.Workspace != nil && ref.Workspace.Repo != ""
}

func prepareWorkspaceRepository(ctx context.Context, state *RootState, ref *config.LabRef) error {
	if state.Flags.DryRun {
		return nil
	}
	if ref == nil || !workspaceConfigured(*ref) {
		return nil
	}

	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	hostBareRepo := hostWorkspaceBareRepoPath(stateDir, *ref)
	labBareURL := workspaceBareRepoURL(*ref)

	if ref.Workspace.Fork != labBareURL {
		ref.Workspace.Fork = labBareURL
		if err := state.Driver.WriteLabRef(ctx, idName(ref.Lab), *ref); err != nil {
			return fmt.Errorf("persist local workspace repo: %w", err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(hostBareRepo), 0o755); err != nil {
		return fmt.Errorf("create workspace git dir: %w", err)
	}

	if _, err := os.Stat(filepath.Join(hostBareRepo, "objects")); os.IsNotExist(err) {
		if err := runWorkspaceGit(ctx, "", "clone", "--mirror", ref.Workspace.Repo, hostBareRepo); err != nil {
			return fmt.Errorf("mirror workspace source: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect workspace bare repo: %w", err)
	} else if err := refreshWorkspaceBareRepo(ctx, hostBareRepo); err != nil {
		return err
	}

	if ref.Workspace.Ref != "" {
		// A branch already in the bare repo is up to date, or holds lab pushes.
		if err := runWorkspaceGit(ctx, hostBareRepo, "show-ref", "--verify", "--quiet", "refs/heads/"+ref.Workspace.Ref); err == nil {
			return nil
		}
		if err := runWorkspaceGit(ctx, hostBareRepo, "fetch", "--refmap=", "origin", ref.Workspace.Ref+":"+ref.Workspace.Ref); err != nil {
			return fmt.Errorf("fetch workspace ref into local remote: %w", err)
		}
	}

	return nil
}

// refreshWorkspaceBareRepo brings source updates into the lab's origin. Agents
// push their work to that same repository, so lab branches and tags are only
// created or fast-forwarded, never deleted or rewound. The empty refmap keeps
// Git from also applying the mirror's own forced refspec.
func refreshWorkspaceBareRepo(ctx context.Context, bareRepo string) error {
	if err := runWorkspaceGit(ctx, bareRepo, "fetch", "--refmap=", "--no-tags", "--prune", "origin", "+refs/*:refs/source/*"); err != nil {
		return fmt.Errorf("update workspace bare repo: %w", err)
	}
	// The source is already fetched: what fails here is a ref that cannot be
	// fast-forwarded because the lab moved it.
	if err := runWorkspaceGit(ctx, bareRepo, "fetch", "--refmap=", "--no-tags", ".",
		"refs/source/heads/*:refs/heads/*", "refs/source/tags/*:refs/tags/*"); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: kept the lab's version of refs that differ from the source repository:\n%v\n", err)
	}
	return nil
}

func runWorkspaceGitCommand(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %w\n%s", args, err, out)
	}
	return nil
}

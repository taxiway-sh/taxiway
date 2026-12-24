package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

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
		if _, err := runWorkspaceGit(ctx, "", "clone", "--mirror", ref.Workspace.Repo, hostBareRepo); err != nil {
			return fmt.Errorf("mirror workspace source: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect workspace bare repo: %w", err)
	}
	refs, err := syncWorkspaceBareRepo(ctx, hostBareRepo)
	if err != nil {
		return fmt.Errorf("update workspace bare repo: %w", err)
	}

	if name := ref.Workspace.Ref; name != "" {
		for _, known := range []string{name, "refs/" + name, "refs/heads/" + name, "refs/tags/" + name} {
			if refs[known] != "" {
				return nil
			}
		}
		// Not a branch or tag: a commit ID, which clones can only check out by name.
		if _, err := runWorkspaceGit(ctx, hostBareRepo, "fetch", "--refmap=", "--no-tags", "--no-prune", "origin", name+":"+name); err != nil {
			return fmt.Errorf("fetch workspace ref into local remote: %w", err)
		}
	}

	return nil
}

// workspaceSourceRefs holds the source's refs as last fetched. The lab's own
// refs live in the usual places, so comparing both tells who moved a ref.
const workspaceSourceRefs = "refs/taxiway/source/"

// syncWorkspaceBareRepo brings source updates into the lab's origin and returns
// its refs. Agents push their work to that same repository, so a ref follows
// the source only while the lab has not changed it; after that, a branch may
// only be fast-forwarded.
func syncWorkspaceBareRepo(ctx context.Context, bareRepo string) (map[string]string, error) {
	before, err := workspaceRefs(ctx, bareRepo)
	if err != nil {
		return nil, err
	}
	// The empty refmap keeps Git from also applying the mirror's forced refspec.
	if _, err := runWorkspaceGit(ctx, bareRepo, "fetch", "--refmap=", "--no-tags", "--prune", "origin", "+refs/*:"+workspaceSourceRefs+"*"); err != nil {
		return nil, err
	}
	refs, err := workspaceRefs(ctx, bareRepo)
	if err != nil {
		return nil, err
	}

	names := map[string]string{}
	for _, all := range []map[string]string{before, refs} {
		for source := range all {
			if name, ok := strings.CutPrefix(source, workspaceSourceRefs); ok {
				names["refs/"+name] = source
			}
		}
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)

	// Deletions first: a removed branch can make way for one below its name.
	for _, name := range ordered {
		old, lab := before[names[name]], refs[name]
		if refs[names[name]] != "" || lab == "" || lab != old {
			continue
		}
		if _, err := runWorkspaceGit(ctx, bareRepo, "update-ref", "-d", name, lab); err != nil {
			return nil, err
		}
		delete(refs, name)
	}
	for _, name := range ordered {
		old, source, lab := before[names[name]], refs[names[name]], refs[name]
		if source == "" || source == lab || (source == old && lab != old) {
			continue
		}
		follow := lab == old && !workspaceRefBlocked(refs, name)
		if !follow && lab != "" && strings.HasPrefix(name, "refs/heads/") {
			if follow, err = workspaceIsAncestor(ctx, bareRepo, lab, source); err != nil {
				return nil, err
			}
		}
		if !follow {
			fmt.Fprintf(os.Stderr, "WARN: kept the lab's %s, which differs from the source; to get the source version in the lab: git fetch origin %s\n", name, names[name])
			continue
		}
		// The old value makes Git refuse the update if the lab pushed meanwhile.
		if _, err := runWorkspaceGit(ctx, bareRepo, "update-ref", name, source, lab); err != nil {
			return nil, err
		}
		refs[name] = source
	}
	return refs, nil
}

// workspaceRefBlocked reports whether a missing ref cannot be created because
// an existing one is above or below it, such as "topic" and "topic/a".
func workspaceRefBlocked(refs map[string]string, name string) bool {
	if refs[name] != "" {
		return false
	}
	for existing := range refs {
		if strings.HasPrefix(existing, name+"/") || strings.HasPrefix(name, existing+"/") {
			return true
		}
	}
	return false
}

func workspaceRefs(ctx context.Context, bareRepo string) (map[string]string, error) {
	out, err := runWorkspaceGit(ctx, bareRepo, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, id, ok := strings.Cut(line, " "); ok {
			refs[name] = id
		}
	}
	return refs, nil
}

func workspaceIsAncestor(ctx context.Context, bareRepo, ancestor, commit string) (bool, error) {
	_, err := runWorkspaceGit(ctx, bareRepo, "merge-base", "--is-ancestor", ancestor, commit)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func runWorkspaceGitCommand(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %v: %w\n%s", args, err, stderr.String())
	}
	return stdout.String(), nil
}

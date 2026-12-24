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
		if _, err := runWorkspaceGit(ctx, "", "", "clone", "--mirror", ref.Workspace.Repo, hostBareRepo); err != nil {
			return fmt.Errorf("mirror workspace source: %w", err)
		}
		if err := recordClonedWorkspaceRefs(ctx, hostBareRepo); err != nil {
			return fmt.Errorf("record workspace refs: %w", err)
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
			if refs[known] != "" || refs[workspaceSourceRefs+strings.TrimPrefix(known, "refs/")] != "" {
				return nil
			}
		}
		// Not a branch or tag: a commit ID, which clones can only check out by name.
		if _, err := runWorkspaceGit(ctx, hostBareRepo, "", "fetch", "--refmap=", "--no-tags", "--no-prune", "origin", name+":"+name); err != nil {
			return fmt.Errorf("fetch workspace ref into local remote: %w", err)
		}
	}

	return nil
}

const (
	workspaceOwnRefs = "refs/taxiway/"
	// workspaceSourceRefs holds the source's refs as last fetched.
	workspaceSourceRefs = workspaceOwnRefs + "source/"
	// workspaceAppliedRefs holds the value Taxiway last gave each lab ref. A lab
	// ref that differs from it was changed by the lab. Comparing with the source
	// instead would mistake a lab push that also reached the source for ours.
	workspaceAppliedRefs = workspaceOwnRefs + "applied/"
)

func recordClonedWorkspaceRefs(ctx context.Context, bareRepo string) error {
	refs, err := workspaceRefs(ctx, bareRepo)
	if err != nil {
		return err
	}
	var updates strings.Builder
	for name, id := range refs {
		if !strings.HasPrefix(name, workspaceOwnRefs) {
			updates.WriteString(setWorkspaceRef(workspaceAppliedRefs+strings.TrimPrefix(name, "refs/"), id, ""))
		}
	}
	return updateWorkspaceRefs(ctx, bareRepo, updates.String())
}

// syncWorkspaceBareRepo brings source updates into the lab's origin and returns
// its refs. Agents push their work to that same repository, so a ref follows
// the source only while the lab has not changed it; after that, a branch may
// only be fast-forwarded.
func syncWorkspaceBareRepo(ctx context.Context, bareRepo string) (map[string]string, error) {
	// The empty refmap keeps Git from also applying the mirror's forced refspec.
	if _, err := runWorkspaceGit(ctx, bareRepo, "", "fetch", "--refmap=", "--no-tags", "--prune", "origin", "+refs/*:"+workspaceSourceRefs+"*"); err != nil {
		return nil, err
	}
	refs, err := workspaceRefs(ctx, bareRepo)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for ref := range refs {
		for _, prefix := range []string{workspaceSourceRefs, workspaceAppliedRefs} {
			name, ok := strings.CutPrefix(ref, prefix)
			if ok && !seen[name] && !strings.HasPrefix("refs/"+name, workspaceOwnRefs) {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)

	// Deletions first: a removed branch can make way for one below its name.
	for _, name := range names {
		ref, appliedRef := "refs/"+name, workspaceAppliedRefs+name
		lab, applied := refs[ref], refs[appliedRef]
		if refs[workspaceSourceRefs+name] != "" || applied == "" {
			continue
		}
		updates := deleteWorkspaceRef(appliedRef, applied)
		if lab == applied {
			updates += deleteWorkspaceRef(ref, lab)
		}
		if err := updateWorkspaceRefs(ctx, bareRepo, updates); err != nil {
			return nil, err
		}
		delete(refs, appliedRef)
		if lab == applied {
			delete(refs, ref)
		}
	}
	for _, name := range names {
		ref, sourceRef, appliedRef := "refs/"+name, workspaceSourceRefs+name, workspaceAppliedRefs+name
		lab, source, applied := refs[ref], refs[sourceRef], refs[appliedRef]
		if source == "" || source == lab {
			continue
		}
		if lab == applied {
			if lab == "" && workspaceRefBlocked(refs, ref) {
				fmt.Fprintf(os.Stderr, "WARN: could not create %s: a lab branch or tag uses a conflicting name; the source version is %s\n", ref, sourceRef)
				continue
			}
			if err := updateWorkspaceRefs(ctx, bareRepo, setWorkspaceRef(ref, source, lab)+setWorkspaceRef(appliedRef, source, applied)); err != nil {
				return nil, err
			}
			refs[ref], refs[appliedRef] = source, source
			continue
		}
		// The lab changed or deleted this ref. Leave it alone, except to add
		// newer source commits on top of the lab's.
		if lab == "" || source == applied {
			continue
		}
		contained := false
		if strings.HasPrefix(ref, "refs/heads/") {
			if contained, err = workspaceIsAncestor(ctx, bareRepo, lab, source); err != nil {
				return nil, err
			}
		}
		if !contained {
			fmt.Fprintf(os.Stderr, "WARN: kept the lab's %s, which differs from the source; to get the source version in the lab: git fetch origin %s\n", ref, sourceRef)
			continue
		}
		// The applied value stays behind, so the ref still counts as the lab's.
		if err := updateWorkspaceRefs(ctx, bareRepo, setWorkspaceRef(ref, source, lab)); err != nil {
			return nil, err
		}
		refs[ref] = source
	}
	return refs, nil
}

// setWorkspaceRef and deleteWorkspaceRef return update-ref commands. Naming the
// old value makes Git refuse them if the lab pushed meanwhile.
func setWorkspaceRef(ref, value, old string) string {
	if old == "" {
		return "create " + ref + " " + value + "\n"
	}
	return "update " + ref + " " + value + " " + old + "\n"
}

func deleteWorkspaceRef(ref, old string) string { return "delete " + ref + " " + old + "\n" }

// updateWorkspaceRefs applies all updates or none.
func updateWorkspaceRefs(ctx context.Context, bareRepo, updates string) error {
	_, err := runWorkspaceGit(ctx, bareRepo, updates, "update-ref", "--stdin")
	return err
}

// workspaceRefBlocked reports whether a missing ref cannot be created because
// an existing one is above or below it, such as "topic" and "topic/a".
func workspaceRefBlocked(refs map[string]string, name string) bool {
	for existing := range refs {
		if strings.HasPrefix(existing, name+"/") || strings.HasPrefix(name, existing+"/") {
			return true
		}
	}
	return false
}

func workspaceRefs(ctx context.Context, bareRepo string) (map[string]string, error) {
	out, err := runWorkspaceGit(ctx, bareRepo, "", "for-each-ref", "--format=%(refname) %(objectname)")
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
	_, err := runWorkspaceGit(ctx, bareRepo, "", "merge-base", "--is-ancestor", ancestor, commit)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func runWorkspaceGitCommand(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %v: %w\n%s", args, err, stderr.String())
	}
	return stdout.String(), nil
}

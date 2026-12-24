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
		if err := cloneWorkspaceBareRepo(ctx, ref.Workspace.Repo, hostBareRepo); err != nil {
			return fmt.Errorf("mirror workspace source: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect workspace bare repo: %w", err)
	}
	refs, sourceRefs, err := syncWorkspaceBareRepo(ctx, hostBareRepo)
	if err != nil {
		return fmt.Errorf("update workspace bare repo: %w", err)
	}

	name := ref.Workspace.Ref
	if name == "" {
		return nil
	}
	short := strings.TrimPrefix(name, "refs/")
	possible := []string{"refs/" + short, "refs/heads/" + name, "refs/tags/" + name}
	for _, candidate := range possible {
		if sourceRefs[candidate] != "" {
			tracked := strings.TrimPrefix(candidate, "refs/")
			if err := followRequestedWorkspaceRef(ctx, hostBareRepo, refs, candidate, workspaceSourceRefs+tracked, workspaceAppliedRefs+tracked); err != nil {
				return fmt.Errorf("update workspace ref: %w", err)
			}
			return nil
		}
	}
	// Neither a branch nor a tag of the source: a commit ID or another ref such
	// as pull/1/head, which clones can only check out as a branch.
	target := "refs/heads/" + name
	if short != name || isWorkspaceBranchOrTag(name) {
		target = "refs/" + short
	}
	requested := "requested/" + strings.TrimPrefix(target, "refs/")
	if _, err := runWorkspaceGit(ctx, hostBareRepo, "", "fetch", "--refmap=", "--no-tags", "--no-prune", "origin", "+"+name+":"+workspaceSourceRefs+requested); err != nil {
		// Clones can check out only a branch or a tag.
		for _, candidate := range possible {
			if isWorkspaceBranchOrTag(strings.TrimPrefix(candidate, "refs/")) && refs[candidate] != "" {
				fmt.Fprintf(os.Stderr, "WARN: could not fetch %s from the source; using the lab's %s: %v\n", name, candidate, err)
				return nil
			}
		}
		return fmt.Errorf("fetch workspace ref into local remote: %w", err)
	}
	if refs, err = workspaceRefs(ctx, hostBareRepo); err != nil {
		return err
	}
	if err := followRequestedWorkspaceRef(ctx, hostBareRepo, refs, target, workspaceSourceRefs+requested, workspaceAppliedRefs+requested); err != nil {
		return fmt.Errorf("update workspace ref: %w", err)
	}
	return nil
}

// cloneWorkspaceBareRepo creates the lab's origin in one step, so that an
// interrupted run never leaves one without its applied refs.
func cloneWorkspaceBareRepo(ctx context.Context, source, bareRepo string) error {
	partial := bareRepo + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	if _, err := runWorkspaceGit(ctx, "", "", "clone", "--mirror", source, partial); err != nil {
		return err
	}
	if err := recordClonedWorkspaceRefs(ctx, partial); err != nil {
		return err
	}
	return os.Rename(partial, bareRepo)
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
	ambiguous, err := caseAmbiguousWorkspaceRefs(ctx, bareRepo, refs)
	if err != nil {
		return err
	}
	var updates strings.Builder
	for ref, id := range refs {
		if name := strings.TrimPrefix(ref, "refs/"); isWorkspaceBranchOrTag(name) && !ambiguous[name] {
			// A source that was itself pushed from a lab may bring an old value.
			updates.WriteString(setWorkspaceRef(workspaceAppliedRefs+name, id, refs[workspaceAppliedRefs+name]))
		}
	}
	return updateWorkspaceRefs(ctx, bareRepo, updates.String())
}

// syncWorkspaceBareRepo brings source updates into the lab's origin. It returns
// the refs of that origin and the source's branches and tags. Agents push their
// work to that same repository, so a ref follows the source only while the lab
// has not changed it; after that, a branch may only be fast-forwarded.
func syncWorkspaceBareRepo(ctx context.Context, bareRepo string) (refs, sourceRefs map[string]string, err error) {
	listed, err := runWorkspaceGit(ctx, bareRepo, "", "ls-remote", "--symref", "origin", "HEAD", "refs/heads/*", "refs/tags/*")
	if err != nil {
		return nil, nil, err
	}
	sourceRefs = map[string]string{}
	defaultBranch := ""
	for _, line := range strings.Split(listed, "\n") {
		id, ref, _ := strings.Cut(line, "\t")
		if target, ok := strings.CutPrefix(id, "ref: "); ok && ref == "HEAD" {
			defaultBranch = target
		} else if isWorkspaceBranchOrTag(strings.TrimPrefix(ref, "refs/")) && !strings.HasSuffix(ref, "^{}") {
			sourceRefs[ref] = id
		}
	}
	if refs, err = workspaceRefs(ctx, bareRepo); err != nil {
		return nil, nil, err
	}
	// Deletions first: a removed branch can make way for one below its name, or
	// for the same name in another case.
	if err := deleteWorkspaceRefsGoneFromSource(ctx, bareRepo, refs, sourceRefs); err != nil {
		return nil, nil, err
	}
	ambiguous, err := caseAmbiguousWorkspaceRefs(ctx, bareRepo, sourceRefs, refs)
	if err != nil {
		return nil, nil, err
	}
	// The empty refmap keeps Git from also applying the mirror's forced refspec.
	fetch := []string{"fetch", "--refmap=", "--no-tags", "--prune", "origin",
		"+refs/heads/*:" + workspaceSourceRefs + "heads/*", "+refs/tags/*:" + workspaceSourceRefs + "tags/*"}
	var skipped []string
	for name := range ambiguous {
		if sourceRefs["refs/"+name] != "" {
			skipped = append(skipped, "refs/"+name)
			fetch = append(fetch, "^refs/"+name)
		}
	}
	if len(skipped) > 0 {
		sort.Strings(skipped)
		fmt.Fprintf(os.Stderr, "WARN: not updated from the source, because this filesystem confuses names that differ only by case: %s\n", strings.Join(skipped, ", "))
	}
	if _, err := runWorkspaceGit(ctx, bareRepo, "", fetch...); err != nil {
		return nil, nil, err
	}
	if refs, err = workspaceRefs(ctx, bareRepo); err != nil {
		return nil, nil, err
	}
	var names []string
	for ref := range refs {
		if name, ok := strings.CutPrefix(ref, workspaceSourceRefs); ok && !ambiguous[name] && isWorkspaceBranchOrTag(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := followWorkspaceSource(ctx, bareRepo, refs, "refs/"+name, workspaceSourceRefs+name, workspaceAppliedRefs+name); err != nil {
			return nil, nil, err
		}
	}
	// Clones without a ref check out this branch.
	if defaultBranch != "" && refs[defaultBranch] != "" {
		if _, err := runWorkspaceGit(ctx, bareRepo, "", "symbolic-ref", "HEAD", defaultBranch); err != nil {
			return nil, nil, err
		}
	}
	// Keep the added refs out of thousands of small files, slow to list from a
	// lab. The refs are already up to date, so a failure only costs speed.
	if _, err := runWorkspaceGit(ctx, bareRepo, "", "pack-refs", "--all"); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: could not pack the refs of the workspace repository: %v\n", err)
	}
	return refs, sourceRefs, nil
}

// deleteWorkspaceRefsGoneFromSource deletes the refs the source no longer has,
// except those the lab changed. It keeps refs up to date.
func deleteWorkspaceRefsGoneFromSource(ctx context.Context, bareRepo string, refs, sourceRefs map[string]string) error {
	updates := ""
	var deleted []string
	for appliedRef, applied := range refs {
		name, ok := strings.CutPrefix(appliedRef, workspaceAppliedRefs)
		if !ok || !isWorkspaceBranchOrTag(name) || sourceRefs["refs/"+name] != "" {
			continue
		}
		gone := []string{appliedRef, workspaceSourceRefs + name}
		if refs["refs/"+name] == applied {
			gone = append(gone, "refs/"+name)
		}
		for _, ref := range gone {
			if refs[ref] != "" {
				updates += deleteWorkspaceRef(ref, refs[ref])
				deleted = append(deleted, ref)
			}
		}
	}
	if updates == "" {
		return nil
	}
	if err := updateWorkspaceRefs(ctx, bareRepo, updates); err != nil {
		return err
	}
	for _, ref := range deleted {
		delete(refs, ref)
	}
	return nil
}

// followRequestedWorkspaceRef also brings the ref back if the lab deleted it,
// because the user asks for it.
func followRequestedWorkspaceRef(ctx context.Context, bareRepo string, refs map[string]string, ref, sourceRef, appliedRef string) error {
	if applied := refs[appliedRef]; applied != "" && refs[ref] == "" && refs[sourceRef] != "" {
		if err := updateWorkspaceRefs(ctx, bareRepo, deleteWorkspaceRef(appliedRef, applied)); err != nil {
			return err
		}
		delete(refs, appliedRef)
	}
	return followWorkspaceSource(ctx, bareRepo, refs, ref, sourceRef, appliedRef)
}

// followWorkspaceSource gives a lab ref the source's value, unless the lab
// changed that ref. It keeps refs up to date.
func followWorkspaceSource(ctx context.Context, bareRepo string, refs map[string]string, ref, sourceRef, appliedRef string) error {
	lab, source, applied := refs[ref], refs[sourceRef], refs[appliedRef]
	if source == "" || source == lab {
		return nil
	}
	if lab == applied {
		if lab == "" && workspaceRefBlocked(refs, ref) {
			fmt.Fprintf(os.Stderr, "WARN: could not create %s: a lab branch or tag uses a conflicting name; the source version is %s\n", ref, sourceRef)
			return nil
		}
		if err := updateWorkspaceRefs(ctx, bareRepo, setWorkspaceRef(ref, source, lab)+setWorkspaceRef(appliedRef, source, applied)); err != nil {
			return err
		}
		refs[ref], refs[appliedRef] = source, source
		return nil
	}
	// The lab changed or deleted this ref. Leave it alone, except to add newer
	// source commits on top of the lab's.
	if lab == "" || source == applied {
		return nil
	}
	contained := false
	if strings.HasPrefix(ref, "refs/heads/") {
		ahead, err := workspaceIsAncestor(ctx, bareRepo, source, lab)
		if err != nil || ahead {
			return err
		}
		if contained, err = workspaceIsAncestor(ctx, bareRepo, lab, source); err != nil {
			return err
		}
	}
	if !contained {
		fmt.Fprintf(os.Stderr, "WARN: did not update the lab's %s, because it differs from the source; to get the source version in the lab: git fetch origin %s\n", ref, sourceRef)
		return nil
	}
	// The applied value stays behind, so the ref still counts as the lab's.
	if err := updateWorkspaceRefs(ctx, bareRepo, setWorkspaceRef(ref, source, lab)); err != nil {
		return err
	}
	refs[ref] = source
	return nil
}

func isWorkspaceBranchOrTag(name string) bool {
	return strings.HasPrefix(name, "heads/") || strings.HasPrefix(name, "tags/")
}

// caseAmbiguousWorkspaceRefs returns the branches and tags, without "refs/",
// that the repository's filesystem may confuse with another one, because it
// ignores case and their names or folders differ only by it: "Fix" and "fix",
// "Fix/a" and "fix/b", "Topic" and "topic/a".
func caseAmbiguousWorkspaceRefs(ctx context.Context, bareRepo string, refSets ...map[string]string) (map[string]bool, error) {
	ignoreCase, err := runWorkspaceGit(ctx, bareRepo, "", "config", "--type=bool", "--default=false", "--get", "core.ignorecase")
	if err != nil {
		return nil, err
	}
	ambiguous := map[string]bool{}
	if strings.TrimSpace(ignoreCase) != "true" {
		return ambiguous, nil
	}
	names := map[string]bool{}
	spellings := map[string]map[string]bool{}
	for _, refs := range refSets {
		for ref := range refs {
			name := strings.TrimPrefix(ref, "refs/")
			if !isWorkspaceBranchOrTag(name) || names[name] {
				continue
			}
			names[name] = true
			for prefix := name; prefix != "."; prefix = path.Dir(prefix) {
				folded := strings.ToLower(prefix)
				if spellings[folded] == nil {
					spellings[folded] = map[string]bool{}
				}
				spellings[folded][prefix] = true
			}
		}
	}
	for name := range names {
		for prefix := name; prefix != "."; prefix = path.Dir(prefix) {
			if len(spellings[strings.ToLower(prefix)]) > 1 {
				ambiguous[name] = true
			}
		}
	}
	return ambiguous, nil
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
	// The remote is always called origin here, whatever the user's Git settings.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "clone.defaultRemoteName=origin"}, args...)...) //nolint:gosec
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

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

var (
	runWorkspaceGit   = runWorkspaceGitCommand
	runInWorkspaceLab = runInWorkspaceLabCommand
)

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

// hostWorkspaceBareRepoPath is the host side of the lab's mirror. The lab can
// write everything in it, settings and hooks included: never run Git there from
// the host.
func hostWorkspaceBareRepoPath(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, ref.Lab, "git", repoBasename(ref.Workspace.Repo)+".git")
}

// hostWorkspaceSourcePath is the host's own copy of the source, which no lab
// mounts.
func hostWorkspaceSourcePath(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, ref.Lab, "source", repoBasename(ref.Workspace.Repo)+".git")
}

func hostWorkspaceCloneDir(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, ref.Lab, "work", "repo", repoBasename(ref.Workspace.Repo))
}

func workspaceConfigured(ref config.LabRef) bool {
	return ref.Workspace != nil && ref.Workspace.Repo != ""
}

// validateWorkspaceCloneWorkingDirectory reports a deleted working directory
// before the first copy of the source, and so before a lab is provisioned. Git
// runs in the host copy's own directory, but the driver's commands start in the
// caller's, and a relative state directory is resolved from it.
func validateWorkspaceCloneWorkingDirectory(state *RootState, ref config.LabRef) error {
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	if _, err := os.Stat(hostWorkspaceSourcePath(stateDir, ref)); os.IsNotExist(err) {
		return validateWorkingDirectory()
	}
	return nil
}

// prepareWorkspaceRepository brings the source into the lab's mirror. The host
// runs Git only in its own repository; the mirror belongs to the lab, so Git in
// the lab updates it, from a bundle that holds nothing but objects and refs.
func prepareWorkspaceRepository(ctx context.Context, state *RootState, ref *config.LabRef) error {
	if state.Flags.DryRun {
		return nil
	}
	if ref == nil || !workspaceConfigured(*ref) {
		return nil
	}
	if err := validateWorkspaceCloneWorkingDirectory(state, *ref); err != nil {
		return err
	}

	labBareURL := workspaceBareRepoURL(*ref)
	if ref.Workspace.Fork != labBareURL {
		ref.Workspace.Fork = labBareURL
		if err := state.Driver.WriteLabRef(ctx, idName(ref.Lab), *ref); err != nil {
			return fmt.Errorf("persist local workspace repo: %w", err)
		}
	}

	// Git runs in another directory than the caller's.
	stateDir, err := filepath.Abs(config.StateDir(state.Flags.StateDir, state.RepoDir))
	if err != nil {
		return err
	}
	source := hostWorkspaceSourcePath(stateDir, *ref)
	if err := fetchWorkspaceSource(ctx, source, ref.Workspace.Repo); err != nil {
		return fmt.Errorf("fetch workspace source: %w", err)
	}
	var requestedErr error
	if ref.Workspace.Ref != "" {
		_, requestedErr = runWorkspaceGit(ctx, filepath.Dir(source), source, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head",
			ref.Workspace.Repo, "+"+ref.Workspace.Ref+":"+workspaceRequestedRef)
	}
	if err := updateWorkspaceMirror(ctx, state, *ref, source, requestedErr); err != nil {
		return fmt.Errorf("update workspace mirror in the lab: %w", err)
	}
	return nil
}

// fetchWorkspaceSource creates or refreshes the host's copy of the source.
func fetchWorkspaceSource(ctx context.Context, source, repo string) error {
	dir := filepath.Dir(source)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Only a clone takes the source's object format, and names that differ by
	// case on a filesystem that ignores it.
	clone := func() error {
		partial := source + ".partial"
		if err := os.RemoveAll(partial); err != nil {
			return err
		}
		if _, err := runWorkspaceGit(ctx, dir, "", "clone", "--quiet", "--mirror", repo, partial); err != nil {
			return err
		}
		if err := os.RemoveAll(source); err != nil {
			return err
		}
		return os.Rename(partial, source)
	}
	if _, err := os.Stat(source); os.IsNotExist(err) {
		return clone()
	} else if err != nil {
		return err
	}
	listed, err := runWorkspaceGit(ctx, dir, source, "ls-remote", "--symref", repo)
	if err != nil {
		return err
	}
	branch, commit := "", ""
	sourceRefs := map[string]string{}
	for _, line := range strings.Split(listed, "\n") {
		value, name, _ := strings.Cut(line, "\t")
		if target, ok := strings.CutPrefix(value, "ref: "); ok {
			if name == "HEAD" {
				branch = target
			}
		} else if name == "HEAD" {
			commit = value
		} else if !strings.HasSuffix(name, "^{}") {
			sourceRefs[name] = value
		}
	}
	ignoreCase, err := runWorkspaceGit(ctx, dir, source, workspaceIgnoreCase...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ignoreCase) == "true" && len(caseAmbiguousWorkspaceRefs(sourceRefs)) > 0 {
		return clone()
	}
	// Pruning also removes the requested ref of the run before.
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--prune", repo, "+refs/*:refs/*"}
	if branch != "" {
		commit = ""
	}
	if commit != "" {
		fetch = append(fetch, "HEAD") // No ref may lead to a detached HEAD.
	}
	if _, err := runWorkspaceGit(ctx, dir, source, fetch...); err != nil {
		return err
	}
	if set := setWorkspaceHead(branch, commit); set != nil {
		_, err = runWorkspaceGit(ctx, dir, source, set...)
	}
	return err
}

// setWorkspaceHead returns the Git command that points HEAD to a branch or, when
// detached, to a commit. An empty source may have neither.
func setWorkspaceHead(branch, commit string) []string {
	switch {
	case branch != "":
		return []string{"symbolic-ref", "HEAD", branch}
	case commit != "":
		return []string{"update-ref", "--no-deref", "HEAD", commit}
	default:
		return nil
	}
}

// updateWorkspaceMirror gives the lab's mirror the refs of the host's copy. Every
// command that touches the mirror runs in the lab.
// requestedErr tells why the source did not give the requested ref.
func updateWorkspaceMirror(ctx context.Context, state *RootState, ref config.LabRef, source string, requestedErr error) error {
	mirror := workspaceBareRepoPath(ref)
	partial := mirror + ".partial"
	bundle := strings.TrimSuffix(source, ".git") + ".bundle"
	labCopy := path.Join(LabWorkRoot, "taxiway-"+filepath.Base(source))
	labBundle := path.Join(LabWorkRoot, "taxiway-"+filepath.Base(bundle))
	lab := func(argv ...string) (string, error) { return runInWorkspaceLab(ctx, state, ref, "", argv...) }
	labGit := func(repo string) workspaceLabGit {
		return func(stdin string, args ...string) (string, error) {
			return runInWorkspaceLab(ctx, state, ref, stdin, append([]string{"git", "-c", "safe.directory=" + repo, "--git-dir=" + repo}, args...)...)
		}
	}
	git := func(repo string, args ...string) error {
		_, err := labGit(repo)("", args...)
		return err
	}

	// An interrupted run may have left its files.
	clean := func(ctx context.Context) error {
		_, labErr := runInWorkspaceLab(ctx, state, ref, "", "rm", "-rf", labBundle, labCopy, partial)
		return errors.Join(labErr, os.RemoveAll(bundle), os.RemoveAll(bundle+".lock"))
	}
	if err := clean(ctx); err != nil {
		return err
	}
	defer func() { _ = clean(context.WithoutCancel(ctx)) }()

	// A host running as another user may have created the mirror or its directory.
	answer, err := lab("sh", "-c", `
writable() { [ ! -e "$1" ] || { probe="$(mktemp "$1/.taxiway-XXXXXX")" && rm -f "$probe"; }; }
all_writable() { writable "$1" && writable "$2"; }
all_writable "$1" "$2" 2>/dev/null || { sudo chown -R "$(id -u):$(id -g)" "$1"; all_writable "$1" "$2"; } || exit 1
if [ -d "$2/objects" ]; then echo taxiway-mirror=present; else echo taxiway-mirror=absent; fi`, "sh", path.Dir(mirror), mirror)
	if err != nil {
		return err
	}
	hasMirror, err := workspaceLabAnswer(answer, "taxiway-mirror=present", "taxiway-mirror=absent")
	if err != nil {
		return err
	}

	var commit string
	branch, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		if commit, err = runWorkspaceGit(ctx, filepath.Dir(source), source, "rev-parse", "--verify", "HEAD"); err != nil {
			return err
		}
	}
	setHead := setWorkspaceHead(strings.TrimSpace(branch), strings.TrimSpace(commit))

	anyRef, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "for-each-ref", "--count=1")
	if err != nil {
		return err
	}
	if anyRef == "" {
		// Git makes no bundle of an empty repository. An existing mirror stays as it is.
		if hasMirror {
			return followRequestedWorkspaceRef(labGit(mirror), "", nil, ref.Workspace.Ref, requestedErr)
		}
		if requestedErr != nil {
			return missingWorkspaceRef(requestedErr)
		}
		// Later refreshes need the same object format on both sides.
		format, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "rev-parse", "--show-object-format")
		if err != nil {
			return err
		}
		if err := git(mirror, "init", "--quiet", "--bare", "--object-format="+strings.TrimSpace(format)); err != nil {
			return err
		}
		return git(mirror, setHead...)
	}

	// The source may hold refs of Taxiway's own, if a lab's repository was copied
	// to it: they stay out.
	bundled := []string{"--exclude=" + workspaceOwnRefs + "*", "--all"}
	if ref.Workspace.Ref != "" && requestedErr == nil {
		bundled = append(bundled, workspaceRequestedRef)
	}
	// Searching for new deltas costs far more time than it saves in a local copy.
	// With the warning on, Git leaves out a ref whose name another one hides.
	if _, err := runWorkspaceGit(ctx, filepath.Dir(source), source, append([]string{"-c", "pack.window=0", "-c", "core.warnAmbiguousRefs=false", "bundle", "create", "--quiet", bundle}, bundled...)...); err != nil {
		return err
	}
	if err := os.Chmod(bundle, 0o600); err != nil {
		return err
	}
	d, err := driverForRef(state, ref)
	if err != nil {
		return err
	}
	if err := d.Copy(ctx, idName(ref.Lab), bundle, labBundle); err != nil {
		return err
	}

	// An existing mirror fetches from a repository rather than from the bundle,
	// whose whole pack it would keep at each refresh.
	staged := partial
	if hasMirror {
		staged = labCopy
	}
	if _, err := lab("git", "-c", "clone.defaultRemoteName=origin", "clone", "--quiet", "--mirror", labBundle, staged); err != nil {
		return err
	}
	// The bundle is removed on return.
	if err := git(staged, "config", "--remove-section", "remote.origin"); err != nil {
		return err
	}
	stagedRefs, err := workspaceRefs(labGit(staged))
	if err != nil {
		return err
	}
	if !hasMirror {
		if err := recordClonedWorkspaceRefs(labGit(staged), stagedRefs); err != nil {
			return err
		}
		if err := followRequestedWorkspaceRef(labGit(staged), staged, stagedRefs, ref.Workspace.Ref, requestedErr); err != nil {
			return err
		}
		if stagedRefs[workspaceRequestedRef] != "" {
			if err := git(staged, "update-ref", "-d", workspaceRequestedRef); err != nil {
				return err
			}
		}
		if err := git(staged, setHead...); err != nil {
			return err
		}
		packWorkspaceRefs(labGit(staged))
		// Created in one step, so that an interrupted run never leaves a mirror
		// without its applied refs.
		_, err := lab("sh", "-c", `[ ! -d "$2" ] || rmdir "$2"; [ ! -e "$2" ] && mv "$1" "$2"`, "sh", staged, mirror)
		return err
	}
	refs, err := syncWorkspaceMirror(labGit(mirror), staged, stagedRefs)
	if err != nil {
		return err
	}
	if commit != "" {
		if err := git(mirror, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", staged, "HEAD"); err != nil {
			return err
		}
	}
	// Clones without a ref check out this branch, unless the lab deleted it.
	if commit != "" || refs[strings.TrimSpace(branch)] != "" {
		if err := git(mirror, setHead...); err != nil {
			return err
		}
	}
	if err := followRequestedWorkspaceRef(labGit(mirror), staged, stagedRefs, ref.Workspace.Ref, requestedErr); err != nil {
		return err
	}
	packWorkspaceRefs(labGit(mirror))
	return nil
}

// workspaceLabGit runs Git in the lab, on one repository of the lab.
type workspaceLabGit func(stdin string, args ...string) (string, error)

const (
	workspaceOwnRefs = "refs/taxiway/"
	// workspaceSourceRefs holds the source's refs as last fetched.
	workspaceSourceRefs = workspaceOwnRefs + "source/"
	// workspaceAppliedRefs holds the value Taxiway last gave each lab ref. A lab
	// ref that differs from it was changed by the lab. Comparing with the source
	// instead would mistake a lab push that also reached the source for ours.
	workspaceAppliedRefs = workspaceOwnRefs + "applied/"
	// The same two values for the ref selected with --repo-ref.
	workspaceRequestedSourceRefs  = workspaceOwnRefs + "requested/source/"
	workspaceRequestedAppliedRefs = workspaceOwnRefs + "requested/applied/"
	// workspaceRequestedRef brings the selected ref from the host to the lab.
	workspaceRequestedRef = workspaceOwnRefs + "requested-ref"
)

var workspaceIgnoreCase = []string{"config", "--type=bool", "--default=false", "--get", "core.ignorecase"}

// followRequestedWorkspaceRef makes the ref selected with --repo-ref available to
// clones. staged is the lab's copy of the source.
func followRequestedWorkspaceRef(git workspaceLabGit, staged string, sourceRefs map[string]string, name string, requestedErr error) error {
	if name == "" {
		return nil
	}
	refs, err := workspaceRefs(git)
	if err != nil {
		return err
	}
	short := strings.TrimPrefix(name, "refs/")
	possible := []string{"refs/" + short, "refs/heads/" + name, "refs/tags/" + name}
	for _, candidate := range possible {
		tracked := strings.TrimPrefix(candidate, "refs/")
		// Clones cannot check out pull/1/head itself: it needs a branch, below.
		if sourceRefs[candidate] != "" && (short != name || isWorkspaceBranchOrTag(tracked)) {
			if refs[candidate] != "" {
				return nil // Already followed with the other refs.
			}
			if err := restoreWorkspaceRef(git, refs, candidate, workspaceSourceRefs+tracked, workspaceAppliedRefs+tracked); err != nil {
				return fmt.Errorf("update workspace ref: %w", err)
			}
			return nil
		}
	}
	// A commit ID or a ref such as pull/1/head, which clones can only check out
	// as a branch.
	target := "refs/heads/" + name
	if short != name || isWorkspaceBranchOrTag(name) {
		target = "refs/" + short
	}
	if requestedErr != nil {
		// Clones can check out only a branch or a tag.
		for _, candidate := range possible {
			if isWorkspaceBranchOrTag(strings.TrimPrefix(candidate, "refs/")) && refs[candidate] != "" {
				fmt.Fprintf(os.Stderr, "WARN: could not fetch %q from the source; using the lab's %q: %v\n", name, candidate, requestedErr)
				return nil
			}
		}
		return missingWorkspaceRef(requestedErr)
	}
	requestedSourceRef := workspaceRequestedSourceRefs + strings.TrimPrefix(target, "refs/")
	requestedAppliedRef := workspaceRequestedAppliedRefs + strings.TrimPrefix(target, "refs/")
	if _, err := git("", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", staged, "+"+workspaceRequestedRef+":"+requestedSourceRef); err != nil {
		return err
	}
	if refs, err = workspaceRefs(git); err != nil {
		return err
	}
	return restoreWorkspaceRef(git, refs, target, requestedSourceRef, requestedAppliedRef)
}

func missingWorkspaceRef(err error) error {
	return fmt.Errorf("fetch the requested ref from the source: %w", err)
}

// recordClonedWorkspaceRefs notes the refs that Taxiway gives a new mirror.
func recordClonedWorkspaceRefs(git workspaceLabGit, refs map[string]string) error {
	ambiguous, err := confusedWorkspaceRefs(git, refs)
	if err != nil {
		return err
	}
	var updates strings.Builder
	for ref, id := range refs {
		if name := strings.TrimPrefix(ref, "refs/"); isWorkspaceSharedRef(ref) && !ambiguous[name] {
			updates.WriteString(setWorkspaceRef(workspaceSourceRefs+name, id, ""))
			updates.WriteString(setWorkspaceRef(workspaceAppliedRefs+name, id, ""))
		}
	}
	return updateWorkspaceRefs(git, updates.String())
}

// syncWorkspaceMirror brings source updates into the lab's mirror from staged,
// the lab's copy of the source. It returns the refs of the mirror. Agents push
// their work to that same repository, so a ref follows the source only while the
// lab has not changed it; after that, a branch may only be fast-forwarded.
func syncWorkspaceMirror(git workspaceLabGit, staged string, sourceRefs map[string]string) (map[string]string, error) {
	refs, err := workspaceRefs(git)
	if err != nil {
		return nil, err
	}
	// Deletions first: a removed branch can make way for one below its name, or
	// for the same name in another case.
	if err := deleteWorkspaceRefsGoneFromSource(git, refs, sourceRefs); err != nil {
		return nil, err
	}
	ambiguous, err := confusedWorkspaceRefs(git, sourceRefs, refs)
	if err != nil {
		return nil, err
	}
	// On the command's input: skipped names have no limit in number. Git then lets
	// fetch.pruneTags apply, which would delete the lab's own tags.
	refspecs := []string{"+refs/*:" + workspaceSourceRefs + "*", "^" + workspaceOwnRefs + "*"}
	var skipped []string
	for name := range ambiguous {
		if sourceRefs["refs/"+name] != "" {
			skipped = append(skipped, strconv.Quote("refs/"+name))
			refspecs = append(refspecs, "^refs/"+name)
		}
	}
	if len(skipped) > 0 {
		sort.Strings(skipped)
		fmt.Fprintf(os.Stderr, "WARN: not updated from the source, because this filesystem confuses names that differ only by case: %s\n", strings.Join(skipped, ", "))
	}
	if _, err := git(strings.Join(refspecs, "\n")+"\n", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--prune", "--no-prune-tags", "--stdin", staged); err != nil {
		return nil, err
	}
	if refs, err = workspaceRefs(git); err != nil {
		return nil, err
	}
	var names []string
	for ref := range refs {
		if name, ok := strings.CutPrefix(ref, workspaceSourceRefs); ok && !ambiguous[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	// One Git call for all of them: a source may have thousands of pull requests.
	blocked := workspaceRefBlocker(refs)
	var updates strings.Builder
	for _, name := range names {
		update, err := followWorkspaceSource(git, refs, blocked, "refs/"+name, workspaceSourceRefs+name, workspaceAppliedRefs+name)
		if err != nil {
			return nil, err
		}
		updates.WriteString(update)
	}
	if err := updateWorkspaceRefs(git, updates.String()); err != nil {
		return nil, err
	}
	return refs, nil
}

// packWorkspaceRefs keeps the refs out of thousands of small files, slow to list
// from a lab. A failure only costs speed.
func packWorkspaceRefs(git workspaceLabGit) {
	if _, err := git("", "pack-refs", "--all"); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: could not pack the refs of the workspace repository: %q\n", err)
	}
}

// deleteWorkspaceRefsGoneFromSource deletes the refs the source no longer has,
// except those the lab changed. It keeps refs up to date.
func deleteWorkspaceRefsGoneFromSource(git workspaceLabGit, refs, sourceRefs map[string]string) error {
	var updates strings.Builder
	var deleted []string
	for appliedRef, applied := range refs {
		name, ok := strings.CutPrefix(appliedRef, workspaceAppliedRefs)
		if !ok || sourceRefs["refs/"+name] != "" {
			continue
		}
		gone := []string{appliedRef, workspaceSourceRefs + name}
		if refs["refs/"+name] == applied {
			gone = append(gone, "refs/"+name)
		}
		for _, ref := range gone {
			if refs[ref] != "" {
				updates.WriteString(deleteWorkspaceRef(ref, refs[ref]))
				deleted = append(deleted, ref)
			}
		}
	}
	if updates.Len() == 0 {
		return nil
	}
	// Where case is ignored, deleting "Fix" would reach the file of a "fix" that
	// the lab pushed. Packed refs have no such file.
	packWorkspaceRefs(git)
	if err := updateWorkspaceRefs(git, updates.String()); err != nil {
		return err
	}
	for _, ref := range deleted {
		delete(refs, ref)
	}
	return nil
}

// restoreWorkspaceRef also brings the ref back if the lab deleted it, because the
// user asks for it.
func restoreWorkspaceRef(git workspaceLabGit, refs map[string]string, ref, sourceRef, appliedRef string) error {
	if applied := refs[appliedRef]; applied != "" && refs[ref] == "" && refs[sourceRef] != "" {
		if err := updateWorkspaceRefs(git, deleteWorkspaceRef(appliedRef, applied)); err != nil {
			return err
		}
		delete(refs, appliedRef)
	}
	update, err := followWorkspaceSource(git, refs, workspaceRefBlocker(refs), ref, sourceRef, appliedRef)
	if err != nil {
		return err
	}
	return updateWorkspaceRefs(git, update)
}

// followWorkspaceSource returns the update that gives a lab ref the source's
// value, or none if the lab changed that ref. It records the new value in refs.
func followWorkspaceSource(git workspaceLabGit, refs map[string]string, blocked func(string) bool, ref, sourceRef, appliedRef string) (string, error) {
	lab, source, applied := refs[ref], refs[sourceRef], refs[appliedRef]
	if source == "" || source == lab {
		return "", nil
	}
	if lab == applied {
		if lab == "" && blocked(ref) {
			fmt.Fprintf(os.Stderr, "WARN: could not create %q: a lab branch or tag uses a conflicting name; the source version is %q\n", ref, sourceRef)
			return "", nil
		}
		refs[ref], refs[appliedRef] = source, source
		return setWorkspaceRef(ref, source, lab) + setWorkspaceRef(appliedRef, source, applied), nil
	}
	// The lab changed or deleted this ref. Leave it alone, except to add newer
	// source commits on top of the lab's.
	if lab == "" || source == applied {
		return "", nil
	}
	follow := false
	if strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/pull/") || strings.HasPrefix(ref, "refs/notes/") {
		ahead, err := workspaceIsAncestor(git, source, lab)
		if err != nil || ahead {
			return "", err
		}
		if follow, err = workspaceIsAncestor(git, lab, source); err != nil {
			return "", err
		}
		// The lab moved the ref back: following would return what it dropped.
		if follow && applied != "" {
			rewound, err := workspaceIsAncestor(git, lab, applied)
			if err != nil {
				return "", err
			}
			follow = !rewound
		}
	}
	if !follow {
		fmt.Fprintf(os.Stderr, "WARN: did not update the lab's %q, because it differs from the source; %s\n", ref, sourceVersionHint(sourceRef))
		return "", nil
	}
	// The applied value stays behind, so the ref still counts as the lab's.
	refs[ref] = source
	return setWorkspaceRef(ref, source, lab), nil
}

// sourceVersionHint gives a command only if the terminal can show the ref as it is.
func sourceVersionHint(sourceRef string) string {
	if strings.ContainsFunc(sourceRef, func(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) }) {
		return fmt.Sprintf("the source version is %q", sourceRef)
	}
	return "to get the source version in the lab: git fetch origin " + shellQuote(sourceRef)
}

// isWorkspaceSharedRef reports whether the lab and the source share this ref:
// all but Taxiway's own.
func isWorkspaceSharedRef(ref string) bool {
	return strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, workspaceOwnRefs)
}

func isWorkspaceBranchOrTag(name string) bool {
	return strings.HasPrefix(name, "heads/") || strings.HasPrefix(name, "tags/")
}

// caseAmbiguousWorkspaceRefs returns the shared refs, without "refs/",
// that a filesystem that ignores case may confuse with another one, because
// their names or folders differ only by it: "Fix" and "fix",
// "Fix/a" and "fix/b", "Topic" and "topic/a".
func caseAmbiguousWorkspaceRefs(refSets ...map[string]string) map[string]bool {
	ambiguous := map[string]bool{}
	names := map[string]bool{}
	spellings := map[string]map[string]bool{}
	for _, refs := range refSets {
		for ref := range refs {
			name := strings.TrimPrefix(ref, "refs/")
			if !isWorkspaceSharedRef(ref) || names[name] {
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
	return ambiguous
}

// confusedWorkspaceRefs returns those refs if the filesystem of the lab's
// repository does ignore case.
func confusedWorkspaceRefs(git workspaceLabGit, refSets ...map[string]string) (map[string]bool, error) {
	out, err := git("", workspaceIgnoreCase...)
	if err != nil {
		return nil, err
	}
	ignoreCase, err := workspaceLabAnswer(out, "true", "false")
	if err != nil || !ignoreCase {
		return nil, err
	}
	return caseAmbiguousWorkspaceRefs(refSets...), nil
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

// updateWorkspaceRefs applies all updates or none. If the lab made a ref an alias
// of another one, only the alias changes.
func updateWorkspaceRefs(git workspaceLabGit, updates string) error {
	if updates == "" {
		return nil
	}
	_, err := git(updates, "update-ref", "--no-deref", "--stdin")
	return err
}

// workspaceRefBlocker returns a function that reports whether a missing ref
// cannot be created because an existing one is above or below it, such as
// "topic" and "topic/a".
func workspaceRefBlocker(refs map[string]string) func(string) bool {
	folders := map[string]bool{}
	for ref := range refs {
		for folder := path.Dir(ref); folder != "." && !folders[folder]; folder = path.Dir(folder) {
			folders[folder] = true
		}
	}
	return func(name string) bool {
		for folder := path.Dir(name); folder != "."; folder = path.Dir(folder) {
			if refs[folder] != "" {
				return true
			}
		}
		return folders[name]
	}
}

func workspaceRefs(git workspaceLabGit) (map[string]string, error) {
	out, err := git("", "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if match := workspaceRefLine.FindStringSubmatch(line); match != nil {
			refs[match[1]] = match[2]
		}
	}
	return refs, nil
}

// On Lima, the lab user's profile may print lines of its own.
var workspaceRefLine = regexp.MustCompile(`^(refs/[^\x00-\x20\x7f]+) ([0-9a-f]{40}|[0-9a-f]{64})$`)

// workspaceLabAnswer reports whether the lab answered yes. Any other answer than
// yes or no is an error.
func workspaceLabAnswer(out, yes, no string) (bool, error) {
	lines := strings.Split(out, "\n")
	isYes := slices.Contains(lines, yes)
	if isYes == slices.Contains(lines, no) {
		return false, fmt.Errorf("unexpected answer from the lab, instead of %s or %s", yes, no)
	}
	return isYes, nil
}

func workspaceIsAncestor(git workspaceLabGit, ancestor, commit string) (bool, error) {
	// The number of commits that only ancestor has. Unlike merge-base, whose exit
	// code is the answer, this tells a failed command from a no.
	out, err := git("", "rev-list", "--count", "--max-count=1", ancestor, "^"+commit)
	if err != nil {
		return false, err
	}
	return workspaceLabAnswer(out, "0", "1")
}

var workspaceURLCredentials = regexp.MustCompile(`(https?://)[^/\s]+@`)

// runWorkspaceGitCommand runs Git on the host, in repo or, without one, beside
// the host's repositories. Neither the repository nor the working directory may
// ever be one that a lab can write: Git would obey the settings it finds there.
// Naming the repository is also what safe.bareRepository=explicit asks for.
func runWorkspaceGitCommand(ctx context.Context, dir, repo string, args ...string) (string, error) {
	argv := args
	if repo != "" {
		argv = append([]string{"--git-dir=" + repo}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", argv...) //nolint:gosec
	cmd.Dir = dir
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		message := workspaceURLCredentials.ReplaceAllString(fmt.Sprintf("%v\n%s", args, stderr.String()), "${1}***@")
		return "", fmt.Errorf("git: %w: %s", err, message)
	}
	return stdout.String(), nil
}

// labOutput keeps what a lab prints, which the lab chooses, up to a limit.
type labOutput struct {
	text  strings.Builder // Not embedded: its other methods have no limit.
	limit int
}

var (
	labOutputLimit = 16 << 20
	// A mirror lists each source ref three times, about 220 bytes in all, and
	// large projects have hundreds of thousands of pull requests.
	labRefsOutputLimit = 128 << 20
)

func (o *labOutput) Write(p []byte) (int, error) {
	if o.text.Len()+len(p) > o.limit {
		return 0, fmt.Errorf("the lab printed more than %d bytes", o.limit)
	}
	return o.text.Write(p)
}

func (o *labOutput) String() string { return o.text.String() }

func runInWorkspaceLabCommand(ctx context.Context, state *RootState, ref config.LabRef, stdin string, argv ...string) (string, error) {
	d, err := driverForRef(state, ref)
	if err != nil {
		return "", err
	}
	command := argv
	if argv[0] == "sh" { // Leave out the text of a script: the reason comes after it.
		command = append([]string{"script"}, argv[4:]...)
	}
	stdout, stderr := labOutput{limit: labOutputLimit}, labOutput{limit: labOutputLimit}
	if slices.Contains(argv, "for-each-ref") {
		stdout.limit = labRefsOutputLimit
	}
	req := driver.ExecRequest{Workdir: "/lab", Argv: argv, Stdout: &stdout, Stderr: &stderr}
	if stdin != "" {
		req.Stdin = strings.NewReader(stdin)
	}
	res, err := d.Exec(ctx, idName(ref.Lab), req)
	if err != nil {
		return "", fmt.Errorf("%v: %w", command, err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%v: exit code %d\n%s", command, res.ExitCode, stderr.String())
	}
	return stdout.String(), nil
}

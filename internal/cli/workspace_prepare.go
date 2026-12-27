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
	"strings"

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
	if err := fetchWorkspaceSource(ctx, source, *ref.Workspace); err != nil {
		return fmt.Errorf("fetch workspace source: %w", err)
	}
	if err := updateWorkspaceMirror(ctx, state, *ref, source); err != nil {
		return fmt.Errorf("update workspace mirror in the lab: %w", err)
	}
	return nil
}

// fetchWorkspaceSource creates or refreshes the host's copy of the source, with
// the requested ref as a branch of that name when it is not one already.
func fetchWorkspaceSource(ctx context.Context, source string, workspace config.Workspace) error {
	if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
		return err
	}
	fetch := func(args ...string) error {
		_, err := runWorkspaceGit(ctx, filepath.Dir(source), source, append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head"}, args...)...)
		return err
	}
	if _, err := os.Stat(source); os.IsNotExist(err) {
		// Only a clone takes the source's object format, and names that differ by
		// case on a filesystem that ignores it.
		partial := source + ".partial"
		if err := os.RemoveAll(partial); err != nil {
			return err
		}
		if _, err := runWorkspaceGit(ctx, filepath.Dir(source), "", "clone", "--quiet", "--mirror", workspace.Repo, partial); err != nil {
			return err
		}
		if err := os.Rename(partial, source); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		listed, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "ls-remote", "--symref", workspace.Repo, "HEAD")
		if err != nil {
			return err
		}
		branch, commit := "", ""
		for _, line := range strings.Split(listed, "\n") {
			if value, name, _ := strings.Cut(line, "\t"); name == "HEAD" {
				if target, ok := strings.CutPrefix(value, "ref: "); ok {
					branch = target
				} else {
					commit = value
				}
			}
		}
		refs := []string{"--prune", workspace.Repo, "+refs/*:refs/*"}
		if branch == "" && commit != "" {
			refs = append(refs, "HEAD") // No ref may lead to a detached HEAD.
		}
		if err := fetch(refs...); err != nil {
			return err
		}
		if set := setWorkspaceHead(branch, commit); set != nil {
			if _, err := runWorkspaceGit(ctx, filepath.Dir(source), source, set...); err != nil {
				return err
			}
		}
	}
	if workspace.Ref != "" {
		return fetch(workspace.Repo, workspace.Ref+":"+workspace.Ref)
	}
	return nil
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
func updateWorkspaceMirror(ctx context.Context, state *RootState, ref config.LabRef, source string) error {
	mirror := workspaceBareRepoPath(ref)
	partial := mirror + ".partial"
	bundle := strings.TrimSuffix(source, ".git") + ".bundle"
	labCopy := path.Join(LabWorkRoot, "taxiway-"+filepath.Base(source))
	labBundle := path.Join(LabWorkRoot, "taxiway-"+filepath.Base(bundle))
	lab := func(argv ...string) (string, error) { return runInWorkspaceLab(ctx, state, ref, argv...) }
	git := func(repo string, args ...string) error {
		_, err := lab(append([]string{"git", "-c", "safe.directory=" + repo, "--git-dir=" + repo}, args...)...)
		return err
	}

	// An interrupted run may have left its files.
	clean := func(ctx context.Context) error {
		_, labErr := runInWorkspaceLab(ctx, state, ref, "rm", "-rf", labBundle, labCopy, partial)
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
	// On Lima, the lab user's profile may print lines of its own.
	lines := strings.Split(answer, "\n")
	hasMirror := slices.Contains(lines, "taxiway-mirror=present")
	if !hasMirror && !slices.Contains(lines, "taxiway-mirror=absent") {
		return fmt.Errorf("unexpected answer from the lab about %s", mirror)
	}

	var commit string
	branch, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		if commit, err = runWorkspaceGit(ctx, filepath.Dir(source), source, "rev-parse", "--verify", "HEAD"); err != nil {
			return err
		}
	}
	setHead := setWorkspaceHead(strings.TrimSpace(branch), strings.TrimSpace(commit))

	refs, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "for-each-ref", "--count=1")
	if err != nil {
		return err
	}
	if refs == "" {
		// Git makes no bundle of an empty repository. An existing mirror stays as it is.
		if hasMirror {
			return nil
		}
		if err := git(mirror, "init", "--quiet", "--bare"); err != nil {
			return err
		}
		return git(mirror, setHead...)
	}

	// Searching for new deltas costs far more time than it saves in a local copy.
	// With the warning on, Git leaves out a ref whose name another one hides.
	if _, err := runWorkspaceGit(ctx, filepath.Dir(source), source, "-c", "pack.window=0", "-c", "core.warnAmbiguousRefs=false", "bundle", "create", "--quiet", bundle, "--all"); err != nil {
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
	if err := git(staged, setHead...); err != nil {
		return err
	}
	if !hasMirror {
		_, err := lab("sh", "-c", `[ ! -d "$2" ] || rmdir "$2"; [ ! -e "$2" ] && mv "$1" "$2"`, "sh", staged, mirror)
		return err
	}
	fetch := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--prune", staged, "+refs/*:refs/*"}
	if commit != "" {
		fetch = append(fetch, "HEAD")
	}
	if err := git(mirror, fetch...); err != nil {
		return err
	}
	return git(mirror, setHead...)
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
type labOutput struct{ strings.Builder }

func (o *labOutput) Write(p []byte) (int, error) {
	const limit = 16 << 20
	if o.Len()+len(p) > limit {
		return 0, fmt.Errorf("the lab printed more than %d bytes", limit)
	}
	return o.Builder.Write(p)
}

func runInWorkspaceLabCommand(ctx context.Context, state *RootState, ref config.LabRef, argv ...string) (string, error) {
	d, err := driverForRef(state, ref)
	if err != nil {
		return "", err
	}
	command := argv
	if argv[0] == "sh" { // Leave out the text of a script: the reason comes after it.
		command = append([]string{"script"}, argv[4:]...)
	}
	var stdout, stderr labOutput
	res, err := d.Exec(ctx, idName(ref.Lab), driver.ExecRequest{Workdir: "/lab", Argv: argv, Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return "", fmt.Errorf("%v: %w", command, err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%v: exit code %d\n%s", command, res.ExitCode, stderr.String())
	}
	return stdout.String(), nil
}

package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

func TestDestroyKeepsWhatIsNotALab(t *testing.T) {
	tmp := t.TempDir()
	labStateDir := filepath.Join(tmp, "shared")
	proxyDir := filepath.Join(tmp, "proxy")
	observabilityDir := filepath.Join(tmp, "observability")
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_PROXY_DIR", proxyDir)
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", observabilityDir)
	writeFakeDocker(t, "#!/bin/sh\nexit 0\n")
	write := func(parts ...string) string {
		path := filepath.Join(append([]string{labStateDir}, parts...)...)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
		return path
	}
	require.NoError(t, config.WriteLabRef(labStateDir, "demo", config.LabRef{Lab: "taxiway-demo", Orch: "codex", Driver: "docker"}))
	write("taxiway-demo", "git", "pushed")
	require.NoError(t, config.EnsureCreatedAt(labStateDir, "unfinished"))
	require.NoError(t, config.EnsureCreatedAt(labStateDir, "not a lab"))
	// Without its ref.json, nothing links the lab to the directory of a full name.
	require.NoError(t, config.EnsureCreatedAt(labStateDir, "lost"))
	pushed := write("taxiway-lost", "git", "pushed")
	foreignDate := write("api", "created_at")
	foreignRef := write("site", "ref.json")
	require.NoError(t, os.WriteFile(foreignRef, []byte("{}"), 0o644))
	require.NoError(t, config.EnsureCreatedAt(labStateDir, "site"))
	notes := write("notes", "todo.txt")
	file := write("report.pdf")
	nested := write("project", "demo", "ref.json")

	root, state, stdout, _ := buildObserveTestRoot(t, tmp)
	state.Flags.StateDir = labStateDir

	// Without --yes and without an answer, nothing is deleted.
	root.SetArgs([]string{"destroy"})
	require.NoError(t, root.Execute())
	require.Contains(t, stdout.String(), "Aborted.")
	require.NotContains(t, stdout.String(), "if it is then empty")
	require.DirExists(t, filepath.Join(labStateDir, "demo"))
	for _, text := range []string{"Labs to delete: taxiway-demo", labDeletionScope, filepath.Join(labStateDir, "demo") + "\n", filepath.Join(labStateDir, "taxiway-demo") + "\n",
		filepath.Join(labStateDir, "unfinished") + "\n", proxyDir, observabilityDir,
		"Kept in " + labStateDir + ", because Taxiway does not recognize them as a lab's: \"api\", \"not a lab\", \"notes\", \"project\", \"report.pdf\", \"site\", \"taxiway-lost\"\n",
	} {
		require.Contains(t, stdout.String(), text)
	}

	before, err := os.ReadDir(labStateDir)
	require.NoError(t, err)
	stdout.Reset()
	root.SetArgs([]string{"destroy", "--yes"})
	require.NoError(t, root.Execute())

	// Each entry is announced once, and what happens to it is what was said.
	_, list, found := strings.Cut(stdout.String(), "Directories to delete:\n")
	require.True(t, found)
	deleted, kept, found := strings.Cut(list, "Kept in ")
	require.True(t, found)
	kept, _, _ = strings.Cut(kept, "\n")
	for _, entry := range before {
		path := filepath.Join(labStateDir, entry.Name())
		_, err := os.Lstat(path)
		require.Equal(t, os.IsNotExist(err), strings.Contains(deleted, "  "+path+"\n"), entry.Name())
		require.Equal(t, err == nil, strings.Contains(kept, `"`+entry.Name()+`"`), entry.Name())
	}
	for _, lab := range []string{"demo", "taxiway-demo", "unfinished", "lost"} {
		require.NoDirExists(t, filepath.Join(labStateDir, lab))
	}
	for _, path := range []string{notes, file, nested, foreignDate, foreignRef, pushed} {
		require.FileExists(t, path)
	}
}

func removeLabState(stateDir, id string) error {
	dirs, err := config.LabStateDirs(stateDir, id)
	if err != nil {
		return err
	}
	return config.RemoveLabDirs(dirs)
}

// What happens after the list was shown changes nothing to what is deleted.
func TestDestroyKeepsWhatAppearedAfterTheList(t *testing.T) {
	dir := t.TempDir()
	write := func(parts ...string) string {
		path := filepath.Join(append([]string{dir}, parts...)...)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
		return path
	}
	require.NoError(t, config.WriteLabRef(dir, "demo", config.LabRef{Lab: "taxiway-demo", Orch: "codex", Driver: "docker"}))
	write("taxiway-demo", "git", "pushed")
	require.NoError(t, config.WriteLabRef(dir, "other", config.LabRef{Lab: "other", Orch: "codex", Driver: "docker"}))
	scope, err := planDestroy(dir, filepath.Join(t.TempDir(), "proxy"))
	require.NoError(t, err)
	inside := write("taxiway-demo", "recordings", "new.cast")
	beside := write("taxiway-other", "git", "pushed")
	var out bytes.Buffer

	require.NoError(t, scope.removeLabDirs(&out))

	require.NoDirExists(t, filepath.Join(dir, "demo"))
	require.NoDirExists(t, filepath.Join(dir, "other"))
	require.NoDirExists(t, filepath.Join(dir, "taxiway-demo", "git"))
	for _, path := range []string{inside, beside} {
		require.FileExists(t, path)
		require.Contains(t, out.String(), "when the directories were listed: "+filepath.Dir(path)[:len(dir)+len("/taxiway-")])
	}
	require.Contains(t, out.String(), filepath.Dir(inside)+"\n")
}

func TestRemovalKeepsADirectoryThatWasReplaced(t *testing.T) {
	for _, replaced := range []string{"demo", "taxiway-demo"} {
		t.Run(replaced, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, config.WriteLabRef(dir, "demo", config.LabRef{Lab: "taxiway-demo", Orch: "codex", Driver: "docker"}))
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "taxiway-demo", "git"), 0o755))
			dirs, err := config.LabStateDirs(dir, "demo")
			require.NoError(t, err)
			// The first directory still exists, so that its inode is not used again.
			require.NoError(t, os.Rename(filepath.Join(dir, replaced), filepath.Join(dir, "moved")))
			work := filepath.Join(dir, replaced, "git", "work")
			require.NoError(t, os.MkdirAll(filepath.Dir(work), 0o755))
			require.NoError(t, os.WriteFile(work, []byte("x"), 0o644))

			require.ErrorContains(t, config.RemoveLabDirs(dirs), "was replaced after it was listed")

			require.FileExists(t, work)
			require.DirExists(t, filepath.Join(dir, "moved"))
		})
	}
}

// With --state-dir on the directory that also holds the proxy and Langfuse.
func TestDestroyScopeDoesNotKeepWhatItDeletes(t *testing.T) {
	dir := t.TempDir()
	proxyDir := filepath.Join(dir, "proxy")
	require.NoError(t, os.MkdirAll(proxyDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "auth"), 0o755))

	scope, err := planDestroy(dir, proxyDir)

	require.NoError(t, err)
	require.Empty(t, scope.labDirs)
	require.Equal(t, []string{"auth"}, scope.kept)
	require.NoError(t, scope.removeLabDirs(io.Discard))
	require.DirExists(t, filepath.Join(dir, "auth"))

	for _, name := range []string{"demo", "copy"} {
		require.NoError(t, config.WriteLabRef(dir, name, config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}))
	}
	scope, err = planDestroy(dir, proxyDir)
	require.NoError(t, err)
	var labs bytes.Buffer
	scope.print(&labs)
	require.Contains(t, labs.String(), "Labs to delete: demo\n")

	inside := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(inside, "proxy"), 0o755))
	scope, err = planDestroy(inside, filepath.Join(inside, "proxy"))
	require.NoError(t, err)
	var stays bytes.Buffer
	scope.print(&stays)
	require.NotContains(t, stays.String(), "if it is then empty")

	empty := t.TempDir()
	scope, err = planDestroy(empty, proxyDir)
	require.NoError(t, err)
	var out bytes.Buffer
	scope.print(&out)
	require.Contains(t, out.String(), empty+", if it is then empty\n")
	require.NoError(t, scope.removeLabDirs(io.Discard))
	require.NoDirExists(t, empty)
}

// The identity of a lab goes last, so that the next command finds what is left.
func TestRemovalIsRetriedWhileFilesOfTheLabAreLeft(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete any file")
	}
	for _, command := range [][]string{{"destroy", "--yes"}, {"rm", "demo", "--yes"}} {
		for _, lab := range []string{"demo", "taxiway-demo"} {
			t.Run(command[0]+" "+lab, func(t *testing.T) {
				tmp := t.TempDir()
				labStateDir := filepath.Join(tmp, "labs")
				t.Setenv("TAXIWAY_CONTEXT", "dev")
				t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
				t.Setenv("TAXIWAY_PROXY_DIR", filepath.Join(tmp, "proxy"))
				t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
				writeFakeDocker(t, "#!/bin/sh\nexit 0\n")
				require.NoError(t, config.WriteLabRef(labStateDir, "demo", config.LabRef{Lab: lab, Orch: "codex", Driver: "docker"}))
				require.NoError(t, config.EnsureCreatedAt(labStateDir, "demo"))
				locked := filepath.Join(labStateDir, lab, "recordings", "locked")
				require.NoError(t, os.MkdirAll(locked, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(locked, "work"), []byte("x"), 0o644))
				require.NoError(t, os.Chmod(locked, 0o555))
				t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
				run := func() (string, error) {
					root, state, stdout, _ := buildObserveTestRoot(t, tmp)
					state.Flags.StateDir = labStateDir
					state.Driver = driver.NewDockerDriver(labStateDir)
					root.AddCommand(newRmCmd(state))
					root.SetArgs(command)
					err := root.Execute()
					return stdout.String(), err
				}

				for range 2 {
					out, err := run()
					require.ErrorContains(t, err, "recordings")
					require.NotContains(t, out, "Labs: removed")
					require.FileExists(t, filepath.Join(labStateDir, "demo", "ref.json"))
				}

				require.NoError(t, os.Chmod(locked, 0o755))
				_, err := run()
				require.NoError(t, err)
				require.NoDirExists(t, filepath.Join(labStateDir, "demo"))
				require.NoDirExists(t, filepath.Join(labStateDir, lab))
			})
		}
	}
}

func TestRmDeletesTheDirectoryOfTheFullName(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	id := idName("gastown")
	require.NoError(t, state.Driver.WriteLabRef(t.Context(), id, config.LabRef{Lab: "taxiway-gastown", Orch: "gastown", Driver: "mock"}))
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	for _, dir := range []string{"git", "recordings", "source"} {
		require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "taxiway-gastown", dir), 0o755))
	}
	// "record play" writes it.
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, "taxiway-gastown", recordPlayerPortFile), []byte("8000\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "taxiway-other"), 0o755))

	_, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes")

	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(stateDir, "taxiway-gastown"))
	require.DirExists(t, filepath.Join(stateDir, "taxiway-other"))
}

// ref.json has the short name, but the lab was created by the full one.
func TestRemovalFindsTheFullNameOfARenamedLab(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		kept bool
	}{
		"only Taxiway's files": {filepath.Join("git", "pushed"), false},
		"another file":         {"notes.txt", true},
		"another lab":          {"ref.json", true},
	} {
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}
			require.NoError(t, config.WriteLabRef(stateDir, "demo", ref))
			fullNameDir := filepath.Join(stateDir, "taxiway-demo")
			require.NoError(t, os.MkdirAll(filepath.Join(fullNameDir, "recordings"), 0o755))
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(fullNameDir, tc.file)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(fullNameDir, tc.file), []byte("x"), 0o644))

			require.Equal(t, !tc.kept, isLabStateDir(stateDir, "taxiway-demo", []config.LabRef{ref}))
			require.NoError(t, removeLabState(stateDir, "demo"))

			require.NoDirExists(t, filepath.Join(stateDir, "demo"))
			if tc.kept {
				require.FileExists(t, filepath.Join(fullNameDir, tc.file))
				require.DirExists(t, filepath.Join(fullNameDir, "recordings"))
			} else {
				require.NoDirExists(t, fullNameDir)
			}
		})
	}
}

// Lima relies on this order alone; Docker empties the shared directories before.
func TestRemoveLabStateDeletesTheIdentityLast(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete any file")
	}
	for _, lab := range []string{"demo", "taxiway-demo"} {
		t.Run(lab, func(t *testing.T) {
			stateDir := t.TempDir()
			require.NoError(t, config.WriteLabRef(stateDir, "demo", config.LabRef{Lab: lab, Orch: "codex", Driver: "lima"}))
			require.NoError(t, config.EnsureCreatedAt(stateDir, "demo"))
			locked := filepath.Join(stateDir, lab, "recordings", "locked")
			require.NoError(t, os.MkdirAll(locked, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(locked, "work"), []byte("x"), 0o644))
			require.NoError(t, os.Chmod(locked, 0o555))
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

			require.Error(t, removeLabState(stateDir, "demo"))
			require.FileExists(t, filepath.Join(stateDir, "demo", "ref.json"))
			require.FileExists(t, config.CreatedAtPath(stateDir, "demo"))

			require.NoError(t, os.Chmod(locked, 0o755))
			require.NoError(t, removeLabState(stateDir, "demo"))
			require.NoDirExists(t, filepath.Join(stateDir, "demo"))
			require.NoDirExists(t, filepath.Join(stateDir, lab))
		})
	}
}

func TestRmNamesTheFullNameDirectoryThatItKeeps(t *testing.T) {
	for _, lab := range []string{"gastown", "taxiway-gastown"} {
		for _, file := range []string{"", ".DS_Store"} {
			t.Run(lab+" "+file, func(t *testing.T) {
				root, state, _, stdout, stderr := buildAliasTestRoot(t)
				createAliasLab(t, state, "gastown")
				require.NoError(t, state.Driver.WriteLabRef(t.Context(), idName("gastown"), config.LabRef{Lab: lab, Orch: "gastown", Driver: "mock"}))
				dir := filepath.Join(config.StateDir(state.Flags.StateDir, state.RepoDir), "taxiway-gastown")
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "git"), 0o755))
				if file != "" {
					require.NoError(t, os.WriteFile(filepath.Join(dir, file), nil, 0o644))
				}

				_, errOut, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes")

				require.NoError(t, err)
				if file == "" {
					require.NoDirExists(t, dir)
					require.NotContains(t, errOut, "is kept")
				} else {
					require.FileExists(t, filepath.Join(dir, file))
					require.Contains(t, errOut, "Warning: "+dir+" is kept")
				}
			})
		}
	}
}

func TestRmKeepsForeignFilesNextToTheLab(t *testing.T) {
	stateDir := t.TempDir()
	require.NoError(t, config.WriteLabRef(stateDir, "demo", config.LabRef{Lab: "taxiway-demo", Orch: "codex", Driver: "docker"}))
	foreign := filepath.Join(stateDir, "taxiway-demo", "notes.txt")
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "taxiway-demo", "recordings"), 0o755))
	require.NoError(t, os.WriteFile(foreign, []byte("x"), 0o644))

	require.NoError(t, removeLabState(stateDir, "taxiway-demo"))

	require.FileExists(t, foreign)
	require.NoDirExists(t, filepath.Join(stateDir, "taxiway-demo", "recordings"))
	require.NoDirExists(t, filepath.Join(stateDir, "demo"))
}

func TestRemovalWithoutALabNameDeletesNothing(t *testing.T) {
	stateDir := t.TempDir()
	require.NoError(t, config.WriteLabRef(stateDir, "taxiway-", config.LabRef{Lab: "taxiway-", Orch: "codex", Driver: "docker"}))
	require.NoError(t, config.WriteLabRef(stateDir, "demo", config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}))

	require.ErrorContains(t, removeLabState(stateDir, "taxiway-"), "has no name")

	require.FileExists(t, filepath.Join(stateDir, "demo", "ref.json"))
	require.FileExists(t, filepath.Join(stateDir, "ref.json"))
}

func TestRemovalOfALinkedLabDirectoryKeepsItsTarget(t *testing.T) {
	stateDir, target := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(target, "work"), []byte("x"), 0o644))
	link := filepath.Join(stateDir, "demo")
	require.NoError(t, os.Symlink(target, link))

	require.NoError(t, removeLabState(stateDir, "demo"))

	require.FileExists(t, filepath.Join(target, "work"))
	_, err := os.Lstat(link)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestRmSaysWhatItDeletesBeforeAsking(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	id := createAliasLab(t, state, "gastown")

	out, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown")

	require.NoError(t, err)
	require.Contains(t, out, labDeletionScope+"\nDelete lab \"gastown\"? [y/N]")
	require.Contains(t, labDeletionScope, "the lab's Langfuse project")
	require.Contains(t, out, "Aborted.")
	exists, err := mock.Exists(t.Context(), id)
	require.NoError(t, err)
	require.True(t, exists)
}

func TestRmDryRunNamesTheRepositoryAndTheRecordings(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")

	out, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes", "--dry-run")

	require.NoError(t, err)
	require.Contains(t, out, "Deleting the lab's local repository and recordings")
}

func TestResetSaysWhatItDeletes(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")

	_, _, err := execAlias(t, root, stdout, stderr, "reset", "gastown")
	require.ErrorContains(t, err, "requires --yes")
	require.ErrorContains(t, err, "everything in /lab/work, uncommitted and unpushed work included")
	require.Empty(t, mock.ExecLog)

	out, _, err := execAlias(t, root, stdout, stderr, "reset", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "everything in /lab/work, uncommitted and unpushed work included")
}

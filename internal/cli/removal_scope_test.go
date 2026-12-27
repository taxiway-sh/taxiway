package cli

import (
	"bytes"
	"fmt"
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
	require.NoError(t, config.EnsureCreatedAt(labStateDir, "lost"))
	// No ref.json of a lab speaks for these, or the directory holds something else.
	lost := write("taxiway-lost", "git", "pushed")
	pushed := write("taxiway-earlier", "git", "pushed")
	mixed := write("taxiway-unfinished", "notes.txt")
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
		"Kept in " + labStateDir + ", because Taxiway does not recognize them as a lab's: \"api\", \"not a lab\", \"notes\", \"project\", \"report.pdf\", \"site\", \"taxiway-earlier\", \"taxiway-lost\", \"taxiway-unfinished\"\n",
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
	require.Contains(t, list, "Containers and volumes to delete: those of each lab's gateway, with its database, of the proxy, and of Langfuse, with its data\n")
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
	for _, path := range []string{notes, file, nested, foreignDate, foreignRef, lost, pushed, mixed} {
		require.FileExists(t, path)
	}
}

// A renamed or copied lab directory, or another lab's own, says nothing about the
// directory whose name it records.
func TestOnlyALabsOwnRefSpeaksForItsDirectories(t *testing.T) {
	tmp := t.TempDir()
	labStateDir := filepath.Join(tmp, "labs")
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_PROXY_DIR", filepath.Join(tmp, "proxy"))
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
	writeFakeDocker(t, "#!/bin/sh\nexit 0\n")
	for dir, lab := range map[string]string{"demo-old": "demo", "web-old": "taxiway-web", "api": "taxiway-api", "taxiway-api": "taxiway-api"} {
		path := filepath.Join(labStateDir, dir)
		require.NoError(t, os.MkdirAll(path, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(path, "ref.json"), []byte(`{"version":5,"lab":"`+lab+`","orch":"codex","driver":"docker"}`), 0o644))
	}
	var kept []string
	for _, name := range []string{"demo/notes.txt", "demo/gateway/env", "demo-old/ref.json", "taxiway-web/git/pushed", "web-old/ref.json", "taxiway-api/ref.json", "taxiway-api/git/pushed"} {
		path := filepath.Join(labStateDir, name)
		kept = append(kept, path)
		if filepath.Base(path) != "ref.json" {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
		}
	}
	dirs, err := config.LabStateDirs(labStateDir, "api")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(labStateDir, "api")}, dirs)
	root, state, stdout, _ := buildObserveTestRoot(t, tmp)
	state.Flags.StateDir = labStateDir

	root.SetArgs([]string{"destroy", "--yes"})
	require.NoError(t, root.Execute())

	for _, path := range kept {
		require.FileExists(t, path)
	}
	require.NoDirExists(t, filepath.Join(labStateDir, "api"))
	require.Contains(t, stdout.String(), "Labs to delete: taxiway-api, demo, taxiway-web\n  "+labDeletionScope+"\n  Except for demo: ")
	require.Contains(t, stdout.String(), `"demo", "demo-old", "taxiway-api", "taxiway-web", "web-old"`)
}

// Deleting the lab does not need its directory, but removing its gateway does.
func TestDestroyNamesTheGatewayOfARenamedLab(t *testing.T) {
	const project = "taxiway-dev-a1b2c3d4-demo-gateway"
	for _, original := range []bool{false, true} {
		t.Run(fmt.Sprintf("original=%t", original), func(t *testing.T) {
			tmp := t.TempDir()
			labStateDir := filepath.Join(tmp, "labs")
			t.Setenv("TAXIWAY_CONTEXT", "dev")
			t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
			t.Setenv("TAXIWAY_PROXY_DIR", filepath.Join(tmp, "proxy"))
			t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
			log := filepath.Join(tmp, "docker.log")
			writeFakeDocker(t, "#!/bin/sh\necho \"$*\" >> '"+log+"'\ncase \"$*\" in \"ps -a\"*project="+project+"*) echo gateway-1; echo database-1 ;; esac\n")
			ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}
			require.NoError(t, config.WriteLabRef(labStateDir, "demo-old", ref))
			// WriteLabRef names the directory after its id, not after the lab.
			require.FileExists(t, filepath.Join(labStateDir, "demo-old", "ref.json"))
			if original {
				require.NoError(t, config.WriteLabRef(labStateDir, "demo", ref))
			}
			destroy := func() (string, error) {
				root, state, stdout, _ := buildObserveTestRoot(t, tmp)
				state.Flags.StateDir = labStateDir
				root.SetArgs([]string{"destroy", "--yes"})
				err := root.Execute()
				return stdout.String(), err
			}

			out, err := destroy()

			calls, readErr := os.ReadFile(log)
			require.NoError(t, readErr)
			require.Equal(t, 1, strings.Count(string(calls), "rm -f "+idName("demo")+"\n"))
			require.Contains(t, out, "Labs to delete: demo\n")
			require.Contains(t, out, `Kept in `+labStateDir+`, because Taxiway does not recognize them as a lab's: "demo-old"`)
			require.Contains(t, out, "Observability: removed")
			require.FileExists(t, filepath.Join(labStateDir, "demo-old", "ref.json"))
			require.NoDirExists(t, filepath.Join(labStateDir, "demo"))
			if original {
				require.NoError(t, err)
				require.Contains(t, out, labDeletionScope)
				require.NotContains(t, out, "has another name")
				return
			}
			require.NotContains(t, out, labDeletionScope)
			require.Contains(t, out, "Except for demo: its state directory has another name. It is kept, and so is the lab's gateway. Only the container or VM is deleted, with the workspace and its unpushed work.\n")
			require.ErrorContains(t, err, "gateway-1, database-1")
			require.ErrorContains(t, err, "docker compose -p "+project+" down -v")

			// Once the gateway is removed, the directory alone is no failure.
			writeFakeDocker(t, "#!/bin/sh\nexit 0\n")
			_, err = destroy()
			require.NoError(t, err)
		})
	}
}

// The driver gets both directories: on native Linux it alone can empty them.
func TestDestroyGivesTheDriverBothDirectoriesOfALab(t *testing.T) {
	dir := t.TempDir()
	for _, lab := range []string{"taxiway-demo", "other"} {
		require.NoError(t, config.WriteLabRef(dir, lab, config.LabRef{Lab: lab, Orch: "codex", Driver: "docker"}))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "taxiway-demo", "git"), 0o755))

	scope, err := planDestroy(dir)

	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(dir, "demo"), filepath.Join(dir, "taxiway-demo")}, scope.labDirsOf("taxiway-demo"))
	require.Equal(t, []string{filepath.Join(dir, "other")}, scope.labDirsOf("other"))
}

func removeLabState(stateDir, id string) error {
	dirs, err := config.LabStateDirs(stateDir, id)
	if err != nil {
		return err
	}
	return config.RemoveLabDirs(dirs)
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
	require.NoError(t, scope.removeLabDirs())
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
	require.NoError(t, scope.removeLabDirs())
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

// v0.4.0 created labs by their full name, and its rm left the repository and the
// recordings under it. A new lab of the short name must not take them along.
func TestRmDeletesTheDirectoryOfTheFullNameOnlyWhenTheRefRecordsIt(t *testing.T) {
	for _, recorded := range []string{"gastown", "taxiway-gastown"} {
		t.Run(recorded, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			createAliasLab(t, state, "gastown")
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			require.NoError(t, state.Driver.WriteLabRef(t.Context(), idName("gastown"), config.LabRef{Lab: recorded, Orch: "gastown", Driver: "mock"}))
			full := filepath.Join(stateDir, "taxiway-gastown")
			files := []string{filepath.Join(full, "git", "pushed"), filepath.Join(full, "recordings", "one.cast")}
			for _, file := range files {
				require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
				require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
			}

			plan, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--dry-run")
			require.NoError(t, err)
			require.Equal(t, recorded == "gastown", strings.Contains(plan, "Warning: "+full+" is kept"))
			state.Flags.DryRun = false
			state.Driver = mock

			out, errOut, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes")

			require.NoError(t, err)
			for _, file := range files {
				if recorded == "gastown" {
					require.FileExists(t, file)
				}
			}
			require.NoDirExists(t, filepath.Join(stateDir, "gastown"))
			require.Contains(t, out, "Directories to delete:\n  "+filepath.Join(stateDir, "gastown")+"\n")
			if recorded == "taxiway-gastown" {
				require.Contains(t, out, "  "+full+"\n")
				require.NoDirExists(t, full)
				require.NotContains(t, errOut, "is kept")
				return
			}
			require.NotContains(t, out, full)
			require.Contains(t, errOut, "Warning: "+full+" is kept")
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
	require.Contains(t, out, labDeletionScope+"\nDirectories to delete:\n  "+filepath.Join(config.StateDir(state.Flags.StateDir, state.RepoDir), "gastown")+"\nDelete lab \"gastown\"? [y/N]")
	require.Contains(t, labDeletionScope, "the lab's gateway with its database, and its Langfuse project")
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
	require.Contains(t, out, "with its local repository and recordings\n  "+filepath.Join(config.StateDir(state.Flags.StateDir, state.RepoDir), "gastown")+"\n")
}

// Without a name, the gateway of the lab was looked for in <state>/gateway, which
// is the directory of a lab named "gateway".
func TestRemovalRefusesADamagedLabName(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", "../gateway", "taxiway-"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			demo := createAliasLab(t, state, "demo")
			other := createAliasLab(t, state, "gateway")
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			ref := config.LabRef{Lab: name, Orch: "codex", Driver: "mock"}
			require.NoError(t, config.WriteLabRef(stateDir, "demo", ref))
			var files []string
			for _, lab := range []string{"demo", "gateway"} {
				pushed := filepath.Join(stateDir, lab, "git", "pushed")
				require.NoError(t, os.MkdirAll(filepath.Dir(pushed), 0o755))
				require.NoError(t, os.WriteFile(pushed, []byte("x"), 0o644))
				files = append(files, pushed, filepath.Join(stateDir, lab, "ref.json"))
			}

			for _, args := range [][]string{{"rm", "demo", "--yes", "--dry-run"}, {"rm", "demo", "--yes"}} {
				_, _, err := execAlias(t, root, stdout, stderr, args...)
				require.ErrorContains(t, err, "the lab name in "+filepath.Join(stateDir, "demo", "ref.json")+" is missing or not valid")
				state.Flags.DryRun = false
				state.Driver = mock
			}
			scope, err := planDestroy(stateDir)
			require.NoError(t, err)
			require.Len(t, scope.labs, 1)
			require.Equal(t, "gateway", scope.labs[0].Lab)
			require.Empty(t, scope.renamed)
			require.Len(t, scope.labDirs, 1)
			require.Contains(t, scope.kept, "demo")

			for _, file := range files {
				require.FileExists(t, file)
			}
			for _, id := range []string{demo, other} {
				exists, err := mock.Exists(t.Context(), id)
				require.NoError(t, err)
				require.True(t, exists)
			}

			// With the name that the error gives, the lab can be removed.
			ref.Lab = "demo"
			require.NoError(t, config.WriteLabRef(stateDir, "demo", ref))
			_, _, err = execAlias(t, root, stdout, stderr, "rm", "demo", "--yes")
			require.NoError(t, err)
			require.NoDirExists(t, filepath.Join(stateDir, "demo"))
			for _, file := range files[2:] {
				require.FileExists(t, file)
			}
		})
	}
}

// v0.4.0 accepted "taxiway-help", whose directory has a reserved name.
func TestDestroyListsALabWhoseDirectoryHasAReservedName(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, config.WriteLabRef(dir, "help", config.LabRef{Lab: "taxiway-help", Orch: "codex", Driver: "docker"}))

	scope, err := planDestroy(dir)

	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(dir, "help")}, scope.labDirs)
	require.Empty(t, scope.kept)
}

func TestDestroySaysWhatStaysOfALabWithoutItsRef(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, config.EnsureCreatedAt(dir, "lost"))

	scope, err := planDestroy(dir)

	require.NoError(t, err)
	var out bytes.Buffer
	scope.print(&out)
	require.Contains(t, out.String(), "Labs to delete: none\n  Except for lost: it has lost its ref.json.")
	require.NotContains(t, out.String(), labDeletionScope)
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

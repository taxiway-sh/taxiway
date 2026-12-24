package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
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
	require.DirExists(t, filepath.Join(labStateDir, "demo"))
	for _, text := range []string{"Labs to delete: taxiway-demo", labDeletionScope, filepath.Join(labStateDir, "demo") + "\n", filepath.Join(labStateDir, "taxiway-demo") + "\n",
		filepath.Join(labStateDir, "unfinished") + "\n", proxyDir, observabilityDir,
		"Kept in " + labStateDir + ", because they are not labs: api, notes, project, report.pdf, site\n",
	} {
		require.Contains(t, stdout.String(), text)
	}

	root.SetArgs([]string{"destroy", "--yes"})
	require.NoError(t, root.Execute())

	for _, lab := range []string{"demo", "taxiway-demo", "unfinished"} {
		require.NoDirExists(t, filepath.Join(labStateDir, lab))
	}
	for _, path := range []string{notes, file, nested, foreignDate, foreignRef} {
		require.FileExists(t, path)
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
	require.NoError(t, scope.removeLabDirs())
	require.DirExists(t, filepath.Join(dir, "auth"))
}

func TestRmDeletesTheDirectoryOfTheFullName(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	id := idName("gastown")
	require.NoError(t, state.Driver.WriteLabRef(t.Context(), id, config.LabRef{Lab: "taxiway-gastown", Orch: "gastown", Driver: "mock"}))
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "taxiway-gastown", "recordings"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "taxiway-other"), 0o755))

	_, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes")

	require.NoError(t, err)
	require.NoDirExists(t, filepath.Join(stateDir, "taxiway-gastown"))
	require.DirExists(t, filepath.Join(stateDir, "taxiway-other"))
}

func TestRmSaysWhatItDeletesBeforeAsking(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	id := createAliasLab(t, state, "gastown")

	out, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown")

	require.NoError(t, err)
	require.Contains(t, out, labDeletionScope+"\nDelete lab \"gastown\"? [y/N]")
	require.Contains(t, out, "Aborted.")
	exists, err := mock.Exists(t.Context(), id)
	require.NoError(t, err)
	require.True(t, exists)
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

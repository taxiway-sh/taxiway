package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/taxiway-sh/taxiway/internal/config"
)

func TestLangfuseFastHashMatchesLangfuseAlgorithm(t *testing.T) {
	hash := langfuseFastHash("sk-lf-test-secret", "langfuse-salt")

	assert.Equal(t, "ccd10c011cb521e143e47281d1c86daceb4b2dbc0afa19cb0005fb4eb5b0fd3f", hash)
}

func TestLangfuseDisplaySecretKeyMasksSecret(t *testing.T) {
	assert.Equal(t, "sk-lf-...cdef", langfuseDisplaySecretKey("sk-lf-1234567890abcdef"))
}

func TestLangfuseProjectSQLCreatesProjectAndProjectKey(t *testing.T) {
	sql, err := langfuseProjectProvisionSQL(langfuseProjectProvision{
		OrgID:           "org-1",
		ProjectID:       "project-1",
		ProjectName:     "test-codex",
		APIKeyID:        "api-key-1",
		PublicKey:       "pk-lf-lab",
		HashedSecretKey: "$2a$11$hash",
		FastHash:        "fast-hash",
		DisplaySecret:   "sk-lf-...abcd",
	})

	require.NoError(t, err)
	assert.Contains(t, sql, `insert into projects (id, org_id, name, metadata)`)
	assert.Contains(t, sql, `'project-1', 'org-1', 'test-codex', '{"taxiway_lab":"test-codex"}'::jsonb`)
	assert.Contains(t, sql, `insert into api_keys`)
	assert.Contains(t, sql, `'api-key-1',`)
	assert.Contains(t, sql, `'pk-lf-lab',`)
	assert.Contains(t, sql, `'$2a$11$hash',`)
	assert.Contains(t, sql, `'fast-hash',`)
	assert.Contains(t, sql, `'sk-lf-...abcd',`)
	assert.Contains(t, sql, `on conflict (public_key) do update`)
}

func TestLangfuseProjectSQLRejectsMissingRequiredValues(t *testing.T) {
	_, err := langfuseProjectProvisionSQL(langfuseProjectProvision{
		OrgID:       "org-1",
		ProjectName: "test-codex",
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "project id")
}

// rm needs the exact ID: a warning of psql must not be stored in its place.
func TestLangfuseProvisioningReadsTheIDWithoutWarnings(t *testing.T) {
	writeFakeDocker(t, `#!/bin/sh
while read -r _; do :; done
echo "WARNING: collation version mismatch" >&2
echo project-1
`)

	projectID, err := runLangfuseProjectProvisionSQL(observabilityRuntime{}, "select 1;")

	require.NoError(t, err)
	require.Equal(t, "project-1", projectID)
}

func TestLangfuseProjectLookupNeedsEveryProof(t *testing.T) {
	sql, err := langfuseProjectLookupSQL("taxiway-demo", "project-1", "pk-lf-lab")

	require.NoError(t, err)
	names := `coalesce(metadata->>'taxiway_lab' in ('taxiway-demo', 'demo', 'taxiway-demo'), false)`
	assert.Contains(t, sql, `json_build_object('id', id, 'name', name, 'owned', id = 'project-1' and `+names+` and not exists (`)
	assert.Contains(t, sql, `api_keys.project_id = projects.id and api_keys.public_key <> 'pk-lf-lab' and api_keys.note like 'Taxiway lab %'`)
	assert.Contains(t, sql, `where id = 'project-1' or `+names)
	assert.Equal(t, "delete from projects where id = 'project-1';\n", langfuseProjectRemovalSQL("project-1"))
}

func TestLangfuseClickHouseRemovalSQLDeletesKnownProjectTables(t *testing.T) {
	sql, err := langfuseClickHouseProjectRemovalSQL([]string{"project-1", "project-2"})

	require.NoError(t, err)
	assert.Contains(t, sql, `ALTER TABLE traces DELETE WHERE project_id IN ('project-1', 'project-2')`)
	assert.Contains(t, sql, `ALTER TABLE observations DELETE WHERE project_id IN ('project-1', 'project-2')`)
	assert.Contains(t, sql, `ALTER TABLE project_environments DELETE WHERE project_id IN ('project-1', 'project-2')`)
	assert.NotContains(t, sql, `analytics_traces`)
}

// ClickHouse fails once: the second removal must still find the traces.
func TestLabTracesAreDeletedByTheNextRemovalAfterAFailure(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
	t.Setenv("FAKE_DIR", tmp)
	// Shell builtins only: the fake is alone in PATH.
	writeFakeDocker(t, `#!/bin/sh
case "$*" in
  inspect*) echo running ;;
  *psql*)
    sql=
    while IFS= read -r line; do sql="$sql$line"; done
    case "$sql" in
      *"delete from projects"*) : > "$FAKE_DIR/project-deleted" ;;
      *) [ -e "$FAKE_DIR/project-deleted" ] || echo '{"id": "project-1", "name": "demo", "owned": true}' ;;
    esac ;;
  *clickhouse-client*)
    while read -r _; do :; done
    [ -e "$FAKE_DIR/clickhouse-up" ] || exit 1
    : > "$FAKE_DIR/traces-deleted" ;;
esac
`)
	state := &RootState{RepoDir: tmp}
	require.NoError(t, writeEnvValues(observabilityEnvPath(state), map[string]string{"LANGFUSE_SALT": "salt"}))
	ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}
	stateDir := filepath.Join(tmp, "labs")
	require.NoError(t, writeLabGatewayEnv(stateDir, ref, map[string]string{labLangfuseProjectIDEnv: "project-1"}))

	require.ErrorContains(t, removeLabLangfuseProject(state, stateDir, ref), "ClickHouse")
	require.NoFileExists(t, filepath.Join(tmp, "project-deleted"))

	require.NoError(t, os.WriteFile(filepath.Join(tmp, "clickhouse-up"), nil, 0o644))
	require.NoError(t, removeLabLangfuseProject(state, stateDir, ref))
	require.FileExists(t, filepath.Join(tmp, "traces-deleted"))
	require.FileExists(t, filepath.Join(tmp, "project-deleted"))
}

func TestLabWithoutTracesNeedsNoLangfuse(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
	writeFakeDocker(t, "#!/bin/sh\nexit 1\n")
	state := &RootState{RepoDir: tmp}
	ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}

	require.NoError(t, removeLabLangfuseProject(state, tmp, ref), "never installed")

	require.NoError(t, writeEnvValues(observabilityEnvPath(state), map[string]string{"LANGFUSE_SALT": "salt"}))
	warnings := captureProxyNetworkWarnings(t, func() {
		require.NoError(t, removeLabLangfuseProject(state, tmp, ref), "stopped")
	})
	require.Contains(t, warnings, "Langfuse is not running")
}

// The query tells which project is the lab's own; every other one stays.
func TestRmKeepsALangfuseProjectThatIsNotProvedToBeTheLabs(t *testing.T) {
	for _, tc := range []struct {
		name, answer    string
		deleted, warned string
	}{
		{"own", `{"id": "project-1", "name": "demo", "owned": true}`, "project-1", ""},
		{"another lab's, or shared", `{"id": "project-1", "name": "it's \"beta\"", "owned": false}`, "", `Langfuse project "it's \"beta\"" (ID project-1) is kept`},
		{"own, and one that only has the lab's name", `{"id": "project-1", "name": "demo", "owned": true}` + "\n" + `{"id": "project-2", "name": "old", "owned": false}`, "project-1", `Langfuse project "old" (ID project-2) is kept`},
		{"none", "", "", "no Langfuse project was found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TAXIWAY_CONTEXT", "dev")
			t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
			t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
			t.Setenv("FAKE_DIR", tmp)
			t.Setenv("ANSWER", tc.answer)
			writeFakeDocker(t, `#!/bin/sh
sql=
while IFS= read -r line; do sql="$sql$line"; done
case "$*$sql" in
  *psql*"delete from projects"*|*clickhouse-client*) printf '%s\n' "$sql" >> "$FAKE_DIR/deletions" ;;
  *psql*) echo "WARNING: collation version mismatch" >&2; printf '%s\n' "$ANSWER" ;;
esac
`)
			state := &RootState{RepoDir: tmp}
			ref := config.LabRef{Lab: "taxiway-demo", Orch: "codex", Driver: "docker"}
			require.NoError(t, writeLabGatewayEnv(tmp, ref, map[string]string{labLangfuseProjectIDEnv: "project-1"}))

			warnings := captureProxyNetworkWarnings(t, func() {
				require.NoError(t, removeLabLangfuseProject(state, tmp, ref))
			})

			deletions, err := os.ReadFile(filepath.Join(tmp, "deletions"))
			if tc.deleted == "" {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.NoError(t, err)
				require.Contains(t, string(deletions), "delete from projects where id = '"+tc.deleted+"'")
				require.Contains(t, string(deletions), "ALTER TABLE traces DELETE WHERE project_id IN ('"+tc.deleted+"')")
				require.NotContains(t, string(deletions), "project-2")
			}
			if tc.warned == "" {
				require.Empty(t, warnings)
			} else {
				require.Contains(t, warnings, tc.warned)
			}
		})
	}
}

// Postgres runs, but Langfuse has not created its tables yet.
func TestRmNeedsNoReadyLangfuseForALabWithoutAProject(t *testing.T) {
	for _, hasProject := range []bool{false, true} {
		t.Run(fmt.Sprintf("project keys %v", hasProject), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			tmp := t.TempDir()
			t.Setenv("TAXIWAY_CONTEXT", "dev")
			t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
			t.Setenv("TAXIWAY_OBSERVABILITY_DIR", filepath.Join(tmp, "observability"))
			t.Setenv("FAKE_DIR", tmp)
			writeFakeDocker(t, `#!/bin/sh
case "$*" in
  inspect*) echo running ;;
  *psql*) : > "$FAKE_DIR/searched"; echo 'relation "projects" does not exist' >&2; exit 3 ;;
esac
`)
			id := createAliasLab(t, state, "gastown")
			require.NoError(t, writeEnvValues(observabilityEnvPath(state), map[string]string{"LANGFUSE_SALT": "salt"}))
			if hasProject {
				stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
				ref, _, err := config.ReadLabRef(stateDir, id)
				require.NoError(t, err)
				require.NoError(t, writeLabGatewayEnv(stateDir, ref, map[string]string{labLangfuseProjectIDEnv: "project-1"}))
				require.Error(t, removeLabLangfuseProject(state, stateDir, ref))
				return
			}

			out, _, err := execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes", "--dry-run")
			require.NoError(t, err)
			require.NotContains(t, out, "Langfuse project")
			require.Contains(t, out, "Deleting the lab's directories, with its local repository and recordings")
			require.NoFileExists(t, filepath.Join(tmp, "searched"))

			state.Driver = mock // the dry run left its wrapper
			_, _, err = execAlias(t, root, stdout, stderr, "rm", "gastown", "--yes", "--dry-run=false")
			require.NoError(t, err)
			require.FileExists(t, filepath.Join(tmp, "searched"), "rm looks for traces without the gateway's files")
			exists, err := mock.Exists(t.Context(), id)
			require.NoError(t, err)
			require.False(t, exists)
		})
	}
}

func TestLangfuseProjectLookupSQLRejectsMissingLabName(t *testing.T) {
	_, err := langfuseProjectLookupSQL("", "project-1", "pk-lf-lab")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "lab name")
}

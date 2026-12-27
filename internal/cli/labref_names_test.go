package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
	"github.com/taxiway-sh/taxiway/internal/recording"
)

func createNamedLab(t *testing.T, state *RootState, lab string) string {
	t.Helper()
	id := idName(lab)
	require.NoError(t, state.Driver.Create(context.Background(), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(context.Background(), id, config.LabRef{Lab: lab, Orch: "codex", Driver: "mock"}))
	return id
}

func TestNewLabNameMustNotClash(t *testing.T) {
	for _, command := range []string{"up", "prepare", "create"} {
		for name, message := range map[string]string{
			"My-Lab":       `lab "my_lab" would share its gateway`,
			"my-lab":       `lab "my_lab" would share its gateway`,
			"proxy":        "reserved for the Taxiway proxy",
			"taxiway-demo": `use "demo"`,
			"my--lab":      "single dashes or underscores",
		} {
			t.Run(command+" "+name, func(t *testing.T) {
				root, state, _, stdout, stderr := buildAliasTestRoot(t)
				root.AddCommand(newPrepareCmd(state))
				createNamedLab(t, state, "my_lab")

				_, _, err := execAlias(t, root, stdout, stderr, command, name, "--type", "codex")

				require.ErrorContains(t, err, message)
				exists, err := state.Driver.Exists(context.Background(), idName(name))
				require.NoError(t, err)
				require.False(t, exists)
			})
		}
	}
}

func TestExistingLabsKeepTheirNames(t *testing.T) {
	for _, name := range []string{"proxy", "my--lab", "lab_", "taxiway-demo"} {
		t.Run(name, func(t *testing.T) {
			root, state, _, stdout, stderr := buildAliasTestRoot(t)
			id := createNamedLab(t, state, name)
			createNamedLab(t, state, "other")

			ref, err := labRefToCreate(context.Background(), state, name, "codex")
			require.NoError(t, err)
			require.Equal(t, name, ref.Lab)

			_, _, err = execAlias(t, root, stdout, stderr, "rm", "--yes", name)
			require.NoError(t, err)
			exists, err := state.Driver.Exists(context.Background(), id)
			require.NoError(t, err)
			require.False(t, exists)
		})
	}
}

func TestDamagedLabDoesNotBlockTheOthers(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createNamedLab(t, state, "good")
	id := createNamedLab(t, state, "damaged")
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, config.LabDirOf(id), "ref.json"), []byte("{"), 0o644))

	_, err := labRefToCreate(context.Background(), state, "new", "codex")
	require.NoError(t, err)
	_, err = labRefToCreate(context.Background(), state, "Damaged", "codex")
	// Where file names ignore case, reading the damaged ref.json fails first.
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "damaged")
	_, _, err = execAlias(t, root, stdout, stderr, "rm", "--yes", "good")
	require.NoError(t, err)
}

func TestExistingLabIsFoundByItsPrefixedName(t *testing.T) {
	_, state, _, _, _ := buildAliasTestRoot(t)
	createNamedLab(t, state, "demo")

	ref, err := labRefToCreate(context.Background(), state, "taxiway-demo", "codex")

	require.NoError(t, err)
	require.Equal(t, "demo", ref.Lab)
}

func TestLabThatLostItsRefStillClashes(t *testing.T) {
	_, state, _, _, _ := buildAliasTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	require.NoError(t, config.EnsureCreatedAt(stateDir, "my_lab"))

	_, err := labRefToCreate(context.Background(), state, "my-lab", "codex")

	require.ErrorContains(t, err, `lab "my_lab" would share its gateway`)
}

func writeLabFile(t *testing.T, state *RootState, parts ...string) {
	t.Helper()
	path := filepath.Join(append([]string{config.StateDir(state.Flags.StateDir, state.RepoDir)}, parts...)...)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
}

// mountLab makes the lab answer that it mounts the directories of name.
func mountLab(state *RootState, id, name string) {
	mock := state.Driver.(*driver.MockDriver)
	mock.RecordingsDirs = map[string]string{id: filepath.Join(config.StateDir(state.Flags.StateDir, state.RepoDir), name, "recordings")}
}

// The mount tells the name at creation; the files on the host do not.
func TestRenamedLabGetsTheNameOfItsMounts(t *testing.T) {
	demo, prefixed := []string{"demo", "git", "pushed"}, []string{"taxiway-demo", "git", "pushed"}
	for _, tc := range []struct {
		name, recorded, mounted string
		files                   [][]string
		want                    string
	}{
		{"no files", "taxiway-demo", "demo", nil, "demo"},
		{"files under both names", "taxiway-demo", "demo", [][]string{demo, prefixed}, "demo"},
		{"repository under the recorded name only", "taxiway-demo", "demo", [][]string{prefixed}, "demo"},
		{"created with the prefix", "taxiway-demo", "taxiway-demo", [][]string{demo}, "taxiway-demo"},
		{"created with the prefix, then renamed", "demo", "taxiway-demo", nil, "taxiway-demo"},
		{"no answer", "taxiway-demo", "", [][]string{demo}, "taxiway-demo"},
		{"mount of another lab", "taxiway-demo", "other", nil, "taxiway-demo"},
	} {
		for _, typed := range []string{"demo", "taxiway-demo"} {
			t.Run(tc.name+", up "+typed, func(t *testing.T) {
				_, state, _, _, _ := buildAliasTestRoot(t)
				id := createNamedLab(t, state, tc.recorded)
				if tc.mounted != "" {
					mountLab(state, id, tc.mounted)
				}
				stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
				for _, dir := range []string{"demo", "taxiway-demo"} {
					require.NoError(t, os.MkdirAll(filepath.Join(stateDir, dir, "recordings"), 0o755))
				}
				for _, file := range tc.files {
					writeLabFile(t, state, file...)
				}

				ref, err := labRefToCreate(context.Background(), state, typed, "codex")

				require.NoError(t, err)
				require.Equal(t, tc.want, ref.Lab)
			})
		}
	}
}

func TestNewNameMustNotClashWithTheFirstNameOfARenamedLab(t *testing.T) {
	_, state, _, _, _ := buildAliasTestRoot(t)
	id := createNamedLab(t, state, "my_lab")
	require.NoError(t, state.Driver.WriteLabRef(context.Background(), id, config.LabRef{Lab: "taxiway-my_lab", Orch: "codex", Driver: "mock"}))

	_, err := labRefToCreate(context.Background(), state, "my-lab", "codex")

	require.ErrorContains(t, err, `lab "my_lab" would share its gateway`)
}

// Without a repository, a setting or a profile, nothing else writes ref.json.
func TestRestoredNameIsTheOneThatRmUses(t *testing.T) {
	for _, command := range [][]string{
		{"up", "demo", "--type", "gastown", "--prepare-only"},
		{"prepare", "taxiway-demo", "--type", "gastown"},
		{"create", "demo", "--type", "gastown"},
	} {
		t.Run(command[0], func(t *testing.T) {
			root, state, _, stdout, stderr := buildUpTestRoot(t)
			ctx := context.Background()
			id := idName("demo")
			require.NoError(t, state.Driver.Create(ctx, id, driver.CreateOptions{}))
			require.NoError(t, state.Driver.WriteLabRef(ctx, id, config.LabRef{Lab: "taxiway-demo", Orch: "gastown", Driver: "mock"}))
			mountLab(state, id, "demo")

			_, _, err := execUpRoot(t, root, stdout, stderr, command...)
			require.NoError(t, err)

			stored, ok, err := state.Driver.ReadLabRef(ctx, id)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, "demo", stored.Lab)
			require.Equal(t, "gastown", stored.Orch)

			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			require.NoError(t, phases.Mark(stateDir, id, phases.PhaseGateway))
			var stopped string
			previous := stopLabLiteLLMSidecarForRm
			t.Cleanup(func() { stopLabLiteLLMSidecarForRm = previous })
			stopLabLiteLLMSidecarForRm = func(_ context.Context, _ *RootState, ref config.LabRef) error {
				stopped = ref.Lab
				return nil
			}
			_, _, err = execUpRoot(t, root, stdout, stderr, "rm", "demo", "--yes")
			require.NoError(t, err)
			require.Equal(t, "demo", stopped)
		})
	}
}

func TestRecordingsAreFoundByThePrefixedName(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	root.AddCommand(newRecordCmd(state))
	createNamedLab(t, state, "demo")
	store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), "demo")
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{ID: "one", Name: "kept", State: recording.StateStopped}}}))

	out, _, err := execAlias(t, root, stdout, stderr, "record", "list", "taxiway-demo")

	require.NoError(t, err)
	require.Contains(t, out, "kept")

	// The lab "demo", renamed in its ref.json only.
	mountLab(state, createNamedLab(t, state, "taxiway-demo"), "demo")

	out, _, err = execAlias(t, root, stdout, stderr, "record", "list", "demo")

	require.NoError(t, err)
	require.Contains(t, out, "kept")
}

// A renamed lab can have a recording saved under its other name. The state shown
// is that of the recorder in the lab, whichever name the recording has.
func TestRecordingUnderTheOtherNameShowsItsRealState(t *testing.T) {
	for _, names := range []struct{ lab, saved string }{{"demo", "taxiway-demo"}, {"taxiway-demo", "demo"}} {
		t.Run(names.lab+", saved as "+names.saved, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			root.AddCommand(newRecordCmd(state))
			id := createNamedLab(t, state, names.lab)
			store := recording.NewStore(config.StateDir(state.Flags.StateDir, state.RepoDir), names.saved)
			require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{
				ID: "one", Name: "evidence", Lab: names.saved, State: recording.StateRecording, RecorderSession: "recorder",
			}}}))
			for _, tc := range []struct {
				want  string
				probe driver.MockExecResponse
			}{
				{"recording", driver.MockExecResponse{}},
				{"ended", driver.MockExecResponse{ExitCode: 1, Stderr: "can't find session: recorder"}},
			} {
				var asked []string
				mock.ExecResponder = func(lab string, _ driver.ExecRequest) driver.MockExecResponse {
					asked = append(asked, lab)
					return tc.probe
				}

				out, _, err := execAlias(t, root, stdout, stderr, "record", "list")

				require.NoError(t, err)
				require.Regexp(t, `evidence\s+`+tc.want+`\s`, out)
				require.Equal(t, []string{id}, asked)
			}
		})
	}
}

// Written by hand, so that the test does not depend on the disk ignoring case.
func TestStateOfAnotherLabIsRefused(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	root.AddCommand(newRecordCmd(state))
	id := createNamedLab(t, state, "mylab")
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	require.NoError(t, config.WriteLabRef(stateDir, id, config.LabRef{Lab: "MyLab", Orch: "codex", Driver: "mock"}))
	store := recording.NewStore(stateDir, "mylab")
	require.NoError(t, store.Save(recording.Index{Sessions: []recording.Session{{ID: "one", Name: "kept", State: recording.StateStopped}}}))

	for _, args := range [][]string{
		{"rm", "--yes", "mylab"},
		{"up", "mylab", "--type", "codex"},
		{"reset", "--yes", "mylab"},
		{"record", "list", "mylab"},
		{"record", "rm", "mylab", "--name", "kept"},
	} {
		_, _, err := execAlias(t, root, stdout, stderr, args...)
		require.ErrorContains(t, err, `belongs to lab "MyLab"`, "command: %v", args)
	}

	exists, err := state.Driver.Exists(context.Background(), id)
	require.NoError(t, err)
	require.True(t, exists)
	idx, err := store.Load()
	require.NoError(t, err)
	require.Len(t, idx.Sessions, 1)
}

func TestRmSaysThatASharedGatewayIsRemoved(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		root, state, _, stdout, stderr := buildAliasTestRoot(t)
		stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
		for _, lab := range []string{"my_lab", "my-lab", "other"} {
			id := createNamedLab(t, state, lab)
			require.NoError(t, phases.Mark(stateDir, id, phases.PhaseGateway))
		}
		args := []string{"rm", "--yes", "my_lab"}
		if dryRun {
			args = append(args, "--dry-run")
		}

		out, _, err := execAlias(t, root, stdout, stderr, args...)

		require.NoError(t, err)
		require.Contains(t, out, `labs "my_lab" and "my-lab" share one gateway`)
		require.Contains(t, out, "taxiway gateway my-lab")
		require.NotContains(t, out, `"other"`)
		_, err = os.Stat(filepath.Join(stateDir, "my-lab", "ref.json"))
		require.NoError(t, err)
	}
}

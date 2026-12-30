package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/recording"
)

// execTree runs the real command tree on a machine with neither Docker nor Lima.
func execTree(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return execTreeWithPath(t, t.TempDir(), args...)
}

// execTreeWithPath runs the real command tree with the programs of one folder.
func execTreeWithPath(t *testing.T, path string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("PATH", path)
	t.Setenv("LAB_DRIVER", "")
	root := newRootCommand(&RootState{})
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestEveryCommandAnswersHelpWithoutADriver(t *testing.T) {
	var visit func(parent *cobra.Command, path []string)
	visit = func(parent *cobra.Command, path []string) {
		for _, cmd := range parent.Commands() {
			words := append(append([]string{}, path...), cmd.Name())
			t.Run(strings.Join(words, " "), func(t *testing.T) {
				want, err := execTree(t, append(append([]string{}, words...), "--help")...)
				require.NoError(t, err)
				require.Contains(t, want, "Usage:")

				got, err := execTree(t, append(append([]string{}, words...), "help")...)
				require.NoError(t, err)
				require.Equal(t, want, got)
			})
			visit(cmd, words)
		}
	}
	visit(newRootCommand(&RootState{}), nil)
}

func TestHelpArgumentWithFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--driver", "docker", "up", "help"},
		{"up", "help", "--state-dir", t.TempDir()},
		{"rm", "help", "--yes"},
		{"record", "help", "stop"},
		{"observe", "help", "up"},
		{"completion", "help", "bash"},
	} {
		out, err := execTree(t, args...)
		require.NoError(t, err, args)
		require.Contains(t, out, "Usage:", args)
	}

	// Without subcommands, only a lone "help" asks for the page: a lab cannot have that name.
	_, err := execTree(t, "--driver", "docker", "up", "help", "other")
	require.ErrorContains(t, err, "accepts 1 arg(s), received 2")
}

func TestUnknownSubcommandFails(t *testing.T) {
	for _, group := range []string{"record", "observe", "credentials"} {
		_, err := execTree(t, group, "bogus")
		require.ErrorContains(t, err, `unknown command "bogus" for "taxiway `+group+`"`)

		out, err := execTree(t, group)
		require.NoError(t, err, group)
		require.Contains(t, out, "Available Commands:", group)
	}
}

func TestReadOnlyCommandsNeedNoDriver(t *testing.T) {
	t.Setenv("TAXIWAY_RUNTIME_DIR", filepath.Join("..", ".."))
	stateDir := t.TempDir()

	out, err := execTree(t, "describe", "codex")
	require.NoError(t, err)
	require.Contains(t, out, "Orchestrator: codex")

	_, err = execTree(t, "version")
	require.NoError(t, err)

	out, err = execTree(t, "record", "list", "--state-dir", stateDir)
	require.NoError(t, err)
	require.Contains(t, out, "(no recordings found)")

	// The lab of an active recording cannot be inspected: its saved state stands.
	require.NoError(t, config.WriteLabRef(stateDir, "demo", config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}))
	now := time.Now().UTC()
	id, err := recording.NewID(now, "walkthrough")
	require.NoError(t, err)
	store := recording.NewStore(stateDir, "demo")
	var idx recording.Index
	idx.Upsert(recording.Session{
		ID:              id,
		Name:            "walkthrough",
		Lab:             "demo",
		Driver:          "docker",
		DriverID:        idName("demo"),
		State:           recording.StateRecording,
		RecorderSession: "taxiway-record-" + id,
		CastPath:        labRecordingDir + "/" + id + ".cast",
		CastPathHost:    filepath.Join(stateDir, "demo", "recordings", id+".cast"),
		StartedAt:       now,
	})
	require.NoError(t, store.Save(idx))
	for _, args := range [][]string{{"record", "list"}, {"record", "list", "demo"}} {
		out, err := execTree(t, append(args, "--state-dir", stateDir)...)
		require.NoError(t, err, args)
		require.Contains(t, out, "walkthrough", args)
		require.Contains(t, out, " recording ", args)
	}

	// With Docker, the lab answers that it is stopped, so the recording has ended.
	binDir := t.TempDir()
	docker := "#!/bin/sh\n[ \"$*\" = 'inspect --format={{.State.Running}} " + idName("demo") + "' ] || exit 1\necho false\n"
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "docker"), []byte(docker), 0o755))
	for _, args := range [][]string{{"record", "list"}, {"record", "list", "demo"}} {
		out, err := execTreeWithPath(t, binDir, append(args, "--state-dir", stateDir)...)
		require.NoError(t, err, args)
		require.Regexp(t, `walkthrough\s+ended\s`, out, args)
	}
}

func TestLabCommandsStillNeedADriver(t *testing.T) {
	_, err := execTree(t, "list")
	require.ErrorContains(t, err, "no lab driver found")
}

func TestFlagsWithAKnownListOfValuesComplete(t *testing.T) {
	runtimeDir, stateDir := t.TempDir(), t.TempDir()
	t.Setenv("TAXIWAY_RUNTIME_DIR", runtimeDir)
	for _, orch := range []string{"claude-code", "gastown"} {
		dir := filepath.Join(runtimeDir, "orchestrators", orch)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "install.sh"), nil, 0o755))
	}
	for _, profile := range []string{"budget", "large"} {
		addOrchestratorProfileDir(t, runtimeDir, "gastown", profile)
	}
	// The flag refuses the first name and accepts the link.
	profiles := profilesDir(runtimeDir, "gastown")
	require.NoError(t, os.Mkdir(filepath.Join(profiles, "my.profile"), 0o755))
	require.NoError(t, os.Symlink("budget", filepath.Join(profiles, "linked")))
	require.NoError(t, config.WriteLabRef(stateDir, "town", config.LabRef{Lab: "town", Orch: "gastown", Driver: "docker"}))

	for _, tc := range []struct {
		line string
		want []string
	}{
		{"up town --from", []string{"create", "bootstrap", "install", "verify", "gateway", "workspace", "auth", "start"}},
		{"record analyze town --runner", []string{"codex", "claude-code"}},
		{"record analyze town --detail", []string{"summary", "full"}},
		{"list --driver", []string{"lima", "docker"}},
		{"up new --type", []string{"claude-code", "gastown"}},
		{"up town --profile", []string{"budget", "large", "linked"}},
		{"run town --profile", []string{"budget", "large", "linked"}},
		{"prepare new --type gastown --profile", []string{"budget", "large", "linked"}},
		{"prepare new --profile", nil}, // the default type has no profile
		{"run new --profile", nil},     // no such lab, so no type
	} {
		args := append([]string{"--state-dir", stateDir}, strings.Fields(tc.line)...)
		out, err := execTree(t, append(append([]string{"__complete"}, args...), "")...)
		require.NoError(t, err, tc.line)
		values, _, found := strings.Cut(out, ":4\n") // no file names
		require.True(t, found, "%s: %s", tc.line, out)
		require.Equal(t, tc.want, append([]string(nil), strings.Fields(values)...), tc.line)
	}
}

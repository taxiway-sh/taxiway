package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

func TestSettingEnvName(t *testing.T) {
	tests := []struct {
		key  string
		want string
	}{
		{key: "version", want: "TAXIWAY_SET_VERSION"},
		{key: "foo-bar", want: "TAXIWAY_SET_FOO_BAR"},
		{key: "foo.bar", want: "TAXIWAY_SET_FOO_BAR"},
		{key: "model_1", want: "TAXIWAY_SET_MODEL_1"},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			require.Equal(t, tt.want, settingEnvName(tt.key))
		})
	}
}

func TestSettingsSelectionFromFlagsRejectsNormalisedCollision(t *testing.T) {
	_, err := settingsSelectionFromFlags([]string{"foo-bar=1", "foo.bar=2"}, nil)

	require.Error(t, err)
	require.Contains(t, err.Error(), "normalizes to TAXIWAY_SET_FOO_BAR")
}

func TestMergeSettingsAppliesSetAndClear(t *testing.T) {
	got := mergeSettings(
		map[string]string{"version": "1.0.0", "model": "sonnet"},
		settingsSelection{
			values: map[string]string{"version": "1.1.0"},
			clears: []string{"model"},
		},
	)

	require.Equal(t, map[string]string{"version": "1.1.0"}, got)
}

func TestApplySettingsSelectionPersistsExistingLab(t *testing.T) {
	stateDir := t.TempDir()
	mock := driver.NewMockDriver(stateDir)
	id := config.IDOf("gastown")
	require.NoError(t, mock.Create(context.Background(), id, driver.CreateOptions{}))
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}
	state := &RootState{RepoDir: t.TempDir(), Flags: GlobalFlags{StateDir: stateDir}, Driver: mock}

	changed, err := applySettingsSelection(context.Background(), state, id, &ref, settingsSelection{
		values: map[string]string{"version": "1.1.0"},
	})

	require.NoError(t, err)
	require.True(t, changed)
	got, ok, err := mock.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, map[string]string{"version": "1.1.0"}, got.Settings)
}

const settingsTestAgent = `name: claude-code
auth:
  default_mode: subscription
  modes: {subscription: {scope: lab}, api-key: {scope: litellm}}
`

func TestNewSettingsAreChecked(t *testing.T) {
	const unknown = "Warning: gastown does not declare the setting \"modle\". Supported settings: auth-mode, beads-version, model.\n" +
		"  If it is saved in the lab, remove it with: --clear-set modle\n"
	for _, tc := range []struct {
		name  string
		set   []string
		clear []string
		saved map[string]string
		want  string
		after map[string]string
	}{
		{name: "declared", set: []string{"model=m2"}, after: map[string]string{"model": "m2"}},
		{name: "declared without a default, other spelling", set: []string{"beads_version=1.0.0"}, after: map[string]string{"beads-version": "1.0.0"},
			want: "Setting \"beads_version\" is another spelling of \"beads-version\", which is used instead.\n"},
		{name: "declared with a default, other spelling", set: []string{"MODEL=m2"}, after: map[string]string{"model": "m2"},
			want: "Setting \"MODEL\" is another spelling of \"model\", which is used instead.\n"},
		{name: "saved in another spelling, then set", set: []string{"model=m2"}, saved: map[string]string{"MODEL": "m1"}, after: map[string]string{"model": "m2"}},
		{name: "saved in another spelling, then cleared", clear: []string{"model"}, saved: map[string]string{"MODEL": "m1"}},
		{name: "cleared in another spelling", clear: []string{"MODEL"}, saved: map[string]string{"model": "m1"}},
		{name: "saved in both spellings, then set", set: []string{"model=m3"}, saved: map[string]string{"MODEL": "m1", "model": "m2"}, after: map[string]string{"model": "m3"}},
		{name: "saved in both spellings, then cleared", clear: []string{"model"}, saved: map[string]string{"MODEL": "m1", "model": "m2"}},
		{name: "auth mode", set: []string{"auth-mode=api-key"}, after: map[string]string{"auth-mode": "api-key"}},
		{name: "auth mode, other spelling", set: []string{"auth_mode=api-key"}, after: map[string]string{"auth-mode": "api-key"},
			want: "Setting \"auth_mode\" is another spelling of \"auth-mode\", which is used instead.\n"},
		{name: "unknown", set: []string{"modle=private-value"}, want: unknown, after: map[string]string{"modle": "private-value"}},
		{name: "unknown and saved", set: []string{"model=m2"}, saved: map[string]string{"modle": "x"}, after: map[string]string{"modle": "x", "model": "m2"}},
		{name: "unknown, saved in another spelling", set: []string{"modle=y"}, saved: map[string]string{"MODLE": "x"}, want: unknown, after: map[string]string{"modle": "y"}},
		{name: "unknown and cleared", clear: []string{"modle"}, saved: map[string]string{"modle": "x"}},
		{name: "wrong auth mode", set: []string{"auth-mode=private-value"}, after: map[string]string{"auth-mode": "private-value"},
			want: "Warning: the auth mode set for agent \"claude-code\" is not one of its modes (api-key, subscription); choose one with --set auth-mode=<mode>\n" +
				"  This command does not run the auth phase, which will refuse it\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, state, mock, _, _ := buildUpTestRoot(t)
			setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\nsettings: [{name: beads-version}, {name: model, default: m}]\n")
			writeAgentManifest(t, state, "claude-code", settingsTestAgent)
			id := idName("demo")
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			ref := config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock", Settings: tc.saved}
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, ref))

			var err error
			shown := stderrOf(t, func() { _, err = applySettingsFromFlags(testCtx(t), state, id, &ref, tc.set, tc.clear) })

			require.NoError(t, err)
			require.Equal(t, tc.want, shown)
			saved, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, tc.after, saved.Settings)
		})
	}
}

func TestNewSettingWithoutAManifestIsReported(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	ref := config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock"}

	var err error
	shown := stderrOf(t, func() {
		_, err = applySettingsFromFlags(testCtx(t), state, idName("demo"), &ref, []string{"modle=x"}, nil)
	})

	require.NoError(t, err)
	require.Equal(t, "Warning: gastown does not declare the setting \"modle\". Supported settings: none.\n"+
		"  If it is saved in the lab, remove it with: --clear-set modle\n", shown)
}

func TestWrongAuthModeIsRefusedBeforeItIsSaved(t *testing.T) {
	for _, args := range [][]string{{"up", "demo"}, {"up", "demo", "--from", "auth"}, {"run", "demo"}, {"auth", "demo"}, {"auth", "demo", "claude-code"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\n")
			writeAgentManifest(t, state, "claude-code", settingsTestAgent)
			id := idName("demo")
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock"}))
			markPrepareCompleted(t, state.Flags.StateDir, id)

			_, _, err := execUpRoot(t, root, stdout, stderr, append(args, "--set", "auth-mode=private-value")...)

			require.ErrorContains(t, err, "not one of its modes (api-key, subscription)")
			require.NotContains(t, err.Error(), "private-value")
			require.Empty(t, mock.ExecLog)
			saved, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Empty(t, saved.Settings)
		})
	}
}

// The auth phase does not run, so the command does its work and only warns.
func TestWrongAuthModeIsOnlyAWarningWithoutTheAuthPhase(t *testing.T) {
	for _, args := range [][]string{
		{"prepare", "demo", "--type", "gastown"},
		{"up", "demo", "--prepare-only"},
		{"up", "demo", "--from", "start"},
		{"up", "demo", "--skip-auth-check"},
		{"run", "demo", "--skip-auth-check"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\n")
			writeAgentManifest(t, state, "claude-code", settingsTestAgent)
			addAgentLifecycleScripts(t, state, "claude-code")
			id := idName("demo")
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock"}))
			markPrepareCompleted(t, state.Flags.StateDir, id)

			var err error
			shown := stderrOf(t, func() {
				_, _, err = execUpRoot(t, root, stdout, stderr, append(args, "--set", "auth-mode=private-value")...)
			})

			require.NoError(t, err)
			require.Contains(t, shown, "This command does not run the auth phase, which will refuse it")
			require.NotContains(t, shown, "private-value")
			saved, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, map[string]string{"auth-mode": "private-value"}, saved.Settings)
		})
	}
}

func TestAuthModeIsCheckedForTheAgentsOfTheCommand(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		refused bool
	}{
		{[]string{"auth", "demo", "claude-code"}, false},
		{[]string{"auth", "demo", "helper"}, true},
		{[]string{"auth", "demo"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code, helper]\n")
			writeAgentManifest(t, state, "claude-code", settingsTestAgent)
			writeAgentManifest(t, state, "helper", "name: helper\nauth: {default_mode: subscription, modes: {subscription: {scope: lab}}}\n")
			addAuthScript(t, state, "claude-code")
			addAuthScript(t, state, "helper")
			id := idName("demo")
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock"}))

			_, _, err := execUpRoot(t, root, stdout, stderr, append(tc.args, "--set", "auth-mode=api-key")...)

			if tc.refused {
				require.ErrorContains(t, err, `agent "helper" is not one of its modes (subscription)`)
				require.Empty(t, mock.InteractiveExecLog)
				return
			}
			require.NoError(t, err)
			require.Len(t, mock.InteractiveExecLog, 1)
		})
	}
}

// The commands that the error names must work on the lab that gets the error.
func TestLabSavedInAnotherSpellingNamesTheCommandsThatFixIt(t *testing.T) {
	const modelMessage = "lab \"demo\" has saved the setting \"model\" under another spelling, \"MODEL\"\n" +
		"  To set it, run: taxiway up demo --set model=<value>\n" +
		"  To go back to its default, run: taxiway up demo --clear-set model"
	// "MODEL" sorts before "model", but "tool_search" sorts after "tool-search".
	const toolSearchMessage = "lab \"demo\" has saved the setting \"tool-search\" under another spelling, \"tool_search\"\n" +
		"  To set it, run: taxiway up demo --set tool-search=<value>\n" +
		"  To go back to its default, run: taxiway up demo --clear-set tool-search"
	for _, lab := range []struct {
		name    string
		saved   map[string]string
		setting string
		message string
	}{
		{"other", map[string]string{"MODEL": "private-value"}, "model", modelMessage},
		{"both", map[string]string{"MODEL": "private-value", "model": "saved"}, "model", modelMessage},
		{"other that sorts after", map[string]string{"tool_search": "private-value"}, "tool-search", toolSearchMessage},
	} {
		for _, tc := range []struct {
			fix   []string
			value string
			after map[string]string
		}{
			{[]string{"--set", lab.setting + "=new"}, "new", map[string]string{lab.setting: "new"}},
			{[]string{"--clear-set", lab.setting}, "default", nil},
		} {
			t.Run(lab.name+" "+tc.fix[0], func(t *testing.T) {
				root, state, mock, stdout, stderr := buildUpTestRoot(t)
				setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\nsettings: [{name: model, default: default}, {name: tool-search, default: default}]\n")
				writeAgentManifest(t, state, "claude-code", settingsTestAgent)
				addAgentLifecycleScripts(t, state, "claude-code")
				id := idName("demo")
				require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
				require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock", Settings: lab.saved}))
				markPrepareCompleted(t, state.Flags.StateDir, id)

				_, _, err := execUpRoot(t, root, stdout, stderr, "start", "demo")
				require.EqualError(t, err, lab.message)

				_, _, err = execUpRoot(t, root, stdout, stderr, append([]string{"up", "demo", "--skip-gateway"}, tc.fix...)...)
				require.NoError(t, err)
				start := slices.Index(mock.ExecLog, "start.sh")
				require.GreaterOrEqual(t, start, 0)
				require.Equal(t, tc.value, mock.ExecEnvLog[start][settingEnvName(lab.setting)])
				ref, _, err := mock.ReadLabRef(testCtx(t), id)
				require.NoError(t, err)
				require.Equal(t, tc.after, ref.Settings)
			})
		}
	}
}

func TestSavedSettingWithoutADefaultWorksInAnotherSpelling(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\nsettings: [{name: beads-version}]\n")
	writeAgentManifest(t, state, "claude-code", settingsTestAgent)
	addAgentLifecycleScripts(t, state, "claude-code")
	saved := map[string]string{"auth_mode": "api-key", "beads_version": "1.0.0"}
	id := idName("demo")
	require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock", Settings: saved}))

	var err error
	shown := stderrOf(t, func() { _, _, err = execUpRoot(t, root, stdout, stderr, "install", "demo") })

	require.NoError(t, err)
	require.NotContains(t, shown, "spelling")
	install := slices.Index(mock.ExecLog, "install.sh")
	require.GreaterOrEqual(t, install, 0)
	require.Equal(t, "1.0.0", mock.ExecEnvLog[install]["TAXIWAY_SET_BEADS_VERSION"])
	require.Equal(t, "api-key", mock.ExecEnvLog[install]["TAXIWAY_SET_AUTH_MODE"])
	ref, _, err := mock.ReadLabRef(testCtx(t), id)
	require.NoError(t, err)
	require.Equal(t, saved, ref.Settings)
}

// The version saved in another spelling was never installed, even if it is the same.
func TestAgentVersionSavedInAnotherSpellingIsInstalledOnceSet(t *testing.T) {
	_, state, mock, _, _ := buildUpTestRoot(t)
	setManifest(t, state, "codex", "name: codex\nsettings: [{name: codex-version, default: latest}]\n")
	ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "mock", Settings: map[string]string{"codex_version": "0.160.0"}}
	id := idName("demo")
	require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(testCtx(t), id, ref))
	markPrepareCompleted(t, state.Flags.StateDir, id)

	_, err := applySettingsFromFlags(testCtx(t), state, id, &ref, []string{"codex-version=0.160.0"}, nil)

	require.NoError(t, err)
	require.False(t, phases.Done(state.Flags.StateDir, id, phases.PhaseInstall))
	require.False(t, phases.Done(state.Flags.StateDir, id, phases.PhaseVerify))
	require.Equal(t, map[string]string{"codex-version": "0.160.0"}, ref.Settings)
}

func TestInjectSettingsEnv(t *testing.T) {
	env := map[string]string{}

	injectSettingsEnv(env, map[string]string{"version": "1.1.0", "foo-bar": "baz"})

	require.Equal(t, "1.1.0", env["TAXIWAY_SET_VERSION"])
	require.Equal(t, "baz", env["TAXIWAY_SET_FOO_BAR"])
}

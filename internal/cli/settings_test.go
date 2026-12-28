package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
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
	got, err := mergeSettings(
		map[string]string{"version": "1.0.0", "model": "sonnet"},
		settingsSelection{
			values: map[string]string{"version": "1.1.0"},
			clears: []string{"model"},
		},
	)

	require.NoError(t, err)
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
	const unknown = "Warning: gastown has no setting \"modle\", so it has no effect. Supported settings: auth-mode, model, tool-search.\n" +
		"  To remove it from the lab, use: --clear-set modle\n"
	for _, tc := range []struct {
		name  string
		set   []string
		clear []string
		saved map[string]string
		want  string
		after map[string]string
	}{
		{name: "declared", set: []string{"model=m2"}, after: map[string]string{"model": "m2"}},
		{name: "declared, other spelling", set: []string{"tool_search=false"}, after: map[string]string{"tool_search": "false"}},
		{name: "auth mode", set: []string{"auth-mode=api-key"}, after: map[string]string{"auth-mode": "api-key"}},
		{name: "auth mode, other spelling", set: []string{"auth_mode=api-key"}, after: map[string]string{"auth_mode": "api-key"}},
		{name: "unknown", set: []string{"modle=private-value"}, want: unknown, after: map[string]string{"modle": "private-value"}},
		{name: "unknown and saved", set: []string{"model=m2"}, saved: map[string]string{"modle": "x"}, after: map[string]string{"modle": "x", "model": "m2"}},
		{name: "unknown and cleared", clear: []string{"modle"}, saved: map[string]string{"modle": "x"}},
		{name: "wrong auth mode", set: []string{"auth-mode=private-value"}, after: map[string]string{"auth-mode": "private-value"},
			want: "Warning: the auth mode set for agent \"claude-code\" is not one of its modes (api-key, subscription); choose one with --set auth-mode=<mode>\n" +
				"  This command does not run the auth phase, which will refuse it\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, state, mock, _, _ := buildUpTestRoot(t)
			setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\nsettings: [{name: tool-search}, {name: model, default: m}]\n")
			writeAgentManifest(t, state, "claude-code", settingsTestAgent)
			id := idName("demo")
			ref := config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock", Settings: tc.saved}
			require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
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

func TestWrongAuthModeIsRefusedBeforeItIsSaved(t *testing.T) {
	for _, args := range [][]string{{"up", "demo"}, {"run", "demo"}, {"auth", "demo"}, {"auth", "demo", "claude-code"}} {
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

func TestInjectSettingsEnv(t *testing.T) {
	env := map[string]string{}

	injectSettingsEnv(env, map[string]string{"version": "1.1.0", "foo-bar": "baz"})

	require.Equal(t, "1.1.0", env["TAXIWAY_SET_VERSION"])
	require.Equal(t, "baz", env["TAXIWAY_SET_FOO_BAR"])
}

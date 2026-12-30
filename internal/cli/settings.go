package cli

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

type settingsSelection struct {
	values map[string]string
	clears []string

	runsAuth   bool     // the command also runs the auth phase
	authAgents []string // the agents it is limited to, if any
}

// authModeSetting is declared by the agents' manifests, not by the orchestrators'.
const authModeSetting = "auth-mode"

func addSetFlags(cmd *cobra.Command, setValues *[]string, clearSet *[]string) {
	cmd.Flags().StringArrayVar(setValues, "set", nil, "orchestrator setting key=value; list supported keys with: taxiway describe <orch>")
	cmd.Flags().StringArrayVar(clearSet, "clear-set", nil, "clear a persisted orchestrator setting by key")
}

func settingsSelectionFromFlags(setValues, clearSet []string) (settingsSelection, error) {
	sel := settingsSelection{
		values: map[string]string{},
		clears: append([]string(nil), clearSet...),
	}
	for _, raw := range setValues {
		key, value, ok := strings.Cut(raw, "=")
		if !ok {
			return settingsSelection{}, fmt.Errorf("--set %q must use key=value", raw)
		}
		if err := validateSettingKey(key); err != nil {
			return settingsSelection{}, fmt.Errorf("invalid --set key %q: %w", key, err)
		}
		sel.values[key] = value
	}
	for _, key := range sel.clears {
		if err := validateSettingKey(key); err != nil {
			return settingsSelection{}, fmt.Errorf("invalid --clear-set key %q: %w", key, err)
		}
	}
	if key, other, found := sameSettings(sel.values); found {
		return settingsSelection{}, fmt.Errorf("setting %q normalizes to %s, which conflicts with %q", other, settingEnvName(other), key)
	}
	return sel, nil
}

// labSettings returns the settings that --set accepts for an orchestrator: those of
// its manifest, and the auth mode of its agents.
func labSettings(repoDir string, manifest *config.OrchManifest) ([]config.OrchSetting, error) {
	if manifest == nil {
		return nil, nil
	}
	settings := slices.Clone(manifest.Settings)
	for _, agent := range manifest.Agents {
		agentManifest, err := config.LoadAgentManifest(repoDir, agent)
		if err != nil {
			return nil, err
		}
		if agentManifest == nil || agentManifest.Auth == nil {
			continue
		}
		setting := config.OrchSetting{
			Name:        authModeSetting,
			Description: "How " + agent + " logs in.",
			Default:     agentManifest.Auth.DefaultMode,
			Examples:    slices.Sorted(maps.Keys(agentManifest.Auth.Modes)),
		}
		for _, mode := range setting.Examples {
			if description := agentManifest.Auth.Modes[mode].Description; description != "" {
				setting.Description += " " + mode + ": " + description
			}
		}
		// The agents of a lab all get the same mode. With several agents, only the
		// modes of the first one are listed, while checkSettings covers them all.
		return append(settings, setting), nil
	}
	return settings, nil
}

// checkSettings returns a selection whose new settings have the names that the
// orchestrator declares, and warns about each one that it does not declare.
// It refuses a wrong auth mode only when the auth phase of the same command would,
// and warns otherwise. No message holds a value, which may be a misplaced secret.
func checkSettings(repoDir, orch string, sel settingsSelection) (settingsSelection, error) {
	if orch == "" || len(sel.values) == 0 {
		return sel, nil
	}
	manifest, err := config.LoadOrchManifest(repoDir, orch)
	if err != nil {
		return sel, err
	}
	settings, err := labSettings(repoDir, manifest)
	if err != nil {
		return sel, err
	}
	// Several spellings of a key name the same variable.
	declared := map[string]string{}
	for _, setting := range settings {
		declared[settingEnvName(setting.Name)] = setting.Name
	}
	names := slices.Sorted(maps.Values(declared))
	agents := sel.authAgents
	if len(agents) == 0 {
		agents = manifestAgents(manifest)
	}
	values := map[string]string{}
	var messages []string
	for _, key := range slices.Sorted(maps.Keys(sel.values)) {
		env := settingEnvName(key)
		name := cmp.Or(declared[env], key)
		values[name] = sel.values[key]
		if declared[env] == "" {
			messages = append(messages, fmt.Sprintf("Warning: %s does not declare the setting %q. Supported settings: %s.\n  If it is saved in the lab, remove it with: --clear-set %s",
				orch, key, cmp.Or(strings.Join(names, ", "), "none"), key))
			continue
		}
		if name != key {
			messages = append(messages, fmt.Sprintf("Setting %q is another spelling of %q, which is used instead.", key, name))
		}
		if name != authModeSetting {
			continue
		}
		for _, agent := range agents {
			_, err := injectAgentAuthEnv(repoDir, agent, map[string]string{env: sel.values[key]})
			if err != nil && sel.runsAuth {
				return sel, err
			}
			if err != nil {
				messages = append(messages, fmt.Sprintf("Warning: %v\n  This command does not run the auth phase, which will refuse it", err))
			}
		}
	}
	for _, message := range messages {
		fmt.Fprintln(os.Stderr, message)
	}
	sel.values = values
	return sel, nil
}

func validateSettingKey(key string) error {
	if key == "" {
		return fmt.Errorf("key must not be empty")
	}
	for _, r := range key {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			continue
		}
		return fmt.Errorf("must contain only letters, digits, '_', '-' or '.'")
	}
	return nil
}

func settingEnvName(key string) string {
	var b strings.Builder
	b.WriteString("TAXIWAY_SET_")
	for _, r := range key {
		switch r {
		case '.', '-':
			b.WriteByte('_')
		default:
			b.WriteRune(unicode.ToUpper(r))
		}
	}
	return b.String()
}

// sameSettings returns two keys that name the same variable, if there are any.
func sameSettings(settings map[string]string) (string, string, bool) {
	seen := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		env := settingEnvName(key)
		if prev, ok := seen[env]; ok {
			return prev, key, true
		}
		seen[env] = key
	}
	return "", "", false
}

// mergeSettings applies a selection to the saved settings. A new or cleared key
// replaces every saved spelling of it.
func mergeSettings(current map[string]string, sel settingsSelection) map[string]string {
	next := map[string]string{}
	maps.Copy(next, current)
	for _, key := range slices.Concat(sel.clears, slices.Collect(maps.Keys(sel.values))) {
		maps.DeleteFunc(next, func(saved, _ string) bool { return settingEnvName(saved) == settingEnvName(key) })
	}
	maps.Copy(next, sel.values)
	if len(next) == 0 {
		return nil
	}
	return next
}

// settingChanged compares what is saved for a setting, under any spelling of its name.
// Another spelling is a change too: the value may never have reached the lab.
func settingChanged(before, after map[string]string, name string) bool {
	saved := func(settings map[string]string) map[string]string {
		found := maps.Clone(settings)
		maps.DeleteFunc(found, func(key, _ string) bool { return settingEnvName(key) != settingEnvName(name) })
		return found
	}
	return !maps.Equal(saved(before), saved(after))
}

// agentVersionChanged reports whether an agent must be installed and verified again.
func agentVersionChanged(before, after map[string]string) bool {
	return settingChanged(before, after, "claude-code-version") || settingChanged(before, after, "codex-version")
}

// phasesToRunAgain returns the phases that apply a change of settings, for the next
// `up` when the command that saves the change does not get to them. Except for the
// agent versions, a setting that the orchestrator does not declare needs none. The
// workspace phase is never one of them: it would also refresh the lab's repository, and
// the one setting that declares it only matters to a city that does not exist yet.
func phasesToRunAgain(repoDir, orch string, before, after map[string]string) ([]phases.Phase, error) {
	install := agentVersionChanged(before, after)
	start := install
	if orch != "" {
		manifest, err := config.LoadOrchManifest(repoDir, orch)
		if err != nil {
			return nil, err
		}
		settings, err := labSettings(repoDir, manifest)
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			if settingChanged(before, after, setting.Name) {
				start = true
				install = install || slices.Contains(setting.Phases, string(phases.PhaseInstall))
			}
		}
	}
	switch {
	case install:
		return []phases.Phase{phases.PhaseInstall, phases.PhaseVerify, phases.PhaseStart}, nil
	case start:
		return []phases.Phase{phases.PhaseStart}, nil
	}
	return nil, nil
}

func applySettingsSelection(ctx context.Context, state *RootState, id string, ref *config.LabRef, sel settingsSelection) (bool, error) {
	if len(sel.values) == 0 && len(sel.clears) == 0 {
		return false, nil
	}
	sel, err := checkSettings(state.RepoDir, ref.Orch, sel)
	if err != nil {
		return false, err
	}
	next := mergeSettings(ref.Settings, sel)
	stale, err := phasesToRunAgain(state.RepoDir, ref.Orch, ref.Settings, next)
	if err != nil {
		return false, err
	}
	ref.Settings = next

	d, err := driverForRef(state, *ref)
	if err != nil {
		return true, err
	}
	exists, err := d.Exists(ctx, id)
	if err != nil || !exists {
		return true, err
	}
	// Before the save: if it is cut short, a phase runs once more, instead of never
	// applying what is saved.
	if !state.Flags.DryRun {
		stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
		for _, phase := range stale {
			if err := phases.Clear(stateDir, id, phase); err != nil {
				return true, fmt.Errorf("clear phase %s: %w", phase, err)
			}
		}
	}
	if err := d.WriteLabRef(ctx, id, *ref); err != nil {
		return true, fmt.Errorf("persisting orchestrator settings: %w", err)
	}
	return true, nil
}

func applySettingsFromFlags(ctx context.Context, state *RootState, id string, ref *config.LabRef, setValues, clearSet []string) (bool, error) {
	sel, err := settingsSelectionFromFlags(setValues, clearSet)
	if err != nil {
		return false, err
	}
	return applySettingsSelection(ctx, state, id, ref, sel)
}

func injectSettingsEnv(env map[string]string, settings map[string]string) {
	for key, value := range settings {
		env[settingEnvName(key)] = value
	}
}

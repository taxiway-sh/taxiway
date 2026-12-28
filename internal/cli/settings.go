package cli

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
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
	if err := validateSettingEnvCollisions(sel.values); err != nil {
		return settingsSelection{}, err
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

// checkSettings warns about each new setting that the orchestrator does not declare.
// It refuses a wrong auth mode only when the auth phase of the same command would,
// and warns otherwise. No message holds a value, which may be a misplaced secret.
func checkSettings(repoDir, orch string, sel settingsSelection) error {
	if orch == "" || len(sel.values) == 0 {
		return nil
	}
	manifest, err := config.LoadOrchManifest(repoDir, orch)
	if err != nil {
		return err
	}
	settings, err := labSettings(repoDir, manifest)
	if err != nil {
		return err
	}
	// Two spellings of a key can name the same variable.
	known := map[string]bool{}
	var names []string
	for _, setting := range settings {
		known[settingEnvName(setting.Name)] = true
		names = append(names, setting.Name)
	}
	slices.Sort(names)
	agents := sel.authAgents
	if len(agents) == 0 {
		agents = manifestAgents(manifest)
	}
	var warnings []string
	for _, key := range slices.Sorted(maps.Keys(sel.values)) {
		env := settingEnvName(key)
		if !known[env] {
			warnings = append(warnings, fmt.Sprintf("%s does not declare the setting %q. Supported settings: %s.\n  If it is saved in the lab, remove it with: --clear-set %s",
				orch, key, cmp.Or(strings.Join(names, ", "), "none"), key))
			continue
		}
		if env != settingEnvName(authModeSetting) {
			continue
		}
		for _, agent := range agents {
			_, err := injectAgentAuthEnv(repoDir, agent, map[string]string{env: sel.values[key]})
			if err != nil && sel.runsAuth {
				return err
			}
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%v\n  This command does not run the auth phase, which will refuse it", err))
			}
		}
	}
	for _, warning := range warnings {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}
	return nil
}

// declaredSettingNames maps the variable of each setting of an orchestrator to its
// declared name: several spellings of a key give the same variable.
func declaredSettingNames(repoDir, orch string) (map[string]string, error) {
	manifest, err := config.LoadOrchManifest(repoDir, orch)
	if err != nil {
		return nil, err
	}
	settings, err := labSettings(repoDir, manifest)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, setting := range settings {
		names[settingEnvName(setting.Name)] = setting.Name
	}
	return names, nil
}

// useDeclaredNames makes a selection name the settings as the orchestrator does.
func (sel settingsSelection) useDeclaredNames(repoDir, orch string) (settingsSelection, error) {
	names, err := declaredSettingNames(repoDir, orch)
	if err != nil {
		return sel, err
	}
	values := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(sel.values)) {
		name := cmp.Or(names[settingEnvName(key)], key)
		if name != key {
			fmt.Fprintf(os.Stderr, "Setting %q is another spelling of %q, which is used instead.\n", key, name)
		}
		values[name] = sel.values[key]
	}
	sel.values = values
	sel.clears = slices.Clone(sel.clears)
	for i, key := range sel.clears {
		sel.clears[i] = cmp.Or(names[settingEnvName(key)], key)
	}
	return sel, nil
}

// savedSettings returns the settings read from a lab under their declared names, so
// that a lab saved with another spelling works. The declared name wins over another
// spelling. A manifest that cannot be read is reported by the commands that need it.
func savedSettings(repoDir, orch string, saved map[string]string) map[string]string {
	if len(saved) == 0 {
		return saved
	}
	names, err := declaredSettingNames(repoDir, orch)
	if err != nil {
		return saved
	}
	settings := maps.Clone(saved)
	for _, key := range slices.Sorted(maps.Keys(saved)) {
		name := cmp.Or(names[settingEnvName(key)], key)
		if name == key {
			continue
		}
		delete(settings, key)
		if _, both := settings[name]; both {
			fmt.Fprintf(os.Stderr, "Warning: the lab has saved both %q and %q, which are the same setting; %q is used.\n", name, key, name)
			continue
		}
		settings[name] = saved[key]
	}
	return settings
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

func validateSettingEnvCollisions(settings map[string]string) error {
	seen := map[string]string{}
	keys := make([]string, 0, len(settings))
	for key := range settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env := settingEnvName(key)
		if prev, ok := seen[env]; ok && prev != key {
			return fmt.Errorf("setting %q normalizes to %s, which conflicts with %q", key, env, prev)
		}
		seen[env] = key
	}
	return nil
}

func mergeSettings(current map[string]string, sel settingsSelection) (map[string]string, error) {
	if len(current) == 0 && len(sel.values) == 0 && len(sel.clears) == 0 {
		return nil, nil
	}
	next := map[string]string{}
	for key, value := range current {
		next[key] = value
	}
	for _, key := range sel.clears {
		delete(next, key)
	}
	for _, key := range slices.Sorted(maps.Keys(sel.values)) {
		for _, saved := range slices.Sorted(maps.Keys(next)) {
			if saved != key && settingEnvName(saved) == settingEnvName(key) {
				return nil, fmt.Errorf("setting %q is already saved as %q; to replace it, add --clear-set %s", key, saved, saved)
			}
		}
		next[key] = sel.values[key]
	}
	if len(next) == 0 {
		return nil, nil
	}
	if err := validateSettingEnvCollisions(next); err != nil {
		return nil, err
	}
	return next, nil
}

// agentVersionChanged reports whether an agent must be installed and verified again.
func agentVersionChanged(before, after map[string]string) bool {
	return before["claude-code-version"] != after["claude-code-version"] || before["codex-version"] != after["codex-version"]
}

func applySettingsSelection(ctx context.Context, state *RootState, id string, ref *config.LabRef, sel settingsSelection) (bool, error) {
	if len(sel.values) == 0 && len(sel.clears) == 0 {
		return false, nil
	}
	sel, err := sel.useDeclaredNames(state.RepoDir, ref.Orch)
	if err != nil {
		return false, err
	}
	next, err := mergeSettings(ref.Settings, sel)
	if err != nil {
		return false, err
	}
	if err := checkSettings(state.RepoDir, ref.Orch, sel); err != nil {
		return false, err
	}
	versionChanged := agentVersionChanged(ref.Settings, next)
	ref.Settings = next

	d, err := driverForRef(state, *ref)
	if err != nil {
		return true, err
	}
	exists, err := d.Exists(ctx, id)
	if err != nil || !exists {
		return true, err
	}
	if err := d.WriteLabRef(ctx, id, *ref); err != nil {
		return true, fmt.Errorf("persisting orchestrator settings: %w", err)
	}
	if versionChanged && !state.Flags.DryRun {
		stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
		for _, phase := range []phases.Phase{phases.PhaseInstall, phases.PhaseVerify, phases.PhaseStart} {
			if err := phases.Clear(stateDir, id, phase); err != nil {
				return true, fmt.Errorf("invalidate changed agent version: %w", err)
			}
		}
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

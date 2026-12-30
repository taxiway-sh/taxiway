package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

func TestRenderLiteLLMConfigRejectsEmptyExposure(t *testing.T) {
	for _, tc := range []struct {
		name, catalog, reason string
	}{
		{"retired", "models: [{name: old, provider: anthropic, upstream: old, status: retired}]", "old: retired"},
		{"missing auth", "models: [{name: codex, provider: chatgpt, upstream: codex}]", "missing ChatGPT auth"},
		{"empty catalog", "models: []", "catalog has no models"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := modelCatalogState(t, tc.catalog)
			data, err := renderLiteLLMConfig(state, false, false, nil)
			require.Nil(t, data)
			require.ErrorContains(t, err, "no usable LiteLLM models")
			require.ErrorContains(t, err, tc.reason)
			require.ErrorContains(t, err, "--set model=")
			require.ErrorContains(t, err, "models.yaml")
		})
	}
}

func TestLabGatewayRejectsUnavailableModelsBeforeCompose(t *testing.T) {
	for _, tc := range []struct {
		name, providers, catalog, selected, reason string
	}{
		{"retired", "anthropic", "models: [{name: old, provider: anthropic, upstream: old, status: retired}]", "", "old: retired"},
		{"missing auth", "chatgpt", "models: [{name: codex, provider: chatgpt, upstream: codex}]", "", "taxiway credentials codex"},
		{"selected missing auth", "chatgpt", "models: [{name: codex, provider: chatgpt, upstream: codex}]", "codex", "taxiway credentials codex"},
		{"unrelated provider", "anthropic", "models: [{name: old, provider: anthropic, upstream: old, status: retired}, {name: other, provider: chatgpt, upstream: other}]", "", "other: not selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, ref, stateDir, _ := gatewaySelectionTestState(t, tc.catalog, tc.providers, tc.selected)
			calls := filepath.Join(t.TempDir(), "docker-calls")
			t.Setenv("DOCKER_CALL_LOG", calls)
			writeFakeDocker(t, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$DOCKER_CALL_LOG\"\nexit 17\n")
			err := ensureLabLiteLLMSidecar(context.Background(), state, ref, true)
			require.ErrorContains(t, err, "no usable LiteLLM models")
			require.ErrorContains(t, err, `lab "demo"`)
			require.ErrorContains(t, err, `orchestrator "fixture"`)
			require.ErrorContains(t, err, "providers: "+tc.providers)
			require.ErrorContains(t, err, tc.reason)
			require.NoFileExists(t, calls, "a rejected model selection must never reach Docker compose")
			require.NoFileExists(t, filepath.Join(labGatewayDir(stateDir, ref), "litellm.compose.yml"))
			require.NoFileExists(t, labLiteLLMRoutePath(stateDir, ref))
		})
	}
}

func TestMissingCodexCredentialsAreNamedOnce(t *testing.T) {
	const both = "models: [{name: claude, provider: anthropic, upstream: claude}, {name: codex, provider: chatgpt, upstream: codex}]"
	state, ref, _, _ := gatewaySelectionTestState(t, both, "anthropic, chatgpt", "")
	ref.Settings = map[string]string{"model": "codex"}
	_, err := labModelsWithAvailableAuth(state, ref, []string{"codex", "claude"}, false)
	require.ErrorContains(t, err, `model "codex" cannot be used`)
	require.ErrorContains(t, err, "run: taxiway credentials codex")

	const two = "models: [{name: one, provider: chatgpt, upstream: one}, {name: two, provider: chatgpt, upstream: two}]"
	state, ref, _, _ = gatewaySelectionTestState(t, two, "chatgpt", "")
	_, err = labModelsWithAvailableAuth(state, ref, nil, false)
	require.ErrorContains(t, err, "run: taxiway credentials codex")
	require.Equal(t, 1, strings.Count(err.Error(), "taxiway credentials codex"))
	require.NotContains(t, err.Error(), "--set model=")
}

func TestLabGatewayExposesOnlyUsableProviderModels(t *testing.T) {
	for _, tc := range []struct {
		name, providers, catalog string
		auth                     bool
		want                     []string
	}{
		{"provider restriction", "anthropic", "models: [{name: claude, provider: anthropic, upstream: claude}, {name: other, provider: chatgpt, upstream: other}]", false, []string{"claude"}},
		{"prepared ChatGPT auth", "chatgpt", "models: [{name: codex, provider: chatgpt, upstream: codex}]", true, []string{"codex"}},
		{"mixed providers without ChatGPT auth", "anthropic, chatgpt", "models: [{name: claude, provider: anthropic, upstream: claude}, {name: codex, provider: chatgpt, upstream: codex}]", false, []string{"claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, ref, stateDir, authDir := gatewaySelectionTestState(t, tc.catalog, tc.providers, "")
			if tc.auth {
				path := liteLLMChatGPTAuthStatePath(authDir)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
				require.NoError(t, os.WriteFile(path, []byte("{}"), 0600))
			}
			files, err := prepareLabLiteLLMSidecarFiles(state, stateDir, authDir, ref)
			require.NoError(t, err)
			require.FileExists(t, files.ComposePath)
			data, err := os.ReadFile(liteLLMConfigStatePath(labGatewayDir(stateDir, ref)))
			require.NoError(t, err)
			var generated liteLLMGeneratedConfig
			require.NoError(t, yaml.Unmarshal(data, &generated))
			var names []string
			for _, model := range generated.ModelList {
				names = append(names, model.ModelName)
			}
			require.Equal(t, tc.want, names)
		})
	}
}

func gatewaySelectionTestState(t *testing.T, catalog, providers, selected string) (*RootState, config.LabRef, string, string) {
	t.Helper()
	state := modelCatalogState(t, catalog)
	for name, data := range map[string]string{
		"orchestrators/fixture/manifest.yaml": "name: fixture\nagents: [fixture-agent]\nsettings: []\n",
		"agents/fixture-agent/manifest.yaml":  "name: fixture-agent\nlitellm:\n  providers: [" + providers + "]\n",
	} {
		path := filepath.Join(state.RepoDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(data), 0644))
	}
	if selected != "" {
		path := filepath.Join(state.RepoDir, "orchestrators/fixture/manifest.yaml")
		require.NoError(t, os.WriteFile(path, []byte("name: fixture\nagents: [fixture-agent]\nsettings: [{name: model, default: "+selected+"}]\n"), 0644))
	}
	stateDir, authDir := t.TempDir(), t.TempDir()
	t.Setenv("TAXIWAY_AUTH_DIR", authDir)
	state.Flags.StateDir = stateDir
	state.Driver = driver.NewDockerDriver(stateDir)
	state.Proxy = proxyRuntime{Context: "host", StateDir: t.TempDir(), Port: 4000}
	ref := config.LabRef{Lab: "demo", Orch: "fixture", Driver: "docker"}
	require.NoError(t, writeLabGatewayEnv(stateDir, ref, map[string]string{labLiteLLMAPIKeyEnv: "fixture-key"}))
	return state, ref, stateDir, authDir
}

func modelCatalogState(t *testing.T, catalog string) *RootState {
	t.Helper()
	state := &RootState{RepoDir: t.TempDir()}
	path := liteLLMModelsAssetPath(state)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte(catalog), 0644))
	writeGatewayCallbacks(t, state)
	return state
}

func TestModelCatalogRetiredSelection(t *testing.T) {
	for _, status := range []string{"status: retired", "status: deprecated\n    retirement_date: '2000-01-01'"} {
		t.Run(status, func(t *testing.T) {
			state := modelCatalogState(t, `models:
  - name: old-model
    provider: chatgpt
    upstream: old-model
    `+status+`
    replacement: new-model
  - name: new-model
    provider: chatgpt
    upstream: new-model
`)
			_, err := renderLiteLLMConfig(state, true, false, []string{"old-model"})
			require.ErrorContains(t, err, "retired")
			require.ErrorContains(t, err, "new-model")
		})
	}
}

func TestModelCatalogDefaultExposureExcludesUnavailableModels(t *testing.T) {
	state := modelCatalogState(t, `models:
  - name: active-model
    provider: anthropic
    upstream: active-model
  - name: deprecated-model
    provider: anthropic
    upstream: deprecated-model
    status: deprecated
    retirement_date: '2099-01-01'
  - name: retired-model
    provider: anthropic
    upstream: retired-model
    status: retired
`)
	data, err := renderLiteLLMConfig(state, false, false, nil)
	require.NoError(t, err)
	var generated liteLLMGeneratedConfig
	require.NoError(t, yaml.Unmarshal(data, &generated))
	require.Len(t, generated.ModelList, 1)
	require.Equal(t, "active-model", generated.ModelList[0].ModelName)
	// A still-supported explicit choice must retain its real model identity.
	data, err = renderLiteLLMConfig(state, false, false, []string{"deprecated-model"})
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(data, &generated))
	require.Len(t, generated.ModelList, 1)
	require.Equal(t, "anthropic/deprecated-model", generated.ModelList[0].LiteLLMParams.Model)
}

func TestModelCatalogValidation(t *testing.T) {
	for name, data := range map[string]string{
		"duplicate":        "models: [{name: model, provider: chatgpt, upstream: model}, {name: model, provider: chatgpt, upstream: model}]",
		"status":           "models: [{name: model, provider: chatgpt, upstream: model, status: invented}]",
		"date":             "models: [{name: model, provider: chatgpt, upstream: model, retirement_date: tomorrow}]",
		"missing upstream": "models: [{name: model, provider: chatgpt}]",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseLiteLLMModelCatalog([]byte(data))
			require.Error(t, err)
		})
	}
}

func TestGatewayModelAvailabilityFollowsAgentProvider(t *testing.T) {
	state := providerModelCatalogState(t)
	for _, orch := range []string{"claude-code", "gastown", "codex"} {
		t.Run(orch, func(t *testing.T) {
			models, err := labLiteLLMModelNames(state, config.LabRef{Orch: orch})
			require.NoError(t, err)
			if orch == "codex" {
				require.Contains(t, models, "gpt-6.1-sol")
				require.Contains(t, models, "gpt-6-luna")
				require.NotContains(t, models, "gpt-5.4")
				require.NotContains(t, models, "claude-opus-5-5")
			} else {
				require.Contains(t, models, "claude-opus-5-5")
				require.Contains(t, models, "claude-sonnet-5-5")
				require.Contains(t, models, "claude-haiku-4-5-20251001")
				require.NotContains(t, models, "gpt-6.1-sol")
				require.NotContains(t, models, "claude-sonnet-4-5-20250929")
			}
		})
	}
}

func TestAgentModelNeedsNoOrchestratorOfThatName(t *testing.T) {
	// Only a selected deprecated model is available, so an active one cannot hide a fault.
	for _, tc := range []struct{ name, settings, want string }{
		{"no model setting", "", "agent-model"},
		{"model setting", "settings: [{name: model, default: orch-model}]\n", "orch-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := modelCatalogState(t, `models:
  - {name: agent-model, provider: anthropic, upstream: agent-model, status: deprecated}
  - {name: orch-model, provider: anthropic, upstream: orch-model, status: deprecated}
`)
			for name, data := range map[string]string{
				"orchestrators/other/manifest.yaml": "name: other\nagents: [helper]\n" + tc.settings,
				"agents/helper/manifest.yaml":       "name: helper\nmodel: agent-model\nlitellm: {providers: [anthropic]}\n",
			} {
				path := filepath.Join(state.RepoDir, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(data), 0o644))
			}
			models, err := labLiteLLMModelNames(state, config.LabRef{Orch: "other"})
			require.NoError(t, err)
			require.Equal(t, []string{tc.want}, models)
		})
	}
}

func TestGatewayModelSelectionRejectsUnrelatedProvider(t *testing.T) {
	state := providerModelCatalogState(t)
	_, err := labLiteLLMModelNames(state, config.LabRef{
		Orch: "claude-code", Settings: map[string]string{"model": "gpt-5.5"},
	})
	require.ErrorContains(t, err, "provider")
}

func TestDeprecatedAliasDefaultRemainsRoutable(t *testing.T) {
	state := modelCatalogState(t, `defaults:
  anthropic:
    sonnet: deprecated-sonnet
models:
  - name: opus
    provider: anthropic
    upstream: opus
  - name: deprecated-sonnet
    provider: anthropic
    upstream: deprecated-sonnet
    status: deprecated
    retirement_date: '2099-01-01'
`)
	for name, data := range map[string]string{
		"orchestrators/claude-code/manifest.yaml": "name: claude-code\nagents: [claude-code]\nsettings: [{name: model, default: opus}]\n",
		"agents/claude-code/manifest.yaml":        "name: claude-code\nlitellm:\n  providers: [anthropic]\n",
	} {
		path := filepath.Join(state.RepoDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(data), 0644))
	}
	models, err := labLiteLLMModelNames(state, config.LabRef{Orch: "claude-code"})
	require.NoError(t, err)
	require.Contains(t, models, "deprecated-sonnet")
	data, err := renderLiteLLMConfig(state, false, false, models)
	require.NoError(t, err)
	require.Contains(t, string(data), "anthropic/deprecated-sonnet")
}

func TestClaudeModelAliasesAgreeWithGateway(t *testing.T) {
	repo := providerModelCatalogState(t).RepoDir
	for _, orch := range []string{"claude-code", "gastown"} {
		t.Run(orch, func(t *testing.T) {
			env, err := buildBaseEnv(repo, config.LabRef{
				Orch: orch, Settings: map[string]string{"model": "claude-opus-4-8"},
			})
			require.NoError(t, err)
			require.Equal(t, "claude-opus-4-8", env["TAXIWAY_SET_MODEL"])
			require.Equal(t, "claude-opus-5-5", env["ANTHROPIC_DEFAULT_OPUS_MODEL"])
			require.Equal(t, "claude-sonnet-5-5", env["ANTHROPIC_DEFAULT_SONNET_MODEL"])
			require.Equal(t, "claude-haiku-4-5-20251001", env["ANTHROPIC_DEFAULT_HAIKU_MODEL"])
		})
	}
}

func TestExpiredAnthropicAliasDoesNotBlockCodex(t *testing.T) {
	previous := modelNow
	boundary := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	modelNow = func() time.Time { return boundary.Add(-time.Nanosecond) }
	t.Cleanup(func() { modelNow = previous })
	state := modelCatalogState(t, `defaults:
  anthropic:
    sonnet: old-sonnet
models:
  - {name: old-sonnet, provider: anthropic, upstream: old-sonnet, status: deprecated, retirement_date: '2030-01-01', replacement: new-sonnet}
  - {name: opus, provider: anthropic, upstream: opus}
  - {name: codex, provider: chatgpt, upstream: codex}
`)
	for name, data := range map[string]string{
		"orchestrators/codex/manifest.yaml":       "name: codex\nagents: [codex]\nsettings: [{name: model, default: codex}]\n",
		"agents/codex/manifest.yaml":              "name: codex\nlitellm:\n  providers: [chatgpt]\n",
		"orchestrators/claude-code/manifest.yaml": "name: claude-code\nagents: [claude-code]\nsettings: [{name: model, default: opus}]\n",
		"agents/claude-code/manifest.yaml":        "name: claude-code\nlitellm:\n  providers: [anthropic]\n",
	} {
		path := filepath.Join(state.RepoDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(data), 0644))
	}
	_, err := labModelEnv(state, config.LabRef{Orch: "claude-code"})
	require.NoError(t, err)
	modelNow = func() time.Time { return boundary }
	models, err := labLiteLLMModelNames(state, config.LabRef{Orch: "codex"})
	require.NoError(t, err)
	_, err = renderLiteLLMConfig(state, true, false, models)
	require.NoError(t, err)
	_, err = labModelEnv(state, config.LabRef{Orch: "codex"})
	require.NoError(t, err)
	err = retiredModelError(state, config.LabRef{Orch: "claude-code"})
	require.ErrorContains(t, err, `default anthropic.sonnet: model "old-sonnet" is retired`)
	require.ErrorContains(t, err, "upgrade Taxiway")
	require.NotContains(t, err.Error(), "new-sonnet", "nobody can select it for an alias")
}

func TestOnlyARetiredModelLetsTheCommandsWithoutAModelRun(t *testing.T) {
	const catalog = `models:
  - {name: old, provider: anthropic, upstream: old, status: retired, replacement: new}
  - {name: new, provider: anthropic, upstream: new}
  - {name: codex, provider: chatgpt, upstream: codex}
`
	for _, tc := range []struct {
		args   []string
		runs   string // with the retired model; empty when it is refused
		warned bool
	}{
		{args: []string{"bootstrap", "gastown"}, runs: "bootstrap.sh"},
		{args: []string{"install", "gastown"}, runs: "install.sh"},
		{args: []string{"verify", "gastown"}, runs: "verify.sh"},
		{args: []string{"auth", "gastown"}, runs: "auth.sh"},
		{args: []string{"doctor", "gastown"}, runs: "doctor.sh", warned: true},
		{args: []string{"prepare", "gastown", "--type", "gastown"}, runs: "install.sh", warned: true},
		{args: []string{"up", "gastown", "--type", "gastown"}},
		{args: []string{"gateway", "gastown", "--dry-run"}},
		{args: []string{"start", "gastown"}},
		{args: []string{"start", "gastown", "--dry-run"}},
	} {
		run := func(t *testing.T, model string) (output, ran, remedy string, err error) {
			root, state, mock, stdout, stderr := buildAliasTestRoot(t)
			root.AddCommand(newPrepareCmd(state))
			createAliasLab(t, state, "gastown")
			setClaudeModels(t, state, catalog)
			require.NoError(t, state.Driver.WriteLabRef(context.Background(), idName("gastown"), config.LabRef{
				Lab: "gastown", Orch: "gastown", Driver: "mock", Settings: map[string]string{"model": model},
			}))
			out, errOut, err := execAlias(t, root, stdout, stderr, tc.args...)
			ran = strings.Join(mock.ExecLog, " ")
			for _, request := range mock.InteractiveExecLog {
				ran += " " + strings.Join(request.Argv, " ")
			}
			remedy = "taxiway --state-dir " + shellQuote(state.Flags.StateDir) + " up gastown --type gastown --set model=new"
			return out + errOut, ran, remedy, err
		}
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			output, ran, remedy, err := run(t, "old")
			if tc.runs == "" {
				require.ErrorContains(t, err, `model "old" is retired`)
				require.ErrorContains(t, err, remedy)
				require.Empty(t, ran, "nothing must run before the refusal")
			} else {
				require.NoError(t, err)
				require.Contains(t, ran, tc.runs)
			}
			if tc.warned {
				require.Contains(t, output, "WARN this lab cannot start with its models")
				require.Contains(t, output, remedy)
			}

			_, ran, _, err = run(t, "codex")
			require.ErrorContains(t, err, `model "codex" uses provider "chatgpt", unsupported by gastown`)
			require.Empty(t, ran, "nothing must run before the refusal")
		})
	}
}

func TestRetiredModelOfANewLabAsksForTheSameCommand(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	setClaudeModels(t, state, `models:
  - {name: old, provider: anthropic, upstream: old, status: retired, replacement: new}
  - {name: new, provider: anthropic, upstream: new}
`)

	_, _, err := execAlias(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--set", "model=old")

	require.ErrorContains(t, err, "Run the same command with --set model=new")
}

func TestExpiredAliasDoesNotStopTheGateway(t *testing.T) {
	for command, want := range map[string]string{"gateway": "", "start": "default anthropic.sonnet"} {
		t.Run(command, func(t *testing.T) {
			root, state, _, stdout, stderr := buildAliasTestRoot(t)
			createAliasLab(t, state, "gastown")
			setClaudeModels(t, state, `defaults: {anthropic: {sonnet: old}}
models:
  - {name: old, provider: anthropic, upstream: old, status: deprecated, retirement_date: '2000-01-01'}
  - {name: new, provider: anthropic, upstream: new}
`)

			_, _, err := execAlias(t, root, stdout, stderr, command, "gastown", "--dry-run")

			if want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, want)
			}
		})
	}
}

func TestUpRefusesAnExpiredAliasBeforeItCreatesTheLab(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	setClaudeModels(t, state, `defaults: {anthropic: {sonnet: old}}
models:
  - {name: old, provider: anthropic, upstream: old, status: deprecated, retirement_date: '2000-01-01', replacement: new}
  - {name: new, provider: anthropic, upstream: new}
`)

	_, _, err := execAlias(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")

	require.ErrorContains(t, err, "default anthropic.sonnet")
	exists, err := state.Driver.Exists(context.Background(), idName("gastown"))
	require.NoError(t, err)
	require.False(t, exists)
}

func TestAnExpiredAliasDoesNotStopUpAndRunWhenEveryPhaseIsDone(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	root.AddCommand(newRunCmd(state))
	setAliasRetirement := func(date string) {
		setClaudeModels(t, state, `defaults: {anthropic: {sonnet: old}}
models:
  - {name: old, provider: anthropic, upstream: old, status: deprecated, retirement_date: '`+date+`'}
  - {name: new, provider: anthropic, upstream: new}
`)
	}
	up := []string{"up", "gastown", "--type", "gastown", "--skip-gateway"}
	run := []string{"run", "gastown", "--skip-gateway"}
	setAliasRetirement("2999-01-01")
	_, _, err := execAlias(t, root, stdout, stderr, append(slices.Clone(up), "--skip-auth-check")...)
	require.NoError(t, err)
	require.Contains(t, mock.ExecLog, "start.sh")
	setAliasRetirement("2000-01-01")

	for _, command := range [][]string{up, run} {
		mock.ExecLog = nil
		_, _, err := execAlias(t, root, stdout, stderr, append(slices.Clone(command), "--skip-auth-check")...)
		require.NoError(t, err)
		require.NotContains(t, mock.ExecLog, "start.sh")

		_, _, err = execAlias(t, root, stdout, stderr, append(slices.Clone(command), "--skip-auth-check=false")...)
		require.ErrorContains(t, err, "default anthropic.sonnet", "the auth phase must run")
	}

	require.NoError(t, state.Driver.Stop(context.Background(), idName("gastown")))
	for _, command := range [][]string{up, run} {
		_, _, err = execAlias(t, root, stdout, stderr, append(slices.Clone(command), "--skip-auth-check")...)
		require.ErrorContains(t, err, "default anthropic.sonnet", "the start phase must run")
		require.False(t, labRuns(context.Background(), state, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}), "the refusal must come first")
	}
}

func TestRetiredModelThatNobodyCanChangeAsksForAnUpgrade(t *testing.T) {
	state, ref, _, _ := gatewaySelectionTestState(t, "models: [{name: old, provider: anthropic, upstream: old, status: retired}]", "anthropic", "")
	manifest := filepath.Join(state.RepoDir, "agents/fixture-agent/manifest.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("name: fixture-agent\nmodel: old\nlitellm:\n  providers: [anthropic]\n"), 0o644))

	_, err := labLiteLLMModelNames(state, ref)

	require.ErrorContains(t, err, "upgrade Taxiway")
	require.NotContains(t, err.Error(), "--set model=")
}

// setClaudeModels gives the gastown fixture one Claude Code agent and this catalog.
func setClaudeModels(t *testing.T, state *RootState, catalog string) {
	t.Helper()
	setManifest(t, state, "gastown", "name: gastown\nagents: [claude-code]\nsettings: [{name: model, default: new}]\n")
	writeAgentManifest(t, state, "claude-code", "name: claude-code\nlitellm:\n  providers: [anthropic]\n")
	for _, script := range []string{"install.sh", "verify.sh", "auth.sh", "doctor.sh"} {
		addAgentScript(t, state, "claude-code", script)
	}
	path := liteLLMModelsAssetPath(state)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(catalog), 0o644))
}

func TestAnthropicAPIKeyRouteIncludesProtocolShim(t *testing.T) {
	state := modelCatalogState(t, "models: [{name: api-model, provider: anthropic, upstream: api-model, api_key: os.environ/ANTHROPIC_API_KEY}]")
	data, err := renderLiteLLMConfig(state, false, false, nil)
	require.NoError(t, err)
	require.Contains(t, string(data), "anthropic_protocol.proxy_handler_instance")
}

// Logic fixtures intentionally do not read the evolving shipped catalog.
func providerModelCatalogState(t *testing.T) *RootState {
	t.Helper()
	previous := modelNow
	modelNow = func() time.Time { return time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { modelNow = previous })
	state := modelCatalogState(t, `defaults:
  anthropic:
    opus: claude-opus-5-5
    sonnet: claude-sonnet-5-5
    haiku: claude-haiku-4-5-20251001
models:
  - {name: gpt-6.1-sol, provider: chatgpt, upstream: gpt-6.1-sol, api: responses}
  - {name: gpt-6-astra, provider: chatgpt, upstream: gpt-6-astra, api: responses}
  - {name: gpt-6-luna, provider: chatgpt, upstream: gpt-6-luna, api: responses}
  - {name: gpt-5.6-sol, provider: chatgpt, upstream: gpt-5.6-sol, api: responses}
  - {name: gpt-5.5, provider: chatgpt, upstream: gpt-5.5, status: deprecated, retirement_date: '2026-10-14'}
  - {name: gpt-5.4, provider: chatgpt, upstream: gpt-5.4, status: retired}
  - {name: claude-opus-5, provider: anthropic, forward_client_headers: true, upstream: claude-opus-5}
  - {name: claude-sonnet-5, provider: anthropic, forward_client_headers: true, upstream: claude-sonnet-5}
  - {name: claude-opus-5-5, provider: anthropic, forward_client_headers: true, upstream: claude-opus-5-5}
  - {name: claude-opus-4-8, provider: anthropic, forward_client_headers: true, upstream: claude-opus-4-8}
  - {name: claude-sonnet-5-5, provider: anthropic, forward_client_headers: true, upstream: claude-sonnet-5-5}
  - {name: claude-sonnet-4-6, provider: anthropic, forward_client_headers: true, upstream: claude-sonnet-4-6}
  - {name: claude-haiku-4-5-20251001, provider: anthropic, forward_client_headers: true, upstream: claude-haiku-4-5-20251001}
  - {name: claude-sonnet-4-5-20250929, provider: anthropic, forward_client_headers: true, upstream: claude-sonnet-4-5-20250929, status: deprecated}
`)
	for name, data := range map[string]string{
		"orchestrators/codex/manifest.yaml":       "name: codex\nagents: [codex]\nsettings: [{name: model, default: gpt-6.1-sol}]\n",
		"agents/codex/manifest.yaml":              "name: codex\nlitellm:\n  providers: [chatgpt]\n",
		"orchestrators/claude-code/manifest.yaml": "name: claude-code\nagents: [claude-code]\nsettings: [{name: model, default: claude-opus-5-5}]\n",
		"orchestrators/gastown/manifest.yaml":     "name: gastown\nagents: [claude-code]\nsettings: [{name: model, default: claude-opus-5-5}]\n",
		"agents/claude-code/manifest.yaml":        "name: claude-code\nlitellm:\n  providers: [anthropic]\n",
	} {
		path := filepath.Join(state.RepoDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(data), 0644))
	}
	return state
}
func TestShippedManifestModelsAreSelectableToday(t *testing.T) {
	repo := filepath.Join("..", "..")
	for _, orch := range []string{"codex", "claude-code", "gastown", "gascity"} {
		_, err := labModelEnv(&RootState{RepoDir: repo}, config.LabRef{Orch: orch})
		require.NoError(t, err, "shipped %s defaults need explicit migration", orch)
	}
}

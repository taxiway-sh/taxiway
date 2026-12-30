package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/envfile"
	"github.com/taxiway-sh/taxiway/internal/modelcatalog"
)

const (
	labLiteLLMAPIKeyEnv            = "TAXIWAY_LITELLM_API_KEY"
	labLiteLLMBaseURLEnv           = "TAXIWAY_LITELLM_BASE_URL"
	labLangfuseProjectIDEnv        = "LANGFUSE_PROJECT_ID"
	labLangfuseProjectNameEnv      = "LANGFUSE_PROJECT_NAME"
	labLangfuseProjectPublicKeyEnv = "LANGFUSE_PUBLIC_KEY"
	labLangfuseProjectSecretKeyEnv = "LANGFUSE_SECRET_KEY"
)

type labLiteLLMSidecarFiles struct {
	ComposePath string
	Project     string
	Service     string
	DBService   string
}

type labLiteLLMRoute struct {
	Lab     string
	Service string
	Host    string
	Project string
}

type labLiteLLMSidecarStatus struct {
	Lab         string
	Project     string
	ComposePath string
}

var (
	ensureLabLiteLLMSidecarForUp = ensureLabLiteLLMSidecar
	stopLabLiteLLMSidecarForDown = stopLabLiteLLMSidecar
	// Tests replace it to observe the check made before agents start.
	warnLabGatewayOutdatedForStart = warnLabGatewayOutdated
)

func labGatewayEnvPath(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, config.LabDirOf(idName(ref.Lab)), "gateway", "env")
}

func labGatewayDir(stateDir string, ref config.LabRef) string {
	return filepath.Join(stateDir, config.LabDirOf(idName(ref.Lab)), "gateway")
}

func labLiteLLMBaseURL(state *RootState, ref config.LabRef) string {
	return fmt.Sprintf("http://%s:%d", config.LabLiteLLMInternalHost(ref.Lab), state.proxyRuntime().Port)
}

func ensureLabGatewayEnv(state *RootState, ref config.LabRef) error {
	proxy, err := state.ensureProxyRuntime()
	if err != nil {
		return err
	}
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	values, err := readLabGatewayEnv(stateDir, ref)
	if err != nil {
		return err
	}

	changed := false
	if values[labLiteLLMAPIKeyEnv] == "" {
		key, err := generateSecret(24)
		if err != nil {
			return fmt.Errorf("generate lab LiteLLM key: %w", err)
		}
		values[labLiteLLMAPIKeyEnv] = "sk-taxiway-" + key
		changed = true
	}

	baseURL := fmt.Sprintf("http://%s:%d", config.LabLiteLLMInternalHost(ref.Lab), proxy.Port)
	if values[labLiteLLMBaseURLEnv] != baseURL {
		values[labLiteLLMBaseURLEnv] = baseURL
		changed = true
	}

	if !changed {
		return nil
	}
	return writeLabGatewayEnv(stateDir, ref, values)
}

// ensureLabLiteLLMSidecar brings the lab's gateway up. A running gateway restarts if
// its Compose definition changed, such as its image or key. A change in the mounted
// files alone, such as the model list, also takes a restart, which can interrupt agents
// at work, so it needs applyConfig: without it, the gateway keeps its own list and the
// command that applies the current one is printed.
func ensureLabLiteLLMSidecar(ctx context.Context, state *RootState, ref config.LabRef, applyConfig bool) error {
	if state.Flags.DryRun || state.Driver.Name() == "mock" {
		return nil
	}
	if _, err := state.ensureProxyRuntime(); err != nil {
		return err
	}
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	plan, err := planLabLiteLLMSidecar(state, stateDir, authStateDir(state), ref)
	if err != nil {
		return err
	}
	files := plan.Files
	gateway, err := plan.runningState(ctx)
	if err != nil {
		return err
	}
	restart := gateway == labGatewayRedefined || applyConfig && (gateway == labGatewayOutdated || gateway == labGatewayUnknown)
	// The files must keep describing the gateway that runs.
	leaveRunning := !restart && (gateway == labGatewayOutdated || gateway == labGatewayUnknown)
	if leaveRunning {
		reportLabGatewayLeftRunning(os.Stderr, state, ref.Lab, gateway)
	}
	if !leaveRunning || plan.filesMissing() {
		if gateway != labGatewayCurrent {
			if err := plan.markApplying(); err != nil {
				return err
			}
		}
		if err := plan.write(); err != nil {
			return err
		}
	}
	proxyDir := state.proxyRuntime().StateDir
	if _, err := ensureProxyConfigForState(state, stateDir, proxyDir); err != nil {
		return err
	}
	warnLowDockerMemory(ctx, state, os.Stderr)
	if _, _, err := ensureProxyRunning(state, proxyDir); err != nil {
		return err
	}
	args := []string{"up", "-d"}
	switch {
	case restart:
		reportLabGatewayRestart(os.Stderr, ref.Lab)
		// Compose can find nothing to change although the gateway loaded other files:
		// a command was cut, then the container was started again by hand. Only the
		// named service is forced; Compose still starts its database first.
		args = append(args, "--force-recreate", files.Service)
	case leaveRunning:
		args = append(args, files.DBService)
	default:
		// Compose also replaces a container whose image was pulled again.
		args = append(args, files.DBService, files.Service)
	}
	if err := composeProjectCmd(files.Project, filepath.Dir(files.ComposePath), "", []string{files.ComposePath}, args...).Run(); err != nil {
		return fmt.Errorf("start lab LiteLLM sidecar: %w", err)
	}
	if !leaveRunning {
		if err := plan.markApplied(); err != nil {
			return err
		}
	}
	if err := connectProxyToNetwork(state, files.Project+"_default"); err != nil {
		return err
	}
	if err := waitForLabLiteLLMSidecarReady(ctx, files.Project, files.Service); err != nil {
		return err
	}
	warnLabLiteLLMUnpricedModels(ctx, os.Stdout, plan.container())
	if _, err := ensureProxyConfigForState(state, stateDir, proxyDir); err != nil {
		return err
	}
	if err := reloadProxy(state); err != nil {
		return err
	}
	return nil
}

func waitForLabLiteLLMSidecarReady(ctx context.Context, project, service string) error {
	return waitForLabLiteLLMSidecarReadyWithTimeout(ctx, project, service, 5*time.Minute, 2*time.Second)
}

func waitForLabLiteLLMSidecarReadyWithTimeout(ctx context.Context, project, service string, timeout, pollInterval time.Duration) error {
	container := project + "-" + service + "-1"
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, "docker", "exec", container, "python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:4000/health/liveliness', timeout=2).read()")
		_, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return labLiteLLMSidecarWaitError(container, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// LiteLLM downloads its price map at startup and falls back to the map bundled
// in its image. A model priced in neither is recorded in Langfuse with cost 0.
func warnLabLiteLLMUnpricedModels(ctx context.Context, w io.Writer, container string) {
	script := "import os, urllib.request; print(urllib.request.urlopen(urllib.request.Request(" +
		"'http://127.0.0.1:4000/model/info', headers={'Authorization': 'Bearer ' + os.environ['LITELLM_MASTER_KEY']}), timeout=10).read().decode())"
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "exec", container, "python", "-c", script).Output()
	if err == nil {
		var unpriced []string
		if unpriced, err = unpricedLiteLLMModels(out); err == nil {
			for _, name := range unpriced {
				fmt.Fprintf(w, "  WARN model %s has no LiteLLM price; its Langfuse cost will be 0\n", name)
			}
			return
		}
	}
	fmt.Fprintf(w, "  WARN could not read LiteLLM model prices: %v\n", err)
}

func unpricedLiteLLMModels(modelInfo []byte) ([]string, error) {
	var info struct {
		Data []struct {
			ModelName string `json:"model_name"`
			ModelInfo struct {
				InputCostPerToken  *float64 `json:"input_cost_per_token"`
				OutputCostPerToken *float64 `json:"output_cost_per_token"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if err := json.Unmarshal(modelInfo, &info); err != nil {
		return nil, err
	}
	var unpriced []string
	for _, model := range info.Data {
		in, out := model.ModelInfo.InputCostPerToken, model.ModelInfo.OutputCostPerToken
		if in == nil || out == nil || *in <= 0 || *out <= 0 {
			unpriced = append(unpriced, model.ModelName)
		}
	}
	sort.Strings(unpriced)
	return unpriced, nil
}

func labLiteLLMSidecarWaitError(container string, lastErr error) error {
	return fmt.Errorf("wait for lab LiteLLM sidecar %s: %v", container, lastErr)
}

func removeLabLiteLLMSidecar(ctx context.Context, state *RootState, ref config.LabRef) error {
	_ = ctx
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	labDir := labGatewayDir(stateDir, ref)
	composePath := filepath.Join(labDir, "litellm.compose.yml")

	if _, err := os.Stat(labDir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stat lab LiteLLM sidecar state: %w", err)
	}

	if state.Driver.Name() != "mock" {
		runtime := state.proxyRuntime()
		_ = disconnectProxyFromNetwork(state, labLiteLLMComposeProject(runtime.Context, runtime.ContextID, ref.Lab)+"_default")
		if _, err := os.Stat(composePath); err == nil {
			if err := labLiteLLMSidecarDownCmd(state, labDir, composePath, ref, true).Run(); err != nil {
				return fmt.Errorf("stop lab LiteLLM sidecar: %w", err)
			}
		} else if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("stat lab LiteLLM sidecar compose: %w", err)
		}
	}

	if err := os.RemoveAll(labDir); err != nil {
		return fmt.Errorf("remove lab LiteLLM sidecar state: %w", err)
	}
	proxyDir := state.proxyRuntime().StateDir
	if _, err := ensureProxyConfigForState(state, stateDir, proxyDir); err != nil {
		return err
	}
	if state.Driver.Name() != "mock" {
		if action, err := reconcileProxyLifecycle(state, proxyDir); err != nil {
			return err
		} else if action == "running" {
			if err := reloadProxy(state); err != nil {
				return err
			}
		}
	}
	return nil
}

func stopLabLiteLLMSidecar(ctx context.Context, state *RootState, ref config.LabRef) error {
	_ = ctx
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	labDir := labGatewayDir(stateDir, ref)
	composePath := filepath.Join(labDir, "litellm.compose.yml")

	if _, err := os.Stat(composePath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stat lab LiteLLM sidecar compose: %w", err)
	}
	if state.Driver.Name() == "mock" || state.Flags.DryRun {
		return nil
	}
	if _, err := state.ensureProxyRuntime(); err != nil {
		return err
	}
	if err := labLiteLLMSidecarStopCmd(state, labDir, composePath, ref).Run(); err != nil {
		return fmt.Errorf("stop lab LiteLLM sidecar: %w", err)
	}
	if err := reconcileProxyAfterLabSidecarStop(state); err != nil {
		return err
	}
	return nil
}

func reconcileProxyAfterLabSidecarStop(state *RootState) error {
	proxyDir := state.proxyRuntime().StateDir
	if !proxyGeneratedStateExists(proxyDir) {
		return nil
	}
	_, err := reconcileProxyLifecycle(state, proxyDir)
	return err
}

func labLiteLLMSidecarStopCmd(state *RootState, labDir, composePath string, ref config.LabRef) *exec.Cmd {
	runtime := state.proxyRuntime()
	project := labLiteLLMComposeProject(runtime.Context, runtime.ContextID, ref.Lab)
	return composeProjectCmd(project, labDir, "", []string{composePath}, "stop")
}

func labLiteLLMSidecarDownCmd(state *RootState, labDir, composePath string, ref config.LabRef, removeVolumes bool) *exec.Cmd {
	args := []string{"down"}
	if removeVolumes {
		args = append(args, "-v")
	}
	runtime := state.proxyRuntime()
	project := labLiteLLMComposeProject(runtime.Context, runtime.ContextID, ref.Lab)
	return composeProjectCmd(project, labDir, "", []string{composePath}, args...)
}

// labLiteLLMComposeTemplate is part of the configuration that identifies a
// gateway (see labGatewayFingerprint): it must hold no credential.
const labLiteLLMComposeTemplate = `services:
  %[1]s:
    image: postgres:17
    restart: unless-stopped
    environment:
      POSTGRES_USER: litellm
      POSTGRES_PASSWORD: %[12]s
      POSTGRES_DB: litellm
    volumes:
      - %[1]s_data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U litellm"]
      interval: 5s
      timeout: 3s
      retries: 10
    networks:
      default:
        aliases:
          - %[8]s

  %[2]s:
    labels:
      %[13]s: "%[14]s"
    image: litellm/litellm:1.103.2
    extra_hosts:
      - host.docker.internal:host-gateway
    depends_on:
      %[1]s:
        condition: service_healthy
    volumes:
      - ./litellm_config.yaml:/app/config.yaml:ro
      - %[5]s:/app/codex_session_mapper.py:ro
      - %[10]s:/app/anthropic_protocol.py:ro
      - %[11]s:/app/chatgpt_pricing.py:ro
      - %[6]s:/app/chatgpt_token
    command: ["--config", "/app/config.yaml", "--port", "4000"]
    environment:
      LITELLM_MASTER_KEY: %[3]s
      DATABASE_URL: postgresql://litellm:%[12]s@%[8]s:5432/litellm
%[7]s
      CHATGPT_AUTH_FILE: /app/chatgpt_token/auth.json
    networks:
      default:
        aliases:
          - %[9]s

volumes:
  %[1]s_data:

networks:
  default:
    name: %[4]s
`

// labLiteLLMDatabasePassword is the same for every lab and is not a secret. The
// database publishes no port on the host.
const labLiteLLMDatabasePassword = "litellm"

// labLiteLLMSidecarPlan is the gateway that the lab's settings, the model
// catalog and the credentials ask for. Making one writes nothing.
type labLiteLLMSidecarPlan struct {
	Files      labLiteLLMSidecarFiles
	ConfigHash string

	ref         config.LabRef
	labStateDir string
	tokenDir    string
	config      []byte
	compose     string
	route       labLiteLLMRoute
}

func (plan labLiteLLMSidecarPlan) container() string {
	return plan.Files.Project + "-" + plan.Files.Service + "-1"
}

func planLabLiteLLMSidecar(state *RootState, labStateDir, authDir string, ref config.LabRef) (labLiteLLMSidecarPlan, error) {
	values, err := readLabGatewayEnv(labStateDir, ref)
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	liteLLMKey := values[labLiteLLMAPIKeyEnv]
	if liteLLMKey == "" {
		return labLiteLLMSidecarPlan{}, fmt.Errorf("lab LiteLLM key missing for %s", ref.Lab)
	}
	langfusePublicKey := values[labLangfuseProjectPublicKeyEnv]
	langfuseSecretKey := values[labLangfuseProjectSecretKeyEnv]
	langfuseEnabled := langfusePublicKey != "" && langfuseSecretKey != ""

	runtime := state.proxyRuntime()
	project := labLiteLLMComposeProject(runtime.Context, runtime.ContextID, ref.Lab)
	service := "litellm"
	dbService := "postgres"
	routeService := labGatewayDNSAlias(runtime, ref.Lab, service)
	dbAlias := labGatewayDNSAlias(runtime, ref.Lab, dbService)
	includeCodexModels := false
	if _, err := os.Stat(liteLLMChatGPTAuthStatePath(authDir)); err == nil {
		includeCodexModels = true
	} else if err != nil && !os.IsNotExist(err) {
		return labLiteLLMSidecarPlan{}, fmt.Errorf("stat LiteLLM ChatGPT auth: %w", err)
	}
	callbacks := map[string]string{
		"codex_session_mapper": liteLLMCodexSessionMapperAssetPath(state),
		"anthropic_protocol":   liteLLMAnthropicProtocolAssetPath(state),
		"chatgpt_pricing":      liteLLMChatGPTPricingAssetPath(state),
	}
	agentCallbacks, err := labAgentCallbacks(state, ref, callbacks)
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	models, err := labLiteLLMModelNames(state, ref)
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	models, err = labModelsWithAvailableAuth(state, ref, models, includeCodexModels)
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	proxy, err := state.resolveProxyRuntime()
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	generated, err := generateLiteLLMConfig(state, includeCodexModels, agentCallbacks, models)
	if err != nil {
		return labLiteLLMSidecarPlan{}, fmt.Errorf("lab %q (orchestrator %q): %w", ref.Lab, ref.Orch, err)
	}
	liteLLMConfig, err := generated.render()
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	fingerprint, err := newLabGatewayFingerprint(generated, callbacks)
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}
	tokenDir := liteLLMChatGPTTokenStateDir(authDir)
	fingerprint.Mounts = []string{callbacks["codex_session_mapper"], callbacks["anthropic_protocol"], callbacks["chatgpt_pricing"], tokenDir}

	langfuseEnv := ""
	if langfuseEnabled {
		fingerprint.Tracing = true
		fingerprint.TracingEndpoint = countedEndpoint(proxy.InternalLangfuseBaseURL())
		langfuseEnv = fmt.Sprintf(`      LANGFUSE_PUBLIC_KEY: %s
      LANGFUSE_SECRET_KEY: %s
      LANGFUSE_OTEL_HOST: %s
`, langfusePublicKey, langfuseSecretKey, proxy.InternalLangfuseBaseURL())
	}
	configHash, err := fingerprint.hash()
	if err != nil {
		return labLiteLLMSidecarPlan{}, err
	}

	compose := fmt.Sprintf(labLiteLLMComposeTemplate, dbService, service, liteLLMKey, project+"_default", callbacks["codex_session_mapper"], tokenDir, langfuseEnv, dbAlias, routeService, callbacks["anthropic_protocol"], callbacks["chatgpt_pricing"], labLiteLLMDatabasePassword, labGatewayConfigLabel, configHash)

	return labLiteLLMSidecarPlan{
		Files: labLiteLLMSidecarFiles{
			ComposePath: filepath.Join(labGatewayDir(labStateDir, ref), "litellm.compose.yml"),
			Project:     project,
			Service:     service,
			DBService:   dbService,
		},
		ConfigHash:  configHash,
		ref:         ref,
		labStateDir: labStateDir,
		tokenDir:    tokenDir,
		config:      liteLLMConfig,
		compose:     compose,
		route:       labLiteLLMRoute{Lab: ref.Lab, Service: routeService, Project: project},
	}, nil
}

func (plan labLiteLLMSidecarPlan) write() error {
	labDir := filepath.Dir(plan.Files.ComposePath)
	if err := os.MkdirAll(labDir, 0o700); err != nil {
		return fmt.Errorf("create lab LiteLLM sidecar dir: %w", err)
	}
	// Compose mounts this directory. When it is missing, Docker creates it, as root on
	// Linux, and taxiway credentials codex can then not write in it.
	if err := os.MkdirAll(plan.tokenDir, 0o700); err != nil {
		return fmt.Errorf("create LiteLLM ChatGPT auth directory: %w", err)
	}
	if err := writeLiteLLMConfig(labDir, plan.config); err != nil {
		return err
	}
	if err := os.WriteFile(plan.Files.ComposePath, []byte(plan.compose), 0o600); err != nil {
		return fmt.Errorf("write lab LiteLLM compose: %w", err)
	}
	return writeLabLiteLLMRoute(plan.labStateDir, plan.ref, plan.route)
}

func labLiteLLMModelNames(state *RootState, ref config.LabRef) ([]string, error) {
	_, models, err := resolveLabModels(state, ref)
	return models, err
}

func resolveLabModels(state *RootState, ref config.LabRef) (modelcatalog.Catalog, []string, error) {
	var catalog modelcatalog.Catalog
	var models []string
	selectable := false // with `--set model=`
	seen := map[string]bool{}
	add := func(model string) {
		if model == "" || seen[model] {
			return
		}
		seen[model] = true
		models = append(models, model)
	}

	orchManifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil {
		return catalog, nil, err
	}
	if orchManifest != nil {
		for _, setting := range orchManifest.Settings {
			if setting.Name == "model" {
				selectable = true
				add(cmp.Or(ref.Settings["model"], setting.Default))
				break
			}
		}
	}
	if len(models) == 0 {
		for _, agent := range manifestAgents(orchManifest) {
			agentManifest, err := config.LoadAgentManifest(state.RepoDir, agent)
			if err != nil {
				return catalog, nil, err
			}
			if agentManifest != nil {
				add(agentManifest.Model)
			}
		}
	}
	if orchManifest == nil {
		return catalog, models, nil
	}
	providers, err := orchestratorModelProviders(state, orchManifest)
	if err != nil {
		return catalog, nil, err
	}
	if len(providers) == 0 {
		return catalog, models, nil
	}
	data, err := os.ReadFile(liteLLMModelsAssetPath(state))
	if err != nil {
		return catalog, nil, fmt.Errorf("reading LiteLLM model catalog: %w", err)
	}
	catalog, err = parseLiteLLMModelCatalog(data)
	if err != nil {
		return catalog, nil, err
	}
	// Alias defaults are explicit choices too. Keep them routable until their
	// announced retirement, even when they leave automatic active exposure.
	aliasModels := map[string]bool{}
	for provider, aliases := range catalog.Defaults {
		if providers[provider] {
			for _, name := range aliases {
				aliasModels[name] = true
			}
		}
	}
	byName := map[string]modelcatalog.Model{}
	for _, model := range catalog.Models {
		byName[model.Name] = model
	}
	for _, name := range models {
		model, found := byName[name]
		if !found {
			return catalog, nil, fmt.Errorf("unknown LiteLLM model %q", name)
		}
		if !providers[model.Provider] {
			return catalog, nil, fmt.Errorf("model %q uses provider %q, unsupported by %s", name, model.Provider, ref.Orch)
		}
		if err := model.SelectionError(modelNow()); err != nil {
			if !selectable {
				return catalog, nil, retiredInThisReleaseError(name)
			}
			choice := "model=" + cmp.Or(model.Replacement, "<model>")
			_, saved, refErr := config.ReadLabRef(config.StateDir(state.Flags.StateDir, state.RepoDir), idName(ref.Lab))
			if refErr != nil || !saved {
				return catalog, nil, fmt.Errorf("%w\n  Run the same command with --set %s", err, choice)
			}
			return catalog, nil, fmt.Errorf("%w\n  Run: %s", err, upCommand(taxiwayCommand(state), ref, "--set", choice))
		}
	}

	for _, model := range catalog.Models {
		if providers[model.Provider] && (model.StatusAt(modelNow()) == "active" || (aliasModels[model.Name] && model.StatusAt(modelNow()) != "retired")) {
			add(model.Name)
		}
	}
	if len(models) == 0 {
		var excluded []string
		for _, model := range catalog.Models {
			reason := "not selected: provider " + model.Provider + " is not used by this orchestrator"
			if providers[model.Provider] {
				reason = model.StatusAt(modelNow())
				if reason == "deprecated" {
					reason += " (explicit selection required)"
				}
			}
			excluded = append(excluded, model.Name+": "+reason)
		}
		return catalog, nil, labModelSelectionError(ref, providers, excluded)
	}
	return catalog, models, nil
}

func orchestratorModelProviders(state *RootState, manifest *config.OrchManifest) (map[string]bool, error) {
	providers := map[string]bool{}
	for _, agent := range manifestAgents(manifest) {
		manifest, err := config.LoadAgentManifest(state.RepoDir, agent)
		if err != nil {
			return nil, err
		}
		if manifest != nil && manifest.LiteLLM != nil {
			for _, provider := range manifest.LiteLLM.Providers {
				providers[provider] = true
			}
		}
	}
	return providers, nil
}

func labModelSelectionError(ref config.LabRef, providers map[string]bool, excluded []string) error {
	return fmt.Errorf("lab %q (orchestrator %q, providers: %s): %w", ref.Lab, ref.Orch, providerNames(providers), noUsableLiteLLMModels(excluded))
}

func providerNames(providers map[string]bool) string {
	names := make([]string, 0, len(providers))
	for provider := range providers {
		names = append(names, provider)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// A generic renderer can describe an explicitly selected ChatGPT route before
// credentials exist. A running lab must never expose that route without its
// prepared authentication file.
func labModelsWithAvailableAuth(state *RootState, ref config.LabRef, selected []string, includeChatGPT bool) ([]string, error) {
	data, err := os.ReadFile(liteLLMModelsAssetPath(state))
	if err != nil {
		return nil, fmt.Errorf("reading LiteLLM model catalog: %w", err)
	}
	catalog, err := parseLiteLLMModelCatalog(data)
	if err != nil {
		return nil, err
	}
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil {
		return nil, err
	}
	providers, err := orchestratorModelProviders(state, manifest)
	if err != nil {
		return nil, err
	}
	byName := map[string]modelcatalog.Model{}
	candidates := selected
	for _, model := range catalog.Models {
		byName[model.Name] = model
		if len(selected) == 0 {
			candidates = append(candidates, model.Name)
		}
	}
	if len(providers) == 0 {
		for _, model := range catalog.Models {
			providers[model.Provider] = true
		}
	}
	const codexAuth = "ChatGPT credentials are missing; run: taxiway credentials codex"
	if chosen := ref.Settings["model"]; byName[chosen].Provider == "chatgpt" && !includeChatGPT {
		return nil, fmt.Errorf("lab %q (orchestrator %q): model %q cannot be used: %s", ref.Lab, ref.Orch, chosen, codexAuth)
	}
	var available, excluded []string
	missingAuth := 0
	for _, name := range candidates {
		model, found := byName[name]
		if !found {
			// Leave unknown selections to the renderer's normal validation.
			available = append(available, name)
			continue
		}
		if len(selected) == 0 && model.StatusAt(modelNow()) != "active" {
			excluded = append(excluded, name+": "+model.StatusAt(modelNow()))
		} else if model.Provider == "chatgpt" && !includeChatGPT {
			missingAuth++
			excluded = append(excluded, name+": missing ChatGPT auth (run taxiway credentials codex)")
		} else {
			available = append(available, name)
		}
	}
	if len(available) == 0 {
		if missingAuth > 0 && missingAuth == len(excluded) {
			// Another model or a change to the catalog would not help.
			return nil, fmt.Errorf("lab %q (orchestrator %q, providers: %s): no usable LiteLLM models: %s", ref.Lab, ref.Orch, providerNames(providers), codexAuth)
		}
		return nil, labModelSelectionError(ref, providers, excluded)
	}
	return available, nil
}

// labAgentCallbacks returns the LiteLLM callbacks that the manifests of the lab's agents
// declare. The gateway only mounts the available ones.
func labAgentCallbacks(state *RootState, ref config.LabRef, available map[string]string) ([]string, error) {
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil {
		return nil, err
	}
	var callbacks []string
	for _, agent := range manifestAgents(manifest) {
		agentManifest, err := config.LoadAgentManifest(state.RepoDir, agent)
		if err != nil {
			return nil, err
		}
		if agentManifest == nil || agentManifest.LiteLLM == nil {
			continue
		}
		for _, callback := range agentManifest.LiteLLM.Callbacks {
			if available[callback] == "" {
				return nil, fmt.Errorf("agents/%s/manifest.yaml: unknown LiteLLM callback %q", agent, callback)
			}
			callbacks = append(callbacks, callback)
		}
	}
	return callbacks, nil
}

func readLabGatewayEnv(stateDir string, ref config.LabRef) (map[string]string, error) {
	path := labGatewayEnvPath(stateDir, ref)
	values, err := envfile.Load(path)
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read lab gateway env: %w", err)
	}
	return values, nil
}

func writeLabGatewayEnv(stateDir string, ref config.LabRef, values map[string]string) error {
	path := labGatewayEnvPath(stateDir, ref)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create lab gateway state: %w", err)
	}

	var out strings.Builder
	for _, key := range envfile.SortedKeys(values) {
		if values[key] == "" {
			continue
		}
		fmt.Fprintf(&out, "%s=%s\n", key, values[key])
	}
	if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
		return fmt.Errorf("write lab gateway env: %w", err)
	}
	return nil
}

func labLiteLLMRoutePath(stateDir string, ref config.LabRef) string {
	return filepath.Join(labGatewayDir(stateDir, ref), "route.env")
}

func writeLabLiteLLMRoute(stateDir string, ref config.LabRef, route labLiteLLMRoute) error {
	path := labLiteLLMRoutePath(stateDir, ref)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create lab LiteLLM route dir: %w", err)
	}
	if route.Host == "" {
		route.Host = labLiteLLMHost(route.Lab)
	}
	content := fmt.Sprintf("LAB=%s\nSERVICE=%s\nHOST=%s\nPROJECT=%s\n", route.Lab, route.Service, route.Host, route.Project)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write lab LiteLLM route: %w", err)
	}
	return nil
}

func readLabLiteLLMRoute(stateDir string, ref config.LabRef) (labLiteLLMRoute, error) {
	values, err := envfile.Load(labLiteLLMRoutePath(stateDir, ref))
	if err != nil {
		return labLiteLLMRoute{}, err
	}
	return labLiteLLMRoute{Lab: values["LAB"], Service: values["SERVICE"], Host: values["HOST"], Project: values["PROJECT"]}, nil
}

func readLabLiteLLMRoutes(stateDir string) ([]labLiteLLMRoute, error) {
	entries, err := os.ReadDir(stateDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read lab LiteLLM routes: %w", err)
	}
	var routes []labLiteLLMRoute
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		values, err := envfile.Load(filepath.Join(stateDir, entry.Name(), "gateway", "route.env"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if values["LAB"] == "" || values["SERVICE"] == "" {
			continue
		}
		routes = append(routes, labLiteLLMRoute{Lab: values["LAB"], Service: values["SERVICE"], Host: values["HOST"], Project: values["PROJECT"]})
	}
	sort.Slice(routes, func(i, j int) bool {
		return routes[i].Lab < routes[j].Lab
	})
	return routes, nil
}

func readLabLiteLLMSidecarStatuses(stateDir string) ([]labLiteLLMSidecarStatus, error) {
	entries, err := os.ReadDir(stateDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read lab LiteLLM sidecars: %w", err)
	}

	var statuses []labLiteLLMSidecarStatus
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		labGatewayDir := filepath.Join(stateDir, entry.Name(), "gateway")
		composePath := filepath.Join(labGatewayDir, "litellm.compose.yml")
		if _, err := os.Stat(composePath); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("stat lab LiteLLM compose: %w", err)
		}

		lab := entry.Name()
		project := ""
		values, err := envfile.Load(filepath.Join(labGatewayDir, "route.env"))
		if err == nil && values["LAB"] != "" {
			lab = values["LAB"]
			project = values["PROJECT"]
		} else if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if project == "" {
			project = labLiteLLMComposeProject("host", "", lab)
		}

		statuses = append(statuses, labLiteLLMSidecarStatus{
			Lab:         lab,
			Project:     project,
			ComposePath: composePath,
		})
	}

	sort.Slice(statuses, func(i, j int) bool {
		return statuses[i].Lab < statuses[j].Lab
	})
	return statuses, nil
}

func labLiteLLMSlug(lab string) string {
	lower := strings.ToLower(lab)
	re := regexp.MustCompile(`[^a-z0-9-]+`)
	slug := strings.Trim(re.ReplaceAllString(lower, "-"), "-")
	if slug == "" {
		return "lab"
	}
	return slug
}

func labLiteLLMHost(lab string) string {
	return config.LabLiteLLMHost(lab)
}

func labLiteLLMComposeProject(context, contextID, lab string) string {
	slug := labLiteLLMSlug(lab)
	if context == "" || context == "host" {
		return "taxiway-" + slug + "-gateway"
	}
	contextPrefix := context + "-" + contextID + "-"
	slug = strings.TrimPrefix(slug, contextPrefix)
	return fmt.Sprintf("taxiway-%s-%s-%s-gateway", context, contextID, slug)
}

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/taxiway-sh/taxiway/internal/config"
)

// labGatewayConfigLabel records on a lab's LiteLLM container which configuration
// it was created with. LiteLLM reads its files only when it starts, and Compose
// does not notice a change in a mounted file, but it recreates a container whose
// labels changed.
const labGatewayConfigLabel = "sh.taxiway.gateway-config"

var environmentReference = regexp.MustCompile(`^os\.environ/[A-Za-z_][A-Za-z0-9_]*$`)

// labGatewayFingerprint lists everything that identifies a gateway's
// configuration. It never holds a credential: countedCredential and
// countedEndpoint replace what could be one. A new field of the generated
// LiteLLM configuration must be added here, or left out on purpose, in
// TestLabGatewayFingerprintDecidesOnEveryField.
type labGatewayFingerprint struct {
	Compose             string
	Mounts              []string
	Tracing             bool
	TracingEndpoint     string
	Models              []labGatewayFingerprintModel
	MasterKey           string
	DatabaseURL         string
	Callbacks           []string
	CallbackFiles       map[string]string
	LogRawRequest       bool
	RedactAPIKeyInfo    bool
	ForwardHeaders      bool
	ForwardHeaderModels []string
}

type labGatewayFingerprintModel struct {
	Name     string
	Model    string
	Mode     string
	Endpoint string
	APIKey   string
}

func newLabGatewayFingerprint(generated liteLLMGeneratedConfig, callbackPaths map[string]string) (labGatewayFingerprint, error) {
	fingerprint := labGatewayFingerprint{
		Compose:          labLiteLLMComposeTemplate,
		MasterKey:        countedCredential(generated.LiteLLMSettings.MasterKey),
		DatabaseURL:      countedCredential(generated.GeneralSettings.DatabaseURL),
		Callbacks:        generated.LiteLLMSettings.Callbacks,
		CallbackFiles:    map[string]string{},
		LogRawRequest:    generated.LiteLLMSettings.LogRawRequest,
		RedactAPIKeyInfo: generated.LiteLLMSettings.RedactAPIKeyInfo,
		ForwardHeaders:   generated.GeneralSettings.ForwardClientHeadersToLLMAPI,
	}
	if group := generated.LiteLLMSettings.ModelGroupSettings; group != nil {
		fingerprint.ForwardHeaderModels = group.ForwardClientHeadersToLLMAPI
	}
	for _, entry := range generated.ModelList {
		model := labGatewayFingerprintModel{
			Name:     entry.ModelName,
			Model:    entry.LiteLLMParams.Model,
			Endpoint: countedEndpoint(entry.LiteLLMParams.APIBase),
			APIKey:   countedCredential(entry.LiteLLMParams.APIKey),
		}
		if entry.ModelInfo != nil {
			model.Mode = entry.ModelInfo.Mode
		}
		fingerprint.Models = append(fingerprint.Models, model)
	}
	for _, callback := range generated.LiteLLMSettings.Callbacks {
		module, _, _ := strings.Cut(callback, ".")
		path, ours := callbackPaths[module]
		if !ours {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return labGatewayFingerprint{}, fmt.Errorf("reading LiteLLM callback: %w", err)
		}
		sum := sha256.Sum256(data)
		fingerprint.CallbackFiles[module] = hex.EncodeToString(sum[:])
	}
	return fingerprint, nil
}

func (fingerprint labGatewayFingerprint) hash() (string, error) {
	data, err := json.Marshal(fingerprint)
	if err != nil {
		return "", fmt.Errorf("identify gateway configuration: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// countedCredential keeps the name of an environment variable, never a value.
func countedCredential(value string) string {
	if value == "" || environmentReference.MatchString(value) {
		return value
	}
	return "set"
}

// countedEndpoint keeps the scheme, host and port: the rest of a URL can hold a
// credential.
func countedEndpoint(value string) string {
	if value == "" {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "set"
	}
	return parsed.Scheme + "://" + parsed.Host
}

type labGatewayConfigState int

const (
	labGatewayNotRunning labGatewayConfigState = iota
	labGatewayCurrent
	labGatewayOutdated
	// labGatewayUnknown is a gateway created before Taxiway recorded its configuration.
	labGatewayUnknown
)

// readLabGatewayConfigState compares the running container, not the files on
// disk: a command can stop between writing them and restarting the gateway.
func readLabGatewayConfigState(ctx context.Context, container, wanted string) (labGatewayConfigState, error) {
	out, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "name=^/?"+container+"$",
		"--format", `running {{.Label "`+labGatewayConfigLabel+`"}}`).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return labGatewayNotRunning, fmt.Errorf("read the state of lab gateway %s: %w", container, err)
	}
	fields := strings.Fields(string(out))
	switch {
	case len(fields) == 0:
		return labGatewayNotRunning, nil
	case len(fields) == 1:
		return labGatewayUnknown, nil
	case fields[1] == wanted:
		return labGatewayCurrent, nil
	default:
		return labGatewayOutdated, nil
	}
}

// reportLabGatewayLeftRunning names the command that applies the current
// configuration. It prints nothing for a gateway that has it or does not run.
func reportLabGatewayLeftRunning(w io.Writer, state *RootState, lab string, gateway labGatewayConfigState) {
	var problem string
	switch gateway {
	case labGatewayOutdated:
		problem = "still runs with an earlier configuration, so its models can differ from the current ones"
	case labGatewayUnknown:
		problem = "was created before Taxiway recorded gateway configurations, so Taxiway cannot tell whether it has the current one"
	default:
		return
	}
	fmt.Fprintf(w, "  WARN the gateway of lab %q %s; to apply the current one, run: %s (this restarts the gateway and can interrupt model responses in progress in this lab)\n",
		lab, problem, labGatewayCommand(state, lab))
}

func reportLabGatewayRestart(w io.Writer, lab string, gateway labGatewayConfigState) {
	if gateway != labGatewayOutdated && gateway != labGatewayUnknown {
		return
	}
	fmt.Fprintf(w, "  Restarting the gateway of lab %q to apply its current configuration; this can interrupt model responses in progress in this lab\n", lab)
}

// warnLabGatewayOutdated reports a running gateway that does not have the lab's
// current configuration. It changes nothing, and a failed check never stops the
// command that asked.
func warnLabGatewayOutdated(ctx context.Context, w io.Writer, state *RootState, ref config.LabRef) {
	if state.Flags.DryRun || state.Driver.Name() == "mock" {
		return
	}
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	if !fileExists(labLiteLLMRoutePath(stateDir, ref)) {
		return
	}
	gateway, err := func() (labGatewayConfigState, error) {
		runtime, err := state.resolveProxyRuntime()
		if err != nil {
			return labGatewayNotRunning, err
		}
		state.Proxy = runtime
		plan, err := planLabLiteLLMSidecar(state, stateDir, authStateDir(state), ref)
		if err != nil {
			return labGatewayNotRunning, err
		}
		return readLabGatewayConfigState(ctx, plan.container(), plan.ConfigHash)
	}()
	if err != nil {
		fmt.Fprintf(w, "  WARN could not check the configuration of lab %q's gateway: %v\n", ref.Lab, err)
		return
	}
	reportLabGatewayLeftRunning(w, state, ref.Lab, gateway)
}

func labGatewayCommand(state *RootState, lab string) string {
	command := "taxiway"
	if state.Flags.StateDir != "" {
		command += " --state-dir " + shellQuote(state.Flags.StateDir)
	}
	return command + " gateway " + lab
}

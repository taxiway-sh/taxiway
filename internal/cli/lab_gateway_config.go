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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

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
		fingerprint.ForwardHeaderModels = slices.Sorted(slices.Values(group.ForwardClientHeadersToLLMAPI))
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
	// The order of the catalog changes nothing for the gateway.
	slices.SortFunc(fingerprint.Models, func(a, b labGatewayFingerprintModel) int { return strings.Compare(a.Name, b.Name) })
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

// countedEndpoint keeps the name of an environment variable, or the scheme, host
// and port of a URL: the rest can hold a credential.
func countedEndpoint(value string) string {
	if value == "" || environmentReference.MatchString(value) {
		return value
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
	// labGatewayRedefined has another Compose definition, such as an image or a key.
	labGatewayRedefined
	// labGatewayOutdated differs only in the files that LiteLLM reads when it starts.
	labGatewayOutdated
	// labGatewayUnknown is a gateway created before Taxiway recorded its configuration.
	labGatewayUnknown
)

var composeConfigLabel = regexp.MustCompile(`(?m)^ +labels:\n +` + regexp.QuoteMeta(labGatewayConfigLabel) + `: .*\n`)

const (
	applyingDefinition = "definition"
	applyingFiles      = "files"
)

// definitionChanged compares the Compose file with the plan, without the label that
// follows the mounted files. The texts hold keys: they are compared in memory only.
// The file describes the gateway that runs, unless a command stopped while it
// applied another definition. Without the file, only a restart is sure to bring the
// lab's key to the gateway.
func (plan labLiteLLMSidecarPlan) definitionChanged() (bool, error) {
	applying, err := os.ReadFile(plan.applyingPath())
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("read the lab gateway change: %w", err)
	}
	if string(applying) == applyingDefinition {
		return true, nil
	}
	compose, err := os.ReadFile(plan.Files.ComposePath)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read lab LiteLLM compose: %w", err)
	}
	return composeConfigLabel.ReplaceAllString(string(compose), "") != composeConfigLabel.ReplaceAllString(plan.compose, ""), nil
}

// filesMissing reports whether a file that the gateway needs to start again, or that
// the proxy needs to reach it, is gone.
func (plan labLiteLLMSidecarPlan) filesMissing() bool {
	return !fileExists(liteLLMConfigStatePath(filepath.Dir(plan.Files.ComposePath))) ||
		!fileExists(plan.tokenDir) || !fileExists(labLiteLLMRoutePath(plan.labStateDir, plan.ref))
}

// runningState compares the plan with the running container's label, not with the
// files alone: a command can stop between writing them and restarting the gateway.
// A gateway that failed to start is stopped, since its service has no restart policy:
// it needs the current files, and there is no response to interrupt.
func (plan labLiteLLMSidecarPlan) runningState(ctx context.Context) (labGatewayConfigState, error) {
	container := plan.container()
	out, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "status=running", "--filter", "name=^/?"+container+"$",
		"--format", `running {{.Label "`+labGatewayConfigLabel+`"}}`).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return labGatewayNotRunning, fmt.Errorf("read the state of lab gateway %s: %w", container, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return labGatewayNotRunning, nil
	}
	redefined, err := plan.definitionChanged()
	if err != nil {
		return labGatewayNotRunning, err
	}
	switch {
	case redefined:
		return labGatewayRedefined, nil
	case len(fields) == 1:
		return labGatewayUnknown, nil
	case fields[1] != plan.ConfigHash || fileExists(plan.applyingPath()):
		return labGatewayOutdated, nil
	}
	return labGatewayCurrent, nil
}

// applyingPath exists while the files may describe a gateway that no container has
// yet, and says what changes. A stopped container counts too: it can be started again
// by hand.
func (plan labLiteLLMSidecarPlan) applyingPath() string {
	return filepath.Join(filepath.Dir(plan.Files.ComposePath), "applying")
}

func (plan labLiteLLMSidecarPlan) markApplying() error {
	redefined, err := plan.definitionChanged()
	if err != nil {
		return err
	}
	change := applyingFiles
	if redefined {
		change = applyingDefinition
	}
	path := plan.applyingPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create lab LiteLLM sidecar dir: %w", err)
	}
	if err := os.WriteFile(path, []byte(change), 0o600); err != nil {
		return fmt.Errorf("record the lab gateway change: %w", err)
	}
	return nil
}

func (plan labLiteLLMSidecarPlan) markApplied() error {
	if err := os.Remove(plan.applyingPath()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("record the lab gateway change: %w", err)
	}
	return nil
}

// reportLabGatewayLeftRunning names the command that applies the current
// configuration. It prints nothing for a gateway that has it or does not run.
func reportLabGatewayLeftRunning(w io.Writer, state *RootState, lab string, gateway labGatewayConfigState) {
	var problem string
	switch gateway {
	case labGatewayRedefined, labGatewayOutdated:
		problem = "still runs with an earlier configuration, so its models or keys can differ from the current ones"
	case labGatewayUnknown:
		problem = "was created before Taxiway recorded gateway configurations, so Taxiway cannot tell whether it has the current one"
	default:
		return
	}
	fmt.Fprintf(w, "  WARN the gateway of lab %q %s; to apply the current one, run: %s (this restarts the gateway and can interrupt model responses in progress in this lab)\n",
		lab, problem, labGatewayCommand(state, lab))
}

func reportLabGatewayRestart(w io.Writer, lab string) {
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
	// Either file shows that the lab got a gateway; the other can have been lost.
	if !fileExists(labLiteLLMRoutePath(stateDir, ref)) && !fileExists(filepath.Join(labGatewayDir(stateDir, ref), "litellm.compose.yml")) {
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
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return plan.runningState(ctx)
	}()
	if err != nil {
		fmt.Fprintf(w, "  WARN could not check the configuration of lab %q's gateway: %v\n", ref.Lab, err)
		return
	}
	reportLabGatewayLeftRunning(w, state, ref.Lab, gateway)
}

func taxiwayCommand(state *RootState) string {
	if state.Flags.StateDir == "" {
		return "taxiway"
	}
	return "taxiway --state-dir " + shellQuote(state.Flags.StateDir)
}

func labGatewayCommand(state *RootState, lab string) string {
	return taxiwayCommand(state) + " gateway -- " + shellQuote(lab)
}

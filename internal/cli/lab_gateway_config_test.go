package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/modelcatalog"
)

const (
	gatewayCatalogOne = "models: [{name: one, provider: anthropic, upstream: one}]"
	gatewayCatalogTwo = "models: [{name: one, provider: anthropic, upstream: one}, {name: two, provider: anthropic, upstream: two}]"
)

func renderLiteLLMConfig(state *RootState, includeCodexModels, enableCodexSessionMapper bool, models []string) ([]byte, error) {
	var agentCallbacks []string
	if enableCodexSessionMapper {
		agentCallbacks = []string{"codex_session_mapper"}
	}
	generated, err := generateLiteLLMConfig(state, includeCodexModels, agentCallbacks, models)
	if err != nil {
		return nil, err
	}
	return generated.render()
}

func ensureLiteLLMConfig(state *RootState, stateDir string, includeCodexModels, enableCodexSessionMapper bool, models []string) error {
	data, err := renderLiteLLMConfig(state, includeCodexModels, enableCodexSessionMapper, models)
	if err != nil {
		return err
	}
	return writeLiteLLMConfig(stateDir, data)
}

func prepareLabLiteLLMSidecarFiles(state *RootState, labStateDir, authDir string, ref config.LabRef) (labLiteLLMSidecarFiles, error) {
	plan, err := planLabLiteLLMSidecar(state, labStateDir, authDir, ref)
	if err != nil {
		return labLiteLLMSidecarFiles{}, err
	}
	return plan.Files, plan.write()
}

func writeGatewayCallbacks(t *testing.T, state *RootState) {
	t.Helper()
	for _, path := range []string{liteLLMCodexSessionMapperAssetPath(state), liteLLMAnthropicProtocolAssetPath(state), liteLLMChatGPTPricingAssetPath(state)} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("# fixture\n"), 0o644))
	}
}

// fakeGatewayDocker keeps the label of the one gateway container that runs, and
// recreates it as Compose does when its label or its keys change, if the command
// names it. Each Compose run brings the database back. With a "cut" file, Compose
// fails before anything.
func fakeGatewayDocker(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("FAKE_GATEWAY", dir)
	writeFakeDocker(t, `#!/bin/sh
case "$1" in
info) echo 68719476736 ;;
inspect) echo running ;;
ps)
    case "$*" in *status=running*) [ ! -e "$FAKE_GATEWAY/stopped" ] || exit 0 ;; esac
    [ -e "$FAKE_GATEWAY/label" ] || exit 0
    read -r label <"$FAKE_GATEWAY/label"
    echo "running $label"
    ;;
compose)
    echo "$*" >>"$FAKE_GATEWAY/compose"
    [ ! -e "$FAKE_GATEWAY/cut" ] || exit 1
    file= named= force= previous=
    for arg in "$@"; do
        [ "$previous" != -f ] || file=$arg
        [ "$arg" != litellm ] || named=1
        [ "$arg" != --force-recreate ] || force=1
        previous=$arg
    done
    : >"$FAKE_GATEWAY/database"
    [ -n "$named" ] || exit 0
    wanted= keys=
    while read -r key value; do
        case "$key" in
        "`+labGatewayConfigLabel+`:") wanted=$value ;;
        LITELLM_MASTER_KEY: | LANGFUSE_SECRET_KEY:) keys="$keys $value" ;;
        esac
    done <"$file"
    wanted=${wanted#\"}
    wanted=${wanted%\"}
    if [ -e "$FAKE_GATEWAY/label" ]; then
        read -r label <"$FAKE_GATEWAY/label"
        read -r running <"$FAKE_GATEWAY/keys"
        [ -n "$force" ] || [ "$label $running" != "$wanted${keys}" ] || exit 0
    fi
    echo "$wanted" >"$FAKE_GATEWAY/label"
    echo "$keys" >"$FAKE_GATEWAY/keys"
    echo started >>"$FAKE_GATEWAY/starts"
    ;;
esac
exit 0
`)
	return dir
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(t, err)
	return strings.Count(string(data), "\n")
}

func TestRunningGatewayChangesModelsOnlyOnRequest(t *testing.T) {
	state, ref, stateDir, _ := gatewaySelectionTestState(t, gatewayCatalogOne, "anthropic", "")
	docker := fakeGatewayDocker(t)
	composePath := filepath.Join(labGatewayDir(stateDir, ref), "litellm.compose.yml")
	configPath := liteLLMConfigStatePath(labGatewayDir(stateDir, ref))
	read := func(path string) string {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(data)
	}
	setCatalog := func(catalog string) {
		require.NoError(t, os.WriteFile(liteLLMModelsAssetPath(state), []byte(catalog), 0o644))
	}
	run := func(apply bool) string {
		return stderrOf(t, func() {
			require.NoError(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, apply))
		})
	}
	starts := func() int { return countLines(t, filepath.Join(docker, "starts")) }
	requireCompose := func(command, reason string) {
		t.Helper()
		require.True(t, strings.HasSuffix(read(filepath.Join(docker, "compose")), command+"\n"), reason)
	}
	const restarting = "Restarting the gateway of lab \"demo\""
	const outdated = "still runs with an earlier configuration"
	command := labGatewayCommand(state, "demo")

	require.NotContains(t, run(true), restarting, "a first start interrupts nothing")
	require.Equal(t, 1, starts())
	for _, apply := range []bool{true, false} {
		require.Empty(t, run(apply), "nothing changed")
		require.Equal(t, 1, starts(), "an unchanged gateway keeps running")
		requireCompose(" up -d postgres litellm", "Compose applies an image that was pulled again")
	}

	setCatalog(gatewayCatalogTwo)
	compose, generated := read(composePath), read(configPath)
	require.NoError(t, os.Remove(filepath.Join(docker, "database")))
	shown := run(false)
	require.Contains(t, shown, outdated)
	require.Contains(t, shown, command)
	require.Contains(t, shown, "can interrupt model responses in progress")
	require.Equal(t, 1, strings.Count(shown, "\n"))
	require.Equal(t, 1, starts())
	require.FileExists(t, filepath.Join(docker, "database"), "a stopped database comes back")
	requireCompose(" up -d postgres", "Compose must not touch a gateway that is left alone")
	require.True(t, compose == read(composePath), "the Compose file must not change")
	require.True(t, generated == read(configPath), "the LiteLLM configuration must not change")

	// A command cut between the files and the restart leaves the old gateway running.
	require.NoError(t, os.WriteFile(filepath.Join(docker, "cut"), nil, 0o600))
	require.Error(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, true))
	require.NoError(t, os.Remove(filepath.Join(docker, "cut")))
	require.Contains(t, read(configPath), "model_name: two")
	require.Contains(t, run(false), outdated)
	require.Equal(t, 1, starts())

	shown = run(true)
	require.Contains(t, shown, restarting)
	require.Contains(t, shown, "can interrupt model responses in progress")
	require.Equal(t, 1, strings.Count(shown, "\n"))
	require.Equal(t, 2, starts())
	require.Empty(t, run(false))

	// A gateway from before the label: its state is not known.
	require.NoError(t, os.WriteFile(filepath.Join(docker, "label"), []byte("\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(docker, "database")))
	shown = run(false)
	require.FileExists(t, filepath.Join(docker, "database"))
	require.Contains(t, shown, "Taxiway cannot tell")
	require.Contains(t, shown, command)
	require.NotContains(t, shown, outdated)
	require.Equal(t, 2, starts())
	require.Contains(t, run(true), restarting)
	require.Equal(t, 3, starts())

	// A gateway that does not run takes the current configuration without a word,
	// whether its container is gone or only stopped, for example by a failed start.
	setCatalog(gatewayCatalogOne)
	require.NoError(t, os.Remove(filepath.Join(docker, "label")))
	require.Empty(t, run(false))
	require.Equal(t, 4, starts())
	require.NotContains(t, read(configPath), "model_name: two")
	setCatalog(gatewayCatalogTwo)
	require.NoError(t, os.WriteFile(filepath.Join(docker, "stopped"), nil, 0o600))
	require.Empty(t, run(false))
	require.NoError(t, os.Remove(filepath.Join(docker, "stopped")))
	require.Equal(t, 5, starts())
	require.Contains(t, read(configPath), "model_name: two")
	require.Empty(t, run(false))
}

// A plain up applies another Compose definition, and says that it restarts the gateway.
func TestRunningGatewayAppliesAChangedDefinition(t *testing.T) {
	state, ref, stateDir, _ := gatewaySelectionTestState(t, gatewayCatalogOne, "anthropic", "")
	docker := fakeGatewayDocker(t)
	composePath := filepath.Join(labGatewayDir(stateDir, ref), "litellm.compose.yml")
	run := func(apply bool) string {
		return stderrOf(t, func() {
			require.NoError(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, apply))
		})
	}
	cut := func() {
		require.NoError(t, os.WriteFile(filepath.Join(docker, "cut"), nil, 0o600))
		require.Error(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, false))
		require.NoError(t, os.Remove(filepath.Join(docker, "cut")))
	}
	setKeys := func(gateway, langfuse string) {
		require.NoError(t, writeLabGatewayEnv(stateDir, ref, map[string]string{
			labLiteLLMAPIKeyEnv: gateway, labLangfuseProjectPublicKeyEnv: "fixture-public", labLangfuseProjectSecretKeyEnv: langfuse,
		}))
	}
	formerVersion := func(change func(string) string) {
		compose, err := os.ReadFile(composePath)
		require.NoError(t, err)
		former := change(string(compose))
		require.False(t, former == string(compose), "the fixture must change the Compose file")
		require.NoError(t, os.WriteFile(composePath, []byte(former), 0o600))
	}
	formerImage := func(compose string) string {
		return strings.Replace(compose, "image: litellm/litellm:", "image: litellm/litellm:0.", 1)
	}
	withoutLabel := func(compose string) string {
		start := strings.Index(compose, "    labels:\n")
		end := strings.Index(compose, "    image: litellm/")
		require.True(t, start > 0 && end > start)
		return compose[:start] + compose[end:]
	}
	starts := 0
	requireRestart := func(change string) {
		t.Helper()
		shown := run(false)
		starts++
		require.Contains(t, shown, "Restarting the gateway of lab \"demo\"", change)
		require.Equal(t, 1, strings.Count(shown, "\n"), change)
		require.Equal(t, starts, countLines(t, filepath.Join(docker, "starts")), change)
		require.Empty(t, run(false), change)
		require.Empty(t, run(true), change)
		require.Equal(t, starts, countLines(t, filepath.Join(docker, "starts")), change)
	}

	require.Empty(t, run(false))
	starts++
	setKeys("fixture-key", "fixture-secret-a")
	requireRestart("tracing turned on")
	setKeys("fixture-key", "fixture-secret-b")
	requireRestart("another Langfuse key")
	setKeys("fixture-key-b", "fixture-secret-b")
	requireRestart("another gateway key")

	formerVersion(formerImage)
	requireRestart("another image")
	formerVersion(formerImage)
	formerVersion(withoutLabel)
	require.NoError(t, os.WriteFile(filepath.Join(docker, "label"), []byte("\n"), 0o600))
	requireRestart("another image, for a gateway without a label")

	formerVersion(formerImage)
	require.NoError(t, os.WriteFile(liteLLMModelsAssetPath(state), []byte(gatewayCatalogTwo), 0o644))
	requireRestart("another image and another catalog")
	generated, err := os.ReadFile(liteLLMConfigStatePath(labGatewayDir(stateDir, ref)))
	require.NoError(t, err)
	require.Contains(t, string(generated), "model_name: two", "one restart applies both")

	setKeys("fixture-key-c", "fixture-secret-b")
	cut()
	requireRestart("a command cut before the restart")

	// The same cut while the gateway is stopped; its container is then started by hand.
	label, err := os.ReadFile(filepath.Join(docker, "label"))
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(docker, "label")))
	setKeys("fixture-key-d", "fixture-secret-b")
	cut()
	require.NoError(t, os.WriteFile(filepath.Join(docker, "label"), label, 0o600))
	requireRestart("a command cut while the gateway was stopped")

	require.NoError(t, os.Remove(composePath))
	setKeys("fixture-key-e", "fixture-secret-b")
	requireRestart("another key while the Compose file is missing")

	// The line that this version adds is not a change of definition.
	formerVersion(withoutLabel)
	require.NoError(t, os.WriteFile(filepath.Join(docker, "label"), []byte("\n"), 0o600))
	require.Contains(t, run(false), "Taxiway cannot tell")
	require.Equal(t, starts, countLines(t, filepath.Join(docker, "starts")))
}

// A command is cut while it applies another catalog, the container is started again
// by hand, then the catalog goes back: Compose sees no difference, but LiteLLM has
// loaded the other catalog.
func TestInterruptedGatewayChangeAlwaysRestartsTheGateway(t *testing.T) {
	state, ref, stateDir, authDir := gatewaySelectionTestState(t, gatewayCatalogOne, "anthropic", "")
	docker := fakeGatewayDocker(t)
	run := func(apply bool) string {
		return stderrOf(t, func() {
			require.NoError(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, apply))
		})
	}
	setCatalog := func(catalog string) {
		require.NoError(t, os.WriteFile(liteLLMModelsAssetPath(state), []byte(catalog), 0o644))
	}
	starts := func() int { return countLines(t, filepath.Join(docker, "starts")) }

	run(true)
	setCatalog(gatewayCatalogTwo)
	require.NoError(t, os.WriteFile(filepath.Join(docker, "cut"), nil, 0o600))
	require.Error(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, true))
	require.NoError(t, os.Remove(filepath.Join(docker, "cut")))
	setCatalog(gatewayCatalogOne)
	require.Contains(t, run(false), "still runs with an earlier configuration")
	require.Equal(t, 1, starts())

	for _, path := range []string{labLiteLLMRoutePath(stateDir, ref), liteLLMConfigStatePath(labGatewayDir(stateDir, ref))} {
		require.NoError(t, os.Remove(path))
		require.Contains(t, run(false), "still runs with an earlier configuration")
		require.FileExists(t, path, "a gateway left alone gets its missing file back")
	}
	tokenDir := liteLLMChatGPTTokenStateDir(authDir)
	require.NoError(t, os.RemoveAll(tokenDir))
	require.Contains(t, run(false), "still runs with an earlier configuration")
	require.DirExists(t, tokenDir, "a gateway left alone gets its missing directory back")
	require.Equal(t, 1, starts())

	require.Contains(t, run(true), "Restarting the gateway of lab \"demo\"")
	require.Equal(t, 2, starts(), "the announced restart must happen")
	calls, err := os.ReadFile(filepath.Join(docker, "compose"))
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(string(calls), " up -d --force-recreate litellm\n"), "the database must not be forced")
	require.Empty(t, run(true))
	require.Equal(t, 2, starts())
}

func TestStartReportsAnOutdatedGateway(t *testing.T) {
	state, ref, stateDir, _ := gatewaySelectionTestState(t, gatewayCatalogOne, "anthropic", "")
	docker := fakeGatewayDocker(t)
	report := func() string {
		var out bytes.Buffer
		warnLabGatewayOutdated(context.Background(), &out, state, ref)
		return out.String()
	}

	require.Empty(t, report(), "a lab without a gateway")
	require.NoFileExists(t, filepath.Join(docker, "compose"))
	stderrOf(t, func() {
		require.NoError(t, ensureLabLiteLLMSidecar(context.Background(), state, ref, true))
	})
	require.Empty(t, report())

	require.NoError(t, os.WriteFile(liteLLMModelsAssetPath(state), []byte(gatewayCatalogTwo), 0o644))
	before, err := os.ReadFile(liteLLMConfigStatePath(labGatewayDir(stateDir, ref)))
	require.NoError(t, err)
	calls := countLines(t, filepath.Join(docker, "compose"))
	require.Contains(t, report(), "still runs with an earlier configuration")
	after, err := os.ReadFile(liteLLMConfigStatePath(labGatewayDir(stateDir, ref)))
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
	require.Equal(t, calls, countLines(t, filepath.Join(docker, "compose")))

	require.NoError(t, os.Remove(labLiteLLMRoutePath(stateDir, ref)))
	require.Contains(t, report(), "still runs with an earlier configuration", "a lost route file hides nothing")
	require.NoFileExists(t, labLiteLLMRoutePath(stateDir, ref), "start changes nothing")

	require.NoError(t, writeLabGatewayEnv(stateDir, ref, map[string]string{labLiteLLMAPIKeyEnv: "fixture-key-b"}))
	require.Contains(t, report(), "still runs with an earlier configuration", "start does not apply another definition")
	require.Equal(t, calls, countLines(t, filepath.Join(docker, "compose")))

	require.NoError(t, os.WriteFile(liteLLMModelsAssetPath(state), []byte("models: []"), 0o644))
	require.Contains(t, report(), "could not check the configuration", "a failed check is reported and stops nothing")
}

func TestStartCommandChecksTheGateway(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	id := idName("gastown")
	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	var checked []string
	original := warnLabGatewayOutdatedForStart
	t.Cleanup(func() { warnLabGatewayOutdatedForStart = original })
	warnLabGatewayOutdatedForStart = func(_ context.Context, _ io.Writer, _ *RootState, ref config.LabRef) {
		checked = append(checked, ref.Lab+" "+ref.Settings["model"])
	}
	_, _, err := execUpRoot(t, root, stdout, stderr, "start", "gastown", "--set", "model=claude-opus-4-8")
	require.NoError(t, err)
	require.Equal(t, []string{"gastown claude-opus-4-8"}, checked, "start checks against the settings it was given")

	checked = nil
	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "other", "--type", "gastown", "--skip-gateway")
	require.NoError(t, err)
	require.Equal(t, []string{"other "}, checked, "agents start on a gateway that this command skips")
}

func gatewayHashOf(t *testing.T, catalog string) string {
	t.Helper()
	state := modelCatalogState(t, catalog)
	generated, err := generateLiteLLMConfig(state, false, nil, nil)
	if err != nil {
		t.Fatal("the fixture catalog does not render")
	}
	fingerprint, err := newLabGatewayFingerprint(generated, map[string]string{"anthropic_protocol": liteLLMAnthropicProtocolAssetPath(state)})
	require.NoError(t, err)
	hash, err := fingerprint.hash()
	require.NoError(t, err)
	return hash
}

// Failure messages here name the case, never the values.
func TestLabGatewayHashCoversNoCredential(t *testing.T) {
	model := func(fields string) string {
		return "models: [{name: one, provider: anthropic, upstream: one" + fields + "}]"
	}
	for _, tc := range []struct {
		name, first, second string
		same                bool
	}{
		{"two literal keys", `, api_key: fixture-a`, `, api_key: fixture-b`, true},
		{"a key that only looks like a reference", `, api_key: "os.environ/A fixture-a"`, `, api_key: fixture-b`, true},
		{"two passwords", `, api_base: "http://user:fixture-a@host.test:8080"`, `, api_base: "http://user:fixture-b@host.test:8080"`, true},
		{"two paths", `, api_base: "http://host.test:8080/fixture-a"`, `, api_base: "http://host.test:8080/fixture-b"`, true},
		{"two queries", `, api_base: "http://host.test:8080?key=fixture-a"`, `, api_base: "http://host.test:8080?key=fixture-b"`, true},
		{"two unreadable URLs", `, api_base: "http://host.test:fixture-a"`, `, api_base: "http://host.test:fixture-b"`, true},
		{"two values that are not URLs", `, api_base: fixture-a`, `, api_base: fixture-b`, true},
		{"a key and none", `, api_key: fixture-a`, ``, false},
		{"two references", `, api_key: os.environ/FIRST`, `, api_key: os.environ/SECOND`, false},
		{"two endpoint references", `, api_base: os.environ/FIRST`, `, api_base: os.environ/SECOND`, false},
		{"two hosts", `, api_base: "http://first.test"`, `, api_base: "http://second.test"`, false},
		{"two ports", `, api_base: "http://host.test:1"`, `, api_base: "http://host.test:2"`, false},
		{"two APIs", `, api: chat`, `, api: responses`, false},
		{"client headers", `, forward_client_headers: true`, ``, false},
	} {
		if (gatewayHashOf(t, model(tc.first)) == gatewayHashOf(t, model(tc.second))) != tc.same {
			t.Errorf("%s: expected the same hash: %v", tc.name, tc.same)
		}
	}
	reordered := "models: [{name: two, provider: anthropic, upstream: two}, {name: one, provider: anthropic, upstream: one}]"
	if gatewayHashOf(t, reordered) != gatewayHashOf(t, gatewayCatalogTwo) {
		t.Error("the order of the catalog must not count")
	}
	if gatewayHashOf(t, gatewayCatalogOne) == gatewayHashOf(t, gatewayCatalogTwo) {
		t.Error("another model must give another hash")
	}
	for _, setting := range []string{"LITELLM_MASTER_KEY: %[3]s\n", "POSTGRES_PASSWORD: %[12]s\n", "postgresql://litellm:%[12]s@"} {
		if !strings.Contains(labLiteLLMComposeTemplate, setting) {
			t.Errorf("the Compose template must not hold the value of %s", strings.Fields(setting)[0])
		}
	}
}

func TestLabGatewayHashFollowsTheCallbacksInUse(t *testing.T) {
	state := modelCatalogState(t, gatewayCatalogOne)
	hash := func() string {
		generated, err := generateLiteLLMConfig(state, false, nil, nil)
		require.NoError(t, err)
		fingerprint, err := newLabGatewayFingerprint(generated, map[string]string{
			"anthropic_protocol":   liteLLMAnthropicProtocolAssetPath(state),
			"codex_session_mapper": liteLLMCodexSessionMapperAssetPath(state),
		})
		require.NoError(t, err)
		value, err := fingerprint.hash()
		require.NoError(t, err)
		return value
	}
	before := hash()
	require.NoError(t, os.WriteFile(liteLLMCodexSessionMapperAssetPath(state), []byte("# changed\n"), 0o644))
	require.Equal(t, before, hash(), "this gateway does not load the Codex callback")
	require.NoError(t, os.WriteFile(liteLLMAnthropicProtocolAssetPath(state), []byte("# changed\n"), 0o644))
	require.NotEqual(t, before, hash())
}

func TestLabGatewayHashFollowsTracing(t *testing.T) {
	state, ref, stateDir, authDir := gatewaySelectionTestState(t, gatewayCatalogOne, "anthropic", "")
	hash := func(secret string) string {
		values := map[string]string{labLiteLLMAPIKeyEnv: "fixture-key"}
		if secret != "" {
			values[labLangfuseProjectPublicKeyEnv], values[labLangfuseProjectSecretKeyEnv] = "fixture-public", secret
		}
		require.NoError(t, writeLabGatewayEnv(stateDir, ref, values))
		plan, err := planLabLiteLLMSidecar(state, stateDir, authDir, ref)
		require.NoError(t, err)
		return plan.ConfigHash
	}
	require.NotEqual(t, hash(""), hash("fixture-secret-a"), "turning tracing on is a change")
	require.Equal(t, hash("fixture-secret-a"), hash("fixture-secret-b"), "the hash covers no key")
}

// A new field stays out of the hash until someone decides here whether the hash
// covers it, and whether it can hold a credential.
func TestLabGatewayFingerprintDecidesOnEveryField(t *testing.T) {
	const (
		counted    = "counted"
		filtered   = "counted without what could be a credential"
		notCounted = "does not reach the gateway"
	)
	for _, tc := range []struct {
		value   any
		decided map[string]string
	}{
		{modelcatalog.Catalog{}, map[string]string{"Defaults": "selects models: counted through them", "Models": counted}},
		{modelcatalog.Model{}, map[string]string{
			"Name": counted, "Provider": counted, "Upstream": counted, "API": counted, "ForwardClientHeaders": counted,
			"APIBase": filtered, "APIKey": filtered,
			"Status": "selects models: counted through them", "RetirementDate": "selects models: counted through them",
			"Replacement": notCounted, "Source": notCounted,
		}},
		{liteLLMGeneratedConfig{}, map[string]string{"ModelList": counted, "LiteLLMSettings": counted, "GeneralSettings": counted}},
		{liteLLMGeneratedModelEntry{}, map[string]string{"ModelName": counted, "ModelInfo": counted, "LiteLLMParams": counted}},
		{liteLLMGeneratedModelInfo{}, map[string]string{"Mode": counted}},
		{liteLLMGeneratedModelParams{}, map[string]string{"Model": counted, "APIBase": filtered, "APIKey": filtered}},
		{liteLLMGeneratedSettings{}, map[string]string{
			"MasterKey": filtered, "Callbacks": counted, "LogRawRequest": counted, "RedactAPIKeyInfo": counted, "ModelGroupSettings": counted,
		}},
		{liteLLMGeneratedModelGroupSettings{}, map[string]string{"ForwardClientHeadersToLLMAPI": counted}},
		{liteLLMGeneratedGeneral{}, map[string]string{"DatabaseURL": filtered, "ForwardClientHeadersToLLMAPI": counted}},
	} {
		kind := reflect.TypeOf(tc.value)
		var fields, decided []string
		for i := range kind.NumField() {
			fields = append(fields, kind.Field(i).Name)
		}
		for name := range tc.decided {
			decided = append(decided, name)
		}
		sort.Strings(fields)
		sort.Strings(decided)
		require.Equal(t, decided, fields, "%s: decide whether labGatewayFingerprint covers each field", kind.Name())
	}
}

package cli

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

func TestFlatVerbs_CredentialsCodexPreparesGatewayAuth(t *testing.T) {
	root, _, _, stdout, stderr := buildAliasTestRoot(t)
	home := t.TempDir()
	authDir := filepath.Join(t.TempDir(), ".auth")
	t.Setenv("HOME", home)
	t.Setenv("TAXIWAY_AUTH_DIR", authDir)
	sourcePath := filepath.Join(home, ".codex", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(sourcePath), 0o700))
	require.NoError(t, os.WriteFile(sourcePath, []byte(`{"tokens":{"access_token":"access","refresh_token":"refresh","id_token":"id"}}`), 0o600))

	_, _, err := execAlias(t, root, stdout, stderr, "credentials", "codex")

	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(authDir, "providers", "codex", "chatgpt_token", "auth.json"))
	require.NoError(t, err)
	require.Contains(t, string(data), `"access_token":"access"`)
	require.Contains(t, stdout.String(), "LiteLLM will use Codex auth")
	require.Empty(t, stderr.String())
}

func writeCodexGlobalAuth(t *testing.T) {
	t.Helper()
	authDir := filepath.Join(t.TempDir(), ".auth")
	t.Setenv("TAXIWAY_AUTH_DIR", authDir)
	path := filepath.Join(authDir, "providers", "codex", "chatgpt_token", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"access_token":"access","refresh_token":"refresh"}`), 0o600))
}

func TestFlatVerbs_AuthRunsInteractiveScript(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAuthScript(t, state, "claude-code")

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown")
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 1)
	authArgv := strings.Join(mock.InteractiveExecLog[0].Argv, " ")
	require.Contains(t, authArgv, "/agents/claude-code/auth.sh")
	require.Contains(t, authArgv, "TAXIWAY_LAB=gastown")
	require.Equal(t, LabWorkRoot, mock.InteractiveExecLog[0].Workdir)
}

func TestFlatVerbs_AuthDryRunDoesNotWriteEventsOrCredentials(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	id := createAliasLab(t, state, "gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAuthScript(t, state, "claude-code")
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)

	out, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown", "--dry-run")
	require.NoError(t, err)
	require.Contains(t, out, "[claude-code-auth] Checking authentication")
	require.Contains(t, out, "No changes were made.")
	require.NoFileExists(t, driver.EventsJSONLPath(stateDir, id))
	require.Empty(t, mock.CopyLog)
	require.Empty(t, mock.InteractiveExecLog)
	require.False(t, phases.Done(stateDir, id, phases.PhaseAuth))
}

func TestFlatVerbs_AuthCanRunExplicitAgent(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	addAuthScript(t, state, "codex")

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown", "codex")
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 1)
	require.Contains(t, strings.Join(mock.InteractiveExecLog[0].Argv, " "), "/agents/codex/auth.sh")
}

func TestFlatVerbs_FailedAuthIsNotRecordedAsDone(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	id := createAliasLab(t, state, "gastown")
	addAuthScript(t, state, "codex")
	mock.FailExec["auth.sh"] = errors.New("login failed")

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown", "codex")
	require.ErrorContains(t, err, "login failed")
	data, err := os.ReadFile(driver.EventsJSONLPath(config.StateDir(state.Flags.StateDir, state.RepoDir), id))
	require.NoError(t, err)
	require.Contains(t, string(data), `"phase":"start"`)
	require.NotContains(t, string(data), `"phase":"done"`)
}

func TestFlatVerbs_AuthInjectsAgentManifestAuthMode(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "codex-lab")
	require.NoError(t, state.Driver.WriteLabRef(context.Background(), idName("codex-lab"), config.LabRef{Lab: "codex-lab", Orch: "codex", Driver: "mock"}))
	setAgents(t, state, "codex", "codex")
	addAuthScript(t, state, "codex")
	writeAgentManifest(t, state, "codex", `name: codex
command: codex
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: litellm
`)
	writeCodexGlobalAuth(t)

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "codex-lab")
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 1)
	authArgv := strings.Join(mock.InteractiveExecLog[0].Argv, " ")
	require.Contains(t, authArgv, "TAXIWAY_AUTH_MODE=subscription")
}

func TestFlatVerbs_AuthFailsWhenCodexSubscriptionAuthMissing(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "codex-lab")
	require.NoError(t, state.Driver.WriteLabRef(context.Background(), idName("codex-lab"), config.LabRef{Lab: "codex-lab", Orch: "codex", Driver: "mock"}))
	setAgents(t, state, "codex", "codex")
	addAuthScript(t, state, "codex")
	writeAgentManifest(t, state, "codex", `name: codex
command: codex
litellm:
  providers:
    - chatgpt
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: litellm
    api-key:
      scope: litellm
`)
	t.Setenv("TAXIWAY_AUTH_DIR", filepath.Join(t.TempDir(), ".auth"))

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "codex-lab")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Codex credentials are not configured")
	require.Contains(t, err.Error(), "taxiway credentials codex")
	require.Empty(t, mock.InteractiveExecLog)
}

// unavailableTestDriver is a driver whose daemon does not answer.
type unavailableTestDriver struct{ *namedTestDriver }

func (unavailableTestDriver) Exists(context.Context, string) (bool, error) {
	return false, errors.New("daemon unavailable")
}

func TestUpChecksHostLoginBeforeCreatingLab(t *testing.T) {
	const missingLogin = "Codex credentials are not configured"
	for _, tc := range []struct {
		name     string
		orch     string // codex when empty
		args     []string
		existing bool
		savedRef bool // the lab was removed outside Taxiway
		noDriver bool // the driver cannot say whether the lab exists
		login    bool
		created  bool
		wantErrs []string
	}{
		{name: "missing login", args: []string{"up", "codex-lab", "--type", "codex"}, wantErrs: []string{missingLogin, "taxiway credentials codex"}},
		{name: "undeclared auth mode", orch: "claude-code", args: []string{"up", "claude-lab", "--type", "claude-code", "--set", "auth_mode=typo"}, wantErrs: []string{"not one of its modes (api-key, subscription)"}},
		{name: "undeclared auth mode, auth check skipped", args: []string{"up", "codex-lab", "--type", "codex", "--skip-auth-check", "--set", "auth-mode=typo"}, created: true},
		{name: "undeclared auth mode, prepare", args: []string{"prepare", "codex-lab", "--type", "codex", "--set", "auth-mode=typo"}, created: true},
		{name: "login present", args: []string{"up", "codex-lab", "--type", "codex"}, login: true, created: true},
		{name: "api-key mode", args: []string{"up", "codex-lab", "--type", "codex", "--set", "auth_mode=api-key"}, created: true},
		{name: "auth check skipped", args: []string{"up", "codex-lab", "--type", "codex", "--skip-auth-check"}, created: true},
		{name: "prepare", args: []string{"prepare", "codex-lab", "--type", "codex"}, created: true},
		{name: "prepare only", args: []string{"up", "codex-lab", "--type", "codex", "--prepare-only"}, created: true},
		{name: "missing login, saved lab without a runtime", args: []string{"up", "codex-lab", "--type", "codex"}, savedRef: true, wantErrs: []string{missingLogin}},
		{name: "missing login, driver not available", args: []string{"up", "codex-lab", "--type", "codex"}, noDriver: true, wantErrs: []string{"daemon unavailable"}},
		{name: "existing lab", args: []string{"up", "codex-lab", "--type", "codex"}, existing: true, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			orch := cmp.Or(tc.orch, "codex")
			setAgents(t, state, orch, orch)
			for _, script := range []string{"install.sh", "verify.sh", "auth.sh"} {
				path := filepath.Join(state.RepoDir, "agents", orch, script)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte("#!/bin/bash\necho ok\n"), 0o755))
			}
			writeAgentManifest(t, state, orch, `name: `+orch+`
command: `+orch+`
litellm:
  providers: [chatgpt]
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: litellm
    api-key:
      scope: litellm
`)
			require.NoError(t, os.WriteFile(liteLLMModelsAssetPath(state), []byte("models: [{name: codex, provider: chatgpt, upstream: codex}]\n"), 0o644))
			t.Setenv("TAXIWAY_AUTH_DIR", filepath.Join(t.TempDir(), ".auth"))
			if tc.login {
				writeCodexGlobalAuth(t)
			}
			id := idName(tc.args[1])
			if tc.existing {
				require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			}
			// The mock takes a saved ref for a lab, so its answer is replaced.
			named := &namedTestDriver{MockDriver: mock, name: "mock"}
			state.Driver = named
			if tc.savedRef {
				named.exists = new(bool)
			}
			if tc.noDriver {
				state.Driver = &unavailableTestDriver{named}
			}
			if tc.existing || tc.savedRef {
				require.NoError(t, mock.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "codex-lab", Orch: "codex", Driver: "mock"}))
			}

			_, _, err := execUpRoot(t, root, stdout, stderr, tc.args...)

			if tc.created {
				// An existing lab goes through its phases. The gateway is a stub here;
				// a real one stops first, without a usable model.
				if tc.existing {
					require.ErrorContains(t, err, "phase auth failed: "+missingLogin)
				} else {
					require.NoError(t, err)
				}
				require.Contains(t, mock.ExecLog, "bootstrap.sh")
				return
			}
			for _, want := range tc.wantErrs {
				require.ErrorContains(t, err, want)
			}
			require.Empty(t, mock.ExecLog)
			require.Empty(t, named.createCalls)
			_, saved, readErr := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, readErr)
			require.Equal(t, tc.savedRef, saved, "a refusal neither adds nor removes a saved lab")
		})
	}
}

func TestFlatVerbs_AuthInjectsConfiguredAuthMode(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "codex-lab")
	require.NoError(t, state.Driver.WriteLabRef(context.Background(), idName("codex-lab"), config.LabRef{Lab: "codex-lab", Orch: "codex", Driver: "mock"}))
	setAgents(t, state, "codex", "codex")
	addAuthScript(t, state, "codex")
	writeAgentManifest(t, state, "codex", `name: codex
command: codex
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: litellm
    api-key:
      scope: litellm
`)

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "codex-lab", "--set", "auth_mode=api-key")
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 1)
	authArgv := strings.Join(mock.InteractiveExecLog[0].Argv, " ")
	require.Contains(t, authArgv, "TAXIWAY_AUTH_MODE=api-key")
}

func TestFlatVerbs_AuthCopiesLabScopedCredentialFromHost(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAuthScript(t, state, "claude-code")
	writeAgentManifest(t, state, "claude-code", `name: claude-code
command: claude
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: lab
      credential_file:
        host_path: ~/.claude/.credentials.json
        lab_path: ~/.claude/.credentials.json
        mode: "0600"
`)

	home := t.TempDir()
	t.Setenv("HOME", home)
	hostCredential := filepath.Join(home, ".claude", ".credentials.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostCredential), 0755))
	require.NoError(t, os.WriteFile(hostCredential, []byte(`{"ok":true}`), 0600))
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "test -s") {
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown")
	require.NoError(t, err)
	require.Len(t, mock.CopyLog, 1)
	require.Equal(t, hostCredential, mock.CopyLog[0].Src)
	require.Contains(t, mock.CopyLog[0].Dst, "/tmp/taxiway-auth-cred-claude-code-")
	require.Len(t, mock.InteractiveExecLog, 1)
	require.Contains(t, strings.Join(mock.InteractiveExecLog[0].Argv, " "), "auth.sh")
}

func TestFlatVerbs_AuthDoesNotCopyCredentialWhenLabAlreadyHasIt(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAuthScript(t, state, "claude-code")
	writeAgentManifest(t, state, "claude-code", `name: claude-code
command: claude
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: lab
      credential_file:
        host_path: ~/.claude/.credentials.json
        lab_path: ~/.claude/.credentials.json
        mode: "0600"
`)

	home := t.TempDir()
	t.Setenv("HOME", home)
	hostCredential := filepath.Join(home, ".claude", ".credentials.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hostCredential), 0755))
	require.NoError(t, os.WriteFile(hostCredential, []byte(`{"ok":true}`), 0600))
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "test -s") {
			return driver.MockExecResponse{ExitCode: 0}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown")
	require.NoError(t, err)
	require.Empty(t, mock.CopyLog)
	require.Len(t, mock.InteractiveExecLog, 1)
}

func TestFlatVerbs_AuthFallsBackToInteractiveWhenHostCredentialMissing(t *testing.T) {
	root, state, mock, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAuthScript(t, state, "claude-code")
	writeAgentManifest(t, state, "claude-code", `name: claude-code
command: claude
auth:
  default_mode: subscription
  modes:
    subscription:
      scope: lab
      credential_file:
        host_path: ~/.claude/.credentials.json
        lab_path: ~/.claude/.credentials.json
        mode: "0600"
`)

	t.Setenv("HOME", t.TempDir())
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		if strings.Contains(strings.Join(req.Argv, " "), "test -s") {
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown")
	require.NoError(t, err)
	require.Empty(t, mock.CopyLog)
	require.Len(t, mock.InteractiveExecLog, 1)
}

func TestAuthNamesTheInvalidAgent(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	createAliasLab(t, state, "gastown")

	_, _, err := execAlias(t, root, stdout, stderr, "auth", "gastown", "bad!")

	require.ErrorContains(t, err, `invalid agent name "bad!"`)
}

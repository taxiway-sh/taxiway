package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
)

// The running sidecar and the agents already hold these keys, so repeating the
// gateway phase must not change them.
func TestLabGatewayEnvKeepsKeysAndFollowsTheProxyPort(t *testing.T) {
	stateDir := t.TempDir()
	ref := config.LabRef{Lab: "mylab", Orch: "codex", Driver: "docker"}
	state := &RootState{
		Flags: GlobalFlags{StateDir: stateDir},
		Proxy: proxyRuntime{Context: "host", StateDir: t.TempDir(), Port: 4000},
	}
	require.NoError(t, ensureLabGatewayEnv(state, ref))
	first, err := readLabGatewayEnv(stateDir, ref)
	require.NoError(t, err)
	require.NotEmpty(t, first[labLiteLLMAPIKeyEnv])
	first[labLangfuseProjectPublicKeyEnv] = "pk-lf-lab"
	first[labLangfuseProjectSecretKeyEnv] = "sk-lf-lab"
	require.NoError(t, writeLabGatewayEnv(stateDir, ref, first))

	state.Proxy.Port = 4100
	require.NoError(t, ensureLabGatewayEnv(state, ref))

	second, err := readLabGatewayEnv(stateDir, ref)
	require.NoError(t, err)
	require.Contains(t, second[labLiteLLMBaseURLEnv], ":4100")
	for _, key := range []string{labLiteLLMAPIKeyEnv, labLangfuseProjectPublicKeyEnv, labLangfuseProjectSecretKeyEnv} {
		require.Equal(t, first[key], second[key], key)
	}
	info, err := os.Stat(labGatewayEnvPath(stateDir, ref))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// newLangfuseProvisioning serves a ready Langfuse and a fake Docker that runs
// psql as a shell command.
func newLangfuseProvisioning(t *testing.T, psql string) (*RootState, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(server.Close)
	address, err := url.Parse(server.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(address.Port())
	require.NoError(t, err)
	tmp := t.TempDir()
	state := &RootState{
		Flags:         GlobalFlags{StateDir: filepath.Join(tmp, "labs")},
		Proxy:         proxyRuntime{Context: "host", StateDir: filepath.Join(tmp, "proxy"), Port: port},
		Observability: observabilityRuntime{Context: "host", StateDir: filepath.Join(tmp, "observability")},
	}
	require.NoError(t, writeEnvValues(observabilityEnvPath(state), map[string]string{
		"LANGFUSE_INIT_ORG_ID": "org", "LANGFUSE_SALT": "salt",
	}))
	writeFakeDocker(t, fmt.Sprintf("#!/bin/sh\n%s\n", psql))
	return state, state.Flags.StateDir
}

func TestLangfuseProvisioningIsRepeatable(t *testing.T) {
	state, stateDir := newLangfuseProvisioning(t, "echo project-in-db")
	ref := config.LabRef{Lab: "mylab"}
	require.NoError(t, writeLabGatewayEnv(stateDir, ref, map[string]string{labLiteLLMAPIKeyEnv: "sk-lab"}))

	require.NoError(t, ensureLabLangfuseProject(state, stateDir, "", ref))
	first, err := readLabGatewayEnv(stateDir, ref)
	require.NoError(t, err)
	require.Equal(t, "project-in-db", first[labLangfuseProjectIDEnv], "an existing project wins over a new id")
	require.Equal(t, "sk-lab", first[labLiteLLMAPIKeyEnv])
	require.NotEmpty(t, first[labLangfuseProjectPublicKeyEnv])
	require.NotEmpty(t, first[labLangfuseProjectSecretKeyEnv])

	require.NoError(t, ensureLabLangfuseProject(state, stateDir, "", ref))
	second, err := readLabGatewayEnv(stateDir, ref)
	require.NoError(t, err)
	require.Equal(t, first, second)
}

// Keys saved for a project that was never created would make every trace fail.
func TestLangfuseProvisioningFailureSavesNoKeys(t *testing.T) {
	for name, tc := range map[string]struct{ psql, want string }{
		"database error": {"echo 'relation does not exist' >&2; exit 3", "relation does not exist"},
		"no project id":  {"exit 0", "no project id returned"},
	} {
		t.Run(name, func(t *testing.T) {
			state, stateDir := newLangfuseProvisioning(t, tc.psql)
			ref := config.LabRef{Lab: "mylab"}
			before := map[string]string{labLiteLLMAPIKeyEnv: "sk-lab"}
			require.NoError(t, writeLabGatewayEnv(stateDir, ref, before))

			require.ErrorContains(t, ensureLabLangfuseProject(state, stateDir, "", ref), tc.want)

			after, err := readLabGatewayEnv(stateDir, ref)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

const dashboardManifest = "name: codex\nports: [{name: dashboard, guest_port: 9100}]\n"

// installFakeSSH records the arguments of each SSH call and opens no connection.
func installFakeSSH(t *testing.T) string {
	t.Helper()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func TestPortForwardComesFromTheManifest(t *testing.T) {
	_, state, mock, _, _ := buildUpTestRoot(t)
	state.Driver = &namedTestDriver{MockDriver: mock, name: "lima"}
	state.Flags.DryRun = true
	ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "lima"}

	env := map[string]string{}
	require.NoError(t, preparePortForward(testCtx(t), state, ref, env))
	require.Empty(t, env, "no declared port")

	setManifest(t, state, "codex", dashboardManifest)
	require.NoError(t, preparePortForward(testCtx(t), state, ref, env))
	require.NotEmpty(t, env["TAXIWAY_DASHBOARD_HOST_PORT"])
}

func TestPortForwardIsPerLabAndPersistent(t *testing.T) {
	calls := installFakeSSH(t)
	_, state, mock, _, _ := buildUpTestRoot(t)
	state.Driver = &namedTestDriver{MockDriver: mock, name: "lima"}
	setManifest(t, state, "codex", dashboardManifest)
	forward := func(lab string) string {
		t.Helper()
		env := map[string]string{}
		ref := config.LabRef{Lab: lab, Orch: "codex", Driver: "lima"}
		require.NoError(t, preparePortForward(testCtx(t), state, ref, env))
		return env["TAXIWAY_DASHBOARD_HOST_PORT"]
	}
	for _, lab := range []string{"alpha", "beta"} {
		require.NoError(t, mock.Create(testCtx(t), idName(lab), driver.CreateOptions{}))
		require.NoError(t, mock.Start(testCtx(t), idName(lab)))
	}

	alpha := forward("alpha")
	require.NotEmpty(t, alpha)
	saved := filepath.Join(state.Flags.StateDir, "alpha", "dashboard.port")
	require.FileExists(t, saved)
	betaFirst := strconv.Itoa(portForwardCandidate("beta", 0))
	require.NoError(t, os.WriteFile(saved, []byte(betaFirst+"\n"), 0o644))
	require.Equal(t, betaFirst, forward("alpha"), "the lab keeps its saved port")
	beta := forward("beta")
	require.NotEmpty(t, beta)
	require.NotEqual(t, betaFirst, beta, "the port of another lab")
	log, err := os.ReadFile(calls)
	require.NoError(t, err)
	require.Contains(t, string(log), "127.0.0.1:"+alpha+":127.0.0.1:9100")
}

func TestUpAndStartGiveTheForwardedPortToTheStartScript(t *testing.T) {
	installFakeSSH(t)
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	state.Driver = &namedTestDriver{MockDriver: mock, name: "lima"}
	setManifest(t, state, "gastown", "name: gastown\nports: [{name: dashboard, guest_port: 9100}]\n")
	startPort := func(args ...string) string {
		t.Helper()
		mock.ExecLog, mock.ExecEnvLog = nil, nil
		_, _, err := execUpRoot(t, root, stdout, stderr, args...)
		require.NoError(t, err)
		for i, script := range mock.ExecLog {
			if script == "start.sh" {
				return mock.ExecEnvLog[i]["TAXIWAY_DASHBOARD_HOST_PORT"]
			}
		}
		t.Fatalf("start.sh did not run: %v", mock.ExecLog)
		return ""
	}

	port := startPort("up", "demo", "--type", "gastown", "--skip-gateway")

	require.NotEmpty(t, port)
	require.Equal(t, port, startPort("start", "demo"))
}

func TestDockerLabGetsNoForwardedPort(t *testing.T) {
	_, state, mock, _, _ := buildUpTestRoot(t)
	state.Driver = &namedTestDriver{MockDriver: mock, name: "docker"}
	setManifest(t, state, "codex", dashboardManifest)
	env := map[string]string{}

	require.NoError(t, preparePortForward(testCtx(t), state, config.LabRef{Lab: "demo", Orch: "codex", Driver: "docker"}, env))

	require.Empty(t, env)
}

func TestShippedDashboardPorts(t *testing.T) {
	for orch, guestPort := range map[string]int{"gastown": 8080, "gascity": 8372} {
		manifest, err := config.LoadOrchManifest(filepath.Join("..", ".."), orch)
		require.NoError(t, err)
		require.Equal(t, []config.OrchPort{{Name: "dashboard", GuestPort: guestPort}}, manifest.Ports, orch)
	}
	require.Equal(t, "TAXIWAY_DASHBOARD_HOST_PORT", portForwardEnvName("dashboard"))
}

func TestPreparePortForwardExplainsStoppedLimaLab(t *testing.T) {
	_, state, mock, _, _ := buildUpTestRoot(t)
	state.Driver = &namedTestDriver{MockDriver: mock, name: "lima"}
	setManifest(t, state, "codex", dashboardManifest)
	ref := config.LabRef{Lab: "demo", Orch: "codex", Driver: "lima"}

	err := preparePortForward(testCtx(t), state, ref, map[string]string{})

	require.Error(t, err)
	require.Contains(t, err.Error(), `lab "demo" is not running`)
	require.Contains(t, err.Error(), "taxiway up demo")
}

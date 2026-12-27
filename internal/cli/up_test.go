package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/discover"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/envfile"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

// buildUpTestRoot builds a cobra root with all commands including up/down/shell,
// backed by a MockDriver in a temp directory. Returns root, state (with typed
// MockDriver accessible), and stdout/stderr buffers.
func buildUpTestRoot(t *testing.T) (*cobra.Command, *RootState, *driver.MockDriver, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	tmp := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	installFakeWorkspaceGit(t, nil)

	// Minimal orchestrators/ structure
	for _, orch := range []string{"claude-code", "codex", "gastown"} {
		dir := filepath.Join(tmp, "orchestrators", orch)
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "install.sh"), []byte("#!/bin/bash\necho install\n"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "verify.sh"), []byte("#!/bin/bash\necho verify\n"), 0755))
	}
	// gastown also has start.sh
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "orchestrators", "gastown", "start.sh"), []byte("#!/bin/bash\necho start\n"), 0755))

	// Required scripts
	for _, p := range []string{"infra/commands"} {
		require.NoError(t, os.MkdirAll(filepath.Join(tmp, p), 0755))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "infra", "workspace"), 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(tmp, "infra", "workspace", "trust-mirror.sh"),
		[]byte("#!/bin/bash\necho mirror trusted\n"), 0755,
	))
	for _, script := range []string{
		"infra/commands/bootstrap.sh",
		"infra/commands/doctor.sh",
		"infra/commands/reset.sh",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(tmp, script), []byte("#!/bin/bash\necho ok\n"), 0755))
	}
	gatewayDir := filepath.Join(tmp, "infra", "gateway")
	require.NoError(t, os.MkdirAll(filepath.Join(gatewayDir, "litellm"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(gatewayDir, "litellm", "models.yaml"), []byte(`models:
  - name: claude-opus-4-8
    provider: anthropic
    upstream: claude-opus-4-8
    forward_client_headers: true
`), 0644))

	stateDir := filepath.Join(tmp, ".ID-state")
	mock := driver.NewMockDriver(stateDir)
	mock.RepoDir = tmp // allow Exec to translate /lab/ lab paths to real paths

	state := &RootState{
		RepoDir: tmp,
		Flags:   GlobalFlags{DryRun: false, StateDir: stateDir},
		Driver:  mock,
	}

	var stdout, stderr bytes.Buffer

	root := &cobra.Command{
		Use:          "taxiway",
		SilenceUsage: true,
	}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	wrapTestDriverForDryRun(root, state)

	root.AddCommand(
		newVersionCmd(state),
		newUpCmd(state),
		newPrepareCmd(state),
		newDownCmd(state),
		newShellCmd(state),
		newCreateCmd(state),
		newRmCmd(state),
		newListCmd(state),
		newCredentialsCmd(state),
		newLabAuthCmd(state),
		newGatewayCmd(state),
		newWorkspaceCmd(state),
		newStartCmd(state),
		newInstallCmd(state),
		newVerifyCmd(state),
		newBootstrapCmd(state),
		newResetCmd(state),
		newRunCmd(state),
		newDescribeCmd(state),
	)

	return root, state, mock, &stdout, &stderr
}

type namedTestDriver struct {
	*driver.MockDriver
	name        string
	exists      *bool
	createCalls []string
	startCalls  []string
}

func (d *namedTestDriver) Name() string {
	return d.name
}

func (d *namedTestDriver) Exists(ctx context.Context, id string) (bool, error) {
	if d.exists != nil {
		return *d.exists, nil
	}
	return d.MockDriver.Exists(ctx, id)
}

func (d *namedTestDriver) Create(ctx context.Context, id string, opts driver.CreateOptions) error {
	d.createCalls = append(d.createCalls, id)
	return d.MockDriver.Create(ctx, id, opts)
}

func (d *namedTestDriver) Start(ctx context.Context, id string) error {
	d.startCalls = append(d.startCalls, id)
	return d.MockDriver.Start(ctx, id)
}

// installFakeWorkspaceGit replaces Git on the host and in the lab.
func installFakeWorkspaceGit(t *testing.T, commands *[]string) {
	t.Helper()
	origHost, origLab := runWorkspaceGit, runInWorkspaceLab
	t.Cleanup(func() { runWorkspaceGit, runInWorkspaceLab = origHost, origLab })
	record := func(where string, args []string) {
		if commands != nil {
			*commands = append(*commands, where+" "+strings.Join(args, " "))
		}
	}
	runWorkspaceGit = func(_ context.Context, _, repo string, args ...string) (string, error) {
		record("host "+repo+" git", args)
		switch {
		case args[0] == "clone":
			return "", os.MkdirAll(args[len(args)-1], 0o755)
		case args[0] == "for-each-ref":
			return "ref\n", nil
		case slices.Contains(args, "bundle"):
			return "", os.WriteFile(args[slices.Index(args, "bundle")+3], nil, 0o600)
		}
		return "", nil
	}
	runInWorkspaceLab = func(_ context.Context, _ *RootState, _ config.LabRef, _ string, argv ...string) (string, error) {
		record("lab", argv)
		return "taxiway-mirror=absent\nfalse\n", nil
	}
}

func installFakeDockerForStoppedLab(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "docker.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
case "$1" in
  inspect)
    case "$*" in
      *'.State.Running'*)
        printf 'false\n'
        ;;
      *)
        printf 'taxiway-gastown\n'
        ;;
    esac
    exit 0
    ;;
  start|exec|cp)
    exit 0
    ;;
esac
printf 'unexpected docker invocation: %%s\n' "$*" >&2
exit 1
`, strconv.Quote(logPath))
	path := filepath.Join(binDir, "docker")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func addAgentScript(t *testing.T, state *RootState, agent, script string) {
	t.Helper()
	dir := filepath.Join(state.RepoDir, "agents", agent)
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, script),
		[]byte("#!/bin/bash\necho agent-"+script+"\n"), 0755,
	))
}

func addAuthScript(t *testing.T, state *RootState, agent string) {
	t.Helper()
	dir := filepath.Join(state.RepoDir, "agents", agent)
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "auth.sh"),
		[]byte("#!/bin/bash\nif [[ \"$TAXIWAY_EXECUTION_MODE\" == plan ]]; then echo '["+agent+"-auth] Checking authentication'; exit 0; fi\necho agent-auth.sh\n"), 0755,
	))
}

func writeAgentManifest(t *testing.T, state *RootState, agent, content string) {
	t.Helper()
	dir := filepath.Join(state.RepoDir, "agents", agent)
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(content), 0644))
}

func addAgentLifecycleScripts(t *testing.T, state *RootState, agent string) {
	t.Helper()
	addAgentScript(t, state, agent, "install.sh")
	addAgentScript(t, state, agent, "verify.sh")
	addAgentScript(t, state, agent, "auth.sh")
}

func addOrchestratorProfile(t *testing.T, state *RootState, orch, profile string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(state.RepoDir, "orchestrators", orch, "profiles", profile, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	}
}

func setAgents(t *testing.T, state *RootState, orch string, agents ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("name: " + orch + "\n")
	b.WriteString("agents:\n")
	for _, agent := range agents {
		b.WriteString("  - " + agent + "\n")
	}
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", orch, "manifest.yaml"),
		[]byte(b.String()), 0644,
	))
}

func setManifest(t *testing.T, state *RootState, orch, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", orch, "manifest.yaml"),
		[]byte(content), 0644,
	))
}

func execUpRoot(t *testing.T, root *cobra.Command, stdout, stderr *bytes.Buffer, args ...string) (string, string, error) {
	t.Helper()
	stdout.Reset()
	stderr.Reset()
	root.SetArgs(args)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func markPrepareCompleted(t *testing.T, stateDir, id string) {
	t.Helper()
	for _, phase := range []phases.Phase{
		phases.PhaseCreate,
		phases.PhaseBootstrap,
		phases.PhaseInstall,
		phases.PhaseVerify,
	} {
		require.NoError(t, phases.Mark(stateDir, id, phase))
	}
}

func indexOf(items []string, want string) int {
	for i, item := range items {
		if item == want {
			return i
		}
	}
	return -1
}

func agentEnvValues(logs []map[string]string) []string {
	var values []string
	for _, env := range logs {
		if agent := env["TAXIWAY_AGENT"]; agent != "" {
			values = append(values, agent)
		}
	}
	return values
}

// ---- taxiway up tests ----

// TestUp_FreshRun: all 5 pipeline phases run and markers are written.
// doctor is NOT a pipeline phase and must never be invoked by up.
func TestUp_FreshRun(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	out, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err, "expected no error\nstdout: %s", out)

	// Workspace is skipped without a configured repo; all other pipeline phase markers should be present.
	for _, p := range phases.Order {
		if p == phases.PhaseWorkspace {
			require.False(t, phases.Done(stateDir, id, p), "expected workspace to stay unmarked without a repo")
			continue
		}
		require.True(t, phases.Done(stateDir, id, p), "expected phase %s to be marked", p)
	}

	// Exec should have been called for bootstrap, install, verify, start
	// lab-doctor.sh must NOT be called by the pipeline (doctor is standalone)
	expectedScripts := []string{"bootstrap.sh", "install.sh", "verify.sh", "start.sh"}
	for _, script := range expectedScripts {
		require.True(t, containsStr(mock.ExecLog, script), "expected Exec called with %s, got %v", script, mock.ExecLog)
	}
	require.False(t, containsStr(mock.ExecLog, "lab-doctor.sh"), "lab-doctor.sh must not be invoked by up")
	require.Empty(t, mock.InteractiveExecLog, "auth must not run by default")
}

func TestUp_NoProfileLeavesOrchestratorDefaults(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.True(t, ok)
	require.Nil(t, ref.OrchestratorProfile)
	for _, cp := range mock.CopyLog {
		require.NotEqual(t, "/lab/orchestrator-profile", cp.Dst)
	}
	for _, env := range mock.ExecEnvLog {
		require.NotContains(t, env, "TAXIWAY_ORCH_PROFILE_NAME")
		require.NotContains(t, env, "TAXIWAY_ORCH_PROFILE_DIR")
		require.NotContains(t, env, "TAXIWAY_ORCH_PROFILE_CLEAR")
	}
}

func TestUp_ProfilePersistsAndInjectsRuntimeEnv(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	addOrchestratorProfile(t, state, "gastown", "budget", map[string]string{
		"settings/config.json": `{"type":"town-settings","default_agent":"claude-sonnet"}`,
	})

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--profile", "budget",
	)
	require.NoError(t, err)

	ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, ref.OrchestratorProfile)
	require.Equal(t, "budget", ref.OrchestratorProfile.Name)

	_, err = os.Stat(filepath.Join(state.Flags.StateDir, "gastown", "orchestrator-profile"))
	require.True(t, os.IsNotExist(err), "profile content must not be snapshotted into .ID-state")

	var profileCopy *driver.MockCopyCall
	for i := range mock.CopyLog {
		if mock.CopyLog[i].Dst == "/lab/orchestrator-profile" {
			profileCopy = &mock.CopyLog[i]
			break
		}
	}
	require.NotNil(t, profileCopy)
	require.Equal(t, idName("gastown"), profileCopy.ID)
	require.Equal(t, filepath.Join(state.RepoDir, "orchestrators", "gastown", "profiles", "budget"), profileCopy.Src)

	var startEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "start.sh" {
			startEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, startEnv)
	require.Equal(t, "budget", startEnv["TAXIWAY_ORCH_PROFILE_NAME"])
	require.Equal(t, "/lab/orchestrator-profile", startEnv["TAXIWAY_ORCH_PROFILE_DIR"])
	require.NotContains(t, startEnv, "TAXIWAY_ORCH_PROFILE_CLEAR")
}

func TestUp_SetPersistsAndInjectsEnv(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--set", "version=1.1.0",
	)
	require.NoError(t, err)

	ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, map[string]string{"version": "1.1.0"}, ref.Settings)

	var installEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "install.sh" {
			installEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, installEnv)
	require.Equal(t, "1.1.0", installEnv["TAXIWAY_SET_VERSION"])
}

func TestInstall_ResolvesManifestDefaultsWithoutPersistingThem(t *testing.T) {
	for _, selected := range []string{"", "explicit-model"} {
		t.Run(selected, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			setManifest(t, state, "gastown", `name: gastown
settings:
  - name: model
    default: manifest-model
`)
			ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}
			if selected != "" {
				ref.Settings = map[string]string{"model": selected}
			}
			require.NoError(t, mock.Create(context.Background(), idName(ref.Lab), driver.CreateOptions{}))
			require.NoError(t, mock.WriteLabRef(context.Background(), idName(ref.Lab), ref))
			_, _, err := execUpRoot(t, root, stdout, stderr, "install", ref.Lab)
			require.NoError(t, err)
			want := selected
			if want == "" {
				want = "manifest-model"
			}
			found := false
			for i, script := range mock.ExecLog {
				if script == "install.sh" {
					found = true
					require.Equal(t, want, mock.ExecEnvLog[i]["TAXIWAY_SET_MODEL"])
				}
			}
			require.True(t, found)
			stored, ok, err := mock.ReadLabRef(context.Background(), idName(ref.Lab))
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, ref.Settings, stored.Settings)
		})
	}
}

func TestInstall_ReusesPersistedSet(t *testing.T) {
	root, _, mock, stdout, stderr := buildUpTestRoot(t)
	ref := config.LabRef{
		Lab:      "gastown",
		Orch:     "gastown",
		Driver:   "mock",
		Settings: map[string]string{"version": "1.1.0"},
	}
	require.NoError(t, mock.Create(context.Background(), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(context.Background(), idName("gastown"), ref))

	_, _, err := execUpRoot(t, root, stdout, stderr, "install", "gastown")
	require.NoError(t, err)

	var installEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "install.sh" {
			installEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, installEnv)
	require.Equal(t, "1.1.0", installEnv["TAXIWAY_SET_VERSION"])
}

func TestUp_SetChangeRerunsCachedInstall(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}
	require.NoError(t, mock.Create(context.Background(), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(context.Background(), idName("gastown"), ref))
	require.NoError(t, phases.Mark(stateDir, idName("gastown"), phases.PhaseCreate))
	require.NoError(t, phases.Mark(stateDir, idName("gastown"), phases.PhaseBootstrap))
	require.NoError(t, phases.Mark(stateDir, idName("gastown"), phases.PhaseInstall))

	out, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--set", "version=1.1.0", "--prepare-only",
	)
	require.NoError(t, err)
	require.Contains(t, mock.ExecLog, "install.sh")
	require.NotContains(t, out, "install              (cached)")
}

func TestSetRejectsNormalisedCollision(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--set", "foo-bar=1", "--set", "foo.bar=2",
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "normalizes to TAXIWAY_SET_FOO_BAR")
}

func TestUp_ProfileMissingErrorsClearly(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--profile", "missing",
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orchestrator profile \"missing\"")
	require.Contains(t, err.Error(), "orchestrators/gastown/profiles/missing")
}

func TestRunNoProfileClearsPersistedProfile(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	addOrchestratorProfile(t, state, "gastown", "budget", map[string]string{
		"settings/config.json": `{"type":"town-settings","default_agent":"claude-sonnet"}`,
	})
	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--profile", "budget",
	)
	require.NoError(t, err)

	_, _, err = execUpRoot(t, root, stdout, stderr,
		"run", "gastown", "--force", "--no-profile",
	)
	require.NoError(t, err)

	ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.True(t, ok)
	require.Nil(t, ref.OrchestratorProfile)

	var startEnv map[string]string
	for i := len(mock.ExecLog) - 1; i >= 0; i-- {
		if mock.ExecLog[i] == "start.sh" {
			startEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, startEnv)
	require.Equal(t, "true", startEnv["TAXIWAY_ORCH_PROFILE_CLEAR"])
	require.NotContains(t, startEnv, "TAXIWAY_ORCH_PROFILE_NAME")
	require.NotContains(t, startEnv, "TAXIWAY_ORCH_PROFILE_DIR")
}

func TestPrepareProfilePreservesExistingWorkspace(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	addOrchestratorProfile(t, state, "gastown", "budget", map[string]string{
		"settings/config.json": `{"type":"town-settings","default_agent":"claude-sonnet"}`,
	})

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown",
		"--repo", "https://github.com/org/repo.git",
		"--prepare-only",
	)
	require.NoError(t, err)

	_, _, err = execUpRoot(t, root, stdout, stderr,
		"prepare", "gastown", "--type", "gastown", "--profile", "budget",
	)
	require.NoError(t, err)

	ref, ok, err := state.Driver.ReadLabRef(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, ref.Workspace)
	require.Equal(t, "https://github.com/org/repo.git", ref.Workspace.Repo)
	require.NotNil(t, ref.OrchestratorProfile)
	require.Equal(t, "budget", ref.OrchestratorProfile.Name)
}

func TestUp_AuthRunsBeforeStartByDefault(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown",
	)
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 1)
	require.Contains(t, strings.Join(mock.InteractiveExecLog[0].Argv, " "), "auth.sh")
	require.Contains(t, strings.Join(mock.InteractiveExecLog[0].Argv, " "), "TAXIWAY_AGENT=claude-code")
	require.Equal(t, LabWorkRoot, mock.InteractiveExecLog[0].Workdir)

	authOrder := indexOf(mock.CallLog, "interactive:auth.sh")
	startOrder := indexOf(mock.CallLog, "exec:start.sh")
	require.NotEqual(t, -1, authOrder)
	require.NotEqual(t, -1, startOrder)
	require.Less(t, authOrder, startOrder)
	require.True(t, phases.Done(stateDir, id, phases.PhaseAuth), "auth phase should be marked")
}

func TestUp_AuthRunsMultipleAgentsBeforeStartByDefault(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	setAgents(t, state, "gastown", "claude-code", "codex")
	addAgentLifecycleScripts(t, state, "claude-code")
	addAgentLifecycleScripts(t, state, "codex")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown",
	)
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 2)
	require.Contains(t, strings.Join(mock.InteractiveExecLog[0].Argv, " "), "TAXIWAY_AGENT=claude-code")
	require.Contains(t, strings.Join(mock.InteractiveExecLog[1].Argv, " "), "TAXIWAY_AGENT=codex")

	firstAuthOrder := indexOf(mock.CallLog, "interactive:auth.sh")
	startOrder := indexOf(mock.CallLog, "exec:start.sh")
	require.NotEqual(t, -1, firstAuthOrder)
	require.NotEqual(t, -1, startOrder)
	require.Less(t, firstAuthOrder, startOrder)
}

func TestUp_AuthRunsEvenWhenAuthPhaseCached(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	setAgents(t, state, "gastown", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown",
	)
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 1)
	require.True(t, phases.Done(config.StateDir(state.Flags.StateDir, state.RepoDir), idName("gastown"), phases.PhaseAuth))

	_, _, err = execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown",
	)
	require.NoError(t, err)
	require.Len(t, mock.InteractiveExecLog, 2)
	require.Contains(t, strings.Join(mock.InteractiveExecLog[1].Argv, " "), "auth.sh")
}

func TestUp_SkipAuthCheckSkipsAuthPhase(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	setAgents(t, state, "gastown", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--skip-auth-check",
	)
	require.NoError(t, err)
	require.Empty(t, mock.InteractiveExecLog)
	require.False(t, phases.Done(stateDir, id, phases.PhaseAuth), "auth phase should not be marked when skipped")
	require.True(t, phases.Done(stateDir, id, phases.PhaseStart), "start phase should still run")
}

func TestUp_InteractiveAuthFlagRemoved(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--interactive-auth",
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown flag")
}

func TestUp_SkipStartFlagRemoved(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--skip-start",
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown flag")
}

func TestUp_HelpDescribesAuthAndAvoidsDuplicateTypeDefault(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	out, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "test-claude-auth", "--type", "claude-code", "--help",
	)
	require.NoError(t, err)
	require.Contains(t, out, "Usage:\n  taxiway up <lab> [--type <orch>] [flags]")
	require.Contains(t, out, "prepare: create -> bootstrap -> install -> verify")
	require.Contains(t, out, "run:     gateway -> workspace -> auth -> start")
	require.Contains(t, out, "--skip-gateway")
	require.Contains(t, out, "By default, taxiway up runs prepare then run.")
	require.Contains(t, out, "--type <orch>   required when creating a new lab (defaults to claude-code)")
	require.Contains(t, out, "ignored when resuming — type is read from ref.json instead")
	require.Contains(t, out, "--prepare-only")
	require.Contains(t, out, "--skip-auth-check")
	require.Contains(t, out, "skip declared agent authentication checks before start")
	require.Contains(t, out, "--profile <name>")
	require.Contains(t, out, "orchestrators/<orch>/profiles/<name>")
	require.Contains(t, out, "--no-profile")
	require.NotContains(t, out, "--skip-start")
	require.NotContains(t, out, "(default: claude-code) (default \"claude-code\")")
	require.Empty(t, stderr.String())
}

func TestLabCreatingCommandsHelpDescribeLabNameLimit(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)
	expected := "Lab names must be 48 characters or fewer and contain only letters, numbers, dashes, or underscores."

	for _, args := range [][]string{
		{"up", "--help"},
		{"prepare", "--help"},
		{"create", "--help"},
	} {
		out, _, err := execUpRoot(t, root, stdout, stderr, args...)
		require.NoError(t, err)
		require.Contains(t, out, expected, args)
	}
}

func TestUp_InstallAndVerifyRunDeclaredAgentLifecycle(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	setAgents(t, state, "gastown", "claude-code", "codex")
	addAgentLifecycleScripts(t, state, "claude-code")
	addAgentLifecycleScripts(t, state, "codex")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown", "--prepare-only",
	)
	require.NoError(t, err)

	require.ElementsMatch(t, []string{"claude-code", "codex", "claude-code", "codex"}, agentEnvValues(mock.ExecEnvLog))
}

// TestUp_DoctorNotInPipeline: up never calls lab-doctor.sh regardless of state.
func TestUp_DoctorNotInPipeline(t *testing.T) {
	root, _, mock, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	require.False(t, containsStr(mock.ExecLog, "lab-doctor.sh"),
		"lab-doctor.sh must never be invoked by the up pipeline, got ExecLog: %v", mock.ExecLog)
}

// TestUp_Cached: second run should not re-execute Exec.
func TestUp_Cached(t *testing.T) {
	root, _, mock, stdout, stderr := buildUpTestRoot(t)

	// First run
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	firstExecCount := len(mock.ExecLog)
	require.Greater(t, firstExecCount, 0, "first run should have executed scripts")

	// Second run
	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	// No additional Exec calls
	require.Equal(t, firstExecCount, len(mock.ExecLog), "second run must not re-execute scripts")

	// Output should mention cached
	out := stdout.String()
	require.Contains(t, out, "cached", "second run output should mention cached phases")
}

func TestUp_RestartsStoppedCachedLab(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	id := idName("gastown")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)
	firstStartCount := countStr(mock.ExecLog, "start.sh")
	require.Equal(t, 1, firstStartCount)

	_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)
	st, err := state.Driver.Status(testCtx(t), id)
	require.NoError(t, err)
	require.Equal(t, "stopped", st.State)

	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	st, err = state.Driver.Status(testCtx(t), id)
	require.NoError(t, err)
	require.Equal(t, "running", st.State)
	require.Equal(t, firstStartCount+1, countStr(mock.ExecLog, "start.sh"))
}

func TestUp_RestartsSidecarWhenResumingStoppedCachedLab(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	var ensured []config.LabRef
	orig := ensureLabLiteLLMSidecarForUp
	ensureLabLiteLLMSidecarForUp = func(_ context.Context, _ *RootState, ref config.LabRef) error {
		ensured = append(ensured, ref)
		return nil
	}
	t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)
	require.Len(t, ensured, 1)

	_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)

	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	require.Len(t, ensured, 2)
	require.Equal(t, "gastown", ensured[1].Lab)
}

// TestResumeRestartsStoppedLab covers the commands that skip the create phase
// and the documented create-then-start restart.
func TestResumeRestartsStoppedLab(t *testing.T) {
	for _, tc := range []struct {
		name     string
		commands [][]string
	}{
		{"up --from start", [][]string{{"up", "gastown", "--from", "start"}}},
		{"run", [][]string{{"run", "gastown"}}},
		{"create then start", [][]string{{"create", "gastown", "--type", "gastown"}, {"start", "gastown"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			var gatewayStarts, startsBeforeGateway int
			orig := ensureLabLiteLLMSidecarForUp
			ensureLabLiteLLMSidecarForUp = func(context.Context, *RootState, config.LabRef) error {
				gatewayStarts++
				startsBeforeGateway = countStr(mock.ExecLog, "start.sh")
				return nil
			}
			t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })

			_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
			require.NoError(t, err)
			_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
			require.NoError(t, err)
			starts := countStr(mock.ExecLog, "start.sh")
			gatewayStarts = 0

			for _, args := range tc.commands {
				_, _, err = execUpRoot(t, root, stdout, stderr, args...)
				require.NoError(t, err)
			}

			running, err := state.Driver.Running(testCtx(t), idName("gastown"))
			require.NoError(t, err)
			require.True(t, running)
			require.Equal(t, 1, gatewayStarts)
			require.Equal(t, starts, startsBeforeGateway, "the gateway comes back before the agents")
			require.Equal(t, starts+1, countStr(mock.ExecLog, "start.sh"))
		})
	}
}

func TestResumeWithSkipGatewayLeavesTheGatewayAlone(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	gatewayStarts := 0
	orig := ensureLabLiteLLMSidecarForUp
	ensureLabLiteLLMSidecarForUp = func(context.Context, *RootState, config.LabRef) error {
		gatewayStarts++
		return nil
	}
	t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)
	require.True(t, phases.Done(state.Flags.StateDir, idName("gastown"), phases.PhaseGateway))
	_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)
	starts := countStr(mock.ExecLog, "start.sh")
	gatewayStarts = 0

	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--from", "start", "--skip-gateway")

	require.NoError(t, err)
	require.Zero(t, gatewayStarts)
	require.Equal(t, starts+1, countStr(mock.ExecLog, "start.sh"))
}

func TestResumeRetryStartsAgentsAfterGatewayFailure(t *testing.T) {
	for _, command := range [][]string{{"up", "gastown"}, {"up", "gastown", "--from", "start"}, {"run", "gastown"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			root, _, mock, stdout, stderr := buildUpTestRoot(t)
			fail, gatewayStarts := false, 0
			orig := ensureLabLiteLLMSidecarForUp
			ensureLabLiteLLMSidecarForUp = func(context.Context, *RootState, config.LabRef) error {
				if fail {
					return errors.New("gateway refused")
				}
				gatewayStarts++
				return nil
			}
			t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })
			_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
			require.NoError(t, err)
			_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
			require.NoError(t, err)
			starts := countStr(mock.ExecLog, "start.sh")

			fail = true
			_, _, err = execUpRoot(t, root, stdout, stderr, command...)
			require.ErrorContains(t, err, "gateway refused")
			require.Equal(t, starts, countStr(mock.ExecLog, "start.sh"))
			fail, gatewayStarts = false, 0
			_, _, err = execUpRoot(t, root, stdout, stderr, command...)
			require.NoError(t, err)

			require.Equal(t, 1, gatewayStarts, "the lab already runs, but its gateway does not")
			require.Equal(t, starts+1, countStr(mock.ExecLog, "start.sh"))
		})
	}
}

// interruptedSetupDriver counts the calls that finish an interrupted creation.
// It can lose its container or VM, and can stop Create and Start before the end
// of their setup, which leaves the lab running.
type interruptedSetupDriver struct {
	*driver.MockDriver
	starts    int
	removed   bool
	interrupt bool
}

func (d *interruptedSetupDriver) setupError() error {
	if d.interrupt {
		return errors.New("setup interrupted")
	}
	return nil
}

func (d *interruptedSetupDriver) Exists(ctx context.Context, id string) (bool, error) {
	if d.removed {
		return false, nil
	}
	return d.MockDriver.Exists(ctx, id)
}

func (d *interruptedSetupDriver) Running(ctx context.Context, id string) (bool, error) {
	if d.removed {
		return false, nil
	}
	return d.MockDriver.Running(ctx, id)
}

func (d *interruptedSetupDriver) Create(ctx context.Context, id string, opts driver.CreateOptions) error {
	d.removed = false
	if err := d.MockDriver.Create(ctx, id, opts); err != nil {
		return err
	}
	return d.setupError()
}

func (d *interruptedSetupDriver) Start(ctx context.Context, id string) error {
	d.starts++
	if err := d.MockDriver.Start(ctx, id); err != nil {
		return err
	}
	return d.setupError()
}

// The create marker of an earlier success must not hide an interrupted setup.
func TestUpFinishesInterruptedSetupOfLabCreatedBefore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		removed bool
		command []string
	}{
		{"removed outside Taxiway", true, []string{"up", "gastown"}},
		{"stopped", false, []string{"up", "gastown"}},
		{"stopped, --from start", false, []string{"up", "gastown", "--from", "start"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			lab := &interruptedSetupDriver{MockDriver: mock}
			state.Driver = lab
			_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
			require.NoError(t, err)
			if tc.removed {
				lab.removed = true
			} else {
				_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
				require.NoError(t, err)
			}

			lab.interrupt = true
			_, _, err = execUpRoot(t, root, stdout, stderr, tc.command...)
			require.ErrorContains(t, err, "setup interrupted")
			require.False(t, phases.Done(state.Flags.StateDir, idName("gastown"), phases.PhaseCreate))

			lab.interrupt, lab.starts = false, 0
			_, _, err = execUpRoot(t, root, stdout, stderr, tc.command...)
			require.NoError(t, err)
			require.Equal(t, 1, lab.starts)
			require.True(t, phases.Done(state.Flags.StateDir, idName("gastown"), phases.PhaseCreate))
		})
	}
}

func TestUpFromFinishesInterruptedCreationOfRunningLab(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	lab := &interruptedSetupDriver{MockDriver: mock}
	state.Driver = lab
	_, _, err := execUpRoot(t, root, stdout, stderr, "create", "gastown", "--type", "gastown")
	require.NoError(t, err)
	id := idName("gastown")
	require.NoError(t, phases.Clear(state.Flags.StateDir, id, phases.PhaseCreate))
	lab.starts = 0

	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--from", "bootstrap")

	require.NoError(t, err)
	require.Equal(t, 1, lab.starts)
	require.True(t, phases.Done(state.Flags.StateDir, id, phases.PhaseCreate))
}

func TestResumeDryRunShowsStoppedLabRestart(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)
	_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)

	out, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--from", "start", "--dry-run")
	require.NoError(t, err)
	require.Contains(t, out, "Starting existing Mock lab runtime")
	require.Contains(t, out, "Reconciling LiteLLM sidecar")
	require.Contains(t, out, "Reloading shared gateway proxy")
	running, err := state.Driver.Running(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.False(t, running)

	out, _, err = execUpRoot(t, root, stdout, stderr, "create", "gastown", "--type", "gastown", "--dry-run")
	require.NoError(t, err)
	require.Contains(t, out, "Reconciling LiteLLM sidecar")
	require.Contains(t, out, "Reloading shared gateway proxy")
}

func TestPhaseCommandOnStoppedLabSaysHowToStartIt(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)
	_, _, err = execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)

	_, _, err = execUpRoot(t, root, stdout, stderr, "start", "gastown")
	require.ErrorContains(t, err, `lab "gastown" is not running; start it with: taxiway up gastown`)
}

func TestUp_ReconcilesSidecarWhenGatewayCached(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)

	var ensured []config.LabRef
	orig := ensureLabLiteLLMSidecarForUp
	ensureLabLiteLLMSidecarForUp = func(_ context.Context, _ *RootState, ref config.LabRef) error {
		ensured = append(ensured, ref)
		return nil
	}
	t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)
	require.Len(t, ensured, 1)

	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	require.Len(t, ensured, 2)
	require.Equal(t, "gastown", ensured[1].Lab)
}

// TestUp_Force: --force re-runs all phases on the second run.
func TestUp_Force(t *testing.T) {
	root, _, mock, stdout, stderr := buildUpTestRoot(t)

	// First run (normal)
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	firstExecCount := len(mock.ExecLog)

	// Second run with --force
	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--force")
	require.NoError(t, err)

	// Should have executed scripts again (at least as many as the first run minus create phase which uses Create/Start)
	require.Greater(t, len(mock.ExecLog), firstExecCount, "--force should re-execute scripts")
}

// TestUp_From: --from install skips create phase and bootstrap; runs install, verify, start.
func TestUp_From(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	// Pre-mark create phase and bootstrap so the lab exists and the phase is done
	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, phases.Mark(stateDir, id, phases.PhaseCreate))
	require.NoError(t, phases.Mark(stateDir, id, phases.PhaseBootstrap))

	// Run from install
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--from", "install")
	require.NoError(t, err)

	// install and verify should have been executed; lab-doctor.sh must not
	require.True(t, containsStr(mock.ExecLog, "install.sh"), "install should run")
	require.True(t, containsStr(mock.ExecLog, "verify.sh"), "verify should run")
	require.False(t, containsStr(mock.ExecLog, "lab-doctor.sh"), "lab-doctor.sh must not run")

	// Markers for install, verify, and start should be written
	for _, p := range []phases.Phase{phases.PhaseInstall, phases.PhaseVerify, phases.PhaseStart} {
		require.True(t, phases.Done(stateDir, id, p), "phase %s should be marked", p)
	}
}

func TestUp_FromStartReusesExistingTypeWhenTypeOmitted(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{
		Lab:    "gastown",
		Orch:   "gastown",
		Driver: "mock",
	}))

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--from", "start", "--force")
	require.NoError(t, err)
	require.Equal(t, 1, countStr(mock.ExecLog, "start.sh"))
	require.NotContains(t, stderr.String(), "requested \"claude-code\"")

	_, _, err = execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "codex", "--from", "start", "--force")
	require.Error(t, err)
	require.Contains(t, err.Error(), "requested \"codex\"")
	require.Contains(t, stderr.String(), "   For another type, create another lab; this one stays as it is: taxiway up <new-lab> --type <type>\n"+
		"   If its container or VM is still there, omit --type to re-use it.\n"+
		"   `taxiway rm gastown` would delete this lab, with its work, pushes, tasks, recordings and traces.\n")
}

func TestUp_FromStartFailsBeforeDriverWhenCreateMissing(t *testing.T) {
	root, _, mock, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--from", "start", "--force")

	require.Error(t, err)
	require.Contains(t, err.Error(), `cannot resume from phase "start"`)
	require.Contains(t, err.Error(), `missing required earlier phase "create"`)
	require.Contains(t, err.Error(), `taxiway up gastown --type gastown --force`)
	require.Empty(t, mock.ExecLog)
}

func TestResumePreflightUsesRecordedDriver(t *testing.T) {
	_, state, mock, _, _ := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}

	selectedExists := false
	state.Driver = &namedTestDriver{MockDriver: mock, name: "lima", exists: &selectedExists}
	_ = installFakeDockerForStoppedLab(t)

	err := preflightResumePrerequisites(testCtx(t), state, id, stateDir, ref, runUpOpts{from: phases.PhaseGateway}, 4)
	require.NoError(t, err)
}

func TestUp_BootstrapFailureDoesNotMarkCompletion(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	mock.FailExec["bootstrap.sh"] = errors.New("Node.js 24 and a working npm are required")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.ErrorContains(t, err, "Node.js 24 and a working npm are required")
	require.True(t, phases.Done(stateDir, id, phases.PhaseCreate))
	for _, phase := range []phases.Phase{phases.PhaseBootstrap, phases.PhaseInstall, phases.PhaseVerify} {
		require.False(t, phases.Done(stateDir, id, phase), "failed bootstrap must not complete %s", phase)
	}
	require.False(t, containsStr(mock.ExecLog, "install.sh"), "agent installation must not follow a failed bootstrap")
}

// TestUp_FailureMidway: if install fails, its marker is absent; bootstrap marker is present.
func TestUp_FailureMidway(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	// Inject failure for install.sh
	mock.FailExec["install.sh"] = errors.New("injected install failure")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.Error(t, err, "expected error when install fails")
	require.True(t, strings.Contains(err.Error(), "install") || strings.Contains(err.Error(), "injected"),
		"error should mention install or injected failure, got: %v", err)

	// bootstrap should be marked (ran successfully before install)
	require.True(t, phases.Done(stateDir, id, phases.PhaseBootstrap), "bootstrap should be marked")

	// install should NOT be marked (it failed)
	require.False(t, phases.Done(stateDir, id, phases.PhaseInstall), "install marker should not exist after failure")

	// verify should NOT be marked (not reached)
	require.False(t, phases.Done(stateDir, id, phases.PhaseVerify), "verify should not be marked")
}

func TestUp_SkipGateway(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--skip-gateway")
	require.NoError(t, err)

	require.False(t, phases.Done(stateDir, id, phases.PhaseGateway), "gateway should not be marked with --skip-gateway")

	// start should still run
	require.True(t, phases.Done(stateDir, id, phases.PhaseStart), "start should still run without --skip-gateway affecting it")
	require.True(t, containsStr(mock.ExecLog, "start.sh"), "start.sh should be called")

	require.Empty(t, mock.CopyLog, "Copy should not be called when gateway is skipped")

	// Output should mention skip reason
	out := stdout.String()
	require.Contains(t, out, "--skip-gateway")
}

// TestUp_PrepareOnlyStopsBeforeRunSegment: --prepare-only runs prepare and skips run.
func TestUp_PrepareOnlyStopsBeforeRunSegment(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	proxyDir := filepath.Join(state.RepoDir, ".proxy")
	observabilityDir := filepath.Join(state.RepoDir, ".observability")
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_PROXY_DIR", proxyDir)
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", observabilityDir)
	require.NoError(t, os.MkdirAll(proxyDir, 0o700))
	require.NoError(t, os.MkdirAll(observabilityDir, 0o700))
	require.NoError(t, os.WriteFile(proxyRuntimeStatePath(proxyDir), []byte(`{"port":55124}`+"\n"), 0o600))

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--prepare-only")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseCreate), "create should be marked with --prepare-only")
	require.True(t, phases.Done(stateDir, id, phases.PhaseBootstrap), "bootstrap should be marked with --prepare-only")
	require.True(t, phases.Done(stateDir, id, phases.PhaseInstall), "install should be marked with --prepare-only")
	require.True(t, phases.Done(stateDir, id, phases.PhaseVerify), "verify should be marked with --prepare-only")
	require.False(t, phases.Done(stateDir, id, phases.PhaseGateway), "gateway should not be marked with --prepare-only")
	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "workspace should not be marked with --prepare-only")
	require.False(t, phases.Done(stateDir, id, phases.PhaseAuth), "auth should not be marked with --prepare-only")
	require.False(t, phases.Done(stateDir, id, phases.PhaseStart), "start should not be marked with --prepare-only")

	// No Copy should have been attempted
	require.Empty(t, mock.CopyLog, "Copy should not be called in prepare-only mode")

	require.NoFileExists(t, proxyConfigStatePath(proxyDir))
}

func TestPrepareCommandRunsPrepareSegment(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	_, _, err := execUpRoot(t, root, stdout, stderr, "prepare", "gastown", "--type", "gastown")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseCreate), "create should be marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseBootstrap), "bootstrap should be marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseInstall), "install should be marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseVerify), "verify should be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseGateway), "gateway should not be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "workspace should not be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseAuth), "auth should not be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseStart), "start should not be marked")
	require.False(t, containsStr(mock.ExecLog, "start.sh"), "start should not run during prepare")
}

func TestPrepareKeepsTheTypeOfAnExistingLab(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		installs int
	}{
		{"setting", []string{"--set", "version=1.1.0"}, 1},
		{"profile", []string{"--profile", "budget"}, 0},
		{"force", []string{"--force"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			addOrchestratorProfile(t, state, "gastown", "budget", map[string]string{
				"settings/config.json": `{"type":"town-settings","default_agent":"claude-sonnet"}`,
			})
			id := createCLITestLabWithOrch(t, state, "demo", "gastown")
			markPrepareCompleted(t, state.Flags.StateDir, id)

			_, _, err := execUpRoot(t, root, stdout, stderr, append([]string{"prepare", "demo"}, tc.args...)...)

			require.NoError(t, err)
			ref, ok, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, "gastown", ref.Orch)
			require.Equal(t, tc.installs, countStr(mock.ExecLog, "install.sh"))
			for i, script := range mock.ExecLog {
				if script == "install.sh" {
					require.Equal(t, "gastown", mock.ExecEnvLog[i]["TAXIWAY_ORCH"])
				}
			}
		})
	}
}

// removableRuntimeDriver finds a lab by its runtime, as Docker and Lima do. The
// mock alone also finds one whose saved files are all that is left.
type removableRuntimeDriver struct{ *driver.MockDriver }

func (d removableRuntimeDriver) Exists(ctx context.Context, id string) (bool, error) {
	// Running fails when the saved lab has no runtime.
	_, err := d.Running(ctx, id)
	return err == nil, nil
}

func TestPrepareRefusesAnotherTypeAndSavesNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		created bool
	}{
		{"existing container", true},
		{"container gone", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			state.Driver = removableRuntimeDriver{mock}
			id := idName("demo")
			if tc.created {
				require.NoError(t, mock.Create(testCtx(t), id, driver.CreateOptions{}))
			}
			saved := config.LabRef{Lab: "demo", Orch: "gastown", Driver: "mock"}
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, saved))
			markPrepareCompleted(t, state.Flags.StateDir, id)

			_, _, err := execUpRoot(t, root, stdout, stderr, "prepare", "demo", "--type", "codex", "--set", "version=1.1.0")

			require.ErrorContains(t, err, `lab "demo" already exists with orchestrator type "gastown" (requested "codex")`)
			require.Contains(t, stderr.String(), "   For another type, create another lab; this one stays as it is: taxiway up <new-lab> --type <type>\n"+
				"   If its container or VM is still there, omit --type to re-use it.\n"+
				"   `taxiway rm demo` would delete this lab, with its work, pushes, tasks, recordings and traces.\n")
			ref, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, saved, ref)
			require.Empty(t, mock.ExecLog)
			exists, err := state.Driver.Exists(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, tc.created, exists)
		})
	}
}

func TestRunCommandRunsRunSegment(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	markPrepareCompleted(t, stateDir, id)

	_, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseCreate), "create should remain marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseBootstrap), "bootstrap should remain marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseInstall), "install should remain marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseVerify), "verify should remain marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseGateway), "gateway should be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "workspace should not be marked without a repo")
	require.True(t, phases.Done(stateDir, id, phases.PhaseAuth), "auth should be marked")
	require.True(t, phases.Done(stateDir, id, phases.PhaseStart), "start should be marked")
	require.True(t, containsStr(mock.ExecLog, "start.sh"), "start should run during run")
}

func TestRunCommandRequiresPrepareCompleted(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))

	_, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown")
	require.Error(t, err)
	require.Contains(t, err.Error(), `cannot run lab "gastown"`)
	require.Contains(t, err.Error(), `missing required prepare phase "verify"`)
	require.Contains(t, err.Error(), `taxiway prepare gastown --type gastown`)
	require.False(t, phases.Done(stateDir, id, phases.PhaseGateway), "gateway should not be marked")
	require.Empty(t, mock.ExecLog, "run should stop before runtime phase scripts")
}

func TestRunCommandShowsGatewayProgressWhenReconcilingCachedGateway(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	markPrepareCompleted(t, stateDir, id)
	require.NoError(t, phases.Mark(stateDir, id, phases.PhaseGateway))

	var ensured []string
	orig := ensureLabLiteLLMSidecarForUp
	ensureLabLiteLLMSidecarForUp = func(_ context.Context, _ *RootState, ref config.LabRef) error {
		ensured = append(ensured, ref.Lab)
		return nil
	}
	t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })

	out, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown", "--skip-workspace", "--skip-auth-check")
	require.NoError(t, err)

	require.Equal(t, []string{"gastown"}, ensured)
	require.Contains(t, out, "  ⏵  gateway")
	require.Contains(t, out, "  ✓  gateway              (ready)")
	require.Less(t, strings.Index(out, "  ⏵  gateway"), strings.Index(out, "  ✓  gateway              (ready)"))
	require.Empty(t, mock.CopyLog)
}

func TestRunCommandDryRunDoesNotReconcileCachedGateway(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	markPrepareCompleted(t, stateDir, id)
	require.NoError(t, phases.Mark(stateDir, id, phases.PhaseGateway))

	ensured := 0
	orig := ensureLabLiteLLMSidecarForUp
	ensureLabLiteLLMSidecarForUp = func(_ context.Context, _ *RootState, _ config.LabRef) error {
		ensured++
		return nil
	}
	t.Cleanup(func() { ensureLabLiteLLMSidecarForUp = orig })

	out, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown", "--skip-workspace", "--skip-auth-check", "--dry-run")
	require.NoError(t, err)
	require.Zero(t, ensured)
	require.Contains(t, out, "Reconciling LiteLLM sidecar")
	require.Contains(t, out, "Reloading shared gateway proxy")
	require.Contains(t, out, "gateway              (ready)")
	require.Contains(t, out, "No changes were made.")
}

func TestGatewayCommandMarksPhaseWithoutRefreshingProxyPage(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	proxyDir := filepath.Join(state.RepoDir, ".proxy")
	observabilityDir := filepath.Join(state.RepoDir, ".observability")
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_RUNTIME_DIR", state.RepoDir)
	t.Setenv("TAXIWAY_PROXY_DIR", proxyDir)
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", observabilityDir)
	require.NoError(t, os.MkdirAll(proxyDir, 0o700))
	require.NoError(t, os.MkdirAll(observabilityDir, 0o700))
	require.NoError(t, os.WriteFile(proxyRuntimeStatePath(proxyDir), []byte(`{"port":55124}`+"\n"), 0o600))

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	for _, phase := range []phases.Phase{phases.PhaseCreate, phases.PhaseBootstrap, phases.PhaseInstall, phases.PhaseVerify} {
		require.NoError(t, phases.Mark(stateDir, id, phase))
	}
	_, err := ensureProxyConfigForState(state, stateDir, proxyDir)
	require.NoError(t, err)
	before, err := os.ReadFile(proxyConfigStatePath(proxyDir))
	require.NoError(t, err)

	_, _, err = execUpRoot(t, root, stdout, stderr, "gateway", "gastown")
	require.NoError(t, err)
	require.True(t, phases.Done(stateDir, id, phases.PhaseGateway))

	after, err := os.ReadFile(proxyConfigStatePath(proxyDir))
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
}

func TestRunCommandProvisionsLabGatewayRuntimeEnv(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	markPrepareCompleted(t, stateDir, id)

	var copiedEnv string
	mock.CopyResponder = func(_ string, srcHost string, _ string) error {
		data, err := os.ReadFile(srcHost)
		require.NoError(t, err)
		copiedEnv = string(data)
		return nil
	}

	_, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown")
	require.NoError(t, err)

	values, err := envfile.Load(labGatewayEnvPath(stateDir, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	require.NoError(t, err)
	require.NotEmpty(t, values[labLiteLLMAPIKeyEnv])
	require.Equal(t, "http://gastown.litellm.internal:4000", values[labLiteLLMBaseURLEnv])
	require.Contains(t, copiedEnv, "TAXIWAY_LITELLM_API_KEY='")
	require.Contains(t, copiedEnv, "TAXIWAY_LITELLM_BASE_URL='http://gastown.litellm.internal:4000'")
}

func TestRunCommandWithMockDriverDoesNotCreateObservabilityRuntime(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	id := idName("gastown")
	proxyDir := filepath.Join(state.RepoDir, ".proxy")
	observabilityDir := filepath.Join(state.RepoDir, ".observability")
	t.Setenv("TAXIWAY_CONTEXT", "dev")
	t.Setenv("TAXIWAY_CONTEXT_ID", "a1b2c3d4")
	t.Setenv("TAXIWAY_PROXY_DIR", proxyDir)
	t.Setenv("TAXIWAY_OBSERVABILITY_DIR", observabilityDir)
	t.Setenv("TAXIWAY_RUNTIME_DIR", state.RepoDir)

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	markPrepareCompleted(t, stateDir, id)

	_, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown")
	require.NoError(t, err)

	require.NoFileExists(t, filepath.Join(proxyDir, "runtime.json"))
	require.NoFileExists(t, filepath.Join(observabilityDir, "runtime.json"))
}

func TestRunCommandProvisionsLabLangfuseProjectBeforeSidecarWhenObservabilityIsRunning(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, ref))
	markPrepareCompleted(t, stateDir, id)

	var calls []string
	origShouldProvision := shouldProvisionLabLangfuseProject
	origEnsureLangfuse := ensureLabLangfuseProjectForGateway
	origEnsureSidecar := ensureLabLiteLLMSidecarForUp
	shouldProvisionLabLangfuseProject = func(_ *RootState) bool {
		return true
	}
	ensureLabLangfuseProjectForGateway = func(_ *RootState, stateDir, _ string, ref config.LabRef) error {
		values, err := readLabGatewayEnv(stateDir, ref)
		require.NoError(t, err)
		require.NotEmpty(t, values[labLiteLLMAPIKeyEnv])
		values[labLangfuseProjectIDEnv] = "project-gastown"
		values[labLangfuseProjectNameEnv] = ref.Lab
		values[labLangfuseProjectPublicKeyEnv] = "pk-lf-gastown"
		values[labLangfuseProjectSecretKeyEnv] = "sk-lf-gastown"
		calls = append(calls, "langfuse")
		return writeLabGatewayEnv(stateDir, ref, values)
	}
	ensureLabLiteLLMSidecarForUp = func(_ context.Context, _ *RootState, ref config.LabRef) error {
		values, err := readLabGatewayEnv(stateDir, ref)
		require.NoError(t, err)
		require.Equal(t, "project-gastown", values[labLangfuseProjectIDEnv])
		require.Equal(t, "pk-lf-gastown", values[labLangfuseProjectPublicKeyEnv])
		require.Equal(t, "sk-lf-gastown", values[labLangfuseProjectSecretKeyEnv])
		calls = append(calls, "sidecar")
		return nil
	}
	t.Cleanup(func() {
		shouldProvisionLabLangfuseProject = origShouldProvision
		ensureLabLangfuseProjectForGateway = origEnsureLangfuse
		ensureLabLiteLLMSidecarForUp = origEnsureSidecar
	})

	_, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown")
	require.NoError(t, err)

	values, err := envfile.Load(labGatewayEnvPath(stateDir, ref))
	require.NoError(t, err)
	require.Equal(t, "project-gastown", values[labLangfuseProjectIDEnv])
	require.Equal(t, "gastown", values[labLangfuseProjectNameEnv])
	require.Equal(t, []string{"langfuse", "sidecar"}, calls)
}

func TestGatewayCommandRunsPhase(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))

	_, _, err := execUpRoot(t, root, stdout, stderr, "gateway", "gastown")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseGateway), "gateway should be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "workspace should not be marked")
}

func TestGatewayPreservesExistingLabEnvBlocks(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	id := idName("gastown")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))

	existing := "EXAMPLE_API_KEY='secret'\n"
	mock.ExecResponder = func(_ string, req driver.ExecRequest) driver.MockExecResponse {
		argv := strings.Join(req.Argv, " ")
		if strings.Contains(argv, `cat "$HOME/.config/taxiway/env"`) {
			return driver.MockExecResponse{ExitCode: 0, Stdout: existing}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}
	var copiedEnv string
	mock.CopyResponder = func(_ string, srcHost string, _ string) error {
		data, err := os.ReadFile(srcHost)
		require.NoError(t, err)
		copiedEnv = string(data)
		return nil
	}

	_, _, err := execUpRoot(t, root, stdout, stderr, "gateway", "gastown")
	require.NoError(t, err)
	require.Contains(t, copiedEnv, "EXAMPLE_API_KEY='secret'")
	require.Contains(t, copiedEnv, "# >>> taxiway gateway scope=gateway")
	require.Contains(t, copiedEnv, "TAXIWAY_LITELLM_API_KEY='")
}

func TestWorkspaceCommandRunsPhase(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("claude-code")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "claude-code", Orch: "claude-code", Driver: "mock"}))

	_, _, err := execUpRoot(t, root, stdout, stderr, "workspace", "claude-code", "--repo", "https://github.com/acme/proj")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "workspace should be marked")
	require.False(t, phases.Done(stateDir, id, phases.PhaseAuth), "auth should not be marked")
	require.True(t, containsStr(mock.ExecLog, "workspace.sh"), "workspace.sh should run")
}

func TestWorkspaceCommandSkipsWithoutRepo(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("claude-code")

	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "claude-code", Orch: "claude-code", Driver: "mock"}))

	out, _, err := execUpRoot(t, root, stdout, stderr, "workspace", "claude-code")
	require.NoError(t, err)

	require.Contains(t, out, "No repo configured")
	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace), "workspace should not be marked without a repo")
	require.False(t, containsStr(mock.ExecLog, "workspace.sh"), "workspace.sh should not run without a repo")
}

func TestUp_GatewayPhaseMarked(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseGateway),
		"gateway phase should be marked after successful run")
}

// TestUp_StartNoScript: if an orchestrator has no start.sh, the start phase is skipped silently.
func TestUp_StartNoScript(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("codex")

	// codex has no start.sh in this fixture — up should complete without error
	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "codex", "--type", "codex")
	require.NoError(t, err)

	// The start phase marker should still be written (phase returned nil = success)
	require.True(t, phases.Done(stateDir, id, phases.PhaseStart), "start phase should be marked even when no start.sh")
}

// TestUp_VerifyNoScript: if an orchestrator has no verify.sh, the verify phase is skipped silently
// and the marker is still written.
func TestUp_VerifyNoScript(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("codex")

	// Remove verify.sh from codex so it has no verify script
	require.NoError(t, os.Remove(filepath.Join(state.RepoDir, "orchestrators", "codex", "verify.sh")))

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "codex", "--type", "codex")
	require.NoError(t, err, "up should succeed even without verify.sh")

	// verify.sh should not have been executed
	require.False(t, containsStr(mock.ExecLog, "verify.sh"), "verify.sh should not be called when absent")

	// The verify phase marker should still be written (silent skip = success)
	require.True(t, phases.Done(stateDir, id, phases.PhaseVerify), "verify phase should be marked even when no verify.sh")
}

// ---- taxiway down / taxiway shell ----

func TestDown_StopsLab(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)

	// Ensure lab exists
	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"), config.LabRef{
		Lab:    "gastown",
		Orch:   "gastown",
		Driver: "mock",
	}))

	_, _, err := execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)

	st, err := state.Driver.Status(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.Equal(t, "stopped", st.State)
}

func TestDown_StopsLabLiteLLMSidecar(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)

	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"), config.LabRef{
		Lab:    "gastown",
		Orch:   "gastown",
		Driver: "mock",
	}))

	var stopped []config.LabRef
	orig := stopLabLiteLLMSidecarForDown
	stopLabLiteLLMSidecarForDown = func(_ context.Context, _ *RootState, ref config.LabRef) error {
		stopped = append(stopped, ref)
		return nil
	}
	t.Cleanup(func() { stopLabLiteLLMSidecarForDown = orig })

	_, _, err := execUpRoot(t, root, stdout, stderr, "down", "gastown")
	require.NoError(t, err)

	require.Len(t, stopped, 1)
	require.Equal(t, "gastown", stopped[0].Lab)
}

func TestDown_StopsGatewayOfLabWithoutRuntime(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	require.NoError(t, mock.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(testCtx(t), idName("gastown"), config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}))
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho 'Error: No such object: "+idName("gastown")+"' >&2\nexit 1\n"), 0o755))
	t.Setenv("PATH", bin)
	state.Driver = driver.NewDockerDriver(state.Flags.StateDir)

	stopped := 0
	orig := stopLabLiteLLMSidecarForDown
	stopLabLiteLLMSidecarForDown = func(context.Context, *RootState, config.LabRef) error {
		stopped++
		return nil
	}
	t.Cleanup(func() { stopLabLiteLLMSidecarForDown = orig })

	_, errOut, err := execUpRoot(t, root, stdout, stderr, "down", "gastown")

	require.NoError(t, err)
	require.Equal(t, 1, stopped)
	require.Contains(t, errOut, "taxiway rm gastown")

	out, _, err := execUpRoot(t, root, stdout, stderr, "down", "gastown", "--dry-run")
	require.NoError(t, err)
	require.NotContains(t, out, "Stopping lab runtime")
	require.Contains(t, out, "Stopping LiteLLM sidecar")
}

func TestDownDryRunKeepsLabAndSidecarRunning(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)

	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"), config.LabRef{
		Lab:    "gastown",
		Orch:   "gastown",
		Driver: "mock",
	}))

	sidecarRunning := true
	orig := stopLabLiteLLMSidecarForDown
	stopLabLiteLLMSidecarForDown = func(_ context.Context, _ *RootState, _ config.LabRef) error {
		sidecarRunning = false
		return nil
	}
	t.Cleanup(func() { stopLabLiteLLMSidecarForDown = orig })

	_, _, err := execUpRoot(t, root, stdout, stderr, "down", "gastown", "--dry-run")
	require.NoError(t, err)

	st, err := state.Driver.Status(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.Equal(t, "running", st.State)
	require.True(t, sidecarRunning)
}

func TestLabUp_ResumesStoppedLabWithRecordedDriver(t *testing.T) {
	root, state, mock, _, _ := buildUpTestRoot(t)
	ctx := testCtx(t)
	id := idName("gastown")
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}

	require.NoError(t, mock.Create(ctx, id, driver.CreateOptions{}))
	require.NoError(t, mock.Stop(ctx, id))
	require.NoError(t, mock.WriteLabRef(ctx, id, ref))
	dockerLog := installFakeDockerForStoppedLab(t)

	selectedExists := false
	selected := &namedTestDriver{MockDriver: mock, name: "lima", exists: &selectedExists}
	state.Driver = selected

	err := labUp(ctx, state, ref, root.ErrOrStderr())
	require.NoError(t, err)

	got, ok, err := config.ReadLabRef(config.StateDir(state.Flags.StateDir, state.RepoDir), id)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "docker", got.Driver)
	require.Empty(t, selected.createCalls)

	log, err := os.ReadFile(dockerLog)
	require.NoError(t, err)
	require.Contains(t, string(log), "start taxiway-gastown")
}

// Docker holds the lab, while Lima is selected, as it is by default when both are
// installed.
func TestCreateUsesTheSavedDriver(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry run %t", dryRun), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			id := idName("gastown")
			saved := config.LabRef{
				Lab:                 "gastown",
				Orch:                "gastown",
				Driver:              "docker",
				Workspace:           &config.Workspace{Repo: "https://github.com/org/proj", Ref: "main"},
				OrchestratorProfile: &config.OrchestratorProfile{Name: "budget"},
				Settings:            map[string]string{"model": "test-model"},
			}
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, saved))
			dockerLog := installFakeDockerForStoppedLab(t)
			absent := false
			selected := &namedTestDriver{MockDriver: mock, name: "lima", exists: &absent}
			state.Driver = selected

			out, _, err := execUpRoot(t, root, stdout, stderr, "create", "gastown", fmt.Sprintf("--dry-run=%t", dryRun))

			require.NoError(t, err)
			require.Empty(t, selected.createCalls)
			got, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, saved, got)
			if dryRun {
				require.Contains(t, out, "Starting existing Docker lab runtime")
			}
			log, err := os.ReadFile(dockerLog)
			require.NoError(t, err)
			if dryRun {
				require.NotContains(t, string(log), "start taxiway-gastown")
			} else {
				require.Contains(t, string(log), "start taxiway-gastown")
			}
		})
	}
}

// The container is gone, and what is saved is left.
func TestCreateKeepsWhatIsSavedForARemovedLab(t *testing.T) {
	saved := config.LabRef{
		Lab:                 "mylab",
		Orch:                "gastown",
		Driver:              "docker",
		Workspace:           &config.Workspace{Repo: "https://github.com/org/proj", Ref: "main"},
		OrchestratorProfile: &config.OrchestratorProfile{Name: "budget"},
		Settings:            map[string]string{"model": "test-model"},
	}
	for _, tc := range []struct {
		name       string
		driverFlag string
		args       []string
		wantErr    string
		wantAdvice string
	}{
		{name: "no flag"},
		{name: "same driver and type", driverFlag: "docker", args: []string{"--type", "gastown"}},
		{
			name: "another type", args: []string{"--type", "codex"},
			wantErr:    `lab "mylab" already exists with orchestrator type "gastown" (requested "codex")`,
			wantAdvice: "   For another type, create another lab; this one stays as it is: taxiway up <new-lab> --type <type>\n",
		},
		{
			name: "another driver", driverFlag: "lima",
			wantErr:    `lab "mylab" already exists with driver "docker" (requested "lima")`,
			wantAdvice: "   Omit --driver to re-use it, or create another lab: taxiway up <new-lab> --driver lima --type <type>\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			id := idName("mylab")
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, saved))
			// The next creation clears this marker, and may fail.
			require.NoError(t, phases.Mark(state.Flags.StateDir, id, phases.PhaseCreate))
			require.NoError(t, phases.Clear(state.Flags.StateDir, id, phases.PhaseCreate))
			absent := false
			selected := &namedTestDriver{MockDriver: mock, name: "docker", exists: &absent}
			if tc.driverFlag != "" {
				selected.name = tc.driverFlag
			}
			state.Driver = selected
			state.Flags.DriverName = tc.driverFlag
			// Docker answers that the container is gone.
			installFakeDocker(t, "echo 'Error: No such object: taxiway-mylab' >&2; exit 1")

			_, errOut, err := execUpRoot(t, root, stdout, stderr, append([]string{"create", "mylab"}, tc.args...)...)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Contains(t, errOut, tc.wantAdvice)
				require.Contains(t, errOut, "`taxiway rm mylab` would delete this lab")
				require.Empty(t, selected.createCalls)
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{id}, selected.createCalls)
			}
			got, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, saved, got)
		})
	}
}

// The reported fault: nothing on the command line, a lab on Docker without its
// container, and Lima as the default.
func TestCreateMakesARemovedLabAgainWithItsDriver(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	id := idName("mylab")
	saved := config.LabRef{Lab: "mylab", Orch: "gastown", Driver: "docker", Settings: map[string]string{"model": "test-model"}}
	require.NoError(t, mock.WriteLabRef(testCtx(t), id, saved))
	require.NoError(t, phases.Mark(state.Flags.StateDir, id, phases.PhaseCreate))
	installFakeDocker(t, `[ "$1" = inspect ] && echo "Error: No such object: taxiway-mylab" >&2 || echo refused >&2; exit 1`)
	absent := false
	selected := &namedTestDriver{MockDriver: mock, name: "lima", exists: &absent}
	state.Driver = selected

	_, _, err := execUpRoot(t, root, stdout, stderr, "create", "mylab")

	// The fake Docker refuses the creation: only its driver matters here.
	require.Error(t, err)
	require.Empty(t, selected.createCalls)
	got, _, err := mock.ReadLabRef(testCtx(t), id)
	require.NoError(t, err)
	require.Equal(t, saved, got)
}

// installFakeDocker puts a docker on PATH that runs body for every command.
func installFakeDocker(t *testing.T, body string) {
	t.Helper()
	binDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The first creation, on Docker, never succeeded.
func TestCreateChangesOnlyTheTypeAndWhenNothingWasCreated(t *testing.T) {
	const (
		gone       = "echo 'Error: No such object: taxiway-mylab' >&2; exit 1"
		wantDriver = `lab "mylab" already exists with driver "docker" (requested "lima")`
		wantType   = `lab "mylab" already exists with orchestrator type "gastown" (requested "codex")`
	)
	for _, tc := range []struct {
		name        string
		docker      string
		driverFlag  string
		args        []string
		settings    map[string]string
		profile     *config.OrchestratorProfile
		afterReset  bool
		wantErr     string
		wantMessage string
	}{
		{name: "another type", docker: gone, args: []string{"--type", "codex"}},
		{name: "container left", docker: "echo taxiway-mylab", args: []string{"--type", "codex"}, wantErr: wantType},
		{
			name: "Docker does not answer", docker: "echo 'daemon unavailable' >&2; exit 1", args: []string{"--type", "codex"},
			wantErr: wantType, wantMessage: "daemon unavailable",
		},
		{
			name: "after a reset", docker: gone, args: []string{"--type", "codex"}, afterReset: true,
			wantErr: wantType, wantMessage: "   To create or start it with its own type, omit --type.\n   `taxiway rm mylab` would delete this lab",
		},
		{name: "saved settings", docker: gone, args: []string{"--type", "codex"}, settings: map[string]string{"model": "test-model"}, wantErr: wantType},
		{name: "saved profile", docker: gone, args: []string{"--type", "codex"}, profile: &config.OrchestratorProfile{Name: "budget"}, wantErr: wantType},
		{name: "dry run", docker: "echo taxiway-mylab", args: []string{"--type", "codex", "--dry-run"}, wantErr: wantType},
		{name: "another driver", docker: gone, driverFlag: "lima", wantErr: wantDriver},
		{name: "another driver and type", docker: gone, driverFlag: "lima", args: []string{"--type", "codex"}, wantErr: wantDriver},
		{name: "another driver, dry run", docker: gone, driverFlag: "lima", args: []string{"--dry-run"}, wantErr: wantDriver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			id := idName("mylab")
			saved := config.LabRef{
				Lab: "mylab", Orch: "gastown", Driver: "docker",
				Workspace: &config.Workspace{Repo: "https://github.com/org/proj", Ref: "main"},
				Settings:  tc.settings, OrchestratorProfile: tc.profile,
			}
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, saved))
			if tc.afterReset {
				require.NoError(t, phases.Mark(state.Flags.StateDir, id, phases.PhaseCreate))
				require.NoError(t, phases.ClearAll(state.Flags.StateDir, id))
				require.NoError(t, os.WriteFile(driver.EventsJSONLPath(state.Flags.StateDir, id), []byte("{}\n"), 0o600))
			}
			installFakeDocker(t, tc.docker)
			absent := false
			selected := &namedTestDriver{MockDriver: mock, name: "lima", exists: &absent}
			if tc.wantErr == "" {
				// The creation itself runs on the mock.
				selected.name = "docker"
			}
			state.Driver = selected
			state.Flags.DriverName = tc.driverFlag

			_, errOut, err := execUpRoot(t, root, stdout, stderr, append([]string{"create", "mylab"}, tc.args...)...)

			want := saved
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.Equal(t, []string{id}, selected.createCalls)
				want.Orch = "codex"
			} else {
				require.ErrorContains(t, err, tc.wantErr)
				require.Contains(t, errOut, tc.wantMessage)
				require.Empty(t, selected.createCalls)
			}
			got, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestCreateLeavesAnUnreadableSavedLabUntouched(t *testing.T) {
	for content, wantErr := range map[string]string{
		"{damaged": "read lab ref for gastown",
		"{}":       filepath.Join("gastown", "ref.json") + `; add it: "driver": "docker" or "lima"`,
	} {
		t.Run(content, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			require.NoError(t, mock.WriteLabRef(testCtx(t), idName("gastown"), config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}))
			path := filepath.Join(state.Flags.StateDir, "gastown", "ref.json")
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			absent := false
			selected := &namedTestDriver{MockDriver: mock, name: "docker", exists: &absent}
			state.Driver = selected

			_, _, err := execUpRoot(t, root, stdout, stderr, "create", "gastown")

			require.ErrorContains(t, err, wantErr)
			require.Empty(t, selected.createCalls)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, content, string(data))
		})
	}
}

// Lima is selected, while the lab is saved on Docker.
func TestUpAndPrepareLeaveAnUnreadableSavedLabUntouched(t *testing.T) {
	for _, args := range [][]string{
		{"up", "gastown", "--type", "gastown"},
		{"up", "gastown", "--type", "gastown", "--dry-run"},
		{"prepare", "gastown", "--type", "gastown"},
		{"prepare", "gastown", "--type", "gastown", "--dry-run"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			require.NoError(t, mock.WriteLabRef(testCtx(t), idName("gastown"), config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}))
			path := filepath.Join(state.Flags.StateDir, "gastown", "ref.json")
			require.NoError(t, os.WriteFile(path, []byte("{damaged"), 0o600))
			absent := false
			selected := &namedTestDriver{MockDriver: mock, name: "lima", exists: &absent}
			state.Driver = selected

			_, _, err := execUpRoot(t, root, stdout, stderr, args...)

			require.ErrorContains(t, err, "read lab ref for gastown")
			require.ErrorContains(t, err, path)
			require.Empty(t, selected.createCalls)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, "{damaged", string(data))
		})
	}
}

// Lima is selected, while the lab is on Docker.
func TestChoicesAreSavedForALabOnAnotherDriver(t *testing.T) {
	const repo = "https://github.com/org/proj"
	lab := func(repo, profile string) config.LabRef {
		ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}
		if repo != "" {
			ref.Workspace = &config.Workspace{Repo: repo}
		}
		if profile != "" {
			ref.OrchestratorProfile = &config.OrchestratorProfile{Name: profile}
		}
		return ref
	}
	withSetting := lab("", "budget")
	withSetting.Settings = map[string]string{"model": "test-model"}
	for _, tc := range []struct {
		args    []string
		saved   config.LabRef
		want    config.LabRef
		wantErr string
		copies  bool
	}{
		{args: []string{"up", "gastown", "--prepare-only", "--repo", repo}, saved: lab("", ""), want: lab(repo, "")},
		{args: []string{"up", "gastown", "--prepare-only", "--profile", "budget"}, saved: lab("", ""), want: lab("", "budget")},
		{args: []string{"up", "gastown", "--prepare-only", "--no-profile"}, saved: lab(repo, "budget"), want: lab(repo, "")},
		{args: []string{"up", "gastown", "--prepare-only", "--profile", "typo"}, saved: lab(repo, "budget"), want: lab(repo, "budget"), wantErr: `orchestrator profile "typo" not found`},
		{args: []string{"up", "gastown", "--prepare-only", "--repo", repo, "--dry-run"}, saved: lab("", ""), want: lab("", "")},
		{args: []string{"prepare", "gastown", "--profile", "budget"}, saved: lab("", ""), want: lab("", "budget")},
		{args: []string{"prepare", "gastown", "--no-profile"}, saved: lab("", "budget"), want: lab("", "")},
		{args: []string{"prepare", "gastown", "--set", "model=test-model", "--profile", "typo"}, saved: lab("", "budget"), want: withSetting, wantErr: `orchestrator profile "typo" not found`},
		{args: []string{"prepare", "gastown", "--type", "codex", "--no-profile"}, saved: lab("", "budget"), want: lab("", "budget"), wantErr: "already exists with orchestrator type"},
		{args: []string{"prepare", "gastown", "--profile", "budget", "--dry-run"}, saved: lab("", ""), want: lab("", "")},
		{args: []string{"run", "gastown", "--profile", "budget", "--skip-gateway", "--skip-auth-check"}, saved: lab("", ""), want: lab("", "budget"), copies: true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			root, state, mock, stdout, stderr := buildUpTestRoot(t)
			addOrchestratorProfile(t, state, "gastown", "budget", map[string]string{"settings/config.json": "{}"})
			id := idName("gastown")
			require.NoError(t, mock.WriteLabRef(testCtx(t), id, tc.saved))
			markPrepareCompleted(t, state.Flags.StateDir, id)
			dockerLog := installFakeDockerForStoppedLab(t)
			absent := false
			state.Driver = &namedTestDriver{MockDriver: mock, name: "lima", exists: &absent}

			_, _, err := execUpRoot(t, root, stdout, stderr, tc.args...)

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			got, _, err := mock.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Empty(t, mock.CopyLog)
			if tc.copies {
				log, err := os.ReadFile(dockerLog)
				require.NoError(t, err)
				src := profileSourceDir(state.RepoDir, "gastown", "budget")
				require.Contains(t, string(log), "cp "+src+" "+id+":"+labOrchestratorProfileDir)
			}
		})
	}
}

func TestUpKeepsTheSavedProfileWhenAnotherIsNotFound(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	id := createCLITestLabWithOrch(t, state, "demo", "gastown")
	saved := config.LabRef{
		Lab: "demo", Orch: "gastown", Driver: "mock",
		Workspace:           &config.Workspace{Repo: "https://github.com/org/proj"},
		OrchestratorProfile: &config.OrchestratorProfile{Name: "budget"},
	}
	require.NoError(t, mock.WriteLabRef(testCtx(t), id, saved))

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "demo", "--prepare-only", "--profile", "typo")

	require.ErrorContains(t, err, `orchestrator profile "typo" not found`)
	got, _, err := mock.ReadLabRef(testCtx(t), id)
	require.NoError(t, err)
	require.Equal(t, saved, got)
}

func TestUpSavesNoRepoWhenTheLabCannotBeInspected(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)
	saved := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "docker"}
	require.NoError(t, mock.WriteLabRef(testCtx(t), idName("gastown"), saved))
	installFakeDocker(t, "echo 'daemon unavailable' >&2; exit 1")
	absent := false
	selected := &namedTestDriver{MockDriver: mock, name: "lima", exists: &absent}
	state.Driver = selected

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--prepare-only", "--repo", "https://github.com/org/proj")

	require.ErrorContains(t, err, "check lab gastown")
	require.ErrorContains(t, err, "daemon unavailable")
	require.Empty(t, selected.createCalls)
	got, _, err := mock.ReadLabRef(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.Equal(t, saved, got)
}

// TestCreate_Createslab: taxiway create gastown calls Create + Start.
func TestCreate_CreatesLab(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr, "create", "gastown")
	require.NoError(t, err)

	// lab should exist and be running after create
	st, err := state.Driver.Status(testCtx(t), idName("gastown"))
	require.NoError(t, err)
	require.Equal(t, "running", st.State)
}

func TestShell_InvalidOrch(t *testing.T) {
	root, _, _, stdout, stderr := buildUpTestRoot(t)
	_, _, err := execUpRoot(t, root, stdout, stderr, "shell", "../bad")
	require.Error(t, err)
}

// TestShell_TmuxSessionExists: when tmux has-session succeeds, ShellExec is called
// with the correct attach command.
func TestShell_TmuxSessionExists(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Ensure lab is running and has a sidecar.
	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"),
		config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"},
	))

	// Responder: tmux has-session succeeds (exit 0).
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if len(req.Argv) >= 2 && req.Argv[0] == "tmux" && req.Argv[1] == "has-session" {
			return driver.MockExecResponse{ExitCode: 0}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execUpRoot(t, root, stdout, stderr, "shell", "gastown")
	require.NoError(t, err)

	// ShellExec must have been called exactly once with the tmux attach command.
	require.Len(t, mock.ShellExecLog, 1, "expected exactly one ShellExec call")
	call := mock.ShellExecLog[0]
	require.Equal(t, idName("gastown"), call.ID)
	resizeCommand := "tmux resize-window -t gastown"
	recordResizeCommand := "tmux resize-window -t \"$record_session\""
	attachCommand := "exec tmux attach-session -t gastown"
	require.Contains(t, call.Cmd, resizeCommand)
	require.Contains(t, call.Cmd, recordResizeCommand)
	require.Contains(t, call.Cmd, attachCommand)
	require.Less(t, strings.Index(call.Cmd, resizeCommand), strings.Index(call.Cmd, attachCommand), "tmux resize must happen before attach")
	require.Less(t, strings.Index(call.Cmd, recordResizeCommand), strings.Index(call.Cmd, attachCommand), "recorder tmux resize must happen before attach")
	require.Contains(t, call.Cmd, "stty size")
	require.Contains(t, call.Cmd, "tmux list-sessions -F '#{session_name}'")
	require.Contains(t, call.Cmd, "taxiway-record-*")
	require.Contains(t, call.Cmd, "tmux attach-session")
	require.Contains(t, call.Cmd, "gastown")
}

func TestShellCheck_TmuxSessionExistsDoesNotOpenShell(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"),
		config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"},
	))
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if len(req.Argv) >= 2 && req.Argv[0] == "tmux" && req.Argv[1] == "has-session" {
			return driver.MockExecResponse{ExitCode: 0}
		}
		return driver.MockExecResponse{ExitCode: 1}
	}

	out, _, err := execUpRoot(t, root, stdout, stderr, "shell", "gastown", "--check")

	require.NoError(t, err)
	require.Contains(t, out, "Shell target ready:")
	require.Contains(t, out, "tmux attach-session -t gastown")
	require.Empty(t, mock.ShellExecLog, "shell --check must not open the interactive shell")
}

func TestShellInputWritesLiteralInputToTmuxSession(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"),
		config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"},
	))

	var commands, sent [][]string
	var sentAt []time.Time
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		argv := append([]string(nil), req.Argv...)
		commands = append(commands, argv)
		if len(argv) >= 2 && argv[0] == "tmux" && argv[1] == "send-keys" {
			sent = append(sent, argv)
			sentAt = append(sentAt, time.Now())
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	out, _, err := execUpRoot(t, root, stdout, stderr, "shell", "gastown", "--input", "- gt status")

	require.NoError(t, err)
	require.Contains(t, out, "Sent to shell target:")
	require.Empty(t, mock.ShellExecLog, "shell --input must not open the interactive shell")
	require.Contains(t, joinedCommands(commands), "tmux has-session -t gastown")
	require.Equal(t, [][]string{
		{"tmux", "send-keys", "-l", "-t", "gastown", "--", "- gt status"},
		{"tmux", "send-keys", "-t", "gastown", "Enter"},
	}, sent)
	require.GreaterOrEqual(t, sentAt[1].Sub(sentAt[0]), shellInputEnterDelay, "Enter must not reach the agent with the text")
	require.Greater(t, shellInputEnterDelay, 120*time.Millisecond, "Codex takes an earlier Enter for a new line")
}

// TestShell_TmuxSessionMissing: when tmux has-session fails, an error is returned
// with hints for taxiway up and taxiway doctor.
func TestShell_TmuxSessionMissing(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Ensure lab is running and has a sidecar.
	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"),
		config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"},
	))

	// Responder: tmux has-session fails (non-zero exit, no error from transport).
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if len(req.Argv) >= 2 && req.Argv[0] == "tmux" && req.Argv[1] == "has-session" {
			return driver.MockExecResponse{ExitCode: 1}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execUpRoot(t, root, stdout, stderr, "shell", "gastown")
	require.Error(t, err)
	require.Contains(t, err.Error(), `shell session "gastown" is not running`)
	require.Contains(t, err.Error(), "gastown")
	require.Contains(t, err.Error(), "taxiway up gastown --from start --force")
	require.Contains(t, err.Error(), "taxiway doctor")
	require.NotContains(t, err.Error(), "taxiway shell gastown")

	// ShellExec must NOT have been called.
	require.Empty(t, mock.ShellExecLog, "ShellExec must not be called when tmux session is absent")
}

// ---- taxiway rm clears phases ----

func TestDelete_ClearsPhases(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	// Create lab and mark a phase
	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{
		Lab:    "gastown",
		Orch:   "gastown",
		Driver: "mock",
	}))
	require.NoError(t, phases.Mark(stateDir, id, phases.PhaseBootstrap))
	require.True(t, phases.Done(stateDir, id, phases.PhaseBootstrap))

	_, _, err := execUpRoot(t, root, stdout, stderr, "rm", "--yes", "gastown")
	require.NoError(t, err)

	// Phase marker should be cleared
	require.False(t, phases.Done(stateDir, id, phases.PhaseBootstrap), "phase marker should be cleared after rm")
}

// ---- taxiway reset clears phases ----

func TestEnvReset_ClearsPhases(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	// Create lab and mark phases
	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))
	require.NoError(t, phases.Mark(stateDir, id, phases.PhaseBootstrap))

	_, _, err := execUpRoot(t, root, stdout, stderr, "reset", "--yes", "gastown")
	require.NoError(t, err)

	// Phase markers should be cleared
	require.False(t, phases.Done(stateDir, id, phases.PhaseBootstrap), "bootstrap marker should be cleared after reset")
}

// ---- dry-run for taxiway up ----

func TestUp_DryRun(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("gastown")

	out, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown", "--dry-run")
	require.NoError(t, err)

	// No phase markers written
	for _, p := range phases.Order {
		require.False(t, phases.Done(stateDir, id, p), "dry-run should not write phase markers for %s", p)
	}

	// Output should mention all pipeline phases; "doctor" must not appear
	for _, p := range phases.Order {
		require.Contains(t, out, string(p), "dry-run output should mention phase %s", p)
	}
	require.NotContains(t, out, "doctor", "dry-run output must not mention doctor (not a pipeline phase)")
	require.Contains(t, out, `Dry-run for lifecycle "up" on lab "gastown"`)
	require.Equal(t, 1, strings.Count(out, "No changes were made."))
	require.Contains(t, out, "Creating Mock lab runtime")
	require.Contains(t, out, "install")
	require.Contains(t, out, "verify")
}

func TestPrepareAndRunDryRunExpandSemanticPhasePlans(t *testing.T) {
	t.Run("prepare", func(t *testing.T) {
		root, _, _, stdout, stderr := buildUpTestRoot(t)

		out, _, err := execUpRoot(t, root, stdout, stderr, "prepare", "demo", "--type", "gastown", "--dry-run")

		require.NoError(t, err)
		require.Contains(t, out, "Creating Mock lab runtime")
		require.Contains(t, out, "ok")
		require.Contains(t, out, "install")
		require.Contains(t, out, "verify")
		require.NotContains(t, out, "Reconciling LiteLLM sidecar")
		require.Equal(t, 1, strings.Count(out, "No changes were made."))
	})

	t.Run("run", func(t *testing.T) {
		root, state, _, stdout, stderr := buildUpTestRoot(t)
		id := idName("gastown")
		require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
		require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"}))

		out, _, err := execUpRoot(t, root, stdout, stderr, "run", "gastown", "--dry-run")

		require.NoError(t, err)
		require.Contains(t, out, "Configuring lab gateway environment")
		require.Contains(t, out, "start")
		require.NotContains(t, out, "Creating Mock lab runtime")
		require.Equal(t, 1, strings.Count(out, "No changes were made."))
	})
}

// TestUp_NoRuntimeEnvCopyDuringInstallVerify: with --prepare-only, the install
// and verify phases must run without any runtime env Copy calls.
func TestUp_NoRuntimeEnvCopyDuringInstallVerify(t *testing.T) {
	// The invariant under test is that --prepare-only does not run runtime
	// phases and produces zero Copy calls.

	// Use the shared test root which creates codex and gastown orchestrators.
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Discover all orchestrators in the test repo dir.
	orchestrators, err := discoverOrchestrators(state.RepoDir)
	require.NoError(t, err)
	require.NotEmpty(t, orchestrators, "expected at least one orchestrator in test repo")

	for _, orch := range orchestrators {
		t.Run(orch, func(t *testing.T) {
			// Reset CopyLog between sub-tests.
			mock.CopyLog = nil

			_, _, runErr := execUpRoot(t, root, stdout, stderr,
				"up", orch, "--type", orch,
				"--prepare-only",
			)
			require.NoError(t, runErr, "up %s --prepare-only should succeed", orch)

			// No Copy must have been called during install/verify phases.
			require.Empty(t, mock.CopyLog,
				"Copy must not be called during install/verify for %s, got: %v", orch, mock.CopyLog)
		})
	}
}

// discoverOrchestrators wraps discover.Orchestrators for use in tests.
func discoverOrchestrators(repoDir string) ([]string, error) {
	return discover.Orchestrators(repoDir)
}

// ── workspace tests ──────────────────────────────────────────────────────────

// buildWorkspaceTestRoot creates a test root with claude-code that has workspace.sh.
func buildWorkspaceTestRoot(t *testing.T) (*cobra.Command, *RootState, *driver.MockDriver, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Add workspace.sh for claude-code (echo only, idempotent)
	workspaceScript := "#!/bin/bash\necho workspace done\n"
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", "claude-code", "workspace.sh"),
		[]byte(workspaceScript), 0755,
	))

	// claude-code also needs start.sh for full pipeline
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", "claude-code", "start.sh"),
		[]byte("#!/bin/bash\necho start\n"), 0755,
	))

	return root, state, mock, stdout, stderr
}

func TestInstallRunsAgentWorkspaceTrustHookForLabWork(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	setAgents(t, state, "claude-code", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")
	addAgentScript(t, state, "claude-code", "trust-workspace.sh")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code", "--prepare-only",
	)
	require.NoError(t, err)

	trustIndex := indexOf(mock.ExecLog, "trust-workspace.sh")
	require.Greater(t, trustIndex, indexOf(mock.ExecLog, "install.sh"))
	require.Equal(t, LabWorkRoot, mock.ExecEnvLog[trustIndex][workspaceTrustPathEnv])
}

func TestInstallAllowsAgentWithoutWorkspaceTrustHook(t *testing.T) {
	root, state, _, stdout, stderr := buildWorkspaceTestRoot(t)
	setAgents(t, state, "claude-code", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code", "--prepare-only",
	)
	require.NoError(t, err)
}

func TestInstallFailsWhenAgentWorkspaceTrustHookFails(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("claude-code")
	setAgents(t, state, "claude-code", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")
	addAgentScript(t, state, "claude-code", "trust-workspace.sh")
	mock.FailExec["trust-workspace.sh"] = errors.New("injected trust failure")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code", "--prepare-only",
	)
	require.ErrorContains(t, err, `agent "claude-code" trust workspace "/lab/work"`)
	require.False(t, phases.Done(stateDir, id, phases.PhaseInstall))
}

func TestWorkspaceRunsAgentTrustHookForProvisionedRepositoryBeforeStart(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	setAgents(t, state, "claude-code", "claude-code")
	addAgentLifecycleScripts(t, state, "claude-code")
	addAgentScript(t, state, "claude-code", "trust-workspace.sh")

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code",
		"--repo", "https://github.com/acme/proj", "--skip-auth-check",
	)
	require.NoError(t, err)

	var trustPaths []string
	var workspaceTrustIndex int
	for i, script := range mock.ExecLog {
		if script != "trust-workspace.sh" {
			continue
		}
		trustPaths = append(trustPaths, mock.ExecEnvLog[i][workspaceTrustPathEnv])
		if mock.ExecEnvLog[i][workspaceTrustPathEnv] == "/lab/work/proj" {
			workspaceTrustIndex = i
		}
	}
	require.Equal(t, []string{LabWorkRoot, "/lab/work/proj"}, trustPaths)
	require.Greater(t, workspaceTrustIndex, indexOf(mock.ExecLog, "workspace.sh"))
	require.Less(t, workspaceTrustIndex, indexOf(mock.ExecLog, "start.sh"))
}

// TestUp_WorkspacePhaseMarked: with workspace.sh present, phase marker is written.
func TestUp_WorkspacePhaseMarked(t *testing.T) {
	root, state, _, stdout, stderr := buildWorkspaceTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "claude-code", "--type", "claude-code", "--repo", "https://github.com/acme/proj")
	require.NoError(t, err)

	require.True(t, phases.Done(stateDir, id, phases.PhaseWorkspace),
		"workspace phase should be marked after successful run")
}

// TestUp_WorkspacePhaseNotMarkedWithoutRepo: without a repo, workspace is skipped and not marked.
func TestUp_WorkspacePhaseNotMarkedWithoutScript(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	// gastown has no workspace.sh in buildUpTestRoot
	id := idName("gastown")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "gastown", "--type", "gastown")
	require.NoError(t, err)

	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace),
		"workspace marker should not be written without a repo")
}

// TestUp_SkipWorkspace: --skip-workspace skips the workspace phase.
func TestUp_SkipWorkspace(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "claude-code", "--type", "claude-code", "--skip-workspace")
	require.NoError(t, err)

	// workspace phase should NOT be marked
	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace),
		"workspace phase should not be marked with --skip-workspace")

	// workspace.sh should not have been executed
	require.False(t, containsStr(mock.ExecLog, "workspace.sh"),
		"workspace.sh must not be called with --skip-workspace")

	// start should still run
	require.True(t, phases.Done(stateDir, id, phases.PhaseStart),
		"start phase should still be marked")
}

// TestUp_PrepareOnlySkipsWorkspace: --prepare-only skips workspace.
func TestUp_PrepareOnlySkipsWorkspace(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	id := idName("claude-code")

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "claude-code", "--type", "claude-code", "--prepare-only")
	require.NoError(t, err)

	require.False(t, phases.Done(stateDir, id, phases.PhaseWorkspace),
		"workspace phase should not be marked with --prepare-only")
	require.False(t, phases.Done(stateDir, id, phases.PhaseAuth),
		"auth phase should not be marked with --prepare-only")
	require.False(t, phases.Done(stateDir, id, phases.PhaseStart),
		"start phase should not be marked with --prepare-only")
	require.False(t, containsStr(mock.ExecLog, "workspace.sh"),
		"workspace.sh must not be called with --prepare-only")
}

// TestUp_RepoEnvPropagated: TAXIWAY_REPO_URL and TAXIWAY_WORKSPACE_DIR are in the env passed to workspace.sh.
func TestUp_RepoEnvPropagated(t *testing.T) {
	root, _, mock, stdout, stderr := buildWorkspaceTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code",
		"--repo", "https://github.com/acme/proj",
		"--repo-ref", "main",
	)
	require.NoError(t, err)

	// Find the env for workspace.sh invocation.
	var wsEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "workspace.sh" {
			wsEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, wsEnv, "workspace.sh should have been called")
	require.Equal(t, "https://github.com/acme/proj", wsEnv["TAXIWAY_REPO_URL"])
	require.Equal(t, "main", wsEnv["TAXIWAY_REPO_REF"])
	// TAXIWAY_WORKSPACE_DIR should contain "proj" (repoBasename)
	require.Contains(t, wsEnv["TAXIWAY_WORKSPACE_DIR"], "proj")
}

func TestUp_PreparesLocalWorkspaceRepositoryBeforeWorkspaceScript(t *testing.T) {
	root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	id := idName("claude-code")
	var gitCommands []string
	installFakeWorkspaceGit(t, &gitCommands)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code",
		"--repo", "https://github.com/acme/proj",
		"--repo-ref", "main",
	)
	require.NoError(t, err)

	ref, ok, err := state.Driver.ReadLabRef(testCtx(t), id)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, ref.Workspace)
	require.Equal(t, "file:///lab/git/proj.git", ref.Workspace.Fork)

	var wsEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "workspace.sh" {
			wsEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, wsEnv, "workspace.sh should have been called")
	require.Equal(t, "https://github.com/acme/proj", wsEnv["TAXIWAY_REPO_URL"])
	require.Equal(t, "file:///lab/git/proj.git", wsEnv["TAXIWAY_REPO_FORK_URL"])
	require.Equal(t, "/lab/work/proj", wsEnv["TAXIWAY_WORKSPACE_DIR"])

	require.True(t, containsSubstring(gitCommands, "host  git clone --quiet --mirror https://github.com/acme/proj "), "workspace preparation must clone the source repo on the host: %v", gitCommands)
	require.True(t, containsSubstring(gitCommands, "clone --quiet --mirror /lab/work/taxiway-proj.bundle /lab/git/proj.git.partial"), "workspace preparation must create the lab's bare repo from the lab: %v", gitCommands)
	require.False(t, containsSubstring(gitCommands, "work/proj"), "workspace preparation must not clone the working tree: %v", gitCommands)
}

func TestUp_TrustsLocalWorkspaceMirrorBeforeWorkspaceScript(t *testing.T) {
	root, _, mock, stdout, stderr := buildWorkspaceTestRoot(t)
	installFakeWorkspaceGit(t, nil)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code",
		"--repo", "https://github.com/acme/proj",
	)
	require.NoError(t, err)

	trustIdx := indexOf(mock.ExecLog, "trust-mirror.sh")
	workspaceIdx := indexOf(mock.ExecLog, "workspace.sh")
	require.NotEqual(t, -1, trustIdx, "the shared mirror trust script must run")
	require.NotEqual(t, -1, workspaceIdx, "the orchestrator workspace script must run")
	require.Less(t, trustIdx, workspaceIdx, "the mirror must be trusted before the orchestrator consumes it")
	require.Equal(t, "file:///lab/git/proj.git", mock.ExecEnvLog[trustIdx]["TAXIWAY_REPO_FORK_URL"])
}

// TestUp_GastownWorkspaceEnv: gastown gets TAXIWAY_RIG_NAME and TAXIWAY_CREW_NAME == host username.
// TAXIWAY_WORKSPACE_DIR is NOT set by Go for gastown — it is exported by workspace.sh
// itself using $HOME, so we verify only TAXIWAY_RIG_NAME and TAXIWAY_CREW_NAME here.
func TestUp_GastownWorkspaceEnv(t *testing.T) {
	// Inject a deterministic host username so the test is hermetic.
	orig := userLookup
	userLookup = func() (string, error) { return "testuser", nil }
	t.Cleanup(func() { userLookup = orig })

	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Give gastown a workspace.sh
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", "gastown", "workspace.sh"),
		[]byte("#!/bin/bash\necho workspace\n"), 0755,
	))

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "gastown", "--type", "gastown",
		"--repo", "https://github.com/acme/myrepo",
	)
	require.NoError(t, err)

	// Find the workspace.sh env
	var wsEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "workspace.sh" {
			wsEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, wsEnv, "workspace.sh should have been called")
	require.Equal(t, "myrepo", wsEnv["TAXIWAY_RIG_NAME"])
	// TAXIWAY_CREW_NAME == host username
	require.Equal(t, "testuser", wsEnv["TAXIWAY_CREW_NAME"])
	require.Equal(t, "file:///lab/git/myrepo.git", wsEnv["TAXIWAY_RIG_SOURCE_URL"])
	// TAXIWAY_WORKSPACE_DIR is NOT set by Go for gastown; workspace.sh exports it
	// using $HOME after gt crew start. Verify it is absent from the Go-built env.
	_, hasWD := wsEnv["TAXIWAY_WORKSPACE_DIR"]
	require.False(t, hasWD, "TAXIWAY_WORKSPACE_DIR must not be set by Go for gastown (workspace.sh exports it via $HOME)")
}

// TestUp_GastownWorkspaceEnv_HyphenatedNames: hyphens in repo basename and lab name
// are sanitised to underscores before being placed in TAXIWAY_RIG_NAME / TAXIWAY_CREW_NAME.
func TestUp_GastownWorkspaceEnv_HyphenatedNames(t *testing.T) {
	// Inject a host username that itself contains a hyphen to exercise crew sanitisation.
	orig := userLookup
	userLookup = func() (string, error) { return "test-user", nil }
	t.Cleanup(func() { userLookup = orig })

	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Give gastown a workspace.sh.
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", "gastown", "workspace.sh"),
		[]byte("#!/bin/bash\necho workspace\n"), 0755,
	))

	// Use a hyphenated lab name via the ValidateLabName-allowed characters (hyphens ok).
	// "my-lab" is a valid lab name; the repo basename also contains hyphens.
	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "my-lab", "--type", "gastown",
		"--repo", "https://github.com/acme/agentic-clm-demo",
	)
	require.NoError(t, err)

	var wsEnv map[string]string
	for i, script := range mock.ExecLog {
		if script == "workspace.sh" {
			wsEnv = mock.ExecEnvLog[i]
			break
		}
	}
	require.NotNil(t, wsEnv, "workspace.sh should have been called")
	// agentic-clm-demo → agentic_clm_demo
	require.Equal(t, "agentic_clm_demo", wsEnv["TAXIWAY_RIG_NAME"],
		"hyphens in repo basename must be sanitised to underscores")
	// test-user → test_user
	require.Equal(t, "test_user", wsEnv["TAXIWAY_CREW_NAME"],
		"hyphens in host username must be sanitised to underscores")
	_, _ = stdout, stderr
}

// A lab keeps its repository, and the refusal does not offer to delete the lab.
func TestAnotherRepositoryIsRefused(t *testing.T) {
	for _, command := range []string{"up", "workspace"} {
		t.Run(command, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
			id := idName("claude-code")
			before := config.LabRef{
				Lab: "claude-code", Orch: "claude-code", Driver: "mock",
				Workspace: &config.Workspace{Repo: "https://github.com/org/repo1"},
			}
			require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, before))

			_, _, err := execUpRoot(t, root, stdout, stderr,
				command, "claude-code", "--repo", "https://github.com/org/repo2")

			require.EqualError(t, err, `refusing to switch workspace repo for lab "claude-code": `+
				`existing="https://github.com/org/repo1" requested="https://github.com/org/repo2"`+"\n"+
				"  To work on another repository, create another lab: taxiway up <new-lab> --type <type> --repo https://github.com/org/repo2\n"+
				"  `taxiway rm claude-code` would delete this lab, with its work, pushes, tasks, recordings and traces.")
			require.Empty(t, mock.ExecLog)
			after, ok, err := state.Driver.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, before.Workspace, after.Workspace)
		})
	}
}

func TestRefusedWorkspaceCommandSavesNothing(t *testing.T) {
	first := &config.Workspace{Repo: "https://github.com/org/repo1"}
	for _, tc := range []struct {
		name, refusal string
		workspace     *config.Workspace
		args          []string
	}{
		{"another repository", "refusing to switch workspace repo", first,
			[]string{"--repo", "https://github.com/org/repo2", "--set", "claude-code-version=2.0.0"}},
		{"not a repository", "is not a valid git URL", nil,
			[]string{"--repo", "not-a-url", "--set", "claude-code-version=2.0.0"}},
		{"invalid setting", "must use key=value", nil,
			[]string{"--repo", "https://github.com/org/repo1", "--set", "claude-code-version"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state, mock, stdout, stderr := buildWorkspaceTestRoot(t)
			id := idName("claude-code")
			require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
			require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{
				Lab: "claude-code", Orch: "claude-code", Driver: "mock", Workspace: tc.workspace,
				Settings: map[string]string{"claude-code-version": "1.0.0"},
			}))
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			require.NoError(t, phases.Mark(stateDir, id, phases.PhaseInstall))
			before, _, err := state.Driver.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)

			_, _, err = execUpRoot(t, root, stdout, stderr, append([]string{"workspace", "claude-code"}, tc.args...)...)

			require.ErrorContains(t, err, tc.refusal)
			after, ok, err := state.Driver.ReadLabRef(testCtx(t), id)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, before, after)
			require.True(t, phases.Done(stateDir, id, phases.PhaseInstall), "the installed agent is still the saved one")
			require.Empty(t, mock.ExecLog)
		})
	}
}

func TestUp_ExistingLabDryRunLeavesRefUnchanged(t *testing.T) {
	root, state, _, stdout, stderr := buildWorkspaceTestRoot(t)
	installFakeDockerForStoppedLab(t)
	id := idName("claude-code")
	require.NoError(t, state.Driver.Create(testCtx(t), id, driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), id, config.LabRef{
		Lab:    "claude-code",
		Orch:   "claude-code",
		Driver: "docker",
	}))

	refPath := filepath.Join(state.Flags.StateDir, config.LabDirOf(id), "ref.json")
	before, err := os.ReadFile(refPath)
	require.NoError(t, err)

	addOrchestratorProfile(t, state, "claude-code", "budget", map[string]string{
		"settings/config.json": `{"model":"preview"}`,
	})
	_, _, err = execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code",
		"--repo", "https://github.com/org/repo1",
		"--set", "model=preview",
		"--profile", "budget",
		"--dry-run",
	)
	require.NoError(t, err)

	after, err := os.ReadFile(refPath)
	require.NoError(t, err)
	require.Equal(t, before, after, "dry-run must leave ref.json byte-identical")
}

// TestUp_InvalidRepoURL: non-git URL is rejected early.
func TestUp_InvalidRepoURL(t *testing.T) {
	root, _, _, stdout, stderr := buildWorkspaceTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr,
		"up", "claude-code", "--type", "claude-code",
		"--repo", "file:///home/user/private-repo",
	)
	require.Error(t, err, "file:// URL should be rejected")
	require.Contains(t, err.Error(), "file://")
}

// TestShell_ManifestCommand: an orchestrator with manifest.yaml shell.command → ShellExec with that command.
func TestShell_ManifestCommand(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Create a stub orchestrator 'testorch' with install.sh and a manifest with shell.command.
	testOrchDir := filepath.Join(state.RepoDir, "orchestrators", "testorch")
	require.NoError(t, os.MkdirAll(testOrchDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(testOrchDir, "install.sh"), []byte("#!/bin/bash\necho install\n"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(testOrchDir, "verify.sh"), []byte("#!/bin/bash\necho verify\n"), 0755))
	manifestContent := "name: testorch\nshell:\n  command: [\"echo\", \"test\"]\n"
	require.NoError(t, os.WriteFile(
		filepath.Join(testOrchDir, "manifest.yaml"),
		[]byte(manifestContent), 0644,
	))

	// Ensure lab is running and has a sidecar (for loadLabRef).
	require.NoError(t, state.Driver.Create(testCtx(t), idName("testorch"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("testorch"),
		config.LabRef{Lab: "testorch", Orch: "testorch", Driver: "mock"},
	))

	_, _, err := execUpRoot(t, root, stdout, stderr, "shell", "testorch")
	require.NoError(t, err)

	// ShellExec should have been called with a command containing 'echo' and 'test'.
	require.Len(t, mock.ShellExecLog, 1)
	call := mock.ShellExecLog[0]
	require.Equal(t, idName("testorch"), call.ID)
	require.Equal(t, "exec 'echo' 'test'", call.Cmd)
}

// TestShell_GastownDefaultBranch: gastown manifest.yaml without shell: → tmux attach-session -t gastown.
func TestShell_GastownDefaultBranch(t *testing.T) {
	root, state, mock, stdout, stderr := buildUpTestRoot(t)

	// Write the final gastown manifest.yaml (no shell: block).
	manifestContent := "name: gastown\ndescription: Gas Town HQ + workspace shell\ndocs_url: https://github.com/gastownhall/gastown\n"
	require.NoError(t, os.WriteFile(
		filepath.Join(state.RepoDir, "orchestrators", "gastown", "manifest.yaml"),
		[]byte(manifestContent), 0644,
	))

	// Ensure lab is running and has a sidecar (for loadLabRef).
	require.NoError(t, state.Driver.Create(testCtx(t), idName("gastown"), driver.CreateOptions{}))
	require.NoError(t, state.Driver.WriteLabRef(testCtx(t), idName("gastown"),
		config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock"},
	))

	// Responder: tmux has-session succeeds (session exists).
	mock.ExecResponder = func(id string, req driver.ExecRequest) driver.MockExecResponse {
		if len(req.Argv) >= 2 && req.Argv[0] == "tmux" && req.Argv[1] == "has-session" {
			return driver.MockExecResponse{ExitCode: 0}
		}
		return driver.MockExecResponse{ExitCode: 0}
	}

	_, _, err := execUpRoot(t, root, stdout, stderr, "shell", "gastown")
	require.NoError(t, err)

	// ShellExec must have been called with tmux attach-session -t gastown.
	require.Len(t, mock.ShellExecLog, 1, "expected exactly one ShellExec call")
	call := mock.ShellExecLog[0]
	require.Equal(t, idName("gastown"), call.ID)
	require.Contains(t, call.Cmd, "tmux attach-session")
	require.Contains(t, call.Cmd, "gastown")
}

// ---- helpers ----

func containsStr(slice []string, s string) bool {
	for _, v := range slice {
		if v == s {
			return true
		}
	}
	return false
}

func containsSubstring(slice []string, s string) bool {
	for _, v := range slice {
		if strings.Contains(v, s) {
			return true
		}
	}
	return false
}

func countStr(slice []string, s string) int {
	count := 0
	for _, v := range slice {
		if v == s {
			count++
		}
	}
	return count
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	return context.Background()
}

// TestBuildBaseEnv_CrewName_FailFast: if userLookup returns an error, buildBaseEnv
// propagates it and runPhase (and therefore the up command) fails fast.
func TestBuildBaseEnv_CrewName_FailFast(t *testing.T) {
	// Inject a failing userLookup.
	origUserLookup := userLookup
	userLookup = func() (string, error) {
		return "", fmt.Errorf("injected: cannot resolve username")
	}
	t.Cleanup(func() { userLookup = origUserLookup })

	// Call buildBaseEnv directly with a gastown ref that has a Workspace,
	// which triggers the userLookup() call.
	ref := config.LabRef{
		Lab:  "mylab",
		Orch: "gastown",
		Workspace: &config.Workspace{
			Repo: "https://github.com/acme/myrepo",
		},
	}
	_, err := buildBaseEnv(t.TempDir(), ref)
	require.Error(t, err)
	require.Contains(t, err.Error(), "injected: cannot resolve username")
}

func TestVersionChangeFailureInvalidatesCachedInstallForResume(t *testing.T) {
	root, state, mock, out, errOut := buildUpTestRoot(t)
	ref := config.LabRef{Lab: "gastown", Orch: "gastown", Driver: "mock", Settings: map[string]string{"claude-code-version": "1.0.0"}}
	require.NoError(t, mock.Create(context.Background(), idName(ref.Lab), driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(context.Background(), idName(ref.Lab), ref))
	for _, phase := range phases.Order {
		require.NoError(t, phases.Mark(state.Flags.StateDir, idName(ref.Lab), phase))
	}
	mock.FailExec["install.sh"] = errors.New("release unavailable")
	_, _, err := execUpRoot(t, root, out, errOut, "up", ref.Lab, "--set", "claude-code-version=2.0.0", "--prepare-only")
	require.ErrorContains(t, err, "release unavailable")
	require.False(t, phases.Done(state.Flags.StateDir, idName(ref.Lab), phases.PhaseInstall))
	require.True(t, phases.Done(state.Flags.StateDir, idName(ref.Lab), phases.PhaseWorkspace), "workspace must be retained")
	delete(mock.FailExec, "install.sh")
	mock.ExecLog = nil
	_, _, err = execUpRoot(t, root, out, errOut, "up", ref.Lab, "--prepare-only")
	require.NoError(t, err)
	require.Contains(t, mock.ExecLog, "install.sh")
}

func TestDryRunOfAVersionChangeKeepsPhaseMarkers(t *testing.T) {
	_, state, mock, _, _ := buildUpTestRoot(t)
	ref := config.LabRef{Lab: "pinned", Orch: "codex", Driver: "mock", Settings: map[string]string{"codex-version": "0.159.0"}}
	id := idName(ref.Lab)
	require.NoError(t, mock.Create(context.Background(), id, driver.CreateOptions{}))
	require.NoError(t, mock.WriteLabRef(context.Background(), id, ref))
	for _, phase := range phases.Order {
		require.NoError(t, phases.Mark(state.Flags.StateDir, id, phase))
	}
	state.Flags.DryRun = true
	state.Driver = driver.NewDryRun(mock)

	changed, err := applySettingsFromFlags(context.Background(), state, id, &ref, []string{"codex-version=0.160.0"}, nil)

	require.NoError(t, err)
	require.True(t, changed, "the plan must still show the change")
	for _, phase := range phases.Order {
		require.True(t, phases.Done(state.Flags.StateDir, id, phase), "phase %s", phase)
	}
	saved, _, err := mock.ReadLabRef(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "0.159.0", saved.Settings["codex-version"])
}

func TestDryRunOfRunSaysThatTheLabNeedsPrepare(t *testing.T) {
	for _, tc := range []struct {
		version  string
		verified bool
		dryRun   bool
		stops    bool
	}{
		{"0.160.0", true, true, true},
		{"0.160.0", true, false, true},
		{"0.159.0", true, true, false},
		// The real command has already saved this version, or prepare is not finished.
		{"0.159.0", false, true, true},
		{"0.159.0", false, false, true},
	} {
		root, state, mock, out, errOut := buildUpTestRoot(t)
		ref := config.LabRef{Lab: "pinned", Orch: "gastown", Driver: "mock", Settings: map[string]string{"codex-version": "0.159.0"}}
		id := idName(ref.Lab)
		require.NoError(t, mock.Create(context.Background(), id, driver.CreateOptions{}))
		require.NoError(t, mock.WriteLabRef(context.Background(), id, ref))
		for _, phase := range phases.Order {
			require.NoError(t, phases.Mark(state.Flags.StateDir, id, phase))
		}
		if !tc.verified {
			require.NoError(t, phases.Clear(state.Flags.StateDir, id, phases.PhaseVerify))
		}
		if tc.dryRun {
			state.Driver = driver.NewDryRun(mock)
		}

		plan, _, err := execUpRoot(t, root, out, errOut, "run", ref.Lab, "--set", "codex-version="+tc.version, fmt.Sprintf("--dry-run=%v", tc.dryRun))

		if !tc.dryRun {
			require.ErrorContains(t, err, "taxiway prepare pinned")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, tc.stops, strings.Contains(plan, "taxiway prepare pinned"), plan)
	}
}

// missingLabDriver has the state of a lab whose container or VM is gone.
type missingLabDriver struct{ driver.Driver }

func (missingLabDriver) Exists(context.Context, string) (bool, error) { return false, nil }

func TestRunOfAMissingLabSaysToStartFromTheBeginning(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		root, state, mock, out, errOut := buildUpTestRoot(t)
		ref := config.LabRef{Lab: "pinned", Orch: "gastown", Driver: "mock", Settings: map[string]string{"codex-version": "0.159.0"}}
		id := idName(ref.Lab)
		require.NoError(t, mock.WriteLabRef(context.Background(), id, ref))
		for _, phase := range phases.Order {
			require.NoError(t, phases.Mark(state.Flags.StateDir, id, phase))
		}
		state.Driver = missingLabDriver{mock}
		if dryRun {
			state.Driver = driver.NewDryRun(state.Driver)
		}

		plan, _, err := execUpRoot(t, root, out, errOut, "run", ref.Lab, "--set", "codex-version=0.160.0", fmt.Sprintf("--dry-run=%v", dryRun))

		advice := "taxiway up pinned --type gastown --force"
		if dryRun {
			require.NoError(t, err)
			require.Contains(t, plan, advice)
			require.NotContains(t, plan, "taxiway prepare")
		} else {
			require.ErrorContains(t, err, advice)
		}
		saved, _, err := config.ReadLabRef(state.Flags.StateDir, id)
		require.NoError(t, err)
		require.Equal(t, "0.159.0", saved.Settings["codex-version"])
	}
}

func TestVersionChangeUsesPersistedLabDriver(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "limactl"), []byte("#!/bin/sh\nexit 1\n"), 0755))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	state.Driver = driver.NewLimaDriver(state.Flags.StateDir)
	ref := config.LabRef{Lab: "pinned", Orch: "codex", Driver: "docker", Settings: map[string]string{"codex-version": "0.159.0"}}
	require.NoError(t, config.WriteLabRef(state.Flags.StateDir, idName(ref.Lab), ref))
	_, err := applySettingsFromFlags(context.Background(), state, idName(ref.Lab), &ref, []string{"codex-version=0.160.0"}, nil)
	require.NoError(t, err)
	saved, ok, err := config.ReadLabRef(state.Flags.StateDir, idName(ref.Lab))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "0.160.0", saved.Settings["codex-version"])
}

func TestLabScriptsReceiveTheDriverGuestKind(t *testing.T) {
	root, _, mock, stdout, stderr := buildUpTestRoot(t)

	_, _, err := execUpRoot(t, root, stdout, stderr, "up", "mon-lab", "--type", "gastown")
	require.NoError(t, err)

	scripts := 0
	for i, env := range mock.ExecEnvLog {
		if !strings.HasSuffix(mock.ExecLog[i], ".sh") {
			continue // direct driver commands are not phase scripts
		}
		scripts++
		require.Equal(t, mock.GuestKind(), env["TAXIWAY_GUEST_KIND"], "script %s", mock.ExecLog[i])
	}
	require.Positive(t, scripts)
}

func TestWithGuestKindOverridesCallerValue(t *testing.T) {
	caller := map[string]string{"TAXIWAY_GUEST_KIND": "vm", "KEEP": "1"}
	env := withGuestKind(driver.NewMockDriver(t.TempDir()), caller)
	require.Equal(t, map[string]string{"TAXIWAY_GUEST_KIND": "container", "KEEP": "1"}, env)
	require.Equal(t, "vm", caller["TAXIWAY_GUEST_KIND"], "caller env is not mutated")
}

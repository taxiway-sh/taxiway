package driver

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRenderLimaYAML(t *testing.T) {
	tmp := t.TempDir()

	// Write a minimal template that exercises the mounted runtime fields.
	tmplContent := `mounts:
  - location: "{{.RepoDir}}/infra"
    mountPoint: "/lab/infra"
    writable: false
  - location: "{{.RepoDir}}/orchestrators/{{.Orch}}"
    mountPoint: "/lab/orchestrators/{{.Orch}}"
    writable: false
  - location: "{{.GitDir}}"
    mountPoint: "/lab/git"
    writable: true
  - location: "{{.RecordingsDir}}"
    mountPoint: "/lab/recordings"
    writable: true
`
	tmplPath := filepath.Join(tmp, "agent-lab.yaml.tmpl")
	require.NoError(t, os.WriteFile(tmplPath, []byte(tmplContent), 0644))

	outPath := filepath.Join(tmp, "rendered.yaml")
	data := LimaTemplateData{
		RepoDir:       "/home/lab/repo",
		Orch:          "gastown",
		GitDir:        "/home/lab/.lab-state/gastown/git",
		RecordingsDir: "/home/lab/.lab-state/gastown/recordings",
	}

	require.NoError(t, renderLimaYAML(tmplPath, data, outPath))

	rendered, err := os.ReadFile(outPath)
	require.NoError(t, err)
	out := string(rendered)

	// RepoDir expanded correctly
	require.Contains(t, out, `location: "/home/lab/repo/infra"`)
	require.Contains(t, out, `mountPoint: "/lab/infra"`)

	// Orch-specific mount
	require.Contains(t, out, `location: "/home/lab/repo/orchestrators/gastown"`)
	require.Contains(t, out, `mountPoint: "/lab/orchestrators/gastown"`)

	// Git dir mount
	require.Contains(t, out, `/home/lab/.lab-state/gastown/git`)
	require.Contains(t, out, `mountPoint: "/lab/git"`)

	// Recordings dir mount
	require.Contains(t, out, `/home/lab/.lab-state/gastown/recordings`)
	require.Contains(t, out, `mountPoint: "/lab/recordings"`)

	// No leftover template markers
	require.False(t, strings.Contains(out, "{{"), "rendered YAML must not contain unresolved template markers")
}

func TestRenderLimaYAML_MissingTemplate(t *testing.T) {
	tmp := t.TempDir()
	err := renderLimaYAML(filepath.Join(tmp, "nonexistent.tmpl"), LimaTemplateData{}, filepath.Join(tmp, "out.yaml"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "read template")
}

func TestRenderLimaYAML_CreatesOutDir(t *testing.T) {
	tmp := t.TempDir()
	tmplPath := filepath.Join(tmp, "t.tmpl")
	require.NoError(t, os.WriteFile(tmplPath, []byte("orch: {{.Orch}}\n"), 0644))

	// outPath is under a subdirectory that doesn't exist yet.
	outPath := filepath.Join(tmp, "subdir", "nested", "out.yaml")
	require.NoError(t, renderLimaYAML(tmplPath, LimaTemplateData{Orch: "gastown"}, outPath))

	content, err := os.ReadFile(outPath)
	require.NoError(t, err)
	require.Equal(t, "orch: gastown\n", string(content))
}

// TestRenderLimaYAML_NoUsersOverride ensures the Lima template does not
// introduce a top-level `users:` block. Lima creates a lab user matching the
// host user by default, and TAXIWAY_CREW_NAME depends on that equivalence.
func TestRenderLimaYAML_NoUsersOverride(t *testing.T) {
	// Locate the real template from the repo root.
	repoRoot := findRepoRoot(t)
	tmplPath := filepath.Join(repoRoot, "infra", "lima", "agent-lab.yaml.tmpl")

	if _, err := os.Stat(tmplPath); os.IsNotExist(err) {
		t.Skipf("Lima template not found at %s — skipping", tmplPath)
	}

	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "rendered.yaml")
	data := LimaTemplateData{
		RepoDir:       "/home/lab/repo",
		Orch:          "gastown",
		GitDir:        "/home/lab/.lab-state/gastown/git",
		RecordingsDir: "/home/lab/.lab-state/gastown/recordings",
	}

	require.NoError(t, renderLimaYAML(tmplPath, data, outPath))

	renderedBytes, err := os.ReadFile(outPath)
	require.NoError(t, err)
	rendered := string(renderedBytes)

	// Assert no top-level `users:` key. A `users:` block would override Lima's
	// default host-user equivalence and break TAXIWAY_CREW_NAME resolution.
	for _, line := range strings.Split(rendered, "\n") {
		// Top-level YAML keys are not indented.
		if strings.HasPrefix(line, "users:") {
			t.Fatalf("Lima template must not contain a top-level `users:` block (found: %q); "+
				"this would break host-user-to-lab-user equivalence", line)
		}
	}
}

func TestRealLimaTemplateMountsAgents(t *testing.T) {
	repoRoot := findRepoRoot(t)
	tmplPath := filepath.Join(repoRoot, "infra", "lima", "agent-lab.yaml.tmpl")

	if _, err := os.Stat(tmplPath); os.IsNotExist(err) {
		t.Skipf("Lima template not found at %s — skipping", tmplPath)
	}

	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "rendered.yaml")
	data := LimaTemplateData{
		RepoDir:       "/home/lab/repo",
		Orch:          "gastown",
		GitDir:        "/home/lab/.lab-state/gastown/git",
		RecordingsDir: "/home/lab/.lab-state/gastown/recordings",
	}

	require.NoError(t, renderLimaYAML(tmplPath, data, outPath))

	renderedBytes, err := os.ReadFile(outPath)
	require.NoError(t, err)
	rendered := string(renderedBytes)

	require.Contains(t, rendered, `location: "/home/lab/repo/agents"`)
	require.Contains(t, rendered, `mountPoint: "/lab/agents"`)
	require.Contains(t, rendered, `location: "/home/lab/.lab-state/gastown/git"`)
	require.Contains(t, rendered, `mountPoint: "/lab/git"`)
	require.Contains(t, rendered, `location: "/home/lab/.lab-state/gastown/recordings"`)
	require.Contains(t, rendered, `mountPoint: "/lab/recordings"`)
}

func TestRealLimaTemplateUsesMinimalRuntimeMounts(t *testing.T) {
	repoRoot := findRepoRoot(t)
	tmplPath := filepath.Join(repoRoot, "infra", "lima", "agent-lab.yaml.tmpl")

	if _, err := os.Stat(tmplPath); os.IsNotExist(err) {
		t.Skipf("Lima template not found at %s — skipping", tmplPath)
	}

	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "rendered.yaml")
	data := LimaTemplateData{
		RepoDir:       "/home/lab/runtime",
		Orch:          "gastown",
		GitDir:        "/home/lab/state/gastown/git",
		RecordingsDir: "/home/lab/state/gastown/recordings",
		LabHost:       "gastown.litellm.internal",
	}

	require.NoError(t, renderLimaYAML(tmplPath, data, outPath))

	renderedBytes, err := os.ReadFile(outPath)
	require.NoError(t, err)
	rendered := string(renderedBytes)

	require.Contains(t, rendered, `mountPoint: "/lab/infra"`)
	require.Contains(t, rendered, `mountPoint: "/lab/agents"`)
	require.Contains(t, rendered, `mountPoint: "/lab/orchestrators/gastown"`)
	require.Contains(t, rendered, `mountPoint: "/lab/git"`)
	require.Contains(t, rendered, `mountPoint: "/lab/recordings"`)
	require.NotContains(t, rendered, `mountPoint: "/lab/work"`)
	require.NotContains(t, rendered, `mountPoint: "/lab/agent-lab"`)
	require.NotContains(t, rendered, `mountPoint: "/lab/skills"`)
	require.NotContains(t, rendered, `mountPoint: "/lab/assets"`)
	var spec struct {
		Mounts []struct {
			Location   string `yaml:"location"`
			MountPoint string `yaml:"mountPoint"`
			Writable   bool   `yaml:"writable"`
		} `yaml:"mounts"`
	}
	require.NoError(t, yaml.Unmarshal(renderedBytes, &spec))
	require.Len(t, spec.Mounts, 5, "only runtime assets and scoped output directories may be mounted")
	for _, mount := range spec.Mounts {
		require.Equal(t, mount.MountPoint == "/lab/git" || mount.MountPoint == "/lab/recordings", mount.Writable, mount.MountPoint)
		require.NotContains(t, mount.Location, "~")
	}

	require.NotContains(t, rendered, `mountPoint: "/lab/observability"`)
}

// Lima installs rootless containerd unless a template turns it off. Labs do not
// use it, and its install takes a large part of the first start.
func TestRealLimaTemplateDisablesGuestContainerd(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "rendered.yaml")
	tmplPath := filepath.Join(findRepoRoot(t), "infra", "lima", "agent-lab.yaml.tmpl")
	require.NoError(t, renderLimaYAML(tmplPath, LimaTemplateData{Orch: "codex"}, outPath))
	raw, err := os.ReadFile(outPath)
	require.NoError(t, err)

	var rendered struct {
		Containerd struct {
			System *bool `yaml:"system"`
			User   *bool `yaml:"user"`
		} `yaml:"containerd"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &rendered))
	require.NotNil(t, rendered.Containerd.System)
	require.NotNil(t, rendered.Containerd.User)
	require.False(t, *rendered.Containerd.System)
	require.False(t, *rendered.Containerd.User)
}

// Lima's first boot can leave the logind of Ubuntu 24.04 in a busy loop
// (https://github.com/lima-vm/lima/issues/5570).
func TestRealLimaTemplateRecoversAStuckLogind(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "rendered.yaml")
	tmplPath := filepath.Join(findRepoRoot(t), "infra", "lima", "agent-lab.yaml.tmpl")
	require.NoError(t, renderLimaYAML(tmplPath, LimaTemplateData{Orch: "codex"}, outPath))
	raw, err := os.ReadFile(outPath)
	require.NoError(t, err)
	var rendered struct {
		Provision []struct {
			Mode   string `yaml:"mode"`
			Script string `yaml:"script"`
		} `yaml:"provision"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &rendered))
	require.NotEmpty(t, rendered.Provision)
	first := rendered.Provision[0]
	require.Equal(t, "system", first.Mode)
	// Checked before the script runs here: any other one could install packages.
	require.Contains(t, first.Script, "systemd-logind")
	const lingerDir = "/var/lib/systemd/linger"
	require.Contains(t, first.Script, lingerDir)

	const (
		probe   = "timeout 10 loginctl list-sessions\n"
		restart = "systemctl kill --signal=SIGKILL systemd-logind.service\nsystemctl restart systemd-logind.service\n"
		linger  = "loginctl enable-linger labuser\n"
	)
	for name, tc := range map[string]struct {
		timeout, systemctl, loginctl int  // exit codes
		lingering                    bool // already on before the script
		want, warning                string
	}{
		"healthy":           {want: probe},
		"stuck":             {timeout: 124, want: probe + restart + linger},
		"cannot restart":    {timeout: 124, systemctl: 1, want: probe + restart, warning: "WARNING: systemd-logind could not be restarted"},
		"cannot set linger": {timeout: 124, loginctl: 1, want: probe + restart + linger, warning: "WARNING: lingering is off"},
		"linger already on": {timeout: 124, loginctl: 1, lingering: true, want: probe + restart + linger},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "log")
			require.NoError(t, os.WriteFile(log, nil, 0o600))
			for command, code := range map[string]int{"timeout": tc.timeout, "systemctl": tc.systemctl, "loginctl": tc.loginctl} {
				fake := fmt.Sprintf("#!/bin/sh\necho \"%s $*\" >> \"$FAKE_LOG\"\nexit %d\n", command, code)
				require.NoError(t, os.WriteFile(filepath.Join(dir, command), []byte(fake), 0o755))
			}
			if tc.lingering {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "labuser"), nil, 0o600))
			}
			cmd := exec.Command("bash", "-c", strings.ReplaceAll(first.Script, lingerDir, dir))
			// Only the fakes are on PATH.
			cmd.Env = []string{"PATH=" + dir, "FAKE_LOG=" + log, "LIMA_CIDATA_USER=labuser"}
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			if tc.warning == "" {
				require.NotContains(t, string(out), "WARNING")
			} else {
				require.Contains(t, string(out), tc.warning)
			}
			calls, err := os.ReadFile(log)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(calls))
		})
	}
}

func TestRealLimaTemplateMapsObservabilityHost(t *testing.T) {
	repoRoot := findRepoRoot(t)
	tmplPath := filepath.Join(repoRoot, "infra", "lima", "agent-lab.yaml.tmpl")

	if _, err := os.Stat(tmplPath); os.IsNotExist(err) {
		t.Skipf("Lima template not found at %s — skipping", tmplPath)
	}

	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "rendered.yaml")
	data := LimaTemplateData{
		RepoDir:       "/home/lab/runtime",
		Orch:          "gastown",
		GitDir:        "/home/lab/state/gastown/git",
		RecordingsDir: "/home/lab/state/gastown/recordings",
		LabHost:       "gastown.litellm.internal",
	}

	require.NoError(t, renderLimaYAML(tmplPath, data, outPath))

	renderedBytes, err := os.ReadFile(outPath)
	require.NoError(t, err)
	rendered := string(renderedBytes)

	require.Contains(t, rendered, "host.lima.internal")
	require.Contains(t, rendered, "gastown.litellm.internal")
	require.NotContains(t, rendered, "observability.taxiway.internal")
}

func TestLimaCreateRendersTemplateAndStartsNamedLab(t *testing.T) {
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s\n' "$*" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
exit 0
`)
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	templatePath := filepath.Join(tmp, "agent-lab.yaml.tmpl")
	require.NoError(t, os.WriteFile(templatePath, []byte("repo: {{.RepoDir}}\norch: {{.Orch}}\ngit: {{.GitDir}}\nrecordings: {{.RecordingsDir}}\n"), 0o644))
	d := NewLimaDriver(stateDir)

	err := d.Create(context.Background(), "taxiway-demo", CreateOptions{
		Lab:           "demo",
		Orch:          "gastown",
		RepoDir:       "/repo",
		GitDir:        "/state/demo/git",
		RecordingsDir: "/state/demo/recordings",
		TemplatePath:  templatePath,
	})

	require.NoError(t, err)
	renderedPath := filepath.Join(stateDir, "demo", "agent-lab.yaml")
	rendered, err := os.ReadFile(renderedPath)
	require.NoError(t, err)
	require.Equal(t, "repo: /repo\norch: gastown\ngit: /state/demo/git\nrecordings: /state/demo/recordings\n", string(rendered))
	require.Equal(t, []string{
		"start --timeout=15m0s --name=taxiway-demo " + renderedPath,
		`shell --workdir=/ taxiway-demo -- sh -c test -s /run/lima-boot-done || { printf 'Lima boot scripts have not finished\n' >&2; exit 1; }; sudo mkdir -p /lab/work && sudo chown "$(id -u):$(id -g)" /lab/work`,
	}, readCommandLog(t, logPath))
	require.FileExists(t, filepath.Join(stateDir, "demo", "created_at"))
}

func TestLimaListParsesManagedLabsOnly(t *testing.T) {
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s\n' "$*" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
if [ "$1" = "list" ]; then
  printf 'taxiway-alpha Running\n'
  printf 'unmanaged Running\n'
  printf 'taxiway-beta Stopped\n'
fi
exit 0
`)
	stateDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "alpha"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, "alpha", "created_at"), []byte("2026-05-12T10:00:00Z"), 0o644))
	d := NewLimaDriver(stateDir)

	got, err := d.List(context.Background())

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, Status{Name: "taxiway-alpha", State: "running", Driver: "lima", Created: got[0].Created}, got[0])
	require.Equal(t, "taxiway-beta", got[1].Name)
	require.Equal(t, "stopped", got[1].State)
	require.Equal(t, "lima", got[1].Driver)
	require.False(t, got[0].Created.IsZero())
	require.True(t, got[1].Created.IsZero())
	require.Equal(t, []string{"list --format={{.Name}} {{.Status}}"}, readCommandLog(t, logPath))
}

func TestLimaExecBuildsShellCommandWithEnv(t *testing.T) {
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s|TAXIWAY_AGENT=%s\n' "$*" "$TAXIWAY_AGENT" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
if [ "$1" = "shell" ] && [ "$2" = "--workdir=/" ]; then
  exit 0
fi
exit 9
`)
	d := NewLimaDriver(t.TempDir())

	result, err := d.Exec(context.Background(), "taxiway-demo", ExecRequest{
		Workdir: "/lab/work",
		Argv:    []string{"sh", "-c", "echo hi"},
		Env:     map[string]string{"TAXIWAY_AGENT": "codex"},
	})

	require.NoError(t, err)
	require.Equal(t, 9, result.ExitCode)
	require.Equal(t, []string{
		`shell --workdir=/ taxiway-demo -- sh -c test -s /run/lima-boot-done || { printf 'Lima boot scripts have not finished\n' >&2; exit 1; }; sudo mkdir -p /lab/work && sudo chown "$(id -u):$(id -g)" /lab/work|TAXIWAY_AGENT=`,
		"shell --workdir=/lab/work taxiway-demo -- sh -c echo hi|TAXIWAY_AGENT=codex",
	}, readCommandLog(t, logPath))
}

func installFakeLimactl(t *testing.T, script string) string {
	t.Helper()
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "limactl.log")
	path := filepath.Join(binDir, "limactl")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	t.Setenv("PATH", binDir)
	t.Setenv("TAXIWAY_FAKE_LIMACTL_LOG", logPath)
	t.Setenv("TAXIWAY_LIMA_START_TIMEOUT", "")
	return logPath
}

func TestLimaStartTimeout(t *testing.T) {
	for _, tc := range []struct{ value, want string }{{"", "15m0s"}, {"20m", "20m0s"}, {"90s", "1m30s"}} {
		t.Run(tc.want, func(t *testing.T) {
			logPath := installFakeLimactl(t, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TAXIWAY_FAKE_LIMACTL_LOG\"\n")
			t.Setenv("TAXIWAY_LIMA_START_TIMEOUT", tc.value)
			require.NoError(t, NewLimaDriver(t.TempDir()).Start(context.Background(), "taxiway-demo"))
			calls := readCommandLog(t, logPath)
			require.Len(t, calls, 2)
			require.Equal(t, "start --timeout="+tc.want+" taxiway-demo", calls[0])
			require.Contains(t, calls[1], "shell --workdir=/ taxiway-demo")
		})
	}
}

func TestLimaStartRejectsInvalidTimeout(t *testing.T) {
	for _, value := range []string{"bad", "0s", "-1m", "999999999999999999h"} {
		t.Run(value, func(t *testing.T) {
			logPath := installFakeLimactl(t, "#!/bin/sh\nprintf invoked > \"$TAXIWAY_FAKE_LIMACTL_LOG\"\n")
			t.Setenv("TAXIWAY_LIMA_START_TIMEOUT", value)
			err := NewLimaDriver(t.TempDir()).Start(context.Background(), "taxiway-demo")
			require.ErrorContains(t, err, "TAXIWAY_LIMA_START_TIMEOUT")
			require.NoFileExists(t, logPath)
		})
	}
}

func TestLimaStartReportsFailureWithoutPreparingDirectories(t *testing.T) {
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s\n' "$*" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
printf 'guest provisioning failed\n' >&2
exit 7
`)
	err := NewLimaDriver(t.TempDir()).Start(context.Background(), "taxiway-demo")
	require.ErrorContains(t, err, "taxiway-demo")
	require.ErrorContains(t, err, "guest provisioning failed")
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 7, exitErr.ExitCode())
	require.Len(t, readCommandLog(t, logPath), 1)
}

func TestLimaStartHonorsDeadline(t *testing.T) {
	// exec avoids leaving a shell child holding the output pipe open.
	installFakeLimactl(t, "#!/bin/sh\nexec /bin/sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := NewLimaDriver(t.TempDir()).Start(ctx, "taxiway-demo")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(started), 5*time.Second)
}

func TestLimaStartHonorsConfiguredTimeout(t *testing.T) {
	installFakeLimactl(t, "#!/bin/sh\nexec /bin/sleep 30\n")
	t.Setenv("TAXIWAY_LIMA_START_TIMEOUT", "100ms")
	started := time.Now()
	err := NewLimaDriver(t.TempDir()).Start(context.Background(), "taxiway-demo")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "100ms")
	require.Less(t, time.Since(started), 5*time.Second)
}

func TestLimaStartBoundsGuestPreparationWithinStartupTimeout(t *testing.T) {
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s\n' "$*" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
case "$1" in
  start) exit 0 ;;
  shell) exec /bin/sleep 3 ;;
esac
`)
	t.Setenv("TAXIWAY_LIMA_START_TIMEOUT", "1s")
	started := time.Now()
	err := NewLimaDriver(t.TempDir()).Start(context.Background(), "taxiway-demo")
	require.Len(t, readCommandLog(t, logPath), 2, "start succeeds before guest preparation blocks")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(started), 2*time.Second)
}

func TestLimaStartStreamsProgressBeforeCompletion(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "complete-start")
	installFakeLimactl(t, `#!/bin/sh
if [ "$1" = start ]; then
  printf 'Waiting for the essential requirement: ssh\n' >&2
  while [ ! -f "$TAXIWAY_TEST_PROGRESS_GATE" ]; do /bin/sleep 0.01; done
fi
`)
	t.Setenv("TAXIWAY_TEST_PROGRESS_GATE", gate)
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
	r, w, err := os.Pipe()
	require.NoError(t, err)
	previous := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = previous; _ = w.Close(); _ = r.Close() })
	progress := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(r).ReadString('\n'); progress <- line }()
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	go func() { done <- NewLimaDriver(t.TempDir()).Start(ctx, "taxiway-demo") }()
	select {
	case line := <-progress:
		require.Contains(t, line, "ssh")
	case <-time.After(3 * time.Second):
		t.Error("startup progress must reach the user while Lima is still starting")
	}
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	require.NoError(t, <-done)
}

func TestLimaGuestPreparationDoesNotWaitForInheritedOutputPipes(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "child-ready")
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s\n' "$*" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
if [ "$1" = shell ]; then
  /bin/sleep 4 &
  printf '%s' "$!" > "$TAXIWAY_TEST_PREPARE_READY"
  wait
fi
`)
	t.Setenv("TAXIWAY_TEST_PREPARE_READY", ready)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		if pid, err := os.ReadFile(ready); err == nil {
			_ = exec.Command("/bin/kill", string(pid)).Run()
		}
	})
	done := make(chan error, 1)
	go func() { done <- NewLimaDriver(t.TempDir()).Start(ctx, "taxiway-demo") }()
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(ready)
		return err == nil && len(data) > 0
	}, 5*time.Second, 10*time.Millisecond, "guest child has inherited the output pipe")
	started := time.Now()
	cancel()
	err := <-done
	require.Len(t, readCommandLog(t, logPath), 2)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(started), 3*time.Second)
}

func TestLimaStartFailureRetainsStageWithBoundedOutput(t *testing.T) {
	installFakeLimactl(t, `#!/bin/sh
printf 'Waiting for the essential requirement: ssh\n' >&2
/usr/bin/yes x | /usr/bin/head -c 32768
printf '\nguest provisioning failed\n' >&2
exit 7
`)
	sink, err := os.CreateTemp(t.TempDir(), "progress")
	require.NoError(t, err)
	previous := os.Stderr
	os.Stderr = sink
	t.Cleanup(func() { os.Stderr = previous; _ = sink.Close() })
	err = NewLimaDriver(t.TempDir()).Start(context.Background(), "taxiway-demo")
	require.ErrorContains(t, err, "last readiness stage: Waiting for the essential requirement: ssh")
	require.ErrorContains(t, err, "guest provisioning failed")
	require.Less(t, len(err.Error()), 17*1024)
}

func TestLimaStartHonorsCancellation(t *testing.T) {
	logPath := installFakeLimactl(t, "#!/bin/sh\nprintf invoked > \"$TAXIWAY_FAKE_LIMACTL_LOG\"\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewLimaDriver(t.TempDir()).Start(ctx, "taxiway-demo")
	require.ErrorIs(t, err, context.Canceled)
	require.NoFileExists(t, logPath)
}

func TestLimaCreateFailurePreservesTemplateWithoutCreatedMarker(t *testing.T) {
	logPath := installFakeLimactl(t, `#!/bin/sh
printf '%s\n' "$*" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
printf 'guest provisioning failed\n' >&2
exit 7
`)
	t.Setenv("TAXIWAY_LIMA_START_TIMEOUT", "20m")
	stateDir := t.TempDir()
	templatePath := filepath.Join(t.TempDir(), "template.yaml")
	require.NoError(t, os.WriteFile(templatePath, []byte("mounts: []\n"), 0o644))
	err := NewLimaDriver(stateDir).Create(context.Background(), "taxiway-demo", CreateOptions{
		Lab: "demo", Orch: "codex", RepoDir: "/repo", GitDir: "/git",
		RecordingsDir: "/recordings", TemplatePath: templatePath,
	})
	require.ErrorContains(t, err, "guest provisioning failed")
	renderedPath := filepath.Join(stateDir, "demo", "agent-lab.yaml")
	require.FileExists(t, renderedPath)
	require.NoFileExists(t, filepath.Join(stateDir, "demo", "created_at"))
	require.Equal(t, []string{"start --timeout=20m0s --name=taxiway-demo " + renderedPath}, readCommandLog(t, logPath))
}

// findRepoRoot walks up from the current working directory until it finds
// a directory containing a go.mod file (the repo root).
func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find repo root (go.mod not found)")
		}
		dir = parent
	}
}

func TestLimaRunningPropagatesInspectionFailure(t *testing.T) {
	installFakeLimactl(t, `#!/bin/sh
 echo 'limactl list unavailable' >&2
 exit 1
 `)
	running, err := NewLimaDriver(t.TempDir()).Running(context.Background(), "taxiway-demo")
	require.Error(t, err)
	require.False(t, running)
}

package driver

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/taxiway-sh/taxiway/internal/event"
)

// The fake clients run the guest command as the real ones do: docker applies its
// own flags, and limactl goes through SSH. Nothing of the host environment passes.
const contractFakeDocker = `#!/bin/sh
[ "$1" = exec ] || exit 0
shift
while :; do
  case "$1" in
    -u|-w) shift 2 ;;
    -e) set_env="$set_env $2"; shift 2 ;;
    -i) shift ;;
    *) break ;;
  esac
done
shift
exec /usr/bin/env -i PATH=/usr/bin:/bin $set_env "$@"
`

const contractFakeLimactl = `#!/bin/sh
[ "$1" = shell ] || exit 0
[ "$2" != --workdir=/ ] || exit 0 # The preparation of the guest never runs on the host.
shift 4
exec /usr/bin/env -i PATH=/usr/bin:/bin "$@"
`

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// cancelOnceLogged cancels ctx when the fake client has logged line.
func cancelOnceLogged(ctx context.Context, cancel context.CancelFunc, logPath, line string) {
	for ctx.Err() == nil {
		if log, err := os.ReadFile(logPath); err == nil && strings.Contains(string(log), line+"\n") {
			cancel()
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The same request gives the same result on every driver. The directory in which a
// command starts has its own test, TestCommandsStartInLabByDefault.
func TestDriverContract(t *testing.T) {
	const id = "taxiway-demo"
	drivers := map[string]func(t *testing.T) Driver{
		"docker": func(t *testing.T) Driver {
			installFakeDocker(t, contractFakeDocker)
			return NewDockerDriver(t.TempDir())
		},
		"lima": func(t *testing.T) Driver {
			installFakeLimactl(t, contractFakeLimactl)
			return NewLimaDriver(t.TempDir())
		},
		"mock": func(t *testing.T) Driver {
			m := newMock(t)
			require.NoError(t, m.Create(context.Background(), id, CreateOptions{}))
			return m
		},
	}
	for name, newDriver := range drivers {
		t.Run(name+"/environment", func(t *testing.T) {
			if name == "lima" {
				t.Skip("limactl does not forward ExecRequest.Env by default; scripts receive their environment as arguments")
			}
			var out bytes.Buffer
			res, err := newDriver(t).Exec(context.Background(), id, ExecRequest{
				Argv:   []string{"/bin/sh", "-c", `printf '%s %s' "$PROBE" "$SECOND"`},
				Env:    map[string]string{"PROBE": "reached", "SECOND": "too"},
				Stdout: &out,
			})
			require.NoError(t, err)
			require.Zero(t, res.ExitCode)
			require.Equal(t, "reached too", out.String())
		})
		t.Run(name+"/input", func(t *testing.T) {
			var out bytes.Buffer
			_, err := newDriver(t).Exec(context.Background(), id, ExecRequest{
				Argv: []string{"/bin/cat"}, Stdin: strings.NewReader("one line"), Stdout: &out,
			})
			require.NoError(t, err)
			require.Equal(t, "one line", out.String())
		})
		t.Run(name+"/exit code and stderr", func(t *testing.T) {
			var stderr bytes.Buffer
			res, err := newDriver(t).Exec(context.Background(), id, ExecRequest{
				Argv: []string{"/bin/sh", "-c", "echo broken >&2; exit 7"}, Stderr: &stderr,
			})
			require.NoError(t, err)
			require.Equal(t, 7, res.ExitCode)
			require.Equal(t, "broken\n", stderr.String())
		})
		// The child of the shell outlives it and keeps the output open. "started" shows
		// that the command itself was stopped, and not Lima's check of the guest.
		outliving := []string{"/bin/sh", "-c", "echo started; /bin/sleep 15; true"}
		t.Run(name+"/deadline", func(t *testing.T) {
			for _, sink := range []event.Sink{nil, &event.CollectorSink{}} {
				d := newDriver(t)
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				var out bytes.Buffer
				started := time.Now()
				res, err := d.Exec(ctx, id, ExecRequest{Argv: outliving, Stdout: &out, Events: sink})
				cancel()
				require.ErrorIs(t, err, ErrExecTimeout)
				require.Equal(t, "started\n", out.String())
				require.Equal(t, -1, res.ExitCode)
				require.Less(t, time.Since(started), 10*time.Second)
			}
		})
		t.Run(name+"/success with a child that holds the output", func(t *testing.T) {
			for _, sink := range []event.Sink{nil, &event.CollectorSink{}} {
				d := newDriver(t)
				// With events, the child holds only stderr: until the context ends, their
				// reader waits for the end of stdout.
				script := "/bin/sleep 8 & echo done"
				if sink != nil {
					script = "/bin/sleep 8 >/dev/null & echo done"
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				var out bytes.Buffer
				started := time.Now()
				res, err := d.Exec(ctx, id, ExecRequest{Argv: []string{"/bin/sh", "-c", script}, Stdout: &out, Stderr: &bytes.Buffer{}, Events: sink})
				cancel()
				require.NoError(t, err)
				require.Zero(t, res.ExitCode)
				require.Equal(t, "done\n", out.String())
				require.Less(t, time.Since(started), 6*time.Second, "the child does not delay the answer")
			}
		})
		t.Run(name+"/events", func(t *testing.T) {
			sink := &event.CollectorSink{}
			res, err := newDriver(t).Exec(context.Background(), id, ExecRequest{
				Argv:   []string{"/bin/sh", "-c", `echo 'LAB_AGENT_EVENT {"type":"phase","name":"test","status":"ok"}'; exit 3`},
				Events: sink,
			})
			require.NoError(t, err)
			require.Equal(t, 3, res.ExitCode)
			require.Len(t, sink.Events, 1)
		})
		t.Run(name+"/cancellation", func(t *testing.T) {
			for _, sink := range []event.Sink{nil, &event.CollectorSink{}} {
				d := newDriver(t)
				ctx, cancel := context.WithCancel(context.Background())
				onceStarted := writerFunc(func(p []byte) (int, error) {
					cancel()
					return len(p), nil
				})
				started := time.Now()
				_, err := d.Exec(ctx, id, ExecRequest{Argv: outliving, Stdout: onceStarted, Events: sink})
				cancel()
				require.ErrorIs(t, err, context.Canceled)
				require.NotErrorIs(t, err, ErrExecTimeout)
				require.Less(t, time.Since(started), 10*time.Second)
			}
		})
		t.Run(name+"/empty argv", func(t *testing.T) {
			d := newDriver(t)
			_, err := d.Exec(context.Background(), id, ExecRequest{})
			require.ErrorContains(t, err, "empty argv")
			require.ErrorContains(t, d.InteractiveExec(context.Background(), id, InteractiveExecRequest{}), "empty argv")
		})
	}
}

// The check of the guest that comes before a command on Lima ends in the same way as
// the command would, and the command does not run.
func TestLimaExecStoppedDuringTheGuestCheck(t *testing.T) {
	const script = `#!/bin/sh
printf '%s\n' "$2" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
[ "$2" != --workdir=/ ] || exec /bin/sleep 15
`
	request := ExecRequest{Argv: []string{"true"}}
	t.Run("deadline", func(t *testing.T) {
		logPath := installFakeLimactl(t, script)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		res, err := NewLimaDriver(t.TempDir()).Exec(ctx, "taxiway-demo", request)
		require.ErrorIs(t, err, ErrExecTimeout)
		require.Equal(t, -1, res.ExitCode)
		require.Equal(t, []string{"--workdir=/"}, readCommandLog(t, logPath))
	})
	t.Run("cancellation", func(t *testing.T) {
		logPath := installFakeLimactl(t, script)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go cancelOnceLogged(ctx, cancel, logPath, "--workdir=/")
		_, err := NewLimaDriver(t.TempDir()).Exec(ctx, "taxiway-demo", request)
		require.ErrorIs(t, err, context.Canceled)
		require.NotErrorIs(t, err, ErrExecTimeout)
		require.Equal(t, []string{"--workdir=/"}, readCommandLog(t, logPath))
	})
}

// A session ends when the context of its caller does, and does not open after that.
func TestLimaSessionsFollowTheContext(t *testing.T) {
	const script = `#!/bin/sh
printf '%s\n' "$2" >> "$TAXIWAY_FAKE_LIMACTL_LOG"
[ "$2" = --workdir=/ ] || exec /bin/sleep 15
`
	for name, open := range map[string]func(context.Context, *LimaDriver) error{
		"Shell":     func(ctx context.Context, l *LimaDriver) error { return l.Shell(ctx, "taxiway-demo", "") },
		"ShellExec": func(ctx context.Context, l *LimaDriver) error { return l.ShellExec(ctx, "taxiway-demo", "", "true") },
	} {
		t.Run(name+"/cancelled before", func(t *testing.T) {
			logPath := installFakeLimactl(t, script)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			require.ErrorIs(t, open(ctx, NewLimaDriver(t.TempDir())), context.Canceled)
			require.NoFileExists(t, logPath)
		})
		t.Run(name+"/cancelled while open", func(t *testing.T) {
			logPath := installFakeLimactl(t, script)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go cancelOnceLogged(ctx, cancel, logPath, "--workdir=/lab")
			require.Error(t, open(ctx, NewLimaDriver(t.TempDir())))
			require.Equal(t, []string{"--workdir=/", "--workdir=/lab"}, readCommandLog(t, logPath))
		})
	}
}

// A creation that fails leaves its date, so that the lab can be listed and removed.
func TestFailedCreateKeepsCreatedAt(t *testing.T) {
	const id = "taxiway-demo"
	const failing = "#!/bin/sh\necho 'creation failed' >&2\nexit 7\n"
	template := filepath.Join(t.TempDir(), "template.yaml")
	require.NoError(t, os.WriteFile(template, []byte("mounts: []\n"), 0o644))
	for name, newDriver := range map[string]func(t *testing.T, stateDir string) Driver{
		"docker": func(t *testing.T, stateDir string) Driver {
			installFakeDocker(t, failing)
			return NewDockerDriver(stateDir)
		},
		"lima": func(t *testing.T, stateDir string) Driver {
			installFakeLimactl(t, failing)
			return NewLimaDriver(stateDir)
		},
		"mock": func(t *testing.T, stateDir string) Driver {
			// The state file cannot be written.
			require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "demo", "state"), 0o755))
			return NewMockDriver(stateDir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			err := newDriver(t, stateDir).Create(context.Background(), id, CreateOptions{
				Lab: "demo", Orch: "codex", RepoDir: t.TempDir(), GitDir: t.TempDir(),
				RecordingsDir: t.TempDir(), TemplatePath: template,
			})
			require.Error(t, err)
			require.FileExists(t, filepath.Join(stateDir, "demo", "created_at"))
		})
	}
}

// A command that ended by itself keeps its exit code, even when the deadline passes
// before the driver looks at it.
func TestExecResultKeepsTheExitCodeOfAnEndedCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	res, err := execResult(ctx, "tool", exec.Command("/bin/sh", "-c", "exit 3").Run(), 0)
	require.NoError(t, err)
	require.Equal(t, 3, res.ExitCode)
}

// The mock answers as "docker exec" does for a lab that it cannot reach.
func TestMockExecOnAnUnreachableLabFailsLikeDocker(t *testing.T) {
	ctx := context.Background()
	m := newMock(t)
	run := func() string {
		var stderr bytes.Buffer
		res, err := m.Exec(ctx, "taxiway-demo", ExecRequest{Argv: []string{"true"}, Stderr: &stderr})
		require.NoError(t, err)
		require.Equal(t, 1, res.ExitCode)
		return stderr.String()
	}
	require.Contains(t, run(), "No such container: taxiway-demo")
	require.NoError(t, m.Create(ctx, "taxiway-demo", CreateOptions{}))
	require.NoError(t, m.Stop(ctx, "taxiway-demo"))
	require.Contains(t, run(), "container taxiway-demo is not running")
}

// What gives an error with the Docker driver gives one here too.
func TestMockFailsOnAnUnreachableLab(t *testing.T) {
	ctx := context.Background()
	const id = "taxiway-demo"
	for name, call := range map[string]func(*MockDriver) error{
		"Copy":      func(m *MockDriver) error { return m.Copy(ctx, id, "/tmp/a", "/tmp/b") },
		"Shell":     func(m *MockDriver) error { return m.Shell(ctx, id, "") },
		"ShellExec": func(m *MockDriver) error { return m.ShellExec(ctx, id, "", "true") },
		"InteractiveExec": func(m *MockDriver) error {
			return m.InteractiveExec(ctx, id, InteractiveExecRequest{Argv: []string{"true"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMock(t)
			require.ErrorContains(t, call(m), "No such container: taxiway-demo")
			require.NoError(t, m.Create(ctx, id, CreateOptions{}))
			if name != "Shell" { // it would open a real shell
				require.NoError(t, call(m))
			}
			require.NoError(t, m.Stop(ctx, id))
			require.ErrorContains(t, call(m), "container taxiway-demo is not running")
		})
	}
}

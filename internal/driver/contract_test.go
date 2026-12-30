package driver

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"os/signal"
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
		// A phase script can leave a daemon that still writes. Without a deadline, the
		// script succeeds and nothing of the output is lost.
		t.Run(name+"/daemon that holds the output", func(t *testing.T) {
			cancellable, cancel := context.WithCancel(context.Background())
			defer cancel()
			for _, ctx := range []context.Context{context.Background(), cancellable} {
				for _, sink := range []event.Sink{nil, &event.CollectorSink{}} {
					d := newDriver(t)
					var stdout, stderr bytes.Buffer
					res, err := d.Exec(ctx, id, ExecRequest{
						Argv:   []string{"/bin/sh", "-c", "(/bin/sleep 1.5; echo late; echo late >&2) & echo done"},
						Stdout: &stdout, Stderr: &stderr, Events: sink,
					})
					require.NoError(t, err)
					require.Zero(t, res.ExitCode)
					require.Equal(t, "done\nlate\n", stdout.String())
					require.Equal(t, "late\n", stderr.String())
				}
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

// interruptedClient is a fake docker or limactl that says when it is ready, and when an
// interrupt let it end in order.
const interruptedClient = `#!/bin/sh
log="${TAXIWAY_FAKE_DOCKER_LOG:-$TAXIWAY_FAKE_LIMACTL_LOG}"
[ "$2" != --workdir=/ ] || exit 0 # Lima's check of the guest
trap 'echo ended >> "$log"; exit 130' INT
echo ready >> "$log"
i=0
while [ "$i" -lt 150 ]; do /bin/sleep 0.1; i=$((i+1)); done # a call that ignores its context fails
`

// interruptibleCall is a driver call that changes a lab or holds the terminal.
type interruptibleCall struct {
	driver string
	name   string
	run    func(ctx context.Context, d Driver) error
}

func interruptibleCalls(t *testing.T) []interruptibleCall {
	t.Helper()
	const id = "taxiway-demo"
	template := filepath.Join(t.TempDir(), "template.yaml")
	require.NoError(t, os.WriteFile(template, []byte("mounts: []\n"), 0o644))
	opts := CreateOptions{
		Lab: "demo", Orch: "codex", RepoDir: t.TempDir(), GitDir: t.TempDir(),
		RecordingsDir: t.TempDir(), TemplatePath: template,
	}
	var calls []interruptibleCall
	for _, name := range []string{"docker", "lima"} {
		calls = append(calls,
			interruptibleCall{name, "Create", func(ctx context.Context, d Driver) error { return d.Create(ctx, id, opts) }},
			interruptibleCall{name, "Start", func(ctx context.Context, d Driver) error { return d.Start(ctx, id) }},
			interruptibleCall{name, "Stop", func(ctx context.Context, d Driver) error { return d.Stop(ctx, id) }},
			interruptibleCall{name, "Delete", func(ctx context.Context, d Driver) error { return d.Delete(ctx, id) }},
			interruptibleCall{name, "Copy", func(ctx context.Context, d Driver) error { return d.Copy(ctx, id, "/tmp/a", "/tmp/b") }},
			interruptibleCall{name, "Shell", func(ctx context.Context, d Driver) error { return d.Shell(ctx, id, "") }},
			interruptibleCall{name, "ShellExec", func(ctx context.Context, d Driver) error { return d.ShellExec(ctx, id, "", "true") }},
			interruptibleCall{name, "InteractiveExec", func(ctx context.Context, d Driver) error {
				return d.InteractiveExec(ctx, id, InteractiveExecRequest{Argv: []string{"login"}})
			}},
		)
	}
	return calls
}

// installFakeClient installs script as the client of a driver.
func installFakeClient(t *testing.T, driver, stateDir, script string) (Driver, string) {
	t.Helper()
	if driver == "docker" {
		return NewDockerDriver(stateDir), installFakeDocker(t, script)
	}
	return NewLimaDriver(stateDir), installFakeLimactl(t, script)
}

func setInterruptWait(t *testing.T, wait time.Duration) {
	t.Helper()
	previous := interruptWait
	interruptWait = wait
	t.Cleanup(func() { interruptWait = previous })
}

// A cancellation interrupts the client, which can then leave the lab or the terminal in
// order. The driver runs nothing after it, and does not speak of a timeout.
func TestCancellationInterruptsTheClient(t *testing.T) {
	if signal.Ignored(os.Interrupt) {
		t.Skip("the fake client would inherit an ignored interrupt, as under a background make")
	}
	for _, call := range interruptibleCalls(t) {
		t.Run(call.driver+"/"+call.name, func(t *testing.T) {
			stateDir := t.TempDir()
			labFile := filepath.Join(stateDir, "demo", "kept")
			require.NoError(t, os.MkdirAll(filepath.Dir(labFile), 0o755))
			require.NoError(t, os.WriteFile(labFile, nil, 0o644))
			d, logPath := installFakeClient(t, call.driver, stateDir, interruptedClient)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go cancelOnceLogged(ctx, cancel, logPath, "ready")

			err := call.run(ctx, d)

			require.ErrorIs(t, err, context.Canceled)
			require.NotContains(t, err.Error(), "timeout")
			require.Equal(t, []string{"ready", "ended"}, readCommandLog(t, logPath))
			require.FileExists(t, labFile)
		})
	}
}

// A client that ignores the interrupt is killed after a delay.
func TestCancellationKillsAClientThatIgnoresTheInterrupt(t *testing.T) {
	setInterruptWait(t, 200*time.Millisecond)
	for _, name := range []string{"docker", "lima"} {
		t.Run(name, func(t *testing.T) {
			d, logPath := installFakeClient(t, name, t.TempDir(), `#!/bin/sh
trap '' INT
echo ready >> "${TAXIWAY_FAKE_DOCKER_LOG:-$TAXIWAY_FAKE_LIMACTL_LOG}"
exec /bin/sleep 15
`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go cancelOnceLogged(ctx, cancel, logPath, "ready")
			started := time.Now()
			require.ErrorIs(t, d.Stop(ctx, "taxiway-demo"), context.Canceled)
			require.Less(t, time.Since(started), 10*time.Second)
		})
	}
}

// The output of a child that outlives the client is not cut, as long as the context has
// not ended.
func TestOperationWaitsForAllTheOutput(t *testing.T) {
	setInterruptWait(t, 100*time.Millisecond)
	for _, name := range []string{"docker", "lima"} {
		t.Run(name, func(t *testing.T) {
			d, _ := installFakeClient(t, name, t.TempDir(), "#!/bin/sh\n(/bin/sleep 1; echo late >&2) &\nexit 1\n")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			require.ErrorContains(t, d.Stop(ctx, "taxiway-demo"), "late")
		})
	}
}

// An inspection that was stopped says so, and not that the lab is absent.
func TestInspectionNamesTheCancellation(t *testing.T) {
	const id = "taxiway-demo"
	for name, inspect := range map[string]func(context.Context, Driver) error{
		"Exists":  func(ctx context.Context, d Driver) error { _, err := d.Exists(ctx, id); return err },
		"Running": func(ctx context.Context, d Driver) error { _, err := d.Running(ctx, id); return err },
		"Status":  func(ctx context.Context, d Driver) error { _, err := d.Status(ctx, id); return err },
	} {
		for _, driverName := range []string{"docker", "lima"} {
			t.Run(driverName+"/"+name, func(t *testing.T) {
				d, logPath := installFakeClient(t, driverName, t.TempDir(), `#!/bin/sh
echo ready >> "${TAXIWAY_FAKE_DOCKER_LOG:-$TAXIWAY_FAKE_LIMACTL_LOG}"
exec /bin/sleep 15
`)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go cancelOnceLogged(ctx, cancel, logPath, "ready")
				require.ErrorIs(t, inspect(ctx, d), context.Canceled)
			})
		}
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

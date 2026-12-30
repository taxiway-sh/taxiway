// Package driver defines the Driver interface and supporting types.
package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/event"
)

// ErrExecTimeout is returned by Exec when the context deadline is exceeded
// before the command completes.
var ErrExecTimeout = errors.New("exec timeout")

const labRoot = "/lab"

// guestWorkdir returns the directory in which a command starts: /lab when its
// caller names none.
func guestWorkdir(workdir string) string {
	if workdir == "" {
		return labRoot
	}
	return workdir
}

// execResult turns the end of a command into the result of Exec, in the same way
// for every driver. Go reports a command that the context stopped as killed, without
// naming the context, so only a command that ended by itself has an exit code here.
func execResult(ctx context.Context, tool string, runErr error, dur time.Duration) (ExecResult, error) {
	var exitErr *exec.ExitError
	exited := errors.As(runErr, &exitErr)
	switch {
	case runErr == nil, errors.Is(runErr, exec.ErrWaitDelay): // it succeeded, whatever still holds its output
		return ExecResult{Duration: dur}, nil
	case exited && exitErr.Exited():
		return ExecResult{ExitCode: exitErr.ExitCode(), Duration: dur}, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ExecResult{ExitCode: -1, Duration: dur}, fmt.Errorf("%s: %w", tool, ErrExecTimeout)
	case ctx.Err() != nil:
		return ExecResult{ExitCode: -1, Duration: dur}, fmt.Errorf("%s: %w", tool, ctx.Err())
	case exited:
		return ExecResult{ExitCode: exitErr.ExitCode(), Duration: dur}, nil
	}
	return ExecResult{}, runErr
}

// limitOutputWait keeps a child process that outlives a command, and holds its
// output open, from delaying the answer. With a deadline, this applies as soon as the
// command ends. Without one, a command that ends by itself still waits for all of its
// output, for example that of a daemon it leaves behind. A cancellation limits the wait
// only if it comes while the command runs: after that, Go does not call Cancel any more.
// runWithEvents has its own limit for stdout.
func limitOutputWait(ctx context.Context, cmd *exec.Cmd) {
	if _, ok := ctx.Deadline(); ok {
		cmd.WaitDelay = time.Second
		return
	}
	stopWith(cmd, os.Kill, time.Second)
}

// stopWith sends sig to the command when its context ends, and gives it delay to end
// and close its output. Go starts WaitDelay when the command ends by itself too, and
// then cuts the output that a child still holds, so it is set only once the context is
// over: Wait reads it after Cancel.
func stopWith(cmd *exec.Cmd, sig os.Signal, delay time.Duration) {
	cmd.Cancel = func() error {
		cmd.WaitDelay = delay
		return cmd.Process.Signal(sig)
	}
}

// runWithEvents runs cmd and reads the events in its stdout, until every process that
// holds it has ended. Once the context is over, a child that outlives the command does
// not delay the answer any more.
func runWithEvents(ctx context.Context, cmd *exec.Cmd, stdout io.Writer, sink event.Sink) error {
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout = pw
	done := make(chan struct{})
	go func() {
		defer close(done)
		event.SplitOutput(ctx, pr, stdout, sink, "stdout")
	}()

	runErr := cmd.Run()
	_ = pw.Close()
	select {
	case <-done:
	case <-ctx.Done():
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
	_ = pr.Close() // ends a reader that still waits
	<-done
	return runErr
}

// interruptWait is how long an interrupted command has to end by itself.
var interruptWait = 10 * time.Second

// interruptible returns a command that is interrupted when the context ends, and
// killed only if it still runs after interruptWait: docker and limactl can then leave a
// lab, or the user's terminal, in order.
func interruptible(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec
	stopWith(cmd, os.Interrupt, interruptWait)
	return cmd
}

// commandError names the end of the context as the reason of a failure that comes with
// it: Go and the command itself only report a signal or an exit code. A command that
// succeeded did so whatever still holds its output.
func commandError(ctx context.Context, err error) error {
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return err
}

// runTool runs a command that changes a lab and returns what it wrote. stdin may be nil.
func runTool(ctx context.Context, stdin io.Reader, name string, args ...string) ([]byte, error) {
	cmd := interruptible(ctx, name, args...)
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	return out, commandError(ctx, err)
}

// runSession runs a command attached to the user's terminal.
func runSession(ctx context.Context, env map[string]string, name string, args ...string) error {
	cmd := interruptible(ctx, name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return commandError(ctx, cmd.Run())
}

// Driver is the central abstraction for lab lifecycle operations.
// All CLI commands call only methods on Driver, never tool-specific CLIs directly.
type Driver interface {
	Name() string
	// GuestKind is the environment type the lab provides to phase scripts
	// (GuestKindContainer or GuestKindVM).
	GuestKind() string

	// Lifecycle
	Exists(ctx context.Context, id string) (bool, error)
	Running(ctx context.Context, id string) (bool, error)
	Create(ctx context.Context, id string, opts CreateOptions) error
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Delete(ctx context.Context, id string) error
	Status(ctx context.Context, id string) (Status, error)
	List(ctx context.Context) ([]Status, error)

	// LabRef sidecar — written on Create, read by commands that need lab metadata.
	WriteLabRef(ctx context.Context, id string, ref config.LabRef) error
	ReadLabRef(ctx context.Context, id string) (config.LabRef, bool, error)

	// File transfer
	// Copy copies a local file into the lab at the given destination path.
	Copy(ctx context.Context, id, srcHost, dstLab string) error

	// Execution
	Shell(ctx context.Context, id, workdir string) error
	// ShellExec opens an interactive session in the lab and executes cmd
	// instead of the default shell (e.g. "tmux attach-session -t <name>").
	ShellExec(ctx context.Context, id, workdir, cmd string) error
	InteractiveExec(ctx context.Context, id string, req InteractiveExecRequest) error
	Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error)
}

// CreateOptions carries lab creation parameters shared by drivers.
type CreateOptions struct {
	Lab  string // lab name (e.g. "mon-lab")
	Orch string // orchestrator name (e.g. "claude-code")

	RepoDir       string // host repo root used to populate or mount /lab
	GitDir        string // host bare git remotes dir mounted at /lab/git when the driver supports it
	RecordingsDir string // host recordings dir mounted at /lab/recordings when the driver supports it

	TemplatePath string // driver template path when the driver needs one

	Labels map[string]string // labels of the lab's resources when the driver supports them
}

// ExecRequest describes a command to run inside a lab.
type ExecRequest struct {
	Workdir string
	Argv    []string
	// Env reaches the command on Docker, but not in a Lima guest: limactl does not
	// forward it by default. A command that needs a variable on every driver takes it in Argv,
	// with env NAME=value, as the phase scripts do.
	Env map[string]string
	// Inspect marks an explicitly read-only execution. Dry-run drivers forward
	// inspection requests while continuing to suppress normal executions.
	Inspect bool
	// ReadOnly marks a command that only looks at the lab: the driver changes nothing
	// in the guest to prepare it, and the command fails while the guest still boots.
	ReadOnly bool
	Stdin    io.Reader  // if nil, empty
	Stdout   io.Writer  // if nil, discarded
	Stderr   io.Writer  // if nil, discarded
	Events   event.Sink // optional; receives parsed LAB_AGENT_EVENT lines
}

// InteractiveExecRequest describes a command to run in the lab with
// stdin/stdout/stderr attached to the user's terminal.
type InteractiveExecRequest struct {
	Workdir string
	Argv    []string
	Env     map[string]string // does not reach a Lima guest, as in ExecRequest
}

// ExecResult is returned by Exec.
type ExecResult struct {
	ExitCode int
	Duration time.Duration
}

// Status describes the current state of a lab runtime.
type Status struct {
	Name    string
	State   string // "running" | "stopped" | "absent" | "unknown", or another state under the name Docker or Lima gives it, such as "paused" or "broken"
	Driver  string
	Created time.Time
	Extra   map[string]string // driver-specific metadata (e.g. session_id, ip)
}

// Guest kinds name the environment type a driver provides. Phase scripts
// receive it as TAXIWAY_GUEST_KIND and use each tool's official method for that
// type, for example a detached supervisor in a container and a service unit in
// a VM.
const (
	GuestKindContainer = "container"
	GuestKindVM        = "vm"
)

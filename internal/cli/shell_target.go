package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

type shellTarget struct {
	Workdir       string
	Command       string
	SessionName   string
	RequiresTmux  bool
	AttachCommand string
}

func resolveShellTarget(ctx context.Context, state *RootState, ref config.LabRef) (shellTarget, error) {
	orchName := ref.Orch
	if orchName == "" {
		orchName = ref.Lab
	}

	manifest, err := config.LoadOrchManifest(state.RepoDir, orchName)
	if err != nil {
		return shellTarget{}, fmt.Errorf("shell: loading manifest for %s: %w", orchName, err)
	}

	if manifest != nil && manifest.Shell != nil && len(manifest.Shell.Command) > 0 {
		quoted := make([]string, len(manifest.Shell.Command))
		for i, tok := range manifest.Shell.Command {
			quoted[i] = shellQuote(tok)
		}
		cmd := strings.Join(quoted, " ")
		return shellTarget{
			Workdir:       LabRepoRoot,
			Command:       "exec " + cmd,
			AttachCommand: strings.Join(manifest.Shell.Command, " "),
		}, nil
	}

	if err := ensureTmuxSession(ctx, state, ref, orchName); err != nil {
		return shellTarget{}, err
	}

	attach := "tmux attach-session -t " + orchName
	resize := fmt.Sprintf(
		"if size=$(stty size 2>/dev/null); then set -- $size; if [ $# -eq 2 ]; then tmux resize-window -t %s -y \"$1\" -x \"$2\" 2>/dev/null || true; tmux list-sessions -F '#{session_name}' 2>/dev/null | while IFS= read -r record_session; do case \"$record_session\" in taxiway-record-*) tmux resize-window -t \"$record_session\" -y \"$1\" -x \"$2\" 2>/dev/null || true ;; esac; done; fi; fi",
		orchName,
	)
	drain := fmt.Sprintf(
		"dd if=/dev/tty of=/dev/null bs=64 count=1 iflag=nonblock 2>/dev/null; %s; exec %s",
		resize, attach,
	)
	return shellTarget{
		Workdir:       LabRepoRoot,
		Command:       drain,
		SessionName:   orchName,
		RequiresTmux:  true,
		AttachCommand: attach,
	}, nil
}

// ensureLabRunning fails when the lab is stopped, naming startCommand, or when its
// container or VM is gone: only a forced up then sets up a new one.
func ensureLabRunning(ctx context.Context, d driver.Driver, ref config.LabRef, state *RootState, startCommand string) error {
	status, err := d.Status(ctx, idName(ref.Lab))
	if err != nil {
		return fmt.Errorf("check lab state: %w", err)
	}
	switch status.State {
	case "running":
		return nil
	case "absent":
		first := ""
		if ref.Workspace != nil && ref.Workspace.Repo != "" {
			// This up updates the repository on the host from its source.
			first = fmt.Sprintf("first fetch the work that was pushed only to its local repository, %s, because the next command may replace it; then ",
				hostWorkspaceBareRepoPath(config.StateDir(state.Flags.StateDir, state.RepoDir), ref))
		}
		return fmt.Errorf("the container or VM of lab %q no longer exists; %screate it again with: %s", ref.Lab, first, resumeFromBeginningCommand(ref))
	default:
		return fmt.Errorf("lab %q is not running; start it with: %s", ref.Lab, startCommand)
	}
}

func ensureTmuxSession(ctx context.Context, state *RootState, ref config.LabRef, session string) error {
	id := idName(ref.Lab)
	d, err := driverForRef(state, ref)
	if err != nil {
		return err
	}
	res, err := d.Exec(ctx, id, driver.ExecRequest{
		Argv: []string{"tmux", "has-session", "-t", session},
	})
	if err != nil || res.ExitCode != 0 {
		// The command fails in the same way when the lab itself is stopped.
		if err := ensureLabRunning(ctx, d, ref, state, "taxiway up "+ref.Lab); err != nil {
			return err
		}
		if err != nil {
			return fmt.Errorf("check shell session of lab %q: %w", ref.Lab, err)
		}
		return fmt.Errorf(
			"lab %q shell session %q is not running\n\nThe tmux session may have been closed, for example after exiting the agent or pressing Ctrl-C, or the last start failed.\n\nEnter the lab without it:\ttaxiway shell %s --no-session\nDiagnose with:\ttaxiway doctor %s\nStart it again, once the cause of a failed start is fixed:\ttaxiway up %s --from start --force\nFinish a preparation that never ended:\ttaxiway up %s",
			ref.Lab, session, ref.Lab, ref.Lab, ref.Lab, ref.Lab,
		)
	}
	return nil
}

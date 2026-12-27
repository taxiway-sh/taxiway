package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/discover"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

const defaultOrchType = "claude-code"

// addTypeFlag registers --type / -t on cmd.
// It reads available orchestrators from the filesystem to build the usage string.
// If the list cannot be determined, it uses static help text.
func addTypeFlag(cmd *cobra.Command, state *RootState, p *string) {
	usage := buildTypeFlagUsage(state.RepoDir)
	cmd.Flags().StringVarP(p, "type", "t", defaultOrchType, usage)
	_ = cmd.RegisterFlagCompletionFunc("type", completeOrchestrators(state))
}

// buildTypeFlagUsage constructs the --type flag usage string.
// It discovers orchestrators from repoDir; on error, returns static help text.
func buildTypeFlagUsage(repoDir string) string {
	if repoDir == "" {
		return "orchestrator type (e.g. claude-code, codex, gastown, gascity)"
	}
	names, err := discover.Orchestrators(repoDir)
	if err != nil || len(names) == 0 {
		return "orchestrator type (e.g. claude-code, codex, gastown, gascity)"
	}
	return fmt.Sprintf("orchestrator type; available: %s", strings.Join(names, ", "))
}

// makeLabRef validates lab name and orch type, then returns a LabRef.
func makeLabRef(lab, orchType string) (config.LabRef, error) {
	if err := config.ValidateLabName(lab); err != nil {
		return config.LabRef{}, err
	}
	if err := config.ValidateOrchName(orchType); err != nil {
		return config.LabRef{}, fmt.Errorf("invalid --type value: %w", err)
	}
	return config.LabRef{Lab: lab, Orch: orchType}, nil
}

// keepSavedLab replaces ref with what is saved for its lab, if anything, and
// refuses another explicit driver or type. Another driver is accepted for a lab
// whose creation left nothing. LAB_DRIVER is only a default for new labs.
func keepSavedLab(ctx context.Context, state *RootState, ref *config.LabRef, typeExplicit bool, errOut io.Writer) error {
	saved, ok, err := state.Driver.ReadLabRef(ctx, idName(ref.Lab))
	if err != nil {
		return fmt.Errorf("read lab ref for %s: %w", ref.Lab, err)
	}
	if !ok {
		return nil
	}
	if saved.Driver == "" {
		return fmt.Errorf("lab %q is missing driver in ref.json", ref.Lab)
	}
	requested := state.Flags.DriverName
	if requested != "" && requested != saved.Driver && neverCreated(ctx, state, saved) {
		saved.Driver = requested
	}
	if requested != "" && requested != saved.Driver {
		fmt.Fprintf(errOut,
			"⚠  Lab %q already exists with --driver=%s\n"+
				"   Omit --driver to re-use it, or create another lab: taxiway up <new-lab> --driver %s\n"+
				"   "+labDeletionWarning+"\n",
			ref.Lab, saved.Driver, requested, ref.Lab,
		)
		return fmt.Errorf("lab %q already exists with driver %q (requested %q)", ref.Lab, saved.Driver, requested)
	}
	if saved.Orch == "" {
		saved.Orch = ref.Orch
	} else if typeExplicit && saved.Orch != ref.Orch {
		return refuseOtherType(errOut, ref.Lab, saved.Orch, ref.Orch)
	}
	saved.Lab = ref.Lab
	*ref = saved
	return nil
}

// neverCreated reports whether the create phase of a saved lab never ended well
// and left no container or VM. When in doubt, it says no.
func neverCreated(ctx context.Context, state *RootState, saved config.LabRef) bool {
	id := idName(saved.Lab)
	// The first create phase that ends well makes this directory. A phase that
	// must run again only loses its file in it.
	if _, err := os.Stat(phases.Dir(config.StateDir(state.Flags.StateDir, state.RepoDir), id)); !os.IsNotExist(err) {
		return false
	}
	d, err := driverForRef(state, saved)
	if err != nil {
		return false
	}
	exists, err := d.Exists(ctx, id)
	return err == nil && !exists
}

// refuseOtherType says how to go on when a lab was made with another type.
func refuseOtherType(errOut io.Writer, lab, saved, requested string) error {
	fmt.Fprintf(errOut,
		"⚠  Lab %q already exists with --type=%s\n"+
			"   For another type, create another lab; this one stays as it is: taxiway up <new-lab> --type <type>\n"+
			"   If its container or VM is still there, omit --type to re-use it.\n"+
			"   "+labDeletionWarning+"\n",
		lab, saved, lab,
	)
	return fmt.Errorf("lab %q already exists with orchestrator type %q (requested %q)", lab, saved, requested)
}

// loadLabRef reads the required LabRef sidecar for id.
func loadLabRef(ctx context.Context, state *RootState, id string) (config.LabRef, error) {
	ref, ok, err := state.Driver.ReadLabRef(ctx, id)
	if err != nil {
		return config.LabRef{}, fmt.Errorf("read lab ref for %s: %w", id, err)
	}
	if ok {
		if ref.Driver == "" {
			return config.LabRef{}, fmt.Errorf("lab %q is missing driver in ref.json", ref.Lab)
		}
		return ref, nil
	}
	lab, nameErr := config.LabNameFromID(id)
	if nameErr != nil {
		return config.LabRef{}, nameErr
	}
	exists, err := state.Driver.Exists(ctx, id)
	if err != nil {
		return config.LabRef{}, fmt.Errorf("check lab %s: %w", lab, err)
	}
	if !exists {
		return config.LabRef{}, fmt.Errorf("lab %q does not exist", lab)
	}
	return config.LabRef{}, fmt.Errorf("lab %q is missing ref.json", lab)
}

// validateLabArg validates a lab name (format only, no file check).
func validateLabArg(lab string) error {
	return config.ValidateLabName(lab)
}

func labNameHelpText() string {
	return fmt.Sprintf("Lab names must be %d characters or fewer and contain only letters, numbers, dashes, or underscores.", config.MaxLabNameLength)
}

// completeActiveLabs returns a completion function for active lab names.
func completeActiveLabs(state *RootState) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) != 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
		labs, err := discover.ActiveLabs(stateDir)
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		names := make([]string, len(labs))
		for i, l := range labs {
			names[i] = l.Lab
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}

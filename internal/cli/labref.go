package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/discover"
	"github.com/taxiway-sh/taxiway/internal/driver"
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

// labRefToCreate returns the ref of the lab that a command creates or reuses.
// An existing lab keeps the name in its ref.json; a new one must have a name
// that no other lab, container or gateway already uses.
func labRefToCreate(ctx context.Context, state *RootState, lab, orchType string) (config.LabRef, error) {
	ref, err := makeLabRef(lab, orchType)
	if err != nil {
		return config.LabRef{}, err
	}
	id := idName(lab)
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	existing, ok, err := state.Driver.ReadLabRef(ctx, id)
	if err != nil {
		return config.LabRef{}, fmt.Errorf("read lab ref for %s: %w", id, err)
	}
	if ok {
		if err := checkRefNamesLab(existing, id); err != nil {
			return config.LabRef{}, err
		}
		if existing.Lab != "" {
			ref.Lab = nameAtCreation(ctx, state, existing)
		}
		return ref, nil
	}
	if err := config.ValidateNewLabName(lab); err != nil {
		return config.LabRef{}, err
	}
	for _, other := range existingLabNames(stateDir) {
		if other != lab && labLiteLLMSlug(other) == labLiteLLMSlug(lab) {
			return config.LabRef{}, fmt.Errorf("lab %q cannot be created: lab %q would share its gateway, because names that differ only by case, or by a dash instead of an underscore, give the same one; choose another name", lab, other)
		}
	}
	return ref, nil
}

// reuseSavedLab gives ref the driver and orchestrator type saved for its lab, if
// any, and returns the saved reference. It refuses another explicit driver or
// type.
func reuseSavedLab(ctx context.Context, state *RootState, ref *config.LabRef, typeExplicit bool, errOut io.Writer) (config.LabRef, bool, error) {
	saved, ok, err := state.Driver.ReadLabRef(ctx, idName(ref.Lab))
	if err != nil {
		return config.LabRef{}, false, fmt.Errorf("read lab ref for %s: %w", ref.Lab, err)
	}
	if !ok {
		return config.LabRef{}, false, nil
	}
	if saved.Driver == "" {
		return config.LabRef{}, false, fmt.Errorf("lab %q is missing driver in ref.json", ref.Lab)
	}
	// LAB_DRIVER is only a default: the driver of the lab wins over it.
	if requested := state.Flags.DriverName; requested != "" && requested != saved.Driver {
		fmt.Fprintf(errOut,
			"⚠  Lab %q already exists with --driver=%s\n   Omit --driver to re-use the existing lab, or run: taxiway rm %s first.\n",
			ref.Lab, saved.Driver, ref.Lab,
		)
		return config.LabRef{}, false, fmt.Errorf(
			"lab %q already exists with driver %q (requested %q)",
			ref.Lab, saved.Driver, requested,
		)
	}
	ref.Driver = saved.Driver
	if saved.Orch != "" && !typeExplicit {
		ref.Orch = saved.Orch
	} else if saved.Orch != "" && saved.Orch != ref.Orch {
		fmt.Fprintf(errOut,
			"⚠  Lab %q already exists with --type=%s\n   Omit --type to re-use the existing lab, or run: taxiway rm %s first.\n",
			ref.Lab, saved.Orch, ref.Lab,
		)
		return config.LabRef{}, false, fmt.Errorf(
			"lab %q already exists with orchestrator type %q (requested %q)",
			ref.Lab, saved.Orch, ref.Orch,
		)
	}
	return saved, true, nil
}

// nameAtCreation returns the name whose directories the lab mounts. "up
// taxiway-demo" used to rename the lab "demo" in its ref.json, and the reverse,
// while the lab kept the directories of its creation. The recorded name stays
// when the lab does not exist or does not answer.
func nameAtCreation(ctx context.Context, state *RootState, ref config.LabRef) string {
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	short := config.LabDirOf(ref.Lab)
	if ref.Lab == short {
		// Only a lab that was also used by its prefixed name has this directory.
		if _, err := os.Stat(filepath.Join(stateDir, config.DefaultPrefix+short)); err != nil {
			return ref.Lab
		}
	}
	var d driver.Driver
	var err error
	if state.Driver == nil { // commands that need no driver
		d, err = newDriverByName(ref.Driver, stateDir)
	} else {
		d, err = driverForRef(state, ref)
	}
	if err != nil {
		return ref.Lab
	}
	dir, err := d.RecordingsDir(ctx, idName(ref.Lab))
	if err != nil {
		return ref.Lab
	}
	mounted := filepath.Base(filepath.Dir(dir))
	if mounted != short && mounted != config.DefaultPrefix+short {
		return ref.Lab
	}
	return mounted
}

// saveRestoredName writes the name that labRefToCreate gave back to a lab, so that
// the commands that read ref.json, such as rm, use the same one.
func saveRestoredName(ctx context.Context, state *RootState, lab string) error {
	id := idName(lab)
	stored, ok, err := state.Driver.ReadLabRef(ctx, id)
	if err != nil || !ok || stored.Lab == "" || stored.Lab == lab {
		return err
	}
	stored.Lab = lab
	if err := state.Driver.WriteLabRef(ctx, id, stored); err != nil {
		return fmt.Errorf("save the name of lab %q: %w", lab, err)
	}
	return nil
}

// existingLabNames returns every lab of the state directory. A lab whose ref.json
// is lost or damaged is known by its directory.
func existingLabNames(stateDir string) []string {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || config.LabDirOf(name) != name {
			continue
		}
		ref, ok, err := config.ReadLabRef(stateDir, name)
		if err == nil && ok && ref.Lab != "" {
			names = append(names, ref.Lab)
			if ref.Lab != name {
				// A renamed lab can still have the gateway of its first name.
				names = append(names, name)
			}
			continue
		}
		if _, statErr := os.Stat(config.CreatedAtPath(stateDir, name)); err != nil || statErr == nil {
			names = append(names, name)
		}
	}
	return names
}

// readableLabRefs returns the labs that have a valid ref.json. A damaged lab must
// not block the commands on the others.
func readableLabRefs(stateDir string) []config.LabRef {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return nil
	}
	var refs []config.LabRef
	for _, entry := range entries {
		if !entry.IsDir() || config.LabDirOf(entry.Name()) != entry.Name() {
			continue
		}
		if ref, ok, err := config.ReadLabRef(stateDir, entry.Name()); err == nil && ok && ref.Lab != "" {
			refs = append(refs, ref)
		}
	}
	return refs
}

// checkRefNamesLab refuses a ref.json that belongs to another lab. On a disk
// that ignores case, "mylab" finds the state of "MyLab", while the containers
// of the two names are different.
func checkRefNamesLab(ref config.LabRef, id string) error {
	if ref.Lab == "" || idName(ref.Lab) == id {
		return nil
	}
	return fmt.Errorf("lab %q does not exist; its state directory belongs to lab %q: use that name", config.LabDirOf(id), ref.Lab)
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
		if err := checkRefNamesLab(ref, id); err != nil {
			return config.LabRef{}, err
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
	return fmt.Sprintf("Lab names must be %d characters or fewer and contain only letters, numbers, dashes, or underscores.\nA new name starts and ends with a letter or a number, has no two dashes or underscores in a row, and differs from existing names by more than case or a dash instead of an underscore.", config.MaxLabNameLength)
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

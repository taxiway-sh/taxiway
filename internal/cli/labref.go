package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/discover"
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
			ref.Lab = nameAtCreation(stateDir, existing.Lab)
		}
		return ref, nil
	}
	if err := config.ValidateNewLabName(lab); err != nil {
		return config.LabRef{}, err
	}
	for _, other := range existingLabNames(stateDir) {
		if other != lab && labLiteLLMSlug(other) == labLiteLLMSlug(lab) {
			return config.LabRef{}, fmt.Errorf("lab %q cannot be created: lab %q would share its gateway, because names that differ only by case, dashes or underscores give the same one; choose another name", lab, other)
		}
	}
	return ref, nil
}

// nameAtCreation returns the name whose directories the lab mounts. "up
// taxiway-demo" used to rename the lab "demo" in its ref.json, while its
// container kept the directories of "demo". "up" creates empty directories under
// either name, so only the one that alone holds files tells; otherwise the
// recorded name stays.
func nameAtCreation(stateDir, recorded string) string {
	short := config.LabDirOf(recorded)
	if hasLabFiles(stateDir, short) && !hasLabFiles(stateDir, recorded) {
		return short
	}
	return recorded
}

// hasLabFiles reports whether a lab's repository or recordings are kept under name.
func hasLabFiles(stateDir, name string) bool {
	for _, dir := range []string{"git", "recordings"} {
		if entries, err := os.ReadDir(filepath.Join(stateDir, name, dir)); err == nil && len(entries) > 0 {
			return true
		}
	}
	return false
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
	return fmt.Sprintf("Lab names must be %d characters or fewer and contain only letters, numbers, dashes, or underscores.\nA new name starts and ends with a letter or a number, has no two dashes or underscores in a row, and differs from existing names by more than case, dashes or underscores.", config.MaxLabNameLength)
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

package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

var (
	stopLabLiteLLMSidecarForRm    = stopLabLiteLLMSidecar
	removeLabLiteLLMSidecarForRm  = removeLabLiteLLMSidecar
	removeLabLangfuseProjectForRm = removeLabLangfuseProject
)

// newCreateCmd creates and starts the lab for a lab.
func newCreateCmd(state *RootState) *cobra.Command {
	var orchType string
	cmd := &cobra.Command{
		Use:               "create <lab> [--type <orch>]",
		Short:             "Create the lab",
		Long:              "Create the lab.\n\n" + labNameHelpText() + "\n\nPass --type <orch> to choose the orchestrator type. If omitted, --type defaults to claude-code.",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ref, err := labRefToCreate(context.Background(), state, a[0], orchType)
			if err != nil {
				return err
			}
			ctx := context.Background()
			if state.Flags.DryRun {
				if ref.Driver == "" {
					ref.Driver = state.Driver.Name()
				}
				plan := newDryRunPlan(cmd.OutOrStdout(), "phase", string(phases.PhaseCreate), ref.Lab)
				if err := planCreate(state, ref, plan); err != nil {
					return err
				}
				plan.Finish()
				return nil
			}
			if err := saveRestoredName(ctx, state, ref.Lab); err != nil {
				return err
			}
			if err := labUp(ctx, state, ref, os.Stderr); err != nil {
				return err
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			return markPhase(state, stateDir, idName(ref.Lab), phases.PhaseCreate)
		},
	}
	addTypeFlag(cmd, state, &orchType)
	addDryRunFlag(cmd, state)
	return cmd
}

// newListCmd: taxiway list [lab]
func newListCmd(state *RootState) *cobra.Command {
	return &cobra.Command{
		Use:               "list [lab]",
		Aliases:           []string{"ls"},
		Short:             "List labs (or show one lab if <lab> is provided)",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			if len(args) == 0 {
				return printList(ctx, state, cmd.OutOrStdout())
			}
			if err := validateLabArg(args[0]); err != nil {
				return err
			}
			return printList(ctx, state, cmd.OutOrStdout(), args[0])
		},
	}
}

// labDeletionScope says what goes with a lab. rm and destroy print it.
const labDeletionScope = "This deletes the workspace with its unpushed work, the work pushed to the lab's local repository, the host's copy of the source, the recordings, and the lab's Langfuse project."

// warnKeptFullNameDirs names what is left under the lab's full name: Taxiway
// deletes there only the files that it listed.
func warnKeptFullNameDirs(w io.Writer, stateDir, id string, ref config.LabRef) {
	key := config.LabDirOf(id)
	names := []string{config.DefaultPrefix + key}
	if ref.Lab != key && ref.Lab != names[0] && config.LabDirOf(ref.Lab) == key {
		names = append(names, ref.Lab)
	}
	for _, name := range names {
		dir := filepath.Join(stateDir, name)
		if _, err := os.Lstat(dir); err == nil {
			fmt.Fprintf(w, "Warning: %s is kept: Taxiway deletes there only the files of the lab that it found when the command started. The lab's local repository and recordings may still be in it.\n", dir)
		}
	}
}

// newRmCmd: taxiway rm <lab> — delete lab runtime state + clear phase markers
func newRmCmd(state *RootState) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:               "rm <lab>",
		Short:             "Delete a lab",
		Long:              "Delete a lab.\n\n" + labDeletionScope,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(args[0])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			lab := args[0]
			id := idName(lab)
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			hasFork := ref.Workspace != nil && ref.Workspace.Fork != "" && isGitHubURL(ref.Workspace.Fork)
			if hasFork {
				forkName := repoBasename(ref.Workspace.Fork)
				fmt.Fprintf(cmd.OutOrStdout(), "Warning: lab %q has a workspace fork that must be deleted manually:\n  Repo: %s\n  URL:  %s\n\n", lab, forkName, ref.Workspace.Fork)
			}
			for _, other := range labsSharingGateway(state, ref) {
				fmt.Fprintf(cmd.OutOrStdout(), "Warning: labs %q and %q share one gateway, which is removed too.\n  To give %q its own again: taxiway gateway %s\n\n", lab, other, other, other)
			}
			if state.Flags.DryRun {
				plan := newDryRunPlan(cmd.OutOrStdout(), "operation", "rm", ref.Lab)
				if err := planRemove(state, ref, plan); err != nil {
					return err
				}
				plan.Finish()
				return nil
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			dirs, err := config.LabStateDirs(stateDir, id)
			if err != nil {
				return err
			}
			if !yes && !state.Flags.DryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\nDelete lab %q? [y/N] ", labDeletionScope, lab)
				scanner := bufio.NewScanner(os.Stdin)
				scanner.Scan()
				if strings.ToLower(strings.TrimSpace(scanner.Text())) != "y" {
					fmt.Fprintln(cmd.OutOrStdout(), "Aborted.")
					return nil
				}
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Deleting lab %q\n", lab)
			d, err := driverForRef(state, ref)
			if err != nil {
				return err
			}
			hasGateway := labGatewayStateExists(stateDir, ref)
			if hasGateway {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nStopping LiteLLM sidecar for lab %q\n", lab)
				if err := stopLabLiteLLMSidecarForRm(ctx, state, ref); err != nil {
					return err
				}
			}
			// The gateway's files may be gone while the traces are still there: say so.
			if hasGateway || fileExists(observabilityEnvPath(state)) {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nRemoving Langfuse project for lab %q\n", lab)
				if err := removeLabLangfuseProjectForRm(state, stateDir, ref); err != nil {
					return err
				}
			}
			if hasGateway {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nRemoving LiteLLM sidecar state for lab %q\n", lab)
				if err := removeLabLiteLLMSidecarForRm(ctx, state, ref); err != nil {
					return err
				}
				fmt.Fprintln(cmd.ErrOrStderr())
			}
			if err := d.Delete(ctx, id, dirs); err != nil {
				return err
			}
			warnKeptFullNameDirs(cmd.ErrOrStderr(), stateDir, id, ref)
			remindManualWorkspaceForkCleanup(cmd.ErrOrStderr(), ref)
			if !state.Flags.DryRun {
				if err := phases.ClearAll(stateDir, id); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation prompt")
	addDryRunFlag(cmd, state)
	return cmd
}

// labsSharingGateway returns the other labs whose gateway is also that of ref.
// Names such as my-lab and my_lab give the same one; new labs cannot have it.
func labsSharingGateway(state *RootState, ref config.LabRef) []string {
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	if !labGatewayStateExists(stateDir, ref) {
		return nil
	}
	runtime := state.proxyRuntime()
	project := labLiteLLMComposeProject(runtime.Context, runtime.ContextID, ref.Lab)
	var labs []string
	for _, other := range readableLabRefs(stateDir) {
		if idName(other.Lab) != idName(ref.Lab) && labGatewayStateExists(stateDir, other) &&
			labLiteLLMComposeProject(runtime.Context, runtime.ContextID, other.Lab) == project {
			labs = append(labs, other.Lab)
		}
	}
	return labs
}

func labGatewayStateExists(stateDir string, ref config.LabRef) bool {
	if phases.Done(stateDir, idName(ref.Lab), phases.PhaseGateway) {
		return true
	}
	_, err := os.Stat(labGatewayDir(stateDir, ref))
	return err == nil
}

// newStartCmd: taxiway start <lab>
func newStartCmd(state *RootState) *cobra.Command {
	var force bool
	var setValues, clearSet []string
	cmd := &cobra.Command{
		Use:               "start <lab>",
		Short:             "Start lab runtime sessions",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if _, err := applySettingsFromFlags(ctx, state, id, &ref, setValues, clearSet); err != nil {
				return err
			}
			if ref.Orch == "" {
				return fmt.Errorf("lab %q has no orchestrator type; re-create with: taxiway up %s --type <orch>", a[0], a[0])
			}
			if state.Flags.DryRun {
				return planSinglePhase(ctx, cmd, state, ref, phases.PhaseStart)
			}
			script, err := config.StartScript(state.RepoDir, ref.Orch)
			if err != nil {
				return err
			}
			env, err := buildBaseEnv(state.RepoDir, ref)
			if err != nil {
				return err
			}
			if force {
				env["TAXIWAY_FORCE"] = "true"
			}
			if err := preparePortForward(ctx, state, ref, env); err != nil {
				return err
			}
			if err := prepareOrchestratorProfileRuntime(state, ref, env, false); err != nil {
				return err
			}
			if err := execScriptWithRef(ctx, state, ref, script, env); err != nil {
				return err
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			return markPhase(state, stateDir, id, phases.PhaseStart)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "reinitialize even if already initialized")
	addSetFlags(cmd, &setValues, &clearSet)
	addDryRunFlag(cmd, state)
	return cmd
}

func newGatewayCmd(state *RootState) *cobra.Command {
	var setValues, clearSet []string
	cmd := &cobra.Command{
		Use:               "gateway <lab>",
		Short:             "Reconcile lab gateway access",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if _, err := applySettingsFromFlags(ctx, state, id, &ref, setValues, clearSet); err != nil {
				return err
			}
			if state.Flags.DryRun {
				return planSinglePhase(ctx, cmd, state, ref, phases.PhaseGateway)
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			if err := reconcileGateway(ctx, state, ref); err != nil {
				return err
			}
			return markPhase(state, stateDir, id, phases.PhaseGateway)
		},
	}
	addSetFlags(cmd, &setValues, &clearSet)
	addDryRunFlag(cmd, state)
	return cmd
}

// newWorkspaceCmd: taxiway workspace <lab>
func newWorkspaceCmd(state *RootState) *cobra.Command {
	var repo, repoRef, repoPath string
	var setValues, clearSet []string
	cmd := &cobra.Command{
		Use:               "workspace <lab>",
		Short:             "Prepare the lab workspace",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			pending := ref
			if repo != "" {
				pending.Workspace = &config.Workspace{Repo: repo, Ref: repoRef, Path: repoPath}
			}
			if !state.Flags.DryRun && workspaceConfigured(pending) {
				if err := validateWorkspaceCloneWorkingDirectory(state, pending); err != nil {
					return err
				}
			}
			if _, err := applySettingsFromFlags(ctx, state, id, &ref, setValues, clearSet); err != nil {
				return err
			}
			if err := applyWorkspaceFlags(ctx, state, id, &ref, repo, repoRef, repoPath); err != nil {
				return err
			}
			if state.Flags.DryRun {
				return planSinglePhase(ctx, cmd, state, ref, phases.PhaseWorkspace)
			}
			if !workspaceConfigured(ref) {
				fmt.Fprintln(cmd.OutOrStdout(), "No repo configured for this lab — skipping workspace phase")
				return nil
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			if err := runPhase(ctx, state, ref, phases.PhaseWorkspace); err != nil {
				return err
			}
			return markPhase(state, stateDir, id, phases.PhaseWorkspace)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "git URL of the workspace repository")
	cmd.Flags().StringVar(&repoRef, "repo-ref", "", "branch, tag, or SHA to check out")
	cmd.Flags().StringVar(&repoPath, "repo-path", "", "subdirectory inside the workspace repository to use as cwd")
	addSetFlags(cmd, &setValues, &clearSet)
	addDryRunFlag(cmd, state)
	return cmd
}

func applyWorkspaceFlags(ctx context.Context, state *RootState, id string, ref *config.LabRef, repo, repoRef, repoPath string) error {
	if repo == "" {
		return nil
	}
	if err := validateRepoURL(repo); err != nil {
		return err
	}
	if ref.Workspace != nil && ref.Workspace.Repo != "" && ref.Workspace.Repo != repo {
		return fmt.Errorf(
			"refusing to switch workspace repo for lab %q: existing=%q requested=%q\n"+
				"  To change repos, run: taxiway rm %s && taxiway workspace %s --repo %s",
			ref.Lab, ref.Workspace.Repo, repo, ref.Lab, ref.Lab, repo,
		)
	}
	ref.Workspace = &config.Workspace{
		Repo: repo,
		Ref:  repoRef,
		Path: repoPath,
	}
	if err := state.Driver.WriteLabRef(ctx, id, *ref); err != nil {
		return fmt.Errorf("persisting workspace config: %w", err)
	}
	return nil
}

// newInstallCmd: taxiway install <lab>
func newInstallCmd(state *RootState) *cobra.Command {
	var setValues, clearSet []string
	cmd := &cobra.Command{
		Use:               "install <lab>",
		Short:             "Install the lab orchestrator and agents",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if _, err := applySettingsFromFlags(ctx, state, id, &ref, setValues, clearSet); err != nil {
				return err
			}
			if ref.Orch == "" {
				return fmt.Errorf("lab %q has no orchestrator type; re-create with: taxiway up %s --type <orch>", a[0], a[0])
			}
			if state.Flags.DryRun {
				return planSinglePhase(ctx, cmd, state, ref, phases.PhaseInstall)
			}
			if err := runPhase(ctx, state, ref, phases.PhaseInstall); err != nil {
				return err
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			return markPhase(state, stateDir, id, phases.PhaseInstall)
		},
	}
	addSetFlags(cmd, &setValues, &clearSet)
	addDryRunFlag(cmd, state)
	return cmd
}

// newVerifyCmd: taxiway verify <lab>
func newVerifyCmd(state *RootState) *cobra.Command {
	var setValues, clearSet []string
	cmd := &cobra.Command{
		Use:               "verify <lab>",
		Short:             "Verify the lab orchestrator and agents",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if _, err := applySettingsFromFlags(ctx, state, id, &ref, setValues, clearSet); err != nil {
				return err
			}
			if ref.Orch == "" {
				return fmt.Errorf("lab %q has no orchestrator type", a[0])
			}
			if state.Flags.DryRun {
				return planSinglePhase(ctx, cmd, state, ref, phases.PhaseVerify)
			}
			env, err := buildBaseEnv(state.RepoDir, ref)
			if err != nil {
				return err
			}
			script, err := config.VerifyScript(state.RepoDir, ref.Orch)
			if err != nil {
				return err
			}
			if err := execScriptWithRef(ctx, state, ref, script, env); err != nil {
				return err
			}
			if err := runAgentScripts(ctx, state, ref, "verify.sh", env); err != nil {
				return err
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			return markPhase(state, stateDir, id, phases.PhaseVerify)
		},
	}
	addSetFlags(cmd, &setValues, &clearSet)
	addDryRunFlag(cmd, state)
	return cmd
}

// newBootstrapCmd: taxiway bootstrap <lab>
func newBootstrapCmd(state *RootState) *cobra.Command {
	cmd := &cobra.Command{
		Use:               "bootstrap <lab>",
		Short:             "Install system dependencies in the lab",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			// Same environment as the bootstrap phase of `taxiway up`, including
			// the driver's guest kind.
			env, err := buildBaseEnv(state.RepoDir, ref)
			if err != nil {
				return err
			}
			if state.Flags.DryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "Dry-run for phase %q on lab %q\n", phases.PhaseBootstrap, ref.Lab)
			}
			if err := execPlannableScriptToWithRef(ctx, state, ref, config.BootstrapScript(state.RepoDir), cmd.OutOrStdout(), cmd.ErrOrStderr(), env); err != nil {
				return err
			}
			if state.Flags.DryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "\nNo changes were made.")
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			return markPhase(state, stateDir, id, phases.PhaseBootstrap)
		},
	}
	addDryRunFlag(cmd, state)
	return cmd
}

// newDoctorCmd: taxiway doctor <lab>
func newDoctorCmd(state *RootState) *cobra.Command {
	var fix bool
	var setValues, clearSet []string
	cmd := &cobra.Command{
		Use:               "doctor <lab>",
		Short:             "Diagnose the lab environment",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if _, err := applySettingsFromFlags(ctx, state, id, &ref, setValues, clearSet); err != nil {
				return err
			}
			return runDoctor(ctx, state, ref, fix)
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "attempt doctor fixes when supported")
	addSetFlags(cmd, &setValues, &clearSet)
	return cmd
}

const resetScope = "delete everything in /lab/work, uncommitted and unpushed work included, except its .gitkeep and .taxiway-* files, and clear phase markers."

// newResetCmd: taxiway reset <lab>
func newResetCmd(state *RootState) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:               "reset <lab>",
		Short:             "Delete the lab's workspace and clear phase markers",
		Long:              "Reset the lab: " + resetScope + "\n\nThe lab itself, its local repository and its recordings are kept. Run taxiway up to prepare the workspace and start the agent again.",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(cmd *cobra.Command, a []string) error {
			if a[0] == "help" {
				return cmd.Help()
			}
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			if !state.Flags.DryRun && !yes {
				return fmt.Errorf("reset requires --yes: it will %s Interactive confirmation is not supported", resetScope)
			}
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			// The adapter stops its own services; reset.sh only clears the workspace.
			stopScript, hasStop := config.StopScript(state.RepoDir, ref.Orch)
			if state.Flags.DryRun {
				plan := newDryRunPlan(cmd.OutOrStdout(), "operation", "reset", ref.Lab)
				if hasStop {
					if err := execPlannableScriptToWithRef(ctx, state, ref, stopScript, cmd.OutOrStdout(), cmd.ErrOrStderr(), nil); err != nil {
						return err
					}
				}
				if err := execPlannableScriptToWithRef(ctx, state, ref, config.ResetScript(state.RepoDir), cmd.OutOrStdout(), cmd.ErrOrStderr(), nil); err != nil {
					return err
				}
				plan.Step("reset", "Clearing lifecycle phase markers")
				plan.Finish()
				return nil
			}
			if hasStop {
				if err := execScriptWithRef(ctx, state, ref, stopScript, nil); err != nil {
					return err
				}
			}
			if err := execScriptWithRef(ctx, state, ref, config.ResetScript(state.RepoDir), map[string]string{"LAB_RESET_YES": "1"}); err != nil {
				return err
			}
			return phases.ClearAll(stateDir, id)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation prompt")
	addDryRunFlag(cmd, state)
	return cmd
}

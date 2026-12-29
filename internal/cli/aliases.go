package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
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
		Short:             "Create the lab, or start an existing one with its gateway",
		Long:              "Create the lab, or start an existing one. A gateway that is already set up is started with it.\n\n" + labNameHelpText() + "\n\nPass --type <orch> to choose the orchestrator type. If omitted, --type defaults to claude-code.",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(_ *cobra.Command, a []string) error {
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ref, err := makeLabRef(a[0], orchType)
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
				if phases.Done(config.StateDir(state.Flags.StateDir, state.RepoDir), idName(ref.Lab), phases.PhaseGateway) {
					plan.Step("gateway", "Reconciling LiteLLM sidecar")
					plan.Step("gateway", "Reloading shared gateway proxy")
				}
				plan.Finish()
				return nil
			}
			if err := labUp(ctx, state, ref, os.Stderr); err != nil {
				return err
			}
			id := idName(ref.Lab)
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			if err := markPhase(state, stateDir, id, phases.PhaseCreate); err != nil {
				return err
			}
			if !phases.Done(stateDir, id, phases.PhaseGateway) {
				return nil
			}
			// `taxiway down` stopped the gateway with the lab.
			saved, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			return ensureLabLiteLLMSidecarForUp(ctx, state, saved, false)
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

// newRmCmd: taxiway rm <lab> — delete lab runtime state + clear phase markers
func newRmCmd(state *RootState) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:               "rm <lab>",
		Aliases:           []string{"remove", "delete"},
		Short:             "Delete a lab",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(_ *cobra.Command, args []string) error {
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
			if state.Flags.DryRun {
				plan := newDryRunPlan(cmd.OutOrStdout(), "operation", "rm", ref.Lab)
				if err := planRemove(state, ref, plan); err != nil {
					return err
				}
				plan.Finish()
				return nil
			}
			if !yes && !state.Flags.DryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "Delete lab %q? [y/N] ", lab)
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
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			if !state.Flags.DryRun && labGatewayStateExists(stateDir, ref) {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nStopping LiteLLM sidecar for lab %q\n", lab)
				if err := stopLabLiteLLMSidecarForRm(ctx, state, ref); err != nil {
					return err
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "\nRemoving Langfuse project for lab %q\n", lab)
				if err := removeLabLangfuseProjectForRm(state, stateDir, ref); err != nil {
					return err
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "\nRemoving LiteLLM sidecar state for lab %q\n", lab)
				if err := removeLabLiteLLMSidecarForRm(ctx, state, ref); err != nil {
					return err
				}
				fmt.Fprintln(cmd.ErrOrStderr())
			}
			if err := d.Delete(ctx, id); err != nil {
				return err
			}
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
		PreRunE: func(_ *cobra.Command, a []string) error {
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
			script, err := optionalPhaseScript(state.RepoDir, ref.Orch, "start.sh")
			if err != nil {
				return err
			}
			if script == "" {
				printNoPhaseScript(cmd.OutOrStdout(), phases.PhaseStart, ref.Orch, "start.sh")
				return nil
			}
			env, err := buildBaseEnv(state.RepoDir, ref)
			if err != nil {
				return err
			}
			if err := retiredModelError(state, ref); err != nil {
				return err
			}
			if force {
				env["TAXIWAY_FORCE"] = "true"
			}
			warnLabGatewayOutdatedForStart(ctx, os.Stderr, state, ref)
			if err := preparePortForward(ctx, state, ref, env); err != nil {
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
		Short:             "Reconcile lab gateway access; restarts a gateway whose configuration changed",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(_ *cobra.Command, a []string) error {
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
		PreRunE: func(_ *cobra.Command, a []string) error {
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
			// A refused repository must not leave the new settings saved.
			if err := checkWorkspaceRepo(ref.Lab, ref.Workspace, repo); err != nil {
				return err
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
			missing, err := missingPhaseScript(state.RepoDir, ref.Orch, phases.PhaseWorkspace)
			if err != nil {
				return err
			}
			if err := runPhase(ctx, state, ref, phases.PhaseWorkspace); err != nil {
				return err
			}
			if missing != "" {
				printNoPhaseScript(cmd.OutOrStdout(), phases.PhaseWorkspace, ref.Orch, missing)
				return nil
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

// checkWorkspaceRepo refuses a repository other than the one saved for the lab.
func checkWorkspaceRepo(lab string, saved *config.Workspace, repo string) error {
	if repo == "" {
		return nil
	}
	if err := validateRepoURL(repo); err != nil {
		return err
	}
	if saved != nil && saved.Repo != "" && saved.Repo != repo {
		return fmt.Errorf(
			"refusing to switch workspace repo for lab %q: existing=%q requested=%q\n"+
				anotherRepositoryAdvice,
			lab, saved.Repo, repo, repo, lab,
		)
	}
	return nil
}

func applyWorkspaceFlags(ctx context.Context, state *RootState, id string, ref *config.LabRef, repo, repoRef, repoPath string) error {
	if repo == "" {
		return nil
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
		PreRunE: func(_ *cobra.Command, a []string) error {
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
		PreRunE: func(_ *cobra.Command, a []string) error {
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
			state.checksLab = true
			if state.Flags.DryRun {
				return planSinglePhase(ctx, cmd, state, ref, phases.PhaseVerify)
			}
			env, err := buildBaseEnv(state.RepoDir, ref)
			if err != nil {
				return err
			}
			if err := verifyLab(ctx, state, ref, env, cmd.OutOrStdout()); err != nil {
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
		PreRunE: func(_ *cobra.Command, a []string) error {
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
		PreRunE: func(_ *cobra.Command, a []string) error {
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
			if err := retiredModelError(state, ref); err != nil {
				warnRetiredModel(cmd.ErrOrStderr(), err)
			}
			return runDoctor(ctx, state, ref, fix, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "also apply the fixes of the orchestrator's own doctor, when it has some")
	addSetFlags(cmd, &setValues, &clearSet)
	return cmd
}

// resetScope says what reset does: see stop.sh and infra/commands/reset.sh.
const resetScope = "stop the agent or orchestrator, delete everything in /lab/work, uncommitted and unpushed work included, except its .gitkeep and .taxiway-* files, and clear phase markers."

// newResetCmd: taxiway reset <lab>
func newResetCmd(state *RootState) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:               "reset <lab>",
		Short:             "Reset the lab and clear phase markers",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(_ *cobra.Command, a []string) error {
			return validateLabArg(a[0])
		},
		RunE: func(cmd *cobra.Command, a []string) error {
			ctx := context.Background()
			id := idName(a[0])
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			// The adapter stops its own services; reset.sh only clears the workspace.
			// One that cannot be read is an error: they may still use the workspace.
			stopScript, err := orchestratorOptionalScript(state.RepoDir, ref.Orch, "stop.sh")
			if err != nil {
				return err
			}
			stopEnv := map[string]string{"TAXIWAY_LAB": ref.Lab}
			if state.Flags.DryRun {
				plan := newDryRunPlan(cmd.OutOrStdout(), "operation", "reset", ref.Lab)
				if stopScript != "" {
					if err := execPlannableScriptToWithRef(ctx, state, ref, stopScript, cmd.OutOrStdout(), cmd.ErrOrStderr(), stopEnv); err != nil {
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
			if !yes {
				fmt.Fprintf(cmd.OutOrStdout(), "Reset lab %q? This will %s [y/N] ", ref.Lab, resetScope)
				scanner := bufio.NewScanner(os.Stdin)
				if !scanner.Scan() {
					// A script that forgot --yes must not go on as if the lab was reset.
					fmt.Fprintln(cmd.OutOrStdout())
					return fmt.Errorf("reset got no answer, and changed nothing: answer y, or pass --yes")
				}
				if strings.ToLower(strings.TrimSpace(scanner.Text())) != "y" {
					fmt.Fprintln(cmd.OutOrStdout(), "Aborted.")
					return nil
				}
			}
			if stopScript != "" {
				if err := execScriptWithRef(ctx, state, ref, stopScript, stopEnv); err != nil {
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

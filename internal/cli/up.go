package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/modelcatalog"
	"github.com/taxiway-sh/taxiway/internal/phases"
)

// repoURLRe accepts https://, git@host:path, and ssh://host/path.
// Explicitly rejects file:// and bare paths.
var repoURLRe = regexp.MustCompile(`^(https?://|git@[^:/]+:|ssh://[^/]+)`)

// validateRepoURL returns an error if url is not an acceptable git remote URL.
func validateRepoURL(url string) error {
	if url == "" {
		return fmt.Errorf("--repo URL must not be empty")
	}
	if strings.HasPrefix(url, "file://") {
		return fmt.Errorf("--repo must not use a file:// URL (security policy)")
	}
	if !repoURLRe.MatchString(url) {
		return fmt.Errorf("--repo %q is not a valid git URL (must start with https://, git@host:, or ssh://)", url)
	}
	return nil
}

// anotherRepositoryAdvice ends the refusal of another repository; it takes the
// requested URL and the lab's name.
const anotherRepositoryAdvice = "  To work on another repository, create another lab: taxiway up <new-lab> --type <type> --repo %s\n" +
	"  " + labDeletionWarning

// labDeletionWarning takes the lab's name.
const labDeletionWarning = "`taxiway rm %s` would delete this lab, with its work, pushes, tasks, recordings and traces."

// sanitizeIdentifier replaces every byte outside [A-Za-z0-9_] with '_'.
// Gas Town forbids hyphens, dots, spaces and path separators in rig/crew names.
// The substitution is byte-wise and idempotent; consecutive underscores are NOT collapsed.
// Multi-byte UTF-8 sequences: each individual byte of a multi-byte character falls outside
// [A-Za-z0-9_] and is replaced by '_' independently (e.g. "caf\xc3\xa9-app" → "caf___app").
func sanitizeIdentifier(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') || c == '_') {
			b[i] = '_'
		}
	}
	return string(b)
}

// repoBasename extracts the repository name from a git URL.
// Examples:
//
//	"https://github.com/foo/bar.git" → "bar"
//	"https://github.com/foo/bar"     → "bar"
//	"git@github.com:foo/bar.git"     → "bar"
//	"ssh://git@github.com/foo/bar"   → "bar"
func repoBasename(url string) string {
	// Strip trailing .git
	url = strings.TrimSuffix(url, ".git")
	// For git@host:path/to/repo, strip up to and including the colon.
	if idx := strings.LastIndex(url, ":"); idx != -1 && !strings.HasPrefix(url, "https:") && !strings.HasPrefix(url, "http:") && !strings.HasPrefix(url, "ssh:") {
		url = url[idx+1:]
	}
	// Take the last path segment.
	return filepath.Base(url)
}

// ── taxiway up ──────────────────────────────────────────────────────────────────

func newUpCmd(state *RootState) *cobra.Command {
	var (
		orchType      string
		force         bool
		fromPhase     string
		prepareOnly   bool
		skipGateway   bool
		skipWorkspace bool
		skipAuthCheck bool
		repo          string
		repoRef       string
		repoPath      string
		profileName   string
		noProfile     bool
		setValues     []string
		clearSet      []string
	)

	cmd := &cobra.Command{
		Use:   "up <lab> [--type <orch>] [flags]",
		Short: "Run prepare then runtime phases",
		Long: `Lifecycle:
  prepare: create -> bootstrap -> install -> verify
  run:     gateway -> workspace -> auth -> start

By default, taxiway up runs prepare then run.

` + labNameHelpText() + `

--type <orch>   orchestrator of a new lab (defaults to claude-code)
                an existing lab keeps its type; another one is refused

auth            checks the auth mode and a required host login before
                creating a lab, then checks declared agent authentication
                during auth and may prompt interactively. Use --skip-auth-check
                only for tests or intentionally unmanaged labs.

--profile <name>
                selects an orchestrator profile from
                orchestrators/<orch>/profiles/<name>; omitted means re-use the
                persisted profile, or use orchestrator defaults when none is
                configured

--no-profile    clears the persisted orchestrator profile and returns to
                orchestrator defaults

Each phase is idempotent and can be run individually:
  taxiway bootstrap <lab>
  taxiway install <lab>
  taxiway verify <lab>
  taxiway gateway <lab>
  taxiway workspace <lab>
  taxiway auth <lab>
  taxiway start <lab>

Use --from <phase> to resume from a specific phase.`,
		ValidArgsFunction: completeActiveLabs(state),
		Args:              cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, args []string) error {
			return validateLabArg(args[0])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			// Validate --repo URL if provided.
			if repo != "" {
				if err := validateRepoURL(repo); err != nil {
					return err
				}
			}
			profileSel, err := profileSelectionFromFlags(cmd, profileName, noProfile)
			if err != nil {
				return err
			}
			settingsSel, err := settingsSelectionFromFlags(setValues, clearSet)
			if err != nil {
				return err
			}

			ref, err := makeLabRef(args[0], orchType)
			if err != nil {
				return err
			}

			typeExplicit := cmd.Flags().Changed("type")
			ctx := context.Background()
			id := idName(ref.Lab)
			if existing, ok, rErr := state.Driver.ReadLabRef(ctx, id); ok && rErr == nil {
				if existing.Driver == "" {
					return fmt.Errorf("lab %q is missing driver in ref.json", ref.Lab)
				}
				ref.Driver = existing.Driver
				if existing.Orch != "" && !typeExplicit {
					ref.Orch = existing.Orch
				} else if existing.Orch != "" && existing.Orch != ref.Orch {
					fmt.Fprintf(cmd.ErrOrStderr(),
						"⚠  Lab %q already exists with --type=%s\n"+
							"   Omit --type to re-use the existing lab, or create another lab: taxiway up <new-lab> --type <type>\n"+
							"   "+labDeletionWarning+"\n",
						ref.Lab, existing.Orch, ref.Lab,
					)
					return fmt.Errorf(
						"lab %q already exists with orchestrator type %q (requested %q)",
						ref.Lab, existing.Orch, ref.Orch,
					)
				}

				if err := checkWorkspaceRepo(ref.Lab, existing.Workspace, repo); err != nil {
					return err
				}

				// Inherit existing workspace if none requested on this invocation.
				if repo == "" && existing.Workspace != nil {
					fmt.Fprintf(cmd.ErrOrStderr(),
						"Re-using existing workspace config: %s\n", existing.Workspace.Repo,
					)
					ref.Workspace = existing.Workspace
				}
				if !profileSel.set && !profileSel.clear && existing.OrchestratorProfile != nil {
					ref.OrchestratorProfile = existing.OrchestratorProfile
				}
				ref.Settings = existing.Settings
			}
			if ref.Driver == "" {
				ref.Driver = state.Driver.Name()
			}
			// Validate that the resolved orch type has install.sh.
			if _, err := config.InstallScript(state.RepoDir, ref.Orch); err != nil {
				return err
			}

			// Attach workspace to the ref if --repo was given.
			if repo != "" {
				ref.Workspace = &config.Workspace{
					Repo: repo,
					Ref:  repoRef,
					Path: repoPath,
				}
			}

			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			var fromP phases.Phase
			if fromPhase != "" {
				fromP, err = phases.ParsePhase(fromPhase)
				if err != nil {
					return err
				}
			}
			opts := runUpOpts{
				planName:             "up",
				force:                force,
				from:                 fromP,
				prepareOnly:          prepareOnly,
				skipGateway:          skipGateway,
				skipWorkspace:        skipWorkspace,
				dryRun:               state.Flags.DryRun,
				out:                  cmd.OutOrStdout(),
				skipAuthCheck:        skipAuthCheck,
				showPrepareOnlySkips: true,
				profileChanged:       profileSel.set || profileSel.clear,
				settingsChanged:      len(settingsSel.values) > 0 || len(settingsSel.clears) > 0,
				profileClear:         profileSel.clear,
			}
			if err := preflightWorkspaceWorkingDirectory(state, ref, id, stateDir, opts); err != nil {
				return err
			}

			// B3/I1: Persist workspace config in the sidecar immediately after it
			// is configured, regardless of which phase we start from (--from).
			// This ensures ref.json always reflects the current workspace so that
			// a subsequent `taxiway up` without --repo inherits the correct state.
			//
			// We only write early when the lab already exists (i.e. PhaseCreate has
			// already run). If the lab does not exist yet, PhaseCreate → labUp will
			// call WriteLabRef itself after Create, passing the full ref including
			// the Workspace field. Writing before Create would create the lab
			// directory prematurely, causing Exists to return true and labUp to
			// skip Create and fail trying to start a non-existent lab.
			if ref.Workspace != nil {
				if idExists, _ := state.Driver.Exists(ctx, id); idExists {
					if wErr := state.Driver.WriteLabRef(ctx, id, ref); wErr != nil {
						return fmt.Errorf("persisting workspace config: %w", wErr)
					}
				}
			}
			settingsSel.runsAuth = !prepareOnly && !skipAuthCheck && fromP != phases.PhaseStart
			if opts.settingsChanged, err = applySettingsSelection(ctx, state, id, &ref, settingsSel); err != nil {
				return err
			}
			if opts.profileChanged, err = applyProfileSelection(ctx, state, id, &ref, profileSel); err != nil {
				return err
			}

			return runUp(context.Background(), state, ref, id, stateDir, opts)
		},
	}

	addTypeFlag(cmd, state, &orchType)
	cmd.Flags().BoolVar(&force, "force", false, "re-run all phases even if already done")
	cmd.Flags().StringVar(&fromPhase, "from", "", "resume from phase: create, bootstrap, install, verify, gateway, workspace, auth, start")
	names := make([]string, len(phases.Order))
	for i, phase := range phases.Order {
		names[i] = string(phase)
	}
	completeValues(cmd, "from", names...)
	cmd.Flags().BoolVar(&prepareOnly, "prepare-only", false, "run only prepare phases: create, bootstrap, install, verify")
	cmd.Flags().BoolVar(&skipGateway, "skip-gateway", false, "skip the gateway phase")
	cmd.Flags().BoolVar(&skipWorkspace, "skip-workspace", false, "skip the workspace phase")
	cmd.Flags().BoolVar(&skipAuthCheck, "skip-auth-check", false, "skip declared agent authentication checks before start")
	addDryRunFlag(cmd, state)
	cmd.Flags().StringVar(&repo, "repo", "", "git URL of the workspace repository")
	cmd.Flags().StringVar(&repoRef, "repo-ref", "", "branch, tag, or SHA to check out")
	cmd.Flags().StringVar(&repoPath, "repo-path", "", "subdirectory inside the workspace repository to use as cwd")
	addProfileFlags(cmd, state, &profileName, &noProfile)
	addSetFlags(cmd, &setValues, &clearSet)

	return cmd
}

func newPrepareCmd(state *RootState) *cobra.Command {
	var (
		orchType    string
		force       bool
		profileName string
		noProfile   bool
		setValues   []string
		clearSet    []string
	)

	cmd := &cobra.Command{
		Use:               "prepare <lab> [--type <orch>] [flags]",
		Short:             "Run prepare phases: create, bootstrap, install, verify",
		Long:              "Run prepare phases: create -> bootstrap -> install -> verify.\n\n" + labNameHelpText() + "\n\nBecause prepare may create the lab, pass --type <orch>. If omitted, --type defaults to claude-code.\n\nUse --profile <name> to select an orchestrator profile for later runtime phases. Use --no-profile to clear the persisted profile.",
		ValidArgsFunction: completeActiveLabs(state),
		Args:              cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, args []string) error {
			return validateLabArg(args[0])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := makeLabRef(args[0], orchType)
			if err != nil {
				return err
			}
			profileSel, err := profileSelectionFromFlags(cmd, profileName, noProfile)
			if err != nil {
				return err
			}
			settingsSel, err := settingsSelectionFromFlags(setValues, clearSet)
			if err != nil {
				return err
			}
			if _, err := config.InstallScript(state.RepoDir, ref.Orch); err != nil {
				return err
			}
			ctx := context.Background()
			id := idName(ref.Lab)
			if existing, ok, rErr := state.Driver.ReadLabRef(ctx, id); ok && rErr == nil {
				if existing.Driver == "" {
					return fmt.Errorf("lab %q is missing driver in ref.json", ref.Lab)
				}
				ref.Driver = existing.Driver
				if existing.Workspace != nil {
					ref.Workspace = existing.Workspace
				}
				if !profileSel.set && !profileSel.clear && existing.OrchestratorProfile != nil {
					ref.OrchestratorProfile = existing.OrchestratorProfile
				}
				ref.Settings = existing.Settings
			}
			if ref.Driver == "" {
				ref.Driver = state.Driver.Name()
			}
			settingsChanged, err := applySettingsSelection(ctx, state, id, &ref, settingsSel)
			if err != nil {
				return err
			}
			profileChanged, err := applyProfileSelection(ctx, state, id, &ref, profileSel)
			if err != nil {
				return err
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			return runUp(ctx, state, ref, id, stateDir, runUpOpts{
				planName:             "prepare",
				force:                force,
				prepareOnly:          true,
				dryRun:               state.Flags.DryRun,
				out:                  cmd.OutOrStdout(),
				showPrepareOnlySkips: false,
				profileChanged:       profileChanged,
				settingsChanged:      settingsChanged,
				profileClear:         profileSel.clear,
			})
		},
	}

	addTypeFlag(cmd, state, &orchType)
	cmd.Flags().BoolVar(&force, "force", false, "re-run prepare phases even if already done")
	addDryRunFlag(cmd, state)
	addProfileFlags(cmd, state, &profileName, &noProfile)
	addSetFlags(cmd, &setValues, &clearSet)

	return cmd
}

func newRunCmd(state *RootState) *cobra.Command {
	var (
		force         bool
		skipGateway   bool
		skipWorkspace bool
		skipAuthCheck bool
		profileName   string
		noProfile     bool
		setValues     []string
		clearSet      []string
	)

	cmd := &cobra.Command{
		Use:               "run <lab> [flags]",
		Short:             "Run runtime phases: gateway, workspace, auth, start",
		Long:              "Run runtime phases: gateway -> workspace -> auth -> start.\n\nUse --profile <name> to update the orchestrator profile before runtime phases. Use --no-profile to clear the persisted profile and return to orchestrator defaults.",
		ValidArgsFunction: completeActiveLabs(state),
		Args:              cobra.ExactArgs(1),
		PreRunE: func(_ *cobra.Command, args []string) error {
			return validateLabArg(args[0])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			id := idName(args[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if ref.Orch == "" {
				return fmt.Errorf("lab %q has no orchestrator type; re-create with: taxiway up %s --type <orch>", args[0], args[0])
			}
			profileSel, err := profileSelectionFromFlags(cmd, profileName, noProfile)
			if err != nil {
				return err
			}
			settingsSel, err := settingsSelectionFromFlags(setValues, clearSet)
			if err != nil {
				return err
			}
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			opts := runUpOpts{
				planName:                "run",
				force:                   force,
				from:                    phases.PhaseGateway,
				requirePrepareCompleted: true,
				skipGateway:             skipGateway,
				skipWorkspace:           skipWorkspace,
				dryRun:                  state.Flags.DryRun,
				out:                     cmd.OutOrStdout(),
				skipAuthCheck:           skipAuthCheck,
				profileChanged:          profileSel.set || profileSel.clear,
				settingsChanged:         len(settingsSel.values) > 0 || len(settingsSel.clears) > 0,
				profileClear:            profileSel.clear,
			}
			if err := preflightWorkspaceWorkingDirectory(state, ref, id, stateDir, opts); err != nil {
				return err
			}
			settingsBefore := ref.Settings
			settingsSel.runsAuth = !skipAuthCheck
			if opts.settingsChanged, err = applySettingsSelection(ctx, state, id, &ref, settingsSel); err != nil {
				return err
			}
			stale, err := phasesToRunAgain(state.RepoDir, ref.Orch, settingsBefore, ref.Settings)
			if err != nil {
				return err
			}
			opts.mustInstallAgain = slices.Contains(stale, phases.PhaseInstall)
			if opts.profileChanged, err = applyProfileSelection(ctx, state, id, &ref, profileSel); err != nil {
				return err
			}
			return runUp(ctx, state, ref, id, stateDir, opts)
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "re-run run phases even if already done")
	cmd.Flags().BoolVar(&skipGateway, "skip-gateway", false, "skip the gateway phase")
	cmd.Flags().BoolVar(&skipWorkspace, "skip-workspace", false, "skip the workspace phase")
	cmd.Flags().BoolVar(&skipAuthCheck, "skip-auth-check", false, "skip declared agent authentication checks before start")
	addDryRunFlag(cmd, state)
	addProfileFlags(cmd, state, &profileName, &noProfile)
	addSetFlags(cmd, &setValues, &clearSet)

	return cmd
}

type runUpOpts struct {
	planName                string
	force                   bool
	from                    phases.Phase
	requirePrepareCompleted bool
	mustInstallAgain        bool
	prepareOnly             bool
	skipGateway             bool
	skipWorkspace           bool
	dryRun                  bool
	out                     io.Writer
	skipAuthCheck           bool
	showPrepareOnlySkips    bool
	profileChanged          bool
	settingsChanged         bool
	applyGatewayConfig      bool
	profileClear            bool
}

// Check only a workspace phase that will execute, before callers persist flags
// or invalidate phase markers. A cached workspace does not use the host cwd.
func preflightWorkspaceWorkingDirectory(state *RootState, ref config.LabRef, id, stateDir string, opts runUpOpts) error {
	if opts.dryRun || opts.prepareOnly || opts.skipWorkspace || !workspaceConfigured(ref) ||
		opts.from == phases.PhaseAuth || opts.from == phases.PhaseStart {
		return nil
	}
	if !opts.force && !opts.settingsChanged && !opts.profileChanged && phases.Done(stateDir, id, phases.PhaseWorkspace) {
		return nil
	}
	return validateWorkspaceCloneWorkingDirectory(state, ref)
}

func runUp(ctx context.Context, state *RootState, ref config.LabRef, id, stateDir string, opts runUpOpts) error {
	if opts.out == nil {
		opts.out = os.Stdout
	}
	// Agents that are about to start need the gateway to serve the saved model. Without a
	// start script, the phase is never done. The phase itself reports an unreadable one.
	noStart, _ := missingPhaseScript(state.RepoDir, ref.Orch, phases.PhaseStart)
	opts.applyGatewayConfig = opts.settingsChanged || noStart == "" && !phases.Done(stateDir, id, phases.PhaseStart)
	// Before any phase: the start phase would refuse it only at the end.
	if err := retiredModelError(state, ref); err != nil {
		if opts.prepareOnly {
			warnRetiredModel(opts.out, err)
		} else if !everyPhaseDone(ctx, state, ref, id, stateDir, opts) {
			return err
		}
	}
	if !opts.prepareOnly {
		if _, err := os.Stat(liteLLMModelsAssetPath(state)); err == nil {
			catalog, models, err := resolveLabModels(state, ref)
			if err != nil {
				return err
			}
			selected := map[string]bool{}
			for _, name := range models {
				selected[name] = true
			}
			now := modelNow()
			for _, model := range catalog.Models {
				if selected[model.Name] && model.StatusAt(now) == "deprecated" {
					fmt.Fprintf(opts.out, "  WARN model %s%s\n", model.Name, model.LifecycleNote(now))
				}
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	var plan *dryRunPlan
	inspectionAvailable := false
	if opts.dryRun {
		plan = newDryRunPlan(opts.out, "lifecycle", opts.planName, ref.Lab)
		d, err := driverForRef(state, ref)
		if err != nil {
			return err
		}
		inspectionAvailable, err = d.Exists(ctx, id)
		if err != nil {
			return err
		}
		if opts.requirePrepareCompleted && !inspectionAvailable {
			// The markers may be left: prepare would then install nothing in a new lab.
			plan.Step(opts.planName, "The lab does not exist: without --dry-run, this command saves nothing and stops")
			plan.Detail("to create it from the beginning: " + resumeFromBeginningCommand(ref))
		} else if opts.requirePrepareCompleted && (opts.mustInstallAgain || !phases.Done(stateDir, id, phases.PhaseVerify)) {
			// A new version clears the marker of verify, which a dry run keeps.
			plan.Step(opts.planName, "The lab must be prepared first: without --dry-run, this command saves its new settings, if any, and stops")
			plan.Detail("then run: " + prepareCommand(ref) + ", and this command again")
		}
	}

	startIdx := 0
	if opts.from != "" {
		for i, p := range phases.Order {
			if p == opts.from {
				startIdx = i
				break
			}
		}
	}
	if opts.from != "" && !opts.dryRun {
		if err := preflightResumePrerequisites(ctx, state, id, stateDir, ref, opts, startIdx); err != nil {
			return err
		}
	}

	if !opts.dryRun && !opts.prepareOnly && !opts.skipAuthCheck {
		if err := checkLoginsBeforeCreate(ctx, state, ref, id); err != nil {
			return err
		}
	}

	resumedStoppedLab := false
	if startIdx > 0 && (!opts.dryRun || inspectionAvailable) {
		var err error
		if resumedStoppedLab, err = resumeStoppedLab(ctx, state, ref, id, stateDir, opts, startIdx, plan); err != nil {
			return err
		}
	}
	for i, phase := range phases.Order {
		if i < startIdx {
			continue
		}
		if !opts.dryRun && phase != phases.PhaseCreate {
			gitDir := filepath.Join(stateDir, ref.Lab, "git")
			if err := os.MkdirAll(gitDir, 0o755); err != nil {
				return fmt.Errorf("phase %s: create git dir for %s: %w", phase, id, err)
			}
			recordingsDir := filepath.Join(stateDir, ref.Lab, "recordings")
			if err := os.MkdirAll(recordingsDir, 0o755); err != nil {
				return fmt.Errorf("phase %s: create recordings dir for %s: %w", phase, id, err)
			}
		}

		if opts.prepareOnly && isRunPhase(phase) {
			if opts.showPrepareOnlySkips {
				fmt.Fprintf(opts.out, "  ⏭  %-20s (--prepare-only)\n", phase)
			}
			continue
		}

		if phase == phases.PhaseGateway && opts.skipGateway {
			fmt.Fprintf(opts.out, "  ⏭  %-20s (--skip-gateway)\n", phase)
			continue
		}

		if phase == phases.PhaseWorkspace && opts.skipWorkspace {
			fmt.Fprintf(opts.out, "  ⏭  %-20s (--skip-workspace)\n", phase)
			continue
		}

		if phase == phases.PhaseWorkspace && !workspaceConfigured(ref) {
			fmt.Fprintln(opts.out, "No repo configured for this lab — skipping workspace phase")
			fmt.Fprintf(opts.out, "  ⏭  %-20s (no repo configured)\n", phase)
			continue
		}

		if phase == phases.PhaseAuth && opts.skipAuthCheck {
			fmt.Fprintf(opts.out, "  ⏭  %-20s (--skip-auth-check)\n", phase)
			continue
		}

		profileMustRun := opts.profileChanged && (phase == phases.PhaseWorkspace || phase == phases.PhaseStart)
		settingsMustRun := opts.settingsChanged && phase != phases.PhaseCreate
		phaseDone := phases.Done(stateDir, id, phase)
		if phase == phases.PhaseCreate && phaseDone && !opts.force {
			d, err := driverForRef(state, ref)
			if err != nil {
				return fmt.Errorf("phase %s: resolve driver: %w", phase, err)
			}
			running, err := d.Running(ctx, id)
			if err != nil {
				return fmt.Errorf("phase %s: check lab state: %w", phase, err)
			}
			if !running {
				phaseDone = false
				resumedStoppedLab = true
			}
		}
		startMustRunAfterResume := resumedStoppedLab && phase == phases.PhaseStart
		authMustRun := phase == phases.PhaseAuth

		if !opts.force && !profileMustRun && !settingsMustRun && !authMustRun && !startMustRunAfterResume && phaseDone {
			if phase == phases.PhaseGateway {
				if opts.dryRun {
					planGatewayReconciled(plan, opts.applyGatewayConfig)
					fmt.Fprintf(opts.out, "  ✓  %-20s (ready)\n", phase)
					continue
				}
				fmt.Fprintf(opts.out, "  ⏵  %-20s …\n", phase)
				if err := ensureLabLiteLLMSidecarForUp(ctx, state, ref, opts.applyGatewayConfig); err != nil {
					return fmt.Errorf("phase %s failed: %w", phase, err)
				}
				fmt.Fprintf(opts.out, "  ✓  %-20s (ready)\n", phase)
				continue
			}
			fmt.Fprintf(opts.out, "  ✓  %-20s (cached)\n", phase)
			continue
		}
		missing, err := missingPhaseScript(state.RepoDir, ref.Orch, phase)
		if err != nil {
			return fmt.Errorf("phase %s: %w", phase, err)
		}
		if missing != "" && phase == phases.PhaseStart {
			printNoPhaseScript(opts.out, phase, ref.Orch, missing)
			continue
		}
		if opts.dryRun {
			fmt.Fprintf(opts.out, "  ⏵  %-20s …\n", phase)
			if err := planPhase(ctx, state, ref, phase, opts.out, opts.out, phasePlanOptions{
				InspectionAvailable: inspectionAvailable,
				ClearProfile:        opts.profileClear,
			}); err != nil {
				return fmt.Errorf("phase %s plan failed: %w", phase, err)
			}
			continue
		}

		fmt.Fprintf(opts.out, "  ⏵  %-20s …\n", phase)

		if phase == phases.PhaseStart && opts.skipGateway {
			warnLabGatewayOutdatedForStart(ctx, os.Stderr, state, ref)
		}
		if phase == phases.PhaseAuth {
			err = runAuth(ctx, state, ref, false)
		} else {
			err = runPhaseWithProfile(ctx, state, ref, phase, opts.profileClear, opts.out)
		}
		if err != nil {
			return fmt.Errorf("phase %s failed: %w", phase, err)
		}
		if missing != "" {
			printNoPhaseScript(opts.out, phase, ref.Orch, missing)
			continue
		}

		if err := markPhase(state, stateDir, id, phase); err != nil {
			return fmt.Errorf("phase %s: failed to write marker: %w", phase, err)
		}

		fmt.Fprintf(opts.out, "  ✓  %-20s\n", phase)
	}
	if plan != nil {
		plan.Finish()
	}
	// With --skip-auth-check, all phases may be cached: no script ran, so nothing else
	// has compared them.
	warnLabScriptsOutdated(ctx, state, ref, os.Stderr)

	return nil
}

// everyPhaseDone reports whether up or run would only find phases that are done or
// skipped, in a lab that runs: no script then needs the default models of the aliases.
func everyPhaseDone(ctx context.Context, state *RootState, ref config.LabRef, id, stateDir string, opts runUpOpts) bool {
	if opts.force || opts.profileChanged || opts.settingsChanged || !labRuns(ctx, state, ref) {
		return false
	}
	for _, phase := range phases.Order[max(slices.Index(phases.Order, opts.from), 0):] {
		switch {
		case phase == phases.PhaseGateway && opts.skipGateway:
		case phase == phases.PhaseWorkspace && (opts.skipWorkspace || !workspaceConfigured(ref)):
		case phase == phases.PhaseAuth && opts.skipAuthCheck:
		case phase == phases.PhaseAuth || !phases.Done(stateDir, id, phase):
			return false
		}
	}
	return true
}

func preflightResumePrerequisites(ctx context.Context, state *RootState, id, stateDir string, ref config.LabRef, opts runUpOpts, startIdx int) error {
	if startIdx == 0 {
		return nil
	}
	d, err := driverForRef(state, ref)
	if err != nil {
		return fmt.Errorf("cannot resume from phase %q for lab %q: resolve driver: %w", opts.from, ref.Lab, err)
	}
	exists, err := d.Exists(ctx, id)
	if err != nil {
		return fmt.Errorf("cannot resume from phase %q for lab %q: check lab existence: %w", opts.from, ref.Lab, err)
	}
	if !exists {
		return fmt.Errorf(
			"cannot resume from phase %q for lab %q: missing required earlier phase %q\n"+
				"  Create or repair the lab from the beginning with: %s",
			opts.from, ref.Lab, phases.PhaseCreate, resumeFromBeginningCommand(ref),
		)
	}
	if opts.requirePrepareCompleted && !phases.Done(stateDir, id, phases.PhaseVerify) {
		return fmt.Errorf(
			"cannot run lab %q: missing required prepare phase %q\n"+
				"  Finish prepare first with: %s",
			ref.Lab, phases.PhaseVerify, prepareCommand(ref),
		)
	}
	return nil
}

// resumeStoppedLab starts a stopped lab, or finishes an interrupted creation,
// before phases that skip creation. When the gateway phase is skipped too, it
// reconciles a gateway that is already set up: `taxiway down` stops it with the
// lab, and an earlier resume may have failed before bringing it back. It reports
// whether the lab was stopped.
func resumeStoppedLab(ctx context.Context, state *RootState, ref config.LabRef, id, stateDir string, opts runUpOpts, startIdx int, plan *dryRunPlan) (bool, error) {
	d, err := driverForRef(state, ref)
	if err != nil {
		return false, err
	}
	running, err := d.Running(ctx, id)
	if err != nil {
		return false, fmt.Errorf("check lab state: %w", err)
	}
	ready := running && phases.Done(stateDir, id, phases.PhaseCreate)
	reconcileSkippedGateway := opts.from != phases.PhaseGateway && isRunPhase(phases.Order[startIdx]) &&
		!opts.prepareOnly && !opts.skipGateway && phases.Done(stateDir, id, phases.PhaseGateway)
	if opts.dryRun {
		if !ready {
			plan.Step("create", fmt.Sprintf("Starting existing %s lab runtime", driverDisplayName(d.Name())))
		}
		if reconcileSkippedGateway {
			planGatewayReconciled(plan, opts.applyGatewayConfig)
		}
		return !running, nil
	}
	if !ready {
		if running {
			fmt.Fprintf(opts.out, "Lab %q is already running — checking its setup\n", ref.Lab)
		} else {
			fmt.Fprintf(opts.out, "Lab %q is stopped — starting it\n", ref.Lab)
			if err := clearStoppedLabMarkers(state, stateDir, id); err != nil {
				return false, err
			}
		}
		// The lab mounts both directories, so they must exist before it starts.
		for _, name := range []string{"git", "recordings"} {
			if err := os.MkdirAll(filepath.Join(stateDir, ref.Lab, name), 0o755); err != nil {
				return false, fmt.Errorf("create %s dir for %s: %w", name, id, err)
			}
		}
		if err := d.Start(ctx, id); err != nil {
			return false, err
		}
		if err := phases.Mark(stateDir, id, phases.PhaseCreate); err != nil {
			return false, fmt.Errorf("phase %s: failed to write marker: %w", phases.PhaseCreate, err)
		}
	}
	if reconcileSkippedGateway {
		if err := ensureLabLiteLLMSidecarForUp(ctx, state, ref, opts.applyGatewayConfig); err != nil {
			return false, fmt.Errorf("reconcile lab gateway: %w", err)
		}
	}
	return !running, nil
}

func prepareCommand(ref config.LabRef) string {
	args := []string{"taxiway", "prepare", ref.Lab}
	if ref.Driver != "" && ref.Driver != "mock" {
		args = append(args, "--driver", ref.Driver)
	}
	if ref.Orch != "" {
		args = append(args, "--type", ref.Orch)
	}
	return strings.Join(args, " ")
}

func resumeFromBeginningCommand(ref config.LabRef) string {
	return upCommand("taxiway", ref, "--force")
}

func upCommand(taxiway string, ref config.LabRef, flags ...string) string {
	args := []string{taxiway, "up", ref.Lab}
	if ref.Driver != "" && ref.Driver != "mock" {
		args = append(args, "--driver", ref.Driver)
	}
	if ref.Orch != "" {
		args = append(args, "--type", ref.Orch)
	}
	return strings.Join(append(args, flags...), " ")
}

func isRunPhase(phase phases.Phase) bool {
	switch phase {
	case phases.PhaseGateway, phases.PhaseWorkspace, phases.PhaseAuth, phases.PhaseStart:
		return true
	default:
		return false
	}
}

// userLookup resolves the host OS username for TAXIWAY_CREW_NAME.
// Tests that modify this variable MUST NOT call t.Parallel().
var userLookup = func() (string, error) {
	u, err := user.Current()
	if err == nil && u.Username != "" {
		return u.Username, nil
	}
	if v := os.Getenv("USER"); v != "" {
		return v, nil
	}
	if v := os.Getenv("LOGNAME"); v != "" {
		return v, nil
	}
	return "", fmt.Errorf(
		"cannot resolve host username for TAXIWAY_CREW_NAME: " +
			"tried os/user.Current(), $USER, $LOGNAME — set USER explicitly",
	)
}

// buildBaseEnv constructs the base environment variables for phase scripts.
// It includes workspace variables when ref.Workspace is non-nil.
// Returns an error if the host username cannot be resolved (gastown only).
func buildBaseEnv(repoDir string, ref config.LabRef) (map[string]string, error) {
	orch := ref.Orch
	env := map[string]string{"TAXIWAY_LAB": ref.Lab}
	if hqDir := os.Getenv("TAXIWAY_HQ_DIR"); hqDir != "" {
		env["TAXIWAY_HQ_DIR"] = hqDir
	}
	manifest, err := config.LoadOrchManifest(repoDir, orch)
	if err != nil {
		return nil, err
	}
	settings := make(map[string]string, len(ref.Settings))
	for key, value := range ref.Settings {
		settings[key] = value
	}
	declared := map[string]bool{}
	if manifest != nil {
		for _, setting := range manifest.Settings {
			declared[setting.Name] = true
			if settings[setting.Name] == "" && setting.Default != "" {
				settings[setting.Name] = setting.Default
			}
		}
	}
	if name, other, found := sameSettings(settings); found {
		if declared[other] {
			name, other = other, name
		}
		return nil, fmt.Errorf("lab %[1]q has saved the setting %[2]q under another spelling, %[3]q\n"+
			"  To set it, run: taxiway up %[1]s --set %[2]s=<value>\n"+
			"  To go back to its default, run: taxiway up %[1]s --clear-set %[2]s", ref.Lab, name, other)
	}
	injectSettingsEnv(env, settings)
	modelEnv, err := labModelEnv(&RootState{RepoDir: repoDir}, ref)
	if err != nil && !errors.Is(err, modelcatalog.ErrRetired) {
		return nil, err
	}
	maps.Copy(env, modelEnv)

	if ref.Workspace != nil {
		name := repoBasename(ref.Workspace.Repo)
		env["TAXIWAY_REPO_URL"] = ref.Workspace.Repo
		env["TAXIWAY_REPO_REF"] = ref.Workspace.Ref
		env["TAXIWAY_REPO_PATH"] = ref.Workspace.Path
		if ref.Workspace.Fork != "" {
			env["TAXIWAY_REPO_FORK_URL"] = ref.Workspace.Fork
		}

		switch orch {
		case "gastown":
			// Resolve host username for TAXIWAY_CREW_NAME.
			// Lima creates lab users matching the host user by default.
			rawCrew, err := userLookup()
			if err != nil {
				return nil, err
			}
			rigName := sanitizeIdentifier(name)
			crewName := sanitizeIdentifier(rawCrew)
			env["TAXIWAY_RIG_NAME"] = rigName
			env["TAXIWAY_CREW_NAME"] = crewName
			env["TAXIWAY_RIG_SOURCE_URL"] = workspaceBareRepoURL(ref)
			// TAXIWAY_WORKSPACE_DIR is intentionally NOT set here: gastown owns
			// its HQ layout and workspace.sh exports the crew directory.
		default:
			wd := filepath.Join("/lab/work", name)
			if ref.Workspace.Path != "" {
				wd = filepath.Join(wd, ref.Workspace.Path)
			}
			env["TAXIWAY_WORKSPACE_DIR"] = wd
		}
	}

	return env, nil
}

// labModelEnv returns the variables that a start script reads to choose its models.
func labModelEnv(state *RootState, ref config.LabRef) (map[string]string, error) {
	if _, err := os.Stat(liteLLMModelsAssetPath(state)); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	catalog, models, err := resolveLabModels(state, ref)
	if err != nil {
		return nil, err
	}
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil {
		return nil, err
	}
	providers, err := orchestratorModelProviders(state, manifest)
	if err != nil {
		return nil, err
	}
	byName := map[string]modelcatalog.Model{}
	for _, model := range catalog.Models {
		byName[model.Name] = model
	}
	env := map[string]string{}
	for provider := range providers {
		for alias, name := range catalog.Defaults[provider] {
			if byName[name].SelectionError(modelNow()) != nil {
				return nil, fmt.Errorf("default %s.%s: %w", provider, alias, retiredInThisReleaseError(name))
			}
			env[strings.ToUpper(provider)+"_DEFAULT_"+strings.ToUpper(alias)+"_MODEL"] = name
		}
	}
	encoded, err := json.Marshal(models)
	if err != nil {
		return nil, err
	}
	for _, agent := range manifestAgents(manifest) {
		agentManifest, err := config.LoadAgentManifest(state.RepoDir, agent)
		if err != nil {
			return nil, err
		}
		if agentManifest != nil && agentManifest.LiteLLM != nil && agentManifest.LiteLLM.ModelsEnv != "" {
			env[agentManifest.LiteLLM.ModelsEnv] = string(encoded)
		}
	}
	return env, nil
}

// retiredModelError returns an error when the lab uses a retired model. The commands
// that use a model refuse it; the others can still run.
func retiredModelError(state *RootState, ref config.LabRef) error {
	if _, err := labModelEnv(state, ref); errors.Is(err, modelcatalog.ErrRetired) {
		return err
	}
	return nil
}

// retiredInThisReleaseError is for a model that no setting of the lab can replace.
func retiredInThisReleaseError(model string) error {
	return fmt.Errorf("model %q is %w\n  This Taxiway release still uses it: upgrade Taxiway", model, modelcatalog.ErrRetired)
}

func warnRetiredModel(w io.Writer, err error) {
	fmt.Fprintf(w, "  WARN this lab cannot start with its models: %v\n", err)
}

func orchestratorOptionalScript(repoDir, orch, script string) (string, error) {
	p := filepath.Join(repoDir, "orchestrators", orch, script)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return p, nil
}

// optionalPhaseScript is orchestratorOptionalScript for a command that reports a missing
// script. An orchestrator that does not exist has no script either: that is an error.
func optionalPhaseScript(repoDir, orch, script string) (string, error) {
	p, err := orchestratorOptionalScript(repoDir, orch, script)
	if err == nil && p == "" {
		_, err = config.InstallScript(repoDir, orch)
	}
	return p, err
}

// missingPhaseScript names the script without which the workspace or start phase is not
// marked as done, when the orchestrator does not have it.
func missingPhaseScript(repoDir, orch string, phase phases.Phase) (string, error) {
	name := ""
	switch phase {
	case phases.PhaseWorkspace:
		name = "workspace.sh"
	case phases.PhaseStart:
		name = "start.sh"
	default:
		return "", nil
	}
	script, err := optionalPhaseScript(repoDir, orch, name)
	if err != nil || script != "" {
		return "", err
	}
	return name, nil
}

func printNoPhaseScript(w io.Writer, phase phases.Phase, orch, script string) {
	fmt.Fprintf(w, "  ⏭  %-20s (no %s for orchestrator %q)\n", phase, script, orch)
}

func manifestAgents(manifest *config.OrchManifest) []string {
	if manifest == nil || len(manifest.Agents) == 0 {
		return nil
	}
	return append([]string(nil), manifest.Agents...)
}

func agentScript(repoDir, agent, script string) (string, error) {
	p := filepath.Join(repoDir, "agents", agent, script)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return p, nil
}

func runAgentScripts(ctx context.Context, state *RootState, ref config.LabRef, scriptName string, baseEnv map[string]string) error {
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil {
		return err
	}
	for _, agent := range manifestAgents(manifest) {
		if err := runAgentScript(ctx, state, ref, agent, scriptName, baseEnv); err != nil {
			return err
		}
	}
	return nil
}

func runAgentScript(ctx context.Context, state *RootState, ref config.LabRef, agent, scriptName string, baseEnv map[string]string) error {
	script, err := agentScript(state.RepoDir, agent, scriptName)
	if err != nil {
		return err
	}
	if script == "" {
		return fmt.Errorf("agent %q has no agents/%s/%s", agent, agent, scriptName)
	}
	if err := execScriptWithRef(ctx, state, ref, script, baseEnv); err != nil {
		return fmt.Errorf("agent %q %s: %w", agent, scriptName, err)
	}
	return nil
}

// verifyLab runs the verify script of the orchestrator, when it has one, then those of
// its agents.
func verifyLab(ctx context.Context, state *RootState, ref config.LabRef, baseEnv map[string]string, out io.Writer) error {
	script, err := optionalPhaseScript(state.RepoDir, ref.Orch, "verify.sh")
	if err != nil {
		return err
	}
	if script == "" {
		printNoPhaseScript(out, phases.PhaseVerify, ref.Orch, "verify.sh")
	} else if err := execScriptWithRef(ctx, state, ref, script, baseEnv); err != nil {
		return err
	}
	return runAgentScripts(ctx, state, ref, "verify.sh", baseEnv)
}

// runDoctor runs every diagnostic, also after one that fails, and returns all their
// errors. The doctor.sh of an orchestrator or of an agent is optional.
func runDoctor(ctx context.Context, state *RootState, ref config.LabRef, fix bool, out io.Writer) error {
	state.checksLab = true
	baseEnv, err := buildBaseEnv(state.RepoDir, ref)
	if err != nil {
		return err
	}
	if fix {
		baseEnv["TAXIWAY_DOCTOR_FIX"] = "true"
	}
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil {
		return err
	}

	diagnostics := []func() error{
		func() error {
			if err := execScriptWithRef(ctx, state, ref, config.DoctorScript(state.RepoDir), baseEnv); err != nil {
				return fmt.Errorf("lab doctor.sh: %w", err)
			}
			return nil
		},
		func() error {
			script, err := optionalPhaseScript(state.RepoDir, ref.Orch, "doctor.sh")
			if err != nil {
				return err
			}
			if script == "" {
				fmt.Fprintf(out, "  ⏭  orchestrator %q has no doctor.sh\n", ref.Orch)
				return nil
			}
			if err := execScriptWithRef(ctx, state, ref, script, baseEnv); err != nil {
				return fmt.Errorf("orchestrator %q doctor.sh: %w", ref.Orch, err)
			}
			return nil
		},
	}
	for _, agent := range manifestAgents(manifest) {
		diagnostics = append(diagnostics,
			func() error { return runAgentScript(ctx, state, ref, agent, "verify.sh", baseEnv) },
			func() error {
				script, err := agentScript(state.RepoDir, agent, "doctor.sh")
				if err != nil {
					return err
				}
				if script == "" {
					fmt.Fprintf(out, "  ⏭  agent %q has no doctor.sh\n", agent)
					return nil
				}
				return runAgentScript(ctx, state, ref, agent, "doctor.sh", baseEnv)
			},
		)
	}

	var failures []error
	for _, diagnose := range diagnostics {
		if err := diagnose(); err != nil {
			failures = append(failures, err)
			if !labRunsScripts(ctx, state, ref) {
				break // The others would only repeat this error.
			}
		}
	}
	return errors.Join(failures...)
}

func labRunsScripts(ctx context.Context, state *RootState, ref config.LabRef) bool {
	if scripts, err := state.labScriptsOnce(ctx, ref); err == nil && scripts.missing() {
		return false
	}
	return labRuns(ctx, state, ref)
}

// runPhase dispatches to the appropriate driver/exec call for each phase.
func runPhase(ctx context.Context, state *RootState, ref config.LabRef, phase phases.Phase) error {
	return runPhaseWithProfile(ctx, state, ref, phase, false, os.Stdout)
}

func runPhaseWithProfile(ctx context.Context, state *RootState, ref config.LabRef, phase phases.Phase, clearProfile bool, out io.Writer) error {
	repoDir := state.RepoDir
	orch := ref.Orch

	// PRD FR7: all phase scripts receive the base TAXIWAY_* vars plus workspace vars.
	baseEnv, err := buildBaseEnv(state.RepoDir, ref)
	if err != nil {
		return err
	}

	switch phase {
	case phases.PhaseCreate:
		return labUp(ctx, state, ref, os.Stderr)

	case phases.PhaseBootstrap:
		return execScriptWithRef(ctx, state, ref, config.BootstrapScript(repoDir), baseEnv)

	case phases.PhaseVerify:
		return verifyLab(ctx, state, ref, baseEnv, out)

	case phases.PhaseInstall:
		script, err := config.InstallScript(repoDir, orch)
		if err != nil {
			return err
		}
		if err := execScriptWithRef(ctx, state, ref, script, baseEnv); err != nil {
			return err
		}
		if err := runAgentScripts(ctx, state, ref, "install.sh", baseEnv); err != nil {
			return err
		}
		return runAgentWorkspaceTrustHooks(ctx, state, ref, LabWorkRoot, baseEnv)

	case phases.PhaseGateway:
		return reconcileGateway(ctx, state, ref)

	case phases.PhaseWorkspace:
		if !workspaceConfigured(ref) {
			return nil
		}
		if err := prepareWorkspaceRepository(ctx, state, &ref); err != nil {
			return err
		}
		baseEnv, err = buildBaseEnv(state.RepoDir, ref)
		if err != nil {
			return err
		}
		trustScript := filepath.Join(repoDir, "infra", "workspace", "trust-mirror.sh")
		if err := execScriptWithRef(ctx, state, ref, trustScript, baseEnv); err != nil {
			return fmt.Errorf("trust workspace mirror: %w", err)
		}
		script, err := optionalPhaseScript(repoDir, orch, "workspace.sh")
		if err != nil || script == "" {
			return err
		}
		if err := prepareOrchestratorProfileRuntime(ctx, state, ref, baseEnv, clearProfile); err != nil {
			return err
		}
		if err := execScriptWithRef(ctx, state, ref, script, baseEnv); err != nil {
			return err
		}
		return runAgentWorkspaceTrustHooks(ctx, state, ref, baseEnv["TAXIWAY_WORKSPACE_DIR"], baseEnv)

	case phases.PhaseAuth:
		return nil

	case phases.PhaseStart:
		script, err := optionalPhaseScript(repoDir, orch, "start.sh")
		if err != nil || script == "" {
			return err
		}
		if err := retiredModelError(state, ref); err != nil {
			return err
		}
		if err := preparePortForward(ctx, state, ref, baseEnv); err != nil {
			return err
		}
		if err := prepareOrchestratorProfileRuntime(ctx, state, ref, baseEnv, clearProfile); err != nil {
			return err
		}
		return execScriptWithRef(ctx, state, ref, script, baseEnv)

	default:
		return fmt.Errorf("unknown phase %q", phase)
	}
}

// ── taxiway down ─────────────────────────────────────────────────────────────────

// stopBeforeDownTimeout limits the stop of the orchestrator before its lab stops. An
// idle Gas City city takes 7 to 8 seconds.
var stopBeforeDownTimeout = 30 * time.Second

// stopScriptBeforeDown returns the stop.sh to run before the lab stops, and whether the
// adapter asks for it.
func stopScriptBeforeDown(state *RootState, ref config.LabRef) (string, bool) {
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil || manifest == nil || !manifest.StopBeforeDown {
		return "", false
	}
	script, err := orchestratorOptionalScript(state.RepoDir, ref.Orch, "stop.sh")
	return script, err == nil && script != ""
}

// stopOrchestratorBeforeDown gives the orchestrator a limited time to stop its agents.
// It only warns when that fails: the lab stops anyway. It sends no events, whose reader
// would wait longer than the limit for a script that keeps its output open, and does
// not compare the lab's scripts with the installed ones, whose advice is to run down.
func stopOrchestratorBeforeDown(ctx context.Context, state *RootState, ref config.LabRef, d driver.Driver, w io.Writer) {
	script, ok := stopScriptBeforeDown(state, ref)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, stopBeforeDownTimeout)
	defer cancel()
	running, err := d.Running(ctx, idName(ref.Lab))
	if err == nil && !running {
		return
	}
	var labScript string
	if err == nil {
		labScript, err = hostScriptToLab(state.RepoDir, script)
	}
	if err == nil {
		fmt.Fprintf(w, "Stopping its agents first, for up to %s\n", stopBeforeDownTimeout)
		var res driver.ExecResult
		res, err = d.Exec(ctx, idName(ref.Lab), driver.ExecRequest{
			Workdir: LabRepoRoot,
			Argv:    []string{"env", "TAXIWAY_GUEST_KIND=" + d.GuestKind(), "TAXIWAY_LAB=" + ref.Lab, "bash", labScript},
		})
		switch {
		case err != nil || res.ExitCode == 0:
		case res.ExitCode == 127: // what bash returns for a script that does not exist
			err = errors.New("the stop script is missing in the lab, usually because Taxiway was updated while the lab was running")
		default:
			err = fmt.Errorf("exit code %d", res.ExitCode)
		}
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		fmt.Fprintf(w, "  WARN the agents of lab %q did not stop within %s; stopping the lab anyway\n", ref.Lab, stopBeforeDownTimeout)
	default:
		fmt.Fprintf(w, "  WARN the agents of lab %q could not be stopped first (%v); stopping the lab anyway\n", ref.Lab, err)
	}
}

func newDownCmd(state *RootState) *cobra.Command {
	cmd := &cobra.Command{
		Use:               "down <lab>",
		Short:             "Stop a lab and its gateway (preserves their state)",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(_ *cobra.Command, args []string) error {
			return validateLabArg(args[0])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			id := idName(args[0])
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			if state.Flags.DryRun {
				plan := newDryRunPlan(cmd.OutOrStdout(), "operation", "down", ref.Lab)
				if err := planDown(state, ref, plan); err != nil {
					return err
				}
				plan.Finish()
				return nil
			}
			d, err := driverForRef(state, ref)
			if err != nil {
				return err
			}
			exists, err := d.Exists(ctx, id)
			if err != nil {
				return err
			}
			if exists {
				fmt.Fprintf(cmd.ErrOrStderr(), "Stopping lab %q\n", args[0])
				stopOrchestratorBeforeDown(ctx, state, ref, d, cmd.ErrOrStderr())
				if err := d.Stop(ctx, id); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(cmd.ErrOrStderr(),
					"Lab %q has no container or VM left; stopping its gateway\n"+
						"  Delete what is left with: taxiway rm %s\n",
					args[0], args[0])
			}
			return stopLabLiteLLMSidecarForDown(ctx, state, ref)
		},
	}
	addDryRunFlag(cmd, state)
	return cmd
}

// ── taxiway shell ────────────────────────────────────────────────────────────────

func newShellCmd(state *RootState) *cobra.Command {
	var check bool
	var input string
	cmd := &cobra.Command{
		Use:               "shell <lab>",
		Short:             "Open a shell in the lab",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeActiveLabs(state),
		PreRunE: func(_ *cobra.Command, args []string) error {
			return validateLabArg(args[0])
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			lab := args[0]
			id := idName(lab)
			ctx := context.Background()

			// Load the ref to get the orch name and the driver that owns this lab.
			ref, err := loadLabRef(ctx, state, id)
			if err != nil {
				return err
			}
			target, err := resolveShellTarget(ctx, state, ref)
			if err != nil {
				return err
			}
			if check {
				if input != "" {
					return fmt.Errorf("use either --check or --input, not both")
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Shell target ready: %s\n", target.AttachCommand)
				return nil
			}
			d, err := driverForRef(state, ref)
			if err != nil {
				return err
			}
			if input != "" {
				if err := sendShellInput(ctx, d, id, target, input); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Sent to shell target: %s\n", target.AttachCommand)
				return nil
			}
			return d.ShellExec(ctx, id, target.Workdir, target.Command)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "Check that the lab shell target is ready without opening it")
	cmd.Flags().StringVar(&input, "input", "", "Send literal input followed by Enter to the lab shell target")
	return cmd
}

// shellInputEnterDelay separates the text from Enter. Codex (0.180.0) makes Enter a
// new line for 120 ms after it handles fast input (PASTE_ENTER_SUPPRESS_WINDOW).
// Claude Code also leaves some prompts unsent without a wait, for a reason not
// known. This is a mitigation: no fixed wait is enough while the agent is busy.
const shellInputEnterDelay = 300 * time.Millisecond

func sendShellInput(ctx context.Context, d driver.Driver, id string, target shellTarget, input string) error {
	if target.SessionName == "" || !target.RequiresTmux {
		return fmt.Errorf("shell --input requires a tmux-backed shell target")
	}
	for i, argv := range [][]string{
		{"tmux", "send-keys", "-l", "-t", target.SessionName, "--", input},
		{"tmux", "send-keys", "-t", target.SessionName, "Enter"},
	} {
		if i > 0 {
			time.Sleep(shellInputEnterDelay)
		}
		var stdout, stderr strings.Builder
		res, err := d.Exec(ctx, id, driver.ExecRequest{
			Argv:   argv,
			Stdout: &stdout,
			Stderr: &stderr,
		})
		if err != nil {
			return fmt.Errorf("shell --input failed: %w", err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("shell --input failed: %s", strings.TrimSpace(stderr.String()))
		}
	}
	return nil
}

// Package cli wires cobra commands and global flags.
package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

// Set at link time by a release (.goreleaser.yaml) and by make build. A plain go
// build keeps these values, which name no release.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildDate = "unknown"
)

const (
	commandGroupLifecycle       = "lifecycle"
	commandGroupLifecyclePhases = "lifecycle-phases"
	commandGroupLabs            = "labs"
	commandGroupRuntime         = "runtime"
	commandGroupUtility         = "utility"
)

// GlobalFlags holds parsed values of PersistentFlags.
type GlobalFlags struct {
	DriverName string
	DryRun     bool
	StateDir   string
	Verbose    bool
}

// RootState is threaded through cobra commands via closures.
type RootState struct {
	Flags         GlobalFlags
	RepoDir       string // Runtime asset root; kept named RepoDir until call sites are renamed.
	Driver        driver.Driver
	Observability observabilityRuntime
	Proxy         proxyRuntime

	dockerMemoryChecked bool

	labScripts         map[string]labScripts // read once per command, by lab
	labScriptsReported bool
	labScriptsUnknown  bool // "cannot tell" was printed
	checksLab          bool // the user asked for a check: say what cannot be told
}

// Execute builds the root command and runs it.
func Execute() {
	if err := newRootCommand(&RootState{}).Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// newRootCommand builds the whole command tree.
func newRootCommand(state *RootState) *cobra.Command {
	root := &cobra.Command{
		Use:           "taxiway",
		Short:         "Taxiway lab operations CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// A command that needs no driver says so with the skipDriver annotation.
			// Only Cobra's own commands are listed by name: Cobra builds them, some
			// of them after this function returns. Suggestions only read files.
			builtin := map[string]bool{"completion": true, "help": true, cobra.ShellCompRequestCmd: true}
			if builtin[cmd.Name()] {
				return nil
			}
			if cmd.Annotations["skipDriver"] == "true" {
				return nil
			}
			return initDriver(state)
		},
	}

	root.PersistentFlags().StringVar(&state.Flags.DriverName, "driver", "", "driver: lima|docker (default: auto)")
	completeValues(root, "driver", "lima", "docker")
	root.PersistentFlags().StringVar(&state.Flags.StateDir, "state-dir", "", "override TAXIWAY_LAB_STATE_DIR")
	root.PersistentFlags().BoolVarP(&state.Flags.Verbose, "verbose", "v", false, "verbose logging")

	// RepoDir is currently the runtime asset root. It no longer follows the
	// caller's working directory; release builds install these assets under
	// ~/.taxiway/runtime by default.
	state.RepoDir = config.RuntimeDir("", Version)

	root.AddCommand(
		newUpCmd(state),
		newPrepareCmd(state),
		newRunCmd(state),
		newCreateCmd(state),
		newBootstrapCmd(state),
		newInstallCmd(state),
		newVerifyCmd(state),
		newGatewayCmd(state),
		newWorkspaceCmd(state),
		newLabAuthCmd(state),
		newStartCmd(state),
		newListCmd(state),
		newRecordCmd(state),
		newShellCmd(state),
		newDoctorCmd(state),
		newDownCmd(state),
		newRmCmd(state),
		newResetCmd(state),
		newInitCmd(state),
		newStatusCmd(state),
		newAccessCmd(state),
		newRepairCmd(state),
		newDestroyCmd(state),
		newCredentialsCmd(state),
		newObserveCmd(state),
		newDescribeCmd(state),
		newVersionCmd(state),
	)
	configureCommandGroups(root)
	configureCompletion(root)
	acceptHelpArgument(root)
	return root
}

// acceptHelpArgument makes "<command> help" the same as "<command> --help". Cobra
// checks the arguments before it selects a driver, and answers ErrHelp with the
// help page and exit code 0. "help" is a reserved lab name. For a command with
// subcommands, "help" can also come before the name of one.
func acceptHelpArgument(parent *cobra.Command) {
	for _, cmd := range parent.Commands() {
		validate := cmd.Args
		if validate == nil {
			validate = cobra.ArbitraryArgs
		}
		cmd.Args = func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && args[0] == "help" && (len(args) == 1 || cmd.HasSubCommands()) {
				return pflag.ErrHelp
			}
			return validate(cmd, args)
		}
		acceptHelpArgument(cmd)
	}
}

func addDryRunFlag(cmd *cobra.Command, state *RootState) {
	cmd.Flags().BoolVar(&state.Flags.DryRun, "dry-run", false, "print operations without executing or changing state")
}

// The first workspace preparation needs the caller's directory. Check it before
// provisioning, rather than reporting a later error.
func validateWorkingDirectory() error {
	dir, err := os.Getwd()
	if err == nil {
		err = sameDirectory(dir, ".")
	}
	if err != nil {
		return fmt.Errorf("current working directory is unavailable; change to an existing directory with cd, then rerun the command: %w", err)
	}
	return nil
}

// sameDirectory catches a deleted working directory on macOS, where os.Getwd
// still returns its former path, and one recreated under the same name.
func sameDirectory(path, current string) error {
	pathInfo, err := os.Stat(path)
	if err != nil {
		return err
	}
	currentInfo, err := os.Stat(current)
	if err != nil {
		return err
	}
	if !os.SameFile(pathInfo, currentInfo) {
		return fmt.Errorf("%s was replaced by another directory", path)
	}
	return nil
}

func topLevelCommandName(cmd *cobra.Command) string {
	for cmd.HasParent() && cmd.Parent().Name() != "taxiway" {
		cmd = cmd.Parent()
	}
	return cmd.Name()
}

func configureCommandGroups(root *cobra.Command) {
	cobra.EnableCommandSorting = false
	root.AddGroup(
		&cobra.Group{ID: commandGroupLifecycle, Title: "Lifecycle:"},
		&cobra.Group{ID: commandGroupLifecyclePhases, Title: "Lifecycle Phases:"},
		&cobra.Group{ID: commandGroupLabs, Title: "Labs:"},
		&cobra.Group{ID: commandGroupRuntime, Title: "Runtime:"},
		&cobra.Group{ID: commandGroupUtility, Title: "Utility:"},
	)
	root.SetHelpCommandGroupID(commandGroupUtility)
	root.SetCompletionCommandGroupID(commandGroupUtility)

	groupByName := map[string]string{
		"up":          commandGroupLifecycle,
		"prepare":     commandGroupLifecycle,
		"run":         commandGroupLifecycle,
		"create":      commandGroupLifecyclePhases,
		"bootstrap":   commandGroupLifecyclePhases,
		"install":     commandGroupLifecyclePhases,
		"verify":      commandGroupLifecyclePhases,
		"gateway":     commandGroupLifecyclePhases,
		"workspace":   commandGroupLifecyclePhases,
		"auth":        commandGroupLifecyclePhases,
		"start":       commandGroupLifecyclePhases,
		"list":        commandGroupLabs,
		"record":      commandGroupLabs,
		"shell":       commandGroupLabs,
		"doctor":      commandGroupLabs,
		"down":        commandGroupLabs,
		"rm":          commandGroupLabs,
		"reset":       commandGroupLabs,
		"init":        commandGroupRuntime,
		"status":      commandGroupRuntime,
		"access":      commandGroupRuntime,
		"repair":      commandGroupRuntime,
		"destroy":     commandGroupRuntime,
		"observe":     commandGroupRuntime,
		"credentials": commandGroupRuntime,
		"describe":    commandGroupUtility,
		"version":     commandGroupUtility,
	}
	for _, cmd := range root.Commands() {
		if groupID := groupByName[cmd.Name()]; groupID != "" {
			cmd.GroupID = groupID
		}
	}
}

// initDriver selects and configures the driver, applying dry-run wrapping.
func initDriver(state *RootState) error {
	name, err := selectDriverName(state.Flags.DriverName)
	if err != nil {
		return err
	}

	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)

	var d driver.Driver
	switch name {
	case "lima":
		if _, err := exec.LookPath("limactl"); err != nil {
			return fmt.Errorf("--driver=lima requested but limactl is not on PATH")
		}
		d = driver.NewLimaDriver(stateDir)
	case "docker":
		if _, err := exec.LookPath("docker"); err != nil {
			return fmt.Errorf("--driver=docker requested but docker is not on PATH")
		}
		d = driver.NewDockerDriver(stateDir)
	default:
		return fmt.Errorf("unknown driver %q — valid values: lima, docker", name)
	}

	if state.Flags.DryRun {
		d = driver.NewDryRun(d)
	}

	state.Driver = d
	return nil
}

// selectDriverName resolves the requested driver. An empty value means auto:
// prefer Lima when available, then Docker.
func selectDriverName(requested string) (string, error) {
	name := requested
	if name == "" {
		name = os.Getenv("LAB_DRIVER")
	}
	if name != "" {
		return name, nil
	}
	if _, err := exec.LookPath("limactl"); err == nil {
		return "lima", nil
	}
	if _, err := exec.LookPath("docker"); err == nil {
		return "docker", nil
	}
	return "", fmt.Errorf("no lab driver found — install Lima or Docker, or pass --driver")
}

// newDriverByName instantiates a driver by name without auto-detection.
// Used by printList to query runtime state for labs regardless of the
// driver currently selected for the session.
func newDriverByName(name, stateDir string) (driver.Driver, error) {
	switch name {
	case "lima":
		return driver.NewLimaDriver(stateDir), nil
	case "docker":
		return driver.NewDockerDriver(stateDir), nil
	default:
		return nil, fmt.Errorf("unknown driver %q — valid values: lima, docker", name)
	}
}

// idName returns the runtime-scoped driver identifier for a lab.
func idName(lab string) string {
	return config.RuntimeIDOf(lab)
}

// limaYAMLTemplate returns the standard lima yaml template path.
func limaYAMLTemplate(repoDir string) string {
	return filepath.Join(repoDir, "infra", "lima", "agent-lab.yaml.tmpl")
}

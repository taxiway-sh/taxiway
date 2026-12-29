package cli

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/spf13/cobra"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/discover"
)

// completeOrchestrators completes from available orchestrators (orchestrators/*/install.sh).
func completeOrchestrators(state *RootState) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) != 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		names, err := discover.Orchestrators(state.RepoDir)
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}

// completeProfiles completes from orchestrators/<type>/profiles. The type is the
// one given with --type, else the lab's saved one, else the default of --type.
func completeProfiles(state *RootState) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
		// `run` has no --type: the type stays empty without a saved lab.
		orch, _ := cmd.Flags().GetString("type")
		if !cmd.Flags().Changed("type") && len(args) > 0 {
			stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
			if saved, ok, err := config.ReadLabRef(stateDir, idName(args[0])); err == nil && ok && saved.Orch != "" {
				orch = saved.Orch
			}
		}
		if orch == "" {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		dir := profilesDir(state.RepoDir, orch)
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		var names []string
		for _, entry := range entries {
			name := entry.Name()
			if config.ValidateOrchName(name) != nil {
				continue // --profile refuses it
			}
			// A link to a folder is a profile too.
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.IsDir() {
				names = append(names, name)
			}
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}

// completeValues completes a flag from a closed list.
func completeValues(cmd *cobra.Command, flag string, values ...string) {
	_ = cmd.RegisterFlagCompletionFunc(flag, cobra.FixedCompletions(values, cobra.ShellCompDirectiveNoFileComp))
}

// completionHelp explains how to install the script of each supported shell. The
// lines that start with a tab are commands, also in docs/reference/configuration.md.
var completionHelp = map[string]string{
	"bash": `Generate the completion script for Bash 4.2 or later. macOS ships Bash 3.2, which
is too old.

The script needs the bash-completion package, version 2.2 or later, loaded when
the shell starts. Many Linux distributions already load it. If yours does not,
add this line to ~/.bashrc, with the path that your package manager gives, and
open a new shell:

	. /usr/share/bash-completion/bash_completion

On macOS, add it also to the file that a new terminal reads: ~/.bash_profile, or
~/.bash_login if you only have that one. A new ~/.bash_profile makes Bash ignore
~/.profile, so copy into it the settings you need. Do not add the line to
~/.profile: other shells read it and fail.

To try completion in the current shell:

	source <(taxiway completion bash)

To install it for every new shell:

	mkdir -p ~/.local/share/bash-completion/completions
	taxiway completion bash > ~/.local/share/bash-completion/completions/taxiway.bash

bash-completion reads this folder by itself. If you set BASH_COMPLETION_USER_DIR,
use the completions folder of one of its directories instead; otherwise, if you
set XDG_DATA_HOME, use $XDG_DATA_HOME/bash-completion/completions.

After the installation, open a new shell, type "taxiway " and press Tab twice:
the commands are listed.
`,
	"zsh": `Generate the completion script for Zsh.

To try completion in the current shell:

	autoload -U compinit && compinit
	source <(taxiway completion zsh)

To install it for every new shell:

	mkdir -p ~/.zsh/completions
	taxiway completion zsh > ~/.zsh/completions/_taxiway

Then add these lines to ~/.zshrc. fpath lists the folders where Zsh looks for
completion scripts, and compinit loads what it finds there. If ~/.zshrc already
runs compinit or loads Oh My Zsh, add only the first line, before that:

	fpath=(~/.zsh/completions $fpath)
	autoload -U compinit && compinit

After the installation, open a new shell, type "taxiway " and press Tab: the
commands are listed.
`,
	"fish": `Generate the completion script for Fish.

To try completion in the current shell:

	taxiway completion fish | source

To install it for every new shell:

	mkdir -p ~/.config/fish/completions
	taxiway completion fish > ~/.config/fish/completions/taxiway.fish

Fish reads this folder by itself. If you set XDG_CONFIG_HOME, use
$XDG_CONFIG_HOME/fish/completions instead.

After the installation, open a new shell, type "taxiway " and press Tab: the
commands are listed.
`,
}

// configureCompletion keeps Cobra's generators for the supported shells, with
// our own instructions. Taxiway has no Windows release, hence no PowerShell.
func configureCompletion(root *cobra.Command) {
	root.InitDefaultCompletionCmd()
	completion, _, _ := root.Find([]string{"completion"})
	// Without it, Cobra answers an unknown shell with the help and exit code 0.
	completion.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	for _, shell := range slices.Clone(completion.Commands()) {
		help, ok := completionHelp[shell.Name()]
		if !ok {
			completion.RemoveCommand(shell)
			continue
		}
		shell.Long = help
		shell.Annotations = map[string]string{"skipDriver": "true"}
	}
}

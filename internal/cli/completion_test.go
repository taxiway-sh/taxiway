package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"github.com/taxiway-sh/taxiway/internal/config"
)

// buildCompletionState creates a minimal RootState with orchestrators and active labs
// in a temp dir.
func buildCompletionState(t *testing.T) (*RootState, string) {
	t.Helper()
	tmp := t.TempDir()

	// Two orchestrators with install.sh
	for _, orch := range []string{"codex", "gastown"} {
		dir := filepath.Join(tmp, "orchestrators", orch)
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "install.sh"), []byte("#!/bin/bash\n"), 0755))
	}

	// Two active lab directories (lab name, no taxiway- prefix) with created_at sentinel.
	stateDir := filepath.Join(tmp, ".lab-state")
	for _, lab := range []string{"codex", "gastown"} {
		dir := filepath.Join(stateDir, lab)
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "created_at"), []byte("2026-01-01T00:00:00Z"), 0644))
		require.NoError(t, config.WriteLabRef(stateDir, lab, config.LabRef{Lab: lab, Orch: lab, Driver: "mock"}))
	}

	state := &RootState{
		RepoDir: tmp,
		Flags:   GlobalFlags{StateDir: stateDir},
	}
	return state, tmp
}

func TestCompleteOrchestrators(t *testing.T) {
	state, _ := buildCompletionState(t)
	fn := completeOrchestrators(state)

	// First arg completion — should return orchestrators
	names, directive := fn(&cobra.Command{}, []string{}, "")
	require.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
	require.Equal(t, []string{"codex", "gastown"}, names)

	// Second arg — already have one arg, no more completions
	names2, directive2 := fn(&cobra.Command{}, []string{"codex"}, "")
	require.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive2)
	require.Nil(t, names2)
}

func TestCreateTypeFlagCompletesOrchestrators(t *testing.T) {
	state, _ := buildCompletionState(t)
	cmd := newCreateCmd(state)

	fn, ok := cmd.GetFlagCompletionFunc("type")
	require.True(t, ok)

	names, directive := fn(cmd, []string{}, "")
	require.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
	require.Equal(t, []string{"codex", "gastown"}, names)
}

func TestCompleteActiveLabs(t *testing.T) {
	state, _ := buildCompletionState(t)
	fn := completeActiveLabs(state)

	// First arg completion — should return active labs (stripped of prefix)
	names, directive := fn(&cobra.Command{}, []string{}, "")
	require.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
	require.Equal(t, []string{"codex", "gastown"}, names)

	// Second arg — no more completions
	names2, directive2 := fn(&cobra.Command{}, []string{"gastown"}, "")
	require.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive2)
	require.Nil(t, names2)
}

func TestCompletionCommand(t *testing.T) {
	root := &cobra.Command{Use: "taxiway", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(&cobra.Command{Use: "version", Run: func(*cobra.Command, []string) {}})
	var out bytes.Buffer
	root.SetOut(&out)
	configureCompletion(root)
	run := func(args ...string) (string, error) {
		out.Reset()
		root.SetArgs(append([]string{"completion"}, args...))
		err := root.Execute()
		return out.String(), err
	}
	completion, _, err := root.Find([]string{"completion"})
	require.NoError(t, err)
	page, err := os.ReadFile("../../docs/reference/configuration.md")
	require.NoError(t, err)
	_, section, ok := strings.Cut(string(page), "\n## Shell Completion\n")
	require.True(t, ok)
	section, _, _ = strings.Cut(section, "\n## ")
	makefile, err := os.ReadFile("../../Makefile")
	require.NoError(t, err)

	// What both texts say outside the commands: versions, start-up files, folders.
	said := map[string][]string{
		"bash": {
			"Bash 4.2 or later", "version 2.2 or later", "this line to ~/.bashrc,",
			"~/.bash_profile, or ~/.bash_login if you only have that one", "Do not add the line to ~/.profile",
			"BASH_COMPLETION_USER_DIR", "$XDG_DATA_HOME/bash-completion/completions",
		},
		"zsh":  {"~/.zshrc", "add only the first line, before that"},
		"fish": {"$XDG_CONFIG_HOME/fish/completions"},
	}
	plain := func(text string) string {
		return strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " ")
	}
	files := map[string]string{
		"bash": "/.local/share/bash-completion/completions/taxiway.bash",
		"zsh":  "/.zsh/completions/_taxiway",
		"fish": "/.config/fish/completions/taxiway.fish",
	}
	require.Len(t, completion.Commands(), len(files))
	for _, shell := range completion.Commands() {
		name := shell.Name()
		file, ok := files[name]
		require.True(t, ok, name)
		require.Equal(t, "true", shell.Annotations["skipDriver"], "a script is generated without Docker or Lima")

		help := shell.Long
		require.Contains(t, help, "\tmkdir -p ~"+path.Dir(file)+"\n\ttaxiway completion "+name+" > ~"+file+"\n")
		require.Contains(t, help, "press Tab")
		require.NotContains(t, help, "brew")
		// The help and the documentation give the same commands, in the same order.
		var helpCommands, docsCommands []string
		for _, line := range strings.Split(help, "\n") {
			if command, ok := strings.CutPrefix(line, "\t"); ok {
				helpCommands = append(helpCommands, command)
			}
		}
		_, steps, ok := strings.Cut(section, "\n### "+strings.ToUpper(name[:1])+name[1:]+"\n")
		require.True(t, ok, name)
		steps, _, _ = strings.Cut(steps, "\n### ")
		for _, text := range said[name] {
			require.Contains(t, plain(help), text)
			require.Contains(t, plain(steps), text)
		}
		inBlock := false
		for _, line := range strings.Split(steps, "\n") {
			if strings.HasPrefix(line, "```") {
				inBlock = !inBlock
			} else if inBlock {
				docsCommands = append(docsCommands, line)
			}
		}
		require.Equal(t, docsCommands, helpCommands, name)
		require.Contains(t, string(makefile), "taxiway completion "+name+" > \"$$HOME"+file+"\"")

		script, err := run(name)
		require.NoError(t, err)
		require.Contains(t, script, "__taxiway_debug")
	}

	help, err := run()
	require.NoError(t, err)
	require.NotContains(t, help, "powershell")
	_, err = run("powershell")
	require.ErrorContains(t, err, `unknown command "powershell"`)
}

// The real command line, on a machine with neither Docker nor Lima.
func TestCompletionNeedsNoDriver(t *testing.T) {
	t.Setenv("TAXIWAY_TEST_NO_DRIVER", "1")
	t.Setenv("LAB_DRIVER", "")
	require.Contains(t, runTaxiwayHelp(t, "completion", "bash", "--help"), "~/.bashrc")
	require.NotContains(t, runTaxiwayHelp(t, "completion"), "powershell")
	require.Contains(t, runTaxiwayHelp(t, "completion", "bash"), "__taxiway_debug")
	require.Contains(t, runTaxiwayHelp(t, "__complete", ""), "\nstatus\t")

	cmd := exec.Command(os.Args[0], "-test.run=^TestTaxiwayHelpProcess$", "--", "list")
	cmd.Env = append(os.Environ(), "TAXIWAY_TEST_HELP_PROCESS=1")
	out, err := cmd.CombinedOutput()
	require.Error(t, err)
	require.Contains(t, string(out), "no lab driver found", "this machine must have no driver")
}

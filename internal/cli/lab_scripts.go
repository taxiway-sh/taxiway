package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

// A lab mounts Taxiway's scripts when it is created or started. An update puts a new
// runtime directory in place of the former one, so a lab that runs meanwhile sees
// empty directories, or former scripts from a cache, until it is started again.

const (
	labScriptsTimeout       = 10 * time.Second
	labScriptsStatusTimeout = 5 * time.Second // for all labs together

	labScriptsEnd = "taxiway-scripts-end"
	// The empty line ends what a login profile may have printed. The last line tells a
	// complete answer from an empty one.
	labScriptsCommand = `cd "$1" || exit 1
shift
echo
for folder do
  [ -d "$folder" ] || continue
  find "$folder" -type f -name '*.sh' -exec sha256sum {} + || exit 1
done
echo ` + labScriptsEnd
)

// labScripts maps each script, by its path under the runtime directory, to its SHA-256.
type labScripts struct {
	inLab     map[string]string
	installed map[string]string
	err       error // the lab did not answer in time
}

func (s labScripts) missing() bool { return len(s.inLab) == 0 }
func (s labScripts) differ() bool  { return !maps.Equal(s.inLab, s.installed) }

// errLabScriptsNotMounted is the answer of a driver that has no guest.
var errLabScriptsNotMounted = errors.New("the driver mounts no scripts")

func labScriptFolders(orch string) []string {
	return []string{"infra", "agents", "orchestrators/" + orch}
}

// inspectLabScripts is replaced in tests.
var inspectLabScripts = readLabScripts

// readLabScripts only reads: it changes nothing in the lab. A guest that hangs does
// not hold the command longer than the timeout.
func readLabScripts(ctx context.Context, d driver.Driver, repoDir string, ref config.LabRef, timeout time.Duration) (labScripts, error) {
	if d.Name() == "mock" {
		return labScripts{}, errLabScriptsNotMounted
	}
	installed, err := installedLabScripts(repoDir, ref.Orch)
	if err != nil {
		return labScripts{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type answer struct {
		inLab map[string]string
		err   error
	}
	done := make(chan answer, 1)
	out := labOutput{limit: labOutputLimit}
	go func() {
		res, err := d.Exec(ctx, idName(ref.Lab), driver.ExecRequest{
			Workdir:  "/",
			Argv:     append([]string{"sh", "-c", labScriptsCommand, "sh", LabRepoRoot}, labScriptFolders(ref.Orch)...),
			Stdout:   &out,
			ReadOnly: true,
		})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("the lab's scripts cannot be read: exit code %d", res.ExitCode)
		}
		if err != nil {
			done <- answer{err: err}
			return
		}
		inLab, err := parseLabScripts(out.String())
		done <- answer{inLab, err}
	}()
	select {
	case got := <-done:
		if got.err != nil && ctx.Err() != nil {
			return labScripts{}, ctx.Err() // the driver reports how its command was stopped
		}
		return labScripts{inLab: got.inLab, installed: installed}, got.err
	case <-ctx.Done():
		return labScripts{}, ctx.Err()
	}
}

func parseLabScripts(out string) (map[string]string, error) {
	scripts := map[string]string{}
	complete := false
	for _, line := range strings.Split(out, "\n") {
		if line == labScriptsEnd {
			complete = true
			continue
		}
		if sum, name, ok := strings.Cut(line, "  "); ok && len(sum) == hex.EncodedLen(sha256.Size) {
			scripts[name] = sum
		}
	}
	if !complete {
		return nil, errors.New("the lab's answer about its scripts is not complete")
	}
	return scripts, nil
}

func installedLabScripts(repoDir, orch string) (map[string]string, error) {
	scripts := map[string]string{}
	for _, folder := range labScriptFolders(orch) {
		// The mount follows a link too.
		root, err := filepath.EvalSymlinks(filepath.Join(repoDir, filepath.FromSlash(folder)))
		if err != nil {
			return nil, fmt.Errorf("read the installed scripts: %w", err)
		}
		err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.Type().IsRegular() || !strings.HasSuffix(file, ".sh") {
				return nil
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			scripts[path.Join(folder, filepath.ToSlash(rel))] = hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read the installed scripts: %w", err)
		}
	}
	return scripts, nil
}

// labScriptsOnce reads a lab's scripts once per command. Only one failure is kept, a
// timeout, so that a guest that hangs delays the command once. After another one, the
// lab is asked again: it may not have run yet.
func (state *RootState) labScriptsOnce(ctx context.Context, ref config.LabRef) (labScripts, error) {
	if scripts, ok := state.labScripts[ref.Lab]; ok {
		return scripts, scripts.err
	}
	d, err := driverForRef(state, ref)
	if err != nil {
		return labScripts{}, err
	}
	scripts, err := inspectLabScripts(ctx, d, state.RepoDir, ref, labScriptsTimeout)
	if errors.Is(err, context.DeadlineExceeded) {
		scripts = labScripts{err: err}
	} else if err != nil {
		return labScripts{}, err
	}
	if state.labScripts == nil {
		state.labScripts = map[string]labScripts{}
	}
	state.labScripts[ref.Lab] = scripts
	return scripts, scripts.err
}

// checkLabScript stops a command whose script is missing in the running lab, and only
// warns when the lab has other scripts than the installed ones: it still works, for
// example when it was created from another runtime directory. It says nothing when the
// comparison cannot be made, except to a command that checks the lab.
func checkLabScript(ctx context.Context, state *RootState, ref config.LabRef, labScript string, w io.Writer) error {
	if state.Flags.DryRun {
		return nil
	}
	scripts, err := state.labScriptsOnce(ctx, ref)
	if err != nil {
		if state.checksLab && !state.labScriptsReported && !errors.Is(err, errLabScriptsNotMounted) && labRuns(ctx, state, ref) {
			state.labScriptsReported = true
			fmt.Fprintf(w, "  WARN cannot tell whether lab %q has the installed Taxiway scripts\n", ref.Lab)
		}
		return nil
	}
	name := strings.TrimPrefix(labScript, LabRepoRoot+"/")
	if _, inLab := scripts.inLab[name]; !inLab && scripts.installed[name] != "" {
		return fmt.Errorf("%s is missing in the lab: %s", name, labScriptsMessage(state, ref.Lab, scripts))
	}
	warnLabScripts(state, ref, scripts, w)
	return nil
}

// warnLabScriptsOutdated tells the user of a command that may have run no script.
func warnLabScriptsOutdated(ctx context.Context, state *RootState, ref config.LabRef, w io.Writer) {
	if state.Flags.DryRun {
		return
	}
	if scripts, err := state.labScriptsOnce(ctx, ref); err == nil {
		warnLabScripts(state, ref, scripts, w)
	}
}

func warnLabScripts(state *RootState, ref config.LabRef, scripts labScripts, w io.Writer) {
	if state.labScriptsReported || !scripts.differ() {
		return
	}
	state.labScriptsReported = true
	fmt.Fprintf(w, "  WARN %s\n", labScriptsMessage(state, ref.Lab, scripts))
}

func labScriptsMessage(state *RootState, lab string, scripts labScripts) string {
	if scripts.missing() {
		return fmt.Sprintf("lab %q no longer sees Taxiway's scripts, usually because Taxiway was updated while the lab was running; %s",
			lab, labRestartAdvice(state, lab))
	}
	return fmt.Sprintf("lab %q runs with other Taxiway scripts than the installed ones, usually because Taxiway was updated while the lab was running; to use the installed ones, %s. A lab created from another runtime directory keeps the scripts of that directory",
		lab, labRestartAdvice(state, lab))
}

func labRestartAdvice(state *RootState, lab string) string {
	command := taxiwayCommand(state)
	return fmt.Sprintf("run: %s down %s, then: %s up %s (\"down\" stops the agents of the lab)", command, lab, command, lab)
}

func labRuns(ctx context.Context, state *RootState, ref config.LabRef) bool {
	d, err := driverForRef(state, ref)
	if err != nil {
		return false
	}
	running, err := d.Running(ctx, idName(ref.Lab))
	return err == nil && running
}

// statusLabScripts returns what `taxiway status` says about each running lab, by name.
// The labs are asked at the same time, so that one slow guest delays the others little.
func statusLabScripts(ctx context.Context, state *RootState, stateDir string, rows []labRuntimeRow) map[string]string {
	type message struct{ lab, text string }
	messages := make(chan message, len(rows))
	for _, row := range rows {
		go func() {
			text := ""
			defer func() { messages <- message{row.lab, text} }()
			if row.err != nil || row.runtime != "running" {
				return
			}
			d := state.Driver
			if d == nil || d.Name() != row.driver {
				var err error
				if d, err = newDriverByName(row.driver, stateDir); err != nil {
					return
				}
			}
			ref := config.LabRef{Lab: row.lab, Orch: row.orch, Driver: row.driver}
			scripts, err := inspectLabScripts(ctx, d, state.RepoDir, ref, labScriptsStatusTimeout)
			if err == nil && scripts.differ() {
				text = labScriptsMessage(state, row.lab, scripts)
			}
		}()
	}
	found := map[string]string{}
	for range rows {
		if got := <-messages; got.text != "" {
			found[got.lab] = got.text
		}
	}
	return found
}

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

const (
	e2eRunRootPrefix = "taxiway-cli-e2e-tests-"
	e2eRunLock       = "run.lock"
)

// errE2EWithoutDocker means that runs have ended, but Docker cannot tell what they left.
var errE2EWithoutDocker = errors.New("no answer from Docker, or LAB_NO_DOCKER is set")

var e2eContextID = regexp.MustCompile(`^[0-9a-f]{8}$`)

// lockE2ERun marks a run as alive until the returned file is closed and every command
// that the run started has ended: they inherit the open file, and the lock with it. A
// command that outlives a killed test may have created nothing yet, so without this a
// cleanup would find nothing and forget the run. The kernel frees the lock when the last
// of them ends, however it ends. The file gets its name once it is locked, so a run is
// never seen marked but unlocked. It records the Docker daemon of the run: with another
// one, a cleanup would find nothing and take the run for clean.
func lockE2ERun(root, daemon string) (*os.File, error) {
	path := filepath.Join(root, e2eRunLock)
	// os.OpenFile would close the file in the commands that the run starts.
	fd, err := syscall.Open(path+".new", syscall.O_CREAT|syscall.O_RDWR, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path + ".new", Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if _, err := file.WriteString(daemon); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := os.Rename(path+".new", path); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// e2eDockerDaemon identifies the Docker daemon in use. It is empty when the E2E tests
// are skipped for want of Docker.
func e2eDockerDaemon() string {
	if os.Getenv("LAB_NO_DOCKER") != "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ID}}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// takeDeadE2ERun locks a run that has ended. Otherwise it tells why the run is left, or
// gives no reason when another cleanup has just removed the run. The commands of the
// cleanup do not inherit this lock.
func takeDeadE2ERun(root string) (*os.File, string) {
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil, ""
	}
	if err != nil || !info.IsDir() {
		return nil, "it is not a folder that can be read"
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Getuid() {
		return nil, "it belongs to another user"
	}
	file, err := os.Open(filepath.Join(root, e2eRunLock))
	if os.IsNotExist(err) {
		if _, err := os.Lstat(root); os.IsNotExist(err) {
			return nil, ""
		}
		return nil, "it has no " + e2eRunLock + ", so nothing tells whether it has ended"
	}
	if err != nil {
		return nil, err.Error()
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, "it is in progress, or a process that it started still runs; to find it, run: lsof " + file.Name()
	}
	return file, ""
}

// e2eReaper removes what killed E2E runs left in Docker and in their folder. It leaves
// whatever it cannot attribute to them with certainty, and says so.
type e2eReaper struct {
	w io.Writer
	// listOnly removes nothing and names what would be removed.
	listOnly bool
}

// reap looks at the runs in tmpDir. It fails when something of a run that has ended is
// left, other than its proxy. Runs that may not have ended are only named.
func (r e2eReaper) reap(tmpDir string) error {
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	daemon := ""
	var failures []error
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), e2eRunRootPrefix) {
			continue
		}
		root := filepath.Join(tmpDir, entry.Name())
		lock, reason := takeDeadE2ERun(root)
		if lock == nil {
			if reason != "" {
				fmt.Fprintf(r.w, "Left the E2E run %s: %s\n", root, reason)
			}
			continue
		}
		if daemon == "" {
			if daemon = e2eDockerDaemon(); daemon == "" {
				_ = lock.Close()
				return errE2EWithoutDocker
			}
		}
		recorded, err := io.ReadAll(lock)
		if err == nil && string(recorded) != daemon {
			err = errors.New("left, it did not run with the current Docker daemon, or did not record which one")
		}
		if err == nil {
			err = r.reapRun(ctx, root)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root, err))
		}
		_ = lock.Close()
	}
	return errors.Join(failures...)
}

func (r e2eReaper) reapRun(ctx context.Context, root string) error {
	// Every scenario must be known before anything is removed.
	ids, err := e2eScenarioIDs(root)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := e2eLeftResources(ctx, id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if err := r.removeResources(ctx, id); err != nil {
			return err
		}
	}
	// No command of the run is left, but the Docker daemon can still finish what one had
	// asked for. The files that name the resources stay until none is left.
	for _, id := range ids {
		left, err := e2eLeftResources(ctx, id)
		if err != nil {
			return err
		}
		if len(left) > 0 && !r.listOnly {
			return fmt.Errorf("resources of this run have appeared during the cleanup: %s", strings.Join(left, ", "))
		}
	}
	for _, id := range ids {
		var commands []string
		container, network, err := e2eProxyLeft(ctx, id)
		if err != nil {
			return err
		}
		if container {
			commands = append(commands, "docker rm -f "+e2eProxyName(id))
		}
		if network {
			commands = append(commands, "docker network rm "+e2eProxyName(id)+"_default")
		}
		if len(commands) > 0 {
			fmt.Fprintf(r.w, "The proxy of an interrupted E2E run is left; to remove it, run: %s\n", strings.Join(commands, " && "))
		}
	}
	if r.listOnly {
		fmt.Fprintf(r.w, "Would remove the folder of an interrupted E2E run: %s\n", root)
		return nil
	}
	if err := removeE2ERunFolder(ctx, root, ids); err != nil {
		return err
	}
	fmt.Fprintf(r.w, "Removed the leftovers of an interrupted E2E run: %s\n", root)
	return nil
}

// removeE2ERunFolder deletes the files of a run once Docker holds nothing of it. A
// deletion that fails or is cut can be tried again. The scenarios are first renamed as
// a whole, since a folder left without its context id would look like one that may
// still own resources. The mark of the run goes last.
func removeE2ERunFolder(ctx context.Context, root string, ids map[string]string) error {
	for scenario, id := range ids {
		if err := deleteE2ELabs(ctx, filepath.Join(scenario, ".lab-state"), id); err != nil {
			return err
		}
	}
	if err := os.Rename(filepath.Join(root, "scenarios"), filepath.Join(root, "cleaned")); err != nil && !os.IsNotExist(err) {
		return err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil // another cleanup has just finished this one
	}
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		if entry.Name() != e2eRunLock {
			failures = append(failures, os.RemoveAll(filepath.Join(root, entry.Name())))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	return os.RemoveAll(root)
}

// deleteE2ELabs deletes the state of the scenario's labs. On native Linux, some files in
// the folders that a lab shares belong to the lab's user, and the host user may not
// delete them. The driver then does, as for any lab: it mounts these folders alone, and
// follows no symbolic link. It knows a lab by its short name, while the folders are under
// the full one. The state directory of a lab does not name its context, so the ids must be
// computed in the context of the scenario: outside it, they are those of the user's own
// labs.
func deleteE2ELabs(ctx context.Context, stateDir, id string) error {
	entries, err := os.ReadDir(stateDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for name, value := range map[string]string{"TAXIWAY_CONTEXT": "e2e", "TAXIWAY_CONTEXT_ID": id} {
		former, found := os.LookupEnv(name)
		if err := os.Setenv(name, value); err != nil {
			return err
		}
		defer func() {
			if found {
				_ = os.Setenv(name, former)
			} else {
				_ = os.Unsetenv(name)
			}
		}()
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		lab := config.RuntimeIDOf(entry.Name())
		if !strings.HasPrefix(lab, "taxiway-e2e-"+id+"-") {
			return fmt.Errorf("left, lab %s is not one of E2E scenario %s", lab, id)
		}
		dir, driverDir := filepath.Join(stateDir, entry.Name()), filepath.Join(stateDir, config.LabDirOf(lab))
		if err := os.RemoveAll(dir); err == nil {
			continue
		} else if !errors.Is(err, os.ErrPermission) {
			return err
		}
		// The cleanup pulls no image.
		if err := exec.CommandContext(ctx, "docker", "image", "inspect", driver.DefaultDockerImage).Run(); err != nil {
			return fmt.Errorf("left, only a container can delete the files of the lab's user in %s, and the image %s is not available: %w", dir, driver.DefaultDockerImage, err)
		}
		if dir != driverDir {
			if err := os.RemoveAll(driverDir); err != nil {
				return err
			}
			if err := os.Rename(dir, driverDir); err != nil {
				return err
			}
		}
		if err := driver.NewDockerDriver(stateDir).Delete(ctx, lab); err != nil {
			return fmt.Errorf("left, the files of the lab's user in %s: %w", driverDir, err)
		}
	}
	return nil
}

func (r e2eReaper) removeResources(ctx context.Context, id string) error {
	// Containers first: they hold the volumes and networks.
	for _, step := range []struct {
		kind   string
		remove []string
	}{
		{"container", []string{"rm", "-f", "-v"}},
		{"volume", []string{"volume", "rm"}},
		{"network", []string{"network", "rm"}},
	} {
		names, _, err := e2eResources(ctx, step.kind, id)
		if err != nil {
			return err
		}
		for _, name := range names {
			if r.listOnly {
				fmt.Fprintf(r.w, "Would remove %s %s\n", step.kind, name)
				continue
			}
			if step.kind == "network" {
				// The run's own proxy stays, and would keep the network in use. Any other
				// running container that is attached makes the removal fail.
				_ = exec.CommandContext(ctx, "docker", "network", "disconnect", "-f", name, e2eProxyName(id)).Run()
			}
			if out, err := exec.CommandContext(ctx, "docker", append(step.remove, name)...).CombinedOutput(); err != nil {
				return fmt.Errorf("docker %s %s: %w\n%s", strings.Join(step.remove, " "), name, err, out)
			}
		}
	}
	return nil
}

// e2eLeftResources names what a scenario still owns, and fails for a resource that
// seems to be the scenario's but whose labels do not say so.
func e2eLeftResources(ctx context.Context, id string) ([]string, error) {
	var left []string
	for _, kind := range []string{"container", "volume", "network"} {
		owned, unclear, err := e2eResources(ctx, kind, id)
		if err != nil {
			return nil, err
		}
		if len(unclear) > 0 {
			return nil, fmt.Errorf("left, their labels do not say that this run owns them: %s %s", kind, strings.Join(unclear, ", "))
		}
		for _, name := range owned {
			left = append(left, kind+" "+name)
		}
	}
	return left, nil
}

// e2eScenarioIDs gives the context id of every scenario folder of a run.
func e2eScenarioIDs(root string) (map[string]string, error) {
	var scenarios []string
	tests, err := os.ReadDir(filepath.Join(root, "scenarios"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, test := range tests {
		dir := filepath.Join(root, "scenarios", test.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			scenarios = append(scenarios, filepath.Join(dir, entry.Name()))
		}
	}
	ids := map[string]string{}
	for _, scenario := range scenarios {
		data, err := os.ReadFile(filepath.Join(scenario, ".context-id"))
		if err != nil {
			return nil, fmt.Errorf("left, a scenario has no known context: %w", err)
		}
		id := strings.TrimSpace(string(data))
		if !e2eContextID.MatchString(id) {
			return nil, fmt.Errorf("left, a scenario has no known context: %s", scenario)
		}
		ids[scenario] = id
	}
	return ids, nil
}

// endE2ERun deletes the folder of a run that ends normally, once the run has closed its
// lock. It fails, and leaves the folder for the next cleanup, when a command of the run
// is still at work or Docker still holds something of the run.
func endE2ERun(root, daemon string) error {
	lock, reason := takeDeadE2ERun(root)
	if lock == nil && reason == "" {
		return nil
	}
	if lock == nil {
		return errors.New(reason)
	}
	defer lock.Close()
	if e2eDockerDaemon() != daemon {
		return errors.New("the Docker daemon is no longer the one that the run started with")
	}
	ids, err := e2eScenarioIDs(root)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, id := range ids {
		if daemon == "" {
			break // every scenario was skipped
		}
		left, err := e2eLeftResources(ctx, id)
		if err != nil {
			return err
		}
		container, network, err := e2eProxyLeft(ctx, id)
		if err != nil {
			return err
		}
		if container || network {
			left = append(left, "proxy "+e2eProxyName(id))
		}
		if len(left) > 0 {
			return fmt.Errorf("it still has %s", strings.Join(left, ", "))
		}
	}
	return removeE2ERunFolder(ctx, root, ids)
}

func e2eProxyLeft(ctx context.Context, id string) (container, network bool, err error) {
	containers, err := e2eListed(ctx, "container", id)
	if err != nil {
		return false, false, err
	}
	networks, err := e2eListed(ctx, "network", id)
	if err != nil {
		return false, false, err
	}
	for _, fields := range containers {
		container = container || fields[0] == e2eProxyName(id)
	}
	for _, fields := range networks {
		network = network || fields[0] == e2eProxyName(id)+"_default"
	}
	return container, network, nil
}

func e2eProxyName(id string) string { return "taxiway-e2e-" + id + "-proxy" }

// e2eResources names the resources that an E2E scenario owns: Taxiway's labels say so,
// or for those that Compose creates, the project that Compose records. A resource that
// has the id of the scenario without such a label, or with labels that disagree, is
// unclear. The proxy and its network have no label yet and are in neither list.
func e2eResources(ctx context.Context, kind, id string) (owned, unclear []string, err error) {
	resources, err := e2eListed(ctx, kind, id)
	if err != nil {
		return nil, nil, err
	}
	prefix := "taxiway-e2e-" + id + "-"
	for _, fields := range resources {
		name, runtime, runtimeID, project := fields[0], fields[1], fields[2], fields[3]
		labelled := runtime == "e2e" && runtimeID == id
		composed := strings.HasPrefix(project, prefix)
		switch {
		case labelled && (composed || project == ""), composed && runtime == "" && runtimeID == "":
			owned = append(owned, name)
		case name == e2eProxyName(id), name == e2eProxyName(id)+"_default":
		case labelled, composed, runtimeID == id, strings.Contains(name, prefix):
			unclear = append(unclear, name)
		}
	}
	return owned, unclear, nil
}

// e2eListed gives the name, the two Taxiway labels and the Compose project of every
// resource of a kind. The id of the scenario only appears in errors.
func e2eListed(ctx context.Context, kind, id string) ([][]string, error) {
	args, name := []string{kind, "ls"}, "{{.Name}}"
	if kind == "container" {
		args, name = []string{"ps", "-a"}, "{{.Names}}"
	}
	format := name
	for _, label := range []string{contextLabel, contextIDLabel, "com.docker.compose.project"} {
		format += "\t{{.Label \"" + label + "\"}}"
	}
	out, err := exec.CommandContext(ctx, "docker", append(args, "--format", format)...).Output()
	if err != nil {
		return nil, fmt.Errorf("list the %ss of E2E scenario %s: %w", kind, id, err)
	}
	var resources [][]string
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("list the %ss of E2E scenario %s: unexpected line %q", kind, id, line)
		}
		resources = append(resources, fields)
	}
	return resources, nil
}

// fakeReaperDocker lists resources from files, one line each, and removes the named line.
func fakeReaperDocker(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	t.Setenv("FAKE_REAPER", dir)
	t.Setenv("LAB_NO_DOCKER", "")
	writeFakeDocker(t, `#!/bin/sh
PATH=/usr/bin:/bin
list() { [ ! -e "$FAKE_REAPER/$1" ] || cat "$FAKE_REAPER/$1"; }
drop() {
    grep -v "^$2	" "$FAKE_REAPER/$1" >"$FAKE_REAPER/new"
    mv "$FAKE_REAPER/new" "$FAKE_REAPER/$1"
}
echo "$*" >>"$FAKE_REAPER/calls"
case "$1 $2" in
"info --format") [ ! -e "$FAKE_REAPER/down" ] && echo this-daemon ;;
"ps -a") list containers ;;
"volume ls") list volumes ;;
"network ls") list networks ;;
"rm -f")
    for name in "$@"; do :; done
    [ ! -e "$FAKE_REAPER/busy" ] || exit 1
    drop containers "$name"
    [ ! -e "$FAKE_REAPER/late" ] || mv "$FAKE_REAPER/late" "$FAKE_REAPER/containers"
    ;;
"volume rm") drop volumes "$3" ;;
"network rm") drop networks "$3" ;;
"image inspect") [ ! -e "$FAKE_REAPER/no-image" ] ;;
"run --rm")
    # As find does in the container: a symbolic link goes, not what it points to.
    for arg in "$@"; do
        case "$arg" in
        *:/shared/*)
            find "${arg%%:/shared/*}" -type d -exec chmod u+w {} +
            find "${arg%%:/shared/*}" -mindepth 1 -delete
            ;;
        esac
    done
    ;;
esac
`)
	return dir
}

func e2eTestRun(t *testing.T, tmp, name, contextID string) string {
	t.Helper()
	root := filepath.Join(tmp, e2eRunRootPrefix+name)
	scenario := filepath.Join(root, "scenarios", "test", "codex")
	require.NoError(t, os.MkdirAll(scenario, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(scenario, ".context-id"), []byte(contextID+"\n"), 0o600))
	return root
}

func endE2ETestRun(t *testing.T, root string) {
	t.Helper()
	lock, err := lockE2ERun(root, "this-daemon")
	require.NoError(t, err)
	require.NoError(t, lock.Close()) // what the kernel does when the process is killed
}

func TestReapE2ERunsRemovesOnlyDeadRuns(t *testing.T) {
	docker, tmp := fakeReaperDocker(t), t.TempDir()
	write := func(name string, lines ...string) {
		require.NoError(t, os.WriteFile(filepath.Join(docker, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(docker, name))
		require.NoError(t, err)
		return string(data)
	}
	kept := []string{
		"live\te2e\tcafecafe\t",
		"live-gateway\t\t\ttaxiway-e2e-cafecafe-codex-up-gateway",
		"dev\tdev\t0123abcd\t",
		"host\thost\t\t",
		"taxiway-codex-up\thost\t\t",
		"none\t\t\t",
		"unmarked\te2e\tfeedf00d\t",
		"other\t\t\tdeadbeef-shop",
		"taxiway-proxy\t\t\t",
		"taxiway-e2e-deadbeef-proxy\t\t\t",
		"taxiway-e2e-deadbeef-proxy_default\t\t\t",
	}
	dead := []string{"dead\te2e\tdeadbeef\t", "dead-gateway\t\t\ttaxiway-e2e-deadbeef-codex-up-gateway"}
	for _, kind := range []string{"containers", "volumes", "networks"} {
		write(kind, append(dead, kept...)...)
	}
	deadRoot := e2eTestRun(t, tmp, "dead", "deadbeef")
	liveRoot := e2eTestRun(t, tmp, "live", "cafecafe")
	unmarkedRoot := e2eTestRun(t, tmp, "unmarked", "feedf00d")
	labState := filepath.Join(deadRoot, "scenarios", "test", "codex", ".lab-state", "codex-up")
	require.NoError(t, os.MkdirAll(labState, 0o700))
	before := os.Getenv("TAXIWAY_CONTEXT") + "/" + os.Getenv("TAXIWAY_CONTEXT_ID")
	endE2ETestRun(t, deadRoot)
	live, err := lockE2ERun(liveRoot, "this-daemon")
	require.NoError(t, err)
	defer live.Close()

	var out strings.Builder
	require.NoError(t, e2eReaper{w: &out, listOnly: true}.reap(tmp))
	for _, kind := range []string{"container", "volume", "network"} {
		require.Equal(t, strings.Join(append(dead, kept...), "\n")+"\n", read(kind+"s"), "a list removes nothing")
		require.Contains(t, out.String(), "Would remove "+kind+" dead\nWould remove "+kind+" dead-gateway\n")
	}
	require.Equal(t, 6, strings.Count(out.String(), "Would remove container ")+strings.Count(out.String(), "Would remove volume ")+strings.Count(out.String(), "Would remove network "))
	require.Contains(t, out.String(), "Would remove the folder of an interrupted E2E run: "+deadRoot)
	require.DirExists(t, labState)

	out.Reset()
	require.NoError(t, e2eReaper{w: &out}.reap(tmp))

	for _, kind := range []string{"containers", "volumes", "networks"} {
		require.Equal(t, strings.Join(kept, "\n")+"\n", read(kind))
	}
	require.NoDirExists(t, deadRoot)
	require.DirExists(t, liveRoot)
	require.DirExists(t, unmarkedRoot, "a run without a mark may be alive")
	require.Contains(t, out.String(), liveRoot+": it is in progress")
	require.Contains(t, out.String(), unmarkedRoot+": it has no run.lock")
	require.Contains(t, out.String(), "docker rm -f taxiway-e2e-deadbeef-proxy && docker network rm taxiway-e2e-deadbeef-proxy_default")
	calls := read("calls")
	require.Equal(t, before, os.Getenv("TAXIWAY_CONTEXT")+"/"+os.Getenv("TAXIWAY_CONTEXT_ID"))
	require.NotContains(t, calls, "taxiway-codex-up", "a user's own lab can have the same name")
	require.Equal(t, 2, strings.Count(calls, "network disconnect "), "only the networks of the dead run")
	require.Equal(t, 2, strings.Count(calls, " taxiway-e2e-deadbeef-proxy\n"), "only its own proxy")
	require.Contains(t, calls, "network disconnect -f dead taxiway-e2e-deadbeef-proxy\n")
	require.Less(t, strings.Index(calls, "network disconnect -f dead taxiway-e2e-deadbeef-proxy\n"), strings.Index(calls, "network rm dead\n"))

	// Nothing is left to reap: Docker is not even asked.
	require.NoError(t, os.Remove(filepath.Join(docker, "calls")))
	require.NoError(t, e2eReaper{w: io.Discard}.reap(tmp))
	require.NoFileExists(t, filepath.Join(docker, "calls"))
}

func TestReapE2ERunsKeepsTheFilesUntilNothingIsLeft(t *testing.T) {
	docker, tmp := fakeReaperDocker(t), t.TempDir()
	dead := []byte("dead\te2e\tdeadbeef\t\n")
	root := e2eTestRun(t, tmp, "dead", "deadbeef")
	mark := filepath.Join(root, "scenarios", "test", "codex", ".context-id")
	endE2ETestRun(t, root)
	require.NoError(t, os.WriteFile(filepath.Join(docker, "containers"), dead, 0o600))
	for _, name := range []string{"volumes", "networks"} {
		require.NoError(t, os.WriteFile(filepath.Join(docker, name), nil, 0o600))
	}

	require.NoError(t, os.WriteFile(filepath.Join(docker, "down"), nil, 0o600))
	require.ErrorIs(t, e2eReaper{w: io.Discard}.reap(tmp), errE2EWithoutDocker)
	require.FileExists(t, mark)
	require.NoError(t, os.Remove(filepath.Join(docker, "down")))

	require.NoError(t, os.WriteFile(filepath.Join(docker, "busy"), nil, 0o600))
	require.ErrorContains(t, e2eReaper{w: io.Discard}.reap(tmp), "docker rm -f -v dead")
	require.FileExists(t, mark)
	require.NoError(t, os.Remove(filepath.Join(docker, "busy")))

	// The Docker daemon finishes creating a container during the cleanup.
	require.NoError(t, os.WriteFile(filepath.Join(docker, "late"), []byte("late\te2e\tdeadbeef\t\n"), 0o600))
	require.ErrorContains(t, e2eReaper{w: io.Discard}.reap(tmp), "container late")
	require.FileExists(t, mark)

	require.NoError(t, e2eReaper{w: io.Discard}.reap(tmp))
	require.NoDirExists(t, root)
}

func TestReapE2ERunsDeletesTheFilesOfTheLabUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete everything")
	}
	docker, tmp := fakeReaperDocker(t), filepath.Join(t.TempDir(), "with [brackets")
	require.NoError(t, os.Mkdir(tmp, 0o700))
	root := e2eTestRun(t, tmp, "dead", "deadbeef")
	mark := filepath.Join(root, "scenarios", "test", "codex", ".context-id")
	labState := filepath.Join(root, "scenarios", "test", "codex", ".lab-state")
	outside := filepath.Join(t.TempDir(), "kept")
	require.NoError(t, os.WriteFile(outside, []byte("kept"), 0o600))
	// The two folders of a lab: the driver's own files, then what the lab shares. For the
	// host user, a folder of the lab's user is one that cannot be changed.
	require.NoError(t, os.MkdirAll(filepath.Join(labState, "codex-up"), 0o700))
	shared := filepath.Join(labState, "e2e-deadbeef-codex-up", "git")
	require.NoError(t, os.MkdirAll(filepath.Join(shared, "objects"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(shared, "objects", "file"), nil, 0o400))
	require.NoError(t, os.Symlink(outside, filepath.Join(shared, "objects", "link")))
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(shared, "objects", "folder-link")))
	require.NoError(t, os.Chmod(filepath.Join(shared, "objects"), 0o500))
	endE2ETestRun(t, root)

	require.NoError(t, os.WriteFile(filepath.Join(docker, "no-image"), nil, 0o600))
	require.ErrorContains(t, e2eReaper{w: io.Discard}.reap(tmp), "the image "+driver.DefaultDockerImage+" is not available")
	require.FileExists(t, mark)
	require.FileExists(t, filepath.Join(shared, "objects", "file"))
	require.NoError(t, os.Remove(filepath.Join(docker, "no-image")))

	require.NoError(t, e2eReaper{w: io.Discard}.reap(tmp))
	require.NoDirExists(t, root)
	data, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "kept", string(data))
	calls, err := os.ReadFile(filepath.Join(docker, "calls"))
	require.NoError(t, err)
	require.Contains(t, string(calls), "run --rm --network none -v "+filepath.Join(labState, "codex-up", "git")+":/shared/git "+driver.DefaultDockerImage+" find /shared/git -mindepth 1 -delete\n")
	require.NotContains(t, string(calls), " taxiway-codex-up", "a user's own lab can have the same name")
}

func TestReapE2ERunsLeavesWhatItCannotAttribute(t *testing.T) {
	for name, line := range map[string]string{
		"no label":              "taxiway-e2e-deadbeef-codex-up\t\t\t",
		"another context":       "dev\tdev\tdeadbeef\t",
		"another id":            "mixed\te2e\tcafecafe\ttaxiway-e2e-deadbeef-codex-up-gateway",
		"another Compose stack": "mixed\te2e\tdeadbeef\tshop",
	} {
		t.Run(name, func(t *testing.T) {
			docker, tmp := fakeReaperDocker(t), t.TempDir()
			for _, kind := range []string{"containers", "volumes", "networks"} {
				require.NoError(t, os.WriteFile(filepath.Join(docker, kind), []byte(line+"\n"), 0o600))
			}
			root := e2eTestRun(t, tmp, "dead", "deadbeef")
			endE2ETestRun(t, root)

			resource, _, _ := strings.Cut(line, "\t")
			require.ErrorContains(t, e2eReaper{w: io.Discard}.reap(tmp), "left, their labels do not say that this run owns them: container "+resource)
			for _, kind := range []string{"containers", "volumes", "networks"} {
				data, err := os.ReadFile(filepath.Join(docker, kind))
				require.NoError(t, err)
				require.Equal(t, line+"\n", string(data))
			}
			require.DirExists(t, root)
		})
	}

	t.Run("unknown context id", func(t *testing.T) {
		docker, tmp := fakeReaperDocker(t), t.TempDir()
		root := e2eTestRun(t, tmp, "dead", "")
		endE2ETestRun(t, root)
		require.ErrorContains(t, e2eReaper{w: io.Discard}.reap(tmp), "left, a scenario has no known context")
		require.DirExists(t, root)
		calls, err := os.ReadFile(filepath.Join(docker, "calls"))
		require.NoError(t, err)
		require.Equal(t, "info --format {{.ID}}\n", string(calls))
	})

	for _, daemon := range []string{"", "another-daemon"} {
		t.Run("daemon "+daemon, func(t *testing.T) {
			docker, tmp := fakeReaperDocker(t), t.TempDir()
			root := e2eTestRun(t, tmp, "dead", "deadbeef")
			lock, err := lockE2ERun(root, daemon)
			require.NoError(t, err)
			require.NoError(t, lock.Close())
			require.ErrorContains(t, e2eReaper{w: io.Discard}.reap(tmp), "left, it did not run with the current Docker daemon")
			require.DirExists(t, root)
			calls, err := os.ReadFile(filepath.Join(docker, "calls"))
			require.NoError(t, err)
			require.Equal(t, "info --format {{.ID}}\n", string(calls))
		})
	}
}

func TestE2ERunIsInProgressUntilItsLastCommandEnds(t *testing.T) {
	fakeReaperDocker(t)
	tmp := t.TempDir()
	root := e2eTestRun(t, tmp, "dead", "deadbeef")
	// The shell ends at once and leaves its own child, as a killed test leaves Compose.
	start := func() *os.Process {
		out, err := exec.Command("/bin/sh", "-c", "/bin/sleep 60 >/dev/null 2>&1 & echo $!").Output()
		require.NoError(t, err)
		pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
		require.NoError(t, err)
		process, err := os.FindProcess(pid)
		require.NoError(t, err)
		t.Cleanup(func() { _ = process.Kill() })
		return process
	}
	lock, err := lockE2ERun(root, "this-daemon")
	require.NoError(t, err)
	command := start()
	require.NoError(t, lock.Close())

	var out strings.Builder
	require.NoError(t, e2eReaper{w: &out}.reap(tmp))
	require.Contains(t, out.String(), "a process that it started still runs; to find it, run: lsof "+filepath.Join(root, e2eRunLock))
	require.ErrorContains(t, endE2ERun(root, "this-daemon"), "a process that it started still runs")
	require.FileExists(t, filepath.Join(root, "scenarios", "test", "codex", ".context-id"))

	require.NoError(t, command.Kill())
	var taken *os.File
	require.Eventually(t, func() bool {
		taken, _ = takeDeadE2ERun(root)
		return taken != nil
	}, 10*time.Second, 10*time.Millisecond)

	// A command of the cleanup does not keep the run in progress.
	start()
	require.NoError(t, taken.Close())
	require.NoError(t, e2eReaper{w: io.Discard}.reap(tmp))
	require.NoDirExists(t, root)
}

func TestE2ERunThatEndsKeepsItsFolderWhileResourcesAreLeft(t *testing.T) {
	docker, tmp := fakeReaperDocker(t), t.TempDir()
	root := e2eTestRun(t, tmp, "ended", "deadbeef")
	endE2ETestRun(t, root)
	for _, kind := range []string{"containers", "volumes", "networks"} {
		require.NoError(t, os.WriteFile(filepath.Join(docker, kind), []byte("live\te2e\tcafecafe\t\n"), 0o600))
	}
	require.ErrorContains(t, endE2ERun(root, "another-daemon"), "no longer the one")
	for kind, line := range map[string]string{
		"volumes":  "dead\te2e\tdeadbeef\t\n",
		"networks": "taxiway-e2e-deadbeef-proxy_default\t\t\t\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(docker, kind), []byte(line), 0o600))
		require.ErrorContains(t, endE2ERun(root, "this-daemon"), "it still has ")
		require.DirExists(t, root)
		require.NoError(t, os.WriteFile(filepath.Join(docker, kind), nil, 0o600))
	}
	require.NoError(t, endE2ERun(root, "this-daemon"))
	require.NoDirExists(t, root)
	require.NoError(t, endE2ERun(root, "this-daemon"), "another cleanup was faster")
	require.NoError(t, removeE2ERunFolder(context.Background(), root, nil), "another cleanup was faster")
}

func TestReapE2ERunsRetriesAFolderThatCouldNotBeDeleted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete everything")
	}
	for name, first := range map[string]func(tmp, root string) error{
		"cleanup":    func(tmp, _ string) error { return e2eReaper{w: io.Discard}.reap(tmp) },
		"normal end": func(_, root string) error { return endE2ERun(root, "this-daemon") },
	} {
		t.Run(name, func(t *testing.T) {
			fakeReaperDocker(t)
			tmp := t.TempDir()
			root := e2eTestRun(t, tmp, "dead", "deadbeef")
			stuck := filepath.Join(root, "scenarios", "test", "codex", "stuck")
			require.NoError(t, os.Mkdir(stuck, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(stuck, "file"), nil, 0o600))
			require.NoError(t, os.Chmod(stuck, 0o500))
			endE2ETestRun(t, root)

			require.ErrorIs(t, first(tmp, root), os.ErrPermission)
			require.FileExists(t, filepath.Join(root, e2eRunLock))
			require.ErrorIs(t, e2eReaper{w: io.Discard}.reap(tmp), os.ErrPermission)

			require.NoError(t, os.Chmod(filepath.Join(root, "cleaned", "test", "codex", "stuck"), 0o700))
			require.NoError(t, e2eReaper{w: io.Discard}.reap(tmp))
			require.NoDirExists(t, root)
		})
	}
}

func TestContextLabels(t *testing.T) {
	require.Equal(t, map[string]string{contextLabel: "host"}, contextLabels(proxyRuntime{Context: "host"}))
	require.Equal(t, map[string]string{contextLabel: "e2e", contextIDLabel: "deadbeef"},
		contextLabels(proxyRuntime{Context: "e2e", ContextID: "deadbeef"}))
}

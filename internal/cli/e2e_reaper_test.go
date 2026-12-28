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

var e2eContextID = regexp.MustCompile(`^[0-9a-f]{8}$`)

// lockE2ERun marks a run as alive until the returned file is closed. The kernel also
// frees the lock of a killed process, and no other process can be taken for it. The
// file gets its name once it is locked, so a run is never seen marked but unlocked.
func lockE2ERun(root string) (*os.File, error) {
	path := filepath.Join(root, e2eRunLock)
	file, err := os.OpenFile(path+".new", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// takeDeadE2ERun locks a run that has ended. It returns nil for a run that is alive or
// being reaped, that has no mark, or that belongs to another user.
func takeDeadE2ERun(root string) *os.File {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Getuid() {
		return nil
	}
	file, err := os.Open(filepath.Join(root, e2eRunLock))
	if err != nil {
		return nil
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil
	}
	return file
}

// reapE2ERuns removes what killed E2E runs left in Docker and in tmpDir. Without
// Docker it does nothing, since the E2E tests are skipped too.
func reapE2ERuns(tmpDir string, w io.Writer) error {
	roots, err := filepath.Glob(filepath.Join(tmpDir, e2eRunRootPrefix+"*"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dockerChecked := false
	var failures []error
	for _, root := range roots {
		lock := takeDeadE2ERun(root)
		if lock == nil {
			continue
		}
		if !dockerChecked {
			if os.Getenv("LAB_NO_DOCKER") != "" || exec.CommandContext(ctx, "docker", "info").Run() != nil {
				_ = lock.Close()
				return nil
			}
			dockerChecked = true
		}
		if err := reapE2ERun(ctx, root, w); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", root, err))
		} else {
			fmt.Fprintf(w, "Removed the leftovers of an interrupted E2E run: %s\n", root)
		}
		_ = lock.Close()
	}
	return errors.Join(failures...)
}

func reapE2ERun(ctx context.Context, root string, w io.Writer) error {
	marks, err := filepath.Glob(filepath.Join(root, "scenarios", "*", "*", ".context-id"))
	if err != nil {
		return err
	}
	var ids []string
	for _, mark := range marks {
		data, err := os.ReadFile(mark)
		if err != nil {
			return err
		}
		id := strings.TrimSpace(string(data))
		if !e2eContextID.MatchString(id) {
			continue // cut while it was written: the scenario had not started
		}
		ids = append(ids, id)
		if err := removeE2EResources(ctx, id); err != nil {
			return err
		}
		if err := deleteE2ELabs(ctx, filepath.Join(filepath.Dir(mark), ".lab-state"), id); err != nil {
			return err
		}
	}
	// A command that the killed test had started can still create resources. The files
	// that name them stay until none is left.
	for _, id := range ids {
		for _, kind := range []string{"container", "volume", "network"} {
			left, err := e2eOwnedResources(ctx, kind, id)
			if err != nil {
				return err
			}
			if len(left) > 0 {
				return fmt.Errorf("a command of this run still creates resources: %s %s", kind, strings.Join(left, ", "))
			}
		}
	}
	for _, id := range ids {
		proxy := "taxiway-e2e-" + id + "-proxy"
		if exec.CommandContext(ctx, "docker", "container", "inspect", proxy).Run() == nil {
			fmt.Fprintf(w, "The proxy of an interrupted E2E run is left; to remove it, run: docker rm -f %s && docker network rm %s_default\n", proxy, proxy)
		}
	}
	// The mark goes last, so that a failure can be retried.
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == e2eRunLock {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return os.RemoveAll(root)
}

// deleteE2ELabs lets the driver delete the files of the scenario's labs: some belong to
// the lab's user. The state directory of a lab does not name its context, so the ids
// must be computed in the context of the scenario: outside it, they are those of the
// user's own labs.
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
			return fmt.Errorf("lab %s is not one of E2E scenario %s", lab, id)
		}
		if err := driver.NewDockerDriver(stateDir).Delete(ctx, lab); err != nil {
			return err
		}
	}
	return nil
}

func removeE2EResources(ctx context.Context, id string) error {
	// Containers first: they hold the volumes and networks.
	for _, step := range []struct {
		kind   string
		remove []string
	}{
		{"container", []string{"rm", "-f", "-v"}},
		{"volume", []string{"volume", "rm"}},
		{"network", []string{"network", "rm"}},
	} {
		names, err := e2eOwnedResources(ctx, step.kind, id)
		if err != nil {
			return err
		}
		for _, name := range names {
			if step.kind == "network" {
				// The proxy of the run is not removed, and would keep the network in use.
				_ = exec.CommandContext(ctx, "docker", "network", "disconnect", "-f", name, "taxiway-e2e-"+id+"-proxy").Run()
			}
			if out, err := exec.CommandContext(ctx, "docker", append(step.remove, name)...).CombinedOutput(); err != nil {
				return fmt.Errorf("docker %s %s: %w\n%s", strings.Join(step.remove, " "), name, err, out)
			}
		}
	}
	return nil
}

// e2eOwnedResources names the resources of one E2E scenario. Taxiway's labels tell
// them, or for those that Compose creates, the project that Compose records itself.
func e2eOwnedResources(ctx context.Context, kind, id string) ([]string, error) {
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
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			continue
		}
		if fields[1] == "e2e" && fields[2] == id || strings.HasPrefix(fields[3], "taxiway-e2e-"+id+"-") {
			names = append(names, fields[0])
		}
	}
	return names, nil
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
"info ") [ ! -e "$FAKE_REAPER/down" ] ;;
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
"container inspect") grep -q "^$3	" "$FAKE_REAPER/containers" ;;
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
	lock, err := lockE2ERun(root)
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
		"dev\tdev\tdeadbeef\t",
		"host\thost\t\t",
		"taxiway-codex-up\thost\t\t",
		"none\t\t\t",
		"unmarked\te2e\tfeedf00d\t",
		"other\t\t\tdeadbeef-shop",
		"taxiway-e2e-deadbeef-proxy\t\t\t",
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
	endE2ETestRun(t, deadRoot)
	live, err := lockE2ERun(liveRoot)
	require.NoError(t, err)
	defer live.Close()

	var out strings.Builder
	require.NoError(t, reapE2ERuns(tmp, &out))

	for _, kind := range []string{"containers", "volumes", "networks"} {
		require.Equal(t, strings.Join(kept, "\n")+"\n", read(kind))
	}
	require.NoDirExists(t, deadRoot)
	require.DirExists(t, liveRoot)
	require.DirExists(t, unmarkedRoot, "a run without a mark may be alive")
	require.Contains(t, out.String(), "docker rm -f taxiway-e2e-deadbeef-proxy && docker network rm taxiway-e2e-deadbeef-proxy_default")
	calls := read("calls")
	require.Contains(t, calls, "rm -f taxiway-e2e-deadbeef-codex-up\n", "the driver deletes the lab's files")
	require.NotContains(t, calls, "taxiway-codex-up", "a user's own lab can have the same name")
	require.Less(t, strings.Index(calls, "network disconnect -f dead taxiway-e2e-deadbeef-proxy\n"), strings.Index(calls, "network rm dead\n"))

	// Nothing is left to reap: Docker is not even asked.
	require.NoError(t, os.Remove(filepath.Join(docker, "calls")))
	require.NoError(t, reapE2ERuns(tmp, io.Discard))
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
	require.NoError(t, reapE2ERuns(tmp, io.Discard), "without Docker, the E2E tests are skipped")
	require.FileExists(t, mark)
	require.NoError(t, os.Remove(filepath.Join(docker, "down")))

	require.NoError(t, os.WriteFile(filepath.Join(docker, "busy"), nil, 0o600))
	require.ErrorContains(t, reapE2ERuns(tmp, io.Discard), "docker rm -f -v dead")
	require.FileExists(t, mark)
	require.NoError(t, os.Remove(filepath.Join(docker, "busy")))

	// A command that outlives the killed test creates a container during the cleanup.
	require.NoError(t, os.WriteFile(filepath.Join(docker, "late"), []byte("late\te2e\tdeadbeef\t\n"), 0o600))
	require.ErrorContains(t, reapE2ERuns(tmp, io.Discard), "container late")
	require.FileExists(t, mark)

	require.NoError(t, reapE2ERuns(tmp, io.Discard))
	require.NoDirExists(t, root)
}

func TestContextLabels(t *testing.T) {
	require.Equal(t, map[string]string{contextLabel: "host"}, contextLabels(proxyRuntime{Context: "host"}))
	require.Equal(t, map[string]string{contextLabel: "e2e", contextIDLabel: "deadbeef"},
		contextLabels(proxyRuntime{Context: "e2e", ContextID: "deadbeef"}))
}

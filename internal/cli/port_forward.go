package cli

import (
	"context"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/taxiway-sh/taxiway/internal/config"
)

const (
	portForwardHostPortBase  = 18080
	portForwardHostPortRange = 30000
)

// portForwardStateFile keeps the host port of the lab's only forwarded port.
const portForwardStateFile = "dashboard.port"

// preparePortForward forwards the port that the orchestrator's manifest declares from a
// Lima lab to the host, and adds the host port to env. Nothing forwards one for Docker.
func preparePortForward(ctx context.Context, state *RootState, ref config.LabRef, env map[string]string) error {
	manifest, err := config.LoadOrchManifest(state.RepoDir, ref.Orch)
	if err != nil || manifest == nil || len(manifest.Ports) == 0 {
		return err
	}
	d, err := driverForRef(state, ref)
	if err != nil {
		return err
	}
	if d.Name() != "lima" {
		return nil
	}
	if !state.Flags.DryRun {
		// A stopped VM refuses the SSH forward with an opaque exit status.
		running, err := d.Running(ctx, idName(ref.Lab))
		if err != nil {
			return err
		}
		if !running {
			return fmt.Errorf("lab %q is not running; start it with: taxiway up %s", ref.Lab, ref.Lab)
		}
	}
	declared := manifest.Ports[0]
	stateDir := config.StateDir(state.Flags.StateDir, state.RepoDir)
	port, err := portForwardHostPort(stateDir, ref, declared.GuestPort, state.Flags.DryRun)
	if err != nil {
		return err
	}
	env[portForwardEnvName(declared.Name)] = strconv.Itoa(port)
	if state.Flags.DryRun {
		return nil
	}
	return ensureLimaPortForward(ctx, idName(ref.Lab), port, declared.GuestPort)
}

func portForwardEnvName(name string) string {
	return "TAXIWAY_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_HOST_PORT"
}

func portForwardHostPort(stateDir string, ref config.LabRef, guestPort int, dryRun bool) (int, error) {
	portPath := filepath.Join(stateDir, config.LabDirOf(idName(ref.Lab)), portForwardStateFile)
	if port, ok := readPortForwardHostPort(portPath, guestPort); ok {
		return port, nil
	}

	used := allocatedPortForwardHostPorts(stateDir, guestPort)
	for attempt := 0; attempt < portForwardHostPortRange; attempt++ {
		port := portForwardCandidate(ref.Lab, attempt)
		if port == guestPort || used[port] || (!dryRun && !hostPortAvailable(port)) {
			continue
		}
		if !dryRun {
			if err := os.MkdirAll(filepath.Dir(portPath), 0o755); err != nil {
				return 0, fmt.Errorf("port forward: mkdir: %w", err)
			}
			if err := os.WriteFile(portPath, []byte(strconv.Itoa(port)+"\n"), 0o644); err != nil {
				return 0, fmt.Errorf("port forward: write: %w", err)
			}
		}
		return port, nil
	}
	return 0, fmt.Errorf("port forward: no available host port found")
}

func readPortForwardHostPort(path string, guestPort int) (int, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || port <= 0 || port > 65535 || port == guestPort {
		return 0, false
	}
	return port, true
}

func allocatedPortForwardHostPorts(stateDir string, guestPort int) map[int]bool {
	used := map[int]bool{}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return used
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		port, ok := readPortForwardHostPort(filepath.Join(stateDir, entry.Name(), portForwardStateFile), guestPort)
		if ok {
			used[port] = true
		}
	}
	return used
}

func portForwardCandidate(lab string, attempt int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(lab))
	return portForwardHostPortBase + int((h.Sum32()+uint32(attempt))%portForwardHostPortRange)
}

func hostPortAvailable(port int) bool {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

func ensureLimaPortForward(ctx context.Context, id string, hostPort, guestPort int) error {
	if !hostPortAvailable(hostPort) {
		return nil
	}
	sshConfig := filepath.Join(os.Getenv("HOME"), ".lima", id, "ssh.config")
	target := "lima-" + id
	forward := fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", hostPort, guestPort)
	cmd := exec.CommandContext(ctx, "ssh", "-F", sshConfig, "-f", "-N", "-o", "ExitOnForwardFailure=yes", "-L", forward, target)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("port forward: start lima forward %s: %w\n%s", forward, err, strings.TrimSpace(string(out)))
	}
	return nil
}

package cli

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Docker reports a little less memory than its virtual machine is given: a machine
// set to the recommended value must not be warned.
const (
	recommendedDockerMemoryGiB = 4
	lowDockerMemoryBytes       = 3584 << 20 // 3.5 GiB
	dockerMemoryGuide          = "https://github.com/taxiway-sh/taxiway/blob/main/docs/reference/installation.md#memory-for-docker"
)

// warnLowDockerMemory warns when Docker is likely too small for Taxiway's host
// services, at most once per command. A memory that cannot be read is no reason to
// stop or to warn.
func warnLowDockerMemory(ctx context.Context, state *RootState, w io.Writer) {
	if state.dockerMemoryChecked {
		return
	}
	state.dockerMemoryChecked = true
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "info", "--format", "{{.MemTotal}}")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return
	}
	total, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || total <= 0 || total >= lowDockerMemoryBytes {
		return
	}
	fmt.Fprintf(w, "Warning: Docker has %.1f GiB of memory; Taxiway recommends at least %d GiB, or its services may stop or start slowly.\n"+
		"  Changing it stops Docker, Langfuse and running labs. How to do it on your platform: %s\n",
		float64(total)/(1<<30), recommendedDockerMemoryGiB, dockerMemoryGuide)
}

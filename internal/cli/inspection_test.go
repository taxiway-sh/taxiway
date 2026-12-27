package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
)

// seedListedLabs records a healthy mock lab, a Docker lab that Docker cannot
// inspect and a lab whose ref.json is not JSON.
func seedListedLabs(t *testing.T, state *RootState) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho 'inspection refused' >&2\nexit 1\n"), 0o755))
	t.Setenv("PATH", bin)
	stateDir := state.Flags.StateDir
	for lab, driverName := range map[string]string{"corrupt": "mock", "healthy": "mock", "refused": "docker"} {
		require.NoError(t, config.WriteLabRef(stateDir, lab, config.LabRef{Lab: lab, Orch: "gastown", Driver: driverName}))
		require.NoError(t, config.EnsureCreatedAt(stateDir, lab))
	}
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, "healthy", "state"), []byte("stopped"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, "corrupt", "ref.json"), []byte("{"), 0o644))
}

func TestListShowsHealthyLabsWhenOthersCannotBeInspected(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	seedListedLabs(t, state)

	var out bytes.Buffer
	err := printList(context.Background(), state, &out)

	require.Regexp(t, `(?m)^corrupt +- +unknown `, out.String())
	require.Regexp(t, `(?m)^healthy +gastown +stopped `, out.String())
	require.Regexp(t, `(?m)^refused +gastown +unknown .* docker `, out.String())
	require.ErrorContains(t, err, "inspect lab corrupt: labref: parse corrupt")
	require.ErrorContains(t, err, "inspect lab refused: ")
	require.ErrorContains(t, err, "inspection refused")
}

func TestListShowsHealthyLabsWhenADriverProgramIsMissing(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	t.Setenv("PATH", t.TempDir())
	for lab, driverName := range map[string]string{"healthy": "mock", "vm": "lima"} {
		require.NoError(t, config.WriteLabRef(state.Flags.StateDir, lab, config.LabRef{Lab: lab, Orch: "gastown", Driver: driverName}))
		require.NoError(t, config.EnsureCreatedAt(state.Flags.StateDir, lab))
	}
	require.NoError(t, os.WriteFile(filepath.Join(state.Flags.StateDir, "healthy", "state"), []byte("stopped"), 0o644))

	var out bytes.Buffer
	err := printList(context.Background(), state, &out)

	require.Regexp(t, `(?m)^healthy +gastown +stopped `, out.String())
	require.Regexp(t, `(?m)^vm +gastown +unknown .* lima `, out.String())
	require.ErrorContains(t, err, "inspect lab vm: ")
	require.ErrorIs(t, err, exec.ErrNotFound)
}

func TestListOfOneLabReportsOnlyItsInspectionError(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	seedListedLabs(t, state)

	var out bytes.Buffer
	require.NoError(t, printList(context.Background(), state, &out, "healthy"))
	require.NotContains(t, out.String(), "refused")

	err := printList(context.Background(), state, &out, "refused")
	require.ErrorContains(t, err, "inspect lab refused: ")
	require.NotContains(t, err.Error(), "corrupt")

	err = printList(context.Background(), state, &out, "corrupt")
	require.ErrorContains(t, err, "inspect lab corrupt: labref: parse corrupt")
	require.NotContains(t, err.Error(), "refused")
}

func TestStatusShowsHealthyLabsWhenOthersCannotBeInspected(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	seedListedLabs(t, state)

	var out bytes.Buffer
	err := printStatusLabs(&out, state, dockerRuntimeStatus{})

	require.Contains(t, out.String(), "  healthy:\n    Status: stopped\n")
	require.Contains(t, out.String(), "  refused:\n    Status: unknown\n")
	require.ErrorContains(t, err, "inspect lab refused: ")
	require.ErrorContains(t, err, "inspect lab corrupt: ")
}

func TestInspectionFailureSurfacesWithoutRecreatingLab(t *testing.T) {
	_, state, _, _, _ := buildUpTestRoot(t)
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho 'Cannot connect to the Docker daemon' >&2\nexit 1\n"), 0755))
	t.Setenv("PATH", bin)
	state.Driver = driver.NewDockerDriver(state.Flags.StateDir)
	ref := config.LabRef{Lab: "existing", Orch: "claude-code", Driver: "docker"}
	require.NoError(t, config.WriteLabRef(state.Flags.StateDir, idName(ref.Lab), ref))
	require.NoError(t, config.EnsureCreatedAt(state.Flags.StateDir, idName(ref.Lab)))
	refPath := filepath.Join(state.Flags.StateDir, ref.Lab, "ref.json")
	createdPath := filepath.Join(state.Flags.StateDir, ref.Lab, "created_at")
	beforeRef, err := os.ReadFile(refPath)
	require.NoError(t, err)
	beforeCreated, err := os.ReadFile(createdPath)
	require.NoError(t, err)
	err = printList(context.Background(), state, io.Discard)
	require.ErrorContains(t, err, "Cannot connect to the Docker daemon")
	var logs bytes.Buffer
	err = labUp(context.Background(), state, ref, &logs)
	require.ErrorContains(t, err, "Cannot connect to the Docker daemon")
	require.NotContains(t, logs.String(), "Creating lab")
	afterRef, err := os.ReadFile(refPath)
	require.NoError(t, err)
	require.Equal(t, beforeRef, afterRef)
	afterCreated, err := os.ReadFile(createdPath)
	require.NoError(t, err)
	require.Equal(t, beforeCreated, afterCreated)
}

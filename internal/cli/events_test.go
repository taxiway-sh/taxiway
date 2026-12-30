package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
	"github.com/taxiway-sh/taxiway/internal/driver"
	"github.com/taxiway-sh/taxiway/internal/event"
)

func TestMakeExecSinkCreatesJSONLSink(t *testing.T) {
	sink, closeSink, err := makeExecSink(t.TempDir() + "/events.jsonl")

	require.NoError(t, err)
	require.NotNil(t, closeSink)
	require.IsType(t, &event.JSONLSink{}, sink)
	closeSink()
}

func TestMakeExecSinkReturnsDiscardSinkOnInvalidPath(t *testing.T) {
	sink, closeSink, err := makeExecSink(t.TempDir())

	require.Error(t, err)
	require.NotNil(t, closeSink)
	require.IsType(t, event.DiscardSink{}, sink)
	closeSink()
}

// The scripts of a lab and Taxiway write the same file: one reader must do for both.
func TestEventsFileHasOneSchema(t *testing.T) {
	root, state, _, stdout, stderr := buildAliasTestRoot(t)
	id := createAliasLab(t, state, "gastown")
	addAuthScript(t, state, "codex")
	path := driver.EventsJSONLPath(config.StateDir(state.Flags.StateDir, state.RepoDir), id)

	repoDir := filepath.Join("..", "..")
	output, err := exec.Command("bash", "-c", `source "$1/infra/trace/events.sh" && source "$1/infra/agents/npm-agent.sh" &&
lab_emit_phase start &&
npm_agent_verify_version codex codex-version latest 0.160.0 /usr/bin/codex &&
lab_emit_phase done`, "bash", repoDir).Output()
	require.NoError(t, err)
	sink, closeSink, err := makeExecSink(path)
	require.NoError(t, err)
	event.SplitOutput(context.Background(), bytes.NewReader(output), io.Discard, sink, "stdout")
	closeSink()

	_, _, err = execAlias(t, root, stdout, stderr, "auth", "gastown", "codex")
	require.NoError(t, err)

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	want, err := os.ReadFile(filepath.Join("testdata", "events.jsonl"))
	require.NoError(t, err)
	timestamp := regexp.MustCompile(`"ts":"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z"`)
	require.Equal(t, string(want), timestamp.ReplaceAllString(string(got), `"ts":"TIME"`))
}

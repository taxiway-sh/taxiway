package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/taxiway-sh/taxiway/internal/config"
)

func TestLowDockerMemoryWarning(t *testing.T) {
	for _, tc := range []struct {
		name, info, shown string
	}{
		{"far below", "echo 1073741824", "Docker has 1.0 GiB of memory; Taxiway recommends at least 4 GiB"},
		{"just below", "echo 3758096383", "Docker has 3.5 GiB of memory; Taxiway recommends at least 4 GiB"},
		{"at the threshold", "echo 3758096384", ""},
		{"above", "echo 68719476736", ""},
		{"unreadable", "echo 1073741824; exit 1", ""},
		{"no value", "echo '<no value>'", ""},
		{"zero", "echo 0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFakeDocker(t, "#!/bin/sh\n[ \"$*\" = 'info --format {{.MemTotal}}' ] || exit 1\n"+tc.info+"\n")
			var out bytes.Buffer
			warnLowDockerMemory(context.Background(), &RootState{}, &out)
			if tc.shown == "" {
				require.Empty(t, out.String())
				return
			}
			require.Contains(t, out.String(), "Warning: "+tc.shown)
			require.Contains(t, out.String(), "Changing it stops Docker, Langfuse and running labs.")
			require.Contains(t, out.String(), dockerMemoryGuide)
			require.Equal(t, 1, strings.Count(out.String(), "Warning:"))
		})
	}
}

func TestDockerMemoryGuideExists(t *testing.T) {
	path, anchor, found := strings.Cut(strings.TrimPrefix(dockerMemoryGuide, "https://github.com/taxiway-sh/taxiway/blob/main/"), "#")
	require.True(t, found)
	page, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(path)))
	require.NoError(t, err)
	require.Equal(t, "memory-for-docker", anchor)
	require.Contains(t, string(page), "\n### Memory for Docker\n")
}

func TestLabGatewayWarnsOnceAboutLowDockerMemory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		start    func(context.Context, *RootState, config.LabRef) error
		langfuse error
		want     string
	}{
		{"gateway of a restarted lab", func(ctx context.Context, state *RootState, ref config.LabRef) error {
			return ensureLabLiteLLMSidecar(ctx, state, ref, false)
		}, nil, "start lab LiteLLM sidecar"},
		{"Langfuse does not answer", reconcileGateway, errors.New("fixture: Langfuse is not ready"), "fixture: Langfuse is not ready"},
		{"Langfuse answers", reconcileGateway, nil, "start lab LiteLLM sidecar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, ref, _, _ := gatewaySelectionTestState(t, "models: [{name: claude, provider: anthropic, upstream: claude}]", "anthropic", "")
			writeFakeDocker(t, `#!/bin/sh
case "$1" in
info) echo 1073741824 ;;
inspect) echo running ;;
ps) ;;
*) exit 17 ;;
esac
`)
			provision, ensure := shouldProvisionLabLangfuseProject, ensureLabLangfuseProjectForGateway
			t.Cleanup(func() {
				shouldProvisionLabLangfuseProject, ensureLabLangfuseProjectForGateway = provision, ensure
			})
			shouldProvisionLabLangfuseProject = func(*RootState) bool { return true }
			ensureLabLangfuseProjectForGateway = func(*RootState, string, string, config.LabRef) error { return tc.langfuse }

			var err error
			shown := stderrOf(t, func() { err = tc.start(context.Background(), state, ref) })

			require.ErrorContains(t, err, tc.want)
			require.Equal(t, 1, strings.Count(shown, "Warning: Docker has 1.0 GiB of memory"))
		})
	}
}

func stderrOf(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	require.NoError(t, err)
	defer file.Close()
	original := os.Stderr
	defer func() {
		os.Stderr = original
		if t.Failed() {
			shown, _ := os.ReadFile(file.Name())
			t.Logf("stderr:\n%s", shown)
		}
	}()
	os.Stderr = file
	run()
	shown, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	return string(shown)
}

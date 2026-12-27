package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeProxyStart fakes the Docker commands of a proxy start. The first
// collisions runs fail with failure, where PORT stands for the requested port.
// Like Docker, it keeps the container of a failed run, whose name then stays
// taken. It returns a function that lists the ports requested so far.
func fakeProxyStart(t *testing.T, collisions int, failure string) func() []string {
	t.Helper()
	tmp := t.TempDir()
	logPath, container := filepath.Join(tmp, "docker.log"), filepath.Join(tmp, "container")
	writeFakeDocker(t, fmt.Sprintf(`#!/bin/sh
PATH=/usr/bin:/bin
log=%q container=%q collisions=%d failure=%q
printf '%%s\n' "$*" >> "$log"
case "$1" in
  network) exit 0 ;;
  container) [ -f "$container" ] ;;
  inspect) [ -f "$container" ] && echo created ;;
  rm) rm -f "$container" ;;
  port) echo "0.0.0.0:$(cat "$container")" ;;
  run)
    [ ! -f "$container" ] || { echo "Conflict. The container name is already in use" >&2; exit 125; }
    port="$(printf '%%s\n' "$*" | sed 's/.* \([0-9]*\):4000 .*/\1/')"
    echo "$port" > "$container"
    if [ "$(grep -c '^run ' "$log")" -le "$collisions" ]; then
      printf '%%s\n' "$failure" | sed "s/PORT/$port/g" >&2
      exit 125
    fi ;;
  *) exit 1 ;;
esac
`, logPath, container, collisions, failure))
	return func() []string {
		data, err := os.ReadFile(logPath)
		require.NoError(t, err)
		var ports []string
		for _, match := range regexp.MustCompile(`(?m)^run .* (\d+):4000 `).FindAllStringSubmatch(string(data), -1) {
			ports = append(ports, match[1])
		}
		return ports
	}
}

func TestProxyTakesAnotherPortWhenItsPortIsStolen(t *testing.T) {
	for name, failure := range map[string]string{
		"host":           "failed to bind host port 0.0.0.0:PORT/tcp: address already in use",
		"allocator":      "Bind for 0.0.0.0:PORT failed: port is already allocated",
		"Docker Desktop": "ports are not available: exposing port TCP 0.0.0.0:PORT -> 127.0.0.1:0: listen tcp 0.0.0.0:PORT: bind: address already in use",
	} {
		t.Run(name, func(t *testing.T) {
			requested := fakeProxyStart(t, 2, failure)
			state := &RootState{Proxy: proxyRuntime{Context: "e2e", ContextID: "a1b2c3d4", StateDir: t.TempDir()}}
			_, err := state.ensureProxyRuntime()
			require.NoError(t, err)

			started, restarted, err := ensureProxyRunning(state, state.Proxy.StateDir)
			require.NoError(t, err)
			require.True(t, started)
			require.False(t, restarted, "removing the container of a failed run is not a restart")

			ports := requested()
			require.Len(t, ports, 3)
			require.NotEqual(t, ports[0], ports[1])
			require.NotEqual(t, ports[1], ports[2])
			saved, ok, err := readDevProxyRuntimeState(state.Proxy.StateDir)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, ports[2], fmt.Sprint(saved.Port))
			require.Equal(t, saved.Port, state.proxyRuntime().Port)
		})
	}
}

func TestProxyStartRetriesOnlyAPortItChose(t *testing.T) {
	const stolen = "failed to bind host port 0.0.0.0:PORT/tcp: address already in use"
	for name, tc := range map[string]struct {
		context  string
		recorded int
		failure  string
		runs     int
	}{
		"gives up after three ports":      {"dev", 0, stolen, 3},
		"another failure":                 {"dev", 0, "no such image", 1},
		"another address in use":          {"dev", 0, "failed to set up container networking: Address already in use", 1},
		"a port that labs already use":    {"dev", 55124, stolen, 1},
		"the port of the installed proxy": {"host", 0, stolen, 1},
	} {
		t.Run(name, func(t *testing.T) {
			requested := fakeProxyStart(t, 9, tc.failure)
			state := &RootState{Proxy: proxyRuntime{Context: tc.context, StateDir: t.TempDir()}}
			if tc.context == "dev" {
				state.Proxy.ContextID = "a1b2c3d4"
			}
			if tc.recorded != 0 {
				require.NoError(t, os.WriteFile(proxyRuntimeStatePath(state.Proxy.StateDir), fmt.Appendf(nil, `{"port":%d}`, tc.recorded), 0o600))
			}
			_, err := state.ensureProxyRuntime()
			require.NoError(t, err)

			_, _, err = ensureProxyRunning(state, state.Proxy.StateDir)
			require.ErrorContains(t, err, "starting proxy")
			ports := requested()
			require.Len(t, ports, tc.runs)
			if tc.failure == stolen {
				require.ErrorContains(t, err, ":"+ports[len(ports)-1]+"/tcp", "the error names the last port")
			} else {
				require.ErrorContains(t, err, tc.failure)
			}
			saved, _, err := readDevProxyRuntimeState(state.Proxy.StateDir)
			require.NoError(t, err)
			require.Equal(t, tc.recorded, saved.Port)
		})
	}
}

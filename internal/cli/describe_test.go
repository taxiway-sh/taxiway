package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDescribeShowsManifestSettings(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	setManifest(t, state, "gastown", `name: gastown
description: Gas Town HQ + workspace shell
settings:
  - name: version
    description: Gastown version/tag to install from release archive
    default: latest
    examples: ["1.1.0", "latest"]
    phases: [install]
`)

	out, _, err := execUpRoot(t, root, stdout, stderr, "describe", "gastown")
	require.NoError(t, err)
	require.Contains(t, out, "Orchestrator: gastown")
	require.Contains(t, out, "version")
	require.Contains(t, out, "Default: latest")
	require.Contains(t, out, "--set version=1.1.0")
}

func TestDescribeClaudeMCPOrchestratorSettings(t *testing.T) {
	for _, orch := range []string{"claude-code", "gastown"} {
		t.Run(orch, func(t *testing.T) {
			root, state, _, stdout, stderr := buildUpTestRoot(t)
			var err error
			state.RepoDir, err = filepath.Abs(filepath.Join("..", ".."))
			require.NoError(t, err)
			out, _, err := execUpRoot(t, root, stdout, stderr, "describe", orch)
			require.NoError(t, err)
			require.Contains(t, out, "--set tool-search=true")
			require.Contains(t, out, "Default: true")
			require.Contains(t, out, "--set claudeai-mcp-servers=false")
			require.Contains(t, out, "\n    Default: false\n")
			require.NotContains(t, out, "--set claude-code.")
		})
	}
}

func TestDescribeAgentVersionSettings(t *testing.T) {
	for orch, setting := range map[string]string{
		"claude-code": "claude-code-version",
		"gastown":     "claude-code-version",
		"codex":       "codex-version",
	} {
		t.Run(orch, func(t *testing.T) {
			root, state, _, stdout, stderr := buildUpTestRoot(t)
			var err error
			state.RepoDir, err = filepath.Abs(filepath.Join("..", ".."))
			require.NoError(t, err)
			out, _, err := execUpRoot(t, root, stdout, stderr, "describe", orch)
			require.NoError(t, err)
			require.Contains(t, out, "\n  "+setting+"\n")
			require.Contains(t, out, "--set "+setting+"=latest")
			require.Contains(t, out, "Phases: install, start")
		})
	}
}

func TestDescribeShowsTheAuthMode(t *testing.T) {
	for _, orch := range []string{"claude-code", "codex", "gascity", "gastown"} {
		t.Run(orch, func(t *testing.T) {
			root, state, _, stdout, stderr := buildUpTestRoot(t)
			var err error
			state.RepoDir, err = filepath.Abs(filepath.Join("..", ".."))
			require.NoError(t, err)
			out, _, err := execUpRoot(t, root, stdout, stderr, "describe", orch)
			require.NoError(t, err)
			_, authMode, found := strings.Cut(out, "\n  auth-mode\n")
			require.True(t, found)
			require.Regexp(t, `^    How [a-z-]+ logs in\. api-key: .+ subscription: .+\n    Default: subscription\n    Examples:\n      --set auth-mode=api-key\n      --set auth-mode=subscription\n`, authMode)
		})
	}
}

func TestDescribeWithoutSettingsShowsNone(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	setManifest(t, state, "gastown", "name: gastown\ndescription: Gas Town\n")

	out, _, err := execUpRoot(t, root, stdout, stderr, "describe", "gastown")
	require.NoError(t, err)
	require.Contains(t, out, "Description: Gas Town")
	require.Contains(t, out, "Settings:")
	require.Contains(t, out, "(none declared)")
}

func TestDescribeShowsLiteLLMModelsForOrchestratorAgents(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	setManifest(t, state, "claude-code", `name: claude-code
description: Claude Code
agents:
  - claude-code
settings:
  - name: model
    description: Full Claude Code model name
    default: claude-opus-4-8
    examples: [claude-opus-4-8]
    phases: [start]
`)
	writeAgentManifest(t, state, "claude-code", `name: claude-code
command: claude
litellm:
  providers:
    - anthropic
`)
	require.NoError(t, os.MkdirAll(filepath.Join(state.RepoDir, "infra", "gateway", "litellm"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state.RepoDir, "infra", "gateway", "litellm", "models.yaml"), []byte(`models:
  - name: gpt-5.5
    provider: chatgpt
    upstream: gpt-5.5
  - name: claude-opus-4-8
    provider: anthropic
    upstream: claude-opus-4-8
  - name: claude-sonnet-4-6
    provider: anthropic
    upstream: claude-sonnet-4-6
`), 0o644))

	out, _, err := execUpRoot(t, root, stdout, stderr, "describe", "claude-code")
	require.NoError(t, err)
	require.Contains(t, out, "Available LiteLLM models:")
	require.Contains(t, out, "  claude-opus-4-8")
	require.Contains(t, out, "  claude-sonnet-4-6")
	require.NotContains(t, out, "gpt-5.5")
	require.Contains(t, out, "Examples:")
	require.NotContains(t, out, "  --set model=claude-sonnet-4-6")
	require.Contains(t, out, "  --set model=claude-opus-4-8")

	// A catalog must not invent examples when the manifest declares none.
	setManifest(t, state, "claude-code", `name: claude-code
agents: [claude-code]
settings:
  - name: model
    default: claude-opus-4-8
`)
	out, _, err = execUpRoot(t, root, stdout, stderr, "describe", "claude-code")
	require.NoError(t, err)
	require.NotContains(t, out, "Examples:")
	require.Contains(t, out, "Available LiteLLM models:")
	require.Contains(t, out, "  claude-sonnet-4-6")
}

func TestDescribeExplainsEveryKindOfDefault(t *testing.T) {
	root, state, _, stdout, stderr := buildUpTestRoot(t)
	setManifest(t, state, "gastown", `name: gastown
settings:
  - name: fixed
    default: "false"
  - name: selected
    default_note: selected from the compatibility matrix
  - name: left-out
    default_note: unset (uses the underlying tool's behavior)
  - name: undeclared
`)
	out, _, err := execUpRoot(t, root, stdout, stderr, "describe", "gastown")
	require.NoError(t, err)
	require.Contains(t, out, "  fixed\n    Default: false\n")
	require.Contains(t, out, "  selected\n    Default: selected from the compatibility matrix\n")
	require.Contains(t, out, "  left-out\n    Default: unset (uses the underlying tool's behavior)\n")
	require.Contains(t, out, "  undeclared\n    Default: not documented\n")
}

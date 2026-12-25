package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/taxiway-sh/taxiway/internal/config"
)

func authStateDir(state *RootState) string {
	if v := strings.TrimSpace(os.Getenv("TAXIWAY_AUTH_DIR")); v != "" {
		return v
	}
	context := strings.TrimSpace(os.Getenv("TAXIWAY_CONTEXT"))
	switch context {
	case "dev", "e2e":
		runtimeRoot := strings.TrimSpace(os.Getenv("TAXIWAY_RUNTIME_DIR"))
		if runtimeRoot == "" {
			runtimeRoot = state.RepoDir
		}
		return filepath.Join(runtimeRoot, ".auth")
	default:
		return config.AuthDir()
	}
}

func liteLLMChatGPTTokenStateDir(stateDir string) string {
	return filepath.Join(stateDir, "providers", "codex", "chatgpt_token")
}

func liteLLMChatGPTAuthStatePath(stateDir string) string {
	return filepath.Join(liteLLMChatGPTTokenStateDir(stateDir), "auth.json")
}

// liteLLMChatGPTAuthReady tells whether the gateway has Codex tokens to use. The
// file alone proves nothing: LiteLLM also writes one with only the state of a login
// that it waits for. A file of the container that cannot be read counts as ready.
func liteLLMChatGPTAuthReady(stateDir string) (bool, error) {
	data, err := os.ReadFile(liteLLMChatGPTAuthStatePath(stateDir))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case errors.Is(err, os.ErrPermission):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("check Codex credentials: %w", err)
	}
	return hasLiteLLMChatGPTTokens(data), nil
}

func hasLiteLLMChatGPTTokens(data []byte) bool {
	var tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	return json.Unmarshal(data, &tokens) == nil &&
		tokens.AccessToken != "" && tokens.RefreshToken != "" && tokens.IDToken != ""
}

func missingCodexAuthError(sourcePath string) error {
	return fmt.Errorf("Codex auth file not found at %s\n  run `codex login` on the host, then retry `taxiway credentials codex`", sourcePath)
}

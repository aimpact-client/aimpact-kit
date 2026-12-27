// Package models runs prompts through the user's own Pi, Codex or Claude Code.
// It talks to the kit-models sidecar, which starts the unmodified CLI through
// oar-rs with tools off. The CLI talks to its service itself.
package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Connection selects a CLI. Env is empty for the CLI as the user has it. It
// holds API keys in memory; keep the keys themselves in the system's secure
// store.
type Connection struct {
	Agent      string            `json:"agent"`
	Executable string            `json:"executable"`
	Env        map[string]string `json:"env,omitempty"`
	// Provider is the only service a [PiKey] connection may use.
	Provider string `json:"-"`
}

const (
	codex = "codex"
	pi    = "pi"
	// keyEnv is the variable Pi reads the API key from, so that the key never
	// reaches a file.
	keyEnv = "KIT_API_KEY"
)

// Native uses the CLI as the user has it, with whatever account they signed in
// to there.
func Native(cli Installed) Connection {
	return Connection{Agent: cli.Agent, Executable: cli.Executable}
}

// PiKey uses the user's Pi with an API key they entered in the app. provider
// is Pi's name for the service, such as deepseek or openai. home is a directory
// the app owns, because Pi prefers a key stored in the user's own settings.
func PiKey(cli Installed, home, provider, key string) (Connection, error) {
	if cli.Agent != pi {
		return Connection{}, fmt.Errorf("models: %s does not take API keys here", cli.Agent)
	}
	if provider == "" || key == "" {
		return Connection{}, errors.New("models: missing provider or API key")
	}
	auth, err := json.Marshal(map[string]any{
		provider: map[string]string{"type": "api_key", "key": "$" + keyEnv},
	})
	if err != nil {
		return Connection{}, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return Connection{}, err
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), auth, 0o600); err != nil {
		return Connection{}, err
	}
	return Connection{pi, cli.Executable, map[string]string{"PI_CODING_AGENT_DIR": home, keyEnv: key}, provider}, nil
}

// SignIn runs Codex's own login command for a [Native] connection. Codex opens
// the system browser, and SignIn returns once the user has finished there. It
// replaces the login Codex has, so check [Runtime.Status] first.
func SignIn(ctx context.Context, c Connection) error {
	if c.Agent != codex {
		return errors.New("models: only Codex signs in here")
	}
	if err := exec.CommandContext(ctx, c.Executable, "login").Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("models: Codex sign-in: %w", err)
	}
	return nil
}

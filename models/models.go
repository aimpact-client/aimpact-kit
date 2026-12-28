// Package models runs prompts through Pi with an API key of the user's. It
// starts the unmodified Pi with tools off, and Pi talks to the service itself.
package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// keyEnv is the variable Pi reads the API key from, so that the key never
	// reaches a file.
	keyEnv = "KIT_API_KEY"

	answerTimeout = 3 * time.Minute
	listTimeout   = 30 * time.Second
)

// Connection is one service, reached through Pi. It holds the API key in
// memory; keep the key itself in the system's secure store.
type Connection struct {
	Executable string // Pi's
	// Home is a folder the app owns for Pi's settings, because Pi prefers a key
	// stored in the user's own.
	Home     string
	Provider string // Pi's name for the service, such as deepseek or openai
	Key      string

	env []string // more of Pi's environment, for CheckPi
}

// Model is a model as Pi names it for its service.
type Model struct{ Provider, ID, Name string }

// Prompt is one request. Every prompt starts a new conversation.
type Prompt struct {
	Instructions string
	Text         string
	Model        string // the ID of one of the connection's models
}

// Error is a failure of Pi or the service. Code is auth, quota, timeout,
// unavailable or agent.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return "models: " + e.Message }

// Models lists the service's models. Pi also offers the services whose keys it
// finds in the environment, and using one would send mail where the user did
// not agree to, so those are left out.
func (c Connection) Models(ctx context.Context) ([]Model, error) {
	var own []Model
	err := c.run(ctx, listTimeout, "", func(p *process) error {
		var list struct{ Models []Model }
		if err := p.call(map[string]any{"type": "get_available_models"}, &list); err != nil {
			return err
		}
		for _, m := range list.Models {
			if m.Provider == c.Provider {
				own = append(own, m)
			}
		}
		if own == nil {
			return &Error{"agent", "Pi has no models for " + c.Provider}
		}
		return nil
	})
	return own, err
}

// Complete returns the model's whole answer. It runs no other model than the
// one asked for.
func (c Connection) Complete(ctx context.Context, prompt Prompt) (string, error) {
	if prompt.Instructions == "" {
		return "", errors.New("models: no instructions, so Pi would use its own")
	}
	var answer message
	err := c.run(ctx, answerTimeout, prompt.Instructions, func(p *process) error {
		// Pi's --model also accepts names that are only similar; this does not.
		var chosen Model
		if err := p.call(map[string]any{"type": "set_model", "provider": c.Provider, "modelId": prompt.Model}, &chosen); err != nil {
			return err
		}
		if chosen.Provider != c.Provider || chosen.ID != prompt.Model {
			return fmt.Errorf("models: Pi chose %s/%s instead of %s/%s", chosen.Provider, chosen.ID, c.Provider, prompt.Model)
		}
		var err error
		answer, err = p.prompt(prompt.Text)
		return err
	})
	if err != nil {
		return "", err
	}
	switch answer.StopReason {
	case "stop":
		return answer.text(), nil
	case "length":
		return "", &Error{"agent", "the answer was cut off"}
	}
	return "", &Error{errorCode(answer.ErrorMessage), answer.ErrorMessage}
}

// status is where Pi puts the HTTP status before a service's own words: "401:",
// "401 " or "OpenAI API error (401):".
var status = regexp.MustCompile(`^(?:[\w ]+ API error \()?(\d{3})\b`)

func errorCode(message string) string {
	code := googleStatus(message)
	if found := status.FindStringSubmatch(message); found != nil {
		code = found[1]
	}
	switch {
	case code == "401":
		return "auth"
	case code == "402", code == "429":
		return "quota"
	case strings.HasPrefix(code, "5"):
		return "unavailable"
	}
	return "agent"
}

// googleStatus reads Google's error, which Pi passes on as JSON within JSON.
// Google answers a wrong key with 400 and says so in a reason of its own.
func googleStatus(message string) string {
	var outer struct{ Error struct{ Message string } }
	var inner struct {
		Error struct {
			Code    int
			Details []struct{ Reason string }
		}
	}
	if json.Unmarshal([]byte(message), &outer) != nil || json.Unmarshal([]byte(outer.Error.Message), &inner) != nil {
		return ""
	}
	for _, detail := range inner.Error.Details {
		if detail.Reason == "API_KEY_INVALID" {
			return "401"
		}
	}
	return strconv.Itoa(inner.Error.Code)
}

// prepare makes Pi's settings, which name the variable and not the key.
func (c Connection) prepare() error {
	if c.Provider == "" || c.Key == "" {
		return errors.New("models: missing provider or API key")
	}
	auth, err := json.Marshal(map[string]any{
		c.Provider: map[string]string{"type": "api_key", "key": "$" + keyEnv},
	})
	if err != nil {
		return err
	}
	file := filepath.Join(c.Home, "auth.json")
	// Another prompt's Pi may be reading it.
	if old, err := os.ReadFile(file); err == nil && bytes.Equal(old, auth) {
		return nil
	}
	if err := os.MkdirAll(c.Home, 0o700); err != nil {
		return err
	}
	return os.WriteFile(file, auth, 0o600)
}

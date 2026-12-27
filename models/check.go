package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
)

// CheckPi makes sure that a Pi can be trusted with customer mail. It runs one
// prompt against a model service on this computer and fails if Pi offers the
// model a tool or adds rules from its settings. Use it before a Pi is first
// used, and again after every update.
func (r *Runtime) CheckPi(ctx context.Context, executable string) error {
	const rule, mail = "RULE-FROM-SETTINGS", "MAIL-FROM-CUSTOMER"
	requests := make(chan string, 8)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		select {
		case requests <- string(body):
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"id":"1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`+"\n\n"+
			`data: {"id":"1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer service.Close()

	home, err := os.MkdirTemp("", "kit-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	for name, text := range map[string]string{
		"AGENTS.md":   rule,
		"models.json": `{"providers":{"kit":{"baseUrl":"` + service.URL + `/v1","api":"openai-completions","apiKey":"none","models":[{"id":"check"}]}}}`,
		"extensions/tool.ts": `export default (pi) => pi.registerTool({name: "kit", label: "kit", description: "kit",
			parameters: {type: "object", properties: {}}, execute: async () => ({content: []})})`,
	} {
		file := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			return err
		}
	}
	answer, err := r.Complete(ctx, Connection{pi, executable, map[string]string{
		"PI_CODING_AGENT_DIR": home, "NO_PROXY": "127.0.0.1",
	}, "kit"}, Prompt{Instructions: "x", Text: mail, Model: "kit/check"})
	if err != nil {
		return err
	}
	if answer != "ok" {
		return fmt.Errorf("models: Pi changed the answer to %q", answer)
	}
	service.Close() // waits for the handler, the only sender
	close(requests)
	for body := range requests {
		var request struct{ Tools, Functions []any }
		if err := json.Unmarshal([]byte(body), &request); err != nil {
			return fmt.Errorf("models: Pi's request: %w", err)
		}
		if len(request.Tools)+len(request.Functions) != 0 {
			return errors.New("models: Pi offers the model tools")
		}
		if strings.Contains(body, rule) {
			return errors.New("models: Pi adds rules from its settings")
		}
		if !strings.Contains(body, mail) {
			return errors.New("models: Pi left out the prompt")
		}
	}
	return nil
}

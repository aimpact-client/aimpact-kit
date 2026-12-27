package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Verify checks a deployed MCP Worker: it is up, it turns away callers without
// the token, and it lists tools to callers with it. It returns their names.
func Verify(ctx context.Context, client *http.Client, address, token string) ([]string, error) {
	status, _, err := request(ctx, client, http.MethodGet, address+"/healthz", "", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("worker: /healthz answered %d", status)
	}
	list := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	status, _, err = request(ctx, client, http.MethodPost, address+"/mcp", "", list)
	if err != nil {
		return nil, err
	}
	if status != http.StatusUnauthorized {
		return nil, fmt.Errorf("worker: /mcp answered %d without a token, want 401", status)
	}
	status, body, err := request(ctx, client, http.MethodPost, address+"/mcp", token, list)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("worker: tools/list answered %d", status)
	}
	var reply struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return nil, fmt.Errorf("worker: tools/list: %w", err)
	}
	if len(reply.Result.Tools) == 0 {
		return nil, errors.New("worker: tools/list named no tools")
	}
	var names []string
	for _, tool := range reply.Result.Tools {
		names = append(names, tool.Name)
	}
	return names, nil
}

func request(ctx context.Context, client *http.Client, method, url, token string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	// Streamable HTTP servers may answer a single request as an event stream.
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		for line := range strings.Lines(string(data)) {
			if event, ok := strings.CutPrefix(line, "data:"); ok {
				data = []byte(event)
			}
		}
	}
	return res.StatusCode, data, nil
}

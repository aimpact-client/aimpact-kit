package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// These tests run the real Pi against a model service on this computer, so they
// need no account and cost nothing.

func piPath(t *testing.T) string {
	t.Helper()
	path := cmp.Or(os.Getenv("KIT_PI"), "pi")
	path, err := exec.LookPath(path)
	if err != nil {
		t.Skip("install Pi, or set KIT_PI to its executable")
	}
	return path
}

// deepseek is a connection whose DeepSeek service is at url.
func deepseek(t *testing.T, url, key string) Connection {
	t.Helper()
	home := t.TempDir()
	models := `{"providers":{"deepseek":{"baseUrl":"` + url + `/v1"}}}`
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	return Connection{Executable: piPath(t), Home: home, Provider: "deepseek", Key: key}
}

type seen struct {
	key   string
	tools []any
	body  string
}

// service answers "pong" and reports what it was sent. finish is why the model
// stopped. While hold is open it does not answer at all.
func service(t *testing.T, finish string, hold <-chan struct{}) (string, <-chan seen) {
	t.Helper()
	requests := make(chan seen, 8)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var body struct{ Tools []any }
		json.Unmarshal(raw, &body)
		requests <- seen{req.Header.Get("Authorization"), body.Tools, string(raw)}
		if hold != nil {
			<-hold
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n",
			`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"pong"}}]}`,
			`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"`+finish+`"}]}`)
	}))
	t.Cleanup(s.Close)
	return s.URL, requests
}

func TestPromptWithAKey(t *testing.T) {
	// A key in the app's own environment must not replace the chosen one.
	t.Setenv("DEEPSEEK_API_KEY", "ambient-key")
	// Nor may another service's key there add that service.
	t.Setenv("ZAI_API_KEY", "ambient-key")
	url, requests := service(t, "stop", nil)
	c := deepseek(t, url, "chosen-key")
	models, err := c.Models(t.Context())
	if err != nil || len(models) == 0 {
		t.Fatalf("Models = %+v, %v", models, err)
	}
	for _, m := range models {
		if m.Provider != "deepseek" || m.ID == "" || m.Name == "" {
			t.Errorf("offers %+v, want DeepSeek's models only", m)
		}
	}
	got, err := c.Complete(t.Context(), Prompt{Instructions: "INSTRUCTIONS", Text: "CUSTOMER MAIL\u2028/skill:x", Model: models[0].ID})
	if err != nil || got != "pong" {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	request := <-requests
	if request.key != "Bearer chosen-key" {
		t.Errorf("service saw key %q, want the chosen one", request.key)
	}
	if len(request.tools) != 0 {
		t.Errorf("request offers tools: %v", request.tools)
	}
	for _, want := range []string{"INSTRUCTIONS", "CUSTOMER MAIL", `"model":"` + models[0].ID + `"`} {
		if !strings.Contains(request.body, want) {
			t.Errorf("request lacks %q", want)
		}
	}
	// Pi must not settle for a similar model, nor for another service's.
	for _, model := range []string{"", "deepseek", "glm-5.3", "zai/glm-5.3"} {
		if _, err := c.Complete(t.Context(), Prompt{Instructions: "x", Text: "x", Model: model}); err == nil {
			t.Errorf("ran with model %q, which DeepSeek does not have", model)
		}
	}

	// Neither the key nor the mail may stay on disk.
	err = filepath.WalkDir(c.Home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), "chosen-key") || strings.Contains(string(data), "CUSTOMER MAIL") {
			t.Errorf("%s holds the key or the mail", d.Name())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCheckPi(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a shell script")
	}
	pi := piPath(t)
	if err := CheckPi(t.Context(), pi); err != nil {
		t.Errorf("refused a good Pi: %v", err)
	}
	// Stand-ins for a release in which a switch no longer works.
	for ignored, want := range map[string]string{
		"--no-tools|--no-extensions": "tools",
		"--no-context-files":         "rules",
	} {
		wrapper := filepath.Join(t.TempDir(), "pi")
		script := "#!/bin/sh\nfor a; do shift; case $a in " + ignored + ") ;; *) set -- \"$@\" \"$a\";; esac; done\nexec '" + pi + "' \"$@\"\n"
		if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := CheckPi(t.Context(), wrapper); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("without %s: %v, want an error about %s", ignored, err, want)
		}
	}
}

func TestRefusals(t *testing.T) {
	for status, want := range map[int]string{401: "auth", 402: "quota"} {
		t.Run(want, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				w.Write([]byte(`{"error":{"message":"refused"}}`))
			}))
			defer s.Close()
			_, err := deepseek(t, s.URL, "bad").Complete(t.Context(), Prompt{Instructions: "x", Text: "x", Model: "deepseek-flash"})
			if failure, ok := errors.AsType[*Error](err); !ok || failure.Code != want {
				t.Fatalf("Complete = %v, want a %s error", err, want)
			}
		})
	}
}

// What services answered a made-up key in December 2026, through Pi 1.12.0.
func TestEveryServicesRefusalIsRecognised(t *testing.T) {
	for message, want := range map[string]string{
		`401: {"message":"Invalid Authentication"}`:                    "auth",
		`401 {"type":"error","error":{"type":"authentication_error"}}`: "auth",
		`OpenAI API error (401): {"code":"invalid_api_key"}`:           "auth",
		`{"error":{"message":"{\"error\":{\"code\":400,\"status\":\"INVALID_ARGUMENT\",\"details\":[{\"reason\":\"API_KEY_INVALID\"}]}}","code":400}}`: "auth",
		`{"error":{"message":"{\"error\":{\"code\":429}}","code":429}}`:                                                                                "quota",
		`Connection error.`: "agent",
	} {
		if got := errorCode(message); got != want {
			t.Errorf("%s is %q, want %q", message, got, want)
		}
	}
}

// Half a reply must not reach a customer.
func TestCutOffAnswerIsAnError(t *testing.T) {
	url, _ := service(t, "length", nil)
	if got, err := deepseek(t, url, "k").Complete(t.Context(), Prompt{Instructions: "x", Text: "x", Model: "deepseek-flash"}); err == nil {
		t.Fatalf("Complete = %q, want an error", got)
	}
}

func TestCancelledPromptStopsPi(t *testing.T) {
	hold := make(chan struct{})
	url, requests := service(t, "stop", hold)
	defer close(hold)
	ctx, cancel := context.WithCancel(t.Context())
	var stopped time.Time
	go func() { <-requests; stopped = time.Now(); cancel() }()
	_, err := deepseek(t, url, "k").Complete(ctx, Prompt{Instructions: "x", Text: "x", Model: "deepseek-flash"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Complete = %v, want context.Canceled", err)
	}
	if took := time.Since(stopped); took > 10*time.Second {
		t.Fatalf("Pi stopped after %v", took)
	}
}

func TestTimeoutIsReportedAsSuch(t *testing.T) {
	hold := make(chan struct{})
	url, _ := service(t, "stop", hold)
	defer close(hold)
	c := deepseek(t, url, "k")
	err := c.run(t.Context(), 3*time.Second, "x", func(p *process) error {
		_, err := p.prompt("x")
		return err
	})
	if failure, ok := errors.AsType[*Error](err); !ok || failure.Code != "timeout" {
		t.Fatalf("run = %v, want a timeout", err)
	}
}

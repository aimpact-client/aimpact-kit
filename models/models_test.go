package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// These tests run the real sidecar and the real CLIs against a model service
// on this computer, so they need no account and cost nothing.

func start(t *testing.T) (*Runtime, map[string]string) {
	t.Helper()
	bin := os.Getenv("KIT_MODELS_BIN")
	if bin == "" {
		bin = "../sidecar/target/debug/kit-models"
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skip("build the sidecar first: cargo build --manifest-path sidecar/Cargo.toml")
	}
	r, err := Start(bin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Errorf("sidecar exit: %v", err)
		}
	})
	found, err := r.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, cli := range found {
		paths[cli.Agent] = cli.Executable
	}
	return r, paths
}

type seen struct {
	key   string
	tools []any
	body  string
}

// service answers all three wire formats with "pong" and reports what it was sent.
// While hold is open it does not answer at all.
func service(t *testing.T, hold <-chan struct{}) (string, <-chan seen) {
	t.Helper()
	requests := make(chan seen, 8)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.NotFound(w, req)
			return
		}
		var body map[string]any
		json.NewDecoder(req.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		tools, _ := body["tools"].([]any)
		requests <- seen{req.Header.Get("Authorization") + req.Header.Get("X-Api-Key"), tools, string(raw)}
		if hold != nil {
			<-hold
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		events := anthropicEvents
		switch {
		case strings.HasSuffix(req.URL.Path, "/responses"):
			events = responsesEvents
		case strings.HasSuffix(req.URL.Path, "/chat/completions"):
			events = chatEvents
		}
		for _, event := range events {
			var kind struct{ Type string }
			json.Unmarshal([]byte(event), &kind)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind.Type, event)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL, requests
}

const answer = `{"type":"message","role":"assistant","id":"m1","status":"completed","content":[{"type":"output_text","text":"pong","annotations":[]}]}`

var responsesEvents = []string{
	`{"type":"response.created","response":{"id":"r1"}}`,
	`{"type":"response.output_item.done","output_index":0,"item":` + answer + `}`,
	`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + answer + `],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
}

var chatEvents = []string{
	`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"pong"}}]}`,
	`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
}

var anthropicEvents = []string{
	`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
	`{"type":"message_stop"}`,
}

// piHome is an app-owned Pi directory whose DeepSeek service is at url.
func piHome(t *testing.T, url string) string {
	t.Helper()
	home := t.TempDir()
	models := `{"providers":{"deepseek":{"baseUrl":"` + url + `/v1"}}}`
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestPiKey(t *testing.T) {
	// A key in the app's own environment must not replace the chosen one.
	t.Setenv("DEEPSEEK_API_KEY", "ambient-key")
	// Nor may another service's key there add that service.
	t.Setenv("ZAI_API_KEY", "ambient-key")
	r, paths := start(t)
	if paths["pi"] == "" {
		t.Skip("Pi is not installed")
	}
	url, requests := service(t, nil)
	home := piHome(t, url)
	c, err := PiKey(Installed{Agent: "pi", Executable: paths["pi"]}, home, "deepseek", "chosen-key")
	if err != nil {
		t.Fatal(err)
	}
	models, err := r.Models(t.Context(), c)
	if err != nil || len(models) == 0 {
		t.Fatalf("Models = %+v, %v", models, err)
	}
	for _, m := range models {
		if !strings.HasPrefix(m.ID, "deepseek/") {
			t.Errorf("offers %s, want DeepSeek's models only", m.ID)
		}
	}
	got, err := r.Complete(t.Context(), c, Prompt{Instructions: "INSTRUCTIONS", Text: "CUSTOMER MAIL", Model: models[0].ID})
	if err != nil || got != "pong" {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	request := <-requests
	if request.key != "Bearer chosen-key" {
		t.Errorf("service saw key %q, want the chosen one", request.key)
	}
	checkPrompt(t, request)
	for _, model := range []string{"", "zai/glm-5.3"} {
		if _, err := r.Complete(t.Context(), c, Prompt{Text: "x", Model: model}); err == nil {
			t.Errorf("ran with model %q, which may be another service's", model)
		}
	}

	// Neither the key nor the mail may stay on disk.
	err = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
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
	r, paths := start(t)
	if paths["pi"] == "" {
		t.Skip("Pi is not installed")
	}
	if err := r.CheckPi(t.Context(), paths["pi"]); err != nil {
		t.Errorf("refused a good Pi: %v", err)
	}
	// Stand-ins for a release in which a switch no longer works.
	for ignored, want := range map[string]string{
		"--no-tools|--no-extensions": "tools",
		"--no-context-files":         "rules",
	} {
		wrapper := filepath.Join(t.TempDir(), "pi")
		script := "#!/bin/sh\nfor a; do shift; case $a in " + ignored + ") ;; *) set -- \"$@\" \"$a\";; esac; done\nexec '" + paths["pi"] + "' \"$@\"\n"
		if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := r.CheckPi(t.Context(), wrapper); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("without %s: %v, want an error about %s", ignored, err, want)
		}
	}
}

func TestRejectedKeyIsReportedAsSuch(t *testing.T) {
	r, paths := start(t)
	if paths["pi"] == "" {
		t.Skip("Pi is not installed")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"message":"Invalid API key","type":"authentication_error"}}`))
	}))
	defer s.Close()
	c, err := PiKey(Installed{Agent: "pi", Executable: paths["pi"]}, piHome(t, s.URL), "deepseek", "bad")
	if err != nil {
		t.Fatal(err)
	}
	models, err := r.Models(t.Context(), c)
	if err != nil || len(models) == 0 {
		t.Fatalf("Models = %+v, %v", models, err)
	}
	_, err = r.Complete(t.Context(), c, Prompt{Instructions: "x", Text: "x", Model: models[0].ID})
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "auth" {
		t.Fatalf("Complete = %#v, want an auth error", err)
	}
}

// checkPrompt checks that a request holds our prompt and nothing else that
// matters. Customer mail is untrusted, so the model must have nothing to call.
func checkPrompt(t *testing.T, request seen) {
	t.Helper()
	if len(request.tools) != 0 {
		t.Errorf("request offers tools: %v", request.tools)
	}
	if strings.Contains(request.body, "PERSONAL RULE") {
		t.Error("request carries the user's own rules")
	}
	for _, want := range []string{"INSTRUCTIONS", "CUSTOMER MAIL"} {
		if !strings.Contains(request.body, want) {
			t.Errorf("request lacks %q", want)
		}
	}
}

// The native CLIs keep the account and service the user set up in them, while
// the user's rules, tools and MCP servers stay out of our prompts.
func TestNativeCLIKeepsTheUsersAccount(t *testing.T) {
	url, requests := service(t, nil)
	home := t.TempDir()
	for name, text := range map[string]string{
		"CLAUDE.md": "PERSONAL RULE", "AGENTS.md": "PERSONAL RULE", "settings.json": `{"advisorModel":"opus"}`,
		"config.toml": "model_provider = \"own\"\n[model_providers.own]\nname = \"own\"\nwire_api = \"responses\"\n" +
			"env_key = \"OWN_KEY\"\nbase_url = \"" + url + "/v1\"\n[mcp_servers.own]\ncommand = \"cat\"\n",
		"models.json": `{"providers":{"own":{"baseUrl":"` + url + `/v1","api":"openai-completions","apiKey":"$OWN_KEY","models":[{"id":"m"}]}}}`,
		"extensions/tool.ts": `export default (pi) => pi.registerTool({name: "own", label: "own", description: "own",
			parameters: {type: "object", properties: {}}, execute: async () => ({content: []})})`,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(home, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"CODEX_HOME": home, "OWN_KEY": "own-key",
		"CLAUDE_CONFIG_DIR": home, "ANTHROPIC_BASE_URL": url, "ANTHROPIC_API_KEY": "own-key",
		"PI_CODING_AGENT_DIR": home,
	} {
		t.Setenv(name, value)
	}
	r, paths := start(t)
	for _, agent := range []string{"codex", "claude", "pi"} {
		t.Run(agent, func(t *testing.T) {
			if paths[agent] == "" {
				t.Skip("not installed")
			}
			c := Native(Installed{Agent: agent, Executable: paths[agent]})
			model := map[string]string{"codex": "m", "claude": "claude-sonnet-5-6", "pi": "own/m"}[agent]
			got, err := r.Complete(t.Context(), c, Prompt{Instructions: "INSTRUCTIONS", Text: "CUSTOMER MAIL", Model: model})
			if err != nil || got != "pong" {
				t.Fatalf("Complete = %q, %v", got, err)
			}
			request := <-requests
			if !strings.HasSuffix(request.key, "own-key") {
				t.Errorf("service saw key %q, want the user's own", request.key)
			}
			checkPrompt(t, request)
		})
	}
}

func TestCancelledPromptLeavesTheRuntimeUsable(t *testing.T) {
	// Codex stays up between prompts and Windows keeps its files locked, so the
	// homes have to outlive the runtime.
	homes := t.TempDir()
	r, paths := start(t)
	for agent, model := range map[string]string{"codex": "m", "pi": "own/m"} {
		t.Run(agent, func(t *testing.T) {
			if paths[agent] == "" {
				t.Skip("not installed")
			}
			// connect sets the CLI up for a service that holds its answer.
			connect := func(hold <-chan struct{}) (Connection, <-chan seen) {
				url, requests := service(t, hold)
				home, err := os.MkdirTemp(homes, agent)
				if err != nil {
					t.Fatal(err)
				}
				for name, text := range map[string]string{
					"config.toml": "model_provider = \"own\"\n[model_providers.own]\nname = \"own\"\nwire_api = \"responses\"\nbase_url = \"" + url + "/v1\"\n",
					"models.json": `{"providers":{"own":{"baseUrl":"` + url + `/v1","api":"openai-completions","apiKey":"k","models":[{"id":"m"}]}}}`,
				} {
					if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return Connection{agent, paths[agent], map[string]string{"CODEX_HOME": home, "PI_CODING_AGENT_DIR": home}, ""}, requests
			}
			hold := make(chan struct{})
			defer close(hold)
			c, requests := connect(hold)
			ctx, cancel := context.WithCancel(t.Context())
			go func() { <-requests; cancel() }()
			if _, err := r.Complete(ctx, c, Prompt{Instructions: "x", Text: "x", Model: model}); !errors.Is(err, context.Canceled) {
				t.Fatalf("Complete = %v, want context.Canceled", err)
			}
			c, _ = connect(nil)
			if got, err := r.Complete(t.Context(), c, Prompt{Instructions: "x", Text: "x", Model: model}); err != nil || got != "pong" {
				t.Fatalf("next Complete = %q, %v", got, err)
			}
		})
	}
}

// The real sign-in needs a person in a browser, so a stand-in for Codex checks
// that its own login command runs.
func TestSignInRunsCodexLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	fake := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\n[ \"$*\" = login ] && echo done > \"$CODEX_HOME/auth.json\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SignIn(t.Context(), Native(Installed{Agent: "codex", Executable: fake})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
		t.Error("codex login did not run")
	}
	if err := SignIn(t.Context(), Native(Installed{Agent: "claude", Executable: fake})); err == nil {
		t.Error("the app offered a Claude.ai sign-in")
	}
}

func TestStatusOfASignedOutCLI(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	r, paths := start(t)
	if paths["codex"] == "" {
		t.Skip("Codex is not installed")
	}
	status, err := r.Status(t.Context(), Native(Installed{Agent: "codex", Executable: paths["codex"]}))
	if err != nil || status.SignedIn == nil || *status.SignedIn {
		t.Fatalf("an empty home is signed in: %+v, %v", status, err)
	}
}

// TestSignedInCLI spends a few tokens of the account the CLI is signed in to.
func TestSignedInCLI(t *testing.T) {
	agent := os.Getenv("KIT_NATIVE")
	if agent == "" {
		t.Skip("set KIT_NATIVE to codex, claude or pi")
	}
	r, _ := start(t)
	executable, err := exec.LookPath(agent)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	got, err := r.Complete(ctx, Native(Installed{Agent: agent, Executable: executable}), Prompt{
		Instructions: "Answer in digits only.", Text: "What is 6 times 7?",
	})
	if err != nil || !strings.Contains(got, "42") {
		t.Fatalf("Complete = %q, %v", got, err)
	}
}

package worker

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// cloudflare stands in for the Cloudflare API, so that the real cf runs
// without an account. An empty subdomain is an account that is new to Workers.
type cloudflare struct {
	subdomain string

	mu      sync.Mutex
	uploads []string
}

func (a *cloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	status, result := http.StatusOK, any(map[string]any{"id": "v1", "enabled": true, "startup_time_ms": 1})
	switch {
	case r.Header.Get("Authorization") != "Bearer chosen-token":
		status = http.StatusForbidden
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/v4/accounts"):
		result = []Account{{"acc1", "Shop"}, {"acc2", "Other"}}
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/acc1/workers/subdomain") && a.subdomain != "":
		result = map[string]any{"subdomain": a.subdomain}
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/scripts/gmail-cs-mcp/subdomain"):
		result = map[string]any{"enabled": false, "previews_enabled": false}
	case r.Method == http.MethodGet:
		status = http.StatusNotFound
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/acc1/workers/scripts/gmail-cs-mcp"):
		a.mu.Lock()
		a.uploads = append(a.uploads, string(body))
		a.mu.Unlock()
	}
	reply := map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": result}
	if status != http.StatusOK {
		reply = map[string]any{"success": false, "messages": []any{}, "result": nil,
			"errors": []any{map[string]any{"code": 10007, "message": "not found"}}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(reply)
}

func cli(t *testing.T, api *cloudflare) CLI {
	t.Helper()
	command := strings.Fields(os.Getenv("KIT_CF"))
	if len(command) == 0 {
		t.Skip("set KIT_CF to the command that runs cf 1.4 or later")
	}
	// The user's own Cloudflare settings must not reach the deployment.
	t.Setenv("CLOUDFLARE_API_TOKEN", "ambient-token")
	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "ambient-account")
	s := httptest.NewServer(api)
	t.Cleanup(s.Close)
	return CLI{Command: command, ConfigDir: t.TempDir(), Env: []string{
		"CLOUDFLARE_API_BASE_URL=" + s.URL + "/client/v4", "CLOUDFLARE_API_TOKEN=chosen-token",
	}}
}

func TestDeploy(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	api := &cloudflare{subdomain: "shop"}
	c := cli(t, api)
	accounts, err := c.Accounts(t.Context())
	if err != nil || len(accounts) != 2 || accounts[0] != (Account{"acc1", "Shop"}) {
		t.Fatalf("Accounts = %v, %v", accounts, err)
	}
	// A dollar sign must arrive as it is, not be expanded.
	secrets := GmailSecrets("client", "client-secret", "refresh", "pa$HOME")
	address, err := c.Deploy(t.Context(), GmailBuild(), "acc1", secrets)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://gmail-cs-mcp.shop.workers.dev"; address != want {
		t.Errorf("address = %q, want %q", address, want)
	}
	if len(api.uploads) != 1 {
		t.Fatalf("%d uploads, want 1", len(api.uploads))
	}
	for _, want := range []string{`"text":"pa$HOME"`, `"text":"refresh"`, "/healthz"} {
		if !strings.Contains(api.uploads[0], want) {
			t.Errorf("upload lacks %s", want)
		}
	}
	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range left {
		if strings.HasPrefix(entry.Name(), "kit-worker-") {
			t.Errorf("secrets left behind in %s", entry.Name())
		}
	}
}

func TestDeployFailures(t *testing.T) {
	t.Run("missing secret", func(t *testing.T) {
		api := &cloudflare{subdomain: "shop"}
		_, err := cli(t, api).Deploy(t.Context(), GmailBuild(), "acc1", map[string]string{"MCP_AUTH_TOKEN": "a", "GOOGLE_CLIENT_ID": "b", "GOOGLE_CLIENT_SECRET": "c"})
		var failure *Error
		if !errors.As(err, &failure) || !strings.Contains(failure.Message, "GOOGLE_REFRESH_TOKEN") {
			t.Errorf("err = %v, want one naming GOOGLE_REFRESH_TOKEN", err)
		}
		if len(api.uploads) != 0 {
			t.Error("uploaded anyway")
		}
	})
	t.Run("account new to Workers", func(t *testing.T) {
		_, err := cli(t, &cloudflare{}).Deploy(t.Context(), GmailBuild(), "acc1",
			GmailSecrets("a", "b", "c", "d"))
		var missing *SubdomainError
		if !errors.As(err, &missing) || missing.URL != "https://dash.cloudflare.com/acc1/workers/onboarding" {
			t.Errorf("err = %v, want a SubdomainError for acc1", err)
		}
	})
}

// serveWorker runs the embedded build in Cloudflare's own runtime.
const serveWorker = `
const wrangler = require("module").createRequire(require("fs").realpathSync("node_modules/wrangler/package.json"));
const { Miniflare, convertV4MiniflareOptions } = wrangler("miniflare");
const mf = new Miniflare(convertV4MiniflareOptions({
	modules: true, modulesRoot: process.argv[1], scriptPath: process.argv[1] + "/index.js", compatibilityDate: "2026-12-01",
	bindings: { GOOGLE_CLIENT_ID: "a", GOOGLE_CLIENT_SECRET: "b", GOOGLE_REFRESH_TOKEN: "c", MCP_AUTH_TOKEN: "secret" },
}));
mf.ready.then((url) => console.log(url.origin));
process.stdin.resume().on("end", () => mf.dispose());
`

func TestVerifyAcceptsTheGmailWorker(t *testing.T) {
	if _, err := os.Stat("../gmail-mcp/node_modules/wrangler"); err != nil {
		t.Skip("run npm install in gmail-mcp first")
	}
	bundle, err := filepath.Abs("dist/v1/workers/default/bundle")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", serveWorker, bundle)
	cmd.Dir = "../gmail-mcp"
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer stdin.Close()
	address, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	names, err := Verify(t.Context(), http.DefaultClient, strings.TrimSpace(address), "secret")
	if err != nil || len(names) != 4 {
		t.Fatalf("Verify = %v, %v, want the four tools", names, err)
	}
}

func TestVerify(t *testing.T) {
	for _, test := range []struct {
		name, reply, contentType string
		open, ok                 bool
	}{
		{"json", `{"result":{"tools":[{"name":"search_threads"}]}}`, "application/json", false, true},
		{"event stream", "event: message\ndata: {\"result\":{\"tools\":[{\"name\":\"search_threads\"}]}}\n\n", "text/event-stream", false, true},
		{"open to anyone", `{"result":{"tools":[{"name":"search_threads"}]}}`, "application/json", true, false},
		{"no tools", `{"result":{"tools":[]}}`, "application/json", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mcp" {
					if !test.open && r.Header.Get("Authorization") != "Bearer secret" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Header().Set("Content-Type", test.contentType)
					io.WriteString(w, test.reply)
				}
			}))
			defer s.Close()
			names, err := Verify(t.Context(), s.Client(), s.URL, "secret")
			if ok := err == nil && len(names) == 1 && names[0] == "search_threads"; ok != test.ok {
				t.Errorf("Verify = %v, %v", names, err)
			}
		})
	}
}

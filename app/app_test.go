package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/aimpact-client/aimpact-kit/models"
)

func TestMain(m *testing.M) { nsgotest.Main(m) }

// fakeAI stands in for the CLIs and the Pi download, so that no test reaches
// the network, an account or the keychain.
type fakeAI struct {
	mu       sync.Mutex
	version  string
	installs []error       // what each install ends with, in order
	hold     chan struct{} // an install waits for it at 40%
	clis     []models.Installed
	signedIn bool
	goodKey  string
	used     models.Connection
}

func (f *fakeAI) engine() (*engine, error) {
	return &engine{agents: f, pi: f, home: "unused", close: func() {}, signIn: func(context.Context, models.Connection) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.signedIn = true
		return nil
	}}, nil
}

func (f *fakeAI) Current() (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version, "/pi/" + f.version, nil
}

func (f *fakeAI) Latest(context.Context) (string, error) { return "v1.12.0", nil }

func (f *fakeAI) Install(_ context.Context, version string, progress func(done, total int64)) error {
	progress(40, 100)
	<-f.hold
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.installs[0]
	f.installs = f.installs[1:]
	if err == nil {
		f.version = version
	}
	return err
}

func (f *fakeAI) Discover(context.Context) ([]models.Installed, error) { return f.clis, nil }
func (f *fakeAI) CheckPi(context.Context, string) error                { return nil }

func (f *fakeAI) Status(context.Context, models.Connection) (models.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return models.Status{SignedIn: new(f.signedIn)}, nil
}

func (f *fakeAI) Models(_ context.Context, c models.Connection) ([]models.Model, error) {
	if c.Agent == agentClaude {
		return nil, nil // it has no list
	}
	return []models.Model{{ID: "fast", Name: "Fast"}, {ID: "smart", Name: "Smart"}}, nil
}

func (f *fakeAI) Complete(_ context.Context, c models.Connection, _ models.Prompt) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.used = c
	if c.Agent == agentPi && c.Env["KIT_API_KEY"] != f.goodKey {
		return "", &models.Error{Code: "auth", Message: "401 invalid key"}
	}
	return "OK", nil
}

func startApp(t *testing.T, f *fakeAI, demo bool, opts ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	opts = append([]nsgotest.Option{nsgotest.Size(1080, 720), nsgotest.Locale("zh-Hant-TW")}, opts...)
	return nsgotest.StartApp(t, func(app *core.Scope) {
		start(app, func() (*engine, error) {
			e, err := f.engine()
			e.home = t.TempDir()
			return e, err
		}, demo)
	}, opts...)
}

// A shop owner without anything installed: the first download fails, the second
// goes on while they look at another page, and only a key that works is kept.
func TestSetupWithAKey(t *testing.T) {
	f := &fakeAI{installs: []error{errors.New("connection reset"), nil}, hold: make(chan struct{}, 2), goodKey: "good"}
	app := startApp(t, f, false)
	app.Press("id:setup-ai")
	f.hold <- struct{}{}
	app.WaitFor("id:pi-install", 5*time.Second)
	app.Press("id:pi-install")
	app.WaitFor("text:原來的版本沒有變動", 5*time.Second)

	app.Press("id:pi-install")
	app.WaitFor("text:正在下載 40%", 5*time.Second)
	app.Screenshot("ai-install")
	app.Press("id:nav-today")
	f.hold <- struct{}{}
	app.Press("id:nav-settings")
	app.WaitFor("id:key", 5*time.Second)

	next := func(key string) {
		app.Clear("id:key")
		app.Type("id:key", key)
		app.Press("id:ai-next")
		app.WaitFor("id:model", 5*time.Second)
	}
	app.Screenshot("ai-key")
	app.Press("id:provider")
	app.Screenshot("ai-providers")
	app.Type("text:搜尋服務商", "智譜")
	app.WaitFor("id:provider-zai-coding-cn", 5*time.Second)
	if app.Exists("id:provider-openai") {
		t.Fatal("the search shows other services")
	}
	app.Clear("text:智譜")
	app.Press("id:provider-deepseek")
	next("bad")
	if app.Enabled("id:ai-test") {
		t.Fatal("a key can be tried without a model")
	}
	app.Press("id:model")
	app.WaitFor("id:model-smart", 5*time.Second)
	app.Press("id:model-smart")
	app.WaitUntil(5*time.Second, func() bool { return app.Enabled("id:ai-test") })
	app.Press("id:ai-test")
	app.WaitFor("text:金鑰或帳號無效", 5*time.Second)
	app.Screenshot("ai-rejected")
	if kept := app.Secrets.Items(); len(kept) != 0 {
		t.Fatalf("the rejected key was kept: %v", kept)
	}

	app.Press("id:ai-back")
	next("good")
	app.Press("id:ai-test")
	app.WaitFor("id:ai-current >> text:Smart", 5*time.Second)
	app.Screenshot("ai-connected")
	if stored, _ := app.Storage().GetItem("ai"); !strings.Contains(stored, `"provider":"deepseek"`) || strings.Contains(stored, "good") {
		t.Fatalf("the settings hold %s, want the provider and no key", stored)
	}
	app.Press("id:nav-today")
	if app.Exists("id:setup-ai") {
		t.Fatal("today still asks to connect the AI")
	}

	// Another model of the same service does not need the key again.
	app.Press("id:nav-settings")
	app.Press("id:ai-change")
	app.Press("id:ai-next")
	app.WaitFor("id:model", 5*time.Second)
	app.Press("id:ai-test")
	app.WaitFor("id:ai-current", 5*time.Second)
	if f.used.Env["KIT_API_KEY"] != "good" {
		t.Fatal("the stored key was not used")
	}
}

func TestSetupWithASignedOutCLI(t *testing.T) {
	f := &fakeAI{clis: []models.Installed{{Agent: agentCodex, Executable: "/bin/codex", Version: "0.159.1"}}}
	app := startApp(t, f, false)
	app.Press("id:nav-settings")
	app.WaitFor("id:source-codex", 5*time.Second)
	app.Press("id:source-codex")
	app.WaitFor("id:ai-signin", 5*time.Second)
	app.Press("id:ai-signin")
	app.WaitFor("id:model", 5*time.Second)
	app.Press("id:ai-test")
	app.WaitFor("id:ai-current", 5*time.Second)
	if f.used.Agent != agentCodex || len(f.used.Env) != 0 {
		t.Fatalf("the prompt went through %+v, want Codex as the user has it", f.used)
	}
}

func TestSetupWithACLIThatListsNoModels(t *testing.T) {
	f := &fakeAI{signedIn: true, clis: []models.Installed{{Agent: agentClaude, Executable: "/bin/claude", Version: "2.1.358"}}}
	app := startApp(t, f, false)
	app.Press("id:nav-settings")
	app.WaitFor("id:source-claude", 5*time.Second)
	app.Press("id:source-claude")
	app.WaitFor("id:ai-test", 5*time.Second)
	app.Press("id:ai-test")
	app.WaitFor("id:ai-current", 5*time.Second)
}

// A key belongs to the service it was pasted for.
func TestKeyDoesNotFollowToAnotherService(t *testing.T) {
	f := &fakeAI{version: "v1.12.0", clis: []models.Installed{{Agent: agentCodex, Executable: "/bin/codex", Version: "0.159.1"}}}
	app := startApp(t, f, false)
	app.Press("id:nav-settings")
	app.WaitFor("id:key", 5*time.Second)
	app.Press("id:provider")
	app.WaitFor("id:provider-openai", 5*time.Second)
	app.Press("id:provider-openai")
	app.Type("id:key", "openai-key")
	app.Press("id:source-codex")
	app.WaitFor("id:ai-signin", 5*time.Second)
	app.Press("id:source-key") // back at the first service, DeepSeek
	app.WaitFor("id:key", 5*time.Second)
	if app.Enabled("id:ai-next") {
		t.Fatal("the key for OpenAI would go to DeepSeek")
	}
}

func TestServiceWithoutMail(t *testing.T) {
	app := startApp(t, &fakeAI{}, false)
	app.Press("id:nav-service")
	app.Find("text:尚未連接 Gmail")
	app.Screenshot("service-disconnected")
}

func TestAnswerMail(t *testing.T) {
	app := startApp(t, &fakeAI{}, true)
	app.Find("id:demo-notice")
	app.Screenshot("today")
	app.Press("id:stat-overdue")
	app.Find("id:threads >> text:林小姐")
	if app.Exists("id:threads >> text:陳先生") {
		t.Fatal("mail from today shows as overdue")
	}
	app.Press("id:threads >> text:林小姐")
	app.Press("id:directions >> text:同意退款")
	if got := app.Find("id:draft").Text; !strings.Contains(got, "退貨退款") {
		t.Fatalf("the draft is %q, want the refund's", got)
	}
	app.Screenshot("service")
	if app.Enabled("id:save-draft") {
		t.Fatal("made-up mail can be saved to Gmail")
	}
	app.Clear("id:draft")
	app.Type("id:draft", "改過的回信")
	app.Press("id:threads >> text:王先生")
	app.Find("text:請自行回覆")
	app.Press("id:threads >> text:林小姐")
	app.Press("id:copy-draft")
	if got := app.Clipboard; got != "改過的回信" {
		t.Fatalf("copied %q, want the owner's own words", got)
	}
}

// The setup with nothing faked: the official Pi, its list of models, and
// DeepSeek refusing a made-up key.
func TestOfficialPi(t *testing.T) {
	if os.Getenv("KIT_PI_DOWNLOAD") == "" {
		t.Skip("set KIT_PI_DOWNLOAD and KIT_MODELS_BIN to install the official release")
	}
	open := openEngine(t.TempDir())
	var e *engine
	app := nsgotest.StartApp(t, func(app *core.Scope) {
		start(app, func() (_ *engine, err error) { e, err = open(); return e, err }, false)
	},
		nsgotest.Size(1080, 720), nsgotest.Locale("zh-Hant-TW"))
	app.Press("id:nav-settings")
	app.WaitFor("id:pi-install", 30*time.Second)
	app.Press("id:pi-install")
	app.WaitFor("id:key", 2*time.Minute)
	checkProviders(t, e)
	app.Type("id:key", "not-a-key")
	app.Press("id:ai-next")
	app.WaitFor("id:model", 30*time.Second)
	app.Press("id:model")
	app.WaitFor("id:model-deepseek/deepseek-flash", 5*time.Second)
	if app.Exists("text:GLM") {
		t.Fatal("offers another service's models")
	}
	app.Press("id:model-deepseek/deepseek-flash")
	app.Press("id:ai-test")
	app.WaitFor("text:金鑰或帳號無效", time.Minute)
	if kept := app.Secrets.Items(); len(kept) != 0 {
		t.Fatal("the refused key was kept")
	}
}

// checkProviders finds a provider that Pi has renamed or dropped.
func checkProviders(t *testing.T, e *engine) {
	version, executable, err := e.pi.Current()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for _, p := range providers {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c, err := models.PiKey(models.Installed{Agent: agentPi, Executable: executable}, e.providerHome("check-"+p.id), p.id, "x")
			if err != nil {
				t.Error(err)
				return
			}
			if list, err := e.agents.Models(t.Context(), c); err != nil || len(list) == 0 {
				t.Errorf("Pi %s has no models for %s: %v", version, p.id, err)
			}
		})
	}
	wg.Wait()
}

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/aimpact-client/aimpact-kit/gmail"
	"github.com/aimpact-client/aimpact-kit/gmail/gmailtest"
	"github.com/aimpact-client/aimpact-kit/mail"
	"github.com/aimpact-client/aimpact-kit/mailsync"
	"github.com/aimpact-client/aimpact-kit/models"
)

func TestMain(m *testing.M) { nsgotest.Main(m) }

// fakeAI stands in for Pi and its download, so that no test reaches
// the network, an account or the keychain.
type fakeAI struct {
	mu       sync.Mutex
	version  string
	installs []error       // what each install ends with, in order
	hold     chan struct{} // an install waits for it at 40%
	goodKey  string
	used     models.Connection
}

func (f *fakeAI) engine(home string) *engine {
	return &engine{pi: f, home: home, models: f.models, complete: f.complete}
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

func (f *fakeAI) models(models.Connection, context.Context) ([]models.Model, error) {
	return []models.Model{{ID: "fast", Name: "Fast"}, {ID: "smart", Name: "Smart"}}, nil
}

func (f *fakeAI) complete(c models.Connection, _ context.Context, _ models.Prompt) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.used = c
	if c.Key != f.goodKey {
		return "", &models.Error{Code: "auth", Message: "401 invalid key"}
	}
	return "OK", nil
}

func startApp(t *testing.T, f *fakeAI, demo bool, opts ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	opts = append([]nsgotest.Option{nsgotest.Size(1080, 720), nsgotest.Locale("zh-Hant-TW")}, opts...)
	return nsgotest.StartApp(t, func(app *core.Scope) {
		start(app, func() (*engine, error) { return f.engine(t.TempDir()), nil }, nil, google{}, demo)
	}, opts...)
}

// startShared starts the app on mail that others work on as well.
func startShared(t *testing.T, box mailbox) *nsgotest.App {
	t.Helper()
	return nsgotest.StartApp(t, func(app *core.Scope) {
		s := start(app, func() (*engine, error) { return (&fakeAI{}).engine(t.TempDir()), nil }, nil, google{}, false)
		s.desk.connect(box)
	}, nsgotest.Size(1080, 720), nsgotest.Locale("zh-Hant-TW"))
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
	app.WaitFor("text:金鑰無效", 5*time.Second)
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
	if f.used.Key != "good" {
		t.Fatal("the stored key was not used")
	}
}

// A key belongs to the service it was pasted for.
func TestKeyDoesNotFollowToAnotherService(t *testing.T) {
	app := startApp(t, &fakeAI{version: "v1.12.0"}, false)
	app.Press("id:nav-settings")
	app.WaitFor("id:key", 5*time.Second)
	app.Type("id:key", "deepseek-key")
	app.WaitUntil(5*time.Second, func() bool { return app.Enabled("id:ai-next") })
	app.Press("id:provider")
	app.WaitFor("id:provider-openai", 5*time.Second)
	app.Press("id:provider-openai")
	if app.Enabled("id:ai-next") {
		t.Fatal("the key for DeepSeek would go to OpenAI")
	}
}

func TestServiceWithoutMail(t *testing.T) {
	app := startApp(t, &fakeAI{}, false)
	app.Press("id:nav-service")
	app.Find("text:尚未連接公司")
	app.Screenshot("service-disconnected")
}

func TestAnswerMail(t *testing.T) {
	app := startApp(t, &fakeAI{}, true)
	app.Find("id:demo-notice")
	app.Screenshot("today")
	app.Press("id:stat-overdue")
	app.WaitFor("id:threads >> text:林小姐", 5*time.Second)
	if app.Exists("id:threads >> text:陳先生") {
		t.Fatal("mail from today shows as overdue")
	}
	app.Press("id:threads >> text:林小姐")
	app.WaitFor("id:directions", 5*time.Second)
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
	app.WaitFor("text:請自行回覆", 5*time.Second)
	app.Press("id:threads >> text:林小姐")
	app.WaitFor("id:copy-draft", 5*time.Second)
	app.Press("id:copy-draft")
	if got := app.Clipboard; got != "改過的回信" {
		t.Fatalf("copied %q, want the owner's own words", got)
	}
}

// Another device works on the same mail: its changes show here, and neither
// side's words are lost when both write.
func TestSharedDraft(t *testing.T) {
	box := newDemoMail(time.Now())
	app := startShared(t, box)
	draft := func(want string) {
		t.Helper()
		app.WaitUntil(8*time.Second, func() bool { return app.Exists("id:draft") && app.Find("id:draft").Text == want })
	}
	elsewhere := func(text string) {
		t.Helper()
		now, _ := box.Thread(t.Context(), "size")
		if _, err := box.Save(t.Context(), "size", 1, text, now.Replies[1].Version); err != nil {
			t.Fatal(err)
		}
	}
	app.Press("id:nav-service")
	app.WaitFor("id:threads >> text:林小姐", 5*time.Second)
	app.Press("id:threads >> text:林小姐")
	app.WaitFor("id:directions", 5*time.Second)
	elsewhere("手機寫的")
	draft("手機寫的")

	app.Clear("id:draft")
	app.Type("id:draft", "桌面寫的")
	app.WaitUntil(5*time.Second, func() bool {
		now, _ := box.Thread(t.Context(), "size")
		return now.Replies[1].Draft == "桌面寫的"
	})

	// The customer writes again while the owner types.
	app.Clear("id:draft")
	app.Type("id:draft", "桌面")
	box.change(func(threads []mail.Thread) {
		for i, t := range threads {
			if t.ID == "size" {
				threads[i].Need = "還是想換大一號"
				threads[i].Messages = append(slices.Clone(t.Messages), mail.Message{From: "林小姐", Sent: time.Now().Unix(), Body: "請問有看到嗎？"})
			}
		}
	})
	app.WaitFor("id:messages >> text:請問有看到嗎？", 8*time.Second)
	app.Find("text:請問外套可以換尺寸嗎？")
	if !app.Find("id:draft").Focused {
		t.Fatal("another message took the cursor away")
	}
	app.Type("id:draft", "寫的")
	draft("桌面寫的")
	app.WaitUntil(5*time.Second, func() bool {
		now, _ := box.Thread(t.Context(), "size")
		return now.Replies[1].Draft == "桌面寫的"
	})

	elsewhere("手機又寫")
	app.Clear("id:draft")
	app.Type("id:draft", "桌面又寫")
	app.WaitFor("id:conflict", 5*time.Second)
	app.Screenshot("draft-conflict")
	if got := app.Find("id:conflict-text").Text; got != "手機又寫" {
		t.Fatalf("shows %q for the other draft", got)
	}
	draft("桌面又寫")
	app.Press("id:conflict-mine")
	app.WaitForGone("id:conflict", 5*time.Second)
	app.WaitUntil(5*time.Second, func() bool {
		now, _ := box.Thread(t.Context(), "size")
		return now.Replies[1].Draft == "桌面又寫"
	})

	// The draft goes to Gmail while the owner still writes.
	app.Clear("id:draft")
	app.Type("id:draft", "來不及存")
	box.change(func(threads []mail.Thread) {
		for i := range threads {
			if threads[i].ID == "size" {
				threads[i].State, threads[i].Need = mail.Queued, "已處理"
			}
		}
	})
	app.WaitFor("id:leftover >> text:來不及存", 8*time.Second)
	app.WaitFor("id:threads >> text:已處理", 8*time.Second)

	// The customer writes again, which opens the thread. What was not saved is
	// back in the editor, and is saved only once the owner says so.
	box.change(func(threads []mail.Thread) {
		for i, t := range threads {
			if t.ID == "size" {
				threads[i].State = mail.Open
				threads[i].Messages = append(slices.Clone(t.Messages), mail.Message{From: "林小姐", Sent: time.Now().Unix(), Body: "還有一個問題"})
			}
		}
	})
	app.WaitFor("id:messages >> text:還有一個問題", 8*time.Second)
	app.WaitFor("id:conflict", 2*time.Second)
	draft("來不及存")
	if now, _ := box.Thread(t.Context(), "size"); now.Replies[1].Draft != "桌面又寫" {
		t.Fatalf("saved %q without asking", now.Replies[1].Draft)
	}
	app.Press("id:conflict-mine")
	app.WaitUntil(5*time.Second, func() bool {
		now, _ := box.Thread(t.Context(), "size")
		return now.Replies[1].Draft == "來不及存"
	})

	app.Clear("id:draft")
	app.Type("id:draft", "又來不及")
	box.change(func(threads []mail.Thread) {
		for i := range threads {
			if threads[i].ID == "size" {
				threads[i].State = mail.Queued
			}
		}
	})
	app.WaitFor("id:leftover >> text:又來不及", 8*time.Second)
	app.Press("id:leftover-drop")
	app.WaitForGone("id:leftover", 2*time.Second)
}

// Answers go to Gmail as the owner sees them, and for the message that they saw.
func TestConfirmAndClose(t *testing.T) {
	box := newDemoMail(time.Now())
	app := startShared(t, box)
	state := func(id string, want mail.State) {
		t.Helper()
		app.WaitUntil(8*time.Second, func() bool { now, _ := box.Thread(t.Context(), id); return now.State == want })
	}
	app.Press("id:nav-service")
	app.WaitFor("id:threads >> text:陳先生", 5*time.Second)
	app.Press("id:threads >> text:陳先生")
	app.WaitFor("id:draft", 5*time.Second) // the only direction
	app.Clear("id:draft")
	if app.Enabled("id:save-draft") {
		t.Fatal("an empty answer can be confirmed")
	}
	app.Type("id:draft", "週四會到")
	box.change(func(threads []mail.Thread) {
		i := slices.IndexFunc(threads, func(t mail.Thread) bool { return t.ID == "late" })
		threads[i].Messages = append(slices.Clone(threads[i].Messages), mail.Message{ID: "more", From: "陳先生", Sent: time.Now().Unix(), Body: "改寄到公司"})
	})
	app.Press("id:save-draft")
	app.WaitFor("id:refused", 5*time.Second)
	app.Find("id:messages >> text:改寄到公司")
	state("late", mail.Open)
	app.Screenshot("confirm-refused")
	app.WaitUntil(5*time.Second, func() bool { return app.Enabled("id:save-draft") })
	app.Press("id:save-draft")
	state("late", mail.Queued)
	app.WaitFor("text:等老闆的電腦寫入", 8*time.Second)
	if now, _ := box.Thread(t.Context(), "late"); now.Replies[0].Draft != "週四會到" {
		t.Fatalf("confirmed %q", now.Replies[0].Draft)
	}
	app.Press("id:threads >> text:晨光咖啡")
	app.WaitFor("id:close-thread", 5*time.Second)
	app.Press("id:close-thread")
	state("bulk", mail.Closed)
	app.WaitFor("text:復原", 5*time.Second)
	if app.Exists("id:threads >> text:晨光咖啡") {
		t.Fatal("a closed thread stays on the list")
	}
	app.Press("text:復原")
	state("bulk", mail.Open)
	app.WaitFor("id:threads >> text:晨光咖啡", 8*time.Second)
}

// The owner connects the hub and then Gmail, and mail arrives.
func TestConnectTheCompany(t *testing.T) {
	gm := gmailtest.New(t, "shop@example.com")
	var arrived atomic.Int32
	var token atomic.Value
	token.Store("hub-secret")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /threads", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"threads":[]}`) })
	mux.HandleFunc("/mailbox", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"history_id":"1"}`) })
	mux.HandleFunc("PUT /mail/", func(w http.ResponseWriter, _ *http.Request) { arrived.Add(1); w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("PUT /history", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CF-Access-Client-Id") != "sync.access" || r.Header.Get("CF-Access-Client-Secret") != token.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer hub.Close()
	normal := http.DefaultTransport
	http.DefaultTransport = hub.Client().Transport
	defer func() { http.DefaultTransport = normal }()

	app := nsgotest.StartApp(t, func(app *core.Scope) {
		start(app, func() (*engine, error) { return (&fakeAI{}).engine(t.TempDir()), nil }, nil,
			google{client: func() (gmail.Client, error) { return gm.Client(), nil }, open: gm.Open}, false)
	}, nsgotest.Size(1080, 720), nsgotest.Locale("zh-Hant-TW"))
	app.Press("id:setup-gmail")
	try := func(address, secret, want string) {
		t.Helper()
		app.Clear("id:hub-address")
		app.Type("id:hub-address", address)
		app.Clear("id:hub-secret")
		app.Type("id:hub-secret", secret)
		app.Press("id:hub-connect")
		app.WaitFor(want, 5*time.Second)
	}
	app.Type("id:hub-id", "sync.access")
	try("http://hub.test", "hub-secret", "text:公司網址要以 https:// 開頭")
	try(hub.URL, "wrong", "text:沒有連上")
	if kept := app.Secrets.Items(); len(kept) != 0 {
		t.Fatalf("kept what did not work: %v", kept)
	}
	app.Screenshot("company-hub")
	try(hub.URL, "hub-secret", "id:gmail-connect")
	app.Screenshot("company-gmail")

	gm.Receive("t1", "lin@example.com", "Bag", "Is it leather?")
	app.Press("id:gmail-connect")
	app.WaitUntil(5*time.Second, func() bool { return len(app.OpenedURLs) == 1 })
	response, err := http.Get(app.OpenedURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if !strings.Contains(string(page), "可以關閉") {
		t.Fatalf("the browser ends at %q", page)
	}
	app.WaitFor("text:上次同步", 5*time.Second)
	app.Screenshot("company-synced")
	if arrived.Load() != 1 {
		t.Fatalf("%d threads arrived, want 1", arrived.Load())
	}
	if kept := app.Secrets.Items(); len(kept) != 2 {
		t.Fatalf("the secure store holds %d items, want the hub's and Gmail's", len(kept))
	}
	// A new token for the hub, as after a leak: the sync goes on with it.
	app.Press("id:hub-change")
	token.Store("new-secret")
	app.Type("id:hub-id", "sync.access")
	app.Screenshot("company-change")
	try(hub.URL, "new-secret", "id:gmail-stop")
	gm.Receive("t2", "lin@example.com", "Strap", "And the strap?")
	app.WaitUntil(5*time.Second, func() bool { return arrived.Load() >= 2 })
	app.Press("id:gmail-stop")
	app.WaitFor("id:gmail-connect", 5*time.Second)
	app.WaitUntil(5*time.Second, func() bool { return len(app.Secrets.Items()) == 1 })
}

func TestWhatARoundMeans(t *testing.T) {
	before, now := time.Unix(1, 0), time.Unix(2, 0)
	draft := &mailsync.DraftError{Thread: "a", Err: errors.New("no address")}
	for _, c := range []struct {
		err    error
		phase  gmailPhase
		synced time.Time
		failed int
	}{
		{nil, gmailOn, now, 0},
		{errors.New("no connection"), gmailOn, before, 0},
		{errors.Join(draft, draft), gmailOn, now, 2},
		{gmail.ErrSignedOut, gmailEnded, before, 0},
	} {
		got := gmailStatus{Phase: gmailOn, Synced: before}.after(c.err, now)
		if got.Phase != c.phase || !got.Synced.Equal(c.synced) || got.Failed != c.failed {
			t.Errorf("after %v: %+v", c.err, got)
		}
	}
}

// slowMail is a mailbox on a bad connection.
type slowMail struct {
	*demoMail
	fail atomic.Int32                  // so many reads of a thread fail
	hold atomic.Pointer[chan struct{}] // the next one answers once this is closed
}

func (s *slowMail) Thread(ctx context.Context, id string) (mail.Thread, error) {
	if s.fail.Add(-1) >= 0 {
		return mail.Thread{}, errors.New("no connection")
	}
	t, err := s.demoMail.Thread(ctx, id)
	if hold := s.hold.Swap(nil); hold != nil {
		<-*hold
	}
	return t, err
}

func TestBadConnection(t *testing.T) {
	box := &slowMail{demoMail: newDemoMail(time.Now())}
	box.fail.Store(1)
	app := startShared(t, box)
	app.Press("id:nav-service")
	app.WaitFor("id:threads >> text:林小姐", 5*time.Second)
	app.Press("id:threads >> text:林小姐")
	app.WaitFor("id:directions", 8*time.Second) // the first read failed
	app.Press("id:directions >> text:同意退款")

	// A read that began before a save and ends after it.
	hold := make(chan struct{})
	box.hold.Store(&hold)
	if _, err := box.Save(t.Context(), "late", 0, "別封信", 0); err != nil {
		t.Fatal(err)
	}
	app.WaitUntil(8*time.Second, func() bool { return box.hold.Load() == nil })
	app.Clear("id:draft")
	app.Type("id:draft", "最新的內容")
	app.WaitUntil(5*time.Second, func() bool {
		now, _ := box.demoMail.Thread(t.Context(), "size")
		return now.Replies[1].Draft == "最新的內容"
	})
	close(hold)
	until := time.Now().Add(time.Second)
	app.WaitUntil(2*time.Second, func() bool {
		if got := app.Find("id:draft").Text; got != "最新的內容" {
			t.Fatalf("the draft went back to %q", got)
		}
		return time.Now().After(until)
	})
}

// The same through a real hub: `npm --prefix hub run dev`, then KIT_HUB.
func TestHub(t *testing.T) {
	base := os.Getenv("KIT_HUB")
	if base == "" {
		t.Skip("set KIT_HUB to the address of a development hub")
	}
	amy, ann := devHub(base, "amy@shop.test"), devHub(base, "ann@shop.test")
	app := startShared(t, amy)
	app.Press("id:nav-service")
	app.WaitFor("id:threads >> text:晨光咖啡", 5*time.Second)
	if app.Exists("id:threads >> text:林小姐") {
		t.Fatal("shows mail that was not opened to this member")
	}
	app.Press("id:threads >> text:晨光咖啡")
	app.WaitFor("id:directions", 5*time.Second)
	now, err := ann.Thread(t.Context(), "bulk")
	if err != nil {
		t.Fatal(err)
	}
	text := "手機 " + time.Now().Format(time.RFC3339Nano)
	if _, err := ann.Save(t.Context(), "bulk", 0, text, now.Replies[0].Version); err != nil {
		t.Fatal(err)
	}
	app.WaitUntil(8*time.Second, func() bool { return app.Exists("id:draft") && app.Find("id:draft").Text == text })
	app.Screenshot("hub")
	app.Clear("id:draft")
	app.Type("id:draft", "桌面 "+text)
	app.WaitUntil(5*time.Second, func() bool {
		now, _ := ann.Thread(t.Context(), "bulk")
		return now.Replies[0].Draft == "桌面 "+text
	})
	if _, err := amy.Thread(t.Context(), "rent"); !errors.Is(err, mail.ErrNotFound) {
		t.Fatalf("the owner's mail answers %v, want ErrNotFound", err)
	}
}

// The setup with nothing faked: the official Pi, its list of models, and
// DeepSeek refusing a made-up key.
func TestOfficialPi(t *testing.T) {
	if os.Getenv("KIT_PI_DOWNLOAD") == "" {
		t.Skip("set KIT_PI_DOWNLOAD to install the official release")
	}
	open := openEngine(t.TempDir())
	var e *engine
	app := nsgotest.StartApp(t, func(app *core.Scope) {
		start(app, func() (_ *engine, err error) { e, err = open(); return e, err }, nil, google{}, false)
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
	app.WaitFor("id:model-deepseek-flash", 5*time.Second)
	if app.Exists("text:GLM") {
		t.Fatal("offers another service's models")
	}
	app.Press("id:model-deepseek-flash")
	app.Press("id:ai-test")
	app.WaitFor("text:金鑰無效", time.Minute)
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
			c := models.Connection{Executable: executable, Home: e.providerHome("check-" + p.id), Provider: p.id, Key: "x"}
			if list, err := c.Models(t.Context()); err != nil || len(list) == 0 {
				t.Errorf("Pi %s has no models for %s: %v", version, p.id, err)
			}
		})
	}
	wg.Wait()
}

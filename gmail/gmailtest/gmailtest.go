// Package gmailtest is a stand-in for Google, for tests: one mailbox that keeps
// its mail in memory, and the sign-in to it.
package gmailtest

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aimpact-client/aimpact-kit/gmail"
)

// Google is the stand-in.
type Google struct {
	Address string

	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	messages []*message
	drafts   []draft
	changes  []change
	ended    bool
	down     bool
	oldest   int
	clock    int64
	run      string
}

type message struct {
	id, thread string
	labels     []string
	at         int64 // in seconds
	headers    []header
	body       string
}

type header struct{ Name, Value string }

type draft struct{ id, message string }

type change struct {
	kind, message string
	labels        []string
}

// Draft is one as the mailbox's owner sees it.
type Draft struct{ ID, To, Subject, References, Text string }

// New starts a mailbox without mail.
func New(t *testing.T, address string) *Google {
	g := &Google{Address: address, t: t, oldest: 1, clock: time.Now().Unix() - 1800, run: strings.ToLower(rand.Text()[:8])}
	g.server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.server.Close)
	return g
}

// Client is the app as this Google knows it.
func (g *Google) Client() gmail.Client {
	return gmail.Client{ID: "app", Secret: "app-secret", Auth: g.server.URL + "/auth", Token: g.server.URL + "/token"}
}

// Grant is a sign-in that somebody already did.
func (g *Google) Grant() gmail.Grant { return gmail.Grant{Client: g.Client(), Refresh: "refresh"} }

// Open opens the mailbox with a grant.
func (g *Google) Open(grant gmail.Grant) *gmail.Mailbox {
	return gmail.OpenAt(grant, g.server.URL+"/gmail/")
}

func (g *Google) lock() func() { g.mu.Lock(); return g.mu.Unlock }

// EndSignIn has Google refuse every grant.
func (g *Google) EndSignIn() { defer g.lock()(); g.ended = true }

// SetDown has every request fail.
func (g *Google) SetDown(down bool) { defer g.lock()(); g.down = down }

// Forget drops the history up to now, as Gmail does after about a week.
func (g *Google) Forget() { defer g.lock()(); g.oldest = len(g.changes) + 1 }

// Thread is an id that no other test uses.
func (g *Google) Thread(name string) string { return g.run + "-" + name }

// Receive puts a mail into the inbox. More are headers, as "Name: value".
func (g *Google) Receive(thread, from, subject, body string, more ...string) (id string) {
	return g.add(thread, from, subject, body, []string{"INBOX", "UNREAD"}, more)
}

// Send is the owner sending a mail in Gmail.
func (g *Google) Send(thread, subject, body string) (id string) {
	return g.add(thread, "Shop <"+g.Address+">", subject, body, []string{"SENT"}, nil)
}

// Add puts a mail with these labels into the mailbox.
func (g *Google) Add(thread, from, subject, body string, labels []string, more ...string) (id string) {
	return g.add(thread, from, subject, body, labels, more)
}

func (g *Google) add(thread, from, subject, body string, labels, more []string) string {
	defer g.lock()()
	headers := []header{{"From", from}, {"Subject", subject}}
	for _, line := range more {
		name, value, _ := strings.Cut(line, ": ")
		headers = append(headers, header{name, value})
	}
	return g.keep(thread, labels, headers, body)
}

func (g *Google) keep(thread string, labels []string, headers []header, body string) string {
	g.clock++
	id := fmt.Sprintf("%s-m%d", g.run, g.clock)
	headers = append(headers, header{"Message-ID", "<" + id + "@example.com>"})
	g.messages = append(g.messages, &message{id, thread, labels, g.clock, headers, body})
	g.changes = append(g.changes, change{"messagesAdded", id, nil})
	return id
}

// Label adds a label to a mail, as taking it out of the spam folder does.
func (g *Google) Label(id, remove, add string) {
	defer g.lock()()
	m := g.message(id)
	m.labels = append(slices.DeleteFunc(m.labels, func(l string) bool { return l == remove }), add)
	g.changes = append(g.changes, change{"labelsAdded", id, []string{add}})
}

// Drafts are the unsent answers in a thread.
func (g *Google) Drafts(thread string) (out []Draft) {
	defer g.lock()()
	for _, d := range g.drafts {
		if m := g.message(d.message); m.thread == thread {
			out = append(out, Draft{d.id, m.header("To"), m.header("Subject"), m.header("References"), m.body})
		}
	}
	return out
}

// Delete is the owner deleting a mail for good.
func (g *Google) Delete(id string) { defer g.lock()(); g.drop(id) }

// Edit is the owner changing a draft in Gmail, which makes a new message of it.
func (g *Google) Edit(id, text string) {
	defer g.lock()()
	i := slices.IndexFunc(g.drafts, func(d draft) bool { return d.id == id })
	old := g.message(g.drafts[i].message)
	g.drop(old.id)
	g.drafts[i].message = g.keep(old.thread, []string{"DRAFT"}, old.headers[:len(old.headers)-1], text)
}

func (g *Google) drop(id string) {
	g.messages = slices.DeleteFunc(g.messages, func(m *message) bool { return m.id == id })
}

func (g *Google) message(id string) *message {
	for _, m := range g.messages {
		if m.id == id {
			return m
		}
	}
	return nil
}

func (m *message) header(name string) string {
	for _, h := range m.headers {
		if h.Name == name {
			return h.Value
		}
	}
	return ""
}

func (m *message) json(full bool) map[string]any {
	out := map[string]any{"id": m.id, "threadId": m.thread, "labelIds": m.labels}
	if full {
		out["internalDate"] = strconv.FormatInt(m.at*1000, 10)
		out["payload"] = map[string]any{"mimeType": "text/plain", "headers": m.headers,
			"body": map[string]any{"data": base64.URLEncoding.EncodeToString([]byte(m.body))}}
	}
	return out
}

func (g *Google) handle(w http.ResponseWriter, r *http.Request) {
	defer g.lock()()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	fail := func(status int, message string) {
		answer(status, map[string]any{"error": map[string]any{"message": message}})
	}
	if g.down {
		fail(http.StatusServiceUnavailable, "down")
		return
	}
	if err := r.ParseForm(); err != nil {
		g.t.Error(err)
	}
	path, isMail := strings.CutPrefix(r.URL.Path, "/gmail/")
	if isMail && r.Header.Get("Authorization") != "Bearer access" {
		fail(http.StatusUnauthorized, "no token")
		return
	}
	kind, id, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch r.Method + " " + kind {
	case "GET auth":
		back := r.Form.Get("redirect_uri") + "?" + url.Values{"code": {"code"}, "state": {r.Form.Get("state")}}.Encode()
		http.Redirect(w, r, back, http.StatusFound)
	case "POST token":
		if g.ended {
			answer(http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		token := map[string]any{"access_token": "access", "token_type": "Bearer", "expires_in": 3600,
			"scope": "https://www.googleapis.com/auth/gmail.compose https://www.googleapis.com/auth/gmail.readonly"}
		if r.Form.Get("grant_type") == "authorization_code" {
			token["refresh_token"] = "refresh"
		}
		answer(http.StatusOK, token)
	case "GET profile":
		answer(http.StatusOK, map[string]any{"emailAddress": g.Address, "historyId": strconv.Itoa(len(g.changes) + 1)})
	case "GET history":
		since, _ := strconv.Atoi(r.Form.Get("startHistoryId"))
		if since < g.oldest {
			fail(http.StatusNotFound, "Requested entity was not found.")
			return
		}
		page, _ := strconv.Atoi(r.Form.Get("pageToken"))
		history := map[string]any{"historyId": strconv.Itoa(len(g.changes) + 1)}
		// One change a page, so that every test turns pages.
		if at := since - 1 + page; at < len(g.changes) {
			if m := g.message(g.changes[at].message); m != nil {
				entry := map[string]any{"message": m.json(false), "labelIds": g.changes[at].labels}
				history["history"] = []any{map[string]any{g.changes[at].kind: []any{entry}}}
			}
			history["nextPageToken"] = strconv.Itoa(page + 1)
		}
		answer(http.StatusOK, history)
	case "GET messages":
		_, after, ok := strings.Cut(r.Form.Get("q"), "{in:inbox in:sent} after:")
		from, err := strconv.ParseInt(after, 10, 64)
		if !ok || err != nil {
			g.t.Errorf("searches for %q", r.Form.Get("q"))
		}
		list := []any{}
		for _, m := range g.messages {
			if m.at >= from && (slices.Contains(m.labels, "INBOX") || slices.Contains(m.labels, "SENT")) {
				list = append(list, m.json(false))
			}
		}
		answer(http.StatusOK, map[string]any{"messages": list})
	case "GET threads":
		list := []any{}
		for _, m := range g.messages {
			if m.thread == id {
				list = append(list, m.json(true))
			}
		}
		if len(list) == 0 {
			fail(http.StatusNotFound, "Requested entity was not found.")
			return
		}
		answer(http.StatusOK, map[string]any{"id": id, "messages": list})
	case "GET drafts":
		list := []any{}
		for _, d := range g.drafts {
			list = append(list, map[string]any{"id": d.id, "message": g.message(d.message).json(false)})
		}
		answer(http.StatusOK, map[string]any{"drafts": list})
	case "POST drafts", "PUT drafts":
		var body struct {
			Message struct{ ThreadID, Raw string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			g.t.Error(err)
		}
		headers, text := g.parse(body.Message.Raw)
		if r.Method == http.MethodPost {
			id = fmt.Sprintf("%s-d%d", g.run, len(g.changes))
			g.drafts = append(g.drafts, draft{id: id})
		}
		i := slices.IndexFunc(g.drafts, func(d draft) bool { return d.id == id })
		if i < 0 {
			fail(http.StatusNotFound, "Requested entity was not found.")
			return
		}
		g.drop(g.drafts[i].message)
		g.drafts[i].message = g.keep(body.Message.ThreadID, []string{"DRAFT"}, headers, text)
		answer(http.StatusOK, map[string]any{"id": id, "message": g.message(g.drafts[i].message).json(false)})
	default:
		g.t.Errorf("Google was asked to %s %s", r.Method, r.URL.Path)
		fail(http.StatusNotFound, "")
	}
}

func (g *Google) parse(raw string) (headers []header, text string) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		g.t.Error(err)
	}
	m, err := mail.ReadMessage(strings.NewReader(string(data)))
	if err != nil {
		g.t.Errorf("not a mail: %v\n%s", err, data)
		return nil, ""
	}
	for _, name := range []string{"To", "Subject", "In-Reply-To", "References"} {
		value, err := new(mime.WordDecoder).DecodeHeader(m.Header.Get(name))
		if err != nil {
			g.t.Error(err)
		}
		headers = append(headers, header{name, value})
	}
	body, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, m.Body))
	if err != nil {
		g.t.Error(err)
	}
	return headers, string(body)
}

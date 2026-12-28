package mailsync

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aimpact-client/aimpact-kit/gmail"
	"github.com/aimpact-client/aimpact-kit/gmail/gmailtest"
	"github.com/aimpact-client/aimpact-kit/mail"
)

// bench syncs a made-up mailbox with a real hub: `npm --prefix hub run dev`,
// then KIT_HUB. Without one it takes a stand-in that knows as much as the sync
// needs.
type bench struct {
	*gmailtest.Google
	t     *testing.T
	hub   *mail.Hub
	box   *gmail.Mailbox
	crash bool // the hub does not hear that a draft is written
}

func start(t *testing.T) *bench {
	b := &bench{Google: gmailtest.New(t, "sync-test@example.com"), t: t}
	b.box = b.Open(b.Grant())
	base := os.Getenv("KIT_HUB")
	if base == "" {
		server := httptest.NewServer(newFakeHub(t))
		t.Cleanup(server.Close)
		base = server.URL
	}
	b.hub = &mail.Hub{Base: base, HTTP: &http.Client{Transport: b}}
	// A real hub has a mailbox from the last test, with a place in its history.
	_, latest, err := b.box.Profile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.hub.OpenMailbox(t.Context(), b.Address, latest); err != nil {
		t.Fatal(err)
	}
	if err := b.hub.CaughtUp(t.Context(), latest); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *bench) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.crash && strings.HasPrefix(r.URL.Path, "/gmail-drafts/") {
		return nil, errors.New("the computer crashed")
	}
	r = r.Clone(r.Context())
	r.Header.Set("X-As", "boss@shop.test")
	return http.DefaultTransport.RoundTrip(r)
}

func (b *bench) sync() {
	b.t.Helper()
	if err := Round(b.t.Context(), b.hub, b.box); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) thread(id string) mail.Thread {
	b.t.Helper()
	thread, err := b.hub.Thread(b.t.Context(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return thread
}

func (b *bench) hidden(id string) {
	b.t.Helper()
	if _, err := b.hub.Thread(b.t.Context(), id); !errors.Is(err, mail.ErrNotFound) {
		b.t.Fatalf("%s is in the hub: %v", id, err)
	}
}

// says wants these messages in the thread, the shop's with a > in front.
func (b *bench) says(id string, state mail.State, want ...string) {
	b.t.Helper()
	thread := b.thread(id)
	var got []string
	for _, m := range thread.Messages {
		text := m.Body
		if m.FromShop {
			text = ">" + text
		}
		got = append(got, text)
	}
	if !slices.Equal(got, want) || thread.State != state {
		b.t.Fatalf("%s is %s with %q, want %s with %q", id, thread.State, got, state, want)
	}
}

// answer writes and confirms an answer to the last message.
func (b *bench) answer(id, text string) {
	b.t.Helper()
	thread := b.thread(id)
	thread, err := b.hub.Save(b.t.Context(), id, 0, text, thread.Replies[0].Version)
	if err == nil {
		_, err = b.hub.Confirm(b.t.Context(), id, 0, thread.Replies[0].Version, thread.Asks())
	}
	if err != nil {
		b.t.Fatal(err)
	}
}

// drafts wants these texts as drafts in the thread.
func (b *bench) drafts(id string, want ...string) []gmailtest.Draft {
	b.t.Helper()
	drafts := b.Drafts(id)
	var got []string
	for _, d := range drafts {
		got = append(got, d.Text)
	}
	if !slices.Equal(got, want) {
		b.t.Fatalf("Gmail has the drafts %q, want %q", got, want)
	}
	return drafts
}

func TestMailArrivesOnceAndAnswersBecomeDrafts(t *testing.T) {
	b := start(t)
	bag := b.Thread("bag")
	b.Receive(bag, "林小姐 <lin@example.com>", "關於那個很大很大很大很大很大的手工縫製真皮托特包", "是真皮嗎？", "Reply-To: lin.home@example.com", "References: <old@example.com>")
	b.sync()
	b.sync()
	b.says(bag, mail.Open, "是真皮嗎？")
	if got := b.thread(bag); got.From != "林小姐" || got.ReplyTo != "lin.home@example.com" || got.Mood != "" {
		t.Fatalf("the thread is %+v", got)
	}

	b.answer(bag, "您好，\n是真皮。")
	b.sync()
	b.sync() // which sees our own draft in the history
	b.says(bag, mail.Drafted, "是真皮嗎？")
	draft := b.drafts(bag, "您好，\r\n是真皮。")[0]
	if draft.To != "lin.home@example.com" || draft.Subject != "Re: 關於那個很大很大很大很大很大的手工縫製真皮托特包" || !strings.HasPrefix(draft.References, "<old@example.com> <"+strings.Split(bag, "-")[0]) {
		t.Fatalf("the draft is %+v", draft)
	}

	b.Send(bag, "Re: 包", "您好，是真皮。")
	b.sync()
	b.says(bag, mail.Answered, "是真皮嗎？", ">您好，是真皮。")
	b.Receive(bag, "lin@example.com", "Re: 包", "謝謝")
	b.sync()
	b.says(bag, mail.Open, "是真皮嗎？", ">您好，是真皮。", "謝謝")
}

func TestOnlyCustomerMailLeavesGmail(t *testing.T) {
	b := start(t)
	private, spam, form, note := b.Thread("private"), b.Thread("spam"), b.Thread("form"), b.Thread("note")
	b.Send(private, "To a friend", "secret")
	junk := b.Add(spam, "x@example.com", "Win", "money", []string{"SPAM"})
	b.Add(form, "Shop <"+b.Address+">", "Contact form", "Do you ship?", []string{"SENT", "INBOX"}, "Reply-To: 吳先生 <wu@example.com>")
	b.Add(note, "Shop <"+b.Address+">", "Note to self", "milk", []string{"SENT", "INBOX"})
	b.sync()
	b.hidden(private)
	b.hidden(spam)
	b.hidden(note)
	b.says(form, mail.Open, "Do you ship?")
	if got := b.thread(form); got.From != "吳先生" || got.ReplyTo != "wu@example.com" {
		t.Fatalf("the form is from %s at %s", got.From, got.ReplyTo)
	}

	b.Receive(private, "friend@example.com", "Re: To a friend", "Now to the shop")
	b.Label(junk, "SPAM", "INBOX")
	b.sync()
	b.says(private, mail.Open, ">secret", "Now to the shop")
	b.says(spam, mail.Open, "money")
}

func TestCrashBeforeADraftIsRecorded(t *testing.T) {
	b := start(t)
	id := b.Thread("crash")
	b.Receive(id, "lin@example.com", "Bag", "Is it leather?")
	b.sync()
	b.answer(id, "It is")
	b.crash = true
	if err := Round(t.Context(), b.hub, b.box); err == nil {
		t.Fatal("the crash went unnoticed")
	}
	b.says(id, mail.Queued, "Is it leather?")
	b.crash = false
	b.sync()
	b.drafts(id, "It is")
	b.says(id, mail.Drafted, "Is it leather?")
}

func TestFollowUpBeforeTheDraftIsSent(t *testing.T) {
	b := start(t)
	ours, theirs, copied := b.Thread("ours"), b.Thread("theirs"), b.Thread("copied")
	for _, id := range []string{ours, theirs, copied} {
		b.Receive(id, "lin@example.com", "Bag", "Is it leather?")
		b.sync()
		b.answer(id, "It is")
		b.sync()
		b.Receive(id, "lin@example.com", "Re: Bag", "And the strap?")
	}
	b.Edit(b.Drafts(theirs)[0].ID, "It is, says the owner")
	b.Edit(b.Drafts(copied)[0].ID, "It is") // with somebody in copy, say
	b.sync()
	first := b.Drafts(ours)[0].ID
	b.answer(ours, "Both are")
	b.answer(theirs, "Both are")
	b.answer(copied, "Both are")
	b.sync()
	if d := b.drafts(ours, "Both are"); d[0].ID != first {
		t.Fatal("made another draft instead of changing the one from before")
	}
	b.drafts(theirs, "It is, says the owner", "Both are")
	b.drafts(copied, "It is", "Both are")
}

func TestAnswerThatAFollowUpOvertook(t *testing.T) {
	b := start(t)
	id := b.Thread("overtaken")
	b.Receive(id, "lin@example.com", "Bag", "Is it leather?")
	b.sync()
	b.answer(id, "It is")
	b.Receive(id, "lin@example.com", "Re: Bag", "Never mind")
	b.sync()
	b.drafts(id)
	b.says(id, mail.Open, "Is it leather?", "Never mind")
}

func TestComputerThatWasOff(t *testing.T) {
	b := start(t)
	id := b.Thread("away")
	b.Receive(id, "lin@example.com", "Bag", "Is it leather?")
	b.Forget()
	b.SetDown(true)
	if err := Round(t.Context(), b.hub, b.box); err == nil || errors.Is(err, gmail.ErrSignedOut) {
		t.Fatalf("an outage reads as %v", err)
	}
	b.SetDown(false)
	b.sync()
	b.says(id, mail.Open, "Is it leather?")

	b.EndSignIn()
	b.box = b.Open(b.Grant())
	if err := Round(t.Context(), b.hub, b.box); !errors.Is(err, gmail.ErrSignedOut) {
		t.Fatalf("an ended sign-in reads as %v", err)
	}
}

func TestOneBadAnswerDoesNotKeepTheOthers(t *testing.T) {
	b := start(t)
	bad, good := b.Thread("a-bad"), b.Thread("b-good")
	b.Receive(bad, "lin@example.com", "Bag", "Hello")
	b.Receive(bad, "lin@example.com", "Bag", "Hello again")
	b.Receive(good, "lin@example.com", "Bag", "Hello")
	b.sync()
	b.answer(bad, "Hi")
	b.answer(good, "Hi")
	b.Delete(b.thread(bad).Asks())
	err := Round(t.Context(), b.hub, b.box)
	if failed, ok := errors.AsType[*DraftError](err); !ok || failed.Thread != bad {
		t.Fatalf("the round ends with %v", err)
	}
	b.drafts(good, "Hi")
	if _, err := b.hub.Close(t.Context(), bad, true, b.thread(bad).Asks()); err != nil {
		t.Fatal(err)
	}
	b.sync()
}

// fakeHub is a hub with one reply a thread that everybody may read.
type fakeHub struct {
	*http.ServeMux
	box     mail.Mailbox
	threads map[string]*mail.Thread
	reply   map[string]string // reply addresses by message
	answers map[string]*answered
}

type answered struct {
	thread, text, draft string
	done                bool
}

func newFakeHub(t *testing.T) *fakeHub {
	h := &fakeHub{http.NewServeMux(), mail.Mailbox{}, map[string]*mail.Thread{}, map[string]string{}, map[string]*answered{}}
	read := func(r *http.Request, into any) {
		if err := json.NewDecoder(r.Body).Decode(into); err != nil {
			t.Error(err)
		}
	}
	write := func(w http.ResponseWriter, what any) { _ = json.NewEncoder(w).Encode(what) }
	mailbox := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && h.box.Address == "" {
			read(r, &h.box)
			h.box.Synced = time.Now().Unix()
		}
		h.box.Drafts = nil
		for message, a := range h.answers {
			if thread := h.threads[a.thread]; a.done || thread.Asks() != message || h.state(thread) != mail.Queued {
				continue
			}
			waiting := mail.Waiting{Message: message, Thread: a.thread, Text: a.text}
			for other, e := range h.answers {
				if e.thread == a.thread && other != message && e.done {
					waiting.Earlier = append(waiting.Earlier, mail.Written{Draft: e.draft, Text: e.text})
				}
			}
			h.box.Drafts = append(h.box.Drafts, waiting)
		}
		write(w, h.box)
	}
	h.HandleFunc("GET /mailbox", mailbox)
	h.HandleFunc("PUT /mailbox", mailbox)
	h.HandleFunc("PUT /history", func(w http.ResponseWriter, r *http.Request) { read(r, &h.box); w.WriteHeader(http.StatusNoContent) })
	h.HandleFunc("PUT /mail/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Subject  string
			Messages []mail.Incoming
		}
		read(r, &in)
		thread := h.threads[r.PathValue("id")]
		if thread == nil {
			thread = &mail.Thread{ID: r.PathValue("id"), Subject: in.Subject, Replies: []mail.Reply{{}}}
			h.threads[thread.ID] = thread
		}
		for _, m := range in.Messages {
			if !slices.ContainsFunc(thread.Messages, func(known mail.Message) bool { return known.ID == m.ID }) {
				thread.Messages = append(thread.Messages, mail.Message{ID: m.ID, From: m.Name, FromShop: m.FromShop, Body: m.Body, Sent: m.Sent})
				h.reply[m.ID] = m.ReplyTo
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h.HandleFunc("PUT /gmail-drafts/{message}", func(w http.ResponseWriter, r *http.Request) {
		a := h.answers[r.PathValue("message")]
		read(r, &struct{ Draft *string }{&a.draft})
		a.done = true
		w.WriteHeader(http.StatusNoContent)
	})
	show := func(w http.ResponseWriter, r *http.Request) {
		thread := h.threads[r.PathValue("id")]
		if thread == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		out := *thread
		out.State, out.ReplyTo = h.state(thread), h.reply[thread.Asks()]
		for _, m := range thread.Messages {
			if m.ID == thread.Asks() {
				out.From = m.From
			}
		}
		write(w, out)
	}
	h.HandleFunc("GET /threads/{id}", show)
	h.HandleFunc("PUT /threads/{id}/replies/0", func(w http.ResponseWriter, r *http.Request) {
		read(r, &struct{ Text *string }{&h.threads[r.PathValue("id")].Replies[0].Draft})
		show(w, r)
	})
	h.HandleFunc("PUT /threads/{id}/replies/0/confirmed", func(w http.ResponseWriter, r *http.Request) {
		thread := h.threads[r.PathValue("id")]
		h.answers[thread.Asks()] = &answered{thread: thread.ID, text: thread.Replies[0].Draft}
		show(w, r)
	})
	h.HandleFunc("PUT /threads/{id}/closed", func(w http.ResponseWriter, r *http.Request) {
		h.threads[r.PathValue("id")].State = mail.Closed
		show(w, r)
	})
	return h
}

func (h *fakeHub) state(t *mail.Thread) mail.State {
	a := h.answers[t.Asks()]
	switch {
	case t.State == mail.Closed:
		return mail.Closed
	case t.Messages[len(t.Messages)-1].FromShop:
		return mail.Answered
	case a == nil:
		return mail.Open
	case !a.done:
		return mail.Queued
	}
	return mail.Drafted
}

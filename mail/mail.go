// Package mail reads the company's customer mail from the hub, which hands out
// only what the person signed in may read, and saves drafts to it.
package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Thread is a customer's conversation with what the AI made of it. A list
// leaves out ReplyTo, Messages, Chosen and Replies.
type Thread struct {
	ID       string    `json:"id"`
	From     string    `json:"sender"`   // of the customer's last message
	ReplyTo  string    `json:"reply_to"` // where a reply goes, which may differ from the sender
	Subject  string    `json:"subject"`
	Intent   string    `json:"intent"`
	Need     string    `json:"need"` // the request in a few words
	Mood     Mood      `json:"mood"`
	Received int64     `json:"received_at"` // the first message without an answer, or else the last, in Unix seconds
	State    State     `json:"state"`
	Messages []Message `json:"messages"` // oldest first
	Chosen   *int      `json:"chosen"`   // the reply somebody last worked on
	Replies  []Reply   `json:"replies"`  // none when the AI is not sure
}

// Age is how long the customer has waited.
func (t Thread) Age(now time.Time) time.Duration { return now.Sub(time.Unix(t.Received, 0)) }

// Asks is the customer's last message, which an answer answers.
func (t Thread) Asks() string {
	for _, m := range slices.Backward(t.Messages) {
		if !m.FromShop {
			return m.ID
		}
	}
	return ""
}

// Message is one mail of a conversation.
type Message struct {
	ID       string `json:"id"`
	From     string `json:"sender"`
	FromShop bool   `json:"from_shop"`
	Body     string `json:"body"`
	Sent     int64  `json:"sent_at"` // in Unix seconds
}

// Age is how long ago the message was sent.
func (m Message) Age(now time.Time) time.Duration { return now.Sub(time.Unix(m.Sent, 0)) }

// State is how far the answer to a customer is. Drafts change only while it is Open.
type State string

const (
	Open     State = "open"
	Queued   State = "queued"   // confirmed, and on its way to Gmail
	Drafted  State = "drafted"  // waits in Gmail for the owner to send it
	Answered State = "answered" // sent
	Closed   State = "closed"
)

// Reply is a direction the owner can take, and the answer written for it.
type Reply struct {
	Direction string `json:"direction"` // "" for the one that people write by themselves
	Draft     string `json:"draft"`
	Version   int    `json:"version"`
}

// Mood is how the customer feels, or "" before the AI has read the mail.
type Mood string

const (
	Calm   Mood = "calm"
	Urgent Mood = "urgent"
	Upset  Mood = "upset"
)

// ErrNotFound is for what is not there, or not for this person to know about.
var ErrNotFound = errors.New("mail: not found")

// Conflict means that the thread is no longer as the person saw it: there is a
// newer draft or message, or it is not Open. Nothing was changed.
type Conflict struct{ Thread Thread } // as it is now

func (*Conflict) Error() string { return "mail: the thread was changed elsewhere" }

// Hub is the company's hub. HTTP signs its requests in.
type Hub struct {
	Base string
	HTTP *http.Client

	tag string // of the last list
}

// List is the mail without its text, newest first.
type List struct {
	Threads []Thread
	Changed bool      // false when nothing is new since the last call, and Threads is empty
	Synced  time.Time // the last time that all of Gmail's mail was here, zero without a mailbox
}

// List returns the mail. Call it from one goroutine at a time.
func (h *Hub) List(ctx context.Context) (List, error) {
	var list List
	response, err := h.do(ctx, http.MethodGet, "/threads", nil, h.tag)
	if err != nil {
		return list, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotModified {
		if err := decode(response, &list); err != nil {
			return List{}, err
		}
		h.tag = response.Header.Get("ETag")
		list.Changed = true
	}
	if at, err := strconv.ParseInt(response.Header.Get("Synced-At"), 10, 64); err == nil {
		list.Synced = time.Unix(at, 0)
	}
	return list, nil
}

// Thread returns all of one thread.
func (h *Hub) Thread(ctx context.Context, id string) (Thread, error) {
	var t Thread
	response, err := h.do(ctx, http.MethodGet, "/threads/"+url.PathEscape(id), nil, "")
	if err != nil {
		return t, err
	}
	defer response.Body.Close()
	return t, decode(response, &t)
}

// Save replaces the draft of a reply, if version is still its latest and the
// thread is Open, and returns the thread after it. Otherwise the error is a
// *Conflict.
func (h *Hub) Save(ctx context.Context, id string, reply int, text string, version int) (Thread, error) {
	return h.change(ctx, fmt.Sprintf("/threads/%s/replies/%d", url.PathEscape(id), reply), map[string]any{"text": text, "version": version})
}

// Confirm sends a reply on its way to Gmail, if version is still its latest and
// message still the customer's last. Otherwise the error is a *Conflict.
func (h *Hub) Confirm(ctx context.Context, id string, reply, version int, message string) (Thread, error) {
	return h.change(ctx, fmt.Sprintf("/threads/%s/replies/%d/confirmed", url.PathEscape(id), reply), map[string]any{"version": version, "message": message})
}

// Close closes a thread or opens it again, if message is still the customer's
// last and no answer is on its way. Otherwise the error is a *Conflict.
func (h *Hub) Close(ctx context.Context, id string, closed bool, message string) (Thread, error) {
	return h.change(ctx, "/threads/"+url.PathEscape(id)+"/closed", map[string]any{"closed": closed, "message": message})
}

// change writes to a thread and returns it as it is afterwards.
func (h *Hub) change(ctx context.Context, path string, what any) (Thread, error) {
	var t Thread
	body, err := json.Marshal(what)
	if err != nil {
		return t, err
	}
	response, err := h.do(ctx, http.MethodPut, path, body, "")
	if err != nil {
		return t, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusConflict {
		if err := json.NewDecoder(response.Body).Decode(&t); err != nil {
			return t, fmt.Errorf("mail: the hub's answer: %w", err)
		}
		return t, &Conflict{t}
	}
	return t, decode(response, &t)
}

func (h *Hub) do(ctx context.Context, method, path string, body []byte, tag string) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.Base, "/")+path, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	// Access answers an expired sign-in by sending the client to a page for
	// people. That is no answer from the hub.
	client := *h.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = &cancelBody{response.Body, cancel}
	return response, nil
}

// cancelBody keeps a request's time limit running until its answer is read.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

func decode(response *http.Response, into any) error {
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		return nil
	case http.StatusNotFound:
		return ErrNotFound
	default:
		return fmt.Errorf("mail: the hub answered %s", response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		return fmt.Errorf("mail: the hub's answer: %w", err)
	}
	return nil
}

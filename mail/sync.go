package mail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// The calls in this file are for the admin's computer, signed in as the owner.
// To anybody else the hub answers ErrNotFound.

// Mailbox is the company's Gmail mailbox as far as the hub has it.
type Mailbox struct {
	Address string    `json:"address"`
	History string    `json:"history_id"` // Gmail's number of the last change that is here
	Synced  int64     `json:"synced_at"`  // in Unix seconds
	Drafts  []Waiting `json:"drafts"`
}

// Waiting is a confirmed answer that is not in Gmail yet.
type Waiting struct {
	Message string    `json:"message_id"` // what it answers
	Thread  string    `json:"thread_id"`
	Text    string    `json:"text"`
	Earlier []Written `json:"earlier"`
}

// Written is a draft that was put into Gmail before in the same thread.
type Written struct {
	Draft string `json:"draft"` // Gmail's id of its message
	Text  string `json:"text"`
}

// Incoming is a message from Gmail.
type Incoming struct {
	ID       string `json:"id"`
	FromShop bool   `json:"from_shop"`
	Name     string `json:"from_name"`
	Address  string `json:"from_address"`
	ReplyTo  string `json:"reply_to"`
	Body     string `json:"body"`
	Sent     int64  `json:"sent_at"` // in Unix seconds
}

// ErrOtherMailbox means that the company already has another mailbox.
var ErrOtherMailbox = errors.New("mail: the company has another mailbox")

// Mailbox returns the company's mailbox, or ErrNotFound before it has one.
func (h *Hub) Mailbox(ctx context.Context) (Mailbox, error) {
	var m Mailbox
	response, err := h.do(ctx, http.MethodGet, "/mailbox", nil, "")
	if err != nil {
		return m, err
	}
	defer response.Body.Close()
	return m, decode(response, &m)
}

// OpenMailbox makes a mailbox the company's, to be read from that change on.
// One that already is keeps its place.
func (h *Hub) OpenMailbox(ctx context.Context, address, history string) (Mailbox, error) {
	var m Mailbox
	err := h.put(ctx, "/mailbox", map[string]string{"address": address, "history_id": history}, &m)
	return m, err
}

// AddMail adds those messages of a Gmail thread that the hub does not have.
func (h *Hub) AddMail(ctx context.Context, thread, subject string, messages []Incoming) error {
	return h.put(ctx, "/mail/"+url.PathEscape(thread), map[string]any{"subject": subject, "messages": messages}, nil)
}

// CaughtUp says that all mail up to a change in Gmail is in the hub.
func (h *Hub) CaughtUp(ctx context.Context, history string) error {
	return h.put(ctx, "/history", map[string]string{"history_id": history}, nil)
}

// DraftWritten says that the answer to a message is in Gmail, in a draft with
// this message.
func (h *Hub) DraftWritten(ctx context.Context, message, draft string) error {
	return h.put(ctx, "/gmail-drafts/"+url.PathEscape(message), map[string]string{"draft": draft}, nil)
}

func (h *Hub) put(ctx context.Context, path string, what, into any) error {
	body, err := json.Marshal(what)
	if err != nil {
		return err
	}
	response, err := h.do(ctx, http.MethodPut, path, body, "")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusConflict {
		return ErrOtherMailbox
	}
	return decode(response, into)
}

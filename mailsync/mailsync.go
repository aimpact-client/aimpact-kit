// Package mailsync carries mail between the company's Gmail mailbox and its hub,
// on the admin's computer: new mail to the hub, and confirmed answers to Gmail
// as drafts. A person sends those.
package mailsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aimpact-client/aimpact-kit/gmail"
	"github.com/aimpact-client/aimpact-kit/mail"
)

const (
	maxText  = 100_000 // runes of one mail; what is longer is no customer's question
	maxBatch = 500_000 // bytes of text in one request, as D1 takes 2 MB
	// Gmail and the hub each have their own clock.
	overlap = time.Hour
)

// Round does all there is to do now. Each step can be done twice, so after a
// failure or a crash the next round starts over.
func Round(ctx context.Context, hub *mail.Hub, box *gmail.Mailbox) error {
	address, latest, err := box.Profile(ctx)
	if err != nil {
		return err
	}
	// The latest change comes first: what arrives while this runs is left to the next round.
	known, err := hub.OpenMailbox(ctx, address, latest)
	if err != nil {
		return err
	}
	threads, next, err := box.Changed(ctx, known.History)
	if errors.Is(err, gmail.ErrTooOld) {
		next = latest
		threads, err = box.Since(ctx, time.Unix(known.Synced, 0).Add(-overlap))
	}
	if err != nil {
		return err
	}
	for _, id := range threads {
		if err := bring(ctx, hub, box, id); err != nil {
			return err
		}
	}
	if err := hub.CaughtUp(ctx, next); err != nil {
		return err
	}

	// Asked again, as mail that just came may have overtaken an answer.
	known, err = hub.Mailbox(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, answer := range known.Drafts {
		// One that cannot be written must not keep the others.
		if err := write(ctx, hub, box, answer); err != nil {
			failed = append(failed, &DraftError{answer.Thread, err})
		}
	}
	return errors.Join(failed...)
}

// DraftError is a confirmed answer that could not be written to Gmail. All mail
// is in the hub nevertheless.
type DraftError struct {
	Thread string
	Err    error
}

func (e *DraftError) Error() string { return fmt.Sprintf("the answer in %s: %v", e.Thread, e.Err) }
func (e *DraftError) Unwrap() error { return e.Err }

// bring puts a thread's mail into the hub, if it is a customer's: one that wrote
// to the inbox, or that the hub already has. The rest of the owner's mail stays
// where it is.
func bring(ctx context.Context, hub *mail.Hub, box *gmail.Mailbox, id string) error {
	messages, err := box.Thread(ctx, id)
	if errors.Is(err, gmail.ErrNotFound) {
		return nil // deleted meanwhile
	}
	if err != nil {
		return err
	}
	messages = slices.DeleteFunc(messages, func(m gmail.Message) bool { return m.Draft() || m.Discarded() })
	if len(messages) == 0 {
		return nil
	}
	if !slices.ContainsFunc(messages, gmail.Message.Received) {
		if _, err := hub.Thread(ctx, id); errors.Is(err, mail.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
	}
	var batch []mail.Incoming
	size := 0
	for i, m := range messages {
		in := mail.Incoming{ID: m.ID, FromShop: m.FromOwner(), Name: m.Name, Address: m.Address, ReplyTo: m.ReplyTo, Body: shorten(m.Text), Sent: m.Sent.Unix()}
		batch, size = append(batch, in), size+len(in.Body)
		if i == len(messages)-1 || size > maxBatch {
			if err := hub.AddMail(ctx, id, messages[0].Subject, batch); err != nil {
				return err
			}
			batch, size = nil, 0
		}
	}
	return nil
}

func shorten(text string) string {
	if utf8.RuneCountInString(text) <= maxText {
		return text
	}
	return string([]rune(text)[:maxText]) + "…"
}

// write puts a confirmed answer into Gmail. A draft that holds the answer is one
// that a crash kept from being recorded. One from before that is as we left it
// is out of date, and the new one takes its place. Any other belongs to a
// person, who may have changed ours, and stays.
func write(ctx context.Context, hub *mail.Hub, box *gmail.Mailbox, answer mail.Waiting) error {
	messages, err := box.Thread(ctx, answer.Thread)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(messages, func(m gmail.Message) bool { return m.ID == answer.Message })
	if i < 0 {
		return errors.New("the customer's mail is no longer in Gmail")
	}
	over := ""
	for _, m := range messages {
		if !m.Draft() {
			continue
		}
		if same(m.Text, answer.Text) {
			return hub.DraftWritten(ctx, answer.Message, m.ID)
		}
		// Google does not say that a change on its web page gives the draft
		// another message, as one through the API does, so the text counts too.
		if slices.ContainsFunc(answer.Earlier, func(w mail.Written) bool { return w.Draft == m.ID && same(m.Text, w.Text) }) {
			over = m.ID
		}
	}
	id, err := box.Draft(ctx, answer.Thread, messages[i], answer.Text, over)
	if err != nil {
		return err
	}
	return hub.DraftWritten(ctx, answer.Message, id)
}

// same ignores how lines are broken, which a mail program may change, and in
// Chinese that adds a space where there was none.
func same(a, b string) bool {
	return strings.Join(strings.Fields(a), "") == strings.Join(strings.Fields(b), "")
}

package gmail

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
	"time"

	"golang.org/x/oauth2"
)

const api = "https://gmail.googleapis.com/gmail/v1/users/me/"

// Mailbox is one that a grant opens.
type Mailbox struct {
	base string
	http *http.Client
}

// Open returns the mailbox of a grant. Nothing is asked of Google yet.
func Open(g Grant) *Mailbox { return open(g, api) }

// OpenAt is Open for a stand-in for Gmail, in tests.
func OpenAt(g Grant, base string) *Mailbox { return open(g, base) }

func open(g Grant, base string) *Mailbox {
	source := g.Client.config("").TokenSource(limited(context.Background()), &oauth2.Token{RefreshToken: g.Refresh})
	return &Mailbox{base: base, http: &http.Client{Timeout: 30 * time.Second, Transport: &oauth2.Transport{Source: source}}}
}

// Profile returns the mailbox's address, and the number of its latest change.
func (m *Mailbox) Profile(ctx context.Context) (address, history string, err error) {
	var p struct{ EmailAddress, HistoryID string }
	if err := m.call(ctx, http.MethodGet, "profile", nil, nil, &p); err != nil {
		return "", "", err
	}
	if p.EmailAddress == "" || p.HistoryID == "" {
		return "", "", errors.New("gmail: the profile is not complete")
	}
	return p.EmailAddress, p.HistoryID, nil
}

// Changed returns the threads with new mail since a change, and the number of
// the latest one. The error is ErrTooOld when Gmail no longer knows.
func (m *Mailbox) Changed(ctx context.Context, since string) (threads []string, history string, err error) {
	// Mail that somebody takes out of the spam folder gets the inbox label then.
	query := url.Values{"startHistoryId": {since}, "historyTypes": {"messageAdded", "labelAdded"}, "maxResults": {"500"}}
	for {
		var page struct {
			History []struct {
				MessagesAdded []struct{ Message rawMessage }
				LabelsAdded   []struct {
					Message  rawMessage
					LabelIDs []string
				}
			}
			NextPageToken, HistoryID string
		}
		err := m.call(ctx, http.MethodGet, "history", query, nil, &page)
		if errors.Is(err, ErrNotFound) {
			return nil, "", ErrTooOld
		}
		if err != nil {
			return nil, "", err
		}
		for _, h := range page.History {
			for _, added := range h.MessagesAdded {
				if !slices.Contains(added.Message.LabelIDs, "DRAFT") {
					threads = append(threads, added.Message.ThreadID)
				}
			}
			for _, added := range h.LabelsAdded {
				if slices.Contains(added.LabelIDs, "INBOX") {
					threads = append(threads, added.Message.ThreadID)
				}
			}
		}
		if page.NextPageToken == "" {
			if page.HistoryID == "" {
				return nil, "", errors.New("gmail: the history has no number")
			}
			return unique(threads), page.HistoryID, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// Since returns the threads with mail received or sent from then on.
func (m *Mailbox) Since(ctx context.Context, from time.Time) (threads []string, err error) {
	query := url.Values{"q": {"{in:inbox in:sent} after:" + strconv.FormatInt(from.Unix(), 10)}, "maxResults": {"500"}}
	for {
		var page struct {
			Messages      []rawMessage
			NextPageToken string
		}
		if err := m.call(ctx, http.MethodGet, "messages", query, nil, &page); err != nil {
			return nil, err
		}
		for _, message := range page.Messages {
			threads = append(threads, message.ThreadID)
		}
		if page.NextPageToken == "" {
			return unique(threads), nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

func unique(ids []string) []string {
	slices.Sort(ids)
	return slices.Compact(ids)
}

// Thread returns the messages of a thread, oldest first.
func (m *Mailbox) Thread(ctx context.Context, id string) ([]Message, error) {
	var t struct{ Messages []rawMessage }
	if err := m.call(ctx, http.MethodGet, "threads/"+url.PathEscape(id), url.Values{"format": {"full"}}, nil, &t); err != nil {
		return nil, err
	}
	messages := make([]Message, len(t.Messages))
	for i, raw := range t.Messages {
		messages[i] = raw.read()
	}
	slices.SortStableFunc(messages, func(a, b Message) int { return a.Sent.Compare(b.Sent) })
	return messages, nil
}

// Draft saves an answer to a message as a draft in its thread, and returns the
// id of the draft's message, which is another one after every change. When over
// is the message of a draft, the answer takes that one's place.
func (m *Mailbox) Draft(ctx context.Context, thread string, to Message, text, over string) (string, error) {
	raw, err := reply(to, text)
	if err != nil {
		return "", err
	}
	method, path := http.MethodPost, "drafts"
	if over != "" {
		id, err := m.draftOf(ctx, over)
		if err != nil {
			return "", err
		}
		method, path = http.MethodPut, "drafts/"+url.PathEscape(id)
	}
	var draft struct{ Message rawMessage }
	body := map[string]any{"message": map[string]string{"threadId": thread, "raw": raw}}
	if err := m.call(ctx, method, path, nil, body, &draft); err != nil {
		return "", err
	}
	if draft.Message.ID == "" {
		return "", errors.New("gmail: the draft has no message")
	}
	return draft.Message.ID, nil
}

// draftOf returns the draft that has a message. A thread shows only the message.
func (m *Mailbox) draftOf(ctx context.Context, message string) (string, error) {
	query := url.Values{"maxResults": {"500"}}
	for {
		var page struct {
			Drafts []struct {
				ID      string
				Message rawMessage
			}
			NextPageToken string
		}
		if err := m.call(ctx, http.MethodGet, "drafts", query, nil, &page); err != nil {
			return "", err
		}
		for _, draft := range page.Drafts {
			if draft.Message.ID == message {
				return draft.ID, nil
			}
		}
		if page.NextPageToken == "" {
			return "", errors.New("gmail: the draft is gone")
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

func (m *Mailbox) call(ctx context.Context, method, path string, query url.Values, body, into any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, m.base+path+"?"+query.Encode(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := m.http.Do(request)
	if err != nil {
		if refused, ok := errors.AsType[*oauth2.RetrieveError](err); ok && refused.ErrorCode == "invalid_grant" {
			return ErrSignedOut
		}
		return fmt.Errorf("gmail: %w", err)
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case response.StatusCode == http.StatusUnauthorized:
		return ErrSignedOut
	case response.StatusCode/100 != 2:
		var failure struct{ Error struct{ Message string } }
		// The status says enough without it.
		_ = json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&failure)
		return fmt.Errorf("gmail: %s %s", response.Status, failure.Error.Message)
	}
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		return fmt.Errorf("gmail: Google's answer: %w", err)
	}
	return nil
}

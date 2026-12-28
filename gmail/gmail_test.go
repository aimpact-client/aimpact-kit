package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func field(name, value string) map[string]string {
	return map[string]string{"name": name, "value": value}
}

func body(kind, contentType, data string) map[string]any {
	return map[string]any{"mimeType": kind, "headers": []any{field("Content-Type", contentType)}, "body": map[string]string{"data": base64.URLEncoding.EncodeToString([]byte(data))}}
}

func TestWhatAPersonReadsInAMail(t *testing.T) {
	file := map[string]any{"mimeType": "image/jpeg", "filename": "破損.jpg", "body": map[string]string{"attachmentId": "x"}}
	page := body("text/html", "text/html; charset=utf-8", `<html><head><title>No</title><style>p{color:red}</style></head><body><p>您好，</p><div>外套 <b>太小</b>了<br>想換 L&amp;XL</div><script>no()</script></body></html>`)
	for name, c := range map[string]struct {
		parts []any
		want  string
	}{
		"the plain text goes before the page": {[]any{body("text/plain", "text/plain; charset=utf-8", "Plain\r\ntext\r\n"), page}, "Plain\ntext"},
		"a page alone":                        {[]any{page}, "您好，\n外套 太小了\n想換 L&XL"},
		"another alphabet":                    {[]any{body("text/plain", "text/plain; charset=big5", "\xb1\x7a\xa6\x6e")}, "您好"},
		"one that looks like ASCII":           {[]any{body("text/plain", "text/plain; charset=iso-2022-jp", "\x1b$B$O$$\x1b(B")}, "はい"},
		"files by their names":                {[]any{body("text/plain", "text/plain", "See photo"), file}, "See photo\n\n📎 破損.jpg"},
		"only a file":                         {[]any{file}, "📎 破損.jpg"},
	} {
		data, _ := json.Marshal(map[string]any{"payload": map[string]any{"mimeType": "multipart/mixed", "parts": c.parts}})
		var raw rawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if got := raw.read().Text; got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestWhoAnAnswerGoesTo(t *testing.T) {
	for _, c := range []struct{ from, replyTo, name, address string }{
		{`"Lin, Mei" <lin@example.com>`, "", "Lin, Mei", "lin@example.com"},
		{"=?big5?B?pP28dw==?= <wang@example.com>", "", "王德", "wang@example.com"},
		{`"boss@shop.test" <lin@example.com>`, "", "boss@shop.test", "lin@example.com"},
		{"lin@example.com", "Lin <home@example.com>, other@example.com", "lin@example.com", "home@example.com"},
		{"Lin <lin@example.com>", "nobody", "Lin", "lin@example.com"},
		{"nobody", "", "nobody", ""},
	} {
		m := rawMessage{Payload: part{Headers: []struct{ Name, Value string }{{"from", c.from}, {"Reply-To", c.replyTo}}}}.read()
		if m.Name != c.name || m.ReplyTo != c.address {
			t.Errorf("%s, %s: %q at %q, want %q at %q", c.from, c.replyTo, m.Name, m.ReplyTo, c.name, c.address)
		}
	}
}

func TestSignInThatFails(t *testing.T) {
	scope := scopes[0]
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "refresh_token": "r", "token_type": "Bearer", "scope": scope})
	}))
	defer google.Close()
	client := Client{ID: "id", Auth: google.URL, Token: google.URL}
	finish := func(answers ...func(state string) url.Values) (Grant, error) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return client.SignIn(ctx, func(at string) {
			page, err := url.Parse(at)
			if err != nil {
				t.Fatal(err)
			}
			for _, answer := range answers {
				response, err := http.Get(page.Query().Get("redirect_uri") + "/?" + answer(page.Query().Get("state")).Encode())
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
			}
		}, "Thanks")
	}
	good := func(state string) url.Values { return url.Values{"code": {"c"}, "state": {state}} }

	if _, err := finish(good); !errors.Is(err, ErrDeclined) {
		t.Errorf("with a scope unticked: %v", err)
	}
	if _, err := finish(func(state string) url.Values { return url.Values{"error": {"access_denied"}, "state": {state}} }); !errors.Is(err, ErrDeclined) {
		t.Errorf("after a refusal: %v", err)
	}
	scope += " " + scopes[1]
	forged := func(string) url.Values { return good("forged") }
	if _, err := finish(forged); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a forged answer ends the sign-in with %v", err)
	}
	if g, err := finish(forged, good); err != nil || g.Refresh != "r" || g.Client != client {
		t.Errorf("a good sign-in gives %+v, %v", g, err)
	}
	if _, err := ParseClient([]byte(`{"web":{"client_id":"x"}}`)); err == nil {
		t.Error("takes a web client")
	}
}

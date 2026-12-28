package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const owner = "shop@example.com"

type memory map[string][]byte

func (m memory) Get(account string) ([]byte, error) {
	if value, ok := m[account]; ok {
		return value, nil
	}
	return nil, errors.New("not found")
}
func (m memory) Set(account string, value []byte) error { m[account] = value; return nil }
func (m memory) Delete(account string) error            { delete(m, account); return nil }

// google is as much of Google as the tool talks to.
type google struct {
	*httptest.Server
	t         *testing.T
	scope     string
	testing   bool // the project's publishing status
	revoked   bool // the sign-in no longer holds
	noRevoke  bool
	down      bool
	challenge string
	renewed   int
	drafts    map[string]string
	made      int
}

func (g *google) handle(w http.ResponseWriter, r *http.Request) {
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	}
	r.ParseForm()
	if g.down {
		answer(http.StatusServiceUnavailable, nil)
		return
	}
	switch path := r.Method + " " + r.URL.Path; path {
	case "GET /auth":
		if r.Form.Get("code_challenge_method") != "S256" || r.Form.Get("access_type") != "offline" || r.Form.Get("prompt") != "consent select_account" || r.Form.Get("scope") != strings.Join(scopes, " ") {
			g.t.Errorf("asks for %v", r.Form)
		}
		g.challenge = r.Form.Get("code_challenge")
		back, _ := url.Parse(r.Form.Get("redirect_uri"))
		// Somebody else on the computer guesses first.
		forged := *back
		forged.RawQuery = "code=forged&state=guess"
		if response, err := http.Get(forged.String()); err != nil || response.StatusCode != http.StatusNotFound {
			g.t.Errorf("a forged answer got %v, %v", response, err)
		}
		back.RawQuery = url.Values{"code": {"code"}, "state": {r.Form.Get("state")}}.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	case "POST /token":
		token := map[string]any{"access_token": "access", "token_type": "Bearer", "expires_in": 3600, "scope": g.scope}
		if r.Form.Get("grant_type") == "authorization_code" {
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "code" || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
				g.t.Errorf("trades %v", r.Form)
			}
			token["refresh_token"] = "long-lived"
			if g.testing {
				token["refresh_token_expires_in"] = 604799
			}
		} else if g.renewed++; g.revoked || r.Form.Get("refresh_token") != "long-lived" {
			answer(http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "Token has been expired or revoked."})
			return
		}
		answer(http.StatusOK, token)
	case "POST /revoke":
		if g.noRevoke {
			answer(http.StatusBadRequest, nil)
			return
		}
		g.revoked = r.Form.Get("token") == "long-lived"
	case "GET /gmail/profile":
		answer(http.StatusOK, map[string]string{"emailAddress": owner})
	case "POST /gmail/drafts":
		var body struct{ Message struct{ Raw string } }
		json.NewDecoder(r.Body).Decode(&body)
		raw, _ := base64.RawURLEncoding.DecodeString(body.Message.Raw)
		g.made++
		g.drafts["d1"] = string(raw)
		answer(http.StatusOK, map[string]string{"id": "d1"})
	case "GET /gmail/drafts/d1":
		_, subject, _ := strings.Cut(g.drafts["d1"], "Subject: ")
		subject, _, _ = strings.Cut(subject, "\r\n")
		answer(http.StatusOK, map[string]any{"id": "d1", "message": map[string]any{"payload": map[string]any{"headers": []map[string]string{{"name": "Subject", "value": subject}}}}})
	case "DELETE /gmail/drafts/d1":
		delete(g.drafts, "d1")
		w.WriteHeader(http.StatusNoContent)
	default:
		g.t.Errorf("unexpected %s", path)
		answer(http.StatusNotFound, nil)
	}
}

type bench struct {
	*tool
	google *google
	kept   memory
	clock  time.Time
	file   string
	t      *testing.T
}

func start(t *testing.T) *bench {
	g := &google{t: t, scope: strings.Join(scopes, " "), drafts: map[string]string{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.Close)
	b := &bench{google: g, kept: memory{}, clock: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC), file: filepath.Join(t.TempDir(), "client.json"), t: t}
	b.tool = &tool{gmail: g.URL + "/gmail/", revoke: g.URL + "/revoke", record: filepath.Join(t.TempDir(), "kit", "check.json"), secrets: b.kept, now: func() time.Time { return b.clock },
		open: func(page string) error {
			go func() {
				if response, err := http.Get(page); err == nil {
					response.Body.Close()
				}
			}()
			return nil
		}}
	b.client("installed")
	return b
}

func (b *bench) client(kind string) {
	data, _ := json.Marshal(map[string]client{kind: {ID: "id", Secret: "client-secret", Auth: b.google.URL + "/auth", Token: b.google.URL + "/token"}})
	if err := os.WriteFile(b.file, data, 0o600); err != nil {
		b.t.Fatal(err)
	}
}

// says runs the tool and wants these words from it, and an error or none.
func (b *bench) says(want string, fails bool, args ...string) {
	b.t.Helper()
	var out bytes.Buffer
	b.out = &out
	err := b.run(b.t.Context(), args)
	if err != nil {
		io.WriteString(&out, err.Error())
	}
	if (err != nil) != fails || !strings.Contains(out.String(), want) {
		b.t.Fatalf("%v: error %v, says\n%s\nwant %q", args, err, out.String(), want)
	}
	if strings.Contains(out.String(), "long-lived") || strings.Contains(out.String(), "client-secret") {
		b.t.Fatalf("shows a secret:\n%s", out.String())
	}
}

func TestSignInThatLasts(t *testing.T) {
	b := start(t)
	b.says("還沒有授權任何信箱", true)
	b.says("請在 2027-01-04", false, "sign-in", b.file)
	b.clock = b.clock.Add(time.Hour)
	b.says("7 天從現在重新計算", false, "sign-in", b.file)
	b.clock = b.clock.Add(testingEnds)
	b.says("目前可用", false)
	b.clock = b.clock.Add(time.Hour)
	b.says("通過：超過 7 天", false)
	if b.google.renewed != 4 || b.google.made != 4 || len(b.google.drafts) != 0 {
		t.Fatalf("renewed %d times, made %d drafts and left %v; want 4, 4 and none", b.google.renewed, b.google.made, b.google.drafts)
	}
	record, err := os.ReadFile(b.record)
	if err != nil || strings.Contains(string(record), "long-lived") || strings.Contains(string(record), "client-secret") {
		t.Fatalf("the record holds a secret, or %v:\n%s", err, record)
	}

	b.says("已撤銷", false, "remove", owner)
	if !b.google.revoked || len(b.kept) != 0 {
		t.Fatalf("revoked: %v, still kept: %d", b.google.revoked, len(b.kept))
	}
	b.says("還沒有授權任何信箱", true)
}

func TestProjectInTesting(t *testing.T) {
	b := start(t)
	b.google.testing = true
	b.says("In production", false, "sign-in", b.file)
	b.clock = b.clock.Add(testingEnds + time.Hour)
	b.google.revoked = true
	b.says("未通過：授權已失效", true)

	// It cannot be revoked any more, which must not keep it here.
	b.google.noRevoke = true
	b.says("已撤銷", false, "remove", owner)
	if len(b.kept) != 0 {
		t.Fatal("an ended sign-in stays in the keychain")
	}
}

func TestOutageSaysNothingAboutTheSignIn(t *testing.T) {
	b := start(t)
	b.says("目前可用", false, "sign-in", b.file)
	b.clock = b.clock.Add(testingEnds + time.Hour)
	b.google.down = true
	b.says("這次沒測成", true)
	b.says("保留鑰匙圈裡的資料", true, "remove", owner)
	b.google.down = false
	b.says("通過：超過 7 天", false)
}

func TestSignInThatIsNotEnough(t *testing.T) {
	b := start(t)
	b.google.scope = scopes[0]
	b.says("少勾了權限", true, "sign-in", b.file)
	b.client("web")
	b.says("電腦版應用程式", true, "sign-in", b.file)
	if len(b.kept) != 0 {
		t.Fatal("keeps a sign-in it refused")
	}
}

// Command gmail-check tells whether a sign-in to Gmail lasts: it signs a
// mailbox in once, and each later run renews the sign-in and makes a draft.
// Google ends the sign-ins of a project in Testing after seven days, so what
// counts is a run after that. It never sends mail.
package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const usage = `用法：
  go run ./gmail-check sign-in <用戶端.json>   授權一個信箱，每個信箱做一次
  go run ./gmail-check                         檢查所有已授權的信箱
  go run ./gmail-check remove <信箱>           撤銷授權並刪除鑰匙圈裡的資料`

// What the product asks for: reading mail, and drafts. Google has no scope for
// drafts that leaves out sending.
var scopes = []string{
	"https://www.googleapis.com/auth/gmail.readonly",
	"https://www.googleapis.com/auth/gmail.compose",
}

// testingEnds is when Google ends a sign-in to a project in Testing.
const testingEnds = 7 * 24 * time.Hour

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	dir, err := os.UserConfigDir()
	if err == nil {
		err = (&tool{
			gmail:   "https://gmail.googleapis.com/gmail/v1/users/me/",
			revoke:  "https://oauth2.googleapis.com/revoke",
			record:  filepath.Join(dir, "aimpact-kit", "gmail-check.json"),
			secrets: keychain{},
			open:    func(url string) error { return exec.Command("open", url).Run() },
			now:     time.Now,
			out:     os.Stdout,
		}).run(ctx, os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type tool struct {
	gmail, revoke string
	record        string // the file with the mailboxes and results, and nothing secret
	secrets       secrets
	open          func(url string) error // in the person's browser
	now           func() time.Time
	out           io.Writer
}

type secrets interface {
	Get(account string) ([]byte, error)
	Set(account string, value []byte) error
	Delete(account string) error
}

// mailbox is what the record keeps of a signed-in mailbox.
type mailbox struct {
	Email  string     `json:"email"`
	Signed time.Time  `json:"signed_in"`
	Ends   *time.Time `json:"ends,omitempty"` // when Google said so at sign-in
	Checks []check    `json:"checks"`
}

type check struct {
	At     time.Time `json:"at"`
	Result result    `json:"result"`
	Error  string    `json:"error,omitempty"`
}

type result string

const (
	works   result = "works"
	ended   result = "ended"   // Google no longer takes the sign-in
	unknown result = "unknown" // something else failed, so this says nothing about the sign-in
)

// grant is what the keychain keeps of a mailbox.
type grant struct {
	Client  client `json:"client"`
	Refresh string `json:"refresh_token"`
}

// client is the "installed" part of the file that Google Cloud gives for a desktop app.
type client struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
	Auth   string `json:"auth_uri"`
	Token  string `json:"token_uri"`
}

func (c client) config(redirect string) *oauth2.Config {
	return &oauth2.Config{ClientID: c.ID, ClientSecret: c.Secret, RedirectURL: redirect, Scopes: scopes,
		Endpoint: oauth2.Endpoint{AuthURL: c.Auth, TokenURL: c.Token, AuthStyle: oauth2.AuthStyleInParams}}
}

func (t *tool) run(ctx context.Context, args []string) error {
	switch {
	case len(args) == 0:
		return t.checkAll(ctx)
	case len(args) == 2 && args[0] == "sign-in":
		return t.signIn(ctx, args[1])
	case len(args) == 2 && args[0] == "remove":
		return t.remove(ctx, args[1])
	}
	return errors.New(usage)
}

func (t *tool) signIn(ctx context.Context, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var file struct{ Installed *client }
	if err := json.Unmarshal(data, &file); err != nil || file.Installed == nil || file.Installed.ID == "" {
		return errors.New("這不是「電腦版應用程式」的用戶端檔案。請在 Google Cloud 建立這個類型的 OAuth 用戶端，再下載 JSON。")
	}
	token, err := t.authorize(ctx, *file.Installed)
	if err != nil {
		return err
	}
	granted := strings.Fields(fmt.Sprint(token.Extra("scope")))
	for _, scope := range scopes {
		if !slices.Contains(granted, scope) {
			return errors.New("授權時少勾了權限。請重新執行，並在 Google 的畫面勾選全部項目。")
		}
	}
	if token.RefreshToken == "" {
		return errors.New("Google 沒有給長期授權，請重新執行一次。")
	}
	g := grant{*file.Installed, token.RefreshToken}
	email, err := t.address(ctx, token.AccessToken)
	if err != nil {
		return fmt.Errorf("已授權，但讀不到信箱：%w", err)
	}
	secret, err := json.Marshal(g)
	if err != nil {
		return err
	}
	if err := t.secrets.Set(email, secret); err != nil {
		return fmt.Errorf("無法寫入系統鑰匙圈：%w", err)
	}

	box := mailbox{Email: email, Signed: t.now()}
	// Google adds this to a sign-in with an end. That it does so in Testing is
	// not in its documentation, so nothing follows from its absence.
	if seconds, ok := token.Extra("refresh_token_expires_in").(float64); ok && seconds > 0 {
		ends := box.Signed.Add(time.Duration(seconds) * time.Second)
		box.Ends = &ends
	}
	boxes, err := t.load()
	if err != nil {
		return err
	}
	others := slices.DeleteFunc(slices.Clone(boxes), func(b mailbox) bool { return b.Email == email })
	again := len(others) < len(boxes)
	if err := t.save(append(others, box)); err != nil {
		return err
	}
	fmt.Fprintf(t.out, "已授權 %s\n", email)
	if again {
		fmt.Fprintln(t.out, "這個信箱先前已授權過，7 天從現在重新計算。要測另一個信箱的話，請再執行一次，並在 Google 的畫面選那個信箱。")
	}
	return t.checkAll(ctx)
}

// authorize sends the person to Google and waits for the answer on a port of
// this computer.
func (t *tool) authorize(ctx context.Context, c client) (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	config, state, verifier := c.config("http://"+listener.Addr().String()), rand.Text(), oauth2.GenerateVerifier()

	answers := make(chan url.Values, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Anything on this computer can reach the port, but only Google's answer has the state.
		if r.URL.Path != "/" || r.URL.Query().Get("state") != state {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "收到了，可以關閉這個分頁，回到終端機。")
		select {
		case answers <- r.URL.Query():
		default:
		}
	})}
	go server.Serve(listener)
	defer func() {
		// Shutdown lets the page arrive first.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		server.Shutdown(ctx)
	}()

	// consent has Google give a new long-lived token each time, and select_account
	// ask which mailbox, or it would take the one signed in for the first again.
	page := config.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("prompt", "consent select_account"))
	fmt.Fprintf(t.out, "請在瀏覽器選擇信箱並同意授權。沒有自動打開的話，請在這台電腦打開：\n%s\n", page)
	if err := t.open(page); err != nil {
		fmt.Fprintln(t.out, "無法自動打開瀏覽器：", err)
	}
	select {
	case <-ctx.Done():
		return nil, errors.New("沒有等到授權，請重新執行。")
	case answer := <-answers:
		if problem := answer.Get("error"); problem != "" {
			return nil, fmt.Errorf("Google 沒有授權：%s", problem)
		}
		token, err := config.Exchange(ctx, answer.Get("code"), oauth2.VerifierOption(verifier))
		if err != nil {
			return nil, fmt.Errorf("換取授權失敗：%w", err)
		}
		return token, nil
	}
}

// checkAll tries every mailbox and says what is known so far. It fails when a
// sign-in has ended or could not be tried.
func (t *tool) checkAll(ctx context.Context) error {
	boxes, err := t.load()
	if err != nil {
		return err
	}
	if len(boxes) == 0 {
		return errors.New("還沒有授權任何信箱。\n" + usage)
	}
	failed := false
	for i := range boxes {
		c := check{At: t.now(), Result: works}
		if err := t.try(ctx, boxes[i].Email); err != nil {
			failed = true
			c.Result, c.Error = unknown, err.Error()
			if refused, ok := errors.AsType[*oauth2.RetrieveError](err); ok && refused.ErrorCode == "invalid_grant" {
				c.Result = ended
				c.Error = cmp.Or(refused.ErrorDescription, refused.ErrorCode)
			}
		}
		boxes[i].Checks = append(boxes[i].Checks, c)
		t.report(boxes[i], c)
	}
	if err := t.save(boxes); err != nil {
		return err
	}
	if failed {
		return errors.New("有信箱沒有通過，見上面的說明。")
	}
	return nil
}

func (t *tool) report(box mailbox, c check) {
	age := c.At.Sub(box.Signed)
	fmt.Fprintf(t.out, "\n%s（授權於 %s，已過 %.1f 天）\n", box.Email, box.Signed.Local().Format("2006-01-02 15:04"), age.Hours()/24)
	switch {
	case c.Result == ended:
		fmt.Fprintf(t.out, "  未通過：授權已失效（%s）\n", c.Error)
	case c.Result == unknown:
		fmt.Fprintf(t.out, "  這次沒測成，請稍後重試：%s\n", c.Error)
	case box.Ends != nil:
		fmt.Fprintf(t.out, "  目前可用，但 Google 說這次授權到 %s 為止。\n  可能是 Google Cloud 專案還在 Testing，或授權時選了有期限的存取。\n  請把發布狀態改成 In production，再重新執行 sign-in，不要選期限。\n", box.Ends.Local().Format("2006-01-02 15:04"))
	case age > testingEnds:
		fmt.Fprintln(t.out, "  通過：超過 7 天仍能更新授權並建立草稿。")
	default:
		fmt.Fprintf(t.out, "  目前可用。請在 %s 之後再檢查一次。\n", box.Signed.Add(testingEnds).Local().Format("2006-01-02 15:04"))
	}
}

// try renews the sign-in, and makes a draft, reads it back and deletes it.
func (t *tool) try(ctx context.Context, email string) error {
	secret, err := t.secrets.Get(email)
	if err != nil {
		return fmt.Errorf("讀不到系統鑰匙圈：%w", err)
	}
	var g grant
	if err := json.Unmarshal(secret, &g); err != nil {
		return fmt.Errorf("鑰匙圈裡的資料無法辨認：%w", err)
	}
	// Only the refresh token is kept, so every run has to renew.
	token, err := g.Client.config("").TokenSource(ctx, &oauth2.Token{RefreshToken: g.Refresh}).Token()
	if err != nil {
		return err
	}
	if got, err := t.address(ctx, token.AccessToken); err != nil {
		return err
	} else if got != email {
		return fmt.Errorf("授權屬於另一個信箱 %s", got)
	}

	const subject = "aimpact-kit sign-in check"
	mail := "To: " + email + "\r\nSubject: " + subject + "\r\n\r\nMade and deleted by gmail-check.\r\n"
	var draft struct {
		ID      string
		Message struct {
			Payload struct {
				Headers []struct{ Name, Value string }
			}
		}
	}
	made := map[string]any{"message": map[string]string{"raw": base64.RawURLEncoding.EncodeToString([]byte(mail))}}
	if err := t.call(ctx, token.AccessToken, http.MethodPost, "drafts", made, &draft); err != nil {
		return fmt.Errorf("無法建立草稿：%w", err)
	}
	path := "drafts/" + url.PathEscape(draft.ID)
	readErr := t.call(ctx, token.AccessToken, http.MethodGet, path, nil, &draft)
	if err := t.call(ctx, token.AccessToken, http.MethodDelete, path, nil, nil); err != nil {
		return fmt.Errorf("草稿「%s」刪不掉，請到 Gmail 刪除：%w", subject, err)
	}
	if readErr != nil {
		return fmt.Errorf("讀不回草稿：%w", readErr)
	}
	for _, h := range draft.Message.Payload.Headers {
		if strings.EqualFold(h.Name, "Subject") && h.Value == subject {
			return nil
		}
	}
	return errors.New("讀回的草稿內容不符")
}

func (t *tool) address(ctx context.Context, access string) (string, error) {
	var profile struct{ EmailAddress string }
	if err := t.call(ctx, access, http.MethodGet, "profile", nil, &profile); err != nil {
		return "", err
	}
	if profile.EmailAddress == "" {
		return "", errors.New("Gmail 沒有回傳信箱")
	}
	return profile.EmailAddress, nil
}

func (t *tool) call(ctx context.Context, access, method, path string, body, into any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, t.gmail+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+access)
	request.Header.Set("Content-Type", "application/json")
	answer, err := send(request)
	if err != nil || into == nil {
		return err
	}
	return json.Unmarshal(answer, into)
}

func send(request *http.Request) ([]byte, error) {
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode/100 != 2 {
		var failure struct{ Error struct{ Message string } }
		json.Unmarshal(answer, &failure) // the status says enough without it
		return nil, fmt.Errorf("%s %s", response.Status, failure.Error.Message)
	}
	return answer, nil
}

// remove ends the sign-in at Google before it forgets it here.
func (t *tool) remove(ctx context.Context, email string) error {
	boxes, err := t.load()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(boxes, func(b mailbox) bool { return b.Email == email })
	if i < 0 {
		return fmt.Errorf("沒有授權過 %s", email)
	}
	secret, err := t.secrets.Get(email)
	if err != nil {
		return fmt.Errorf("讀不到系統鑰匙圈：%w", err)
	}
	var g grant
	if err := json.Unmarshal(secret, &g); err != nil {
		return fmt.Errorf("鑰匙圈裡的資料無法辨認：%w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, t.revoke, strings.NewReader(url.Values{"token": {g.Refresh}}.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, err := send(request); err != nil {
		// One that has ended cannot be revoked, and need not be.
		if last := boxes[i].Checks; len(last) == 0 || last[len(last)-1].Result != ended {
			return fmt.Errorf("Google 沒有撤銷授權，所以保留鑰匙圈裡的資料：%w", err)
		}
	}
	if err := t.secrets.Delete(email); err != nil {
		return fmt.Errorf("已撤銷授權，但刪不掉鑰匙圈裡的資料：%w", err)
	}
	if err := t.save(slices.Delete(boxes, i, i+1)); err != nil {
		return err
	}
	fmt.Fprintf(t.out, "已撤銷 %s 的授權並刪除資料\n", email)
	return nil
}

func (t *tool) load() ([]mailbox, error) {
	data, err := os.ReadFile(t.record)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var boxes []mailbox
	if err := json.Unmarshal(data, &boxes); err != nil {
		return nil, fmt.Errorf("%s: %w", t.record, err)
	}
	return boxes, nil
}

func (t *tool) save(boxes []mailbox) error {
	data, err := json.MarshalIndent(boxes, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.record), 0o700); err != nil {
		return err
	}
	return os.WriteFile(t.record, data, 0o600)
}

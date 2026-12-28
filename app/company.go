package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/aimpact-client/aimpact-kit/app/locales"
	"github.com/aimpact-client/aimpact-kit/gmail"
	"github.com/aimpact-client/aimpact-kit/mail"
	"github.com/aimpact-client/aimpact-kit/mailsync"
)

const (
	syncEvery    = 30 * time.Second
	signInWithin = 10 * time.Minute

	// Accounts in the system's secure store.
	hubSecret   = "hub"
	gmailSecret = "gmail"
)

// hubAccess is how the admin's computer reaches the company's hub: with an
// Access service token, which works while nobody is at the computer.
type hubAccess struct {
	Base   string `json:"base"`
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
}

func (h hubAccess) hub() (*mail.Hub, error) {
	base, err := url.Parse(strings.TrimSpace(h.Base))
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return nil, errHubAddress
	}
	return &mail.Hub{Base: "https://" + base.Host, HTTP: &http.Client{Transport: h}}, nil
}

// RoundTrip signs a request in. The hub's client follows no redirect, so the
// secret goes to the hub alone.
func (h hubAccess) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("CF-Access-Client-Id", h.ID)
	request.Header.Set("CF-Access-Client-Secret", h.Secret)
	return http.DefaultTransport.RoundTrip(request)
}

var errHubAddress = errors.New("the address of a hub starts with https://")

// google is what the app asks of Google, for tests to replace.
type google struct {
	client func() (gmail.Client, error)
	open   func(gmail.Grant) *gmail.Mailbox
}

// realGoogle takes the app's registration with Google from the file that
// KIT_GOOGLE_CLIENT names. The one for customers is still to come.
func realGoogle() google {
	return google{open: gmail.Open, client: func() (gmail.Client, error) {
		file, err := os.ReadFile(os.Getenv("KIT_GOOGLE_CLIENT"))
		if err != nil {
			return gmail.Client{}, err
		}
		return gmail.ParseClient(file)
	}}
}

// gmailPhase is where the connection to Gmail stands.
type gmailPhase string

const (
	gmailOff       gmailPhase = ""
	gmailSigningIn gmailPhase = "signing-in"
	gmailOn        gmailPhase = "on"
	gmailEnded     gmailPhase = "ended" // Google wants the owner to sign in again
)

// gmailStatus is the phase and how the last round went.
type gmailStatus struct {
	Phase  gmailPhase
	Synced time.Time // the last round that read everything
	Failed int       // confirmed answers that could not be written
	Fail   error
}

// companyState is the way to the company's hub, and Gmail when this is the
// admin's computer. Its work runs off the graph and comes back through Post.
type companyState struct {
	app    *core.Scope
	ctx    context.Context // the app's own; one asked for in a button's handler ends as the button changes
	desk   *desk
	google google

	hub       *core.Signal[*mail.Hub] // nil until connected
	form      *core.Signal[hubAccess]
	changing  *core.Signal[bool] // the form shows while a hub is connected
	checking  *core.Signal[bool]
	hubFail   *core.Signal[error]
	gmail     *core.Signal[gmailStatus]
	stopGmail context.CancelFunc
}

func newCompanyState(app *core.Scope, d *desk, hub *mail.Hub, g google) *companyState {
	c := &companyState{app: app, ctx: app.Context(), desk: d, google: g,
		hub:       core.NewSignal[*mail.Hub](app, nil),
		form:      core.NewSignal(app, hubAccess{}),
		changing:  core.NewSignal(app, false),
		checking:  core.NewSignal(app, false),
		hubFail:   core.NewSignalFunc[error](app, nil, nil),
		gmail:     core.NewSignalFunc(app, gmailStatus{}, nil),
		stopGmail: func() {},
	}
	switch {
	case hub != nil:
		c.use(hub)
	case !d.demo:
		go c.reopen()
	}
	return c
}

// reopen connects as the last time.
func (c *companyState) reopen() {
	var access hubAccess
	ok, err := c.stored(hubSecret, &access)
	var hub *mail.Hub
	if ok {
		hub, err = access.hub()
	}
	c.app.Post(func() {
		c.hubFail.Set(err)
		if hub != nil {
			c.use(hub)
		}
	})
}

func (c *companyState) stored(account string, into any) (bool, error) {
	value, ok, err := c.app.Secrets().Get(account)
	if err != nil {
		return false, errors.Join(errSecrets, err)
	}
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal([]byte(value), into)
}

func (c *companyState) store(account string, what any) error {
	value, err := json.Marshal(what)
	if err != nil {
		return err
	}
	if err := c.app.Secrets().Set(account, string(value)); err != nil {
		return errors.Join(errSecrets, err)
	}
	return nil
}

// use shows a hub's mail, and goes on with Gmail if this computer syncs it.
func (c *companyState) use(hub *mail.Hub) {
	c.stopGmail()
	c.gmail.Set(gmailStatus{})
	c.changing.Set(false)
	c.hub.Set(hub)
	c.desk.connect(hub)
	go func() {
		var grant gmail.Grant
		ok, err := c.stored(gmailSecret, &grant)
		c.app.Post(func() {
			switch {
			case c.hub.GetUntracked() != hub || c.gmail.GetUntracked().Phase != gmailOff:
			case err != nil:
				c.gmail.Set(gmailStatus{Fail: err})
			case ok:
				c.sync(hub, grant)
			}
		})
	}()
}

// connect tries what is in the form, and keeps it if the hub answers.
func (c *companyState) connect() {
	access := c.form.GetUntracked()
	c.checking.Set(true)
	c.hubFail.Set(nil)
	go func() {
		access.ID, access.Secret = strings.TrimSpace(access.ID), strings.TrimSpace(access.Secret)
		hub, err := access.hub()
		if err == nil {
			_, err = hub.List(c.ctx)
		}
		if err == nil {
			err = c.store(hubSecret, access)
		}
		c.app.Post(func() {
			c.checking.Set(false)
			c.hubFail.Set(err)
			if err == nil {
				c.form.Set(hubAccess{})
				hub, _ = access.hub() // one that has not listed yet, for the desk
				c.use(hub)
			}
		})
	}()
}

// signIn lets the owner choose the company's mailbox on Google's page.
func (c *companyState) signIn() {
	hub := c.hub.GetUntracked()
	c.stopGmail()
	ctx, cancel := context.WithTimeout(c.ctx, signInWithin)
	c.stopGmail = cancel
	c.gmail.Set(gmailStatus{Phase: gmailSigningIn})
	thanks := locales.GmailThanks(c.app)
	go func() {
		grant, err := c.newGrant(ctx, hub, thanks)
		givenUp := errors.Is(ctx.Err(), context.Canceled) // or another sign-in began
		cancel()
		c.app.Post(func() {
			switch {
			case givenUp:
			case err != nil:
				c.gmail.Set(gmailStatus{Fail: err})
			default:
				c.sync(hub, grant)
			}
		})
	}()
}

func (c *companyState) newGrant(ctx context.Context, hub *mail.Hub, thanks string) (gmail.Grant, error) {
	client, err := c.google.client()
	if err != nil {
		return gmail.Grant{}, err
	}
	grant, err := client.SignIn(ctx, func(page string) { c.app.Post(func() { c.app.OpenURL(page, nil) }) }, thanks)
	if err != nil {
		return grant, err
	}
	// The hub refuses a second mailbox, and anybody but the owner, before the
	// sign-in is kept.
	address, latest, err := c.google.open(grant).Profile(ctx)
	if err == nil {
		_, err = hub.OpenMailbox(ctx, address, latest)
	}
	if err == nil {
		err = c.store(gmailSecret, grant)
	}
	return grant, err
}

// stop gives up a sign-in, or ends the sync and forgets the mailbox here.
func (c *companyState) stop() {
	c.stopGmail()
	if c.gmail.GetUntracked().Phase == gmailSigningIn {
		c.gmail.Set(gmailStatus{})
		return
	}
	go func() {
		err := c.app.Secrets().Delete(gmailSecret)
		c.app.Post(func() { c.gmail.Set(gmailStatus{Fail: err}) })
	}()
}

// sync carries mail until it is stopped or Google wants a new sign-in.
func (c *companyState) sync(hub *mail.Hub, grant gmail.Grant) {
	c.stopGmail()
	ctx, cancel := context.WithCancel(c.ctx)
	c.stopGmail = cancel
	c.gmail.Set(gmailStatus{Phase: gmailOn})
	box := c.google.open(grant)
	go func() {
		for {
			err := mailsync.Round(ctx, hub, box)
			ended := errors.Is(err, gmail.ErrSignedOut)
			c.app.Post(func() {
				if ctx.Err() == nil {
					c.gmail.Set(c.gmail.GetUntracked().after(err, c.app.Now()))
				}
			})
			if ended {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(syncEvery):
			}
		}
	}()
}

func (s gmailStatus) after(err error, now time.Time) gmailStatus {
	next := gmailStatus{Phase: gmailOn, Synced: s.Synced, Fail: err}
	if errors.Is(err, gmail.ErrSignedOut) {
		next.Phase = gmailEnded
		return next
	}
	if err == nil {
		next.Synced = now
		return next
	}
	// A round that ends with answers it could not write has read everything.
	if all, ok := err.(interface{ Unwrap() []error }); ok {
		for _, one := range all.Unwrap() {
			if _, ok := errors.AsType[*mailsync.DraftError](one); ok {
				next.Failed++
			}
		}
	}
	if next.Failed > 0 {
		next.Synced = now
	}
	return next
}

// connected is whether this computer has all it needs to show and sync mail.
func (c *companyState) connected() bool { return c.gmail.Get().Phase == gmailOn }

func (c *companyState) view(cx *core.Scope) core.Node {
	return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
		core.Text{Content: locales.CompanyTitle(cx), Role: core.RoleHeader, Style: ui.TypeHeading},
		core.Dynamic(func(cx *core.Scope) core.Node {
			switch {
			case c.desk.demo:
				return ui.Text(locales.CompanyDemo(cx), 13, ui.Regular, ui.ColorsOf(cx).Muted)
			case c.hub.Get() == nil || c.changing.Get():
				return c.hubForm(cx)
			}
			return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
				ui.FormSection{Children: []core.Node{ui.FormRow{Icon: lucide.Building, Title: locales.HubTitle(cx), Detail: c.hub.Get().Base,
					Control: ui.Button{TestID: "hub-change", Variant: ui.ButtonSecondary, Size: ui.SizeSmall, Text: locales.AiChange(cx), OnPress: c.change}}}},
				c.gmailRow(cx),
			}}
		}),
	}}
}

// change opens the form for another hub, or for a new token to the same one.
func (c *companyState) change() {
	c.hubFail.Set(nil)
	c.form.Set(hubAccess{Base: c.hub.GetUntracked().Base})
	c.changing.Set(true)
}

func (c *companyState) hubForm(cx *core.Scope) core.Node {
	field := func(id, title, hint string, masked bool, part func(*hubAccess) *string) core.Node {
		return ui.FormField{Title: title, Input: base.Input{TestID: id, Placeholder: hint, Masked: masked, Disabled: c.checking.Get,
			AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true,
			Value:    func() string { form := c.form.Get(); return *part(&form) },
			OnChange: func(v string) { c.form.Update(func(form hubAccess) hubAccess { *part(&form) = v; return form }) }}}
	}
	return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
		ui.FormSection{Footer: locales.HubNote(cx), Children: []core.Node{
			field("hub-address", locales.HubAddress(cx), "https://", false, func(h *hubAccess) *string { return &h.Base }),
			field("hub-id", locales.HubID(cx), locales.HubPaste(cx), false, func(h *hubAccess) *string { return &h.ID }),
			field("hub-secret", locales.HubSecret(cx), locales.HubPaste(cx), true, func(h *hubAccess) *string { return &h.Secret }),
		}},
		row(ui.Button{TestID: "hub-connect", Text: locales.HubConnect(cx), OnPress: c.connect, Busy: c.checking.Get, BusyLabel: locales.AiChecking(cx),
			Disabled: func() bool { f := c.form.Get(); return f.Base == "" || f.ID == "" || f.Secret == "" }},
			core.Show{When: c.changing.Get, Then: func(cx *core.Scope) core.Node {
				return ui.Button{TestID: "hub-cancel", Variant: ui.ButtonGhost, Text: locales.Cancel(cx), OnPress: func() { c.changing.Set(false) }}
			}}),
		c.failNote(cx, c.hubFail.Get),
	}}
}

func (c *companyState) gmailRow(cx *core.Scope) core.Node {
	state := core.NewMemo(cx, func() gmailPhase { return c.gmail.Get().Phase })
	detail := func() string {
		switch s := c.gmail.Get(); {
		case s.Phase == gmailSigningIn:
			return locales.GmailWaiting(cx)
		case s.Phase == gmailEnded:
			return locales.GmailEnded(cx)
		case s.Phase == gmailOn && s.Synced.IsZero():
			return locales.MailLoading(cx)
		case s.Phase == gmailOn:
			return locales.GmailSynced(cx, ago(cx, c.app.Now().Sub(s.Synced)))
		}
		return locales.GmailAbout(cx)
	}
	return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
		ui.FormSection{Footer: locales.GmailNote(cx), Children: []core.Node{
			ui.FormRow{Icon: lucide.Mail, Title: "Gmail", DetailFunc: detail, TestID: "gmail",
				Control: core.Dynamic(func(cx *core.Scope) core.Node {
					switch state.Get() {
					case gmailSigningIn:
						return ui.Button{TestID: "gmail-cancel", Variant: ui.ButtonSecondary, Size: ui.SizeSmall, Text: locales.Cancel(cx), OnPress: c.stop}
					case gmailOn:
						return row(ui.Badge{Variant: ui.BadgeSuccess, Text: locales.AiConnected(cx)},
							ui.Button{TestID: "gmail-stop", Variant: ui.ButtonSecondary, Size: ui.SizeSmall, Text: locales.GmailStop(cx), OnPress: c.stop})
					}
					return ui.Button{TestID: "gmail-connect", Size: ui.SizeSmall, Text: locales.GmailConnect(cx), OnPress: c.signIn}
				})},
		}},
		c.failNote(cx, func() error { return c.gmail.Get().Fail }),
	}}
}

// failNote says what went wrong, with the technical words for whoever helps.
func (c *companyState) failNote(cx *core.Scope, fail func() error) core.Node {
	colors := ui.ColorsOf(cx)
	return core.Dynamic(func(cx *core.Scope) core.Node {
		err := fail()
		if err == nil {
			return nil
		}
		text := locales.CompanyRetry(cx)
		switch status := c.gmail.GetUntracked(); {
		case errors.Is(err, errSecrets):
			text = locales.ErrorSecrets(cx)
		case errors.Is(err, errHubAddress):
			text = locales.HubAddressWrong(cx)
		case errors.Is(err, gmail.ErrSignedOut):
			text = locales.GmailEnded(cx)
		case errors.Is(err, gmail.ErrDeclined):
			text = locales.GmailDeclined(cx)
		case errors.Is(err, mail.ErrOtherMailbox):
			text = locales.GmailOther(cx)
		case errors.Is(err, mail.ErrNotFound):
			text = locales.GmailOwnerOnly(cx)
		case errors.Is(err, os.ErrNotExist):
			text = locales.GmailNoClient(cx)
		case status.Failed > 0:
			text = locales.GmailDraftsFailed(cx, status.Failed)
		case status.Phase == gmailOff:
			text = locales.CompanyFailed(cx)
		}
		detail := ui.Text(err.Error(), 12, ui.Regular, colors.Muted)
		detail.MaxLines, detail.Selectable = 3, core.SelectableOn
		return core.View{TestID: "company-failure", Style: core.Style{Gap: 4}, Children: []core.Node{note(cx, lucide.TriangleAlert, colors.Danger, text), detail}}
	})
}

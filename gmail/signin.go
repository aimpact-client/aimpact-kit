// Package gmail reads a Gmail mailbox and writes drafts to it. It has nothing
// that sends mail.
package gmail

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// Google has no scope for drafts that leaves out sending.
var scopes = []string{
	"https://www.googleapis.com/auth/gmail.readonly",
	"https://www.googleapis.com/auth/gmail.compose",
}

// Client is this app as Google knows it. Google does not count the secret of a
// desktop app as one.
type Client struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
	Auth   string `json:"auth_uri"`
	Token  string `json:"token_uri"`
}

// ParseClient reads the file that Google Cloud gives for a desktop app.
func ParseClient(file []byte) (Client, error) {
	var f struct{ Installed Client }
	if err := json.Unmarshal(file, &f); err != nil {
		return Client{}, fmt.Errorf("gmail: the client file: %w", err)
	}
	if f.Installed.ID == "" {
		return Client{}, errors.New("gmail: the client file is not one of a desktop app")
	}
	return f.Installed, nil
}

func (c Client) config(redirect string) *oauth2.Config {
	return &oauth2.Config{ClientID: c.ID, ClientSecret: c.Secret, RedirectURL: redirect, Scopes: scopes,
		Endpoint: oauth2.Endpoint{AuthURL: c.Auth, TokenURL: c.Token, AuthStyle: oauth2.AuthStyleInParams}}
}

// Grant lets the app into one mailbox until somebody takes it back. It is a secret.
type Grant struct {
	Client  Client `json:"client"`
	Refresh string `json:"refresh_token"`
}

var (
	// ErrSignedOut means that Google no longer takes the grant, so somebody has to sign in again.
	ErrSignedOut = errors.New("gmail: the sign-in has ended")
	// ErrDeclined means that the person did not allow all that the app needs.
	ErrDeclined = errors.New("gmail: not everything was allowed")
	// ErrNotFound is for a thread that is not in the mailbox any more.
	ErrNotFound = errors.New("gmail: no such thread")
	// ErrTooOld means that Gmail has forgotten the changes since then.
	ErrTooOld = errors.New("gmail: those changes are too old")
)

// SignIn has a person choose a mailbox on Google's page, which open shows in a
// browser of this computer, and waits until they are done or ctx is. The browser
// then shows thanks.
func (c Client) SignIn(ctx context.Context, open func(page string), thanks string) (Grant, error) {
	// NSGo's AuthSession has no such address on macOS.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Grant{}, fmt.Errorf("gmail: %w", err)
	}
	config, state, verifier := c.config("http://"+listener.Addr().String()), rand.Text(), oauth2.GenerateVerifier()
	answers := make(chan url.Values, 1)
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Anything on this computer can reach the port, but only Google's answer has the state.
		if r.URL.Path != "/" || r.URL.Query().Get("state") != state {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, thanks)
		select {
		case answers <- r.URL.Query():
		default:
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		// Shutdown lets the page arrive first.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()

	// consent has Google give a new long-lived token each time.
	open(config.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("prompt", "consent select_account")))
	var answer url.Values
	select {
	case <-ctx.Done():
		return Grant{}, ctx.Err()
	case answer = <-answers:
	}
	switch problem := answer.Get("error"); problem {
	case "":
	case "access_denied":
		return Grant{}, ErrDeclined
	default:
		return Grant{}, fmt.Errorf("gmail: Google answered %s", problem)
	}
	token, err := config.Exchange(limited(ctx), answer.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		return Grant{}, fmt.Errorf("gmail: %w", err)
	}
	// People can untick each scope.
	granted := strings.Fields(fmt.Sprint(token.Extra("scope")))
	for _, scope := range scopes {
		if !slices.Contains(granted, scope) {
			return Grant{}, ErrDeclined
		}
	}
	if token.RefreshToken == "" {
		return Grant{}, errors.New("gmail: Google gave no lasting sign-in")
	}
	return Grant{Client: c, Refresh: token.RefreshToken}, nil
}

// limited has oauth2 give up on a request that hangs.
func limited(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 30 * time.Second})
}

// Package gmail reads a Gmail mailbox and writes drafts to it. It has nothing
// that sends mail.
package gmail

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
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

// SignIn is one visit of a person to Google's page.
type SignIn struct {
	URL string // the page

	config          *oauth2.Config
	state, verifier string
}

// SignIn prepares a visit that ends at redirect, an address of this computer.
func (c Client) SignIn(redirect string) *SignIn {
	s := &SignIn{config: c.config(redirect), state: rand.Text(), verifier: oauth2.GenerateVerifier()}
	// consent has Google give a new long-lived token each time.
	s.URL = s.config.AuthCodeURL(s.state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(s.verifier),
		oauth2.SetAuthURLParam("prompt", "consent select_account"))
	return s
}

// Finish turns the address at which the visit ended into a grant.
func (s *SignIn) Finish(ctx context.Context, callback string) (Grant, error) {
	u, err := url.Parse(callback)
	if err != nil {
		return Grant{}, err
	}
	answer := u.Query()
	switch {
	case answer.Get("state") != s.state:
		return Grant{}, errors.New("gmail: the answer belongs to another sign-in")
	case answer.Get("error") == "access_denied":
		return Grant{}, ErrDeclined
	case answer.Get("error") != "":
		return Grant{}, fmt.Errorf("gmail: Google answered %s", answer.Get("error"))
	}
	token, err := s.config.Exchange(limited(ctx), answer.Get("code"), oauth2.VerifierOption(s.verifier))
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
	return Grant{
		Client:  Client{ID: s.config.ClientID, Secret: s.config.ClientSecret, Auth: s.config.Endpoint.AuthURL, Token: s.config.Endpoint.TokenURL},
		Refresh: token.RefreshToken,
	}, nil
}

// limited has oauth2 give up on a request that hangs.
func limited(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 30 * time.Second})
}

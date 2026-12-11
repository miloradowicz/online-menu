package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

// ErrUnavailable marks an error of a provider that couldn't be reached: no answer, a 5xx or a 429
// (SPEC §4.3). Anything else the provider answers is a refusal.
var ErrUnavailable = errors.New("the OpenID provider can't be reached")

// ProviderConfig is the client's registration at the provider (SPEC §3.7).
type ProviderConfig struct {
	Issuer       string // compared exactly with the issuer the provider names
	ClientID     string
	ClientSecret string
	RedirectURL  string // the callback, registered at the provider
}

// Provider is the client of the OpenID provider: Entra, or the fake provider in development. It
// reads the provider's discovery document at the first sign-in, not at start, so the server starts
// while the provider can't be reached (SPEC §1.4), and tries again at the next sign-in until it can.
type Provider struct {
	cfg    ProviderConfig
	client *http.Client
	now    func() time.Time

	mu    sync.Mutex
	oidc  *oidc.Provider // nil until the discovery document was read
	oauth oauth2.Config
}

// NewProvider returns the client; client makes its requests (it should have a timeout), now is the
// clock ID tokens are checked against.
func NewProvider(cfg ProviderConfig, client *http.Client, now func() time.Time) *Provider {
	return &Provider{cfg: cfg, client: client, now: now}
}

// scopes are those the sign-in asks for: the ID token, the user's name, and a refresh token.
var scopes = []string{oidc.ScopeOpenID, "profile", oidc.ScopeOfflineAccess}

// discover reads the discovery document once.
func (p *Provider) discover(ctx context.Context) (*oidc.Provider, oauth2.Config, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.oidc == nil {
		op, err := oidc.NewProvider(oidc.ClientContext(ctx, p.client), p.cfg.Issuer)
		if err != nil {
			return nil, oauth2.Config{}, fmt.Errorf("%w: discovery: %w", ErrUnavailable, err)
		}
		endpoint := op.Endpoint()
		// Entra takes the secret in the form. Stating it spares oauth2 guessing, which would send a
		// failed code exchange a second time.
		endpoint.AuthStyle = oauth2.AuthStyleInParams
		p.oidc, p.oauth = op, oauth2.Config{
			ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret, RedirectURL: p.cfg.RedirectURL,
			Endpoint: endpoint, Scopes: scopes,
		}
	}
	return p.oidc, p.oauth, nil
}

// AuthURL returns the provider's address that starts a sign-in: the authorization code flow with
// PKCE (S256), state and nonce, showing the account picker every time (prompt=select_account, SPEC
// §4.3).
func (p *Provider) AuthURL(ctx context.Context, state, nonce, verifier string) (string, error) {
	_, oc, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	return oc.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("prompt", "select_account")), nil
}

// Identity is what a sign-in tells about the user.
type Identity struct {
	UserID       uuid.UUID // the Entra object ID, oid
	Name         string    // the display name
	Roles        []string  // the app roles; empty for a user in neither group
	RefreshToken string
}

// claims are the ID token's claims the server reads (Entra's v2.0 tokens).
type claims struct {
	OID   string   `json:"oid"`
	Name  string   `json:"name"`
	Roles []string `json:"roles"`
}

// Exchange trades the code for tokens and checks the ID token: its signature, issuer, audience,
// expiry and nonce. An error wraps ErrUnavailable when the provider couldn't be reached.
func (p *Provider) Exchange(ctx context.Context, code, verifier, nonce string) (Identity, error) {
	op, oc, err := p.discover(ctx)
	if err != nil {
		return Identity{}, err
	}
	tok, err := oc.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Identity{}, classify("code exchange", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return Identity{}, errors.New("the token answer has no ID token")
	}
	if tok.RefreshToken == "" {
		return Identity{}, errors.New("the token answer has no refresh token")
	}
	// The provider's key set, fetched with p.client and kept between sign-ins.
	check := op.Verifier(&oidc.Config{ClientID: p.cfg.ClientID, Now: p.now})
	idToken, err := check.Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("ID token: %w", err)
	}
	if idToken.Nonce != nonce {
		return Identity{}, errors.New("ID token: the nonce isn't this sign-in's")
	}
	var c claims
	if err := idToken.Claims(&c); err != nil {
		return Identity{}, fmt.Errorf("ID token claims: %w", err)
	}
	oid, err := uuid.Parse(c.OID)
	if err != nil {
		return Identity{}, errors.New("ID token: the oid claim isn't a UUID")
	}
	return Identity{UserID: oid, Name: c.Name, Roles: c.Roles, RefreshToken: tok.RefreshToken}, nil
}

// classify wraps ErrUnavailable around an error of the token endpoint that means it couldn't be
// reached: no answer, or a 5xx or 429 answer (SPEC §4.3). An OAuth error answer is a refusal.
func classify(what string, err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.Response != nil {
		if s := re.Response.StatusCode; s < 500 && s != http.StatusTooManyRequests {
			return fmt.Errorf("%s refused: %w", what, err)
		}
	}
	return fmt.Errorf("%w: %s: %w", ErrUnavailable, what, err)
}

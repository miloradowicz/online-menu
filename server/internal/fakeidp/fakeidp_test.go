package fakeidp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// The provider is tested through the libraries the server signs in with (SPEC §14.2), so what passes
// here is what the server will see.

const (
	redirectURI = "http://localhost:8080/api/sign-in/callback"
	adminID     = "11111111-1111-4111-8111-111111111111"
	managerID   = "22222222-2222-4222-8222-222222222222"
)

type client struct {
	p        *Provider
	provider *oidc.Provider
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	browser  *http.Client // doesn't follow redirects
}

func newClient(t *testing.T) *client {
	t.Helper()
	p := Start(t, Config{RedirectURIs: []string{redirectURI}})
	p.AddUser(User{ID: adminID, Name: "Ada Admin", Roles: []string{RoleAdmin}})
	p.AddUser(User{ID: managerID, Name: "Mira Manager", Roles: []string{RoleMenuManager}})
	provider, err := oidc.NewProvider(t.Context(), p.Issuer())
	if err != nil {
		t.Fatalf("discovery: %v", err)
	}
	return &client{
		p:        p,
		provider: provider,
		oauth: oauth2.Config{
			ClientID: TestClientID, ClientSecret: TestClientSecret, Endpoint: provider.Endpoint(),
			RedirectURL: redirectURI, Scopes: []string{oidc.ScopeOpenID, "profile", "offline_access"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: TestClientID}),
		browser: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// authorize sends the browser to the authorization endpoint and returns where it is sent back to.
func (c *client) authorize(t *testing.T, authURL string) *url.URL {
	t.Helper()
	resp, err := c.browser.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize answered %d, want 302", resp.StatusCode)
	}
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(back.String(), redirectURI+"?") {
		t.Fatalf("sent back to %s, want the redirect address", back)
	}
	return back
}

// signIn runs the whole code flow as userID and returns the tokens and the verified ID token.
func (c *client) signIn(t *testing.T, userID string) (*oauth2.Token, *oidc.IDToken) {
	t.Helper()
	c.p.SignInAs(userID)
	verifier := oauth2.GenerateVerifier()
	back := c.authorize(t, c.oauth.AuthCodeURL("the-state", oidc.Nonce("the-nonce"), oauth2.S256ChallengeOption(verifier)))
	if back.Query().Get("state") != "the-state" {
		t.Fatalf("state came back as %q", back.Query().Get("state"))
	}
	tok, err := c.oauth.Exchange(t.Context(), back.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	return tok, c.verify(t, tok)
}

func (c *client) verify(t *testing.T, tok *oauth2.Token) *oidc.IDToken {
	t.Helper()
	raw, _ := tok.Extra("id_token").(string)
	id, err := c.verifier.Verify(t.Context(), raw)
	if err != nil {
		t.Fatalf("ID token: %v", err)
	}
	return id
}

type entraClaims struct {
	OID   string   `json:"oid"`
	TID   string   `json:"tid"`
	Name  string   `json:"name"`
	Roles []string `json:"roles"`
	Nonce string   `json:"nonce"`
}

func claimsOf(t *testing.T, id *oidc.IDToken) entraClaims {
	t.Helper()
	var c entraClaims
	if err := id.Claims(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *client) refresh(ctx context.Context, tok *oauth2.Token) (*oauth2.Token, error) {
	return c.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: tok.RefreshToken}).Token()
}

// retrieveError returns err as an OAuth error answer, failing if it isn't one.
func retrieveError(t *testing.T, err error) *oauth2.RetrieveError {
	t.Helper()
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) {
		t.Fatalf("error %v isn't an answer from the token endpoint", err)
	}
	return re
}

func TestSignIn(t *testing.T) {
	c := newClient(t)
	tok, id := c.signIn(t, adminID)
	got := claimsOf(t, id)
	if got.OID != adminID || got.Name != "Ada Admin" || !slices.Equal(got.Roles, []string{RoleAdmin}) ||
		got.Nonce != "the-nonce" || got.TID != defaultTenant {
		t.Errorf("claims = %+v", got)
	}
	if id.Issuer != c.p.Issuer() || tok.RefreshToken == "" || tok.AccessToken == "" {
		t.Errorf("issuer %q, refresh token %q, access token %q", id.Issuer, tok.RefreshToken, tok.AccessToken)
	}
	if q := c.p.LastAuthorize(); q.Get("code_challenge_method") != "S256" || q.Get("nonce") != "the-nonce" {
		t.Errorf("last authorize request = %v", q)
	}
}

func TestNoRolesLeavesTheClaimOut(t *testing.T) {
	c := newClient(t)
	c.p.AddUser(User{ID: "33333333-3333-4333-8333-333333333333", Name: "Nadia"})
	_, id := c.signIn(t, "33333333-3333-4333-8333-333333333333")
	var all map[string]any
	if err := id.Claims(&all); err != nil {
		t.Fatal(err)
	}
	if _, ok := all["roles"]; ok {
		t.Errorf("roles claim present for a user without roles: %v", all["roles"])
	}
}

func TestRefresh(t *testing.T) {
	c := newClient(t)
	tok, _ := c.signIn(t, managerID)

	c.p.SetRoles(managerID, RoleMenuManager, RoleAdmin)
	next, err := c.refresh(t.Context(), tok)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	got := claimsOf(t, c.verify(t, next))
	if !slices.Equal(got.Roles, []string{RoleMenuManager, RoleAdmin}) || got.Nonce != "" {
		t.Errorf("after refresh: %+v, want both roles and no nonce", got)
	}
	if next.RefreshToken == "" || next.RefreshToken == tok.RefreshToken {
		t.Errorf("refresh token not rotated")
	}
	if _, err := c.refresh(t.Context(), tok); err != nil {
		t.Errorf("the old refresh token stopped working (Entra's keep working): %v", err)
	}
}

func TestRefreshRejected(t *testing.T) {
	c := newClient(t)
	tok, _ := c.signIn(t, managerID)
	c.p.SetDisabled(managerID, true)
	re := retrieveError(t, func() error { _, err := c.refresh(t.Context(), tok); return err }())
	if re.ErrorCode != "invalid_grant" || !strings.HasPrefix(re.ErrorDescription, "AADSTS50057:") {
		t.Errorf("disabled account: %q %q, want invalid_grant AADSTS50057", re.ErrorCode, re.ErrorDescription)
	}

	re = retrieveError(t, func() error {
		_, err := c.refresh(t.Context(), &oauth2.Token{RefreshToken: "made-up"})
		return err
	}())
	if re.ErrorCode != "invalid_grant" {
		t.Errorf("unknown refresh token: %q", re.ErrorCode)
	}
}

func TestOutage(t *testing.T) {
	c := newClient(t)
	tok, _ := c.signIn(t, managerID)
	c.p.SetOutage(true)
	re := retrieveError(t, func() error { _, err := c.refresh(t.Context(), tok); return err }())
	if re.Response.StatusCode != http.StatusServiceUnavailable || re.ErrorCode != "" {
		t.Errorf("outage: %d %q, want 503 without an OAuth error", re.Response.StatusCode, re.ErrorCode)
	}
	if _, err := oidc.NewProvider(t.Context(), c.p.Issuer()); err == nil {
		t.Error("discovery worked during the outage")
	}
	c.p.SetOutage(false)
	if _, err := c.refresh(t.Context(), tok); err != nil {
		t.Errorf("after the outage: %v", err)
	}
}

// TestExchangeRefused covers the ways a code exchange can fail; each needs a fresh code.
func TestExchangeRefused(t *testing.T) {
	tests := []struct {
		name     string
		change   func(c *client, verifier *string)
		wantCode string
	}{
		{"wrong verifier", func(_ *client, v *string) { *v = oauth2.GenerateVerifier() }, "invalid_grant"},
		{"wrong secret", func(c *client, _ *string) { c.oauth.ClientSecret = "nope" }, "invalid_client"},
		{"other redirect address", func(c *client, _ *string) { c.oauth.RedirectURL = "http://localhost:8080/other" }, "invalid_grant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClient(t)
			c.p.SignInAs(adminID)
			verifier := oauth2.GenerateVerifier()
			back := c.authorize(t, c.oauth.AuthCodeURL("s", oauth2.S256ChallengeOption(verifier)))
			tt.change(c, &verifier)
			_, err := c.oauth.Exchange(t.Context(), back.Query().Get("code"), oauth2.VerifierOption(verifier))
			if re := retrieveError(t, err); re.ErrorCode != tt.wantCode {
				t.Errorf("error %q, want %q", re.ErrorCode, tt.wantCode)
			}
		})
	}
}

func TestCodeUsedOnceAndExpires(t *testing.T) {
	c := newClient(t)
	c.p.SignInAs(adminID)
	verifier := oauth2.GenerateVerifier()
	code := c.authorize(t, c.oauth.AuthCodeURL("s", oauth2.S256ChallengeOption(verifier))).Query().Get("code")
	if _, err := c.oauth.Exchange(t.Context(), code, oauth2.VerifierOption(verifier)); err != nil {
		t.Fatal(err)
	}
	_, err := c.oauth.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	if re := retrieveError(t, err); re.ErrorCode != "invalid_grant" {
		t.Errorf("second use: %q", re.ErrorCode)
	}

	code = c.authorize(t, c.oauth.AuthCodeURL("s", oauth2.S256ChallengeOption(verifier))).Query().Get("code")
	c.p.mu.Lock()
	c.p.now = func() time.Time { return time.Now().Add(codeLifetime + time.Second) }
	c.p.mu.Unlock()
	_, err = c.oauth.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	if re := retrieveError(t, err); re.ErrorCode != "invalid_grant" {
		t.Errorf("expired code: %q", re.ErrorCode)
	}
}

func TestAuthorizeRefused(t *testing.T) {
	c := newClient(t)
	c.p.SignInAs(adminID)
	challenge := oauth2.S256ChallengeOption(oauth2.GenerateVerifier())

	// Never redirected to an address the provider doesn't know.
	other := c.oauth
	other.RedirectURL = "https://attacker.example/cb"
	resp, err := c.browser.Get(other.AuthCodeURL("s", challenge))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown redirect address: %d, want 400", resp.StatusCode)
	}

	back := c.authorize(t, c.oauth.AuthCodeURL("s")) // no PKCE
	if back.Query().Get("error") != "invalid_request" || back.Query().Get("state") != "s" {
		t.Errorf("without PKCE: %v", back.Query())
	}

	c.p.SetDeclining(true)
	back = c.authorize(t, c.oauth.AuthCodeURL("s", challenge))
	if back.Query().Get("error") != "access_denied" || back.Query().Get("code") != "" {
		t.Errorf("declined: %v", back.Query())
	}
	c.p.SetDeclining(false)

	c.p.SetDisabled(adminID, true)
	back = c.authorize(t, c.oauth.AuthCodeURL("s", challenge))
	if back.Query().Get("error") != "access_denied" || !strings.HasPrefix(back.Query().Get("error_description"), "AADSTS50057:") {
		t.Errorf("disabled: %v", back.Query())
	}
}

// TestPickPage signs in through the page a developer sees: pick a user, or cancel.
func TestPickPage(t *testing.T) {
	c := newClient(t)
	verifier := oauth2.GenerateVerifier()
	authURL := c.oauth.AuthCodeURL("s", oidc.Nonce("n"), oauth2.S256ChallengeOption(verifier))
	resp, err := c.browser.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(page), "Ada Admin") || !strings.Contains(string(page), "Mira Manager") {
		t.Fatalf("page %d:\n%s", resp.StatusCode, page)
	}

	form := url.Values{}
	for k, v := range c.p.LastAuthorize() {
		form.Set(k, v[0])
	}
	post := func(extra url.Values) url.Values {
		t.Helper()
		f := url.Values{}
		for k, v := range form {
			f[k] = v
		}
		for k, v := range extra {
			f[k] = v
		}
		resp, err := c.browser.PostForm(c.p.Issuer()+"/authorize", f)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		back, _ := url.Parse(resp.Header.Get("Location"))
		return back.Query()
	}

	if q := post(url.Values{"cancel": {"1"}}); q.Get("error") != "access_denied" {
		t.Errorf("cancel: %v", q)
	}
	q := post(url.Values{"user": {managerID}})
	tok, err := c.oauth.Exchange(t.Context(), q.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatalf("exchange after the page: %v", err)
	}
	if got := claimsOf(t, c.verify(t, tok)); got.OID != managerID || got.Nonce != "n" {
		t.Errorf("claims %+v", got)
	}
}

func TestControlPage(t *testing.T) {
	c := newClient(t)
	tok, _ := c.signIn(t, adminID)
	post := func(f url.Values) {
		t.Helper()
		resp, err := c.browser.PostForm(c.p.Issuer()+"/control", f)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("control answered %d", resp.StatusCode)
		}
	}
	post(url.Values{"user": {adminID}, RoleMenuManager: {"on"}})
	next, err := c.refresh(t.Context(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if got := claimsOf(t, c.verify(t, next)); !slices.Equal(got.Roles, []string{RoleMenuManager}) {
		t.Errorf("roles after the control page: %v", got.Roles)
	}
	post(url.Values{"outage": {"on"}})
	if _, err := c.refresh(t.Context(), next); err == nil {
		t.Error("refresh worked with the outage switched on")
	}

	resp, err := c.browser.Get(c.p.Issuer() + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "Ada Admin") || !strings.Contains(string(page), "<b>on</b>") {
		t.Errorf("control page doesn't show the users and the outage:\n%s", page)
	}
}

func TestIssuerWithPath(t *testing.T) {
	p, err := New(Config{Issuer: "http://127.0.0.1:1/tenant/v2.0", ClientID: "c", ClientSecret: "s", RedirectURIs: []string{redirectURI}})
	if err != nil {
		t.Fatal(err)
	}
	if p.prefix != "/tenant/v2.0" {
		t.Errorf("prefix %q", p.prefix)
	}
	for _, bad := range []Config{
		{Issuer: "localhost:8081", ClientID: "c", ClientSecret: "s", RedirectURIs: []string{redirectURI}},
		{Issuer: "http://localhost:8081", ClientSecret: "s", RedirectURIs: []string{redirectURI}},
	} {
		if _, err := New(bad); err == nil {
			t.Errorf("New(%+v) accepted", bad)
		}
	}
}

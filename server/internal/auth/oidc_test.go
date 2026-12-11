package auth

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/miloradowicz/online-tv-menu/server/internal/fakeidp"
)

const (
	redirect = "http://localhost:8080/api/sign-in/callback"
	userID   = "00000000-0000-4000-8000-00000000b001"
)

// noRedirects is a client that hands redirects back instead of following them.
var noRedirects = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// newProvider starts a fake provider with one user, signed in without its page, and returns it with
// a client for it.
func newProvider(t *testing.T) (*fakeidp.Provider, *Provider) {
	t.Helper()
	idp := fakeidp.Start(t, fakeidp.Config{RedirectURIs: []string{redirect}})
	idp.AddUser(fakeidp.User{ID: userID, Name: "Test User", Roles: []string{fakeidp.RoleAdmin}})
	idp.SignInAs(userID)
	return idp, NewProvider(ProviderConfig{
		Issuer: idp.Issuer(), ClientID: fakeidp.TestClientID, ClientSecret: fakeidp.TestClientSecret, RedirectURL: redirect,
	}, &http.Client{Timeout: 5 * time.Second}, time.Now)
}

// authorize follows the sign-in at the provider and returns the code it sends back.
func authorize(t *testing.T, p *Provider, state, nonce, verifier string) string {
	t.Helper()
	addr, err := p.AuthURL(t.Context(), state, nonce, verifier)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := noRedirects.Get(addr)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || back.Query().Get("code") == "" {
		t.Fatalf("the provider answered %d to %s, want a redirect with a code", resp.StatusCode, resp.Header.Get("Location"))
	}
	if back.Query().Get("state") != state {
		t.Fatalf("state %q came back, want %q", back.Query().Get("state"), state)
	}
	return back.Query().Get("code")
}

func TestSignIn(t *testing.T) {
	idp, p := newProvider(t)
	verifier := oauth2.GenerateVerifier()
	code := authorize(t, p, "the-state", "the-nonce", verifier)

	q := idp.LastAuthorize()
	for k, want := range map[string]string{
		"prompt": "select_account", "code_challenge_method": "S256", "nonce": "the-nonce",
		"redirect_uri": redirect, "response_type": "code", "client_id": fakeidp.TestClientID,
	} {
		if q.Get(k) != want {
			t.Errorf("authorization request: %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if scope := strings.Fields(q.Get("scope")); !slices.Contains(scope, "openid") || !slices.Contains(scope, "profile") || !slices.Contains(scope, "offline_access") {
		t.Errorf("scope %q, want openid, profile and offline_access", q.Get("scope"))
	}

	id, err := p.Exchange(t.Context(), code, verifier, "the-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if id.UserID.String() != userID || id.Name != "Test User" || !slices.Equal(id.Roles, []string{"Admin"}) || id.RefreshToken == "" {
		t.Errorf("Exchange = %+v, want the user, their roles and a refresh token", id)
	}
}

func TestExchangeRefused(t *testing.T) {
	t.Run("another nonce", func(t *testing.T) {
		_, p := newProvider(t)
		verifier := oauth2.GenerateVerifier()
		code := authorize(t, p, "s", "the-nonce", verifier)
		_, err := p.Exchange(t.Context(), code, verifier, "another-nonce")
		if err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "nonce") {
			t.Errorf("Exchange = %v, want a refusal for the nonce", err)
		}
	})
	t.Run("another verifier", func(t *testing.T) {
		_, p := newProvider(t)
		code := authorize(t, p, "s", "n", oauth2.GenerateVerifier())
		_, err := p.Exchange(t.Context(), code, oauth2.GenerateVerifier(), "n")
		if err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "invalid_grant") {
			t.Errorf("Exchange = %v, want invalid_grant, not unavailable", err)
		}
	})
	t.Run("a code used twice", func(t *testing.T) {
		_, p := newProvider(t)
		verifier := oauth2.GenerateVerifier()
		code := authorize(t, p, "s", "n", verifier)
		if _, err := p.Exchange(t.Context(), code, verifier, "n"); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Exchange(t.Context(), code, verifier, "n"); err == nil || errors.Is(err, ErrUnavailable) {
			t.Errorf("second Exchange = %v, want a refusal", err)
		}
	})
	t.Run("a wrong client secret", func(t *testing.T) {
		idp, _ := newProvider(t)
		p := NewProvider(ProviderConfig{
			Issuer: idp.Issuer(), ClientID: fakeidp.TestClientID, ClientSecret: "wrong", RedirectURL: redirect,
		}, http.DefaultClient, time.Now)
		verifier := oauth2.GenerateVerifier()
		code := authorize(t, p, "s", "n", verifier)
		if _, err := p.Exchange(t.Context(), code, verifier, "n"); err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "invalid_client") {
			t.Errorf("Exchange = %v, want invalid_client", err)
		}
	})
	t.Run("an expired ID token", func(t *testing.T) {
		idp, _ := newProvider(t)
		later := func() time.Time { return time.Now().Add(2 * time.Hour) } // the token lasts an hour
		p := NewProvider(ProviderConfig{
			Issuer: idp.Issuer(), ClientID: fakeidp.TestClientID, ClientSecret: fakeidp.TestClientSecret, RedirectURL: redirect,
		}, http.DefaultClient, later)
		verifier := oauth2.GenerateVerifier()
		code := authorize(t, p, "s", "n", verifier)
		if _, err := p.Exchange(t.Context(), code, verifier, "n"); err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "expired") {
			t.Errorf("Exchange = %v, want an expired token", err)
		}
	})
}

// signIn signs the provider's user in and returns the refresh token.
func signIn(t *testing.T, p *Provider) string {
	t.Helper()
	verifier := oauth2.GenerateVerifier()
	id, err := p.Exchange(t.Context(), authorize(t, p, "s", "n", verifier), verifier, "n")
	if err != nil {
		t.Fatal(err)
	}
	return id.RefreshToken
}

// TestRefresh checks the hourly refresh (SPEC §4.3): the roles and name as they are now, and a
// rotated refresh token.
func TestRefresh(t *testing.T) {
	idp, p := newProvider(t)
	user := uuid.MustParse(userID)
	first := signIn(t, p)

	idp.SetRoles(userID, fakeidp.RoleMenuManager)
	id, err := p.Refresh(t.Context(), first, user)
	if err != nil {
		t.Fatal(err)
	}
	if id.UserID != user || id.Name != "Test User" || !slices.Equal(id.Roles, []string{"MenuManager"}) {
		t.Errorf("Refresh = %+v, want the user with the role changed", id)
	}
	if id.RefreshToken == "" || id.RefreshToken == first {
		t.Error("Refresh didn't hand back the rotated refresh token")
	}

	idp.SetRoles(userID)
	if id, err = p.Refresh(t.Context(), id.RefreshToken, user); err != nil || len(id.Roles) != 0 {
		t.Errorf("Refresh after both groups were left = %+v, %v; want no roles", id, err)
	}
}

func TestRefreshRefused(t *testing.T) {
	user := uuid.MustParse(userID)
	t.Run("a disabled account", func(t *testing.T) {
		idp, p := newProvider(t)
		token := signIn(t, p)
		idp.SetDisabled(userID, true)
		if _, err := p.Refresh(t.Context(), token, user); err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "AADSTS50057") {
			t.Errorf("Refresh = %v, want invalid_grant AADSTS50057, not unavailable", err)
		}
	})
	t.Run("an unknown token", func(t *testing.T) {
		_, p := newProvider(t)
		if _, err := p.Refresh(t.Context(), "no-such-token", user); err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "invalid_grant") {
			t.Errorf("Refresh = %v, want invalid_grant", err)
		}
	})
	t.Run("another user", func(t *testing.T) {
		_, p := newProvider(t)
		token := signIn(t, p)
		if _, err := p.Refresh(t.Context(), token, uuid.New()); err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "another user") {
			t.Errorf("Refresh = %v, want a refusal for another user", err)
		}
	})
	t.Run("an expired ID token", func(t *testing.T) {
		_, p := newProvider(t)
		token := signIn(t, p)
		later := NewProvider(p.cfg, http.DefaultClient, func() time.Time { return time.Now().Add(2 * time.Hour) })
		if _, err := later.Refresh(t.Context(), token, user); err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "expired") {
			t.Errorf("Refresh = %v, want an expired token", err)
		}
	})
	t.Run("an outage", func(t *testing.T) {
		idp, p := newProvider(t)
		token := signIn(t, p)
		idp.SetOutage(true)
		if _, err := p.Refresh(t.Context(), token, user); !errors.Is(err, ErrUnavailable) {
			t.Errorf("Refresh during an outage = %v, want ErrUnavailable", err)
		}
		idp.SetOutage(false)
		if _, err := p.Refresh(t.Context(), token, user); err != nil {
			t.Errorf("Refresh after the outage = %v; the token must still work", err)
		}
	})
	t.Run("no discovery", func(t *testing.T) {
		gone := NewProvider(ProviderConfig{Issuer: "http://127.0.0.1:1", ClientID: "c", RedirectURL: redirect}, http.DefaultClient, time.Now)
		if _, err := gone.Refresh(t.Context(), "t", user); !errors.Is(err, ErrUnavailable) {
			t.Errorf("Refresh with nothing listening = %v, want ErrUnavailable", err)
		}
	})
}

// TestUnavailable checks that a provider that can't be reached is told apart from one that refuses,
// and that the discovery is tried again once it can be reached.
func TestUnavailable(t *testing.T) {
	idp, p := newProvider(t)

	idp.SetOutage(true)
	if _, err := p.AuthURL(t.Context(), "s", "n", "v"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("AuthURL during an outage = %v, want ErrUnavailable", err)
	}
	idp.SetOutage(false)
	verifier := oauth2.GenerateVerifier()
	code := authorize(t, p, "s", "n", verifier) // the discovery succeeds now

	idp.SetOutage(true)
	if _, err := p.Exchange(t.Context(), code, verifier, "n"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Exchange during an outage (503) = %v, want ErrUnavailable", err)
	}

	gone := NewProvider(ProviderConfig{Issuer: "http://127.0.0.1:1", ClientID: "c", RedirectURL: redirect}, http.DefaultClient, time.Now)
	if _, err := gone.AuthURL(t.Context(), "s", "n", "v"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("AuthURL with nothing listening = %v, want ErrUnavailable", err)
	}
}

// TestClassify checks which token endpoint answers count as unreachable (SPEC §4.3).
func TestClassify(t *testing.T) {
	for status, unavailable := range map[int]bool{
		400: false, 401: false, 403: false, 404: false, 429: true, 500: true, 502: true, 503: true, 504: true,
	} {
		err := classify("x", &oauth2.RetrieveError{Response: &http.Response{StatusCode: status}})
		if errors.Is(err, ErrUnavailable) != unavailable {
			t.Errorf("status %d: unavailable = %v, want %v", status, !unavailable, unavailable)
		}
	}
	if err := classify("x", errors.New("dial tcp: connection refused")); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no answer = %v, want ErrUnavailable", err)
	}
}

// TestIssuerMismatch checks that a provider naming another issuer than configured isn't used.
func TestIssuerMismatch(t *testing.T) {
	idp, _ := newProvider(t)
	p := NewProvider(ProviderConfig{Issuer: idp.Issuer() + "/", ClientID: "c", RedirectURL: redirect}, http.DefaultClient, time.Now)
	if _, err := p.AuthURL(t.Context(), "s", "n", "v"); err == nil {
		t.Error("AuthURL accepted a provider naming another issuer")
	}
}

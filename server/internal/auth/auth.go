// Package auth holds the parts of the sign-in and the sessions (SPEC §4.3) that need neither the
// database nor the routes: random tokens and the hashes the database keeps of them, the cookies, the
// return-page check, the roles, the refresh tokens' encryption and the OpenID provider's client.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"time"
)

// The cookies (SPEC §4.3). The __Host- prefix makes the browser refuse them unless they are Secure,
// have Path=/ and no Domain, so no other site under the same domain can set or read them.
const (
	SessionCookie = "__Host-otm-session"
	SignInCookie  = "__Host-otm-sign-in" // binds a sign-in attempt to the browser that started it
)

// Lifetimes (SPEC §4.3).
const (
	SessionLifetime = 7 * 24 * time.Hour // fixed: no inactivity sign-out, no extension
	AttemptLifetime = 10 * time.Minute
	RefreshInterval = time.Hour       // the next refresh after a successful one
	RefreshRetry    = 5 * time.Minute // the next one after Microsoft couldn't be reached
)

// NewToken returns a new random 256-bit token, as text fit for a cookie, and its SHA-256, which is
// all the database keeps of it.
func NewToken() (value string, hash []byte) {
	b := make([]byte, 32)
	rand.Read(b) // never fails
	value = base64.RawURLEncoding.EncodeToString(b)
	return value, Hash(value)
}

// Hash returns the SHA-256 of a cookie's value, under which the database finds it.
func Hash(value string) []byte {
	h := sha256.Sum256([]byte(value))
	return h[:]
}

// NewCSRFToken returns a session's random 128-bit CSRF token (SPEC §4.4).
func NewCSRFToken() string { return rand.Text() }

// Cookie returns a cookie as every cookie of ours is: Secure, HttpOnly, SameSite=Lax, Path=/ (SPEC
// §4.3), kept for lifetime.
func Cookie(name, value string, lifetime time.Duration) *http.Cookie {
	maxAge := int(lifetime / time.Second)
	if maxAge <= 0 {
		maxAge = -1
	}
	return &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
}

// ClearCookie returns the cookie that makes the browser delete the named one.
func ClearCookie(name string) *http.Cookie {
	return &http.Cookie{
		Name: name, Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
}

// DefaultReturnTo is where a sign-in lands without a valid return page: the Dashboard.
const DefaultReturnTo = "/"

// maxReturnTo is the longest return page kept, as api/admin.yaml limits it.
const maxReturnTo = 2000

// ReturnTo returns the page to land on after the sign-in: s when it is a path on our own site,
// otherwise the Dashboard, so the sign-in can't be used to send someone elsewhere (an open redirect;
// SPEC §4.3). A path starts with one "/" followed by neither "/" nor "\": browsers read "//host" and
// "/\host" as another site. Control characters are refused too, since browsers drop tabs and line
// breaks from addresses ("/\t/host" becomes "//host").
func ReturnTo(s string) string {
	if len(s) == 0 || len(s) > maxReturnTo || s[0] != '/' || (len(s) > 1 && (s[1] == '/' || s[1] == '\\')) {
		return DefaultReturnTo
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return DefaultReturnTo
		}
	}
	return s
}

// The roles a session holds (SPEC §4.1), as the database and the admin API name them.
const (
	RoleManager = "manager"
	RoleAdmin   = "admin"
)

// The Entra app roles (SPEC §4.1), as the roles claim names them.
const (
	EntraRoleMenuManager = "MenuManager"
	EntraRoleAdmin       = "Admin"
)

// RoleFromClaim returns the session's role for the roles claim: Admin wins over Menu manager; nil
// for a user in neither group, who sees the Not authorized page (SPEC §4.1). Other app roles are
// ignored.
func RoleFromClaim(roles []string) *string {
	var role string
	for _, r := range roles {
		switch r {
		case EntraRoleAdmin:
			role = RoleAdmin
		case EntraRoleMenuManager:
			if role == "" {
				role = RoleManager
			}
		}
	}
	if role == "" {
		return nil
	}
	return &role
}

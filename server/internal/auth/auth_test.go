package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewToken(t *testing.T) {
	v1, h1 := NewToken()
	v2, _ := NewToken()
	if v1 == v2 {
		t.Error("two tokens are the same")
	}
	raw, err := base64.RawURLEncoding.DecodeString(v1)
	if err != nil || len(raw) != 32 {
		t.Errorf("token %q: %d bytes (%v), want 32 bytes of base64url", v1, len(raw), err)
	}
	if want := sha256.Sum256([]byte(v1)); !bytes.Equal(h1, want[:]) || !bytes.Equal(Hash(v1), h1) {
		t.Errorf("hash %x, want the SHA-256 of the cookie's value", h1)
	}
	if a, b := NewCSRFToken(), NewCSRFToken(); a == b || len(a) < 26 {
		t.Errorf("CSRF tokens %q, %q: want two different 128-bit tokens", a, b)
	}
}

func TestCookies(t *testing.T) {
	c := Cookie(SessionCookie, "v", SessionLifetime)
	if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie %v: want Secure, HttpOnly, SameSite=Lax, Path=/, no Domain (SPEC §4.3)", c)
	}
	if week := int(SessionLifetime.Seconds()); c.MaxAge != week {
		t.Errorf("MaxAge %d, want %d", c.MaxAge, week)
	}
	if err := c.Valid(); err != nil {
		t.Error(err)
	}
	gone := ClearCookie(SignInCookie)
	if gone.MaxAge >= 0 || gone.Value != "" || !gone.Secure || gone.Path != "/" {
		t.Errorf("clearing cookie %v: want MaxAge<0, empty, Secure, Path=/", gone)
	}
	if got := Cookie(SignInCookie, "v", -time.Second); got.MaxAge >= 0 {
		t.Errorf("an expired cookie has MaxAge %d, want it deleted", got.MaxAge)
	}
}

func TestReturnTo(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "/",
		"/":                             "/",
		"/franchises":                   "/franchises",
		"/tvs/1?tab=history#top":        "/tvs/1?tab=history#top",
		"/a//b":                         "/a//b",
		"//evil.example":                "/",
		"/\\evil.example":               "/",
		"/\t/evil.example":              "/",
		"/x\ny":                         "/",
		"/x\x7f":                        "/",
		"https://evil.example":          "/",
		"evil.example":                  "/",
		"javascript:alert(1)":           "/",
		"/" + strings.Repeat("a", 1999): "/" + strings.Repeat("a", 1999),
		"/" + strings.Repeat("a", 2000): "/",
		"\\\\evil.example":              "/",
	} {
		if got := ReturnTo(in); got != want {
			t.Errorf("ReturnTo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRoleFromClaim(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tt := range []struct {
		roles []string
		want  *string
	}{
		{nil, nil},
		{[]string{}, nil},
		{[]string{"Reader"}, nil},
		{[]string{"menumanager"}, nil}, // the claim's values are case-sensitive
		{[]string{"MenuManager"}, str(RoleManager)},
		{[]string{"Admin"}, str(RoleAdmin)},
		{[]string{"MenuManager", "Admin"}, str(RoleAdmin)}, // Admin wins (SPEC §4.1)
		{[]string{"Admin", "MenuManager"}, str(RoleAdmin)},
		{[]string{"Reader", "MenuManager"}, str(RoleManager)},
	} {
		got := RoleFromClaim(tt.roles)
		if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
			t.Errorf("RoleFromClaim(%q) = %v, want %v", tt.roles, deref(got), deref(tt.want))
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return "<none>"
	}
	return *s
}

func TestSealer(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	s, err := NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	id, other := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())

	sealed := s.Seal("refresh-token", id)
	if bytes.Contains(sealed, []byte("refresh-token")) {
		t.Error("the sealed token holds the plain token")
	}
	if again := s.Seal("refresh-token", id); bytes.Equal(sealed, again) {
		t.Error("sealing twice gives the same bytes: the nonce isn't random")
	}
	if got, err := s.Open(sealed, id); err != nil || got != "refresh-token" {
		t.Errorf("Open = %q, %v; want the token", got, err)
	}
	if _, err := s.Open(sealed, other); err != ErrUnsealable {
		t.Errorf("Open for another session = %v, want ErrUnsealable", err)
	}
	changed := bytes.Clone(sealed)
	changed[len(changed)-1] ^= 1
	if _, err := s.Open(changed, id); err != ErrUnsealable {
		t.Errorf("Open of changed bytes = %v, want ErrUnsealable", err)
	}
	otherKey, _ := NewSealer(bytes.Repeat([]byte{8}, 32))
	if _, err := otherKey.Open(sealed, id); err != ErrUnsealable {
		t.Errorf("Open with another key = %v, want ErrUnsealable", err)
	}
	if _, err := s.Open(nil, id); err != ErrUnsealable {
		t.Errorf("Open of nothing = %v, want ErrUnsealable", err)
	}
	if _, err := NewSealer(key[:16]); err == nil {
		t.Error("NewSealer accepted a 16-byte key, want 32 bytes only")
	}
}

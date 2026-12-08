// P3: Entra sign-in with app roles (IMPLEMENTATION_PLAN.md §3, P3). Proof of concept, not production
// code. One in-memory session at a time; listens on localhost only, so its actions can be driven with
// curl from this machine as well as from the page.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type session struct {
	Name        string    `json:"name"`
	Username    string    `json:"username"`
	ObjectID    string    `json:"oid"`
	Roles       []string  `json:"roles"`
	Role        string    `json:"role"` // Admin, MenuManager or "not authorized" (SPEC §4.1)
	SignedInAt  time.Time `json:"signedInAt"`
	RefreshedAt time.Time `json:"refreshedAt,omitzero"`
	TokenExpiry time.Time `json:"accessTokenExpiry"`
	Ended       string    `json:"ended,omitempty"` // why the session would end, if it would
	LastRefresh string    `json:"lastRefresh,omitempty"`
	Refreshes   int       `json:"refreshes"`

	refreshToken string
}

type pendingLogin struct {
	verifier, nonce string
	at              time.Time
}

type app struct {
	cfg      oauth2.Config
	verifier *oidc.IDTokenVerifier

	mu      sync.Mutex
	cur     *session
	pending map[string]pendingLogin
}

func main() {
	addr := flag.String("addr", "localhost:8090", "listen address (keep it on localhost)")
	envFile := flag.String("env", ".env", "file with TENANT_ID, CLIENT_ID and CLIENT_SECRET")
	flag.Parse()

	env, err := readEnv(*envFile)
	if err != nil {
		log.Fatalf("reading %s: %v (see README.md)", *envFile, err)
	}
	for _, k := range []string{"TENANT_ID", "CLIENT_ID", "CLIENT_SECRET"} {
		if env[k] == "" {
			log.Fatalf("%s is missing in %s", k, *envFile)
		}
	}

	ctx := context.Background()
	issuer := "https://login.microsoftonline.com/" + env["TENANT_ID"] + "/v2.0"
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		log.Fatalf("OIDC discovery for %s: %v", issuer, err)
	}
	a := &app{
		cfg: oauth2.Config{
			ClientID:     env["CLIENT_ID"],
			ClientSecret: env["CLIENT_SECRET"],
			Endpoint:     provider.Endpoint(),
			RedirectURL:  "http://" + *addr + "/callback",
			Scopes:       []string{oidc.ScopeOpenID, "profile", "email", oidc.ScopeOfflineAccess},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: env["CLIENT_ID"]}),
		pending:  map[string]pendingLogin{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.home)
	mux.HandleFunc("GET /login", a.login)
	mux.HandleFunc("GET /callback", a.callback)
	mux.HandleFunc("GET /status", a.status)
	mux.HandleFunc("POST /refresh", a.refresh)
	mux.HandleFunc("POST /signout", a.signout)

	log.Printf("P3 on http://%s (issuer %s, redirect %s)", *addr, issuer, a.cfg.RedirectURL)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	state, nonce, verifier := randomString(), randomString(), oauth2.GenerateVerifier()
	a.mu.Lock()
	for k, p := range a.pending { // forget abandoned sign-ins
		if time.Since(p.at) > 10*time.Minute {
			delete(a.pending, k)
		}
	}
	a.pending[state] = pendingLogin{verifier: verifier, nonce: nonce, at: time.Now()}
	a.mu.Unlock()
	http.Redirect(w, r, a.cfg.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oidc.Nonce(nonce),
		oauth2.SetAuthURLParam("prompt", "select_account"), // lets a test user sign in next to your own account
	), http.StatusFound)
}

func (a *app) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		log.Printf("sign-in refused by Entra: %s: %s", e, q.Get("error_description"))
		http.Error(w, "Entra refused the sign-in: "+e+": "+q.Get("error_description"), http.StatusForbidden)
		return
	}
	a.mu.Lock()
	p, ok := a.pending[q.Get("state")]
	delete(a.pending, q.Get("state"))
	a.mu.Unlock()
	if !ok {
		http.Error(w, "unknown or expired sign-in state; start again at /login", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tok, err := a.cfg.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(p.verifier))
	if err != nil {
		log.Printf("code exchange failed: %v", err)
		http.Error(w, "code exchange failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	s, err := a.sessionFrom(ctx, tok, p.nonce)
	if err != nil {
		log.Printf("ID token rejected: %v", err)
		http.Error(w, "ID token rejected: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.SignedInAt = time.Now()
	a.mu.Lock()
	a.cur = s
	a.mu.Unlock()
	log.Printf("signed in: %s (%s), oid %s, roles %v → %s; refresh token: %t",
		s.Name, s.Username, s.ObjectID, s.Roles, s.Role, s.refreshToken != "")
	http.Redirect(w, r, "/", http.StatusFound)
}

// sessionFrom verifies the ID token in tok (signature, issuer, audience, expiry; the nonce when one is
// expected: refreshed ID tokens carry none) and reads the claims the server needs.
func (a *app) sessionFrom(ctx context.Context, tok *oauth2.Token, nonce string) (*session, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, errors.New("no ID token in the answer")
	}
	idt, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	if nonce != "" && idt.Nonce != nonce {
		return nil, errors.New("nonce mismatch")
	}
	var c struct {
		Name     string   `json:"name"`
		Username string   `json:"preferred_username"`
		OID      string   `json:"oid"`
		Roles    []string `json:"roles"`
	}
	if err := idt.Claims(&c); err != nil {
		return nil, err
	}
	return &session{
		Name: c.Name, Username: c.Username, ObjectID: c.OID,
		Roles: c.Roles, Role: roleOf(c.Roles),
		TokenExpiry: tok.Expiry, refreshToken: tok.RefreshToken,
	}, nil
}

// roleOf applies SPEC §4.1: both groups → Admin; neither → not authorized.
func roleOf(roles []string) string {
	switch {
	case slices.Contains(roles, "Admin"):
		return "Admin"
	case slices.Contains(roles, "MenuManager"):
		return "MenuManager"
	default:
		return "not authorized"
	}
}

// refresh runs the role re-check of SPEC §4.3 now. ?simulate=offline sends it through a connection
// that can't be made, to show that a network failure is told apart from a rejection.
func (a *app) refresh(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	s := a.cur
	rt := ""
	if s != nil {
		rt = s.refreshToken
	}
	a.mu.Unlock()
	if rt == "" {
		http.Error(w, "nobody signed in", http.StatusConflict)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	offline := r.URL.Query().Get("simulate") == "offline"
	if offline {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("simulated: no network")
			},
		}})
	}
	ts := a.cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: rt, Expiry: time.Now().Add(-time.Hour)})
	tok, err := ts.Token()

	var outcome string
	a.mu.Lock()
	s.Refreshes++
	switch kind, detail := classify(err); kind {
	case "ok":
		ns, verr := a.sessionFrom(ctx, tok, "")
		if verr != nil {
			outcome = "REFRESH ANSWERED, ID TOKEN REJECTED: " + verr.Error()
			break
		}
		old := s.Role
		oldRoles := s.Roles
		s.Roles, s.Role, s.TokenExpiry, s.RefreshedAt = ns.Roles, ns.Role, ns.TokenExpiry, time.Now()
		if ns.refreshToken != "" {
			s.refreshToken = ns.refreshToken // Entra rotates refresh tokens
		}
		outcome = fmt.Sprintf("OK: roles %v → %v (%s → %s)", oldRoles, ns.Roles, old, ns.Role)
		if ns.Role == "not authorized" {
			s.Ended = "in neither group any more"
			outcome += "; SESSION WOULD END: in neither group"
		}
	case "rejected":
		s.Ended = "rejected by Microsoft: " + detail
		outcome = "REJECTED, SESSION WOULD END AT ONCE: " + detail
	default:
		outcome = "CAN'T REACH MICROSOFT, SESSION KEPT, RETRY LATER: " + detail
	}
	if offline {
		outcome = "(simulated offline) " + outcome
	}
	s.LastRefresh = time.Now().Format("15:04:05 ") + outcome
	a.mu.Unlock()
	log.Printf("refresh: %s", outcome)
	fmt.Fprintln(w, outcome)
}

// classify sorts a refresh error into the two cases SPEC §4.3 treats differently. A token-endpoint
// answer with an OAuth error (invalid_grant: account disabled or deleted, refresh token revoked) is a
// rejection; no answer, or a 5xx / 429 answer, means Microsoft can't be reached right now.
func classify(err error) (kind, detail string) {
	if err == nil {
		return "ok", ""
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		desc, _, _ := strings.Cut(re.ErrorDescription, "\r\n") // first line holds the AADSTS code
		detail = fmt.Sprintf("HTTP %d, %s: %s", status, re.ErrorCode, desc)
		if status >= 500 || status == http.StatusTooManyRequests || re.ErrorCode == "" {
			return "unreachable", detail
		}
		return "rejected", detail
	}
	return "unreachable", err.Error()
}

func (a *app) signout(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.cur = nil
	a.mu.Unlock()
	log.Print("signed out (local session only)")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) status(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(a.cur)
}

var page = template.Must(template.New("p").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>P3 Entra sign-in</title>
<style>body{font-family:sans-serif;max-width:46em;margin:2em auto}td{padding:2px 12px 2px 0;vertical-align:top}
form{display:inline}button{margin-right:8px}</style></head><body>
<h1>P3: Entra sign-in with app roles</h1>
{{with .}}
<table>
<tr><td>Name</td><td>{{.Name}} ({{.Username}})</td></tr>
<tr><td>Object ID</td><td>{{.ObjectID}}</td></tr>
<tr><td>roles claim</td><td>{{.Roles}}</td></tr>
<tr><td>Role</td><td><b>{{.Role}}</b></td></tr>
<tr><td>Signed in</td><td>{{.SignedInAt.Format "2006-01-02 15:04:05"}}</td></tr>
<tr><td>Access token expires</td><td>{{.TokenExpiry.Format "15:04:05"}}</td></tr>
<tr><td>Refreshes</td><td>{{.Refreshes}}</td></tr>
<tr><td>Last refresh</td><td>{{.LastRefresh}}</td></tr>
{{if .Ended}}<tr><td>Session</td><td><b>would end: {{.Ended}}</b></td></tr>{{end}}
</table>
<p><form method="post" action="/refresh"><button>Refresh now</button></form>
<form method="post" action="/refresh?simulate=offline"><button>Refresh, simulated offline</button></form>
<form method="post" action="/signout"><button>Sign out</button></form></p>
{{else}}
<p>Nobody signed in. <a href="/login">Sign in with Microsoft</a></p>
{{end}}
</body></html>`))

func (a *app) home(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	s := a.cur
	a.mu.Unlock()
	if err := page.Execute(w, s); err != nil {
		log.Print(err)
	}
}

func randomString() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// readEnv reads KEY=value lines; # starts a comment.
func readEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			env[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return env, sc.Err()
}

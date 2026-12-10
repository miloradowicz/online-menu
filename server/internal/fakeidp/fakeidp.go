// Package fakeidp is a fake OpenID Connect provider that stands in for Microsoft Entra (SPEC §4.3,
// plan T2.1): in tests, and behind cmd/fakeidp for signing in locally without Entra.
//
// It speaks the part of Entra the server uses: discovery, the signing keys, the authorization code
// flow with PKCE (S256 only), and the refresh grant. Its ID tokens carry Entra's claims (oid, tid,
// name, roles; roles left out when the user has none), and its errors are Entra's OAuth error answers
// (invalid_grant with an AADSTS code). Tests steer it: who signs in, their roles, a disabled account,
// a declined sign-in, an outage.
//
// It keeps everything in memory and is not secure: it exists for tests and development only.
package fakeidp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html/template"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Lifetimes, as Entra's: an authorization code lasts 10 minutes, an ID token an hour.
const (
	codeLifetime  = 10 * time.Minute
	tokenLifetime = time.Hour
)

// The app roles of SPEC §4.1, as Entra puts them in the roles claim.
const (
	RoleAdmin       = "Admin"
	RoleMenuManager = "MenuManager"
)

// User is an account the provider can sign in.
type User struct {
	ID       string   // the object ID, the oid claim: a UUID
	Name     string   // the display name, the name claim
	Roles    []string // app roles; none leaves the roles claim out, as Entra does
	Disabled bool     // sign-in and refresh are refused with AADSTS50057
}

// Config is the provider's registration of the one client it serves.
type Config struct {
	Issuer       string   // its address, e.g. http://localhost:8081; a path is allowed, as Entra's has one
	TenantID     string   // the tid claim; a fixed UUID when empty
	ClientID     string   // the application (client) ID
	ClientSecret string   // the client credential
	RedirectURIs []string // the registered redirect addresses
}

// Provider is the fake provider: an http.Handler.
type Provider struct {
	cfg     Config
	prefix  string // the issuer's path, under which every endpoint lives
	key     *rsa.PrivateKey
	keyID   string
	handler http.Handler

	mu        sync.Mutex
	now       func() time.Time // tests move time
	users     map[string]*User
	order     []string          // user IDs in the order they were added, for the pages
	codes     map[string]*grant // authorization code -> what it grants
	refresh   map[string]string // refresh token -> user ID; old ones stay valid, as Entra's do
	signInAs  string            // who signs in without the page; "" shows the page
	declining bool              // every sign-in is declined, as if the user cancelled
	outage    bool              // every endpoint but the control page answers 503
	authorize url.Values        // the last authorization request's parameters
}

// grant is what an authorization code was issued for.
type grant struct {
	userID, redirectURI, challenge, nonce string
	expires                               time.Time
}

const defaultTenant = "00000000-0000-4000-8000-000000000001"

// New returns a provider for cfg with a fresh signing key.
func New(cfg Config) (*Provider, error) {
	iss, err := url.Parse(cfg.Issuer)
	if err != nil || (iss.Scheme != "http" && iss.Scheme != "https") || iss.Host == "" {
		return nil, fmt.Errorf("issuer %q isn't an http(s) address", cfg.Issuer)
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" || len(cfg.RedirectURIs) == 0 {
		return nil, errors.New("client ID, client secret and a redirect address are required")
	}
	if cfg.TenantID == "" {
		cfg.TenantID = defaultTenant
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	p := &Provider{
		cfg:     cfg,
		prefix:  strings.TrimSuffix(iss.Path, "/"),
		key:     key,
		keyID:   rand.Text(),
		now:     time.Now,
		users:   map[string]*User{},
		codes:   map[string]*grant{},
		refresh: map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+p.prefix+"/.well-known/openid-configuration", p.available(p.discovery))
	mux.HandleFunc("GET "+p.prefix+"/keys", p.available(p.keys))
	mux.HandleFunc("GET "+p.prefix+"/authorize", p.available(p.authorizeStart))
	mux.HandleFunc("POST "+p.prefix+"/authorize", p.available(p.authorizeDecide))
	mux.HandleFunc("POST "+p.prefix+"/token", p.available(p.token))
	mux.HandleFunc("GET "+p.prefix+"/{$}", p.controlPage)
	mux.HandleFunc("POST "+p.prefix+"/control", p.control)
	// The pages' forms are for this provider's own pages only.
	p.handler = http.NewCrossOriginProtection().Handler(mux)
	return p, nil
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) { p.handler.ServeHTTP(w, r) }

// Issuer returns the provider's issuer address.
func (p *Provider) Issuer() string { return p.cfg.Issuer }

// AddUser adds an account, or replaces the one with the same ID.
func (p *Provider) AddUser(u User) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.users[u.ID]; !ok {
		p.order = append(p.order, u.ID)
	}
	u.Roles = slices.Clone(u.Roles)
	p.users[u.ID] = &u
}

// SetRoles changes a user's app roles; the next token (a refresh) carries them.
func (p *Provider) SetRoles(userID string, roles ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if u, ok := p.users[userID]; ok {
		u.Roles = slices.Clone(roles)
	}
}

// SetDisabled disables or enables a user's account.
func (p *Provider) SetDisabled(userID string, disabled bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if u, ok := p.users[userID]; ok {
		u.Disabled = disabled
	}
}

// SignInAs makes every sign-in complete at once as this user, without the page; "" brings the page
// back.
func (p *Provider) SignInAs(userID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.signInAs = userID
}

// SetDeclining makes every sign-in end as if the user cancelled (access_denied), while on.
func (p *Provider) SetDeclining(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.declining = on
}

// SetOutage makes every endpoint answer 503, as if Microsoft couldn't be reached, while on.
func (p *Provider) SetOutage(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.outage = on
}

// LastAuthorize returns the parameters of the last authorization request, or nil.
func (p *Provider) LastAuthorize() url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.authorize == nil {
		return nil
	}
	return cloneValues(p.authorize)
}

func cloneValues(v url.Values) url.Values {
	c := url.Values{}
	for k, vs := range v {
		c[k] = slices.Clone(vs)
	}
	return c
}

// available answers 503 during an outage, and otherwise calls h.
func (p *Provider) available(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		out := p.outage
		p.mu.Unlock()
		if out {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return
		}
		h(w, r)
	}
}

func (p *Provider) endpoint(path string) string { return p.cfg.Issuer + path }

func (p *Provider) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                p.cfg.Issuer,
		"authorization_endpoint":                p.endpoint("/authorize"),
		"token_endpoint":                        p.endpoint("/token"),
		"jwks_uri":                              p.endpoint("/keys"),
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"subject_types_supported":               []string{"pairwise"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"scopes_supported":                      []string{"openid", "profile", "offline_access"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic"},
		"code_challenge_methods_supported":      []string{"S256"},
		"claims_supported":                      []string{"aud", "exp", "iat", "iss", "name", "nbf", "nonce", "oid", "roles", "sub", "tid", "ver"},
	})
}

func (p *Provider) keys(w http.ResponseWriter, _ *http.Request) {
	pub := p.key.PublicKey
	writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": p.keyID,
		"n": b64(pub.N.Bytes()),
		"e": b64(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

// authorizeStart checks an authorization request; then it signs in the chosen user at once, declines,
// or shows the page to pick a user.
func (p *Provider) authorizeStart(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p.mu.Lock()
	p.authorize = cloneValues(q)
	auto, declining := p.signInAs, p.declining
	p.mu.Unlock()

	redirect, ok := p.checkClient(w, q)
	if !ok {
		return
	}
	if problem := checkRequest(q); problem != "" {
		redirectError(w, r, redirect, q.Get("state"), "invalid_request", problem)
		return
	}
	switch {
	case declining:
		redirectError(w, r, redirect, q.Get("state"), "access_denied", "AADSTS65004: User declined to consent to access the app.")
	case auto != "":
		p.signIn(w, r, q, auto)
	default:
		p.render(w, pickPage, map[string]any{"Params": q, "Users": p.userList(), "Action": p.prefix + "/authorize"})
	}
}

// authorizeDecide takes the page's answer: a user, or cancel.
func (p *Provider) authorizeDecide(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	q := url.Values{}
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "scope", "state", "nonce", "code_challenge", "code_challenge_method"} {
		if v := r.PostForm.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	redirect, ok := p.checkClient(w, q)
	if !ok {
		return
	}
	if problem := checkRequest(q); problem != "" {
		redirectError(w, r, redirect, q.Get("state"), "invalid_request", problem)
		return
	}
	if r.PostForm.Has("cancel") {
		redirectError(w, r, redirect, q.Get("state"), "access_denied", "AADSTS65004: User declined to consent to access the app.")
		return
	}
	p.signIn(w, r, q, r.PostForm.Get("user"))
}

// checkClient checks the client and its redirect address. As a real provider does, it never
// redirects to an address it doesn't know: it answers 400 instead.
func (p *Provider) checkClient(w http.ResponseWriter, q url.Values) (string, bool) {
	redirect := q.Get("redirect_uri")
	if q.Get("client_id") != p.cfg.ClientID {
		http.Error(w, "AADSTS700016: unknown application", http.StatusBadRequest)
		return "", false
	}
	if !slices.Contains(p.cfg.RedirectURIs, redirect) {
		http.Error(w, "AADSTS50011: the redirect URI doesn't match the registered ones", http.StatusBadRequest)
		return "", false
	}
	return redirect, true
}

// checkRequest returns what is wrong with an authorization request, or "".
func checkRequest(q url.Values) string {
	switch {
	case q.Get("response_type") != "code":
		return "AADSTS70005: response_type must be code"
	case !slices.Contains(strings.Fields(q.Get("scope")), "openid"):
		return "AADSTS900144: scope must include openid"
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		return "AADSTS9002325: PKCE with code_challenge_method S256 is required"
	}
	return ""
}

// signIn issues a code for userID and sends the browser back to the client.
func (p *Provider) signIn(w http.ResponseWriter, r *http.Request, q url.Values, userID string) {
	redirect, state := q.Get("redirect_uri"), q.Get("state")
	p.mu.Lock()
	u, ok := p.users[userID]
	disabled := ok && u.Disabled
	p.mu.Unlock()
	switch {
	case !ok:
		redirectError(w, r, redirect, state, "access_denied", "AADSTS50034: The user account doesn't exist.")
		return
	case disabled:
		redirectError(w, r, redirect, state, "access_denied", "AADSTS50057: The user account is disabled.")
		return
	}

	code := rand.Text() + rand.Text()
	p.mu.Lock()
	p.codes[code] = &grant{
		userID: userID, redirectURI: redirect, challenge: q.Get("code_challenge"), nonce: q.Get("nonce"),
		expires: p.now().Add(codeLifetime),
	}
	p.mu.Unlock()
	back := url.Values{"code": {code}}
	if state != "" {
		back.Set("state", state)
	}
	http.Redirect(w, r, withQuery(redirect, back), http.StatusFound)
}

// token is the token endpoint: the authorization code grant (with PKCE) and the refresh grant.
func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", 900144, "The request body must be a form.")
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != p.cfg.ClientID || subtle.ConstantTimeCompare([]byte(secret), []byte(p.cfg.ClientSecret)) != 1 {
		oauthError(w, http.StatusUnauthorized, "invalid_client", 7000215, "Invalid client secret provided.")
		return
	}

	var userID, nonce string
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		p.mu.Lock()
		g, ok := p.codes[r.PostForm.Get("code")]
		delete(p.codes, r.PostForm.Get("code")) // a code is used once, whatever happens
		now := p.now()
		p.mu.Unlock()
		switch {
		case !ok || now.After(g.expires):
			oauthError(w, http.StatusBadRequest, "invalid_grant", 70008, "The provided authorization code or refresh token has expired or was already used.")
			return
		case r.PostForm.Get("redirect_uri") != g.redirectURI:
			oauthError(w, http.StatusBadRequest, "invalid_grant", 50148, "The redirect_uri doesn't match the one of the authorization request.")
			return
		case s256(r.PostForm.Get("code_verifier")) != g.challenge:
			oauthError(w, http.StatusBadRequest, "invalid_grant", 501481, "The Code_Verifier does not match the code_challenge supplied in the authorization request.")
			return
		}
		userID, nonce = g.userID, g.nonce
	case "refresh_token":
		p.mu.Lock()
		uid, ok := p.refresh[r.PostForm.Get("refresh_token")]
		p.mu.Unlock()
		if !ok {
			oauthError(w, http.StatusBadRequest, "invalid_grant", 9002313, "Invalid request. The refresh token is malformed or not valid.")
			return
		}
		userID = uid
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", 70003, "The app requested an unsupported grant type.")
		return
	}

	p.mu.Lock()
	u, ok := p.users[userID]
	var user User
	if ok {
		user = *u
		user.Roles = slices.Clone(u.Roles)
	}
	p.mu.Unlock()
	switch {
	case !ok:
		oauthError(w, http.StatusBadRequest, "invalid_grant", 50034, "The user account doesn't exist in the directory.")
		return
	case user.Disabled:
		oauthError(w, http.StatusBadRequest, "invalid_grant", 50057, "The user account is disabled.")
		return
	}

	idToken, err := p.idToken(user, nonce)
	if err != nil {
		http.Error(w, "signing failed", http.StatusInternalServerError)
		return
	}
	refresh := rand.Text() + rand.Text()
	p.mu.Lock()
	p.refresh[refresh] = userID
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"token_type":    "Bearer",
		"scope":         "openid profile offline_access",
		"expires_in":    int(tokenLifetime / time.Second),
		"access_token":  rand.Text(), // the server calls no API with it
		"refresh_token": refresh,
		"id_token":      idToken,
	})
}

// idToken signs an ID token for u with Entra's v2.0 claims.
func (p *Provider) idToken(u User, nonce string) (string, error) {
	p.mu.Lock()
	now := p.now()
	p.mu.Unlock()
	claims := map[string]any{
		"ver":  "2.0",
		"iss":  p.cfg.Issuer,
		"aud":  p.cfg.ClientID,
		"sub":  b64(sha256Sum(p.cfg.ClientID + "/" + u.ID))[:43], // pairwise, as Entra's
		"oid":  u.ID,
		"tid":  p.cfg.TenantID,
		"name": u.Name,
		"iat":  now.Unix(),
		"nbf":  now.Unix(),
		"exp":  now.Add(tokenLifetime).Unix(),
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	if len(u.Roles) > 0 {
		claims["roles"] = u.Roles
	}
	header, err := json.Marshal(map[string]string{"alg": "RS256", "kid": p.keyID, "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signing := b64(header) + "." + b64(payload)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(nil, p.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}

// controlPage lets a developer change users and the outage switch.
func (p *Provider) controlPage(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	outage := p.outage
	p.mu.Unlock()
	p.render(w, controlPage, map[string]any{
		"Users": p.userList(), "Outage": outage, "Action": p.prefix + "/control", "Issuer": p.cfg.Issuer,
	})
}

// control takes the control page's form: one user's roles and state, or the outage switch.
func (p *Provider) control(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if r.PostForm.Has("outage") {
		p.SetOutage(r.PostForm.Get("outage") == "on")
	} else {
		id := r.PostForm.Get("user")
		var roles []string
		for _, role := range []string{RoleAdmin, RoleMenuManager} {
			if r.PostForm.Has(role) {
				roles = append(roles, role)
			}
		}
		p.SetRoles(id, roles...)
		p.SetDisabled(id, r.PostForm.Has("disabled"))
	}
	http.Redirect(w, r, p.prefix+"/", http.StatusSeeOther)
}

// userList returns copies of the users, in the order they were added.
func (p *Provider) userList() []User {
	p.mu.Lock()
	defer p.mu.Unlock()
	list := make([]User, 0, len(p.order))
	for _, id := range p.order {
		u := *p.users[id]
		u.Roles = slices.Clone(u.Roles)
		list = append(list, u)
	}
	return list
}

func (p *Provider) render(w http.ResponseWriter, t *template.Template, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := t.Execute(w, data); err != nil {
		http.Error(w, "page failed", http.StatusInternalServerError)
	}
}

// redirectError sends the browser back to the client with an OAuth error, as Entra does.
func redirectError(w http.ResponseWriter, r *http.Request, redirect, state, code, description string) {
	q := url.Values{"error": {code}, "error_description": {description}}
	if state != "" {
		q.Set("state", state)
	}
	http.Redirect(w, r, withQuery(redirect, q), http.StatusFound)
}

// oauthError answers an OAuth error in Entra's form, with its AADSTS code.
func oauthError(w http.ResponseWriter, status int, code string, aadsts int, description string) {
	writeJSON(w, status, map[string]any{
		"error":             code,
		"error_description": fmt.Sprintf("AADSTS%d: %s", aadsts, description),
		"error_codes":       []int{aadsts},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, v)
}

func withQuery(address string, q url.Values) string {
	sep := "?"
	if strings.Contains(address, "?") {
		sep = "&"
	}
	return address + sep + q.Encode()
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sha256Sum(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// s256 is PKCE's S256 transformation of a verifier.
func s256(verifier string) string { return b64(sha256Sum(verifier)) }

var funcs = template.FuncMap{"has": slices.Contains[[]string, string]}

var pickPage = template.Must(template.New("pick").Funcs(funcs).Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Fake sign-in</title>
<style>body{font:15px system-ui,sans-serif;max-width:36em;margin:3em auto}button{display:block;width:100%;margin:.4em 0;padding:.6em;font:inherit;text-align:left}</style>
</head><body>
<h1>Fake sign-in</h1>
<p>Development stand-in for Microsoft Entra. Pick an account.</p>
<form method="post" action="{{.Action}}">
{{range $k, $v := .Params}}<input type="hidden" name="{{$k}}" value="{{index $v 0}}">
{{end}}{{range .Users}}<button name="user" value="{{.ID}}"{{if .Disabled}} disabled{{end}}><b>{{.Name}}</b> — {{if .Roles}}{{range $i, $r := .Roles}}{{if $i}}, {{end}}{{$r}}{{end}}{{else}}no role{{end}}{{if .Disabled}} (disabled){{end}}</button>
{{end}}<button name="cancel" value="1">Cancel</button>
</form>
</body></html>
`))

var controlPage = template.Must(template.New("control").Funcs(funcs).Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Fake identity provider</title>
<style>body{font:15px system-ui,sans-serif;max-width:48em;margin:3em auto}form.user{margin:.8em 0}label{margin-right:1em}</style>
</head><body>
<h1>Fake identity provider</h1>
<p>Issuer <code>{{.Issuer}}</code>. A change reaches a session at its next refresh.</p>
{{range .Users}}<form class="user" method="post" action="{{$.Action}}"><input type="hidden" name="user" value="{{.ID}}">
<b>{{.Name}}</b> <small>{{.ID}}</small><br>
<label><input type="checkbox" name="Admin"{{if has .Roles "Admin"}} checked{{end}}> Admin</label>
<label><input type="checkbox" name="MenuManager"{{if has .Roles "MenuManager"}} checked{{end}}> MenuManager</label>
<label><input type="checkbox" name="disabled"{{if .Disabled}} checked{{end}}> Disabled</label>
<button>Save</button></form>
{{end}}
<form method="post" action="{{.Action}}"><p>Outage (every endpoint answers 503): <b>{{if .Outage}}on{{else}}off{{end}}</b>
<button name="outage" value="{{if .Outage}}off{{else}}on{{end}}">Turn {{if .Outage}}off{{else}}on{{end}}</button></p></form>
</body></html>
`))

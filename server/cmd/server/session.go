package main

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/miloradowicz/online-tv-menu/server/internal/adminapi"
	"github.com/miloradowicz/online-tv-menu/server/internal/auth"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
)

// callbackPath is the sign-in's redirect address below the GUI's origin, as registered in Entra
// (SPEC §4.3, §13.5).
const callbackPath = "/api/sign-in/callback"

// requestCookies is what the session routes need of the request beyond their parameters: our
// cookies ("" when it brought none), the CSRF header, and the cross-origin check's verdict.
type requestCookies struct {
	session, signIn string
	csrfToken       string // the X-CSRF-Token header
	crossOrigin     error  // non-nil: a page of another site sent it
}

type cookiesKey struct{}

// withCookies hands that to the handlers, which the generated strict server otherwise doesn't pass
// on.
func withCookies(f adminapi.StrictHandlerFunc, _ string) adminapi.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		c := requestCookies{csrfToken: r.Header.Get(csrfHeader), crossOrigin: crossOrigin.Check(r)}
		if k, err := r.Cookie(auth.SessionCookie); err == nil {
			c.session = k.Value
		}
		if k, err := r.Cookie(auth.SignInCookie); err == nil {
			c.signIn = k.Value
		}
		return f(context.WithValue(ctx, cookiesKey{}, c), w, r, request)
	}
}

func cookiesFrom(ctx context.Context) requestCookies {
	c, _ := ctx.Value(cookiesKey{}).(requestCookies)
	return c
}

// answer is an answer that sets or clears cookies, which the generated answers can't: a redirect
// (location) or an error (body).
type answer struct {
	status   int
	location string
	body     *adminapi.Error
	cookies  []*http.Cookie
}

func (a answer) write(w http.ResponseWriter) error {
	for _, c := range a.cookies {
		http.SetCookie(w, c)
	}
	if a.body != nil {
		writeError(w, a.status, *a.body)
		return nil
	}
	if a.location != "" {
		w.Header().Set("Location", a.location)
	}
	w.WriteHeader(a.status)
	return nil
}

func (a answer) VisitSignInResponse(w http.ResponseWriter) error         { return a.write(w) }
func (a answer) VisitSignInCallbackResponse(w http.ResponseWriter) error { return a.write(w) }
func (a answer) VisitSignOutResponse(w http.ResponseWriter) error        { return a.write(w) }
func (a answer) VisitGetSessionResponse(w http.ResponseWriter) error     { return a.write(w) }

// toLogin sends the browser to the login page with the reason the sign-in failed (SPEC §4.3).
func toLogin(code adminapi.SignInError, cookies ...*http.Cookie) answer {
	return answer{status: http.StatusSeeOther, location: "/login?signInError=" + url.QueryEscape(string(code)), cookies: cookies}
}

// SignIn records a sign-in attempt and sends the browser to Microsoft.
func (h *adminHandlers) SignIn(ctx context.Context, req adminapi.SignInRequestObject) (adminapi.SignInResponseObject, error) {
	returnTo := auth.DefaultReturnTo
	if req.Params.ReturnTo != nil {
		returnTo = auth.ReturnTo(*req.Params.ReturnTo)
	}
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	to, err := h.provider.AuthURL(ctx, state, nonce, verifier)
	if err != nil {
		h.log.Warn("sign-in: Microsoft can't be reached", "err", err)
		return toLogin(adminapi.SignInErrorUnavailable), nil
	}

	binding, hash := auth.NewToken()
	now := h.now()
	q := queries.New(h.pool)
	err = q.DeleteExpiredSignInAttempts(ctx, now)
	if err == nil {
		err = q.CreateSignInAttempt(ctx, queries.CreateSignInAttemptParams{
			BindingHash: hash, State: state, Nonce: nonce, PkceVerifier: verifier, ReturnTo: returnTo,
			ExpiresAt: now.Add(auth.AttemptLifetime),
		})
	}
	if err != nil {
		h.log.Warn("sign-in: the database doesn't answer", "err", err)
		return toLogin(adminapi.SignInErrorUnavailable), nil
	}
	return answer{
		status: http.StatusFound, location: to,
		cookies: []*http.Cookie{auth.Cookie(auth.SignInCookie, binding, auth.AttemptLifetime)},
	}, nil
}

// SignInCallback finishes the sign-in: it takes the attempt, exchanges the code, checks the ID token
// and creates the session (SPEC §4.3). Once the attempt is taken, every answer clears its cookie: an
// attempt is used once, whatever happens. A callback that matches no attempt leaves the cookie, which
// may belong to a sign-in started later in another tab.
func (h *adminHandlers) SignInCallback(ctx context.Context, req adminapi.SignInCallbackRequestObject) (adminapi.SignInCallbackResponseObject, error) {
	p := req.Params
	var clearAttempt []*http.Cookie // set once the attempt is taken
	failed := func(code adminapi.SignInError, why string, args ...any) (adminapi.SignInCallbackResponseObject, error) {
		h.log.Warn("sign-in failed: "+why, append([]any{"signInError", code}, args...)...)
		return toLogin(code, clearAttempt...), nil
	}

	c := cookiesFrom(ctx)
	if c.signIn == "" || p.State == nil || *p.State == "" {
		return failed(adminapi.SignInErrorExpired, "no attempt cookie or no state")
	}
	now := h.now()
	q := queries.New(h.pool)
	attempt, err := q.TakeSignInAttempt(ctx, queries.TakeSignInAttemptParams{BindingHash: auth.Hash(c.signIn), State: *p.State})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return failed(adminapi.SignInErrorExpired, "no such attempt: used already, expired, or another tab's")
	case err != nil:
		return failed(adminapi.SignInErrorUnavailable, "the database doesn't answer", "err", err)
	}
	clearAttempt = []*http.Cookie{auth.ClearCookie(auth.SignInCookie)}
	if !now.Before(attempt.ExpiresAt) {
		return failed(adminapi.SignInErrorExpired, "the attempt expired")
	}

	if p.Error != nil && *p.Error != "" {
		code := adminapi.SignInErrorFailed
		if *p.Error == "access_denied" {
			code = adminapi.SignInErrorCancelled
		}
		return failed(code, "Microsoft answered an error", "error", *p.Error, "description", deref(p.ErrorDescription))
	}
	if p.Code == nil || *p.Code == "" {
		return failed(adminapi.SignInErrorFailed, "no code")
	}
	id, err := h.provider.Exchange(ctx, *p.Code, attempt.PkceVerifier, attempt.Nonce)
	if err != nil {
		code := adminapi.SignInErrorFailed
		if errors.Is(err, auth.ErrUnavailable) {
			code = adminapi.SignInErrorUnavailable
		}
		return failed(code, "the code exchange or the ID token failed", "err", err)
	}

	sessionID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	token, hash := auth.NewToken()
	role := auth.RoleFromClaim(id.Roles)
	// The user, with the name this sign-in gave, and their session, together.
	if err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		q := queries.New(tx)
		if err := q.SaveUser(ctx, queries.SaveUserParams{ID: id.UserID, Name: id.Name, SeenAt: now}); err != nil {
			return err
		}
		return q.CreateSession(ctx, queries.CreateSessionParams{
			ID: sessionID, TokenHash: hash, UserID: id.UserID, Role: role,
			CsrfToken: auth.NewCSRFToken(), RefreshToken: h.sealer.Seal(id.RefreshToken, sessionID),
			CreatedAt: now, ExpiresAt: now.Add(auth.SessionLifetime),
			RoleCheckedAt: now, RefreshDueAt: now.Add(auth.RefreshInterval),
		})
	}); err != nil {
		return failed(adminapi.SignInErrorUnavailable, "the database doesn't answer", "err", err)
	}
	// A session this browser still held is replaced, so it doesn't linger with its refresh token.
	if c.session != "" {
		if old, err := q.DeleteSession(ctx, auth.Hash(c.session)); err == nil {
			h.log.Info("session replaced by a new sign-in", "session", old.ID)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			h.log.Warn("sign-in: the replaced session wasn't deleted", "err", err)
		}
	}
	h.log.Info("signed in", "session", sessionID, "user", id.UserID, "role", deref(role))
	return answer{
		status: http.StatusSeeOther, location: attempt.ReturnTo,
		cookies: append(clearAttempt, auth.Cookie(auth.SessionCookie, token, auth.SessionLifetime)),
	}, nil
}

// GetSession answers the signed-in user, their role (left out without one: the Not authorized page)
// and the session's CSRF token (SPEC §4.3). Any session may ask.
func (h *adminHandlers) GetSession(ctx context.Context, _ adminapi.GetSessionRequestObject) (adminapi.GetSessionResponseObject, error) {
	none := answer{
		status: http.StatusUnauthorized, body: &adminapi.Error{Code: adminapi.ErrorCodeSessionNone},
		cookies: []*http.Cookie{auth.ClearCookie(auth.SessionCookie)},
	}
	c := cookiesFrom(ctx)
	if c.session == "" {
		return none, nil
	}
	s, err := queries.New(h.pool).GetSession(ctx, auth.Hash(c.session))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return none, nil
	case err != nil:
		h.log.Warn("session: the database doesn't answer", "err", err)
		return adminapi.GetSession503JSONResponse{Code: adminapi.ErrorCodeUnavailable}, nil
	case !h.now().Before(s.ExpiresAt):
		return none, nil // the refresh job deletes it
	}
	answer := adminapi.GetSession200JSONResponse{
		User: adminapi.EntityRef{ID: s.UserID, Name: s.UserName}, CsrfToken: s.CsrfToken,
	}
	if s.Role != nil {
		role := adminapi.Role(*s.Role)
		answer.Role = &role
	}
	return answer, nil
}

// SignOut ends this app's session, not the Microsoft one (SPEC §4.3), and clears the cookie. Any
// session may, also one without a role; like every DELETE it needs the CSRF token (SPEC §4.4), checked
// after the session.
func (h *adminHandlers) SignOut(ctx context.Context, _ adminapi.SignOutRequestObject) (adminapi.SignOutResponseObject, error) {
	clearSession := auth.ClearCookie(auth.SessionCookie)
	none := answer{
		status: http.StatusUnauthorized, body: &adminapi.Error{Code: adminapi.ErrorCodeSessionNone},
		cookies: []*http.Cookie{clearSession},
	}
	unavailable := func(err error) (adminapi.SignOutResponseObject, error) {
		h.log.Warn("sign-out: the database doesn't answer", "err", err)
		return adminapi.SignOut503JSONResponse{Code: adminapi.ErrorCodeUnavailable}, nil
	}
	c := cookiesFrom(ctx)
	if c.session == "" {
		return none, nil
	}
	q := queries.New(h.pool)
	s, err := q.GetSession(ctx, auth.Hash(c.session))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return none, nil
	case err != nil:
		return unavailable(err)
	case !h.now().Before(s.ExpiresAt):
		if err := q.EndSession(ctx, s.ID); err != nil {
			return unavailable(err)
		}
		return none, nil // it had expired: deleted all the same
	}
	if refused := csrfRefusal(c.crossOrigin, c.csrfToken, s.CsrfToken); refused != nil {
		return *refused, nil // the session stays, and so does its cookie
	}
	if err := q.EndSession(ctx, s.ID); err != nil {
		return unavailable(err)
	}
	h.log.Info("signed out", "session", s.ID)
	return answer{status: http.StatusNoContent, cookies: []*http.Cookie{clearSession}}, nil
}

// deref returns *s, or "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

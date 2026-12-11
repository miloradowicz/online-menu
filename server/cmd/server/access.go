package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/miloradowicz/online-tv-menu/server/internal/adminapi"
	"github.com/miloradowicz/online-tv-menu/server/internal/auth"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
)

// session is the signed-in user a request comes from, for the handlers (the history log's user, SPEC
// §4.1).
type session struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	UserName  string
	Role      string // auth.RoleManager or auth.RoleAdmin; never empty past the access check
	CSRFToken string
}

type sessionKey struct{}

// sessionFrom returns the request's session; false on an operation that needs no role.
func sessionFrom(ctx context.Context) (session, bool) {
	s, ok := ctx.Value(sessionKey{}).(session)
	return s, ok
}

// allows says whether a session's role may call an operation of role op (SPEC §4.2): Admins may call
// everything, menu managers the manager operations. No role may call none of them.
func allows(op adminapi.OperationRole, role string) bool {
	switch op {
	case adminapi.OperationRoleManager:
		return role == auth.RoleManager || role == auth.RoleAdmin
	case adminapi.OperationRoleAdmin:
		return role == auth.RoleAdmin
	}
	return false
}

// access is the server's authorization (SPEC §4.4): a middleware for every operation, given each
// operation's role (adminapi.OperationRoles, generated from api/admin.yaml). An operation of role none
// passes untouched. Every other one needs a session (401 session.none), then [T2.5: the CSRF token],
// then a role that allows it (403 role.notAllowed); its handler finds the session in the context. An
// operation missing from the table is a fault in the server, refused with 500 internal: never let
// through.
func (h *adminHandlers) access(roles map[string]adminapi.OperationRole) adminapi.StrictMiddlewareFunc {
	return func(f adminapi.StrictHandlerFunc, operation string) adminapi.StrictHandlerFunc {
		role, known := roles[operation]
		switch {
		case !known:
			return func(_ context.Context, w http.ResponseWriter, r *http.Request, _ any) (any, error) {
				h.internalError(w, r, fmt.Errorf("operation %s has no role", operation))
				return nil, nil
			}
		case role == adminapi.OperationRoleNone:
			return f
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			s, refused := h.check(ctx, r, role)
			if refused != nil {
				// Written here: the generated answers of the operation can't carry a cookie. The
				// strict server writes nothing more for a nil answer.
				return nil, refused.write(w)
			}
			return f(context.WithValue(ctx, sessionKey{}, s), w, r, request)
		}
	}
}

// check finds the request's session and checks its role against op; it returns the answer that
// refuses the request, or nil.
func (h *adminHandlers) check(ctx context.Context, r *http.Request, op adminapi.OperationRole) (session, *answer) {
	none := &answer{
		status: http.StatusUnauthorized, body: &adminapi.Error{Code: adminapi.ErrorCodeSessionNone},
		cookies: []*http.Cookie{auth.ClearCookie(auth.SessionCookie)},
	}
	c, err := r.Cookie(auth.SessionCookie)
	if err != nil || c.Value == "" {
		return session{}, none
	}
	row, err := queries.New(h.pool).GetSession(ctx, auth.Hash(c.Value))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return session{}, none
	case err != nil:
		h.log.Warn("admin API: the database doesn't answer", "err", err)
		return session{}, &answer{status: http.StatusServiceUnavailable, body: &adminapi.Error{Code: adminapi.ErrorCodeUnavailable}}
	case !h.now().Before(row.ExpiresAt):
		return session{}, none // the refresh job (T2.4) deletes it
	}
	s := session{ID: row.ID, UserID: row.UserID, UserName: row.UserName, Role: deref(row.Role), CSRFToken: row.CsrfToken}
	// T2.5: the CSRF token and the cross-origin check for POST, PUT, PATCH and DELETE go here (SPEC §4.4).
	if !allows(op, s.Role) {
		return session{}, &answer{status: http.StatusForbidden, body: &adminapi.Error{Code: adminapi.ErrorCodeRoleNotAllowed}}
	}
	return s, nil
}

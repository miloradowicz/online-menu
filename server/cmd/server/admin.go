package main

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oapi-codegen/runtime"

	"github.com/miloradowicz/online-tv-menu/server/internal/adminapi"
	"github.com/miloradowicz/online-tv-menu/server/internal/auth"
)

// The admin API's JSON is read strictly (api/admin.yaml, conventions): an unknown, repeated or wrongly
// cased name is refused, as in the configuration file. The generated code decodes and encodes through
// oapi-codegen's runtime, which takes this codec for the whole process.
func init() { runtime.SetJSONCodec(strictJSON{}) }

// strictJSON is encoding/json/v2 with unknown names refused. v2 already refuses repeated names and
// matches names case-sensitively.
type strictJSON struct{}

var strict = json.RejectUnknownMembers(true)

func (strictJSON) Marshal(v any) ([]byte, error)          { return json.Marshal(v) }
func (strictJSON) Unmarshal(data []byte, v any) error     { return json.Unmarshal(data, v, strict) }
func (strictJSON) MarshalWrite(w io.Writer, v any) error  { return json.MarshalWrite(w, v) }
func (strictJSON) UnmarshalRead(r io.Reader, v any) error { return json.UnmarshalRead(r, v, strict) }

// adminHandlers implements the admin API's generated interface.
type adminHandlers struct {
	log      *slog.Logger
	pool     *pgxpool.Pool
	version  string
	provider *auth.Provider   // Entra, or the fake provider in development
	sealer   *auth.Sealer     // encrypts refresh tokens
	now      func() time.Time // the clock; tests move it
}

var _ adminapi.StrictServerInterface = (*adminHandlers)(nil)

// adminHandler returns the admin API's routes on mux, each behind its role's check (access), with
// error answers that are codes, never text (SPEC §11.13).
func adminHandler(h *adminHandlers, mux *http.ServeMux) http.Handler {
	middlewares := []adminapi.StrictMiddlewareFunc{withCookies, h.access(adminapi.OperationRoles)} // the last runs first
	strictHandler := adminapi.NewStrictHandlerWithOptions(h, middlewares, adminapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  badRequest,
		ResponseErrorHandlerFunc: h.internalError,
	})
	return adminapi.HandlerWithOptions(strictHandler, adminapi.StdHTTPServerOptions{
		BaseRouter: mux, ErrorHandlerFunc: badRequest,
	})
}

// GetHealth answers the health endpoint: 200 when the database answers, 503 when it doesn't. The
// server keeps running meanwhile, and the pool reconnects by itself when the database is back.
func (h *adminHandlers) GetHealth(ctx context.Context, _ adminapi.GetHealthRequestObject) (adminapi.GetHealthResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseCheckTimeout)
	defer cancel()
	if err := h.pool.Ping(ctx); err != nil {
		h.log.Warn("health: the database doesn't answer", "err", err)
		return adminapi.GetHealth503JSONResponse{
			Status: adminapi.HealthStatusUnavailable, Version: h.version,
			Failing: []adminapi.HealthFailing{adminapi.HealthFailingDatabase},
		}, nil
	}
	return adminapi.GetHealth200JSONResponse{Status: adminapi.HealthStatusOk, Version: h.version}, nil
}

// writeError writes an error answer.
func writeError(w http.ResponseWriter, status int, e adminapi.Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, e)
}

// badRequest answers a request the generated code couldn't read: 400 request.unknownField with the
// field, or 400 request.malformed. The decoder's message isn't sent: it is text.
func badRequest(w http.ResponseWriter, _ *http.Request, err error) {
	var se *json.SemanticError
	if errors.Is(err, json.ErrUnknownName) && errors.As(err, &se) {
		field := strings.ReplaceAll(strings.TrimPrefix(string(se.JSONPointer), "/"), "/", ".")
		writeError(w, http.StatusBadRequest, adminapi.Error{Code: adminapi.ErrorCodeRequestUnknownField, Params: map[string]any{"field": field}})
		return
	}
	writeError(w, http.StatusBadRequest, adminapi.Error{Code: adminapi.ErrorCodeRequestMalformed})
}

// internalError answers a fault in the server: 500 internal with a request ID, which is logged with
// the fault so an admin can find it. Nothing about the fault is sent.
func (h *adminHandlers) internalError(w http.ResponseWriter, r *http.Request, err error) {
	id := rand.Text()
	h.log.Error("admin API: internal error", "requestId", id, "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, adminapi.Error{Code: adminapi.ErrorCodeInternal, Params: map[string]any{"requestId": id}})
}

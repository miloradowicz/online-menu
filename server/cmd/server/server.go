package main

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
)

// shutdownTimeout bounds the graceful shutdown: Docker kills the container 10 s after its SIGTERM.
const shutdownTimeout = 5 * time.Second

// healthPath is the admin listener's health endpoint. It is outside /api/, which is all Caddy
// forwards, so it can't be reached from outside the host (agreed 2026-12-09).
const healthPath = "/health"

// databaseCheckTimeout bounds the health endpoint's database check.
const databaseCheckTimeout = 2 * time.Second

// server is the running server: its database pool and its two listeners (SPEC §3.5). Admin routes
// don't exist on the TV listener and TV routes don't exist on the admin listener: each has a mux of
// its own.
type server struct {
	log           *slog.Logger
	pool          *pgxpool.Pool
	admin, tv     *http.Server
	adminLn, tvLn net.Listener
}

// start connects to the database, applies the migrations it doesn't have yet, and opens both
// listeners. Nothing is served until serve is called.
func start(ctx context.Context, cfg config.Config, log *slog.Logger) (_ *server, err error) {
	cert, err := pki.LoadListener(cfg.SecretsDir)
	if err != nil {
		return nil, err
	}

	s := &server{log: log}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	if s.pool, err = db.Open(ctx, cfg.DatabaseURL, cfg.DatabasePassword.Reveal()); err != nil {
		return nil, err
	}
	applied, err := db.Migrate(ctx, s.pool, db.Migrations)
	if err != nil {
		return nil, err
	}
	if len(applied) > 0 {
		log.Info("database migrated", "applied", applied)
	}

	errorLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET "+healthPath, s.health(cfg.Version))
	tvMux := http.NewServeMux() // the TV endpoints come with M6 and M7
	s.admin = &http.Server{Handler: adminMux, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog}
	s.tv = &http.Server{
		Handler: tvMux, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
	}
	if s.adminLn, err = net.Listen("tcp", cfg.AdminAddr); err != nil {
		return nil, fmt.Errorf("admin listener: %w", err)
	}
	if s.tvLn, err = net.Listen("tcp", cfg.TVAddr); err != nil {
		return nil, fmt.Errorf("TV listener: %w", err)
	}
	return s, nil
}

// close releases what start opened, for a start that failed halfway.
func (s *server) close() {
	if s.adminLn != nil {
		s.adminLn.Close()
	}
	if s.tvLn != nil {
		s.tvLn.Close()
	}
	if s.pool != nil {
		s.pool.Close()
	}
}

// health is the health endpoint's answer. Status is a code, not text: the admin API never sends
// finished text (SPEC §11.13).
type health struct {
	Status  string   `json:"status"`            // "ok" or "unavailable"
	Version string   `json:"version"`           // the version the server reports
	Failing []string `json:"failing,omitempty"` // what isn't working: "database"
}

// health answers the health endpoint: 200 when the database answers, 503 when it doesn't. The server
// keeps running meanwhile, and the pool reconnects by itself when the database is back.
func (s *server) health(version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h, code := health{Status: "ok", Version: version}, http.StatusOK
		ctx, cancel := context.WithTimeout(r.Context(), databaseCheckTimeout)
		defer cancel()
		if err := s.pool.Ping(ctx); err != nil {
			s.log.Warn("health: the database doesn't answer", "err", err)
			h, code = health{Status: "unavailable", Version: version, Failing: []string{"database"}}, http.StatusServiceUnavailable
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.MarshalWrite(w, h)
	}
}

// serve serves both listeners until ctx is cancelled, then shuts them down gracefully and closes the
// database pool. A listener failing stops the other one too.
func (s *server) serve(ctx context.Context) error {
	errs := make(chan error, 2)
	go func() { errs <- s.admin.Serve(s.adminLn) }()
	go func() { errs <- s.tv.ServeTLS(s.tvLn, "", "") }()

	var failed error
	select {
	case <-ctx.Done():
	case failed = <-errs:
		s.log.Error("a listener failed; the server stops", "err", failed)
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	// Serve returns only when a listener fails, or with http.ErrServerClosed after Shutdown, which isn't
	// read: failed is the only Serve error that counts.
	err := errors.Join(failed, s.admin.Shutdown(shutdownCtx), s.tv.Shutdown(shutdownCtx))
	s.pool.Close()
	return err
}

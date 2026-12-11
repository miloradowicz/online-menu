package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/miloradowicz/online-tv-menu/server/internal/auth"
	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
)

// shutdownTimeout bounds the graceful shutdown: Docker kills the container 10 s after its SIGTERM.
const shutdownTimeout = 5 * time.Second

// healthPath is the admin listener's health endpoint (api/admin.yaml). It is outside /api/, which is
// all Caddy forwards, so it can't be reached from outside the host (agreed 2026-12-09). The health
// check calls it.
const healthPath = "/health"

// databaseCheckTimeout bounds the health endpoint's database check.
const databaseCheckTimeout = 2 * time.Second

// providerTimeout bounds each request to the OpenID provider: a sign-in that waits longer counts it
// as unreachable.
const providerTimeout = 10 * time.Second

// server is the running server: its database pool and its two listeners (SPEC §3.5). Admin routes
// don't exist on the TV listener and TV routes don't exist on the admin listener: each has a mux of
// its own.
type server struct {
	log           *slog.Logger
	pool          *pgxpool.Pool
	admin, tv     *http.Server
	adminLn, tvLn net.Listener
	refresher     *refresher // the sessions' background refresh, run while serving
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

	key, err := config.DecodeTokenKey(cfg.TokenKey)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", config.EnvTokenKeyFile, err)
	}
	sealer, err := auth.NewSealer(key)
	if err != nil {
		return nil, err
	}
	provider := auth.NewProvider(auth.ProviderConfig{
		Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.EntraClientSecret.Reveal(),
		RedirectURL: cfg.GUIOrigin + callbackPath,
	}, &http.Client{Timeout: providerTimeout}, time.Now)
	s.refresher = &refresher{log: log, pool: s.pool, provider: provider, sealer: sealer, now: time.Now}

	errorLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	admin := adminHandler(&adminHandlers{
		log: log, pool: s.pool, version: cfg.Version, provider: provider, sealer: sealer, now: time.Now,
	}, http.NewServeMux())
	tvMux := http.NewServeMux() // the TV endpoints come with M6 and M7
	s.admin = &http.Server{Handler: admin, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog}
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

// serve serves both listeners and runs the refresh job until ctx is cancelled, then shuts them down
// gracefully and closes the database pool. A listener failing stops everything.
func (s *server) serve(ctx context.Context) error {
	errs := make(chan error, 2)
	go func() { errs <- s.admin.Serve(s.adminLn) }()
	go func() { errs <- s.tv.ServeTLS(s.tvLn, "", "") }()
	jobCtx, stopJob := context.WithCancel(ctx)
	jobDone := make(chan struct{})
	go func() {
		defer close(jobDone)
		s.refresher.run(jobCtx)
	}()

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
	stopJob()
	<-jobDone // a refresh under way stops at its next database call or provider request
	s.pool.Close()
	return err
}

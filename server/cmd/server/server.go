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

	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
)

// shutdownTimeout bounds the graceful shutdown: Docker kills the container 10 s after its SIGTERM.
const shutdownTimeout = 5 * time.Second

// healthPath is the admin listener's health endpoint. It is outside /api/, which is all Caddy
// forwards, so it can't be reached from outside the host (agreed 2026-12-09).
const healthPath = "/health"

// server is the running server: its two listeners (SPEC §3.5). Admin routes don't exist on the TV
// listener and TV routes don't exist on the admin listener: each has a mux of its own.
type server struct {
	log           *slog.Logger
	admin, tv     *http.Server
	adminLn, tvLn net.Listener
}

// start opens both listeners. Nothing is served until serve is called.
func start(cfg config.Config, log *slog.Logger) (*server, error) {
	cert, err := pki.LoadListener(cfg.SecretsDir)
	if err != nil {
		return nil, err
	}
	errorLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)

	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET "+healthPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// status is a code, not text: the admin API never sends finished text (SPEC §11.13).
		_ = json.MarshalWrite(w, health{Status: "ok", Version: cfg.Version})
	})
	tvMux := http.NewServeMux() // the TV endpoints come with M6 and M7

	s := &server{
		log: log,
		admin: &http.Server{
			Handler: adminMux, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog,
		},
		tv: &http.Server{
			Handler: tvMux, ReadHeaderTimeout: 10 * time.Second, ErrorLog: errorLog,
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		},
	}
	if s.adminLn, err = net.Listen("tcp", cfg.AdminAddr); err != nil {
		return nil, fmt.Errorf("admin listener: %w", err)
	}
	if s.tvLn, err = net.Listen("tcp", cfg.TVAddr); err != nil {
		s.adminLn.Close()
		return nil, fmt.Errorf("TV listener: %w", err)
	}
	return s, nil
}

// health is the health endpoint's answer.
type health struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// serve serves both listeners until ctx is cancelled, then shuts them down gracefully. A listener
// failing stops the other one too.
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
	return errors.Join(failed, s.admin.Shutdown(shutdownCtx), s.tv.Shutdown(shutdownCtx))
}

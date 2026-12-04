package main

// The TV listener of P1 (SPEC §9.2, §10.1, §10.2): client certificate optional in the handshake,
// required after it except for registration and time; certificates checked against the record by
// fingerprint; SSE with heartbeats carrying the server time.

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	statusActive  = "active"
	statusRevoked = "revoked"
)

type record struct {
	Status string    `json:"status"`
	Code   string    `json:"code"`
	Expiry time.Time `json:"expiry"`
}

// Server is the PoC's TV listener.
type Server struct {
	pki         *PKI
	heartbeat   time.Duration
	signWith    int // TV intermediate that signs new certificates
	now         func() time.Time
	recordsFile string // "" = keep records in memory only

	mu      sync.Mutex
	records map[string]record                   // certificate fingerprint → record
	streams map[string]map[chan string]struct{} // fingerprint → open SSE streams
}

func NewServer(p *PKI) *Server {
	return &Server{
		pki:       p,
		heartbeat: 30 * time.Second,
		signWith:  1,
		now:       time.Now,
		records:   map[string]record{},
		streams:   map[string]map[chan string]struct{}{},
	}
}

// TLSConfig accepts a client certificate if one is given, and then requires it to chain to one of
// the TV intermediates, to be unexpired and to allow client auth. Otherwise the handshake fails.
func (s *Server) TLSConfig(serverCert tls.Certificate) *tls.Config {
	tvInts := x509.NewCertPool()
	for _, ca := range s.pki.TVInts {
		tvInts.AddCert(ca.Cert)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    tvInts,
		MinVersion:   tls.VersionTLS12,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/register", s.handleRegister)
	mux.HandleFunc("GET /v1/time", s.handleTime)
	mux.HandleFunc("GET /v1/state", s.requireCert(s.handleState))
	mux.HandleFunc("GET /v1/events", s.requireCert(s.handleEvents))
	// PoC only, unauthenticated: change records from outside, to test the TV's reactions in P1.2.
	mux.HandleFunc("POST /poc/revoke", s.handlePocRecord(statusRevoked))
	mux.HandleFunc("POST /poc/forget", s.handlePocRecord(""))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Server-Time", s.serverTime())
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) serverTime() string { return s.now().UTC().Format(time.RFC3339Nano) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"code": code})
}

type registerRequest struct {
	CSR             string `json:"csr"`                       // PKCS#10, DER, base64
	ValiditySeconds int64  `json:"validitySeconds,omitempty"` // PoC only: short-lived certificates for expiry tests
}

type registerResponse struct {
	Certificate string `json:"certificate"` // DER, base64
	Code        string `json:"code"`
	Fingerprint string `json:"fingerprint"`
}

// handleRegister signs at once: the PoC has no approval step.
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	csr, err := base64.StdEncoding.DecodeString(req.CSR)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	validity := 180 * 24 * time.Hour
	if req.ValiditySeconds > 0 {
		validity = time.Duration(req.ValiditySeconds) * time.Second
	}
	now := s.now()
	cert, err := s.pki.SignTV(csr, s.signWith, now.Add(-time.Minute), now.Add(validity))
	if err != nil {
		slog.Info("registration refused", "err", err)
		writeError(w, http.StatusBadRequest, "invalid_certificate_request")
		return
	}
	fp := Fingerprint(cert)
	s.setRecord(fp, record{Status: statusActive, Code: cert.Subject.CommonName, Expiry: cert.NotAfter})
	slog.Info("registered", "code", cert.Subject.CommonName, "fingerprint", fp, "expiry", cert.NotAfter)
	writeJSON(w, http.StatusOK, registerResponse{
		Certificate: base64.StdEncoding.EncodeToString(cert.Raw),
		Code:        cert.Subject.CommonName,
		Fingerprint: fp,
	})
}

func (s *Server) handleTime(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"serverTime": s.serverTime()})
}

// requireCert lets a request through only with a certificate on record as active. The handshake has
// already verified any certificate that was presented.
func (s *Server) requireCert(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			writeError(w, http.StatusUnauthorized, "certificate_required")
			return
		}
		fp := Fingerprint(r.TLS.PeerCertificates[0])
		s.mu.Lock()
		rec, ok := s.records[fp]
		s.mu.Unlock()
		switch {
		case !ok:
			writeError(w, http.StatusForbidden, "unknown")
		case rec.Status == statusRevoked:
			writeError(w, http.StatusForbidden, "revoked")
		default:
			next(w, r, fp)
		}
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request, fp string) {
	s.mu.Lock()
	rec := s.records[fp]
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"status": rec.Status, "code": rec.Code, "certificateExpiry": rec.Expiry})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, fp string) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	closed := make(chan string, 1)
	s.mu.Lock()
	if s.streams[fp] == nil {
		s.streams[fp] = map[chan string]struct{}{}
	}
	s.streams[fp][closed] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams[fp], closed)
		s.mu.Unlock()
	}()

	send := func(event string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(w, "event: %s\ndata: {\"serverTime\":%q}\n\n", event, s.serverTime()); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send("heartbeat") {
		return
	}
	ticker := time.NewTicker(s.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case reason := <-closed:
			if reason == statusRevoked {
				send("revoked")
			}
			return
		case <-ticker.C:
			if !send("heartbeat") {
				return
			}
		}
	}
}

// setRecord stores rec (an empty Status deletes the record). A record that stops being active closes
// that certificate's open streams, with a "revoked" event when it was revoked.
func (s *Server) setRecord(fp string, rec record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Status == "" {
		delete(s.records, fp)
	} else {
		s.records[fp] = rec
	}
	if rec.Status != statusActive {
		for ch := range s.streams[fp] {
			ch <- rec.Status
		}
		delete(s.streams, fp)
	}
	s.saveRecordsLocked()
}

// handlePocRecord revokes or forgets every certificate with the given code (?code=ABCD-EFGH).
func (s *Server) handlePocRecord(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		s.mu.Lock()
		var matches []string
		for fp, rec := range s.records {
			if rec.Code == code {
				matches = append(matches, fp)
			}
		}
		s.mu.Unlock()
		if len(matches) == 0 {
			writeError(w, http.StatusNotFound, "no_such_code")
			return
		}
		for _, fp := range matches {
			s.mu.Lock()
			rec := s.records[fp]
			s.mu.Unlock()
			rec.Status = status
			s.setRecord(fp, rec)
			slog.Info("record changed", "code", code, "fingerprint", fp, "status", status)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// --- Records on disk, so a server restart keeps registered TVs (and P1.2 can test reconnects). ---

func (s *Server) saveRecordsLocked() {
	if s.recordsFile == "" {
		return
	}
	data, err := json.MarshalIndent(s.records, "", "  ")
	if err == nil {
		err = os.WriteFile(s.recordsFile, data, 0o600)
	}
	if err != nil {
		slog.Error("saving records", "err", err)
	}
}

func (s *Server) loadRecords() error {
	data, err := os.ReadFile(s.recordsFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.Unmarshal(data, &s.records)
}

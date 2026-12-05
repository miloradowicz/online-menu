package main

// The PoC server's log, written so that a night's run can be read afterwards (P1.3, the 24 h run):
// every connection, request and stream; why a stream ended and how long the TV was away before it
// came back; a warning when a TV doesn't come back; a status line per TV every few minutes; and a
// warning when the server's own address disappears from the network (on 2026-12-05 the PC's Wi-Fi
// didn't come back after the router's nightly reboot, and the old log couldn't show it).

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// A TV without a stream for this long gets a "not back" warning. The app retries at least once a
	// minute (plus up to 50 % jitter), so a TV that can reach the server is back well within this.
	offlineAfter = 2 * time.Minute
	// How often the server checks that its own addresses are still on the machine.
	addressCheck = 10 * time.Second
)

// setupLog writes the log to stdout and appends it to file.
func setupLog(file string) (io.Closer, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(slog.New(newLogHandler(io.MultiWriter(os.Stdout, f))))
	return f, nil
}

// newLogHandler writes key=value lines with the local time to the millisecond.
func newLogHandler(w io.Writer) slog.Handler {
	return slog.NewTextHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				a.Value = slog.StringValue(a.Value.Time().Format("2006-01-02T15:04:05.000"))
			}
			return a
		},
	})
}

// short rounds a duration for the log: to milliseconds under 10 s, to seconds above.
func short(d time.Duration) time.Duration {
	if d < 10*time.Second {
		return d.Round(time.Millisecond)
	}
	return d.Round(time.Second)
}

// peerCode is the TV's code from its client certificate, or "-" without one.
func peerCode(certs []*x509.Certificate) string {
	if len(certs) == 0 {
		return "-"
	}
	return certs[0].Subject.CommonName
}

// --- Connections ---

type connKey struct{}

type connInfo struct {
	opened   time.Time
	requests atomic.Int64
}

// connContext (http.Server.ConnContext) gives each connection's requests a counter.
func (s *Server) connContext(ctx context.Context, c net.Conn) context.Context {
	ci := &connInfo{opened: s.now()}
	s.conns.Store(c, ci)
	return context.WithValue(ctx, connKey{}, ci)
}

// connState (http.Server.ConnState) logs each TCP connection: when it opens, and when it closes with
// how long it lasted, its TLS version and protocol, the TV's code and how many requests it carried.
func (s *Server) connState(c net.Conn, state http.ConnState) {
	switch state {
	case http.StateNew:
		slog.Info("conn open", "from", c.RemoteAddr().String())
	case http.StateClosed, http.StateHijacked:
		attrs := []any{"from", c.RemoteAddr().String()}
		if v, ok := s.conns.LoadAndDelete(c); ok {
			ci := v.(*connInfo)
			attrs = append(attrs, "after", short(s.now().Sub(ci.opened)), "requests", ci.requests.Load())
		}
		if tc, ok := c.(*tls.Conn); ok {
			if st := tc.ConnectionState(); st.HandshakeComplete {
				attrs = append(attrs, "tls", tls.VersionName(st.Version), "alpn", st.NegotiatedProtocol, "tv", peerCode(st.PeerCertificates))
			} else {
				attrs = append(attrs, "tls", "no handshake (see the handshake error above, if any)")
			}
		}
		slog.Info("conn closed", attrs...)
	}
}

// --- Requests ---

// recorder notes a response's status and size, and the start of an error answer.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
	answer []byte
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.status >= 400 && len(r.answer) < 200 {
		r.answer = append(r.answer, b[:min(len(b), 200-len(r.answer))]...)
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// Unwrap lets http.NewResponseController reach the real writer (flush, write deadlines).
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logRequests logs every request when it ends, except an event stream that was accepted: that one
// logs its own opening and end.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ci, ok := r.Context().Value(connKey{}).(*connInfo); ok {
			ci.requests.Add(1)
		}
		code := "-"
		if r.TLS != nil {
			code = peerCode(r.TLS.PeerCertificates)
		}
		if code != "-" {
			s.seen(code, r.RemoteAddr)
		}
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		if (r.URL.Path == "/v1/events" || r.URL.Path == "/poc/control") && rec.status == http.StatusOK {
			return
		}
		attrs := []any{"method", r.Method, "path", r.URL.RequestURI(), "status", rec.status, "bytes", rec.bytes,
			"took", short(time.Since(start)), "tv", code, "from", r.RemoteAddr, "proto", r.Proto}
		if len(rec.answer) > 0 {
			attrs = append(attrs, "answer", strings.TrimSpace(string(rec.answer)))
		}
		slog.Info("request", attrs...)
	})
}

// --- TVs: streams, absences, status ---

// tvState is what the log knows about one TV (by code) since the server started.
type tvState struct {
	from        string
	lastSeen    time.Time
	streams     int       // open now
	openedAt    time.Time // when the newest stream opened
	closedAt    time.Time // when the last stream ended
	closeReason string
	warned      bool // the "not back" warning was logged for this absence
}

// tvLocked returns the TV's state, creating it; s.mu must be held.
func (s *Server) tvLocked(code string) *tvState {
	t := s.tvs[code]
	if t == nil {
		t = &tvState{}
		s.tvs[code] = t
	}
	return t
}

func (s *Server) seen(code, from string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tvLocked(code)
	t.from, t.lastSeen = from, s.now()
}

// streamOpened records a new stream. It returns how many streams the TV has open now and, if it had
// none, how long it was without one and why the last one ended.
func (s *Server) streamOpened(code, from string) (open int, away time.Duration, lastReason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tvLocked(code)
	now := s.now()
	if t.streams == 0 && !t.closedAt.IsZero() {
		away, lastReason = now.Sub(t.closedAt), t.closeReason
	}
	t.streams++
	t.openedAt, t.from, t.lastSeen, t.warned = now, from, now, false
	return t.streams, away, lastReason
}

func (s *Server) streamClosed(code, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tvLocked(code)
	t.streams--
	t.closedAt, t.lastSeen, t.closeReason = s.now(), s.now(), reason
}

// warnAbsent logs, once per absence, each TV whose last stream ended offlineAfter ago or more.
func (s *Server) warnAbsent() {
	s.mu.Lock()
	type absent struct {
		code string
		t    tvState
	}
	var list []absent
	now := s.now()
	for code, t := range s.tvs {
		if t.streams == 0 && !t.closedAt.IsZero() && !t.warned && now.Sub(t.closedAt) >= offlineAfter {
			t.warned = true
			list = append(list, absent{code, *t})
		}
	}
	s.mu.Unlock()
	for _, a := range list {
		slog.Warn("TV not back", "tv", a.code, "noStreamFor", short(now.Sub(a.t.closedAt)),
			"since", a.t.closedAt.Format("15:04:05"), "lastClose", a.t.closeReason, "lastFrom", a.t.from)
	}
}

// logStatus logs one line per TV seen since the server started.
func (s *Server) logStatus() {
	s.mu.Lock()
	now := s.now()
	codes := make([]string, 0, len(s.tvs))
	states := map[string]tvState{}
	for code, t := range s.tvs {
		codes = append(codes, code)
		states[code] = *t
	}
	s.mu.Unlock()
	if len(codes) == 0 {
		slog.Info("status: no TV seen since the server started")
		return
	}
	slices.Sort(codes)
	for _, code := range codes {
		t := states[code]
		switch {
		case t.streams > 0:
			slog.Info("status", "tv", code, "state", "streaming", "for", short(now.Sub(t.openedAt)), "streams", t.streams, "from", t.from)
		case !t.closedAt.IsZero():
			slog.Info("status", "tv", code, "state", "NO STREAM", "for", short(now.Sub(t.closedAt)), "lastClose", t.closeReason, "lastFrom", t.from)
		default:
			slog.Info("status", "tv", code, "state", "never streamed", "lastSeen", short(now.Sub(t.lastSeen)), "from", t.from)
		}
	}
}

// --- The server's own addresses ---

// addressWatch tracks whether the IP addresses in the server certificate (-hosts) are on this machine.
type addressWatch struct {
	ips     []string
	missing map[string]bool
}

func newAddressWatch(hosts []string) *addressWatch {
	w := &addressWatch{missing: map[string]bool{}}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil && !ip.IsLoopback() {
			w.ips = append(w.ips, ip.String())
		}
	}
	return w
}

// check logs each address that disappeared or came back since the last check. The first check logs
// only missing ones.
func (w *addressWatch) check(first bool) {
	if len(w.ips) == 0 {
		return
	}
	present, all := localAddresses()
	for _, ip := range w.ips {
		switch {
		case !present[ip] && (first || !w.missing[ip]):
			w.missing[ip] = true
			slog.Warn("server address missing: TVs can't reach the server (network down?)", "address", ip, "machineHas", all)
		case present[ip] && w.missing[ip]:
			delete(w.missing, ip)
			slog.Info("server address back", "address", ip)
		}
	}
}

// localAddresses returns the machine's IP addresses, and its IPv4 ones (without loopback) as text.
func localAddresses() (map[string]bool, string) {
	present := map[string]bool{}
	var v4 []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return present, "unknown: " + err.Error()
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			present[n.IP.String()] = true
			if n.IP.To4() != nil && !n.IP.IsLoopback() {
				v4 = append(v4, n.IP.String())
			}
		}
	}
	return present, strings.Join(v4, " ")
}

// watch runs for the server's lifetime: address checks and "not back" warnings every addressCheck,
// a status line per TV every statusEvery.
func (s *Server) watch(addresses *addressWatch, statusEvery time.Duration) {
	addresses.check(true)
	check := time.NewTicker(addressCheck)
	status := time.NewTicker(statusEvery)
	for {
		select {
		case <-check.C:
			addresses.check(false)
			s.warnAbsent()
			s.announceBuild()
		case <-status.C:
			s.logStatus()
		}
	}
}

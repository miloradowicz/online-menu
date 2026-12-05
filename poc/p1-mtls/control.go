package main

// PoC tooling, not part of the design under test. Each running app keeps a control stream open, without
// a client certificate, so it also works before registration and after revocation. Through it this
// server runs the app's actions remotely (everything that needs nobody looking at the screen) and
// announces new builds, so the app needs no polling (SPEC §1.4: push, then pull). The app identifies
// itself by its Android ID. Commands and the TV list are answered only on this machine (loopback):
//
//	curl -k https://localhost:8443/poc/tvs
//	curl -k -X POST "https://localhost:8443/poc/command?tv=all&do=report"
//
// tv= is an Android ID (or its first 4+ characters), a TV code, or "all"; do=help lists the commands.

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

// controlConn is one app's open control stream.
type controlConn struct {
	id, model, version, code, from string
	since                          time.Time
	events                         chan string // SSE events, formatted, waiting to be written
}

func (c *controlConn) label() string {
	return fmt.Sprintf("%s (%s, version %s, TV %s, %s)", c.id, c.model, c.version, cmp.Or(c.code, "-"), c.from)
}

// waiter takes the result of one command sent to one app.
type waiter struct {
	c       *controlConn
	results chan<- string
}

func formatEvent(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

func fromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c := &controlConn{
		id: q.Get("id"), model: q.Get("model"), version: q.Get("version"), code: q.Get("code"),
		from: r.RemoteAddr, since: s.now(), events: make(chan string, 16),
	}
	if c.id == "" {
		writeError(w, http.StatusBadRequest, "id_required")
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	s.mu.Lock()
	s.controls[c] = struct{}{}
	sameID := 0
	for o := range s.controls {
		if o.id == c.id {
			sameID++
		}
	}
	s.mu.Unlock()
	attrs := []any{"android", c.id, "model", c.model, "version", c.version, "tv", cmp.Or(c.code, "-"), "from", c.from}
	if sameID > 1 {
		// Briefly normal after a network drop (the old connection isn't noticed yet); from two addresses
		// at once it means two TVs share an Android ID, which SPEC §9 relies on being unique.
		attrs = append(attrs, "streamsWithThisAndroidID", sameID)
	}
	slog.Info("control open", attrs...)
	reason := "unknown"
	defer func() {
		s.mu.Lock()
		delete(s.controls, c)
		s.mu.Unlock()
		slog.Info("control closed", "android", c.id, "from", c.from, "after", short(s.now().Sub(c.since)), "reason", reason)
	}()

	write := func(event string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(s.writeLimit))
		defer rc.SetWriteDeadline(time.Time{})
		_, err := io.WriteString(w, event)
		if err == nil {
			err = rc.Flush()
		}
		if err != nil {
			reason = "write failed: " + err.Error()
			return false
		}
		return true
	}
	heartbeat := formatEvent("heartbeat", "{}")
	if !write(heartbeat) {
		return
	}
	ticker := time.NewTicker(s.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			reason = "ended by the TV or the network"
			return
		case event := <-c.events:
			if !write(event) {
				return
			}
		case <-ticker.C:
			if !write(heartbeat) {
				return
			}
		}
	}
}

// handleCommand sends ?do= to the apps matching ?tv= and waits up to ?wait= (default 60s) for their
// results, which it answers as text, one block per app.
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	if !fromLoopback(r) {
		writeError(w, http.StatusForbidden, "loopback_only")
		return
	}
	q := r.URL.Query()
	tv, do := q.Get("tv"), q.Get("do")
	if tv == "" || do == "" {
		writeError(w, http.StatusBadRequest, "tv_and_do_required")
		return
	}
	wait := time.Minute
	if d, err := time.ParseDuration(q.Get("wait")); err == nil {
		wait = d
	}

	s.mu.Lock()
	var targets []*controlConn
	for c := range s.controls {
		if tv == "all" || c.id == tv || c.code == tv || len(tv) >= 4 && strings.HasPrefix(c.id, tv) {
			targets = append(targets, c)
		}
	}
	results := make(chan string, len(targets))
	var ids []string
	for _, c := range targets {
		id := rand.Text()[:8]
		data, _ := json.Marshal(map[string]string{"id": id, "do": do})
		select {
		case c.events <- formatEvent("command", string(data)):
			s.waiting[id] = waiter{c, results}
			ids = append(ids, id)
		default:
			results <- c.label() + ":\nnot sent: the app's control stream is backed up"
		}
	}
	s.mu.Unlock()
	if len(targets) == 0 {
		writeError(w, http.StatusNotFound, "no_such_tv (see /poc/tvs)")
		return
	}
	slog.Info("command sent", "do", do, "tv", tv, "apps", len(targets))

	var answers []string
	timeout := time.After(wait)
collect:
	for len(answers) < len(targets) {
		select {
		case a := <-results:
			answers = append(answers, a)
		case <-timeout:
			break collect
		case <-r.Context().Done():
			break collect
		}
	}
	s.mu.Lock()
	for _, id := range ids {
		if wt, ok := s.waiting[id]; ok {
			delete(s.waiting, id)
			answers = append(answers, wt.c.label()+":\nno result within "+wait.String()+" (a late one goes to the server log)")
		}
	}
	s.mu.Unlock()
	slices.Sort(answers)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, strings.Join(answers, "\n\n")+"\n")
}

// handleResult takes an app's result for one command (?cmd=). Retries of a result already delivered are
// only logged.
func (s *Server) handleResult(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	id := r.URL.Query().Get("cmd")
	text := strings.TrimSpace(string(body))
	s.mu.Lock()
	wt, ok := s.waiting[id]
	delete(s.waiting, id)
	s.mu.Unlock()
	first, _, _ := strings.Cut(text, "\n")
	slog.Info("command result", "cmd", id, "android", r.URL.Query().Get("tv"), "lines", strings.Count(text, "\n")+1, "first", first)
	if ok {
		wt.results <- wt.c.label() + ":\n" + text // buffered for every target: never blocks
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTVs lists the apps with an open control stream.
func (s *Server) handleTVs(w http.ResponseWriter, r *http.Request) {
	if !fromLoopback(r) {
		writeError(w, http.StatusForbidden, "loopback_only")
		return
	}
	s.mu.Lock()
	var lines []string
	for c := range s.controls {
		lines = append(lines, c.label()+", connected for "+short(s.now().Sub(c.since)).String())
	}
	s.mu.Unlock()
	slices.Sort(lines)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if len(lines) == 0 {
		_, _ = io.WriteString(w, "no app connected\n")
		return
	}
	_, _ = io.WriteString(w, strings.Join(lines, "\n")+"\n")
}

// announceBuild sends "update" to every app when the build's version changes (checked every few seconds
// by watch). Apps also check on every control connection, so a missed announcement costs nothing.
func (s *Server) announceBuild() {
	v, err := s.apkVersion()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v == s.apkSeen {
		return
	}
	first := s.apkSeen == 0
	s.apkSeen = v
	if first {
		return
	}
	for c := range s.controls {
		select {
		case c.events <- formatEvent("update", fmt.Sprintf(`{"versionCode":%d}`, v)):
		default:
		}
	}
	slog.Info("new build announced", "version", v, "apps", len(s.controls))
}

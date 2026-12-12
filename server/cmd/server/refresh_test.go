package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/miloradowicz/online-tv-menu/server/internal/auth"
	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/dbtest"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
	"github.com/miloradowicz/online-tv-menu/server/internal/fakeidp"
)

// TestEvery checks the job's clock: a round at once, then one a minute, until stopped.
func TestEvery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		var calls []time.Duration
		done := make(chan struct{})
		go func() {
			defer close(done)
			every(ctx, time.Minute, func(context.Context) { calls = append(calls, time.Since(start)) })
		}()
		time.Sleep(3*time.Minute + time.Second)
		synctest.Wait()
		want := []time.Duration{0, time.Minute, 2 * time.Minute, 3 * time.Minute}
		if len(calls) != len(want) {
			t.Fatalf("calls at %v, want at %v", calls, want)
		}
		for i := range want {
			if calls[i] != want[i] {
				t.Errorf("call %d at %v, want %v", i, calls[i], want[i])
			}
		}
		cancel()
		<-done // returns once stopped
	})
}

// signedIn signs account in with a browser of its own (a new sign-in replaces the browser's session)
// and returns the session cookie's value.
func signedIn(t *testing.T, st signInSetup, account string) string {
	t.Helper()
	st.idp.SignInAs(account)
	b := newBrowser(t, st)
	b.signIn("")
	return b.cookies[auth.SessionCookie].Value
}

// sessionOf returns the session the cookie names, and false once it is gone.
func sessionOf(t *testing.T, s *server, cookie string) (queries.Session, bool) {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), "SELECT * FROM sessions WHERE token_hash = $1", auth.Hash(cookie))
	if err != nil {
		t.Fatal(err)
	}
	row, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[queries.Session])
	if err == pgx.ErrNoRows {
		return queries.Session{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

// exec runs a statement on the server's database.
func exec(t *testing.T, s *server, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// makeDue makes the sessions the cookies name due for their refresh.
func makeDue(t *testing.T, s *server, cookies ...string) {
	t.Helper()
	for _, c := range cookies {
		exec(t, s, "UPDATE sessions SET refresh_due_at = now() - interval '1 second' WHERE token_hash = $1", auth.Hash(c))
	}
}

// near says whether got is within a few seconds of want.
func near(got, want time.Time) bool { return got.Sub(want).Abs() < 5*time.Second }

// TestRefreshRound checks every outcome of a refresh (SPEC §4.3) against the fake provider.
func TestRefreshRound(t *testing.T) {
	st := startSignIn(t)
	const disabledID = "00000000-0000-4000-8000-00000000c005"
	st.idp.AddUser(fakeidp.User{ID: disabledID, Name: "Dee Disabled", Roles: []string{fakeidp.RoleAdmin}})

	admin := signedIn(t, st, adminID)
	promoted := signedIn(t, st, managerID)
	demoted := signedIn(t, st, bothID)
	noRole := signedIn(t, st, noRoleID)
	disabled := signedIn(t, st, disabledID)
	unsealable := signedIn(t, st, adminID)
	notDue := signedIn(t, st, managerID)
	expired := signedIn(t, st, adminID)
	newBrowser(t, st).startSignIn("") // an attempt left unfinished
	before, _ := sessionOf(t, st.s, admin)
	beforePromoted, _ := sessionOf(t, st.s, promoted)
	beforeNotDue, _ := sessionOf(t, st.s, notDue)

	st.idp.AddUser(fakeidp.User{ID: managerID, Name: "Mia Renamed", Roles: []string{fakeidp.RoleAdmin}}) // made Admin, and renamed
	st.idp.SetRoles(bothID, fakeidp.RoleMenuManager)
	st.idp.SetDisabled(disabledID, true)
	makeDue(t, st.s, admin, promoted, demoted, noRole, disabled, unsealable)
	exec(t, st.s, "UPDATE sessions SET refresh_token = '\\x00'::bytea WHERE token_hash = $1", auth.Hash(unsealable))
	exec(t, st.s, "UPDATE sessions SET expires_at = now() - interval '1 second', refresh_due_at = now() - interval '1 second' WHERE token_hash = $1", auth.Hash(expired))
	exec(t, st.s, "UPDATE sign_in_attempts SET expires_at = now() - interval '1 second'")

	var logged bytes.Buffer
	r := *st.s.refresher
	r.log = slog.New(slog.NewJSONHandler(&logged, nil))
	now := time.Now()
	r.round(t.Context())

	for _, tt := range []struct {
		name, cookie, role string
		refreshed          bool
	}{
		{"unchanged", admin, auth.RoleAdmin, true},
		{"manager made Admin", promoted, auth.RoleAdmin, true},
		{"Admin left one group", demoted, auth.RoleManager, true},
		{"not due yet", notDue, auth.RoleManager, false},
	} {
		s, ok := sessionOf(t, st.s, tt.cookie)
		switch {
		case !ok:
			t.Errorf("%s: the session ended", tt.name)
		case deref(s.Role) != tt.role:
			t.Errorf("%s: role %q, want %q", tt.name, deref(s.Role), tt.role)
		case tt.refreshed && (!near(s.RoleCheckedAt, now) || !near(s.RefreshDueAt, now.Add(auth.RefreshInterval))):
			t.Errorf("%s: role checked %v, next refresh %v; want now and in an hour", tt.name, s.RoleCheckedAt, s.RefreshDueAt)
		case !tt.refreshed && (!s.RoleCheckedAt.Equal(beforeNotDue.RoleCheckedAt) || !bytes.Equal(s.RefreshToken, beforeNotDue.RefreshToken)):
			t.Errorf("%s: refreshed before it was due", tt.name)
		}
	}
	after, _ := sessionOf(t, st.s, admin)
	if bytes.Equal(after.RefreshToken, before.RefreshToken) {
		t.Error("the rotated refresh token wasn't stored")
	}
	if token, err := st.s.refresher.sealer.Open(after.RefreshToken, after.ID); err != nil || token == "" {
		t.Errorf("the stored refresh token doesn't decrypt for its session: %v", err)
	}
	if p, _ := sessionOf(t, st.s, promoted); p.CsrfToken != beforePromoted.CsrfToken || !p.ExpiresAt.Equal(beforePromoted.ExpiresAt) {
		t.Error("a refresh changed the CSRF token or the expiry")
	}
	if got := userName(t, st.s, managerID); got != "Mia Renamed" {
		t.Errorf("after a refresh the user is named %q, want the name Microsoft now gives", got)
	}

	for name, cookie := range map[string]string{
		"no role": noRole, "disabled account": disabled, "token doesn't decrypt": unsealable, "expired": expired,
	} {
		if _, ok := sessionOf(t, st.s, cookie); ok {
			t.Errorf("%s: the session wasn't ended", name)
		}
	}
	if n := count(t, st.s, "sign_in_attempts"); n != 0 {
		t.Errorf("%d sign-in attempts, want the expired one deleted", n)
	}
	for _, why := range []string{"no role any more", "Microsoft refused the refresh", "doesn't decrypt"} {
		if !strings.Contains(logged.String(), why) {
			t.Errorf("no log line %q in:\n%s", why, logged.String())
		}
	}

	// The role changed applies from the next request (SPEC §4.3).
	h := &adminHandlers{log: slog.New(slog.DiscardHandler), pool: st.s.pool, now: time.Now}
	if w, _ := probe(t, h, "Administer", promoted); w.Code != http.StatusOK {
		t.Errorf("the manager made Admin calling an Admin operation: %d %s, want 200", w.Code, w.Body)
	}
	if w, _ := probe(t, h, "Administer", demoted); w.Code != http.StatusForbidden {
		t.Errorf("the Admin who left a group calling an Admin operation: %d, want 403", w.Code)
	}
}

// TestRefreshOutage checks that a session is kept while Microsoft can't be reached, and refreshed
// once it can (SPEC §4.3).
func TestRefreshOutage(t *testing.T) {
	st := startSignIn(t)
	cookie := signedIn(t, st, managerID)
	before, _ := sessionOf(t, st.s, cookie)
	st.idp.AddUser(fakeidp.User{ID: managerID, Name: "Mia Renamed", Roles: []string{fakeidp.RoleAdmin}}) // made Admin, and renamed
	makeDue(t, st.s, cookie)

	st.idp.SetOutage(true)
	now := time.Now()
	st.s.refresher.round(t.Context())
	s, ok := sessionOf(t, st.s, cookie)
	if !ok {
		t.Fatal("the session ended during an outage")
	}
	if deref(s.Role) != auth.RoleManager || !s.RoleCheckedAt.Equal(before.RoleCheckedAt) || !bytes.Equal(s.RefreshToken, before.RefreshToken) {
		t.Errorf("during an outage: role %q, checked %v; want it as it was", deref(s.Role), s.RoleCheckedAt)
	}
	if !near(s.RefreshDueAt, now.Add(auth.RefreshRetry)) {
		t.Errorf("next refresh %v, want in 5 minutes", s.RefreshDueAt)
	}

	st.idp.SetOutage(false)
	makeDue(t, st.s, cookie)
	st.s.refresher.round(t.Context())
	if s, _ := sessionOf(t, st.s, cookie); deref(s.Role) != auth.RoleAdmin {
		t.Errorf("after the outage: role %q, want admin", deref(s.Role))
	}
}

// TestRefreshDatabaseDown checks that a round without the database only logs, and that a stopped one
// doesn't.
func TestRefreshDatabaseDown(t *testing.T) {
	st := startSignIn(t)
	var logged bytes.Buffer
	r := *st.s.refresher
	r.log = slog.New(slog.NewJSONHandler(&logged, nil))

	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	r.round(stopped)
	if logged.Len() != 0 {
		t.Errorf("a stopped round logged:\n%s", logged.String())
	}

	st.s.pool.Close()
	r.round(t.Context())
	if !strings.Contains(logged.String(), "the database doesn't answer") {
		t.Errorf("logged:\n%s\nwant the database named", logged.String())
	}
}

// TestRefreshJobRuns checks that the server runs the job: a round at start finds a session that
// became due while it was down.
func TestRefreshJobRuns(t *testing.T) {
	idp := fakeidp.Start(t, fakeidp.Config{RedirectURIs: []string{testGUIOrigin + callbackPath}})
	idp.AddUser(fakeidp.User{ID: managerID, Name: "Max Manager", Roles: []string{fakeidp.RoleMenuManager}})
	idp.SignInAs(managerID)
	url, pw := dbtest.New(t)
	getenv := envFor(t, secretsFor(t, idp.Issuer()), url, passwordFile(t, pw))

	cfg, err := config.Load(getenv)
	if err != nil {
		t.Fatal(err)
	}
	first, err := start(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- first.serve(ctx) }()
	b := &browser{t: t, admin: "http://" + first.adminLn.Addr().String(), cookies: map[string]*http.Cookie{}}
	b.signIn("")
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// While the server is down: the manager becomes an Admin, and the session's refresh falls due.
	idp.SetRoles(managerID, fakeidp.RoleAdmin)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "UPDATE sessions SET refresh_due_at = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	pool.Close()

	_, second := startServerWith(t, getenv)
	cookie := b.cookies[auth.SessionCookie].Value
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if s, _ := sessionOf(t, second, cookie); deref(s.Role) == auth.RoleAdmin {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session wasn't refreshed after the server started")
		}
	}
}

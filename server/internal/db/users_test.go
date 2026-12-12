package db_test

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/dbtest"
)

// TestUsersFromSessions: migration 3 fills users from the sessions there were, each user with the
// name their latest checked session held, and anchors the sessions to them.
func TestUsersFromSessions(t *testing.T) {
	url, pw := dbtest.New(t)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	before := fstest.MapFS{}
	for _, name := range []string{"00001_sign_in.sql", "00002_franchises_stores.sql"} {
		data, err := fs.ReadFile(db.Migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	if _, err := db.Migrate(t.Context(), pool, before); err != nil {
		t.Fatal(err)
	}

	ada, bo := uuid.New(), uuid.New()
	for i, s := range []struct {
		user    uuid.UUID
		name    string
		checked string
	}{
		{ada, "Ada Old", "2026-12-10T10:00:00Z"},
		{ada, "Ada New", "2026-12-11T10:00:00Z"},
		{bo, "Bo", "2026-12-11T09:00:00Z"},
	} {
		mustExec(t, pool, `INSERT INTO sessions (id, token_hash, user_id, user_name, csrf_token, refresh_token,
			created_at, expires_at, role_checked_at, refresh_due_at)
			VALUES ($1, $2, $3, $4, 'csrf', '\x00', $5, $5, $5, $5)`,
			uuid.New(), make32(byte(i)), s.user, s.name, s.checked)
	}

	if _, err := db.Migrate(t.Context(), pool, db.Migrations); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]string{ada: "Ada New", bo: "Bo"} {
		var name string
		if err := pool.QueryRow(t.Context(), "SELECT name FROM users WHERE id = $1", id).Scan(&name); err != nil || name != want {
			t.Errorf("user %s = %q, %v; want %q", id, name, err, want)
		}
	}
	var sessions int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM sessions JOIN users ON users.id = sessions.user_id").Scan(&sessions); err != nil || sessions != 3 {
		t.Errorf("%d sessions with their user, %v; want 3", sessions, err)
	}

	// Anchored: a session of a user there isn't is refused.
	_, err = pool.Exec(t.Context(), `INSERT INTO sessions (id, token_hash, user_id, csrf_token, refresh_token,
		created_at, expires_at, role_checked_at, refresh_due_at)
		VALUES ($1, $2, $3, 'csrf', '\x00', now(), now(), now(), now())`, uuid.New(), make32(9), uuid.New())
	wantViolation(t, "a session of an unknown user", err, foreignKeyViolation, "sessions_user_id_fkey")
}

func make32(b byte) []byte {
	h := make([]byte, 32)
	h[0] = b
	return h
}

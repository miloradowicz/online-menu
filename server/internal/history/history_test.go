package history_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/dbtest"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
	"github.com/miloradowicz/online-tv-menu/server/internal/history"
)

func migrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url, pw := dbtest.New(t)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := db.Migrate(t.Context(), pool, db.Migrations); err != nil {
		t.Fatal(err)
	}
	return pool
}

func entries(t *testing.T, pool *pgxpool.Pool) []queries.History {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT * FROM history ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queries.History])
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

var (
	at  = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	ada = &history.User{ID: uuid.MustParse("7b0e9d0a-0000-4000-8000-000000000001"), Name: "Ada Admin"}
)

// TestWrite writes a store's archiving and the TV archived by it (SPEC §8.4), then reads them back.
func TestWrite(t *testing.T) {
	pool := migrated(t)
	q := queries.New(pool)
	franchise := history.Ref{ID: uuid.New(), Name: "Burgers"}
	store := history.Ref{ID: uuid.New(), Name: "Ала-Тоо"}

	cause, err := history.Write(t.Context(), q, at, ada, history.Entry{
		Action: history.Archived, Type: history.Store, Entity: store, Franchise: &franchise,
	})
	if err != nil {
		t.Fatal(err)
	}
	tv := history.Ref{ID: uuid.New(), Name: "Board 1"}
	caused, err := history.Write(t.Context(), q, at, ada, history.Entry{
		Action: history.Archived, Type: history.TV, Entity: tv, Franchise: &franchise, Store: &store,
		CausedBy: &cause,
	})
	if err != nil {
		t.Fatal(err)
	}
	moved, err := history.Write(t.Context(), q, at.Add(time.Second), nil, history.Entry{
		Action: history.Moved, Type: history.Store, Entity: store, Franchise: &franchise,
		Old: franchise, New: history.Ref{ID: uuid.New(), Name: "Pizza"},
		Details: map[string]string{"plan": "Nightly"},
	})
	if err != nil {
		t.Fatal(err)
	}

	all := entries(t, pool)
	if len(all) != 3 || all[0].ID != cause || all[1].ID != caused || all[2].ID != moved {
		t.Fatalf("entries %v, want the three in order", all)
	}
	s, c, m := all[0], all[1], all[2]
	if s.ID.Version() != 7 || !s.At.Equal(at) || s.Action != "archived" || s.EntityType != "store" ||
		s.EntityID != store.ID || s.EntityName != "Ала-Тоо" || s.EntityNameKey != "ала-тоо" ||
		*s.FranchiseID != franchise.ID || *s.FranchiseName != "Burgers" || s.StoreID != nil ||
		*s.UserID != ada.ID || *s.UserName != "Ada Admin" || s.CausedBy != nil ||
		s.OldValue != nil || s.NewValue != nil || s.Details != nil {
		t.Errorf("the store's entry = %+v", s)
	}
	if *c.CausedBy != cause || *c.StoreID != store.ID || *c.StoreName != store.Name {
		t.Errorf("the TV's entry = %+v; want it caused by the store's, in the store", c)
	}
	if m.UserID != nil || m.UserName != nil {
		t.Errorf("the System's entry has user %v %v, want none", m.UserID, m.UserName)
	}
	var old, new history.Ref
	var details map[string]string
	if json.Unmarshal(m.OldValue, &old) != nil || old != franchise ||
		json.Unmarshal(m.NewValue, &new) != nil || new.Name != "Pizza" ||
		json.Unmarshal(m.Details, &details) != nil || details["plan"] != "Nightly" {
		t.Errorf("moved: old %s, new %s, details %s", m.OldValue, m.NewValue, m.Details)
	}
}

func TestWriteValues(t *testing.T) {
	pool := migrated(t)
	q := queries.New(pool)
	franchise := history.Ref{ID: uuid.New(), Name: "Burgers"}
	var none *history.Ref
	for _, e := range []history.Entry{
		{Action: history.Renamed, Old: "Burger", New: "Burgers"},
		{Action: history.DescriptionChanged, Old: nil, New: "Fast food"},
		{Action: history.SlotUnassigned, Old: history.Ref{ID: uuid.New(), Name: "Main"}, New: none},
	} {
		e.Type, e.Entity = history.Franchise, franchise
		if _, err := history.Write(t.Context(), q, at, ada, e); err != nil {
			t.Fatal(err)
		}
	}
	all := entries(t, pool)
	for i, want := range [][2]string{{`"Burger"`, `"Burgers"`}, {"", `"Fast food"`}, {`{"id"`, ""}} {
		if !strings.HasPrefix(string(all[i].OldValue), want[0]) || want[0] == "" && all[i].OldValue != nil {
			t.Errorf("%s: old %s, want %s", all[i].Action, all[i].OldValue, want[0])
		}
		if !strings.HasPrefix(string(all[i].NewValue), want[1]) || want[1] == "" && all[i].NewValue != nil {
			t.Errorf("%s: new %s, want %s", all[i].Action, all[i].NewValue, want[1])
		}
	}
}

func TestWriteRefuses(t *testing.T) {
	q := queries.New(migrated(t))
	subject := history.Ref{ID: uuid.New(), Name: "Burgers"}
	for name, e := range map[string]history.Entry{
		"no action":  {Type: history.Franchise, Entity: subject},
		"no type":    {Action: history.Created, Entity: subject},
		"no subject": {Action: history.Created, Type: history.Franchise},
		"no name":    {Action: history.Created, Type: history.Franchise, Entity: history.Ref{ID: subject.ID}},
		"bad value":  {Action: history.Created, Type: history.Franchise, Entity: subject, New: func() {}},
	} {
		if _, err := history.Write(t.Context(), q, at, ada, e); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	_, err := history.Write(t.Context(), q, at, ada, history.Entry{Action: history.Created, Type: "user", Entity: subject})
	wantCode(t, "an unknown entity type", err, "23514")
	missing := uuid.New()
	_, err = history.Write(t.Context(), q, at, ada, history.Entry{Action: history.Created, Type: history.Franchise, Entity: subject, CausedBy: &missing})
	wantCode(t, "caused by no entry", err, "23503")
}

// TestAppendOnly: the database refuses to change or remove entries (M3 acceptance).
func TestAppendOnly(t *testing.T) {
	pool := migrated(t)
	if _, err := history.Write(t.Context(), queries.New(pool), at, ada, history.Entry{
		Action: history.Created, Type: history.Franchise, Entity: history.Ref{ID: uuid.New(), Name: "Burgers"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"UPDATE history SET entity_name = 'Pizza'",
		"DELETE FROM history",
		"TRUNCATE history",
	} {
		_, err := pool.Exec(t.Context(), sql)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || !strings.Contains(pgErr.Message, "append-only") {
			t.Errorf("%s: %v; want it refused", sql, err)
		}
	}
	if all := entries(t, pool); len(all) != 1 || all[0].EntityName != "Burgers" {
		t.Errorf("entries %v, want the one unchanged", all)
	}
	// Columns that go together.
	for _, sql := range []string{
		"INSERT INTO history (id, at, action, entity_type, entity_id, entity_name, entity_name_key, franchise_id) VALUES (gen_random_uuid(), now(), 'created', 'store', gen_random_uuid(), 'x', 'x', gen_random_uuid())",
		"INSERT INTO history (id, at, action, entity_type, entity_id, entity_name, entity_name_key, store_name) VALUES (gen_random_uuid(), now(), 'created', 'tv', gen_random_uuid(), 'x', 'x', 'Store')",
		"INSERT INTO history (id, at, action, entity_type, entity_id, entity_name, entity_name_key, user_id) VALUES (gen_random_uuid(), now(), 'created', 'store', gen_random_uuid(), 'x', 'x', gen_random_uuid())",
	} {
		_, err := pool.Exec(t.Context(), sql)
		wantCode(t, sql[strings.LastIndex(sql, "key, ")+5:strings.Index(sql, ") VALUES")], err, "23514")
	}
}

// TestRolledBackTogether: an operation's entries are part of its transaction (SPEC §8.4).
func TestRolledBackTogether(t *testing.T) {
	pool := migrated(t)
	errFailed := errors.New("the operation failed")
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		q := queries.New(tx)
		cause, err := history.Write(t.Context(), q, at, ada, history.Entry{
			Action: history.Archived, Type: history.Store, Entity: history.Ref{ID: uuid.New(), Name: "Main"},
		})
		if err != nil {
			return err
		}
		if _, err := history.Write(t.Context(), q, at, ada, history.Entry{
			Action: history.Archived, Type: history.TV, Entity: history.Ref{ID: uuid.New(), Name: "Board"}, CausedBy: &cause,
		}); err != nil {
			return err
		}
		return errFailed
	})
	if !errors.Is(err, errFailed) {
		t.Fatal(err)
	}
	if all := entries(t, pool); len(all) != 0 {
		t.Errorf("%d entries after the rollback, want none", len(all))
	}
}

func TestResolve(t *testing.T) {
	pool := migrated(t)
	q := queries.New(pool)
	ctx := t.Context()
	live, renamed, gone := uuid.New(), uuid.New(), uuid.New()
	exec(t, pool, "INSERT INTO franchises (id, name, name_key) VALUES ($1, 'Burgers', 'burgers'), ($2, 'Pizza Place', 'pizza place')", live, renamed)
	store := uuid.New()
	exec(t, pool, "INSERT INTO stores (id, franchise_id, name, name_key) VALUES ($1, $2, 'Main', 'main')", store, live)
	exec(t, pool, "INSERT INTO users (id, name, seen_at) VALUES ($1, 'Ada Wed', now())", ada.ID)

	l := history.Lookup{}
	refs := map[string]history.Ref{
		"live": {ID: live, Name: "Burgers"}, "renamed": {ID: renamed, Name: "Pizza"}, "deleted": {ID: gone, Name: "Sushi"},
	}
	for _, r := range refs {
		l.Add(history.KindFranchise, &r)
	}
	l.Add(history.KindStore, &history.Ref{ID: store, Name: "Main"})
	l.Add(history.KindUser, (*history.Ref)(ada))
	stranger := history.Ref{ID: uuid.New(), Name: "Old Hand"}
	l.Add(history.KindUser, &stranger)
	l.Add(history.KindStore, nil) // ignored
	current, err := l.Names(ctx, q)
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		kind history.Kind
		ref  history.Ref
		want history.Resolved
	}{
		{"live", history.KindFranchise, refs["live"], history.Resolved{Ref: refs["live"]}},
		{"renamed since", history.KindFranchise, refs["renamed"], history.Resolved{Ref: refs["renamed"], Now: "Pizza Place"}},
		{"deleted", history.KindFranchise, refs["deleted"], history.Resolved{Ref: refs["deleted"], Deleted: true}},
		{"a store", history.KindStore, history.Ref{ID: store, Name: "Main"}, history.Resolved{Ref: history.Ref{ID: store, Name: "Main"}}},
		{"a store not looked up", history.KindStore, history.Ref{ID: gone, Name: "X"}, history.Resolved{Ref: history.Ref{ID: gone, Name: "X"}, Deleted: true}},
		{"a user renamed", history.KindUser, history.Ref(*ada), history.Resolved{Ref: history.Ref(*ada), Now: "Ada Wed"}},
		{"a user not found isn't deleted", history.KindUser, stranger, history.Resolved{Ref: stranger}},
	} {
		if got := current.Resolve(tt.kind, tt.ref); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}

	if _, err := (history.Lookup{history.Kind(99): {uuid.New(): {}}}).Names(ctx, q); err == nil {
		t.Error("a lookup of an unknown kind succeeded")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.Names(cancelled, q); err == nil {
		t.Error("a lookup with a cancelled context succeeded")
	}
}

// TestActionsAreTheSpecs: the actions here are exactly SPEC §8.2's.
func TestActionsAreTheSpecs(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(raw)
	start := strings.Index(spec, "### 8.2 Actions")
	end := strings.Index(spec, "### 8.3 ")
	if start < 0 || end < start {
		t.Fatal("SPEC §8.2 not found")
	}
	var want []string
	code := regexp.MustCompile("`([a-z_]+)`")
	for line := range strings.Lines(spec[start:end]) {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		first := strings.Split(line, "|")[1] // the Action column
		for _, m := range code.FindAllStringSubmatch(first, -1) {
			want = append(want, m[1])
		}
	}
	var got []string
	for _, a := range history.Actions {
		got = append(got, string(a))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("Actions = %q\nSPEC §8.2 = %q", got, want)
	}
}

func wantCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Errorf("%s: %v; want %s", what, err, code)
	}
}

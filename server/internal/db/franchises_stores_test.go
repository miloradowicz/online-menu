package db_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/dbtest"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
	"github.com/miloradowicz/online-tv-menu/server/internal/names"
)

// PostgreSQL's error codes the tests expect.
const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
	checkViolation      = "23514"
)

// migrated gives t a database with every migration applied.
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

func newID(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func franchise(t *testing.T, q *queries.Queries, name string) (queries.Franchise, error) {
	t.Helper()
	return q.CreateFranchise(t.Context(), queries.CreateFranchiseParams{ID: newID(t), Name: name, NameKey: names.Key(name)})
}

func store(t *testing.T, q *queries.Queries, franchiseID uuid.UUID, name string) (queries.Store, error) {
	t.Helper()
	return q.CreateStore(t.Context(), queries.CreateStoreParams{
		ID: newID(t), FranchiseID: franchiseID, Name: name, NameKey: names.Key(name),
	})
}

func mustFranchise(t *testing.T, q *queries.Queries, name string) queries.Franchise {
	t.Helper()
	f, err := franchise(t, q, name)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func mustStore(t *testing.T, q *queries.Queries, franchiseID uuid.UUID, name string) queries.Store {
	t.Helper()
	s, err := store(t, q, franchiseID, name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// wantViolation checks that err is PostgreSQL's error code, by the constraint named ("" for any).
func wantViolation(t *testing.T, what string, err error, code, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code || constraint != "" && pgErr.ConstraintName != constraint {
		t.Errorf("%s: %v; want %s on %q", what, err, code, constraint)
	}
}

func TestFranchiseAndStoreRows(t *testing.T) {
	q := queries.New(migrated(t))
	description := "Fast food"
	f, err := q.CreateFranchise(t.Context(), queries.CreateFranchiseParams{
		ID: newID(t), Name: "Бургер Ңөү", NameKey: names.Key("Бургер Ңөү"), Description: &description,
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.Status != "active" || f.Revision != 1 || f.NameKey != "бургер ңөү" || f.Description == nil || *f.Description != description {
		t.Errorf("new franchise = %+v; want active, revision 1, the key folded, the description", f)
	}
	for _, get := range []func(context.Context, uuid.UUID) (queries.Franchise, error){q.GetFranchise, q.LockFranchise} {
		if got, err := get(t.Context(), f.ID); err != nil || !reflect.DeepEqual(got, f) {
			t.Errorf("read back = %+v, %v; want %+v", got, err, f)
		}
	}

	s := mustStore(t, q, f.ID, "Main Street")
	if s.Status != "active" || s.Revision != 1 || s.Description != nil || s.FranchiseID != f.ID {
		t.Errorf("new store = %+v; want active, revision 1, no description, in its franchise", s)
	}
	for _, get := range []func(context.Context, uuid.UUID) (queries.Store, error){q.GetStore, q.LockStore} {
		if got, err := get(t.Context(), s.ID); err != nil || !reflect.DeepEqual(got, s) {
			t.Errorf("read back = %+v, %v; want %+v", got, err, s)
		}
	}
}

func TestNameUniqueness(t *testing.T) {
	pool := migrated(t)
	q := queries.New(pool)

	f := mustFranchise(t, q, "Straße Burger")
	_, err := franchise(t, q, "STRASSE BURGER")
	wantViolation(t, "a franchise named as another, cased otherwise", err, uniqueViolation, "franchises_name_key")

	other := mustFranchise(t, q, "Pizza")
	mustStore(t, q, f.ID, "Ала-Тоо")
	_, err = store(t, q, f.ID, "АЛА-ТОО")
	wantViolation(t, "a store named as another in its franchise", err, uniqueViolation, "stores_name_key")
	if _, err := store(t, q, other.ID, "Ала-Тоо"); err != nil {
		t.Errorf("the same store name in another franchise: %v", err)
	}

	// Archived ones count too (SPEC §5.1).
	mustExec(t, pool, "UPDATE franchises SET status = 'archived' WHERE id = $1", other.ID)
	_, err = franchise(t, q, "pizza")
	wantViolation(t, "a franchise named as an archived one", err, uniqueViolation, "franchises_name_key")
	mustExec(t, pool, "UPDATE stores SET status = 'archived' WHERE franchise_id = $1", f.ID)
	_, err = store(t, q, f.ID, "ала-тоо")
	wantViolation(t, "a store named as an archived one", err, uniqueViolation, "stores_name_key")
}

func TestRowChecks(t *testing.T) {
	pool := migrated(t)
	q := queries.New(pool)
	f := mustFranchise(t, q, "Burgers")
	exactly := func(n int) string { return strings.Repeat("ю", n) } // 2 bytes each: characters are counted

	// Inserted by hand, past the Go code that cleans values first: a valid row with one column set.
	insert := func(table, column, value string) error {
		id := newID(t)
		columns := []string{"id", "name", "name_key"}
		args := []any{id, "N " + id.String(), id.String()}
		if table == "stores" {
			columns, args = append(columns, "franchise_id"), append(args, f.ID)
		}
		if column == "name" {
			args[1] = value
		} else {
			columns, args = append(columns, column), append(args, value)
		}
		params := make([]string, len(args))
		for i := range params {
			params[i] = fmt.Sprintf("$%d", i+1)
		}
		_, err := pool.Exec(t.Context(), "INSERT INTO "+table+" ("+strings.Join(columns, ", ")+
			") VALUES ("+strings.Join(params, ", ")+")", args...)
		return err
	}

	for _, table := range []string{"franchises", "stores"} {
		for _, tt := range []struct {
			column, value string
			ok            bool
		}{
			{"name", "", false},
			{"name", exactly(100), true},
			{"name", exactly(101), false},
			{"description", "", false},
			{"description", exactly(2000), true},
			{"description", exactly(2001), false},
			{"status", "archived", true},
			{"status", "deleted", false},
			{"revision", "0", false},
		} {
			err := insert(table, tt.column, tt.value)
			what := table + "." + tt.column + " = " + tt.value[:min(len(tt.value), 12)]
			if tt.ok {
				if err != nil {
					t.Errorf("%s: %v", what, err)
				}
				continue
			}
			wantViolation(t, what, err, checkViolation, "")
		}
	}
}

func TestStoreFranchiseKey(t *testing.T) {
	pool := migrated(t)
	q := queries.New(pool)
	_, err := store(t, q, newID(t), "Orphan")
	wantViolation(t, "a store of no franchise", err, foreignKeyViolation, "stores_franchise_id_fkey")

	f := mustFranchise(t, q, "Burgers")
	mustStore(t, q, f.ID, "Main Street")
	_, err = pool.Exec(t.Context(), "DELETE FROM franchises WHERE id = $1", f.ID)
	wantViolation(t, "deleting a franchise with stores", err, foreignKeyViolation, "stores_franchise_id_fkey")
}

// TestConcurrentNames: of transactions creating the same name at once, exactly one wins; the others
// get the unique violation, also while the winner hasn't committed yet (M3 acceptance).
func TestConcurrentNames(t *testing.T) {
	pool := migrated(t)
	ctx := t.Context()

	// The second insert waits for the first transaction, then fails when it commits.
	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.Background())
	mustFranchise(t, queries.New(first), "Burgers")
	done := make(chan error, 1)
	go func() {
		_, err := franchise(t, queries.New(pool), "BURGERS")
		done <- err
	}()
	waitForLock(t, pool)
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantViolation(t, "the waiting insert", <-done, uniqueViolation, "franchises_name_key")

	// Many at once, each in its own transaction: one store wins.
	f := mustFranchise(t, queries.New(pool), "Pizza")
	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Go(func() {
			name := "Main Street"
			if i%2 == 1 {
				name = "MAIN STREET"
			}
			errs[i] = pgxTx(ctx, pool, func(q *queries.Queries) error {
				_, err := store(t, q, f.ID, name)
				return err
			})
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
			continue
		}
		wantViolation(t, "a losing racer", err, uniqueViolation, "stores_name_key")
	}
	if won != 1 {
		t.Errorf("%d racers won, want 1", won)
	}
}

// pgxTx runs f in a transaction and commits it.
func pgxTx(ctx context.Context, pool *pgxpool.Pool, f func(*queries.Queries) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if err := f(queries.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// waitForLock waits until a session of this database waits for a lock: the second insert, on the
// first's index entry.
func waitForLock(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := pool.QueryRow(t.Context(),
			"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'",
		).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the second insert never waited for the first")
}

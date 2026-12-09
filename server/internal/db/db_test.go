package db_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/miloradowicz/online-tv-menu/server/internal/db"
	"github.com/miloradowicz/online-tv-menu/server/internal/db/dbtest"
)

func TestOpen(t *testing.T) {
	url, pw := dbtest.New(t)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()
	var one int
	if err := pool.QueryRow(t.Context(), "SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Errorf("SELECT 1 = %d, %v", one, err)
	}
}

func TestOpenWrongPassword(t *testing.T) {
	url, _ := dbtest.New(t)
	const wrong = "wrong-Pa55word"
	_, err := db.Open(t.Context(), url, wrong)
	if err == nil {
		t.Fatal("Open with a wrong password = nil error")
	}
	if strings.Contains(err.Error(), wrong) {
		t.Errorf("the error %q quotes the password", err)
	}
}

// TestMigrationsAsBuilt applies the migrations built into the server to an empty database, twice.
func TestMigrationsAsBuilt(t *testing.T) {
	url, pw := dbtest.New(t)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := db.Migrate(t.Context(), pool, db.Migrations); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	again, err := db.Migrate(t.Context(), pool, db.Migrations)
	if err != nil || len(again) != 0 {
		t.Errorf("Migrate again = %v, %v; want nothing applied", again, err)
	}
}

func TestMigrate(t *testing.T) {
	url, pw := dbtest.New(t)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	first := fstest.MapFS{
		"00001_a.sql": {Data: []byte("-- +goose Up\nCREATE TABLE a (id int PRIMARY KEY);\n")},
	}
	applied, err := db.Migrate(t.Context(), pool, first)
	if err != nil || !slices.Equal(applied, []int64{1}) {
		t.Fatalf("Migrate = %v, %v; want [1]", applied, err)
	}

	// The next release adds a migration: only it is applied.
	second := fstest.MapFS{
		"00001_a.sql": first["00001_a.sql"],
		"00002_b.sql": {Data: []byte("-- +goose Up\nCREATE TABLE b (id int PRIMARY KEY);\n")},
	}
	applied, err = db.Migrate(t.Context(), pool, second)
	if err != nil || !slices.Equal(applied, []int64{2}) {
		t.Fatalf("Migrate = %v, %v; want [2]", applied, err)
	}
	for _, table := range []string{"a", "b"} {
		if _, err := pool.Exec(t.Context(), "SELECT * FROM "+table); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
}

// TestMigrateFailure checks that a failing migration stops the start and leaves nothing half-done:
// each migration runs in a transaction.
func TestMigrateFailure(t *testing.T) {
	url, pw := dbtest.New(t)
	pool, err := db.Open(t.Context(), url, pw)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	broken := fstest.MapFS{
		"00001_a.sql": {Data: []byte("-- +goose Up\nCREATE TABLE a (id int PRIMARY KEY);\nCREATE TABLE a (id int);\n")},
	}
	if _, err := db.Migrate(t.Context(), pool, broken); err == nil {
		t.Fatal("Migrate with a failing migration = nil error")
	}
	var exists bool
	if err := pool.QueryRow(t.Context(), "SELECT to_regclass('a') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("the failed migration's first table exists: it wasn't rolled back")
	}
}

// Package db connects to PostgreSQL and migrates its schema (SPEC §14.2, §14.3).
//
// The migrations are numbered SQL files in migrations/, built into the binary and applied at every
// start, forward only. A released migration is never edited (see migrations/README.md).
package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations
var embedded embed.FS

// Migrations are the schema's migrations, as built into the binary.
var Migrations, _ = fs.Sub(embedded, "migrations")

// Open connects to the database at url (without a password) with password, and checks that it
// answers.
func Open(ctx context.Context, url, password string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database URL: %w", err)
	}
	cfg.ConnConfig.Password = password
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w", err)
	}
	return pool, nil
}

// Migrate applies the migrations the database doesn't have yet and returns their numbers. goose
// takes a lock in the database while it works, so two servers can't migrate at once.
func Migrate(ctx context.Context, pool *pgxpool.Pool, migrations fs.FS) ([]int64, error) {
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close() // doesn't close the pool

	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations)
	if errors.Is(err, goose.ErrNoMigrations) {
		return nil, nil // no schema yet
	}
	if err != nil {
		return nil, fmt.Errorf("migrations: %w", err)
	}
	results, err := p.Up(ctx)
	if err != nil {
		return nil, fmt.Errorf("migrations: %w", err)
	}
	applied := make([]int64, len(results))
	for i, r := range results {
		applied[i] = r.Source.Version
	}
	return applied, nil
}

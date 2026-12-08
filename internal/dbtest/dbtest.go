// Package dbtest provides per-test isolated Postgres schemas.
package dbtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/venkatmidhunmareedu/tazafy-backend/migrations"
)

// DB is an isolated schema. Pool is a *sql.DB limited to one connection whose
// search_path is the test schema.
type DB struct {
	*sql.DB
	Schema string
}

// New creates a fresh schema, runs all migrations into it and drops it on cleanup.
// It skips the test when TEST_DATABASE_URL is unset.
func New(t *testing.T) *DB {
	t.Helper()
	return create(t, true)
}

// NewPool returns a multi-connection pool whose connections all use a freshly migrated private schema,
// for tests that need real concurrency. The schema is dropped on cleanup.
func NewPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	d := create(t, true)
	cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = d.Schema
	cfg.MaxConns = 10
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close) // runs before create's drop-schema cleanup
	return pool
}

// NewEmpty is like New but does not run migrations.
func NewEmpty(t *testing.T) *DB {
	t.Helper()
	return create(t, false)
}

func create(t *testing.T, migrate bool) *DB {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	schema := "t_" + hex.EncodeToString(b)

	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := admin.ExecContext(ctx, "create schema "+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["search_path"] = schema
	conn := stdlib.OpenDB(*cfg)
	conn.SetMaxOpenConns(1) // goose version table + all queries stay in this schema

	t.Cleanup(func() {
		_ = conn.Close()
		_, _ = admin.Exec("drop schema " + schema + " cascade")
		_ = admin.Close()
	})

	if migrate {
		goose.SetLogger(goose.NopLogger())
		goose.SetBaseFS(migrations.FS)
		if err := goose.SetDialect("postgres"); err != nil {
			t.Fatal(err)
		}
		if err := goose.Up(conn, "."); err != nil {
			t.Fatalf("migrate up: %v", err)
		}
	}
	return &DB{DB: conn, Schema: schema}
}

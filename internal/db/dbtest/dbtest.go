// Package dbtest gives each test its own empty database.
package dbtest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fuzzylogit/agents-list/internal/db"
)

// URL returns the test server's address from TEST_DATABASE_URL. Without one it
// skips the test, or fails it in CI, where a skipped suite would go unnoticed. The value "none" skips even in CI, for machines
// that have no Postgres on purpose.
func URL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" && os.Getenv("CI") != "" {
		t.Fatal("TEST_DATABASE_URL is not set")
	}
	if url == "" || url == "none" {
		t.Skip("no database in TEST_DATABASE_URL, so this test did not run")
	}
	return url
}

// New creates and migrates a database, and drops it when the test ends. The user
// in TEST_DATABASE_URL must be allowed to create databases.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := URL(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		_ = admin.Close(ctx)
	})
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Seed is the identity data a job needs before it can exist.
type Seed struct {
	User, Host uuid.UUID
	Handlers   []uuid.UUID
	Listings   []uuid.UUID // a listing version for each handler, with an image of its own
}

// Fill adds one user, one platform host and n handlers with a listing each.
func Fill(t *testing.T, pool *pgxpool.Pool, n int) Seed {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	s := Seed{User: uuid.New(), Host: uuid.New()}
	exec(`INSERT INTO accounts (id, name) VALUES ($1, 'test user')`, s.User)
	for i := range n {
		account, handler, listing, version := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		exec(`INSERT INTO accounts (id, name) VALUES ($1, 'test handler')`, account)
		exec(`INSERT INTO handlers (id, account_id, name) VALUES ($1, $2, 'test handler')`, handler, account)
		exec(`INSERT INTO listings (id, handler_id) VALUES ($1, $2)`, listing, handler)
		exec(`INSERT INTO listing_versions (id, listing_id, description, image_digest, egress_policy)
			VALUES ($1, $2, 'test listing', $3, '{"preset": "none"}')`, version, listing, fmt.Sprint("sha256:test-", i))
		s.Handlers = append(s.Handlers, handler)
		s.Listings = append(s.Listings, version)
	}
	exec(`INSERT INTO hosts (id, location) VALUES ($1, 'platform')`, s.Host)
	return s
}

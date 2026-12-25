package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()

	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Close()
	})

	return s
}

func TestCreateAndGet(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, CreateParams{Code: "abc1234", URL: "https://example.com"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	link, err := s.Get(ctx, "abc1234")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if link.URL != "https://example.com" {
		t.Fatalf("url = %q, want %q", link.URL, "https://example.com")
	}
	if link.Clicks != 0 {
		t.Fatalf("clicks = %d, want 0", link.Clicks)
	}
	if link.CreatedAt.IsZero() {
		t.Fatal("created_at was not parsed")
	}
	if link.ExpiresAt != nil || link.MaxClicks != nil {
		t.Fatalf("expected nil expiry/max_clicks, got %v %v", link.ExpiresAt, link.MaxClicks)
	}
}

func TestCreateDuplicate(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, CreateParams{Code: "abc1234", URL: "https://example.com"}); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := s.Create(ctx, CreateParams{Code: "abc1234", URL: "https://other.com"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second create error = %v, want ErrDuplicate", err)
	}
}

func TestGetNotFound(t *testing.T) {
	s := newTestStore(t)

	if _, err := s.Get(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestIncrementClicks(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, CreateParams{Code: "abc1234", URL: "https://example.com"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.IncrementClicks(ctx, "abc1234"); err != nil {
		t.Fatalf("increment: %v", err)
	}

	link, err := s.Get(ctx, "abc1234")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if link.Clicks != 1 {
		t.Fatalf("clicks = %d, want 1", link.Clicks)
	}
}

func TestIncrementClicksNotFound(t *testing.T) {
	s := newTestStore(t)

	if err := s.IncrementClicks(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestConsumeExpired(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	past := time.Now().UTC().Add(-time.Minute)
	if err := s.Create(ctx, CreateParams{Code: "expired", URL: "https://example.com", ExpiresAt: &past}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Consume(ctx, "expired"); !errors.Is(err, ErrExpired) {
		t.Fatalf("consume error = %v, want ErrExpired", err)
	}
}

func TestConsumeLimit(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	limit := int64(2)
	if err := s.Create(ctx, CreateParams{Code: "limited", URL: "https://example.com", MaxClicks: &limit}); err != nil {
		t.Fatalf("create: %v", err)
	}

	for i := int64(1); i <= limit; i++ {
		link, err := s.Consume(ctx, "limited")
		if err != nil {
			t.Fatalf("consume %d: %v", i, err)
		}
		if link.Clicks != i {
			t.Fatalf("clicks = %d, want %d", link.Clicks, i)
		}
	}

	if _, err := s.Consume(ctx, "limited"); !errors.Is(err, ErrExhausted) {
		t.Fatalf("consume over limit error = %v, want ErrExhausted", err)
	}
}

func TestConsumeNotFound(t *testing.T) {
	s := newTestStore(t)

	if _, err := s.Consume(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error = %v, want ErrNotFound", err)
	}
}

func TestMigrateAddsColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")

	// Simulate a database created by an older version (no expires_at / max_clicks).
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE links (
		code TEXT PRIMARY KEY,
		url TEXT NOT NULL,
		created_at TEXT NOT NULL,
		clicks INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		t.Fatalf("create old schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO links (code, url, created_at) VALUES ('oldcode', 'https://example.com', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert old row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open migrated db: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	link, err := s.Get(context.Background(), "oldcode")
	if err != nil {
		t.Fatalf("get old row: %v", err)
	}
	if link.ExpiresAt != nil || link.MaxClicks != nil {
		t.Fatalf("expected nil expiry/max_clicks for old row, got %v %v", link.ExpiresAt, link.MaxClicks)
	}

	limit := int64(1)
	if err := s.Create(context.Background(), CreateParams{Code: "newcode", URL: "https://example.org", MaxClicks: &limit}); err != nil {
		t.Fatalf("create after migration: %v", err)
	}
}

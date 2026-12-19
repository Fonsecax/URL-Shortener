package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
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

	if err := s.Create(ctx, "abc1234", "https://example.com"); err != nil {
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
}

func TestCreateDuplicate(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, "abc1234", "https://example.com"); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := s.Create(ctx, "abc1234", "https://other.com"); !errors.Is(err, ErrDuplicate) {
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

	if err := s.Create(ctx, "abc1234", "https://example.com"); err != nil {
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

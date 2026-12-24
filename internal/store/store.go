package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrNotFound  = errors.New("link not found")
	ErrDuplicate = errors.New("link code already exists")
)

type Link struct {
	Code      string    `json:"code"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
	Clicks    int64     `json:"clicks"`
}

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}

	// SQLite allows a single writer. One connection keeps the behavior
	// predictable and avoids "database is locked" under concurrent requests.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}

	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}

	return s, nil
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS links (
			code       TEXT PRIMARY KEY,
			url        TEXT NOT NULL,
			created_at TEXT NOT NULL,
			clicks     INTEGER NOT NULL DEFAULT 0
		)
	`)
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Create(ctx context.Context, code, targetURL string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO links (code, url, created_at) VALUES (?, ?, ?)`,
		code, targetURL, time.Now().UTC().Format(time.RFC3339Nano),
	)
	if isConstraintViolation(err) {
		return ErrDuplicate
	}
	return err
}

// isConstraintViolation reports whether err is a SQLite constraint violation
// (the only constraint on the links table is its primary key, so this is a
// duplicate code). Uses the typed error code instead of matching the message.
func isConstraintViolation(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		return se.Code()&0xff == sqlite3.SQLITE_CONSTRAINT
	}
	return false
}

func (s *Store) Get(ctx context.Context, code string) (Link, error) {
	var (
		link      Link
		createdAt string
	)

	err := s.db.QueryRowContext(ctx,
		`SELECT code, url, created_at, clicks FROM links WHERE code = ?`, code,
	).Scan(&link.Code, &link.URL, &createdAt, &link.Clicks)

	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	if err != nil {
		return Link{}, err
	}

	link.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	return link, nil
}

func (s *Store) IncrementClicks(ctx context.Context, code string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE links SET clicks = clicks + 1 WHERE code = ?`, code)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}

	return nil
}

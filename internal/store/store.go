package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrNotFound  = errors.New("link not found")
	ErrDuplicate = errors.New("link code already exists")
	ErrExpired   = errors.New("link expired")
	ErrExhausted = errors.New("link click limit reached")
)

type Link struct {
	Code      string     `json:"code"`
	URL       string     `json:"url"`
	CreatedAt time.Time  `json:"created_at"`
	Clicks    int64      `json:"clicks"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	MaxClicks *int64     `json:"max_clicks,omitempty"`
}

// CreateParams carries the data needed to insert a new link.
type CreateParams struct {
	Code      string
	URL       string
	ExpiresAt *time.Time
	MaxClicks *int64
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
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS links (
			code       TEXT PRIMARY KEY,
			url        TEXT NOT NULL,
			created_at TEXT NOT NULL,
			clicks     INTEGER NOT NULL DEFAULT 0
		)
	`); err != nil {
		return err
	}

	// Columns added for expiration and click limits (existing databases).
	if err := s.ensureColumn("links", "expires_at", "INTEGER"); err != nil {
		return err
	}
	if err := s.ensureColumn("links", "max_clicks", "INTEGER"); err != nil {
		return err
	}
	return nil
}

// ensureColumn adds a column to a table if it does not already exist.
func (s *Store) ensureColumn(table, column, columnType string) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}

	found := false
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if strings.EqualFold(name, column) {
			found = true
		}
	}
	scanErr := rows.Err()
	rows.Close()
	if scanErr != nil {
		return scanErr
	}
	if found {
		return nil
	}

	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + columnType)
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Create(ctx context.Context, p CreateParams) error {
	var expiresAt any
	if p.ExpiresAt != nil {
		expiresAt = p.ExpiresAt.Unix()
	}
	var maxClicks any
	if p.MaxClicks != nil {
		maxClicks = *p.MaxClicks
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO links (code, url, created_at, expires_at, max_clicks) VALUES (?, ?, ?, ?, ?)`,
		p.Code, p.URL, time.Now().UTC().Format(time.RFC3339Nano), expiresAt, maxClicks,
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

// scanLink collects the standard link columns from a row.
func scanLink(sc interface{ Scan(...any) error }) (Link, error) {
	var (
		link      Link
		createdAt string
		expiresAt sql.NullInt64
		maxClicks sql.NullInt64
	)

	if err := sc.Scan(&link.Code, &link.URL, &createdAt, &link.Clicks, &expiresAt, &maxClicks); err != nil {
		return Link{}, err
	}

	link.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	if expiresAt.Valid {
		t := time.Unix(expiresAt.Int64, 0).UTC()
		link.ExpiresAt = &t
	}
	if maxClicks.Valid {
		v := maxClicks.Int64
		link.MaxClicks = &v
	}
	return link, nil
}

func (s *Store) Get(ctx context.Context, code string) (Link, error) {
	link, err := scanLink(s.db.QueryRowContext(ctx,
		`SELECT code, url, created_at, clicks, expires_at, max_clicks FROM links WHERE code = ?`, code,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	if err != nil {
		return Link{}, err
	}
	return link, nil
}

// Consume atomically increments the click count of an active link and returns
// it. It fails with ErrNotFound, ErrExpired or ErrExhausted when the link
// cannot be used.
func (s *Store) Consume(ctx context.Context, code string) (Link, error) {
	now := time.Now().UTC().Unix()
	link, err := scanLink(s.db.QueryRowContext(ctx, `
		UPDATE links
		SET clicks = clicks + 1
		WHERE code = ?
		  AND (expires_at IS NULL OR expires_at > ?)
		  AND (max_clicks IS NULL OR clicks < max_clicks)
		RETURNING code, url, created_at, clicks, expires_at, max_clicks
	`, code, now))
	if err == nil {
		return link, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Link{}, err
	}

	// The link could not be consumed; find out why.
	existing, getErr := s.Get(ctx, code)
	if getErr != nil {
		return Link{}, getErr
	}
	if existing.ExpiresAt != nil && !time.Now().UTC().Before(*existing.ExpiresAt) {
		return Link{}, ErrExpired
	}
	return Link{}, ErrExhausted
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

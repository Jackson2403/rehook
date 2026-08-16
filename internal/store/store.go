// Package store provides SQLite persistence for captured webhooks.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, no cgo required

	"github.com/Jackson2403/rehook/internal/model"
)

// Store wraps a SQLite database and exposes the persistence operations the
// rest of ReHook needs. It is safe for use from multiple goroutines (the
// SQLite driver serializes access internally).
type Store struct {
	db *sql.DB
}

// DefaultDBPath returns the default database location: ~/.rehook/data.db.
func DefaultDBPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".rehook", "data.db"), nil
}

// Open creates (if needed) and opens the SQLite database at path, ensuring
// the parent directory exists and the schema is applied.
func Open(path string) (*Store, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create db dir %s: %w", dir, err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}

	// Enforce serialized access to avoid "database is locked" under the
	// concurrent reads/writes between the server and the store.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(`PRAGMA journal_mode = WAL;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("set WAL mode: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}

	return &Store{db: db}, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS webhooks (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	method      TEXT NOT NULL,
	path        TEXT NOT NULL,
	headers     TEXT NOT NULL,
	body        TEXT NOT NULL,
	status      INTEGER NOT NULL,
	source      TEXT NOT NULL DEFAULT '',
	received_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_webhooks_received_at ON webhooks(received_at DESC);
`

// Close closes the underlying database.
func (s *Store) Close() error {
	return s.db.Close()
}

// Insert persists a webhook and returns its assigned ID.
func (s *Store) Insert(w model.Webhook) (int64, error) {
	headersJSON, err := json.Marshal(w.Headers)
	if err != nil {
		return 0, fmt.Errorf("marshal headers: %w", err)
	}

	res, err := s.db.Exec(
		`INSERT INTO webhooks (method, path, headers, body, status, source, received_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		w.Method, w.Path, string(headersJSON), w.Body, w.Status, w.Source,
		w.ReceivedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, fmt.Errorf("insert webhook: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

// List returns the most recent webhooks, newest first, limited to n rows and
// skipping offset rows (for pagination if the TUI grows a history view).
func (s *Store) List(limit, offset int) ([]model.Webhook, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	rows, err := s.db.Query(
		`SELECT id, method, path, headers, body, status, source, received_at
		 FROM webhooks ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	defer rows.Close()

	var out []model.Webhook
	for rows.Next() {
		var w model.Webhook
		var headersJSON, receivedAt string
		if err := rows.Scan(&w.ID, &w.Method, &w.Path, &headersJSON,
			&w.Body, &w.Status, &w.Source, &receivedAt); err != nil {
			return nil, fmt.Errorf("scan webhook: %w", err)
		}
		w.Headers = map[string][]string{}
		if err := json.Unmarshal([]byte(headersJSON), &w.Headers); err != nil {
			return nil, fmt.Errorf("unmarshal headers for id %d: %w", w.ID, err)
		}
		t, err := time.Parse(time.RFC3339Nano, receivedAt)
		if err != nil {
			// Tolerate slight timestamp drift rather than failing the list.
			t = time.Time{}
		}
		w.ReceivedAt = t
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate webhooks: %w", err)
	}
	return out, nil
}

// Get returns a single webhook by ID, or sql.ErrNoRows if it does not exist.
func (s *Store) Get(id int64) (model.Webhook, error) {
	var w model.Webhook
	var headersJSON, receivedAt string
	err := s.db.QueryRow(
		`SELECT id, method, path, headers, body, status, source, received_at
		 FROM webhooks WHERE id = ?`, id).
		Scan(&w.ID, &w.Method, &w.Path, &headersJSON,
			&w.Body, &w.Status, &w.Source, &receivedAt)
	if err != nil {
		return model.Webhook{}, err
	}
	w.Headers = map[string][]string{}
	if err := json.Unmarshal([]byte(headersJSON), &w.Headers); err != nil {
		return model.Webhook{}, fmt.Errorf("unmarshal headers for id %d: %w", w.ID, err)
	}
	t, err := time.Parse(time.RFC3339Nano, receivedAt)
	if err != nil {
		t = time.Time{}
	}
	w.ReceivedAt = t
	return w, nil
}

// Count returns the total number of stored webhooks.
func (s *Store) Count() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM webhooks`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count webhooks: %w", err)
	}
	return n, nil
}

package jandanpic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mookrs/fanbot/internal/jandan"
)

// EntryState describes the lifecycle state of a queued Entry.
type EntryState string

const (
	EntryPending EntryState = "pending"
	EntryDone    EntryState = "done"
)

// PictureState describes the lifecycle state of a single Picture within an Entry.
type PictureState string

const (
	PicturePending   PictureState = "pending"
	PictureSent      PictureState = "sent"
	PictureUncertain PictureState = "uncertain"
	PictureFailed    PictureState = "failed"
)

// Picture represents one publishable image belonging to a QueuedEntry.
type Picture struct {
	ID            int64
	EntryID       int64
	Seq           int
	Total         int
	URL           string
	NormalizedURL string
	State         PictureState
	StatusID      string
	Retries       int
	LastError     string
}

// QueuedEntry is an Entry stored in the persistent queue along with its Pictures.
type QueuedEntry struct {
	ID         int64
	Author     string
	Text       string
	OO         int
	XX         int
	CreatedAt  time.Time
	EnqueuedAt time.Time
	State      EntryState
	Pictures   []Picture
}

// Store persists queued Entries and per-Picture publishing state.
type Store interface {
	Enqueue(ctx context.Context, entry jandan.Entry) (bool, error)
	NextPendingEntry(ctx context.Context) (*QueuedEntry, error)
	MarkPictureSent(ctx context.Context, pictureID int64, statusID string) error
	MarkPictureTerminal(ctx context.Context, pictureID int64, state PictureState, lastErr string) error
	RecordPictureRetry(ctx context.Context, pictureID int64, lastErr string) (int, error)
	CompleteEntryIfDone(ctx context.Context, entryID int64) (bool, error)
	Close() error
}

// SQLiteStore implements Store backed by a local SQLite database.
type SQLiteStore struct {
	db *sql.DB
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS entries (
	queue_seq   INTEGER PRIMARY KEY AUTOINCREMENT,
	entry_id    INTEGER NOT NULL UNIQUE,
	author      TEXT NOT NULL DEFAULT '',
	text        TEXT NOT NULL DEFAULT '',
	oo          INTEGER NOT NULL DEFAULT 0,
	xx          INTEGER NOT NULL DEFAULT 0,
	posted_at   TEXT NOT NULL DEFAULT '',
	enqueued_at TEXT NOT NULL,
	state       TEXT NOT NULL DEFAULT 'pending'
);

CREATE TABLE IF NOT EXISTS pictures (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	entry_id       INTEGER NOT NULL REFERENCES entries(entry_id),
	seq            INTEGER NOT NULL,
	total          INTEGER NOT NULL,
	url            TEXT NOT NULL,
	normalized_url TEXT NOT NULL UNIQUE,
	state          TEXT NOT NULL DEFAULT 'pending',
	status_id      TEXT NOT NULL DEFAULT '',
	retries        INTEGER NOT NULL DEFAULT 0,
	last_error     TEXT NOT NULL DEFAULT '',
	updated_at     TEXT NOT NULL,
	UNIQUE(entry_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_entries_state_seq ON entries(state, queue_seq);
CREATE INDEX IF NOT EXISTS idx_pictures_entry_seq ON pictures(entry_id, seq);
`

// OpenSQLiteStore opens or initializes a SQLiteStore at dbPath.
func OpenSQLiteStore(ctx context.Context, dbPath string) (*SQLiteStore, error) {
	if dbPath == "" {
		return nil, errors.New("sqlite db path is empty")
	}
	if dbPath != ":memory:" {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// SQLite allows one writer at a time; a single pooled connection avoids SQLITE_BUSY under concurrent loops.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("apply sqlite pragma %q: %w", p, err)
		}
	}

	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init sqlite schema: %w", err)
	}

	return &SQLiteStore{db: db}, nil
}

// Close closes the underlying SQLite connection.
func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Enqueue inserts a scored Entry and its unseen Pictures atomically.
// It deduplicates by both Entry ID and normalized Picture URL.
// Returns (true, nil) if the Entry was queued, or (false, nil) if skipped as duplicate.
func (s *SQLiteStore) Enqueue(ctx context.Context, entry jandan.Entry) (bool, error) {
	if entry.ID <= 0 || len(entry.PictureURLs) == 0 {
		return false, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin enqueue tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM entries WHERE entry_id = ?`, entry.ID).Scan(&exists)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check existing entry %d: %w", entry.ID, err)
	}

	type candidatePic struct {
		url  string
		norm string
	}
	seenInBatch := make(map[string]struct{}, len(entry.PictureURLs))
	newPics := make([]candidatePic, 0, len(entry.PictureURLs))
	for _, rawURL := range entry.PictureURLs {
		norm := jandan.NormalizePictureURL(rawURL)
		if norm == "" {
			continue
		}
		if _, dup := seenInBatch[norm]; dup {
			continue
		}
		seenInBatch[norm] = struct{}{}

		var picExists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM pictures WHERE normalized_url = ?`, norm).Scan(&picExists)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("check existing picture url %q: %w", norm, err)
		}
		newPics = append(newPics, candidatePic{url: rawURL, norm: norm})
	}

	if len(newPics) == 0 {
		return false, nil
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	createdAt := ""
	if !entry.CreatedAt.IsZero() {
		createdAt = entry.CreatedAt.UTC().Format(time.RFC3339)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (entry_id, author, text, oo, xx, posted_at, enqueued_at, state)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ID, entry.Author, entry.Text, entry.OO, entry.XX, createdAt, now, string(EntryPending),
	); err != nil {
		return false, fmt.Errorf("insert entry %d: %w", entry.ID, err)
	}

	total := len(newPics)
	for i, pic := range newPics {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pictures (entry_id, seq, total, url, normalized_url, state, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			entry.ID, i+1, total, pic.url, pic.norm, string(PicturePending), now,
		); err != nil {
			return false, fmt.Errorf("insert picture %d/%d for entry %d: %w", i+1, total, entry.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit enqueue tx: %w", err)
	}
	return true, nil
}

// NextPendingEntry returns the oldest pending Entry in FIFO order along with all of its Pictures.
// Returns (nil, nil) when no pending entries exist.
func (s *SQLiteStore) NextPendingEntry(ctx context.Context) (*QueuedEntry, error) {
	var (
		e           QueuedEntry
		postedStr   string
		enqueuedStr string
		stateStr    string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT entry_id, author, text, oo, xx, posted_at, enqueued_at, state
		 FROM entries
		 WHERE state = ?
		 ORDER BY queue_seq ASC
		 LIMIT 1`,
		string(EntryPending),
	).Scan(&e.ID, &e.Author, &e.Text, &e.OO, &e.XX, &postedStr, &enqueuedStr, &stateStr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("query next pending entry: %w", err)
	}

	e.State = EntryState(stateStr)
	if postedStr != "" {
		if t, parseErr := time.Parse(time.RFC3339, postedStr); parseErr == nil {
			e.CreatedAt = t
		}
	}
	if t, parseErr := time.Parse(time.RFC3339Nano, enqueuedStr); parseErr == nil {
		e.EnqueuedAt = t
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, entry_id, seq, total, url, normalized_url, state, status_id, retries, last_error
		 FROM pictures
		 WHERE entry_id = ?
		 ORDER BY seq ASC`,
		e.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("query pictures for entry %d: %w", e.ID, err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var p Picture
		var pState string
		if err := rows.Scan(
			&p.ID, &p.EntryID, &p.Seq, &p.Total,
			&p.URL, &p.NormalizedURL, &pState,
			&p.StatusID, &p.Retries, &p.LastError,
		); err != nil {
			return nil, fmt.Errorf("scan picture for entry %d: %w", e.ID, err)
		}
		p.State = PictureState(pState)
		e.Pictures = append(e.Pictures, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pictures for entry %d: %w", e.ID, err)
	}

	return &e, nil
}

// MarkPictureSent marks a Picture as successfully posted with its Fanfou status ID.
func (s *SQLiteStore) MarkPictureSent(ctx context.Context, pictureID int64, statusID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE pictures
		 SET state = ?, status_id = ?, last_error = '', updated_at = ?
		 WHERE id = ?`,
		string(PictureSent), statusID, now, pictureID,
	)
	if err != nil {
		return fmt.Errorf("mark picture %d sent: %w", pictureID, err)
	}
	return checkRowsAffected(res, pictureID)
}

// MarkPictureTerminal marks a Picture as failed or uncertain so it will not be retried.
func (s *SQLiteStore) MarkPictureTerminal(ctx context.Context, pictureID int64, state PictureState, lastErr string) error {
	if state != PictureFailed && state != PictureUncertain {
		return fmt.Errorf("invalid terminal picture state: %q", state)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE pictures
		 SET state = ?, last_error = ?, updated_at = ?
		 WHERE id = ?`,
		string(state), lastErr, now, pictureID,
	)
	if err != nil {
		return fmt.Errorf("mark picture %d terminal %s: %w", pictureID, state, err)
	}
	return checkRowsAffected(res, pictureID)
}

// RecordPictureRetry increments a Picture's retry counter and records its latest error.
func (s *SQLiteStore) RecordPictureRetry(ctx context.Context, pictureID int64, lastErr string) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin retry tx for picture %d: %w", pictureID, err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE pictures
		 SET retries = retries + 1, last_error = ?, updated_at = ?
		 WHERE id = ?`,
		lastErr, now, pictureID,
	)
	if err != nil {
		return 0, fmt.Errorf("increment retry for picture %d: %w", pictureID, err)
	}
	if err := checkRowsAffected(res, pictureID); err != nil {
		return 0, err
	}

	var retries int
	if err := tx.QueryRowContext(ctx, `SELECT retries FROM pictures WHERE id = ?`, pictureID).Scan(&retries); err != nil {
		return 0, fmt.Errorf("read retries for picture %d: %w", pictureID, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit retry tx for picture %d: %w", pictureID, err)
	}
	return retries, nil
}

// CompleteEntryIfDone transitions an Entry to done when none of its Pictures remain pending.
func (s *SQLiteStore) CompleteEntryIfDone(ctx context.Context, entryID int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin complete tx for entry %d: %w", entryID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var remaining int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pictures WHERE entry_id = ? AND state = ?`,
		entryID, string(PicturePending),
	).Scan(&remaining); err != nil {
		return false, fmt.Errorf("count pending pictures for entry %d: %w", entryID, err)
	}
	if remaining > 0 {
		return false, nil
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE entries SET state = ? WHERE entry_id = ?`,
		string(EntryDone), entryID,
	); err != nil {
		return false, fmt.Errorf("mark entry %d done: %w", entryID, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit complete tx for entry %d: %w", entryID, err)
	}
	return true, nil
}

func checkRowsAffected(res sql.Result, pictureID int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected for picture %d: %w", pictureID, err)
	}
	if n == 0 {
		return fmt.Errorf("picture %d not found", pictureID)
	}
	return nil
}

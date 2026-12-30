// Package store owns the single-node SQLite database and its durable receipts.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

var (
	ErrAlreadyRunning      = AlreadyRunningError{}
	ErrIdempotencyConflict = errors.New("idempotency_conflict")
	ErrInvalidToken        = errors.New("invalid_token")
	ErrNotFound            = sql.ErrNoRows
	ErrAnswerAttribution   = errors.New("answer attribution is required for approval_requirement")
)

type AlreadyRunningError struct{}

func (AlreadyRunningError) Error() string { return "already_running" }

type AlreadyClosedError struct {
	Closed types.ClosedInfo
}

func (e *AlreadyClosedError) Error() string {
	if e.Closed.Surface != "" {
		return "not applied: already decided on " + e.Closed.Surface
	}
	return "not applied: already " + string(e.Closed.State)
}

type Options struct {
	DataDir   string
	CorpusDir string
	Node      string
	Clock     types.Clock
}

type Store struct {
	db        *sql.DB
	lock      *os.File
	clock     types.Clock
	node      string
	corpusDir string
	corpusMu  sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

func Open(ctx context.Context, opts Options) (_ *Store, err error) {
	if opts.Node == "" || opts.DataDir == "" {
		return nil, errors.New("node and data directory are required")
	}
	if opts.Clock == nil {
		opts.Clock = types.RealClock{}
	}
	dir, err := filepath.Abs(opts.DataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "acdm.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = lock.Close()
		}
	}()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("lock data directory: %w", err)
	}

	path := filepath.Join(dir, "acdm.sqlite")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path}
	dsn.RawQuery = url.Values{"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)", "synchronous(FULL)"}}.Encode()
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()
	// One connection serializes local writers, including read-then-update transactions.
	db.SetMaxOpenConns(1)
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return nil, err
	}
	if journal != "wal" {
		return nil, fmt.Errorf("SQLite returned journal mode %q, want wal", journal)
	}
	if err := transact(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version < 1 {
			if _, err := tx.ExecContext(ctx, `
				ALTER TABLE pending_answers ADD COLUMN remember TEXT NOT NULL DEFAULT '';
				ALTER TABLE pending_answers ADD COLUMN remember_days INTEGER NOT NULL DEFAULT 0;
				PRAGMA user_version=1;`); err != nil {
				return err
			}
		}
		if version < 2 {
			if _, err := tx.ExecContext(ctx, `
				ALTER TABLE precedents ADD COLUMN meta_json TEXT NOT NULL DEFAULT '{}';
				ALTER TABLE pending_answers ADD COLUMN allow_one_time INTEGER NOT NULL DEFAULT 0;
				PRAGMA user_version=2;`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("initialize store schema: %w", err)
	}
	return &Store{db: db, lock: lock, clock: opts.Clock, node: opts.Node, corpusDir: opts.CorpusDir}, nil
}

func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		// Keep the lock file in place so every process locks the same inode.
		s.closeErr = errors.Join(s.db.Close(), s.lock.Close())
	})
	return s.closeErr
}

type scanner interface {
	Scan(...any) error
}

func transact(ctx context.Context, db *sql.DB, apply func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func collect[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	var result []T
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

// Fixed-width UTC timestamps preserve chronological order and nanoseconds.
const timestampLayout = "2006-01-02T15:04:05.000000000Z"

func stamp(t time.Time) string { return t.UTC().Format(timestampLayout) }

func nullableStamp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return stamp(*t)
}

type scannedTime struct{ value *time.Time }

func (s *scannedTime) Scan(src any) error {
	if src == nil {
		s.value = nil
		return nil
	}
	raw, ok := src.(string)
	if !ok {
		return fmt.Errorf("unexpected timestamp type %T", src)
	}
	t, err := time.Parse(timestampLayout, raw)
	if err != nil {
		return err
	}
	s.value = &t
	return nil
}

func (s scannedTime) time() time.Time {
	if s.value == nil {
		return time.Time{}
	}
	return *s.value
}

func requireRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

const schema = `
CREATE TABLE IF NOT EXISTS escalations (
	id TEXT PRIMARY KEY, idempotency_key TEXT NOT NULL, project TEXT NOT NULL,
	mode TEXT NOT NULL, envelope_json TEXT NOT NULL, canonical_hash TEXT NOT NULL,
	state TEXT NOT NULL, judged_json TEXT, closed_json TEXT,
	created_at TEXT NOT NULL, updated_at TEXT NOT NULL, judged_at TEXT, closed_at TEXT,
	subject_key TEXT NOT NULL, asker_id TEXT NOT NULL, deadline TEXT,
	expires_at TEXT NOT NULL, corpus_written INTEGER NOT NULL DEFAULT 0, corpus_offset INTEGER,
	UNIQUE(project, idempotency_key)
);
CREATE INDEX IF NOT EXISTS escalations_expiry ON escalations(state, expires_at);
CREATE INDEX IF NOT EXISTS escalations_bounces ON escalations(project, subject_key, asker_id, closed_at);
CREATE TABLE IF NOT EXISTS deliveries (
	delivery_id TEXT PRIMARY KEY, escalation_id TEXT NOT NULL REFERENCES escalations(id),
	channel TEXT NOT NULL, chain_index INTEGER NOT NULL, status TEXT NOT NULL,
	handle TEXT NOT NULL, url TEXT NOT NULL, answer_token_hash TEXT NOT NULL,
	attempts INTEGER NOT NULL, next_retry_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS deliveries_escalation ON deliveries(escalation_id, chain_index);
CREATE INDEX IF NOT EXISTS deliveries_handle ON deliveries(channel, handle);
CREATE TABLE IF NOT EXISTS delivery_sends (
	delivery_id TEXT PRIMARY KEY REFERENCES deliveries(delivery_id) ON DELETE CASCADE,
	started_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS callbacks (
	callback_id TEXT PRIMARY KEY, escalation_id TEXT NOT NULL REFERENCES escalations(id),
	phase TEXT NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL,
	next_retry_at TEXT, last_error TEXT NOT NULL, payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS callbacks_due ON callbacks(status, next_retry_at);
CREATE TABLE IF NOT EXISTS pending_answers (
	delivery_id TEXT PRIMARY KEY, owner_node TEXT NOT NULL, escalation_id TEXT NOT NULL,
	choice TEXT NOT NULL, text TEXT NOT NULL, by TEXT NOT NULL, surface TEXT NOT NULL,
	recorded_at TEXT NOT NULL, forwarded_at TEXT
);
CREATE TABLE IF NOT EXISTS precedents (
	id TEXT PRIMARY KEY, project TEXT NOT NULL, classes_json TEXT NOT NULL,
	rule_text TEXT NOT NULL, created_by TEXT NOT NULL, created_at TEXT NOT NULL,
	expires_at TEXT, active INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS precedents_project ON precedents(project, active);
CREATE TABLE IF NOT EXISTS alerts (
	id TEXT PRIMARY KEY, condition TEXT NOT NULL, active INTEGER NOT NULL,
	last_alert_at TEXT, repeat_h INTEGER NOT NULL, object_ids_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

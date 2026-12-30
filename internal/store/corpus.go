package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Git-on-my-level/agent-condom/internal/types"
)

// AppendCorpus flushes persisted judgments into daily JSONL files. A durable
// byte offset lets a restart recognize a completed append or repair a partial
// last line without duplicating receipts.
func (s *Store) AppendCorpus(ctx context.Context) error {
	if s.corpusDir == "" {
		return nil
	}
	s.corpusMu.Lock()
	defer s.corpusMu.Unlock()
	if err := os.MkdirAll(s.corpusDir, 0700); err != nil {
		return err
	}
	for {
		var id string
		var at scannedTime
		var offset sql.NullInt64
		err := s.db.QueryRowContext(ctx, `SELECT id,judged_at,corpus_offset FROM escalations
			WHERE corpus_written=0 AND judged_at IS NOT NULL
            AND json_extract(CAST(judged_json AS TEXT),'$.outcome') <> 'hold'
			ORDER BY corpus_offset IS NULL, judged_at, rowid LIMIT 1`).Scan(&id, &at, &offset)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.appendJudgment(ctx, id, at.time(), offset); err != nil {
			return err
		}
	}
}

func (s *Store) appendJudgment(ctx context.Context, id string, at time.Time, offset sql.NullInt64) error {
	e, err := s.GetEscalation(ctx, id)
	if err != nil {
		return err
	}
	j := e.Judged
	if j == nil {
		return fmt.Errorf("escalation %s has no judgment", id)
	}
	entry := types.CorpusEntry{
		Guard: j.Override(), Envelope: e.Envelope, JudgeRaw: j.JudgeRaw, Decision: j.Outcome, Classes: j.Classes,
		ClassesRemoved: j.ClassesRemoved, Urgency: j.Urgency, Missing: j.Missing,
		EvaluatedAt: j.EvaluatedAt,
	}
	if j.Route != "" {
		entry.Route = &j.Route
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	path := filepath.Join(s.corpusDir, at.UTC().Format(time.DateOnly)+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	stat, err := f.Stat()
	if err != nil {
		return err
	}
	if offset.Valid && (offset.Int64 < 0 || stat.Size() < offset.Int64) {
		return errors.New("corpus truncated before reserved offset")
	}
	if !offset.Valid {
		offset.Int64 = stat.Size()
		if _, err := s.db.ExecContext(ctx, "UPDATE escalations SET corpus_offset=? WHERE id=?", offset.Int64, id); err != nil {
			return err
		}
	}

	existing := make([]byte, len(line))
	n, err := f.ReadAt(existing, offset.Int64)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !bytes.Equal(existing[:n], line[:n]) {
		return errors.New("corpus content changed at reserved offset")
	}
	if n < len(line) {
		if _, err := f.WriteAt(line[n:], offset.Int64+int64(n)); err != nil {
			return err
		}
	}
	closed = true
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	// Persist the directory entry before acknowledging the append in SQLite.
	dir, err := os.Open(s.corpusDir)
	if err != nil {
		return err
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE escalations SET corpus_written=1 WHERE id=?", id)
	return err
}

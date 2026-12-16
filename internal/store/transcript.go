package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// TranscriptEntry is one message of a task's run, stored as the JSON the
// caller gave.
type TranscriptEntry struct {
	TaskID    string
	Seq       int // counts up from 1 per task
	Data      json.RawMessage
	CreatedAt time.Time
}

// AppendTranscript adds entries to the end of a task's transcript in one
// transaction and returns them with their Seq and time set.
func (s *Store) AppendTranscript(ctx context.Context, taskID string, data []json.RawMessage) ([]TranscriptEntry, error) {
	entries := make([]TranscriptEntry, 0, len(data))
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var last int
		if err := tx.QueryRowContext(ctx,
			`SELECT coalesce(max(seq), 0) FROM transcript_entries WHERE task_id = ?`, taskID).Scan(&last); err != nil {
			return err
		}
		now := s.stamp()
		for i, d := range data {
			if !json.Valid(d) {
				return fmt.Errorf("entry %d is not valid JSON", i)
			}
			e := TranscriptEntry{TaskID: taskID, Seq: last + 1 + i, Data: d, CreatedAt: now}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO transcript_entries (task_id, seq, data, created_at) VALUES (?, ?, ?, ?)`,
				e.TaskID, e.Seq, string(e.Data), millis(now)); err != nil {
				return err
			}
			entries = append(entries, e)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("store: append transcript of task %s: %w", taskID, err)
	}
	return entries, nil
}

// Transcript returns a task's transcript in order.
func (s *Store) Transcript(ctx context.Context, taskID string) ([]TranscriptEntry, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT seq, data, created_at FROM transcript_entries WHERE task_id = ? ORDER BY seq`, taskID)
	if err != nil {
		return nil, fmt.Errorf("store: transcript of task %s: %w", taskID, err)
	}
	defer rows.Close()

	var entries []TranscriptEntry
	for rows.Next() {
		var (
			e       = TranscriptEntry{TaskID: taskID}
			data    string
			created int64
		)
		if err := rows.Scan(&e.Seq, &data, &created); err != nil {
			return nil, fmt.Errorf("store: transcript of task %s: %w", taskID, err)
		}
		e.Data = json.RawMessage(data)
		e.CreatedAt = fromMillis(created)
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: transcript of task %s: %w", taskID, err)
	}
	return entries, nil
}

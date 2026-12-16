package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ellie/internal/store/query"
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
	err := s.inTx(ctx, func(q *query.Queries) error {
		last, err := q.LastTranscriptSeq(ctx, taskID)
		if err != nil {
			return err
		}
		now := s.stamp()
		for i, d := range data {
			if !json.Valid(d) {
				return fmt.Errorf("entry %d is not valid JSON", i)
			}
			e := TranscriptEntry{TaskID: taskID, Seq: int(last) + 1 + i, Data: d, CreatedAt: now}
			err := q.AddTranscriptEntry(ctx, query.AddTranscriptEntryParams{
				TaskID:    e.TaskID,
				Seq:       int64(e.Seq),
				Data:      string(e.Data),
				CreatedAt: millis(now),
			})
			if err != nil {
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
	rows, err := s.r.Transcript(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("store: transcript of task %s: %w", taskID, err)
	}
	var entries []TranscriptEntry
	for _, row := range rows {
		entries = append(entries, TranscriptEntry{
			TaskID:    taskID,
			Seq:       int(row.Seq),
			Data:      json.RawMessage(row.Data),
			CreatedAt: fromMillis(row.CreatedAt),
		})
	}
	return entries, nil
}

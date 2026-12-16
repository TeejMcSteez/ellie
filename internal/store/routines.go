package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Routine is a routine's row. What a schedule means is decided by the
// routine package; the store keeps it as text.
type Routine struct {
	ID         string
	Name       string
	Schedule   string
	Prompt     string
	Agent      string
	Enabled    bool
	Since      time.Time // the next firing is the first one the schedule names after this
	LastTaskID string    // "" until the routine first fires
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// CreateRoutine stores r as a new routine. The store sets its ID and times,
// and ignores LastTaskID.
func (s *Store) CreateRoutine(ctx context.Context, r Routine) (Routine, error) {
	now := s.stamp()
	r.ID, r.LastTaskID, r.CreatedAt, r.UpdatedAt = newID("rtn"), "", now, now
	r.Since = r.Since.UTC().Truncate(time.Millisecond)
	_, err := s.write.ExecContext(ctx, `
		INSERT INTO routines (id, name, schedule, prompt, agent, enabled, since, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Name, r.Schedule, r.Prompt, r.Agent, r.Enabled, millis(r.Since), millis(now), millis(now))
	if err != nil {
		return Routine{}, fmt.Errorf("store: create routine: %w", err)
	}
	return r, nil
}

// UpdateRoutine replaces every field of the routine with r's ID but its
// creation time, and returns it as stored.
func (s *Store) UpdateRoutine(ctx context.Context, r Routine) (Routine, error) {
	now := s.stamp()
	res, err := s.write.ExecContext(ctx, `
		UPDATE routines SET name = ?, schedule = ?, prompt = ?, agent = ?, enabled = ?, since = ?,
			last_task_id = ?, updated_at = ?
		WHERE id = ?`,
		r.Name, r.Schedule, r.Prompt, r.Agent, r.Enabled, millis(r.Since), nullString(r.LastTaskID), millis(now), r.ID)
	if err != nil {
		return Routine{}, fmt.Errorf("store: update routine %s: %w", r.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return Routine{}, fmt.Errorf("store: update routine %s: %w", r.ID, err)
	} else if n == 0 {
		return Routine{}, fmt.Errorf("store: routine %s: %w", r.ID, ErrNotFound)
	}
	return s.Routine(ctx, r.ID)
}

// DeleteRoutine removes a routine. The tasks it started stay.
func (s *Store) DeleteRoutine(ctx context.Context, id string) error {
	res, err := s.write.ExecContext(ctx, `DELETE FROM routines WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete routine %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: delete routine %s: %w", id, err)
	} else if n == 0 {
		return fmt.Errorf("store: routine %s: %w", id, ErrNotFound)
	}
	return nil
}

// Routine returns the routine with the given ID.
func (s *Store) Routine(ctx context.Context, id string) (Routine, error) {
	r, err := scanRoutine(s.read.QueryRowContext(ctx, routineColumns+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Routine{}, fmt.Errorf("store: routine %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Routine{}, fmt.Errorf("store: routine %s: %w", id, err)
	}
	return r, nil
}

// Routines returns every routine, oldest first.
func (s *Store) Routines(ctx context.Context) ([]Routine, error) {
	rows, err := s.read.QueryContext(ctx, routineColumns+` ORDER BY created_at, rowid`)
	if err != nil {
		return nil, fmt.Errorf("store: list routines: %w", err)
	}
	defer rows.Close()
	var out []Routine
	for rows.Next() {
		r, err := scanRoutine(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list routines: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list routines: %w", err)
	}
	return out, nil
}

const routineColumns = `SELECT id, name, schedule, prompt, agent, enabled, since, last_task_id, created_at, updated_at FROM routines`

// scanRoutine reads one row selected with routineColumns.
func scanRoutine(row interface{ Scan(...any) error }) (Routine, error) {
	var (
		r                       Routine
		since, created, updated int64
		lastTask                sql.NullString
	)
	err := row.Scan(&r.ID, &r.Name, &r.Schedule, &r.Prompt, &r.Agent, &r.Enabled, &since, &lastTask, &created, &updated)
	r.Since, r.CreatedAt, r.UpdatedAt = fromMillis(since), fromMillis(created), fromMillis(updated)
	r.LastTaskID = lastTask.String
	return r, err
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ellie/internal/store/query"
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
	err := s.w.CreateRoutine(ctx, query.CreateRoutineParams{
		ID:        r.ID,
		Name:      r.Name,
		Schedule:  r.Schedule,
		Prompt:    r.Prompt,
		Agent:     r.Agent,
		Enabled:   boolInt(r.Enabled),
		Since:     millis(r.Since),
		CreatedAt: millis(now),
		UpdatedAt: millis(now),
	})
	if err != nil {
		return Routine{}, fmt.Errorf("store: create routine: %w", err)
	}
	return r, nil
}

// UpdateRoutine replaces every field of the routine with r's ID but its
// creation time, and returns it as stored.
func (s *Store) UpdateRoutine(ctx context.Context, r Routine) (Routine, error) {
	n, err := s.w.UpdateRoutine(ctx, query.UpdateRoutineParams{
		Name:       r.Name,
		Schedule:   r.Schedule,
		Prompt:     r.Prompt,
		Agent:      r.Agent,
		Enabled:    boolInt(r.Enabled),
		Since:      millis(r.Since),
		LastTaskID: nullString(r.LastTaskID),
		UpdatedAt:  millis(s.stamp()),
		ID:         r.ID,
	})
	if err != nil {
		return Routine{}, fmt.Errorf("store: update routine %s: %w", r.ID, err)
	}
	if n == 0 {
		return Routine{}, fmt.Errorf("store: routine %s: %w", r.ID, ErrNotFound)
	}
	return s.Routine(ctx, r.ID)
}

// DeleteRoutine removes a routine. The tasks it started stay.
func (s *Store) DeleteRoutine(ctx context.Context, id string) error {
	n, err := s.w.DeleteRoutine(ctx, id)
	if err != nil {
		return fmt.Errorf("store: delete routine %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("store: routine %s: %w", id, ErrNotFound)
	}
	return nil
}

// Routine returns the routine with the given ID.
func (s *Store) Routine(ctx context.Context, id string) (Routine, error) {
	row, err := s.r.Routine(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Routine{}, fmt.Errorf("store: routine %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Routine{}, fmt.Errorf("store: routine %s: %w", id, err)
	}
	return routine(row), nil
}

// Routines returns every routine, oldest first.
func (s *Store) Routines(ctx context.Context) ([]Routine, error) {
	rows, err := s.r.Routines(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: list routines: %w", err)
	}
	var out []Routine
	for _, row := range rows {
		out = append(out, routine(row))
	}
	return out, nil
}

func routine(row query.Routine) Routine {
	return Routine{
		ID:         row.ID,
		Name:       row.Name,
		Schedule:   row.Schedule,
		Prompt:     row.Prompt,
		Agent:      row.Agent,
		Enabled:    row.Enabled != 0,
		Since:      fromMillis(row.Since),
		LastTaskID: row.LastTaskID.String,
		CreatedAt:  fromMillis(row.CreatedAt),
		UpdatedAt:  fromMillis(row.UpdatedAt),
	}
}

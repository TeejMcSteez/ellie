package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ellie/internal/store/query"
)

// Delegation is the row of a task this gateway started on a gateway below
// it. Which states exist is decided by the task package; the store keeps
// the last one seen as text.
type Delegation struct {
	ID        string
	Path      string // the gateway that runs the task, relative to this one
	TaskID    string // the task's ID in that gateway
	Title     string
	Agent     string
	State     string
	Seen      time.Time // when the task last changed, by its gateway's clock; zero if not known
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateDelegation stores d as a new delegation. The store sets its ID and
// times.
func (s *Store) CreateDelegation(ctx context.Context, d Delegation) (Delegation, error) {
	now := s.stamp()
	d.ID, d.CreatedAt, d.UpdatedAt = newID("dlg"), now, now
	d.Seen = storedTime(d.Seen)
	err := s.w.CreateDelegation(ctx, query.CreateDelegationParams{
		ID:        d.ID,
		Path:      d.Path,
		TaskID:    d.TaskID,
		Title:     d.Title,
		Agent:     d.Agent,
		State:     d.State,
		SeenAt:    millisOrZero(d.Seen),
		CreatedAt: millis(now),
		UpdatedAt: millis(now),
	})
	if err != nil {
		return Delegation{}, fmt.Errorf("store: create delegation: %w", err)
	}
	return d, nil
}

// DelegationOf returns the delegation of the task with the given ID in the
// gateway at path.
func (s *Store) DelegationOf(ctx context.Context, path, taskID string) (Delegation, error) {
	row, err := s.r.DelegationOf(ctx, query.DelegationOfParams{Path: path, TaskID: taskID})
	if errors.Is(err, sql.ErrNoRows) {
		return Delegation{}, fmt.Errorf("store: delegation of %s in %s: %w", taskID, path, ErrNotFound)
	}
	if err != nil {
		return Delegation{}, fmt.Errorf("store: delegation of %s in %s: %w", taskID, path, err)
	}
	return delegation(row), nil
}

// RecentDelegations returns up to limit delegations, the most recently
// changed first.
func (s *Store) RecentDelegations(ctx context.Context, limit int) ([]Delegation, error) {
	rows, err := s.r.RecentDelegations(ctx, int64(limit))
	return delegations(rows, err)
}

// DelegationsNotIn returns the delegations whose state is none of states,
// which must not be empty, oldest first.
func (s *Store) DelegationsNotIn(ctx context.Context, states ...string) ([]Delegation, error) {
	rows, err := s.r.DelegationsNotIn(ctx, states)
	return delegations(rows, err)
}

// SetDelegationState moves a delegation from one state to another, records
// when the task changed by its gateway's clock, and returns it. It fails
// with ErrConflict if it is no longer in from, so that two callers who saw
// the same change cannot both act on it.
func (s *Store) SetDelegationState(ctx context.Context, id, from, to string, seen time.Time) (Delegation, error) {
	var d Delegation
	err := s.inTx(ctx, func(q *query.Queries) error {
		n, err := q.SetDelegationState(ctx, query.SetDelegationStateParams{
			To: to, SeenAt: millisOrZero(seen), UpdatedAt: millis(s.stamp()), ID: id, From: from,
		})
		if err != nil {
			return fmt.Errorf("store: update delegation %s: %w", id, err)
		}
		row, err := q.Delegation(ctx, id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("store: delegation %s: %w", id, ErrNotFound)
		case err != nil:
			return fmt.Errorf("store: delegation %s: %w", id, err)
		case n == 0:
			return fmt.Errorf("store: delegation %s is %s, not %s: %w", id, row.State, from, ErrConflict)
		}
		d = delegation(row)
		return nil
	})
	if err != nil {
		return Delegation{}, err
	}
	return d, nil
}

func delegations(rows []query.Delegation, err error) ([]Delegation, error) {
	if err != nil {
		return nil, fmt.Errorf("store: list delegations: %w", err)
	}
	var out []Delegation
	for _, row := range rows {
		out = append(out, delegation(row))
	}
	return out, nil
}

func delegation(row query.Delegation) Delegation {
	return Delegation{
		ID:        row.ID,
		Path:      row.Path,
		TaskID:    row.TaskID,
		Title:     row.Title,
		Agent:     row.Agent,
		State:     row.State,
		Seen:      fromMillisOrZero(row.SeenAt),
		CreatedAt: fromMillis(row.CreatedAt),
		UpdatedAt: fromMillis(row.UpdatedAt),
	}
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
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
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateDelegation stores d as a new delegation. The store sets its ID and
// times.
func (s *Store) CreateDelegation(ctx context.Context, d Delegation) (Delegation, error) {
	now := s.stamp()
	d.ID, d.CreatedAt, d.UpdatedAt = newID("dlg"), now, now
	_, err := s.write.ExecContext(ctx, `
		INSERT INTO delegations (id, path, task_id, title, agent, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Path, d.TaskID, d.Title, d.Agent, d.State, millis(now), millis(now))
	if err != nil {
		return Delegation{}, fmt.Errorf("store: create delegation: %w", err)
	}
	return d, nil
}

// DelegationOf returns the delegation of the task with the given ID in the
// gateway at path.
func (s *Store) DelegationOf(ctx context.Context, path, taskID string) (Delegation, error) {
	d, err := scanDelegation(s.read.QueryRowContext(ctx, delegationColumns+` WHERE path = ? AND task_id = ?`, path, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return Delegation{}, fmt.Errorf("store: delegation of %s in %s: %w", taskID, path, ErrNotFound)
	}
	if err != nil {
		return Delegation{}, fmt.Errorf("store: delegation of %s in %s: %w", taskID, path, err)
	}
	return d, nil
}

// RecentDelegations returns up to limit delegations, the most recently
// changed first.
func (s *Store) RecentDelegations(ctx context.Context, limit int) ([]Delegation, error) {
	return s.delegations(ctx, delegationColumns+` ORDER BY updated_at DESC, rowid DESC LIMIT ?`, limit)
}

// DelegationsNotIn returns the delegations whose state is none of states,
// which must not be empty, oldest first.
func (s *Store) DelegationsNotIn(ctx context.Context, states ...string) ([]Delegation, error) {
	args := make([]any, len(states))
	for i, st := range states {
		args[i] = st
	}
	where := ` WHERE state NOT IN (?` + strings.Repeat(", ?", len(states)-1) + `)`
	return s.delegations(ctx, delegationColumns+where+` ORDER BY created_at, rowid`, args...)
}

// SetDelegationState moves a delegation from one state to another and
// returns it. It fails with ErrConflict if it is no longer in from, so that
// two callers who saw the same change cannot both act on it.
func (s *Store) SetDelegationState(ctx context.Context, id, from, to string) (Delegation, error) {
	res, err := s.write.ExecContext(ctx,
		`UPDATE delegations SET state = ?, updated_at = ? WHERE id = ? AND state = ?`,
		to, millis(s.stamp()), id, from)
	if err != nil {
		return Delegation{}, fmt.Errorf("store: update delegation %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Delegation{}, fmt.Errorf("store: update delegation %s: %w", id, err)
	}
	d, err := scanDelegation(s.read.QueryRowContext(ctx, delegationColumns+` WHERE id = ?`, id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Delegation{}, fmt.Errorf("store: delegation %s: %w", id, ErrNotFound)
	case err != nil:
		return Delegation{}, fmt.Errorf("store: delegation %s: %w", id, err)
	case n == 0:
		return Delegation{}, fmt.Errorf("store: delegation %s is %s, not %s: %w", id, d.State, from, ErrConflict)
	}
	return d, nil
}

func (s *Store) delegations(ctx context.Context, query string, args ...any) ([]Delegation, error) {
	rows, err := s.read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list delegations: %w", err)
	}
	defer rows.Close()
	var out []Delegation
	for rows.Next() {
		d, err := scanDelegation(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list delegations: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list delegations: %w", err)
	}
	return out, nil
}

const delegationColumns = `SELECT id, path, task_id, title, agent, state, created_at, updated_at FROM delegations`

func scanDelegation(row interface{ Scan(...any) error }) (Delegation, error) {
	var d Delegation
	var created, updated int64
	if err := row.Scan(&d.ID, &d.Path, &d.TaskID, &d.Title, &d.Agent, &d.State, &created, &updated); err != nil {
		return Delegation{}, err
	}
	d.CreatedAt, d.UpdatedAt = fromMillis(created), fromMillis(updated)
	return d, nil
}

package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ellie/internal/store"
)

// TopicDelegationUpdated is published when a delegation is recorded or its
// state changes. Its data is the Delegation as it stands after the change.
const TopicDelegationUpdated = "delegation.updated"

// Delegation is a task this gateway started on a gateway below it. The task
// lives and runs there; this gateway keeps the record so that it can tell
// the conversation that asked for it when it finishes.
type Delegation struct {
	ID        string    `json:"id"`
	Gateway   string    `json:"gateway"` // the path of the gateway that runs it, relative to this one
	TaskID    string    `json:"taskId"`  // the task's ID in that gateway
	Title     string    `json:"title"`
	Agent     string    `json:"agent"`
	State     State     `json:"state"` // as last seen
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Delegate records t, a task just created on the gateway at path, and
// publishes delegation.updated.
func (s *Service) Delegate(ctx context.Context, path string, t Task) (Delegation, error) {
	row, err := s.store.CreateDelegation(ctx, store.Delegation{
		Path: path, TaskID: t.ID, Title: t.Title, Agent: t.Agent, State: string(t.State),
	})
	if err != nil {
		return Delegation{}, fmt.Errorf("task: %w", err)
	}
	return s.publishDelegation(row)
}

// Delegations returns up to limit delegations, the most recently changed
// first, with the same limits as Recent.
func (s *Service) Delegations(ctx context.Context, limit int) ([]Delegation, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	rows, err := s.store.RecentDelegations(ctx, min(limit, MaxLimit))
	return fromStoreDelegations(rows, err)
}

// OpenDelegations returns the delegations whose task was last seen
// unfinished, oldest first.
func (s *Service) OpenDelegations(ctx context.Context) ([]Delegation, error) {
	rows, err := s.store.DelegationsNotIn(ctx, string(Done), string(Failed), string(Canceled))
	return fromStoreDelegations(rows, err)
}

// Track records that t, a task on the gateway at path, is now in t.State,
// and publishes delegation.updated. It reports whether this call made the
// change: not if the task was never delegated from here, its record already
// shows that state or a final one, or another caller recorded it first. So
// of several callers who see a task finish, exactly one is told it did.
func (s *Service) Track(ctx context.Context, path string, t Task) (Delegation, bool, error) {
	row, err := s.store.DelegationOf(ctx, path, t.ID)
	if errors.Is(err, store.ErrNotFound) {
		return Delegation{}, false, nil
	}
	if err != nil {
		return Delegation{}, false, fmt.Errorf("task: %w", err)
	}
	if row.State == string(t.State) || State(row.State).Final() {
		return fromStoreDelegation(row), false, nil
	}
	row, err = s.store.SetDelegationState(ctx, row.ID, row.State, string(t.State))
	if errors.Is(err, store.ErrConflict) {
		return Delegation{}, false, nil
	}
	if err != nil {
		return Delegation{}, false, fmt.Errorf("task: %w", err)
	}
	d, err := s.publishDelegation(row)
	return d, err == nil, err
}

func (s *Service) publishDelegation(row store.Delegation) (Delegation, error) {
	d := fromStoreDelegation(row)
	if err := s.bus.Publish(TopicDelegationUpdated, d); err != nil {
		return Delegation{}, err
	}
	return d, nil
}

func fromStoreDelegation(row store.Delegation) Delegation {
	return Delegation{
		ID: row.ID, Gateway: row.Path, TaskID: row.TaskID, Title: row.Title, Agent: row.Agent,
		State: State(row.State), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func fromStoreDelegations(rows []store.Delegation, err error) ([]Delegation, error) {
	if err != nil {
		return nil, fmt.Errorf("task: %w", err)
	}
	out := make([]Delegation, len(rows))
	for i, row := range rows {
		out[i] = fromStoreDelegation(row)
	}
	return out, nil
}

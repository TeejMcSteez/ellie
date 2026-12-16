package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ellie/internal/protocol"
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
		Path: path, TaskID: t.ID, Title: t.Title, Agent: t.Agent, State: string(t.State), Seen: t.UpdatedAt,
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

// DelegationOf returns the record of the task with the given ID that this
// gateway started on the gateway at path, or a not_found error.
func (s *Service) DelegationOf(ctx context.Context, path, id string) (Delegation, error) {
	row, err := s.store.DelegationOf(ctx, path, id)
	if errors.Is(err, store.ErrNotFound) {
		return Delegation{}, protocol.Errorf(protocol.CodeNotFound, "no task %s on gateway %s was started from here", id, path)
	}
	if err != nil {
		return Delegation{}, fmt.Errorf("task: %w", err)
	}
	return fromStoreDelegation(row), nil
}

// OpenDelegations returns the delegations whose task was last seen queued,
// running or blocked, oldest first: those whose task may still change
// without this gateway asking it to.
func (s *Service) OpenDelegations(ctx context.Context) ([]Delegation, error) {
	rows, err := s.store.DelegationsNotIn(ctx, string(Done), string(Failed), string(Canceled))
	return fromStoreDelegations(rows, err)
}

// trackAttempts bounds how often Track reads a record again after another
// caller changed it first.
const trackAttempts = 3

// Track records that t, a task on the gateway at path, is now in t.State,
// and publishes delegation.updated. It reports whether this call made the
// change. It does not if the task was never delegated from here, its record
// already shows that state, or the record holds a newer change than t, by
// t.UpdatedAt on that gateway's clock; so an old report that arrives late
// changes nothing, and of several callers who see a task finish, exactly
// one is told it did. A t with a zero UpdatedAt, such as one made up for a
// task its gateway no longer has, counts as the newest.
func (s *Service) Track(ctx context.Context, path string, t Task) (Delegation, bool, error) {
	for range trackAttempts {
		row, err := s.store.DelegationOf(ctx, path, t.ID)
		if errors.Is(err, store.ErrNotFound) {
			return Delegation{}, false, nil
		}
		if err != nil {
			return Delegation{}, false, fmt.Errorf("task: %w", err)
		}
		if row.State == string(t.State) || (!t.UpdatedAt.IsZero() && t.UpdatedAt.Before(row.Seen)) {
			return fromStoreDelegation(row), false, nil
		}
		row, err = s.store.SetDelegationState(ctx, row.ID, row.State, string(t.State), t.UpdatedAt)
		if errors.Is(err, store.ErrConflict) {
			continue // another caller changed it first; its change may be older than t
		}
		if err != nil {
			return Delegation{}, false, fmt.Errorf("task: %w", err)
		}
		d, err := s.publishDelegation(row)
		return d, err == nil, err
	}
	return Delegation{}, false, nil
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

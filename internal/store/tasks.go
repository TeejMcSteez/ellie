package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ellie/internal/store/query"
)

// Task is a task's row. Which states exist and which moves between them are
// allowed is decided by the task package, not here.
type Task struct {
	ID        string
	Title     string
	Brief     string
	Agent     string
	ThreadID  string
	State     string
	Report    string
	Steps     []Step
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Step is one line of a task's plan.
type Step struct {
	Text string
	Done bool
}

// NewTask is what CreateTask needs; the store sets the ID and times.
type NewTask struct {
	Title    string
	Brief    string
	Agent    string
	ThreadID string
	State    string
}

// CreateTask stores a new task with no steps. Its thread must exist.
func (s *Store) CreateTask(ctx context.Context, in NewTask) (Task, error) {
	now := s.stamp()
	t := Task{
		ID:        newID("tsk"),
		Title:     in.Title,
		Brief:     in.Brief,
		Agent:     in.Agent,
		ThreadID:  in.ThreadID,
		State:     in.State,
		CreatedAt: now,
		UpdatedAt: now,
	}
	err := s.w.CreateTask(ctx, query.CreateTaskParams{
		ID:        t.ID,
		Title:     t.Title,
		Brief:     t.Brief,
		Agent:     t.Agent,
		ThreadID:  t.ThreadID,
		State:     t.State,
		CreatedAt: millis(now),
		UpdatedAt: millis(now),
	})
	if err != nil {
		return Task{}, fmt.Errorf("store: create task: %w", err)
	}
	return t, nil
}

// Task returns the task with the given ID, steps included.
func (s *Store) Task(ctx context.Context, id string) (Task, error) {
	// One transaction, so that the steps match the row.
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Task{}, fmt.Errorf("store: task %s: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // read-only; nothing to undo
	return getTask(ctx, s.r.WithTx(tx), id)
}

func getTask(ctx context.Context, q *query.Queries, id string) (Task, error) {
	row, err := q.Task(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, fmt.Errorf("store: task %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Task{}, fmt.Errorf("store: task %s: %w", id, err)
	}
	steps, err := q.TaskSteps(ctx, id)
	if err != nil {
		return Task{}, fmt.Errorf("store: steps of task %s: %w", id, err)
	}
	t := Task{
		ID:        row.ID,
		Title:     row.Title,
		Brief:     row.Brief,
		Agent:     row.Agent,
		ThreadID:  row.ThreadID,
		State:     row.State,
		Report:    row.Report,
		CreatedAt: fromMillis(row.CreatedAt),
		UpdatedAt: fromMillis(row.UpdatedAt),
	}
	for _, st := range steps {
		t.Steps = append(t.Steps, Step{Text: st.Text, Done: st.Done != 0})
	}
	return t, nil
}

// TasksInState returns the tasks in the given state, oldest first.
func (s *Store) TasksInState(ctx context.Context, state string) ([]Task, error) {
	ids, err := s.r.TaskIDsInState(ctx, state)
	if err != nil {
		return nil, fmt.Errorf("store: list tasks: %w", err)
	}
	return s.tasks(ctx, ids)
}

// RecentTasks returns up to limit tasks, the most recently changed first.
func (s *Store) RecentTasks(ctx context.Context, limit int) ([]Task, error) {
	ids, err := s.r.RecentTaskIDs(ctx, int64(limit))
	if err != nil {
		return nil, fmt.Errorf("store: list tasks: %w", err)
	}
	return s.tasks(ctx, ids)
}

// tasks reads each task in ids, in order.
func (s *Store) tasks(ctx context.Context, ids []string) ([]Task, error) {
	tasks := make([]Task, 0, len(ids))
	for _, id := range ids {
		t, err := s.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// SetTaskState moves a task from one state to another, failing with
// ErrConflict if it is no longer in from. This lets two callers race to move
// the same task without one silently undoing the other.
func (s *Store) SetTaskState(ctx context.Context, id, from, to string) (Task, error) {
	return s.setState(ctx, id, from, to, func(q *query.Queries, now int64) (int64, error) {
		return q.SetTaskState(ctx, query.SetTaskStateParams{To: to, UpdatedAt: now, ID: id, From: from})
	})
}

// FinishTask is SetTaskState that also sets the task's final report, in
// the same write.
func (s *Store) FinishTask(ctx context.Context, id, from, to, report string) (Task, error) {
	return s.setState(ctx, id, from, to, func(q *query.Queries, now int64) (int64, error) {
		return q.FinishTask(ctx, query.FinishTaskParams{To: to, Report: report, UpdatedAt: now, ID: id, From: from})
	})
}

// setState runs update, which changes the task only if it is in from and
// says how many rows it changed, and returns the task as it stands
// afterwards.
func (s *Store) setState(ctx context.Context, id, from, to string, update func(q *query.Queries, now int64) (int64, error)) (Task, error) {
	var t Task
	err := s.inTx(ctx, func(q *query.Queries) error {
		n, err := update(q, millis(s.stamp()))
		if err != nil {
			return fmt.Errorf("store: task %s to %s: %w", id, to, err)
		}
		if t, err = getTask(ctx, q, id); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("store: task %s is %s, not %s: %w", id, t.State, from, ErrConflict)
		}
		return nil
	})
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

// SetTaskSteps replaces a task's steps.
func (s *Store) SetTaskSteps(ctx context.Context, id string, steps []Step) (Task, error) {
	return s.updateTask(ctx, id, func(q *query.Queries, now int64) error {
		if err := q.DeleteTaskSteps(ctx, id); err != nil {
			return err
		}
		for i, st := range steps {
			err := q.AddTaskStep(ctx, query.AddTaskStepParams{TaskID: id, Position: int64(i), Text: st.Text, Done: boolInt(st.Done)})
			if err != nil {
				return err
			}
		}
		return q.TouchTask(ctx, query.TouchTaskParams{UpdatedAt: now, ID: id})
	})
}

// updateTask runs change in a transaction after checking that the task
// exists, and returns the task as it stands afterwards.
func (s *Store) updateTask(ctx context.Context, id string, change func(q *query.Queries, now int64) error) (Task, error) {
	var t Task
	err := s.inTx(ctx, func(q *query.Queries) error {
		exists, err := q.TaskExists(ctx, id)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("store: task %s: %w", id, ErrNotFound)
		}
		if err := change(q, millis(s.stamp())); err != nil {
			return fmt.Errorf("store: update task %s: %w", id, err)
		}
		t, err = getTask(ctx, q, id)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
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
	_, err := s.write.ExecContext(ctx, `
		INSERT INTO tasks (id, title, brief, agent, thread_id, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Title, t.Brief, t.Agent, t.ThreadID, t.State, millis(now), millis(now))
	if err != nil {
		return Task{}, fmt.Errorf("store: create task: %w", err)
	}
	return t, nil
}

// Task returns the task with the given ID, steps included.
func (s *Store) Task(ctx context.Context, id string) (Task, error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Task{}, fmt.Errorf("store: task %s: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // read-only; nothing to undo
	return getTask(ctx, tx, id)
}

// querier is what getTask needs from *sql.DB and *sql.Tx.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func getTask(ctx context.Context, q querier, id string) (Task, error) {
	var (
		t                Task
		created, updated int64
	)
	err := q.QueryRowContext(ctx, `
		SELECT id, title, brief, agent, thread_id, state, report, created_at, updated_at
		FROM tasks WHERE id = ?`, id).
		Scan(&t.ID, &t.Title, &t.Brief, &t.Agent, &t.ThreadID, &t.State, &t.Report, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, fmt.Errorf("store: task %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Task{}, fmt.Errorf("store: task %s: %w", id, err)
	}
	t.CreatedAt, t.UpdatedAt = fromMillis(created), fromMillis(updated)

	rows, err := q.QueryContext(ctx, `SELECT text, done FROM task_steps WHERE task_id = ? ORDER BY position`, id)
	if err != nil {
		return Task{}, fmt.Errorf("store: steps of task %s: %w", id, err)
	}
	defer rows.Close()
	for rows.Next() {
		var st Step
		if err := rows.Scan(&st.Text, &st.Done); err != nil {
			return Task{}, fmt.Errorf("store: steps of task %s: %w", id, err)
		}
		t.Steps = append(t.Steps, st)
	}
	if err := rows.Err(); err != nil {
		return Task{}, fmt.Errorf("store: steps of task %s: %w", id, err)
	}
	return t, nil
}

// TasksInState returns the tasks in the given state, oldest first.
func (s *Store) TasksInState(ctx context.Context, state string) ([]Task, error) {
	return s.tasks(ctx, `SELECT id FROM tasks WHERE state = ? ORDER BY created_at, rowid`, state)
}

// RecentTasks returns up to limit tasks, the most recently changed first.
func (s *Store) RecentTasks(ctx context.Context, limit int) ([]Task, error) {
	return s.tasks(ctx, `SELECT id FROM tasks ORDER BY updated_at DESC, rowid DESC LIMIT ?`, limit)
}

// tasks runs query, which selects task IDs, and reads each task in order.
func (s *Store) tasks(ctx context.Context, query string, args ...any) ([]Task, error) {
	rows, err := s.read.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list tasks: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: list tasks: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list tasks: %w", err)
	}
	rows.Close() // free the connection before reading each task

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
	return s.setState(ctx, id, from, to, `UPDATE tasks SET state = ?, updated_at = ? WHERE id = ? AND state = ?`,
		to, millis(s.stamp()), id, from)
}

// FinishTask is SetTaskState that also sets the task's final report, in
// the same write.
func (s *Store) FinishTask(ctx context.Context, id, from, to, report string) (Task, error) {
	return s.setState(ctx, id, from, to, `UPDATE tasks SET state = ?, report = ?, updated_at = ? WHERE id = ? AND state = ?`,
		to, report, millis(s.stamp()), id, from)
}

// setState runs update, which changes the task only if it is in from, and
// returns the task as it stands afterwards.
func (s *Store) setState(ctx context.Context, id, from, to, update string, args ...any) (Task, error) {
	var t Task
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, update, args...)
		if err != nil {
			return fmt.Errorf("store: task %s to %s: %w", id, to, err)
		}
		if t, err = getTask(ctx, tx, id); err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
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
	return s.updateTask(ctx, id, func(tx *sql.Tx, now int64) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_steps WHERE task_id = ?`, id); err != nil {
			return err
		}
		for i, st := range steps {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO task_steps (task_id, position, text, done) VALUES (?, ?, ?, ?)`,
				id, i, st.Text, st.Done); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, now, id)
		return err
	})
}

// updateTask runs change in a transaction after checking that the task
// exists, and returns the task as it stands afterwards.
func (s *Store) updateTask(ctx context.Context, id string, change func(tx *sql.Tx, now int64) error) (Task, error) {
	var t Task
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = ?)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("store: task %s: %w", id, ErrNotFound)
		}
		if err := change(tx, millis(s.stamp())); err != nil {
			return fmt.Errorf("store: update task %s: %w", id, err)
		}
		var err error
		t, err = getTask(ctx, tx, id)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

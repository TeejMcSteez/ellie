// Package task owns a gateway's tasks: which states a task can be in, which
// moves between them are legal, and each task's steps, report and run
// transcript. Like chat, it stores a change before publishing it.
//
// task imports store, bus and protocol. It does not start runs; the caller
// that moves a task to working is the one that runs it.
package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/store"
)

// Event topics published by this package. Each event's data is the Task as
// it stands after the change.
const (
	TopicCreated = "task.created"
	TopicUpdated = "task.updated"
)

// State is where a task stands.
type State string

// The states of a task.
const (
	Queued     State = "queued"      // waiting for a free run slot
	Working    State = "working"     // an agent is running it
	NeedsInput State = "needs_input" // its run waits for a person to approve a tool call
	Blocked    State = "blocked"     // its agent asked a question; Report holds it
	Done       State = "done"        // finished; Report holds the result
	Failed     State = "failed"      // stopped by an error; Report says what went wrong
	Canceled   State = "canceled"    // stopped by a person
)

// moves lists the legal moves out of each state. A follow-up queues a
// blocked, done or failed task again; Canceled is final.
var moves = map[State][]State{
	Queued:     {Working, Failed, Canceled},
	Working:    {NeedsInput, Blocked, Done, Failed, Canceled},
	NeedsInput: {Working, Failed, Canceled},
	Blocked:    {Queued, Canceled},
	Done:       {Queued},
	Failed:     {Queued},
}

// CanMove reports whether a task may move from one state to another.
func CanMove(from, to State) bool {
	return slices.Contains(moves[from], to)
}

// Stopped reports whether a task in state s has no run going or waiting to
// start, so its report says where it stands: blocked, done, failed or
// canceled.
func (s State) Stopped() bool {
	return s == Blocked || s == Done || s == Failed || s == Canceled
}

// Step is one line of a task's plan.
type Step struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

// Task is a piece of work given to one agent, with its own thread.
type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Brief     string    `json:"brief"`
	Agent     string    `json:"agent"` // the name of the agent that runs it
	ThreadID  string    `json:"threadId"`
	State     State     `json:"state"`
	Steps     []Step    `json:"steps"`
	Report    string    `json:"report,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// CreateInput is a new task. Its thread must already exist.
type CreateInput struct {
	Title    string
	Brief    string
	Agent    string
	ThreadID string
}

// Service creates, reads and moves tasks.
type Service struct {
	store *store.Store
	bus   *bus.Bus
}

// New returns a Service that keeps tasks in st and publishes on b.
func New(st *store.Store, b *bus.Bus) *Service {
	return &Service{store: st, bus: b}
}

// Create stores a queued task and publishes task.created.
func (s *Service) Create(ctx context.Context, in CreateInput) (Task, error) {
	fields := []struct{ name, value string }{
		{"title", in.Title}, {"brief", in.Brief}, {"agent", in.Agent}, {"thread", in.ThreadID},
	}
	for _, f := range fields {
		if strings.TrimSpace(f.value) == "" {
			return Task{}, protocol.Errorf(protocol.CodeBadRequest, "task %s is empty", f.name)
		}
	}
	row, err := s.store.CreateTask(ctx, store.NewTask{
		Title: in.Title, Brief: in.Brief, Agent: in.Agent, ThreadID: in.ThreadID, State: string(Queued),
	})
	if err != nil {
		return Task{}, fmt.Errorf("task: %w", err)
	}
	return s.publish(TopicCreated, row)
}

// Get returns the task with the given ID, or a not_found error.
func (s *Service) Get(ctx context.Context, id string) (Task, error) {
	row, err := s.store.Task(ctx, id)
	if err != nil {
		return Task{}, storeErr(id, err)
	}
	return fromStore(row), nil
}

// DefaultLimit and MaxLimit bound how many tasks Recent returns.
const (
	DefaultLimit = 100
	MaxLimit     = 500
)

// Recent returns up to limit tasks, the most recently changed first. A
// limit of 0 or less means DefaultLimit; more than MaxLimit means MaxLimit.
func (s *Service) Recent(ctx context.Context, limit int) ([]Task, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	rows, err := s.store.RecentTasks(ctx, limit)
	return fromStoreAll(rows, err)
}

// InState returns the tasks in state, oldest first.
func (s *Service) InState(ctx context.Context, state State) ([]Task, error) {
	rows, err := s.store.TasksInState(ctx, string(state))
	return fromStoreAll(rows, err)
}

// Transition moves a task to another state and publishes task.updated. It
// fails with conflict if the move is not legal from the task's state, or if
// another caller moved the task at the same time.
func (s *Service) Transition(ctx context.Context, id string, to State) (Task, error) {
	return s.move(ctx, id, to, func(from State) (store.Task, error) {
		return s.store.SetTaskState(ctx, id, string(from), string(to))
	})
}

// Finish stops a task in to, one of the states that Stopped reports, with
// its report, and publishes task.updated. It fails like Transition.
func (s *Service) Finish(ctx context.Context, id string, to State, report string) (Task, error) {
	if !to.Stopped() {
		return Task{}, fmt.Errorf("task: finish %s in state %s, in which a task does not stop", id, to)
	}
	return s.move(ctx, id, to, func(from State) (store.Task, error) {
		return s.store.FinishTask(ctx, id, string(from), string(to), report)
	})
}

func (s *Service) move(ctx context.Context, id string, to State, write func(from State) (store.Task, error)) (Task, error) {
	current, err := s.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if !CanMove(current.State, to) {
		return Task{}, protocol.Errorf(protocol.CodeConflict, "task %s is %s and cannot become %s", id, current.State, to)
	}
	row, err := write(current.State)
	if err != nil {
		return Task{}, storeErr(id, err)
	}
	return s.publish(TopicUpdated, row)
}

// SetSteps replaces the steps of a task that has not stopped, and publishes
// task.updated.
func (s *Service) SetSteps(ctx context.Context, id string, steps []Step) (Task, error) {
	current, err := s.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if current.State.Stopped() {
		return Task{}, protocol.Errorf(protocol.CodeConflict, "task %s is %s; its steps change only while it runs", id, current.State)
	}
	rows := make([]store.Step, len(steps))
	for i, st := range steps {
		rows[i] = store.Step(st)
	}
	row, err := s.store.SetTaskSteps(ctx, id, rows)
	if err != nil {
		return Task{}, storeErr(id, err)
	}
	return s.publish(TopicUpdated, row)
}

// Transcript returns the messages of a task's runs, one JSON value each, in
// order.
func (s *Service) Transcript(ctx context.Context, id string) ([]json.RawMessage, error) {
	entries, err := s.store.Transcript(ctx, id)
	if err != nil {
		return nil, storeErr(id, err)
	}
	data := make([]json.RawMessage, len(entries))
	for i, e := range entries {
		data[i] = e.Data
	}
	return data, nil
}

// AppendTranscript adds messages to the end of a task's transcript.
func (s *Service) AppendTranscript(ctx context.Context, id string, data []json.RawMessage) error {
	if _, err := s.store.AppendTranscript(ctx, id, data); err != nil {
		return storeErr(id, err)
	}
	return nil
}

func (s *Service) publish(topic string, row store.Task) (Task, error) {
	t := fromStore(row)
	if err := s.bus.Publish(topic, t); err != nil {
		return Task{}, err
	}
	return t, nil
}

// storeErr turns the store's sentinel errors into errors a caller can show.
func storeErr(id string, err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return protocol.Errorf(protocol.CodeNotFound, "task %s not found", id)
	case errors.Is(err, store.ErrConflict):
		return protocol.Errorf(protocol.CodeConflict, "task %s changed at the same time; try again", id)
	default:
		return fmt.Errorf("task: %w", err)
	}
}

func fromStore(row store.Task) Task {
	steps := make([]Step, len(row.Steps))
	for i, st := range row.Steps {
		steps[i] = Step(st)
	}
	return Task{
		ID: row.ID, Title: row.Title, Brief: row.Brief, Agent: row.Agent, ThreadID: row.ThreadID,
		State: State(row.State), Steps: steps, Report: row.Report,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

func fromStoreAll(rows []store.Task, err error) ([]Task, error) {
	if err != nil {
		return nil, fmt.Errorf("task: %w", err)
	}
	tasks := make([]Task, len(rows))
	for i, row := range rows {
		tasks[i] = fromStore(row)
	}
	return tasks, nil
}

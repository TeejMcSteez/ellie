// Package routine owns a gateway's routines: agents it starts on a schedule.
// A firing starts an ordinary task, so its run, thread, approvals and report
// behave like any other task's. Scheduled runs never count as your approval:
// a tool that needs it waits for you.
//
// Schedules are cron expressions in the gateway's time zone. A firing missed
// while the gateway was stopped happens once when it starts, not once for
// each missed time. A routine does not fire while the task it last started
// is unfinished, so tasks waiting on you do not pile up.
//
// routine imports store, bus and protocol. It starts tasks through the Tasks
// interface, which the caller fills.
package routine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/store"
)

// Event topics published by this package. TopicUpdated's data is the Routine
// as it stands after the change, TopicDeleted's is Deleted.
const (
	TopicUpdated = "routine.updated"
	TopicDeleted = "routine.deleted"
)

// maxWait is the longest the scheduler sleeps, so that a clock that jumps,
// as when the machine sleeps or its time is set, is noticed within it.
const maxWait = time.Minute

// Routine is an agent started on a schedule.
type Routine struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`     // the title of each task it starts
	Schedule   string     `json:"schedule"` // a cron expression, such as "0 8 * * 1-5"
	Prompt     string     `json:"prompt"`   // the brief of each task it starts
	Agent      string     `json:"agent"`    // the agent that runs its tasks
	Enabled    bool       `json:"enabled"`
	NextAt     *time.Time `json:"nextAt,omitempty"`     // when it fires next; nil while disabled
	LastTaskID string     `json:"lastTaskId,omitempty"` // the task its last firing started
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// Deleted is the data of TopicDeleted.
type Deleted struct {
	ID string `json:"id"`
}

// Input is what a person sets on a routine.
type Input struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Prompt   string `json:"prompt"`
	Agent    string `json:"agent"`
	Enabled  bool   `json:"enabled"`
}

// Tasks starts the tasks routines fire. The gateway's dispatcher and task
// service fill it.
type Tasks interface {
	// Start creates a task for agent and queues its run, returning its ID.
	Start(ctx context.Context, title, brief, agent string) (string, error)
	// Finished reports whether the task has finished. A task that no longer
	// exists counts as finished.
	Finished(ctx context.Context, id string) (bool, error)
}

// Clock is the time as the scheduler sees it. Tests use a fake one.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// Config sets up a Service.
type Config struct {
	Agents   []string       // the agents a routine may name: those that run tasks
	Location *time.Location // the time zone schedules are read in; nil means time.Local
	Clock    Clock          // nil means the system clock
	Log      *slog.Logger   // nil means slog.Default()
}

// Service stores routines and fires them. Run does the firing.
type Service struct {
	cfg   Config
	store *store.Store
	bus   *bus.Bus
	tasks Tasks

	mu      sync.Mutex    // held for each read-modify-write of a routine
	changed chan struct{} // tells Run to look again; buffered, so a send never blocks
}

// New returns a Service.
func New(cfg Config, st *store.Store, b *bus.Bus, tasks Tasks) *Service {
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.Clock == nil {
		cfg.Clock = systemClock{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{cfg: cfg, store: st, bus: b, tasks: tasks, changed: make(chan struct{}, 1)}
}

// List returns every routine, oldest first.
func (s *Service) List(ctx context.Context) ([]Routine, error) {
	rows, err := s.store.Routines(ctx)
	if err != nil {
		return nil, fmt.Errorf("routine: %w", err)
	}
	out := make([]Routine, len(rows))
	for i, row := range rows {
		out[i] = s.fromStore(row)
	}
	return out, nil
}

// Create checks in and stores it as a new routine. Its schedule counts from
// now.
func (s *Service) Create(ctx context.Context, in Input) (Routine, error) {
	if err := s.check(in); err != nil {
		return Routine{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, err := s.store.CreateRoutine(ctx, store.Routine{
		Name: in.Name, Schedule: in.Schedule, Prompt: in.Prompt, Agent: in.Agent, Enabled: in.Enabled,
		Since: s.cfg.Clock.Now(),
	})
	if err != nil {
		return Routine{}, fmt.Errorf("routine: %w", err)
	}
	return s.publish(row)
}

// Update replaces what a person sets on the routine with the given ID. Its
// schedule counts from now, so a time missed while it was off is not made
// up.
func (s *Service) Update(ctx context.Context, id string, in Input) (Routine, error) {
	if err := s.check(in); err != nil {
		return Routine{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, err := s.store.Routine(ctx, id)
	if err != nil {
		return Routine{}, storeErr(id, err)
	}
	row.Name, row.Schedule, row.Prompt, row.Agent, row.Enabled = in.Name, in.Schedule, in.Prompt, in.Agent, in.Enabled
	row.Since = s.cfg.Clock.Now()
	if row, err = s.store.UpdateRoutine(ctx, row); err != nil {
		return Routine{}, storeErr(id, err)
	}
	return s.publish(row)
}

// Delete removes a routine. The tasks it started stay.
func (s *Service) Delete(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.DeleteRoutine(ctx, id); err != nil {
		return storeErr(id, err)
	}
	s.poke()
	return s.bus.Publish(TopicDeleted, Deleted{ID: id})
}

// RunNow fires a routine at once, enabled or not, and returns it with the
// task it started. It is a conflict if its last task is unfinished.
func (s *Service) RunNow(ctx context.Context, id string) (Routine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, err := s.store.Routine(ctx, id)
	if err != nil {
		return Routine{}, storeErr(id, err)
	}
	if busy, err := s.busy(ctx, row); err != nil {
		return Routine{}, err
	} else if busy {
		return Routine{}, protocol.Errorf(protocol.CodeConflict,
			"routine %q is still on task %s; cancel or finish that first", row.Name, row.LastTaskID)
	}
	return s.fire(ctx, row)
}

// Run fires routines as they come due until ctx ends. A failed firing is
// logged and does not stop it.
func (s *Service) Run(ctx context.Context) {
	for {
		wait := s.fireDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.cfg.Clock.After(wait):
		case <-s.changed:
		}
	}
}

// fireDue fires every enabled routine that is due and returns how long to
// wait before looking again.
func (s *Service) fireDue(ctx context.Context) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Changes made before this returns, its own firings included, are all
	// accounted for, so the wake-ups they asked for are not needed.
	defer func() {
		select {
		case <-s.changed:
		default:
		}
	}()
	rows, err := s.store.Routines(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Log.Error("list routines", "error", err)
		}
		return maxWait
	}
	now := s.cfg.Clock.Now()
	wait := maxWait
	for _, row := range rows {
		next, ok := s.next(row)
		if !ok {
			continue
		}
		if next.After(now) {
			wait = min(wait, next.Sub(now))
			continue
		}
		if err := s.fireDueOne(ctx, row); err != nil && ctx.Err() == nil {
			s.cfg.Log.Error("fire routine", "routine_id", row.ID, "error", err)
		}
		// Its schedule now counts from about now.
		row.Since = now
		if next, _ := s.next(row); next.After(now) {
			wait = min(wait, next.Sub(now))
		}
	}
	return wait
}

// fireDueOne fires a due routine, or skips this time if its last task is
// unfinished. Either way the schedule moves on.
func (s *Service) fireDueOne(ctx context.Context, row store.Routine) error {
	busy, err := s.busy(ctx, row)
	if err != nil {
		return err
	}
	if !busy {
		_, err := s.fire(ctx, row)
		return err
	}
	s.cfg.Log.Info("routine skipped: its last task is unfinished", "routine_id", row.ID, "task_id", row.LastTaskID)
	row.Since = s.cfg.Clock.Now()
	if row, err = s.store.UpdateRoutine(ctx, row); err != nil {
		return err
	}
	_, err = s.publish(row)
	return err
}

// busy reports whether the task row last started is unfinished.
func (s *Service) busy(ctx context.Context, row store.Routine) (bool, error) {
	if row.LastTaskID == "" {
		return false, nil
	}
	finished, err := s.tasks.Finished(ctx, row.LastTaskID)
	return !finished, err
}

// fire starts row's task and records it. If the task cannot be started the
// schedule still moves on, so a routine that keeps failing fails once per
// time it is due.
func (s *Service) fire(ctx context.Context, row store.Routine) (Routine, error) {
	taskID, startErr := s.tasks.Start(ctx, row.Name, row.Prompt, row.Agent)
	row.Since = s.cfg.Clock.Now()
	if startErr == nil {
		row.LastTaskID = taskID
	}
	saved, err := s.store.UpdateRoutine(ctx, row)
	if err != nil {
		return Routine{}, errors.Join(startErr, storeErr(row.ID, err))
	}
	r, err := s.publish(saved)
	if startErr != nil {
		return Routine{}, fmt.Errorf("start the task of routine %q: %w", row.Name, startErr)
	}
	return r, err
}

// next returns when row fires next, and false if it is disabled.
func (s *Service) next(row store.Routine) (time.Time, bool) {
	if !row.Enabled {
		return time.Time{}, false
	}
	sched, err := parse(row.Schedule)
	if err != nil {
		return time.Time{}, false // checked when stored; only a changed parser could get here
	}
	return sched.Next(row.Since.In(s.cfg.Location)), true
}

// publish announces row's new state and wakes Run to reconsider it.
func (s *Service) publish(row store.Routine) (Routine, error) {
	r := s.fromStore(row)
	s.poke()
	return r, s.bus.Publish(TopicUpdated, r)
}

func (s *Service) poke() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// check returns a bad_request error naming everything wrong with in.
func (s *Service) check(in Input) error {
	var problems []string
	if strings.TrimSpace(in.Name) == "" {
		problems = append(problems, "a name")
	}
	if strings.TrimSpace(in.Prompt) == "" {
		problems = append(problems, "a prompt")
	}
	if len(problems) > 0 {
		return protocol.Errorf(protocol.CodeBadRequest, "a routine needs %s", strings.Join(problems, " and "))
	}
	if !slices.Contains(s.cfg.Agents, in.Agent) {
		return protocol.Errorf(protocol.CodeBadRequest,
			"no agent named %q runs tasks; the agents are %s", in.Agent, strings.Join(s.cfg.Agents, ", "))
	}
	sched, err := parse(in.Schedule)
	if err != nil {
		return protocol.Errorf(protocol.CodeBadRequest, "schedule %q: %v", in.Schedule, err)
	}
	first := sched.Next(s.cfg.Clock.Now().In(s.cfg.Location))
	if first.IsZero() {
		return protocol.Errorf(protocol.CodeBadRequest, "schedule %q never fires", in.Schedule)
	}
	if sched.Next(first).Sub(first) < time.Minute {
		return protocol.Errorf(protocol.CodeBadRequest, "schedule %q fires more often than once a minute", in.Schedule)
	}
	return nil
}

// parse reads a standard five-field cron expression, or a descriptor such as
// @daily or @every 2h.
func parse(schedule string) (cron.Schedule, error) {
	if strings.Contains(schedule, "TZ=") {
		return nil, errors.New("set the time zone in the gateway's config, not in a schedule")
	}
	return cron.ParseStandard(schedule)
}

func (s *Service) fromStore(row store.Routine) Routine {
	r := Routine{
		ID: row.ID, Name: row.Name, Schedule: row.Schedule, Prompt: row.Prompt, Agent: row.Agent,
		Enabled: row.Enabled, LastTaskID: row.LastTaskID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if next, ok := s.next(row); ok {
		r.NextAt = &next
	}
	return r
}

// storeErr turns the store's sentinel errors into errors a caller can show.
func storeErr(id string, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return protocol.Errorf(protocol.CodeNotFound, "routine %s not found", id)
	}
	return fmt.Errorf("routine: %w", err)
}

type systemClock struct{}

func (systemClock) Now() time.Time                         { return time.Now() }
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

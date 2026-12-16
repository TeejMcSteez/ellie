package routine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/routine/routinetest"
	"ellie/internal/store"
)

// start is a Monday, 10:30 UTC.
var start = time.Date(2026, 1, 5, 10, 30, 0, 0, time.UTC)

// fakeTasks records the tasks routines start. A task stays unfinished until
// finish is called.
type fakeTasks struct {
	mu      sync.Mutex
	open    map[string]bool
	n       int
	err     error // returned by Start when set
	started chan string
}

func (f *fakeTasks) Start(context.Context, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	f.n++
	id := fmt.Sprintf("task_%d", f.n)
	f.open[id] = true
	f.started <- id
	return id, nil
}

func (f *fakeTasks) Finished(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.open[id], nil
}

func (f *fakeTasks) finish(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.open, id)
}

type fixture struct {
	svc   *Service
	clock *routinetest.Clock
	tasks *fakeTasks
	sub   *bus.Subscription
}

func newTest(t *testing.T, loc *time.Location) fixture {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "ellie.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	b := bus.New(0)
	clock := routinetest.NewClock(start)
	tasks := &fakeTasks{open: map[string]bool{}, started: make(chan string, 16)}
	svc := New(Config{
		Agents:   []string{"worker"},
		Location: loc,
		Clock:    clock,
		Log:      slog.New(slog.DiscardHandler),
	}, st, b, tasks)
	return fixture{svc: svc, clock: clock, tasks: tasks, sub: b.Subscribe(t.Context(), nil)}
}

// run starts the scheduler and waits until it first goes to sleep.
func (f fixture) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.svc.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	f.idle(t)
}

// idle waits until the scheduler has gone back to sleep.
func (f fixture) idle(t *testing.T) {
	t.Helper()
	select {
	case <-f.clock.Waiting():
	case <-time.After(5 * time.Second):
		t.Fatal("the scheduler did not go back to sleep")
	}
}

// advance moves the clock on and waits until the scheduler is asleep again.
func (f fixture) advance(t *testing.T, d time.Duration) {
	t.Helper()
	f.clock.Advance(d)
	f.idle(t)
}

// started returns the tasks started so far.
func (f fixture) started() []string {
	var ids []string
	for {
		select {
		case id := <-f.tasks.started:
			ids = append(ids, id)
		default:
			return ids
		}
	}
}

func (f fixture) create(t *testing.T, in Input) Routine {
	t.Helper()
	r, err := f.svc.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f fixture) get(t *testing.T, id string) Routine {
	t.Helper()
	all, err := f.svc.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("routine %s not listed", id)
	return Routine{}
}

func hourly() Input {
	return Input{Name: "Inbox sweep", Schedule: "0 * * * *", Prompt: "Sort the inbox.", Agent: "worker", Enabled: true}
}

func at(hour, minute int) time.Time {
	return time.Date(2026, 1, 5, hour, minute, 0, 0, time.UTC)
}

func assertNext(t *testing.T, r Routine, want time.Time) {
	t.Helper()
	if r.NextAt == nil || !r.NextAt.Equal(want) {
		t.Fatalf("next run = %v, want %v", r.NextAt, want)
	}
}

func assertStarted(t *testing.T, got []string, want ...string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("started %v, want %v", got, want)
	}
}

func TestFiresOnSchedule(t *testing.T) {
	f := newTest(t, time.UTC)
	r := f.create(t, hourly())
	assertNext(t, r, at(11, 0))
	f.run(t)

	f.advance(t, 29*time.Minute)
	assertStarted(t, f.started())

	f.advance(t, time.Minute)
	assertStarted(t, f.started(), "task_1")
	r = f.get(t, r.ID)
	assertNext(t, r, at(12, 0))
	if r.LastTaskID != "task_1" {
		t.Errorf("last task = %q, want task_1", r.LastTaskID)
	}
}

func TestMissedTimesFireOnce(t *testing.T) {
	f := newTest(t, time.UTC)
	r := f.create(t, hourly())

	// The gateway was stopped from 10:30 to 15:20, missing five times.
	f.clock.Set(at(15, 20))
	f.run(t)
	assertStarted(t, f.started(), "task_1")
	assertNext(t, f.get(t, r.ID), at(16, 0))
}

func TestSkipsWhileLastTaskIsOpen(t *testing.T) {
	f := newTest(t, time.UTC)
	r := f.create(t, hourly())
	f.run(t)

	f.advance(t, 30*time.Minute)
	assertStarted(t, f.started(), "task_1")

	f.advance(t, time.Hour) // 12:00, and task_1 still waits
	assertStarted(t, f.started())
	assertNext(t, f.get(t, r.ID), at(13, 0))

	f.tasks.finish("task_1")
	f.advance(t, time.Hour)
	assertStarted(t, f.started(), "task_2")
}

func TestDisabledDoesNotFire(t *testing.T) {
	f := newTest(t, time.UTC)
	in := hourly()
	in.Enabled = false
	r := f.create(t, in)
	if r.NextAt != nil {
		t.Errorf("a disabled routine has next run %v", r.NextAt)
	}
	f.run(t)
	f.advance(t, 3*time.Hour)
	assertStarted(t, f.started())
}

func TestTimeZone(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	f := newTest(t, ny)
	in := hourly()
	in.Schedule = "0 8 * * *"
	// 8 AM in New York in January is 13:00 UTC.
	assertNext(t, f.create(t, in), at(13, 0))
}

func TestUpdateRestartsSchedule(t *testing.T) {
	f := newTest(t, time.UTC)
	r := f.create(t, hourly())

	f.clock.Set(at(15, 20))
	in := hourly()
	in.Schedule = "30 * * * *"
	r, err := f.svc.Update(t.Context(), r.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	// Counted from the update, so the hours missed before it are not made up.
	assertNext(t, r, at(15, 30))

	f.run(t)
	assertStarted(t, f.started())
}

func TestRunNow(t *testing.T) {
	f := newTest(t, time.UTC)
	in := hourly()
	in.Enabled = false
	r := f.create(t, in)

	r, err := f.svc.RunNow(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.LastTaskID != "task_1" {
		t.Errorf("last task = %q, want task_1", r.LastTaskID)
	}
	if _, err := f.svc.RunNow(t.Context(), r.ID); protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("run now while task_1 is open: err = %v, want conflict", err)
	}
	f.tasks.finish("task_1")
	if _, err := f.svc.RunNow(t.Context(), r.ID); err != nil {
		t.Errorf("run now after task_1 finished: %v", err)
	}
	assertStarted(t, f.started(), "task_1", "task_2")

	f.tasks.err = errors.New("no room")
	if _, err := f.svc.RunNow(t.Context(), r.ID); err == nil {
		t.Error("run now when the task cannot start: no error")
	}
	if got := f.get(t, r.ID).LastTaskID; got != "task_2" {
		t.Errorf("last task after a failed start = %q, want task_2", got)
	}
}

func TestNotFound(t *testing.T) {
	f := newTest(t, time.UTC)
	ctx := t.Context()
	_, updateErr := f.svc.Update(ctx, "rtn_missing", hourly())
	_, runErr := f.svc.RunNow(ctx, "rtn_missing")
	for name, err := range map[string]error{
		"update":  updateErr,
		"delete":  f.svc.Delete(ctx, "rtn_missing"),
		"run now": runErr,
	} {
		if protocol.CodeOf(err) != protocol.CodeNotFound {
			t.Errorf("%s: err = %v, want not_found", name, err)
		}
	}
}

func TestEvents(t *testing.T) {
	f := newTest(t, time.UTC)
	r := f.create(t, hourly())
	if err := f.svc.Delete(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	var topics []string
	for range 2 {
		topics = append(topics, (<-f.sub.Events()).Topic)
	}
	if fmt.Sprint(topics) != fmt.Sprint([]string{TopicUpdated, TopicDeleted}) {
		t.Errorf("topics = %v", topics)
	}
	all, err := f.svc.List(t.Context())
	if err != nil || len(all) != 0 {
		t.Errorf("after delete: %v, %v", all, err)
	}
}

func TestInputChecks(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Input)
	}{
		{"no name", func(in *Input) { in.Name = " " }},
		{"no prompt", func(in *Input) { in.Prompt = "" }},
		{"unknown agent", func(in *Input) { in.Agent = "coordinator" }},
		{"bad schedule", func(in *Input) { in.Schedule = "every day" }},
		{"six fields", func(in *Input) { in.Schedule = "0 0 * * * *" }},
		{"zone in schedule", func(in *Input) { in.Schedule = "CRON_TZ=Asia/Tokyo 0 8 * * *" }},
		{"too often", func(in *Input) { in.Schedule = "@every 30s" }},
		{"never fires", func(in *Input) { in.Schedule = "0 0 31 2 *" }},
	}
	f := newTest(t, time.UTC)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := hourly()
			tt.edit(&in)
			if _, err := f.svc.Create(t.Context(), in); protocol.CodeOf(err) != protocol.CodeBadRequest {
				t.Errorf("err = %v, want bad_request", err)
			}
		})
	}
	for _, schedule := range []string{"@daily", "*/5 * * * *", "@every 2h", "0 8 * * 1-5"} {
		in := hourly()
		in.Schedule = schedule
		if _, err := f.svc.Create(t.Context(), in); err != nil {
			t.Errorf("schedule %q: %v", schedule, err)
		}
	}
}

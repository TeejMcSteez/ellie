package store

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

// newTestTask stores a task in a new thread.
func newTestTask(t *testing.T, s *Store, title, state string) Task {
	t.Helper()
	thread, err := s.CreateThread(t.Context(), title, "")
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(t.Context(), NewTask{
		Title: title, Brief: "brief for " + title, Agent: "researcher", ThreadID: thread.ID, State: state,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestCreateAndReadTask(t *testing.T) {
	s := openTest(t)
	created := newTestTask(t, s, "Find flights", "queued")

	got, err := s.Task(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, created) {
		t.Errorf("Task() = %+v, want %+v", got, created)
	}
	if !got.CreatedAt.Equal(testTime) || !got.UpdatedAt.Equal(testTime) {
		t.Errorf("times = %v, %v; want %v", got.CreatedAt, got.UpdatedAt, testTime)
	}

	if _, err := s.Task(t.Context(), "tsk_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Task(missing) error = %v, want ErrNotFound", err)
	}
}

func TestCreateTaskNeedsThread(t *testing.T) {
	s := openTest(t)
	_, err := s.CreateTask(t.Context(), NewTask{Title: "x", ThreadID: "thr_missing", State: "queued"})
	if err == nil {
		t.Error("CreateTask() with a missing thread succeeded")
	}
}

func TestSetTaskState(t *testing.T) {
	s := openTest(t)
	task := newTestTask(t, s, "Write report", "queued")
	later := testTime.Add(time.Minute)
	s.now = func() time.Time { return later }

	tests := []struct {
		name      string
		id        string
		from, to  string
		wantErr   error
		wantState string
	}{
		{name: "expected state", id: task.ID, from: "queued", to: "working", wantState: "working"},
		{name: "stale from", id: task.ID, from: "queued", to: "canceled", wantErr: ErrConflict},
		{name: "missing task", id: "tsk_missing", from: "queued", to: "working", wantErr: ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.SetTaskState(t.Context(), tt.id, tt.from, tt.to)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("SetTaskState() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && (got.State != tt.wantState || !got.UpdatedAt.Equal(later)) {
				t.Errorf("SetTaskState() = state %q updated %v", got.State, got.UpdatedAt)
			}
		})
	}

	stored, err := s.Task(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != "working" {
		t.Errorf("stored state = %q, want working", stored.State)
	}
}

func TestSetTaskStateRace(t *testing.T) {
	s := openTest(t)
	task := newTestTask(t, s, "Race", "queued")

	const racers = 8
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		won       int
		conflicts int
	)
	for range racers {
		wg.Go(func() {
			_, err := s.SetTaskState(t.Context(), task.ID, "queued", "working")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrConflict):
				conflicts++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won != 1 || conflicts != racers-1 {
		t.Errorf("%d moves won and %d conflicted, want 1 and %d", won, conflicts, racers-1)
	}
}

func TestSetTaskSteps(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	task := newTestTask(t, s, "Plan trip", "working")

	steps := []Step{{Text: "Search flights", Done: true}, {Text: "Compare hotels"}}
	got, err := s.SetTaskSteps(ctx, task.ID, steps)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Steps, steps) {
		t.Errorf("steps = %+v, want %+v", got.Steps, steps)
	}

	shorter := []Step{{Text: "Book", Done: false}}
	if got, err = s.SetTaskSteps(ctx, task.ID, shorter); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Steps, shorter) {
		t.Errorf("steps after replacing = %+v, want %+v", got.Steps, shorter)
	}

	if _, err := s.SetTaskSteps(ctx, "tsk_missing", steps); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetTaskSteps(missing) error = %v, want ErrNotFound", err)
	}
}

func TestTasksInState(t *testing.T) {
	s := openTest(t)
	first := newTestTask(t, s, "first", "queued")
	newTestTask(t, s, "busy", "working")
	second := newTestTask(t, s, "second", "queued")

	got, err := s.TasksInState(t.Context(), "queued")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID {
		t.Errorf("TasksInState(queued) = %+v, want %s then %s", got, first.ID, second.ID)
	}
	if got, err := s.TasksInState(t.Context(), "done"); err != nil || len(got) != 0 {
		t.Errorf("TasksInState(done) = %v, %v; want none", got, err)
	}
}

func TestFinishTask(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	task := newTestTask(t, s, "Plan trip", "working")
	if _, err := s.SetTaskSteps(ctx, task.ID, []Step{{Text: "Book", Done: true}}); err != nil {
		t.Fatal(err)
	}

	got, err := s.FinishTask(ctx, task.ID, "working", "done", "Booked the 7:15.")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "done" || got.Report != "Booked the 7:15." || len(got.Steps) != 1 {
		t.Errorf("FinishTask = %+v, want done with the report and the step kept", got)
	}

	// A second finish loses the race and changes nothing.
	if _, err := s.FinishTask(ctx, task.ID, "working", "failed", "too late"); !errors.Is(err, ErrConflict) {
		t.Errorf("FinishTask again error = %v, want ErrConflict", err)
	}
	if again, _ := s.Task(ctx, task.ID); again.State != "done" || again.Report != "Booked the 7:15." {
		t.Errorf("after a lost finish the task is %+v", again)
	}
	if _, err := s.FinishTask(ctx, "tsk_missing", "working", "done", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("FinishTask(missing) error = %v, want ErrNotFound", err)
	}
}

func TestRecentTasks(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	old := newTestTask(t, s, "old", "queued")
	newer := newTestTask(t, s, "newer", "queued")
	s.now = func() time.Time { return testTime.Add(time.Hour) }
	if _, err := s.SetTaskState(ctx, old.ID, "queued", "working"); err != nil {
		t.Fatal(err)
	}

	got, err := s.RecentTasks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != old.ID || got[1].ID != newer.ID {
		t.Errorf("RecentTasks = %+v, want the changed task first", got)
	}
	if got, err := s.RecentTasks(ctx, 1); err != nil || len(got) != 1 {
		t.Errorf("RecentTasks(1) = %d tasks, %v; want 1", len(got), err)
	}
}

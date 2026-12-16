package task

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/store"
)

type fixture struct {
	svc   *Service
	store *store.Store
	sub   *bus.Subscription
}

func newTest(t *testing.T) fixture {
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
	return fixture{svc: New(st, b), store: st, sub: b.Subscribe(t.Context(), nil)}
}

// create makes a queued task in a new thread and consumes its event.
func (f fixture) create(t *testing.T, title string) Task {
	t.Helper()
	thread, err := f.store.CreateThread(t.Context(), title, "")
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.svc.Create(t.Context(), CreateInput{Title: title, Brief: "brief", Agent: "worker", ThreadID: thread.ID})
	if err != nil {
		t.Fatal(err)
	}
	f.event(t)
	return task
}

// event returns the next published event, which must already be there.
func (f fixture) event(t *testing.T) (string, Task) {
	t.Helper()
	select {
	case e := <-f.sub.Events():
		var task Task
		if err := json.Unmarshal(e.Data, &task); err != nil {
			t.Fatal(err)
		}
		return e.Topic, task
	default:
		t.Fatal("no event was published")
		return "", Task{}
	}
}

func TestCanMove(t *testing.T) {
	tests := []struct {
		from, to State
		want     bool
	}{
		{Queued, Working, true},
		{Queued, Canceled, true},
		{Queued, Failed, true},
		{Queued, Done, false},
		{Working, NeedsInput, true},
		{Working, Done, true},
		{Working, Failed, true},
		{Working, Queued, false},
		{NeedsInput, Working, true},
		{NeedsInput, Failed, true},
		{NeedsInput, Done, false},
		{Working, Blocked, true},
		{Blocked, Queued, true},
		{Blocked, Canceled, true},
		{Blocked, Working, false},
		{Done, Queued, true},
		{Failed, Queued, true},
		{Done, Working, false},
		{Done, Canceled, false},
		{Canceled, Queued, false},
		{Canceled, Working, false},
	}
	for _, tt := range tests {
		if got := CanMove(tt.from, tt.to); got != tt.want {
			t.Errorf("CanMove(%s, %s) = %v, want %v", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestCreate(t *testing.T) {
	f := newTest(t)
	thread, err := f.store.CreateThread(t.Context(), "Dentist", "")
	if err != nil {
		t.Fatal(err)
	}
	in := CreateInput{Title: "Dentist", Brief: "Find one open on Saturdays.", Agent: "worker", ThreadID: thread.ID}
	created, err := f.svc.Create(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if created.State != Queued || created.Title != in.Title || created.Steps == nil {
		t.Errorf("Create = %+v, want a queued task with an empty step list", created)
	}
	topic, published := f.event(t)
	if topic != TopicCreated || !reflect.DeepEqual(published, created) {
		t.Errorf("event %s %+v, want %s %+v", topic, published, TopicCreated, created)
	}

	missing := in
	missing.Agent = " "
	if _, err := f.svc.Create(t.Context(), missing); protocol.CodeOf(err) != protocol.CodeBadRequest {
		t.Errorf("Create without an agent: error = %v, want bad_request", err)
	}
}

func TestTransitionAndFinish(t *testing.T) {
	f := newTest(t)
	ctx := t.Context()
	task := f.create(t, "Dentist")

	for _, to := range []State{Working, NeedsInput, Working} {
		got, err := f.svc.Transition(ctx, task.ID, to)
		if err != nil {
			t.Fatalf("Transition to %s: %v", to, err)
		}
		if topic, published := f.event(t); topic != TopicUpdated || published.State != to || got.State != to {
			t.Errorf("after Transition to %s: event %s with %s, task %s", to, topic, published.State, got.State)
		}
	}

	done, err := f.svc.Finish(ctx, task.ID, Done, "Lakeview has 1:15 PM.")
	if err != nil {
		t.Fatal(err)
	}
	if done.State != Done || done.Report != "Lakeview has 1:15 PM." {
		t.Errorf("Finish = %+v", done)
	}
	f.event(t)

	if _, err := f.svc.Transition(ctx, task.ID, Working); protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("Transition out of done: error = %v, want conflict", err)
	}
	if _, err := f.svc.Finish(ctx, task.ID, Failed, "late"); protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("Finish twice: error = %v, want conflict", err)
	}
	if _, err := f.svc.Finish(ctx, task.ID, Working, ""); err == nil {
		t.Error("Finish to working succeeded, want an error")
	}
	if _, err := f.svc.Transition(ctx, "tsk_missing", Working); protocol.CodeOf(err) != protocol.CodeNotFound {
		t.Errorf("Transition(missing) error = %v, want not_found", err)
	}
	if n := len(f.sub.Events()); n != 0 {
		t.Errorf("%d events published for refused moves, want none", n)
	}
}

func TestTransitionRace(t *testing.T) {
	f := newTest(t)
	ctx := t.Context()
	task := f.create(t, "Race")

	_, err := f.svc.move(ctx, task.ID, Working, func(from State) (store.Task, error) {
		// Someone else cancels the task between our read and our write.
		if _, err := f.store.SetTaskState(ctx, task.ID, string(Queued), string(Canceled)); err != nil {
			t.Fatal(err)
		}
		return f.store.SetTaskState(ctx, task.ID, string(from), string(Working))
	})
	if protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("move after a concurrent change: error = %v, want conflict", err)
	}
}

func TestSetSteps(t *testing.T) {
	f := newTest(t)
	ctx := t.Context()
	task := f.create(t, "Plan")

	steps := []Step{{Text: "Search", Done: true}, {Text: "Compare"}}
	got, err := f.svc.SetSteps(ctx, task.ID, steps)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Steps, steps) {
		t.Errorf("steps = %+v, want %+v", got.Steps, steps)
	}
	if topic, _ := f.event(t); topic != TopicUpdated {
		t.Errorf("event topic = %s, want %s", topic, TopicUpdated)
	}

	if _, err := f.svc.Transition(ctx, task.ID, Canceled); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetSteps(ctx, task.ID, steps); protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("SetSteps on a canceled task: error = %v, want conflict", err)
	}
}

func TestListing(t *testing.T) {
	f := newTest(t)
	ctx := t.Context()
	first := f.create(t, "first")
	second := f.create(t, "second")
	if _, err := f.svc.Transition(ctx, second.ID, Working); err != nil {
		t.Fatal(err)
	}

	queued, err := f.svc.InState(ctx, Queued)
	if err != nil || len(queued) != 1 || queued[0].ID != first.ID {
		t.Errorf("InState(queued) = %+v, %v; want only %s", queued, err, first.ID)
	}
	recent, err := f.svc.Recent(ctx, 0)
	if err != nil || len(recent) != 2 {
		t.Errorf("Recent(0) = %d tasks, %v; want 2", len(recent), err)
	}
}

func TestTranscript(t *testing.T) {
	f := newTest(t)
	ctx := t.Context()
	task := f.create(t, "Notes")

	entries := []json.RawMessage{json.RawMessage(`{"role":"user"}`), json.RawMessage(`{"role":"assistant"}`)}
	if err := f.svc.AppendTranscript(ctx, task.ID, entries); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Transcript(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || string(got[1]) != `{"role":"assistant"}` {
		t.Errorf("Transcript = %s", got)
	}
}

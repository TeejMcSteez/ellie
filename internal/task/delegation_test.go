package task

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestDelegation(t *testing.T) {
	f := newTest(t)
	ctx := t.Context()
	remote := Task{ID: "tsk_far", Title: "Dentist", Agent: "worker", State: Queued}

	d, err := f.svc.Delegate(ctx, "work", remote)
	if err != nil {
		t.Fatal(err)
	}
	if d.Gateway != "work" || d.TaskID != "tsk_far" || d.State != Queued {
		t.Errorf("Delegate = %+v", d)
	}
	if e := <-f.sub.Events(); e.Topic != TopicDelegationUpdated {
		t.Errorf("event %s, want %s", e.Topic, TopicDelegationUpdated)
	}

	tests := []struct {
		name  string
		path  string
		state State
		moved bool
	}{
		{"same state", "work", Queued, false},
		{"another gateway's task of the same ID", "home", Working, false},
		{"started", "work", Working, true},
		{"waits for approval", "work", NeedsInput, true},
		{"finished", "work", Done, true},
		{"seen finished again", "work", Done, false},
		{"after it finished", "work", Failed, false},
	}
	for _, tt := range tests {
		remote.State = tt.state
		got, moved, err := f.svc.Track(ctx, tt.path, remote)
		if err != nil || moved != tt.moved {
			t.Fatalf("%s: Track = %+v, %v, %v; want moved %v", tt.name, got, moved, err, tt.moved)
		}
	}

	open, err := f.svc.OpenDelegations(ctx)
	if err != nil || len(open) != 0 {
		t.Errorf("OpenDelegations = %+v, %v; want none", open, err)
	}
	all, err := f.svc.Delegations(ctx, 0)
	if err != nil || len(all) != 1 || all[0].State != Done {
		t.Errorf("Delegations = %+v, %v", all, err)
	}
}

// Of callers who all see a delegated task finish, exactly one is told so.
func TestTrackRace(t *testing.T) {
	f := newTest(t)
	remote := Task{ID: "tsk_far", Title: "Dentist", Agent: "worker", State: Working}
	if _, err := f.svc.Delegate(t.Context(), "work", remote); err != nil {
		t.Fatal(err)
	}
	remote.State = Done
	var moved atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, ok, err := f.svc.Track(t.Context(), "work", remote); err != nil {
				t.Error(err)
			} else if ok {
				moved.Add(1)
			}
		})
	}
	wg.Wait()
	if moved.Load() != 1 {
		t.Errorf("%d callers were told the task finished, want 1", moved.Load())
	}
}

package store

import (
	"errors"
	"testing"
	"time"
)

func TestDelegations(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()

	a, err := s.CreateDelegation(ctx, Delegation{Path: "work", TaskID: "tsk_1", Title: "Dentist", Agent: "worker", State: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDelegation(ctx, Delegation{Path: "work/lab", TaskID: "tsk_1", Title: "Scan", Agent: "worker", State: "done"}); err != nil {
		t.Fatal(err)
	}

	got, err := s.DelegationOf(ctx, "work", "tsk_1")
	if err != nil || got.ID != a.ID || got.Title != "Dentist" {
		t.Fatalf("DelegationOf = %+v, %v", got, err)
	}
	if _, err := s.DelegationOf(ctx, "home", "tsk_1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("DelegationOf a task never delegated: err = %v, want ErrNotFound", err)
	}

	open, err := s.DelegationsNotIn(ctx, "done", "failed", "canceled")
	if err != nil || len(open) != 1 || open[0].ID != a.ID {
		t.Fatalf("DelegationsNotIn = %+v, %v", open, err)
	}

	s.now = func() time.Time { return testTime.Add(time.Minute) }
	if !a.Seen.IsZero() {
		t.Errorf("Seen of a delegation created without one = %v, want zero", a.Seen)
	}
	seen := time.Date(2026, 12, 16, 9, 31, 0, 123456789, time.UTC)
	moved, err := s.SetDelegationState(ctx, a.ID, "queued", "working", seen)
	if err != nil || moved.State != "working" || !moved.Seen.Equal(seen.Truncate(time.Millisecond)) {
		t.Fatalf("SetDelegationState = %+v, %v", moved, err)
	}
	if _, err := s.SetDelegationState(ctx, a.ID, "queued", "done", seen); !errors.Is(err, ErrConflict) {
		t.Errorf("move from a state it left: err = %v, want ErrConflict", err)
	}
	if _, err := s.SetDelegationState(ctx, "dlg_missing", "queued", "done", seen); !errors.Is(err, ErrNotFound) {
		t.Errorf("move a missing delegation: err = %v, want ErrNotFound", err)
	}

	recent, err := s.RecentDelegations(ctx, 10)
	if err != nil || len(recent) != 2 || recent[0].ID != a.ID {
		t.Errorf("RecentDelegations = %+v, %v; want the moved one first", recent, err)
	}
}

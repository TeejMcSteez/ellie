package store

import (
	"errors"
	"testing"
	"time"
)

func TestRoutines(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	since := time.Date(2026, 12, 16, 8, 0, 0, 123_456_789, time.FixedZone("EST", -5*3600))

	r, err := s.CreateRoutine(ctx, Routine{Name: "Morning brief", Schedule: "0 8 * * *", Prompt: "Sum up my day.", Agent: "worker", Enabled: true, Since: since, LastTaskID: "ignored"})
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == "" || r.LastTaskID != "" || !r.Since.Equal(since.Truncate(time.Millisecond)) {
		t.Fatalf("CreateRoutine = %+v", r)
	}
	got, err := s.Routine(ctx, r.ID)
	if err != nil || got != r {
		t.Fatalf("Routine = %+v, %v; want %+v", got, err, r)
	}

	r.Enabled, r.LastTaskID, r.Since = false, "tsk_1", since.Add(time.Hour)
	updated, err := s.UpdateRoutine(ctx, r)
	if err != nil || updated.Enabled || updated.LastTaskID != "tsk_1" || !updated.Since.Equal(r.Since.Truncate(time.Millisecond)) {
		t.Fatalf("UpdateRoutine = %+v, %v", updated, err)
	}

	second, err := s.CreateRoutine(ctx, Routine{Name: "Weekly review", Schedule: "@weekly", Prompt: "Review.", Agent: "worker", Since: since})
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.Routines(ctx)
	if err != nil || len(all) != 2 || all[0].ID != r.ID || all[1].ID != second.ID {
		t.Fatalf("Routines = %+v, %v; want both, oldest first", all, err)
	}

	if err := s.DeleteRoutine(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"Routine":       func() error { _, err := s.Routine(ctx, r.ID); return err }(),
		"UpdateRoutine": func() error { _, err := s.UpdateRoutine(ctx, r); return err }(),
		"DeleteRoutine": s.DeleteRoutine(ctx, r.ID),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of a deleted routine: %v, want ErrNotFound", name, err)
		}
	}
}

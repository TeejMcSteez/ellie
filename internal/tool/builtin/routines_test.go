package builtin

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeRoutines keeps routines in a slice and records the last save.
type fakeRoutines struct {
	list    []Routine
	saved   Routine
	deleted string
	err     error
}

func (f *fakeRoutines) ListRoutines(context.Context) ([]Routine, error) { return f.list, f.err }

func (f *fakeRoutines) SaveRoutine(_ context.Context, r Routine) (Routine, error) {
	if f.err != nil {
		return Routine{}, f.err
	}
	f.saved = r
	if r.ID == "" {
		r.ID = "rtn_1"
	}
	if r.Enabled {
		r.Next = "Mon Jan 5 08:00 EST"
	}
	return r, nil
}

func (f *fakeRoutines) DeleteRoutine(_ context.Context, id string) error {
	f.deleted = id
	return f.err
}

func TestListRoutines(t *testing.T) {
	tests := []struct {
		name string
		list []Routine
		want string
	}{
		{"none", nil, "There are no routines."},
		{"some", []Routine{{ID: "rtn_1", Name: "Inbox sweep", Schedule: "0 8 * * *", Agent: "worker", Enabled: true}}, `"id": "rtn_1"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := call(t, ListRoutines(&fakeRoutines{list: tt.list}), `{}`)
			if err != nil || !strings.Contains(res.Content, tt.want) {
				t.Errorf("list_routines = %q, %v; want it to contain %q", res.Content, err, tt.want)
			}
		})
	}
}

func TestSaveRoutine(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		saved   Routine
		content string
	}{
		{
			name:    "create, on by default",
			input:   `{"name":"Inbox sweep","schedule":"0 8 * * *","prompt":"Sort my inbox.","agent":"worker"}`,
			saved:   Routine{Name: "Inbox sweep", Schedule: "0 8 * * *", Prompt: "Sort my inbox.", Agent: "worker", Enabled: true},
			content: `Saved routine rtn_1, "Inbox sweep". It runs next at Mon Jan 5 08:00 EST.`,
		},
		{
			name:    "change, turned off",
			input:   `{"id":"rtn_7","name":"Inbox sweep","schedule":"0 9 * * *","prompt":"Sort my inbox.","agent":"worker","enabled":false}`,
			saved:   Routine{ID: "rtn_7", Name: "Inbox sweep", Schedule: "0 9 * * *", Prompt: "Sort my inbox.", Agent: "worker"},
			content: `Saved routine rtn_7, "Inbox sweep". It is off.`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeRoutines{}
			tl := SaveRoutine(f, []string{"worker"})
			if !strings.Contains(string(tl.Spec().InputSchema), `"enum":["worker"]`) {
				t.Errorf("schema %s does not list the agents", tl.Spec().InputSchema)
			}
			res, err := call(t, tl, tt.input)
			if err != nil || res.Content != tt.content {
				t.Errorf("save_routine = %q, %v; want %q", res.Content, err, tt.content)
			}
			if f.saved != tt.saved {
				t.Errorf("saved %+v, want %+v", f.saved, tt.saved)
			}
		})
	}
	if _, err := call(t, SaveRoutine(&fakeRoutines{err: errors.New("bad schedule")}, nil), `{"name":"x"}`); err == nil {
		t.Error("save_routine passed on no error from the service")
	}
}

func TestDeleteRoutine(t *testing.T) {
	f := &fakeRoutines{}
	tl := DeleteRoutine(f)
	if !tl.Spec().NeedsApproval {
		t.Error("delete_routine should need approval")
	}
	if res, err := call(t, tl, `{"id":" "}`); err != nil || !res.IsError {
		t.Errorf("delete_routine with no id = %+v, %v; want an error result", res, err)
	}
	if res, err := call(t, tl, `{"id":"rtn_1"}`); err != nil || f.deleted != "rtn_1" || res.Content != "Deleted routine rtn_1." {
		t.Errorf("delete_routine = %+v, %v, deleted %q", res, err, f.deleted)
	}
}

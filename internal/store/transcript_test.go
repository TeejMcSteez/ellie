package store

import (
	"encoding/json"
	"testing"
)

func TestTranscript(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	task := newTestTask(t, s, "Summarize", "working")

	first := []json.RawMessage{
		json.RawMessage(`{"role":"user","text":"summarize this"}`),
		json.RawMessage(`{"role":"assistant","text":"done"}`),
	}
	added, err := s.AppendTranscript(ctx, task.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || added[0].Seq != 1 || added[1].Seq != 2 {
		t.Fatalf("first append = %+v", added)
	}
	added, err = s.AppendTranscript(ctx, task.ID, []json.RawMessage{json.RawMessage(`{"role":"user","text":"thanks"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].Seq != 3 {
		t.Fatalf("second append = %+v", added)
	}

	got, err := s.Transcript(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("Transcript() has %d entries, want 3", len(got))
	}
	for i, e := range got {
		if e.Seq != i+1 || e.TaskID != task.ID || !e.CreatedAt.Equal(testTime) {
			t.Errorf("entry %d = %+v", i, e)
		}
	}
	if string(got[0].Data) != string(first[0]) {
		t.Errorf("entry 1 data = %s, want %s", got[0].Data, first[0])
	}
}

func TestAppendTranscriptRejects(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()
	task := newTestTask(t, s, "Summarize", "working")

	tests := []struct {
		name   string
		taskID string
		data   []json.RawMessage
	}{
		{name: "invalid JSON", taskID: task.ID, data: []json.RawMessage{json.RawMessage(`{"ok":1}`), json.RawMessage(`{`)}},
		{name: "missing task", taskID: "tsk_missing", data: []json.RawMessage{json.RawMessage(`{}`)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.AppendTranscript(ctx, tt.taskID, tt.data); err == nil {
				t.Error("AppendTranscript() succeeded")
			}
		})
	}

	// A failed append writes nothing, not even the valid entries before the bad one.
	if got, err := s.Transcript(ctx, task.ID); err != nil || len(got) != 0 {
		t.Errorf("Transcript() after failed appends = %v, %v; want empty", got, err)
	}
}

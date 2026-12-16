package chat

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"ellie/internal/bus"
	"ellie/internal/protocol"
	"ellie/internal/store"
)

func newTest(t *testing.T) (*Service, *bus.Subscription) {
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
	return New(st, b), b.Subscribe(t.Context(), nil)
}

// next returns the next event, which must already have been published.
func next(t *testing.T, sub *bus.Subscription) protocol.Event {
	t.Helper()
	select {
	case e := <-sub.Events():
		return e
	default:
		t.Fatal("no event was published")
		return protocol.Event{}
	}
}

func TestSendAndList(t *testing.T) {
	s, sub := newTest(t)
	ctx := t.Context()

	sent, err := s.Send(ctx, SendInput{Author: AuthorUser, Text: "Find me a dentist."})
	if err != nil {
		t.Fatal(err)
	}
	if sent.ID == "" || sent.ThreadID != "" || sent.CreatedAt.IsZero() {
		t.Errorf("Send = %+v, want an ID and time in the main conversation", sent)
	}

	e := next(t, sub)
	var published Message
	if err := json.Unmarshal(e.Data, &published); err != nil {
		t.Fatal(err)
	}
	if e.Topic != TopicMessageCreated || published != sent {
		t.Errorf("event %s %+v, want %s %+v", e.Topic, published, TopicMessageCreated, sent)
	}

	if _, err := s.Send(ctx, SendInput{Author: AuthorAgent, Text: "On it."}); err != nil {
		t.Fatal(err)
	}
	got, err := s.List(ctx, "", Page{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != sent || got[1].Author != AuthorAgent {
		t.Errorf("List = %+v, want the two messages in order", got)
	}
}

func TestSendRejects(t *testing.T) {
	s, sub := newTest(t)
	tests := []struct {
		name string
		in   SendInput
		want protocol.Code
	}{
		{name: "unknown author", in: SendInput{Author: "robot", Text: "hi"}, want: protocol.CodeBadRequest},
		{name: "blank text", in: SendInput{Author: AuthorUser, Text: " \n"}, want: protocol.CodeBadRequest},
		{name: "missing thread", in: SendInput{ThreadID: "thr_missing", Author: AuthorUser, Text: "hi"}, want: protocol.CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.Send(t.Context(), tt.in); protocol.CodeOf(err) != tt.want {
				t.Errorf("Send error = %v, want code %s", err, tt.want)
			}
		})
	}
	if n := len(sub.Events()); n != 0 {
		t.Errorf("%d events published for rejected messages, want none", n)
	}
}

func TestThreads(t *testing.T) {
	s, sub := newTest(t)
	ctx := t.Context()

	thread, err := s.CreateThread(ctx, "Dentist", "")
	if err != nil {
		t.Fatal(err)
	}
	if e := next(t, sub); e.Topic != TopicThreadCreated {
		t.Errorf("event topic = %s, want %s", e.Topic, TopicThreadCreated)
	}
	if got, err := s.Thread(ctx, thread.ID); err != nil || got != thread {
		t.Errorf("Thread = %+v, %v; want %+v", got, err, thread)
	}

	if _, err := s.Send(ctx, SendInput{ThreadID: thread.ID, Author: AuthorAgent, Text: "Two options."}); err != nil {
		t.Fatal(err)
	}
	if main, err := s.List(ctx, "", Page{}); err != nil || len(main) != 0 {
		t.Errorf("main conversation = %v, %v; want it empty", main, err)
	}
	if got, err := s.List(ctx, thread.ID, Page{}); err != nil || len(got) != 1 {
		t.Errorf("thread messages = %v, %v; want one", got, err)
	}

	if _, err := s.CreateThread(ctx, "  ", ""); protocol.CodeOf(err) != protocol.CodeBadRequest {
		t.Errorf("CreateThread(blank) error = %v, want bad_request", err)
	}
	if _, err := s.Thread(ctx, "thr_missing"); protocol.CodeOf(err) != protocol.CodeNotFound {
		t.Errorf("Thread(missing) error = %v, want not_found", err)
	}
}

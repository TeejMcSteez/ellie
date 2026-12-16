package store

import (
	"errors"
	"slices"
	"testing"
)

func TestThreads(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()

	root, err := s.AddMessage(ctx, "", "user", "look into flights")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, title, root string
	}{
		{name: "rooted on a message", title: "Flights", root: root.ID},
		{name: "on its own", title: "Task thread", root: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created, err := s.CreateThread(ctx, tt.title, tt.root)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Thread(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got != created || got.Title != tt.title || got.RootMessageID != tt.root || !got.CreatedAt.Equal(testTime) {
				t.Errorf("Thread() = %+v, want %+v", got, created)
			}
		})
	}

	if _, err := s.Thread(ctx, "thr_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Thread(missing) error = %v, want ErrNotFound", err)
	}
}

func TestAddMessageNeedsExistingThread(t *testing.T) {
	s := openTest(t)
	if _, err := s.AddMessage(t.Context(), "thr_missing", "user", "hi"); err == nil {
		t.Error("AddMessage() to a missing thread succeeded")
	}
}

func TestMessagesPaging(t *testing.T) {
	s := openTest(t)
	ctx := t.Context()

	thread, err := s.CreateThread(ctx, "side", "")
	if err != nil {
		t.Fatal(err)
	}
	var main []Message
	for _, text := range []string{"one", "two", "three", "four", "five"} {
		m, err := s.AddMessage(ctx, "", "user", text)
		if err != nil {
			t.Fatal(err)
		}
		main = append(main, m)
	}
	inThread, err := s.AddMessage(ctx, thread.ID, "agent", "in the thread")
	if err != nil {
		t.Fatal(err)
	}

	texts := func(ms []Message) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.Text)
		}
		return out
	}
	tests := []struct {
		name   string
		thread string
		page   Page
		want   []string
	}{
		{name: "main, all", page: Page{}, want: []string{"one", "two", "three", "four", "five"}},
		{name: "main, newest two", page: Page{Limit: 2}, want: []string{"four", "five"}},
		{name: "main, two before four", page: Page{Before: main[3].ID, Limit: 2}, want: []string{"two", "three"}},
		{name: "main, before the first", page: Page{Before: main[0].ID}, want: nil},
		{name: "main, unknown before", page: Page{Before: "msg_missing"}, want: nil},
		{name: "thread", thread: thread.ID, want: []string{inThread.Text}},
		{name: "empty thread", thread: "thr_missing", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Messages(ctx, tt.thread, tt.page)
			if err != nil {
				t.Fatal(err)
			}
			if g := texts(got); !slices.Equal(g, tt.want) {
				t.Errorf("Messages() = %q, want %q", g, tt.want)
			}
		})
	}

	got, err := s.Messages(ctx, thread.ID, Page{})
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != inThread {
		t.Errorf("message read back as %+v, want %+v", got[0], inThread)
	}
}

func TestPageLimit(t *testing.T) {
	tests := []struct{ in, want int }{
		{0, DefaultLimit},
		{-1, DefaultLimit},
		{10, 10},
		{MaxLimit + 1, MaxLimit},
	}
	for _, tt := range tests {
		if got := (Page{Limit: tt.in}).limit(); got != tt.want {
			t.Errorf("Page{Limit: %d}.limit() = %d, want %d", tt.in, got, tt.want)
		}
	}
}

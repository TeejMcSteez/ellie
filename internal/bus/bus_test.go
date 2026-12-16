package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"ellie/internal/protocol"
)

// receive returns the next event on s, failing the test if none arrives soon.
func receive(t *testing.T, s *Subscription) protocol.Event {
	t.Helper()
	select {
	case e, ok := <-s.Events():
		if !ok {
			t.Fatal("subscription closed")
		}
		return e
	case <-time.After(time.Second):
		t.Fatal("no event")
		return protocol.Event{}
	}
}

// pending returns the events already waiting on s.
func pending(s *Subscription) []protocol.Event {
	var got []protocol.Event
	for {
		select {
		case e := <-s.Events():
			got = append(got, e)
		default:
			return got
		}
	}
}

func TestPublishDeliversInOrder(t *testing.T) {
	b := New(0)
	s := b.Subscribe(t.Context(), nil)

	for i := range 3 {
		if err := b.Publish("tick", map[string]int{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		e := receive(t, s)
		wantData := fmt.Sprintf(`{"n":%d}`, i)
		if e.Source != "" || e.Topic != "tick" || e.Seq != uint64(i+1) || string(e.Data) != wantData {
			t.Errorf("event %d = %+v (data %s)", i, e, e.Data)
		}
	}
}

func TestPublishNilData(t *testing.T) {
	b := New(0)
	s := b.Subscribe(t.Context(), nil)
	if err := b.Publish("ping", nil); err != nil {
		t.Fatal(err)
	}
	if e := receive(t, s); e.Data != nil {
		t.Errorf("Data = %s, want nil", e.Data)
	}
}

func TestPublishErrors(t *testing.T) {
	tests := []struct {
		name  string
		topic string
		data  any
	}{
		{name: "empty topic", topic: "", data: nil},
		{name: "unencodable data", topic: "x", data: make(chan int)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := New(0)
			s := b.Subscribe(t.Context(), nil)
			if err := b.Publish(tt.topic, tt.data); err == nil {
				t.Error("Publish() = nil, want an error")
			}
			if got := pending(s); len(got) != 0 {
				t.Errorf("delivered %v after a failed publish", got)
			}
			if err := b.Publish("ok", nil); err != nil {
				t.Fatal(err)
			}
			if e := receive(t, s); e.Seq != 1 {
				t.Errorf("Seq after a failed publish = %d, want 1", e.Seq)
			}
		})
	}
}

func TestSubscribeFilters(t *testing.T) {
	b := New(0)
	tasks := b.Subscribe(t.Context(), func(e protocol.Event) bool { return e.Topic == "task.updated" })
	all := b.Subscribe(t.Context(), nil)

	for _, topic := range []string{"run.delta", "task.updated", "run.delta"} {
		if err := b.Publish(topic, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := pending(tasks); len(got) != 1 || got[0].Topic != "task.updated" || got[0].Seq != 2 {
		t.Errorf("filtered subscriber got %+v", got)
	}
	if got := pending(all); len(got) != 3 {
		t.Errorf("unfiltered subscriber got %d events, want 3", len(got))
	}
}

func TestForwardKeepsSourceAndSeq(t *testing.T) {
	b := New(0)
	s := b.Subscribe(t.Context(), nil)

	child := protocol.Event{Source: "work", Topic: "task.updated", Seq: 42, Data: json.RawMessage(`{}`)}
	b.Forward(child)
	if err := b.Publish("local", nil); err != nil {
		t.Fatal(err)
	}

	if got := receive(t, s); got.Source != child.Source || got.Seq != child.Seq || got.Topic != child.Topic {
		t.Errorf("forwarded event = %+v, want %+v", got, child)
	}
	if got := receive(t, s); got.Source != "" || got.Seq != 1 {
		t.Errorf("local event after forward = %+v, want seq 1 from the bus itself", got)
	}
}

func TestSlowSubscriberDropsWithoutBlocking(t *testing.T) {
	b := New(2)
	slow := b.Subscribe(t.Context(), nil)
	fast := b.Subscribe(t.Context(), nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 5 {
			if err := b.Publish("tick", nil); err != nil {
				t.Error(err)
			}
			<-fast.Events()
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Publish blocked on a full subscriber")
	}

	got := pending(slow)
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Errorf("slow subscriber got %+v, want seq 1 and 2", got)
	}
	if d := slow.Dropped(); d != 3 {
		t.Errorf("Dropped() = %d, want 3", d)
	}
	if d := fast.Dropped(); d != 0 {
		t.Errorf("fast subscriber Dropped() = %d, want 0", d)
	}
}

func TestCancelEndsSubscription(t *testing.T) {
	b := New(0)
	ctx, cancel := context.WithCancel(t.Context())
	s := b.Subscribe(ctx, nil)
	cancel()

	select {
	case _, ok := <-s.Events():
		if ok {
			t.Fatal("got an event, want a closed channel")
		}
	case <-time.After(time.Second):
		t.Fatal("channel not closed after cancel")
	}
	// Publishing after the subscription ended must not panic on the closed channel.
	if err := b.Publish("after", nil); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentPublishersKeepOrder(t *testing.T) {
	const publishers, each = 8, 100
	b := New(publishers * each)
	s := b.Subscribe(t.Context(), nil)

	var wg sync.WaitGroup
	for range publishers {
		wg.Go(func() {
			for range each {
				if err := b.Publish("tick", nil); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	got := pending(s)
	if len(got) != publishers*each {
		t.Fatalf("got %d events, want %d", len(got), publishers*each)
	}
	for i, e := range got {
		if e.Seq != uint64(i+1) {
			t.Fatalf("event %d has seq %d, want %d", i, e.Seq, i+1)
		}
	}
}

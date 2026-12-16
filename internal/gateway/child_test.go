package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/provider/fake"
	"ellie/internal/store"
)

// localChild is an in-process child gateway that closes its store when it
// stops, as cmd/ellie's children do.
type localChild struct {
	*Gateway
	st *store.Store
}

func (c localChild) Run(ctx context.Context) error {
	return errors.Join(c.Gateway.Run(ctx), c.st.Close())
}

// newChild returns a NewChild that builds gateway id over a store in dir.
// Each build reopens the same store, as a restarted child would. mount, if
// set, mounts the child's own children.
func newChild(dir, id string, coordinator []fake.Turn, mount func(*Gateway) error) NewChild {
	return func(ctx context.Context) (Child, error) {
		g, st, err := newGateway(ctx, filepath.Join(dir, id+".db"), id, coordinator, nil)
		if err != nil {
			return nil, err
		}
		if mount != nil {
			if err := mount(g); err != nil {
				return nil, errors.Join(err, st.Close())
			}
		}
		return localChild{g, st}, nil
	}
}

// waitUp calls gateway.info at target until it answers, and returns it.
func waitUp(t *testing.T, g *Gateway, target protocol.Path) InfoResult {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		res, err := g.Call(t.Context(), protocol.Request{Method: MethodInfo, Target: target})
		if err == nil {
			var info InfoResult
			if err := json.Unmarshal(res, &info); err != nil {
				t.Fatal(err)
			}
			return info
		}
		if protocol.CodeOf(err) != protocol.CodeUnavailable || time.Now().After(deadline) {
			t.Fatalf("gateway.info at %q: %v", target, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitEvent reads events until one matches, failing after a while.
func waitEvent(t *testing.T, events <-chan protocol.Event, match func(protocol.Event) bool) protocol.Event {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case e := <-events:
			if match(e) {
				return e
			}
		case <-timeout:
			t.Fatal("timed out waiting for an event")
		}
	}
}

// TestTreeOfThree is stage 8's first proof: root owns work, which owns
// research. Requests reach research through its path, and its events reach
// root's watchers with that path as their source.
func TestTreeOfThree(t *testing.T) {
	dir := t.TempDir()
	root, _ := newTest(t, nil, nil)
	research := newChild(dir, "research", []fake.Turn{fake.Text("Hello from research.")}, nil)
	work := newChild(dir, "work", nil, func(g *Gateway) error { return g.Mount("research", research) })
	if err := root.Mount("work", work); err != nil {
		t.Fatal(err)
	}
	events, err := root.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, root)

	if info := waitUp(t, root, "work/research"); info.ID != "research" {
		t.Errorf("gateway.info at work/research has ID %q", info.ID)
	}
	info := waitUp(t, root, "work")
	if want := []ChildStatus{{ID: "research", Up: true}}; info.ID != "work" || len(info.Children) != 1 || info.Children[0] != want[0] {
		t.Errorf("gateway.info at work = %+v, want work with research up", info)
	}

	params, _ := json.Marshal(ChatSendParams{Text: "Hi"})
	if _, err := root.Call(t.Context(), protocol.Request{Method: MethodChatSend, Target: "work/research", Params: params}); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, events, func(e protocol.Event) bool {
		var m chat.Message
		return e.Topic == chat.TopicMessageCreated && json.Unmarshal(e.Data, &m) == nil &&
			m.Text == "Hello from research." && e.Source == "work/research"
	})

	// The reply is in research's own conversation, not in root's.
	var mine ChatListResult
	call(t, root, MethodChatList, ChatListParams{}, &mine)
	if len(mine.Messages) != 0 {
		t.Errorf("root's conversation has %d messages, want none", len(mine.Messages))
	}
}

// panicky is a child whose Run panics.
type panicky struct{ localChild }

func (p panicky) Run(context.Context) error {
	defer func() { _ = p.st.Close() }()
	panic("boom")
}

// TestChildRestart is stage 8's second proof: a child that panics is
// replaced, and its parent keeps serving meanwhile.
func TestChildRestart(t *testing.T) {
	dir := t.TempDir()
	root, _ := newTest(t, nil, nil)
	root.restartMin, root.restartMax = 50*time.Millisecond, 50*time.Millisecond
	healthy := newChild(dir, "work", nil, nil)
	var builds atomic.Int32
	err := root.Mount("work", func(ctx context.Context) (Child, error) {
		c, err := healthy(ctx)
		if err == nil && builds.Add(1) == 1 {
			return panicky{c.(localChild)}, nil
		}
		return c, err
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := root.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, root)

	down := waitEvent(t, events, func(e protocol.Event) bool { return e.Topic == TopicChildDown })
	var status ChildStatus
	if err := json.Unmarshal(down.Data, &status); err != nil || status.ID != "work" || !strings.Contains(status.Error, "boom") {
		t.Errorf("%s = %s, want work down with the panic", TopicChildDown, down.Data)
	}

	// Root answers while work is down.
	var info InfoResult
	call(t, root, MethodInfo, nil, &info)
	if info.ID != "root" {
		t.Errorf("gateway.info = %+v", info)
	}

	if info := waitUp(t, root, "work"); info.ID != "work" {
		t.Errorf("gateway.info at work has ID %q", info.ID)
	}
	if n := builds.Load(); n != 2 {
		t.Errorf("work was built %d times, want 2", n)
	}
}

func TestCallDownChild(t *testing.T) {
	root, _ := newTest(t, nil, nil)
	root.restartMin, root.restartMax = time.Hour, time.Hour
	if err := root.Mount("work", func(context.Context) (Child, error) { return nil, errors.New("no such config") }); err != nil {
		t.Fatal(err)
	}
	events, err := root.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, root)
	waitEvent(t, events, func(e protocol.Event) bool { return e.Topic == TopicChildDown })

	tests := []struct {
		target protocol.Path
		want   protocol.Code
	}{
		{"work", protocol.CodeUnavailable},
		{"work/research", protocol.CodeUnavailable},
		{"home", protocol.CodeNotFound},
	}
	for _, tt := range tests {
		_, err := root.Call(t.Context(), protocol.Request{Method: MethodInfo, Target: tt.target})
		if protocol.CodeOf(err) != tt.want {
			t.Errorf("call at %q: error = %v, want code %s", tt.target, err, tt.want)
		}
	}

	var info InfoResult
	call(t, root, MethodInfo, nil, &info)
	if len(info.Children) != 1 || info.Children[0].Up || !strings.Contains(info.Children[0].Error, "no such config") {
		t.Errorf("gateway.info children = %+v, want work down with its error", info.Children)
	}
}

func TestMountErrors(t *testing.T) {
	g, _ := newTest(t, nil, nil)
	build := func(context.Context) (Child, error) { return nil, errors.New("unused") }
	if err := g.Mount("work", build); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"work", "Work", ""} {
		if err := g.Mount(id, build); err == nil {
			t.Errorf("Mount(%q) succeeded, want an error", id)
		}
	}
}

// echoing is a child whose events have already come a long way down, as
// they do when two gateways are mounted on each other.
type echoing struct{}

func (echoing) Call(context.Context, protocol.Request) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (echoing) Events(ctx context.Context) (<-chan protocol.Event, error) {
	out := make(chan protocol.Event)
	go func() {
		defer close(out)
		deep := protocol.Path(strings.Repeat("a/", protocol.MaxDepth-1) + "a")
		select {
		case out <- protocol.Event{Source: deep, Topic: "x", Data: json.RawMessage(`{}`)}:
		case <-ctx.Done():
			return
		}
		<-ctx.Done()
	}()
	return out, nil
}

func (echoing) Instances() []string { return []string{"other"} }

func (echoing) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func TestChildTooDeep(t *testing.T) {
	root, _ := newTest(t, nil, nil)
	if err := root.Mount("loop", func(context.Context) (Child, error) { return echoing{}, nil }); err != nil {
		t.Fatal(err)
	}
	events, err := root.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, root)
	down := waitEvent(t, events, func(e protocol.Event) bool { return e.Topic == TopicChildDown })
	var status ChildStatus
	if err := json.Unmarshal(down.Data, &status); err != nil || !strings.Contains(status.Error, "mounted on this gateway in turn") {
		t.Errorf("%s = %s, want the child dropped as a loop", TopicChildDown, down.Data)
	}
}

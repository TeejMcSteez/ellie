package dispatch

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/provider/fake"
	"ellie/internal/task"
)

// fakeGateways is one gateway below, "work", whose tasks the test moves by
// hand.
type fakeGateways struct {
	mu       sync.Mutex
	tasks    map[string]task.Task
	down     bool     // Task fails as if work could not be reached
	messages []string // follow-ups sent, as "ID: text"
	clock    int      // seconds of work's clock, advanced by every change
}

func (f *fakeGateways) Below(context.Context) []Remote {
	return []Remote{{Path: "work", Agents: []string{"researcher"}}}
}

func (f *fakeGateways) StartTask(_ context.Context, path, title, _, agentName string) (task.Task, error) {
	if path != "work" || agentName != "researcher" {
		return task.Task{}, protocol.Errorf(protocol.CodeNotFound, "no gateway or agent there")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t := task.Task{ID: "tsk_remote", Title: title, Agent: agentName, State: task.Queued, UpdatedAt: f.tick()}
	f.tasks[t.ID] = t
	return t, nil
}

func (f *fakeGateways) MessageTask(_ context.Context, _, id, text string) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return task.Task{}, protocol.Errorf(protocol.CodeNotFound, "no task %s", id)
	}
	if !task.CanMove(t.State, task.Queued) {
		return task.Task{}, protocol.Errorf(protocol.CodeConflict, "task %s is %s", id, t.State)
	}
	f.messages = append(f.messages, id+": "+text)
	t.State, t.UpdatedAt = task.Queued, f.tick()
	f.tasks[id] = t
	return t, nil
}

// tick advances work's clock; call it with f.mu held.
func (f *fakeGateways) tick() time.Time {
	f.clock++
	return time.Unix(int64(f.clock), 0).UTC()
}

func (f *fakeGateways) Task(_ context.Context, _, id string) (task.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return task.Task{}, protocol.Errorf(protocol.CodeUnavailable, "work is down")
	}
	t, ok := f.tasks[id]
	if !ok {
		return task.Task{}, protocol.Errorf(protocol.CodeNotFound, "no task %s", id)
	}
	return t, nil
}

// set changes a task on the fake gateway and returns it.
func (f *fakeGateways) set(id string, state task.State, report string) task.Task {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tasks[id]
	t.State, t.Report, t.UpdatedAt = state, report, f.tick()
	f.tasks[id] = t
	return t
}

// delegateEnv is an env whose coordinator starts a task on work and then
// passes on whatever report comes back.
func delegateEnv(t *testing.T) (*env, *fakeGateways) {
	t.Helper()
	e := setup(t, []fake.Turn{
		fake.Call("c1", "start_task", `{"title":"Lab results","brief":"Read the results.","agent":"work/researcher"}`),
		fake.Text("I've asked the lab."),
		fake.Text("The lab says all clear."),
	}, nil)
	g := &fakeGateways{tasks: map[string]task.Task{}}
	e.d.Reach(g)
	e.start(t)
	if _, err := e.d.Send(t.Context(), "Ask the lab about my results."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the coordinator to start the task", message(chat.AuthorAgent, "I've asked the lab."))
	return e, g
}

// watch runs Watch until the test ends.
func watch(t *testing.T, d *Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.Watch(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// forward sends a task event as if it came up from work.
func forward(t *testing.T, e *env, tk task.Task) {
	t.Helper()
	data, err := json.Marshal(tk)
	if err != nil {
		t.Fatal(err)
	}
	e.bus.Forward(protocol.Event{Source: "work", Topic: task.TopicUpdated, Data: data})
}

func TestDelegate(t *testing.T) {
	e, g := delegateEnv(t)

	// The coordinator was offered work's agent, and told where its task went.
	req := e.coordinator.Requests()[0]
	var offered string
	for _, def := range req.Tools {
		if def.Name == "start_task" {
			offered = string(def.InputSchema)
		}
	}
	if !strings.Contains(offered, `"work/researcher"`) || !strings.Contains(offered, `"worker"`) {
		t.Errorf("start_task schema = %s, want both agents", offered)
	}
	if got := toolResults(e.coordinator.Requests()[1].Messages); got != "Started task tsk_remote on gateway work." {
		t.Errorf("start_task result = %q, want it to name the gateway", got)
	}

	ds, err := e.tasks.Delegations(t.Context(), 0)
	if err != nil || len(ds) != 1 || ds[0].Gateway != "work" || ds[0].TaskID != "tsk_remote" || ds[0].State != task.Queued {
		t.Fatalf("delegations = %+v, %v; want the queued task on work", ds, err)
	}

	watch(t, e.d)
	forward(t, e, g.set("tsk_remote", task.Working, ""))
	forward(t, e, g.set("tsk_remote", task.Done, "All clear."))
	e.waitFor(t, "the report", message(chat.AuthorSystem, `Task "Lab results" (tsk_remote on gateway work) is done. Its report:`+"\n\nAll clear."))
	e.waitFor(t, "the coordinator to pass it on", message(chat.AuthorAgent, "The lab says all clear."))

	// The same event again reports nothing more.
	forward(t, e, g.set("tsk_remote", task.Done, "All clear."))
	ds, err = e.tasks.Delegations(t.Context(), 0)
	if err != nil || ds[0].State != task.Done {
		t.Errorf("delegation = %+v, %v; want done", ds, err)
	}
	if n := authors(mustList(t, e)); n[chat.AuthorSystem] != 1 {
		t.Errorf("main conversation has %d notes, want 1", n[chat.AuthorSystem])
	}
}

func TestDelegateCatchUp(t *testing.T) {
	tests := []struct {
		name  string
		move  func(g *fakeGateways)
		note  string // "" means none
		state task.State
	}{
		{
			name:  "finished while unwatched",
			move:  func(g *fakeGateways) { g.set("tsk_remote", task.Failed, "The lab was closed.") },
			note:  `(tsk_remote on gateway work) failed. Its report:` + "\n\nThe lab was closed.",
			state: task.Failed,
		},
		{
			name: "gone from the gateway",
			move: func(g *fakeGateways) {
				g.mu.Lock()
				defer g.mu.Unlock()
				delete(g.tasks, "tsk_remote")
			},
			note:  "Gateway work no longer has this task.",
			state: task.Failed,
		},
		{
			name: "gateway down",
			move: func(g *fakeGateways) {
				g.set("tsk_remote", task.Done, "Too late.")
				g.mu.Lock()
				defer g.mu.Unlock()
				g.down = true
			},
			state: task.Queued,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, g := delegateEnv(t)
			tt.move(g)
			e.d.catchUpAll(t.Context())
			if tt.note != "" {
				e.waitFor(t, "the report", message(chat.AuthorSystem, tt.note))
			}
			ds, err := e.tasks.Delegations(t.Context(), 0)
			if err != nil || ds[0].State != tt.state {
				t.Errorf("delegation = %+v, %v; want %s", ds, err, tt.state)
			}
		})
	}
}

func TestDelegateCanceledIsQuiet(t *testing.T) {
	e, g := delegateEnv(t)
	watch(t, e.d)
	forward(t, e, g.set("tsk_remote", task.Canceled, ""))
	e.waitFor(t, "the delegation to move", func(ev protocol.Event) bool {
		var d task.Delegation
		return ev.Topic == task.TopicDelegationUpdated && json.Unmarshal(ev.Data, &d) == nil && d.State == task.Canceled
	})
	if n := authors(mustList(t, e)); n[chat.AuthorSystem] != 0 {
		t.Errorf("main conversation has %d notes, want none for a canceled task", n[chat.AuthorSystem])
	}
}

func TestDelegateRejects(t *testing.T) {
	e := setup(t, nil, nil)
	tests := []struct {
		agent string
		code  protocol.Code
	}{
		{"work/researcher", protocol.CodeBadRequest}, // nothing below yet
		{"/researcher", protocol.CodeBadRequest},
	}
	for _, tt := range tests {
		if _, err := e.d.StartTask(t.Context(), "T", "B", tt.agent); protocol.CodeOf(err) != tt.code {
			t.Errorf("StartTask(%q) error = %v, want %s", tt.agent, err, tt.code)
		}
	}
	e.d.Reach(&fakeGateways{tasks: map[string]task.Task{}})
	for _, agentName := range []string{"/researcher", "lab/researcher", "work/nobody"} {
		if _, err := e.d.StartTask(t.Context(), "T", "B", agentName); err == nil {
			t.Errorf("StartTask(%q) succeeded, want an error", agentName)
		}
	}
	if ds, err := e.tasks.Delegations(t.Context(), 0); err != nil || len(ds) != 0 {
		t.Errorf("delegations = %v, %v; want none", ds, err)
	}
}

func mustList(t *testing.T, e *env) []chat.Message {
	t.Helper()
	msgs, err := e.chat.List(t.Context(), "", chat.Page{})
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

// toolResults joins the content of every tool result in msgs.
func toolResults(msgs []provider.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.ToolResult != nil {
				b.WriteString(p.ToolResult.Content)
			}
		}
	}
	return b.String()
}

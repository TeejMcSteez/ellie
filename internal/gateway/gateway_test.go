package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/chat"
	"ellie/internal/dispatch"
	"ellie/internal/protocol"
	"ellie/internal/provider/fake"
	"ellie/internal/routine"
	"ellie/internal/run"
	"ellie/internal/store"
	"ellie/internal/task"
	"ellie/internal/tool"
)

// newTest returns a gateway over real services whose coordinator and worker
// play the given scripts. The gateway is not running.
func newTest(t *testing.T, coordinator, worker []fake.Turn) (*Gateway, *store.Store) {
	t.Helper()
	g, st, err := newGateway(t.Context(), filepath.Join(t.TempDir(), "ellie.db"), "root", coordinator, worker)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() }) // a test may have closed it already
	return g, st
}

// newGateway is newTest for a gateway with any ID and its store at dbPath.
// The caller closes the store.
func newGateway(ctx context.Context, dbPath, id string, coordinator, worker []fake.Turn) (*Gateway, *store.Store, error) {
	return testGateway{dbPath: dbPath, id: id, coordinator: coordinator, worker: worker}.build(ctx)
}

// testGateway says how to build a gateway over real services for a test.
type testGateway struct {
	dbPath, id          string
	coordinator, worker []fake.Turn   // the scripts the two agents play
	coordinatorTools    []string      // nil means start_task alone
	tools               []tool.Tool   // tools the worker may use besides update_task
	clock               routine.Clock // the routines' clock; nil means the system's
}

// build returns the gateway, not running, and its store, which the caller
// closes.
func (tg testGateway) build(ctx context.Context) (*Gateway, *store.Store, error) {
	st, err := store.Open(ctx, tg.dbPath)
	if err != nil {
		return nil, nil, err
	}
	b := bus.New(0)
	log := slog.New(slog.DiscardHandler)
	deps := Deps{Bus: b, Chat: chat.New(st, b), Tasks: task.New(st, b), Runs: run.New(run.Config{Log: log}, b)}
	coordinatorTools := tg.coordinatorTools
	if coordinatorTools == nil {
		coordinatorTools = []string{"start_task"}
	}
	workerTools := []string{"update_task"}
	for _, t := range tg.tools {
		workerTools = append(workerTools, t.Spec().Name)
	}
	deps.Dispatch, err = dispatch.New(dispatch.Config{
		Coordinator: "coordinator",
		Agents: map[string]dispatch.Agent{
			"coordinator": {Runner: agent.Loop{Provider: fake.New(tg.coordinator...)}, Tools: coordinatorTools},
			"worker":      {Runner: agent.Loop{Provider: fake.New(tg.worker...)}, Tools: workerTools},
		},
		Tools: tg.tools,
		Log:   log,
	}, dispatch.Deps{Bus: b, Chat: deps.Chat, Tasks: deps.Tasks, Runs: deps.Runs, Memory: st})
	if err == nil {
		deps.Routines = routine.New(routine.Config{Agents: deps.Dispatch.Workers(), Clock: tg.clock, Log: log},
			st, b, RoutineTasks(deps.Dispatch, deps.Tasks))
		var g *Gateway
		if g, err = New(Config{ID: tg.id, Log: log}, deps); err == nil {
			return g, st, nil
		}
	}
	return nil, nil, errors.Join(err, st.Close())
}

// start runs g until the test ends.
func start(t *testing.T, g *Gateway) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// call calls a method and decodes its result into out, failing on error.
func call(t *testing.T, g *Gateway, method string, params, out any) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.Call(t.Context(), protocol.Request{Method: method, Params: raw})
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	if out != nil {
		if err := json.Unmarshal(res, out); err != nil {
			t.Fatalf("%s result %s: %v", method, res, err)
		}
	}
}

// TestMessageToTaskToReply is stage 5's proof: a message makes the
// coordinator start a task, the worker finishes it, and the coordinator's
// reply about it appears in the main conversation, all through Call and
// Events.
func TestMessageToTaskToReply(t *testing.T) {
	g, _ := newTest(t,
		[]fake.Turn{
			fake.Call("c1", "start_task", `{"title":"Dentist","brief":"Find one open on Saturdays.","agent":"worker"}`),
			fake.Text("I've asked for Saturday dentists."),
			fake.Text("Lakeview has 1:15 PM on Saturday."),
		},
		[]fake.Turn{
			fake.Call("w1", "update_task", `{"steps":[{"text":"Search","done":true}]}`),
			fake.Text("Lakeview Family Dental has 1:15 PM."),
		})
	events, err := g.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, g)

	var sent chat.Message
	call(t, g, MethodChatSend, ChatSendParams{Text: "Find me a dentist for Saturday."}, &sent)
	if sent.Author != chat.AuthorUser || sent.ID == "" {
		t.Errorf("chat.send returned %+v, want the stored message", sent)
	}

	seen := map[string]bool{}
	timeout := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case e := <-events:
			seen[e.Topic] = true
			var m chat.Message
			if e.Topic == chat.TopicMessageCreated && json.Unmarshal(e.Data, &m) == nil &&
				m.Author == chat.AuthorAgent && strings.Contains(m.Text, "Lakeview has 1:15 PM") {
				done = true
			}
		case <-timeout:
			t.Fatalf("timed out; saw topics %v", seen)
		}
	}
	for _, topic := range []string{
		chat.TopicMessageCreated, chat.TopicThreadCreated, task.TopicCreated, task.TopicUpdated,
		run.TopicStarted, string(agent.EventToolCall), string(agent.EventToolResult), string(agent.EventDelta), run.TopicFinished,
	} {
		if !seen[topic] {
			t.Errorf("no %s event", topic)
		}
	}

	var tasks TaskListResult
	call(t, g, MethodTaskList, Empty{}, &tasks)
	if len(tasks.Tasks) != 1 || tasks.Tasks[0].State != task.Done {
		t.Fatalf("task.list = %+v, want one done task", tasks.Tasks)
	}
	var got TaskGetResult
	call(t, g, MethodTaskGet, IDParams{ID: tasks.Tasks[0].ID}, &got)
	if got.Task.Report != "Lakeview Family Dental has 1:15 PM." || len(got.Transcript) != 4 {
		t.Errorf("task.get = %+v with %d transcript entries", got.Task, len(got.Transcript))
	}
	var thread ChatListResult
	call(t, g, MethodChatList, ChatListParams{ThreadID: got.Task.ThreadID}, &thread)
	if len(thread.Messages) != 1 || thread.Messages[0].Text != got.Task.Report {
		t.Errorf("task thread = %+v, want the report", thread.Messages)
	}
}

func TestCallErrors(t *testing.T) {
	g, st := newTest(t, nil, nil)
	tests := []struct {
		name string
		req  protocol.Request
		want protocol.Code
	}{
		{"unknown method", protocol.Request{Method: "chat.delete"}, protocol.CodeNotFound},
		{"child gateway", protocol.Request{Method: MethodInfo, Target: "work"}, protocol.CodeNotFound},
		{"invalid path", protocol.Request{Method: MethodInfo, Target: "Work!"}, protocol.CodeBadRequest},
		{"unknown param", protocol.Request{Method: MethodChatSend, Params: json.RawMessage(`{"text":"hi","to":"x"}`)}, protocol.CodeBadRequest},
		{"wrong param type", protocol.Request{Method: MethodTaskList, Params: json.RawMessage(`{"limit":"ten"}`)}, protocol.CodeBadRequest},
		{"empty message", protocol.Request{Method: MethodChatSend, Params: json.RawMessage(`{"text":""}`)}, protocol.CodeBadRequest},
		{"missing task", protocol.Request{Method: MethodTaskGet, Params: json.RawMessage(`{"id":"tsk_missing"}`)}, protocol.CodeNotFound},
		{"missing thread", protocol.Request{Method: MethodThreadGet, Params: json.RawMessage(`{"id":"thr_missing"}`)}, protocol.CodeNotFound},
		{"approve nothing", protocol.Request{Method: MethodRunApprove, Params: json.RawMessage(`{"callId":"call_1"}`)}, protocol.CodeNotFound},
		{"approve without ID", protocol.Request{Method: MethodRunDeny}, protocol.CodeBadRequest},
		{"task for the coordinator", protocol.Request{Method: MethodTaskCreate,
			Params: json.RawMessage(`{"title":"x","brief":"y","agent":"coordinator"}`)}, protocol.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := g.Call(t.Context(), tt.req)
			if protocol.CodeOf(err) != tt.want {
				t.Errorf("Call error = %v, want code %s", err, tt.want)
			}
		})
	}

	// A failure inside the gateway reaches the caller as internal, without
	// its details.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := g.Call(t.Context(), protocol.Request{Method: MethodChatList})
	if protocol.CodeOf(err) != protocol.CodeInternal || strings.Contains(err.Error(), "sql") {
		t.Errorf("Call on a closed store: error = %v, want internal with no details", err)
	}
}

func TestSmallMethods(t *testing.T) {
	g, _ := newTest(t, nil, []fake.Turn{{Hang: true}})
	start(t, g)

	var info InfoResult
	call(t, g, MethodInfo, nil, &info)
	if info.ID != "root" || len(info.Methods) != 19 || fmt.Sprint(info.Agents) != "[worker]" {
		t.Errorf("gateway.info = %+v, want root, 19 methods and the worker", info)
	}

	call(t, g, MethodMemorySet, MemoryParams{Text: "Prefers aisle seats."}, nil)
	var mem MemoryParams
	call(t, g, MethodMemoryGet, nil, &mem)
	if mem.Text != "Prefers aisle seats." {
		t.Errorf("memory.get = %q", mem.Text)
	}

	var created, canceled task.Task
	call(t, g, MethodTaskCreate, TaskCreateParams{Title: "Long job", Brief: "Take your time.", Agent: "worker"}, &created)
	call(t, g, MethodTaskCancel, IDParams{ID: created.ID}, &canceled)
	if canceled.ID != created.ID || canceled.State != task.Canceled {
		t.Errorf("task.cancel = %+v, want the task canceled", canceled)
	}

	var pending RunPendingResult
	call(t, g, MethodRunPending, nil, &pending)
	if pending.Approvals == nil || len(pending.Approvals) != 0 {
		t.Errorf("run.pending = %+v, want an empty list", pending)
	}

	var empty ChatListResult
	raw, err := g.Call(t.Context(), protocol.Request{Method: MethodChatList})
	if err != nil || json.Unmarshal(raw, &empty) != nil || !strings.Contains(string(raw), `"messages":[]`) {
		t.Errorf("chat.list on an empty conversation = %s, %v; want an empty list", raw, err)
	}
}

func TestNewRejectsBadID(t *testing.T) {
	if _, err := New(Config{ID: "Root Gateway"}, Deps{}); err == nil {
		t.Error("New accepted an invalid ID")
	}
}

func TestRunStoppedWhileStarting(t *testing.T) {
	g, _ := newTest(t, nil, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := g.Run(ctx); err != nil {
		t.Errorf("Run with an ended context = %v, want nil", err)
	}
}

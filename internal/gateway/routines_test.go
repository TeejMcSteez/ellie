package gateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"ellie/internal/protocol"
	"ellie/internal/provider/fake"
	"ellie/internal/routine"
	"ellie/internal/routine/routinetest"
	"ellie/internal/task"
	"ellie/internal/tool"
)

// TestRoutineWaitsForApproval is stage 10's proof: a routine fires on its
// schedule into an ordinary task, and a tool that needs approval still waits
// for the person, since a schedule never counts as their yes.
func TestRoutineWaitsForApproval(t *testing.T) {
	sent := make(chan struct{}, 1)
	guarded := tool.Func(tool.Spec{Name: "send_email", InputSchema: json.RawMessage(`{"type":"object"}`), NeedsApproval: true},
		func(context.Context, struct{}) (tool.Result, error) {
			sent <- struct{}{}
			return tool.Result{Content: "sent"}, nil
		})
	clock := routinetest.NewClock(time.Date(2026, 1, 5, 7, 45, 0, 0, time.UTC))
	g, _, err := testGateway{
		dbPath:      filepath.Join(t.TempDir(), "ellie.db"),
		id:          "root",
		coordinator: []fake.Turn{fake.Text("Your morning summary went out.")},
		worker:      []fake.Turn{fake.Call("w1", "send_email", `{}`), fake.Text("Sent the summary.")},
		tools:       []tool.Tool{guarded},
		clock:       clock,
	}.build(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	var r routine.Routine
	call(t, g, MethodRoutineCreate, routine.Input{
		Name: "Morning summary", Schedule: "0 8 * * *", Prompt: "Email me a summary.", Agent: "worker", Enabled: true,
	}, &r)
	if r.NextAt == nil || r.NextAt.Hour() != 8 {
		t.Fatalf("routine.create = %+v, want it next at 8:00", r)
	}
	start(t, g)
	clock.Advance(15 * time.Minute)

	// The call waits before the task is moved to needs_input, so wait for
	// both.
	var pending RunPendingResult
	var tasks TaskListResult
	waitUntil(t, "the routine's task to wait for approval", func() bool {
		call(t, g, MethodRunPending, Empty{}, &pending)
		call(t, g, MethodTaskList, Empty{}, &tasks)
		return len(pending.Approvals) == 1 && len(tasks.Tasks) == 1 && tasks.Tasks[0].State == task.NeedsInput
	})
	select {
	case <-sent:
		t.Fatal("the email went out without approval")
	default:
	}
	if tasks.Tasks[0].Title != "Morning summary" {
		t.Errorf("task = %+v, want the routine's", tasks.Tasks[0])
	}
	_, err = g.Call(t.Context(), protocol.Request{Method: MethodRoutineRun, Params: mustJSON(t, IDParams{ID: r.ID})})
	if protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("routine.run while its task waits: err = %v, want conflict", err)
	}

	call(t, g, MethodRunApprove, DecisionParams{CallID: pending.Approvals[0].CallID}, nil)
	<-sent
	waitUntil(t, "the routine's task to finish", func() bool {
		var got TaskGetResult
		call(t, g, MethodTaskGet, IDParams{ID: tasks.Tasks[0].ID}, &got)
		return got.Task.State == task.Done
	})

	var list RoutineListResult
	call(t, g, MethodRoutineList, Empty{}, &list)
	if len(list.Routines) != 1 || list.Routines[0].LastTaskID != tasks.Tasks[0].ID {
		t.Errorf("routine.list = %+v, want the routine with its last task", list.Routines)
	}
	call(t, g, MethodRoutineDelete, IDParams{ID: r.ID}, nil)
	call(t, g, MethodRoutineList, Empty{}, &list)
	if len(list.Routines) != 0 {
		t.Errorf("routine.list after delete = %+v", list.Routines)
	}
}

func TestRoutineUpdate(t *testing.T) {
	g, _ := newTest(t, nil, nil)
	var r routine.Routine
	call(t, g, MethodRoutineCreate, routine.Input{
		Name: "Sweep", Schedule: "@daily", Prompt: "Sort the inbox.", Agent: "worker", Enabled: true,
	}, &r)
	var off routine.Routine
	call(t, g, MethodRoutineUpdate, RoutineUpdateParams{ID: r.ID, Input: routine.Input{
		Name: "Sweep", Schedule: "@daily", Prompt: "Sort the inbox.", Agent: "worker",
	}}, &off)
	if off.ID != r.ID || off.Enabled || off.NextAt != nil {
		t.Errorf("routine.update to disabled = %+v", off)
	}
	_, err := g.Call(t.Context(), protocol.Request{Method: MethodRoutineCreate,
		Params: json.RawMessage(`{"name":"x","schedule":"@daily","prompt":"y","agent":"coordinator"}`)})
	if protocol.CodeOf(err) != protocol.CodeBadRequest {
		t.Errorf("routine for the coordinator: err = %v, want bad_request", err)
	}
}

// waitUntil polls cond until it holds or ten seconds pass.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestRoutineFromChat has the coordinator set up a routine from the main
// chat and delete it, which waits for the person's approval.
func TestRoutineFromChat(t *testing.T) {
	clock := routinetest.NewClock(time.Date(2026, 1, 5, 7, 45, 0, 0, time.UTC))
	g, _, err := testGateway{
		dbPath: filepath.Join(t.TempDir(), "ellie.db"),
		id:     "root",
		coordinator: []fake.Turn{
			fake.Call("c1", "save_routine", `{"name":"Inbox sweep","schedule":"0 8 * * 1-5","prompt":"Sort my inbox.","agent":"worker"}`),
			fake.Text("Every weekday at 8, I'll sort your inbox."),
			fake.Call("c2", "list_routines", `{}`),
			fake.Text("Found it."),
			fake.Call("c3", "delete_routine", `{"id":"ROUTINE"}`),
			fake.Text("Deleted."),
		},
		coordinatorTools: []string{"start_task", "list_routines", "save_routine", "delete_routine"},
		clock:            clock,
	}.build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, g)

	var list RoutineListResult
	call(t, g, MethodChatSend, ChatSendParams{Text: "Sort my inbox every weekday at 8."}, nil)
	waitUntil(t, "the routine to be saved", func() bool {
		call(t, g, MethodRoutineList, Empty{}, &list)
		return len(list.Routines) == 1
	})
	r := list.Routines[0]
	if r.Name != "Inbox sweep" || r.Agent != "worker" || !r.Enabled || r.NextAt == nil || r.NextAt.Hour() != 8 {
		t.Errorf("routine = %+v, want Inbox sweep on, next at 8:00", r)
	}

	call(t, g, MethodChatSend, ChatSendParams{Text: "What routines do I have?"}, nil)
	waitUntil(t, "the coordinator to answer", func() bool {
		var msgs ChatListResult
		call(t, g, MethodChatList, ChatListParams{}, &msgs)
		return msgs.Messages[len(msgs.Messages)-1].Text == "Found it."
	})
	// The script cannot know the routine's ID, and need not: a denied call
	// is never run.
	call(t, g, MethodChatSend, ChatSendParams{Text: "Delete it."}, nil)
	var pending RunPendingResult
	waitUntil(t, "the delete to wait for approval", func() bool {
		call(t, g, MethodRunPending, Empty{}, &pending)
		return len(pending.Approvals) == 1 && pending.Approvals[0].Tool == "delete_routine"
	})
	call(t, g, MethodRunDeny, DecisionParams{CallID: pending.Approvals[0].CallID}, nil)
	waitUntil(t, "the coordinator to finish", func() bool {
		var msgs ChatListResult
		call(t, g, MethodChatList, ChatListParams{}, &msgs)
		return msgs.Messages[len(msgs.Messages)-1].Text == "Deleted."
	})
	call(t, g, MethodRoutineList, Empty{}, &list)
	if len(list.Routines) != 1 {
		t.Errorf("after a denied delete there are %d routines, want 1", len(list.Routines))
	}
}

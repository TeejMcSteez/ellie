package dispatch

import (
	"errors"
	"testing"

	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/provider/fake"
	"ellie/internal/task"
)

// startDone has the coordinator start one task, which its worker finishes
// with the first worker turn, and returns the task once it is done.
func startDone(t *testing.T, e *env) task.Task {
	t.Helper()
	e.start(t)
	if _, err := e.d.Send(t.Context(), "Find me a dentist for Saturday."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to finish", taskState(task.Done))
	tasks, err := e.tasks.Recent(t.Context(), 0)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, %v; want one", tasks, err)
	}
	return tasks[0]
}

func TestFollowUpFromThePerson(t *testing.T) {
	e := setup(t,
		[]fake.Turn{
			fake.Call("c1", "start_task", `{"title":"Dentist","brief":"Find one open on Saturdays.","agent":"worker"}`),
			fake.Text("I've asked."),
			fake.Text("Lakeview has 1:15 PM."),
			fake.Text("Parkside has 9:30 AM."),
		},
		[]fake.Turn{
			fake.Text("Lakeview has 1:15 PM."),
			fake.Text("Parkside has 9:30 AM."),
		})
	tk := startDone(t, e)
	e.waitFor(t, "the coordinator to pass on the first report", message(chat.AuthorAgent, "Lakeview"))

	got, err := e.d.MessageTask(t.Context(), "", tk.ID, "Mornings suit me better.", chat.AuthorUser)
	if err != nil || got.State != task.Queued {
		t.Fatalf("MessageTask = %+v, %v; want the task queued", got, err)
	}
	e.waitFor(t, "the second report", message(chat.AuthorSystem, `Task "Dentist" (`+tk.ID+`) is done. Its report:`+"\n\nParkside"))
	e.waitFor(t, "the coordinator to pass it on", message(chat.AuthorAgent, "Parkside has 9:30 AM."))

	// The worker read the follow-up after all it did before.
	history := e.worker.Requests()[1].Messages
	want := []string{"Find one open on Saturdays.", "Lakeview has 1:15 PM.", personPrefix + "Mornings suit me better."}
	if len(history) != len(want) {
		t.Fatalf("second run's history has %d messages, want %d", len(history), len(want))
	}
	for i, w := range want {
		if history[i].Parts[0].Text != w {
			t.Errorf("history[%d] = %q, want %q", i, history[i].Parts[0].Text, w)
		}
	}

	thread, err := e.chat.List(t.Context(), tk.ThreadID, chat.Page{})
	if err != nil || len(thread) != 3 || thread[1].Author != chat.AuthorUser || thread[1].Text != "Mornings suit me better." {
		t.Errorf("thread = %+v, %v; want the first report, the follow-up and the second report", thread, err)
	}
	if done, err := e.tasks.Get(t.Context(), tk.ID); err != nil || done.Report != "Parkside has 9:30 AM." {
		t.Errorf("task = %+v, %v; want the new report", done, err)
	}
}

func TestWaitForReply(t *testing.T) {
	e := setup(t,
		[]fake.Turn{
			fake.Call("c1", "start_task", `{"title":"Dentist","brief":"Find a dentist.","agent":"worker"}`),
			fake.Text("I've asked."),
			fake.Text("It asks which day suits you."),
			fake.Text("Lakeview has 1:15 PM on Saturday."),
		},
		[]fake.Turn{
			fake.Call("w1", "wait_for_reply", `{"question":"Which day?"}`),
			fake.Text("Waiting to hear which day."),
			fake.Text("Lakeview has 1:15 PM on Saturday."),
		})
	e.start(t)
	if _, err := e.d.Send(t.Context(), "Find me a dentist."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to wait for a reply", taskState(task.Blocked))
	tasks, err := e.tasks.Recent(t.Context(), 0)
	if err != nil || len(tasks) != 1 || tasks[0].Report != "Which day?" {
		t.Fatalf("tasks = %+v, %v; want one blocked with the question as its report", tasks, err)
	}
	tk := tasks[0]
	e.waitFor(t, "the question in the main conversation",
		message(chat.AuthorSystem, `Task "Dentist" (`+tk.ID+`) is waiting for a reply. Its question:`+"\n\nWhich day?"))
	e.waitFor(t, "the coordinator to pass it on", message(chat.AuthorAgent, "which day suits you"))

	// The coordinator's answer, as message_task sends it.
	if _, err := e.d.MessageTask(t.Context(), "", tk.ID, "Saturday.", chat.AuthorAgent); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the report", message(chat.AuthorSystem, "is done. Its report:"))

	thread, err := e.chat.List(t.Context(), tk.ThreadID, chat.Page{})
	if err != nil || len(thread) != 3 || thread[0].Text != "Which day?" || thread[1].Text != "From the coordinator: Saturday." {
		t.Errorf("thread = %+v, %v; want the question, the answer and the report", thread, err)
	}
	history := e.worker.Requests()[2].Messages
	if last := history[len(history)-1]; last.Role != provider.RoleUser || last.Parts[0].Text != "Saturday." {
		t.Errorf("worker's history ends with %+v, want the answer", last)
	}
}

// A run that failed after a tool call leaves the transcript ending in the
// tool's result; the follow-up joins that turn rather than making a second.
func TestFollowUpAfterAFailure(t *testing.T) {
	e := setup(t,
		[]fake.Turn{
			fake.Call("c1", "start_task", `{"title":"Dentist","brief":"Find a dentist.","agent":"worker"}`),
			fake.Text("I've asked."),
			fake.Text("The task failed."),
			fake.Text("Lakeview has 1:15 PM."),
		},
		[]fake.Turn{
			fake.Call("w1", "update_task", `{"steps":[{"text":"Search","done":false}]}`),
			{Err: errors.New("overloaded")},
			fake.Text("Lakeview has 1:15 PM."),
		})
	e.start(t)
	if _, err := e.d.Send(t.Context(), "Find me a dentist."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to fail", taskState(task.Failed))
	tasks, err := e.tasks.Recent(t.Context(), 0)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	if _, err := e.d.MessageTask(t.Context(), "", tasks[0].ID, "Try again.", chat.AuthorUser); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to finish", taskState(task.Done))

	history := e.worker.Requests()[2].Messages
	roles := make([]provider.Role, len(history))
	for i, m := range history {
		roles[i] = m.Role
	}
	last := history[len(history)-1]
	if len(history) != 3 || len(last.Parts) != 2 || last.Parts[0].ToolResult == nil || last.Parts[1].Text != personPrefix+"Try again." {
		t.Errorf("history roles %v, last %+v; want brief, call, and the tool result with the follow-up", roles, last)
	}
}

func TestMessageTaskRefuses(t *testing.T) {
	e := setup(t, nil, nil)
	ctx := t.Context()
	thread, err := e.chat.CreateThread(ctx, "Dentist", "")
	if err != nil {
		t.Fatal(err)
	}
	newTask := func(moves ...task.State) string {
		tk, err := e.tasks.Create(ctx, task.CreateInput{Title: "Dentist", Brief: "Find one.", Agent: "worker", ThreadID: thread.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, to := range moves {
			if to.Stopped() {
				_, err = e.tasks.Finish(ctx, tk.ID, to, "x")
			} else {
				_, err = e.tasks.Transition(ctx, tk.ID, to)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		return tk.ID
	}

	tests := []struct {
		name    string
		gateway string
		id      string
		text    string
		code    protocol.Code
	}{
		{"no text", "", newTask(task.Working, task.Done), " ", protocol.CodeBadRequest},
		{"queued", "", newTask(), "More.", protocol.CodeConflict},
		{"working", "", newTask(task.Working), "More.", protocol.CodeConflict},
		{"canceled", "", newTask(task.Canceled), "More.", protocol.CodeConflict},
		{"unknown", "", "tsk_missing", "More.", protocol.CodeNotFound},
		{"no gateways below", "work", "tsk_remote", "More.", protocol.CodeBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := e.d.MessageTask(ctx, tt.gateway, tt.id, tt.text, chat.AuthorUser)
			if got := protocol.CodeOf(err); got != tt.code {
				t.Errorf("MessageTask error = %v, want code %s", err, tt.code)
			}
		})
	}

	e.d.Reach(&fakeGateways{tasks: map[string]task.Task{"tsk_remote": {ID: "tsk_remote", State: task.Done}}})
	if _, err := e.d.MessageTask(ctx, "work", "tsk_remote", "More.", chat.AuthorAgent); protocol.CodeOf(err) != protocol.CodeNotFound {
		t.Errorf("follow-up to a task not started from here: error = %v, want not_found", err)
	}
}

// The coordinator follows up a task it started on a gateway below; the
// delegation opens again and the new report comes back.
func TestFollowUpToDelegatedTask(t *testing.T) {
	e := setup(t, []fake.Turn{
		fake.Call("c1", "start_task", `{"title":"Lab results","brief":"Read the results.","agent":"work/researcher"}`),
		fake.Text("I've asked the lab."),
		fake.Call("c2", "message_task", `{"task_id":"tsk_remote","gateway":"work","text":"Check 2025 too."}`),
		fake.Text("I've asked about 2025 too."),
		fake.Text("2025 is clear too."),
	}, nil)
	g := &fakeGateways{tasks: map[string]task.Task{}}
	e.d.Reach(g)
	e.start(t)
	watch(t, e.d)
	if _, err := e.d.Send(t.Context(), "Ask the lab about my results."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the coordinator to start the task", message(chat.AuthorAgent, "I've asked the lab."))

	forward(t, e, g.set("tsk_remote", task.Done, "2024 is clear."))
	e.waitFor(t, "the coordinator to follow up", message(chat.AuthorAgent, "I've asked about 2025 too."))
	if len(g.messages) != 1 || g.messages[0] != "tsk_remote: Check 2025 too." {
		t.Errorf("follow-ups sent to work = %q", g.messages)
	}
	open, err := e.tasks.OpenDelegations(t.Context())
	if err != nil || len(open) != 1 || open[0].State != task.Queued {
		t.Errorf("open delegations = %+v, %v; want the task queued again", open, err)
	}

	forward(t, e, g.set("tsk_remote", task.Done, "2025 is clear."))
	e.waitFor(t, "the second report", message(chat.AuthorSystem, "Its report:\n\n2025 is clear."))
	e.waitFor(t, "the coordinator to pass it on", message(chat.AuthorAgent, "2025 is clear too."))
}

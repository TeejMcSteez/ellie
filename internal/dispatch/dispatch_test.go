package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ellie/internal/agent"
	"ellie/internal/bus"
	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/provider"
	"ellie/internal/provider/fake"
	"ellie/internal/run"
	"ellie/internal/store"
	"ellie/internal/task"
	"ellie/internal/tool"
)

// env is a dispatcher over real services and scripted models.
type env struct {
	d           *Dispatcher
	chat        *chat.Service
	tasks       *task.Service
	runs        *run.Manager
	bus         *bus.Bus
	sub         *bus.Subscription
	coordinator *fake.Provider
	worker      *fake.Provider
}

// setup builds an env whose coordinator and worker play the given scripts.
// The run manager is not started; call env.start.
func setup(t *testing.T, coordinator, worker []fake.Turn, extra ...tool.Tool) *env {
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
	log := slog.New(slog.DiscardHandler)
	e := &env{
		chat:        chat.New(st, b),
		tasks:       task.New(st, b),
		runs:        run.New(run.Config{Log: log}, b),
		bus:         b,
		sub:         b.Subscribe(t.Context(), nil),
		coordinator: fake.New(coordinator...),
		worker:      fake.New(worker...),
	}
	workerTools := []string{"update_task", "wait_for_reply"}
	for _, tl := range extra {
		workerTools = append(workerTools, tl.Spec().Name)
	}
	e.d, err = New(Config{
		Coordinator: "coordinator",
		Agents: map[string]Agent{
			"coordinator": {Spec: agent.Spec{SystemPrompt: "You coordinate."}, Runner: agent.Loop{Provider: e.coordinator},
				Tools: []string{"start_task", "message_task", "memory_write"}},
			"worker": {Spec: agent.Spec{SystemPrompt: "You do tasks."}, Runner: agent.Loop{Provider: e.worker},
				Tools: workerTools},
		},
		Tools: extra,
		Log:   log,
	}, Deps{Bus: b, Chat: e.chat, Tasks: e.tasks, Runs: e.runs, Memory: st})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// start runs the run manager until the test ends.
func (e *env) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.runs.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// waitFor reads events until one matches, failing the test after a while.
func (e *env) waitFor(t *testing.T, what string, match func(protocol.Event) bool) protocol.Event {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-e.sub.Events():
			if match(ev) {
				return ev
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// taskState matches a task event that shows a task in a state.
func taskState(state task.State) func(protocol.Event) bool {
	return func(ev protocol.Event) bool {
		var tk task.Task
		return ev.Topic == task.TopicUpdated && json.Unmarshal(ev.Data, &tk) == nil && tk.State == state
	}
}

// message matches a new message from author whose text contains text.
func message(author chat.Author, text string) func(protocol.Event) bool {
	return func(ev protocol.Event) bool {
		var m chat.Message
		return ev.Topic == chat.TopicMessageCreated && json.Unmarshal(ev.Data, &m) == nil &&
			m.Author == author && strings.Contains(m.Text, text)
	}
}

// runFinished matches the end of a run in session.
func runFinished(session string) func(protocol.Event) bool {
	return func(ev protocol.Event) bool {
		var data struct{ Session string }
		return ev.Topic == run.TopicFinished && json.Unmarshal(ev.Data, &data) == nil && data.Session == session
	}
}

func authors(msgs []chat.Message) map[chat.Author]int {
	n := make(map[chat.Author]int)
	for _, m := range msgs {
		n[m.Author]++
	}
	return n
}

func TestTaskFlow(t *testing.T) {
	e := setup(t,
		[]fake.Turn{
			fake.Call("c1", "start_task", `{"title":"Dentist","brief":"Find one open on Saturdays.","agent":"worker"}`),
			fake.Text("I've asked for Saturday dentists."),
			fake.Text("Lakeview has 1:15 PM on Saturday."),
		},
		[]fake.Turn{
			fake.Call("w1", "update_task", `{"steps":[{"text":"Search","done":true}]}`),
			fake.Text("Lakeview Family Dental has 1:15 PM."),
		})
	e.start(t)

	if _, err := e.d.Send(t.Context(), "Find me a dentist for Saturday."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the coordinator to pass on the report", message(chat.AuthorAgent, "Lakeview has 1:15 PM"))

	main, err := e.chat.List(t.Context(), "", chat.Page{})
	if err != nil {
		t.Fatal(err)
	}
	if n := authors(main); n[chat.AuthorUser] != 1 || n[chat.AuthorAgent] != 2 || n[chat.AuthorSystem] != 1 {
		t.Errorf("main conversation has %v messages by author, want 1 user, 2 agent and 1 system", n)
	}
	if last := main[len(main)-1]; last.Text != "Lakeview has 1:15 PM on Saturday." {
		t.Errorf("last main message = %q, want the coordinator's relay", last.Text)
	}

	tasks, err := e.tasks.Recent(t.Context(), 0)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %v, %v; want one", tasks, err)
	}
	tk := tasks[0]
	if tk.State != task.Done || tk.Report != "Lakeview Family Dental has 1:15 PM." || len(tk.Steps) != 1 {
		t.Errorf("task = %+v, want done with the worker's answer and one step", tk)
	}
	thread, err := e.chat.List(t.Context(), tk.ThreadID, chat.Page{})
	if err != nil || len(thread) != 1 || thread[0].Text != tk.Report {
		t.Errorf("task thread = %+v, %v; want the report", thread, err)
	}
	transcript, err := e.tasks.Transcript(t.Context(), tk.ID)
	if err != nil || len(transcript) != 4 { // brief, tool call, tool result, answer
		t.Errorf("transcript has %d entries, %v; want 4", len(transcript), err)
	}

	// The worker starts from the brief, and the coordinator's last run
	// reads the report in its history.
	if req := e.worker.Requests()[0]; req.Messages[0].Parts[0].Text != "Find one open on Saturdays." {
		t.Errorf("worker's first message = %+v, want the brief", req.Messages[0])
	}
	reqs := e.coordinator.Requests()
	history := reqs[len(reqs)-1].Messages
	last := history[len(history)-1]
	if last.Role != provider.RoleUser || !strings.Contains(textOf(history), "Lakeview Family Dental has 1:15 PM.") {
		t.Errorf("coordinator's last history ends with %+v, want the report in the user's turn", last)
	}
}

func textOf(msgs []provider.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		for _, p := range m.Parts {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func TestApprovalMovesTask(t *testing.T) {
	guarded := tool.Func(tool.Spec{Name: "send_email", InputSchema: json.RawMessage(`{"type":"object"}`), NeedsApproval: true},
		func(context.Context, struct{}) (tool.Result, error) { return tool.Result{Content: "sent"}, nil })
	e := setup(t,
		[]fake.Turn{fake.Text("The email went out.")},
		[]fake.Turn{fake.Call("w1", "send_email", `{}`), fake.Text("Sent it.")},
		guarded)
	e.start(t)

	if _, err := e.d.StartTask(t.Context(), "Email", "Send the note.", "worker"); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to wait for approval", taskState(task.NeedsInput))
	if err := e.runs.Decide("w1", true); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to resume", taskState(task.Working))
	e.waitFor(t, "the task to finish", taskState(task.Done))
}

func TestCancelTask(t *testing.T) {
	e := setup(t, nil, []fake.Turn{{Hang: true}})
	e.start(t)

	tk, err := e.d.StartTask(t.Context(), "Long job", "Take your time.", "worker")
	if err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the task to start", taskState(task.Working))
	if got, err := e.d.CancelTask(t.Context(), tk.ID); err != nil || got.State != task.Canceled {
		t.Fatalf("CancelTask = %+v, %v; want canceled", got, err)
	}
	e.waitFor(t, "the run to stop", runFinished(tk.ID))

	if got, _ := e.tasks.Get(t.Context(), tk.ID); got.State != task.Canceled || got.Report != "Canceled by you." {
		t.Errorf("task after cancel = %+v", got)
	}
	if main, _ := e.chat.List(t.Context(), "", chat.Page{}); len(main) != 0 {
		t.Errorf("main conversation = %+v, want no report for a canceled task", main)
	}
	if _, err := e.d.CancelTask(t.Context(), tk.ID); protocol.CodeOf(err) != protocol.CodeConflict {
		t.Errorf("CancelTask twice: error = %v, want conflict", err)
	}
}

func TestWorkerFailure(t *testing.T) {
	e := setup(t,
		[]fake.Turn{fake.Text("The search failed; I can try again.")},
		[]fake.Turn{{Err: &provider.Error{Status: 529, Retryable: true, Message: "overloaded"}}})
	e.start(t)

	if _, err := e.d.StartTask(t.Context(), "Search", "Look it up.", "worker"); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "a failure note in the main conversation", message(chat.AuthorSystem, "failed"))
	e.waitFor(t, "the coordinator to answer it", message(chat.AuthorAgent, "The search failed"))

	tasks, _ := e.tasks.Recent(t.Context(), 0)
	if tk := tasks[0]; tk.State != task.Failed || !strings.Contains(tk.Report, "overloaded") {
		t.Errorf("task = %+v, want failed with the API's message", tk)
	}
}

func TestCoordinatorError(t *testing.T) {
	e := setup(t, []fake.Turn{{Err: errors.New("no network")}}, nil)
	e.start(t)

	if _, err := e.d.Send(t.Context(), "Hello?"); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "a note that the coordinator stopped", message(chat.AuthorSystem, "no network"))
}

func TestRecover(t *testing.T) {
	e := setup(t, []fake.Turn{fake.Text("Two tasks stopped when Ellie did.")}, []fake.Turn{fake.Text("Done after the restart.")})
	ctx := t.Context()
	newTask := func(title, agentName string, path ...task.State) task.Task {
		t.Helper()
		thread, err := e.chat.CreateThread(ctx, title, "")
		if err != nil {
			t.Fatal(err)
		}
		tk, err := e.tasks.Create(ctx, task.CreateInput{Title: title, Brief: "b", Agent: agentName, ThreadID: thread.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range path {
			if tk, err = e.tasks.Transition(ctx, tk.ID, s); err != nil {
				t.Fatal(err)
			}
		}
		return tk
	}
	working := newTask("was working", "worker", task.Working)
	waiting := newTask("was waiting", "worker", task.Working, task.NeedsInput)
	queued := newTask("was queued", "worker")
	orphan := newTask("has no agent", "retired")

	if err := e.d.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	e.start(t)
	e.waitFor(t, "the queued task to finish", taskState(task.Done))

	for _, tc := range []struct {
		tk   task.Task
		want task.State
	}{{working, task.Failed}, {waiting, task.Failed}, {orphan, task.Failed}, {queued, task.Done}} {
		if got, _ := e.tasks.Get(ctx, tc.tk.ID); got.State != tc.want {
			t.Errorf("task %q is %s after recovery, want %s", tc.tk.Title, got.State, tc.want)
		}
	}
}

func TestMemory(t *testing.T) {
	e := setup(t, []fake.Turn{fake.Text("Noted.")}, nil)
	if err := e.d.SetMemory(t.Context(), "Prefers aisle seats."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "memory.updated", func(ev protocol.Event) bool { return ev.Topic == TopicMemoryUpdated })
	e.start(t)

	if _, err := e.d.Send(t.Context(), "Book my flight."); err != nil {
		t.Fatal(err)
	}
	e.waitFor(t, "the reply", message(chat.AuthorAgent, "Noted."))
	if sys := e.coordinator.Requests()[0].System; !strings.Contains(sys, "You coordinate.") || !strings.Contains(sys, "Prefers aisle seats.") {
		t.Errorf("system prompt = %q, want the agent's instructions and the notes", sys)
	}
}

func TestStartTaskRejects(t *testing.T) {
	e := setup(t, nil, nil)
	tests := []struct{ title, brief, agent string }{
		{"Dentist", "Find one.", "coordinator"},
		{"Dentist", "Find one.", "nobody"},
		{" ", "Find one.", "worker"},
		{"Dentist", "", "worker"},
	}
	for _, tt := range tests {
		if _, err := e.d.StartTask(t.Context(), tt.title, tt.brief, tt.agent); protocol.CodeOf(err) != protocol.CodeBadRequest {
			t.Errorf("StartTask(%q, %q, %q) error = %v, want bad_request", tt.title, tt.brief, tt.agent, err)
		}
	}
}

func TestNewChecksConfig(t *testing.T) {
	loop := agent.Loop{Provider: fake.New()}
	extra := tool.Func(tool.Spec{Name: "start_task"}, func(context.Context, struct{}) (tool.Result, error) {
		return tool.Result{}, nil
	})
	tests := []struct {
		name string
		cfg  Config
	}{
		{"no coordinator", Config{Coordinator: "boss", Agents: map[string]Agent{"worker": {Runner: loop}}}},
		{"no runner", Config{Coordinator: "c", Agents: map[string]Agent{"c": {}}}},
		{"start_task without workers", Config{Coordinator: "c", Agents: map[string]Agent{"c": {Runner: loop, Tools: []string{"start_task"}}}}},
		{"worker with start_task", Config{Coordinator: "c", Agents: map[string]Agent{
			"c": {Runner: loop}, "w": {Runner: loop, Tools: []string{"start_task"}}}}},
		{"coordinator with update_task", Config{Coordinator: "c", Agents: map[string]Agent{"c": {Runner: loop, Tools: []string{"update_task"}}}}},
		{"coordinator with wait_for_reply", Config{Coordinator: "c", Agents: map[string]Agent{"c": {Runner: loop, Tools: []string{"wait_for_reply"}}}}},
		{"worker with message_task", Config{Coordinator: "c", Agents: map[string]Agent{
			"c": {Runner: loop}, "w": {Runner: loop, Tools: []string{"message_task"}}}}},
		{"unknown tool", Config{Coordinator: "c", Agents: map[string]Agent{"c": {Runner: loop, Tools: []string{"teleport"}}}}},
		{"extra tool named like a built-in", Config{Coordinator: "c", Agents: map[string]Agent{"c": {Runner: loop}}, Tools: []tool.Tool{extra}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.cfg, Deps{}); err == nil {
				t.Error("New succeeded, want an error")
			}
		})
	}
}

func TestConversation(t *testing.T) {
	msg := func(a chat.Author, text string) chat.Message { return chat.Message{Author: a, Text: text} }
	user := func(text string) provider.Message { return provider.TextMessage(provider.RoleUser, text) }
	assistant := func(text string) provider.Message { return provider.TextMessage(provider.RoleAssistant, text) }
	tests := []struct {
		name string
		in   []chat.Message
		want []provider.Message
	}{
		{"empty", nil, nil},
		{"one question", []chat.Message{msg(chat.AuthorUser, "Hi")}, []provider.Message{user("Hi")}},
		{
			"leading reply dropped and notes marked",
			[]chat.Message{msg(chat.AuthorAgent, "old reply"), msg(chat.AuthorUser, "Hi"), msg(chat.AuthorSystem, "Task done.")},
			[]provider.Message{user("Hi\n\n" + systemPrefix + "Task done.")},
		},
		{
			"trailing reply gets a note",
			[]chat.Message{msg(chat.AuthorUser, "a"), msg(chat.AuthorUser, "b"), msg(chat.AuthorAgent, "answer to a")},
			[]provider.Message{user("a\n\nb"), assistant("answer to a"), user(lateNote)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := json.Marshal(conversation(tt.in))
			want, _ := json.Marshal(tt.want)
			if string(got) != string(want) {
				t.Errorf("conversation =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestMarkRead(t *testing.T) {
	d := &Dispatcher{}
	u1 := chat.Message{ID: "1", Author: chat.AuthorUser}
	a2 := chat.Message{ID: "2", Author: chat.AuthorAgent}
	s3 := chat.Message{ID: "3", Author: chat.AuthorSystem}

	steps := []struct {
		msgs []chat.Message
		want bool
	}{
		{[]chat.Message{u1}, true},
		{[]chat.Message{u1}, false},        // read already
		{[]chat.Message{u1, a2}, false},    // only the coordinator's own reply is new
		{[]chat.Message{u1, a2, s3}, true}, // a task report is news
		{[]chat.Message{s3}, false},        // the window moved, nothing new
		{[]chat.Message{{ID: "9"}}, true},  // what was read scrolled out of the window
	}
	for i, st := range steps {
		if got := d.markRead(st.msgs); got != st.want {
			t.Errorf("step %d: markRead = %v, want %v", i+1, got, st.want)
		}
	}
}

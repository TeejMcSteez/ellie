package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"ellie/internal/tool"
)

// fakeTasks records what the tools asked for.
type fakeTasks struct {
	started   []startTaskInput
	messages  []messageTaskInput
	steps     map[string][]Step
	questions map[string]string
	err       error
}

func (f *fakeTasks) MessageTask(_ context.Context, gateway, taskID, text string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.messages = append(f.messages, messageTaskInput{TaskID: taskID, Gateway: gateway, Text: text})
	return "Sent; task " + taskID + " runs again.", nil
}

func (f *fakeTasks) Ask(_ context.Context, taskID, question string) error {
	if f.err != nil {
		return f.err
	}
	if f.questions == nil {
		f.questions = make(map[string]string)
	}
	f.questions[taskID] = question
	return nil
}

func (f *fakeTasks) StartTask(_ context.Context, title, brief, agent string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.started = append(f.started, startTaskInput{Title: title, Brief: brief, Agent: agent})
	return "tsk_1", nil
}

func (f *fakeTasks) SetSteps(_ context.Context, taskID string, steps []Step) error {
	if f.err != nil {
		return f.err
	}
	if f.steps == nil {
		f.steps = make(map[string][]Step)
	}
	f.steps[taskID] = steps
	return nil
}

type fakeMemory struct{ text string }

func (f *fakeMemory) SetMemory(_ context.Context, text string) error {
	f.text = text
	return nil
}

func call(t *testing.T, tl tool.Tool, input string) (tool.Result, error) {
	t.Helper()
	if !json.Valid(tl.Spec().InputSchema) {
		t.Fatalf("%s has an invalid input schema", tl.Spec().Name)
	}
	return tl.Call(t.Context(), json.RawMessage(input))
}

func TestStartTask(t *testing.T) {
	tasks := &fakeTasks{}
	tl := StartTask(tasks, []string{"researcher", "writer"})
	if !strings.Contains(string(tl.Spec().InputSchema), `"enum":["researcher","writer"]`) {
		t.Errorf("schema %s does not list the agents", tl.Spec().InputSchema)
	}

	res, err := call(t, tl, `{"title":"Dentist","brief":"Saturday, near home.","agent":"researcher"}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []startTaskInput{{Title: "Dentist", Brief: "Saturday, near home.", Agent: "researcher"}}
	if !reflect.DeepEqual(tasks.started, want) || !strings.Contains(res.Content, "tsk_1") {
		t.Errorf("started %+v with result %q, want %+v and the task ID", tasks.started, res.Content, want)
	}

	tasks.err = errors.New("unknown agent")
	if _, err := call(t, tl, `{"title":"x","brief":"y","agent":"z"}`); err == nil {
		t.Error("start_task hid the service's error")
	}
}

func TestUpdateTask(t *testing.T) {
	tasks := &fakeTasks{}
	tl := UpdateTask(tasks, "tsk_9")

	res, err := call(t, tl, `{"steps":[{"text":"Search","done":true},{"text":"Compare","done":false}]}`)
	if err != nil || res.IsError {
		t.Fatalf("update_task = %+v, %v", res, err)
	}
	want := []Step{{Text: "Search", Done: true}, {Text: "Compare"}}
	if !reflect.DeepEqual(tasks.steps["tsk_9"], want) {
		t.Errorf("steps of tsk_9 = %+v, want %+v", tasks.steps["tsk_9"], want)
	}

	if res, err := call(t, tl, `{"steps":[{"text":" ","done":false}]}`); err != nil || !res.IsError {
		t.Errorf("update_task with a blank step = %+v, %v; want an error result", res, err)
	}
	if _, err := call(t, tl, `{"steps":[],"task":"tsk_other"}`); err == nil {
		t.Error("update_task accepted a task ID, want it bound to its own task")
	}
}

func TestMemoryWrite(t *testing.T) {
	mem := &fakeMemory{}
	if _, err := call(t, MemoryWrite(mem), `{"text":"Prefers aisle seats."}`); err != nil {
		t.Fatal(err)
	}
	if mem.text != "Prefers aisle seats." {
		t.Errorf("notes = %q", mem.text)
	}
}

func TestMessageTask(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []messageTaskInput
		isError bool
	}{
		{
			name:  "on this gateway",
			input: `{"task_id":"tsk_1","text":"Saturday works too."}`,
			want:  []messageTaskInput{{TaskID: "tsk_1", Text: "Saturday works too."}},
		},
		{
			name:  "on a gateway below",
			input: `{"task_id":"tsk_2","gateway":"work","text":"Use the 2025 numbers."}`,
			want:  []messageTaskInput{{TaskID: "tsk_2", Gateway: "work", Text: "Use the 2025 numbers."}},
		},
		{name: "no text", input: `{"task_id":"tsk_1","text":"  "}`, isError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tasks := &fakeTasks{}
			res, err := call(t, MessageTask(tasks), tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if res.IsError != tt.isError || !reflect.DeepEqual(tasks.messages, tt.want) {
				t.Errorf("result %+v, sent %+v; want error %v and %+v", res, tasks.messages, tt.isError, tt.want)
			}
		})
	}

	tasks := &fakeTasks{err: errors.New("task tsk_1 is working")}
	if _, err := call(t, MessageTask(tasks), `{"task_id":"tsk_1","text":"x"}`); err == nil {
		t.Error("message_task hid the service's error")
	}
}

func TestWaitForReply(t *testing.T) {
	tasks := &fakeTasks{}
	tl := WaitForReply(tasks, "tsk_9")
	res, err := call(t, tl, `{"question":"Which day suits you?"}`)
	if err != nil || res.IsError {
		t.Fatalf("result %+v, %v", res, err)
	}
	if got := tasks.questions["tsk_9"]; got != "Which day suits you?" {
		t.Errorf("question for tsk_9 = %q", got)
	}

	res, err = call(t, tl, `{"question":""}`)
	if err != nil || !res.IsError {
		t.Errorf("empty question: result %+v, %v; want an error result", res, err)
	}
}

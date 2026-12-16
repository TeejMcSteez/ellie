// Package agenttest is the contract every agent.Runner must meet. A
// Runner's tests call Run with a Harness that makes a runner whose model
// behaves as each Scenario describes; Run supplies the conversation and the
// tools and checks the events, the result and the transcript.
package agenttest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"ellie/internal/agent"
	"ellie/internal/provider"
	"ellie/internal/tool"
)

// Scenario names one way a run can go.
type Scenario string

// The scenarios. Each comment says what the runner's model must do.
const (
	// Answer: reply "Hello, world." without calling a tool.
	Answer Scenario = "answer"
	// UseTool: call echo with {"text":"hi"}, then reply with text that
	// contains the tool's output.
	UseTool Scenario = "use_tool"
	// Denied: call guarded with {}, which needs approval, then reply with
	// any text after the call is denied.
	Denied Scenario = "denied"
	// Fail: the model service fails before answering.
	Fail Scenario = "fail"
	// Hang: the model service accepts the request and never answers.
	Hang Scenario = "hang"
)

// Harness makes a runner whose model behaves as the scenario says.
type Harness func(t *testing.T, s Scenario) agent.Runner

// recorder collects what a run emits and which tools it calls.
type recorder struct {
	mu     sync.Mutex
	events []agent.Event
	calls  map[string][]string // tool name to inputs
}

func (r *recorder) emit(e agent.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) kinds() []agent.EventKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ks []agent.EventKind
	for _, e := range r.events {
		if len(ks) == 0 || ks[len(ks)-1] != e.Kind {
			ks = append(ks, e.Kind)
		}
	}
	return ks
}

func (r *recorder) tool(name string, needsApproval bool) tool.Tool {
	return tool.Func(tool.Spec{
		Name:          name,
		Description:   "Returns its input text.",
		InputSchema:   json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
		NeedsApproval: needsApproval,
	}, func(_ context.Context, in struct {
		Text string `json:"text"`
	}) (tool.Result, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.calls == nil {
			r.calls = make(map[string][]string)
		}
		r.calls[name] = append(r.calls[name], in.Text)
		return tool.Result{Content: in.Text}, nil
	})
}

// input is the conversation and tools every scenario starts with.
func (r *recorder) input(approve bool) agent.Input {
	return agent.Input{
		Spec:    agent.Spec{Name: "tester", SystemPrompt: "You are terse.", Model: "test-model", MaxTurns: 5},
		History: []provider.Message{provider.TextMessage(provider.RoleUser, "Say hello.")},
		Tools:   []tool.Tool{r.tool("echo", false), r.tool("guarded", true)},
		Approve: func(context.Context, provider.ToolCall) (bool, error) { return approve, nil },
	}
}

// Run checks a Runner in every scenario.
func Run(t *testing.T, h Harness) {
	t.Run("answer", func(t *testing.T) {
		var rec recorder
		res, err := h(t, Answer).Run(t.Context(), rec.input(true), rec.emit)
		if err != nil {
			t.Fatal(err)
		}
		if res.Text != "Hello, world." {
			t.Errorf("Text = %q, want %q", res.Text, "Hello, world.")
		}
		var streamed string
		for _, e := range rec.events {
			if e.Kind == agent.EventDelta {
				streamed += e.Text
			}
		}
		if streamed != res.Text {
			t.Errorf("streamed %q, but the result says %q", streamed, res.Text)
		}
		checkTranscript(t, res.Messages)
		if last := res.Messages[len(res.Messages)-1]; last.Role != provider.RoleAssistant {
			t.Errorf("last message is from %s, want the assistant", last.Role)
		}
	})

	t.Run("use tool", func(t *testing.T) {
		var rec recorder
		res, err := h(t, UseTool).Run(t.Context(), rec.input(true), rec.emit)
		if err != nil {
			t.Fatal(err)
		}
		if got := rec.calls["echo"]; len(got) != 1 || got[0] != "hi" {
			t.Errorf("echo was called with %q, want once with hi", got)
		}
		if !strings.Contains(res.Text, "hi") {
			t.Errorf("Text = %q, want it to contain the tool's output", res.Text)
		}
		checkOrder(t, rec.kinds(), agent.EventToolCall, agent.EventToolResult)
		checkTranscript(t, res.Messages)
	})

	t.Run("denied", func(t *testing.T) {
		var rec recorder
		res, err := h(t, Denied).Run(t.Context(), rec.input(false), rec.emit)
		if err != nil {
			t.Fatal(err)
		}
		if got := rec.calls["guarded"]; len(got) != 0 {
			t.Errorf("a denied tool ran %d times", len(got))
		}
		checkOrder(t, rec.kinds(), agent.EventApprovalRequested, agent.EventToolResult)
		checkTranscript(t, res.Messages)
		denied := false
		for _, m := range res.Messages {
			for _, p := range m.Parts {
				denied = denied || (p.ToolResult != nil && p.ToolResult.IsError)
			}
		}
		if !denied {
			t.Error("the transcript has no error result for the denied call")
		}
	})

	t.Run("fail", func(t *testing.T) {
		var rec recorder
		res, err := h(t, Fail).Run(t.Context(), rec.input(true), rec.emit)
		if err == nil {
			t.Fatal("Run() succeeded")
		}
		checkTranscript(t, res.Messages)
	})

	t.Run("cancel", func(t *testing.T) {
		var rec recorder
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		done := make(chan error, 1)
		var res agent.Result
		go func() {
			var err error
			res, err = h(t, Hang).Run(ctx, rec.input(true), rec.emit)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Run() error = %v, want one wrapping context.Canceled", err)
			}
			checkTranscript(t, res.Messages)
		case <-time.After(5 * time.Second):
			t.Fatal("Run() did not return after its context was canceled")
		}
	})
}

// checkOrder fails unless first appears in kinds before then.
func checkOrder(t *testing.T, kinds []agent.EventKind, first, then agent.EventKind) {
	t.Helper()
	i, j := -1, -1
	for k, kind := range kinds {
		if kind == first && i < 0 {
			i = k
		}
		if kind == then && i >= 0 && j < 0 {
			j = k
		}
	}
	if i < 0 || j < 0 {
		t.Errorf("events %v, want %s and then %s", kinds, first, then)
	}
}

// checkTranscript fails unless every tool call in msgs is answered by a
// result in a later message, so the transcript can be sent to a model
// again.
func checkTranscript(t *testing.T, msgs []provider.Message) {
	t.Helper()
	open := make(map[string]bool)
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.ToolResult != nil {
				if !open[p.ToolResult.CallID] {
					t.Errorf("result for call %s, which was not open", p.ToolResult.CallID)
				}
				delete(open, p.ToolResult.CallID)
			}
		}
		for _, p := range m.Parts {
			if p.ToolCall != nil {
				if m.Role != provider.RoleAssistant {
					t.Errorf("tool call %s in a %s message", p.ToolCall.ID, m.Role)
				}
				open[p.ToolCall.ID] = true
			}
		}
	}
	for id := range open {
		t.Errorf("call %s has no result", id)
	}
}

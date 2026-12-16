package agent_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ellie/internal/agent"
	"ellie/internal/agent/agenttest"
	"ellie/internal/provider"
	"ellie/internal/provider/fake"
	"ellie/internal/tool"
)

func TestContract(t *testing.T) {
	scripts := map[agenttest.Scenario][]fake.Turn{
		agenttest.Answer: {{Deltas: []provider.Delta{{Text: "Hello, "}, {Text: "world."}, {Stop: provider.StopEnd}}}},
		agenttest.UseTool: {
			fake.Call("c1", "echo", `{"text":"hi"}`),
			fake.Text("The tool said hi."),
		},
		agenttest.Denied: {
			fake.Call("c1", "guarded", `{}`),
			fake.Text("Understood, I won't."),
		},
		agenttest.Fail: {{Err: &provider.Error{Status: 500, Retryable: true, Message: "down"}}},
		agenttest.Hang: {{Hang: true}},
	}
	agenttest.Run(t, func(t *testing.T, s agenttest.Scenario) agent.Runner {
		script, ok := scripts[s]
		if !ok {
			t.Fatalf("no script for scenario %s", s)
		}
		return agent.Loop{Provider: fake.New(script...)}
	})
}

// tools returns a tool that records its calls, and one that panics.
func tools(called *[]string) []tool.Tool {
	echo := tool.Func(tool.Spec{Name: "echo"}, func(_ context.Context, in struct {
		Text string `json:"text"`
	}) (tool.Result, error) {
		*called = append(*called, in.Text)
		return tool.Result{Content: in.Text}, nil
	})
	boom := tool.Func(tool.Spec{Name: "boom"}, func(context.Context, struct{}) (tool.Result, error) {
		panic("kaboom")
	})
	return []tool.Tool{echo, boom}
}

// results returns the tool results in msgs by call ID.
func results(msgs []provider.Message) map[string]provider.ToolResult {
	out := make(map[string]provider.ToolResult)
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.ToolResult != nil {
				out[p.ToolResult.CallID] = *p.ToolResult
			}
		}
	}
	return out
}

func TestLoopMultiTurn(t *testing.T) {
	var called []string
	p := fake.New(
		fake.Turn{Deltas: []provider.Delta{
			{Text: "Checking two things."},
			{ToolCall: &provider.ToolCall{ID: "c1", Name: "echo", Input: []byte(`{"text":"a"}`)}},
			{ToolCall: &provider.ToolCall{ID: "c2", Name: "echo", Input: []byte(`{"text":"b"}`)}},
			{Stop: provider.StopToolUse, Usage: &provider.Usage{InputTokens: 10, OutputTokens: 4}},
		}},
		fake.Call("c3", "echo", `{"text":"c"}`),
		fake.Turn{Deltas: []provider.Delta{{Text: "All done."}, {Stop: provider.StopEnd, Usage: &provider.Usage{InputTokens: 20, OutputTokens: 2}}}},
	)
	in := agent.Input{
		Spec:    agent.Spec{SystemPrompt: "sys", Model: "m", MaxTokens: 100},
		History: []provider.Message{provider.TextMessage(provider.RoleUser, "go")},
		Tools:   tools(&called),
	}
	res, err := agent.Loop{Provider: p}.Run(t.Context(), in, func(agent.Event) {})
	if err != nil {
		t.Fatal(err)
	}

	if strings.Join(called, ",") != "a,b,c" {
		t.Errorf("tools ran with %v, want a, b, c in order", called)
	}
	if res.Text != "All done." || res.Stop != provider.StopEnd {
		t.Errorf("result text %q stop %q", res.Text, res.Stop)
	}
	if res.Usage != (provider.Usage{InputTokens: 30, OutputTokens: 6}) {
		t.Errorf("usage = %+v, want the sum of both reported", res.Usage)
	}
	// assistant, results, assistant, results, assistant
	if len(res.Messages) != 5 {
		t.Fatalf("run added %d messages, want 5", len(res.Messages))
	}

	reqs := p.Requests()
	if len(reqs) != 3 {
		t.Fatalf("made %d model calls, want 3", len(reqs))
	}
	if got := len(reqs[2].Messages); got != 1+4 {
		t.Errorf("third call sent %d messages, want the history plus four", got)
	}
	if reqs[0].System != "sys" || reqs[0].Model != "m" || reqs[0].MaxTokens != 100 || len(reqs[0].Tools) != 2 {
		t.Errorf("first request = %+v", reqs[0])
	}
	if len(in.History) != 1 {
		t.Errorf("Run changed the caller's history to %d messages", len(in.History))
	}
}

func TestLoopToolFailures(t *testing.T) {
	var called []string
	p := fake.New(
		fake.Turn{Deltas: []provider.Delta{
			{ToolCall: &provider.ToolCall{ID: "c1", Name: "missing", Input: []byte(`{}`)}},
			{ToolCall: &provider.ToolCall{ID: "c2", Name: "boom", Input: []byte(`{}`)}},
			{ToolCall: &provider.ToolCall{ID: "c3", Name: "echo", Input: []byte(`{"text":1}`)}},
			{Stop: provider.StopToolUse},
		}},
		fake.Text("ok"),
	)
	res, err := agent.Loop{Provider: p}.Run(t.Context(), agent.Input{Tools: tools(&called)}, func(agent.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	got := results(res.Messages)
	for id, want := range map[string]string{"c1": "no tool named", "c2": "kaboom", "c3": "invalid input"} {
		if r := got[id]; !r.IsError || !strings.Contains(r.Content, want) {
			t.Errorf("result for %s = %+v, want an error mentioning %q", id, r, want)
		}
	}
}

func TestLoopMaxTurns(t *testing.T) {
	var called []string
	p := fake.New(fake.Call("c1", "echo", `{"text":"1"}`), fake.Call("c2", "echo", `{"text":"2"}`), fake.Text("never"))
	in := agent.Input{Spec: agent.Spec{MaxTurns: 2}, Tools: tools(&called)}
	res, err := agent.Loop{Provider: p}.Run(t.Context(), in, func(agent.Event) {})
	if !errors.Is(err, agent.ErrMaxTurns) {
		t.Fatalf("Run() error = %v, want ErrMaxTurns", err)
	}
	if len(called) != 2 || len(res.Messages) != 4 {
		t.Errorf("ran %d tools and added %d messages, want 2 and 4", len(called), len(res.Messages))
	}
}

func TestLoopStreamErrorAfterCall(t *testing.T) {
	p := fake.New(fake.Turn{
		Deltas: []provider.Delta{{ToolCall: &provider.ToolCall{ID: "c1", Name: "echo", Input: []byte(`{}`)}}},
		Err:    &provider.Error{Message: "overloaded"},
	})
	var called []string
	res, err := agent.Loop{Provider: p}.Run(t.Context(), agent.Input{Tools: tools(&called)}, func(agent.Event) {})
	if err == nil {
		t.Fatal("Run() succeeded")
	}
	if len(called) != 0 {
		t.Error("a call from a broken turn was run")
	}
	if r, ok := results(res.Messages)["c1"]; !ok || !r.IsError {
		t.Errorf("call from the broken turn has result %+v, want an error result", r)
	}
}

func TestLoopCancelWhileWaitingForApproval(t *testing.T) {
	guarded := tool.Func(tool.Spec{Name: "guarded", NeedsApproval: true}, func(context.Context, struct{}) (tool.Result, error) {
		t.Error("guarded tool ran")
		return tool.Result{}, nil
	})
	p := fake.New(fake.Turn{Deltas: []provider.Delta{
		{ToolCall: &provider.ToolCall{ID: "c1", Name: "guarded", Input: []byte(`{}`)}},
		{ToolCall: &provider.ToolCall{ID: "c2", Name: "guarded", Input: []byte(`{}`)}},
		{Stop: provider.StopToolUse},
	}})
	var gate tool.Gate
	ctx, cancel := context.WithCancel(t.Context())
	emit := func(e agent.Event) {
		if e.Kind == agent.EventApprovalRequested {
			cancel() // the person never answers; the run is canceled instead
		}
	}
	res, err := agent.Loop{Provider: p}.Run(ctx, agent.Input{Tools: []tool.Tool{guarded}, Approve: func(ctx context.Context, c provider.ToolCall) (bool, error) { return gate.Wait(ctx, c.ID) }}, emit)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
	got := results(res.Messages)
	if len(got) != 2 || !got["c1"].IsError || !got["c2"].IsError {
		t.Errorf("results = %+v, want error results for both calls", got)
	}
	if len(gate.Waiting()) != 0 {
		t.Errorf("gate still holds %v", gate.Waiting())
	}
}

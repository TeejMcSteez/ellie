package fake

import (
	"testing"

	"ellie/internal/provider"
	"ellie/internal/provider/providertest"
)

// turns are fake's answers to the contract's scenarios.
var turns = map[providertest.Scenario]Turn{
	providertest.Text: {Deltas: []provider.Delta{
		{Text: "Hello, "}, {Text: "world."},
		{Stop: provider.StopEnd, Usage: &provider.Usage{InputTokens: 12, OutputTokens: 5}},
	}},
	providertest.ToolCall: {Deltas: []provider.Delta{
		{Text: "Let me check."},
		{ToolCall: &provider.ToolCall{ID: "c1", Name: "get_weather", Input: []byte(`{"city":"Paris"}`)}},
		{Stop: provider.StopToolUse},
	}},
	providertest.TwoToolCalls: {Deltas: []provider.Delta{
		{ToolCall: &provider.ToolCall{ID: "c1", Name: "get_weather", Input: []byte(`{"city":"Paris"}`)}},
		{ToolCall: &provider.ToolCall{ID: "c2", Name: "get_weather", Input: []byte(`{"city":"Rome"}`)}},
		{Stop: provider.StopToolUse},
	}},
	providertest.MaxTokens:   {Deltas: []provider.Delta{{Text: "Hello"}, {Stop: provider.StopMaxTokens}}},
	providertest.RateLimited: {Err: &provider.Error{Status: 429, Retryable: true, Message: "slow down"}},
	providertest.BadRequest:  {Err: &provider.Error{Status: 400, Message: "bad request"}},
	providertest.StreamError: {Deltas: []provider.Delta{{Text: "Hel"}}, Err: &provider.Error{Message: "overloaded"}},
	providertest.Truncated:   {Deltas: []provider.Delta{{Text: "Hel"}}, Err: &provider.Error{Message: "stream ended"}},
	providertest.Hang:        {Hang: true},
}

func TestContract(t *testing.T) {
	providertest.Run(t, func(t *testing.T, s providertest.Scenario) provider.Provider {
		turn, ok := turns[s]
		if !ok {
			t.Fatalf("no turn for scenario %s", s)
		}
		return New(turn)
	})
}

func TestScriptAndRequests(t *testing.T) {
	p := New(Text("one"), Call("c1", "reply", `{}`))
	ctx := t.Context()
	for i, want := range []string{"one", ""} {
		req := provider.Request{Model: "m", Messages: []provider.Message{provider.TextMessage(provider.RoleUser, want)}}
		var text string
		for d, err := range p.Stream(ctx, req) {
			if err != nil {
				t.Fatalf("turn %d: %v", i, err)
			}
			text += d.Text
		}
		if text != want {
			t.Errorf("turn %d text = %q, want %q", i, text, want)
		}
	}
	for _, err := range p.Stream(ctx, provider.Request{}) {
		if err == nil {
			t.Error("request beyond the script succeeded")
		}
	}
	if n := len(p.Requests()); n != 3 {
		t.Errorf("recorded %d requests, want 3", n)
	}
}

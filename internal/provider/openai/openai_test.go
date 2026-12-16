package openai

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"ellie/internal/provider"
	"ellie/internal/provider/providertest"
)

// The fixtures in testdata are written by hand from the published Chat
// Completions stream format, not recorded from a live server.
func TestContract(t *testing.T) {
	fixtures := providertest.LoadFixtures(t, "testdata", ".sse", "text/event-stream")
	providertest.Run(t, providertest.HTTP(fixtures, func(baseURL string) provider.Provider {
		return New(Config{APIKey: "test-key", BaseURL: baseURL})
	}))
}

// conversation is a request that uses every kind of part, including a
// message that carries a tool result and new text together.
var conversation = provider.Request{
	Model:     "test-model",
	System:    "You are terse.",
	MaxTokens: 256,
	Messages: []provider.Message{
		provider.TextMessage(provider.RoleUser, "Weather in Paris?"),
		{Role: provider.RoleAssistant, Parts: []provider.Part{
			{Text: "Let me check."},
			{ToolCall: &provider.ToolCall{ID: "call_1", Name: "get_weather", Input: json.RawMessage(`{"city":"Paris"}`)}},
		}},
		{Role: provider.RoleUser, Parts: []provider.Part{
			{ToolResult: &provider.ToolResult{CallID: "call_1", Content: "18C, sunny"}},
			{Text: "And tomorrow?"},
		}},
	},
	Tools: []provider.ToolDef{{
		Name:        "get_weather",
		Description: "Current weather for a city.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
	}},
}

func TestRequestEncoding(t *testing.T) {
	url, captured := providertest.Capture(t)
	for range New(Config{APIKey: "secret", BaseURL: url + "/v1/"}).Stream(t.Context(), conversation) {
	}

	req, body := captured()
	if req.URL.Path != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", req.URL.Path)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer secret" {
		t.Errorf("Authorization = %q, want the bearer token", got)
	}
	providertest.AssertJSONFile(t, body, filepath.Join("testdata", "request.json"))
}

func TestNoKeyNoAuthorization(t *testing.T) {
	url, captured := providertest.Capture(t)
	for range New(Config{BaseURL: url}).Stream(t.Context(), provider.Request{Model: "m"}) {
	}
	if req, _ := captured(); req.Header.Get("Authorization") != "" {
		t.Errorf("Authorization = %q, want none for a server with no key", req.Header.Get("Authorization"))
	}
}

func TestErrorResultIsMarked(t *testing.T) {
	msgs := encodeMessage(provider.Message{Role: provider.RoleUser, Parts: []provider.Part{
		{ToolResult: &provider.ToolResult{CallID: "c", Content: "no such city", IsError: true}},
	}})
	if len(msgs) != 1 || msgs[0].Content == nil || *msgs[0].Content != "Error: no such city" {
		t.Errorf("encoded = %+v", msgs)
	}
}

func TestStopSaysToolUseWhenCallsArrive(t *testing.T) {
	var s stream
	if _, err := s.handle(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"f","arguments":"{}"}}]}}]}`); err != nil {
		t.Fatal(err)
	}
	deltas, err := s.handle(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(deltas) != 1 || deltas[0].ToolCall == nil || s.stop != provider.StopToolUse {
		t.Errorf("deltas %+v, stop %q; want the call and StopToolUse", deltas, s.stop)
	}
}

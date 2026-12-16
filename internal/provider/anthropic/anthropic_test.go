package anthropic

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"ellie/internal/provider"
	"ellie/internal/provider/providertest"
)

// The fixtures in testdata are written by hand from the published Messages
// API stream format, not recorded from the live API.
func TestContract(t *testing.T) {
	fixtures := providertest.LoadFixtures(t, "testdata", ".sse", "text/event-stream")
	providertest.Run(t, providertest.HTTP(fixtures, func(baseURL string) provider.Provider {
		return New(Config{APIKey: "test-key", BaseURL: baseURL})
	}))
}

// conversation is a request that uses every kind of part.
var conversation = provider.Request{
	Model:  "test-model",
	System: "You are terse.",
	Messages: []provider.Message{
		provider.TextMessage(provider.RoleUser, "Weather in Paris?"),
		{Role: provider.RoleAssistant, Parts: []provider.Part{
			{Text: "Let me check."},
			{ToolCall: &provider.ToolCall{ID: "toolu_01", Name: "get_weather", Input: json.RawMessage(`{"city":"Paris"}`)}},
		}},
		{Role: provider.RoleUser, Parts: []provider.Part{
			{ToolResult: &provider.ToolResult{CallID: "toolu_01", Content: "18C, sunny"}},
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
	for range New(Config{APIKey: "secret", BaseURL: url + "/"}).Stream(t.Context(), conversation) {
	}

	req, body := captured()
	if req.URL.Path != "/v1/messages" {
		t.Errorf("path = %q, want /v1/messages", req.URL.Path)
	}
	for key, want := range map[string]string{"X-Api-Key": "secret", "Anthropic-Version": apiVersion, "Content-Type": "application/json"} {
		if got := req.Header.Get(key); got != want {
			t.Errorf("header %s = %q, want %q", key, got, want)
		}
	}
	providertest.AssertJSONFile(t, body, filepath.Join("testdata", "request.json"))
}

func TestDefaultMaxTokens(t *testing.T) {
	if got := encodeRequest(provider.Request{}).MaxTokens; got != DefaultMaxTokens {
		t.Errorf("max_tokens = %d, want %d", got, DefaultMaxTokens)
	}
}

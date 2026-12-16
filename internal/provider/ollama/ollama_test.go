package ollama

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"ellie/internal/provider"
	"ellie/internal/provider/providertest"
)

// The fixtures in testdata are written by hand from Ollama's documented
// /api/chat stream format, not recorded from a live server.
func TestContract(t *testing.T) {
	fixtures := providertest.LoadFixtures(t, "testdata", ".ndjson", "application/x-ndjson")
	providertest.Run(t, providertest.HTTP(fixtures, func(baseURL string) provider.Provider {
		return New(Config{BaseURL: baseURL})
	}))
}

func TestRequestEncoding(t *testing.T) {
	url, captured := providertest.Capture(t)
	req := provider.Request{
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
			}},
		},
		Tools: []provider.ToolDef{{
			Name:        "get_weather",
			Description: "Current weather for a city.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
		}},
	}
	for range New(Config{BaseURL: url + "/"}).Stream(t.Context(), req) {
	}

	got, body := captured()
	if got.URL.Path != "/api/chat" {
		t.Errorf("path = %q, want /api/chat", got.URL.Path)
	}
	if got.Header.Get("Authorization") != "" {
		t.Errorf("Authorization = %q, want none", got.Header.Get("Authorization"))
	}
	providertest.AssertJSONFile(t, body, filepath.Join("testdata", "request.json"))
}

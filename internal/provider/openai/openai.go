// Package openai implements provider.Provider over the OpenAI Chat
// Completions API, streamed as server-sent events. Any server with an
// OpenAI-compatible /chat/completions endpoint works, such as vLLM or
// LM Studio; set Config.BaseURL to it.
package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"

	"ellie/internal/provider"
	"ellie/internal/provider/wire"
)

// DefaultBaseURL is used when Config.BaseURL is empty.
const DefaultBaseURL = "https://api.openai.com/v1"

// Config configures a Provider.
type Config struct {
	APIKey     string       // sent as a bearer token; may be empty for local servers
	BaseURL    string       // up to and including /v1
	HTTPClient *http.Client // nil means http.DefaultClient
}

// Provider talks to a Chat Completions endpoint.
type Provider struct {
	url    string
	header http.Header
	client *http.Client
}

// New returns a Provider for cfg.
func New(cfg Config) *Provider {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	header := http.Header{}
	header.Set("Accept", "text/event-stream")
	if cfg.APIKey != "" {
		header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	return &Provider{url: base + "/chat/completions", header: header, client: client}
}

// Stream implements provider.Provider.
func (p *Provider) Stream(ctx context.Context, req provider.Request) iter.Seq2[provider.Delta, error] {
	return func(yield func(provider.Delta, error) bool) {
		resp, err := wire.Post(ctx, p.client, p.url, p.header, encodeRequest(req))
		if err != nil {
			yield(provider.Delta{}, err)
			return
		}
		defer resp.Body.Close()

		var s stream
		for e, err := range wire.Events(resp.Body) {
			if err != nil {
				yield(provider.Delta{}, wire.StreamErr(ctx, err))
				return
			}
			if e.Data == "[DONE]" {
				break
			}
			deltas, err := s.handle(e.Data)
			if err != nil {
				yield(provider.Delta{}, err)
				return
			}
			for _, d := range deltas {
				if !yield(d, nil) {
					return
				}
			}
		}
		if ctx.Err() != nil {
			yield(provider.Delta{}, wire.StreamErr(ctx, ctx.Err()))
			return
		}
		// Some compatible servers end the stream without [DONE], so a
		// finish reason is what counts.
		if s.stop == "" {
			yield(provider.Delta{}, wire.ErrEarlyEOF)
			return
		}
		yield(provider.Delta{Stop: s.stop, Usage: s.usage}, nil)
	}
}

// Request body.

type apiRequest struct {
	Model               string         `json:"model"`
	Messages            []apiMessage   `json:"messages"`
	Tools               []apiTool      `json:"tools,omitempty"`
	MaxCompletionTokens int            `json:"max_completion_tokens,omitempty"`
	Stream              bool           `json:"stream"`
	StreamOptions       map[string]any `json:"stream_options"`
}

type apiMessage struct {
	Role       string        `json:"role"` // system, user, assistant or tool
	Content    *string       `json:"content"`
	ToolCalls  []apiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
}

type apiToolCall struct {
	Index    *int   `json:"index,omitempty"` // only in stream chunks
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"` // JSON, as a string
	} `json:"function"`
}

type apiTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func encodeRequest(req provider.Request) apiRequest {
	out := apiRequest{
		Model:               req.Model,
		MaxCompletionTokens: req.MaxTokens,
		Stream:              true,
		StreamOptions:       map[string]any{"include_usage": true},
	}
	if req.System != "" {
		out.Messages = append(out.Messages, apiMessage{Role: "system", Content: &req.System})
	}
	for _, m := range req.Messages {
		out.Messages = append(out.Messages, encodeMessage(m)...)
	}
	for _, t := range req.Tools {
		var at apiTool
		at.Type = "function"
		at.Function.Name = t.Name
		at.Function.Description = t.Description
		at.Function.Parameters = t.InputSchema
		out.Tools = append(out.Tools, at)
	}
	return out
}

// encodeMessage turns one message into the API's messages. Tool results
// become one "tool" message each, ahead of any text in the same message.
func encodeMessage(m provider.Message) []apiMessage {
	var (
		texts   []string
		calls   []apiToolCall
		results []apiMessage
	)
	for _, part := range m.Parts {
		switch {
		case part.ToolCall != nil:
			var c apiToolCall
			c.ID, c.Type = part.ToolCall.ID, "function"
			c.Function.Name = part.ToolCall.Name
			c.Function.Arguments = string(part.ToolCall.Input)
			calls = append(calls, c)
		case part.ToolResult != nil:
			content := part.ToolResult.Content
			if part.ToolResult.IsError {
				content = "Error: " + content // the API has no error flag
			}
			results = append(results, apiMessage{Role: "tool", ToolCallID: part.ToolResult.CallID, Content: &content})
		case part.Text != "":
			texts = append(texts, part.Text)
		}
	}
	out := results
	if len(texts) > 0 || len(calls) > 0 {
		am := apiMessage{Role: string(m.Role), ToolCalls: calls}
		if len(texts) > 0 {
			text := strings.Join(texts, "\n\n")
			am.Content = &text
		}
		out = append(out, am)
	}
	return out
}

// Response stream.

type chunk struct {
	Choices []struct {
		Delta struct {
			Content   string        `json:"content"`
			ToolCalls []apiToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// stream holds what has been read of one response.
type stream struct {
	calls map[int]*pendingCall // by index, until the choice finishes
	stop  provider.StopReason
	usage *provider.Usage
}

type pendingCall struct {
	id, name string
	args     strings.Builder
}

// handle reads one chunk and returns the deltas it completes. Tool calls
// are complete only when the choice finishes, because their arguments
// arrive in pieces that may interleave by index.
func (s *stream) handle(data string) ([]provider.Delta, error) {
	var c chunk
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		return nil, &provider.Error{Message: fmt.Sprintf("bad chunk: %v", err)}
	}
	if c.Error != nil {
		return nil, &provider.Error{Retryable: c.Error.Type == "server_error", Message: c.Error.Message}
	}
	if c.Usage != nil {
		s.usage = &provider.Usage{InputTokens: c.Usage.PromptTokens, OutputTokens: c.Usage.CompletionTokens}
	}
	if len(c.Choices) == 0 {
		return nil, nil
	}
	choice := c.Choices[0] // Ellie never asks for more than one
	var deltas []provider.Delta
	if choice.Delta.Content != "" {
		deltas = append(deltas, provider.Delta{Text: choice.Delta.Content})
	}
	for i, tc := range choice.Delta.ToolCalls {
		index := i
		if tc.Index != nil {
			index = *tc.Index
		}
		if s.calls == nil {
			s.calls = make(map[int]*pendingCall)
		}
		pc := s.calls[index]
		if pc == nil {
			pc = &pendingCall{}
			s.calls[index] = pc
		}
		pc.id = cmp.Or(pc.id, tc.ID)
		pc.name = cmp.Or(pc.name, tc.Function.Name)
		pc.args.WriteString(tc.Function.Arguments)
	}
	if choice.FinishReason == "" {
		return deltas, nil
	}

	for _, index := range slices.Sorted(maps.Keys(s.calls)) {
		pc := s.calls[index]
		input, err := wire.CompleteInput(pc.name, []byte(pc.args.String()))
		if err != nil {
			return nil, err
		}
		deltas = append(deltas, provider.Delta{ToolCall: &provider.ToolCall{
			ID: cmp.Or(pc.id, wire.NewCallID()), Name: pc.name, Input: input,
		}})
	}
	s.stop = stopReason(choice.FinishReason)
	if len(s.calls) > 0 {
		s.stop = provider.StopToolUse // some compatible servers say "stop" here
	}
	s.calls = nil
	return deltas, nil
}

func stopReason(s string) provider.StopReason {
	switch s {
	case "tool_calls", "function_call":
		return provider.StopToolUse
	case "length":
		return provider.StopMaxTokens
	default: // stop, content_filter and anything newer
		return provider.StopEnd
	}
}

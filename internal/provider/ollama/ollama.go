// Package ollama implements provider.Provider over Ollama's native
// /api/chat endpoint, streamed as newline-delimited JSON. It needs no API
// key; point Config.BaseURL at a local or remote Ollama server.
package ollama

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"strings"

	"ellie/internal/provider"
	"ellie/internal/provider/wire"
)

// DefaultBaseURL is used when Config.BaseURL is empty.
const DefaultBaseURL = "http://127.0.0.1:11434"

// Config configures a Provider.
type Config struct {
	BaseURL    string       // the server's root, without /api
	HTTPClient *http.Client // nil means http.DefaultClient
}

// Provider talks to an Ollama server.
type Provider struct {
	url    string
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
	return &Provider{url: base + "/api/chat", client: client}
}

// Stream implements provider.Provider.
func (p *Provider) Stream(ctx context.Context, req provider.Request) iter.Seq2[provider.Delta, error] {
	return func(yield func(provider.Delta, error) bool) {
		resp, err := wire.Post(ctx, p.client, p.url, nil, encodeRequest(req))
		if err != nil {
			yield(provider.Delta{}, err)
			return
		}
		defer resp.Body.Close()

		sawCall := false
		for line, err := range wire.Lines(resp.Body, false) {
			if err != nil {
				yield(provider.Delta{}, wire.StreamErr(ctx, err))
				return
			}
			var c chunk
			if err := json.Unmarshal(line, &c); err != nil {
				yield(provider.Delta{}, &provider.Error{Message: fmt.Sprintf("bad chunk: %v", err)})
				return
			}
			if c.Error != "" {
				yield(provider.Delta{}, &provider.Error{Message: c.Error})
				return
			}
			deltas, err := c.deltas()
			if err != nil {
				yield(provider.Delta{}, err)
				return
			}
			for _, d := range deltas {
				sawCall = sawCall || d.ToolCall != nil
				if !yield(d, nil) {
					return
				}
			}
			if c.Done {
				yield(provider.Delta{
					Stop:  stopReason(c.DoneReason, sawCall),
					Usage: &provider.Usage{InputTokens: c.PromptEvalCount, OutputTokens: c.EvalCount},
				}, nil)
				return
			}
		}
		if ctx.Err() != nil {
			yield(provider.Delta{}, wire.StreamErr(ctx, ctx.Err()))
			return
		}
		yield(provider.Delta{}, wire.ErrEarlyEOF)
	}
}

// Request body.

type apiRequest struct {
	Model    string         `json:"model"`
	Messages []apiMessage   `json:"messages"`
	Tools    []apiTool      `json:"tools,omitempty"`
	Stream   bool           `json:"stream"`
	Options  map[string]any `json:"options,omitempty"`
}

type apiMessage struct {
	Role      string        `json:"role"` // system, user, assistant or tool
	Content   string        `json:"content"`
	ToolCalls []apiToolCall `json:"tool_calls,omitempty"`
	ToolName  string        `json:"tool_name,omitempty"` // tool messages: which tool answered
}

type apiToolCall struct {
	ID       string `json:"id,omitempty"` // sent by newer servers only
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"` // a JSON object, not a string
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
	out := apiRequest{Model: req.Model, Stream: true}
	if req.MaxTokens > 0 {
		out.Options = map[string]any{"num_predict": req.MaxTokens}
	}
	if req.System != "" {
		out.Messages = append(out.Messages, apiMessage{Role: "system", Content: req.System})
	}
	// Tool messages name the tool, not the call, so remember each call's tool.
	toolOfCall := make(map[string]string)
	for _, m := range req.Messages {
		var (
			texts []string
			calls []apiToolCall
		)
		for _, part := range m.Parts {
			switch {
			case part.ToolCall != nil:
				toolOfCall[part.ToolCall.ID] = part.ToolCall.Name
				var c apiToolCall
				c.Function.Name = part.ToolCall.Name
				c.Function.Arguments = part.ToolCall.Input
				calls = append(calls, c)
			case part.ToolResult != nil:
				content := part.ToolResult.Content
				if part.ToolResult.IsError {
					content = "Error: " + content // the API has no error flag
				}
				out.Messages = append(out.Messages, apiMessage{
					Role: "tool", Content: content, ToolName: toolOfCall[part.ToolResult.CallID],
				})
			case part.Text != "":
				texts = append(texts, part.Text)
			}
		}
		if len(texts) > 0 || len(calls) > 0 {
			out.Messages = append(out.Messages, apiMessage{
				Role: string(m.Role), Content: strings.Join(texts, "\n\n"), ToolCalls: calls,
			})
		}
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

// Response stream.

type chunk struct {
	Message struct {
		Content   string        `json:"content"`
		ToolCalls []apiToolCall `json:"tool_calls"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
	Error           string `json:"error"`
}

// deltas returns the text and tool calls of one chunk. Ollama sends each
// tool call whole, so no assembly is needed.
func (c chunk) deltas() ([]provider.Delta, error) {
	var deltas []provider.Delta
	if c.Message.Content != "" {
		deltas = append(deltas, provider.Delta{Text: c.Message.Content})
	}
	for _, tc := range c.Message.ToolCalls {
		input, err := wire.CompleteInput(tc.Function.Name, tc.Function.Arguments)
		if err != nil {
			return nil, err
		}
		id := tc.ID
		if id == "" {
			id = wire.NewCallID()
		}
		deltas = append(deltas, provider.Delta{ToolCall: &provider.ToolCall{ID: id, Name: tc.Function.Name, Input: input}})
	}
	return deltas, nil
}

func stopReason(doneReason string, sawCall bool) provider.StopReason {
	switch {
	case sawCall:
		return provider.StopToolUse // Ollama reports "stop" even after tool calls
	case doneReason == "length":
		return provider.StopMaxTokens
	default:
		return provider.StopEnd
	}
}

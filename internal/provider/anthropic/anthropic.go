// Package anthropic implements provider.Provider over Anthropic's Messages
// API, streamed as server-sent events.
package anthropic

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
const DefaultBaseURL = "https://api.anthropic.com"

// DefaultMaxTokens is sent when a request sets no MaxTokens, because the
// Messages API requires a limit.
const DefaultMaxTokens = 4096

// apiVersion is the anthropic-version header the request and event shapes
// in this file follow.
const apiVersion = "2023-06-01"

// Config configures a Provider.
type Config struct {
	APIKey     string
	BaseURL    string       // without the /v1 suffix
	HTTPClient *http.Client // nil means http.DefaultClient
}

// Provider talks to the Messages API.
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
	header.Set("x-api-key", cfg.APIKey)
	header.Set("anthropic-version", apiVersion)
	header.Set("Accept", "text/event-stream")
	return &Provider{url: base + "/v1/messages", header: header, client: client}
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
			deltas, done, err := s.handle(e)
			if err != nil {
				yield(provider.Delta{}, err)
				return
			}
			for _, d := range deltas {
				if !yield(d, nil) {
					return
				}
			}
			if done {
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
	Model     string       `json:"model"`
	System    string       `json:"system,omitempty"`
	Messages  []apiMessage `json:"messages"`
	Tools     []apiTool    `json:"tools,omitempty"`
	MaxTokens int          `json:"max_tokens"`
	Stream    bool         `json:"stream"`
}

type apiMessage struct {
	Role    string     `json:"role"`
	Content []apiBlock `json:"content"`
}

// apiBlock is a content block; Type decides which other fields are set.
type apiBlock struct {
	Type      string          `json:"type"`                  // text, tool_use or tool_result
	Text      string          `json:"text,omitempty"`        // text
	ID        string          `json:"id,omitempty"`          // tool_use
	Name      string          `json:"name,omitempty"`        // tool_use
	Input     json.RawMessage `json:"input,omitempty"`       // tool_use
	ToolUseID string          `json:"tool_use_id,omitempty"` // tool_result
	Content   string          `json:"content,omitempty"`     // tool_result
	IsError   bool            `json:"is_error,omitempty"`    // tool_result
}

type apiTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func encodeRequest(req provider.Request) apiRequest {
	out := apiRequest{
		Model:     req.Model,
		System:    req.System,
		MaxTokens: req.MaxTokens,
		Stream:    true,
		Messages:  make([]apiMessage, 0, len(req.Messages)),
	}
	if out.MaxTokens <= 0 {
		out.MaxTokens = DefaultMaxTokens
	}
	for _, m := range req.Messages {
		am := apiMessage{Role: string(m.Role)}
		for _, part := range m.Parts {
			switch {
			case part.ToolCall != nil:
				am.Content = append(am.Content, apiBlock{
					Type: "tool_use", ID: part.ToolCall.ID, Name: part.ToolCall.Name, Input: part.ToolCall.Input,
				})
			case part.ToolResult != nil:
				am.Content = append(am.Content, apiBlock{
					Type: "tool_result", ToolUseID: part.ToolResult.CallID,
					Content: part.ToolResult.Content, IsError: part.ToolResult.IsError,
				})
			case part.Text != "": // the API rejects empty text blocks
				am.Content = append(am.Content, apiBlock{Type: "text", Text: part.Text})
			}
		}
		out.Messages = append(out.Messages, am)
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, apiTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return out
}

// Response stream.

// streamEvent is the union of the event payloads this package reads.
type streamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage apiUsage `json:"usage"`
	} `json:"message"` // message_start
	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"` // content_block_start
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"` // content_block_delta and message_delta
	Usage apiUsage `json:"usage"` // message_delta
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"` // error
}

type apiUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// stream holds what has been read of one response.
type stream struct {
	usage provider.Usage
	stop  provider.StopReason
	calls map[int]*pendingCall // tool_use blocks by index, until they end
}

type pendingCall struct {
	id, name string
	input    strings.Builder
}

// handle reads one event and returns the deltas it completes, and whether
// the message has ended.
func (s *stream) handle(e wire.Event) ([]provider.Delta, bool, error) {
	var ev streamEvent
	if err := json.Unmarshal([]byte(e.Data), &ev); err != nil {
		return nil, false, &provider.Error{Message: fmt.Sprintf("bad %s event: %v", e.Name, err)}
	}
	switch ev.Type {
	case "message_start":
		s.usage.InputTokens = ev.Message.Usage.InputTokens
		s.usage.OutputTokens = ev.Message.Usage.OutputTokens
	case "content_block_start":
		if ev.ContentBlock.Type == "tool_use" {
			if s.calls == nil {
				s.calls = make(map[int]*pendingCall)
			}
			s.calls[ev.Index] = &pendingCall{id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
		}
	case "content_block_delta":
		switch ev.Delta.Type {
		case "text_delta":
			if ev.Delta.Text != "" {
				return []provider.Delta{{Text: ev.Delta.Text}}, false, nil
			}
		case "input_json_delta":
			if c := s.calls[ev.Index]; c != nil {
				c.input.WriteString(ev.Delta.PartialJSON)
			}
		}
	case "content_block_stop":
		c := s.calls[ev.Index]
		if c == nil {
			return nil, false, nil
		}
		delete(s.calls, ev.Index)
		input, err := wire.CompleteInput(c.name, []byte(c.input.String()))
		if err != nil {
			return nil, false, err
		}
		return []provider.Delta{{ToolCall: &provider.ToolCall{ID: c.id, Name: c.name, Input: input}}}, false, nil
	case "message_delta":
		if ev.Usage.OutputTokens > 0 {
			s.usage.OutputTokens = ev.Usage.OutputTokens
		}
		s.stop = stopReason(ev.Delta.StopReason)
	case "message_stop":
		if s.stop == "" {
			s.stop = provider.StopEnd
		}
		usage := s.usage
		return []provider.Delta{{Stop: s.stop, Usage: &usage}}, true, nil
	case "error":
		return nil, false, &provider.Error{
			Retryable: ev.Error.Type == "overloaded_error" || ev.Error.Type == "rate_limit_error" || ev.Error.Type == "api_error",
			Message:   ev.Error.Message,
		}
	}
	// ping, and block types this package does not use, are skipped.
	return nil, false, nil
}

func stopReason(s string) provider.StopReason {
	switch s {
	case "tool_use":
		return provider.StopToolUse
	case "max_tokens":
		return provider.StopMaxTokens
	default: // end_turn, stop_sequence and anything newer
		return provider.StopEnd
	}
}

// Package provider defines how Ellie talks to a model: one streaming request
// at a time, in a vendor-neutral message format. Each subpackage translates
// that format to one vendor's HTTP API; the agent loop sees only this
// package.
//
// Provider is one of Ellie's two SDK seams (the other is agent.Runner). An
// implementation is correct when it passes providertest.Run.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
)

// Provider sends model requests.
type Provider interface {
	// Stream sends one request and yields its output as it arrives. Text
	// arrives in pieces; a tool call is yielded only once it is complete.
	// The last Delta has Stop set and nothing follows it. On failure Stream
	// yields one error and stops: a *Error for an error from the API, or an
	// error wrapping ctx.Err() if ctx ended. Breaking out of the loop early
	// releases the request.
	Stream(ctx context.Context, req Request) iter.Seq2[Delta, error]
}

// Request is one call to a model.
type Request struct {
	Model     string // a name from config; Ellie's code names no models
	System    string
	Messages  []Message
	Tools     []ToolDef
	MaxTokens int
}

// Role says who wrote a Message.
type Role string

// The roles of a conversation. Tool results are sent back with RoleUser.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is one turn of a conversation.
type Message struct {
	Role  Role   `json:"role"`
	Parts []Part `json:"parts"`
}

// Part is one piece of a Message. Exactly one field is set: Text in either
// role, ToolCall only from the assistant, ToolResult only from the user.
type Part struct {
	Text       string      `json:"text,omitempty"`
	ToolCall   *ToolCall   `json:"toolCall,omitempty"`
	ToolResult *ToolResult `json:"toolResult,omitempty"`
}

// ToolCall is the model asking to run a tool.
type ToolCall struct {
	ID    string          `json:"id"` // unique within the conversation; made up by the provider if the API has none
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"` // a JSON object
}

// ToolResult answers the ToolCall with the same ID.
type ToolResult struct {
	CallID  string `json:"callId"`
	Content string `json:"content"`
	IsError bool   `json:"isError,omitempty"`
}

// ToolDef describes a tool the model may call.
type ToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage // a JSON Schema object
}

// StopReason says why the model stopped.
type StopReason string

// The reasons a model stops.
const (
	StopEnd       StopReason = "end"        // finished its answer
	StopToolUse   StopReason = "tool_use"   // waits for the results of its tool calls
	StopMaxTokens StopReason = "max_tokens" // ran out of output tokens
)

// Delta is one piece of a streamed response. Usually one field is set; the
// last Delta of a stream has Stop set and may carry Usage.
type Delta struct {
	Text     string
	ToolCall *ToolCall
	Stop     StopReason
	Usage    *Usage
}

// Usage counts the tokens of one request.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// Error is an error returned by a model API.
type Error struct {
	Status    int    // the HTTP status, or 0 if the error came inside a stream
	Retryable bool   // whether the same request may succeed later, such as after a rate limit
	Message   string // the API's own message
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return "provider: " + e.Message
	}
	return fmt.Sprintf("provider: status %d: %s", e.Status, e.Message)
}

// TextMessage returns a message with a single text part.
func TextMessage(role Role, text string) Message {
	return Message{Role: role, Parts: []Part{{Text: text}}}
}

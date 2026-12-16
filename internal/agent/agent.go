// Package agent runs one agent: it sends a conversation to a model, runs
// the tools the model asks for, and repeats until the model answers. It
// knows nothing of storage, tasks or gateways; its caller persists what a
// run returns and turns its events into whatever the caller needs.
//
// Runner is one of Ellie's two SDK seams (the other is provider.Provider).
// Loop is the built-in Runner; an implementation is correct when it passes
// agenttest.Run.
package agent

import (
	"context"
	"errors"

	"ellie/internal/provider"
	"ellie/internal/tool"
)

// Runner executes one agent run.
type Runner interface {
	// Run continues the conversation in in.History until the agent has
	// answered, calling emit as things happen. It returns the messages the
	// run added, which the caller stores. If the run fails or ctx ends, Run
	// still returns the messages added so far, ending on a complete turn,
	// together with the error.
	Run(ctx context.Context, in Input, emit func(Event)) (Result, error)
}

// Spec is an agent as configured.
type Spec struct {
	Name         string
	SystemPrompt string
	Model        string // a name from config; Ellie's code names no models
	MaxTurns     int    // model calls per run; 0 means DefaultMaxTurns
	MaxTokens    int    // output tokens per model call; 0 leaves it to the provider
}

// DefaultMaxTurns bounds a run whose Spec sets no MaxTurns.
const DefaultMaxTurns = 25

// Input is everything one run needs.
type Input struct {
	Spec    Spec
	History []provider.Message
	Tools   []tool.Tool
	// Approve is called for a tool that needs approval and blocks until a
	// person decides; tool.Gate.Wait fits. If nil, such calls are denied.
	Approve func(ctx context.Context, callID string) (bool, error)
}

// Result is what a run produced.
type Result struct {
	Messages []provider.Message  // added by this run, in order
	Text     string              // the text of the agent's final message
	Stop     provider.StopReason // why the last model call stopped
	Usage    provider.Usage      // summed over the run's model calls
}

// EventKind says what an Event reports. The values double as event topics.
type EventKind string

// The things a run reports while it works.
const (
	EventDelta             EventKind = "run.delta"          // Text arrived from the model
	EventToolCall          EventKind = "run.tool_call"      // the model asked for Call
	EventApprovalRequested EventKind = "approval.requested" // Call waits for a person's decision
	EventToolResult        EventKind = "run.tool_result"    // Result answers a call
)

// Event is something a run reports while it works.
type Event struct {
	Kind   EventKind
	Text   string               // EventDelta
	Call   *provider.ToolCall   // EventToolCall and EventApprovalRequested
	Result *provider.ToolResult // EventToolResult
}

// ErrMaxTurns means the run stopped because it reached Spec.MaxTurns while
// the agent was still calling tools.
var ErrMaxTurns = errors.New("agent: reached the maximum number of turns")

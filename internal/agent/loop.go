package agent

import (
	"context"
	"fmt"
	"strings"

	"ellie/internal/provider"
	"ellie/internal/tool"
)

// Loop is the built-in Runner. It calls the model, runs the tools it asks
// for one at a time and in order, sends the results back, and repeats.
type Loop struct {
	Provider provider.Provider
}

// Run implements Runner.
func (l Loop) Run(ctx context.Context, in Input, emit func(Event)) (Result, error) {
	maxTurns := in.Spec.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	tools := make(map[string]tool.Tool, len(in.Tools))
	defs := make([]provider.ToolDef, 0, len(in.Tools))
	for _, t := range in.Tools {
		s := t.Spec()
		tools[s.Name] = t
		defs = append(defs, provider.ToolDef{Name: s.Name, Description: s.Description, InputSchema: s.InputSchema})
	}

	var res Result
	history := append([]provider.Message(nil), in.History...)
	add := func(m provider.Message) {
		history = append(history, m)
		res.Messages = append(res.Messages, m)
	}

	for turn := 1; ; turn++ {
		if turn > maxTurns {
			return res, ErrMaxTurns
		}
		reply, calls, err := l.turn(ctx, in.Spec, history, defs, &res, emit)
		if len(reply.Parts) > 0 {
			add(reply)
		}
		if err != nil {
			// Calls in a broken turn get error results, so the transcript
			// never ends on calls without results.
			if len(calls) > 0 {
				add(cancelResults(calls, err))
			}
			return res, fmt.Errorf("agent: turn %d: %w", turn, err)
		}
		if len(calls) == 0 {
			res.Text = textOf(reply)
			return res, nil
		}

		results := provider.Message{Role: provider.RoleUser}
		for i, call := range calls {
			r := l.callTool(ctx, in, tools[call.Name], call, emit)
			results.Parts = append(results.Parts, provider.Part{ToolResult: &r})
			emit(Event{Kind: EventToolResult, Result: &r})
			if ctx.Err() != nil {
				add(withRest(results, calls[i+1:], ctx.Err()))
				return res, fmt.Errorf("agent: turn %d: %w", turn, ctx.Err())
			}
		}
		add(results)
	}
}

// turn makes one model call and returns the assistant's message and the
// tool calls in it.
func (l Loop) turn(ctx context.Context, spec Spec, history []provider.Message, defs []provider.ToolDef,
	res *Result, emit func(Event)) (provider.Message, []provider.ToolCall, error) {
	req := provider.Request{
		Model:     spec.Model,
		System:    spec.SystemPrompt,
		Messages:  history,
		Tools:     defs,
		MaxTokens: spec.MaxTokens,
	}
	reply := provider.Message{Role: provider.RoleAssistant}
	var (
		text  strings.Builder
		calls []provider.ToolCall
	)
	flush := func() {
		if text.Len() > 0 {
			reply.Parts = append(reply.Parts, provider.Part{Text: text.String()})
			text.Reset()
		}
	}
	for d, err := range l.Provider.Stream(ctx, req) {
		if err != nil {
			flush()
			return reply, calls, err
		}
		if d.Text != "" {
			text.WriteString(d.Text)
			emit(Event{Kind: EventDelta, Text: d.Text})
		}
		if d.ToolCall != nil {
			flush()
			call := *d.ToolCall
			reply.Parts = append(reply.Parts, provider.Part{ToolCall: &call})
			calls = append(calls, call)
			emit(Event{Kind: EventToolCall, Call: &call})
		}
		if d.Usage != nil {
			res.Usage.InputTokens += d.Usage.InputTokens
			res.Usage.OutputTokens += d.Usage.OutputTokens
		}
		if d.Stop != "" {
			res.Stop = d.Stop
		}
	}
	flush()
	return reply, calls, nil
}

// callTool runs one call and returns its result. Every failure, including a
// panic in the tool, becomes an error result the model can see.
func (l Loop) callTool(ctx context.Context, in Input, t tool.Tool, call provider.ToolCall, emit func(Event)) (r provider.ToolResult) {
	r.CallID = call.ID
	fail := func(format string, args ...any) provider.ToolResult {
		r.Content, r.IsError = fmt.Sprintf(format, args...), true
		return r
	}
	if t == nil {
		return fail("There is no tool named %q.", call.Name)
	}
	if t.Spec().NeedsApproval {
		emit(Event{Kind: EventApprovalRequested, Call: &call})
		if in.Approve == nil {
			return fail("This tool needs approval and nobody can give it here.")
		}
		approved, err := in.Approve(ctx, call.ID)
		if err != nil {
			return fail("Approval was not given: %v", err)
		}
		if !approved {
			return fail("The user denied this call.")
		}
	}

	defer func() {
		if p := recover(); p != nil {
			r = fail("The tool failed unexpectedly: %v", p)
		}
	}()
	out, err := t.Call(ctx, call.Input)
	if err != nil {
		return fail("%v", err)
	}
	r.Content, r.IsError = out.Content, out.IsError
	return r
}

// cancelResults answers every call with an error result, so a transcript
// that stops mid-turn stays valid for the next model call.
func cancelResults(calls []provider.ToolCall, cause error) provider.Message {
	return withRest(provider.Message{Role: provider.RoleUser}, calls, cause)
}

// withRest adds an error result for each call in rest to results.
func withRest(results provider.Message, rest []provider.ToolCall, cause error) provider.Message {
	for _, c := range rest {
		results.Parts = append(results.Parts, provider.Part{ToolResult: &provider.ToolResult{
			CallID: c.ID, Content: fmt.Sprintf("Not run: %v", cause), IsError: true,
		}})
	}
	return results
}

// textOf joins the text parts of m.
func textOf(m provider.Message) string {
	var parts []string
	for _, p := range m.Parts {
		if p.Text != "" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

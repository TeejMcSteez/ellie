// Package fake is a scripted provider.Provider for tests. Each call to
// Stream plays the next Turn of its script and records the request, so a
// test can drive the agent loop through a conversation without a network.
package fake

import (
	"context"
	"fmt"
	"iter"
	"sync"

	"ellie/internal/provider"
)

// Turn is the response to one request.
type Turn struct {
	Deltas []provider.Delta // yielded in order
	Err    error            // yielded after Deltas, if set
	Hang   bool             // after Deltas, wait until the request's context ends
}

// Provider plays a script of turns. It is safe for concurrent use.
type Provider struct {
	mu       sync.Mutex
	script   []Turn
	requests []provider.Request
}

// New returns a Provider that answers its requests with turns, in order. A
// request beyond the script gets an error.
func New(turns ...Turn) *Provider {
	return &Provider{script: turns}
}

// Requests returns the requests received so far.
func (p *Provider) Requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

// Stream implements provider.Provider.
func (p *Provider) Stream(ctx context.Context, req provider.Request) iter.Seq2[provider.Delta, error] {
	return func(yield func(provider.Delta, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(provider.Delta{}, fmt.Errorf("fake: %w", err))
			return
		}
		p.mu.Lock()
		n := len(p.requests)
		p.requests = append(p.requests, req)
		var turn Turn
		ok := n < len(p.script)
		if ok {
			turn = p.script[n]
		}
		p.mu.Unlock()
		if !ok {
			yield(provider.Delta{}, fmt.Errorf("fake: request %d is beyond the script of %d turns", n+1, len(p.script)))
			return
		}

		for _, d := range turn.Deltas {
			if err := ctx.Err(); err != nil {
				yield(provider.Delta{}, fmt.Errorf("fake: %w", err))
				return
			}
			if !yield(d, nil) {
				return
			}
		}
		switch {
		case turn.Err != nil:
			yield(provider.Delta{}, turn.Err)
		case turn.Hang:
			<-ctx.Done()
			yield(provider.Delta{}, fmt.Errorf("fake: %w", ctx.Err()))
		}
	}
}

// Text returns a turn that answers with text and stops.
func Text(text string) Turn {
	return Turn{Deltas: []provider.Delta{{Text: text}, {Stop: provider.StopEnd}}}
}

// Call returns a turn that calls one tool and stops to wait for its result.
func Call(id, name, input string) Turn {
	return Turn{Deltas: []provider.Delta{
		{ToolCall: &provider.ToolCall{ID: id, Name: name, Input: []byte(input)}},
		{Stop: provider.StopToolUse},
	}}
}

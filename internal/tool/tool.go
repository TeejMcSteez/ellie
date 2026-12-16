// Package tool defines what an agent can call: the Tool interface, a helper
// that adapts typed functions, a registry that looks tools up by name, and
// the gate where calls that need a person's approval wait for it.
package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Spec describes a tool to the model and to the loop that runs it.
type Spec struct {
	Name          string
	Description   string
	InputSchema   json.RawMessage // hand-written JSON Schema, kept next to the tool
	NeedsApproval bool            // pause the run and ask before calling
}

// Result is what a tool returns to the model.
type Result struct {
	Content string
	IsError bool // the call failed in a way the model should see and may fix
}

// Tool is something an agent can call.
type Tool interface {
	Spec() Spec
	// Call runs the tool. A returned error is reported to the model as a
	// failed call, so return one for anything the model could react to.
	Call(ctx context.Context, input json.RawMessage) (Result, error)
}

// Func adapts a typed function to Tool. The JSON input is decoded into In
// before fn is called; input with unknown fields or of the wrong shape is
// an error.
func Func[In any](spec Spec, fn func(ctx context.Context, in In) (Result, error)) Tool {
	return funcTool[In]{spec: spec, fn: fn}
}

type funcTool[In any] struct {
	spec Spec
	fn   func(context.Context, In) (Result, error)
}

func (f funcTool[In]) Spec() Spec { return f.spec }

func (f funcTool[In]) Call(ctx context.Context, input json.RawMessage) (Result, error) {
	var in In
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Result{}, fmt.Errorf("invalid input for %s: %w", f.spec.Name, err)
	}
	return f.fn(ctx, in)
}

// Registry holds the tools a gateway offers, by name. It is filled at start
// and read afterwards; it is safe for concurrent reads.
type Registry struct {
	tools map[string]Tool
}

// NewRegistry returns a registry of tools, which must have distinct,
// non-empty names.
func NewRegistry(tools ...Tool) (*Registry, error) {
	r := &Registry{tools: make(map[string]Tool, len(tools))}
	for _, t := range tools {
		name := t.Spec().Name
		if name == "" {
			return nil, errors.New("tool: a tool has no name")
		}
		if _, dup := r.tools[name]; dup {
			return nil, fmt.Errorf("tool: two tools are named %s", name)
		}
		r.tools[name] = t
	}
	return r, nil
}

// Lookup returns the named tools in the order given, or an error naming
// every one that does not exist.
func (r *Registry) Lookup(names ...string) ([]Tool, error) {
	tools := make([]Tool, 0, len(names))
	var missing []string
	for _, name := range names {
		t, ok := r.tools[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		tools = append(tools, t)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("tool: no tool named %v", missing)
	}
	return tools, nil
}

// Names returns the names of all tools, sorted.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ErrNotWaiting means no call with that ID is waiting at the gate.
var ErrNotWaiting = errors.New("tool: no call with that ID is waiting for approval")

// Gate is where tool calls that need approval wait for a person's decision.
// The zero value is ready to use.
type Gate struct {
	mu      sync.Mutex
	waiting map[string]chan bool
}

// Wait blocks until Decide is called for callID, and returns whether the
// call was approved. It returns ctx's error if ctx ends first. Call IDs must
// be unique among the calls waiting at one gate.
func (g *Gate) Wait(ctx context.Context, callID string) (bool, error) {
	ch := make(chan bool, 1)
	g.mu.Lock()
	if g.waiting == nil {
		g.waiting = make(map[string]chan bool)
	}
	if _, dup := g.waiting[callID]; dup {
		g.mu.Unlock()
		return false, fmt.Errorf("tool: call %s is already waiting for approval", callID)
	}
	g.waiting[callID] = ch
	g.mu.Unlock()

	select {
	case approved := <-ch:
		return approved, nil
	case <-ctx.Done():
		g.mu.Lock()
		delete(g.waiting, callID)
		g.mu.Unlock()
		return false, ctx.Err()
	}
}

// Decide approves or denies the call waiting under callID.
func (g *Gate) Decide(callID string, approve bool) error {
	g.mu.Lock()
	ch, ok := g.waiting[callID]
	delete(g.waiting, callID)
	g.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotWaiting, callID)
	}
	ch <- approve // buffered, so this never blocks
	return nil
}

// Waiting returns the IDs of the calls waiting for a decision, sorted.
func (g *Gate) Waiting() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	ids := make([]string, 0, len(g.waiting))
	for id := range g.waiting {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

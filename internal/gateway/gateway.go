// Package gateway is one Ellie gateway as its clients see it: a set of named
// methods to call and a stream of events to watch. The web UI, the CLI and,
// later, parent gateways all use these two and nothing else.
//
// A gateway can own child gateways (Mount). A request's target path names
// the gateway that serves it, relative to this one; events from children are
// forwarded up with their source path. gateway imports the services it
// exposes and never the transport that carries its frames.
package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"ellie/internal/bus"
	"ellie/internal/chat"
	"ellie/internal/dispatch"
	"ellie/internal/protocol"
	"ellie/internal/routine"
	"ellie/internal/run"
	"ellie/internal/task"
)

// Handler serves one method. params is the request's raw JSON params; the
// result is encoded as JSON. An error meant for the caller is a
// *protocol.Error; any other error reaches the caller as internal.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// Config sets up a Gateway.
type Config struct {
	ID string // this gateway's ID, see protocol.ValidID
	// Log is where the gateway logs; nil means slog.Default(). The gateway
	// does not add its ID to the lines, since only the caller knows its
	// path in the tree.
	Log *slog.Logger
}

// Deps are the services a Gateway exposes.
type Deps struct {
	Bus      *bus.Bus
	Chat     *chat.Service
	Tasks    *task.Service
	Runs     *run.Manager
	Dispatch *dispatch.Dispatcher
	Routines *routine.Service
}

// Gateway routes requests to its methods and streams its events.
type Gateway struct {
	id       string
	instance string // random, new each time the process starts; see Instances
	log      *slog.Logger
	deps     Deps
	methods  map[string]Handler // filled by New, then only read

	children map[string]*child // filled by Mount before Run, then only read

	// How long to wait before replacing a failed child; see restartMin.
	// Tests shorten them.
	restartMin, restartMax time.Duration
}

// New returns a Gateway with every method registered.
func New(cfg Config, deps Deps) (*Gateway, error) {
	if !protocol.ValidID(cfg.ID) {
		return nil, fmt.Errorf("gateway: invalid ID %q", cfg.ID)
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	g := &Gateway{
		id:         cfg.ID,
		instance:   rand.Text(),
		log:        log,
		deps:       deps,
		children:   map[string]*child{},
		restartMin: restartMin,
		restartMax: restartMax,
	}
	g.methods = g.methodTable()
	deps.Dispatch.Reach(below{g})
	deps.Dispatch.ManageRoutines(routineTools{deps.Routines})
	return g, nil
}

// ID returns the gateway's ID.
func (g *Gateway) ID() string { return g.id }

// Instances returns this gateway's instance ID, which is random and new each
// time the process starts, followed by those of its descendants that are up.
// A parent refuses a child whose instances include its own, since mounting it
// would make the tree a loop.
func (g *Gateway) Instances() []string {
	out := []string{g.instance}
	for _, c := range g.children {
		if peer, err := c.up(); err == nil {
			out = append(out, peer.Instances()...)
		}
	}
	return out
}

// Run recovers the tasks a previous process left behind, then runs agents,
// routines and the mounted children, and follows the tasks it started on
// gateways below, until ctx ends. It returns once all of them have stopped. A child that fails
// is replaced; it never stops this gateway.
func (g *Gateway) Run(ctx context.Context) error {
	if err := g.deps.Dispatch.Recover(ctx); err != nil {
		if ctx.Err() != nil {
			return nil // stopped while starting
		}
		return fmt.Errorf("gateway %s: recover tasks: %w", g.id, err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, c := range g.children {
		wg.Go(func() { g.supervise(ctx, c) })
	}
	wg.Go(func() { g.deps.Routines.Run(ctx) })
	wg.Go(func() { g.deps.Dispatch.Watch(ctx) })
	return g.deps.Runs.Run(ctx)
}

// Call runs one request and returns its JSON result. Every error it returns
// is a *protocol.Error.
func (g *Gateway) Call(ctx context.Context, req protocol.Request) (json.RawMessage, error) {
	if err := req.Target.Validate(); err != nil {
		return nil, protocol.Errorf(protocol.CodeBadRequest, "%v", err)
	}
	if req.Target != "" {
		return g.callChild(ctx, req)
	}
	h, ok := g.methods[req.Method]
	if !ok {
		return nil, protocol.Errorf(protocol.CodeNotFound, "unknown method %q", req.Method)
	}
	result, err := h(ctx, req.Params)
	if err != nil {
		if e, ok := errors.AsType[*protocol.Error](err); ok {
			return nil, e
		}
		g.log.Error("method failed", "method", req.Method, "error", err)
		return nil, protocol.Errorf(protocol.CodeInternal, "%s failed; the gateway's log has the details", req.Method)
	}
	data, err := json.Marshal(result)
	if err != nil {
		g.log.Error("encode result", "method", req.Method, "error", err)
		return nil, protocol.Errorf(protocol.CodeInternal, "%s failed; the gateway's log has the details", req.Method)
	}
	return data, nil
}

// Events streams the events of this gateway and its descendants until ctx
// ends, then closes the channel. A descendant's events carry its path in
// Source. A caller that falls behind loses events and sees a gap in Seq;
// everything that matters can be reread with a method.
func (g *Gateway) Events(ctx context.Context) (<-chan protocol.Event, error) {
	return g.deps.Bus.Subscribe(ctx, nil).Events(), nil
}

// Methods returns the names of the gateway's methods, sorted.
func (g *Gateway) Methods() []string {
	return slices.Sorted(maps.Keys(g.methods))
}

// handle adapts a typed method to Handler. Params are decoded strictly:
// unknown fields are a bad request. Missing params decode as P's zero value.
func handle[P, R any](fn func(context.Context, P) (R, error)) Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p P
		if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&p); err != nil {
				return nil, protocol.Errorf(protocol.CodeBadRequest, "invalid params: %v", err)
			}
		}
		return fn(ctx, p)
	}
}

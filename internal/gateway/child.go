package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"ellie/internal/protocol"
)

// Peer is a gateway as a client sees it: methods to call and events to
// watch. *Gateway implements it, and so will the client for a child on
// another machine.
type Peer interface {
	// Call runs one request. An error meant for the caller is a
	// *protocol.Error.
	Call(ctx context.Context, req protocol.Request) (json.RawMessage, error)
	// Events streams the peer's events, and those of its own children, until
	// ctx ends, then closes the channel.
	Events(ctx context.Context) (<-chan protocol.Event, error)
}

// Child is a gateway that this one owns and keeps running.
type Child interface {
	Peer
	// Instances returns the child's instance ID and those of its descendants
	// that are up; see Gateway.Instances.
	Instances() []string
	// Run serves until ctx ends. If it returns before then, with or without
	// an error, or panics, the child has failed and is replaced. A panic in
	// another goroutine the child started cannot be caught and still ends
	// the process. Run with a context that has already ended returns at once,
	// still releasing what NewChild opened.
	Run(ctx context.Context) error
}

// NewChild builds a child ready to Run. The parent calls it when it starts,
// and again to replace a child that failed, so each call returns a fresh one.
// ctx ends when the parent stops; building may stop early then.
type NewChild func(ctx context.Context) (Child, error)

// Topics published when a child goes up or down. The data is ChildStatus.
const (
	TopicChildUp   = "gateway.child.up"
	TopicChildDown = "gateway.child.down"
)

// ChildStatus says whether a child is serving, and if not, why.
type ChildStatus struct {
	ID    string `json:"id"`
	Up    bool   `json:"up"`
	Error string `json:"error,omitempty"` // why it is down; empty while it starts for the first time
}

// How long a parent waits before replacing a failed child: restartMin after
// the first failure, doubling up to restartMax. A child that served for
// restartStable starts again from restartMin.
const (
	restartMin    = time.Second
	restartMax    = 30 * time.Second
	restartStable = time.Minute
)

// child is the parent's record of one mounted child.
type child struct {
	id    string
	build NewChild

	mu     sync.RWMutex
	peer   Child  // nil while the child is down
	reason string // why it is down
}

// Mount adds a child under id. Call it before Run; Run builds and runs the
// child, and replaces it whenever it fails.
func (g *Gateway) Mount(id string, build NewChild) error {
	if !protocol.ValidID(id) {
		return fmt.Errorf("gateway %s: invalid child ID %q", g.id, id)
	}
	if _, ok := g.children[id]; ok {
		return fmt.Errorf("gateway %s: child %q is already mounted", g.id, id)
	}
	g.children[id] = &child{id: id, build: build}
	return nil
}

// status returns c's ChildStatus.
func (c *child) status() ChildStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return ChildStatus{ID: c.id, Up: c.peer != nil, Error: c.reason}
}

// up returns c's running instance, or an unavailable error while c is down.
func (c *child) up() (Child, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.peer == nil {
		why := c.reason
		if why == "" {
			why = "it is starting"
		}
		return nil, protocol.Errorf(protocol.CodeUnavailable, "child gateway %s is down: %s", c.id, why)
	}
	return c.peer, nil
}

func (c *child) set(peer Child, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.peer, c.reason = peer, reason
}

// supervise builds and runs c until ctx ends, replacing it after each
// failure with a growing delay.
func (g *Gateway) supervise(ctx context.Context, c *child) {
	delay := g.restartMin
	for {
		started := time.Now()
		err := g.runChild(ctx, c)
		if ctx.Err() != nil {
			return
		}
		g.log.Error("child gateway failed", "child", c.id, "error", err)
		c.set(nil, err.Error())
		g.publish(TopicChildDown, c.status())

		if time.Since(started) >= restartStable {
			delay = g.restartMin
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, g.restartMax)
	}
}

// runChild builds one instance of c, forwards its events and runs it. It
// returns why the instance stopped.
func (g *Gateway) runChild(ctx context.Context, c *child) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	inst, err := c.build(ctx)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	if slices.Contains(inst.Instances(), g.instance) {
		release(ctx, inst)
		return fmt.Errorf("mounting it would make a loop: gateway %s is already part of it", g.id)
	}

	// Subscribe before running, so no event the child publishes is missed.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	events, err := inst.Events(ctx)
	if err != nil {
		release(ctx, inst)
		return fmt.Errorf("watch events: %w", err)
	}
	var forwarding sync.WaitGroup
	forwarding.Go(func() {
		for e := range events {
			e = e.Prefixed(c.id)
			if e.Source.Depth() > protocol.MaxDepth {
				// Two gateways that dialed each other at the same moment
				// each saw the other without itself, so the check above
				// passed. Dropping the child ends it; the next connect
				// finds the loop.
				cancel(errTooDeep)
				continue // drain until the stream ends
			}
			g.deps.Bus.Forward(e)
		}
	})
	defer func() {
		cancel(nil) // ends the stream, so forwarding can finish
		forwarding.Wait()
	}()

	c.set(inst, "")
	g.publish(TopicChildUp, c.status())
	defer c.set(nil, "it stopped")
	err = inst.Run(ctx)
	if cause := context.Cause(ctx); errors.Is(cause, errTooDeep) {
		return cause
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("it stopped without an error")
}

// errTooDeep ends a child whose events come from deeper than a path may go.
var errTooDeep = fmt.Errorf("its events came through more than %d gateways, so it is probably mounted on this gateway in turn", protocol.MaxDepth)

// release runs inst with a context that has already ended, so that it
// releases what NewChild opened without serving.
func release(ctx context.Context, inst Child) {
	ended, cancel := context.WithCancel(ctx)
	cancel()
	_ = inst.Run(ended)
}

// callChild forwards req to the child its target names, with the target's
// first segment removed.
func (g *Gateway) callChild(ctx context.Context, req protocol.Request) (json.RawMessage, error) {
	id, rest := req.Target.Split()
	c, ok := g.children[id]
	if !ok {
		return nil, protocol.Errorf(protocol.CodeNotFound, "gateway %s has no child %q", g.id, id)
	}
	peer, err := c.up()
	if err != nil {
		return nil, err
	}
	req.Target = rest
	res, err := peer.Call(ctx, req)
	if err != nil {
		return nil, protocol.AsError(err)
	}
	return res, nil
}

func (g *Gateway) publish(topic string, data any) {
	if err := g.deps.Bus.Publish(topic, data); err != nil {
		g.log.Error("publish", "topic", topic, "error", err)
	}
}

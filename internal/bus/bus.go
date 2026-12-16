// Package bus is the in-process publish/subscribe hub of one gateway. Its own
// packages publish events here, events forwarded from child gateways arrive
// here, and connections and parents subscribe here.
//
// Publishing never blocks. Each subscriber has a bounded buffer; when it is
// full, new events for that subscriber are dropped and counted, and the
// subscriber can tell from Seq that it missed some.
package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"ellie/internal/protocol"
)

// DefaultBuffer is the number of events a subscriber can fall behind before
// events for it are dropped.
const DefaultBuffer = 256

// Bus fans events out to subscribers. The zero value is not usable; call New.
type Bus struct {
	buffer int

	mu   sync.Mutex
	seq  uint64 // last Seq given to a local event
	subs map[*Subscription]struct{}
}

// New returns a Bus whose subscribers each buffer up to buffer events. A
// buffer of zero or less means DefaultBuffer.
func New(buffer int) *Bus {
	if buffer <= 0 {
		buffer = DefaultBuffer
	}
	return &Bus{buffer: buffer, subs: make(map[*Subscription]struct{})}
}

// Publish sends an event from this gateway to every matching subscriber. The
// event's Source is empty, and its Seq is one more than that of the last
// local event. data is encoded as JSON; nil data means no data.
func (b *Bus) Publish(topic string, data any) error {
	if topic == "" {
		return errors.New("bus: publish with empty topic")
	}
	var raw json.RawMessage
	if data != nil {
		var err error
		if raw, err = json.Marshal(data); err != nil {
			return fmt.Errorf("bus: encode %s event: %w", topic, err)
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	b.deliver(protocol.Event{Topic: topic, Seq: b.seq, Data: raw})
	return nil
}

// Forward sends an event that came from a child gateway to every matching
// subscriber. The caller has already prefixed its Source with the child's
// ID; its Seq is the child's and is kept.
func (b *Bus) Forward(e protocol.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deliver(e)
}

// deliver hands e to every matching subscriber without blocking. b.mu must be
// held, so that every subscriber sees events in the same order.
func (b *Bus) deliver(e protocol.Event) {
	for s := range b.subs {
		if s.match != nil && !s.match(e) {
			continue
		}
		select {
		case s.ch <- e:
		default:
			s.dropped.Add(1)
		}
	}
}

// Subscribe returns a subscription to every event for which match returns
// true, or to every event if match is nil. match runs while the bus is
// locked, so it must be quick and must not call the bus. The subscription
// ends, and its channel is closed, when ctx is done.
func (b *Bus) Subscribe(ctx context.Context, match func(protocol.Event) bool) *Subscription {
	s := &Subscription{ch: make(chan protocol.Event, b.buffer), match: match}

	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()

	context.AfterFunc(ctx, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.subs, s)
		close(s.ch)
	})
	return s
}

// Subscription is one subscriber's view of a Bus.
type Subscription struct {
	ch      chan protocol.Event
	match   func(protocol.Event) bool
	dropped atomic.Uint64
}

// Events returns the channel events arrive on. It is closed when the
// subscription's context is done.
func (s *Subscription) Events() <-chan protocol.Event {
	return s.ch
}

// Dropped returns how many events were dropped because the subscriber fell
// too far behind.
func (s *Subscription) Dropped() uint64 {
	return s.dropped.Load()
}

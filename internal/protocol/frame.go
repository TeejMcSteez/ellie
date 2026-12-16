package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
)

// FrameType says what a Frame carries.
type FrameType string

// The three kinds of frame.
const (
	TypeRequest  FrameType = "req"   // a call to a method; answered by exactly one response
	TypeResponse FrameType = "res"   // the answer to the request with the same ID
	TypeEvent    FrameType = "event" // something that happened; never answered
)

// Frame is the only thing sent over a connection, encoded as one JSON object.
// Which fields are set depends on Type; Validate checks them.
type Frame struct {
	Type   FrameType       `json:"type"`
	ID     string          `json:"id,omitempty"`     // req and res: chosen by the caller, unique per connection
	Method string          `json:"method,omitempty"` // req
	Target Path            `json:"target,omitempty"` // req: which gateway, relative to the receiver
	Params json.RawMessage `json:"params,omitempty"` // req
	Result json.RawMessage `json:"result,omitempty"` // res, when the call succeeded
	Error  *Error          `json:"error,omitempty"`  // res, when the call failed
	Event  *Event          `json:"event,omitempty"`  // event
}

// Request is a method call, independent of any connection.
type Request struct {
	Method string
	Target Path
	Params json.RawMessage
}

// Event is something that happened in a gateway.
type Event struct {
	Source Path            `json:"source"` // the gateway that published it, relative to the receiver
	Topic  string          `json:"topic"`  // what happened, such as "task.updated"
	Seq    uint64          `json:"seq"`    // counts up from 1 per source, so receivers can spot gaps
	Data   json.RawMessage `json:"data,omitempty"`
}

// Prefixed returns e as seen from the parent of the gateway with the given id.
func (e Event) Prefixed(id string) Event {
	e.Source = e.Source.Prefix(id)
	return e
}

// NewRequestFrame returns the frame that sends req with the given ID.
func NewRequestFrame(id string, req Request) Frame {
	return Frame{Type: TypeRequest, ID: id, Method: req.Method, Target: req.Target, Params: req.Params}
}

// NewResponseFrame returns the frame that answers request id. If err is not
// nil the frame carries AsError(err) and no result.
func NewResponseFrame(id string, result json.RawMessage, err error) Frame {
	if err != nil {
		return Frame{Type: TypeResponse, ID: id, Error: AsError(err)}
	}
	return Frame{Type: TypeResponse, ID: id, Result: result}
}

// NewEventFrame returns the frame that carries e.
func NewEventFrame(e Event) Frame {
	return Frame{Type: TypeEvent, Event: &e}
}

// Request returns the request a request frame carries.
func (f Frame) Request() Request {
	return Request{Method: f.Method, Target: f.Target, Params: f.Params}
}

// Err returns the error a response frame carries, or nil. The result is
// always a plain nil error, never a typed nil, when there is no error.
func (f Frame) Err() error {
	if f.Error == nil {
		return nil
	}
	return f.Error
}

// Validate checks that the fields required by f.Type are set and that no
// field belonging to another type is.
func (f Frame) Validate() error {
	var errs []error
	need := func(ok bool, field string) {
		if !ok {
			errs = append(errs, fmt.Errorf("%s frame needs %s", f.Type, field))
		}
	}
	forbid := func(set bool, field string) {
		if set {
			errs = append(errs, fmt.Errorf("%s frame must not set %s", f.Type, field))
		}
	}

	switch f.Type {
	case TypeRequest:
		need(f.ID != "", "id")
		need(f.Method != "", "method")
		if err := f.Target.Validate(); err != nil {
			errs = append(errs, err)
		}
		forbid(f.Result != nil, "result")
		forbid(f.Error != nil, "error")
		forbid(f.Event != nil, "event")
	case TypeResponse:
		need(f.ID != "", "id")
		forbid(f.Result != nil && f.Error != nil, "both result and error")
		forbid(f.Method != "", "method")
		forbid(f.Target != "", "target")
		forbid(f.Params != nil, "params")
		forbid(f.Event != nil, "event")
	case TypeEvent:
		need(f.Event != nil, "event")
		if f.Event != nil {
			need(f.Event.Topic != "", "event.topic")
			if err := f.Event.Source.Validate(); err != nil {
				errs = append(errs, err)
			}
		}
		forbid(f.ID != "", "id")
		forbid(f.Method != "", "method")
		forbid(f.Target != "", "target")
		forbid(f.Params != nil, "params")
		forbid(f.Result != nil, "result")
		forbid(f.Error != nil, "error")
	default:
		return fmt.Errorf("unknown frame type %q", f.Type)
	}
	return errors.Join(errs...)
}

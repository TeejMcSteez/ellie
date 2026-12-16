package protocol

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	tests := []struct {
		name  string
		frame Frame
	}{
		{
			name: "request",
			frame: NewRequestFrame("1", Request{
				Method: "chat.send",
				Target: "work/research",
				Params: json.RawMessage(`{"text":"hi"}`),
			}),
		},
		{name: "request to self", frame: NewRequestFrame("2", Request{Method: "chat.list"})},
		{name: "result", frame: NewResponseFrame("1", json.RawMessage(`{"messageId":"m1"}`), nil)},
		{name: "empty result", frame: NewResponseFrame("3", nil, nil)},
		{name: "error", frame: NewResponseFrame("1", nil, Errorf(CodeNotFound, "no such method"))},
		{
			name: "event",
			frame: NewEventFrame(Event{
				Source: "work",
				Topic:  "task.updated",
				Seq:    7,
				Data:   json.RawMessage(`{"state":"done"}`),
			}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.frame.Validate(); err != nil {
				t.Fatalf("Validate() before encoding: %v", err)
			}
			data, err := json.Marshal(tt.frame)
			if err != nil {
				t.Fatal(err)
			}
			var got Frame
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := got.Validate(); err != nil {
				t.Errorf("Validate() after decoding %s: %v", data, err)
			}
			if !reflect.DeepEqual(got, tt.frame) {
				t.Errorf("round trip of %s:\n got %#v\nwant %#v", data, got, tt.frame)
			}
		})
	}
}

func TestFrameValidateRejects(t *testing.T) {
	tests := []struct {
		name  string
		frame Frame
	}{
		{name: "unknown type", frame: Frame{Type: "ping"}},
		{name: "request without id", frame: Frame{Type: TypeRequest, Method: "chat.send"}},
		{name: "request without method", frame: Frame{Type: TypeRequest, ID: "1"}},
		{name: "request with bad target", frame: Frame{Type: TypeRequest, ID: "1", Method: "m", Target: "Work"}},
		{name: "request with result", frame: Frame{Type: TypeRequest, ID: "1", Method: "m", Result: json.RawMessage(`1`)}},
		{name: "response without id", frame: Frame{Type: TypeResponse}},
		{name: "response with result and error", frame: Frame{Type: TypeResponse, ID: "1", Result: json.RawMessage(`1`), Error: &Error{Code: CodeInternal}}},
		{name: "response with method", frame: Frame{Type: TypeResponse, ID: "1", Method: "m"}},
		{name: "event without event", frame: Frame{Type: TypeEvent}},
		{name: "event without topic", frame: Frame{Type: TypeEvent, Event: &Event{}}},
		{name: "event with bad source", frame: Frame{Type: TypeEvent, Event: &Event{Topic: "x", Source: "a//b"}}},
		{name: "event with id", frame: Frame{Type: TypeEvent, ID: "1", Event: &Event{Topic: "x"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.frame.Validate(); err == nil {
				t.Errorf("Validate() = nil, want an error for %+v", tt.frame)
			}
		})
	}
}

func TestFrameAccessors(t *testing.T) {
	req := Request{Method: "task.create", Target: "work", Params: json.RawMessage(`{}`)}
	if got := NewRequestFrame("1", req).Request(); !reflect.DeepEqual(got, req) {
		t.Errorf("Request() = %+v, want %+v", got, req)
	}

	if err := NewResponseFrame("1", json.RawMessage(`true`), nil).Err(); err != nil {
		t.Errorf("Err() of a result frame = %v, want nil", err)
	}
	err := NewResponseFrame("1", nil, Errorf(CodeConflict, "busy")).Err()
	if _, ok := errors.AsType[*Error](err); !ok || CodeOf(err) != CodeConflict {
		t.Errorf("Err() = %v, want a conflict *Error", err)
	}
}

func TestEventPrefixed(t *testing.T) {
	e := Event{Source: "research", Topic: "run.delta", Seq: 3}
	got := e.Prefixed("work")
	if got.Source != "work/research" || got.Topic != e.Topic || got.Seq != e.Seq {
		t.Errorf("Prefixed() = %+v", got)
	}
	if e.Source != "research" {
		t.Errorf("Prefixed() changed the original event: %+v", e)
	}
}
